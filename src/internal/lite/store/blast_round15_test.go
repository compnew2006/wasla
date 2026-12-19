package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 15 (Instinct on #282), blocker 1: a legacy cached row
// with unknown evidence provenance (pair_evidence=0, pre-027)
// is a precautionary candidate — it expands suppression
// fail-closed (a block/STOP on the LID binds the candidate
// phone in block matching and latest-STOP) but never resolves
// identity. And an update carrying incomplete evidence never
// classifies a row proven by inheriting stored addresses:
// transition into proven requires the current event's own full,
// consistent addressing (same rule as the STOP parser).
func TestBlastRound15LegacyCacheCandidateAndNoInheritedProof(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}
	phone, lid := "966500000001", "555001001"

	// Legacy unknown-provenance cached pair.
	seed(`INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, sender_jid, content,
		 timestamp, timestamp_ms, cached_at, updated_at, tenant_id, is_from_me, pair_evidence)
		VALUES ('', 'dev-1', ?, 'legacy-r15', 9201, ?, 'hi', '', 1000, 1, 1, 'tnt_a', 0, 0)`,
		lid+"@lid", phone+"@s.whatsapp.net")

	// Block recorded ONLY on the LID binds the candidate phone.
	seed(`INSERT INTO chat_device_states
		(tenant_id, connection_id, device_id, chat_jid, is_blocked, blocked_at_ms, updated_at)
		VALUES ('tnt_a', '', 'dev-1', ?, 1, 100, 100)`, lid+"@lid")
	blocked, err := st.BlastBlockedPhones(ctx, "tnt_a", "", "dev-1", []string{phone})
	require.NoError(t, err)
	require.True(t, blocked[phone],
		"LID block binds candidate phone via unknown-provenance cached pair")

	// STOP recorded ONLY on the LID is the phone's latest STOP
	// and is unliftable by candidate consent.
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_a', ?, 'inbound_keyword', 1000, 'dev-1', '')`, "lid:"+lid)
	stops, unliftable, err := st.BlastLatestStopTimes(ctx, "tnt_a", []string{phone})
	require.NoError(t, err)
	require.Equal(t, int64(1000), stops[phone].Unix(),
		"LID STOP binds candidate phone in latest-STOP (preview/create)")
	require.True(t, unliftable[phone],
		"STOP via unknown-provenance pair cannot be lifted by candidate opt-in")

	// Identity is NOT resolved by the candidate.
	resolved, err := st.BlastPhoneForLID(ctx, "tnt_a", lid)
	require.NoError(t, err)
	require.Equal(t, "", resolved, "unknown-provenance pair never resolves identity")
	unresolved, err := st.BlastUnresolvedLIDOptOut(ctx, "tnt_a", "", "dev-1")
	require.NoError(t, err)
	require.True(t, unresolved, "unknown-provenance pair does not lift the pause")

	// Update the SAME row with an incomplete-evidence event
	// (LID chat, LID sender, no sender-alt): the merged row
	// inherits the stored phone sender for display, but must
	// NOT be classified proven from inherited addresses.
	stored, err := st.UpsertCachedMessages(ctx, "tnt_a", []store.CachedMessage{{
		DeviceID: "dev-1", ChatJID: lid + "@lid", ID: "legacy-r15",
		SenderJID: lid + "@lid", Content: "hi edited", TimestampMs: 2000,
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	require.Equal(t, int64(0), stored[0].PairEvidence,
		"incomplete-evidence update does not classify the row proven")
	resolved, err = st.BlastPhoneForLID(ctx, "tnt_a", lid)
	require.NoError(t, err)
	require.Equal(t, "", resolved, "inherited addresses never prove identity")

	// A new event carrying full consistent evidence itself
	// (chat/sender/sender-alt agree) re-proves the pair.
	stored, err = st.UpsertCachedMessages(ctx, "tnt_a", []store.CachedMessage{{
		DeviceID: "dev-1", ChatJID: lid + "@lid", ID: "legacy-r15",
		SenderJID: lid + "@lid", SenderAltJID: phone + "@s.whatsapp.net",
		Content: "hi again", TimestampMs: 3000,
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	require.Equal(t, int64(1), stored[0].PairEvidence,
		"full consistent evidence in the current event proves the pair")
	resolved, err = st.BlastPhoneForLID(ctx, "tnt_a", lid)
	require.NoError(t, err)
	require.Equal(t, phone, resolved, "re-proven pair resolves")
	_, unliftable, err = st.BlastLatestStopTimes(ctx, "tnt_a", []string{phone})
	require.NoError(t, err)
	require.False(t, unliftable[phone],
		"once proven, the STOP is liftable by strictly newer consent")
}

// Round 15, blocker 2 (store half): a newer opt-in on a phone
// linked to a STOP's LID only by an unproven candidate does not
// lift the STOP in the recipient check, the pending-STOP
// supersede, or opt-out removal; across a proven link it does.
func TestBlastRound15ConsentTransfersOnlyAcrossProvenIdentity(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}
	phone, lid := "966500000002", "555001002"

	// Unproven candidate link + LID STOP at 1000 + newer opt-in
	// on the candidate phone at 2000.
	require.NoError(t, st.LinkBlastLIDUnproven(ctx, "tnt_b", phone, lid))
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_b', ?, 'inbound_keyword', 1000, 'dev-1', '')`, "lid:"+lid)
	seed(`INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
		VALUES ('tnt_b', ?, 'signup-form', 2000, 2000, 2000)`, phone)

	optedOut, err := st.IsBlastOptedOutForRecipient(ctx, "tnt_b", phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, optedOut,
		"newer opt-in via unproven link does not lift the LID STOP")

	// Pending STOP redelivery is not superseded by candidate
	// consent either: it finalizes and stands.
	require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, "tnt_b", "lid:"+lid,
		"stop", "fp-r15", "dev-1", "", time.Unix(1000, 0).UTC()))
	done, err := st.FinalizeBlastOptOutPending(ctx, "tnt_b", "lid:"+lid)
	require.NoError(t, err)
	require.True(t, done)
	row, err := st.GetBlastOptOut(ctx, "tnt_b", "lid:"+lid)
	require.NoError(t, err)
	require.Equal(t, int64(1000), row.CreatedAt.Unix(),
		"STOP stands; candidate consent did not supersede it")

	// Re-prove the link: the same newer consent now lifts.
	require.NoError(t, st.LinkBlastLID(ctx, "tnt_b", phone, lid))
	optedOut, err = st.IsBlastOptedOutForRecipient(ctx, "tnt_b", phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, optedOut,
		"newer opt-in across proven identity lifts the STOP")
}
