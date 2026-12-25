package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Role/permission repository (PR9).
//
// Roles are tenant-scoped from migration 008: a role row carries
// tenant_id NULL when it is a shared system role (admin/manager/
// agent, seeded by migration 002) and its creator tenant otherwise.
// Every method here takes the caller's tenant and only ever sees the
// system roles plus that tenant's custom roles — a cross-tenant role
// id resolves as ErrNotFound (spec D16/R-T4), never a leak.

// ErrSystemRoleProtected is returned when a system role is updated or
// deleted (Lite: SYSTEM_ROLE_PROTECTED — clone it instead).
var ErrSystemRoleProtected = errors.New("lite store: system roles cannot be modified")

// ErrRoleNameTaken is returned when a role name is already used in
// the caller's tenant scope (system roles + the tenant's own custom
// roles — names are unique per tenant since migration 009).
var ErrRoleNameTaken = errors.New("lite store: role name already taken")

// ErrRoleInUse is returned when a role assigned to users is deleted
// (Lite: ROLE_IN_USE).
var ErrRoleInUse = errors.New("lite store: role is assigned to users")

// ErrInvalidRole is returned when a role id does not resolve in the
// caller's scope (Lite: INVALID_ROLE).
var ErrInvalidRole = errors.New("lite store: role does not exist")

// ErrLastActiveSuperAdmin is returned when the last active platform
// super-admin would be deactivated (C1(b)): the recovery path is
// Setup, which counts only active super-admins (C1(a)).
var ErrLastActiveSuperAdmin = errors.New("lite store: cannot deactivate the last active super-admin")

// RoleRecord is a role with its permission keys (in
// ALL_PERMISSION_KEYS order) and its user count — Lite's RoleRecord
// wire shape (server/db/auth-roles.ts toRoleRecord).
type RoleRecord struct {
	Role
	Permissions []string
	UserCount   int
}

// RoleUpdate is a partial role update (nil fields keep their value).
type RoleUpdate struct {
	Name        *string
	Description *string
	Permissions *[]string
	IsDefault   *bool
}

// ListRoles returns the roles visible to a tenant: the shared system
// roles plus the tenant's own custom roles, system first.
func (s *Store) ListRoles(ctx context.Context, tenantID string) ([]*RoleRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT r.id, r.slug, r.name, r.description, r.is_system, r.is_default,
  r.created_at, r.updated_at, r.tenant_id, COUNT(u.id) AS user_count
FROM roles r LEFT JOIN users u ON u.role_id = r.id AND u.tenant_id = ?
WHERE r.tenant_id IS NULL OR r.tenant_id = ?
GROUP BY r.id ORDER BY r.is_system DESC, r.id ASC`, tenantID, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*RoleRecord
	for rows.Next() {
		rec, err := scanRoleRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	perms, err := s.loadRolePermissionsMap(ctx)
	if err != nil {
		return nil, err
	}
	for _, rec := range out {
		rec.Permissions = perms[rec.ID]
		if rec.Permissions == nil {
			rec.Permissions = []string{}
		}
	}
	return out, nil
}

// ListSystemRoles returns the shared system roles only — the view the
// platform super-admin gets (global rows, no tenant data).
func (s *Store) ListSystemRoles(ctx context.Context) ([]*RoleRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT r.id, r.slug, r.name, r.description, r.is_system, r.is_default,
  r.created_at, r.updated_at, r.tenant_id, COUNT(u.id) AS user_count
FROM roles r LEFT JOIN users u ON u.role_id = r.id
WHERE r.tenant_id IS NULL
GROUP BY r.id ORDER BY r.is_system DESC, r.id ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*RoleRecord
	for rows.Next() {
		rec, err := scanRoleRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	perms, err := s.loadRolePermissionsMap(ctx)
	if err != nil {
		return nil, err
	}
	for _, rec := range out {
		rec.Permissions = perms[rec.ID]
		if rec.Permissions == nil {
			rec.Permissions = []string{}
		}
	}
	return out, nil
}

func scanRoleRecord(row rowScanner) (*RoleRecord, error) {
	var rec RoleRecord
	var created, updated int64
	var isSystem, isDefault, userCount int
	var tenantID sql.NullString
	if err := row.Scan(&rec.ID, &rec.Slug, &rec.Name, &rec.Description,
		&isSystem, &isDefault, &created, &updated, &tenantID, &userCount); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	rec.IsSystem = isSystem != 0
	rec.IsDefault = isDefault != 0
	rec.CreatedAt = fromUnix(created)
	rec.UpdatedAt = fromUnix(updated)
	if tenantID.Valid {
		rec.TenantID = &tenantID.String
	}
	rec.UserCount = userCount
	return &rec, nil
}

// loadRolePermissionsMap returns every role's keys in
// ALL_PERMISSION_KEYS order (Lite loadRolePermissionsMap).
func (s *Store) loadRolePermissionsMap(ctx context.Context) (map[int64][]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT role_id, permission_key FROM role_permissions")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	byRole := map[int64]map[string]bool{}
	for rows.Next() {
		var roleID int64
		var key string
		if err := rows.Scan(&roleID, &key); err != nil {
			return nil, err
		}
		set, ok := byRole[roleID]
		if !ok {
			set = map[string]bool{}
			byRole[roleID] = set
		}
		set[key] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[int64][]string{}
	for roleID, set := range byRole {
		keys := make([]string, 0, len(set))
		for _, key := range AllPermissionKeys {
			if set[key] {
				keys = append(keys, key)
			}
		}
		out[roleID] = keys
	}
	return out, nil
}

// GetRoleByIDScoped returns a role by ID when it is visible to the
// tenant (system role or the tenant's own custom role), else
// ErrNotFound.
func (s *Store) GetRoleByIDScoped(ctx context.Context, tenantID string, id int64) (*Role, error) {
	return scanRole(s.db.QueryRowContext(ctx, `
SELECT id, slug, name, description, is_system, is_default, created_at, updated_at, tenant_id
FROM roles WHERE id = ? AND (tenant_id IS NULL OR tenant_id = ?)`, id, tenantID))
}

// GetDefaultRole returns the default role for a tenant: the tenant's
// own is_default role first, then the shared system default, then
// the agent role by slug (Lite getDefaultRoleRow fallback — the agent
// row is the system default when no is_default=1 row survives, e.g.
// after another tenant scoped its own default and cleared the system
// flag). is_default is per-tenant (fix round 1, I2): one tenant's
// default choice must never break another tenant's user creation.
func (s *Store) GetDefaultRole(ctx context.Context, tenantID string) (*Role, error) {
	role, err := scanRole(s.db.QueryRowContext(ctx, `
SELECT id, slug, name, description, is_system, is_default, created_at, updated_at, tenant_id
FROM roles WHERE is_default = 1 AND tenant_id = ? ORDER BY id ASC LIMIT 1`, tenantID))
	if err == nil {
		return role, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	role, err = scanRole(s.db.QueryRowContext(ctx, `
SELECT id, slug, name, description, is_system, is_default, created_at, updated_at, tenant_id
FROM roles WHERE is_default = 1 AND tenant_id IS NULL ORDER BY id ASC LIMIT 1`))
	if err == nil {
		return role, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	return s.GetRoleBySlug(ctx, "agent")
}

// RoleSlugExists reports whether a role slug is taken (any tenant —
// slugs are globally unique).
func (s *Store) RoleSlugExists(ctx context.Context, slug string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM roles WHERE slug = ? COLLATE NOCASE", slug).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// GenerateCustomRoleSlug derives a unique custom-role slug from a name
// (Lite generateCustomRoleSlug): "custom-<ascii>" with a -2, -3, ...
// suffix on collision, or "role-<hex>" when the name has no ASCII.
func (s *Store) GenerateCustomRoleSlug(ctx context.Context, name string) (string, error) {
	ascii := nonAlnum.ReplaceAllString(strings.ToLower(name), "-")
	ascii = strings.Trim(ascii, "-")
	if len(ascii) > 32 {
		ascii = ascii[:32]
		ascii = strings.TrimRight(ascii, "-")
	}
	base := ""
	if ascii != "" {
		base = "custom-" + ascii
	} else {
		var raw [3]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", err
		}
		base = "role-" + hex.EncodeToString(raw[:])
	}
	candidate := base
	for counter := 2; ; counter++ {
		exists, err := s.RoleSlugExists(ctx, candidate)
		if err != nil {
			return "", err
		}
		if !exists {
			return candidate, nil
		}
		candidate = fmt.Sprintf("%s-%d", base, counter)
	}
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

// CreateRole inserts a custom role owned by tenantID with exactly the
// given permissions (already normalized by the service). A duplicate
// name fails with ErrRoleNameTaken; is_default clears other defaults.
func (s *Store) CreateRole(ctx context.Context, tenantID, name, description, slug string, permissions []string, isDefault bool) (*RoleRecord, error) {
	var createdID int64
	now := time.Now().UTC()
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var dup int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM roles WHERE name = ? COLLATE NOCASE AND (tenant_id IS NULL OR tenant_id = ?)", name, tenantID).Scan(&dup); err != nil {
			return err
		}
		if dup > 0 {
			return ErrRoleNameTaken
		}
		if isDefault {
			// Per-tenant default (fix round 1, I2): clear the
			// system default and this tenant's own defaults only —
			// never another tenant's.
			if _, err := tx.ExecContext(ctx, "UPDATE roles SET is_default = 0 WHERE tenant_id IS NULL OR tenant_id = ?", tenantID); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `
INSERT INTO roles (slug, name, description, is_system, is_default, created_at, updated_at, tenant_id)
VALUES (?, ?, ?, 0, ?, ?, ?, ?)`,
			slug, name, description, boolInt(isDefault), unix(now), unix(now), tenantID)
		if err != nil {
			if isUniqueViolation(err) {
				// Name/slug race past the pre-check above.
				return ErrRoleNameTaken
			}
			return fmt.Errorf("lite store: create role: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		createdID = id
		for _, key := range permissions {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO role_permissions (role_id, permission_key) VALUES (?, ?)", id, key); err != nil {
				return fmt.Errorf("lite store: create role permission: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.roleRecordByID(ctx, createdID, tenantID)
}

// UpdateRole applies a partial update to a role visible to the tenant.
// System roles are protected (ErrSystemRoleProtected); a rename to an
// in-use name fails with ErrRoleNameTaken; is_default handling mirrors
// Lite updateRole (setting a new default clears the others; unsetting
// the default falls back to the agent role). A permission-set change
// revokes every holder's sessions in the same transaction (audit
// L-33): HTTP resolves permissions per request, but an open WS socket
// keeps its connect-time view (e.g. SupervisorView from
// chats:view_all) until the hub's session revalidation fails, so
// leaving the sessions alive would keep serving full content to a
// demoted holder until disconnect. Name/description/is_default edits
// and same-set permission rewrites revoke nothing — forcing every
// holder to re-login for a rename would be pure disruption.
func (s *Store) UpdateRole(ctx context.Context, tenantID string, id int64, patch RoleUpdate) (*RoleRecord, error) {
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		existing, err := s.getRoleInTx(ctx, tx, tenantID, id)
		if err != nil {
			return err
		}
		if existing.IsSystem {
			return ErrSystemRoleProtected
		}
		nextName, nextDesc := existing.Name, existing.Description
		if patch.Name != nil {
			nextName = strings.TrimSpace(*patch.Name)
			var dup int
			if err := tx.QueryRowContext(ctx,
				"SELECT COUNT(*) FROM roles WHERE name = ? COLLATE NOCASE AND id != ? AND (tenant_id IS NULL OR tenant_id = ?)", nextName, id, tenantID).Scan(&dup); err != nil {
				return err
			}
			if dup > 0 {
				return ErrRoleNameTaken
			}
		}
		if patch.Description != nil {
			nextDesc = strings.TrimSpace(*patch.Description)
		}
		nextDefault := existing.IsDefault
		if patch.IsDefault != nil {
			nextDefault = *patch.IsDefault
		}
		if patch.IsDefault != nil && *patch.IsDefault {
			// Per-tenant default (fix round 1, I2): as in CreateRole.
			if _, err := tx.ExecContext(ctx, "UPDATE roles SET is_default = 0 WHERE id != ? AND (tenant_id IS NULL OR tenant_id = ?)", id, tenantID); err != nil {
				return err
			}
		} else if patch.IsDefault != nil && !*patch.IsDefault && existing.IsDefault {
			if _, err := tx.ExecContext(ctx,
				"UPDATE roles SET is_default = 1 WHERE slug = 'agent' AND id != ?", id); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE roles SET name = ?, description = ?, is_default = ?, updated_at = ? WHERE id = ?`,
			nextName, nextDesc, boolInt(nextDefault), unix(time.Now().UTC()), id); err != nil {
			if isUniqueViolation(err) {
				return ErrRoleNameTaken
			}
			return fmt.Errorf("lite store: update role: %w", err)
		}
		if patch.Permissions != nil {
			current, err := rolePermissionKeysTx(ctx, tx, id)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM role_permissions WHERE role_id = ?", id); err != nil {
				return err
			}
			for _, key := range *patch.Permissions {
				if _, err := tx.ExecContext(ctx,
					"INSERT INTO role_permissions (role_id, permission_key) VALUES (?, ?)", id, key); err != nil {
					return fmt.Errorf("lite store: update role permission: %w", err)
				}
			}
			if !samePermissionSet(current, *patch.Permissions) {
				if err := revokeRoleHolderSessionsTx(ctx, tx, tenantID, id); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.roleRecordByID(ctx, id, tenantID)
}

// DeleteRole deletes a custom role visible to the tenant. System roles
// are protected; a role assigned to users fails with ErrRoleInUse; a
// missing (or foreign) role reports false, nil — the service maps it
// to ErrNotFound. Unsetting the default falls back to the agent role.
// Holders' sessions are revoked in the same transaction (audit L-33);
// the in-use guard normally makes that a no-op (zero holders), but it
// keeps the invariant if the guard is ever relaxed — users.role_id
// would SET NULL and open WS sockets would keep the deleted role's
// connect-time view. The revoke runs only after the in-use check, so
// a refused deletion revokes nothing.
func (s *Store) DeleteRole(ctx context.Context, tenantID string, id int64) (bool, error) {
	var deleted bool
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		existing, err := s.getRoleInTx(ctx, tx, tenantID, id)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			return err
		}
		if existing.IsSystem {
			return ErrSystemRoleProtected
		}
		var used int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM users WHERE role_id = ?", id).Scan(&used); err != nil {
			return err
		}
		if used > 0 {
			return ErrRoleInUse
		}
		if existing.IsDefault {
			if _, err := tx.ExecContext(ctx,
				"UPDATE roles SET is_default = 1 WHERE slug = 'agent' AND id != ?", id); err != nil {
				return err
			}
		}
		if err := revokeRoleHolderSessionsTx(ctx, tx, tenantID, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM roles WHERE id = ?", id)
		if err != nil {
			return fmt.Errorf("lite store: delete role: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		deleted = n > 0
		return nil
	})
	if err != nil {
		return false, err
	}
	return deleted, nil
}

// revokeRoleHolderSessionsTx deletes every session of the role's
// holders in the caller's tenant (audit L-33, mirroring UpdateUser's
// DeleteAllSessionsForUser wipe). Tenant-scoped through the users
// row, so another tenant's sessions are never touched even if a
// foreign user somehow pointed at this role id. WS tickets need no
// separate revocation: ConsumeWsTicket and the hub's revalidation
// re-check HasActiveSession, so a deleted session kills both the
// ticket and the open socket — the same mechanism UpdateUser relies
// on (only Logout drops tickets explicitly, by session hash).
func revokeRoleHolderSessionsTx(ctx context.Context, tx *sql.Tx, tenantID string, roleID int64) error {
	if _, err := tx.ExecContext(ctx, `
DELETE FROM sessions
WHERE user_id IN (SELECT id FROM users WHERE role_id = ? AND tenant_id = ?)`,
		roleID, tenantID); err != nil {
		return fmt.Errorf("lite store: revoke role holder sessions: %w", err)
	}
	return nil
}

// rolePermissionKeysTx returns a role's current permission keys
// inside a transaction.
func rolePermissionKeysTx(ctx context.Context, tx *sql.Tx, roleID int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		"SELECT permission_key FROM role_permissions WHERE role_id = ?", roleID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// samePermissionSet reports whether two permission lists hold the
// same keys, ignoring order and duplicates.
func samePermissionSet(a, b []string) bool {
	set := make(map[string]bool, len(a))
	for _, key := range a {
		set[key] = true
	}
	seen := make(map[string]bool, len(b))
	for _, key := range b {
		if !set[key] {
			return false
		}
		seen[key] = true
	}
	return len(seen) == len(set)
}

// getRoleInTx loads a tenant-visible role inside a transaction.
func (s *Store) getRoleInTx(ctx context.Context, tx *sql.Tx, tenantID string, id int64) (*Role, error) {
	return scanRole(tx.QueryRowContext(ctx, `
SELECT id, slug, name, description, is_system, is_default, created_at, updated_at, tenant_id
FROM roles WHERE id = ? AND (tenant_id IS NULL OR tenant_id = ?)`, id, tenantID))
}

// roleRecordByID returns a role with its permissions + the caller's
// tenant user count (fix round 1, M1 — a tenant sees only its own
// users on a role, never the global total).
func (s *Store) roleRecordByID(ctx context.Context, id int64, tenantID string) (*RoleRecord, error) {
	var rec RoleRecord
	var created, updated int64
	var isSystem, isDefault, userCount int
	var tenantIDCol sql.NullString
	err := s.db.QueryRowContext(ctx, `
SELECT r.id, r.slug, r.name, r.description, r.is_system, r.is_default,
  r.created_at, r.updated_at, r.tenant_id, COUNT(u.id) AS user_count
FROM roles r LEFT JOIN users u ON u.role_id = r.id AND u.tenant_id = ?
WHERE r.id = ? GROUP BY r.id`, tenantID, id).Scan(
		&rec.ID, &rec.Slug, &rec.Name, &rec.Description,
		&isSystem, &isDefault, &created, &updated, &tenantIDCol, &userCount)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	rec.IsSystem = isSystem != 0
	rec.IsDefault = isDefault != 0
	rec.CreatedAt = fromUnix(created)
	rec.UpdatedAt = fromUnix(updated)
	if tenantIDCol.Valid {
		rec.TenantID = &tenantIDCol.String
	}
	rec.UserCount = userCount
	perms, err := s.GetRolePermissions(ctx, id)
	if err != nil {
		return nil, err
	}
	rec.Permissions = perms
	return &rec, nil
}

// --- User device access (user_device_access, migration 003) ---

// DeviceAccessPair is one (connection_id, device_id) grant. The empty
// connection is the legacy bare-id grant (Lite: (”, device)).
type DeviceAccessPair struct {
	ConnectionID string
	DeviceID     string
}

// ScopedKey renders the pair the way Lite's scopedDeviceKey does:
// "connection::device", or "::device" for a bare grant.
func (p DeviceAccessPair) ScopedKey() string {
	return p.ConnectionID + "::" + p.DeviceID
}

// ParseDeviceAccessEntry splits a granted id: a "connection::device"
// key splits on the first "::", a bare id is the legacy (”, device)
// pair (Lite rbac.ts parseDeviceAccessEntry).
func ParseDeviceAccessEntry(entry string) DeviceAccessPair {
	entry = strings.TrimSpace(entry)
	if i := strings.Index(entry, "::"); i >= 0 {
		return DeviceAccessPair{ConnectionID: entry[:i], DeviceID: entry[i+2:]}
	}
	return DeviceAccessPair{ConnectionID: "", DeviceID: entry}
}

// NormalizeDeviceAccessEntries dedupes granted ids, keeping scoped
// keys intact (Lite parseDeviceAccessEntries).
func NormalizeDeviceAccessEntries(ids []string) []DeviceAccessPair {
	seen := map[string]bool{}
	var out []DeviceAccessPair
	for _, raw := range ids {
		pair := ParseDeviceAccessEntry(raw)
		if pair.DeviceID == "" {
			continue
		}
		key := pair.ScopedKey()
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, pair)
	}
	return out
}

// devicePairClause renders the grant filter shared by the pair-scoped
// counts (analytics, groups unread, assignable-agents): empty pairs =
// unrestricted (no clause); a scoped pair matches its exact
// (connection_id, device_id); a bare pair (empty connection) matches
// the device on ANY connection — the deviceGrantAllows semantics every
// assert surface uses (grant parity PR-D; the old tuple-IN clause read
// a bare grant as embedded-only, so a bare-granted remote device was
// assertable but invisible to the counts). Columns are unqualified:
// every caller queries one table (or a subquery over one).
func devicePairClause(pairs []DeviceAccessPair, args *[]any) string {
	if len(pairs) == 0 {
		return ""
	}
	conds := make([]string, 0, len(pairs))
	for _, pr := range pairs {
		if pr.ConnectionID == "" {
			conds = append(conds, "device_id = ?")
			*args = append(*args, pr.DeviceID)
		} else {
			conds = append(conds, "(connection_id = ? AND device_id = ?)")
			*args = append(*args, pr.ConnectionID, pr.DeviceID)
		}
	}
	return " AND (" + strings.Join(conds, " OR ") + ")"
}

// TenantOwnsDeviceGrant reports whether a device grant pair belongs
// to the tenant (S7: grants are validated before they are stored, so
// a cross-tenant or nonexistent id can never become live access if
// that id is later created inside the tenant). A bare pair (empty
// connection — the embedded form) matches the tenant's mapped
// devices (tenant_devices) or any of its cached connection devices
// (connection_devices, by canonical id, gateway id, or JID). A
// scoped pair must match that connection's cached devices for the
// tenant, or a mapped device paired with a gateway connection the
// tenant owns (the cache may not have been refreshed yet).
func (s *Store) TenantOwnsDeviceGrant(ctx context.Context, tenantID string, pair DeviceAccessPair) (bool, error) {
	var n int
	var err error
	if pair.ConnectionID == "" {
		err = s.db.QueryRowContext(ctx, `
SELECT
  (SELECT COUNT(*) FROM tenant_devices
    WHERE tenant_id = ? AND device_id = ?)
+ (SELECT COUNT(*) FROM connection_devices
    WHERE tenant_id = ? AND (device_id = ? OR gateway_device_id = ? OR jid = ?))`,
			tenantID, pair.DeviceID,
			tenantID, pair.DeviceID, pair.DeviceID, pair.DeviceID).Scan(&n)
	} else {
		err = s.db.QueryRowContext(ctx, `
SELECT
  (SELECT COUNT(*) FROM connection_devices
    WHERE tenant_id = ? AND connection_id = ?
      AND (device_id = ? OR gateway_device_id = ? OR jid = ?))
+ (SELECT COUNT(*) FROM tenant_devices td
    JOIN gowa_connections gc ON gc.tenant_id = td.tenant_id AND gc.id = ?
    WHERE td.tenant_id = ? AND td.device_id = ?)`,
			tenantID, pair.ConnectionID, pair.DeviceID, pair.DeviceID, pair.DeviceID,
			pair.ConnectionID, tenantID, pair.DeviceID).Scan(&n)
	}
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// SetUserDeviceAccess replaces a user's device allow-list (tenant
// scoped: the user must belong to the tenant, else ErrNotFound).
func (s *Store) SetUserDeviceAccess(ctx context.Context, tenantID string, userID int64, pairs []DeviceAccessPair) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		return setUserDeviceAccessTx(ctx, tx, tenantID, userID, pairs)
	})
}

// setUserDeviceAccessTx is SetUserDeviceAccess inside a caller's
// transaction, so the atomic user create/update (F-5) writes the
// user row, its grants, and any session revocation together or not
// at all. The tenant check runs on the transaction's own view, so a
// just-inserted user is visible to it.
func setUserDeviceAccessTx(ctx context.Context, tx querier, tenantID string, userID int64, pairs []DeviceAccessPair) error {
	var n int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM users WHERE id = ? AND tenant_id = ?", userID, tenantID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM user_device_access WHERE user_id = ?", userID); err != nil {
		return err
	}
	for _, p := range pairs {
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO user_device_access (connection_id, user_id, device_id, tenant_id)
VALUES (?, ?, ?, ?)`, p.ConnectionID, userID, p.DeviceID, tenantID); err != nil {
			return fmt.Errorf("lite store: set user device access: %w", err)
		}
	}
	return nil
}

// GetUserDeviceAccess returns a user's allow-list, in Lite's two
// shapes with Lite's two orderings (server/db/auth-users.ts):
// allowed_device_ids is bare ids ORDER BY device_id ASC; the scoped
// pairs are ORDER BY connection_id ASC, device_id ASC.
func (s *Store) GetUserDeviceAccess(ctx context.Context, userID int64) (ids, pairs []string, err error) {
	idRows, err := s.db.QueryContext(ctx, `
SELECT device_id FROM user_device_access
WHERE user_id = ? ORDER BY device_id ASC`, userID)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = idRows.Close() }()
	ids = []string{}
	seenIDs := map[string]bool{}
	for idRows.Next() {
		var deviceID string
		if err := idRows.Scan(&deviceID); err != nil {
			return nil, nil, err
		}
		if !seenIDs[deviceID] {
			seenIDs[deviceID] = true
			ids = append(ids, deviceID)
		}
	}
	if err := idRows.Err(); err != nil {
		return nil, nil, err
	}
	// Release the single store connection before the pairs query
	// (Rows.Close is safe to call twice; the deferred close is a
	// no-op after this one).
	_ = idRows.Close()
	pairRows, err := s.db.QueryContext(ctx, `
SELECT connection_id, device_id FROM user_device_access
WHERE user_id = ? ORDER BY connection_id ASC, device_id ASC`, userID)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = pairRows.Close() }()
	pairs = []string{}
	for pairRows.Next() {
		var p DeviceAccessPair
		if err := pairRows.Scan(&p.ConnectionID, &p.DeviceID); err != nil {
			return nil, nil, err
		}
		pairs = append(pairs, p.ScopedKey())
	}
	if err := pairRows.Err(); err != nil {
		return nil, nil, err
	}
	return ids, pairs, nil
}
