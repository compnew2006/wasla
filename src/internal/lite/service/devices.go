package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
)

// Device service (PR4, spec D7/D8/D14–D17): the Lite device/account
// surface over GOWA's device usecase, tenant-scoped through the PR2
// device→tenant mapping (tenant_devices).
//
// Device identity (spec D7): the storage identity is
// Store.ID.ToNonAD().String() — exposed by GOWA as Device.JID (the
// instance refreshes it from the client store on every state update).
// The API id of a device is that storage identity once it has logged
// in; a never-logged-in slot has no storage identity yet, so its slot
// alias is the only handle and the API id is the alias until pairing.
// The tenant mapping is keyed by the same id the API exposes: at
// creation the slot alias, migrated forward to the storage id the
// first time the tenant lists (or touches) the logged-in device —
// MapDevice refuses moving a device to another tenant, so the
// migration can only ever happen for the owning tenant.
//
// The embedded device manager is the DEFAULT connection (spec D8):
// connection_id "" in every response, display name "Embedded". Remote
// connections (a non-empty connection_id) are served through the
// GatewayService's remote client; an explicit ?connection_id= routes a
// call to one gateway (Lite's readRequestConnectionId), and without one
// the connection is resolved server-side from the live device lists
// (Lite's resolveDeviceConnection; fix round 1, I2) — the vendored UI
// never sends connection_id.

// EmbeddedConnectionID is the API id of the embedded device manager —
// Lite's TRANSITIONAL_CONNECTION_ID ("").
const EmbeddedConnectionID = ""

// EmbeddedConnectionName is the display name of the embedded connection.
const EmbeddedConnectionName = "Embedded"

// DeviceInfo is one device row (Lite's RegistryDevice contract).
type DeviceInfo struct {
	ID string `json:"id"`
	// GatewayDeviceID is the id the remote gateway lists the device
	// under (remote only; "" for embedded) — what adoption takes and
	// the X-Device-Id header carries. ID stays the canonical id.
	GatewayDeviceID  string    `json:"gateway_device_id,omitempty"`
	PhoneNumber      string    `json:"phone_number,omitempty"`
	DisplayName      string    `json:"display_name,omitempty"`
	Alias            string    `json:"alias,omitempty"`
	ResolvedName     string    `json:"resolved_name,omitempty"`
	State            string    `json:"state"`
	JID              string    `json:"jid,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	ConnectionID     string    `json:"connection_id"`
	ConnectionName   string    `json:"connection_name"`
	Source           string    `json:"source"`
	ConnectionStatus string    `json:"connection_status"`
}

// AccountSummary is one account row (Lite's AccountSummary contract).
type AccountSummary struct {
	ID               string  `json:"id"`
	DisplayName      string  `json:"display_name"`
	PhoneNumber      *string `json:"phone_number"`
	State            string  `json:"state"`
	JID              *string `json:"jid"`
	ConnectionID     string  `json:"connection_id"`
	ConnectionName   string  `json:"connection_name"`
	Source           string  `json:"source"`
	ConnectionStatus string  `json:"connection_status"`
}

// ConnectionError is one per-connection failure entry (Lite's
// connection-device-list ConnectionErrorEntry).
type ConnectionError struct {
	ConnectionID   string `json:"connection_id"`
	ConnectionName string `json:"connection_name"`
	Message        string `json:"message"`
}

// AssignableAccounts is the /api/users/assignable-accounts catalog
// (Lite's AssignableAccountsCatalog).
type AssignableAccounts struct {
	GowaReachable    bool              `json:"gowa_reachable"`
	ErrorMessage     string            `json:"error_message,omitempty"`
	ConnectionErrors []ConnectionError `json:"connection_errors"`
	Accounts         []AccountSummary  `json:"accounts"`
}

// LoginQR is the /api/devices/:id/login result (Lite's LoginQr).
type LoginQR struct {
	DeviceID   string `json:"device_id"`
	QRLink     string `json:"qr_link"`
	QRDuration int64  `json:"qr_duration"`
}

// PairCode is the /api/devices/:id/login/code result (Lite's PairCode).
type PairCode struct {
	DeviceID string `json:"device_id"`
	PairCode string `json:"pair_code"`
}

// DeviceStatus is the /api/devices/:id/status result (Lite's DeviceStatus).
type DeviceStatus struct {
	DeviceID    string `json:"device_id"`
	IsConnected bool   `json:"is_connected"`
	IsLoggedIn  bool   `json:"is_logged_in"`
	// IsBusiness is upstream v10.5 Business-account detection for the
	// linked number (false when unknown/not logged in).
	IsBusiness bool `json:"is_business"`
}

// qrTarget is where a QR image lives until it expires: the local file
// the embedded login wrote (statics/qrcode/scan-qr-*.png, deleted by
// GOWA after qr_duration), or the remote gateway URL for a remote login.
type qrTarget struct {
	localPath  string
	remoteURL  string
	connection string
}

// DeviceService serves devices/accounts. It delegates every lifecycle
// operation to GOWA's device usecase (which delegates to the
// DeviceManager) and never touches the manager or whatsmeow directly.
type DeviceService struct {
	store    *store.Store
	tenants  *TenantService
	devices  domainDevice.IDeviceUsecase
	gateways *GatewayService

	mu        sync.Mutex
	qrTargets map[string]qrTarget

	// embeddedDisconnect disconnects one embedded device without
	// logout (expiry full stop); injected via SetEmbeddedDisconnect.
	embeddedDisconnect func(deviceID string) error
	expirySweepOnce    sync.Once
}

// NewDeviceService builds the service. devices is GOWA's device usecase
// (cmd wires the real one; tests pass a fake).
func NewDeviceService(st *store.Store, tenants *TenantService, devices domainDevice.IDeviceUsecase, gateways *GatewayService) *DeviceService {
	return &DeviceService{
		store: st, tenants: tenants, devices: devices, gateways: gateways,
		qrTargets: map[string]qrTarget{},
	}
}

// remoteCanonical is the API id of a remote device: its storage
// identity (JID) when the gateway reports one, else its gateway id.
func remoteCanonical(d GowaDevice) string {
	if d.JID != "" {
		return d.JID
	}
	return d.ID
}

// canonicalID is the API id of a device: its storage identity
// (Store.ID.ToNonAD().String(), carried as JID) once logged in, else
// its slot alias.
func canonicalID(d domainDevice.Device) string {
	if d.JID != "" {
		return d.JID
	}
	return d.ID
}

func strPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (s *DeviceService) toDeviceInfo(d domainDevice.Device, alias string) DeviceInfo {
	id := canonicalID(d)
	resolved := alias
	if resolved == "" {
		resolved = d.DisplayName
	}
	if resolved == "" {
		resolved = id
	}
	return DeviceInfo{
		ID: id, PhoneNumber: d.PhoneNumber, DisplayName: d.DisplayName,
		Alias: alias, ResolvedName: resolved, State: string(d.State),
		JID: d.JID, CreatedAt: d.CreatedAt,
		ConnectionID: EmbeddedConnectionID, ConnectionName: EmbeddedConnectionName,
		Source: "live", ConnectionStatus: "connected",
	}
}

func (s *DeviceService) toAccountSummary(d domainDevice.Device, alias, connectionID, connectionName, source, connectionStatus string) AccountSummary {
	display := alias
	if display == "" {
		display = d.DisplayName
	}
	if display == "" {
		display = canonicalID(d)
	}
	return AccountSummary{
		ID: canonicalID(d), DisplayName: display,
		PhoneNumber: strPtrOrNil(d.PhoneNumber), State: string(d.State),
		JID:          strPtrOrNil(d.JID),
		ConnectionID: connectionID, ConnectionName: connectionName,
		Source: source, ConnectionStatus: connectionStatus,
	}
}

// tenantForWrite resolves the caller's tenant for a device mutation.
// The super-admin owns no tenant (tenant_devices.tenant_id NOT NULL,
// spec D15), so it cannot create/own devices — it reads platform-wide
// and tenant admins manage their own devices.
func (s *DeviceService) tenantForWrite(ctx context.Context) (string, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return "", err
	}
	if isSuper {
		return "", &ValidationError{Msg: "the platform super-admin owns no devices; manage devices as a tenant admin"}
	}
	return tenantID, nil
}

// deviceTenant resolves which tenant owns a device id (by storage id or
// slot alias), or ErrNotFound when it is unmapped — the same answer as
// "no such device" (spec R-T4).
func (s *DeviceService) deviceTenant(ctx context.Context, ids ...string) (string, error) {
	for _, id := range ids {
		if id == "" {
			continue
		}
		if tenantID, err := s.store.GetDeviceTenant(ctx, id); err == nil {
			return tenantID, nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
	}
	return "", store.ErrNotFound
}

// resolveEmbedded finds a manager device by API id (storage id or slot
// alias) and checks the caller may touch it: the super-admin may touch
// any device; a tenant user only its own tenant's (cross-tenant → 404).
// It returns the device DTO and its slot alias (what the usecase takes).
func (s *DeviceService) resolveEmbedded(ctx context.Context, id string) (domainDevice.Device, string, error) {
	page, err := s.devices.ListDevices(ctx, pagination.Request{})
	if err != nil {
		return domainDevice.Device{}, "", err
	}
	devices := page.Data
	var found *domainDevice.Device
	for i := range devices {
		if devices[i].ID == id || devices[i].JID == id {
			found = &devices[i]
			break
		}
	}
	if found == nil {
		return domainDevice.Device{}, "", store.ErrNotFound
	}
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return domainDevice.Device{}, "", err
	}
	if !isSuper {
		owner, err := s.deviceTenant(ctx, canonicalID(*found), found.ID)
		if err != nil {
			return domainDevice.Device{}, "", err
		}
		if owner != tenantID {
			return domainDevice.Device{}, "", store.ErrNotFound
		}
		// Migrate the mapping forward to the storage id now that the
		// device has one (same tenant only — MapDevice refuses moves).
		// The migration is atomic: the stale slot-alias row is deleted
		// with the new row, so one device never counts twice (C2).
		if canonicalID(*found) != found.ID {
			alias := ""
			if mappings, err := s.store.ListDevicesByTenant(ctx, tenantID); err == nil {
				for _, m := range mappings {
					if m.DeviceID == found.ID {
						alias = m.Alias
						break
					}
				}
			}
			_ = s.store.MigrateDeviceMapping(ctx, found.ID, canonicalID(*found), tenantID, alias)
		}
	}
	return *found, found.ID, nil
}

// deviceVisibleTo reports whether any of the given ids is mapped to
// the tenant (the I1 visibility rule: a remote device is visible to a
// tenant iff a mapping exists for that tenant + device id/JID).
func (s *DeviceService) deviceVisibleTo(ctx context.Context, tenantID string, ids ...string) (bool, error) {
	for _, id := range ids {
		if id == "" {
			continue
		}
		owner, err := s.store.GetDeviceTenant(ctx, id)
		if err == nil {
			return owner == tenantID, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
	}
	return false, nil
}

// remoteTarget is a remote device with its connection resolved: the
// client, the connection id, the id to pass to the remote gateway, and
// the matched device (cache row or live list entry; nil only if a
// future path resolves without matching one).
type remoteTarget struct {
	client   *GowaClient
	connID   string
	remoteID string
	device   *GowaDevice
}

// deviceTarget is a device resolved to where it lives: the embedded
// manager, or a remote gateway.
type deviceTarget struct {
	embedded bool
	dev      domainDevice.Device // embedded only
	slotID   string              // embedded only (what the usecase takes)
	remote   *remoteTarget       // remote only
}

// resolveRemoteClient checks a remote device belongs to the caller's
// tenant (it must have been created through this API, which maps it)
// and returns the named connection's client.
func (s *DeviceService) resolveRemoteClient(ctx context.Context, id, connectionID string) (*GowaClient, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if !isSuper {
		owner, err := s.deviceTenant(ctx, id)
		if err != nil {
			return nil, err
		}
		if owner != tenantID {
			return nil, store.ErrNotFound
		}
	}
	return s.gateways.ClientFor(ctx, connectionID)
}

// resolveRemoteOnConnection resolves a device on one explicit
// connection, verifying the device actually lives there (S3): the
// per-connection device cache first, then the gateway's live device
// list on a cache miss. A device the named connection does not hold
// (another gateway's device, or an embedded one) is ErrNotFound —
// never the named gateway's answer for whatever device it does hold
// under a colliding id. The matched gateway id (not the caller's
// canonical id) is what remote calls must pass on.
func (s *DeviceService) resolveRemoteOnConnection(ctx context.Context, id, connectionID string) (*remoteTarget, error) {
	return s.resolveRemoteOnConnectionMode(ctx, id, connectionID, false)
}

// resolveRemoteOnConnectionMode is resolveRemoteOnConnection with
// liveOnly for Blast execution (round 4): the per-connection cache
// row alone never proves the pair still exists — the gateway's
// live device list must still hold exactly this storage id, else
// the campaign pauses instead of attempting a send.
func (s *DeviceService) resolveRemoteOnConnectionMode(ctx context.Context, id, connectionID string, liveOnly bool) (*remoteTarget, error) {
	client, err := s.resolveRemoteClient(ctx, id, connectionID)
	if err != nil {
		return nil, err
	}
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	var cached []store.ConnectionDevice
	if liveOnly {
		cached = nil
	} else if isSuper {
		cached, err = s.store.ListAllConnectionDevices(ctx, connectionID)
	} else {
		cached, err = s.store.ListConnectionDevices(ctx, tenantID, connectionID)
	}
	if err != nil {
		return nil, err
	}
	for _, row := range cached {
		if row.DeviceID != id && row.GatewayDeviceID != id && row.JID != id {
			continue
		}
		remoteID := row.GatewayDeviceID
		if remoteID == "" {
			remoteID = row.DeviceID
		}
		return &remoteTarget{
			client: client, connID: connectionID, remoteID: remoteID,
			device: &GowaDevice{
				ID: remoteID, JID: row.JID, DisplayName: row.DisplayName,
				PhoneNumber: row.PhoneNumber, State: row.State,
			},
		}, nil
	}
	live, err := client.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	for i := range live {
		d := &live[i]
		if remoteCanonical(*d) != id && d.ID != id && d.JID != id {
			continue
		}
		if !isSuper && !readOnlyDeviceResolve(ctx) {
			// Cache the verified membership so later explicit (and
			// connection-less) calls resolve locally. Best-effort,
			// like the list refresh. Suppressed on read-only
			// resolves (Blast preview writes nothing).
			_ = s.store.UpsertConnectionDevice(ctx, store.ConnectionDevice{
				TenantID: tenantID, ConnectionID: connectionID,
				DeviceID: remoteCanonical(*d), GatewayDeviceID: d.ID, JID: d.JID,
				DisplayName: d.DisplayName, PhoneNumber: d.PhoneNumber,
				State: d.State, LastSeenAt: time.Now().UTC(),
			})
		}
		cp := *d
		return &remoteTarget{client: client, connID: connectionID, remoteID: d.ID, device: &cp}, nil
	}
	return nil, store.ErrNotFound
}

// resolveRemote resolves a remote device to its gateway client. An
// explicit connectionID routes there only after verifying the device
// lives on that connection (resolveRemoteOnConnection, S3). Without
// one, the connection is resolved from the local
// per-connection device cache first (PR5, I2): a device the caller has
// listed before resolves without any live call. On a cache miss the
// connection is resolved server-side from the live lists (the PR4
// fan-out), which also refreshes the cache as a side effect — so a
// device resolves from local data on every call after its first list.
// Zero known connections is 404 DEVICE_CONNECTION_UNKNOWN; more than
// one is 400 DEVICE_CONNECTION_AMBIGUOUS (the caller must specify the
// connection) — both mirror Lite. (Fix round 1, I2.)
func (s *DeviceService) resolveRemote(ctx context.Context, id, connectionID string) (*remoteTarget, error) {
	if strings.TrimSpace(connectionID) != "" {
		return s.resolveRemoteOnConnection(ctx, id, connectionID)
	}
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if !isSuper {
		owner, err := s.deviceTenant(ctx, id)
		if err != nil {
			return nil, err
		}
		if owner != tenantID {
			return nil, store.ErrNotFound
		}
	}
	// Cache first: the local per-connection rows (PR5). A hit avoids
	// the live fan-out entirely; a stale hit (connection disabled or
	// deleted since) surfaces the ClientFor error instead of silently
	// re-probing — the cache is refreshed on every list, and a deleted
	// connection's rows are dropped with it.
	cacheTenant := tenantID
	if isSuper {
		cacheTenant = ""
	}
	if cached, err := s.store.FindDeviceConnection(ctx, cacheTenant, id); err == nil {
		client, err := s.gateways.ClientFor(ctx, cached.ConnectionID)
		if err != nil {
			return nil, err
		}
		remoteID := cached.GatewayDeviceID
		if remoteID == "" {
			remoteID = cached.DeviceID
		}
		return &remoteTarget{
			client: client, connID: cached.ConnectionID, remoteID: remoteID,
			device: &GowaDevice{
				ID: remoteID, JID: cached.JID, DisplayName: cached.DisplayName,
				PhoneNumber: cached.PhoneNumber, State: cached.State,
			},
		}, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	remote, _, err := s.listRemoteConnectionDevices(ctx)
	if err != nil {
		return nil, err
	}
	var found *remoteTarget
	for _, rc := range remote {
		for i := range rc.devices {
			d := &rc.devices[i]
			if remoteCanonical(*d) != id && d.ID != id && d.JID != id {
				continue
			}
			if found != nil && found.connID != rc.conn.ID {
				return nil, gatewayError(400, "DEVICE_CONNECTION_AMBIGUOUS",
					fmt.Sprintf("device %s is known on more than one connection — specify connection_id", id))
			}
			if found == nil {
				cp := *d
				found = &remoteTarget{
					client: rc.client, connID: rc.conn.ID,
					remoteID: d.ID, device: &cp,
				}
			}
		}
	}
	if found == nil {
		return nil, store.ErrNotFound
	}
	return found, nil
}

// resolveTarget resolves a device id to where it lives. With an
// explicit connectionID it is remote on that connection; without one
// the embedded manager is tried first and a remote gateway second
// (server-side resolution, I2) — so the vendored UI, which never sends
// connection_id, can reach remote devices too.
func (s *DeviceService) resolveTarget(ctx context.Context, id, connectionID string) (*deviceTarget, error) {
	if strings.TrimSpace(connectionID) != "" {
		rt, err := s.resolveRemote(ctx, id, connectionID)
		if err != nil {
			return nil, err
		}
		return &deviceTarget{remote: rt}, nil
	}
	dev, slotID, err := s.resolveEmbedded(ctx, id)
	if err == nil {
		return &deviceTarget{embedded: true, dev: dev, slotID: slotID}, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	rt, err := s.resolveRemote(ctx, id, "")
	if err != nil {
		return nil, err
	}
	return &deviceTarget{remote: rt}, nil
}

// targetPair is the resolved (connection, storage id) pair the
// device grant is asserted on (grant parity PR-C): embedded is the
// bare-pair form ("", canonical id), remote is (connection,
// canonical id) — the same pair every other surface asserts.
func (t *deviceTarget) pair(fallbackID string) (string, string) {
	if t.embedded {
		return EmbeddedConnectionID, canonicalID(t.dev)
	}
	storageID := fallbackID
	if t.remote.device != nil {
		storageID = remoteCanonical(*t.remote.device)
	}
	return t.remote.connID, storageID
}

// assertTargetGrant asserts the actor's device grant on a resolved
// target. Callers resolve tenancy first (cross-tenant → 404), then
// this (in-tenant but ungranted → 403 DEVICE_FORBIDDEN, nil actor
// fails closed, no supervisor bypass).
func assertTargetGrant(actor *store.SessionUser, target *deviceTarget, fallbackID string) error {
	connID, storageID := target.pair(fallbackID)
	ids := []string{storageID, fallbackID}
	if target.embedded {
		ids = append(ids, target.dev.ID, target.dev.JID)
	} else if target.remote.device != nil {
		ids = append(ids, target.remote.device.ID, target.remote.device.JID)
	}
	return assertDeviceGrantAny(actor, connID, ids...)
}

// remoteConnDevices is one connection's live device list.
type remoteConnDevices struct {
	conn    *store.GatewayConnection
	client  *GowaClient
	devices []GowaDevice
}

// listRemoteConnectionDevices lists each visible connection's live
// devices, isolated per connection (a down connection contributes a
// connection error, never a failed list). For a tenant caller the
// devices are filtered by the tenant mapping (I1 — two tenants sharing
// one remote GOWA must not see each other's devices); the super-admin
// sees all.
func (s *DeviceService) listRemoteConnectionDevices(ctx context.Context) ([]remoteConnDevices, []ConnectionError, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, nil, err
	}
	var connections []*store.GatewayConnection
	if isSuper {
		connections, err = s.store.ListAllGatewayConnections(ctx)
	} else {
		connections, err = s.store.ListGatewayConnections(ctx, tenantID)
	}
	if err != nil {
		return nil, nil, err
	}
	var connErrs []ConnectionError
	out := make([]remoteConnDevices, 0, len(connections))
	for _, conn := range connections {
		if !conn.Enabled {
			continue
		}
		client, err := s.gateways.ClientFor(ctx, conn.ID)
		if err != nil {
			connErrs = append(connErrs, ConnectionError{
				ConnectionID: conn.ID, ConnectionName: conn.Name, Message: err.Error(),
			})
			continue
		}
		devices, err := client.ListDevices(ctx)
		if err != nil {
			msg := err.Error()
			if gwErr, ok := err.(*GatewayError); ok {
				msg = gwErr.Msg
			}
			connErrs = append(connErrs, ConnectionError{
				ConnectionID: conn.ID, ConnectionName: conn.Name, Message: msg,
			})
			continue
		}
		if !isSuper {
			// Restore known JIDs the gateway dropped after logout
			// (registryOnly slots list JID=""): without this the
			// owner's own list filters the device out and the cache
			// refresh erases the gateway-id→JID link adoption
			// ownership relies on.
			if existing, err := s.store.ListConnectionDevices(ctx, tenantID, conn.ID); err == nil {
				known := map[string]string{}
				for _, row := range existing {
					if row.JID != "" && row.GatewayDeviceID != "" {
						if owner, err := s.store.GetDeviceTenant(ctx, row.JID); err == nil && owner == tenantID {
							known[row.GatewayDeviceID] = row.JID
						}
					}
				}
				for i := range devices {
					if devices[i].JID == "" {
						if jid, ok := known[devices[i].ID]; ok {
							devices[i].JID = jid
						}
					}
				}
			}
			kept := make([]GowaDevice, 0, len(devices))
			for _, d := range devices {
				visible, err := s.deviceVisibleTo(ctx, tenantID, remoteCanonical(d), d.ID, d.JID)
				if err != nil {
					return nil, nil, err
				}
				if visible {
					kept = append(kept, d)
				}
			}
			devices = kept
			// Refresh the per-connection device cache (PR5, I2): the
			// live list just fetched is the cache's source of truth.
			// Best-effort — a cache write failure must never fail a
			// list call. Super-admin lists skip the refresh (the cache
			// is tenant-owned; the super-admin owns no tenant).
			s.refreshConnectionDevices(ctx, tenantID, conn, devices)
		}
		out = append(out, remoteConnDevices{conn: conn, client: client, devices: devices})
	}
	if connErrs == nil {
		connErrs = []ConnectionError{}
	}
	return out, connErrs, nil
}

// listEmbeddedDevices is the embedded-manager half of ListDevices: the
// tenant's own (mapped) devices, or every device for the super-admin.
// It also returns the live manager ids (slot alias + storage id per
// device) for the cached-assignable dedupe. The alias→JID migration
// runs here (same tenant only — MigrateDeviceMapping refuses moves and
// deletes the stale alias row, C2).
func (s *DeviceService) listEmbeddedDevices(ctx context.Context) ([]DeviceInfo, map[string]bool, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, nil, err
	}
	page, err := s.devices.ListDevices(ctx, pagination.Request{})
	if err != nil {
		return nil, nil, err
	}
	devices := page.Data
	// Aliases come from the tenant mapping: the caller's own rows, or
	// every row for the super-admin (platform scope, D20).
	var mappings []store.DeviceMapping
	if isSuper {
		mappings, err = s.store.ListAllDeviceMappings(ctx)
	} else {
		mappings, err = s.store.ListDevicesByTenant(ctx, tenantID)
	}
	if err != nil {
		return nil, nil, err
	}
	aliases := make(map[string]string, len(mappings))
	for _, m := range mappings {
		aliases[m.DeviceID] = m.Alias
	}
	liveIDs := make(map[string]bool, 2*len(devices))
	for _, d := range devices {
		liveIDs[d.ID] = true
		if c := canonicalID(d); c != "" {
			liveIDs[c] = true
		}
	}
	out := make([]DeviceInfo, 0, len(devices))
	for _, d := range devices {
		alias, owned := aliases[canonicalID(d)]
		if !owned {
			alias, owned = aliases[d.ID]
		}
		if isSuper {
			// Unmapped devices are still visible to the super-admin
			// (platform scope); they just carry no alias.
			owned = true
		}
		if !owned {
			continue
		}
		// Migrate the mapping forward to the storage id (same tenant
		// only — MigrateDeviceMapping refuses moves and deletes the
		// stale alias row, so one device never counts twice, C2).
		if !isSuper && owned && canonicalID(d) != d.ID {
			_ = s.store.MigrateDeviceMapping(ctx, d.ID, canonicalID(d), tenantID, alias)
		}
		out = append(out, s.toDeviceInfo(d, alias))
	}
	return out, liveIDs, nil
}

// refreshConnectionDevices writes one connection's live device list
// into the per-connection cache (replace-all: a device the gateway no
// longer lists is pruned). Best-effort — errors are ignored so a cache
// write can never fail a list call.
func (s *DeviceService) refreshConnectionDevices(ctx context.Context, tenantID string, conn *store.GatewayConnection, devices []GowaDevice) {
	if readOnlyDeviceResolve(ctx) {
		return // Blast preview: resolution must write nothing.
	}
	// Preserve the known JID link: after logout the gateway lists
	// the slot with JID="" (registryOnly), and a replace-all refresh
	// would erase the gateway-id→JID cache row adoption ownership
	// relies on, letting another tenant claim the slot. If the
	// existing cache row for this gateway id carries a JID that is
	// still mapped to this tenant, keep device_id/JID from it.
	knownJID := map[string]string{}
	if existing, err := s.store.ListConnectionDevices(ctx, tenantID, conn.ID); err == nil {
		for _, row := range existing {
			if row.JID != "" && row.GatewayDeviceID != "" {
				if owner, err := s.store.GetDeviceTenant(ctx, row.JID); err == nil && owner == tenantID {
					knownJID[row.GatewayDeviceID] = row.JID
				}
			}
		}
	}
	rows := make([]store.ConnectionDevice, 0, len(devices))
	now := time.Now().UTC()
	for _, d := range devices {
		deviceID, jid := remoteCanonical(d), d.JID
		if jid == "" {
			if known, ok := knownJID[d.ID]; ok {
				deviceID, jid = known, known
			}
		}
		rows = append(rows, store.ConnectionDevice{
			TenantID: tenantID, ConnectionID: conn.ID,
			DeviceID: deviceID, GatewayDeviceID: d.ID, JID: jid,
			DisplayName: d.DisplayName, PhoneNumber: d.PhoneNumber, State: d.State,
			LastSeenAt: now,
		})
	}
	_ = s.store.UpsertConnectionDevices(ctx, tenantID, conn.ID, rows)
}

// ScopedDevice is one device with its connection attached — the inbox
// service's fetch unit (embedded or remote).
type ScopedDevice struct {
	Embedded       bool
	ConnectionID   string
	ConnectionName string
	// GatewayID is the id the remote gateway lists the device under
	// (remote only) — the value the X-Device-Id header carries.
	GatewayID string
	// StorageID is the canonical id (storage JID when logged in, else
	// the slot alias).
	StorageID string
	// JID is the logged-in identity when known (grant may name it).
	JID         string
	DisplayName string
	PhoneNumber string
	State       string
	// Client is the remote gateway client (remote only).
	Client *GowaClient
}

// ListScopedDevices lists every device the caller may use with its
// connection attached: the embedded manager's devices plus each enabled
// remote connection's devices (tenant-filtered, isolated per
// connection — the same shape as ListDevices, but keeping the remote
// gateway id the inbox's device-scoped calls need).
func (s *DeviceService) ListScopedDevices(ctx context.Context) ([]ScopedDevice, []ConnectionError, error) {
	embedded, _, err := s.listEmbeddedDevices(ctx)
	if err != nil {
		return nil, nil, err
	}
	out := make([]ScopedDevice, 0, len(embedded))
	for _, d := range embedded {
		out = append(out, ScopedDevice{
			Embedded: true, ConnectionID: EmbeddedConnectionID, ConnectionName: EmbeddedConnectionName,
			StorageID: d.ID, JID: d.JID, DisplayName: d.ResolvedName, PhoneNumber: d.PhoneNumber, State: d.State,
		})
	}
	remote, connErrs, err := s.listRemoteConnectionDevices(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, rc := range remote {
		for _, d := range rc.devices {
			out = append(out, ScopedDevice{
				Embedded: false, ConnectionID: rc.conn.ID, ConnectionName: rc.conn.Name,
				GatewayID: d.ID, StorageID: remoteCanonical(d), JID: d.JID,
				DisplayName: firstNonEmpty(d.DisplayName, remoteCanonical(d)),
				PhoneNumber: d.PhoneNumber, State: d.State,
				Client: rc.client,
			})
		}
	}
	if connErrs == nil {
		connErrs = []ConnectionError{}
	}
	return out, connErrs, nil
}

// ResolvedDevice is a device resolved to where it lives: the embedded
// manager, or a remote gateway with the client to call it.
type ResolvedDevice struct {
	Embedded       bool
	ConnectionID   string
	ConnectionName string
	// GatewayID is the id to pass to the remote gateway (remote only).
	GatewayID string
	// StorageID is the canonical id (storage JID when logged in, else
	// the slot alias).
	StorageID string
	// SlotID is what the embedded usecase takes (embedded only).
	SlotID string
	// Client is the remote gateway client (remote only).
	Client *GowaClient
}

// readOnlyResolveKey suppresses connection-device cache writes
// during device resolution (Blast preview must write nothing).
type readOnlyResolveKey struct{}

// WithReadOnlyDeviceResolve marks ctx so ResolveDevice performs no
// cache upserts while resolving (live gateway reads still happen).
func WithReadOnlyDeviceResolve(ctx context.Context) context.Context {
	return context.WithValue(ctx, readOnlyResolveKey{}, true)
}

func readOnlyDeviceResolve(ctx context.Context) bool {
	v, _ := ctx.Value(readOnlyResolveKey{}).(bool)
	return v
}

// ResolveDevice resolves a device id to where it lives, with the
// caller's tenancy enforced (cross-tenant → 404). It wraps
// resolveTarget for callers outside this package (the inbox service).
func (s *DeviceService) ResolveDevice(ctx context.Context, id, connectionID string) (*ResolvedDevice, error) {
	target, err := s.resolveTarget(ctx, id, connectionID)
	if err != nil {
		return nil, err
	}
	if target.embedded {
		return &ResolvedDevice{
			Embedded: true, ConnectionID: EmbeddedConnectionID, ConnectionName: EmbeddedConnectionName,
			StorageID: canonicalID(target.dev), SlotID: target.slotID,
		}, nil
	}
	storageID := id
	if target.remote.device != nil {
		storageID = remoteCanonical(*target.remote.device)
	}
	return &ResolvedDevice{
		Embedded: false, ConnectionID: target.remote.connID,
		GatewayID: target.remote.remoteID,
		StorageID: storageID,
		Client:    target.remote.client,
	}, nil
}

// ResolveDeviceExactPair resolves ONLY the named sender pair
// (connection_id, device_id=storage id) — round 4 Blast execution
// binding. Unlike ResolveDevice (the general UI resolution, where
// an absent connection_id tries embedded then a remote gateway),
// this NEVER substitutes another sender: connection_id == ""
// means the embedded device with exactly that storage id, and a
// non-empty connection_id means that connection only, holding
// exactly that storage id. A pair that no longer exists (embedded
// device removed, connection deleted/disabled, device gone from
// that gateway) is an error, so the Blast engine pauses the
// campaign instead of sending from a same-storage remote gateway
// or another connection.
func (s *DeviceService) ResolveDeviceExactPair(ctx context.Context, deviceID, connectionID string) (*ResolvedDevice, error) {
	deviceID = strings.TrimSpace(deviceID)
	connectionID = strings.TrimSpace(connectionID)
	if deviceID == "" {
		return nil, store.ErrNotFound
	}
	if connectionID == "" {
		dev, slotID, err := s.resolveEmbedded(ctx, deviceID)
		if err != nil {
			return nil, err
		}
		if canonicalID(dev) != deviceID {
			// The slot exists under an alias but its storage
			// identity is not the campaign's device (logged out /
			// re-paired as someone else): not this pair.
			return nil, store.ErrNotFound
		}
		return &ResolvedDevice{
			Embedded: true, ConnectionID: EmbeddedConnectionID, ConnectionName: EmbeddedConnectionName,
			StorageID: deviceID, SlotID: slotID,
		}, nil
	}
	rt, err := s.resolveRemoteOnConnectionMode(ctx, deviceID, connectionID, true)
	if err != nil {
		return nil, err
	}
	storageID := deviceID
	if rt.device != nil {
		storageID = remoteCanonical(*rt.device)
	}
	if storageID != deviceID || rt.connID != connectionID {
		return nil, store.ErrNotFound
	}
	return &ResolvedDevice{
		Embedded: false, ConnectionID: rt.connID,
		GatewayID: rt.remoteID, StorageID: storageID, Client: rt.client,
	}, nil
}

// ListDevices lists every device the caller may use: the embedded
// manager's devices plus each enabled remote connection's devices
// (Lite's listDevices — every enabled connection listed live, isolated;
// the same device id on two connections appears twice, tagged per
// connection). Remote devices are filtered by the tenant mapping (I1).
// A down remote connection contributes a connection error, never a
// failed list.
func (s *DeviceService) ListDevices(ctx context.Context, actor *store.SessionUser) ([]DeviceInfo, []ConnectionError, error) {
	devices, connErrs, err := s.listDevices(ctx)
	if err != nil {
		return nil, nil, err
	}
	if !grantRestricted(actor) {
		return devices, connErrs, nil
	}
	// Grant parity PR-C: a restricted caller sees only granted
	// devices (orphan mappings included — they are keyed by the
	// bare pair), and a down-gateway error only for a connection
	// they hold a grant on. A nil actor sees nothing.
	tenantID, _, _ := TenantFromSession(ctx)
	return grantFilterDevices(actor, devices),
		grantScopedConnectionErrors(ctx, s.store, tenantID, actor, connErrs), nil
}

// listDevices is the unfiltered tenant-scoped list (internal
// callers that apply their own grant logic, e.g. the schedules
// all-devices scan, which asserts per device).
func (s *DeviceService) listDevices(ctx context.Context) ([]DeviceInfo, []ConnectionError, error) {
	embedded, liveIDs, err := s.listEmbeddedDevices(ctx)
	if err != nil {
		return nil, nil, err
	}
	remote, connErrs, err := s.listRemoteDeviceInfos(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, d := range remote {
		liveIDs[d.ID] = true
		if d.JID != "" {
			liveIDs[d.JID] = true
		}
	}
	orphans, err := s.orphanDevices(ctx, liveIDs)
	if err != nil {
		return nil, nil, err
	}
	out := make([]DeviceInfo, 0, len(embedded)+len(remote)+len(orphans))
	out = append(out, embedded...)
	out = append(out, remote...)
	out = append(out, orphans...)
	if connErrs == nil {
		connErrs = []ConnectionError{}
	}
	return out, connErrs, nil
}

// orphanDevices returns the caller's device mappings with no live
// device behind them: not in the embedded manager and not known on any
// remote connection. This is the restore dead-end — the Lite DB (with
// tenant_devices) restored without the embedded GOWA store, or that
// store lost/reset on its own. Such a mapping still consumes
// max_devices quota, so it must stay visible (disconnected/cached, the
// assignable-accounts shape) and deletable (DeleteDevice drops just the
// mapping, freeing quota and the id for recreation) instead of being
// invisible and undeletable forever. A mapping with a
// connection_devices cache row is known-remote, never an orphan: the
// paired device may still exist on its gateway.
func (s *DeviceService) orphanDevices(ctx context.Context, liveIDs map[string]bool) ([]DeviceInfo, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	var mappings []store.DeviceMapping
	if isSuper {
		mappings, err = s.store.ListAllDeviceMappings(ctx)
	} else {
		mappings, err = s.store.ListDevicesByTenant(ctx, tenantID)
	}
	if err != nil {
		return nil, err
	}
	out := make([]DeviceInfo, 0)
	for _, m := range mappings {
		if liveIDs[m.DeviceID] {
			continue
		}
		if _, err := s.orphanOwner(ctx, m.DeviceID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue // known on a remote connection
			}
			return nil, err
		}
		out = append(out, DeviceInfo{
			ID: m.DeviceID, Alias: m.Alias,
			ResolvedName: firstNonEmpty(m.Alias, m.DeviceID),
			State:        "disconnected", CreatedAt: m.CreatedAt,
			ConnectionID: EmbeddedConnectionID, ConnectionName: EmbeddedConnectionName,
			Source: "cached", ConnectionStatus: "connected",
		})
	}
	return out, nil
}

// orphanOwner returns the tenant owning device id when the mapping is
// an orphan (no connection_devices cache row — not known on any remote
// connection), or ErrNotFound when unmapped or known-remote. Callers
// must already know the embedded manager has no such slot
// (resolveEmbedded failed) before treating the mapping as orphaned.
func (s *DeviceService) orphanOwner(ctx context.Context, id string) (string, error) {
	owner, err := s.store.GetDeviceTenant(ctx, id)
	if err != nil {
		return "", err
	}
	if _, err := s.store.FindDeviceConnection(ctx, owner, id); err == nil {
		return "", store.ErrNotFound
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	return owner, nil
}

// listRemoteDeviceInfos is the remote half of ListDevices: one
// DeviceInfo per visible remote device, tagged with its connection.
func (s *DeviceService) listRemoteDeviceInfos(ctx context.Context) ([]DeviceInfo, []ConnectionError, error) {
	remote, connErrs, err := s.listRemoteConnectionDevices(ctx)
	if err != nil {
		return nil, nil, err
	}
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, nil, err
	}
	var mappings []store.DeviceMapping
	if isSuper {
		mappings, err = s.store.ListAllDeviceMappings(ctx)
	} else {
		mappings, err = s.store.ListDevicesByTenant(ctx, tenantID)
	}
	if err != nil {
		return nil, nil, err
	}
	aliases := make(map[string]string, len(mappings))
	for _, m := range mappings {
		aliases[m.DeviceID] = m.Alias
	}
	out := make([]DeviceInfo, 0)
	for _, rc := range remote {
		for _, d := range rc.devices {
			alias := aliases[remoteCanonical(d)]
			if alias == "" {
				alias = aliases[d.ID]
			}
			out = append(out, remoteDeviceInfo(d, alias, rc.conn.ID, rc.conn.Name))
		}
	}
	return out, connErrs, nil
}

// ListUnifiedAccounts lists every account the caller may use: the
// embedded devices plus each enabled remote connection's devices
// (isolated — one down connection never fails the list; it falls back
// to its cached devices when the live fetch fails — PR5, I2).
// The same device id on two connections appears twice, tagged per
// connection (Lite's listDevicesForAllConnections).
func (s *DeviceService) ListUnifiedAccounts(ctx context.Context, actor *store.SessionUser) ([]AccountSummary, error) {
	accounts, _, _, err := s.listAccounts(ctx, false)
	if err != nil {
		return nil, err
	}
	// Grant parity PR-C: only granted accounts (empty grant =
	// unrestricted, nil actor = none).
	return grantFilterAccounts(actor, accounts), nil
}

// ListAssignableAccounts is the /api/users/assignable-accounts catalog:
// the live list plus cached known devices with no live entry, the
// gowa_reachable flag, and per-connection errors. gowa_reachable is
// true when any connection's fetch succeeded — the embedded manager is
// live even with zero devices (Lite: perConnection.some(source=='live')).
func (s *DeviceService) ListAssignableAccounts(ctx context.Context, actor *store.SessionUser) (*AssignableAccounts, error) {
	accounts, connErrs, reachable, err := s.listAccounts(ctx, true)
	if err != nil {
		return nil, err
	}
	// Grant parity PR-C: the catalog a restricted granter may pick
	// from is exactly their own grant (checkDeviceGrant already
	// refuses granting beyond it); connection errors follow the
	// same scoping. gowa_reachable stays a bare health flag.
	if grantRestricted(actor) {
		tenantID, _, _ := TenantFromSession(ctx)
		accounts = grantFilterAccounts(actor, accounts)
		connErrs = grantScopedConnectionErrors(ctx, s.store, tenantID, actor, connErrs)
	}
	out := &AssignableAccounts{
		GowaReachable:    reachable,
		ConnectionErrors: connErrs,
		Accounts:         accounts,
	}
	if len(connErrs) > 0 {
		out.ErrorMessage = connErrs[0].Message
	}
	if out.Accounts == nil {
		out.Accounts = []AccountSummary{}
	}
	if out.ConnectionErrors == nil {
		out.ConnectionErrors = []ConnectionError{}
	}
	return out, nil
}

func (s *DeviceService) listAccounts(ctx context.Context, includeCached bool) ([]AccountSummary, []ConnectionError, bool, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	// Embedded devices first (tenant-scoped via listEmbeddedDevices).
	// The embedded fetch succeeding makes the gateway reachable even
	// with zero devices.
	embedded, liveIDs, err := s.listEmbeddedDevices(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	reachable := true
	seen := map[string]bool{}
	accounts := make([]AccountSummary, 0, len(embedded))
	for _, d := range embedded {
		key := EmbeddedConnectionID + "::" + d.ID
		seen[key] = true
		accounts = append(accounts, AccountSummary{
			ID: d.ID, DisplayName: d.ResolvedName,
			PhoneNumber: strPtrOrNil(d.PhoneNumber), State: d.State,
			JID:          strPtrOrNil(d.JID),
			ConnectionID: EmbeddedConnectionID, ConnectionName: EmbeddedConnectionName,
			Source: "live", ConnectionStatus: "connected",
		})
	}
	// Remote connections (the tenant's own, or all for the super-admin).
	// Devices are already filtered by the tenant mapping inside
	// listRemoteConnectionDevices (I1); a down connection contributes a
	// connection error, never a failed list.
	remote, connErrs, err := s.listRemoteConnectionDevices(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	for _, rc := range remote {
		reachable = true
		for _, d := range rc.devices {
			// Every id a live device is known by — the cached branch
			// below must not re-add a mapped device that is already
			// listed live under another key (C2/I1: a remote device's
			// mapping row is not an embedded cached device).
			for _, id := range []string{remoteCanonical(d), d.ID, d.JID} {
				if id != "" {
					liveIDs[id] = true
				}
			}
			key := rc.conn.ID + "::" + remoteCanonical(d)
			if seen[key] {
				continue
			}
			seen[key] = true
			accounts = append(accounts, AccountSummary{
				ID:          remoteCanonical(d),
				DisplayName: firstNonEmpty(d.DisplayName, remoteCanonical(d)),
				PhoneNumber: strPtrOrNil(d.PhoneNumber), State: d.State,
				JID:          strPtrOrNil(d.JID),
				ConnectionID: rc.conn.ID, ConnectionName: rc.conn.Name,
				Source: "live", ConnectionStatus: "connected",
			})
		}
	}
	// A failed (enabled but unreachable) connection contributes its
	// cached devices to the accounts surface, never to the chat list
	// (Lite's listDevicesForAllConnections; PR5, I2): the operator
	// still sees the known accounts while the gateway is down. The
	// connection error stays in the response either way.
	for _, ce := range connErrs {
		var cached []store.ConnectionDevice
		var err error
		if isSuper {
			cached, err = s.store.ListAllConnectionDevices(ctx, ce.ConnectionID)
		} else {
			cached, err = s.store.ListConnectionDevices(ctx, tenantID, ce.ConnectionID)
		}
		if err != nil {
			continue
		}
		for _, d := range cached {
			key := ce.ConnectionID + "::" + d.DeviceID
			if seen[key] {
				continue
			}
			seen[key] = true
			accounts = append(accounts, AccountSummary{
				ID:          d.DeviceID,
				DisplayName: firstNonEmpty(d.DisplayName, d.DeviceID),
				PhoneNumber: strPtrOrNil(d.PhoneNumber), State: firstNonEmpty(d.State, "disconnected"),
				JID:          strPtrOrNil(d.JID),
				ConnectionID: ce.ConnectionID, ConnectionName: ce.ConnectionName,
				Source: "cached", ConnectionStatus: "unreachable",
			})
		}
	}
	if includeCached && !isSuper {
		// Known devices with no live entry: the tenant's mapped devices
		// the embedded manager no longer lists (e.g. slot removed).
		mappings, err := s.store.ListDevicesByTenant(ctx, tenantID)
		if err != nil {
			return nil, nil, false, err
		}
		for _, m := range mappings {
			key := EmbeddedConnectionID + "::" + m.DeviceID
			if seen[key] {
				continue
			}
			// Defensive dedupe (C2): a stale alias row for a device
			// still listed live (its live entry is keyed by the
			// storage id, or — for a remote device — by its connection
			// id) must not surface as a second cached account. The
			// migration in listEmbeddedDevices normally deletes the
			// stale row already; this covers rows written before the
			// fix (or by another path).
			if liveIDs[m.DeviceID] {
				continue
			}
			seen[key] = true
			display := m.Alias
			if display == "" {
				display = m.DeviceID
			}
			accounts = append(accounts, AccountSummary{
				ID: m.DeviceID, DisplayName: display,
				PhoneNumber: nil, State: "disconnected", JID: nil,
				ConnectionID: EmbeddedConnectionID, ConnectionName: EmbeddedConnectionName,
				Source: "cached", ConnectionStatus: "connected",
			})
		}
	}
	if accounts == nil {
		accounts = []AccountSummary{}
	}
	if connErrs == nil {
		connErrs = []ConnectionError{}
	}
	return accounts, connErrs, reachable, nil
}

// deviceNameRegexp is the English-only creation-name rule (spec D21
// R-N1): starts with an English letter, then English letters, digits,
// space, hyphen or underscore.
var deviceNameRegexp = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 _-]*$`)

// validateDeviceName rejects a device/account name that breaks the
// English-only rule (D21). Shared by creation and rename (R-N2);
// existing non-English names are grandfathered — reads never call it.
func validateDeviceName(name string) error {
	if !deviceNameRegexp.MatchString(name) {
		return &ValidationError{Msg: "device name must be in English only: start with an English letter, then English letters, digits, spaces, hyphens or underscores"}
	}
	return nil
}

// CreateDevice creates a device on the embedded manager (default) or a
// remote connection, maps it to the caller's tenant, and enforces
// plans.max_devices (spec D17/R-T5 — the quota error names the limit).
func (s *DeviceService) CreateDevice(ctx context.Context, actor *store.SessionUser, deviceID, displayName, connectionID string) (*DeviceInfo, error) {
	if err := s.assertTenantLiveForConnect(ctx); err != nil {
		return nil, err
	}
	tenantID, err := s.tenantForWrite(ctx)
	if err != nil {
		return nil, err
	}
	// English-only names (D21): every name the caller supplies
	// (device_id slot alias and/or display_name) must match the rule,
	// and at least one name is required (empty is rejected, R-N1).
	if deviceID == "" && displayName == "" {
		return nil, validateDeviceName("")
	}
	for _, name := range []string{deviceID, displayName} {
		if name != "" {
			if err := validateDeviceName(name); err != nil {
				return nil, err
			}
		}
	}
	// Grant parity PR-C: creating a device mints access outside
	// any existing grant — a stored grant can never name a device
	// that does not exist yet (S7), so a restricted caller is
	// refused DEVICE_FORBIDDEN (asserted on the requested pair;
	// an empty device id matches no grant). Empty grant =
	// unrestricted; nil actor fails closed.
	if err := assertDeviceGrant(actor, strings.TrimSpace(connectionID), strings.TrimSpace(deviceID)); err != nil {
		return nil, err
	}
	// Advisory fast-fail before creating anything external. NOT the
	// enforcement: concurrent creates each pass it, so the mapping
	// below re-decides max_devices inside its BEGIN IMMEDIATE
	// transaction (MapDeviceWithinQuota) and a refused mapping
	// rolls the just-created external device back.
	if err := s.tenants.CheckDeviceQuota(ctx, tenantID); err != nil {
		return nil, err
	}
	// Device ids are a global namespace: an id already mapped to any
	// tenant (the caller's included) is a 409 DEVICE_ID_TAKEN, checked
	// before creating anything so a collision never leaves an orphan
	// slot behind. The refusal is identical same- and cross-tenant, so
	// it reveals nothing about the owner.
	if id := strings.TrimSpace(deviceID); id != "" {
		if _, err := s.store.GetDeviceTenant(ctx, id); err == nil {
			return nil, store.ErrDeviceIDTaken
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	alias := strings.TrimSpace(displayName)
	if strings.TrimSpace(connectionID) == "" {
		created, err := s.devices.AddDevice(ctx, domainDevice.AddRequest{DeviceID: strings.TrimSpace(deviceID)})
		if err != nil {
			return nil, s.translateDeviceErr(err)
		}
		canonical := canonicalID(*created)
		if err := s.store.MapDeviceWithinQuota(ctx, tenantID, canonical, alias); err != nil {
			// The mapping was refused (quota filled by a concurrent
			// create, or the id was taken): remove the slot just
			// created so no orphan device lingers unmapped.
			if rbErr := s.devices.RemoveDevice(context.WithoutCancel(ctx), created.ID); rbErr != nil {
				log.Printf("lite devices: rollback of unmapped device %s failed: %v", created.ID, rbErr)
			}
			return nil, mapQuotaErr(err)
		}
		return &DeviceInfo{
			ID: canonical, PhoneNumber: created.PhoneNumber, DisplayName: created.DisplayName,
			Alias: alias, ResolvedName: firstNonEmpty(alias, created.DisplayName, canonical),
			State: string(created.State), JID: created.JID, CreatedAt: created.CreatedAt,
			ConnectionID: EmbeddedConnectionID, ConnectionName: EmbeddedConnectionName,
			Source: "live", ConnectionStatus: "connected",
		}, nil
	}
	client, err := s.gateways.ClientFor(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	created, err := client.CreateDevice(ctx, strings.TrimSpace(deviceID))
	if err != nil {
		if isDeviceAlreadyExists(err) {
			return nil, store.ErrDeviceIDTaken
		}
		return nil, err
	}
	canonical := created.JID
	if canonical == "" {
		canonical = created.ID
	}
	if err := s.store.MapDeviceWithinQuota(ctx, tenantID, canonical, alias); err != nil {
		// Same rollback as the embedded path: a refused mapping
		// must not leave an orphan device on the gateway.
		if rbErr := client.DeleteDevice(context.WithoutCancel(ctx), created.ID); rbErr != nil {
			log.Printf("lite devices: rollback of unmapped remote device %s failed: %v", created.ID, rbErr)
		}
		return nil, mapQuotaErr(err)
	}
	// Cache the device on its connection (PR5, I2) so later
	// connection-less ops resolve locally.
	_ = s.store.UpsertConnectionDevice(ctx, store.ConnectionDevice{
		TenantID: tenantID, ConnectionID: connectionID,
		DeviceID: canonical, GatewayDeviceID: created.ID, JID: created.JID,
		DisplayName: created.DisplayName, PhoneNumber: created.PhoneNumber,
		State: created.State, LastSeenAt: time.Now().UTC(),
	})
	return &DeviceInfo{
		ID: canonical, GatewayDeviceID: created.ID, PhoneNumber: created.PhoneNumber, DisplayName: created.DisplayName,
		Alias: alias, ResolvedName: firstNonEmpty(alias, created.DisplayName, canonical),
		State: created.State, JID: created.JID, CreatedAt: time.Now(),
		ConnectionID: connectionID, ConnectionName: "",
		Source: "live", ConnectionStatus: "connected",
	}, nil
}

// SetAlias renames a device (the alias lives in tenant_devices — Lite's
// settings-JSON aliases are not ported). Returns the device id + alias.
// With an explicit connectionID the device is renamed on that remote
// connection; without one the embedded manager is tried first and a
// remote gateway second (server-side resolution, I2) — and the handler
// forwards any connection_id the caller sends.
func (s *DeviceService) SetAlias(ctx context.Context, actor *store.SessionUser, id, alias, connectionID string) (string, string, error) {
	tenantID, err := s.tenantForWrite(ctx)
	if err != nil {
		return "", "", err
	}
	// Rename shares the creation helper, so it inherits the
	// English-only rule (D21 R-N2).
	if err := validateDeviceName(alias); err != nil {
		return "", "", err
	}
	alias = strings.TrimSpace(alias)
	if strings.TrimSpace(connectionID) != "" {
		rt, err := s.resolveRemote(ctx, id, connectionID)
		if err != nil {
			return "", "", err
		}
		if err := assertTargetGrant(actor, &deviceTarget{remote: rt}, id); err != nil {
			return "", "", err
		}
		if err := s.store.SetDeviceAlias(ctx, id, tenantID, alias); err != nil {
			return "", "", err
		}
		return id, alias, nil
	}
	dev, _, err := s.resolveEmbedded(ctx, id)
	if err == nil {
		if err := assertDeviceGrantAny(actor, EmbeddedConnectionID, canonicalID(dev), dev.ID, dev.JID); err != nil {
			return "", "", err
		}
		updated := false
		for _, key := range []string{canonicalID(dev), dev.ID} {
			if key == "" {
				continue
			}
			if err := s.store.SetDeviceAlias(ctx, key, tenantID, alias); err == nil {
				updated = true
			} else if !errors.Is(err, store.ErrNotFound) {
				return "", "", err
			}
		}
		if !updated {
			return "", "", store.ErrNotFound
		}
		return canonicalID(dev), alias, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return "", "", err
	}
	// Remote device, connection resolved server-side: rename the mapping
	// row(s) for every id the device is known by (storage id, gateway
	// id, JID, caller id).
	rt, err := s.resolveRemote(ctx, id, "")
	if err != nil {
		return "", "", err
	}
	if err := assertTargetGrant(actor, &deviceTarget{remote: rt}, id); err != nil {
		return "", "", err
	}
	updated := false
	for _, key := range dedupeKeys(remoteCanonical(*rt.device), rt.device.ID, rt.device.JID, id) {
		if key == "" {
			continue
		}
		if err := s.store.SetDeviceAlias(ctx, key, tenantID, alias); err == nil {
			updated = true
		} else if !errors.Is(err, store.ErrNotFound) {
			return "", "", err
		}
	}
	if !updated {
		return "", "", store.ErrNotFound
	}
	return remoteCanonical(*rt.device), alias, nil
}

// DeleteDevice purges a device (slot + session + chats, via the usecase
// or the remote gateway) and drops its tenant mapping(s). With an
// explicit connectionID the device is deleted on that remote
// connection; without one the embedded manager is tried first and a
// remote gateway second (server-side resolution, I2) — and the handler
// forwards any connection_id the caller sends.
func (s *DeviceService) DeleteDevice(ctx context.Context, actor *store.SessionUser, id, connectionID string) error {
	tenantID, err := s.tenantForWrite(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(connectionID) != "" {
		rt, err := s.resolveRemote(ctx, id, connectionID)
		if err != nil {
			return err
		}
		if err := assertTargetGrant(actor, &deviceTarget{remote: rt}, id); err != nil {
			return err
		}
		if err := rt.client.DeleteDevice(ctx, rt.remoteID); err != nil {
			return err
		}
		_ = s.store.UnmapDevice(ctx, id)
		_ = s.store.DeleteConnectionDevice(ctx, tenantID, rt.connID, id)
		s.pruneRemovedDeviceCache(ctx, tenantID)
		return nil
	}
	dev, slotID, err := s.resolveEmbedded(ctx, id)
	if err == nil {
		if err := assertDeviceGrantAny(actor, EmbeddedConnectionID, canonicalID(dev), dev.ID, dev.JID); err != nil {
			return err
		}
		if err := s.devices.RemoveDevice(ctx, slotID); err != nil {
			return s.translateDeviceErr(err)
		}
		for _, key := range []string{canonicalID(dev), dev.ID} {
			if key != "" {
				_ = s.store.UnmapDevice(ctx, key)
			}
		}
		s.pruneRemovedDeviceCache(ctx, tenantID)
		return nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	rt, err := s.resolveRemote(ctx, id, "")
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		// No embedded slot and no remote device: an orphan mapping
		// (restore without the embedded GOWA store) is deleted by
		// dropping just the mapping — freeing the quota slot and the
		// id. Cross-tenant and known-remote mappings stay 404.
		owner, err := s.orphanOwner(ctx, id)
		if err != nil {
			return err
		}
		if owner != tenantID {
			return store.ErrNotFound
		}
		if err := assertDeviceGrant(actor, EmbeddedConnectionID, id); err != nil {
			return err
		}
		if err := s.store.UnmapDevice(ctx, id); err != nil {
			return err
		}
		s.pruneRemovedDeviceCache(ctx, tenantID)
		return nil
	}
	if err := assertTargetGrant(actor, &deviceTarget{remote: rt}, id); err != nil {
		return err
	}
	if err := rt.client.DeleteDevice(ctx, rt.remoteID); err != nil {
		return err
	}
	// Drop the device's cache row on its connection (PR5, I2).
	_ = s.store.DeleteConnectionDevice(ctx, tenantID, rt.connID, id)
	keys := []string{id}
	if rt.device != nil {
		keys = dedupeKeys(remoteCanonical(*rt.device), rt.device.ID, rt.device.JID, id)
	}
	for _, key := range keys {
		if key != "" {
			_ = s.store.UnmapDevice(ctx, key)
		}
	}
	s.pruneRemovedDeviceCache(ctx, tenantID)
	return nil
}

// pruneRemovedDeviceCache deletes the tenant's cached_messages rows
// for devices that no longer exist (PR18, spec D32: the removal hook
// — every removal path funnels through DeleteDevice, and the prune is
// tenant-wide, so it also cleans rows orphaned before this PR). It is
// fail-silent like the UnmapDevice calls around it: a failed prune
// must never fail a device delete. The pruned count is logged
// (dedup-job precedent).
func (s *DeviceService) pruneRemovedDeviceCache(ctx context.Context, tenantID string) {
	n, err := s.store.PruneCachedMessagesForRemovedDevices(ctx, tenantID)
	if err != nil {
		log.Printf("lite devices: prune cached messages for tenant %s failed: %v", tenantID, err)
		return
	}
	if n > 0 {
		log.Printf("lite devices: pruned %d stale cached messages for tenant %s", n, tenantID)
	}
}

// dedupeKeys returns the keys in order with duplicates and empties
// removed.
func dedupeKeys(keys ...string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

// LoginQR starts a QR login and remembers where the QR image lives so
// QRImage can serve it. The public qr_link is built by the handler
// (it needs the request path); QRLink here stays empty for embedded.
// Without a connectionID the device is resolved server-side (I2).
func (s *DeviceService) LoginQR(ctx context.Context, actor *store.SessionUser, id, connectionID string) (*LoginQR, error) {
	if err := s.assertTenantLiveForConnect(ctx); err != nil {
		return nil, err
	}
	target, err := s.resolveTarget(ctx, id, connectionID)
	if err != nil {
		return nil, err
	}
	if err := assertTargetGrant(actor, target, id); err != nil {
		return nil, err
	}
	if target.embedded {
		resp, err := s.devices.LoginDevice(ctx, target.slotID)
		if err != nil {
			return nil, s.translateDeviceErr(err)
		}
		canonical := canonicalID(target.dev)
		s.setQRTarget(canonical, qrTarget{localPath: resp.ImagePath})
		return &LoginQR{DeviceID: canonical, QRDuration: int64(resp.Duration)}, nil
	}
	qr, err := target.remote.client.LoginQR(ctx, target.remote.remoteID)
	if err != nil {
		return nil, err
	}
	s.setQRTarget(target.remote.connID+"::"+id, qrTarget{remoteURL: qr.QRLink, connection: target.remote.connID})
	return &LoginQR{DeviceID: qr.DeviceID, QRDuration: qr.QRDuration}, nil
}

// LoginCode starts a phone-pairing login and returns the pair code.
// Without a connectionID the device is resolved server-side (I2).
func (s *DeviceService) LoginCode(ctx context.Context, actor *store.SessionUser, id, connectionID, phone string) (*PairCode, error) {
	if err := s.assertTenantLiveForConnect(ctx); err != nil {
		return nil, err
	}
	if strings.TrimSpace(phone) == "" {
		return nil, &ValidationError{Msg: "phone number is required"}
	}
	target, err := s.resolveTarget(ctx, id, connectionID)
	if err != nil {
		return nil, err
	}
	if err := assertTargetGrant(actor, target, id); err != nil {
		return nil, err
	}
	if target.embedded {
		code, err := s.devices.LoginDeviceWithCode(ctx, target.slotID, strings.TrimSpace(phone))
		if err != nil {
			return nil, s.translateDeviceErr(err)
		}
		return &PairCode{DeviceID: id, PairCode: code}, nil
	}
	code, err := target.remote.client.LoginCode(ctx, target.remote.remoteID, strings.TrimSpace(phone))
	if err != nil {
		return nil, err
	}
	return &PairCode{DeviceID: code.DeviceID, PairCode: code.PairCode}, nil
}

// Logout logs a device out of WhatsApp, keeping the slot (it stays in
// the list, disconnected, and can be re-paired under the same id).
// Without a connectionID the device is resolved server-side (I2).
func (s *DeviceService) Logout(ctx context.Context, actor *store.SessionUser, id, connectionID string) error {
	if _, err := s.tenantForWrite(ctx); err != nil {
		return err
	}
	target, err := s.resolveTarget(ctx, id, connectionID)
	if err != nil {
		return err
	}
	if err := assertTargetGrant(actor, target, id); err != nil {
		return err
	}
	if target.embedded {
		if err := s.devices.LogoutDevice(ctx, target.slotID); err != nil {
			return s.translateDeviceErr(err)
		}
		return nil
	}
	return target.remote.client.Logout(ctx, target.remote.remoteID)
}

// Reconnect asks a logged-in device to reconnect. Without a
// connectionID the device is resolved server-side (I2).
func (s *DeviceService) Reconnect(ctx context.Context, actor *store.SessionUser, id, connectionID string) error {
	if err := s.assertTenantLiveForConnect(ctx); err != nil {
		return err
	}
	target, err := s.resolveTarget(ctx, id, connectionID)
	if err != nil {
		return err
	}
	if err := assertTargetGrant(actor, target, id); err != nil {
		return err
	}
	if target.embedded {
		if err := s.devices.ReconnectDevice(ctx, target.slotID); err != nil {
			return s.translateDeviceErr(err)
		}
		return nil
	}
	return target.remote.client.Reconnect(ctx, target.remote.remoteID)
}

// Status returns a device's connection/login flags. Status is a read:
// the super-admin may check any device (R9 read visibility — fix round
// 1, I4), so this resolves through TenantFromSession, not
// tenantForWrite. Without a connectionID the device is resolved
// server-side (I2).
func (s *DeviceService) Status(ctx context.Context, actor *store.SessionUser, id, connectionID string) (*DeviceStatus, error) {
	if _, _, err := TenantFromSession(ctx); err != nil {
		return nil, err
	}
	target, err := s.resolveTarget(ctx, id, connectionID)
	if err != nil {
		return nil, err
	}
	if err := assertTargetGrant(actor, target, id); err != nil {
		return nil, err
	}
	if target.embedded {
		st, err := s.devices.GetStatus(ctx, target.slotID)
		if err != nil {
			return nil, s.translateDeviceErr(err)
		}
		return &DeviceStatus{DeviceID: canonicalID(target.dev), IsConnected: st.IsConnected, IsLoggedIn: st.IsLoggedIn, IsBusiness: st.IsBusiness}, nil
	}
	remote, err := target.remote.client.Status(ctx, target.remote.remoteID)
	if err != nil {
		return nil, err
	}
	return &DeviceStatus{DeviceID: remote.DeviceID, IsConnected: remote.IsConnected, IsLoggedIn: remote.IsLoggedIn, IsBusiness: remote.IsBusiness}, nil
}

// QRImage serves the QR image of the last login started for a device:
// the local PNG the embedded login wrote, or the remote gateway's image
// (fetched through the connection's client, origin-checked). QRImage is
// a read like Status (I4): the super-admin may fetch any device's QR.
// Without a connectionID the device is resolved server-side (I2).
func (s *DeviceService) QRImage(ctx context.Context, actor *store.SessionUser, id, connectionID string) (string, []byte, error) {
	if _, _, err := TenantFromSession(ctx); err != nil {
		return "", nil, err
	}
	target, err := s.resolveTarget(ctx, id, connectionID)
	if err != nil {
		return "", nil, err
	}
	if err := assertTargetGrant(actor, target, id); err != nil {
		return "", nil, err
	}
	if target.embedded {
		t, ok := s.qrTarget(canonicalID(target.dev))
		if !ok {
			t, ok = s.qrTarget(target.dev.ID)
		}
		if !ok || t.localPath == "" {
			return "", nil, store.ErrNotFound
		}
		data, err := os.ReadFile(t.localPath)
		if err != nil {
			return "", nil, store.ErrNotFound
		}
		return "image/png", data, nil
	}
	t, ok := s.qrTarget(target.remote.connID + "::" + id)
	if !ok || t.remoteURL == "" {
		return "", nil, store.ErrNotFound
	}
	contentType, data, err := target.remote.client.FetchBinary(ctx, t.remoteURL)
	if err != nil {
		return "", nil, err
	}
	if contentType == "" {
		contentType = "image/png"
	}
	return contentType, data, nil
}

func (s *DeviceService) setQRTarget(key string, target qrTarget) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.qrTargets[key] = target
}

func (s *DeviceService) qrTarget(key string) (qrTarget, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.qrTargets[key]
	return t, ok
}

// isDeviceAlreadyExists matches the device manager's duplicate-id
// failure ("device %s already exists" — no upstream sentinel, D30).
func isDeviceAlreadyExists(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "already exists")
}

// translateDeviceErr maps usecase "not found" failures to
// store.ErrNotFound (→ 404) so a missing device never leaks as a 500,
// and duplicate-id failures to store.ErrDeviceIDTaken (→ 409).
func (s *DeviceService) translateDeviceErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, pkgError.ErrDeviceNotFound) {
		return store.ErrNotFound
	}
	if isDeviceAlreadyExists(err) {
		return store.ErrDeviceIDTaken
	}
	if strings.Contains(strings.ToLower(err.Error()), "not found") {
		return store.ErrNotFound
	}
	return err
}
