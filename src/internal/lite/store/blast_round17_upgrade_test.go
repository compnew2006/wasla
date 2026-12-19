package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 17 (Instinct on #284), previously unverified: a REAL
// upgrade from a database stamped at migration 025 (schema as of
// 025 — the 027 provenance columns do not exist yet) carrying
// STOP data, through 026 (scope-union repair) to current.
// STOP rows, device scope and the union of scopes must survive;
// nothing may narrow. Fake data only; Blast gate-locked.
func TestBlastRound17UpgradeFrom025StampedDB(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	_, err = st.CreateTenant(ctx, &store.Tenant{ID: "tnt_r17", Name: "tnt_r17"})
	require.NoError(t, err)
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}

	// STOP data as a 025-era database would hold it:
	// (a) already-narrowed active row (pre-fix 025 merge kept only
	//     the newer dev-1 scope) with dev-2 in tombstone history;
	// (b) pending collision across variant forms (dev-2 + dev-1);
	// (c) a plain phone STOP that must pass through untouched.
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_r17', 'lid:555001111', 'inbound_keyword', 2000, 'dev-1', 'conn-1')`)
	seed(`INSERT INTO blast_stop_history
		(tenant_id, phone_key, source, keyword, device_id, connection_id, fingerprint, stopped_at)
		VALUES ('tnt_r17', '555001111@lid', 'inbound_keyword', 'stop', 'dev-2', 'conn-2', 'fp-h1', 1000)`)
	seed(`INSERT INTO blast_stop_history
		(tenant_id, phone_key, source, keyword, device_id, connection_id, fingerprint, stopped_at)
		VALUES ('tnt_r17', 'lid:555001111', 'inbound_keyword', 'stop', 'dev-1', 'conn-1', 'fp-h2', 2000)`)
	seed(`INSERT INTO blast_opt_out_pending
		(tenant_id, phone_key, keyword, fingerprint, created_at, device_id, connection_id, stopped_at)
		VALUES ('tnt_r17', '555001222:4@lid', 'stop', 'fp-old', 1000, 'dev-2', 'conn-2', 1000)`)
	seed(`INSERT INTO blast_opt_out_pending
		(tenant_id, phone_key, keyword, fingerprint, created_at, device_id, connection_id, stopped_at)
		VALUES ('tnt_r17', 'lid:555001222', 'stop', 'fp-new', 2000, 'dev-1', 'conn-1', 2000)`)
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_r17', '966500000001', 'manual', 1500, '', '')`)

	// Roll the database back to its 025-stamped state: stamps
	// above 25 gone, and the columns migration 027 adds dropped,
	// so the reopen runs 026 and 027 for real.
	seed(`DELETE FROM schema_migrations WHERE version > 25`)
	seed(`ALTER TABLE blast_lid_links DROP COLUMN evidence`)
	seed(`ALTER TABLE cached_messages DROP COLUMN pair_evidence`)
	seed(`ALTER TABLE cached_messages DROP COLUMN sender_alt_jid`)
	require.NoError(t, st.Close())

	// Upgrade: reopening applies 026 + 027.
	st, err = store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	// Stamps reached current: deleting 26+27 at the end must
	// affect exactly 2 rows (asserted below, after the data
	// checks, so the upgrade evidence is read before mutating).

	// (a) Scope union repaired: tenant-wide, latest timing kept,
	// both devices paused by the unresolved LID.
	row, err := st.GetBlastOptOut(ctx, "tnt_r17", "lid:555001111")
	require.NoError(t, err)
	require.Equal(t, "", row.DeviceID,
		"026 repairs the narrowed scope to the union (tenant-wide)")
	require.Equal(t, int64(2000), row.CreatedAt.Unix(), "latest STOP timing preserved")
	for _, device := range []string{"dev-1", "dev-2"} {
		unresolved, err := st.BlastUnresolvedLIDOptOut(ctx, "tnt_r17", "conn-1", device)
		require.NoError(t, err)
		require.True(t, unresolved, "union scope pauses %s after upgrade", device)
	}

	// (b) Pending union survives: finalizing keeps tenant-wide.
	done, err := st.FinalizeBlastOptOutPending(ctx, "tnt_r17", "lid:555001222")
	require.NoError(t, err)
	require.True(t, done)
	row, err = st.GetBlastOptOut(ctx, "tnt_r17", "lid:555001222")
	require.NoError(t, err)
	require.Equal(t, "", row.DeviceID, "pending dev-2+dev-1 union preserved through upgrade")
	require.Equal(t, int64(2000), row.CreatedAt.Unix())

	// (c) Plain phone STOP untouched.
	row, err = st.GetBlastOptOut(ctx, "tnt_r17", "966500000001")
	require.NoError(t, err)
	require.Equal(t, int64(1500), row.CreatedAt.Unix())
	require.Equal(t, "", row.DeviceID)

	res, err := st.ExecForTest(ctx,
		`DELETE FROM schema_migrations WHERE version IN (26, 27)`)
	require.NoError(t, err)
	affected, err := res.RowsAffected()
	require.NoError(t, err)
	require.Equal(t, int64(2), affected,
		"migrations 026 and 027 were stamped by the upgrade from 025")
}
