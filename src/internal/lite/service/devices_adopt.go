package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Adopting a pre-existing device on an external gateway (owner-approved
// 2026-12-13). A tenant migrating an already-paired GOWA gateway used
// to see zero accounts: remote devices are visible iff a tenant_devices
// mapping exists (I1), and only devices created through Lite got one.
// Discovery + adoption close that gap without weakening I1:
//
//   - GET /api/devices/unadopted lists the live devices on the caller's
//     own connection(s) that no tenant has mapped yet. A device mapped
//     to another tenant never surfaces (no phone/JID leak).
//   - POST /api/devices/adopt {connection_id, device_id, display_name?}
//     verifies the device exists on that connection's live list, then
//     creates the tenant_devices mapping (canonical id, like the
//     remote-create path) plus the connection_devices cache row, under
//     the max_devices quota. device_id may be the gateway id or the
//     canonical JID discovery returned; it is pre-existing, so the
//     English-only name rule applies only to the optional local alias
//     (display_name), never to the gateway id (which may be a JID).
//
// Cross-tenant connection → 404 (R-T4); device already mapped to
// another tenant → the generic 409 DEVICE_ID_TAKEN (no owner leak, the
// same refusal as CreateDevice); re-adopting an own device returns it
// as-is (already=true) with no duplicate mapping and no quota charge.
// Ownership also resolves through the connection_devices cache, so a
// device adopted while paired stays claimed after logout drops its
// JID from the live list (see deviceOwners).
// The embedded connection cannot be adopted from: its unmapped devices
// are the platform's, not a tenant's to claim.

// remoteDeviceInfo builds the DeviceInfo row for one live remote
// device (shared by the device list, discovery, and adoption).
func remoteDeviceInfo(d GowaDevice, alias, connectionID, connectionName string) DeviceInfo {
	id := remoteCanonical(d)
	createdAt, _ := time.Parse(time.RFC3339, d.CreatedAt)
	return DeviceInfo{
		ID: id, GatewayDeviceID: d.ID, PhoneNumber: d.PhoneNumber,
		DisplayName: d.DisplayName, Alias: alias,
		ResolvedName: firstNonEmpty(alias, d.DisplayName, id),
		State:        d.State, JID: d.JID, CreatedAt: createdAt,
		ConnectionID: connectionID, ConnectionName: connectionName,
		Source: "live", ConnectionStatus: "connected",
	}
}

// deviceOwners returns the tenant owning a live device, keyed by each
// mapped id it is known under (canonical, gateway id, JID — a device
// may be mapped under any of them). Unmapped devices return empty.
//
// The connection_devices cache is consulted as well as the live ids:
// GOWA reports JID="" for unpaired/registry-only slots, so a device
// adopted while paired (mapped under its JID) can reappear after
// logout with only its gateway slot id — canonical falls back to the
// slot, the direct lookup misses the JID mapping, and another tenant
// with its own connection to that gateway could adopt the slot,
// creating competing mappings. Cache rows matching the gateway slot
// id (and the JID when present) whose device_id/JID carries a
// tenant_devices mapping therefore count as owners too; the mapping,
// not the cache row's tenant, is authoritative, and a cache row whose
// ids are unmapped (deleted device) blocks nobody.
//
// Tradeoff: the slot-id cache match is global, not scoped to one
// gateway, so the same slot id on a different gateway may
// false-block adoption. That fails closed and is consistent with the
// existing global device-id uniqueness model (tenant_devices is keyed
// by device id alone; MapDevice collisions are global too).
func (s *DeviceService) deviceOwners(ctx context.Context, d GowaDevice) (map[string]string, error) {
	owners := map[string]string{}
	lookup := func(id string) error {
		owner, err := s.store.GetDeviceTenant(ctx, id)
		if err == nil {
			owners[id] = owner
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		return nil
	}
	for _, id := range dedupeKeys(remoteCanonical(d), d.ID, d.JID) {
		if err := lookup(id); err != nil {
			return nil, err
		}
	}
	cached, err := s.store.FindCachedDevicesByGateway(ctx, d.ID, d.JID)
	if err != nil {
		return nil, err
	}
	for _, row := range cached {
		for _, id := range dedupeKeys(row.DeviceID, row.JID) {
			if _, seen := owners[id]; seen {
				continue
			}
			if err := lookup(id); err != nil {
				return nil, err
			}
		}
	}
	return owners, nil
}

// sortedOwnerIDs returns the mapped ids of an owners map in a stable
// order (JID-shaped ids first — the paired identity wins over a slot
// alias when a degraded re-adopt must pick the existing mapping).
func sortedOwnerIDs(owners map[string]string) []string {
	ids := make([]string, 0, len(owners))
	for id := range owners {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		iJID, jJID := strings.Contains(ids[i], "@"), strings.Contains(ids[j], "@")
		if iJID != jJID {
			return iJID
		}
		return ids[i] < ids[j]
	})
	return ids
}

// ListUnadoptedDevices lists the live devices on the caller's own
// enabled connection(s) that no tenant has mapped yet — the adoption
// candidates. An explicit connectionID scopes discovery to that
// connection (another tenant's → 404, disabled → 503); without one,
// every own enabled connection is listed, isolated per connection (a
// down connection contributes a connection error, never a failed
// list). Unadopted devices are not written to the connection cache:
// the cache holds the tenant's known (adopted) devices only.
func (s *DeviceService) ListUnadoptedDevices(ctx context.Context, actor *store.SessionUser, connectionID string) ([]DeviceInfo, []ConnectionError, error) {
	tenantID, err := s.tenantForWrite(ctx)
	if err != nil {
		return nil, nil, err
	}
	connections, err := s.store.ListGatewayConnections(ctx, tenantID)
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(connectionID) != "" {
		var scoped []*store.GatewayConnection
		for _, conn := range connections {
			if conn.ID == connectionID {
				scoped = append(scoped, conn)
			}
		}
		if len(scoped) == 0 {
			return nil, nil, store.ErrNotFound
		}
		if !scoped[0].Enabled {
			return nil, nil, gatewayError(503, "CONNECTION_DISABLED",
				fmt.Sprintf("connection %q is disabled", scoped[0].Name))
		}
		connections = scoped
	}
	out := make([]DeviceInfo, 0)
	connErrs := []ConnectionError{}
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
		for _, d := range devices {
			owners, err := s.deviceOwners(ctx, d)
			if err != nil {
				return nil, nil, err
			}
			if len(owners) > 0 {
				continue // adopted (own or another tenant's) — never surface
			}
			out = append(out, remoteDeviceInfo(d, "", conn.ID, conn.Name))
		}
	}
	// Grant parity PR-C: discovery names unadopted numbers/JIDs, so
	// a restricted caller only sees candidates their grant covers
	// (a stored grant cannot name an unadopted device — S7 — so in
	// practice this is empty until an unrestricted admin adopts and
	// grants it); connection errors are scoped the same way. A nil
	// actor sees nothing.
	if grantRestricted(actor) {
		out = grantFilterDevices(actor, out)
		connErrs = grantScopedConnectionErrors(ctx, s.store, tenantID, actor, connErrs)
	}
	return out, connErrs, nil
}

// AdoptDevice adopts a pre-existing device on one of the caller's own
// external connections: it verifies the device is on the gateway's
// live list, then maps it to the tenant (canonical id) and caches it
// on the connection, enforcing max_devices. already=true when the
// device was already the tenant's (idempotent re-adopt: existing row
// returned, alias updated only when displayName is supplied, quota not
// charged again).
func (s *DeviceService) AdoptDevice(ctx context.Context, actor *store.SessionUser, connectionID, deviceID, displayName string) (*DeviceInfo, bool, error) {
	tenantID, err := s.tenantForWrite(ctx)
	if err != nil {
		return nil, false, err
	}
	connectionID = strings.TrimSpace(connectionID)
	deviceID = strings.TrimSpace(deviceID)
	if connectionID == "" {
		return nil, false, &ValidationError{Msg: "connection_id is required to adopt a device from an external gateway"}
	}
	if deviceID == "" {
		return nil, false, &ValidationError{Msg: "device_id is required"}
	}
	alias := strings.TrimSpace(displayName)
	if alias != "" {
		if err := validateDeviceName(alias); err != nil {
			return nil, false, err
		}
	}
	// The connection must be the caller's own (cross-tenant → 404).
	conn, err := s.store.GetGatewayConnection(ctx, tenantID, connectionID)
	if err != nil {
		return nil, false, err
	}
	client, err := s.gateways.ClientFor(ctx, connectionID)
	if err != nil {
		return nil, false, err
	}
	live, err := client.ListDevices(ctx)
	if err != nil {
		return nil, false, err
	}
	var found *GowaDevice
	for i := range live {
		if live[i].ID == deviceID || live[i].JID == deviceID || remoteCanonical(live[i]) == deviceID {
			found = &live[i]
			break
		}
	}
	if found == nil {
		return nil, false, store.ErrNotFound
	}
	canonical := remoteCanonical(*found)
	owners, err := s.deviceOwners(ctx, *found)
	if err != nil {
		return nil, false, err
	}
	already := false
	for _, owner := range owners {
		if owner != tenantID {
			// Identical refusal same- and cross-tenant, naming no
			// owner (CreateDevice's DEVICE_ID_TAKEN semantics).
			return nil, false, store.ErrDeviceIDTaken
		}
		already = true
	}
	// Grant parity PR-C: tenancy first (cross-tenant connection
	// 404 above, another tenant's device 409 DEVICE_ID_TAKEN just
	// above — both unchanged), then the grant on the resolved
	// (connection, canonical) pair. Adopting a new device mints
	// access outside any stored grant (S7: a grant cannot name an
	// unadopted device), and re-adopting/renaming an own device
	// outside the grant is refused the same way. Empty grant =
	// unrestricted; nil actor fails closed.
	if err := assertDeviceGrantAny(actor, connectionID, canonical, found.ID, found.JID); err != nil {
		return nil, false, err
	}
	if !already {
		// Advisory fast-fail. NOT the enforcement: concurrent
		// adoptions/creates each pass it, so the mapping below
		// re-decides max_devices inside its BEGIN IMMEDIATE
		// transaction (MapDeviceWithinQuota).
		if err := s.tenants.CheckDeviceQuota(ctx, tenantID); err != nil {
			return nil, false, err
		}
	}
	suppliedAlias := alias != ""
	if alias == "" && already {
		// Preserve the existing alias (canonical row first, then any
		// cache-resolved mapped id — the JID row when the live JID is
		// missing).
		mappings, err := s.store.ListDevicesByTenant(ctx, tenantID)
		if err != nil {
			return nil, false, err
		}
		byID := map[string]string{}
		for _, m := range mappings {
			byID[m.DeviceID] = m.Alias
		}
		alias = firstNonEmpty(byID[canonical], byID[found.ID], byID[found.JID])
		for _, id := range sortedOwnerIDs(owners) {
			if alias != "" {
				break
			}
			alias = byID[id]
		}
	}
	if already && found.JID == "" {
		if _, direct := owners[canonical]; !direct {
			// Degraded re-adopt: the gateway no longer reports the
			// JID (logout/unpaired), so canonical fell back to the
			// slot id, but the device is already the tenant's under
			// its JID (resolved via the connection cache). Return
			// the existing device as-is — never migrate the JID
			// mapping down to the slot, never create a second
			// mapping under the slot, and never charge quota again.
			// A supplied alias still updates the existing row.
			existingID := sortedOwnerIDs(owners)[0]
			if suppliedAlias {
				if err := s.store.MapDevice(ctx, existingID, tenantID, alias); err != nil {
					return nil, false, err
				}
			}
			jid := ""
			if strings.Contains(existingID, "@") {
				jid = existingID
			}
			// Refresh the cache under the existing id, preserving
			// the JID link the live list no longer reports.
			_ = s.store.UpsertConnectionDevice(ctx, store.ConnectionDevice{
				TenantID: tenantID, ConnectionID: connectionID,
				DeviceID: existingID, GatewayDeviceID: found.ID, JID: jid,
				DisplayName: found.DisplayName, PhoneNumber: found.PhoneNumber,
				State: found.State, LastSeenAt: time.Now().UTC(),
			})
			info := remoteDeviceInfo(*found, alias, connectionID, conn.Name)
			info.ID = existingID
			info.JID = jid
			info.ResolvedName = firstNonEmpty(alias, found.DisplayName, existingID)
			return &info, true, nil
		}
	}
	// Map under the canonical id, migrating any own row keyed by the
	// gateway id/JID forward (one device, one row — quota counts once).
	mapped := false
	for id := range owners {
		if id == canonical {
			continue
		}
		if err := s.store.MigrateDeviceMapping(ctx, id, canonical, tenantID, alias); err != nil {
			return nil, false, err
		}
		mapped = true
	}
	if !mapped {
		// New mapping (quota-charged, decided atomically in the
		// store) or an alias update on the already-owned canonical
		// row (never charged again) — MapDeviceWithinQuota tells
		// the two apart under the write lock, including when a
		// concurrent adoption mapped this device first.
		if err := s.store.MapDeviceWithinQuota(ctx, tenantID, canonical, alias); err != nil {
			return nil, false, mapQuotaErr(err)
		}
	}
	// Cache the device on its connection (PR5, I2) so later
	// connection-less ops resolve locally. Best-effort, like create.
	_ = s.store.UpsertConnectionDevice(ctx, store.ConnectionDevice{
		TenantID: tenantID, ConnectionID: connectionID,
		DeviceID: canonical, GatewayDeviceID: found.ID, JID: found.JID,
		DisplayName: found.DisplayName, PhoneNumber: found.PhoneNumber,
		State: found.State, LastSeenAt: time.Now().UTC(),
	})
	info := remoteDeviceInfo(*found, alias, connectionID, conn.Name)
	return &info, already, nil
}
