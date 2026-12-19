package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 4 (Instinct on #263/#264): exact device-pair execution,
// STOP file merged-read + fail-closed unresolved apply, partial
// line quarantine, STOP timing policy, LID identity parity,
// re-authorization on every campaign return path, cancel/STOP
// mid-call watcher, and operational fake-gateway journeys.
// Fake senders/gateways only; Blast stays gate-locked in
// production (tests open it explicitly).

type pairBlastSender struct {
	mu    sync.Mutex
	calls []string // "connection|device|chat"
}

func (f *pairBlastSender) SendBlastText(_ context.Context, deviceID, chatJID, connectionID, _, _ string) (service.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, connectionID+"|"+deviceID+"|"+chatJID)
	return service.SendResult{MessageID: fmt.Sprintf("mid-%d", len(f.calls)), Status: "sent"}, nil
}

func (f *pairBlastSender) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// Embedded campaign whose embedded device disappears while a remote
// gateway holds the SAME storage id: zero sends, campaign paused
// (audited), recipient untouched, resume refused — never a
// substitute sender.
func TestBlastRound4EmbeddedGoneRemoteSameStoragePauses(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	campaign := env.create(t, "pair-gone-1", blastCSV(blastRowFor("966500000001", "Ali")))

	// Remote gateway listing the same storage id as the embedded
	// device (inboxDevA).
	mock := newMockGowaServer(t)
	mock.devices = []map[string]any{
		{"id": "remote-1", "phone_number": "1111111111", "state": "logged_in",
			"jid": inboxDevA, "created_at": "2026-12-11T00:00:00Z"},
	}
	_, err := env.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "GW Same Storage", URL: mock.srv.URL, Username: "gowa-user", Password: "gowa-pass", Enabled: true,
	})
	require.NoError(t, err)

	// Embedded device disappears.
	require.NoError(t, env.fake.RemoveDevice(ctx, "main-a"))

	env.svc.RunBlastTick(ctx, env.now)
	require.Zero(t, env.sender.uniqueSends(), "no send via the same-storage remote gateway")
	require.Empty(t, env.sender.calls)
	got, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "paused", got.Status, "gone pair pauses the campaign")
	require.Len(t, recipients, 1)
	require.Equal(t, "pending", recipients[0].Status, "recipient untouched for manual resume")

	// Resume refuses while the exact pair is gone.
	_, err = env.svc.ResumeCampaign(env.ctxA, env.actorA, campaign.ID)
	require.Error(t, err, "resume must not migrate to the remote substitute")
	got, _, _, err = env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "paused", got.Status)
}

// Remote campaign on conn-b sends via conn-b only (same storage on
// conn-a too); disabling conn-b pauses with zero sends to conn-a.
func TestBlastRound4RemotePairExactConnection(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	storageID := "966500000001@s.whatsapp.net"
	require.NoError(t, env.st.MapDevice(ctx, storageID, env.tenantA.ID, "Remote Line"))
	var connIDs []string
	for _, name := range []string{"GW A", "GW B"} {
		mock := newMockGowaServer(t)
		conn, err := env.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
			Name: name, URL: mock.srv.URL, Username: "gowa-user", Password: "gowa-pass", Enabled: true,
		})
		require.NoError(t, err)
		connIDs = append(connIDs, conn.ID)
	}
	// Journey: preview -> create on conn-b.
	csvText := blastCSV(blastRowFor("966500000009", "Ali"), blastRowFor("966500000010", "Sara"))
	in := env.withPreview(t, service.BlastCampaignInput{
		Name: "Promo", DeviceID: storageID, ConnectionID: connIDs[1],
		Template: "Hi {{name}}", CSVText: csvText, IdempotencyKey: "pair-remote-1",
	})
	campaign, created, err := env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.NoError(t, err)
	require.True(t, created)

	sender := &pairBlastSender{}
	engine := service.NewBlastService(env.st, env.devices, sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }))
	engine.RunBlastTick(ctx, env.now)
	require.Equal(t, 1, sender.count())
	require.True(t, strings.HasPrefix(sender.calls[0], connIDs[1]+"|"+storageID+"|"),
		"send via conn-b pair only, got %v", sender.calls)

	// Conn-b disappears (disabled): next recipient pauses, conn-a
	// never receives the send.
	disabled := false
	_, err = env.gateways.UpdateConnection(env.ctxA, connIDs[1],
		service.GatewayConnectionPatch{Enabled: &disabled})
	require.NoError(t, err)
	engine.RunBlastTick(ctx, env.now.Add(2*time.Minute))
	require.Equal(t, 1, sender.count(), "no substitute send via conn-a")
	got, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "paused", got.Status)
	counts := map[string]int{}
	for _, r := range recipients {
		counts[r.Status]++
	}
	require.Equal(t, 1, counts["sent"], "exactly one sent via conn-b")
	require.Equal(t, 1, counts["pending"], "the other stays pending, never rerouted to conn-a")
}

// writeStopOutboxEntry appends one raw entry line to the tenant
// store's outbox file (simulating a STOP recorded while DB writes
// failed), optionally without a trailing newline (partial tail).
func writeStopOutboxRaw(t *testing.T, st *store.Store, raw string) string {
	t.Helper()
	path := filepath.Join(filepath.Dir(st.Path()), "blast-stop-outbox.jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(raw)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return path
}

func stopEntryJSON(t *testing.T, tenantID, key, deviceID, connectionID string, stoppedAt time.Time) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"tenant_id": tenantID, "key": key, "keyword": "stop",
		"fingerprint": "fp-" + key, "device_id": deviceID, "connection_id": connectionID,
		"stopped_at_unix": stoppedAt.Unix(),
	})
	require.NoError(t, err)
	return string(raw) + "\n"
}

// STOP only in the file, DB apply failing (trigger aborts STOP
// writes): preview/create/send decisions all fail closed; once
// apply recovers, the STOP lands and preview excludes the row.
func TestBlastRound4StopFileApplyFailureFailClosed(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	campaign := env.create(t, "file-stop-1", blastCSV(blastRowFor("966500000001", "Ali")))

	// File STOP for the recipient; DB STOP writes now fail.
	writeStopOutboxRaw(t, env.st, stopEntryJSON(t, env.tenantA.ID,
		"966500000001", inboxDevA, "", env.now.Add(-time.Hour)))
	_, err := env.st.ExecForTest(ctx, `
CREATE TRIGGER blast_stop_write_fail BEFORE INSERT ON blast_opt_out_pending
BEGIN SELECT RAISE(ABORT, 'injected stop write failure'); END`)
	require.NoError(t, err)

	// Preview decision: fail closed, not a successful preview.
	_, err = env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000002", "Sara")))
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnresolved, "preview fail-closed")

	// Create decision: fail closed.
	in := service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: blastCSV(blastRowFor("966500000002", "Sara")), IdempotencyKey: "file-stop-2",
	}
	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnresolved, "create fail-closed")

	// Send decision: zero sends, campaign not completed.
	env.svc.RunBlastTick(ctx, env.now)
	require.Zero(t, env.sender.uniqueSends(), "engine fail-closed on unresolved STOP apply")

	// Apply recovers: engine-tick replay lands the STOP (round
	// 6: actor requests never perform STOP maintenance), preview
	// excludes the stopped recipient, engine skips them.
	_, err = env.st.ExecForTest(ctx, `DROP TRIGGER blast_stop_write_fail`)
	require.NoError(t, err)
	env.svc.RunBlastTick(ctx, env.now)
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000001", "Ali")))
	require.NoError(t, err)
	require.Equal(t, 0, preview.ValidCount)
	require.Equal(t, "opted_out", preview.Excluded[0].Reason)
	env.svc.RunBlastTick(ctx, env.now)
	require.Zero(t, env.sender.uniqueSends())
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "skipped_optout", recipients[0].Status)
}

// Partial last line (crash mid-append): valid entries before it
// still apply/block, the partial tail is quarantined to the
// .corrupt sidecar, and later appends do not concatenate onto it.
func TestBlastRound4StopFilePartialLastLineQuarantined(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	// One valid entry + one truncated tail without newline.
	writeStopOutboxRaw(t, env.st, stopEntryJSON(t, env.tenantA.ID,
		"966500000001", inboxDevA, "", env.now.Add(-time.Hour)))
	path := writeStopOutboxRaw(t, env.st, `{"tenant_id":"`+env.tenantA.ID+`","key":"9665000`)

	// Round 6: preview refuses read-only while the partial tail
	// is unquarantined (no maintenance write in an actor
	// request); the engine tick quarantines it and applies the
	// valid entry, then preview decides on the landed state.
	_, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000001", "Ali"), blastRowFor("966500000002", "Sara")))
	require.ErrorIs(t, err, service.ErrBlastStopOutboxUnreadable,
		"unquarantined partial tail fails preview closed")
	env.svc.RunBlastTick(context.Background(), env.now)
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(blastRowFor("966500000001", "Ali"), blastRowFor("966500000002", "Sara")))
	require.NoError(t, err, "partial tail quarantined by tick must not fail the whole outbox")
	require.Equal(t, 1, preview.ValidCount, "valid STOP entry applied and blocks")
	require.Equal(t, "opted_out", preview.Excluded[0].Reason)

	// Partial quarantined with audit sidecar; outbox drained.
	corrupt, err := os.ReadFile(path + ".corrupt")
	require.NoError(t, err)
	require.Contains(t, string(corrupt), "9665000")
	_, err = os.Stat(path)
	require.True(t, os.IsNotExist(err), "outbox drained after apply+quarantine")
}

// STOP timing: invalid/missing timestamp = receipt time for a fresh
// STOP; the same event redelivered after a documented newer lift
// does not flip the lift.
func TestBlastRound4StopInvalidTimestampDoesNotFlipLift(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	phone := "966500000001"
	ingest := service.NewEventIngest(env.st, service.NewTenantService(env.st), nil)
	stopEvt := func() service.IngestEvent {
		return service.IngestEvent{
			DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED",
			ChatJID: phone + "@s.whatsapp.net",
			Message: &store.CachedMessage{
				DeviceID: inboxDevA, ChatJID: phone + "@s.whatsapp.net",
				ID: "stop-invalid-ts", SenderJID: phone + "@s.whatsapp.net",
				Content: "stop", Timestamp: "not-a-time", // invalid, no TimestampMs
			},
		}
	}
	require.NoError(t, ingest.Ingest(ctx, stopEvt()))
	ok, err := env.st.IsBlastOptedOut(ctx, env.tenantA.ID, phone)
	require.NoError(t, err)
	require.True(t, ok, "fresh invalid-timestamp STOP blocks (receipt time)")

	// Documented newer consent + lift (postdating the STOP's
	// real receipt time; see blast_round3_test.go note).
	env.now = env.now.Add(2 * time.Hour)
	if realNow := time.Now().UTC().Add(2 * time.Hour); realNow.After(env.now) {
		env.now = realNow
	}
	fresh := env.now.Add(-time.Hour).Format(time.RFC3339)
	env.create(t, "lift-1", blastCSV(fmt.Sprintf("%s,signup-form,%s,Ali", phone, fresh),
		blastRowFor("966500000002", "Sara")))
	require.NoError(t, env.svc.RemoveOptOut(env.ctxA, env.actorA, phone))

	// Redelivery of the same invalid-timestamp STOP later: receipt
	// time must not move it past the lift.
	require.NoError(t, ingest.Ingest(ctx, stopEvt()))
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}",
		blastCSV(fmt.Sprintf("%s,signup-form,%s,Ali", phone, fresh)))
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount,
		"redelivered invalid-timestamp STOP must not flip the documented lift")
}

// LID identity parity: a LID-keyed STOP paired with the phone only
// in cached_messages (no blast_lid_links row) blocks preview,
// create, send and the away reply identically.
func TestBlastRound4LIDIdentityParityPreviewCreateSendAway(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	phone, lid := "966500000001", "123456789"
	// Cached addressing pair only (no link row).
	_, err := env.st.UpsertCachedMessages(ctx, env.tenantA.ID, []store.CachedMessage{{
		ConnectionID: "", DeviceID: inboxDevA, ChatJID: lid + "@lid",
		ID: "lid-pair-1", SenderJID: phone + "@s.whatsapp.net",
		Content: "hello", TimestampMs: env.now.UnixMilli(),
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	// LID-keyed STOP.
	require.NoError(t, env.st.RecordBlastOptOutPendingAt(ctx, env.tenantA.ID,
		"lid:"+lid, "stop", "fp-lid-parity", inboxDevA, "", env.now.Add(-time.Hour)))
	_, err = env.st.FinalizeBlastOptOutPending(ctx, env.tenantA.ID, "lid:"+lid)
	require.NoError(t, err)

	csvText := blastCSV(blastRowFor(phone, "Ali"), blastRowFor("966500000002", "Sara"))
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "", "Hi {{name}}", csvText)
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount, "preview: cached-pair LID STOP blocks the phone")
	require.Equal(t, "opted_out", preview.Excluded[0].Reason)

	campaign := env.create(t, "lid-parity-1", csvText)
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	byPhone := map[string]string{}
	for _, r := range recipients {
		byPhone[r.Phone] = r.Status
	}
	require.Equal(t, "skipped_optout", byPhone[phone], "create: same exclusion")
	env.svc.RunBlastTick(ctx, env.now)
	require.Equal(t, 1, env.sender.uniqueSends(), "send: only the non-stopped recipient")

	// Away: a LID chat with this STOP gets no away reply scheduled.
	awaySender := &fakeAwaySender{}
	bh := service.NewBusinessHoursService(env.st, env.devices, awaySender, nil,
		service.WithBusinessHoursNow(func() time.Time { return env.now }))
	pending, err := bh.MaybeScheduleAwayReply(ctx, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: inboxDevA, ConnectionID: "", ChatJID: lid + "@lid",
		SenderJID: lid + "@lid", EventTimestampMs: env.now.UnixMilli(),
	})
	require.NoError(t, err)
	require.Nil(t, pending, "away: LID chat with STOP is never scheduled")
	require.Empty(t, awaySender.sends)
}

// Re-authorization on every return path: demoting the super-admin
// after creation refuses replay return, get, list, resume — and a
// demotion landing on the concurrent-conflict path refuses too.
func TestBlastRound4DemotionRefusesEveryReturnPath(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	csvText := blastCSV(blastRowFor("966500000001", "Ali"))
	in := env.withPreview(t, service.BlastCampaignInput{
		Name: "Promo", DeviceID: inboxDevA, Template: "Hi {{name}}",
		CSVText: csvText, IdempotencyKey: "demote-1",
	})
	campaign, _, err := env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.NoError(t, err)

	// Demote the actor in the DB (session claim stays stale).
	_, err = env.st.ExecForTest(ctx,
		`UPDATE users SET role = 'admin', tenant_id = ? WHERE id = ?`,
		env.tenantA.ID, env.superUser.ID)
	require.NoError(t, err)

	_, _, err = env.svc.CreateCampaign(env.ctxA, env.actorA, in)
	require.ErrorIs(t, err, service.ErrBlastForbidden, "replay return after demotion")
	_, _, _, err = env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.ErrorIs(t, err, service.ErrBlastForbidden, "get after demotion")
	_, _, err = env.svc.ListCampaigns(env.ctxA, env.actorA, 10, 0)
	require.ErrorIs(t, err, service.ErrBlastForbidden, "list after demotion")
	_, err = env.svc.ResumeCampaign(env.ctxA, env.actorA, campaign.ID)
	require.ErrorIs(t, err, service.ErrBlastForbidden, "resume after demotion")
	_, err = env.svc.PauseCampaign(env.ctxA, env.actorA, campaign.ID)
	require.ErrorIs(t, err, service.ErrBlastForbidden, "pause after demotion")
}

// Cancel and STOP landing DURING a fake gateway call cancel the
// send context (watcher), terminalize outcome_unknown, never
// resent. (Pause mid-call is covered in round 3.)
func TestBlastRound4CancelAndStopDuringGatewayCall(t *testing.T) {
	for _, mode := range []string{"cancel", "stop"} {
		t.Run(mode, func(t *testing.T) {
			env := newBlastEnv(t)
			env.enableBlast(t, 100, 300, 200)
			ctx := context.Background()
			campaign := env.create(t, "midcall-"+mode,
				blastCSV(blastRowFor("966500000001", "Ali")))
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
			if mode == "cancel" {
				_, err := env.svc.CancelCampaign(env.ctxA, env.actorA, campaign.ID)
				require.NoError(t, err)
			} else {
				_, _, err := env.svc.AddOptOut(env.ctxA, env.actorA, "966500000001", "stop")
				require.NoError(t, err)
			}
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("engine tick did not finish after mid-call " + mode)
			}
			_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
			require.NoError(t, err)
			require.Len(t, recipients, 1)
			require.Equal(t, "failed", recipients[0].Status)
			require.Contains(t, recipients[0].Error, "outcome_unknown")
			// Never resent on a later tick.
			engine.RunBlastTick(ctx, env.now.Add(time.Hour))
			_, recipients, _, err = env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
			require.NoError(t, err)
			require.Equal(t, "failed", recipients[0].Status)
		})
	}
}

// Operational journey: preview->create embedded, STOP survives a
// restart (new service over the same DB), unknown outcome is never
// resent after restart.
func TestBlastRound4JourneyStopAfterRestartUnknownNotResent(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	// Embedded preview->create journey.
	campaign := env.create(t, "journey-1", blastCSV(
		blastRowFor("966500000001", "Ali"), blastRowFor("966500000002", "Sara")))
	require.Equal(t, "", campaign.ConnectionID)
	require.Equal(t, inboxDevA, campaign.DeviceID)

	// STOP for Sara, then "restart": a fresh BlastService/engine
	// over the same store still honors it.
	_, _, err := env.svc.AddOptOut(env.ctxA, env.actorA, "966500000002", "stop")
	require.NoError(t, err)
	restarted := service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }))
	restarted.RunBlastTick(ctx, env.now)
	restarted.RunBlastTick(ctx, env.now.Add(2*time.Minute))
	require.Equal(t, 1, env.sender.uniqueSends(), "only Ali; Sara's STOP survived restart")
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	byPhone := map[string]string{}
	for _, r := range recipients {
		byPhone[r.Phone] = r.Status
	}
	require.Equal(t, "sent", byPhone["966500000001"])
	require.Equal(t, "skipped_optout", byPhone["966500000002"])
}

// Lists: empty, full page, and beyond-100 pagination totals.
func TestBlastRound4ListsEmptyFullBeyond100(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 500, 2000, 500)
	// Empty.
	campaigns, total, err := env.svc.ListCampaigns(env.ctxA, env.actorA, 100, 0)
	require.NoError(t, err)
	require.Empty(t, campaigns)
	require.Zero(t, total)
	optOuts, total, err := env.svc.ListOptOuts(env.ctxA, env.actorA, 100, 0)
	require.NoError(t, err)
	require.Empty(t, optOuts)
	require.Zero(t, total)

	// 105 opt-outs: page 1 full (100), page 2 the remaining 5,
	// total exact on both.
	for i := 0; i < 105; i++ {
		_, _, err := env.svc.AddOptOut(env.ctxA, env.actorA,
			fmt.Sprintf("9665%08d", i), "bulk")
		require.NoError(t, err)
	}
	page1, total, err := env.svc.ListOptOuts(env.ctxA, env.actorA, 100, 0)
	require.NoError(t, err)
	require.Len(t, page1, 100)
	require.Equal(t, 105, total)
	page2, total, err := env.svc.ListOptOuts(env.ctxA, env.actorA, 100, 100)
	require.NoError(t, err)
	require.Len(t, page2, 5)
	require.Equal(t, 105, total)
	// Beyond the end: empty page, total still exact.
	page3, total, err := env.svc.ListOptOuts(env.ctxA, env.actorA, 100, 500)
	require.NoError(t, err)
	require.Empty(t, page3)
	require.Equal(t, 105, total)
}
