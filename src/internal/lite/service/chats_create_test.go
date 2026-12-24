package service_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// chats:create (migration 030): a chats:write-only user replies in
// existing chats but cannot start a conversation with a
// never-contacted chat — text/media/link/poll/forward/schedule
// creation all refuse before any gateway dispatch or idempotency
// claim; with chats:create the same first send goes out (remote) or
// keeps the embedded R15 404. Blast/away/system sends are exempt.

func chatsCreateUsers(t *testing.T, env *sendEnv) (writeOnly, creator *store.User) {
	t.Helper()
	ctx := context.Background()
	woRole, err := env.st.CreateRole(ctx, env.tenantA.ID, "Reply Only", "", "custom-reply-only",
		[]string{"chats:read", "chats:write", "schedules:write"}, false)
	require.NoError(t, err)
	crRole, err := env.st.CreateRole(ctx, env.tenantA.ID, "Can Start", "", "custom-can-start",
		[]string{"chats:read", "chats:write", "chats:create", "schedules:write"}, false)
	require.NoError(t, err)
	writeOnly = mustUserWithRole(t, env.st, env.tenantA.ID, "reply-only", woRole.ID)
	creator = mustUserWithRole(t, env.st, env.tenantA.ID, "can-start", crRole.ID)
	return writeOnly, creator
}

// chatsCreateRemoteEnv is newSendEnv plus one remote gateway device
// in tenant A whose send endpoints count hits per path.
func chatsCreateRemoteEnv(t *testing.T) (env *sendEnv, connID string, hits func(path string) int) {
	t.Helper()
	env = newSendEnv(t)
	var mu sync.Mutex
	counts := map[string]int{}
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_in",
				"jid": grantRemote, "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	for _, path := range []string{"/send/message", "/send/image", "/send/link", "/send/poll"} {
		p := path
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			counts[p]++
			mu.Unlock()
			writeGowaEnvelope(w, map[string]any{"message_id": "remote-" + p, "status": "sent"})
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := env.ienv.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(env.ctxA, grantRemote, env.tenantA.ID, "Remote 1"))
	_, err = env.devices.ListUnifiedAccounts(env.ctxA, &store.SessionUser{})
	require.NoError(t, err)
	return env, conn.ID, func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return counts[path]
	}
}

func TestChatsCreateRemoteFirstSend(t *testing.T) {
	env, connID, hits := chatsCreateRemoteEnv(t)
	writeOnly, creator := chatsCreateUsers(t, env)
	ctx := env.ctxA
	newChat := "966500000101@s.whatsapp.net"

	// First text to a never-contacted chat: refused, gateway untouched.
	_, err := env.svc.SendText(ctx, writeOnly.ID, grantRemote, newChat, connID, "hello", "", "cc-text-1")
	require.ErrorIs(t, err, service.ErrChatCreateForbidden)
	require.Equal(t, 0, hits("/send/message"))

	// With chats:create the same key dispatches (the refusal left no
	// idempotency claim behind).
	res, err := env.svc.SendText(ctx, creator.ID, grantRemote, newChat, connID, "hello", "", "cc-text-1")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	require.Equal(t, 1, hits("/send/message"))

	// The chat is known now (cached outgoing row): the write-only
	// user replies with chats:write alone.
	_, err = env.svc.SendText(ctx, writeOnly.ID, grantRemote, newChat, connID, "reply", "", "cc-text-2")
	require.NoError(t, err)
	require.Equal(t, 2, hits("/send/message"))

	// Media / link / poll first sends bind the same way.
	media := service.MediaUpload{
		File:     realFileHeader(t, "a.png", "image/png", sizedBytes(10, 5)),
		Filename: "a.png", MIMEType: "image/png",
	}
	_, err = env.svc.SendMedia(ctx, writeOnly.ID, grantRemote, "966500000102@s.whatsapp.net", connID, media, "cc-media-1")
	require.ErrorIs(t, err, service.ErrChatCreateForbidden, "media")
	require.Equal(t, 0, hits("/send/image"))
	_, err = env.svc.SendMedia(ctx, creator.ID, grantRemote, "966500000102@s.whatsapp.net", connID, media, "cc-media-1")
	require.NoError(t, err)
	require.Equal(t, 1, hits("/send/image"))

	woSU := lifeSessionUser(t, env.st, writeOnly)
	crSU := lifeSessionUser(t, env.st, creator)
	_, err = env.svc.SendLink(ctx, woSU, grantRemote, "966500000103@s.whatsapp.net", connID,
		"https://example.com", "cap", service.LinkPreview{}, "cc-link-1")
	require.ErrorIs(t, err, service.ErrChatCreateForbidden, "link")
	require.Equal(t, 0, hits("/send/link"))
	_, err = env.svc.SendLink(ctx, crSU, grantRemote, "966500000103@s.whatsapp.net", connID,
		"https://example.com", "cap", service.LinkPreview{}, "cc-link-1")
	require.NoError(t, err)
	require.Equal(t, 1, hits("/send/link"))

	_, err = env.svc.SendPoll(ctx, woSU, grantRemote, "966500000104@s.whatsapp.net", connID,
		"q?", []string{"a", "b"}, 1, "cc-poll-1")
	require.ErrorIs(t, err, service.ErrChatCreateForbidden, "poll")
	require.Equal(t, 0, hits("/send/poll"))
	_, err = env.svc.SendPoll(ctx, crSU, grantRemote, "966500000104@s.whatsapp.net", connID,
		"q?", []string{"a", "b"}, 1, "cc-poll-1")
	require.NoError(t, err)
	require.Equal(t, 1, hits("/send/poll"))

	// Tenant isolation: tenant B knowing a chat (cached row under B)
	// does not make it existing for tenant A.
	_, err = env.st.ExecForTest(context.Background(), `INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, cached_at, updated_at, tenant_id)
		VALUES (?, ?, '966500000105@s.whatsapp.net', 'm-other-tenant', 900001, 1, 1, ?)`,
		connID, grantRemote, env.tenantB.ID)
	require.NoError(t, err)
	_, err = env.svc.SendText(ctx, writeOnly.ID, grantRemote, "966500000105@s.whatsapp.net", connID, "hi", "", "cc-text-xt")
	require.ErrorIs(t, err, service.ErrChatCreateForbidden, "cross-tenant known chat")
	require.Equal(t, 2, hits("/send/message"))
}

func TestChatsCreateEmbeddedAndForward(t *testing.T) {
	env := newSendEnv(t)
	writeOnly, creator := chatsCreateUsers(t, env)
	ctx := env.ctxA
	unknown := "966500000201@s.whatsapp.net"

	// Embedded, never-contacted: write-only gets the additional 403;
	// with chats:create the R15 verification still 404s exactly as
	// before (create does not open new embedded chats).
	_, err := env.svc.SendText(ctx, writeOnly.ID, inboxDevA, unknown, "", "hi", "", "cc-emb-1")
	require.ErrorIs(t, err, service.ErrChatCreateForbidden)
	_, err = env.svc.SendText(ctx, creator.ID, inboxDevA, unknown, "", "hi", "", "cc-emb-2")
	require.ErrorIs(t, err, store.ErrNotFound, "embedded R15 unchanged with chats:create")

	// Existing embedded chat (chat-storage row): write-only replies.
	_, err = env.svc.SendText(ctx, writeOnly.ID, inboxDevA, inboxChatA1, "", "hi again", "", "cc-emb-3")
	require.NoError(t, err)

	// Forward into a never-contacted chat starts it: gated on the
	// target. With chats:create it proceeds as before (forward never
	// had an R15 target verify).
	_, err = env.svc.ForwardMessage(ctx, writeOnly.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, unknown, "", "", "", "", "cc-fwd-1")
	require.ErrorIs(t, err, service.ErrChatCreateForbidden, "forward target")
	_, err = env.svc.ForwardMessage(ctx, creator.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, unknown, "", "", "", "", "cc-fwd-1")
	require.NoError(t, err)
	// Forward into an existing chat needs no chats:create.
	_, err = env.svc.ForwardMessage(ctx, writeOnly.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, inboxChatA2, "", "", "", "", "cc-fwd-2")
	require.NoError(t, err)
}

func TestChatsCreateExemptPaths(t *testing.T) {
	env, connID, hits := chatsCreateRemoteEnv(t)
	ctx := env.ctxA

	// Blast: super-admin engine path, allowNewChat — a brand-new
	// embedded chat is its whole point, unchanged.
	res, err := env.svc.SendBlastText(ctx, inboxDevA, "966500000301@s.whatsapp.net", "", "blast hi", "cc-blast-1")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)

	// Away reply: answers an existing conversation; an unknown
	// embedded chat keeps the R15 404, never a chats:create 403.
	_, err = env.svc.SendAwayReplyText(ctx, inboxDevA, inboxChatA1, "", "away", "cc-away-1")
	require.NoError(t, err)
	_, err = env.svc.SendAwayReplyText(ctx, inboxDevA, "966500000302@s.whatsapp.net", "", "away", "cc-away-2")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.NotErrorIs(t, err, service.ErrChatCreateForbidden)

	// System text (close-rating prompt) to a new remote chat: no
	// acting user, exempt.
	res, err = env.svc.SendSystemText(ctx, env.userA.ID, grantRemote, "966500000303@s.whatsapp.net", connID, "rate us", "cc-sys-1")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	require.Equal(t, 1, hits("/send/message"))
}

func TestChatsCreateScheduleCreation(t *testing.T) {
	env := newScheduleTestEnv(t, "cc")
	ctx := context.Background()
	woRole, err := env.st.CreateRole(ctx, env.tenant.ID, "Sched Reply", "", "custom-sched-reply",
		[]string{"chats:read", "chats:write", "schedules:write"}, false)
	require.NoError(t, err)
	crRole, err := env.st.CreateRole(ctx, env.tenant.ID, "Sched Start", "", "custom-sched-start",
		[]string{"chats:read", "chats:write", "chats:create", "schedules:write"}, false)
	require.NoError(t, err)
	writeOnly := lifeSessionUser(t, env.st, mustUserWithRole(t, env.st, env.tenant.ID, "sched-reply", woRole.ID))
	creator := lifeSessionUser(t, env.st, mustUserWithRole(t, env.st, env.tenant.ID, "sched-start", crRole.ID))

	// Scheduling the first message to a new number is gated at
	// creation; nothing reaches the backend.
	_, err = env.svc.CreateDeviceSchedule(env.ctx, writeOnly, "dev-cc", "", futureInput("966500000401", "later"), nil)
	require.ErrorIs(t, err, service.ErrChatCreateForbidden)
	require.Len(t, env.backend.created, 0)

	_, err = env.svc.CreateDeviceSchedule(env.ctx, creator, "dev-cc", "", futureInput("966500000401", "later"), nil)
	require.NoError(t, err)
	require.Len(t, env.backend.created, 1)

	// A chat Lite already knows (cached row) needs no chats:create.
	_, err = env.st.ExecForTest(ctx, `INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, cached_at, updated_at, tenant_id)
		VALUES ('', 'dev-cc', '966500000402@s.whatsapp.net', 'm-known', 900002, 1, 1, ?)`, env.tenant.ID)
	require.NoError(t, err)
	_, err = env.svc.CreateDeviceSchedule(env.ctx, writeOnly, "dev-cc", "", futureInput("966500000402", "later"), nil)
	require.NoError(t, err)
	require.Len(t, env.backend.created, 2)
}
