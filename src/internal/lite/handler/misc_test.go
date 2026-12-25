package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	domainUser "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/user"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/types"
)

// Unknown-route honesty (S8): a tenant user on an unregistered /api
// path gets 404 NOT_FOUND, not the admin group's 403 "super-admin
// only" that masked the missing misc routes.
func TestUnknownAPIRouteIs404NotSuperAdmin403(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	mustTenantAdminHTTP(t, st, "Tenant Co", "tenant-admin", nil)
	tenantToken := loginAs(t, app, "tenant-admin", "password123")
	superToken := setupSuperAdmin(t, app, "bootstrap-passcode")

	for _, path := range []string{
		"/api/misc/channels",                    // never a Lite route
		"/api/devices/dev-a/newsletters/follow", // unregistered subroute
		"/api/nope",
	} {
		status, body, _ := doReq(t, app, "GET", path, nil, tenantToken)
		require.Equal(t, http.StatusNotFound, status, path)
		require.Equal(t, "NOT_FOUND", body["code"], path)

		status, body, _ = doReq(t, app, "GET", path, nil, superToken)
		require.Equal(t, http.StatusNotFound, status, path)
		require.Equal(t, "NOT_FOUND", body["code"], path)
	}

	// Admin routes keep their semantics: tenant 403, super 200,
	// no session 401 (also on unknown paths).
	status, body, _ := doReq(t, app, "GET", "/api/admin/plans", nil, tenantToken)
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, "FORBIDDEN", body["code"])
	status, _, _ = doReq(t, app, "GET", "/api/admin/plans", nil, superToken)
	require.Equal(t, http.StatusOK, status)
	status, _, _ = doReq(t, app, "GET", "/api/nope", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
}

// The misc routes exist behind RequireAuth + misc:* permissions: the
// tenant admin (all tenant permissions) gets the SUCCESS envelope on
// statuses and an honest 404 for an unmapped device's newsletters —
// never 403 "super-admin only". An unwired embedded capability is
// 501 NOT_AVAILABLE.
func TestMiscRoutesRegistered(t *testing.T) {
	st := openTestStore(t)
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, newFakeGroupDeviceUsecase(), gateways)
	misc := service.NewMiscService(st, devices, nil, nil, nil, nil,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })

	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterMiscRoutes(authed, misc)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)

	mustTenantAdminHTTP(t, st, "Misc Co", "misc-admin", nil)
	token := loginAs(t, app, "misc-admin", "password123")

	status, body, _ := doReq(t, app, "GET", "/api/misc/statuses", nil, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	require.Equal(t, "SUCCESS", body["code"])
	results, _ := body["results"].(map[string]any)
	require.NotNil(t, results["data"])
	require.NotNil(t, results["accounts"])
	require.NotNil(t, results["device_errors"])

	// dev-a exists in the fake manager but is not mapped to this
	// tenant: honest 404, not super-admin 403.
	status, body, _ = doReq(t, app, "GET", "/api/devices/dev-a/newsletters", nil, token)
	require.Equal(t, http.StatusNotFound, status, "%v", body)
	require.Equal(t, "NOT_FOUND", body["code"])

	status, _, _ = doReq(t, app, "GET", "/api/devices/dev-a/calls", nil, token)
	require.Equal(t, http.StatusNotFound, status)
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-a/call/reject",
		map[string]any{"caller_jid": "3333333333@s.whatsapp.net", "call_id": "C1"}, token)
	require.Equal(t, http.StatusNotFound, status, "%v", body)

	// Validation before device resolution: missing ids → 400.
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-a/call/reject",
		map[string]any{}, token)
	require.Equal(t, http.StatusBadRequest, status, "%v", body)
	require.Equal(t, "VALIDATION_ERROR", body["code"])

	// No session → 401.
	status, _, _ = doReq(t, app, "GET", "/api/misc/statuses", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
}

// stubPrivacyUser is the embedded user usecase for the account
// privacy + user/* routes: canned success answers, captured writes,
// err/panicErr injection for the device-not-ready states.
type stubPrivacyUser struct {
	err      error
	panicErr error

	pushName       string
	avatarFilename string
	removeCalls    int
	avatarBytes    []byte
	privacyReq     domainUser.ChangePrivacySettingRequest
	lidReq         domainUser.LIDRequest
}

func (s *stubPrivacyUser) gate() error {
	if s.panicErr != nil {
		panic(s.panicErr)
	}
	return s.err
}

func (s *stubPrivacyUser) MyListNewsletter(_ context.Context, _ pagination.Request) (domainUser.MyListNewsletterResponse, error) {
	if err := s.gate(); err != nil {
		return domainUser.MyListNewsletterResponse{}, err
	}
	return domainUser.MyListNewsletterResponse{}, nil
}

func (s *stubPrivacyUser) MyPrivacySetting(_ context.Context) (domainUser.MyPrivacySettingResponse, error) {
	if err := s.gate(); err != nil {
		return domainUser.MyPrivacySettingResponse{}, err
	}
	return domainUser.MyPrivacySettingResponse{
		GroupAdd: "contacts", LastSeen: "contacts", Status: "all",
		Profile: "contacts", ReadReceipts: "all",
	}, nil
}

func (s *stubPrivacyUser) ChangePrivacySetting(_ context.Context, req domainUser.ChangePrivacySettingRequest) (domainUser.MyPrivacySettingResponse, error) {
	if err := s.gate(); err != nil {
		return domainUser.MyPrivacySettingResponse{}, err
	}
	s.privacyReq = req
	resp, _ := s.MyPrivacySetting(context.Background())
	if req.Setting == "last_seen" {
		resp.LastSeen = req.Value
	}
	return resp, nil
}

func (s *stubPrivacyUser) LID(_ context.Context, req domainUser.LIDRequest) (domainUser.LIDResponse, error) {
	if err := s.gate(); err != nil {
		return domainUser.LIDResponse{}, err
	}
	s.lidReq = req
	return domainUser.LIDResponse{LID: "123456789012345@lid", PN: "3333333333@s.whatsapp.net"}, nil
}

func (s *stubPrivacyUser) MyListContacts(_ context.Context, _ pagination.Request) (domainUser.MyListContactsResponse, error) {
	if err := s.gate(); err != nil {
		return domainUser.MyListContactsResponse{}, err
	}
	jid, _ := types.ParseJID("3333333333@s.whatsapp.net")
	return domainUser.MyListContactsResponse{
		Data: []domainUser.MyListContactsResponseData{{JID: jid, Name: "Contact One"}},
	}, nil
}

func (s *stubPrivacyUser) ChangePushName(_ context.Context, req domainUser.ChangePushNameRequest) error {
	if err := s.gate(); err != nil {
		return err
	}
	s.pushName = req.PushName
	return nil
}

func (s *stubPrivacyUser) ChangeAbout(_ context.Context, _ domainUser.ChangeAboutRequest) error {
	return s.gate()
}

func (s *stubPrivacyUser) ChangeAvatar(_ context.Context, req domainUser.ChangeAvatarRequest) error {
	if err := s.gate(); err != nil {
		return err
	}
	s.avatarFilename = req.Avatar.Filename
	file, err := req.Avatar.Open()
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	s.avatarBytes, err = io.ReadAll(file)
	return err
}

func (s *stubPrivacyUser) RemoveAvatar(_ context.Context) error {
	if err := s.gate(); err != nil {
		return err
	}
	s.removeCalls++
	return nil
}

func (s *stubPrivacyUser) Avatar(_ context.Context, _ domainUser.AvatarRequest) (domainUser.AvatarResponse, error) {
	if err := s.gate(); err != nil {
		return domainUser.AvatarResponse{}, err
	}
	return domainUser.AvatarResponse{URL: "https://cdn.example/avatar.jpg", ID: "pic-1", Type: "image"}, nil
}

func (s *stubPrivacyUser) Info(_ context.Context, _ domainUser.InfoRequest) (domainUser.InfoResponse, error) {
	if err := s.gate(); err != nil {
		return domainUser.InfoResponse{}, err
	}
	return domainUser.InfoResponse{Data: []domainUser.InfoResponseData{
		{VerifiedName: "Shop", Status: "open"},
	}}, nil
}

func (s *stubPrivacyUser) IsOnWhatsApp(_ context.Context, _ domainUser.CheckRequest) (domainUser.CheckResponse, error) {
	if err := s.gate(); err != nil {
		return domainUser.CheckResponse{}, err
	}
	return domainUser.CheckResponse{IsOnWhatsApp: true}, nil
}

func (s *stubPrivacyUser) BusinessProfile(_ context.Context, req domainUser.BusinessProfileRequest) (domainUser.BusinessProfileResponse, error) {
	if err := s.gate(); err != nil {
		return domainUser.BusinessProfileResponse{}, err
	}
	return domainUser.BusinessProfileResponse{
		JID: req.Phone, Email: "shop@example.com",
	}, nil
}

// Account privacy route: embedded device (connection_id omitted and
// explicit "") → 200 with the UI PrivacyResponse fields; missing
// accounts:read → 403; cross-tenant → 404; super-admin denied at the
// RequirePermission gate (R20, like every tenant route).
func TestAccountPrivacyRoute(t *testing.T) {
	st := openTestStore(t)
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, newFakeGroupDeviceUsecase(), gateways)
	misc := service.NewMiscService(st, devices, nil, nil, &stubPrivacyUser{}, nil,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })

	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterMiscRoutes(authed, misc)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)

	mustTenantAdminHTTP(t, st, "Privacy Co", "privacy-admin", nil)
	token := loginAs(t, app, "privacy-admin", "password123")
	adminSU, err := st.GetSessionUser(context.Background(), token)
	require.NoError(t, err)
	require.NotNil(t, adminSU.TenantID)
	// dev-a (fake manager) is mapped to this tenant by its JID.
	require.NoError(t, st.MapDevice(context.Background(),
		"111111111111@s.whatsapp.net", *adminSU.TenantID, "Line A"))

	for _, path := range []string{
		"/api/devices/dev-a/user/privacy",
		"/api/devices/dev-a/user/privacy?connection_id=",
	} {
		status, body, _ := doReq(t, app, "GET", path, nil, token)
		require.Equal(t, http.StatusOK, status, "%s %v", path, body)
		require.Equal(t, "SUCCESS", body["code"])
		results, _ := body["results"].(map[string]any)
		require.Equal(t, "contacts", results["group_add"])
		require.Equal(t, "contacts", results["last_seen"])
		require.Equal(t, "all", results["status"])
		require.Equal(t, "contacts", results["profile"])
		require.Equal(t, "all", results["read_receipts"])
	}

	status, body, _ := doReq(t, app, "POST", "/api/devices/dev-a/user/privacy",
		map[string]any{"setting": "last_seen", "value": "none"}, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, "none", results["last_seen"])

	status, body, _ = doReq(t, app, "GET", "/api/devices/dev-a/user/lid?phone=3333333333", nil, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, "123456789012345@lid", results["lid"])
	require.Equal(t, "3333333333@s.whatsapp.net", results["pn"])

	// accounts:write alone does not gain privacy changes.
	writer := mustLimitedToken(t, app, st, token, "Privacy Writer", "privacy-writer",
		[]string{"accounts:read", "accounts:write"})
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-a/user/privacy",
		map[string]any{"setting": "last_seen", "value": "all"}, writer)
	require.Equal(t, http.StatusForbidden, status, "%v", body)

	// Missing accounts:read → 403 at the gate.
	limited := mustLimitedToken(t, app, st, token, "No Accounts", "privacy-limited", []string{"notes:read"})
	status, body, _ = doReq(t, app, "GET", "/api/devices/dev-a/user/privacy", nil, limited)
	require.Equal(t, http.StatusForbidden, status, "%v", body)
	require.Equal(t, "FORBIDDEN", body["code"])

	// Cross-tenant admin → 404 NOT_FOUND, never 403.
	mustTenantAdminHTTP(t, st, "Privacy Other Co", "privacy-other", nil)
	other := loginAs(t, app, "privacy-other", "password123")
	status, body, _ = doReq(t, app, "GET", "/api/devices/dev-a/user/privacy", nil, other)
	require.Equal(t, http.StatusNotFound, status, "%v", body)
	require.Equal(t, "NOT_FOUND", body["code"])

	// Super-admin: denied at the tenant gate (R20).
	superToken := setupSuperAdmin(t, app, "privacy-passcode")
	status, body, _ = doReq(t, app, "GET", "/api/devices/dev-a/user/privacy", nil, superToken)
	require.Equal(t, http.StatusForbidden, status, "%v", body)
	require.Equal(t, "FORBIDDEN", body["code"])

	// No session → 401.
	status, _, _ = doReq(t, app, "GET", "/api/devices/dev-a/user/privacy", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
}

// Uninitialized/unlinked embedded slot → 409 DEVICE_NOT_READY with
// the Arabic message (Instinct #117: this was a live 500
// INTERNAL_ERROR). Both GOWA shapes: ErrWaCLI returned (no client)
// and ErrNotLoggedIn panicked by utils.MustLogin. A genuine failure
// stays 500 INTERNAL_ERROR generic, no raw text.
func TestAccountPrivacyDeviceNotReady(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stub       *stubPrivacyUser
		wantStatus int
		wantCode   string
		wantMsg    string
	}{
		{"returned ErrWaCLI", &stubPrivacyUser{err: pkgError.ErrWaCLI},
			http.StatusConflict, "DEVICE_NOT_READY", "الحساب لسه مش مربوط بواتساب"},
		{"panicked ErrNotLoggedIn", &stubPrivacyUser{panicErr: pkgError.ErrNotLoggedIn},
			http.StatusConflict, "DEVICE_NOT_READY", "الحساب لسه مش مربوط بواتساب"},
		{"panicked ErrNotConnected", &stubPrivacyUser{panicErr: pkgError.ErrNotConnected},
			http.StatusConflict, "DEVICE_NOT_READY", "الحساب لسه مش مربوط بواتساب"},
		{"genuine failure", &stubPrivacyUser{err: errors.New("boom: secret detail")},
			http.StatusInternalServerError, "INTERNAL_ERROR", "حدث خطأ داخلي في الخادم"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := openTestStore(t)
			tenants := service.NewTenantService(st)
			auth := service.NewAuthService(st, tenants)
			gateways := service.NewGatewayService(st)
			devices := service.NewDeviceService(st, tenants, newFakeGroupDeviceUsecase(), gateways)
			misc := service.NewMiscService(st, devices, nil, nil, tc.stub, nil,
				func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })

			app := fiber.New()
			api := app.Group("/api")
			handler.RegisterAuthRoutes(api, auth)
			handler.RegisterMiscRoutes(api.Group("", auth.RequireAuth), misc)

			mustTenantAdminHTTP(t, st, "Privacy NR Co", "privacy-nr-admin", nil)
			token := loginAs(t, app, "privacy-nr-admin", "password123")
			adminSU, err := st.GetSessionUser(context.Background(), token)
			require.NoError(t, err)
			require.NotNil(t, adminSU.TenantID)
			require.NoError(t, st.MapDevice(context.Background(),
				"111111111111@s.whatsapp.net", *adminSU.TenantID, "Line A"))

			status, body, _ := doReq(t, app, "GET", "/api/devices/dev-a/user/privacy", nil, token)
			require.Equal(t, tc.wantStatus, status, "%v", body)
			require.Equal(t, tc.wantCode, body["code"])
			require.Equal(t, tc.wantMsg, body["message"])
		})
	}
}

// Device-grant parity on privacy (Lite account.ts asserts
// assertDeviceAccess on GET /user/privacy too): a restricted
// accounts:read user outside the grant gets 403 DEVICE_FORBIDDEN
// with Lite's Arabic message; inside the grant and with an empty
// allow-list (unrestricted) the read succeeds; cross-tenant stays
// 404 (tenancy before grant, the daily-reset/claim pattern).
func TestAccountPrivacyDeviceGrant(t *testing.T) {
	st := openTestStore(t)
	tenants := service.NewTenantService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, newFakeGroupDeviceUsecase(), gateways)
	misc := service.NewMiscService(st, devices, nil, nil, &stubPrivacyUser{}, nil,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })

	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	handler.RegisterMiscRoutes(api.Group("", auth.RequireAuth), misc)

	mustTenantAdminHTTP(t, st, "Privacy Grant Co", "privacy-grant-admin", nil)
	token := loginAs(t, app, "privacy-grant-admin", "password123")
	adminSU, err := st.GetSessionUser(context.Background(), token)
	require.NoError(t, err)
	require.NotNil(t, adminSU.TenantID)
	require.NoError(t, st.MapDevice(context.Background(),
		"111111111111@s.whatsapp.net", *adminSU.TenantID, "Line A"))
	path := "/api/devices/dev-a/user/privacy"

	// Restricted to another device, holding accounts:read.
	restricted := mustLimitedToken(t, app, st, token, "Privacy Restricted", "privacy-restricted",
		[]string{"accounts:read"})
	restrictTokenToDevices(t, st, restricted,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: "999999999999@s.whatsapp.net"})
	status, body, _ := doReq(t, app, "GET", path, nil, restricted)
	require.Equal(t, http.StatusForbidden, status, "%v", body)
	require.Equal(t, "DEVICE_FORBIDDEN", body["code"])
	require.Equal(t, "غير مصرح لك بالوصول إلى حساب واتساب هذا", body["message"])

	// Granted this device (canonical storage JID): 200.
	granted := mustLimitedToken(t, app, st, token, "Privacy Granted", "privacy-granted",
		[]string{"accounts:read"})
	restrictTokenToDevices(t, st, granted,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: "111111111111@s.whatsapp.net"})
	status, body, _ = doReq(t, app, "GET", path, nil, granted)
	require.Equal(t, http.StatusOK, status, "%v", body)
	require.Equal(t, "SUCCESS", body["code"])

	// Empty allow-list = unrestricted: 200.
	unrestricted := mustLimitedToken(t, app, st, token, "Privacy Unrestricted", "privacy-unrestricted",
		[]string{"accounts:read"})
	status, _, _ = doReq(t, app, "GET", path, nil, unrestricted)
	require.Equal(t, http.StatusOK, status)

	// Cross-tenant restricted admin: 404 NOT_FOUND, never 403.
	mustTenantAdminHTTP(t, st, "Privacy Grant Other Co", "privacy-grant-other", nil)
	other := loginAs(t, app, "privacy-grant-other", "password123")
	restrictTokenToDevices(t, st, other,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: "999999999999@s.whatsapp.net"})
	status, body, _ = doReq(t, app, "GET", path, nil, other)
	require.Equal(t, http.StatusNotFound, status, "%v", body)
	require.Equal(t, "NOT_FOUND", body["code"])
}

// accountUserApp builds the misc-routes app with the stub user
// usecase and one tenant admin whose dev-a is mapped (the privacy
// tests' setup, shared by the user/* route tests).
func accountUserApp(t *testing.T, stub *stubPrivacyUser, tenantName, username string) (*fiber.App, *store.Store, string) {
	t.Helper()
	st := openTestStore(t)
	tenants := service.NewTenantService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, newFakeGroupDeviceUsecase(), gateways)
	misc := service.NewMiscService(st, devices, nil, nil, stub, nil,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })

	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	handler.RegisterMiscRoutes(api.Group("", auth.RequireAuth), misc)

	mustTenantAdminHTTP(t, st, tenantName, username, nil)
	token := loginAs(t, app, username, "password123")
	adminSU, err := st.GetSessionUser(context.Background(), token)
	require.NoError(t, err)
	require.NotNil(t, adminSU.TenantID)
	require.NoError(t, st.MapDevice(context.Background(),
		"111111111111@s.whatsapp.net", *adminSU.TenantID, "Line A"))
	return app, st, token
}

// Account user/* routes (Lite account.ts siblings of privacy):
// embedded success envelopes with Lite's exact success messages,
// validation 400s with Lite's exact Arabic copy, missing
// accounts:read/write → 403, cross-tenant → 404, super-admin denied
// at the RequirePermission gate (R20), no session → 401.
func TestAccountUserRoutes(t *testing.T) {
	stub := &stubPrivacyUser{}
	app, st, token := accountUserApp(t, stub, "User Routes Co", "user-routes-admin")
	base := "/api/devices/dev-a/user"

	status, body, _ := doReq(t, app, "GET", base+"/contacts?connection_id=", nil, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	require.Equal(t, "SUCCESS", body["code"])
	contacts, _ := body["results"].([]any)
	require.Len(t, contacts, 1)
	contact, _ := contacts[0].(map[string]any)
	require.Equal(t, "3333333333@s.whatsapp.net", contact["jid"])
	require.Equal(t, "Contact One", contact["name"])

	status, body, _ = doReq(t, app, "POST", base+"/pushname",
		map[string]any{"push_name": "  متجر الاختبار  "}, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	require.Equal(t, "SUCCESS", body["code"])
	require.Equal(t, "تم تحديث اسم الحساب", body["message"])
	require.Equal(t, "متجر الاختبار", stub.pushName)

	status, body, _ = doReq(t, app, "POST", base+"/avatar", map[string]any{
		"filename": "pic.png", "mimeType": "image/png", "dataBase64": "iVBORw==",
	}, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	require.Equal(t, "تم تحديث الصورة الشخصية", body["message"])
	require.Equal(t, "pic.png", stub.avatarFilename)
	require.NotEmpty(t, stub.avatarBytes)

	status, body, _ = doReq(t, app, "DELETE", base+"/avatar", nil, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	require.Equal(t, "SUCCESS", body["code"])
	require.Equal(t, "تم حذف الصورة الشخصية", body["message"])
	require.Equal(t, 1, stub.removeCalls)
	// Repeated removal (no picture left) is still a success.
	status, body, _ = doReq(t, app, "DELETE", base+"/avatar", nil, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	require.Equal(t, 2, stub.removeCalls)

	status, body, _ = doReq(t, app, "GET", base+"/avatar?phone=966500000001&is_preview=true", nil, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, "https://cdn.example/avatar.jpg", results["url"])

	status, body, _ = doReq(t, app, "GET", base+"/info?phone=966500000001", nil, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	results, _ = body["results"].(map[string]any)
	data, _ := results["data"].([]any)
	require.Len(t, data, 1)

	status, body, _ = doReq(t, app, "GET", base+"/check?phone=966500000001", nil, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["is_on_whatsapp"])

	status, body, _ = doReq(t, app, "GET", base+"/business-profile?phone=966500000001", nil, token)
	require.Equal(t, http.StatusOK, status, "%v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, "shop@example.com", results["email"])

	// Validation: Lite's exact Arabic copy, VALIDATION_ERROR code.
	for _, tc := range []struct {
		method, path string
		body         any
		msg          string
	}{
		{"POST", base + "/pushname", map[string]any{"push_name": "  "}, "الاسم مطلوب"},
		{"POST", base + "/pushname", map[string]any{"push_name": 42}, "الاسم مطلوب"},
		{"POST", base + "/avatar", map[string]any{
			"filename": "a.bmp", "mimeType": "image/bmp", "dataBase64": "aGk=",
		}, "صيغة الصورة غير مدعومة (PNG / JPG / WEBP فقط)"},
		{"GET", base + "/avatar", nil, "الرقم أو المعرّف مطلوب"},
		{"GET", base + "/info?phone=", nil, "الرقم أو المعرّف مطلوب"},
		{"GET", base + "/check", nil, "الرقم مطلوب"},
		{"GET", base + "/business-profile", nil, "الرقم مطلوب"},
	} {
		status, body, _ := doReq(t, app, tc.method, tc.path, tc.body, token)
		require.Equal(t, http.StatusBadRequest, status, "%s %s %v", tc.method, tc.path, body)
		require.Equal(t, "VALIDATION_ERROR", body["code"], tc.path)
		require.Equal(t, tc.msg, body["message"], tc.path)
	}

	// Validation messages localize by Accept-Language: English first
	// tag → English copy; Arabic/absent → Lite's exact Arabic copy.
	// Envelope, code and status are unchanged.
	doReqLang := func(method, path string, reqBody any, lang string) (int, map[string]any) {
		var buf bytes.Buffer
		if reqBody != nil {
			require.NoError(t, json.NewEncoder(&buf).Encode(reqBody))
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		if lang != "" {
			req.Header.Set("Accept-Language", lang)
		}
		resp, err := app.Test(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var decoded map[string]any
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&decoded))
		return resp.StatusCode, decoded
	}
	for _, tc := range []struct {
		method, path, lang, msg string
		body                    any
	}{
		{"POST", base + "/pushname", "en", "Name is required", map[string]any{"push_name": "  "}},
		{"GET", base + "/info?phone=", "en", "Phone number or ID is required", nil},
		{"GET", base + "/check", "en-US,ar;q=0.8", "Phone number is required", nil},
		{"GET", base + "/business-profile", "en", "Phone number is required", nil},
		{"POST", base + "/avatar", "en", "Unsupported image format (PNG / JPG / WEBP only)", map[string]any{
			"filename": "a.bmp", "mimeType": "image/bmp", "dataBase64": "aGk=",
		}},
		{"POST", base + "/pushname", "ar", "الاسم مطلوب", map[string]any{"push_name": ""}},
		{"POST", base + "/pushname", "ar,en;q=0.8", "الاسم مطلوب", map[string]any{"push_name": ""}},
		{"GET", base + "/check", "", "الرقم مطلوب", nil},
	} {
		status, body := doReqLang(tc.method, tc.path, tc.body, tc.lang)
		require.Equal(t, http.StatusBadRequest, status, "%s %s %v", tc.method, tc.path, body)
		require.Equal(t, "VALIDATION_ERROR", body["code"], tc.path)
		require.Equal(t, tc.msg, body["message"], "%s lang=%s", tc.path, tc.lang)
	}

	// Missing accounts:read → 403 on reads; accounts:read alone → 403
	// on writes.
	readOnly := mustLimitedToken(t, app, st, token, "Accounts Read", "user-routes-read",
		[]string{"accounts:read"})
	noAccounts := mustLimitedToken(t, app, st, token, "No Accounts", "user-routes-none",
		[]string{"notes:read"})
	for _, tc := range []struct {
		method, path, tok string
		body              any
	}{
		{"GET", base + "/contacts", noAccounts, nil},
		{"GET", base + "/avatar?phone=966500000001", noAccounts, nil},
		{"GET", base + "/info?phone=966500000001", noAccounts, nil},
		{"GET", base + "/check?phone=966500000001", noAccounts, nil},
		{"GET", base + "/business-profile?phone=966500000001", noAccounts, nil},
		{"POST", base + "/pushname", readOnly, map[string]any{"push_name": "X"}},
		{"POST", base + "/avatar", readOnly, map[string]any{
			"mimeType": "image/png", "dataBase64": "aGk=",
		}},
		{"DELETE", base + "/avatar", readOnly, nil},
	} {
		status, body, _ := doReq(t, app, tc.method, tc.path, tc.body, tc.tok)
		require.Equal(t, http.StatusForbidden, status, "%s %s %v", tc.method, tc.path, body)
		require.Equal(t, "FORBIDDEN", body["code"], tc.path)
	}
	// The read-only token can read.
	status, _, _ = doReq(t, app, "GET", base+"/contacts", nil, readOnly)
	require.Equal(t, http.StatusOK, status)

	// Cross-tenant admin → 404 NOT_FOUND, never 403.
	mustTenantAdminHTTP(t, st, "User Routes Other Co", "user-routes-other", nil)
	other := loginAs(t, app, "user-routes-other", "password123")
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"GET", base + "/contacts", nil},
		{"POST", base + "/pushname", map[string]any{"push_name": "X"}},
		{"POST", base + "/avatar", map[string]any{"mimeType": "image/png", "dataBase64": "aGk="}},
		{"DELETE", base + "/avatar", nil},
		{"GET", base + "/avatar?phone=966500000001", nil},
		{"GET", base + "/info?phone=966500000001", nil},
		{"GET", base + "/check?phone=966500000001", nil},
		{"GET", base + "/business-profile?phone=966500000001", nil},
	} {
		status, body, _ := doReq(t, app, tc.method, tc.path, tc.body, other)
		require.Equal(t, http.StatusNotFound, status, "%s %s %v", tc.method, tc.path, body)
		require.Equal(t, "NOT_FOUND", body["code"], tc.path)
	}

	// Super-admin: denied at the tenant gate (R20).
	superToken := setupSuperAdmin(t, app, "user-routes-passcode")
	status, body, _ = doReq(t, app, "GET", base+"/contacts", nil, superToken)
	require.Equal(t, http.StatusForbidden, status, "%v", body)
	require.Equal(t, "FORBIDDEN", body["code"])
	status, body, _ = doReq(t, app, "POST", base+"/pushname",
		map[string]any{"push_name": "X"}, superToken)
	require.Equal(t, http.StatusForbidden, status, "%v", body)

	// No session → 401.
	status, _, _ = doReq(t, app, "GET", base+"/contacts", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
}

// Business profile 404 mapping at the handler: only the
// missing-business-profile failure becomes 404
// BUSINESS_PROFILE_NOT_FOUND with Lite's Arabic message; a genuine
// failure stays the generic 500.
func TestAccountBusinessProfileNotFoundRoute(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stub       *stubPrivacyUser
		wantStatus int
		wantCode   string
		wantMsg    string
	}{
		{"missing business profile",
			&stubPrivacyUser{err: errors.New("missing jid in business profile")},
			http.StatusNotFound, "BUSINESS_PROFILE_NOT_FOUND",
			"هذا الرقم ليس حساب واتساب أعمال — لا يوجد ملف أعمال لعرضه"},
		{"genuine failure",
			&stubPrivacyUser{err: errors.New("boom: secret detail")},
			http.StatusInternalServerError, "INTERNAL_ERROR", "حدث خطأ داخلي في الخادم"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, _, token := accountUserApp(t, tc.stub, "Biz Co", "biz-admin")
			status, body, _ := doReq(t, app, "GET",
				"/api/devices/dev-a/user/business-profile?phone=966500000001", nil, token)
			require.Equal(t, tc.wantStatus, status, "%v", body)
			require.Equal(t, tc.wantCode, body["code"])
			require.Equal(t, tc.wantMsg, body["message"])
		})
	}
}

// Unlinked embedded slot on the user/* routes → 409
// DEVICE_NOT_READY with the Arabic message (returned and panicked
// shapes), never the generic 500.
func TestAccountUserRoutesDeviceNotReadyRoute(t *testing.T) {
	for _, stub := range []*stubPrivacyUser{
		{err: pkgError.ErrWaCLI},
		{panicErr: pkgError.ErrNotLoggedIn},
	} {
		app, _, token := accountUserApp(t, stub, "NR Co", "nr-admin")
		for _, tc := range []struct {
			method, path string
			body         any
		}{
			{"GET", "/api/devices/dev-a/user/contacts", nil},
			{"POST", "/api/devices/dev-a/user/pushname", map[string]any{"push_name": "X"}},
			{"GET", "/api/devices/dev-a/user/check?phone=966500000001", nil},
		} {
			status, body, _ := doReq(t, app, tc.method, tc.path, tc.body, token)
			require.Equal(t, http.StatusConflict, status, "%s %v", tc.path, body)
			require.Equal(t, "DEVICE_NOT_READY", body["code"], tc.path)
			require.Equal(t, "الحساب لسه مش مربوط بواتساب", body["message"], tc.path)
		}
	}
}

// Device-grant parity on the user/* routes (Lite account.ts asserts
// assertDeviceAccess on every one): a restricted accounts:read+write
// user outside the grant gets 403 DEVICE_FORBIDDEN; inside the grant
// the routes succeed; cross-tenant stays 404.
func TestAccountUserRoutesDeviceGrant(t *testing.T) {
	app, st, token := accountUserApp(t, &stubPrivacyUser{}, "Grant Co", "grant-admin")
	base := "/api/devices/dev-a/user"
	routes := []struct {
		method, path string
		body         any
	}{
		{"GET", base + "/contacts", nil},
		{"POST", base + "/pushname", map[string]any{"push_name": "X"}},
		{"POST", base + "/avatar", map[string]any{"mimeType": "image/png", "dataBase64": "aGk="}},
		{"DELETE", base + "/avatar", nil},
		{"GET", base + "/avatar?phone=966500000001", nil},
		{"GET", base + "/info?phone=966500000001", nil},
		{"GET", base + "/check?phone=966500000001", nil},
		{"GET", base + "/business-profile?phone=966500000001", nil},
	}

	restricted := mustLimitedToken(t, app, st, token, "Grant Restricted", "grant-restricted",
		[]string{"accounts:read", "accounts:write"})
	restrictTokenToDevices(t, st, restricted,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: "999999999999@s.whatsapp.net"})
	for _, tc := range routes {
		status, body, _ := doReq(t, app, tc.method, tc.path, tc.body, restricted)
		require.Equal(t, http.StatusForbidden, status, "%s %s %v", tc.method, tc.path, body)
		require.Equal(t, "DEVICE_FORBIDDEN", body["code"], tc.path)
		require.Equal(t, "غير مصرح لك بالوصول إلى حساب واتساب هذا", body["message"], tc.path)
	}

	granted := mustLimitedToken(t, app, st, token, "Grant Granted", "grant-granted",
		[]string{"accounts:read", "accounts:write"})
	restrictTokenToDevices(t, st, granted,
		store.DeviceAccessPair{ConnectionID: "", DeviceID: "111111111111@s.whatsapp.net"})
	for _, tc := range routes {
		status, body, _ := doReq(t, app, tc.method, tc.path, tc.body, granted)
		require.Equal(t, http.StatusOK, status, "%s %s %v", tc.method, tc.path, body)
		require.Equal(t, "SUCCESS", body["code"], tc.path)
	}
}
