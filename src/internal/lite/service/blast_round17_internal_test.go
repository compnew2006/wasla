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

// Round 17 (Instinct on #284), defect 1: the file-side device
// check skipped a current-version evidenced pair without
// re-checking uniqueness in both directions, so a competing link
// learned after the STOP file was written made file resolution
// disagree with DB resolution. The file check now applies the
// same rule (proven + unique both ways) against current DB
// state: a competing link keeps the device pause and makes the
// STOP unliftable by consent, in the file path exactly as in
// the DB path after drain. Fake data only; gate locked.
func TestBlastRound17CompetingLinkAfterFileWrite(t *testing.T) {
	cases := []struct {
		name    string
		compete func(t *testing.T, ctx context.Context, st interface {
			LinkBlastLID(context.Context, string, string, string) error
		}, tenantID, phone, lid string)
	}{
		{"another phone for the same LID", func(t *testing.T, ctx context.Context, st interface {
			LinkBlastLID(context.Context, string, string, string) error
		}, tenantID, phone, lid string) {
			require.NoError(t, st.LinkBlastLID(ctx, tenantID, "966500000099", lid))
		}},
		{"another LID for the same phone", func(t *testing.T, ctx context.Context, st interface {
			LinkBlastLID(context.Context, string, string, string) error
		}, tenantID, phone, lid string) {
			require.NoError(t, st.LinkBlastLID(ctx, tenantID, phone, "555001099"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st, tenantID, dir := round6Store(t)
			path := filepath.Join(dir, blastStopOutboxFileName)
			phone, lid := "966500000001", "555001001"
			deviceID := "1111111111@s.whatsapp.net"
			stoppedAt := time.Now().UTC().Add(-2 * time.Hour).Unix()

			// Current-version evidenced pair in the file outbox.
			line := `{"tenant_id":"` + tenantID + `","key":"lid:` + lid + `","phone":"` + phone +
				`","lid":"` + lid + `","keyword":"stop","fingerprint":"fp-r17-trusted","link_evidence":true,` +
				`"link_evidence_version":1,"device_id":"` + deviceID + `","stopped_at_unix":` +
				strconv.FormatInt(stoppedAt, 10) + `}` + "\n"
			require.NoError(t, os.WriteFile(path, []byte(line), 0o600))

			// Newer consent on the phone form.
			_, err := st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, ?, ?)`,
				tenantID, phone, stoppedAt+3600, stoppedAt+3600, stoppedAt+3600)
			require.NoError(t, err)

			// Before any competing link: pair resolves from the
			// file evidence alone — no device pause, and the
			// newer consent lifts the liftable STOP.
			unresolved, err := blastFileUnresolvedLID(ctx, st, tenantID, "", deviceID)
			require.NoError(t, err)
			require.False(t, unresolved, "unambiguous evidenced pair is recipient-scoped")
			optedOut, err := blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
			require.NoError(t, err)
			require.False(t, optedOut, "newer consent lifts the unambiguous evidenced STOP")

			// A competing link appears AFTER the file was written.
			tc.compete(t, ctx, st, tenantID, phone, lid)

			// File resolution now agrees with the DB rule:
			// identity ambiguous, device pause stands, consent
			// no longer lifts.
			unresolved, err = blastFileUnresolvedLID(ctx, st, tenantID, "", deviceID)
			require.NoError(t, err)
			require.True(t, unresolved,
				"competing link after file write keeps the device pause in the file path")
			optedOut, err = blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
			require.NoError(t, err)
			require.True(t, optedOut,
				"ambiguous identity: consent on a candidate form does not lift the file STOP")
			resolved, err := st.BlastPhoneForLID(ctx, tenantID, lid)
			require.NoError(t, err)
			require.NotEqual(t, phone, resolved,
				"DB never resolves the LID to the file pair's phone under competition")

			// After drain the DB path gives the same verdict —
			// file and DB resolution never disagreed.
			applied, unresolvedCount, err := replayBlastStopOutboxFileStatus(ctx, st)
			require.NoError(t, err)
			require.Equal(t, 1, applied)
			require.Zero(t, unresolvedCount)
			pause, err := st.BlastUnresolvedLIDOptOut(ctx, tenantID, "", deviceID)
			require.NoError(t, err)
			require.True(t, pause, "device pause stands after drain, same as file path")
			optedOut, err = blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
			require.NoError(t, err)
			require.True(t, optedOut, "STOP still binds after drain; consent does not lift")
			resolved, err = st.BlastPhoneForLID(ctx, tenantID, lid)
			require.NoError(t, err)
			require.Equal(t, "", resolved,
				"after drain both pairs are in the DB: resolution ambiguous, agrees with file path")
		})
	}
}

// Round 17 sanity: the same pair proven in the DB (no competitor)
// keeps resolving from the file — the uniqueness re-check does
// not pause a genuinely unambiguous evidenced pair.
func TestBlastRound17SamePairInDBStillResolves(t *testing.T) {
	ctx := context.Background()
	st, tenantID, dir := round6Store(t)
	path := filepath.Join(dir, blastStopOutboxFileName)
	phone, lid := "966500000001", "555001001"
	deviceID := "1111111111@s.whatsapp.net"
	stoppedAt := time.Now().UTC().Add(-2 * time.Hour).Unix()
	line := `{"tenant_id":"` + tenantID + `","key":"lid:` + lid + `","phone":"` + phone +
		`","lid":"` + lid + `","keyword":"stop","fingerprint":"fp-r17-same","link_evidence":true,` +
		`"link_evidence_version":1,"device_id":"` + deviceID + `","stopped_at_unix":` +
		strconv.FormatInt(stoppedAt, 10) + `}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(line), 0o600))
	require.NoError(t, st.LinkBlastLID(ctx, tenantID, phone, lid))

	unresolved, err := blastFileUnresolvedLID(ctx, st, tenantID, "", deviceID)
	require.NoError(t, err)
	require.False(t, unresolved, "same proven pair in DB: no competitor, no pause")
}
