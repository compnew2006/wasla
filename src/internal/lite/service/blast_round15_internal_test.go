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

// Round 15 (Instinct on #282), blocker 3: restoring a pre-027
// STOP file record whose link_evidence flag has unverified
// provenance (no link_evidence_version stamp) preserves the
// STOP, its scope (both forms bind suppression) and its
// original instant — but never upgrades the pair into a trusted
// link: it does not resolve identity, does not lift the
// unresolved-LID pause, and a newer opt-in on the candidate
// phone does not lift the STOP, before or after replay drains
// the file. Re-proof by a new evidenced event is the only way
// the pair becomes trusted. Fake data only; gate locked.
func TestBlastRound15Pre027StopFileRestoreKeepsPairUnproven(t *testing.T) {
	ctx := context.Background()
	st, tenantID, dir := round6Store(t)
	path := filepath.Join(dir, blastStopOutboxFileName)
	phone, lid := "966500000001", "555001001"
	deviceID := "1111111111@s.whatsapp.net"
	stoppedAt := time.Now().UTC().Add(-2 * time.Hour).Unix()

	// Pre-027 record: link_evidence asserted, no version stamp.
	line := `{"tenant_id":"` + tenantID + `","key":"lid:` + lid + `","phone":"` + phone +
		`","keyword":"stop","fingerprint":"fp-r15-legacy","link_evidence":true,` +
		`"device_id":"` + deviceID + `","stopped_at_unix":` +
		strconv.FormatInt(stoppedAt, 10) + `}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(line), 0o600))

	// Newer consent on the candidate phone.
	_, err := st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, ?, ?)`,
		tenantID, phone, stoppedAt+3600, stoppedAt+3600, stoppedAt+3600)
	require.NoError(t, err)

	// Before replay: STOP binds the phone form (scope kept),
	// consent does not lift it, identity is not resolved, and
	// the unresolved-LID pause stands for the device.
	optedOut, err := blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, optedOut,
		"pre-027 file STOP binds candidate phone; newer consent does not lift it")
	resolved, err := st.BlastPhoneForLID(ctx, tenantID, lid)
	require.NoError(t, err)
	require.Equal(t, "", resolved, "legacy file pair never resolves identity")
	unresolved, err := blastFileUnresolvedLID(ctx, st, tenantID, "", deviceID)
	require.NoError(t, err)
	require.True(t, unresolved, "legacy file pair does not lift the unresolved-LID pause")

	// Replay drains the file: STOP, scope and instant preserved
	// in the DB; the learned link is an unproven candidate.
	applied, unresolvedCount, err := replayBlastStopOutboxFileStatus(ctx, st)
	require.NoError(t, err)
	require.Equal(t, 1, applied)
	require.Zero(t, unresolvedCount)
	_, statErr := os.Stat(path)
	require.True(t, os.IsNotExist(statErr), "outbox drained")

	row, err := st.GetBlastOptOut(ctx, tenantID, "lid:"+lid)
	require.NoError(t, err)
	require.Equal(t, stoppedAt, row.CreatedAt.Unix(),
		"STOP instant preserved across restore")
	require.Equal(t, deviceID, row.DeviceID, "STOP device scope preserved")

	optedOut, err = blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, optedOut,
		"after drain, candidate scope still binds and consent still does not lift")
	resolved, err = st.BlastPhoneForLID(ctx, tenantID, lid)
	require.NoError(t, err)
	require.Equal(t, "", resolved, "restored pair stays unproven after drain")
	pause, err := st.BlastUnresolvedLIDOptOut(ctx, tenantID, "", deviceID)
	require.NoError(t, err)
	require.True(t, pause, "unresolved-LID pause stands until re-proof")

	// Re-proof by a new evidenced event: identity resolves and
	// the newer consent lifts the STOP.
	require.NoError(t, st.LinkBlastLID(ctx, tenantID, phone, lid))
	resolved, err = st.BlastPhoneForLID(ctx, tenantID, lid)
	require.NoError(t, err)
	require.Equal(t, phone, resolved, "re-proven pair resolves")
	optedOut, err = blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, optedOut, "newer consent lifts once identity is proven")
}
