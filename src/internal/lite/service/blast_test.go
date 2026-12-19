package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Restricted-Blast service + engine tests. The sender is a fake
// with SendService-style idempotency (same key replays the same
// message id without a second unique send); nothing sends for real.

type fakeBlastSender struct {
	mu     sync.Mutex
	calls  []string // idempotency keys, in order
	unique map[string]string
	err    error
}

func newFakeBlastSender() *fakeBlastSender {
	return &fakeBlastSender{unique: map[string]string{}}
}

func (f *fakeBlastSender) SendBlastText(_ context.Context, _, _, _, _, key string) (service.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, key)
	if f.err != nil {
		return service.SendResult{}, f.err
	}
	if id, ok := f.unique[key]; ok {
		return service.SendResult{MessageID: id, Status: "sent", IdempotencyKey: key}, nil
	}
	id := fmt.Sprintf("mid-%d", len(f.unique)+1)
	f.unique[key] = id
	return service.SendResult{MessageID: id, Status: "sent", IdempotencyKey: key}, nil
}

func (f *fakeBlastSender) uniqueSends() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.unique)
}

type blastEnv struct {
	*inboxEnv
	svc       *service.BlastService
	sender    *fakeBlastSender
	now       time.Time
	actorA    *store.SessionUser
	actorB    *store.SessionUser
	superUser *store.User
}

func newBlastEnv(t *testing.T) *blastEnv {
	t.Helper()
	// Tests open the activation gate explicitly; production
	// default is locked (LITE_BLAST_FEATURE_GATE unset).
	t.Setenv(service.BlastFeatureGateEnv, "open")
	ienv := newInboxEnv(t)
	env := &blastEnv{inboxEnv: ienv, sender: newFakeBlastSender(),
		now: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
	env.svc = service.NewBlastService(ienv.st, ienv.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }))
	// Blast authority is the platform super-admin only (round 2);
	// ctxA/ctxB carry the explicit target tenant, as the admin
	// handler sets from tenant_id. actorB is the same platform
	// authority acting on tenant B (cross-tenant scoping checks).
	superUser, err := ienv.st.CreateSuperAdmin(context.Background(), &store.User{
		Username: "blast-super", DisplayName: "Blast Super",
		PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	env.superUser = superUser
	env.actorA = mustSessionUser(t, ienv.st, superUser)
	env.actorB = env.actorA
	return env
}

// enableBlast turns Blast on for tenant A's plan with the given caps.
func (e *blastEnv) enableBlast(t *testing.T, deviceCap, tenantCap, campaignCap int) {
	t.Helper()
	ctx := context.Background()
	plans := service.NewPlanService(e.st)
	plan, err := plans.GetPlan(ctx, e.tenantA.PlanID)
	require.NoError(t, err)
	plan.BlastEnabled = true
	plan.BlastDailyCapPerDevice = deviceCap
	plan.BlastDailyCapTenant = tenantCap
	plan.BlastMaxRecipientsPerCampaign = campaignCap
	_, err = plans.UpdatePlan(ctx, plan.ID, plan)
	require.NoError(t, err)
}

func blastCSV(rows ...string) string {
	return "phone,opt_in_source,opt_in_at,name\n" + strings.Join(rows, "\n") + "\n"
}

func blastRowFor(phone, name string) string {
	return fmt.Sprintf("%s,signup-form,2026-01-01,%s", phone, name)
}

// withPreview previews the input's draft (tenant A, actorA) and
// stamps the server preview token creation requires (round 3).
func (e *blastEnv) withPreview(t *testing.T, in service.BlastCampaignInput) service.BlastCampaignInput {
	t.Helper()
	preview, err := e.svc.PreviewDraft(e.ctxA, e.actorA, service.BlastPreviewInput{
		DeviceID: in.DeviceID, ConnectionID: in.ConnectionID,
		Template: in.Template, CSVText: in.CSVText,
		ScheduledAt: in.ScheduledAt, IntervalSeconds: in.IntervalSeconds,
	})
	require.NoError(t, err)
	in.PreviewToken = preview.PreviewToken
	return in
}

func (e *blastEnv) create(t *testing.T, key, csvText string) *store.BlastCampaign {
	t.Helper()
	campaign, created, err := e.svc.CreateCampaign(e.ctxA, e.actorA, e.withPreview(t, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: key,
	}))
	require.NoError(t, err)
	require.True(t, created)
	return campaign
}

func TestBlastPlanValidation(t *testing.T) {
	t.Setenv(service.BlastFeatureGateEnv, "open")
	st := openTestStore(t)
	ctx := context.Background()
	plans := service.NewPlanService(st)

	// Enabled with a zero cap is refused (cap 0 = forbidden).
	_, err := plans.CreatePlan(ctx, &store.Plan{Name: "b1", BlastEnabled: true,
		BlastDailyCapPerDevice: 10, BlastDailyCapTenant: 20})
	require.Error(t, err)
	// Hard ceilings.
	_, err = plans.CreatePlan(ctx, &store.Plan{Name: "b2", BlastEnabled: true,
		BlastDailyCapPerDevice: 501, BlastDailyCapTenant: 2000, BlastMaxRecipientsPerCampaign: 500})
	require.Error(t, err)
	_, err = plans.CreatePlan(ctx, &store.Plan{Name: "b3", BlastEnabled: true,
		BlastDailyCapPerDevice: 500, BlastDailyCapTenant: 2001, BlastMaxRecipientsPerCampaign: 500})
	require.Error(t, err)
	_, err = plans.CreatePlan(ctx, &store.Plan{Name: "b4", BlastEnabled: true,
		BlastDailyCapPerDevice: 500, BlastDailyCapTenant: 2000, BlastMaxRecipientsPerCampaign: 501})
	require.Error(t, err)
	// Negative and inconsistent caps.
	_, err = plans.CreatePlan(ctx, &store.Plan{Name: "b5", BlastDailyCapPerDevice: -1})
	require.Error(t, err)
	_, err = plans.CreatePlan(ctx, &store.Plan{Name: "b6", BlastEnabled: true,
		BlastDailyCapPerDevice: 100, BlastDailyCapTenant: 50, BlastMaxRecipientsPerCampaign: 10})
	require.Error(t, err)
	_, err = plans.CreatePlan(ctx, &store.Plan{Name: "b7", BlastEnabled: true,
		BlastDailyCapPerDevice: 10, BlastDailyCapTenant: 50, BlastMaxRecipientsPerCampaign: 100})
	require.Error(t, err)
	// A valid enabled plan and a default (closed) plan both store.
	enabled, err := plans.CreatePlan(ctx, &store.Plan{Name: "b8", BlastEnabled: true,
		BlastDailyCapPerDevice: 100, BlastDailyCapTenant: 300, BlastMaxRecipientsPerCampaign: 200})
	require.NoError(t, err)
	require.True(t, enabled.BlastEnabled)
	closed, err := plans.CreatePlan(ctx, &store.Plan{Name: "b9"})
	require.NoError(t, err)
	require.False(t, closed.BlastEnabled)
	require.Zero(t, closed.BlastDailyCapPerDevice)
	require.Zero(t, closed.BlastDailyCapTenant)
	require.Zero(t, closed.BlastMaxRecipientsPerCampaign)
}

func TestBlastPreviewExclusions(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 2) // campaign cap 2
	ctx := context.Background()
	// One opt-out and one blocked chat pre-exist.
	_, _, err := env.svc.AddOptOut(env.ctxA, env.actorA, "+966500000003", "asked")
	require.NoError(t, err)
	_, err = env.st.SetChatBlockedState(ctx, env.tenantA.ID, "", inboxDevA,
		"966500000004@s.whatsapp.net", true, env.now.UnixMilli())
	require.NoError(t, err)

	csvText := blastCSV(
		blastRowFor("+966 500-000-001", "Ali"), // valid 1
		blastRowFor("00966500000002", "Sara"),  // valid 2
		blastRowFor("966500000001", "Dup"),     // duplicate
		blastRowFor("123", "Short"),            // invalid_phone
		"966500000005,,2026-01-01,NoSource",    // missing_opt_in
		"966500000006,form,2999-01-01,Future",  // missing_opt_in (future)
		blastRowFor("966500000003", "Out"),     // opted_out
		blastRowFor("966500000004", "Blocked"), // blocked
		"966500000007,form,2026-01-01,",        // missing_variable (empty name)
		blastRowFor("966500000008", "OverCap"), // over_campaign_cap
	)
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", csvText)
	require.NoError(t, err)
	require.True(t, preview.Enabled)
	require.Equal(t, 10, preview.TotalRows)
	require.Equal(t, 2, preview.ValidCount)
	require.Equal(t, 8, preview.ExcludedCount)
	reasons := map[int]string{}
	for _, ex := range preview.Excluded {
		reasons[ex.Row] = ex.Reason
	}
	require.Equal(t, map[int]string{
		4: "duplicate", 5: "invalid_phone", 6: "missing_opt_in",
		7: "missing_opt_in", 8: "opted_out", 9: "blocked",
		10: "missing_variable", 11: "over_campaign_cap",
	}, reasons)
	require.Len(t, preview.Sample, 2)
	require.Equal(t, "Hi Ali", preview.Sample[0].Rendered)
	require.Equal(t, "966500000001", preview.Sample[0].Phone)

	// A template variable with no CSV column excludes every row.
	preview, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "",
		"Hi {{name}} {{code}}", blastCSV(blastRowFor("966500000001", "Ali")))
	require.NoError(t, err)
	require.Equal(t, 0, preview.ValidCount)
	require.Equal(t, "missing_variable", preview.Excluded[0].Reason)

	// Malformed CSVs are 400s, not partial previews.
	for _, bad := range []string{
		"", "phone,name\n966500000001,Ali\n",
		"phone,opt_in_source,opt_in_at\n966500000001,form\n",
		"phone,phone,opt_in_source,opt_in_at\n1,2,3,4\n",
	} {
		_, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi", bad)
		require.Error(t, err, "csv: %q", bad)
	}
}

func TestBlastCreateDisabledAndIdempotency(t *testing.T) {
	env := newBlastEnv(t)
	csvText := blastCSV(blastRowFor("966500000001", "Ali"))

	// Plan closed by default: 403-equivalent.
	_, _, err := env.svc.CreateCampaign(env.ctxA, env.actorA, env.withPreview(t, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "k1",
	}))
	require.ErrorIs(t, err, service.ErrBlastNotEnabled)

	env.enableBlast(t, 100, 300, 200)
	campaign := env.create(t, "k1", csvText)
	require.Equal(t, "running", campaign.Status)
	require.Equal(t, 1, campaign.Counts["pending"])

	// Same key + same content replays; different content conflicts.
	replay, created, err := env.svc.CreateCampaign(env.ctxA, env.actorA, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "k1",
	})
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, campaign.ID, replay.ID)
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, env.withPreview(t, service.BlastCampaignInput{
		Name: "Other", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "k1",
	}))
	require.ErrorIs(t, err, service.ErrBlastIdempotencyConflict)

	// Interval below the floor and past scheduling are 400s.
	interval := 10
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}", CSVText: csvText,
		IdempotencyKey: "k2", IntervalSeconds: &interval,
	})
	require.Error(t, err)
	// Past scheduling is a 400 at preview (round 3 binds schedule
	// into the proof), and at create if the schedule lapses
	// between preview and create inside the proof TTL.
	past := env.now.Add(-time.Hour)
	_, err = env.svc.PreviewDraft(env.ctxA, env.actorA, service.BlastPreviewInput{
		DeviceID: inboxDevA, Template: "Hi {{name}}", CSVText: csvText,
		ScheduledAt: &past,
	})
	require.Error(t, err)
	soon := env.now.Add(10 * time.Minute)
	lapsed := env.withPreview(t, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}", CSVText: csvText,
		IdempotencyKey: "k3", ScheduledAt: &soon,
	})
	env.now = env.now.Add(11 * time.Minute)
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, lapsed)
	require.Error(t, err)
	env.now = env.now.Add(-11 * time.Minute)

	// Opt-in evidence was recorded for audit.
	optIns, total, err := env.svc.ListOptIns(env.ctxA, env.actorA, 10, 0)
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.Equal(t, "966500000001", optIns[0].Phone)
	require.Equal(t, "signup-form", optIns[0].Source)
}

func TestBlastCrossTenantScoping(t *testing.T) {
	env := newBlastEnv(t)
	// The inbox env shares one plan between tenants; give B its own
	// closed plan so enablement is tenant-scoped in this test.
	ctx := context.Background()
	closedPlan, err := service.NewPlanService(env.st).CreatePlan(ctx, &store.Plan{Name: "blast-closed-b"})
	require.NoError(t, err)
	require.NoError(t, service.NewTenantService(env.st).AssignPlan(ctx, env.tenantB.ID, closedPlan.ID))
	env.enableBlast(t, 100, 300, 200)
	campaign := env.create(t, "k1", blastCSV(blastRowFor("966500000001", "Ali")))
	_, _, err = env.svc.AddOptOut(env.ctxA, env.actorA, "966500000009", "")
	require.NoError(t, err)

	// Tenant B sees neither the campaign nor the opt-out (404).
	_, _, _, err = env.svc.GetCampaign(env.ctxB, env.actorB, campaign.ID, 10, 0)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = env.svc.PauseCampaign(env.ctxB, env.actorB, campaign.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	err = env.svc.RemoveOptOut(env.ctxB, env.actorB, "966500000009")
	require.ErrorIs(t, err, store.ErrNotFound)
	listB, _, err := env.svc.ListCampaigns(env.ctxB, env.actorB, 10, 0)
	require.NoError(t, err)
	require.Empty(t, listB)
	statusB, err := env.svc.Status(env.ctxB, env.actorB)
	require.NoError(t, err)
	require.False(t, statusB.Enabled) // B's own plan is closed

	// The tenant system admin is refused like every tenant role.
	tenantAdmin := mustSessionUser(t, env.st, env.userA)
	_, err = env.svc.Preview(env.ctxA, tenantAdmin, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000001", "Ali")))
	require.ErrorIs(t, err, service.ErrBlastForbidden)
	// A device belonging to another tenant does not resolve here.
	_, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevB, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000001", "Ali")))
	require.Error(t, err)
}

func TestBlastEngineSendsPacesAndCompletes(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	campaign := env.create(t, "k1", blastCSV(
		blastRowFor("966500000001", "Ali"),
		blastRowFor("966500000002", "Sara"),
	))
	ctx := context.Background()

	// Tick 1 sends exactly one (interval pacing).
	env.svc.RunBlastTick(ctx, env.now)
	require.Equal(t, 1, env.sender.uniqueSends())
	got, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "running", got.Status)
	require.Equal(t, 1, got.Counts["sent"])
	require.Equal(t, 1, got.Counts["pending"])
	require.NotEmpty(t, recipients[0].MessageID)
	require.True(t, strings.HasPrefix(env.sender.calls[0], "blast:"))
	// Not due again until the interval passes.
	env.svc.RunBlastTick(ctx, env.now.Add(30*time.Second))
	require.Equal(t, 1, env.sender.uniqueSends())
	// Due after the default 60s interval: second send + completion.
	env.svc.RunBlastTick(ctx, env.now.Add(61*time.Second))
	require.Equal(t, 2, env.sender.uniqueSends())
	got, _, _, err = env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "completed", got.Status)
	require.Equal(t, 2, got.Counts["sent"])

	// Usage reserved both attempts.
	status, err := env.svc.Status(env.ctxA, env.actorA)
	require.NoError(t, err)
	require.Equal(t, 2, status.UsageTenant)
	require.Len(t, status.UsagePerDevice, 1)
	require.Equal(t, inboxDevA, status.UsagePerDevice[0].DeviceID)
}

func TestBlastEngineRechecksOptOutBlockedExpiryPlan(t *testing.T) {
	ctx := context.Background()

	t.Run("opt-out after creation blocks the send", func(t *testing.T) {
		env := newBlastEnv(t)
		env.enableBlast(t, 100, 300, 200)
		campaign := env.create(t, "k1", blastCSV(blastRowFor("966500000001", "Ali")))
		_, _, err := env.svc.AddOptOut(env.ctxA, env.actorA, "966500000001", "stop")
		require.NoError(t, err)
		env.svc.RunBlastTick(ctx, env.now)
		require.Equal(t, 0, env.sender.uniqueSends())
		got, _, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
		require.NoError(t, err)
		require.Equal(t, 1, got.Counts["skipped_optout"])
		require.Equal(t, "completed", got.Status)
	})

	t.Run("blocked after creation blocks the send", func(t *testing.T) {
		env := newBlastEnv(t)
		env.enableBlast(t, 100, 300, 200)
		campaign := env.create(t, "k1", blastCSV(blastRowFor("966500000001", "Ali")))
		_, err := env.st.SetChatBlockedState(ctx, env.tenantA.ID, "", inboxDevA,
			"966500000001@s.whatsapp.net", true, env.now.UnixMilli())
		require.NoError(t, err)
		env.svc.RunBlastTick(ctx, env.now)
		require.Equal(t, 0, env.sender.uniqueSends())
		got, _, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
		require.NoError(t, err)
		require.Equal(t, 1, got.Counts["skipped_blocked"])
	})

	t.Run("expired tenant pauses, sends nothing", func(t *testing.T) {
		env := newBlastEnv(t)
		env.enableBlast(t, 100, 300, 200)
		campaign := env.create(t, "k1", blastCSV(blastRowFor("966500000001", "Ali")))
		// Expiry must be past BOTH the real clock
		// (checkTenantNotExpired) and the fixed tick clock.
		past := time.Now().Add(-time.Hour)
		if envPast := env.now.Add(-time.Hour); envPast.Before(past) {
			past = envPast
		}
		tenants := service.NewTenantService(env.st)
		require.NoError(t, tenants.ExtendExpiry(ctx, env.tenantA.ID, &past))
		env.svc.RunBlastTick(ctx, env.now)
		require.Equal(t, 0, env.sender.uniqueSends())
		got, _, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
		require.NoError(t, err)
		require.Equal(t, "paused", got.Status)
		require.Equal(t, 1, got.Counts["pending"])
	})

	t.Run("plan disabled after creation pauses, sends nothing", func(t *testing.T) {
		env := newBlastEnv(t)
		env.enableBlast(t, 100, 300, 200)
		campaign := env.create(t, "k1", blastCSV(blastRowFor("966500000001", "Ali")))
		plans := service.NewPlanService(env.st)
		plan, err := plans.GetPlan(ctx, env.tenantA.PlanID)
		require.NoError(t, err)
		plan.BlastEnabled = false
		_, err = plans.UpdatePlan(ctx, plan.ID, plan)
		require.NoError(t, err)
		env.svc.RunBlastTick(ctx, env.now)
		require.Equal(t, 0, env.sender.uniqueSends())
		got, _, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
		require.NoError(t, err)
		require.Equal(t, "paused", got.Status)
	})
}

func TestBlastEngineDailyCapDefers(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 1, 10, 10) // device cap: 1/day
	campaign := env.create(t, "k1", blastCSV(
		blastRowFor("966500000001", "Ali"),
		blastRowFor("966500000002", "Sara"),
	))
	ctx := context.Background()
	env.svc.RunBlastTick(ctx, env.now)
	require.Equal(t, 1, env.sender.uniqueSends())
	// Next interval: cap reached, recipient stays pending, campaign
	// deferred to the next usage day (still running).
	env.svc.RunBlastTick(ctx, env.now.Add(61*time.Second))
	require.Equal(t, 1, env.sender.uniqueSends())
	got, _, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "running", got.Status)
	require.Equal(t, 1, got.Counts["pending"])
	require.NotNil(t, got.NextSendAt)
	require.True(t, got.NextSendAt.After(env.now.Add(11*time.Hour)),
		"next_send_at %v should be next day", got.NextSendAt)
}

func TestBlastEngineCrashReclaimNoDoubleSend(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	campaign := env.create(t, "k1", blastCSV(blastRowFor("966500000001", "Ali")))
	ctx := context.Background()

	// Simulate a worker that claimed the recipient, sent the
	// message, then crashed before finishing the row: stale
	// 'sending' claim + the send already recorded under the
	// recipient's idempotency key.
	claimed, err := env.st.ClaimNextBlastRecipient(ctx, env.tenantA.ID, campaign.ID, "test-worker", env.now.Add(-time.Hour))
	require.NoError(t, err)
	env.sender.unique["blast:"+claimed.ID] = "mid-original"

	env.svc.RunBlastTick(ctx, env.now)
	// Reclaimed and retried under the SAME key: replay, no second
	// unique send, recipient finished with the original message id.
	require.Equal(t, 1, env.sender.uniqueSends())
	require.Equal(t, []string{"blast:" + claimed.ID}, env.sender.calls)
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "sent", recipients[0].Status)
	require.Equal(t, "mid-original", recipients[0].MessageID)
}

func TestBlastPauseResumeCancel(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	campaign := env.create(t, "k1", blastCSV(
		blastRowFor("966500000001", "Ali"),
		blastRowFor("966500000002", "Sara"),
	))
	ctx := context.Background()

	paused, err := env.svc.PauseCampaign(env.ctxA, env.actorA, campaign.ID)
	require.NoError(t, err)
	require.Equal(t, "paused", paused.Status)
	env.svc.RunBlastTick(ctx, env.now.Add(time.Hour))
	require.Equal(t, 0, env.sender.uniqueSends())
	// Double pause is an invalid transition.
	_, err = env.svc.PauseCampaign(env.ctxA, env.actorA, campaign.ID)
	require.ErrorIs(t, err, service.ErrBlastInvalidTransition)

	resumed, err := env.svc.ResumeCampaign(env.ctxA, env.actorA, campaign.ID)
	require.NoError(t, err)
	require.Equal(t, "running", resumed.Status)
	require.NotNil(t, resumed.NextSendAt)
	env.svc.RunBlastTick(ctx, env.now)
	require.Equal(t, 1, env.sender.uniqueSends())

	cancelled, err := env.svc.CancelCampaign(env.ctxA, env.actorA, campaign.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", cancelled.Status)
	require.Equal(t, 1, cancelled.Counts["skipped_cancelled"])
	env.svc.RunBlastTick(ctx, env.now.Add(2*time.Hour))
	require.Equal(t, 1, env.sender.uniqueSends())
	_, err = env.svc.ResumeCampaign(env.ctxA, env.actorA, campaign.ID)
	require.ErrorIs(t, err, service.ErrBlastInvalidTransition)
}

func TestBlastEngineSendFailureConsumesCap(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	env.sender.err = errors.New("device not ready")
	campaign := env.create(t, "k1", blastCSV(blastRowFor("966500000001", "Ali")))
	env.svc.RunBlastTick(context.Background(), env.now)
	got, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, 1, got.Counts["failed"])
	require.Contains(t, recipients[0].Error, "device not ready")
	status, err := env.svc.Status(env.ctxA, env.actorA)
	require.NoError(t, err)
	require.Equal(t, 1, status.UsageTenant) // attempt consumed the cap
}

func TestBlastNormalizePhone(t *testing.T) {
	for raw, want := range map[string]string{
		"+966500000001": "966500000001", "00966500000001": "966500000001",
		"+966 500-000-001": "966500000001", "(966)500.000.001": "966500000001",
	} {
		got, ok := service.NormalizeBlastPhone(raw)
		require.True(t, ok, raw)
		require.Equal(t, want, got)
	}
	for _, raw := range []string{"", "123", "0500000001", "+9665000000012345", "96650abc0001", "++966500000001"} {
		_, ok := service.NormalizeBlastPhone(raw)
		require.False(t, ok, raw)
	}
}
