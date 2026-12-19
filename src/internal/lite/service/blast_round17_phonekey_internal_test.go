package service

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Round 17 follow-up (Instinct on #285/#286): a STOP keyed by
// PHONE for an evidenced pair (the normal ingest form) must not
// lose the device pause when the file drains while identity is
// ambiguous. Restore writes BOTH forms when a competing link
// stands at replay, and the DB device check finds the
// phone-form STOP under ambiguity whenever the competing link
// was learned — file and DB resolution agree. Fake data only.
func TestBlastRound17PhoneKeyedTrustedStopPauseSurvivesDrain(t *testing.T) {
	writeEntry := func(t *testing.T, dir, tenantID, phone, lid, deviceID string, stoppedAt int64) string {
		t.Helper()
		path := filepath.Join(dir, blastStopOutboxFileName)
		line := `{"tenant_id":"` + tenantID + `","key":"` + phone + `","phone":"` + phone +
			`","lid":"` + lid + `","keyword":"stop","fingerprint":"fp-r17-phonekey","link_evidence":true,` +
			`"link_evidence_version":1,"device_id":"` + deviceID + `","stopped_at_unix":` +
			strconv.FormatInt(stoppedAt, 10) + `}` + "\n"
		require.NoError(t, os.WriteFile(path, []byte(line), 0o600))
		return path
	}
	t.Run("competing link stands before drain", func(t *testing.T) {
		ctx := context.Background()
		st, tenantID, dir := round6Store(t)
		phone, lid := "966500000001", "555001001"
		deviceID := "1111111111@s.whatsapp.net"
		stoppedAt := time.Now().UTC().Add(-2 * time.Hour).Unix()
		path := writeEntry(t, dir, tenantID, phone, lid, deviceID, stoppedAt)
		_, err := st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, ?, ?)`,
			tenantID, phone, stoppedAt+3600, stoppedAt+3600, stoppedAt+3600)
		require.NoError(t, err)
		// Competing phone for the same LID, learned after the
		// file was written, before drain.
		require.NoError(t, st.LinkBlastLID(ctx, tenantID, "966500000099", lid))

		filePause, err := blastFileUnresolvedLID(ctx, st, tenantID, "", deviceID)
		require.NoError(t, err)
		require.True(t, filePause, "file path pauses under ambiguity (phone-keyed)")

		applied, unresolvedCount, err := replayBlastStopOutboxFileStatus(ctx, st)
		require.NoError(t, err)
		require.Equal(t, 1, applied)
		require.Zero(t, unresolvedCount)
		_, statErr := os.Stat(path)
		require.True(t, os.IsNotExist(statErr), "outbox drained")

		// BOTH forms restored with scope + instant.
		for _, key := range []string{phone, "lid:" + lid} {
			row, err := st.GetBlastOptOut(ctx, tenantID, key)
			require.NoError(t, err, "row restored for %s", key)
			require.Equal(t, stoppedAt, row.CreatedAt.Unix(), "instant preserved for %s", key)
			require.Equal(t, deviceID, row.DeviceID, "scope preserved for %s", key)
		}
		pause, err := st.BlastUnresolvedLIDOptOut(ctx, tenantID, "", deviceID)
		require.NoError(t, err)
		require.True(t, pause, "device pause does NOT vanish after drain")
		optedOut, err := blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
		require.NoError(t, err)
		require.True(t, optedOut, "newer consent does not lift under ambiguity")
		resolved, err := st.BlastPhoneForLID(ctx, tenantID, lid)
		require.NoError(t, err)
		require.Equal(t, "", resolved, "identity unresolved")
	})

	t.Run("competing link learned after drain", func(t *testing.T) {
		ctx := context.Background()
		st, tenantID, dir := round6Store(t)
		phone, lid := "966500000001", "555001001"
		deviceID := "1111111111@s.whatsapp.net"
		stoppedAt := time.Now().UTC().Add(-2 * time.Hour).Unix()
		writeEntry(t, dir, tenantID, phone, lid, deviceID, stoppedAt)

		applied, unresolvedCount, err := replayBlastStopOutboxFileStatus(ctx, st)
		require.NoError(t, err)
		require.Equal(t, 1, applied)
		require.Zero(t, unresolvedCount)
		pause, err := st.BlastUnresolvedLIDOptOut(ctx, tenantID, "", deviceID)
		require.NoError(t, err)
		require.False(t, pause, "unambiguous evidenced pair: recipient-scoped, no pause")

		// Ambiguity arrives after the drain: the phone-form STOP
		// row must now pause the device (DB check finds it).
		require.NoError(t, st.LinkBlastLID(ctx, tenantID, phone, "555001099"))
		pause, err = st.BlastUnresolvedLIDOptOut(ctx, tenantID, "", deviceID)
		require.NoError(t, err)
		require.True(t, pause,
			"phone-form STOP pauses device once identity becomes ambiguous")
	})
}
