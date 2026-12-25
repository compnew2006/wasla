package service

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// User service (PR9): tenant user CRUD — Lite server/routes/auth.ts +
// server/services/auth-users-handlers.ts (ratings routes are EXCLUDED;
// they belong to PR12). Gates (users:read / users:write /
// users:delete) are applied by the route middleware; this service
// enforces the remaining Lite rules: validation, plan quota,
// tenancy, last-admin protection, privilege-escalation on role
// assignment (the target role's permission set must be a subset of
// the caller's own — R21 set form, fix round 1 C1), the self-delete
// guard, and session revocation on password / role / device /
// deactivation change (Lite Task 1.1/S4).

// UserService owns tenant user CRUD.
type UserService struct {
	st      *store.Store
	tenants *TenantService
}

// NewUserService builds a UserService over a Lite store and the
// tenant service (for plan quota).
func NewUserService(st *store.Store, tenants *TenantService) *UserService {
	return &UserService{st: st, tenants: tenants}
}

// UserCreateInput is a user create body (Lite createUserBodySchema).
type UserCreateInput struct {
	Username         string
	DisplayName      string
	Password         string
	Role             *string  // legacy "admin" | "agent", when RoleID is unset
	RoleID           *int64   // preferred
	AllowedDeviceIDs []string // granted device ids (scoped "conn::dev" or bare)
}

// UserUpdateInput is a user update body (Lite updateUserBodySchema).
type UserUpdateInput struct {
	DisplayName      *string
	Role             *string
	RoleID           *int64
	AllowedDeviceIDs *[]string
	IsActive         *bool
	Password         *string
}

var (
	// usernameRegexp is Lite's username rule: 3–32 chars, letters,
	// digits, "." "_" "-".
	usernameRegexp = regexp.MustCompile(`^[a-zA-Z0-9._-]{3,32}$`)
)

// ListUsers returns the caller's tenant users. The super-admin owns
// no tenant: an empty list (R20 fail-closed, as in PR4–PR8).
func (s *UserService) ListUsers(ctx context.Context) ([]*store.SessionUser, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if isSuper {
		return []*store.SessionUser{}, nil
	}
	users, err := s.st.ListUsersByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]*store.SessionUser, 0, len(users))
	for _, u := range users {
		su, err := s.st.SessionUserForUser(ctx, u)
		if err != nil {
			return nil, err
		}
		out = append(out, su)
	}
	return out, nil
}

// CreateUser creates a tenant user. Validation errors are
// ValidationError (400); a duplicate username is ErrUsernameTaken
// (409); the plan quota is 409 QUOTA_EXCEEDED; an unknown role is
// store.ErrNotFound (404, foreign ids indistinguishable); a role
// the caller may not grant is
// ErrPrivilegeEscalation (403).
func (s *UserService) CreateUser(ctx context.Context, caller *store.SessionUser, input UserCreateInput) (*store.SessionUser, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if isSuper {
		return nil, &ValidationError{Msg: "the platform super-admin cannot create tenant users"}
	}
	if err := validateUserCreate(input); err != nil {
		return nil, err
	}
	role, err := s.resolveRoleForUser(ctx, caller, input.RoleID, input.Role)
	if err != nil {
		return nil, err
	}
	// Advisory fast-fail before the bcrypt hash: a tenant already
	// at max_users refuses without paying the hash cost. This is
	// NOT the enforcement — concurrent creates each pass it while
	// hashing; the store re-decides inside the insert's BEGIN
	// IMMEDIATE transaction (CreateUserWithDeviceAccess), and no
	// transaction is held across bcrypt.
	if err := s.tenants.CheckUserQuota(ctx, tenantID); err != nil {
		return nil, err
	}
	hash, err := hashPassword(input.Password)
	if err != nil {
		return nil, err
	}
	legacy := "agent"
	if role.Slug == "admin" {
		legacy = "admin"
	}
	// Device grants are permission-checked BEFORE the user is created,
	// so a refused grant leaves no stray user behind. The check runs
	// even for an absent/empty list (fix round 1, C2): a
	// device-restricted granter granting nothing would mint an
	// unrestricted user, so Lite 403s that case
	// (auth-users-handlers.ts:168-173).
	pairs, err := s.checkDeviceGrant(ctx, tenantID, caller, input.AllowedDeviceIDs)
	if err != nil {
		return nil, err
	}
	user := &store.User{
		TenantID:     &tenantID,
		Username:     strings.TrimSpace(input.Username),
		DisplayName:  strings.TrimSpace(input.DisplayName),
		Role:         legacy,
		RoleID:       &role.ID,
		PasswordHash: hash,
		IsActive:     true,
	}
	// User row + device grant in one transaction (F-5): a grant
	// write failure must not leave a created user behind holding
	// the empty (unrestricted) grant.
	created, err := s.st.CreateUserWithDeviceAccess(ctx, user, pairs)
	if err != nil {
		return nil, mapQuotaErr(err)
	}
	return s.st.SessionUserForUser(ctx, created)
}

// UpdateUser applies a partial update to a tenant user (by id; a
// cross-tenant id is ErrNotFound → 404). Password, role, device, or
// deactivation changes revoke ALL of the target's sessions. Demoting
// or deactivating the last active admin is refused
// (ErrLastAdminProtected, 400); assigning a role the caller may not
// grant is ErrPrivilegeEscalation (403).
func (s *UserService) UpdateUser(ctx context.Context, caller *store.SessionUser, id int64, input UserUpdateInput) (*store.SessionUser, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if isSuper {
		return nil, store.ErrNotFound
	}
	current, err := s.st.GetUserByIDScoped(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if err := s.assertMayModifyTarget(ctx, caller, current); err != nil {
		return nil, err
	}
	if err := validateUserUpdate(input); err != nil {
		return nil, err
	}
	// A device grant is permission-checked BEFORE the update, so a
	// refused grant leaves no partial update behind.
	var pairs []store.DeviceAccessPair
	if input.AllowedDeviceIDs != nil {
		pairs, err = s.checkDeviceGrant(ctx, tenantID, caller, *input.AllowedDeviceIDs)
		if err != nil {
			return nil, err
		}
	}
	next := *current
	changedRole, changedDevices, changedPassword, changedActive := false, false, false, false
	if input.DisplayName != nil {
		next.DisplayName = strings.TrimSpace(*input.DisplayName)
	}
	if input.RoleID != nil || input.Role != nil {
		role, err := s.resolveRoleForUser(ctx, caller, input.RoleID, input.Role)
		if err != nil {
			return nil, err
		}
		if current.RoleID == nil || *current.RoleID != role.ID {
			changedRole = true
		}
		next.RoleID = &role.ID
		next.Role = "agent"
		if role.Slug == "admin" {
			next.Role = "admin"
		}
	}
	if input.Password != nil {
		hash, err := hashPassword(*input.Password)
		if err != nil {
			return nil, err
		}
		next.PasswordHash = hash
		changedPassword = true
	}
	if input.IsActive != nil {
		if current.IsActive && !*input.IsActive {
			changedActive = true
		}
		next.IsActive = *input.IsActive
	}
	if changedRole || changedActive {
		if err := s.guardLastAdmin(ctx, tenantID, current, &next); err != nil {
			return nil, err
		}
	}
	changedDevices = input.AllowedDeviceIDs != nil
	// User row + grant replacement + session revocation in one
	// transaction (F-5): any step failing rolls the whole edit
	// back — a password/role/device/deactivation change can never
	// land while the target's old sessions stay live, and a failed
	// revocation can never leave a half-applied edit behind.
	updated, err := s.st.UpdateUserAtomic(ctx, tenantID, id, store.UserUpdateAtomic{
		User:           &next,
		Pairs:          pairs,
		ReplaceGrants:  changedDevices,
		RevokeSessions: changedRole || changedPassword || changedDevices || changedActive,
	})
	if err != nil {
		return nil, mapQuotaErr(err)
	}
	return s.st.SessionUserForUser(ctx, updated)
}

// DeleteUser deletes a tenant user (by id; cross-tenant → 404).
// Modifying/deleting an admin-equivalent user without holding all
// permissions is refused (ErrPrivilegeEscalation, 403). Deleting
// yourself is refused (ErrCannotDeleteSelf, 400); deleting the last
// active admin is refused (ErrLastAdminProtected, 400) — when both
// apply (deleting yourself as the sole admin) the returned error
// wraps both, so callers can match either. The target's sessions
// cascade away with the user row.
func (s *UserService) DeleteUser(ctx context.Context, caller *store.SessionUser, id int64) error {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return err
	}
	if isSuper {
		return store.ErrNotFound
	}
	target, err := s.st.GetUserByIDScoped(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if err := s.assertMayModifyTarget(ctx, caller, target); err != nil {
		return err
	}
	var errs []error
	if caller != nil && caller.User != nil && caller.User.ID == id {
		errs = append(errs, ErrCannotDeleteSelf)
	}
	if err := s.guardLastAdmin(ctx, tenantID, target, nil); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	deleted, err := s.st.DeleteUser(ctx, tenantID, id)
	if err != nil {
		return mapQuotaErr(err)
	}
	if !deleted {
		return store.ErrNotFound
	}
	return nil
}

// guardLastAdmin refuses when the change would leave the tenant with
// no active admin: next == nil means "delete target" (the check runs
// only when the target is active); next != nil means "update target
// to next" (the check runs only when the target is currently active
// and next would no longer be an active admin). Non-admin targets
// always pass.
//
// Advisory fast-fail only (it also lets DeleteUser report the
// self-delete and last-admin refusals together): the authoritative
// guard re-decides inside the write's BEGIN IMMEDIATE transaction
// in the store, so concurrent removals of the last two admins
// admit exactly one.
func (s *UserService) guardLastAdmin(ctx context.Context, tenantID string, current, next *store.User) error {
	if !current.IsActive {
		return nil
	}
	currentAdmin, err := s.isAdmin(ctx, current)
	if err != nil {
		return err
	}
	if !currentAdmin {
		return nil
	}
	if next != nil && next.IsActive {
		nextAdmin, err := s.isAdmin(ctx, next)
		if err != nil {
			return err
		}
		if nextAdmin {
			return nil // still an active admin: fine
		}
	}
	// Otherwise: deactivation, demotion, or deletion of an active
	// admin — refuse when it would leave no active admin.
	n, err := s.st.CountActiveAdmins(ctx, tenantID)
	if err != nil {
		return err
	}
	if n <= 1 {
		return ErrLastAdminProtected
	}
	return nil
}

// isAdmin reports whether a user row resolves to the admin system
// role — read from its role row, never from a hardcoded name alone
// (R21): the role's slug comes from the DB.
func (s *UserService) isAdmin(ctx context.Context, user *store.User) (bool, error) {
	if user.RoleID == nil {
		return user.Role == "admin", nil
	}
	role, err := s.st.GetRoleByID(ctx, *user.RoleID)
	if err != nil {
		return false, err
	}
	return role.Slug == "admin", nil
}

// resolveRoleForUser resolves the role for a create/update: an
// explicit role_id wins (unknown or another tenant's →
// store.ErrNotFound, 404 — indistinguishable, so the answer never
// confirms a foreign role exists); else the legacy
// role enum (admin/agent); else the tenant default role. Assigning a
// role whose permission set is not a subset of the caller's own is
// refused (Lite's non-admin escalation guard — fix round 1, C1).
func (s *UserService) resolveRoleForUser(ctx context.Context, caller *store.SessionUser, roleID *int64, legacyRole *string) (*store.Role, error) {
	if roleID != nil {
		role, err := s.st.GetRoleByID(ctx, *roleID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, store.ErrNotFound
			}
			return nil, err
		}
		if err := s.assertMayAssignRole(ctx, caller, role); err != nil {
			return nil, err
		}
		return role, nil
	}
	if legacyRole != nil {
		slug := strings.ToLower(strings.TrimSpace(*legacyRole))
		if slug != "admin" && slug != "agent" {
			return nil, ErrInvalidRole
		}
		role, err := s.st.GetRoleBySlug(ctx, slug)
		if err != nil {
			return nil, err
		}
		if err := s.assertMayAssignRole(ctx, caller, role); err != nil {
			return nil, err
		}
		return role, nil
	}
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	role, err := s.st.GetDefaultRole(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if err := s.assertMayAssignRole(ctx, caller, role); err != nil {
		return nil, err
	}
	return role, nil
}

// assertMayAssignRole refuses when the caller would assign a role
// whose permission set is not a subset of the caller's own — Lite's
// user-handler rule (auth-users-handlers.ts:148-154, 233-254): a
// non-admin caller is refused when the target role is the admin role
// OR holds any key the caller lacks. The admin-equivalence refusal
// is the special case of the subset rule (the admin role holds all
// 32 keys — R21 set form). The subset rule (not admin-equivalence
// alone) is what stops a 2-key caller minting a manager (fix round
// 1, C1). Custom roles are tenant-scoped: a role owned by another
// tenant does not resolve here at all (store.ErrNotFound — the same
// 404 as a role id that never existed).
func (s *UserService) assertMayAssignRole(ctx context.Context, caller *store.SessionUser, role *store.Role) error {
	if caller == nil {
		return ErrPrivilegeEscalation
	}
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return err
	}
	if !isSuper && role.TenantID != nil && *role.TenantID != tenantID {
		return store.ErrNotFound
	}
	perms, err := s.st.GetRolePermissions(ctx, role.ID)
	if err != nil {
		return err
	}
	for _, key := range perms {
		if !HasPermission(caller, key) {
			return ErrPrivilegeEscalation
		}
	}
	return nil
}

// assertMayModifyTarget refuses when the caller would modify or delete
// an admin-equivalent user (holding all 32 keys) without holding all
// keys itself — the R21 set-based form of Lite's "non-admin cannot
// modify or delete an admin user".
func (s *UserService) assertMayModifyTarget(ctx context.Context, caller *store.SessionUser, target *store.User) error {
	if caller == nil {
		return ErrPrivilegeEscalation
	}
	if holdsAllPermissions(caller.Permissions) {
		return nil
	}
	perms, err := s.targetPermissions(ctx, target)
	if err != nil {
		return err
	}
	if holdsAllPermissions(perms) {
		return ErrPrivilegeEscalation
	}
	return nil
}

// targetPermissions resolves a user row's effective permission keys
// from its role row (legacy rows without role_id resolve through the
// legacy role column's system role, as store.resolveRole does).
func (s *UserService) targetPermissions(ctx context.Context, target *store.User) ([]string, error) {
	if target.RoleID == nil {
		slug := target.Role
		if slug != "admin" {
			slug = "agent"
		}
		role, err := s.st.GetRoleBySlug(ctx, slug)
		if err != nil {
			return nil, err
		}
		return s.st.GetRolePermissions(ctx, role.ID)
	}
	return s.st.GetRolePermissions(ctx, *target.RoleID)
}

// checkDeviceGrant validates a device grant against the caller's
// permissions and the tenant's own devices (no DB write — the
// caller writes the returned pairs after its own row is written).
// Every granted pair must belong to the tenant (S7): a cross-tenant
// or nonexistent id is a ValidationError (400) for every caller,
// admin-equivalent included — a stored stale grant would silently
// become live access if that id were later created inside the
// tenant. An admin-equivalent caller (all 32 keys) may otherwise
// grant any of the tenant's ids, bare included. Otherwise (Lite
// assertUserDeviceAccess / nonAdminDeviceGrantError,
// auth-users-handlers.ts:51-71, 140-173, 274-296):
//   - granting nothing is refused ONLY when the granter itself is
//     device-restricted (its allow-list is non-empty) — granting
//     nothing would mint an unrestricted user (fix round 1, C2);
//     an unrestricted granter may grant nothing, and may clear a
//     user's list via PATCH (fix round 1, M2);
//   - a non-empty grant requires accounts:assign, scoped ids
//     (connection::device) only, and each pair already held by the
//     granter.
//
// All failures are ErrForbidden — the grant is a permission check,
// not a privilege-escalation check.
func (s *UserService) checkDeviceGrant(ctx context.Context, tenantID string, caller *store.SessionUser, ids []string) ([]store.DeviceAccessPair, error) {
	if caller == nil {
		return nil, ErrForbidden
	}
	pairs := store.NormalizeDeviceAccessEntries(ids)
	if !holdsAllPermissions(caller.Permissions) {
		if len(pairs) == 0 {
			if len(caller.AllowedDeviceIDs) > 0 {
				return nil, ErrForbidden
			}
			return pairs, nil
		}
		if !HasPermission(caller, "accounts:assign") {
			return nil, ErrForbidden
		}
		for _, p := range pairs {
			if p.ConnectionID == "" {
				return nil, ErrForbidden
			}
			held := false
			for _, heldKey := range caller.AllowedDevicePairs {
				if heldKey == p.ScopedKey() {
					held = true
					break
				}
			}
			if !held {
				return nil, ErrForbidden
			}
		}
	}
	// Ownership (S7): every pair must be one of the tenant's own
	// devices. The message names only the caller-supplied id and
	// does not distinguish cross-tenant from nonexistent.
	for _, p := range pairs {
		owned, err := s.st.TenantOwnsDeviceGrant(ctx, tenantID, p)
		if err != nil {
			return nil, err
		}
		if !owned {
			return nil, &ValidationError{Msg: "allowed_device_ids contains a device that does not belong to your tenant: " + p.ScopedKey()}
		}
	}
	return pairs, nil
}

// validateUserCreate checks a create body (Lite createUserBodySchema).
func validateUserCreate(input UserCreateInput) error {
	if !usernameRegexp.MatchString(input.Username) {
		return &ValidationError{Msg: "username must be 3-32 characters and contain only letters, digits, '.', '_' or '-'"}
	}
	if len(strings.TrimSpace(input.DisplayName)) < 2 {
		return &ValidationError{Msg: "display name must be at least 2 characters"}
	}
	if len(input.Password) < 8 {
		return &ValidationError{Msg: "password must be at least 8 characters"}
	}
	if input.RoleID != nil && *input.RoleID <= 0 {
		return &ValidationError{Msg: "role_id must be a positive integer"}
	}
	return nil
}

// validateUserUpdate checks an update body (Lite updateUserBodySchema):
// at least one field, each present field valid.
func validateUserUpdate(input UserUpdateInput) error {
	if input.DisplayName == nil && input.Role == nil && input.RoleID == nil &&
		input.AllowedDeviceIDs == nil && input.IsActive == nil && input.Password == nil {
		return &ValidationError{Msg: "at least one field must be provided"}
	}
	if input.DisplayName != nil && len(strings.TrimSpace(*input.DisplayName)) < 2 {
		return &ValidationError{Msg: "display name must be at least 2 characters"}
	}
	if input.Password != nil && len(*input.Password) < 8 {
		return &ValidationError{Msg: "password must be at least 8 characters"}
	}
	if input.RoleID != nil && *input.RoleID <= 0 {
		return &ValidationError{Msg: "role_id must be a positive integer"}
	}
	return nil
}
