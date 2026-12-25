package service_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// TestMain operator-allowlists loopback for the whole package: the
// mock gateways are httptest servers on 127.0.0.1, which since the
// F-3 SSRF fix is a private target admitted only via
// GOWA_URL_ALLOWLIST — exactly how an operator admits a same-host
// gateway in production. SSRF tests override it per-test with
// t.Setenv to prove the default-deny behaviour.
func TestMain(m *testing.M) {
	_ = os.Setenv("GOWA_URL_ALLOWLIST", "127.0.0.1,::1")
	service.BcryptCost = bcrypt.MinCost // F-18: race-gate speed; prod stays DefaultCost
	os.Exit(m.Run())
}

// mockGowaServer is a fake remote GOWA gateway: it answers the device +
// app/info routes with GOWA envelopes and records the Authorization
// header it saw, so the client tests can assert Basic Auth semantics.
type mockGowaServer struct {
	t   *testing.T
	srv *httptest.Server
	// mu guards seenAuth/devices: quota-race tests hit the mock
	// from concurrent goroutines.
	mu       sync.Mutex
	seenAuth []string
	devices  []map[string]any
	username string
	password string
}

func newMockGowaServer(t *testing.T) *mockGowaServer {
	t.Helper()
	m := &mockGowaServer{
		t:        t,
		username: "gowa-user",
		password: "gowa-pass",
		devices: []map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_in",
				"jid": "966500000001@s.whatsapp.net", "created_at": "2026-12-11T00:00:00Z"},
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.seenAuth = append(m.seenAuth, r.Header.Get("Authorization"))
		devices := m.devices
		m.mu.Unlock()
		writeGowaEnvelope(w, gowaDevicesPage(devices))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.seenAuth = append(m.seenAuth, r.Header.Get("Authorization"))
		m.mu.Unlock()
		writeGowaEnvelope(w, map[string]any{
			"version": "1.0.0", "os": "linux", "base_path": "",
			"max_file_size": 100, "max_video_size": 200, "max_image_size": 50,
		})
	})
	mux.HandleFunc("/devices/remote-1/login", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{
			"device_id": "remote-1", "qr_link": m.srv.URL + "/statics/qrcode/scan-qr-x.png", "qr_duration": 30,
		})
	})
	mux.HandleFunc("/devices/remote-1/login/code", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"device_id": "remote-1", "pair_code": "8765-4321"})
	})
	mux.HandleFunc("/devices/remote-1/status", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{
			"device_id": "remote-1", "is_connected": true, "is_logged_in": true,
		})
	})
	mux.HandleFunc("/devices/remote-1/logout", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{})
	})
	mux.HandleFunc("/devices/remote-1/reconnect", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{})
	})
	mux.HandleFunc("/devices/remote-1", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			writeGowaEnvelope(w, map[string]any{})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/statics/qrcode/scan-qr-x.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a})
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

// gowaDevicesPage wraps a device list in the v10 GET /devices results
// shape: pagination.Page {data, pagination} (v9 returned the bare
// array — see TestGowaClientV9BareDevices for that fallback).
func gowaDevicesPage(devices []map[string]any) map[string]any {
	return map[string]any{
		"data": devices,
		"pagination": map[string]any{
			"limit": 0, "offset": 0, "total": len(devices),
		},
	}
}

func writeGowaEnvelope(w http.ResponseWriter, results any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"code": "SUCCESS", "message": "ok", "results": results,
	})
}

func TestGowaClientFetchesWithBasicAuth(t *testing.T) {
	mock := newMockGowaServer(t)
	client, err := service.NewGowaClient(service.GowaConfig{
		URL: mock.srv.URL, Username: mock.username, Password: mock.password,
	})
	require.NoError(t, err)

	devices, err := client.ListDevices(context.Background())
	require.NoError(t, err)
	require.Len(t, devices, 1)
	require.Equal(t, "remote-1", devices[0].ID)
	require.Equal(t, "966500000001@s.whatsapp.net", devices[0].JID)

	// Every request carried Basic Auth for the configured credentials.
	require.NotEmpty(t, mock.seenAuth)
	for _, auth := range mock.seenAuth {
		require.True(t, strings.HasPrefix(auth, "Basic "), "auth header: %q", auth)
	}
}

func TestGowaClientSendsNoAuthWithoutCredentials(t *testing.T) {
	mock := newMockGowaServer(t)
	client, err := service.NewGowaClient(service.GowaConfig{URL: mock.srv.URL})
	require.NoError(t, err)

	_, err = client.ListDevices(context.Background())
	require.NoError(t, err)
	for _, auth := range mock.seenAuth {
		require.Equal(t, "", auth, "no credentials configured → no Authorization header")
	}
}

func TestGowaClientUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "UNAUTHORIZED", "message": "bad credentials",
		})
	}))
	t.Cleanup(srv.Close)

	client, err := service.NewGowaClient(service.GowaConfig{URL: srv.URL, Username: "u", Password: "p"})
	require.NoError(t, err)
	_, err = client.ListDevices(context.Background())
	require.Error(t, err)
	var gwErr *service.GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "GOWA_UNAUTHORIZED", gwErr.Code)
	require.Equal(t, 502, gwErr.Status)
}

func TestGowaClientUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // nothing listens here any more

	client, err := service.NewGowaClient(service.GowaConfig{URL: url})
	require.NoError(t, err)
	_, err = client.ListDevices(context.Background())
	require.Error(t, err)
	var gwErr *service.GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "GOWA_UNREACHABLE", gwErr.Code)
}

func TestGowaClientRejectsNonGowaServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello, not gowa"))
	}))
	t.Cleanup(srv.Close)

	client, err := service.NewGowaClient(service.GowaConfig{URL: srv.URL})
	require.NoError(t, err)
	_, err = client.ListDevices(context.Background())
	require.Error(t, err)
	var gwErr *service.GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "NOT_GOWA_SERVER", gwErr.Code)
}

func TestGowaClientProbe(t *testing.T) {
	mock := newMockGowaServer(t)
	client, err := service.NewGowaClient(service.GowaConfig{
		URL: mock.srv.URL, Username: mock.username, Password: mock.password,
	})
	require.NoError(t, err)

	probe := client.Probe(context.Background())
	require.True(t, probe.OK)
	require.Equal(t, 1, probe.DevicesCount)
	require.NotNil(t, probe.Info)
	require.Equal(t, "1.0.0", probe.Info.Version)
}

// A v9 remote gateway returns GET /devices results as a bare array;
// Probe and ListDevices must keep decoding it (dual-shape, like the
// webhook/chats paths) even though v10 wraps it in pagination.Page.
func TestGowaClientV9BareDevices(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, _ *http.Request) {
		writeGowaEnvelope(w, []map[string]any{
			{"id": "remote-1", "state": "logged_in", "jid": "966500000001@s.whatsapp.net"},
		})
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, _ *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "9.0.0", "os": "linux"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	client, err := service.NewGowaClient(service.GowaConfig{URL: srv.URL})
	require.NoError(t, err)

	devices, err := client.ListDevices(context.Background())
	require.NoError(t, err)
	require.Len(t, devices, 1)
	require.Equal(t, "remote-1", devices[0].ID)

	probe := client.Probe(context.Background())
	require.True(t, probe.OK)
	require.Equal(t, 1, probe.DevicesCount)
}

func TestValidateGowaURL(t *testing.T) {
	// F-3: loopback has no built-in exception any more — without an
	// operator allowlist entry it is rejected like any private host
	// (TestMain allowlists it for the mock gateways; clear it here).
	t.Setenv("GOWA_URL_ALLOWLIST", "")
	t.Setenv("BLOCK_PRIVATE_GOWA_URL", "")
	for _, raw := range []string{
		"http://127.0.0.1:8080/", "http://127.0.0.2:8080/",
		"http://[::1]:8080/", "http://localhost:8080/",
		"http://localhost.:8080/", "http://gw.localhost:8080/",
	} {
		_, err := service.ValidateGowaURL(raw)
		require.Error(t, err, raw)
	}
	// …and admitted when the operator allowlists the literal IP.
	t.Setenv("GOWA_URL_ALLOWLIST", "127.0.0.1,::1")
	_, err := service.ValidateGowaURL("http://127.0.0.1:8080/")
	require.NoError(t, err)
	_, err = service.ValidateGowaURL("http://[::1]:8080/")
	require.NoError(t, err)
	// A different loopback address is still not admitted.
	_, err = service.ValidateGowaURL("http://127.0.0.2:8080/")
	require.Error(t, err)
	t.Setenv("GOWA_URL_ALLOWLIST", "")
	// Non-http(s) schemes are rejected.
	_, err = service.ValidateGowaURL("ftp://example.com/")
	require.Error(t, err)
	// Public DNS hostnames validate (fix round 1, C1 — Lite's
	// isMetadataOrLinkLocalHost returns false for non-IP names).
	_, err = service.ValidateGowaURL("https://gowa.example.com/")
	require.NoError(t, err)
	_, err = service.ValidateGowaURL("http://gateway.example.org:8080/")
	require.NoError(t, err)
	// Cloud metadata hosts are always blocked.
	_, err = service.ValidateGowaURL("http://169.254.169.254/")
	require.Error(t, err)
	_, err = service.ValidateGowaURL("http://169.254.10.20/")
	require.Error(t, err)
	_, err = service.ValidateGowaURL("http://metadata.google.internal/")
	require.Error(t, err)
	// Private LAN hosts are blocked by default (Lite S6 decision هـ).
	_, err = service.ValidateGowaURL("http://192.168.1.5:3000/")
	require.Error(t, err)
	// …unless the operator opts out, like Lite's BLOCK_PRIVATE_GOWA_URL=false.
	t.Setenv("BLOCK_PRIVATE_GOWA_URL", "false")
	_, err = service.ValidateGowaURL("http://192.168.1.5:3000/")
	require.NoError(t, err)
	// The opt-out never admits metadata/link-local targets.
	_, err = service.ValidateGowaURL("http://169.254.169.254/")
	require.Error(t, err)
}

func TestGatewayServiceCRUD(t *testing.T) {
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	gw := service.NewGatewayService(st)

	// Disabled connections skip the probe on save (Lite: probe only when enabled).
	created, err := gw.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote 1", URL: "http://127.0.0.1:9/", Username: "u", Password: "secret",
		WebhookSecret: "hook-secret", Enabled: false,
	})
	require.NoError(t, err)
	require.Equal(t, "Remote 1", created.Name)
	require.Equal(t, "disabled", created.Status)
	require.True(t, created.HasPassword)
	require.True(t, created.HasWebhookSecret)

	// The password is stored encrypted, never in plaintext.
	row, err := st.GetGatewayConnection(ctx, tenant.ID, created.ID)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(row.PasswordEnc, "enc:v1:"), "password_enc: %q", row.PasswordEnc)
	require.NotContains(t, row.PasswordEnc, "secret")
	require.True(t, strings.HasPrefix(row.WebhookSecretEnc, "enc:v1:"))

	// Name uniqueness is per tenant (two tenants may both call one "Main").
	ctxB, _ := testTenantCtx(t, st, 0)
	_, err = gw.CreateConnection(ctxB, service.GatewayConnectionInput{
		Name: "Remote 1", URL: "http://127.0.0.1:9/", Enabled: false,
	})
	require.NoError(t, err)
	// …but not twice in the same tenant.
	_, err = gw.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote 1", URL: "http://127.0.0.1:9/", Enabled: false,
	})
	require.Error(t, err)
	var gwErr *service.GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "CONNECTION_NAME_TAKEN", gwErr.Code)
	require.Equal(t, 400, gwErr.Status)

	list, err := gw.ListConnections(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)

	// Cross-tenant access → 404 (spec R-T4), including resolving a
	// live client for another tenant's connection.
	_, err = gw.GetConnection(ctxB, created.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	err = gw.DeleteConnection(ctxB, created.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = gw.ClientFor(ctxB, created.ID)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Rename + enable flips the lifecycle status (Lite: 'unknown' on re-enable).
	renamed, err := gw.UpdateConnection(ctx, created.ID, service.GatewayConnectionPatch{
		Name: strPtr("Remote One"),
	})
	require.NoError(t, err)
	require.Equal(t, "Remote One", renamed.Name)
	enabled, err := gw.SetConnectionEnabled(ctx, created.ID, true)
	require.NoError(t, err)
	require.True(t, enabled.Enabled)
	require.Equal(t, "unknown", enabled.Status)
	disabled, err := gw.SetConnectionEnabled(ctx, created.ID, false)
	require.NoError(t, err)
	require.False(t, disabled.Enabled)
	require.Equal(t, "disabled", disabled.Status)

	require.NoError(t, gw.DeleteConnection(ctx, created.ID))
	_, err = gw.GetConnection(ctx, created.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestGatewayServiceCreateProbesWhenEnabled(t *testing.T) {
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctx, _ := testTenantCtx(t, st, 0)
	gw := service.NewGatewayService(st)

	// Enabled + reachable gateway → probe passes, status 'connected'.
	created, err := gw.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Live", URL: mock.srv.URL, Username: mock.username, Password: mock.password,
		Enabled: true,
	})
	require.NoError(t, err)
	require.Equal(t, "connected", created.Status)

	// Enabled + unreachable gateway → 400 CONNECTION_PROBE_FAILED, nothing stored.
	_, err = gw.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Dead", URL: "http://127.0.0.1:9/", Enabled: true,
	})
	require.Error(t, err)
	var gwErr *service.GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "CONNECTION_PROBE_FAILED", gwErr.Code)
	require.Equal(t, 400, gwErr.Status)
	list, err := gw.ListConnections(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
}

func TestGatewayServiceTestEndpoints(t *testing.T) {
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctx, _ := testTenantCtx(t, st, 0)
	gw := service.NewGatewayService(st)

	// Candidate probe (POST /settings/gateways/test): no row written.
	probe, err := gw.TestCandidate(ctx, service.GatewayConnectionInput{
		URL: mock.srv.URL, Username: mock.username, Password: mock.password,
	})
	require.NoError(t, err)
	require.True(t, probe.OK)
	require.Equal(t, 1, probe.DevicesCount)
	list, err := gw.ListConnections(ctx)
	require.NoError(t, err)
	require.Empty(t, list)

	// Saved-connection probe (POST /settings/gateways/:id/test) updates
	// the stored status.
	created, err := gw.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Live", URL: mock.srv.URL, Username: mock.username, Password: mock.password,
		Enabled: false,
	})
	require.NoError(t, err)
	probe, err = gw.TestConnection(ctx, created.ID, nil, nil, nil)
	require.NoError(t, err)
	require.True(t, probe.OK)
	after, err := gw.GetConnection(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, "connected", after.Status)
}

func TestGatewayServiceRemoteDeviceOps(t *testing.T) {
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	gw := service.NewGatewayService(st)
	created, err := gw.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Live", URL: mock.srv.URL, Username: mock.username, Password: mock.password,
		Enabled: true,
	})
	require.NoError(t, err)

	client, err := gw.ClientFor(ctx, created.ID)
	require.NoError(t, err)
	devices, err := client.ListDevices(ctx)
	require.NoError(t, err)
	require.Len(t, devices, 1)

	qr, err := client.LoginQR(ctx, "remote-1")
	require.NoError(t, err)
	require.Equal(t, "remote-1", qr.DeviceID)
	require.Contains(t, qr.QRLink, "scan-qr-x.png")
	code, err := client.LoginCode(ctx, "remote-1", "966500000001")
	require.NoError(t, err)
	require.Equal(t, "8765-4321", code.PairCode)
	status, err := client.Status(ctx, "remote-1")
	require.NoError(t, err)
	require.True(t, status.IsLoggedIn)
	require.NoError(t, client.Logout(ctx, "remote-1"))
	require.NoError(t, client.Reconnect(ctx, "remote-1"))

	// Unknown connection → 404; disabled connection → 503.
	_, err = gw.ClientFor(ctx, "no-such-connection")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.NoError(t, gw.DeleteConnection(ctx, created.ID))
	_ = tenant
}

func TestGowaClientFetchBinaryDoesNotFollowRedirects(t *testing.T) {
	// The redirect target is a second server (a stand-in for a
	// metadata/internal URL): a gateway-controlled redirect must never
	// be fetched, even though the initial URL is on-origin (fix round
	// 1, I3 — Lite's gowaFetchBinary uses redirect: 'error').
	var secretHits int
	secret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secretHits++
		_, _ = w.Write([]byte("top-secret"))
	}))
	t.Cleanup(secret.Close)

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/qr.png":
			http.Redirect(w, r, secret.URL+"/secret", http.StatusFound)
		case "/real.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte{0x89, 0x50, 0x4e, 0x47})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(gateway.Close)

	client, err := service.NewGowaClient(service.GowaConfig{URL: gateway.URL})
	require.NoError(t, err)

	_, _, err = client.FetchBinary(context.Background(), gateway.URL+"/qr.png")
	require.Error(t, err, "a redirecting asset URL must fail, not be followed")
	require.Equal(t, 0, secretHits, "the redirect target must never be fetched")

	// Control: a non-redirecting asset still fetches fine.
	ct, data, err := client.FetchBinary(context.Background(), "/real.png")
	require.NoError(t, err)
	require.Equal(t, "image/png", ct)
	require.Equal(t, []byte{0x89, 0x50, 0x4e, 0x47}, data)
}

func TestGatewayServiceTestConnectionSuperAdmin(t *testing.T) {
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	gw := service.NewGatewayService(st)
	created, err := gw.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Live", URL: mock.srv.URL, Username: mock.username, Password: mock.password,
		Enabled: false,
	})
	require.NoError(t, err)

	// The super-admin may probe any tenant's connection (R9 read
	// visibility — fix round 1, I4): previously this was a 400
	// ValidationError via tenantForWrite.
	superCtx := service.WithTenant(context.Background(), "", true)
	probe, err := gw.TestConnection(superCtx, created.ID, nil, nil, nil)
	require.NoError(t, err)
	require.True(t, probe.OK)
	// The stored status is updated under the owning tenant.
	after, err := gw.GetConnection(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, "connected", after.Status)
	_ = tenant
}

func strPtr(s string) *string { return &s }
