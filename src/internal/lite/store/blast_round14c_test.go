package store_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 14 follow-up (Instinct on #278): LID link evidence
// quality. An outgoing row's chat (recipient) and sender
// (device owner) are different parties — never link evidence.
// An incoming 1:1 pair (same remote party, two addressing
// forms) is evidence and keeps working. A LID with multiple
// candidate phones stays unresolved (no first-candidate pick)
// while suppression still blocks every candidate form.
func TestBlastRound14LIDEvidenceQuality(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}

	// Outgoing: chat = recipient phone, sender = my LID.
	phone, myLID := "966500000001", "555001001"
	_, err := st.RecordSentMessage(ctx, "tnt_a", 0, store.CachedMessage{
		DeviceID: "dev-1", ChatJID: phone + "@s.whatsapp.net",
		ID: "out-r14c", SenderJID: myLID + "@lid", Content: "hi",
		IsFromMe: true, TimestampMs: 1000,
	})
	require.NoError(t, err)
	keys, err := st.BlastIdentityKeys(ctx, "tnt_a", phone, "")
	require.NoError(t, err)
	require.NotContains(t, keys, "lid:"+myLID,
		"outgoing chat+sender must not link recipient phone to sender LID")
	resolved, err := st.BlastPhoneForLID(ctx, "tnt_a", myLID)
	require.NoError(t, err)
	require.Equal(t, "", resolved, "outgoing pair resolves nothing")
	// A STOP on that LID stays unresolved (device pause), the
	// outgoing pair does not "resolve" it to the recipient.
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_a', ?, 'inbound_keyword', 1000, 'dev-1', '')`, "lid:"+myLID)
	unresolved, err := st.BlastUnresolvedLIDOptOut(ctx, "tnt_a", "", "dev-1")
	require.NoError(t, err)
	require.True(t, unresolved, "outgoing pair must not resolve an unresolved LID STOP")

	// Incoming valid single evidence: LID chat, phone sender
	// (SenderAlt addressing) — link works as before.
	phone2, lid2 := "966500000002", "555001002"
	seed(`INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, sender_jid, content,
		 timestamp, timestamp_ms, cached_at, updated_at, tenant_id, is_from_me)
		VALUES ('', 'dev-1', ?, 'in-r14c', 9001, ?, 'hi', '', 1000, 1, 1, 'tnt_b', 0)`,
		lid2+"@lid", phone2+"@s.whatsapp.net")
	keys, err = st.BlastIdentityKeys(ctx, "tnt_b", phone2, "")
	require.NoError(t, err)
	require.Contains(t, keys, "lid:"+lid2, "incoming evidenced pair still expands")
	resolved, err = st.BlastPhoneForLID(ctx, "tnt_b", lid2)
	require.NoError(t, err)
	require.Equal(t, phone2, resolved, "single evidenced candidate resolves")
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_b', ?, 'inbound_keyword', 1000, 'dev-1', '')`, "lid:"+lid2)
	unresolved, err = st.BlastUnresolvedLIDOptOut(ctx, "tnt_b", "", "dev-1")
	require.NoError(t, err)
	require.False(t, unresolved, "resolved LID STOP does not pause the device")

	// Ambiguous: one LID, two candidate phones.
	phoneA, phoneB, lid3 := "966500000003", "966500000004", "555001003"
	require.NoError(t, st.LinkBlastLID(ctx, "tnt_x", phoneA, lid3))
	require.NoError(t, st.LinkBlastLID(ctx, "tnt_x", phoneB, lid3))
	resolved, err = st.BlastPhoneForLID(ctx, "tnt_x", lid3)
	require.NoError(t, err)
	require.Equal(t, "", resolved,
		"multiple candidates: unresolved, never first-candidate pick")
	keys, err = st.BlastIdentityKeys(ctx, "tnt_x", phoneA, "")
	require.NoError(t, err)
	require.Contains(t, keys, "lid:"+lid3)
	require.Contains(t, keys, phoneB,
		"suppression expansion includes co-candidates fail-closed")
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_x', ?, 'inbound_keyword', 1000, 'dev-1', '')`, "lid:"+lid3)
	unresolved, err = st.BlastUnresolvedLIDOptOut(ctx, "tnt_x", "", "dev-1")
	require.NoError(t, err)
	require.True(t, unresolved, "ambiguous LID STOP stays unresolved (device pause)")
	// Block on the LID blocks both candidate phones; STOP on
	// one candidate is the latest STOP for both (preview parity
	// with the send decision's expansion).
	seed(`INSERT INTO chat_device_states
		(tenant_id, connection_id, device_id, chat_jid, is_blocked, blocked_at_ms, updated_at)
		VALUES ('tnt_x', '', 'dev-1', ?, 1, 100, 100)`, lid3+"@lid")
	blocked, err := st.BlastBlockedPhones(ctx, "tnt_x", "", "dev-1", []string{phoneA, phoneB})
	require.NoError(t, err)
	require.True(t, blocked[phoneA] && blocked[phoneB],
		"LID block blocks both candidate numbers")
	stops, err := st.BlastLatestStopTimes(ctx, "tnt_x", []string{phoneA, phoneB})
	require.NoError(t, err)
	require.Equal(t, int64(1000), stops[phoneA].Unix())
	require.Equal(t, int64(1000), stops[phoneB].Unix(),
		"LID STOP is latest STOP for both candidates in preview/create")
}
