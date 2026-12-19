package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 14 (Instinct on #277, main blocker): migration 025's keyed
// merge kept only the newest STOP record's device scope, so an
// older tenant-wide or other-device STOP could be narrowed by a
// newer narrower one. The merge must keep the UNION of scopes
// (latest STOP wins by timing, scope never narrows), migration
// 026 must repair scopes already narrowed by the pre-fix 025 from
// the STOP tombstone history, and no literal LID pre-filter may
// hide legacy variant forms from canonical matching.
func TestBlastRound14MigrationStopScopeUnion(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	for _, id := range []string{"tnt_r14", "tnt_r14b"} {
		_, err := st.CreateTenant(ctx, &store.Tenant{ID: id, Name: id})
		require.NoError(t, err)
	}
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}

	// Active STOP collision: older tenant-wide (variant @lid form)
	// + newer narrower dev-1 (canonical form).
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_r14', '555000222@lid', 'inbound_keyword', 1000, '', '')`)
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_r14', 'lid:555000222', 'inbound_keyword', 2000, 'dev-1', 'conn-1')`)
	// Pending STOP collision: older dev-2 (AD variant) + newer dev-1.
	seed(`INSERT INTO blast_opt_out_pending
		(tenant_id, phone_key, keyword, fingerprint, created_at, device_id, connection_id, stopped_at)
		VALUES ('tnt_r14', '555000333:4@lid', 'stop', 'fp-old', 1000, 'dev-2', 'conn-2', 1000)`)
	seed(`INSERT INTO blast_opt_out_pending
		(tenant_id, phone_key, keyword, fingerprint, created_at, device_id, connection_id, stopped_at)
		VALUES ('tnt_r14', 'lid:555000333', 'stop', 'fp-new', 2000, 'dev-1', 'conn-1', 2000)`)
	// Same-device collision in another tenant: scope stays dev-1
	// (union of identical scopes is that scope, not tenant-wide).
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_r14b', '555000444@lid', 'inbound_keyword', 1000, 'dev-1', 'conn-1')`)
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_r14b', 'lid:555000444', 'inbound_keyword', 2000, 'dev-1', 'conn-1')`)
	// Already-narrowed row (pre-fix 025 ran): only the dev-1 row
	// survives, but tombstone history retains dev-1 AND dev-2.
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_r14b', 'lid:555000555', 'inbound_keyword', 2000, 'dev-1', 'conn-1')`)
	seed(`INSERT INTO blast_stop_history
		(tenant_id, phone_key, source, keyword, device_id, connection_id, fingerprint, stopped_at)
		VALUES ('tnt_r14b', '555000555@lid', 'inbound_keyword', 'stop', 'dev-2', 'conn-2', 'fp-h1', 1000)`)
	seed(`INSERT INTO blast_stop_history
		(tenant_id, phone_key, source, keyword, device_id, connection_id, fingerprint, stopped_at)
		VALUES ('tnt_r14b', 'lid:555000555', 'inbound_keyword', 'stop', 'dev-1', 'conn-1', 'fp-h2', 2000)`)

	// Run migrations 025+026 over the seeded collisions.
	seed(`DELETE FROM schema_migrations WHERE version IN (25, 26)`)
	require.NoError(t, st.Close())
	st, err = store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	// Tenant-wide scope preserved; latest timing wins.
	row, err := st.GetBlastOptOut(ctx, "tnt_r14", "lid:555000222")
	require.NoError(t, err)
	require.Equal(t, "lid:555000222", row.Phone)
	require.Equal(t, "", row.DeviceID, "older tenant-wide STOP must not narrow to dev-1")
	require.Equal(t, "", row.ConnectionID)
	require.Equal(t, int64(2000), row.CreatedAt.Unix(), "latest STOP wins by timing")
	for _, device := range []string{"dev-1", "dev-2", "dev-3"} {
		unresolved, err := st.BlastUnresolvedLIDOptOut(ctx, "tnt_r14", "conn-1", device)
		require.NoError(t, err)
		require.True(t, unresolved, "tenant-wide unresolved LID pauses %s", device)
	}
	// Pending union: finalizing keeps tenant-wide scope.
	done, err := st.FinalizeBlastOptOutPending(ctx, "tnt_r14", "lid:555000333")
	require.NoError(t, err)
	require.True(t, done)
	row, err = st.GetBlastOptOut(ctx, "tnt_r14", "lid:555000333")
	require.NoError(t, err)
	require.Equal(t, "", row.DeviceID, "pending dev-2+dev-1 union must cover both devices")
	require.Equal(t, int64(2000), row.CreatedAt.Unix())

	// Same-device scope unchanged; other device not paused by it.
	row, err = st.GetBlastOptOut(ctx, "tnt_r14b", "lid:555000444")
	require.NoError(t, err)
	require.Equal(t, "dev-1", row.DeviceID)
	// History-repaired row widened to tenant-wide.
	row, err = st.GetBlastOptOut(ctx, "tnt_r14b", "lid:555000555")
	require.NoError(t, err)
	require.Equal(t, "", row.DeviceID,
		"migration 026 repairs pre-fix narrowing from tombstone history")
	unresolved, err := st.BlastUnresolvedLIDOptOut(ctx, "tnt_r14b", "conn-2", "dev-2")
	require.NoError(t, err)
	require.True(t, unresolved, "repaired union pauses dev-2 too")
}

// Round 14: no literal LID pre-filter — legacy variant forms bind
// canonical matching directly (before any backfill re-run):
// '<lid>@lid' / '<lid>:4@lid' STOP keys pause the device, and
// cached pairs stored bare/'+' on the phone side expand identity.
func TestBlastRound14LiteralLIDFormsBind(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_a', '555000666@lid', 'inbound_keyword', 1000, 'dev-1', '')`)
	unresolved, err := st.BlastUnresolvedLIDOptOut(ctx, "tnt_a", "", "dev-1")
	require.NoError(t, err)
	require.True(t, unresolved, "'<lid>@lid' STOP key must not be hidden by a literal filter")
	unresolved, err = st.BlastUnresolvedLIDOptOut(ctx, "tnt_a", "", "dev-2")
	require.NoError(t, err)
	require.False(t, unresolved, "dev-1 scope does not pause dev-2")

	seed(`INSERT INTO blast_opt_out_pending
		(tenant_id, phone_key, keyword, fingerprint, created_at, device_id, connection_id, stopped_at)
		VALUES ('tnt_b', '555000777:4@lid', 'stop', 'fp-r14', 1000, 'dev-1', '', 1000)`)
	unresolved, err = st.BlastUnresolvedLIDOptOut(ctx, "tnt_b", "", "dev-1")
	require.NoError(t, err)
	require.True(t, unresolved, "'<lid>:4@lid' pending key must bind")

	// Cached pairs: bare phone chat + @lid sender; '+' phone chat
	// + AD-variant LID sender. No blast_lid_links rows.
	seed(`INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, sender_jid, content,
		 timestamp, timestamp_ms, cached_at, updated_at, tenant_id, pair_evidence)
		VALUES ('', 'dev-1', '966500000777', 'r14-a', 1, '555000888@lid', 'hi', '', 1000, 1, 1, 'tnt_a', 1)`)
	seed(`INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, sender_jid, content,
		 timestamp, timestamp_ms, cached_at, updated_at, tenant_id, pair_evidence)
		VALUES ('', 'dev-1', '+966500000778', 'r14-b', 2, '555000999:2@lid', 'hi', '', 1000, 1, 1, 'tnt_a', 1)`)
	keys, err := st.BlastIdentityKeys(ctx, "tnt_a", "966500000777", "")
	require.NoError(t, err)
	require.Contains(t, keys, "lid:555000888", "bare-phone cached pair expands")
	keys, err = st.BlastIdentityKeys(ctx, "tnt_a", "966500000778", "")
	require.NoError(t, err)
	require.Contains(t, keys, "lid:555000999", "'+'-phone cached pair expands")
	phone, err := st.BlastPhoneForLID(ctx, "tnt_a", "555000888:7@lid")
	require.NoError(t, err)
	require.Equal(t, "966500000777", phone)
	// Latest-stop via bare-pair-linked LID key.
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_a', '555000888@lid', 'inbound_keyword', 3000, 'dev-1', '')`)
	stops, _, err := st.BlastLatestStopTimes(ctx, "tnt_a", []string{"966500000777"})
	require.NoError(t, err)
	require.Equal(t, int64(3000), stops["966500000777"].Unix(),
		"variant LID STOP binds phone through bare cached pair")
}

// Round 14: runtime repeat STOPs union scope too — migration is
// not the only merge point. Newer narrower never narrows older
// wider; older arriving late widens without moving timing back;
// same-device repeats keep that device scope.
func TestBlastRound14RuntimeStopScopeUnion(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, campaign, _ := blastStoreCampaign(t, st)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	add := func(phone string, at time.Time, device, connection string) {
		_, err := st.AddBlastOptOut(ctx, store.BlastOptOut{
			TenantID: tenant.ID, Phone: phone, Source: "inbound_keyword",
			Keyword: "stop", CreatedAt: at, DeviceID: device, ConnectionID: connection,
		}, campaign.CreatedBy)
		require.NoError(t, err)
	}
	// Older tenant-wide, then newer dev-1.
	add("lid:555001111", now.Add(-2*time.Hour), "", "")
	add("lid:555001111", now.Add(-time.Hour), "dev-1", "conn-1")
	row, err := st.GetBlastOptOut(ctx, tenant.ID, "lid:555001111")
	require.NoError(t, err)
	require.Equal(t, "", row.DeviceID, "newer narrower STOP must not narrow tenant-wide")
	require.Equal(t, now.Add(-time.Hour).Unix(), row.CreatedAt.Unix())
	// Dev-2 then dev-1: union covers both (tenant-wide superset).
	add("lid:555002222", now.Add(-2*time.Hour), "dev-2", "conn-2")
	add("lid:555002222", now.Add(-time.Hour), "dev-1", "conn-1")
	row, err = st.GetBlastOptOut(ctx, tenant.ID, "lid:555002222")
	require.NoError(t, err)
	require.Equal(t, "", row.DeviceID, "dev-2+dev-1 union covers both devices")
	// Older STOP arriving late widens scope, timing stays latest.
	add("lid:555003333", now.Add(-time.Hour), "dev-1", "conn-1")
	add("lid:555003333", now.Add(-3*time.Hour), "dev-2", "conn-2")
	row, err = st.GetBlastOptOut(ctx, tenant.ID, "lid:555003333")
	require.NoError(t, err)
	require.Equal(t, "", row.DeviceID, "late older STOP still unions scope")
	require.Equal(t, now.Add(-time.Hour).Unix(), row.CreatedAt.Unix(),
		"late older STOP does not move timing backwards")
	// Same device twice: scope stays that device.
	add("lid:555004444", now.Add(-2*time.Hour), "dev-1", "conn-1")
	add("lid:555004444", now.Add(-time.Hour), "dev-1", "conn-1")
	row, err = st.GetBlastOptOut(ctx, tenant.ID, "lid:555004444")
	require.NoError(t, err)
	require.Equal(t, "dev-1", row.DeviceID)
}
