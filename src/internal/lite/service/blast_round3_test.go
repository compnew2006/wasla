package service_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 3 (Instinct on #262) service tests: server preview proof,
// device-pair selection, concurrent-conflict re-authorization,
// STOP timing + canonical identity, opt-in policy evidence, and
// crash/mid-call engine behavior. Fake sender only; Blast stays
// gate-locked in production (tests open it explicitly).

func TestBlastPreviewProofRequired(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	csvText := blastCSV(blastRowFor("966500000001", "Ali"))
	base := service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "proof-1",
	}

	// Missing token: PREVIEW_STALE.
	_, _, err := env.svc.CreateCampaign(env.ctxA, env.actorA, base)
	require.ErrorIs(t, err, service.ErrBlastPreviewStale)

	// Draft modified after preview: PREVIEW_STALE.
	in := env.withPreview(t, base)
	modified := in
	modified.CSVText = blastCSV(blastRowFor("966500000002", "Sara"))
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, modified)
	require.ErrorIs(t, err, service.ErrBlastPreviewStale, "modified draft")
	modifiedTemplate := in
	modifiedTemplate.Template = "Hello {{name}}"
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, modifiedTemplate)
	require.ErrorIs(t, err, service.ErrBlastPreviewStale, "modified template")

	// Expired token (30m TTL): PREVIEW_STALE.
	env.now = env.now.Add(31 * time.Minute)
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.ErrorIs(t, err, service.ErrBlastPreviewStale, "expired")
	env.now = env.now.Add(-31 * time.Minute)

	// Another tenant: token issued for A does not create under B.
	otherTenant := in
	otherTenant.DeviceID = inboxDevB
	_, _, err = env.svc.CreateCampaign(env.ctxB, env.actorB, otherTenant)
	require.ErrorIs(t, err, service.ErrBlastPreviewStale, "other tenant")

	// Another actor (a second super-admin, inserted directly —
	// CreateSuperAdmin enforces a singleton): PREVIEW_STALE.
	_, err = env.st.ExecForTest(ctx,
		`INSERT INTO users (tenant_id, username, display_name, role, password_hash, is_active, created_at)
		 VALUES (NULL, 'blast-super-2', 'Blast Super 2', 'super_admin', 'x', 1, 0)`)
	require.NoError(t, err)
	super2, err := env.st.GetUserByUsername(ctx, "blast-super-2")
	require.NoError(t, err)
	actor2 := mustSessionUser(t, env.st, super2)
	_, _, err = env.svc.CreateCampaign(env.ctxA, actor2, in)
	require.ErrorIs(t, err, service.ErrBlastPreviewStale, "other actor")

	// Scheduling/pacing are bound too: preview with a schedule +
	// interval, then create with either changed -> PREVIEW_STALE.
	scheduled := env.now.Add(2 * time.Hour)
	interval := 120
	schedIn := env.withPreview(t, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "proof-sched",
		ScheduledAt: &scheduled, IntervalSeconds: &interval,
	})
	changedInterval := schedIn
	otherInterval := 180
	changedInterval.IntervalSeconds = &otherInterval
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, changedInterval)
	require.ErrorIs(t, err, service.ErrBlastPreviewStale, "interval changed after preview")
	changedSchedule := schedIn
	otherSchedule := scheduled.Add(time.Hour)
	changedSchedule.ScheduledAt = &otherSchedule
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, changedSchedule)
	require.ErrorIs(t, err, service.ErrBlastPreviewStale, "schedule changed after preview")
	droppedSchedule := schedIn
	droppedSchedule.ScheduledAt = nil
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, droppedSchedule)
	require.ErrorIs(t, err, service.ErrBlastPreviewStale, "schedule dropped after preview")
	schedCampaign, created, err := env.svc.CreateCampaign(env.ctxA, env.actorA, schedIn)
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, 120, schedCampaign.IntervalSeconds)
	require.Equal(t, scheduled.Unix(), schedCampaign.ScheduledAt.Unix())

	// The exact previewed draft by the same actor/tenant creates.
	campaign, created, err := env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.NoError(t, err)
	require.True(t, created)
	require.NotEmpty(t, campaign.ID)
}

func TestBlastDevicePairSelection(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()

	// Same storage id on TWO remote connections (two mock
	// gateways both listing jid 966500000001@s.whatsapp.net).
	storageID := "966500000001@s.whatsapp.net"
	require.NoError(t, env.st.MapDevice(ctx, storageID, env.tenantA.ID, "Remote Line"))
	var connIDs []string
	for _, name := range []string{"GW One", "GW Two"} {
		mock := newMockGowaServer(t)
		conn, err := env.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
			Name: name, URL: mock.srv.URL, Username: "gowa-user", Password: "gowa-pass", Enabled: true,
		})
		require.NoError(t, err)
		connIDs = append(connIDs, conn.ID)
	}

	// Devices picker returns the pair; the same storage appears
	// twice, distinguished by connection_id.
	devices, err := env.svc.ListDevices(env.ctxA, env.actorA)
	require.NoError(t, err)
	var pairs []service.BlastDeviceOption
	for _, d := range devices {
		if d.DeviceID == storageID {
			pairs = append(pairs, d)
		}
	}
	require.Len(t, pairs, 2, "same storage on two connections: %v", devices)
	require.NotEqual(t, pairs[0].ConnectionID, pairs[1].ConnectionID)

	csvText := blastCSV(blastRowFor("966500000009", "Ali"))
	// Absent connection_id = embedded only: this remote device
	// must NOT be guessed.
	_, err = env.svc.Preview(env.ctxA, env.actorA, storageID, "", "Hi {{name}}", csvText)
	require.Error(t, err, "absent connection_id must not guess a remote sender")

	// Each pair previews with a distinct draft hash.
	preview1, err := env.svc.Preview(env.ctxA, env.actorA, storageID, connIDs[0], "Hi {{name}}", csvText)
	require.NoError(t, err)
	preview2, err := env.svc.Preview(env.ctxA, env.actorA, storageID, connIDs[1], "Hi {{name}}", csvText)
	require.NoError(t, err)
	require.NotEqual(t, preview1.DraftHash, preview2.DraftHash, "pair is part of the draft")
	require.Equal(t, connIDs[1], preview2.ConnectionID)

	// Create on the second pair; campaign carries that pair.
	in := service.BlastCampaignInput{
		Name: "Promo", DeviceID: storageID, ConnectionID: connIDs[1],
		Template: "Hi {{name}}", CSVText: csvText, IdempotencyKey: "pair-1",
		PreviewToken: preview2.PreviewToken,
	}
	campaign, created, err := env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, connIDs[1], campaign.ConnectionID)
	require.Equal(t, storageID, campaign.DeviceID)

	// Pair ownership is exact: dropping the second connection's
	// device row refuses replay even though the first connection
	// still holds the same storage id and the tenant mapping stays.
	require.NoError(t, env.st.DeleteConnectionDevices(ctx, env.tenantA.ID, connIDs[1]))
	owned, err := env.st.BlastDeviceOwnedByTenant(ctx, env.tenantA.ID, connIDs[1], storageID)
	require.NoError(t, err)
	require.False(t, owned, "pair (conn2, storage) no longer owned")
	owned, err = env.st.BlastDeviceOwnedByTenant(ctx, env.tenantA.ID, connIDs[0], storageID)
	require.NoError(t, err)
	require.True(t, owned, "pair (conn1, storage) still owned")
}

func TestBlastConcurrentCreateConflictReauthorizes(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	csvText := blastCSV(blastRowFor("966500000001", "Ali"))

	// Concurrent identical creates: exactly one campaign, every
	// caller gets it (replay or conflict-replay).
	in := env.withPreview(t, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "race-1",
	})
	var wg sync.WaitGroup
	ids := make([]string, 8)
	errs := make([]error, 8)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			campaign, _, err := env.svc.CreateCampaign(env.ctxA, env.actorA, in)
			if campaign != nil {
				ids[i] = campaign.ID
			}
			errs[i] = err
		}(i)
	}
	wg.Wait()
	for i := range ids {
		require.NoError(t, errs[i], "goroutine %d", i)
		require.Equal(t, ids[0], ids[i])
	}

	// Conflict path after device withdrawal: a concurrent winner
	// lands between the replay check and the insert, then the
	// device is withdrawn before the conflict return — the unified
	// replay must refuse (404), not hand back the campaign.
	var svc *service.BlastService
	innerDone := false
	svc = service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastCreateBeforeInsertHook(func() {
			if innerDone {
				return
			}
			innerDone = true
			// Concurrent winner with the same key/content.
			_, _, err := svc.CreateCampaign(env.ctxA, env.actorA, service.BlastCampaignInput{
				Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
				CSVText: csvText, IdempotencyKey: "race-2",
				PreviewToken: in.PreviewToken,
			})
			require.NoError(t, err)
		}),
		service.WithBlastCreateConflictHook(func() {
			// Device withdrawn after the winner inserted, before
			// the conflict path returns.
			require.NoError(t, env.st.UnmapDevice(ctx, inboxDevA))
		}),
	)
	_, _, err := svc.CreateCampaign(env.ctxA, env.actorA, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "race-2",
		PreviewToken: in.PreviewToken,
	})
	require.ErrorIs(t, err, store.ErrNotFound,
		"conflict return after device withdrawal must refuse like a normal replay")
}

func TestBlastStopTimingOldRedeliveryAndNewerStop(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	phone := "966500000001"
	// Attestation at 11:00 (env.now is 12:00).
	csvText := blastCSV(fmt.Sprintf("%s,signup-form,2026-12-19T11:00:00Z,Ali", phone))

	// Old STOP (10:00, before the attestation) redelivered now:
	// superseded, no opt-out row, preview stays valid.
	oldStop := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	require.NoError(t, env.st.RecordBlastOptOutPendingAt(ctx, env.tenantA.ID, phone,
		"stop", "fp-old", inboxDevA, "", oldStop))
	// Record the attestation first (campaign), then finalize the
	// old STOP: consent is strictly newer.
	env.create(t, "timing-1", csvText)
	_, err := env.st.FinalizeBlastOptOutPending(ctx, env.tenantA.ID, phone)
	require.NoError(t, err)
	optedOut, err := env.st.IsBlastOptedOut(ctx, env.tenantA.ID, phone)
	require.NoError(t, err)
	require.False(t, optedOut, "old STOP must not re-block past newer consent")
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", csvText)
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount)

	// Lift flow: fresh manual STOP at 12:00 blocks; a strictly
	// newer attestation (12:30) + removal lifts; redelivery of
	// the 12:00 STOP afterwards still does not re-block; a STOP
	// at 13:00 (newer than the lift) blocks again.
	_, _, err = env.svc.AddOptOut(env.ctxA, env.actorA, phone, "")
	require.NoError(t, err)
	preview, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", csvText)
	require.NoError(t, err)
	require.Equal(t, 0, preview.ValidCount, "STOP newer than attestation blocks")

	env.now = time.Date(2026, 12, 19, 12, 45, 0, 0, time.UTC)
	freshCSV := blastCSV(fmt.Sprintf("%s,signup-form,2026-12-19T12:30:00Z,Ali", phone))
	env.create(t, "timing-2", freshCSV)
	require.NoError(t, env.svc.RemoveOptOut(env.ctxA, env.actorA, "+966 500-000-001"))
	// Redeliver the pre-lift STOP (original time 12:00).
	require.NoError(t, env.st.RecordBlastOptOutPendingAt(ctx, env.tenantA.ID, phone,
		"stop", "fp-prelift", inboxDevA, "", time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)))
	_, err = env.st.FinalizeBlastOptOutPending(ctx, env.tenantA.ID, phone)
	require.NoError(t, err)
	preview, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", freshCSV)
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount, "old STOP redelivery after lift must not re-block")

	// STOP newer than the lift/attestation blocks.
	require.NoError(t, env.st.RecordBlastOptOutPendingAt(ctx, env.tenantA.ID, phone,
		"stop", "fp-new", inboxDevA, "", time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)))
	_, err = env.st.FinalizeBlastOptOutPending(ctx, env.tenantA.ID, phone)
	require.NoError(t, err)
	preview, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", freshCSV)
	require.NoError(t, err)
	require.Equal(t, 0, preview.ValidCount, "STOP newer than lift blocks")
	require.Equal(t, "opted_out", preview.Excluded[0].Reason)
}

func TestBlastCanonicalIdentityFormats(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()

	// Opt-out recorded under one format blocks every other format.
	_, _, err := env.svc.AddOptOut(env.ctxA, env.actorA, "+966 500-000-001", "")
	require.NoError(t, err)
	rows, _, err := env.svc.ListOptOuts(env.ctxA, env.actorA, 10, 0)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "966500000001", rows[0].Phone, "canonical key stored")

	for _, form := range []string{"00966500000001", "966500000001", "+966500000001"} {
		preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
			blastCSV(blastRowFor(form, "Ali")))
		require.NoError(t, err, form)
		require.Equal(t, 0, preview.ValidCount, form)
		require.Equal(t, "opted_out", preview.Excluded[0].Reason, form)
	}

	// LID-keyed STOP, link learned, unblock by phone JID form.
	require.NoError(t, env.st.RecordBlastOptOutPending(ctx, env.tenantA.ID,
		"lid:123456", "stop", "fp-lid", inboxDevA, ""))
	_, err = env.st.FinalizeBlastOptOutPending(ctx, env.tenantA.ID, "lid:123456")
	require.NoError(t, err)
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, "966500000002", "123456"))
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000002", "Sara")))
	require.NoError(t, err)
	require.Equal(t, 0, preview.ValidCount, "linked LID STOP blocks the phone")

	// Consent must postdate the STOP's real receipt time and
	// not be future-dated against the service clock (the fixed
	// env.now is in the real past once wall time passes it).
	env.now = env.now.Add(time.Hour)
	if realNow := time.Now().UTC().Add(2 * time.Hour); realNow.After(env.now) {
		env.now = realNow
	}
	fresh := env.now.Add(-30 * time.Minute).Format(time.RFC3339)
	env.create(t, "canon-1", blastCSV(
		fmt.Sprintf("966500000002,signup-form,%s,Sara", fresh),
		blastRowFor("966500000003", "Omar")))
	require.NoError(t, env.svc.RemoveOptOut(env.ctxA, env.actorA, "966500000002@s.whatsapp.net"),
		"unblock by phone JID lifts the LID-keyed STOP")
	preview, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(fmt.Sprintf("966500000002,signup-form,%s,Sara", fresh)))
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount)
}

func TestBlastOptInPolicyDateOnlyTenantTZAndEvidence(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	// Tenant timezone Africa/Cairo (UTC+2 in December).
	require.NoError(t, env.st.SetSetting(ctx, env.tenantA.ID, "timezone", "Africa/Cairo"))
	phone := "966500000001"
	// Date-only attestation 2026-12-19 = 00:00 Cairo =
	// 2026-12-18T22:00Z. A STOP at 2026-12-19T01:00Z (03:00
	// Cairo, same local day) is later and wins.
	stopAt := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)
	require.NoError(t, env.st.RecordBlastOptOutPendingAt(ctx, env.tenantA.ID, phone,
		"stop", "fp-tz", inboxDevA, "", stopAt))
	_, err := env.st.FinalizeBlastOptOutPending(ctx, env.tenantA.ID, phone)
	require.NoError(t, err)

	dateOnly := blastCSV(fmt.Sprintf("%s,signup-form,2026-12-19,Ali", phone))
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", dateOnly)
	require.NoError(t, err)
	require.Equal(t, 0, preview.ValidCount, "same-day STOP beats date-only (00:00 tenant tz) consent")
	require.Equal(t, "opted_out", preview.Excluded[0].Reason)

	// Timestamped consent strictly after the STOP re-opens.
	after := blastCSV(fmt.Sprintf("%s,signup-form,2026-12-19T02:00:00Z,Ali", phone))
	preview, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", after)
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount)

	// Evidence: source/date/uploader/device pair/tenant/row hash.
	env.create(t, "policy-1", after)
	optIns, _, err := env.svc.ListOptIns(env.ctxA, env.actorA, 10, 0)
	require.NoError(t, err)
	require.Len(t, optIns, 1)
	require.Equal(t, "signup-form", optIns[0].Source)
	require.Equal(t, env.actorA.User.ID, optIns[0].RecordedBy)
	require.Equal(t, inboxDevA, optIns[0].DeviceID)
	require.Equal(t, "", optIns[0].ConnectionID)
	require.NotEmpty(t, optIns[0].CSVRowHash, "auditable row hash")
	require.False(t, optIns[0].UploadedAt.IsZero(), "upload instant recorded")
	require.Equal(t, time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC), optIns[0].OptedInAt)
}

// Crash during/after the gateway call, before the recipient state
// is saved: the durable intent is stamped and the fake gateway
// recorded the send, then the worker "dies" (no Finish). A new
// engine after the lease must terminalize unknown and NEVER call
// the gateway again — including when the idempotency record is
// missing entirely (legacy/lost record).
func TestBlastCrashAfterGatewayCallNoDuplicate(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	campaign := env.create(t, "crash-1", blastCSV(blastRowFor("966500000001", "Ali")))

	// Claim + atomic decision (stamps durable intent), then the
	// gateway call itself, then crash: no Finish, no outcome save.
	recipient, err := env.st.ClaimNextBlastRecipient(ctx, env.tenantA.ID, campaign.ID, "worker-dead", env.now)
	require.NoError(t, err)
	decision, err := env.st.DecideBlastSend(ctx, store.BlastSendDecisionParams{
		Recipient: recipient, Now: env.now, Lease: 5 * time.Minute,
		UsageDate: "2026-12-19", DeviceCap: 100, TenantCap: 300,
		HardDeviceCap: service.BlastHardCapDeviceDaily, HardTenantCap: service.BlastHardCapTenantDaily,
		NextPacingAt: env.now.Add(time.Minute), NextUsageDayAt: env.now.Add(24 * time.Hour),
		GateOpen: true,
	})
	require.NoError(t, err)
	require.Equal(t, "send", decision.Outcome)
	_, err = env.sender.SendBlastText(ctx, inboxDevA, recipient.JID, "", "Hi Ali", decision.IdempotencyKey)
	require.NoError(t, err)
	require.Equal(t, 1, env.sender.uniqueSends())
	// No sent_message_idempotency record exists (fake gateway /
	// lost record): intent + missing record must fail closed.

	// New engine, after the lease: reclaim terminalizes unknown,
	// gateway is never called again.
	engine := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now.Add(10 * time.Minute) }),
		service.WithBlastJitter(func() int { return 0 }))
	engine.RunBlastTick(ctx, env.now.Add(10*time.Minute))
	require.Equal(t, 1, env.sender.uniqueSends(), "no duplicate send after crash")
	require.Len(t, env.sender.calls, 1, "gateway called exactly once")
	got, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "completed", got.Status)
	require.Len(t, recipients, 1)
	require.Equal(t, "failed", recipients[0].Status)
	require.Contains(t, recipients[0].Error, "outcome_unknown")

	// A further tick still sends nothing.
	engine.RunBlastTick(ctx, env.now.Add(20*time.Minute))
	require.Len(t, env.sender.calls, 1)
}

// Crash BEFORE the decision (claim only, no intent): the gateway
// was provably never called, so recovery returns the recipient to
// pending and the new engine sends exactly once.
func TestBlastCrashBeforeDecisionRetriesOnce(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	campaign := env.create(t, "crash-2", blastCSV(blastRowFor("966500000001", "Ali")))
	_, err := env.st.ClaimNextBlastRecipient(ctx, env.tenantA.ID, campaign.ID, "worker-dead", env.now)
	require.NoError(t, err)

	engine := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now.Add(10 * time.Minute) }),
		service.WithBlastJitter(func() int { return 0 }))
	// First tick reclaims to pending; campaign next_send_at is in
	// the past, so the same tick may already send. Either way,
	// exactly one unique send total.
	engine.RunBlastTick(ctx, env.now.Add(10*time.Minute))
	engine.RunBlastTick(ctx, env.now.Add(11*time.Minute))
	require.Equal(t, 1, env.sender.uniqueSends())
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "sent", recipients[0].Status)
}

// blockingBlastSender blocks inside the gateway call until its
// context is cancelled (a context-honoring sender).
type blockingBlastSender struct {
	entered chan struct{}
	once    sync.Once
}

func (b *blockingBlastSender) SendBlastText(ctx context.Context, _, _, _, _, _ string) (service.SendResult, error) {
	b.once.Do(func() { close(b.entered) })
	<-ctx.Done()
	return service.SendResult{}, ctx.Err()
}

// Pause landing DURING the gateway call cancels the send context;
// the recipient terminalizes outcome_unknown and is never resent.
func TestBlastPauseDuringGatewayCallCancels(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	campaign := env.create(t, "midcall-1", blastCSV(blastRowFor("966500000001", "Ali")))

	sender := &blockingBlastSender{entered: make(chan struct{})}
	engine := service.NewBlastService(env.st, env.devices, sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastSendPollInterval(10*time.Millisecond))
	done := make(chan struct{})
	go func() {
		defer close(done)
		engine.RunBlastTick(ctx, env.now)
	}()
	<-sender.entered
	_, err := env.svc.PauseCampaign(env.ctxA, env.actorA, campaign.ID)
	require.NoError(t, err)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("engine tick did not finish after mid-call pause")
	}
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Len(t, recipients, 1)
	require.Equal(t, "failed", recipients[0].Status)
	require.Contains(t, recipients[0].Error, "outcome_unknown")
	require.Contains(t, recipients[0].Error, "cancelled mid-call")
}
