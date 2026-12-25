package service_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// PR9 (RBAC) service tests: RequirePermission / RequireAnyPermission
// middleware, the permission catalog, NormalizePermissions, the seeded
// role sets (verified against Lite server/rbac.ts), and the role
// service. The permission model is inventoried from Lite
// server/middleware/auth.ts (requirePermission / requireAnyPermission)
// + server/rbac.ts (PERMISSION_GROUPS, SYSTEM_ROLE_DEFINITIONS):
// 10 resources, 33 keys (Lite 31 + chats:create migration 030 + accounts:privacy migration 031;
// Blast is super-admin only
// and holds no catalog keys). A single permission is one key; an
// any-permission check passes when the caller holds any listed key.

// mustAgentUser creates a tenant user with the agent role and returns
// its resolved session user (11 permissions, no users:*/roles:*).
func mustAgentUser(t *testing.T, st *store.Store, tenantID string, username string) *store.SessionUser {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.MinCost)
	require.NoError(t, err)
	u, err := st.CreateUser(context.Background(), &store.User{
		TenantID: &tenantID, Username: username, DisplayName: username,
		Role: "agent", PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	su, err := st.SessionUserForUser(context.Background(), u)
	require.NoError(t, err)
	return su
}

// mustSessionUser resolves a stored user to its session view.
func mustSessionUser(t *testing.T, st *store.Store, u *store.User) *store.SessionUser {
	t.Helper()
	su, err := st.SessionUserForUser(context.Background(), u)
	require.NoError(t, err)
	return su
}

// mustUserWithRole creates a tenant user assigned to an explicit role
// row (custom roles included).
func mustUserWithRole(t *testing.T, st *store.Store, tenantID, username string, roleID int64) *store.User {
	t.Helper()
	role, err := st.GetRoleByID(context.Background(), roleID)
	require.NoError(t, err)
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.MinCost)
	require.NoError(t, err)
	legacy := "agent"
	if role.Slug == "admin" {
		legacy = "admin"
	}
	u, err := st.CreateUser(context.Background(), &store.User{
		TenantID: &tenantID, Username: username, DisplayName: username,
		Role: legacy, RoleID: &roleID, PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	return u
}

// rbacTestApp builds a minimal app whose one route is guarded by the
// given middleware. su is nil for the unauthenticated case.
func rbacTestApp(su *store.SessionUser, guard fiber.Handler) *fiber.App {
	app := fiber.New()
	app.Get("/guarded", func(c fiber.Ctx) error {
		if su != nil {
			c.Locals("lite_user", su)
		}
		return c.Next()
	}, guard, func(c fiber.Ctx) error {
		return c.SendString("ok")
	})
	return app
}

func TestRequirePermissionMiddleware(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, admin := mustTenantAdmin(t, st, "RBAC Co", "rbac-admin", nil)
	adminSU := mustSessionUser(t, st, admin)
	agentSU := mustAgentUser(t, st, tenant.ID, "rbac-agent")

	guard := service.RequirePermission("users", "write")

	// Tenant admin (all 33 keys) passes.
	app := rbacTestApp(adminSU, guard)
	resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/guarded", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// Agent (no users:write) → 403 FORBIDDEN.
	app = rbacTestApp(agentSU, guard)
	resp, err = app.Test(httptest.NewRequest(http.MethodGet, "/guarded", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)

	// The platform super-admin is denied at the gate even though its
	// session carries all 33 keys (R20 — fix round 1, I1): passing
	// the gate on all-keys merits IS implicit tenant permission.
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.MinCost)
	require.NoError(t, err)
	superUser, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "rbac-root", DisplayName: "Root",
		PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	app = rbacTestApp(mustSessionUser(t, st, superUser), guard)
	resp, err = app.Test(httptest.NewRequest(http.MethodGet, "/guarded", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)

	// No session user at all → 401.
	app = rbacTestApp(nil, guard)
	resp, err = app.Test(httptest.NewRequest(http.MethodGet, "/guarded", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestRequireAnyPermissionMiddleware(t *testing.T) {
	st := openTestStore(t)
	tenant, admin := mustTenantAdmin(t, st, "RBAC Any Co", "rbac-any-admin", nil)
	adminSU := mustSessionUser(t, st, admin)
	agentSU := mustAgentUser(t, st, tenant.ID, "rbac-any-agent")

	// Agent holds chats:read but not groups:read — any-of passes.
	guard := service.RequireAnyPermission("chats:read", "groups:read")
	app := rbacTestApp(agentSU, guard)
	resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/guarded", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// Agent holds neither users:read nor roles:read — any-of fails.
	guard = service.RequireAnyPermission("roles:read", "users:read", "users:write")
	app = rbacTestApp(agentSU, guard)
	resp, err = app.Test(httptest.NewRequest(http.MethodGet, "/guarded", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)

	// Admin passes any-of.
	app = rbacTestApp(adminSU, guard)
	resp, err = app.Test(httptest.NewRequest(http.MethodGet, "/guarded", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// The platform super-admin is denied at the gate even though its
	// session carries all 33 keys (R20 — fix round 1, I1).
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.MinCost)
	require.NoError(t, err)
	superUser, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "rbac-any-root", DisplayName: "Root",
		PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	app = rbacTestApp(mustSessionUser(t, st, superUser), guard)
	resp, err = app.Test(httptest.NewRequest(http.MethodGet, "/guarded", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)

	// No session user → 401 even for any-of.
	app = rbacTestApp(nil, guard)
	resp, err = app.Test(httptest.NewRequest(http.MethodGet, "/guarded", nil))
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestSeededRolePermissionSetsMatchLite(t *testing.T) {
	// R21 verification, as a regression test: the sets seeded by
	// migration 002 equal Lite server/rbac.ts
	// SYSTEM_ROLE_DEFINITIONS, plus chats:create granted by
	// migration 030 to every chats:write holder (all three system
	// roles). Migration 021 briefly added three restricted-Blast
	// keys on admin; 023 removed them from EVERY tenant role (Blast
	// is platform super-admin only), so no role holds a blast:* key.
	st := openTestStore(t)
	ctx := context.Background()

	admin, err := st.GetRoleBySlug(ctx, "admin")
	require.NoError(t, err)
	adminPerms, err := st.GetRolePermissions(ctx, admin.ID)
	require.NoError(t, err)
	require.Equal(t, store.AllPermissionKeys, adminPerms)
	require.Len(t, adminPerms, 33)

	manager, err := st.GetRoleBySlug(ctx, "manager")
	require.NoError(t, err)
	managerPerms, err := st.GetRolePermissions(ctx, manager.ID)
	require.NoError(t, err)
	require.Equal(t, []string{
		"chats:read", "chats:write", "chats:create", "chats:revoke", "chats:view_all", "chats:assign", "chats:close",
		"notes:read", "notes:write", "notes:delete",
		"schedules:read", "schedules:write", "schedules:manage",
		"groups:read", "groups:write", "groups:manage",
		"accounts:read", "accounts:write", "accounts:assign",
		"misc:status.read", "misc:channels.manage", "misc:calls.reject",
		"users:read", "roles:read", "settings:read",
	}, managerPerms)

	agent, err := st.GetRoleBySlug(ctx, "agent")
	require.NoError(t, err)
	agentPerms, err := st.GetRolePermissions(ctx, agent.ID)
	require.NoError(t, err)
	require.Equal(t, []string{
		"chats:read", "chats:write", "chats:create", "chats:revoke_own", "chats:assign", "chats:close",
		"notes:read", "notes:write",
		"schedules:read", "schedules:write", "schedules:manage",
		"accounts:read",
	}, agentPerms)
}

func TestPermissionGroupsCatalog(t *testing.T) {
	groups := service.PermissionGroups()
	require.Len(t, groups, 10)
	total := 0
	seen := map[string]bool{}
	for _, g := range groups {
		require.NotEmpty(t, g.Resource)
		for _, p := range g.Permissions {
			require.Equal(t, g.Resource, p.Resource)
			require.Equal(t, g.Resource+":"+p.Action, p.Key)
			require.False(t, seen[p.Key], "duplicate key %s", p.Key)
			seen[p.Key] = true
			total++
		}
	}
	require.Equal(t, 33, total)
	// The catalog's flat key list is AllPermissionKeys (33 keys;
	// no blast group — super-admin only, not delegable).
	var flat []string
	for _, g := range groups {
		for _, p := range g.Permissions {
			flat = append(flat, p.Key)
		}
	}
	require.Equal(t, store.AllPermissionKeys, flat)
}

func TestNormalizePermissions(t *testing.T) {
	// Unknown key → invalid-permission error naming the key.
	_, err := service.NormalizePermissions([]string{"chats:read", "nope:write"})
	require.Error(t, err)
	var invErr *service.InvalidPermissionError
	require.ErrorAs(t, err, &invErr)
	require.Equal(t, "nope:write", invErr.Key)

	// Empty list → validation error (Lite: at least one permission).
	_, err = service.NormalizePermissions([]string{})
	require.Error(t, err)
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)

	// Duplicates are dropped and the result follows ALL_PERMISSION_KEYS
	// order (Lite normalizePermissionsInput).
	out, err := service.NormalizePermissions([]string{"users:read", "chats:read", "users:read"})
	require.NoError(t, err)
	require.Equal(t, []string{"chats:read", "users:read"}, out)
}

func TestRoleServiceCRUD(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, admin := mustTenantAdmin(t, st, "Roles Co", "roles-admin", nil)
	adminSU := mustSessionUser(t, st, admin)
	tctx := service.WithTenant(ctx, tenant.ID, false)
	roles := service.NewRoleService(st)

	// List: the three seeded system roles, system first.
	list, err := roles.ListRoles(tctx)
	require.NoError(t, err)
	require.Len(t, list, 3)
	require.True(t, list[0].IsSystem)
	require.Equal(t, "admin", list[0].Slug)
	require.Equal(t, 33, len(list[0].Permissions))

	// Create a custom role: slug generated, exact permissions
	// assigned (R21: custom roles get exactly what is assigned).
	created, err := roles.CreateRole(tctx, adminSU, service.RoleInput{
		Name: "Team Lead", Description: "leads a team",
		Permissions: []string{"chats:read", "chats:write", "notes:read"},
	})
	require.NoError(t, err)
	require.Equal(t, "custom-team-lead", created.Slug)
	require.False(t, created.IsSystem)
	require.Equal(t, []string{"chats:read", "chats:write", "notes:read"}, created.Permissions)
	require.Equal(t, 0, created.UserCount)

	// Duplicate name → 409-style error.
	_, err = roles.CreateRole(tctx, adminSU, service.RoleInput{
		Name: "Team Lead", Permissions: []string{"chats:read"},
	})
	require.ErrorIs(t, err, service.ErrRoleNameTaken)

	// Update: rename + permissions; system roles are protected.
	updated, err := roles.UpdateRole(tctx, adminSU, created.ID, service.RolePatch{
		Name:        strPtr("Team Lead 2"),
		Permissions: &[]string{"chats:read"},
	})
	require.NoError(t, err)
	require.Equal(t, "Team Lead 2", updated.Name)
	require.Equal(t, []string{"chats:read"}, updated.Permissions)

	adminRole, err := st.GetRoleBySlug(ctx, "admin")
	require.NoError(t, err)
	_, err = roles.UpdateRole(tctx, adminSU, adminRole.ID, service.RolePatch{Name: strPtr("Nope")})
	require.ErrorIs(t, err, service.ErrSystemRoleProtected)
	err = roles.DeleteRole(tctx, adminSU, adminRole.ID)
	require.ErrorIs(t, err, service.ErrSystemRoleProtected)

	// Delete a role in use → 409-style error.
	limited, err := roles.CreateRole(tctx, adminSU, service.RoleInput{
		Name: "In Use", Permissions: []string{"chats:read"},
	})
	require.NoError(t, err)
	mustUserWithRole(t, st, tenant.ID, "roles-in-use-user", limited.ID)
	require.ErrorIs(t, roles.DeleteRole(tctx, adminSU, limited.ID), service.ErrRoleInUse)

	// Delete the unused custom role → gone.
	require.NoError(t, roles.DeleteRole(tctx, adminSU, created.ID))
	list, err = roles.ListRoles(tctx)
	require.NoError(t, err)
	require.Len(t, list, 4, "three system roles + the in-use custom role")
}

func TestRoleServiceTenantScoping(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenantA, adminA := mustTenantAdmin(t, st, "Roles A Co", "roles-a-admin", nil)
	tenantB, adminB := mustTenantAdmin(t, st, "Roles B Co", "roles-b-admin", nil)
	roles := service.NewRoleService(st)
	ctxA := service.WithTenant(ctx, tenantA.ID, false)
	ctxB := service.WithTenant(ctx, tenantB.ID, false)

	// Tenant A creates a custom role; tenant B never sees it.
	created, err := roles.CreateRole(ctxA, mustSessionUser(t, st, adminA), service.RoleInput{
		Name: "A Only", Permissions: []string{"chats:read"},
	})
	require.NoError(t, err)

	listB, err := roles.ListRoles(ctxB)
	require.NoError(t, err)
	require.Len(t, listB, 3, "tenant B sees only the system roles")
	for _, r := range listB {
		require.NotEqual(t, created.ID, r.ID)
	}

	// Tenant B addressing A's role by id → not found (never a leak).
	_, err = roles.UpdateRole(ctxB, mustSessionUser(t, st, adminB), created.ID, service.RolePatch{Name: strPtr("Hijack")})
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, roles.DeleteRole(ctxB, mustSessionUser(t, st, adminB), created.ID), store.ErrNotFound)

	// The platform super-admin sees the shared system roles (global
	// rows, no tenant data) but no tenant's custom roles, and cannot
	// create a role (it owns no tenant).
	superCtx := service.WithTenant(ctx, "", true)
	listS, err := roles.ListRoles(superCtx)
	require.NoError(t, err)
	require.Len(t, listS, 3)
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.MinCost)
	require.NoError(t, err)
	superUser, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "roles-root", DisplayName: "Root",
		PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	superSU := mustSessionUser(t, st, superUser)
	_, err = roles.CreateRole(superCtx, superSU, service.RoleInput{
		Name: "Super Role", Permissions: []string{"chats:read"},
	})
	require.Error(t, err)
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
}

func TestRoleServiceDefaultRoleIsPerTenant(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenantA, adminA := mustTenantAdmin(t, st, "Default A Co", "default-a-admin", nil)
	tenantB, adminB := mustTenantAdmin(t, st, "Default B Co", "default-b-admin", nil)
	roles := service.NewRoleService(st)
	ctxA := service.WithTenant(ctx, tenantA.ID, false)
	ctxB := service.WithTenant(ctx, tenantB.ID, false)
	users := service.NewUserService(st, service.NewTenantService(st))

	// Tenant B sets its own default first.
	defB, err := roles.CreateRole(ctxB, mustSessionUser(t, st, adminB), service.RoleInput{
		Name: "B Default", Permissions: []string{"chats:read"}, IsDefault: true,
	})
	require.NoError(t, err)
	require.True(t, defB.IsDefault)

	// Tenant A setting its own default must not clear B's.
	defA, err := roles.CreateRole(ctxA, mustSessionUser(t, st, adminA), service.RoleInput{
		Name: "A Default", Permissions: []string{"chats:read"}, IsDefault: true,
	})
	require.NoError(t, err)
	require.True(t, defA.IsDefault)

	gotB, err := st.GetDefaultRole(ctx, tenantB.ID)
	require.NoError(t, err)
	require.Equal(t, defB.ID, gotB.ID)
	gotA, err := st.GetDefaultRole(ctx, tenantA.ID)
	require.NoError(t, err)
	require.Equal(t, defA.ID, gotA.ID)

	// Tenant B creating a user without a role gets B's default (not
	// A's, and not a 400 from resolving a foreign default role).
	created, err := users.CreateUser(ctxB, mustSessionUser(t, st, adminB), service.UserCreateInput{
		Username: "b-default-user", DisplayName: "B Default User", Password: "password123",
	})
	require.NoError(t, err)
	require.NotNil(t, created.User.RoleID)
	require.Equal(t, defB.ID, *created.User.RoleID)
}

func TestRoleServiceUserCountsAreTenantScoped(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenantA, adminA := mustTenantAdmin(t, st, "Counts A Co", "counts-a-admin", nil)
	tenantB, _ := mustTenantAdmin(t, st, "Counts B Co", "counts-b-admin", nil)
	roles := service.NewRoleService(st)
	ctxA := service.WithTenant(ctx, tenantA.ID, false)

	adminRole, err := st.GetRoleBySlug(ctx, "admin")
	require.NoError(t, err)
	// Tenant A gains a second admin; tenant B keeps its one.
	mustUserWithRole(t, st, tenantA.ID, "counts-a-admin-2", adminRole.ID)

	listA, err := roles.ListRoles(ctxA)
	require.NoError(t, err)
	require.Len(t, listA, 3)
	var adminRow *store.RoleRecord
	for _, r := range listA {
		if r.Slug == "admin" {
			adminRow = r
		}
	}
	require.NotNil(t, adminRow)
	// Only tenant A's two admins — not the global three.
	require.Equal(t, 2, adminRow.UserCount)
	_ = adminA
	_ = tenantB
}

func TestRoleServicePerTenantRoleNames(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenantA, adminA := mustTenantAdmin(t, st, "Names A Co", "names-a-admin", nil)
	tenantB, adminB := mustTenantAdmin(t, st, "Names B Co", "names-b-admin", nil)
	roles := service.NewRoleService(st)
	ctxA := service.WithTenant(ctx, tenantA.ID, false)
	ctxB := service.WithTenant(ctx, tenantB.ID, false)

	// Tenant A and tenant B can both create a role named "Support"
	// (fix round 1, I3 — names are unique per tenant, not globally).
	createdA, err := roles.CreateRole(ctxA, mustSessionUser(t, st, adminA), service.RoleInput{
		Name: "Support", Permissions: []string{"chats:read"},
	})
	require.NoError(t, err)
	createdB, err := roles.CreateRole(ctxB, mustSessionUser(t, st, adminB), service.RoleInput{
		Name: "Support", Permissions: []string{"chats:read"},
	})
	require.NoError(t, err)
	require.NotEqual(t, createdA.ID, createdB.ID)

	// ... but a duplicate name within the same tenant still 409s,
	// case-insensitively.
	_, err = roles.CreateRole(ctxA, mustSessionUser(t, st, adminA), service.RoleInput{
		Name: "Support", Permissions: []string{"chats:read"},
	})
	require.ErrorIs(t, err, service.ErrRoleNameTaken)
	_, err = roles.CreateRole(ctxA, mustSessionUser(t, st, adminA), service.RoleInput{
		Name: "support", Permissions: []string{"chats:read"},
	})
	require.ErrorIs(t, err, service.ErrRoleNameTaken)

	// Renaming B's role to A's other role name is fine (different
	// tenant); renaming it to a name B already uses 409s.
	otherB, err := roles.CreateRole(ctxB, mustSessionUser(t, st, adminB), service.RoleInput{
		Name: "Escalations", Permissions: []string{"chats:read"},
	})
	require.NoError(t, err)
	_, err = roles.UpdateRole(ctxB, mustSessionUser(t, st, adminB), otherB.ID, service.RolePatch{
		Name: strPtr("Support"),
	})
	require.ErrorIs(t, err, service.ErrRoleNameTaken)
	renamed, err := roles.UpdateRole(ctxA, mustSessionUser(t, st, adminA), createdA.ID, service.RolePatch{
		Name: strPtr("Escalations"),
	})
	require.NoError(t, err)
	require.Equal(t, "Escalations", renamed.Name)

	// Foreign keys are live again after the 009 rebuild (the runner
	// re-enables them): deleting a role cascades its role_permissions
	// rows away instead of orphaning them.
	require.NoError(t, roles.DeleteRole(ctxB, mustSessionUser(t, st, adminB), createdB.ID))
	perms, err := st.GetRolePermissions(ctx, createdB.ID)
	require.NoError(t, err)
	require.Empty(t, perms)
}

func TestRoleServicePrivilegeEscalation(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, admin := mustTenantAdmin(t, st, "Esc Co", "esc-admin", nil)
	adminSU := mustSessionUser(t, st, admin)
	tctx := service.WithTenant(ctx, tenant.ID, false)
	roles := service.NewRoleService(st)

	// A limited custom role: users:write + chats:read only.
	limited, err := roles.CreateRole(tctx, adminSU, service.RoleInput{
		Name: "Limited", Permissions: []string{"chats:read", "users:write"},
	})
	require.NoError(t, err)
	limitedUser := mustUserWithRole(t, st, tenant.ID, "esc-limited", limited.ID)
	limitedSU := mustSessionUser(t, st, limitedUser)

	// The limited caller cannot create a role with permissions it lacks
	// (pure set-subset logic — no role names, R21).
	_, err = roles.CreateRole(tctx, limitedSU, service.RoleInput{
		Name: "Too Much", Permissions: []string{"chats:read", "roles:write"},
	})
	require.ErrorIs(t, err, service.ErrPrivilegeEscalation)

	// ... but a subset is fine.
	_, err = roles.CreateRole(tctx, limitedSU, service.RoleInput{
		Name: "Just Enough", Permissions: []string{"chats:read"},
	})
	require.NoError(t, err)
}

// TestRolePermissionEditRevokesHolderSessions (audit L-33): removing
// chats:view_all from a custom role took effect on HTTP at once, but
// an open WS socket kept its connect-time SupervisorView and received
// full content until disconnect — the role edit never deleted the
// holders' sessions, so the hub's L-11 session revalidation stayed
// green. A permission-set change must revoke every holder session in
// the role's tenant (mirroring UpdateUser); name-only and same-set
// edits must not (revoking all holders for a rename is disruptive);
// other roles and other tenants are untouched. WS tickets need no
// separate revocation: ConsumeWsTicket re-checks HasActiveSession,
// exactly as on the UpdateUser path.
func TestRolePermissionEditRevokesHolderSessions(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenantA, adminA := mustTenantAdmin(t, st, "L33 A Co", "l33-a-admin", nil)
	tenantB, adminB := mustTenantAdmin(t, st, "L33 B Co", "l33-b-admin", nil)
	roles := service.NewRoleService(st)
	ctxA := service.WithTenant(ctx, tenantA.ID, false)
	ctxB := service.WithTenant(ctx, tenantB.ID, false)
	adminASU := mustSessionUser(t, st, adminA)

	supervisor, err := roles.CreateRole(ctxA, adminASU, service.RoleInput{
		Name: "L33 Supervisor", Permissions: []string{"chats:read", "chats:view_all"},
	})
	require.NoError(t, err)
	otherRole, err := roles.CreateRole(ctxA, adminASU, service.RoleInput{
		Name: "L33 Other", Permissions: []string{"chats:read"},
	})
	require.NoError(t, err)
	roleB, err := roles.CreateRole(ctxB, mustSessionUser(t, st, adminB), service.RoleInput{
		Name: "L33 Supervisor", Permissions: []string{"chats:read", "chats:view_all"},
	})
	require.NoError(t, err)

	holder := mustUserWithRole(t, st, tenantA.ID, "l33-holder", supervisor.ID)
	otherHolder := mustUserWithRole(t, st, tenantA.ID, "l33-other-holder", otherRole.ID)
	holderB := mustUserWithRole(t, st, tenantB.ID, "l33-b-holder", roleB.ID)

	mustSession := func(userID int64) string {
		t.Helper()
		token, err := st.CreateSession(ctx, userID)
		require.NoError(t, err)
		return token
	}
	active := func(token string, userID int64) bool {
		return st.HasActiveSession(ctx, store.HashSessionToken(token), userID)
	}

	holderToken := mustSession(holder.ID)
	holderToken2 := mustSession(holder.ID)
	otherToken := mustSession(otherHolder.ID)
	holderBToken := mustSession(holderB.ID)
	adminToken := mustSession(adminA.ID)

	// Name-only edit: holders keep their sessions.
	_, err = roles.UpdateRole(ctxA, adminASU, supervisor.ID, service.RolePatch{
		Name: strPtr("L33 Supervisor Renamed"),
	})
	require.NoError(t, err)
	require.True(t, active(holderToken, holder.ID), "name-only edit must not revoke holder sessions")

	// Same permission set (reordered): still no revocation.
	_, err = roles.UpdateRole(ctxA, adminASU, supervisor.ID, service.RolePatch{
		Permissions: &[]string{"chats:view_all", "chats:read"},
	})
	require.NoError(t, err)
	require.True(t, active(holderToken, holder.ID), "same-set permission edit must not revoke holder sessions")

	// Removing chats:view_all revokes ALL of the holder's sessions —
	// the HTTP token dies (401 via GetSessionUser ErrNotFound) and
	// the WS revalidation check (HasActiveSession) goes false.
	_, err = roles.UpdateRole(ctxA, adminASU, supervisor.ID, service.RolePatch{
		Permissions: &[]string{"chats:read"},
	})
	require.NoError(t, err)
	require.False(t, active(holderToken, holder.ID), "permission removal must revoke holder sessions")
	require.False(t, active(holderToken2, holder.ID), "every holder session is revoked, not just one")
	_, err = st.GetSessionUser(ctx, holderToken)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Other role holders, the caller, and the other tenant's holder
	// of an identically-named role are unaffected.
	require.True(t, active(otherToken, otherHolder.ID), "other role's holder unaffected")
	require.True(t, active(adminToken, adminA.ID), "caller's own session unaffected")
	require.True(t, active(holderBToken, holderB.ID), "cross-tenant holder unaffected")

	// A cross-tenant edit attempt is refused and revokes nothing.
	holderToken3 := mustSession(holder.ID)
	_, err = roles.UpdateRole(ctxB, mustSessionUser(t, st, adminB), supervisor.ID, service.RolePatch{
		Permissions: &[]string{"chats:read", "chats:write"},
	})
	require.ErrorIs(t, err, store.ErrNotFound)
	require.True(t, active(holderToken3, holder.ID), "refused cross-tenant edit must not revoke")

	// Adding a permission is also a set change: holders re-login so
	// no socket keeps a stale permission view in either direction.
	_, err = roles.UpdateRole(ctxA, adminASU, supervisor.ID, service.RolePatch{
		Permissions: &[]string{"chats:read", "chats:write"},
	})
	require.NoError(t, err)
	require.False(t, active(holderToken3, holder.ID), "permission addition must revoke holder sessions")

	// Deleting an in-use role is refused (ErrRoleInUse) and the
	// refusal must not revoke the holders' sessions.
	require.ErrorIs(t, roles.DeleteRole(ctxA, adminASU, otherRole.ID), service.ErrRoleInUse)
	require.True(t, active(otherToken, otherHolder.ID), "refused role deletion must not revoke")
}

// P2 reliability: assigning another tenant's role by id answers the
// same store.ErrNotFound (404) as a role id that never existed —
// never a 400 that could confirm the foreign role exists. The
// is_default lookup is likewise tenant-filtered (see
// TestRoleServiceDefaultRoleIsPerTenant).
func TestAssignForeignRoleIsNotFoundLikeUnknown(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenantA, adminA := mustTenantAdmin(t, st, "Oracle A Co", "oracle-a-admin", nil)
	tenantB, adminB := mustTenantAdmin(t, st, "Oracle B Co", "oracle-b-admin", nil)
	roles := service.NewRoleService(st)
	ctxA := service.WithTenant(ctx, tenantA.ID, false)
	ctxB := service.WithTenant(ctx, tenantB.ID, false)
	users := service.NewUserService(st, service.NewTenantService(st))

	roleA, err := roles.CreateRole(ctxA, mustSessionUser(t, st, adminA), service.RoleInput{
		Name: "A Secret Role", Permissions: []string{"chats:read"},
	})
	require.NoError(t, err)

	adminBSU := mustSessionUser(t, st, adminB)
	_, errForeign := users.CreateUser(ctxB, adminBSU, service.UserCreateInput{
		Username: "b-foreign-role", DisplayName: "B Foreign", Password: "password123",
		RoleID: &roleA.ID,
	})
	require.ErrorIs(t, errForeign, store.ErrNotFound)

	unknownID := int64(999999)
	_, errUnknown := users.CreateUser(ctxB, adminBSU, service.UserCreateInput{
		Username: "b-unknown-role", DisplayName: "B Unknown", Password: "password123",
		RoleID: &unknownID,
	})
	require.ErrorIs(t, errUnknown, store.ErrNotFound)
	require.Equal(t, errUnknown.Error(), errForeign.Error(),
		"foreign and unknown role ids must be indistinguishable")

	// B's own default still resolves for B (tenant-filtered lookup).
	created, err := users.CreateUser(ctxB, adminBSU, service.UserCreateInput{
		Username: "b-default-role", DisplayName: "B Default", Password: "password123",
	})
	require.NoError(t, err)
	require.NotNil(t, created.User.RoleID)
	require.NotEqual(t, roleA.ID, *created.User.RoleID)
}
