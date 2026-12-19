package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 14 follow-up 2 (Instinct on #279): clearing the
// manual-unread mark from any linked form zeroes the counter
// for every form, and duplicate copies straddling the read
// cursor count deterministically regardless of row order
// (unread only when EVERY copy is past the cursor).
func TestBlastRound14ReadStateClearAndDuplicateDeterminism(t *testing.T) {
	ctx := context.Background()
	phone, lid := "966500000001", "555001001"
	phoneRef := store.CachedChatRef{DeviceID: "dev-1", ChatJID: phone + "@s.whatsapp.net"}
	lidRef := store.CachedChatRef{DeviceID: "dev-1", ChatJID: lid + "@lid"}

	setup := func(t *testing.T, duplicateOrder int) *store.Store {
		st := openTestStore(t)
		mustUserWithID(t, st, 42, "tnt_a")
		require.NoError(t, st.LinkBlastLID(ctx, "tnt_a", phone, lid))
		seed := func(query string, args ...any) {
			_, err := st.ExecForTest(ctx, query, args...)
			require.NoError(t, err)
		}
		msg := func(chat, id string, seq, tsMs int64, content string) {
			seed(`INSERT INTO cached_messages
				(connection_id, device_id, chat_jid, id, seq, sender_jid, content,
				 timestamp, timestamp_ms, cached_at, updated_at, tenant_id,
				 is_from_me, is_revoked, is_unread_candidate)
				VALUES ('', 'dev-1', ?, ?, ?, '', ?, '', ?, 100, 100, 'tnt_a', 0, 0, 1)`,
				chat, id, seq, content, tsMs)
		}
		// Read cursor at seq 10 (stored under variant LID form,
		// manual-unread set there).
		seed(`INSERT INTO user_chat_read_states
			(connection_id, user_id, device_id, chat_jid, last_read_seq, last_read_at, manual_unread, updated_at, tenant_id)
			VALUES ('', 42, 'dev-1', ?, 10, 100, 1, 100, 'tnt_a')`, lid+":4@lid")
		// Duplicate message "dup" straddling the cursor: copy
		// under LID form seq 9 (seen), copy under phone form
		// seq 12 (re-cached). Insertion order varies by run.
		if duplicateOrder == 0 {
			msg(lid+"@lid", "dup", 9, 1000, "dup-content")
			msg(phone+"@s.whatsapp.net", "dup", 12, 1000, "dup-content")
		} else {
			msg(phone+"@s.whatsapp.net", "dup", 12, 1000, "dup-content")
			msg(lid+"@lid", "dup", 9, 1000, "dup-content")
		}
		// Genuinely unread message, both copies past cursor.
		msg(lid+"@lid", "new", 13, 2000, "new-content")
		msg("+"+phone+":3@s.whatsapp.net", "new", 14, 2000, "new-content")
		return st
	}

	for _, order := range []int{0, 1} {
		st := setup(t, order)
		counts, err := st.GetUnreadCounts(ctx, "tnt_a", 42,
			[]store.CachedChatRef{phoneRef, lidRef})
		require.NoError(t, err)
		require.Equal(t, 1, counts[store.CachedChatKey(phoneRef)],
			"order %d: only 'new' unread; straddling duplicate seen (min copy seq 9 <= cursor 10); manual flag already satisfied by count", order)
		require.Equal(t, 1, counts[store.CachedChatKey(lidRef)], "order %d", order)

		// Preview stable across forms and orders.
		previews, err := st.GetLastMessagePreviews(ctx, "tnt_a",
			[]store.CachedChatRef{phoneRef, lidRef})
		require.NoError(t, err)
		require.Equal(t, "new-content", previews[store.CachedChatKey(phoneRef)].Text)
		require.Equal(t, "new-content", previews[store.CachedChatKey(lidRef)].Text)

		// Clear from the PHONE form: manual flag lives on the
		// variant LID row; counter must zero for BOTH forms
		// once seq is read to 14.
		require.NoError(t, st.MarkChatRead(ctx, "tnt_a", 42, "", "dev-1",
			phone+"@s.whatsapp.net", 14, time.Unix(300, 0).UTC()))
		counts, err = st.GetUnreadCounts(ctx, "tnt_a", 42,
			[]store.CachedChatRef{phoneRef, lidRef})
		require.NoError(t, err)
		require.Equal(t, 0, counts[store.CachedChatKey(phoneRef)],
			"order %d: clear via phone form zeroes phone counter", order)
		require.Equal(t, 0, counts[store.CachedChatKey(lidRef)],
			"order %d: clear via phone form zeroes LID counter (manual flag cleared on linked row)", order)
		state, err := st.GetChatReadState(ctx, "tnt_a", 42, "", "dev-1", lid+"@lid")
		require.NoError(t, err)
		require.False(t, state.ManualUnread)
		require.Equal(t, int64(14), state.LastReadSeq)
	}

	// Clear from the LID form against a manual flag on the
	// phone form.
	st := setup(t, 0)
	require.NoError(t, st.MarkChatUnread(ctx, "tnt_a", 42, "", "dev-1", phone+"@s.whatsapp.net"))
	require.NoError(t, st.MarkChatRead(ctx, "tnt_a", 42, "", "dev-1",
		lid+":9@lid", 14, time.Unix(300, 0).UTC()))
	counts, err := st.GetUnreadCounts(ctx, "tnt_a", 42,
		[]store.CachedChatRef{phoneRef, lidRef})
	require.NoError(t, err)
	require.Equal(t, 0, counts[store.CachedChatKey(phoneRef)],
		"clear via LID form zeroes phone counter")
	require.Equal(t, 0, counts[store.CachedChatKey(lidRef)])
}
