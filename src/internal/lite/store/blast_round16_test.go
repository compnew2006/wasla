package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 16 (Instinct on #283), blocker 1: ONE identity
// resolution rule on every path — proven AND unambiguous in
// BOTH directions (a LID with two candidate phones, or a phone
// with two candidate LIDs, resolves for nobody). Device-pause
// lift, BlastPhoneForLID, consent/STOP-lift classification and
// read-state merging must all give the same verdict on an
// ambiguous link. Plus: an incomplete-evidence cache update
// that leaves a stale sender-alt address in the merged row
// never classifies the row proven nor resolves identity.
func TestBlastRound16AmbiguousLinkResolvesNowhere(t *testing.T) {
	ctx := context.Background()

	// Phone with TWO proven LIDs.
	st := openTestStore(t)
	mustUserWithID(t, st, 42, "tnt_a")
	phone, lid1, lid2 := "966500000001", "555001001", "555001002"
	require.NoError(t, st.LinkBlastLID(ctx, "tnt_a", phone, lid1))
	require.NoError(t, st.LinkBlastLID(ctx, "tnt_a", phone, lid2))
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_a', ?, 'inbound_keyword', 1000, 'dev-1', '')`, "lid:"+lid1)

	for _, lid := range []string{lid1, lid2} {
		resolved, err := st.BlastPhoneForLID(ctx, "tnt_a", lid)
		require.NoError(t, err)
		require.Equal(t, "", resolved,
			"phone with two LIDs: %s resolves for nobody (both-directions rule)", lid)
	}
	pause, err := st.BlastUnresolvedLIDOptOut(ctx, "tnt_a", "", "dev-1")
	require.NoError(t, err)
	require.True(t, pause,
		"device pause does NOT lift on a one-direction-unique ambiguous link")
	stops, unliftable, err := st.BlastLatestStopTimes(ctx, "tnt_a", []string{phone})
	require.NoError(t, err)
	require.Equal(t, int64(1000), stops[phone].Unix(), "ambiguous LID STOP still binds (suppression expands)")
	require.True(t, unliftable[phone],
		"consent classification agrees: ambiguous STOP is unliftable")

	// Read state does not merge across the ambiguous link:
	// unread under LID1 survives MarkChatRead on the phone form.
	seed(`INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, sender_jid, content,
		 timestamp, timestamp_ms, cached_at, updated_at, tenant_id,
		 is_from_me, is_revoked, is_unread_candidate)
		VALUES ('', 'dev-1', ?, 'amb-1', 50, '', 'hi', '', 1000, 9999999999, 9999999999, 'tnt_a', 0, 0, 1)`,
		lid1+"@lid")
	lidRef := store.CachedChatRef{DeviceID: "dev-1", ChatJID: lid1 + "@lid"}
	require.NoError(t, st.MarkChatRead(ctx, "tnt_a", 42, "", "dev-1",
		phone+"@s.whatsapp.net", 50, time.Unix(300, 0).UTC()))
	counts, err := st.GetUnreadCounts(ctx, "tnt_a", 42, []store.CachedChatRef{lidRef})
	require.NoError(t, err)
	require.Equal(t, 1, counts[store.CachedChatKey(lidRef)],
		"read-state verdict agrees: ambiguous link never merges forms")

	// LID with TWO proven phones: same verdicts.
	st2 := openTestStore(t)
	phoneA, phoneB, lid := "966500000003", "966500000004", "555001003"
	require.NoError(t, st2.LinkBlastLID(ctx, "tnt_a", phoneA, lid))
	require.NoError(t, st2.LinkBlastLID(ctx, "tnt_a", phoneB, lid))
	_, err = st2.ExecForTest(ctx, `INSERT INTO blast_opt_outs
		(tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_a', ?, 'inbound_keyword', 1000, 'dev-1', '')`, "lid:"+lid)
	require.NoError(t, err)
	resolved, err := st2.BlastPhoneForLID(ctx, "tnt_a", lid)
	require.NoError(t, err)
	require.Equal(t, "", resolved, "LID with two phones resolves for nobody")
	pause, err = st2.BlastUnresolvedLIDOptOut(ctx, "tnt_a", "", "dev-1")
	require.NoError(t, err)
	require.True(t, pause, "device pause stands for LID with two phones")
	_, unliftable, err = st2.BlastLatestStopTimes(ctx, "tnt_a", []string{phoneA, phoneB})
	require.NoError(t, err)
	require.True(t, unliftable[phoneA] && unliftable[phoneB],
		"both candidate phones see the STOP as unliftable")
}

// Round 16, blocker 1 (cache half): an incomplete-evidence
// update whose merged row retains a stale sender-alt phone
// address is NOT proven and does NOT resolve identity — the
// stale address is a precautionary candidate at most.
func TestBlastRound16IncompleteUpdateStaleAltNotProven(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	phone, lid := "966500000001", "555001001"
	// Legacy row: LID chat/sender, stale phone sender-alt,
	// unknown provenance.
	_, err := st.ExecForTest(ctx, `INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, sender_jid, sender_alt_jid, content,
		 timestamp, timestamp_ms, cached_at, updated_at, tenant_id, is_from_me, pair_evidence)
		VALUES ('', 'dev-1', ?, 'stale-alt-r16', 9601, ?, ?, 'hi', '', 1000, 1, 1, 'tnt_a', 0, 0)`,
		lid+"@lid", lid+"@lid", phone+"@s.whatsapp.net")
	require.NoError(t, err)
	_, err = st.ExecForTest(ctx, `INSERT INTO blast_opt_outs
		(tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_a', ?, 'inbound_keyword', 1000, 'dev-1', '')`, "lid:"+lid)
	require.NoError(t, err)

	// Incomplete update: LID forms only, no sender-alt. The
	// merged row keeps the stale alt address for display.
	stored, err := st.UpsertCachedMessages(ctx, "tnt_a", []store.CachedMessage{{
		DeviceID: "dev-1", ChatJID: lid + "@lid", ID: "stale-alt-r16",
		SenderJID: lid + "@lid", Content: "hi edited", TimestampMs: 2000,
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	require.Equal(t, phone+"@s.whatsapp.net", stored[0].SenderAltJID,
		"stale sender-alt retained in merged row (precondition)")
	require.NotEqual(t, int64(1), stored[0].PairEvidence,
		"row with only stale-address evidence is never classified proven")
	resolved, err := st.BlastPhoneForLID(ctx, "tnt_a", lid)
	require.NoError(t, err)
	require.Equal(t, "", resolved, "stale alt address does not resolve identity")
	pause, err := st.BlastUnresolvedLIDOptOut(ctx, "tnt_a", "", "dev-1")
	require.NoError(t, err)
	require.True(t, pause, "unresolved-LID pause stands")
}
