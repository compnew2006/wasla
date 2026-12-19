package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 13 (Instinct on #275, blocker 2): outgoing recording and
// gateway-event saving canonicalize addressing exactly like the
// batch upsert — one stored form per chat/identity, and lookup
// in any spelling finds it.
func TestBlastRound13OutgoingAndGatewayWritesCanonical(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	phone, lid := "966500000001", "123456789"

	// Outgoing (RecordSentMessage) in variant forms.
	_, err := st.RecordSentMessage(ctx, "tnt_a", 0, store.CachedMessage{
		DeviceID: "dev-1", ChatJID: "+" + phone + ":3@s.whatsapp.net",
		ID: "out-r13", SenderJID: lid + ":4@lid", Content: "hi",
		IsFromMe: true, TimestampMs: 1000,
	})
	require.NoError(t, err)
	rows, err := st.ListCachedMessagesByIDs(ctx, "tnt_a", "", "dev-1",
		"00"+phone+"@s.whatsapp.net", []string{"out-r13"})
	require.NoError(t, err)
	require.Contains(t, rows, "out-r13", "variant lookup finds outgoing row")
	require.Equal(t, phone+"@s.whatsapp.net", rows["out-r13"].ChatJID)
	require.Equal(t, lid+"@lid", rows["out-r13"].SenderJID)

	// Gateway event (ClaimAndPersistGatewayMessage) in variant forms.
	phone2, lid2 := "966500000002", "987654321"
	outcome, stored, err := st.ClaimAndPersistGatewayMessage(ctx, "tnt_a", "fp-r13-gw",
		store.CachedMessage{
			DeviceID: "dev-1", ChatJID: lid2 + ":9@lid", ID: "gw-r13",
			SenderJID: "+" + phone2 + ":2@s.whatsapp.net", Content: "yo",
			TimestampMs: 2000,
		}, store.UpsertCachedOptions{}, 2000)
	require.NoError(t, err)
	require.Equal(t, store.GatewayMessagePersisted, outcome)
	require.NotNil(t, stored)
	require.Equal(t, lid2+"@lid", stored.ChatJID)
	require.Equal(t, phone2+"@s.whatsapp.net", stored.SenderJID)
	keys, err := st.BlastIdentityKeys(ctx, "tnt_a", phone2, "")
	require.NoError(t, err)
	require.Contains(t, keys, "lid:"+lid2, "gateway pair expands identity")

	// Revoked placeholder stub + reaction change, variant forms.
	changed, err := st.MarkCachedMessageRevoked(ctx, "tnt_a", "", "dev-1",
		"+"+phone+":3@s.whatsapp.net", "rev-r13", lid+":4@lid",
		time.Unix(3000, 0).UTC(), true)
	require.NoError(t, err)
	require.True(t, changed)
	revoked, err := st.ListRevokedCachedMessages(ctx, "tnt_a", "", "dev-1", phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.Len(t, revoked, 1)
	require.Equal(t, phone+"@s.whatsapp.net", revoked[0].ChatJID)
	require.Equal(t, lid+"@lid", revoked[0].SenderJID)

	_, err = st.RecordReactionChange(ctx, "tnt_a", "", "dev-1",
		"+"+phone+":3@s.whatsapp.net", "out-r13", lid+":4@lid", "👍",
		lid+":4@lid", "", false, 4000)
	require.NoError(t, err)
	reaction, err := st.GetReactionChange(ctx, "tnt_a", "", "dev-1",
		phone+"@s.whatsapp.net", "out-r13", lid+"@lid")
	require.NoError(t, err)
	require.Equal(t, "👍", reaction.Emoji)
	require.Equal(t, lid+"@lid", reaction.SenderJID)
}

// Round 13 blocker 2, legacy rows: rows seeded in variant forms
// (as written before canonical storage) must bind lookup, link
// expansion, blocked and unresolved-LID checks — first via
// canonical-filtered lookups, then durably after migration 025
// backfills them to canonical stored form (idempotent on
// re-run, collisions merged, nothing weakened).
func TestBlastRound13LegacyVariantRowsBackfillAndBind(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	_, err = st.CreateTenant(ctx, &store.Tenant{ID: "tnt_r13", Name: "R13"})
	require.NoError(t, err)

	phone, lid := "966500000001", "123456789"
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}
	// Variant link rows (AD suffixes, +/00 prefixes, lid: form).
	seed(`INSERT INTO blast_lid_links (tenant_id, phone, lid, created_at)
		VALUES ('tnt_r13', ?, ?, 100)`, "+"+phone+":3@s.whatsapp.net", lid+":4@lid")
	seed(`INSERT INTO blast_lid_links (tenant_id, phone, lid, created_at)
		VALUES ('tnt_r13', '00966500000004', 'lid:555000111', 100)`)
	// Variant cached pair + canonical duplicate of the same message.
	seed(`INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, sender_jid, content,
		 timestamp, timestamp_ms, cached_at, updated_at, tenant_id)
		VALUES ('', 'dev-1', ?, 'm1', 1, ?, 'variant-content', '', 1000, 1, 1, 'tnt_r13')`,
		lid+":4@lid", "+"+phone+":3@s.whatsapp.net")
	seed(`INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, sender_jid, content,
		 timestamp, timestamp_ms, cached_at, updated_at, tenant_id)
		VALUES ('', 'dev-1', ?, 'm1', 2, '', '', '', 1000, 1, 1, 'tnt_r13')`,
		lid+"@lid")
	// Variant suppression rows.
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_r13', '00966500000003', 'manual', 5000, '', '')`)
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_r13', 'lid:555000111', 'inbound_keyword', 6000, 'dev-1', '')`)
	seed(`INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
		VALUES ('tnt_r13', ?, 'signup-form', 4000, 4000, 4000)`, "+"+phone)
	seed(`INSERT INTO blast_stop_history (tenant_id, phone_key, source, stopped_at)
		VALUES ('tnt_r13', ?, 'manual', 7000)`, "00"+phone)
	seed(`INSERT INTO chat_device_states
		(tenant_id, connection_id, device_id, chat_jid, is_blocked, blocked_at_ms, updated_at)
		VALUES ('tnt_r13', '', 'dev-1', '+966500000005:7@s.whatsapp.net', 1, 100, 100)`)
	seed(`INSERT INTO deleted_chats
		(tenant_id, connection_id, device_id, chat_jid, deleted_at_ms, created_at)
		VALUES ('tnt_r13', '', 'dev-1', '00966500000006@s.whatsapp.net', 9000, 9)`)

	assertBound := func(st *store.Store, phase string) {
		keys, err := st.BlastIdentityKeys(ctx, "tnt_r13", phone, "")
		require.NoError(t, err, phase)
		require.Contains(t, keys, "lid:"+lid, phase+": variant link expands phone->LID")
		keys, err = st.BlastIdentityKeys(ctx, "tnt_r13", "lid:"+lid, "")
		require.NoError(t, err, phase)
		require.Contains(t, keys, phone, phase+": variant link expands LID->phone")
		resolved, err := st.BlastPhoneForLID(ctx, "tnt_r13", lid+":4@lid")
		require.NoError(t, err, phase)
		require.Equal(t, "", resolved, phase+": legacy link unproven, unresolved until re-proven")
		blocked, err := st.BlastBlockedJIDs(ctx, "tnt_r13", "", "dev-1",
			[]string{"966500000005@s.whatsapp.net"})
		require.NoError(t, err, phase)
		require.True(t, blocked["966500000005@s.whatsapp.net"], phase+": variant block binds")
		isBlocked, err := st.IsChatBlocked(ctx, "tnt_r13", "", "dev-1", "+966500000005@s.whatsapp.net")
		require.NoError(t, err, phase)
		require.True(t, isBlocked, phase)
		unresolved, err := st.BlastUnresolvedLIDOptOut(ctx, "tnt_r13", "", "dev-1")
		require.NoError(t, err, phase)
		require.True(t, unresolved,
			phase+": legacy unproven link does not lift unresolved-LID pause")
		optedOut, err := st.IsBlastOptedOut(ctx, "tnt_r13", "+966500000003")
		require.NoError(t, err, phase)
		require.True(t, optedOut, phase+": variant opt-out binds")
	}
	// Before backfill: canonical-filtered lookups already bind.
	assertBound(st, "pre-backfill")

	// Run migration 025 again over the seeded legacy rows.
	seed(`DELETE FROM schema_migrations WHERE version = 25`)
	require.NoError(t, st.Close())
	st, err = store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	assertBound(st, "post-backfill")

	// Stored forms are canonical now; collisions merged.
	optOut, err := st.GetBlastOptOut(ctx, "tnt_r13", "966500000003")
	require.NoError(t, err)
	require.Equal(t, "966500000003", optOut.Phone)
	optedInAt, err := st.LatestBlastOptInAt(ctx, "tnt_r13", phone)
	require.NoError(t, err)
	require.Equal(t, int64(4000), optedInAt.Unix())
	stops, _, err := st.BlastLatestStopTimes(ctx, "tnt_r13", []string{phone})
	require.NoError(t, err)
	require.Equal(t, int64(7000), stops[phone].Unix(),
		"variant stop-history key backfilled and counted")
	rows, err := st.ListCachedMessagesByIDs(ctx, "tnt_r13", "", "dev-1",
		lid+"@lid", []string{"m1"})
	require.NoError(t, err)
	require.Len(t, rows, 1, "variant+canonical duplicate merged to one row")
	require.Equal(t, "variant-content", rows["m1"].Content,
		"merge filled canonical row blanks from the variant row")
	require.Equal(t, phone+"@s.whatsapp.net", rows["m1"].SenderJID)
	tombstone, err := st.GetDeletedChat(ctx, "tnt_r13", "", "dev-1",
		"966500000006@s.whatsapp.net")
	require.NoError(t, err)
	require.Equal(t, "966500000006@s.whatsapp.net", tombstone.ChatJID)

	// Idempotent: re-running the backfill changes nothing.
	_, err = st.ExecForTest(ctx, `DELETE FROM schema_migrations WHERE version = 25`)
	require.NoError(t, err)
	require.NoError(t, st.Close())
	st, err = store.OpenLiteDB(path)
	require.NoError(t, err)
	assertBound(st, "backfill-rerun")
	rows, err = st.ListCachedMessagesByIDs(ctx, "tnt_r13", "", "dev-1",
		lid+"@lid", []string{"m1"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
}
