package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 20 (Instinct on #290, 19:06 Cairo 2026-12-19): the away
// sender must be bound end-to-end to the pending row's stored
// (connection_id, device_id) pair — the pair the device-pause
// watcher checked — and a pending-row delete failure must never
// silently reschedule the reply. Fake gateways/senders only;
// Blast stays gate-locked.

// The stored embedded device disappears and a remote gateway holds
// the SAME storage id: the away reply must refuse, with zero sends
// on either pair (no substitution).
func TestBlastRound20AwayRefusesPairSubstitution(t *testing.T) {
	env := newSendEnv(t)
	ctx := context.Background()

	var remoteSends atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{
			"version": "1.0.0", "os": "linux", "base_path": "",
			"max_file_size": 100, "max_video_size": 200, "max_image_size": 50,
		})
	})
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "1111111111", "state": "logged_in",
				"jid": inboxDevA, "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/send/message", func(w http.ResponseWriter, r *http.Request) {
		remoteSends.Add(1)
		writeGowaEnvelope(w, map[string]any{"message_id": "remote-msg", "status": "sent"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, err := env.ienv.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "Substitute GW", URL: srv.URL, Username: "gowa-user", Password: "gowa-pass", Enabled: true,
	})
	require.NoError(t, err)

	bh := service.NewBusinessHoursService(env.st, env.devices,
		service.SendServiceAwayReplySender{Send: env.svc}, nil,
		service.WithBusinessHoursNow(func() time.Time { return time.UnixMilli(bhMondayMs) }),
		service.WithBusinessHoursRand(func() float64 { return 0 }),
	)
	defer bh.Stop()
	_, err = bh.UpdateSettings(env.ctxA, &store.SessionUser{}, inboxDevA, "", bhInput())
	require.NoError(t, err)
	pending, err := bh.MaybeScheduleAwayReply(ctx, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: inboxDevA, ChatJID: inboxChatA1, SenderJID: inboxChatA1,
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.Equal(t, "", pending.ConnectionID, "stored pair is the embedded pair")

	// The stored embedded device disappears; only the remote
	// gateway holding the same storage id remains.
	require.NoError(t, env.ienv.fake.RemoveDevice(ctx, "main-a"))

	outcome, err := bh.FirePendingAwayReply(ctx, pending.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplyFailed, outcome,
		"stored pair gone: refuse instead of substituting another pair")
	text, _, _ := env.sender.calls()
	require.Zero(t, text, "zero embedded sends")
	require.Zero(t, remoteSends.Load(), "zero sends via the substitute remote pair")
}

// The existing-chat condition is unchanged by exact-pair binding:
// an away send to a chat with no existing conversation on the
// stored pair still refuses (allowNewChat stays Blast-only).
func TestBlastRound20AwayKeepsExistingChatCondition(t *testing.T) {
	env := newSendEnv(t)
	adapter := service.SendServiceAwayReplySender{Send: env.svc}
	_, err := adapter.SendAwayReply(context.Background(), env.tenantA.ID, "", inboxDevA,
		"9999999999@s.whatsapp.net", "away", "away-reply-new-chat")
	require.Error(t, err, "no existing conversation: away send refuses")
	text, _, _ := env.sender.calls()
	require.Zero(t, text, "zero sends to a new chat")
}

// Delete failure after a successful send: the error surfaces
// (not a clean "sent"), the claimed row survives but is never
// re-armed and never re-fired — no reschedule, no second send.
func TestBlastRound20AwayDeleteFailureNeverReschedules(t *testing.T) {
	env := newSendEnv(t)
	ctx := context.Background()
	sender := &fakeAwaySender{}
	bh := service.NewBusinessHoursService(env.st, env.devices, sender, nil,
		service.WithBusinessHoursNow(func() time.Time { return time.UnixMilli(bhMondayMs) }),
		service.WithBusinessHoursRand(func() float64 { return 0 }),
	)
	defer bh.Stop()
	_, err := bh.UpdateSettings(env.ctxA, &store.SessionUser{}, inboxDevA, "", bhInput())
	require.NoError(t, err)
	pending, err := bh.MaybeScheduleAwayReply(ctx, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: inboxDevA, ChatJID: inboxChatA1, SenderJID: inboxChatA1,
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.NotNil(t, pending)

	// Storage failure on delete only.
	_, err = env.st.ExecForTest(ctx, `
CREATE TRIGGER fail_pending_away_delete BEFORE DELETE ON pending_away_replies
BEGIN SELECT RAISE(ABORT, 'delete storage failure'); END`)
	require.NoError(t, err)

	outcome, err := bh.FirePendingAwayReply(ctx, pending.ID)
	require.Error(t, err, "delete failure surfaces, never swallowed")
	require.Equal(t, service.AwayReplyFailed, outcome)
	require.Len(t, sender.sends, 1, "the one reply went out exactly once")

	row, err := env.st.GetPendingAwayReply(ctx, pending.ID)
	require.NoError(t, err, "row survives the failed delete")
	require.NotZero(t, row.ClaimedAt, "row is claimed: it can never reschedule")

	// Never re-armed (restart path) and never re-fired.
	armed, err := bh.RearmPendingAwayReplies(ctx)
	require.NoError(t, err)
	require.Zero(t, armed, "claimed row is not re-armed")
	outcome, err = bh.FirePendingAwayReply(ctx, pending.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplyGone, outcome, "claimed row never re-fires")
	require.Len(t, sender.sends, 1, "still exactly one send")

	// Once storage recovers, boot cleanup removes the claimed row.
	_, err = env.st.ExecForTest(ctx, `DROP TRIGGER fail_pending_away_delete`)
	require.NoError(t, err)
	armed, err = bh.RearmPendingAwayReplies(ctx)
	require.NoError(t, err)
	require.Zero(t, armed)
	_, err = env.st.GetPendingAwayReply(ctx, pending.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "claimed row cleaned up at boot")
}

// Claim failure fails closed: nothing sends.
func TestBlastRound20AwayClaimFailureSendsNothing(t *testing.T) {
	env := newSendEnv(t)
	ctx := context.Background()
	sender := &fakeAwaySender{}
	bh := service.NewBusinessHoursService(env.st, env.devices, sender, nil,
		service.WithBusinessHoursNow(func() time.Time { return time.UnixMilli(bhMondayMs) }),
		service.WithBusinessHoursRand(func() float64 { return 0 }),
	)
	defer bh.Stop()
	_, err := bh.UpdateSettings(env.ctxA, &store.SessionUser{}, inboxDevA, "", bhInput())
	require.NoError(t, err)
	pending, err := bh.MaybeScheduleAwayReply(ctx, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: inboxDevA, ChatJID: inboxChatA1, SenderJID: inboxChatA1,
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.NotNil(t, pending)

	_, err = env.st.ExecForTest(ctx, `
CREATE TRIGGER fail_pending_away_claim BEFORE UPDATE OF claimed_at ON pending_away_replies
BEGIN SELECT RAISE(ABORT, 'claim storage failure'); END`)
	require.NoError(t, err)

	outcome, err := bh.FirePendingAwayReply(ctx, pending.ID)
	require.Error(t, err)
	require.Equal(t, service.AwayReplyFailed, outcome)
	require.Empty(t, sender.sends, "claim failure: zero sends (fail-closed)")
}

// Remote unmerged connection restore: a legacy (pre-027, pair
// unproven) STOP recorded on a remote connection/device pair —
// never merged into the embedded mapping — restores with its
// exact scope in both forms: it pauses that remote pair after the
// file drains and does not pause the embedded device.
func TestBlastRound20RemoteUnmergedConnectionRestore(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 500, 2000, 500)
	ctx := context.Background()
	phone, lid := "966500000777", "555007777"
	stoppedAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	line := fmt.Sprintf(
		`{"tenant_id":%q,"key":%q,"phone":%q,"lid":%q,"keyword":"stop",`+
			`"fingerprint":"fp-r20-remote","link_evidence":true,"device_id":%q,"connection_id":%q,"stopped_at_unix":%s}`+"\n",
		env.tenantA.ID, "lid:"+lid, phone, lid,
		"966500000001@s.whatsapp.net", "conn-remote-unmerged",
		strconv.FormatInt(stoppedAt.Unix(), 10))
	require.NoError(t, os.WriteFile(outboxPath(env), []byte(line), 0o600))

	env.svc.RunBlastTick(ctx, env.now)
	_, statErr := os.Stat(outboxPath(env))
	require.True(t, os.IsNotExist(statErr), "outbox drained")

	row, err := env.st.GetBlastOptOut(ctx, env.tenantA.ID, "lid:"+lid)
	require.NoError(t, err)
	require.Equal(t, "conn-remote-unmerged", row.ConnectionID,
		"restore preserves the remote connection scope")
	require.Equal(t, "966500000001@s.whatsapp.net", row.DeviceID)
	require.Equal(t, stoppedAt.Unix(), row.CreatedAt.Unix(), "original STOP instant preserved")

	pause, err := env.st.BlastUnresolvedLIDOptOut(ctx, env.tenantA.ID,
		"conn-remote-unmerged", "966500000001@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, pause, "unresolved LID pauses its remote pair after drain")
	pause, err = env.st.BlastUnresolvedLIDOptOut(ctx, env.tenantA.ID, "", inboxDevA)
	require.NoError(t, err)
	require.False(t, pause, "embedded device is not paused by the remote STOP")

	// The JSON shape used above is the outbox record shape.
	var decoded map[string]any
	require.NoError(t, json.Unmarshal([]byte(line), &decoded))
}
