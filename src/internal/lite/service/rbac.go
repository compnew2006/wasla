package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"golang.org/x/crypto/bcrypt"
)

// RBAC (PR9): the permission model, the RequirePermission /
// RequireAnyPermission middleware, and the role service.
//
// Step-1 inventory (Lite server/middleware/auth.ts +
// server/rbac.ts @ 0814ff8):
//   - 10 resources, 31 permission keys (PERMISSION_GROUPS →
//     ALL_PERMISSION_KEYS). A permission is "resource:action".
//     chats:create (migration 030, owner order 2026-12-24) is the
//     32nd key and the first Go-side addition: starting a
//     conversation with a never-contacted chat, separate from
//     chats:write (replies in existing chats).
//   - requirePermission(resource, action): the caller must hold that
//     one key; requireAnyPermission(keys): the caller must hold any
//     listed key. Both answer 401 without a session, 403 FORBIDDEN
//     without the permission.
//   - hasPermissionKey in Lite short-circuits admin subjects; the Go
//     side does NOT (coordinator ruling R21): RequirePermission
//     checks the caller's role's permission set (role_permissions
//     rows, resolved at session validation in store.resolveRole),
//     never a hardcoded role-name list. The seeded admin role holds
//     all 32 keys in the DB (31 seeded + chats:create granted by
//     migration 030), so the outcome for admins is identical.
//   - R20: the platform super-admin does NOT bypass RequirePermission
//     on tenant routes — it is denied AT THE GATE (403). Its session
//     carries all keys (PR3), but passing the gate on those merits
//     would be implicit tenant permission; its authority stays the
//     /api/admin platform routes (fix round 1, I1, coordinator
//     ruling — the pre-R20 fail-closed outcomes do not constrain R20).
//   - requireDeviceParamAccess / requireInboxChatAccess (device- and
//     chat-scoped access) stay as they are — RequirePermission is an
//     additional gate, not a replacement (C3).

// ErrPrivilegeEscalation is returned when a caller tries to grant a
// role or permissions it does not hold itself (Lite:
// PRIVILEGE_ESCALATION_FORBIDDEN). The check is pure set-subset
// logic on permission keys — no role names (R21).
var ErrPrivilegeEscalation = errors.New("lite service: caller cannot grant permissions it does not hold")

// ErrBlastPermissionNotDelegable: blast:* keys no longer exist
// (migration 023). Blast is platform super-admin only — no tenant
// role, not even the tenant system admin, may hold a blast key, and
// there is no delegation. Naming a blast key in a role payload is
// refused with this error (checked before unknown-key validation
// so the refusal stays explicit).
var ErrBlastPermissionNotDelegable = errors.New("lite service: blast is platform super-admin only; blast permissions cannot be delegated to any tenant role")

// isBlastPermissionKey reports whether key is a (removed) blast:* key.
func isBlastPermissionKey(key string) bool {
	return strings.HasPrefix(key, "blast:")
}

// assertNoBlastKeys refuses a role permission list carrying any
// blast key (create + update).
func assertNoBlastKeys(permissions []string) error {
	for _, key := range permissions {
		if isBlastPermissionKey(strings.TrimSpace(key)) {
			return ErrBlastPermissionNotDelegable
		}
	}
	return nil
}

// ErrCannotDeleteSelf is returned when a user deletes its own account
// (Lite: CANNOT_DELETE_SELF).
var ErrCannotDeleteSelf = errors.New("lite service: cannot delete your own account")

// ErrLastAdminProtected is returned when the last active admin of a
// tenant would be demoted, deactivated, or deleted (Lite:
// LAST_ADMIN_PROTECTED).
var ErrLastAdminProtected = errors.New("lite service: cannot remove the last active admin")

// Role data errors, aliased from the store (same values, so errors.Is
// works against either package).
var (
	ErrSystemRoleProtected = store.ErrSystemRoleProtected
	ErrRoleNameTaken       = store.ErrRoleNameTaken
	ErrRoleInUse           = store.ErrRoleInUse
	ErrInvalidRole         = store.ErrInvalidRole
	ErrUsernameTaken       = store.ErrUsernameTaken
)

// HasPermission reports whether a session user holds a permission key.
// A nil session user holds nothing.
func HasPermission(su *store.SessionUser, key string) bool {
	if su == nil {
		return false
	}
	for _, k := range su.Permissions {
		if k == key {
			return true
		}
	}
	return false
}

// HasAnyPermission reports whether a session user holds any of the
// given permission keys.
func HasAnyPermission(su *store.SessionUser, keys ...string) bool {
	for _, key := range keys {
		if HasPermission(su, key) {
			return true
		}
	}
	return false
}

// holdsAllPermissions reports whether a permission set is exactly
// ALL_PERMISSION_KEYS (32, incl. chats:create). This is the R21 set-based form of
// Lite's "is admin" test: no role names are consulted — a role (or a
// session user) holding every key is admin-equivalent, whatever its
// slug is.
func holdsAllPermissions(perms []string) bool {
	if len(perms) != len(store.AllPermissionKeys) {
		return false
	}
	set := make(map[string]bool, len(perms))
	for _, k := range perms {
		set[k] = true
	}
	for _, k := range store.AllPermissionKeys {
		if !set[k] {
			return false
		}
	}
	return true
}

// RequirePermission is the Fiber middleware for a single permission
// (Lite requirePermission): the session user (stored by RequireAuth)
// must hold "resource:action". No session user → 401; missing
// permission → 403 FORBIDDEN.
func RequirePermission(resource, action string) fiber.Handler {
	key := resource + ":" + action
	return func(c fiber.Ctx) error {
		su := SessionUserFromLocals(c)
		if su == nil {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"code": "UNAUTHORIZED", "message": "authentication required",
			})
		}
		// R20 (fix round 1, I1): the platform super-admin is denied
		// at the gate — its session carries all 32 keys, but passing
		// the gate on those merits would be implicit tenant
		// permission. Its authority is /api/admin only.
		if su.IsSuperAdmin || isBlastPermissionKey(key) || !HasPermission(su, key) {
			return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
				"code": "FORBIDDEN", "message": "you do not have permission to perform this action",
			})
		}
		return c.Next()
	}
}

// RequireAnyPermission is the Fiber middleware for an any-of
// permission check (Lite requireAnyPermission): the session user must
// hold at least one of the given keys.
func RequireAnyPermission(keys ...string) fiber.Handler {
	return func(c fiber.Ctx) error {
		su := SessionUserFromLocals(c)
		if su == nil {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"code": "UNAUTHORIZED", "message": "authentication required",
			})
		}
		// R20 (fix round 1, I1): the platform super-admin is denied
		// at the gate, as in RequirePermission.
		blastOnly := len(keys) > 0
		for _, k := range keys {
			if !isBlastPermissionKey(k) {
				blastOnly = false
			}
		}
		if su.IsSuperAdmin || blastOnly || !HasAnyPermission(su, keys...) {
			return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
				"code": "FORBIDDEN", "message": "you do not have permission to access this resource",
			})
		}
		return c.Next()
	}
}

// --- Permission catalog (Lite PERMISSION_GROUPS, verbatim order) ---

// PermissionDefinition is one permission key (Lite PermissionDefinition).
type PermissionDefinition struct {
	Key      string `json:"key"`
	Resource string `json:"resource"`
	Action   string `json:"action"`
}

// PermissionGroup is one resource's permission list (Lite
// PermissionGroupDefinition).
type PermissionGroup struct {
	Resource    string                 `json:"resource"`
	Permissions []PermissionDefinition `json:"permissions"`
}

// permissionGroups is Lite's PERMISSION_GROUPS (server/rbac.ts);
// the flat key order stays AllPermissionKeys order.
var permissionGroups = []PermissionGroup{
	{Resource: "chats", Permissions: []PermissionDefinition{
		{Key: "chats:read", Resource: "chats", Action: "read"},
		{Key: "chats:write", Resource: "chats", Action: "write"},
		{Key: "chats:create", Resource: "chats", Action: "create"},
		{Key: "chats:revoke", Resource: "chats", Action: "revoke"},
		{Key: "chats:revoke_own", Resource: "chats", Action: "revoke_own"},
		{Key: "chats:view_all", Resource: "chats", Action: "view_all"},
		{Key: "chats:assign", Resource: "chats", Action: "assign"},
		{Key: "chats:close", Resource: "chats", Action: "close"},
	}},
	{Resource: "notes", Permissions: []PermissionDefinition{
		{Key: "notes:read", Resource: "notes", Action: "read"},
		{Key: "notes:write", Resource: "notes", Action: "write"},
		{Key: "notes:delete", Resource: "notes", Action: "delete"},
	}},
	{Resource: "schedules", Permissions: []PermissionDefinition{
		{Key: "schedules:read", Resource: "schedules", Action: "read"},
		{Key: "schedules:write", Resource: "schedules", Action: "write"},
		{Key: "schedules:manage", Resource: "schedules", Action: "manage"},
	}},
	{Resource: "groups", Permissions: []PermissionDefinition{
		{Key: "groups:read", Resource: "groups", Action: "read"},
		{Key: "groups:write", Resource: "groups", Action: "write"},
		{Key: "groups:manage", Resource: "groups", Action: "manage"},
	}},
	{Resource: "accounts", Permissions: []PermissionDefinition{
		{Key: "accounts:read", Resource: "accounts", Action: "read"},
		{Key: "accounts:write", Resource: "accounts", Action: "write"},
		{Key: "accounts:assign", Resource: "accounts", Action: "assign"},
		{Key: "accounts:privacy", Resource: "accounts", Action: "privacy"},
	}},
	{Resource: "misc", Permissions: []PermissionDefinition{
		{Key: "misc:status.read", Resource: "misc", Action: "status.read"},
		{Key: "misc:channels.manage", Resource: "misc", Action: "channels.manage"},
		{Key: "misc:calls.reject", Resource: "misc", Action: "calls.reject"},
	}},
	{Resource: "users", Permissions: []PermissionDefinition{
		{Key: "users:read", Resource: "users", Action: "read"},
		{Key: "users:write", Resource: "users", Action: "write"},
		{Key: "users:delete", Resource: "users", Action: "delete"},
	}},
	{Resource: "roles", Permissions: []PermissionDefinition{
		{Key: "roles:read", Resource: "roles", Action: "read"},
		{Key: "roles:write", Resource: "roles", Action: "write"},
		{Key: "roles:delete", Resource: "roles", Action: "delete"},
	}},
	{Resource: "settings", Permissions: []PermissionDefinition{
		{Key: "settings:read", Resource: "settings", Action: "read"},
		{Key: "settings:write", Resource: "settings", Action: "write"},
	}},
	{Resource: "analytics", Permissions: []PermissionDefinition{
		{Key: "analytics:read", Resource: "analytics", Action: "read"},
	}},
	// No blast group: Blast is platform super-admin only
	// (migration 023); no tenant permission key exists for it.
}

// PermissionGroups returns Lite's PERMISSION_GROUPS (GET /api/permissions).
func PermissionGroups() []PermissionGroup {
	return permissionGroups
}

// InvalidPermissionError is returned when a permission key is unknown
// (Lite: INVALID_PERMISSION).
type InvalidPermissionError struct {
	Key string
}

func (e *InvalidPermissionError) Error() string {
	return fmt.Sprintf("lite service: unknown permission: %s", e.Key)
}

// NormalizePermissions validates a permission list the way Lite's
// normalizePermissionsInput does: every key must be known, at least
// one key is required; duplicates are dropped and the result follows
// ALL_PERMISSION_KEYS order.
func NormalizePermissions(keys []string) ([]string, error) {
	known := make(map[string]bool, len(store.AllPermissionKeys))
	for _, k := range store.AllPermissionKeys {
		known[k] = true
	}
	seen := make(map[string]bool)
	for _, raw := range keys {
		key := strings.TrimSpace(raw)
		if !known[key] {
			return nil, &InvalidPermissionError{Key: key}
		}
		seen[key] = true
	}
	if len(seen) == 0 {
		return nil, &ValidationError{Msg: "at least one permission is required for the role"}
	}
	out := make([]string, 0, len(seen))
	for _, key := range store.AllPermissionKeys {
		if seen[key] {
			out = append(out, key)
		}
	}
	return out, nil
}

// --- Role service ---

// RoleService owns role CRUD (Lite server/routes/roles.ts +
// server/db/auth-roles.ts). Roles are tenant-scoped from migration
// 008: a tenant sees the shared system roles plus its own custom
// roles; the super-admin sees the system roles only and cannot create
// roles (it owns no tenant).
type RoleService struct {
	st *store.Store
}

// NewRoleService builds a RoleService over a Lite store.
func NewRoleService(st *store.Store) *RoleService { return &RoleService{st: st} }

// RoleInput is a role create body (Lite createRoleBodySchema).
type RoleInput struct {
	Name        string
	Description string
	Permissions []string
	IsDefault   bool
}

// RolePatch is a role update body (Lite updateRoleBodySchema).
type RolePatch struct {
	Name        *string
	Description *string
	Permissions *[]string
	IsDefault   *bool
}

// ListRoles returns the roles visible to the caller: the shared system
// roles plus the caller's tenant's custom roles. The super-admin gets
// the system roles only.
func (s *RoleService) ListRoles(ctx context.Context) ([]*store.RoleRecord, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if isSuper {
		return s.st.ListSystemRoles(ctx)
	}
	return s.st.ListRoles(ctx, tenantID)
}

// CreateRole creates a custom role owned by the caller's tenant. The
// permission list must be a subset of the caller's own permissions
// (Lite's non-admin escalation guard, as pure set logic — R21).
func (s *RoleService) CreateRole(ctx context.Context, caller *store.SessionUser, input RoleInput) (*store.RoleRecord, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if isSuper {
		return nil, &ValidationError{Msg: "the platform super-admin owns no roles; manage them as a tenant admin"}
	}
	name := strings.TrimSpace(input.Name)
	if len(name) < 2 || len(name) > 60 {
		return nil, &ValidationError{Msg: "role name must be between 2 and 60 characters"}
	}
	if len(strings.TrimSpace(input.Description)) > 250 {
		return nil, &ValidationError{Msg: "role description must not exceed 250 characters"}
	}
	if err := assertNoBlastKeys(input.Permissions); err != nil {
		return nil, err
	}
	normalized, err := NormalizePermissions(input.Permissions)
	if err != nil {
		return nil, err
	}
	if err := s.assertMayGrant(caller, normalized); err != nil {
		return nil, err
	}
	slug, err := s.st.GenerateCustomRoleSlug(ctx, name)
	if err != nil {
		return nil, err
	}
	return s.st.CreateRole(ctx, tenantID, name, strings.TrimSpace(input.Description), slug, normalized, input.IsDefault)
}

// UpdateRole applies a partial update to a role visible to the
// caller's tenant. System roles are protected; a new permission list
// must be a subset of the caller's own permissions. A permission-set
// change revokes the holders' sessions (audit L-33, in the store
// transaction) so open WS sockets cannot keep a stale connect-time
// permission view; name-only edits revoke nothing.
func (s *RoleService) UpdateRole(ctx context.Context, caller *store.SessionUser, id int64, patch RolePatch) (*store.RoleRecord, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if isSuper {
		return nil, store.ErrNotFound
	}
	if patch.Name != nil {
		name := strings.TrimSpace(*patch.Name)
		if len(name) < 2 || len(name) > 60 {
			return nil, &ValidationError{Msg: "role name must be between 2 and 60 characters"}
		}
	}
	if patch.Description != nil && len(strings.TrimSpace(*patch.Description)) > 250 {
		return nil, &ValidationError{Msg: "role description must not exceed 250 characters"}
	}
	if err := s.assertMayManageRole(ctx, caller, tenantID, id); err != nil {
		return nil, err
	}
	storePatch := store.RoleUpdate{Name: patch.Name, Description: patch.Description, IsDefault: patch.IsDefault}
	if patch.Permissions != nil {
		if err := assertNoBlastKeys(*patch.Permissions); err != nil {
			return nil, err
		}
		normalized, err := NormalizePermissions(*patch.Permissions)
		if err != nil {
			return nil, err
		}
		if err := s.assertMayGrant(caller, normalized); err != nil {
			return nil, err
		}
		storePatch.Permissions = &normalized
	}
	return s.st.UpdateRole(ctx, tenantID, id, storePatch)
}

// DeleteRole deletes a custom role visible to the caller's tenant.
// System roles are protected; roles assigned to users are refused.
func (s *RoleService) DeleteRole(ctx context.Context, caller *store.SessionUser, id int64) error {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return err
	}
	if isSuper {
		return store.ErrNotFound
	}
	if err := s.assertMayManageRole(ctx, caller, tenantID, id); err != nil {
		return err
	}
	deleted, err := s.st.DeleteRole(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if !deleted {
		return store.ErrNotFound
	}
	return nil
}

// assertMayManageRole refuses editing/deleting a custom role whose
// CURRENT permissions exceed the caller's (F-19): assertMayGrant
// only bounded the new list, so a delegated roles:write caller
// could strip, rename, re-default or delete a stronger role.
// System roles keep the store's SYSTEM_ROLE_PROTECTED answer; a
// foreign/unknown id stays ErrNotFound (404, cross-tenant safe).
func (s *RoleService) assertMayManageRole(ctx context.Context, caller *store.SessionUser, tenantID string, id int64) error {
	roles, err := s.st.ListRoles(ctx, tenantID)
	if err != nil {
		return err
	}
	for _, role := range roles {
		if role.ID != id {
			continue
		}
		if role.IsSystem {
			return nil
		}
		return s.assertMayGrant(caller, role.Permissions)
	}
	return store.ErrNotFound
}

// assertMayGrant refuses when the caller would grant permissions it
// does not hold (Lite's privilege-escalation guard, without role
// names: a caller holding every key — e.g. a tenant admin — passes
// for any list).
func (s *RoleService) assertMayGrant(caller *store.SessionUser, permissions []string) error {
	if caller == nil {
		return ErrPrivilegeEscalation
	}
	for _, key := range permissions {
		if !HasPermission(caller, key) {
			return ErrPrivilegeEscalation
		}
	}
	return nil
}

// hashPassword hashes a user password with bcrypt (Lite
// db/crypto.ts hashPasswordAsync).
func hashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), BcryptCost)
	if err != nil {
		return "", fmt.Errorf("lite service: hash password: %w", err)
	}
	return string(hash), nil
}
