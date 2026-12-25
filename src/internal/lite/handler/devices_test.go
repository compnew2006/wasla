package handler_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"

	domainApp "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/app"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/types"
)

// handlerFakeDevices is the in-memory device usecase for the HTTP tests
// (same shape as the service test fake; handler_test cannot import
// service_test).
type handlerFakeDevices struct {
	mu        sync.Mutex
	devices   map[string]*domainDevice.Device
	seq       int
	loginResp domainApp.LoginResponse
}

func newHandlerFakeDevices() *handlerFakeDevices {
	return &handlerFakeDevices{devices: map[string]*domainDevice.Device{}}
}

func (f *handlerFakeDevices) ListDevices(_ context.Context, _ pagination.Request) (pagination.Page[domainDevice.Device], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]domainDevice.Device, 0, len(f.devices))
	for _, d := range f.devices {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return pagination.Page[domainDevice.Device]{Data: out, Pagination: pagination.Metadata{Total: len(out)}}, nil
}

func (f *handlerFakeDevices) GetDevice(_ context.Context, deviceID string) (*domainDevice.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.devices[deviceID]; ok {
		cp := *d
		return &cp, nil
	}
	return nil, fmt.Errorf("device %s not found", deviceID)
}

// v10 per-device proxy surface; Lite does not call it yet.
func (f *handlerFakeDevices) SetDeviceProxy(_ context.Context, _, _ string) (domainDevice.ProxySettings, error) {
	return domainDevice.ProxySettings{}, nil
}

func (f *handlerFakeDevices) GetDeviceProxy(_ context.Context, _ string) (domainDevice.ProxySettings, error) {
	return domainDevice.ProxySettings{}, nil
}

func (f *handlerFakeDevices) CheckDeviceProxy(_ context.Context, _, _ string) (domainDevice.ProxyCheck, error) {
	return domainDevice.ProxyCheck{}, nil
}

// v10 passkey pairing surface; Lite does not call it yet.
func (f *handlerFakeDevices) PasskeyChallenge(_ context.Context, _ string) (domainApp.PasskeyChallengeResponse, error) {
	return domainApp.PasskeyChallengeResponse{}, nil
}

func (f *handlerFakeDevices) PasskeyResponse(_ context.Context, _ string, _ *types.WebAuthnResponse) error {
	return nil
}

func (f *handlerFakeDevices) PasskeyConfirm(_ context.Context, _ string) error {
	return nil
}

func (f *handlerFakeDevices) AddDevice(_ context.Context, req domainDevice.AddRequest) (*domainDevice.Device, error) {
	deviceID := req.DeviceID
	f.mu.Lock()
	defer f.mu.Unlock()
	if deviceID == "" {
		f.seq++
		deviceID = fmt.Sprintf("dev-%d", f.seq)
	}
	if _, ok := f.devices[deviceID]; ok {
		return nil, fmt.Errorf("device %s already exists", deviceID)
	}
	d := &domainDevice.Device{ID: deviceID, State: domainDevice.DeviceStateDisconnected}
	f.devices[deviceID] = d
	cp := *d
	return &cp, nil
}

func (f *handlerFakeDevices) RemoveDevice(_ context.Context, deviceID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.devices[deviceID]; !ok {
		return pkgError.ErrDeviceNotFound
	}
	delete(f.devices, deviceID)
	return nil
}

func (f *handlerFakeDevices) LoginDevice(_ context.Context, _ string) (domainApp.LoginResponse, error) {
	return f.loginResp, nil
}

func (f *handlerFakeDevices) LoginDeviceWithCode(_ context.Context, _ string, _ string) (string, error) {
	return "1234-5678", nil
}

func (f *handlerFakeDevices) LogoutDevice(_ context.Context, deviceID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.devices[deviceID]
	if !ok {
		return pkgError.ErrDeviceNotFound
	}
	d.State = domainDevice.DeviceStateDisconnected
	d.JID = ""
	return nil
}

func (f *handlerFakeDevices) ReconnectDevice(_ context.Context, deviceID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.devices[deviceID]; !ok {
		return fmt.Errorf("device %s not found", deviceID)
	}
	return nil
}

func (f *handlerFakeDevices) GetStatus(_ context.Context, deviceID string) (domainApp.StatusResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.devices[deviceID]
	if !ok {
		return domainApp.StatusResponse{}, fmt.Errorf("device %s not found", deviceID)
	}
	switch d.State {
	case domainDevice.DeviceStateLoggedIn:
		return domainApp.StatusResponse{DeviceID: deviceID, IsConnected: true, IsLoggedIn: true}, nil
	case domainDevice.DeviceStateConnected:
		return domainApp.StatusResponse{DeviceID: deviceID, IsConnected: true}, nil
	default:
		return domainApp.StatusResponse{DeviceID: deviceID}, nil
	}
}

func (f *handlerFakeDevices) SetDeviceWebhook(_ context.Context, _ string, _ string) error {
	return nil
}

func (f *handlerFakeDevices) GetDeviceWebhook(_ context.Context, _ string) (string, error) {
	return "", nil
}

func (f *handlerFakeDevices) PatchDeviceWebhookConfig(_ context.Context, _ string, _ chatstorage.DeviceWebhookPatch) (*chatstorage.DeviceWebhookConfig, error) {
	return &chatstorage.DeviceWebhookConfig{}, nil
}

func (f *handlerFakeDevices) GetDeviceWebhookConfig(_ context.Context, _ string) (*chatstorage.DeviceWebhookConfig, error) {
	return nil, nil
}

func (f *handlerFakeDevices) setLoggedIn(deviceID, nonADJID, phone string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.devices[deviceID]; ok {
		d.State = domainDevice.DeviceStateLoggedIn
		d.JID = nonADJID
		d.PhoneNumber = phone
	}
}

// testDevicesApp mirrors the registerLiteAPI mount in src/cmd/rest.go:
// auth routes public, tenancy + devices + gateways behind RequireAuth,
// /api/admin behind RequireAuth + RequireSuperAdmin — the admin group
// LAST, because Fiber v3 group middleware runs for every route
// registered after it on the same parent.
func testDevicesApp(st *store.Store, fake *handlerFakeDevices) *fiber.App {
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fake, gateways)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterTenancyRoutes(authed, tenants)
	handler.RegisterDeviceRoutes(authed, devices)
	handler.RegisterGatewayRoutes(authed, gateways)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	return app
}

// mustTenantAdmin creates a tenant with a plan (maxDevices) and logs in
// as its admin, returning the bearer token.
func mustTenantAdmin(t *testing.T, app *fiber.App, st *store.Store, maxDevices int, tag string) string {
	t.Helper()
	ctx := context.Background()
	plans := service.NewPlanService(st)
	plan, err := plans.CreatePlan(ctx, &store.Plan{
		Name: "plan-" + tag, MaxDevices: maxDevices, MaxUsers: 0,
		StorageQuotaBytes: 0, DurationDays: 365,
	})
	require.NoError(t, err)
	tenants := service.NewTenantService(st)
	_, _, err = tenants.CreateTenantWithAdmin(
		ctx, "Tenant "+tag, plan.ID, nil, "admin-"+tag, "password123", "Admin "+tag)
	require.NoError(t, err)
	return loginAs(t, app, "admin-"+tag, "password123")
}

func doReqRaw(t *testing.T, app *fiber.App, method, path string, token string) (int, []byte, http.Header) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, raw, resp.Header
}

func TestDeviceRoutesRequireAuth(t *testing.T) {
	st := openTestStore(t)
	app := testDevicesApp(st, newHandlerFakeDevices())

	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/devices"},
		{"POST", "/api/devices"},
		{"GET", "/api/devices/main/status"},
		{"GET", "/api/unified/accounts"},
		{"GET", "/api/users/assignable-accounts"},
		{"GET", "/api/settings/gateways"},
		{"POST", "/api/settings/gateways"},
	} {
		status, _, _ := doReq(t, app, tc.method, tc.path, nil, "")
		require.Equal(t, http.StatusUnauthorized, status, "%s %s", tc.method, tc.path)
	}
}

func TestDeviceHTTPFlow(t *testing.T) {
	st := openTestStore(t)
	fake := newHandlerFakeDevices()
	app := testDevicesApp(st, fake)
	token := mustTenantAdmin(t, app, st, 0, "flow")

	// Empty list first.
	status, body, _ := doReq(t, app, "GET", "/api/devices", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "SUCCESS", body["code"])
	results, _ := body["results"].([]any)
	require.Empty(t, results)

	// Create a device (201), then list it.
	status, body, _ = doReq(t, app, "POST", "/api/devices",
		map[string]any{"device_id": "main", "display_name": "Main line"}, token)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	created, _ := body["results"].(map[string]any)
	require.Equal(t, "main", created["id"])
	require.Equal(t, "Main line", created["alias"])

	status, body, _ = doReq(t, app, "GET", "/api/devices", nil, token)
	require.Equal(t, http.StatusOK, status)
	results, _ = body["results"].([]any)
	require.Len(t, results, 1)

	// Alias update.
	status, body, _ = doReq(t, app, "PATCH", "/api/devices/main/alias",
		map[string]any{"alias": "Renamed"}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	aliased, _ := body["results"].(map[string]any)
	require.Equal(t, "Renamed", aliased["alias"])

	// Status + login code + logout + reconnect.
	status, body, _ = doReq(t, app, "GET", "/api/devices/main/status", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	statusRes, _ := body["results"].(map[string]any)
	require.Equal(t, false, statusRes["is_connected"])

	status, body, _ = doReq(t, app, "POST", "/api/devices/main/login/code",
		map[string]any{"phone": "966561853319"}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	codeRes, _ := body["results"].(map[string]any)
	require.Equal(t, "1234-5678", codeRes["pair_code"])

	status, body, _ = doReq(t, app, "POST", "/api/devices/main/logout", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "POST", "/api/devices/main/reconnect", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	// Unified accounts + assignable accounts list the same device.
	status, body, _ = doReq(t, app, "GET", "/api/unified/accounts", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	accounts, _ := body["results"].([]any)
	require.Len(t, accounts, 1)
	status, body, _ = doReq(t, app, "GET", "/api/users/assignable-accounts", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	catalog, _ := body["results"].(map[string]any)
	require.Equal(t, true, catalog["gowa_reachable"])
	catAccounts, _ := catalog["accounts"].([]any)
	require.Len(t, catAccounts, 1)

	// Delete, then the list is empty again.
	status, body, _ = doReq(t, app, "DELETE", "/api/devices/main", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "GET", "/api/devices", nil, token)
	require.Equal(t, http.StatusOK, status)
	results, _ = body["results"].([]any)
	require.Empty(t, results)
}

func TestDeviceHTTPLoginQRImage(t *testing.T) {
	st := openTestStore(t)
	fake := newHandlerFakeDevices()
	png := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	qrPath := filepath.Join(t.TempDir(), "scan-qr-test.png")
	require.NoError(t, os.WriteFile(qrPath, png, 0o600))
	fake.loginResp = domainApp.LoginResponse{ImagePath: qrPath, Duration: 30}
	app := testDevicesApp(st, fake)
	token := mustTenantAdmin(t, app, st, 0, "qr")

	status, body, _ := doReq(t, app, "POST", "/api/devices",
		map[string]any{"device_id": "main"}, token)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)

	// Login issues a QR link pointing at our own qr-image route.
	status, body, _ = doReq(t, app, "GET", "/api/devices/main/login", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	qr, _ := body["results"].(map[string]any)
	qrLink, _ := qr["qr_link"].(string)
	require.Contains(t, qrLink, "/api/devices/main/qr-image")
	require.Equal(t, float64(30), qr["qr_duration"])

	// The qr-image route serves the PNG bytes.
	status, raw, header := doReqRaw(t, app, "GET", "/api/devices/main/qr-image", token)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "image/png", header.Get("Content-Type"))
	require.Equal(t, png, raw)
}

func TestDeviceHTTPCrossTenantIs404(t *testing.T) {
	st := openTestStore(t)
	fake := newHandlerFakeDevices()
	app := testDevicesApp(st, fake)
	tokenA := mustTenantAdmin(t, app, st, 0, "a")
	tokenB := mustTenantAdmin(t, app, st, 0, "b")

	status, _, _ := doReq(t, app, "POST", "/api/devices",
		map[string]any{"device_id": "main"}, tokenA)
	require.Equal(t, http.StatusCreated, status)

	for _, path := range []string{
		"/api/devices/main/status",
		"/api/devices/main/login",
		"/api/devices/main/qr-image",
	} {
		status, body, _ := doReq(t, app, "GET", path, nil, tokenB)
		require.Equal(t, http.StatusNotFound, status, "GET %s body: %v", path, body)
	}
	status, body, _ := doReq(t, app, "POST", "/api/devices/main/logout", nil, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
	status, body, _ = doReq(t, app, "DELETE", "/api/devices/main", nil, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
}

// Cross-tenant device_id collision (Instinct PR22 eval): device ids are
// a global namespace, so B reusing A's id is a clean 409 DEVICE_ID_TAKEN
// with a generic message — identical to A's own duplicate, revealing
// nothing about the owner — never a 500. B still cannot see or touch
// A's device, and A's device is unchanged.
func TestDeviceHTTPCrossTenantCreateCollisionIs409(t *testing.T) {
	st := openTestStore(t)
	fake := newHandlerFakeDevices()
	app := testDevicesApp(st, fake)
	tokenA := mustTenantAdmin(t, app, st, 0, "ca")
	tokenB := mustTenantAdmin(t, app, st, 0, "cb")

	status, body, _ := doReq(t, app, "POST", "/api/devices",
		map[string]any{"device_id": "main", "display_name": "A line"}, tokenA)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)

	// B creating the same device_id: 409, generic, no owner leak.
	status, bodyB, _ := doReq(t, app, "POST", "/api/devices",
		map[string]any{"device_id": "main", "display_name": "B line"}, tokenB)
	require.Equal(t, http.StatusConflict, status, "body: %v", bodyB)
	require.Equal(t, "DEVICE_ID_TAKEN", bodyB["code"])
	require.NotContains(t, bodyB["message"], "another tenant")
	require.NotContains(t, bodyB["message"], "A line")
	require.NotContains(t, bodyB["message"], "lite ")

	// Same-tenant duplicate: byte-identical refusal, so the response
	// cannot distinguish "mine" from "another tenant's".
	status, bodyA, _ := doReq(t, app, "POST", "/api/devices",
		map[string]any{"device_id": "main", "display_name": "A again"}, tokenA)
	require.Equal(t, http.StatusConflict, status, "body: %v", bodyA)
	require.Equal(t, bodyB, bodyA)

	// B cannot see, read, rename or delete A's device.
	status, body, _ = doReq(t, app, "GET", "/api/devices", nil, tokenB)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].([]any)
	require.Empty(t, results)
	status, body, _ = doReq(t, app, "GET", "/api/devices/main/status", nil, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
	status, body, _ = doReq(t, app, "PATCH", "/api/devices/main/alias",
		map[string]any{"alias": "Hijacked"}, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
	status, body, _ = doReq(t, app, "DELETE", "/api/devices/main", nil, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)

	// A's device is untouched: still listed once, original alias.
	status, body, _ = doReq(t, app, "GET", "/api/devices", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].([]any)
	require.Len(t, results, 1)
	row, _ := results[0].(map[string]any)
	require.Equal(t, "main", row["id"])
	require.Equal(t, "A line", row["alias"])
}

func TestDeviceHTTPQuotaIs409(t *testing.T) {
	st := openTestStore(t)
	app := testDevicesApp(st, newHandlerFakeDevices())
	token := mustTenantAdmin(t, app, st, 1, "quota")

	status, _, _ := doReq(t, app, "POST", "/api/devices",
		map[string]any{"device_id": "one"}, token)
	require.Equal(t, http.StatusCreated, status)
	status, body, _ := doReq(t, app, "POST", "/api/devices",
		map[string]any{"device_id": "two"}, token)
	require.Equal(t, http.StatusConflict, status, "body: %v", body)
	require.Equal(t, "QUOTA_EXCEEDED", body["code"])
	require.Contains(t, body["message"], "limit 1")
}

func TestDeviceHTTPRemoteDevicesEndToEnd(t *testing.T) {
	// Fix round 1, I1+I2+I4 over HTTP: a remote device appears in
	// GET /devices, its status/logout/delete work without connection_id,
	// tenant B sees nothing, and the super-admin status read is 200.
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		remote := map[string]any{"id": "remote-1", "phone_number": "966500000001",
			"state": "logged_in", "jid": "966500000001@s.whatsapp.net", "created_at": "2026-12-11T00:00:00Z"}
		writeEnv := func(results any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "SUCCESS", "message": "ok", "results": results})
		}
		switch {
		case r.URL.Path == "/devices" && r.Method == http.MethodPost:
			writeEnv(remote)
		case r.URL.Path == "/devices":
			writeEnv(map[string]any{"data": []map[string]any{remote},
				"pagination": map[string]any{"limit": 0, "offset": 0, "total": 1}})
		case r.URL.Path == "/app/info":
			writeEnv(map[string]any{"version": "1.0.0", "os": "linux"})
		case r.URL.Path == "/devices/remote-1/status":
			writeEnv(map[string]any{"device_id": "remote-1", "is_connected": true, "is_logged_in": true})
		case r.URL.Path == "/devices/remote-1/logout":
			writeEnv(map[string]any{})
		case r.URL.Path == "/devices/remote-1" && r.Method == http.MethodDelete:
			writeEnv(map[string]any{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(mock.Close)

	st := openTestStore(t)
	app := testDevicesApp(st, newHandlerFakeDevices())
	tokenA := mustTenantAdmin(t, app, st, 0, "ra")
	tokenB := mustTenantAdmin(t, app, st, 0, "rb")
	superToken := setupSuperAdmin(t, app, "bootstrap-passcode")

	// Tenant A registers the remote gateway (probe runs against the mock).
	status, body, _ := doReq(t, app, "POST", "/api/settings/gateways",
		map[string]any{"name": "Remote", "url": mock.URL, "enabled": true}, tokenA)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	created, _ := body["results"].(map[string]any)
	connID, _ := created["id"].(string)
	require.NotEmpty(t, connID)

	// Tenant A creates the remote device through the API (maps it to A).
	status, body, _ = doReq(t, app, "POST", "/api/devices",
		map[string]any{"device_id": "remote-1", "connection_id": connID}, tokenA)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	createdDev, _ := body["results"].(map[string]any)
	jid, _ := createdDev["id"].(string)
	require.Equal(t, "966500000001@s.whatsapp.net", jid)

	// GET /devices shows the remote device for A (I2) and nothing for B (I1).
	status, body, _ = doReq(t, app, "GET", "/api/devices", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].([]any)
	require.Len(t, results, 1)
	row, _ := results[0].(map[string]any)
	require.Equal(t, jid, row["id"])
	require.Equal(t, connID, row["connection_id"])
	status, body, _ = doReq(t, app, "GET", "/api/devices", nil, tokenB)
	require.Equal(t, http.StatusOK, status)
	results, _ = body["results"].([]any)
	require.Empty(t, results)

	// Status + logout without connection_id resolve server-side (I2).
	status, body, _ = doReq(t, app, "GET", "/api/devices/"+jid+"/status", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	statusRes, _ := body["results"].(map[string]any)
	require.Equal(t, true, statusRes["is_logged_in"])
	status, body, _ = doReq(t, app, "POST", "/api/devices/"+jid+"/logout", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	// Super-admin status read is 403 at the gate (R20 — fix round 1,
	// I1): the platform super-admin holds no tenant permissions, even
	// though its session carries all 33 keys.
	status, body, _ = doReq(t, app, "GET", "/api/devices/"+jid+"/status", nil, superToken)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)

	// Tenant B still gets 404 for the device (cross-tenant, R-T4).
	status, body, _ = doReq(t, app, "GET", "/api/devices/"+jid+"/status", nil, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)

	// Delete without connection_id removes the remote device + mapping.
	status, body, _ = doReq(t, app, "DELETE", "/api/devices/"+jid, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "GET", "/api/devices", nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	results, _ = body["results"].([]any)
	require.Empty(t, results)
}

// PR22 (D21): Arabic creation name → 400 naming the rule; English → 201.
func TestDeviceHTTPCreateEnglishOnlyName(t *testing.T) {
	st := openTestStore(t)
	app := testDevicesApp(st, newHandlerFakeDevices())
	token := mustTenantAdmin(t, app, st, 0, "names")

	status, body, _ := doReq(t, app, "POST", "/api/devices",
		map[string]any{"device_id": "sales", "display_name": "حساب المبيعات"}, token)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	require.Equal(t, "VALIDATION_ERROR", body["code"])
	require.Contains(t, body["message"], "English")

	status, body, _ = doReq(t, app, "POST", "/api/devices",
		map[string]any{"device_id": "sales", "display_name": "Sales line"}, token)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
}
