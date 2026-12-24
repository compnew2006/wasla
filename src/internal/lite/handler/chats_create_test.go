package handler_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// chats:create over HTTP (migration 030): a chats:write-only user
// sending the first message to a never-contacted chat gets 403
// CHATS_CREATE_FORBIDDEN with the Arabic message; the same user
// replies in an existing chat (200); an admin holding chats:create
// sending to a nonexistent embedded chat keeps the R15 404.
func TestChatsCreateForbiddenHTTP(t *testing.T) {
	st := openTestStore(t)
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	const (
		devA     = "1111111111@s.whatsapp.net"
		chatA    = "3333333333@s.whatsapp.net"
		chatNew  = "966500000501@s.whatsapp.net"
		chatNew2 = "966500000502@s.whatsapp.net"
	)
	ctx := context.Background()
	now := time.Now().UTC()
	require.NoError(t, repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: devA, JID: chatA, Name: "Chat",
		LastMessageTime: now.Add(-time.Hour), CreatedAt: now, UpdatedAt: now,
	}))
	fake := newHandlerFakeDevices()
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, devA, "1111111111")

	tenants := service.NewTenantService(st)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fake, gateways)
	inbox := service.NewInboxService(st, tenants, devices, gateways, repo, nil, nil)
	sender := &handlerFakeSender{nextID: "3EB0CC"}
	sendSvc := service.NewSendService(st, tenants, devices, gateways, inbox,
		sender, handlerFakeMessenger{}, handlerFakeChatter{}, &handlerFakeHub{},
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })
	lifecycle := service.NewLifecycleService(st, devices, &handlerFakeChatUsecase{},
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }, nil)
	sendSvc.SetPolicyEnforcer(lifecycle.EnforceSendPolicy)
	auth := service.NewAuthService(st, tenants)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterSendRoutes(authed, sendSvc)

	tokenA := mustTenantAdmin(t, app, st, 0, "chats-create-a")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, devA, tenantA, "Line A"))
	writeOnly := mustLimitedToken(t, app, st, tokenA, "Reply Only HTTP", "reply-only-http",
		[]string{"chats:read", "chats:write"})

	// First send to a never-contacted chat → 403 CHATS_CREATE_FORBIDDEN.
	status, body, _ := doReq(t, app, "POST", "/api/unified/chats/"+devA+"/"+chatNew+"/send",
		map[string]any{"message": "hi", "idempotency_key": "cc-http-1"}, writeOnly)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	require.Equal(t, "CHATS_CREATE_FORBIDDEN", body["code"])
	require.Equal(t, "ليس لديك صلاحية بدء محادثة جديدة", body["message"])
	require.Equal(t, 0, sender.textCalls, "gateway untouched")

	// Existing chat → chats:write alone replies.
	status, body, _ = doReq(t, app, "POST", "/api/unified/chats/"+devA+"/"+chatA+"/send",
		map[string]any{"message": "hi again", "idempotency_key": "cc-http-2"}, writeOnly)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, 1, sender.textCalls)

	// Admin holds chats:create, but a nonexistent embedded chat is
	// still the R15 404 — create does not open new embedded chats.
	status, body, _ = doReq(t, app, "POST", "/api/unified/chats/"+devA+"/"+chatNew2+"/send",
		map[string]any{"message": "hi", "idempotency_key": "cc-http-3"}, tokenA)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
	require.Equal(t, "NOT_FOUND", body["code"])
	require.Equal(t, 1, sender.textCalls)
}
