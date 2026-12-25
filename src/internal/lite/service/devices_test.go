package service_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	domainApp "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/app"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/types"
)

// fakeDeviceUsecase is an in-memory domainDevice.IDeviceUsecase for the
// DeviceService tests: no whatsmeow, no network. Devices are keyed by
// their slot alias (ID); JID carries the storage identity
// (Store.ID.ToNonAD().String()) once "logged in".
type fakeDeviceUsecase struct {
	mu           sync.Mutex
	devices      map[string]*domainDevice.Device
	seq          int
	loginResp    domainApp.LoginResponse
	loginErr     error
	loginCode    string
	loginCodeErr error
	reconnected  []string
	addDelay     time.Duration // quota-race tests: widen check→create window
}

func newFakeDeviceUsecase() *fakeDeviceUsecase {
	return &fakeDeviceUsecase{devices: map[string]*domainDevice.Device{}, loginCode: "1234-5678"}
}

func (f *fakeDeviceUsecase) ListDevices(_ context.Context, _ pagination.Request) (pagination.Page[domainDevice.Device], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]domainDevice.Device, 0, len(f.devices))
	for _, d := range f.devices {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return pagination.Page[domainDevice.Device]{Data: out, Pagination: pagination.Metadata{Total: len(out)}}, nil
}

func (f *fakeDeviceUsecase) GetDevice(_ context.Context, deviceID string) (*domainDevice.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.devices[deviceID]; ok {
		cp := *d
		return &cp, nil
	}
	return nil, fmt.Errorf("device %s not found", deviceID)
}

// v10 per-device proxy surface; Lite does not call it yet.
func (f *fakeDeviceUsecase) SetDeviceProxy(_ context.Context, _, _ string) (domainDevice.ProxySettings, error) {
	return domainDevice.ProxySettings{}, nil
}

func (f *fakeDeviceUsecase) GetDeviceProxy(_ context.Context, _ string) (domainDevice.ProxySettings, error) {
	return domainDevice.ProxySettings{}, nil
}

func (f *fakeDeviceUsecase) CheckDeviceProxy(_ context.Context, _, _ string) (domainDevice.ProxyCheck, error) {
	return domainDevice.ProxyCheck{}, nil
}

// v10 passkey pairing surface; Lite does not call it yet.
func (f *fakeDeviceUsecase) PasskeyChallenge(_ context.Context, _ string) (domainApp.PasskeyChallengeResponse, error) {
	return domainApp.PasskeyChallengeResponse{}, nil
}

func (f *fakeDeviceUsecase) PasskeyResponse(_ context.Context, _ string, _ *types.WebAuthnResponse) error {
	return nil
}

func (f *fakeDeviceUsecase) PasskeyConfirm(_ context.Context, _ string) error {
	return nil
}

func (f *fakeDeviceUsecase) AddDevice(_ context.Context, req domainDevice.AddRequest) (*domainDevice.Device, error) {
	if f.addDelay > 0 {
		time.Sleep(f.addDelay)
	}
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

func (f *fakeDeviceUsecase) RemoveDevice(_ context.Context, deviceID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.devices[deviceID]; !ok {
		return pkgError.ErrDeviceNotFound
	}
	delete(f.devices, deviceID)
	return nil
}

func (f *fakeDeviceUsecase) LoginDevice(_ context.Context, _ string) (domainApp.LoginResponse, error) {
	if f.loginErr != nil {
		return domainApp.LoginResponse{}, f.loginErr
	}
	return f.loginResp, nil
}

func (f *fakeDeviceUsecase) LoginDeviceWithCode(_ context.Context, _ string, _ string) (string, error) {
	if f.loginCodeErr != nil {
		return "", f.loginCodeErr
	}
	return f.loginCode, nil
}

func (f *fakeDeviceUsecase) LogoutDevice(_ context.Context, deviceID string) error {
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

func (f *fakeDeviceUsecase) ReconnectDevice(_ context.Context, deviceID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.devices[deviceID]; !ok {
		return fmt.Errorf("device %s not found", deviceID)
	}
	f.reconnected = append(f.reconnected, deviceID)
	return nil
}

func (f *fakeDeviceUsecase) reconnectedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reconnected...)
}

func (f *fakeDeviceUsecase) GetStatus(_ context.Context, deviceID string) (domainApp.StatusResponse, error) {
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

func (f *fakeDeviceUsecase) SetDeviceWebhook(_ context.Context, _ string, _ string) error {
	return nil
}

func (f *fakeDeviceUsecase) GetDeviceWebhook(_ context.Context, _ string) (string, error) {
	return "", nil
}

func (f *fakeDeviceUsecase) PatchDeviceWebhookConfig(_ context.Context, _ string, _ chatstorage.DeviceWebhookPatch) (*chatstorage.DeviceWebhookConfig, error) {
	return &chatstorage.DeviceWebhookConfig{}, nil
}

func (f *fakeDeviceUsecase) GetDeviceWebhookConfig(_ context.Context, _ string) (*chatstorage.DeviceWebhookConfig, error) {
	return nil, nil
}

// setLoggedIn marks a fake device logged in with a storage identity: the
// JID is the Store.ID.ToNonAD().String() value the real manager reports.
func (f *fakeDeviceUsecase) setLoggedIn(deviceID, nonADJID, phone string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.devices[deviceID]; ok {
		d.State = domainDevice.DeviceStateLoggedIn
		d.JID = nonADJID
		d.PhoneNumber = phone
	}
}

// testTenant creates a tenant with a plan and returns the tenant plus a
// context carrying it (TenantFromSession resolves it).
func testTenantCtx(t *testing.T, st *store.Store, maxDevices int) (context.Context, *store.Tenant) {
	t.Helper()
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, maxDevices, 0, 0)
	tenant, _, err := tenants.CreateTenantWithAdmin(
		ctx, "Acme", plan.ID, nil, "acme-admin-"+plan.ID, "pw123456", "Acme Admin")
	require.NoError(t, err)
	return service.WithTenant(ctx, tenant.ID, false), tenant
}

func testDeviceService(t *testing.T, st *store.Store, fake *fakeDeviceUsecase) *service.DeviceService {
	t.Helper()
	tenants := service.NewTenantService(st)
	gateways := service.NewGatewayService(st)
	return service.NewDeviceService(st, tenants, fake, gateways)
}

func TestDeviceListReturnsStorageIDs(t *testing.T) {
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	// Slot alias "main", logged in as 9665... — the list must key the
	// device by its storage identity (Store.ID.ToNonAD().String()),
	// never by the alias.
	dev, err := fake.AddDevice(context.Background(), domainDevice.AddRequest{DeviceID: "main"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, "966561853319@s.whatsapp.net", "966561853319")
	// A second, never-logged-in slot has no storage identity yet: its
	// slot alias is the only handle.
	_, err = fake.AddDevice(context.Background(), domainDevice.AddRequest{DeviceID: "spare"})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, "966561853319@s.whatsapp.net", tenant.ID, "Main line"))
	require.NoError(t, st.MapDevice(ctx, "spare", tenant.ID, ""))

	svc := testDeviceService(t, st, fake)
	list, _, err := svc.ListDevices(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, list, 2)
	byID := map[string]service.DeviceInfo{}
	for _, d := range list {
		byID[d.ID] = d
	}
	main, ok := byID["966561853319@s.whatsapp.net"]
	require.True(t, ok, "logged-in device must be listed under its storage ID, got %+v", list)
	require.Equal(t, "Main line", main.Alias)
	require.Equal(t, "Main line", main.ResolvedName)
	require.Equal(t, "logged_in", main.State)
	require.Equal(t, "966561853319", main.PhoneNumber)
	require.Equal(t, "", main.ConnectionID)
	spare, ok := byID["spare"]
	require.True(t, ok, "unpaired slot must be listed under its slot alias, got %+v", list)
	require.Equal(t, "disconnected", spare.State)
}

func TestDeviceListIsTenantScoped(t *testing.T) {
	st := openTestStore(t)
	ctxA, tenantA := testTenantCtx(t, st, 0)
	ctxB, _ := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	dev, err := fake.AddDevice(context.Background(), domainDevice.AddRequest{DeviceID: "main"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, "966561853319@s.whatsapp.net", "966561853319")
	require.NoError(t, st.MapDevice(context.Background(), "966561853319@s.whatsapp.net", tenantA.ID, ""))

	svc := testDeviceService(t, st, fake)
	listA, _, err := svc.ListDevices(ctxA, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, listA, 1)
	// Tenant B must not see tenant A's device at all.
	listB, _, err := svc.ListDevices(ctxB, &store.SessionUser{})
	require.NoError(t, err)
	require.Empty(t, listB)
	// The platform super-admin sees every device (D20).
	superCtx := service.WithTenant(context.Background(), "", true)
	listS, _, err := svc.ListDevices(superCtx, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, listS, 1)
}

func TestDeviceCrossTenantAccessIs404(t *testing.T) {
	st := openTestStore(t)
	ctxA, tenantA := testTenantCtx(t, st, 0)
	ctxB, _ := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	dev, err := fake.AddDevice(context.Background(), domainDevice.AddRequest{DeviceID: "main"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, "966561853319@s.whatsapp.net", "966561853319")
	require.NoError(t, st.MapDevice(context.Background(), "966561853319@s.whatsapp.net", tenantA.ID, ""))

	svc := testDeviceService(t, st, fake)
	// Tenant B asks for tenant A's device by storage ID and by slot
	// alias: both must be 404 (spec R-T4 — never reveal it exists).
	_, err = svc.Status(ctxB, &store.SessionUser{}, "966561853319@s.whatsapp.net", "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.Status(ctxB, &store.SessionUser{}, "main", "")
	require.ErrorIs(t, err, store.ErrNotFound)
	err = svc.Logout(ctxB, &store.SessionUser{}, "966561853319@s.whatsapp.net", "")
	require.ErrorIs(t, err, store.ErrNotFound)
	// Tenant A reaches it by either key.
	st1, err := svc.Status(ctxA, &store.SessionUser{}, "966561853319@s.whatsapp.net", "")
	require.NoError(t, err)
	require.True(t, st1.IsLoggedIn)
	st2, err := svc.Status(ctxA, &store.SessionUser{}, "main", "")
	require.NoError(t, err)
	require.True(t, st2.IsLoggedIn)
}

func TestDeviceCreateEnforcesMaxDevicesQuota(t *testing.T) {
	st := openTestStore(t)
	ctx, _ := testTenantCtx(t, st, 1)
	fake := newFakeDeviceUsecase()
	svc := testDeviceService(t, st, fake)

	first, err := svc.CreateDevice(ctx, &store.SessionUser{}, "one", "First", "")
	require.NoError(t, err)
	require.Equal(t, "one", first.ID)
	// Second device exceeds max_devices=1: the error must name the limit.
	_, err = svc.CreateDevice(ctx, &store.SessionUser{}, "two", "Second", "")
	require.Error(t, err)
	var qErr *service.QuotaError
	require.ErrorAs(t, err, &qErr)
	require.Equal(t, int64(1), qErr.Limit)
	require.Contains(t, qErr.Error(), "limit 1")
}

func TestDeviceCreateMapsTenantAndAlias(t *testing.T) {
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	svc := testDeviceService(t, st, fake)

	created, err := svc.CreateDevice(ctx, &store.SessionUser{}, "", "Display", "")
	require.NoError(t, err)
	require.NotEmpty(t, created.ID)
	owner, err := st.GetDeviceTenant(context.Background(), created.ID)
	require.NoError(t, err)
	require.Equal(t, tenant.ID, owner)
	require.Equal(t, "Display", created.Alias)

	// Alias update by slot id, then read back via the list.
	gotID, gotAlias, err := svc.SetAlias(ctx, &store.SessionUser{}, created.ID, "Renamed", "")
	require.NoError(t, err)
	require.Equal(t, created.ID, gotID)
	require.Equal(t, "Renamed", gotAlias)
	list, _, err := svc.ListDevices(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "Renamed", list[0].Alias)
}

func TestDeviceDeleteUnmaps(t *testing.T) {
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	svc := testDeviceService(t, st, fake)

	created, err := svc.CreateDevice(ctx, &store.SessionUser{}, "gone", "", "")
	require.NoError(t, err)
	require.NoError(t, svc.DeleteDevice(ctx, &store.SessionUser{}, created.ID, ""))
	_, err = st.GetDeviceTenant(context.Background(), created.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = fake.GetDevice(context.Background(), "gone")
	require.Error(t, err)
	_ = tenant
}

func TestDeviceLoginQRAndImage(t *testing.T) {
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	// Minimal 1x1 PNG the fake login "writes".
	png := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	qrPath := filepath.Join(t.TempDir(), "scan-qr-test.png")
	require.NoError(t, os.WriteFile(qrPath, png, 0o600))
	fake.loginResp = domainApp.LoginResponse{ImagePath: qrPath, Duration: 30}

	dev, err := fake.AddDevice(context.Background(), domainDevice.AddRequest{DeviceID: "main"})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(context.Background(), "main", tenant.ID, ""))

	svc := testDeviceService(t, st, fake)
	qr, err := svc.LoginQR(ctx, &store.SessionUser{}, "main", "")
	require.NoError(t, err)
	require.Equal(t, "main", qr.DeviceID)
	require.Equal(t, int64(30), qr.QRDuration)

	// The QR endpoint returns the image for the logged-out device.
	ct, data, err := svc.QRImage(ctx, &store.SessionUser{}, "main", "")
	require.NoError(t, err)
	require.Equal(t, "image/png", ct)
	require.Equal(t, png, data)

	// No QR issued for another device → 404.
	_, _, err = svc.QRImage(ctx, &store.SessionUser{}, "spare", "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_ = dev
}

func TestAssignableAccountsReachableWithZeroDevices(t *testing.T) {
	st := openTestStore(t)
	ctx, _ := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	svc := testDeviceService(t, st, fake)

	// gowa_reachable is about the connections answering, not about
	// having devices: the embedded manager is live with zero devices.
	catalog, err := svc.ListAssignableAccounts(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.True(t, catalog.GowaReachable)
	require.Empty(t, catalog.Accounts)
	require.Empty(t, catalog.ConnectionErrors)
}

func TestDeviceLoginCode(t *testing.T) {
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	_, err := fake.AddDevice(context.Background(), domainDevice.AddRequest{DeviceID: "main"})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(context.Background(), "main", tenant.ID, ""))

	svc := testDeviceService(t, st, fake)
	code, err := svc.LoginCode(ctx, &store.SessionUser{}, "main", "", "966561853319")
	require.NoError(t, err)
	require.Equal(t, "1234-5678", code.PairCode)
	require.Equal(t, "main", code.DeviceID)
}

// mustRemoteConnection creates an enabled mock-gateway connection for
// the tenant and returns its id (the probe runs against the mock).
func mustRemoteConnection(t *testing.T, st *store.Store, ctx context.Context, mock *mockGowaServer, name string) string {
	t.Helper()
	gw := service.NewGatewayService(st)
	created, err := gw.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: name, URL: mock.srv.URL, Username: mock.username, Password: mock.password,
		Enabled: true,
	})
	require.NoError(t, err)
	return created.ID
}

func TestDeviceAliasMigrationDoesNotDoubleCount(t *testing.T) {
	// Fix round 1, C2: pairing moves the mapping from the slot alias
	// to the storage id — the stale alias row must go, or one device
	// counts twice against max_devices and appears twice in
	// assignable-accounts.
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 2)
	fake := newFakeDeviceUsecase()
	dev, err := fake.AddDevice(context.Background(), domainDevice.AddRequest{DeviceID: "main"})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(context.Background(), "main", tenant.ID, "Main line"))
	fake.setLoggedIn(dev.ID, "966561853319@s.whatsapp.net", "966561853319")

	svc := testDeviceService(t, st, fake)
	list, _, err := svc.ListDevices(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "966561853319@s.whatsapp.net", list[0].ID)
	require.Equal(t, "Main line", list[0].Alias)

	n, err := st.CountDevicesByTenant(context.Background(), tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n, "one paired device must count once against max_devices")

	catalog, err := svc.ListAssignableAccounts(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, catalog.Accounts, 1, "no duplicate account from the stale alias row")
	require.Equal(t, "966561853319@s.whatsapp.net", catalog.Accounts[0].ID)

	// A second device still fits under max_devices=2.
	second, err := svc.CreateDevice(ctx, &store.SessionUser{}, "spare", "Spare", "")
	require.NoError(t, err)
	require.Equal(t, "spare", second.ID)
	n, err = st.CountDevicesByTenant(context.Background(), tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 2, n)
}

func TestRemoteDevicesAreTenantFiltered(t *testing.T) {
	// Fix round 1, I1: two tenants sharing one remote GOWA must not
	// see each other's devices — a remote device is visible iff the
	// tenant has a mapping for it.
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctxA, tenantA := testTenantCtx(t, st, 0)
	ctxB, _ := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	svc := testDeviceService(t, st, fake)
	connID := mustRemoteConnection(t, st, ctxA, mock, "Remote")
	jid := "966500000001@s.whatsapp.net"
	require.NoError(t, st.MapDevice(context.Background(), jid, tenantA.ID, "Remote line"))

	// Tenant A sees the remote device in every listing…
	listA, _, err := svc.ListDevices(ctxA, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, listA, 1)
	require.Equal(t, jid, listA[0].ID)
	require.Equal(t, connID, listA[0].ConnectionID)
	require.Equal(t, "Remote line", listA[0].Alias)
	accountsA, err := svc.ListUnifiedAccounts(ctxA, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, accountsA, 1)
	catalogA, err := svc.ListAssignableAccounts(ctxA, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, catalogA.Accounts, 1)

	// …tenant B sees it in none of them.
	listB, _, err := svc.ListDevices(ctxB, &store.SessionUser{})
	require.NoError(t, err)
	require.Empty(t, listB)
	accountsB, err := svc.ListUnifiedAccounts(ctxB, &store.SessionUser{})
	require.NoError(t, err)
	require.Empty(t, accountsB)
	catalogB, err := svc.ListAssignableAccounts(ctxB, &store.SessionUser{})
	require.NoError(t, err)
	require.Empty(t, catalogB.Accounts)
}

func TestRemoteOpsResolveConnectionServerSide(t *testing.T) {
	// Fix round 1, I2: remote login/status/logout/reconnect/alias/
	// delete/QR work without the caller sending connection_id — the
	// service resolves the connection from the live device lists.
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctxA, tenantA := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	svc := testDeviceService(t, st, fake)
	connID := mustRemoteConnection(t, st, ctxA, mock, "Remote")
	jid := "966500000001@s.whatsapp.net"
	require.NoError(t, st.MapDevice(context.Background(), jid, tenantA.ID, "Remote line"))

	status, err := svc.Status(ctxA, &store.SessionUser{}, jid, "")
	require.NoError(t, err)
	require.True(t, status.IsLoggedIn)

	code, err := svc.LoginCode(ctxA, &store.SessionUser{}, jid, "", "966500000001")
	require.NoError(t, err)
	require.Equal(t, "8765-4321", code.PairCode)
	require.NoError(t, svc.Logout(ctxA, &store.SessionUser{}, jid, ""))
	require.NoError(t, svc.Reconnect(ctxA, &store.SessionUser{}, jid, ""))

	gotID, gotAlias, err := svc.SetAlias(ctxA, &store.SessionUser{}, jid, "Renamed remote", "")
	require.NoError(t, err)
	require.Equal(t, jid, gotID)
	require.Equal(t, "Renamed remote", gotAlias)

	qr, err := svc.LoginQR(ctxA, &store.SessionUser{}, jid, "")
	require.NoError(t, err)
	require.Equal(t, "remote-1", qr.DeviceID)
	ct, data, err := svc.QRImage(ctxA, &store.SessionUser{}, jid, "")
	require.NoError(t, err)
	require.Equal(t, "image/png", ct)
	require.Equal(t, []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}, data)

	require.NoError(t, svc.DeleteDevice(ctxA, &store.SessionUser{}, jid, ""))
	_, err = st.GetDeviceTenant(context.Background(), jid)
	require.ErrorIs(t, err, store.ErrNotFound)
	_ = connID
}

func TestRemoteResolutionAmbiguous(t *testing.T) {
	// Lite's resolveDeviceConnection: a device known on more than one
	// connection without an explicit connection_id is a 400, never a
	// silent pick of the first one.
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctxA, tenantA := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	svc := testDeviceService(t, st, fake)
	mustRemoteConnection(t, st, ctxA, mock, "One")
	mustRemoteConnection(t, st, ctxA, mock, "Two")
	jid := "966500000001@s.whatsapp.net"
	require.NoError(t, st.MapDevice(context.Background(), jid, tenantA.ID, ""))

	_, err := svc.Status(ctxA, &store.SessionUser{}, jid, "")
	require.Error(t, err)
	var gwErr *service.GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "DEVICE_CONNECTION_AMBIGUOUS", gwErr.Code)
	require.Equal(t, 400, gwErr.Status)
}

func TestDeviceStatusAndQRImageSuperAdmin(t *testing.T) {
	// Fix round 1, I4: status and QR image are reads — the super-admin
	// gets 200 (previously a 400 ValidationError via tenantForWrite).
	// Mutations stay tenant-only (LoginQR here runs as the tenant).
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	png := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	qrPath := filepath.Join(t.TempDir(), "scan-qr-test.png")
	require.NoError(t, os.WriteFile(qrPath, png, 0o600))
	fake.loginResp = domainApp.LoginResponse{ImagePath: qrPath, Duration: 30}
	_, err := fake.AddDevice(context.Background(), domainDevice.AddRequest{DeviceID: "main"})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(context.Background(), "main", tenant.ID, ""))

	svc := testDeviceService(t, st, fake)
	_, err = svc.LoginQR(ctx, &store.SessionUser{}, "main", "")
	require.NoError(t, err)

	superCtx := service.WithTenant(context.Background(), "", true)
	status, err := svc.Status(superCtx, &store.SessionUser{}, "main", "")
	require.NoError(t, err)
	require.False(t, status.IsConnected)
	ct, data, err := svc.QRImage(superCtx, &store.SessionUser{}, "main", "")
	require.NoError(t, err)
	require.Equal(t, "image/png", ct)
	require.Equal(t, png, data)
}

// TestDeviceDeletePrunesCachedMessages (PR18, spec D32 R-B2/R-B4):
// deleting a device prunes its cached_messages rows (the delete hook),
// while another live device's rows survive.
func TestDeviceDeletePrunesCachedMessages(t *testing.T) {
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	svc := testDeviceService(t, st, fake)
	bg := context.Background()
	now := time.Now()

	created, err := svc.CreateDevice(ctx, &store.SessionUser{}, "gone", "", "")
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(bg, "kept", tenant.ID, ""))

	seed := func(device, chat, id string) {
		_, err := st.UpsertCachedMessages(bg, tenant.ID, []store.CachedMessage{
			{ConnectionID: "", DeviceID: device, ChatJID: chat, ID: id,
				Content: "hi", TimestampMs: now.UnixMilli()},
		}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
		require.NoError(t, err)
	}
	seed(created.ID, "111111111111-1111111111@g.us", "gone-group")
	seed(created.ID, "333@s.whatsapp.net", "gone-dm")
	seed("kept", "111111111111-1111111111@g.us", "kept-group")

	require.NoError(t, svc.DeleteDevice(ctx, &store.SessionUser{}, created.ID, ""))

	_, err = st.GetCachedMessage(bg, tenant.ID, "", created.ID, "111111111111-1111111111@g.us", "gone-group")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = st.GetCachedMessage(bg, tenant.ID, "", created.ID, "333@s.whatsapp.net", "gone-dm")
	require.ErrorIs(t, err, store.ErrNotFound)
	kept, err := st.GetCachedMessage(bg, tenant.ID, "", "kept", "111111111111-1111111111@g.us", "kept-group")
	require.NoError(t, err)
	require.Equal(t, "hi", kept.Content)
}

// PR22 (D21 R-N1–R-N3): creation names are English-only; existing
// non-English names are grandfathered (list/read untouched).
func TestDeviceCreateEnglishOnlyNames(t *testing.T) {
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	svc := testDeviceService(t, st, fake)

	invalid := []struct{ deviceID, displayName string }{
		{"arabic", "حساب المبيعات"}, // Arabic display name
		{"حساب", "Sales"},           // Arabic device id
		{"cjk", "销售"},               // other script
		{"sym", "!!!"},
		{"", ""},              // empty name
		{"digit", "1Sales"},   // leading digit
		{"space", " Sales"},   // leading space
		{"-lead", "Sales"},    // leading hyphen (device id)
		{"dot", "Sales.Line"}, // symbol inside
	}
	for _, tc := range invalid {
		_, err := svc.CreateDevice(ctx, &store.SessionUser{}, tc.deviceID, tc.displayName, "")
		require.Error(t, err, "device_id=%q display_name=%q", tc.deviceID, tc.displayName)
		var valErr *service.ValidationError
		require.ErrorAs(t, err, &valErr)
		require.Contains(t, valErr.Error(), "English")
	}

	valid := []struct{ deviceID, displayName string }{
		{"main", "Main line"},
		{"sales-2", "Sales_2 backup"},
		{"", "Display Only"},
		{"id-only", ""},
		{"A", "Z9"},
	}
	for _, tc := range valid {
		_, err := svc.CreateDevice(ctx, &store.SessionUser{}, tc.deviceID, tc.displayName, "")
		require.NoError(t, err, "device_id=%q display_name=%q", tc.deviceID, tc.displayName)
	}

	// Rename shares the helper and inherits the rule (R-N2).
	_, _, err := svc.SetAlias(ctx, &store.SessionUser{}, "main", "اسم عربي", "")
	require.Error(t, err)
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
	_, alias, err := svc.SetAlias(ctx, &store.SessionUser{}, "main", "Renamed line", "")
	require.NoError(t, err)
	require.Equal(t, "Renamed line", alias)

	// Grandfathering: a pre-existing non-English device still lists/reads.
	_, err = fake.AddDevice(context.Background(), domainDevice.AddRequest{DeviceID: "legacy"})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(context.Background(), "legacy", tenant.ID, "حساب قديم"))
	list, _, err := svc.ListDevices(ctx, &store.SessionUser{})
	require.NoError(t, err)
	found := false
	for _, d := range list {
		if d.ID == "legacy" {
			found = true
			require.Equal(t, "حساب قديم", d.Alias)
		}
	}
	require.True(t, found, "grandfathered device must still list: %+v", list)
	accounts, err := svc.ListUnifiedAccounts(ctx, &store.SessionUser{})
	require.NoError(t, err)
	found = false
	for _, a := range accounts {
		if a.ID == "legacy" && a.DisplayName == "حساب قديم" {
			found = true
		}
	}
	require.True(t, found, "grandfathered account must still list: %+v", accounts)
}

// S3: an explicit connection_id must name a connection the device
// actually lives on. Before the fix resolveRemote routed straight to
// the named gateway, so device A + connection_id=gwB answered from
// gwB (its groups/status) instead of 404ing.
func TestExplicitConnectionMustOwnDevice(t *testing.T) {
	mockA := newMockGowaServer(t)
	mockB := newMockGowaServer(t)
	// gwB lists a different device than gwA.
	mockB.devices = []map[string]any{
		{"id": "remote-2", "phone_number": "966500000002", "state": "logged_in",
			"jid": "966500000002@s.whatsapp.net", "created_at": "2026-12-11T00:00:00Z"},
	}
	st := openTestStore(t)
	ctxA, tenantA := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	svc := testDeviceService(t, st, fake)
	connA := mustRemoteConnection(t, st, ctxA, mockA, "gwA")
	connB := mustRemoteConnection(t, st, ctxA, mockB, "gwB")
	jidA := "966500000001@s.whatsapp.net"
	require.NoError(t, st.MapDevice(context.Background(), jidA, tenantA.ID, "A line"))

	// The owning connection resolves (and maps to the gateway id).
	target, err := svc.ResolveDevice(ctxA, jidA, connA)
	require.NoError(t, err)
	require.Equal(t, connA, target.ConnectionID)
	require.Equal(t, "remote-1", target.GatewayID)
	status, err := svc.Status(ctxA, &store.SessionUser{}, jidA, connA)
	require.NoError(t, err)
	require.True(t, status.IsLoggedIn)

	// A foreign connection is 404, never gwB's answer.
	_, err = svc.ResolveDevice(ctxA, jidA, connB)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.Status(ctxA, &store.SessionUser{}, jidA, connB)
	require.ErrorIs(t, err, store.ErrNotFound)

	// An embedded device named with a remote connection is 404 too.
	_, err = fake.AddDevice(context.Background(), domainDevice.AddRequest{DeviceID: "embedded-1"})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(context.Background(), "embedded-1", tenantA.ID, ""))
	_, err = svc.Status(ctxA, &store.SessionUser{}, "embedded-1", connB)
	require.ErrorIs(t, err, store.ErrNotFound)
}
