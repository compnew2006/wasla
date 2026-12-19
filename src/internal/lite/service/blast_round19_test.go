package service_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 19 (Instinct 18:34 Cairo 2026-12-19 + owner decision 18:46
// Cairo: "device pause covers ALL away replies"). A Blast device
// pause (unresolved/ambiguous STOP identity scoped to the device,
// including a history-only STOP re-evaluated under ambiguity since
// round 18) suppresses every away reply from that device — schedule
// AND fire AND mid-call — not only the STOP recipient's own reply.
// Fake senders only; Blast stays gate-locked in production.
//
// Honest limit, same as the Blast mid-call watcher: cancellation is
// REQUESTED from a context-honoring sender. A request that already
// reached the gateway cannot be guaranteed recalled; the pending
// row is dropped and never retried, so the worst case is that one
// already-dispatched reply, never a second send.

// seedRound19HistoryOnlyStop drains a trusted STOP into history only
// (strictly newer consent already stands, identity proven at
// restore), exactly like round 18. Ambiguity is added by the caller.
func seedRound19HistoryOnlyStop(t *testing.T, env *blastEnv) (phone, lid string) {
	t.Helper()
	ctx := context.Background()
	phone, lid = "966500000001", "555001001"
	stoppedAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	consentAt := stoppedAt.Add(24 * time.Hour)
	_, err := env.st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, ?, ?)`,
		env.tenantA.ID, phone, consentAt.Unix(), consentAt.Unix(), consentAt.Unix())
	require.NoError(t, err)
	line := fmt.Sprintf(
		`{"tenant_id":%q,"key":%q,"phone":%q,"lid":%q,"keyword":"stop",`+
			`"fingerprint":"fp-r19-history","link_evidence":true,`+
			`"link_evidence_version":1,"device_id":%q,"stopped_at_unix":%s}`+"\n",
		env.tenantA.ID, phone, phone, lid, inboxDevA,
		strconv.FormatInt(stoppedAt.Unix(), 10))
	require.NoError(t, os.WriteFile(outboxPath(env), []byte(line), 0o600))
	env.svc.RunBlastTick(ctx, env.now)
	_, statErr := os.Stat(outboxPath(env))
	require.True(t, os.IsNotExist(statErr), "outbox drained: STOP is history-only")
	pause, err := env.st.BlastUnresolvedLIDOptOut(ctx, env.tenantA.ID, "", inboxDevA)
	require.NoError(t, err)
	require.False(t, pause, "no device pause while identity is proven")
	return phone, lid
}

func newRound19AwayService(t *testing.T, env *blastEnv, sender service.AwayReplySender) *service.BusinessHoursService {
	t.Helper()
	_, err := env.st.UpsertBusinessHoursSettings(context.Background(), env.tenantA.ID, "", inboxDevA, bhInput())
	require.NoError(t, err)
	svc := service.NewBusinessHoursService(env.st, env.devices, sender, nil,
		service.WithBusinessHoursNow(func() time.Time { return time.UnixMilli(bhMondayMs) }),
		service.WithBusinessHoursRand(func() float64 { return 0 }),
	)
	t.Cleanup(svc.Stop)
	return svc
}

// otherChat is a customer OUTSIDE the STOP identity set entirely.
const round19OtherChat = "966500000002@s.whatsapp.net"

func scheduleRound19Away(t *testing.T, env *blastEnv, bh *service.BusinessHoursService) *store.PendingAwayReply {
	t.Helper()
	pending, err := bh.MaybeScheduleAwayReply(context.Background(), env.tenantA.ID, service.InboundAwayReply{
		DeviceID: inboxDevA, ChatJID: round19OtherChat, SenderJID: round19OtherChat,
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	return pending
}

// Away SCHEDULE under history-only STOP + ambiguity: a customer
// outside the STOP identity gets no away reply from the paused
// device (owner decision 18:46), zero fake sends.
func TestBlastRound19AwayScheduleSuppressedByDevicePause(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 500, 2000, 500)
	ctx := context.Background()
	_, lid := seedRound19HistoryOnlyStop(t, env)
	sender := &fakeAwaySender{}
	bh := newRound19AwayService(t, env, sender)

	// Before ambiguity the same customer schedules normally.
	pending := scheduleRound19Away(t, env, bh)
	require.NotNil(t, pending, "no pause yet: away reply schedules")
	_, err := env.st.DeletePendingAwayReply(ctx, env.tenantA.ID, pending.ID)
	require.NoError(t, err)
	// Clear the 12h cooldown reservation the schedule just made.
	_, err = env.st.ExecForTest(ctx, `DELETE FROM away_reply_log WHERE tenant_id = ?`, env.tenantA.ID)
	require.NoError(t, err)

	// Ambiguity appears: history STOP pauses the device.
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, "966500000099", lid))
	pause, err := env.st.BlastUnresolvedLIDOptOut(ctx, env.tenantA.ID, "", inboxDevA)
	require.NoError(t, err)
	require.True(t, pause, "device paused under history STOP + ambiguity")

	pending = scheduleRound19Away(t, env, bh)
	require.Nil(t, pending, "device pause covers ALL away replies, not only the STOP recipient")
	require.Empty(t, sender.sends, "zero fake away sends under device pause")
	rows, err := env.st.ListPendingAwayReplies(ctx)
	require.NoError(t, err)
	require.Empty(t, rows, "nothing pending under device pause")
}

// Away FIRE under history-only STOP + ambiguity: a reply scheduled
// before the ambiguity appeared is cancelled at fire time, zero
// fake sends, pending row dropped.
func TestBlastRound19AwayFireSuppressedByDevicePause(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 500, 2000, 500)
	ctx := context.Background()
	_, lid := seedRound19HistoryOnlyStop(t, env)
	sender := &fakeAwaySender{}
	bh := newRound19AwayService(t, env, sender)

	pending := scheduleRound19Away(t, env, bh)
	require.NotNil(t, pending)

	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, "966500000099", lid))
	outcome, err := bh.FirePendingAwayReply(ctx, pending.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplyCancelled, outcome,
		"device pause withdraws an already-scheduled away reply at fire time")
	require.Empty(t, sender.sends, "zero fake away sends under device pause")
	_, err = env.st.GetPendingAwayReply(ctx, pending.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "pending row dropped")
}

// blockingAwaySender blocks inside the gateway call until its
// context is cancelled (a context-honoring sender) or released.
type blockingAwaySender struct {
	entered   chan struct{}
	release   chan struct{}
	once      sync.Once
	completed atomic.Int32
	cancelled atomic.Bool
}

func (b *blockingAwaySender) SendAwayReply(ctx context.Context, _, _, _, _, _, _ string) (string, error) {
	b.once.Do(func() { close(b.entered) })
	select {
	case <-ctx.Done():
		b.cancelled.Store(true)
		return "", ctx.Err()
	case <-b.release:
		b.completed.Add(1)
		return "away-msg-blocked", nil
	}
}

// Ambiguity appearing DURING an away gateway call: the mid-call
// watcher requests cancellation, the reply never completes, the
// pending row is dropped and never retried. (A request already
// dispatched to a real gateway cannot be guaranteed recalled —
// see file header; this fake honors cancellation before dispatch.)
func TestBlastRound19AwayMidCallAmbiguityCancels(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 500, 2000, 500)
	ctx := context.Background()
	_, lid := seedRound19HistoryOnlyStop(t, env)
	sender := &blockingAwaySender{entered: make(chan struct{}), release: make(chan struct{})}
	bh := newRound19AwayService(t, env, sender)

	pending := scheduleRound19Away(t, env, bh)
	require.NotNil(t, pending)

	type fireResult struct {
		outcome service.AwayReplyOutcome
		err     error
	}
	done := make(chan fireResult, 1)
	go func() {
		outcome, err := bh.FirePendingAwayReply(ctx, pending.ID)
		done <- fireResult{outcome, err}
	}()
	<-sender.entered
	// Ambiguity lands mid-call: history STOP now pauses the device.
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, "966500000099", lid))
	select {
	case res := <-done:
		require.NoError(t, res.err)
		require.Equal(t, service.AwayReplyCancelled, res.outcome,
			"mid-call device pause cancels the away reply")
	case <-time.After(10 * time.Second):
		close(sender.release) // unblock so the test can report, not hang
		<-done
		t.Fatal("away watcher did not cancel when ambiguity appeared mid-call")
	}
	require.True(t, sender.cancelled.Load(), "cancellation was requested from the sender")
	require.Zero(t, sender.completed.Load(), "zero completed fake away sends")
	_, err := env.st.GetPendingAwayReply(ctx, pending.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "pending row dropped, never retried")
}

// countingBlockingBlastSender blocks inside the gateway call until
// cancelled and counts every call, so "zero additional sends" is
// measured, not assumed.
type countingBlockingBlastSender struct {
	entered chan struct{}
	once    sync.Once
	calls   atomic.Int32
}

func (b *countingBlockingBlastSender) SendBlastText(ctx context.Context, _, _, _, _, _ string) (service.SendResult, error) {
	b.calls.Add(1)
	b.once.Do(func() { close(b.entered) })
	<-ctx.Done()
	return service.SendResult{}, ctx.Err()
}

// Blast watcher, ambiguity DURING the gateway call (round 19 item
// 2): history-only STOP + ambiguity appearing mid-call cancels the
// send context, the recipient terminalizes outcome_unknown and is
// never resent — zero additional gateway calls on later ticks.
// (Cancellation is requested; a request already dispatched to a
// real gateway cannot be guaranteed recalled — outcome_unknown is
// exactly that honest state, and it is never resent.)
func TestBlastRound19WatcherAmbiguityDuringGatewayCallCancels(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 500, 2000, 500)
	ctx := context.Background()
	_, lid := seedRound19HistoryOnlyStop(t, env)

	// Recipient is OUTSIDE the STOP identity; only the device
	// pause can stop this send.
	campaign := env.create(t, "r19-watcher-ambiguity",
		blastCSV(blastRowFor("966500000002", "Sara")))

	sender := &countingBlockingBlastSender{entered: make(chan struct{})}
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
	require.Equal(t, int32(1), sender.calls.Load(), "one gateway call in flight")
	// Ambiguity lands mid-call.
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, "966500000099", lid))
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Blast watcher did not cancel when ambiguity appeared mid-call")
	}
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Len(t, recipients, 1)
	require.Equal(t, "failed", recipients[0].Status)
	require.Contains(t, recipients[0].Error, "outcome_unknown")
	require.Contains(t, recipients[0].Error, "cancelled mid-call")

	// Never resent: later ticks make zero additional gateway calls.
	engine.RunBlastTick(ctx, env.now.Add(time.Hour))
	engine.RunBlastTick(ctx, env.now.Add(2*time.Hour))
	require.Equal(t, int32(1), sender.calls.Load(), "zero additional sends after mid-call cancel")
	_, recipients, _, err = env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "failed", recipients[0].Status, "still terminal, never resent")
}
