package store_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 14 follow-up 3 (Instinct on #280): one evidence rule
// ingest->cache, and legacy provenance policy. An event
// rejected as evidence (conflicting forms) is cached with a
// rejected verdict and never becomes a link source. A legacy
// unproven link (or pre-027 cached pair) binds suppression
// fail-closed but never resolves identity or lifts the
// unresolved-LID pause until re-proven; no STOP is dropped.
func TestBlastRound14EvidenceIngestToCacheAndLegacyPolicy(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}
	phoneA, phoneB, lid := "966500000001", "966500000002", "555001001"

	// Conflicting event cached: LID chat, sender phone A,
	// sender-alt phone B — rejected as evidence at ingest.
	stored, err := st.UpsertCachedMessages(ctx, "tnt_a", []store.CachedMessage{{
		DeviceID: "dev-1", ChatJID: lid + "@lid", ID: "conflict-1",
		SenderJID: phoneA + "@s.whatsapp.net", SenderAltJID: phoneB + "@s.whatsapp.net",
		Content: "stop", TimestampMs: 1000,
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	require.Equal(t, int64(-1), stored[0].PairEvidence, "conflicting forms rejected at cache write")
	for _, phone := range []string{phoneA, phoneB} {
		keys, err := st.BlastIdentityKeys(ctx, "tnt_a", phone, "")
		require.NoError(t, err)
		require.NotContains(t, keys, "lid:"+lid,
			"rejected event must not become a link source from cache (%s)", phone)
	}
	resolved, err := st.BlastPhoneForLID(ctx, "tnt_a", lid)
	require.NoError(t, err)
	require.Equal(t, "", resolved)
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_a', ?, 'inbound_keyword', 1000, 'dev-1', '')`, "lid:"+lid)
	unresolved, err := st.BlastUnresolvedLIDOptOut(ctx, "tnt_a", "", "dev-1")
	require.NoError(t, err)
	require.True(t, unresolved, "rejected cache pair does not resolve the LID STOP")

	// Legacy wrong sole link: unproven candidate.
	legacyPhone, legacyLID := "966500000003", "555001003"
	seed(`INSERT INTO blast_lid_links (tenant_id, phone, lid, created_at, evidence)
		VALUES ('tnt_b', ?, ?, 100, '')`, legacyPhone, legacyLID)
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES ('tnt_b', ?, 'inbound_keyword', 1000, 'dev-1', '')`, "lid:"+legacyLID)
	resolved, err = st.BlastPhoneForLID(ctx, "tnt_b", legacyLID)
	require.NoError(t, err)
	require.Equal(t, "", resolved, "legacy unproven link never resolves identity")
	unresolved, err = st.BlastUnresolvedLIDOptOut(ctx, "tnt_b", "", "dev-1")
	require.NoError(t, err)
	require.True(t, unresolved, "legacy unproven link does not lift the pause")
	// Suppression still binds the candidate (not eligible):
	// latest STOP for the legacy-linked phone is the LID STOP.
	stops, _, err := st.BlastLatestStopTimes(ctx, "tnt_b", []string{legacyPhone})
	require.NoError(t, err)
	require.Equal(t, int64(1000), stops[legacyPhone].Unix(),
		"unproven candidate still binds suppression fail-closed")
	// Re-proven by an evidenced pair: resolves as before, STOP
	// row itself untouched.
	require.NoError(t, st.LinkBlastLID(ctx, "tnt_b", legacyPhone, legacyLID))
	resolved, err = st.BlastPhoneForLID(ctx, "tnt_b", legacyLID)
	require.NoError(t, err)
	require.Equal(t, legacyPhone, resolved, "re-proven legacy link resolves")
	unresolved, err = st.BlastUnresolvedLIDOptOut(ctx, "tnt_b", "", "dev-1")
	require.NoError(t, err)
	require.False(t, unresolved, "re-proven link lifts the device pause")
	row, err := st.GetBlastOptOut(ctx, "tnt_b", "lid:"+legacyLID)
	require.NoError(t, err)
	require.Equal(t, int64(1000), row.CreatedAt.Unix(), "STOP never dropped by provenance policy")

	// Legacy cached pair (pair_evidence=0, pre-027 unknown
	// provenance): not evidence until re-proven — round 15: it
	// is a precautionary candidate, so suppression expansion
	// includes it fail-closed while resolution does not.
	legacyPhone2, legacyLID2 := "966500000004", "555001004"
	seed(`INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, sender_jid, content,
		 timestamp, timestamp_ms, cached_at, updated_at, tenant_id, is_from_me, pair_evidence)
		VALUES ('', 'dev-1', ?, 'legacy-pair', 9101, ?, 'hi', '', 1000, 1, 1, 'tnt_x', 0, 0)`,
		legacyLID2+"@lid", legacyPhone2+"@s.whatsapp.net")
	keys, err := st.BlastIdentityKeys(ctx, "tnt_x", legacyPhone2, "")
	require.NoError(t, err)
	require.Contains(t, keys, "lid:"+legacyLID2,
		"unknown-provenance cached pair expands suppression fail-closed")
	resolved, err = st.BlastPhoneForLID(ctx, "tnt_x", legacyLID2)
	require.NoError(t, err)
	require.Equal(t, "", resolved,
		"unknown-provenance cached pair never resolves identity")
	// A new consistent incoming copy re-proves it.
	_, err = st.UpsertCachedMessages(ctx, "tnt_x", []store.CachedMessage{{
		DeviceID: "dev-1", ChatJID: legacyLID2 + "@lid", ID: "legacy-pair-2",
		SenderJID: legacyLID2 + "@lid", SenderAltJID: legacyPhone2 + "@s.whatsapp.net",
		Content: "hi again", TimestampMs: 2000,
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	resolved, err = st.BlastPhoneForLID(ctx, "tnt_x", legacyLID2)
	require.NoError(t, err)
	require.Equal(t, legacyPhone2, resolved, "consistent incoming copy re-proves the pair")
}
