package service

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 13 (Instinct on #275, blocker 1): the final STOP check
// must be atomic with the SQLite commit. A production STOP file
// append arriving in the pre-commit window (after the send
// disposition was computed, at the verify point) must be refused
// with ErrBlastSnapshotChanged and the FIRST transaction must
// leave nothing behind — no send-intent, no quota reservation,
// no pacing schedule — proven by reading the durable state
// after that first attempt returns, before any retry. The retry
// on fresh state then terminalizes skipped_optout. This is
// independent evidence of the first rollback, not just the
// final outcome (which the pre-send recheck could also produce).
func TestBlastRound13StopInPreCommitWindowRollsBackFirstTx(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.OpenLiteDB(filepath.Join(dir, "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })

	plan, err := st.CreatePlan(ctx, &store.Plan{Name: "r13-plan",
		BlastEnabled: true, BlastDailyCapPerDevice: 10, BlastDailyCapTenant: 20,
		BlastMaxRecipientsPerCampaign: 5})
	require.NoError(t, err)
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "R13 Co", PlanID: plan.ID})
	require.NoError(t, err)
	admin, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "r13-super", PasswordHash: "x", IsActive: true})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, "dev-1", tenant.ID, ""))

	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	phone := "966500000001"
	campaign := &store.BlastCampaign{
		TenantID: tenant.ID, DeviceID: "dev-1", Name: "Promo", Template: "Hi",
		Status: "running", IntervalSeconds: 60, NextSendAt: &now,
		CreatedBy: admin.ID, IdempotencyKey: "r13-k1", ContentHash: "h",
		TotalCount: 1,
	}
	recipient := &store.BlastRecipient{
		Phone: phone, JID: phone + "@s.whatsapp.net",
		VariablesJSON: "{}", OptInSource: "signup-form",
		OptInAt: now.Add(-24 * time.Hour), Status: "pending",
	}
	require.NoError(t, st.CreateBlastCampaign(ctx, admin.ID, campaign,
		[]*store.BlastRecipient{recipient}, nil, nil))
	claimed, err := st.ClaimNextBlastRecipient(ctx, tenant.ID, campaign.ID, "worker-1", now)
	require.NoError(t, err)

	// Engine-identical decision inputs: snapshot generation +
	// STOP file fingerprint read before the decision.
	gen, inFlight := blastStopSnapshotState()
	require.Zero(t, inFlight)
	fingerprint, err := blastStopOutboxFingerprint(st)
	require.NoError(t, err)

	decide := func(fileStopAt time.Time) (*store.BlastSendDecision, error) {
		g := gen
		return st.DecideBlastSend(ctx, store.BlastSendDecisionParams{
			Recipient: claimed, Now: now, Lease: 5 * time.Minute,
			UsageDate: "2026-12-19", DeviceCap: 10, TenantCap: 20,
			HardDeviceCap: 500, HardTenantCap: 2000,
			NextPacingAt: now.Add(time.Minute), NextUsageDayAt: now.Add(24 * time.Hour),
			GateOpen: true, FileStopAt: fileStopAt,
			ExpectedSnapshotGeneration: &g,
			CommitGuard: func() (func(), error) {
				blastStopOutboxMu.Lock()
				return blastStopOutboxMu.Unlock, nil
			},
			SnapshotVerify: func() error {
				fp, verr := blastStopOutboxFingerprintLocked(st)
				if verr != nil {
					return verr
				}
				if fp != fingerprint {
					return store.ErrBlastSnapshotChanged
				}
				return nil
			},
		})
	}

	// At the verify point (disposition computed, commit not yet
	// done) a production STOP append arrives on another
	// goroutine: it registers in-flight, then waits on the
	// commit guard. The hook returns only once registration is
	// visible, so the verify deterministically observes it.
	appendDone := make(chan error, 1)
	launched := false
	store.SetBlastDecideBeforeCommitHookForTest(func() {
		if launched {
			return
		}
		launched = true
		go func() {
			appendDone <- appendBlastStopOutbox(st, blastStopOutboxEntry{
				TenantID: tenant.ID, Key: phone, Keyword: "stop",
				Fingerprint: "fp-r13-precommit", DeviceID: "dev-1",
				Phone: phone, StoppedAtUnix: now.Add(-time.Minute).Unix(),
			})
		}()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, n := blastStopSnapshotState(); n > 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Error("STOP append never registered in-flight")
				return
			}
			time.Sleep(time.Millisecond)
		}
	})
	defer store.SetBlastDecideBeforeCommitHookForTest(nil)

	decision, err := decide(time.Time{})
	require.True(t, launched, "STOP arrived inside the pre-commit window")
	require.ErrorIs(t, err, store.ErrBlastSnapshotChanged,
		"first attempt refused explicitly, not silently accepted")
	require.Nil(t, decision)

	// The append completes once the guard is released.
	require.NoError(t, <-appendDone)

	// Independent proof the FIRST transaction rolled back: read
	// durable state now, before any retry decision.
	recipients, _, err := st.ListBlastRecipients(ctx, tenant.ID, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Len(t, recipients, 1)
	require.Equal(t, "sending", recipients[0].Status,
		"still claimed: no skip/pause/send disposition persisted")
	require.Equal(t, "", recipients[0].SendOutcome,
		"no send-intent left by the refused attempt")
	usage, total, err := st.BlastUsageForDate(ctx, tenant.ID, "2026-12-19")
	require.NoError(t, err)
	require.Zero(t, total, "no quota reservation left by the refused attempt")
	require.Empty(t, usage)
	stored, err := st.GetBlastCampaign(ctx, tenant.ID, campaign.ID)
	require.NoError(t, err)
	require.Equal(t, "running", stored.Status)
	require.NotNil(t, stored.NextSendAt)
	require.True(t, stored.NextSendAt.Equal(now),
		"pacing schedule unchanged: NextPacingAt was not persisted")

	// Retry on fresh state (new generation + fingerprint + the
	// file STOP now visible): terminalizes skipped_optout.
	gen, inFlight = blastStopSnapshotState()
	require.Zero(t, inFlight)
	fingerprint, err = blastStopOutboxFingerprint(st)
	require.NoError(t, err)
	fileVerdict, fileUnresolved, err := blastFileSuppressionState(ctx, st,
		tenant.ID, phone, phone+"@s.whatsapp.net", "", "dev-1")
	require.NoError(t, err)
	require.False(t, fileUnresolved)
	require.False(t, fileVerdict.liftableAt.IsZero(), "retry reads the STOP that landed pre-commit")
	decision, err = decide(fileVerdict.liftableAt)
	require.NoError(t, err)
	require.Equal(t, "skipped_optout", decision.Outcome)
}
