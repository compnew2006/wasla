package service

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 16 (Instinct on #283), blocker 3 (most important): a
// pre-027 STOP file record keyed by PHONE for a STOP that
// originated from a LID (the old writer could do this). Restore
// must preserve origin, scope and instant in both forms: the
// device check finds the unresolved LID before the file drains
// and after, the phone form is not proven identity for consent
// comparison (a newer opt-in does not lift), and only a real
// re-proof resolves and lifts. The LID-keyed form is covered by
// round 15; this is its phone-keyed twin.
func TestBlastRound16Pre027PhoneKeyedStopRestore(t *testing.T) {
	ctx := context.Background()
	st, tenantID, dir := round6Store(t)
	path := filepath.Join(dir, blastStopOutboxFileName)
	phone, lid := "966500000001", "555001001"
	deviceID := "1111111111@s.whatsapp.net"
	stoppedAt := time.Now().UTC().Add(-2 * time.Hour).Unix()

	// Pre-027 record: PHONE key, LID pair asserted,
	// link_evidence set, no version stamp.
	line := `{"tenant_id":"` + tenantID + `","key":"` + phone + `","phone":"` + phone +
		`","lid":"` + lid + `","keyword":"stop","fingerprint":"fp-r16-legacy-phonekey","link_evidence":true,` +
		`"device_id":"` + deviceID + `","stopped_at_unix":` +
		strconv.FormatInt(stoppedAt, 10) + `}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(line), 0o600))

	// Newer consent on the phone form.
	_, err := st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, ?, ?)`,
		tenantID, phone, stoppedAt+3600, stoppedAt+3600, stoppedAt+3600)
	require.NoError(t, err)

	// Before replay: device check finds the unresolved LID
	// despite the phone key; consent does not lift; identity
	// unresolved.
	unresolved, err := blastFileUnresolvedLID(ctx, st, tenantID, "", deviceID)
	require.NoError(t, err)
	require.True(t, unresolved,
		"phone-keyed pre-027 STOP still pauses its device before drain")
	optedOut, err := blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, optedOut,
		"phone form of an unproven pair is not proven identity: newer consent does not lift")
	resolved, err := st.BlastPhoneForLID(ctx, tenantID, lid)
	require.NoError(t, err)
	require.Equal(t, "", resolved, "identity unresolved before drain")

	// Replay drains: BOTH forms preserved with scope+instant.
	applied, unresolvedCount, err := replayBlastStopOutboxFileStatus(ctx, st)
	require.NoError(t, err)
	require.Equal(t, 1, applied)
	require.Zero(t, unresolvedCount)
	_, statErr := os.Stat(path)
	require.True(t, os.IsNotExist(statErr), "outbox drained")

	lidRow, err := st.GetBlastOptOut(ctx, tenantID, "lid:"+lid)
	require.NoError(t, err, "LID-form STOP row restored (origin preserved)")
	require.Equal(t, stoppedAt, lidRow.CreatedAt.Unix(), "original instant preserved (LID form)")
	require.Equal(t, deviceID, lidRow.DeviceID, "device scope preserved (LID form)")
	phoneRow, err := st.GetBlastOptOut(ctx, tenantID, phone)
	require.NoError(t, err, "phone-form STOP row restored (scope preserved)")
	require.Equal(t, stoppedAt, phoneRow.CreatedAt.Unix(), "original instant preserved (phone form)")
	require.Equal(t, deviceID, phoneRow.DeviceID, "device scope preserved (phone form)")

	// After drain: pause stands, consent still does not lift,
	// identity still unresolved.
	pause, err := st.BlastUnresolvedLIDOptOut(ctx, tenantID, "", deviceID)
	require.NoError(t, err)
	require.True(t, pause, "device pause stands after drain")
	optedOut, err = blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, optedOut, "newer consent does not lift after drain, before re-proof")
	resolved, err = st.BlastPhoneForLID(ctx, tenantID, lid)
	require.NoError(t, err)
	require.Equal(t, "", resolved, "identity unresolved after drain")

	// Real re-proof: identity resolves, pause lifts, and the
	// newer consent now lifts the STOP.
	require.NoError(t, st.LinkBlastLID(ctx, tenantID, phone, lid))
	resolved, err = st.BlastPhoneForLID(ctx, tenantID, lid)
	require.NoError(t, err)
	require.Equal(t, phone, resolved, "re-proven pair resolves")
	pause, err = st.BlastUnresolvedLIDOptOut(ctx, tenantID, "", deviceID)
	require.NoError(t, err)
	require.False(t, pause, "device pause lifts after re-proof")
	optedOut, err = blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, optedOut, "newer consent lifts once identity is proven")
}

// Round 16, blocker 1 (form agreement): the STOP parser and
// the cache pair-evidence verdict accept exactly the same
// identity forms. Every form pair below is evidence in the
// cache (pair_evidence=1) AND a linked STOP intent in the
// parser, with the same canonical phone/LID.
func TestBlastRound16StopParserCacheFormAgreement(t *testing.T) {
	ctx := context.Background()
	phone, lid := "966500000001", "555001001"
	cases := []struct {
		name              string
		chat, sender, alt string
		wantKey           string
	}{
		{"lid chat, lid: sender, bare phone alt", lid + "@lid", "lid:" + lid, phone, phone},
		{"bare phone chat, lid: sender", phone, "lid:" + lid, "", phone},
		{"AD phone chat, AD lid alt", "+" + phone + ":3@s.whatsapp.net", phone + "@s.whatsapp.net", lid + ":4@lid", phone},
		{"00 phone chat, lid chat-form sender", "00" + phone + "@s.whatsapp.net", lid + "@lid", "", phone},
		{"lid chat only", lid + "@lid", lid + "@lid", "", "lid:" + lid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, tenantID, _ := round6Store(t)
			msg := &store.CachedMessage{
				ChatJID: tc.chat, SenderJID: tc.sender, Content: "stop",
				TimestampMs: time.Now().UnixMilli(),
			}
			intent, ok := blastStopFromMessage(ctx, st, tenantID, msg, tc.alt, nil)
			require.True(t, ok, "STOP parser accepts the form")
			require.Equal(t, tc.wantKey, intent.Key)
			if tc.wantKey == phone {
				require.Equal(t, phone, intent.Phone)
				require.Equal(t, lid, intent.LID)
				require.True(t, intent.LinkEvidence, "parser sees the evidenced pair")
			}
			// Same event through the cache funnel.
			stored, err := st.UpsertCachedMessages(ctx, tenantID, []store.CachedMessage{{
				DeviceID: "dev-1", ChatJID: tc.chat, ID: "r16-form",
				SenderJID: tc.sender, SenderAltJID: tc.alt,
				Content: "stop", TimestampMs: time.Now().UnixMilli(),
			}}, store.UpsertCachedOptions{})
			require.NoError(t, err)
			if tc.wantKey == phone {
				require.Equal(t, int64(1), stored[0].PairEvidence,
					"cache verdict agrees: proven pair")
				resolved, err := st.BlastPhoneForLID(ctx, tenantID, lid)
				require.NoError(t, err)
				require.Equal(t, phone, resolved, "cache pair resolves the same identity")
			} else {
				require.NotEqual(t, int64(1), stored[0].PairEvidence,
					"cache verdict agrees: no pair, no proof")
			}
		})
	}
}
