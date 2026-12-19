package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 14 part 2 (Instinct on #277): preview/create blocked
// parity — a block on the evidenced linked LID only blocks the
// phone exactly like the final send decision; an unlinked LID
// block blocks nobody; tenant/device isolation holds.
func TestBlastRound14BlockedPhonesLinkedLIDParity(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	phone, lid := "966500000001", "555001001"
	require.NoError(t, st.LinkBlastLID(ctx, "tnt_a", phone, lid))
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}
	// Block ONLY on the LID, stored in variant form, on dev-1.
	seed(`INSERT INTO chat_device_states
		(tenant_id, connection_id, device_id, chat_jid, is_blocked, blocked_at_ms, updated_at)
		VALUES ('tnt_a', '', 'dev-1', ?, 1, 100, 100)`, lid+":4@lid")
	// Unlinked LID block on the same device.
	seed(`INSERT INTO chat_device_states
		(tenant_id, connection_id, device_id, chat_jid, is_blocked, blocked_at_ms, updated_at)
		VALUES ('tnt_a', '', 'dev-1', '555009999@lid', 1, 100, 100)`)

	blocked, err := st.BlastBlockedPhones(ctx, "tnt_a", "", "dev-1",
		[]string{phone, "966500000002"})
	require.NoError(t, err)
	require.True(t, blocked[phone],
		"linked-LID-only block must exclude the phone in preview/create")
	require.False(t, blocked["966500000002"],
		"unlinked LID block must not block another phone (no link without evidence)")
	// Device + tenant isolation.
	blocked, err = st.BlastBlockedPhones(ctx, "tnt_a", "", "dev-2", []string{phone})
	require.NoError(t, err)
	require.False(t, blocked[phone], "dev-1 block does not leak to dev-2")
	blocked, err = st.BlastBlockedPhones(ctx, "tnt_b", "", "dev-1", []string{phone})
	require.NoError(t, err)
	require.False(t, blocked[phone], "tenant A block/link does not leak to tenant B")
}

// Round 14 part 2: read-state + last-message-preview matching is
// canonical + evidenced-identity based across variant forms and
// the linked phone/LID identity, without breaking tenant/device
// isolation or linking without evidence.
func TestBlastRound14ReadStatePreviewIdentityMatching(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	mustUserWithID(t, st, 42, "tnt_a")
	phone, lid := "966500000001", "555001001"
	require.NoError(t, st.LinkBlastLID(ctx, "tnt_a", phone, lid))
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}
	msg := func(tenant, device, chat, id string, seq, tsMs int64, content string) {
		seed(`INSERT INTO cached_messages
			(connection_id, device_id, chat_jid, id, seq, sender_jid, content,
			 timestamp, timestamp_ms, cached_at, updated_at, tenant_id,
			 is_from_me, is_revoked, is_unread_candidate)
			VALUES ('', ?, ?, ?, ?, '', ?, '', ?, 100, 100, ?, 0, 0, 1)`,
			device, chat, id, seq, content, tsMs, tenant)
	}
	// Legacy variant rows: message under LID chat, message under
	// variant phone chat, read state under variant LID form.
	msg("tnt_a", "dev-1", lid+"@lid", "m1", 10, 1000, "from-lid")
	msg("tnt_a", "dev-1", "+"+phone+":3@s.whatsapp.net", "m2", 11, 2000, "from-phone-variant")
	msg("tnt_a", "dev-1", lid+"@lid", "m3", 12, 3000, "newest-lid")
	// Unlinked LID chat message: must not count for the phone.
	msg("tnt_a", "dev-1", "555009999@lid", "mx", 13, 4000, "unlinked")
	// Other device + other tenant noise with newer timestamps.
	msg("tnt_a", "dev-2", lid+"@lid", "m-dev2", 14, 5000, "other-device")
	msg("tnt_b", "dev-1", lid+"@lid", "m-tntb", 15, 6000, "other-tenant")
	seed(`INSERT INTO user_chat_read_states
		(connection_id, user_id, device_id, chat_jid, last_read_seq, last_read_at, manual_unread, updated_at, tenant_id)
		VALUES ('', 42, 'dev-1', ?, 10, 100, 0, 100, 'tnt_a')`, lid+":4@lid")

	phoneRef := store.CachedChatRef{DeviceID: "dev-1", ChatJID: phone + "@s.whatsapp.net"}
	counts, err := st.GetUnreadCounts(ctx, "tnt_a", 42, []store.CachedChatRef{phoneRef})
	require.NoError(t, err)
	require.Equal(t, 2, counts[store.CachedChatKey(phoneRef)],
		"seq 11+12 unread across phone/LID forms; seq 10 read via variant LID state; unlinked/other-device/other-tenant excluded")

	previews, err := st.GetLastMessagePreviews(ctx, "tnt_a", []store.CachedChatRef{phoneRef})
	require.NoError(t, err)
	require.Equal(t, "newest-lid", previews[store.CachedChatKey(phoneRef)].Text,
		"newest message under linked LID form is the phone chat preview")
	lidRef := store.CachedChatRef{DeviceID: "dev-1", ChatJID: lid + "@lid"}
	previews, err = st.GetLastMessagePreviews(ctx, "tnt_a", []store.CachedChatRef{lidRef})
	require.NoError(t, err)
	require.Equal(t, "newest-lid", previews[store.CachedChatKey(lidRef)].Text)

	// Read-state read/write across forms.
	state, err := st.GetChatReadState(ctx, "tnt_a", 42, "", "dev-1", phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.Equal(t, int64(10), state.LastReadSeq,
		"variant LID read state is the phone chat's state")
	require.NoError(t, st.MarkChatRead(ctx, "tnt_a", 42, "", "dev-1",
		"+"+phone+":3@s.whatsapp.net", 12, time.Unix(200, 0).UTC()))
	state, err = st.GetChatReadState(ctx, "tnt_a", 42, "", "dev-1", lid+"@lid")
	require.NoError(t, err)
	require.Equal(t, int64(12), state.LastReadSeq,
		"variant phone mark-read writes canonical and reads back via LID form")
	counts, err = st.GetUnreadCounts(ctx, "tnt_a", 42, []store.CachedChatRef{phoneRef})
	require.NoError(t, err)
	require.Equal(t, 0, counts[store.CachedChatKey(phoneRef)])

	// List enrichment finds the state under both chat forms.
	list, err := st.ListChatReadStates(ctx, "tnt_a", 42, "", "dev-1")
	require.NoError(t, err)
	byChat := map[string]int64{}
	for _, rs := range list {
		byChat[rs.ChatJID] = rs.LastReadSeq
	}
	require.Equal(t, int64(12), byChat[phone+"@s.whatsapp.net"])
	require.Equal(t, int64(12), byChat[lid+"@lid"])

	// Manual unread via LID form forces the phone chat unread.
	require.NoError(t, st.MarkChatUnread(ctx, "tnt_a", 42, "", "dev-1", lid+":9@lid"))
	counts, err = st.GetUnreadCounts(ctx, "tnt_a", 42, []store.CachedChatRef{phoneRef})
	require.NoError(t, err)
	require.Equal(t, 1, counts[store.CachedChatKey(phoneRef)])
}
