package handler_test

import (
	"bytes"
	"context"
	"database/sql"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	domainChat "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chat"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	domainMessage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/message"
	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/gofiber/fiber/v3"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// PR6 (send/WS) send-route tests: the Lite inbox send endpoints
// (src/lib + server/routes/inbox-messages.ts) over HTTP, behind
// RequireAuth. The gateway is a fake LiteSender; the Lite store is
// real, so idempotency + the cached-message write are exercised.

type handlerFakeSender struct {
	textCalls          int
	imageCalls         int
	videoCalls         int
	audioCalls         int
	fileCalls          int
	pollCalls          int
	linkCalls          int
	presenceCalls      int
	lastPresenceAction string
	lastVideoAsNote    bool
	nextID             string
	timeout            bool
}

func (f *handlerFakeSender) SendText(_ context.Context, _ domainSend.MessageRequest) (domainSend.GenericResponse, error) {
	f.textCalls++
	if f.timeout {
		return domainSend.GenericResponse{}, context.DeadlineExceeded
	}
	return domainSend.GenericResponse{MessageID: f.nextID, Status: "Message sent"}, nil
}

func (f *handlerFakeSender) SendImage(_ context.Context, _ domainSend.ImageRequest) (domainSend.GenericResponse, error) {
	f.imageCalls++
	return domainSend.GenericResponse{MessageID: f.nextID, Status: "Message sent"}, nil
}

func (f *handlerFakeSender) SendFile(_ context.Context, _ domainSend.FileRequest) (domainSend.GenericResponse, error) {
	f.fileCalls++
	return domainSend.GenericResponse{MessageID: f.nextID, Status: "Message sent"}, nil
}

func (f *handlerFakeSender) SendVideo(_ context.Context, req domainSend.VideoRequest) (domainSend.GenericResponse, error) {
	f.videoCalls++
	f.lastVideoAsNote = req.AsNote
	return domainSend.GenericResponse{MessageID: f.nextID, Status: "Message sent"}, nil
}

func (f *handlerFakeSender) SendAudio(_ context.Context, _ domainSend.AudioRequest) (domainSend.GenericResponse, error) {
	f.audioCalls++
	return domainSend.GenericResponse{MessageID: f.nextID, Status: "Message sent"}, nil
}

func (f *handlerFakeSender) SendPoll(_ context.Context, _ domainSend.PollRequest) (domainSend.GenericResponse, error) {
	f.pollCalls++
	return domainSend.GenericResponse{MessageID: f.nextID, Status: "Message sent"}, nil
}

func (f *handlerFakeSender) SendLink(_ context.Context, _ domainSend.LinkRequest) (domainSend.GenericResponse, error) {
	f.linkCalls++
	return domainSend.GenericResponse{MessageID: f.nextID, Status: "Message sent"}, nil
}

func (f *handlerFakeSender) SendChatPresence(_ context.Context, req domainSend.ChatPresenceRequest) (domainSend.GenericResponse, error) {
	f.presenceCalls++
	f.lastPresenceAction = req.Action
	return domainSend.GenericResponse{Status: "ok"}, nil
}

func (f *handlerFakeSender) SendForward(_ context.Context, req domainSend.ForwardRequest) (domainSend.GenericResponse, error) {
	return domainSend.GenericResponse{MessageID: "fwd-" + req.MessageID, Status: "Message sent"}, nil
}

type handlerFakeMessenger struct{}

func (handlerFakeMessenger) ReactMessage(_ context.Context, _ domainMessage.ReactionRequest) (domainMessage.GenericResponse, error) {
	return domainMessage.GenericResponse{MessageID: "r1", Status: "ok"}, nil
}

func (handlerFakeMessenger) RevokeMessage(_ context.Context, _ domainMessage.RevokeRequest) (domainMessage.GenericResponse, error) {
	return domainMessage.GenericResponse{MessageID: "r1", Status: "ok"}, nil
}

func (handlerFakeMessenger) UpdateMessage(_ context.Context, req domainMessage.UpdateMessageRequest) (domainMessage.GenericResponse, error) {
	return domainMessage.GenericResponse{MessageID: req.MessageID, Status: "ok"}, nil
}

func (handlerFakeMessenger) PollVote(_ context.Context, req domainMessage.PollVoteRequest) (domainMessage.GenericResponse, error) {
	return domainMessage.GenericResponse{MessageID: req.MessageID, Status: "ok"}, nil
}

type handlerFakeChatter struct{}

func (handlerFakeChatter) RequestChatHistory(_ context.Context, req domainChat.RequestChatHistoryRequest) (domainChat.RequestChatHistoryResponse, error) {
	return domainChat.RequestChatHistoryResponse{
		Status: "ok", ChatJID: req.ChatJID, RequestedCount: req.Count,
	}, nil
}

type handlerFakeHub struct{ events []ws.WsEvent }

func (h *handlerFakeHub) Broadcast(_ string, ev ws.WsEvent) { h.events = append(h.events, ev) }
func (h *handlerFakeHub) BroadcastBridgeStatus()            {}

func testSendApp(t *testing.T, st *store.Store, fake *handlerFakeDevices, repo domainChatStorage.IChatStorageRepository,
	sender *handlerFakeSender) *fiber.App {
	t.Helper()
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fake, gateways)
	inbox := service.NewInboxService(st, tenants, devices, gateways, repo, nil, nil)
	sendSvc := service.NewSendService(st, tenants, devices, gateways, inbox,
		sender, handlerFakeMessenger{}, handlerFakeChatter{}, &handlerFakeHub{},
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })
	// User sends fail closed without a policy enforcer (S2);
	// handler tests use a permissive one.
	sendSvc.SetPolicyEnforcer(func(context.Context, int64, string, string, string) error { return nil })
	auth := service.NewAuthService(st, tenants)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterSendRoutes(authed, sendSvc)
	_ = ctx
	return app
}

func seedSendEnv(t *testing.T) (*store.Store, *handlerFakeDevices, domainChatStorage.IChatStorageRepository, *handlerFakeSender, *fiber.App, string, string) {
	t.Helper()
	st := openTestStore(t)
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	fake := newHandlerFakeDevices()
	ctx := context.Background()
	now := time.Now().UTC()
	require.NoError(t, repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: hInboxDevA, JID: hInboxChatA1, Name: "Alice",
		LastMessageTime: now, CreatedAt: now, UpdatedAt: now,
	}))
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hInboxDevA, "1111111111")

	sender := &handlerFakeSender{nextID: "mid-1"}
	app := testSendApp(t, st, fake, repo, sender)
	tokenA := mustTenantAdmin(t, app, st, 0, "send-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "send-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hInboxDevA, tenantA, "Line A"))
	return st, fake, repo, sender, app, tokenA, tokenB
}

func sendPath() string {
	return "/api/unified/chats/" + hInboxDevA + "/" + hInboxChatA1 + "/send"
}

func TestSendRoutesRequireAuth(t *testing.T) {
	_, _, _, _, app, _, _ := seedSendEnv(t)
	for _, tc := range []struct{ method, path string }{
		{"POST", sendPath()},
		{"POST", "/api/unified/chats/" + hInboxDevA + "/" + hInboxChatA1 + "/send-media"},
		{"POST", "/api/unified/chats/" + hInboxDevA + "/" + hInboxChatA1 + "/messages/m1/reaction"},
		{"POST", "/api/unified/chats/" + hInboxDevA + "/" + hInboxChatA1 + "/messages/m1/revoke"},
		{"POST", "/api/unified/chats/" + hInboxDevA + "/" + hInboxChatA1 + "/messages/m1/forward"},
		{"POST", "/api/unified/chats/" + hInboxDevA + "/" + hInboxChatA1 + "/history"},
	} {
		status, _, _ := doReq(t, app, tc.method, tc.path, nil, "")
		require.Equal(t, http.StatusUnauthorized, status, "%s %s", tc.method, tc.path)
	}
}

func TestSendTextHTTPFlow(t *testing.T) {
	_, _, _, sender, app, tokenA, tokenB := seedSendEnv(t)

	// First send: 200 with the Lite envelope; gateway called once.
	status, body, _ := doReq(t, app, "POST", sendPath(),
		map[string]any{"message": "hello", "idempotency_key": "key-1"}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "SUCCESS", body["code"])
	results, _ := body["results"].(map[string]any)
	require.Equal(t, "mid-1", results["message_id"])
	require.Equal(t, "sent", results["status"])
	require.Equal(t, "key-1", results["idempotency_key"])
	require.Equal(t, 1, sender.textCalls)

	// Same key again: replayed, no second gateway call.
	status, body, _ = doReq(t, app, "POST", sendPath(),
		map[string]any{"message": "hello", "idempotency_key": "key-1"}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, 1, sender.textCalls)

	// Tenant B's user cannot send on tenant A's device: 404.
	status, body, _ = doReq(t, app, "POST", sendPath(),
		map[string]any{"message": "hello", "idempotency_key": "key-2"}, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)

	// Empty message: 400.
	status, body, _ = doReq(t, app, "POST", sendPath(),
		map[string]any{"message": "  "}, tokenA)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
}

func TestSendTextTimeoutIsUnknownHTTP(t *testing.T) {
	_, _, _, sender, app, tokenA, _ := seedSendEnv(t)
	sender.timeout = true

	// A gateway timeout is not an error: 200 with SEND_STATUS_UNKNOWN,
	// and the same key replays "unknown" instead of resending.
	status, body, _ := doReq(t, app, "POST", sendPath(),
		map[string]any{"message": "hello", "idempotency_key": "key-t"}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "SEND_STATUS_UNKNOWN", body["code"])
	results, _ := body["results"].(map[string]any)
	require.Equal(t, "unknown", results["status"])
	require.Equal(t, 1, sender.textCalls)

	status, body, _ = doReq(t, app, "POST", sendPath(),
		map[string]any{"message": "hello", "idempotency_key": "key-t"}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, 1, sender.textCalls)
}

func TestSendMediaHTTPFlow(t *testing.T) {
	_, _, _, sender, app, tokenA, _ := seedSendEnv(t)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "photo.jpg")
	require.NoError(t, err)
	_, err = fw.Write([]byte("fake-jpeg-bytes"))
	require.NoError(t, err)
	require.NoError(t, mw.WriteField("caption", "a photo"))
	require.NoError(t, mw.WriteField("idempotency_key", "key-media"))
	require.NoError(t, mw.Close())

	req := httptest.NewRequest("POST",
		"/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/send-media", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+tokenA)
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, 1, sender.imageCalls)

	// A file field under any other name is a 400 (Lite uses `file`).
	var buf2 bytes.Buffer
	mw2 := multipart.NewWriter(&buf2)
	fw2, err := mw2.CreateFormFile("upload", "photo.jpg")
	require.NoError(t, err)
	_, err = fw2.Write([]byte("x"))
	require.NoError(t, err)
	require.NoError(t, mw2.Close())
	req2 := httptest.NewRequest("POST",
		"/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/send-media", &buf2)
	req2.Header.Set("Content-Type", mw2.FormDataContentType())
	req2.Header.Set("Authorization", "Bearer "+tokenA)
	resp2, err := app.Test(req2)
	require.NoError(t, err)
	defer func() { _ = resp2.Body.Close() }()
	require.Equal(t, http.StatusBadRequest, resp2.StatusCode)
}

func TestReactionRevokeForwardHistoryHTTP(t *testing.T) {
	st, _, repo, _, app, tokenA, _ := seedSendEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	// A cached message is needed for the fail-closed revoke check.
	require.NoError(t, repo.StoreMessage(&domainChatStorage.Message{
		ID: "hm2", ChatJID: hInboxChatA1, DeviceID: hInboxDevA, Sender: hInboxDevA,
		Content: "mine", IsFromMe: true, Timestamp: now, CreatedAt: now, UpdatedAt: now,
	}))
	_ = st
	_ = ctx

	// Reaction: 200.
	status, body, _ := doReq(t, app, "POST",
		"/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/messages/hm2/reaction",
		map[string]any{"emoji": "👍"}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	// Revoke of the own message: 200 (cached row proves is_from_me).
	status, body, _ = doReq(t, app, "POST",
		"/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/messages/hm2/revoke",
		map[string]any{}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	// Revoke of a message with no cached row: the tenant admin holds
	// chats:revoke, so C2 (PR9) bypasses the ownership proof → 200.
	status, body, _ = doReq(t, app, "POST",
		"/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/messages/ghost/revoke",
		map[string]any{}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	// ... while an agent (chats:revoke_own only) keeps the PR6
	// fail-closed rule on the same uncached message → 400.
	agentToken := mustAgentTokenForSend(t, st, app, tokenA)
	status, body, _ = doReq(t, app, "POST",
		"/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/messages/ghost/revoke",
		map[string]any{}, agentToken)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)

	// Forward of the just-revoked hm2: refused — retained deleted
	// content is visible on our side, never re-sendable.
	status, body, _ = doReq(t, app, "POST",
		"/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/messages/hm2/forward",
		map[string]any{"target_device_id": hInboxDevA, "target_jid": hInboxChatA1}, tokenA)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)

	// Forward of a live message: 200 with the forwarded message id.
	require.NoError(t, repo.StoreMessage(&domainChatStorage.Message{
		ID: "hm3", ChatJID: hInboxChatA1, DeviceID: hInboxDevA, Sender: hInboxDevA,
		Content: "live", IsFromMe: true, Timestamp: now, CreatedAt: now, UpdatedAt: now,
	}))
	status, body, _ = doReq(t, app, "POST",
		"/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/messages/hm3/forward",
		map[string]any{"target_device_id": hInboxDevA, "target_jid": hInboxChatA1}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, "fwd-hm3", results["message_id"])

	// History: 200, count clamped (500 → 200).
	status, body, _ = doReq(t, app, "POST",
		"/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/history",
		map[string]any{"count": 500}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, float64(200), results["requested_count"])

	// Chat that does not exist: 404 on send.
	status, body, _ = doReq(t, app, "POST",
		"/api/unified/chats/"+hInboxDevA+"/9999999999%40s.whatsapp.net/send",
		map[string]any{"message": "hi"}, tokenA)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
}

// Fix round 1 (concern 5): limited-role HTTP probes for the send
// gates — history is any-of chats:read | groups:read, revoke is
// any-of chats:revoke | chats:revoke_own.
func TestSendRevokeHistoryGatesLimitedRole(t *testing.T) {
	st, _, _, _, app, tokenA, _ := seedSendEnv(t)
	history := "/api/unified/chats/" + hInboxDevA + "/" + hInboxChatA1 + "/history"
	revoke := "/api/unified/chats/" + hInboxDevA + "/" + hInboxChatA1 + "/messages/ghost/revoke"

	// History: groups:read without chats:read → 200; neither → 403.
	groupsToken := mustLimitedToken(t, app, st, tokenA, "Send Groups", "send-groups", []string{"groups:read"})
	status, _, _ := doReq(t, app, "POST", history, map[string]any{"count": 10}, groupsToken)
	require.Equal(t, http.StatusOK, status)
	neitherToken := mustLimitedToken(t, app, st, tokenA, "Send Notes", "send-notes", []string{"notes:read"})
	status, _, _ = doReq(t, app, "POST", history, map[string]any{"count": 10}, neitherToken)
	require.Equal(t, http.StatusForbidden, status)

	// Revoke: neither revoke key → 403; chats:revoke_own alone passes
	// the gate (the service then fail-closes the uncached message
	// with 400, exactly as for the agent in
	// TestReactionRevokeForwardHistoryHTTP).
	status, _, _ = doReq(t, app, "POST", revoke, map[string]any{}, neitherToken)
	require.Equal(t, http.StatusForbidden, status)
	ownToken := mustLimitedToken(t, app, st, tokenA, "Revoke Own", "send-revoke-own", []string{"chats:revoke_own"})
	status, _, _ = doReq(t, app, "POST", revoke, map[string]any{}, ownToken)
	require.Equal(t, http.StatusBadRequest, status)
}

// mustAgentTokenForSend creates an agent user in the tenant that owns
// tokenA and returns a login token for it. The send test app mounts no
// user routes, so the user is created directly in the store.
func mustAgentTokenForSend(t *testing.T, st *store.Store, app *fiber.App, adminToken string) string {
	t.Helper()
	tenantID := tenantIDForToken(t, app, adminToken)
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.MinCost)
	require.NoError(t, err)
	_, err = st.CreateUser(context.Background(), &store.User{
		TenantID: &tenantID, Username: "send-agent", DisplayName: "Send Agent",
		Role: "agent", PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	return loginAs(t, app, "send-agent", "password123")
}

// D27 repair (Instinct PR26 failure 5): history with percent-encoded
// JIDs (%40, as Chrome/Lite UI sends) must resolve like literal @.
func TestSendHistoryEncodedJID(t *testing.T) {
	_, _, _, _, app, tokenA, _ := seedSendEnv(t)
	status, body, _ := doReq(t, app, "POST",
		"/api/unified/chats/1111111111%40s.whatsapp.net/3333333333%40s.whatsapp.net/history",
		map[string]any{"count": 10}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, hInboxChatA1, results["chat_jid"])
}

// Instinct #221 (1)+(2): malformed JSON on poll create/vote halts with
// 400 and sends nothing; missing options never retracts.
func TestPollInvalidJSONAndMissingOptionsHTTP(t *testing.T) {
	_, _, _, sender, app, tokenA, _ := seedSendEnv(t)
	base := "/api/unified/chats/" + hInboxDevA + "/" + hInboxChatA1
	for _, path := range []string{base + "/poll", base + "/messages/m1/poll-vote"} {
		req := httptest.NewRequest("POST", path, strings.NewReader(`{"question":`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tokenA)
		resp, err := app.Test(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, path)
	}
	require.Zero(t, sender.pollCalls, "rejected JSON must send nothing")

	// Missing options field: 400, not a retract.
	status, body, _ := doReq(t, app, "POST", base+"/messages/m1/poll-vote",
		map[string]any{}, tokenA)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	// Explicit empty list retracts: 200.
	status, body, _ = doReq(t, app, "POST", base+"/messages/m1/poll-vote",
		map[string]any{"options": []string{}, "idempotency_key": "retract-1"}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
}

// Instinct #223 (1): malformed JSON on send-link halts, sends nothing.
func TestSendLinkInvalidJSONHTTP(t *testing.T) {
	_, _, _, sender, app, tokenA, _ := seedSendEnv(t)
	path := "/api/unified/chats/" + hInboxDevA + "/" + hInboxChatA1 + "/send-link"
	req := httptest.NewRequest("POST", path, strings.NewReader(`{"link":`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tokenA)
	resp, err := app.Test(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Zero(t, sender.linkCalls)
}

func TestPresenceAndVideoNoteHTTP(t *testing.T) {
	_, _, _, sender, app, tokenA, tokenB := seedSendEnv(t)
	path := "/api/unified/chats/" + hInboxDevA + "/" + hInboxChatA1 + "/presence"
	status, body, _ := doReq(t, app, "POST", path, map[string]any{"action": "recording"}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, 1, sender.presenceCalls)
	require.Equal(t, "recording", sender.lastPresenceAction)
	// Cross-tenant: 404, no dispatch.
	status, _, _ = doReq(t, app, "POST", path, map[string]any{"action": "recording"}, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	require.Equal(t, 1, sender.presenceCalls)
	// Invalid action: 400.
	status, _, _ = doReq(t, app, "POST", path, map[string]any{"action": "dancing"}, tokenA)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, 1, sender.presenceCalls)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "note.mp4")
	require.NoError(t, err)
	_, err = fw.Write([]byte("fake-mp4-bytes"))
	require.NoError(t, err)
	require.NoError(t, mw.WriteField("as_note", "true"))
	require.NoError(t, mw.WriteField("idempotency_key", "key-note"))
	require.NoError(t, mw.Close())
	req := httptest.NewRequest("POST",
		"/api/unified/chats/"+hInboxDevA+"/"+hInboxChatA1+"/send-media", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+tokenA)
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, 1, sender.videoCalls)
	require.True(t, sender.lastVideoAsNote)
}
