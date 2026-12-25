package service_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"sync"
	"testing"
	"time"

	domainChat "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chat"
	domainMessage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/message"
	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/stretchr/testify/require"
)

// realFileHeader builds a multipart FileHeader backed by real bytes
// (synthetic headers have no readable content and are now rejected).
func realFileHeader(t *testing.T, filename, contentType string, content []byte) *multipart.FileHeader {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
	h.Set("Content-Type", contentType)
	part, err := w.CreatePart(h)
	require.NoError(t, err)
	_, err = part.Write(content)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	req, err := http.NewRequest(http.MethodPost, "/", &buf)
	require.NoError(t, err)
	req.Header.Set("Content-Type", w.FormDataContentType())
	require.NoError(t, req.ParseMultipartForm(1<<20))
	fh := req.MultipartForm.File["file"][0]
	return fh
}

func sizedBytes(n int, b byte) []byte { return bytes.Repeat([]byte{b}, n) }

// PR6 (send/WS) send tests: fake GOWA send/message/chat usecases; the
// service delegates to them and owns idempotency, tenancy, quotas and
// the Lite cache writes. Mirrors Lite server/services/
// inbox-message-send.ts (Task 0.4/R1 idempotency) and the PR5 inbox env.

type fakeSender struct {
	mu            sync.Mutex
	textCalls     int
	lastText      domainSend.MessageRequest
	texts         []string // every dispatched text, in call order
	mediaKind     string   // image | video | audio | file
	lastCaption   string
	mediaCalls    int
	forwardCalls  int
	pollCalls     int
	lastPoll      domainSend.PollRequest
	linkCalls     int
	lastLink      domainSend.LinkRequest
	presenceCalls int
	lastPresence  domainSend.ChatPresenceRequest
	lastVideo     domainSend.VideoRequest
	lastForward   domainSend.ForwardRequest
	err           error
	timeout       bool
	nextID        string
	panicWith     any           // when set, SendText panics with this value
	delay         time.Duration // quota-race tests: widen check→account window
}

func (f *fakeSender) SendText(_ context.Context, req domainSend.MessageRequest) (domainSend.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.textCalls++
	f.lastText = req
	f.texts = append(f.texts, req.Message)
	if f.panicWith != nil {
		panic(f.panicWith)
	}
	if f.timeout {
		return domainSend.GenericResponse{}, context.DeadlineExceeded
	}
	if f.err != nil {
		return domainSend.GenericResponse{}, f.err
	}
	id := f.nextID
	if id == "" {
		id = fmt.Sprintf("3EB0SEND%d", f.textCalls)
	}
	return domainSend.GenericResponse{MessageID: id, Status: "sent"}, nil
}

func (f *fakeSender) sendMedia(kind string) (domainSend.GenericResponse, error) {
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mediaKind = kind
	f.mediaCalls++
	if f.timeout {
		return domainSend.GenericResponse{}, context.DeadlineExceeded
	}
	if f.err != nil {
		return domainSend.GenericResponse{}, f.err
	}
	return domainSend.GenericResponse{MessageID: "3EB0MEDIA", Status: "sent"}, nil
}

func (f *fakeSender) SendImage(_ context.Context, req domainSend.ImageRequest) (domainSend.GenericResponse, error) {
	f.mu.Lock()
	f.lastCaption = req.Caption
	f.mu.Unlock()
	return f.sendMedia("image")
}
func (f *fakeSender) SendFile(_ context.Context, req domainSend.FileRequest) (domainSend.GenericResponse, error) {
	f.mu.Lock()
	f.lastCaption = req.Caption
	f.mu.Unlock()
	return f.sendMedia("file")
}
func (f *fakeSender) SendVideo(_ context.Context, req domainSend.VideoRequest) (domainSend.GenericResponse, error) {
	f.mu.Lock()
	f.lastCaption = req.Caption
	f.lastVideo = req
	f.mu.Unlock()
	return f.sendMedia("video")
}
func (f *fakeSender) SendAudio(_ context.Context, _ domainSend.AudioRequest) (domainSend.GenericResponse, error) {
	return f.sendMedia("audio")
}
func (f *fakeSender) SendSticker(_ context.Context, _ domainSend.StickerRequest) (domainSend.GenericResponse, error) {
	return domainSend.GenericResponse{}, errors.New("fakeSender: no stickers")
}
func (f *fakeSender) SendForward(_ context.Context, req domainSend.ForwardRequest) (domainSend.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forwardCalls++
	f.lastForward = req
	if f.err != nil {
		return domainSend.GenericResponse{}, f.err
	}
	return domainSend.GenericResponse{MessageID: "3EB0FWD", Status: "sent"}, nil
}

func (f *fakeSender) SendPoll(_ context.Context, req domainSend.PollRequest) (domainSend.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pollCalls++
	f.lastPoll = req
	if f.timeout {
		return domainSend.GenericResponse{}, context.DeadlineExceeded
	}
	if f.err != nil {
		return domainSend.GenericResponse{}, f.err
	}
	return domainSend.GenericResponse{MessageID: "3EB0POLL", Status: "sent"}, nil
}

func (f *fakeSender) SendLink(_ context.Context, req domainSend.LinkRequest) (domainSend.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.linkCalls++
	f.lastLink = req
	if f.timeout {
		return domainSend.GenericResponse{}, context.DeadlineExceeded
	}
	if f.err != nil {
		return domainSend.GenericResponse{}, f.err
	}
	return domainSend.GenericResponse{MessageID: "3EB0LINK", Status: "sent"}, nil
}

func (f *fakeSender) SendChatPresence(_ context.Context, req domainSend.ChatPresenceRequest) (domainSend.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.presenceCalls++
	f.lastPresence = req
	if f.err != nil {
		return domainSend.GenericResponse{}, f.err
	}
	return domainSend.GenericResponse{Status: "ok"}, nil
}

func (f *fakeSender) calls() (text, media, forward int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.textCalls, f.mediaCalls, f.forwardCalls
}

type fakeMessenger struct {
	mu            sync.Mutex
	reactCalls    int
	lastReaction  domainMessage.ReactionRequest
	revokeCalls   int
	lastRevoke    domainMessage.RevokeRequest
	updateCalls   int
	pollVoteCalls int
	lastPollVote  domainMessage.PollVoteRequest
	lastUpdate    domainMessage.UpdateMessageRequest
	err           error
}

func (f *fakeMessenger) ReactMessage(_ context.Context, req domainMessage.ReactionRequest) (domainMessage.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactCalls++
	f.lastReaction = req
	if f.err != nil {
		return domainMessage.GenericResponse{}, f.err
	}
	return domainMessage.GenericResponse{Status: "ok"}, nil
}

func (f *fakeMessenger) RevokeMessage(_ context.Context, req domainMessage.RevokeRequest) (domainMessage.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revokeCalls++
	f.lastRevoke = req
	if f.err != nil {
		return domainMessage.GenericResponse{}, f.err
	}
	return domainMessage.GenericResponse{Status: "ok"}, nil
}

func (f *fakeMessenger) UpdateMessage(_ context.Context, req domainMessage.UpdateMessageRequest) (domainMessage.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updateCalls++
	f.lastUpdate = req
	if f.err != nil {
		return domainMessage.GenericResponse{}, f.err
	}
	return domainMessage.GenericResponse{Status: "ok"}, nil
}

func (f *fakeMessenger) PollVote(_ context.Context, req domainMessage.PollVoteRequest) (domainMessage.GenericResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pollVoteCalls++
	f.lastPollVote = req
	if f.err != nil {
		return domainMessage.GenericResponse{}, f.err
	}
	return domainMessage.GenericResponse{Status: "ok"}, nil
}

type fakeChatter struct {
	mu        sync.Mutex
	calls     int
	lastCount int
	err       error
}

func (f *fakeChatter) RequestChatHistory(_ context.Context, req domainChat.RequestChatHistoryRequest) (domainChat.RequestChatHistoryResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.lastCount = req.Count
	if f.err != nil {
		return domainChat.RequestChatHistoryResponse{}, f.err
	}
	return domainChat.RequestChatHistoryResponse{Status: "ok", ChatJID: req.ChatJID, RequestedCount: req.Count}, nil
}

type sendEnv struct {
	ienv        *inboxEnv
	st          *store.Store
	devices     *service.DeviceService
	inbox       *service.InboxService
	svc         *service.SendService
	sender      *fakeSender
	messenger   *fakeMessenger
	chatter     *fakeChatter
	ctxA        context.Context
	ctxB        context.Context
	tenantA     *store.Tenant
	tenantB     *store.Tenant
	userA       *store.User
	userB       *store.User
	broadcasts  []ws.WsEvent
	broadcastMu sync.Mutex
}

func newSendEnv(t *testing.T) *sendEnv {
	t.Helper()
	// Reuse the PR5 inbox env (seeded chats, two tenants, two devices).
	ienv := newInboxEnv(t)
	sender := &fakeSender{}
	messenger := &fakeMessenger{}
	chatter := &fakeChatter{}
	env := &sendEnv{
		ienv: ienv,
		st:   ienv.st, devices: ienv.devices, inbox: ienv.svc,
		sender: sender, messenger: messenger, chatter: chatter,
		ctxA: ienv.ctxA, ctxB: ienv.ctxB,
		tenantA: ienv.tenantA, tenantB: ienv.tenantB,
		userA: ienv.userA, userB: ienv.userB,
	}
	hub := &fakeBroadcaster{onBroadcast: func(tenantID string, ev ws.WsEvent) {
		env.broadcastMu.Lock()
		defer env.broadcastMu.Unlock()
		env.broadcasts = append(env.broadcasts, ev)
	}}
	env.svc = service.NewSendService(ienv.st, service.NewTenantService(ienv.st), ienv.devices, ienv.gateways, ienv.svc,
		sender, messenger, chatter, hub,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })
	// User sends fail closed without a policy enforcer (S2); the
	// default test wiring is permissive, policy tests wire the
	// real LifecycleService enforcer (send_policy_test.go).
	env.svc.SetPolicyEnforcer(func(context.Context, int64, string, string, string) error { return nil })
	return env
}

// fakeBroadcaster records tenant-scoped broadcasts for send-service tests.
type fakeBroadcaster struct {
	onBroadcast func(tenantID string, ev ws.WsEvent)
}

func (f *fakeBroadcaster) Broadcast(tenantID string, ev ws.WsEvent) {
	if f.onBroadcast != nil {
		f.onBroadcast(tenantID, ev)
	}
}
func (f *fakeBroadcaster) BroadcastBridgeStatus() {}

func (e *sendEnv) broadcastCount() int {
	e.broadcastMu.Lock()
	defer e.broadcastMu.Unlock()
	return len(e.broadcasts)
}

func TestSendTextIdempotentResend(t *testing.T) {
	env := newSendEnv(t)

	res1, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-1")
	require.NoError(t, err)
	require.Equal(t, "sent", res1.Status)
	require.NotEmpty(t, res1.MessageID)

	// Same idempotency key → the stored result replays, no second gateway call.
	res2, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-1")
	require.NoError(t, err)
	require.Equal(t, res1.MessageID, res2.MessageID)
	require.Equal(t, res1.Status, res2.Status)
	text, _, _ := env.sender.calls()
	require.Equal(t, 1, text)

	// A different key is a new send.
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello again", "", "key-2")
	require.NoError(t, err)
	text, _, _ = env.sender.calls()
	require.Equal(t, 2, text)

	// The sent message is cached as from-me and the chat is marked read.
	got, err := env.st.GetCachedMessage(context.Background(), env.tenantA.ID, "", inboxDevA, inboxChatA1, res1.MessageID)
	require.NoError(t, err)
	require.True(t, got.IsFromMe)
	require.Equal(t, "hello", got.Content)
}

func TestSendTextInProgressAndConflict(t *testing.T) {
	env := newSendEnv(t)
	ctx := context.Background()

	// Claim the key directly (a send in flight): the service refuses.
	_, _, err := env.st.ClaimIdempotencyKey(ctx, env.tenantA.ID, "key-busy", store.IdempotencyMeta{
		UserID: env.userA.ID, DeviceID: inboxDevA, ChatJID: inboxChatA1, ConnectionID: "", Kind: "text",
	})
	require.NoError(t, err)
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hi", "", "key-busy")
	require.Error(t, err)
	// Direct claim carries no content hash (legacy/unbound): the
	// content-bound send conflicts rather than replaying blindly.
	require.ErrorIs(t, err, service.ErrIdempotencyConflict)

	// Same key for a different chat → conflict.
	_, _, err = env.st.ClaimIdempotencyKey(ctx, env.tenantA.ID, "key-x", store.IdempotencyMeta{
		UserID: env.userA.ID, DeviceID: inboxDevA, ChatJID: inboxChatA1, ConnectionID: "", Kind: "text",
	})
	require.NoError(t, err)
	require.NoError(t, env.st.CompleteIdempotencyKey(ctx, env.tenantA.ID, "key-x", "sent",
		&store.IdempotencyResult{MessageID: "3EB0X", Status: "sent"}))
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA2, "", "hi", "", "key-x")
	require.Error(t, err)
	require.ErrorIs(t, err, service.ErrIdempotencyConflict)
}

func TestSendTextTimeoutIsUnknownNotResent(t *testing.T) {
	env := newSendEnv(t)
	env.sender.timeout = true

	// A gateway timeout is 'unknown': the message may already have gone
	// out, so the key must never resend — it replays 'unknown'.
	res, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-t")
	require.NoError(t, err)
	require.Equal(t, "unknown", res.Status)
	require.Equal(t, "", res.MessageID)

	res2, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-t")
	require.NoError(t, err)
	require.Equal(t, "unknown", res2.Status)
	text, _, _ := env.sender.calls()
	require.Equal(t, 1, text)
}

func TestSendTextFailedMayRetry(t *testing.T) {
	env := newSendEnv(t)
	// A definitive rejection (validation) is 'failed' and may
	// re-attempt. An ambiguous error is 'unknown' instead — see
	// TestSendAmbiguousErrorIsUnknownNotResent.
	env.sender.err = pkgError.ValidationError("invalid phone")

	_, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-f")
	require.Error(t, err)

	// A gateway-rejected send may re-attempt under the same key.
	env.sender.err = nil
	res, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-f")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	text, _, _ := env.sender.calls()
	require.Equal(t, 2, text)
}

func TestSendCrossTenantIs404(t *testing.T) {
	env := newSendEnv(t)

	// Tenant A sending on tenant B's device → 404 (never reveal B's device).
	_, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevB, inboxChatB1, "", "hi", "", "key-9")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Unknown device → 404 as well.
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, "000@s.whatsapp.net", inboxChatA1, "", "hi", "", "key-10")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Empty message → 400 validation.
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "   ", "", "key-11")
	var vErr *service.ValidationError
	require.ErrorAs(t, err, &vErr)

	// Unknown chat on a known device → 404 (remote-mutation decision R15:
	// embedded sends verify chat existence before the gateway call).
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, "0000000000@s.whatsapp.net", "", "hi", "", "key-12")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestSendMediaQuotaAndRouting(t *testing.T) {
	env := newSendEnv(t)

	// Tenant A's plan in the inbox env has quota 0 = unlimited, so give
	// tenant B a 100-byte plan and send on B's device instead.
	plan := mustPlan(t, env.st, 0, 0, 100)
	require.NoError(t, env.st.UpdateTenant(context.Background(), &store.Tenant{
		ID: env.tenantB.ID, Name: env.tenantB.Name, PlanID: plan.ID,
	}))
	_ = plan

	// A 200-byte upload against a 100-byte quota → quota error naming the limit.
	file := realFileHeader(t, "big.png", "image/png", sizedBytes(200, 1))
	_, err := env.svc.SendMedia(env.ctxB, env.userB.ID, inboxDevB, inboxChatB1, "", service.MediaUpload{
		File: file, Filename: "big.png", MIMEType: "image/png", Caption: "",
	}, "key-m1")
	require.Error(t, err)
	var qErr *service.QuotaError
	require.ErrorAs(t, err, &qErr)
	require.Equal(t, int64(100), qErr.Limit)
	_, media, _ := env.sender.calls()
	require.Equal(t, 0, media)

	// A small image routes to SendImage and counts against the quota.
	small := realFileHeader(t, "a.png", "image/png", sizedBytes(50, 2))
	res, err := env.svc.SendMedia(env.ctxB, env.userB.ID, inboxDevB, inboxChatB1, "", service.MediaUpload{
		File: small, Filename: "a.png", MIMEType: "image/png", Caption: "hi",
	}, "key-m2")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	require.Equal(t, "image", env.sender.mediaKind)
	used, err := env.st.StorageUsage(context.Background(), env.tenantB.ID)
	require.NoError(t, err)
	require.Equal(t, int64(50), used)

	// Same key replays without a second upload or double quota charge.
	_, err = env.svc.SendMedia(env.ctxB, env.userB.ID, inboxDevB, inboxChatB1, "", service.MediaUpload{
		File: small, Filename: "a.png", MIMEType: "image/png", Caption: "hi",
	}, "key-m2")
	require.NoError(t, err)
	_, media, _ = env.sender.calls()
	require.Equal(t, 1, media)
	used, err = env.st.StorageUsage(context.Background(), env.tenantB.ID)
	require.NoError(t, err)
	require.Equal(t, int64(50), used)

	// Oversize upload (over Lite's 20 MiB cap) → 413-style validation error.
	huge := &multipart.FileHeader{Filename: "h.mp4", Size: 21 * 1024 * 1024}
	_, err = env.svc.SendMedia(env.ctxB, env.userB.ID, inboxDevB, inboxChatB1, "", service.MediaUpload{
		File: huge, Filename: "h.mp4", MIMEType: "video/mp4",
	}, "key-m3")
	require.Error(t, err)
	var vErr2 *service.ValidationError
	require.ErrorAs(t, err, &vErr2)
}

func TestSendMediaRoutesByMime(t *testing.T) {
	env := newSendEnv(t)
	ctx := env.ctxA

	for _, tc := range []struct {
		mime, want string
	}{
		{"video/mp4", "video"},
		{"audio/ogg", "audio"},
		{"application/pdf", "file"},
	} {
		fh := realFileHeader(t, "f.bin", tc.mime, sizedBytes(10, 3))
		_, err := env.svc.SendMedia(ctx, env.userA.ID, inboxDevA, inboxChatA1, "", service.MediaUpload{
			File: fh, Filename: "f.bin", MIMEType: tc.mime,
		}, "key-mime-"+tc.want)
		require.NoError(t, err)
		require.Equal(t, tc.want, env.sender.mediaKind)
	}
}

func TestReactAndRevoke(t *testing.T) {
	env := newSendEnv(t)

	// React: gateway call + local reaction record + MESSAGE_REACTION broadcast.
	_, err := env.svc.ReactToMessage(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hm1", "❤️")
	require.NoError(t, err)
	require.Equal(t, 1, env.messenger.reactCalls)
	require.Equal(t, env.broadcastCount(), 1)

	// Revoke of a message that was never cached fails closed for a
	// caller WITHOUT chats:revoke (Lite assertCanRevokeMessage: no
	// proof of ownership → refuse). The agent holds chats:revoke_own
	// only, so the ownership proof still applies to it.
	agentSU := mustAgentUser(t, env.st, env.tenantA.ID, "revoke-agent")
	_, err = env.svc.RevokeMessage(env.ctxA, agentSU, inboxDevA, inboxChatA1, "", "hm1")
	require.Error(t, err)
	var vErr3 *service.ValidationError
	require.ErrorAs(t, err, &vErr3)

	// The same uncached revoke SUCCEEDS for a caller WITH chats:revoke
	// (C2 / PR9: the admin bypasses the ownership proof).
	adminSU := mustSessionUser(t, env.st, env.userA)
	_, err = env.svc.RevokeMessage(env.ctxA, adminSU, inboxDevA, inboxChatA1, "", "hm1")
	require.NoError(t, err)
	require.Equal(t, 1, env.messenger.revokeCalls)

	// Revoke of our own sent message works for the agent too: cached
	// as from-me by the send.
	res, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "to revoke", "", "key-rv")
	require.NoError(t, err)
	_, err = env.svc.RevokeMessage(env.ctxA, agentSU, inboxDevA, inboxChatA1, "", res.MessageID)
	require.NoError(t, err)
	require.Equal(t, 2, env.messenger.revokeCalls)
	got, err := env.st.GetCachedMessage(context.Background(), env.tenantA.ID, "", inboxDevA, inboxChatA1, res.MessageID)
	require.NoError(t, err)
	require.True(t, got.IsRevoked)
}

// TestRevokeBypassWithChatsRevoke pins C2 (PR9): a user holding
// chats:revoke bypasses verifyRevokeOwnership entirely — even a
// message that is NOT ours and was never cached revokes — while a
// user without it keeps the PR6 fail-closed rule.
func TestRevokeBypassWithChatsRevoke(t *testing.T) {
	env := newSendEnv(t)
	adminSU := mustSessionUser(t, env.st, env.userA)
	agentSU := mustAgentUser(t, env.st, env.tenantA.ID, "revoke-agent-2")

	// Seed a cached message that is NOT from-me (someone else's).
	_, err := env.st.RecordSentMessage(context.Background(), env.tenantA.ID, env.userA.ID, store.CachedMessage{
		ConnectionID: "", DeviceID: inboxDevA, ChatJID: inboxChatA1, ID: "hm-other",
		SenderJID: "other@s.whatsapp.net", Content: "not mine",
		Timestamp: "2026-12-11T10:00:00Z", TimestampMs: 1765440000000,
		IsFromMe: false,
	})
	require.NoError(t, err)

	// Agent: someone else's message → refused (fail closed).
	_, err = env.svc.RevokeMessage(env.ctxA, agentSU, inboxDevA, inboxChatA1, "", "hm-other")
	require.Error(t, err)
	var vErr *service.ValidationError
	require.ErrorAs(t, err, &vErr)
	require.Equal(t, 0, env.messenger.revokeCalls)

	// Admin (chats:revoke): the same message revokes — the ownership
	// proof is bypassed, so the gateway is called.
	_, err = env.svc.RevokeMessage(env.ctxA, adminSU, inboxDevA, inboxChatA1, "", "hm-other")
	require.NoError(t, err)
	require.Equal(t, 1, env.messenger.revokeCalls)
}

func TestForwardAndHistory(t *testing.T) {
	env := newSendEnv(t)

	// Forward delegates to the send usecase with the stored message id.
	res, err := env.svc.ForwardMessage(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hm1", inboxDevA, inboxChatA2, "", "", "", "", "key-fw")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	_, _, fwd := env.sender.calls()
	require.Equal(t, 1, fwd)
	require.Equal(t, "hm1", env.sender.lastForward.MessageID)
	require.Equal(t, inboxChatA2, env.sender.lastForward.Phone)

	// History request clamps the count to Lite's 1..200 range and delegates.
	resp, err := env.svc.RequestHistory(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", 500)
	require.NoError(t, err)
	require.Equal(t, 200, resp.RequestedCount)
	require.Equal(t, 1, env.chatter.calls)
}

// S8 edit-send: own message edits (usecase call + cache update +
// MESSAGE_EDITED broadcast); someone else's / uncached fails closed
// with no usecase call; empty text is a validation error.
func TestEditMessage(t *testing.T) {
	env := newSendEnv(t)
	adminSU := mustSessionUser(t, env.st, env.userA)

	res, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "before edit", "", "key-ed")
	require.NoError(t, err)

	_, err = env.svc.EditMessage(env.ctxA, adminSU, inboxDevA, inboxChatA1, "", res.MessageID, "after edit")
	require.NoError(t, err)
	require.Equal(t, 1, env.messenger.updateCalls)
	require.Equal(t, res.MessageID, env.messenger.lastUpdate.MessageID)
	require.Equal(t, "after edit", env.messenger.lastUpdate.Message)
	require.Equal(t, inboxChatA1, env.messenger.lastUpdate.Phone)
	got, err := env.st.GetCachedMessage(context.Background(), env.tenantA.ID, "", inboxDevA, inboxChatA1, res.MessageID)
	require.NoError(t, err)
	require.Equal(t, "after edit", got.Content)
	require.True(t, got.IsEdited)
	require.NotEmpty(t, got.EditedAt)

	// Someone else's message: refused, no usecase call (no bypass).
	_, err = env.st.RecordSentMessage(context.Background(), env.tenantA.ID, env.userA.ID, store.CachedMessage{
		ConnectionID: "", DeviceID: inboxDevA, ChatJID: inboxChatA1, ID: "hm-other-edit",
		SenderJID: "other@s.whatsapp.net", Content: "not mine",
		Timestamp: "2026-12-11T10:00:00Z", TimestampMs: 1765440000000,
		IsFromMe: false,
	})
	require.NoError(t, err)
	_, err = env.svc.EditMessage(env.ctxA, adminSU, inboxDevA, inboxChatA1, "", "hm-other-edit", "hijack")
	require.Error(t, err)
	var vErr *service.ValidationError
	require.ErrorAs(t, err, &vErr)
	require.Equal(t, 1, env.messenger.updateCalls)

	// Empty text: validation error before anything else.
	_, err = env.svc.EditMessage(env.ctxA, adminSU, inboxDevA, inboxChatA1, "", res.MessageID, "  ")
	require.ErrorAs(t, err, &vErr)
	require.Equal(t, 1, env.messenger.updateCalls)
}

// Instinct #228 residual: text/media keys content-bound.
func TestSendTextMediaContentBinding(t *testing.T) {
	env := newSendEnv(t)
	_, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "key-bind")
	require.NoError(t, err)
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "different", "", "key-bind")
	require.ErrorIs(t, err, service.ErrIdempotencyConflict)
	text, _, _ := env.sender.calls()
	require.Equal(t, 1, text)

	file := realFileHeader(t, "a.png", "image/png", sizedBytes(50, 4))
	_, err = env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", service.MediaUpload{
		File: file, Filename: "a.png", MIMEType: "image/png", Caption: "hi",
	}, "key-mbind")
	require.NoError(t, err)
	_, err = env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", service.MediaUpload{
		File: file, Filename: "a.png", MIMEType: "image/png", Caption: "changed",
	}, "key-mbind")
	require.ErrorIs(t, err, service.ErrIdempotencyConflict)
	_, media, _ := env.sender.calls()
	require.Equal(t, 1, media)
}

// Instinct #234: media fingerprint binds real bytes + actual type;
// unreadable upload rejected, no weak fallback.
func TestSendMediaFingerprintBytesAndType(t *testing.T) {
	env := newSendEnv(t)
	up := func(content []byte, mime string) service.MediaUpload {
		return service.MediaUpload{
			File:     realFileHeader(t, "a.png", mime, content),
			Filename: "a.png", MIMEType: mime, Caption: "hi",
		}
	}
	_, err := env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "",
		up(sizedBytes(50, 1), "image/png"), "key-fp")
	require.NoError(t, err)
	// Same name/size/caption, different bytes -> conflict.
	_, err = env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "",
		up(sizedBytes(50, 2), "image/png"), "key-fp")
	require.ErrorIs(t, err, service.ErrIdempotencyConflict)
	// Same bytes, different actual type -> conflict.
	_, err = env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "",
		up(sizedBytes(50, 1), "video/mp4"), "key-fp")
	require.ErrorIs(t, err, service.ErrIdempotencyConflict)
	_, media, _ := env.sender.calls()
	require.Equal(t, 1, media)

	// Unreadable/synthetic header: rejected, nothing dispatched.
	_, err = env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "",
		service.MediaUpload{
			File:     &multipart.FileHeader{Filename: "a.png", Size: 50},
			Filename: "a.png", MIMEType: "image/png",
		}, "key-fp2")
	require.Error(t, err)
	_, media, _ = env.sender.calls()
	require.Equal(t, 1, media)
}

// Instinct #234: forward replay/conflict must not run the inbox
// policy (no chat reopen/reassign side effects).
func TestForwardReplaySkipsPolicy(t *testing.T) {
	env := newSendEnv(t)
	_, err := env.svc.ForwardMessage(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, inboxChatA2, "", "hello", "", "", "key-fwd")
	require.NoError(t, err)
	srcAfter, err := env.st.GetChatAssignment(env.ctxA, env.tenantA.ID, "", inboxDevA, inboxChatA1)
	require.NoError(t, err)
	dstAfter, err := env.st.GetChatAssignment(env.ctxA, env.tenantA.ID, "", inboxDevA, inboxChatA2)
	require.NoError(t, err)
	_, err = env.svc.ForwardMessage(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, inboxChatA2, "", "hello", "", "", "key-fwd")
	require.NoError(t, err) // replay
	_, err = env.svc.ForwardMessage(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "m2",
		inboxDevA, inboxChatA2, "", "hello", "", "", "key-fwd")
	require.ErrorIs(t, err, service.ErrIdempotencyConflict)
	require.Equal(t, 1, env.sender.forwardCalls)
	// Replay/conflict changed no chat state on either end.
	srcNow, err := env.st.GetChatAssignment(env.ctxA, env.tenantA.ID, "", inboxDevA, inboxChatA1)
	require.NoError(t, err)
	dstNow, err := env.st.GetChatAssignment(env.ctxA, env.tenantA.ID, "", inboxDevA, inboxChatA2)
	require.NoError(t, err)
	require.Equal(t, srcAfter.Status, srcNow.Status)
	require.Equal(t, srcAfter.UpdatedAt, srcNow.UpdatedAt)
	require.Equal(t, dstAfter.Status, dstNow.Status)
	require.Equal(t, dstAfter.UpdatedAt, dstNow.UpdatedAt)
}

// Instinct #238: alias/implicit-connection compat — same key via
// slot alias then storage JID replays, never conflicts/resends.
func TestSendAliasReplayCompat(t *testing.T) {
	env := newSendEnv(t)
	res, err := env.svc.SendText(env.ctxA, env.userA.ID, "main-a", inboxChatA1, "", "hi", "", "key-alias")
	require.NoError(t, err)
	res2, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hi", "", "key-alias")
	require.NoError(t, err)
	require.Equal(t, res.MessageID, res2.MessageID)
	text, _, _ := env.sender.calls()
	require.Equal(t, 1, text)
}

// Instinct #244 residual: alias compat on media/poll/link too.
func TestSendAliasReplayMediaPollLink(t *testing.T) {
	env := newSendEnv(t)
	caller := env.ienv.sessionA()
	up := service.MediaUpload{
		File:     realFileHeader(t, "a.png", "image/png", sizedBytes(10, 3)),
		Filename: "a.png", MIMEType: "image/png",
	}
	r1, err := env.svc.SendMedia(env.ctxA, env.userA.ID, "main-a", inboxChatA1, "", up, "key-alias-m")
	require.NoError(t, err)
	r2, err := env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", up, "key-alias-m")
	require.NoError(t, err)
	require.Equal(t, r1.MessageID, r2.MessageID)
	_, media, _ := env.sender.calls()
	require.Equal(t, 1, media)

	p1, err := env.svc.SendPoll(env.ctxA, caller, "main-a", inboxChatA1, "", "q?", []string{"a", "b"}, 1, "key-alias-p")
	require.NoError(t, err)
	p2, err := env.svc.SendPoll(env.ctxA, caller, inboxDevA, inboxChatA1, "", "q?", []string{"a", "b"}, 1, "key-alias-p")
	require.NoError(t, err)
	require.Equal(t, p1.MessageID, p2.MessageID)
	require.Equal(t, 1, env.sender.pollCalls)

	l1, err := env.svc.SendLink(env.ctxA, caller, "main-a", inboxChatA1, "", "https://example.com", "cap", service.LinkPreview{}, "key-alias-l")
	require.NoError(t, err)
	l2, err := env.svc.SendLink(env.ctxA, caller, inboxDevA, inboxChatA1, "", "https://example.com", "cap", service.LinkPreview{}, "key-alias-l")
	require.NoError(t, err)
	require.Equal(t, l1.MessageID, l2.MessageID)
	require.Equal(t, 1, env.sender.linkCalls)
}
