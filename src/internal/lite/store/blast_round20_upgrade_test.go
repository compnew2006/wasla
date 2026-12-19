package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 20 (Instinct on #286/#290): migration 026 repair from
// history alone for a SINGLE pending record whose scope was
// narrowed (one device) while the tombstone history carries a
// wider scope. The upgrade from a 025-stamped database must widen
// the pending row to the union — finalizing then keeps the wide
// scope, never the narrowed one. Fake data only.
func TestBlastRound20SinglePendingHistoryOnlyScopeRepair(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	_, err = st.CreateTenant(ctx, &store.Tenant{ID: "tnt_r20", Name: "tnt_r20"})
	require.NoError(t, err)
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}

	// ONE pending row, narrowed to dev-1/conn-1 (pre-fix 025 merge
	// kept only the newest scope). History alone remembers the
	// older tenant-wide STOP for the same canonical key.
	seed(`INSERT INTO blast_opt_out_pending
		(tenant_id, phone_key, keyword, fingerprint, created_at, device_id, connection_id, stopped_at)
		VALUES ('tnt_r20', 'lid:555002222', 'stop', 'fp-new', 2000, 'dev-1', 'conn-1', 2000)`)
	seed(`INSERT INTO blast_stop_history
		(tenant_id, phone_key, source, keyword, device_id, connection_id, fingerprint, stopped_at)
		VALUES ('tnt_r20', '555002222@lid', 'inbound_keyword', 'stop', '', '', 'fp-wide', 1000)`)
	seed(`INSERT INTO blast_stop_history
		(tenant_id, phone_key, source, keyword, device_id, connection_id, fingerprint, stopped_at)
		VALUES ('tnt_r20', 'lid:555002222', 'inbound_keyword', 'stop', 'dev-1', 'conn-1', 'fp-new', 2000)`)

	// Roll back to the 025-stamped state and upgrade for real.
	seed(`DELETE FROM schema_migrations WHERE version > 25`)
	seed(`ALTER TABLE blast_lid_links DROP COLUMN evidence`)
	seed(`ALTER TABLE cached_messages DROP COLUMN pair_evidence`)
	seed(`ALTER TABLE cached_messages DROP COLUMN sender_alt_jid`)
	seed(`ALTER TABLE pending_away_replies DROP COLUMN claimed_at`)
	require.NoError(t, st.Close())

	st, err = store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	// The single pending row widened to tenant-wide from history
	// alone; finalizing preserves the union and latest timing.
	done, err := st.FinalizeBlastOptOutPending(ctx, "tnt_r20", "lid:555002222")
	require.NoError(t, err)
	require.True(t, done)
	row, err := st.GetBlastOptOut(ctx, "tnt_r20", "lid:555002222")
	require.NoError(t, err)
	require.Equal(t, "", row.DeviceID,
		"026 widens the single narrowed pending row to the history union (tenant-wide)")
	require.Equal(t, "", row.ConnectionID)
	require.Equal(t, int64(2000), row.CreatedAt.Unix(), "latest STOP timing preserved")
	for _, device := range []string{"dev-1", "dev-2"} {
		unresolved, err := st.BlastUnresolvedLIDOptOut(ctx, "tnt_r20", "conn-1", device)
		require.NoError(t, err)
		require.True(t, unresolved, "repaired union scope pauses %s", device)
	}
}
