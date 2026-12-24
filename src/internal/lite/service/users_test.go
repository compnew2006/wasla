package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// PR9 (RBAC) user-service tests: tenant-scoped user CRUD, max_users
// quota, cross-tenant 404s, Lite's last-admin protection, privilege
// escalation (set-subset, no role names — R21), self-delete, session
// revocation on password/role change, and device-access grants.

func TestUserServiceCreateAndList(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, admin := mustTenantAdmin(t, st, "Users Co", "users-admin", nil)
	adminSU := mustSessionUser(t, st, admin)
	tctx := service.WithTenant(ctx, tenant.ID, false)
	users := service.NewUserService(st, service.NewTenantService(st))

	created, err := users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "new-agent", DisplayName: "New Agent", Password: "password123",
		Role: strPtr("agent"),
	})
	require.NoError(t, err)
	require.Equal(t, "new-agent", created.User.Username)
	require.Equal(t, "agent", created.RoleSlug)
	require.Contains(t, created.Permissions, "chats:read")
	require.NotContains(t, created.Permissions, "users:write")
	require.Equal(t, []string{}, created.AllowedDeviceIDs)

	// List shows the admin + the new agent, in Lite's PublicUser shape.
	list, err := users.ListUsers(tctx)
	require.NoError(t, err)
	require.Len(t, list, 2)

	// Duplicate username (case-insensitive) → 409-style error.
	_, err = users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "NEW-AGENT", DisplayName: "Dup", Password: "password123",
	})
	require.ErrorIs(t, err, service.ErrUsernameTaken)

	// Validation: bad username, short display name, short password.
	_, err = users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "ab", DisplayName: "X", Password: "password123",
	})
	require.Error(t, err)
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
	_, err = users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "ok-user", DisplayName: "Ok", Password: "short",
	})
	require.ErrorAs(t, err, &valErr)

	// Unknown role id → 404 NOT_FOUND (same answer as another
	// tenant's role id; never an existence oracle).
	_, err = users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "bad-role", DisplayName: "Bad", Password: "password123",
		RoleID: int64Ptr(999999),
	})
	require.ErrorIs(t, err, store.ErrNotFound)

	// Create by role id (manager) works and resolves the role.
	manager, err := st.GetRoleBySlug(ctx, "manager")
	require.NoError(t, err)
	mgr, err := users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "the-manager", DisplayName: "The Manager", Password: "password123",
		RoleID: &manager.ID,
	})
	require.NoError(t, err)
	require.Equal(t, "manager", mgr.RoleSlug)
	require.Contains(t, mgr.Permissions, "users:read")
	require.NotContains(t, mgr.Permissions, "users:write")
}

func TestUserServiceCreateQuota(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 0, 2, 0) // max_users = 2: the admin + one.
	tenant, admin, err := tenants.CreateTenantWithAdmin(
		ctx, "Quota Co", plan.ID, nil, "quota-admin", "password123", "Quota Admin")
	require.NoError(t, err)
	adminSU := mustSessionUser(t, st, admin)
	tctx := service.WithTenant(ctx, tenant.ID, false)
	users := service.NewUserService(st, tenants)

	_, err = users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "second", DisplayName: "Second", Password: "password123",
	})
	require.NoError(t, err)

	// Third user exceeds max_users → quota error naming the limit.
	_, err = users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "third", DisplayName: "Third", Password: "password123",
	})
	require.Error(t, err)
	var qErr *service.QuotaError
	require.ErrorAs(t, err, &qErr)
	require.Equal(t, "users", qErr.Resource)
	require.Equal(t, int64(2), qErr.Limit)
}

func TestUserServiceCrossTenant(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenantA, adminA := mustTenantAdmin(t, st, "Users A Co", "users-a-admin", nil)
	tenantB, adminB := mustTenantAdmin(t, st, "Users B Co", "users-b-admin", nil)
	users := service.NewUserService(st, service.NewTenantService(st))
	ctxA := service.WithTenant(ctx, tenantA.ID, false)
	ctxB := service.WithTenant(ctx, tenantB.ID, false)

	createdB, err := users.CreateUser(ctxB, mustSessionUser(t, st, adminB), service.UserCreateInput{
		Username: "b-agent", DisplayName: "B Agent", Password: "password123",
	})
	require.NoError(t, err)

	// Tenant A's admin sees only A's users.
	listA, err := users.ListUsers(ctxA)
	require.NoError(t, err)
	require.Len(t, listA, 1)
	require.Equal(t, adminA.ID, listA[0].User.ID)

	// Tenant A addressing B's user by id → 404 (never a leak).
	_, err = users.UpdateUser(ctxA, mustSessionUser(t, st, adminA), createdB.User.ID, service.UserUpdateInput{
		DisplayName: strPtr("Hijack"),
	})
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, users.DeleteUser(ctxA, mustSessionUser(t, st, adminA), createdB.User.ID), store.ErrNotFound)

	// B's user survives.
	listB, err := users.ListUsers(ctxB)
	require.NoError(t, err)
	require.Len(t, listB, 2)
}

func TestUserServiceLastAdminProtection(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, admin := mustTenantAdmin(t, st, "LastAdmin Co", "last-admin", nil)
	adminSU := mustSessionUser(t, st, admin)
	tctx := service.WithTenant(ctx, tenant.ID, false)
	users := service.NewUserService(st, service.NewTenantService(st))

	// Sole active admin: demote, deactivate, or delete → 400.
	agentRole, err := st.GetRoleBySlug(ctx, "agent")
	require.NoError(t, err)
	_, err = users.UpdateUser(tctx, adminSU, admin.ID, service.UserUpdateInput{RoleID: &agentRole.ID})
	require.ErrorIs(t, err, service.ErrLastAdminProtected)
	_, err = users.UpdateUser(tctx, adminSU, admin.ID, service.UserUpdateInput{IsActive: boolPtr(false)})
	require.ErrorIs(t, err, service.ErrLastAdminProtected)
	require.ErrorIs(t, users.DeleteUser(tctx, adminSU, admin.ID), service.ErrLastAdminProtected)

	// With a second active admin, the same operations succeed.
	second, err := users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "second-admin", DisplayName: "Second Admin", Password: "password123",
		Role: strPtr("admin"),
	})
	require.NoError(t, err)
	_, err = users.UpdateUser(tctx, adminSU, admin.ID, service.UserUpdateInput{IsActive: boolPtr(false)})
	require.NoError(t, err)
	require.NoError(t, users.DeleteUser(tctx, mustSessionUser(t, st, second.User), admin.ID))
	_ = tenant
}

func TestUserServicePrivilegeEscalation(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, admin := mustTenantAdmin(t, st, "PrivEsc Co", "privesc-admin", nil)
	adminSU := mustSessionUser(t, st, admin)
	tctx := service.WithTenant(ctx, tenant.ID, false)
	users := service.NewUserService(st, service.NewTenantService(st))
	roles := service.NewRoleService(st)

	// Limited caller: users:write + chats:read, but nothing else.
	limited, err := roles.CreateRole(tctx, adminSU, service.RoleInput{
		Name: "User Writer", Permissions: []string{"chats:read", "users:write"},
	})
	require.NoError(t, err)
	limitedUser := mustUserWithRole(t, st, tenant.ID, "privesc-limited", limited.ID)
	limitedSU := mustSessionUser(t, st, limitedUser)

	// Cannot create an admin-role user (its permission set is not a
	// subset of the caller's).
	_, err = users.CreateUser(tctx, limitedSU, service.UserCreateInput{
		Username: "evil-admin", DisplayName: "Evil", Password: "password123",
		Role: strPtr("admin"),
	})
	require.ErrorIs(t, err, service.ErrPrivilegeEscalation)

	// ... and creating an agent is NOT fine either: the agent role's
	// 12 keys are not a subset of the caller's two (Lite
	// auth-users-handlers.ts:148-154 — fix round 1, C1).
	_, err = users.CreateUser(tctx, limitedSU, service.UserCreateInput{
		Username: "no-agent", DisplayName: "No", Password: "password123",
	})
	require.ErrorIs(t, err, service.ErrPrivilegeEscalation)

	// Explicit agent or manager role ids 403 the same way.
	agentRole, err := st.GetRoleBySlug(ctx, "agent")
	require.NoError(t, err)
	_, err = users.CreateUser(tctx, limitedSU, service.UserCreateInput{
		Username: "no-agent-2", DisplayName: "No", Password: "password123",
		RoleID: &agentRole.ID,
	})
	require.ErrorIs(t, err, service.ErrPrivilegeEscalation)
	managerRole, err := st.GetRoleBySlug(ctx, "manager")
	require.NoError(t, err)
	_, err = users.CreateUser(tctx, limitedSU, service.UserCreateInput{
		Username: "no-manager", DisplayName: "No", Password: "password123",
		RoleID: &managerRole.ID,
	})
	require.ErrorIs(t, err, service.ErrPrivilegeEscalation)

	// Cannot promote a user to a role with permissions the caller lacks,
	// and cannot delete an admin user.
	agent, err := users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "victim", DisplayName: "Victim", Password: "password123",
	})
	require.NoError(t, err)
	adminRole, err := st.GetRoleBySlug(ctx, "admin")
	require.NoError(t, err)
	_, err = users.UpdateUser(tctx, limitedSU, agent.User.ID, service.UserUpdateInput{RoleID: &adminRole.ID})
	require.ErrorIs(t, err, service.ErrPrivilegeEscalation)
	require.ErrorIs(t, users.DeleteUser(tctx, limitedSU, admin.ID), service.ErrPrivilegeEscalation)
}

func TestUserServiceSelfDeleteAndPasswordRevokesSessions(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, admin := mustTenantAdmin(t, st, "Self Co", "self-admin", nil)
	adminSU := mustSessionUser(t, st, admin)
	tctx := service.WithTenant(ctx, tenant.ID, false)
	users := service.NewUserService(st, service.NewTenantService(st))

	// Cannot delete your own account.
	require.ErrorIs(t, users.DeleteUser(tctx, adminSU, admin.ID), service.ErrCannotDeleteSelf)

	// A password change revokes every live session of the target
	// (Lite Task 1.1/S4), including the session that made the change.
	agent, err := users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "sess-agent", DisplayName: "Sess", Password: "password123",
	})
	require.NoError(t, err)
	token, err := st.CreateSession(ctx, agent.User.ID)
	require.NoError(t, err)
	_, err = st.GetSessionUser(ctx, token)
	require.NoError(t, err)

	_, err = users.UpdateUser(tctx, adminSU, agent.User.ID, service.UserUpdateInput{Password: strPtr("newpassword123")})
	require.NoError(t, err)
	_, err = st.GetSessionUser(ctx, token)
	require.ErrorIs(t, err, store.ErrNotFound)
	_ = tenant
}

func TestUserServiceDeviceAccessGrants(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, admin := mustTenantAdmin(t, st, "Devices Co", "devices-admin", nil)
	adminSU := mustSessionUser(t, st, admin)
	tctx := service.WithTenant(ctx, tenant.ID, false)
	users := service.NewUserService(st, service.NewTenantService(st))
	roles := service.NewRoleService(st)

	// The granted devices belong to the tenant (S7 grant validation):
	// dev-2 is a mapped embedded slot, dev-1 a cached connection device.
	require.NoError(t, st.MapDevice(ctx, "dev-2", tenant.ID, ""))
	require.NoError(t, st.UpsertConnectionDevice(ctx, store.ConnectionDevice{
		TenantID: tenant.ID, ConnectionID: "conn-1", DeviceID: "dev-1",
		GatewayDeviceID: "dev-1", LastSeenAt: time.Now().UTC(),
	}))

	// Admin grants scoped device ids; they are stored and listed back.
	created, err := users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "dev-agent", DisplayName: "Dev", Password: "password123",
		AllowedDeviceIDs: []string{"conn-1::dev-1", "dev-2"},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"dev-1", "dev-2"}, created.AllowedDeviceIDs)
	// Pairs follow Lite's getUserAllowedDevicePairs ordering
	// (connection_id ASC, device_id ASC): the bare grant sorts first.
	require.Equal(t, []string{"::dev-2", "conn-1::dev-1"}, created.AllowedDevicePairs)

	// A caller without accounts:assign cannot grant device access.
	// The role holds the agent's 12 keys + users:write, so it passes
	// the C1 subset check for the default agent role and the failure
	// below is the device-grant rule itself, not role assignment.
	limited, err := roles.CreateRole(tctx, adminSU, service.RoleInput{
		Name: "No Assign", Permissions: []string{
			"chats:read", "chats:write", "chats:create", "chats:revoke_own", "chats:assign", "chats:close",
			"notes:read", "notes:write",
			"schedules:read", "schedules:write", "schedules:manage",
			"accounts:read", "users:write"},
	})
	require.NoError(t, err)
	limitedUser := mustUserWithRole(t, st, tenant.ID, "no-assign", limited.ID)
	limitedSU := mustSessionUser(t, st, limitedUser)
	_, err = users.CreateUser(tctx, limitedSU, service.UserCreateInput{
		Username: "dev-agent-2", DisplayName: "Dev 2", Password: "password123",
		AllowedDeviceIDs: []string{"conn-1::dev-9"},
	})
	require.Error(t, err)
	require.ErrorIs(t, err, service.ErrForbidden)
}

func TestUserServiceDeviceGrantEmptyAndClear(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, admin := mustTenantAdmin(t, st, "GrantEmpty Co", "grant-empty-admin", nil)
	adminSU := mustSessionUser(t, st, admin)
	tctx := service.WithTenant(ctx, tenant.ID, false)
	users := service.NewUserService(st, service.NewTenantService(st))
	roles := service.NewRoleService(st)

	// User-manager role: the agent's 12 keys + users:write +
	// accounts:assign, so it may assign the default agent role and
	// manage device grants — but it is NOT admin-equivalent.
	managerKeys := []string{
		"chats:read", "chats:write", "chats:create", "chats:revoke_own", "chats:assign", "chats:close",
		"notes:read", "notes:write",
		"schedules:read", "schedules:write", "schedules:manage",
		"accounts:read", "users:write", "accounts:assign"}
	mgrRole, err := roles.CreateRole(tctx, adminSU, service.RoleInput{
		Name: "User Manager", Permissions: managerKeys,
	})
	require.NoError(t, err)

	// Unrestricted granter granting nothing: allowed (C2 — the empty
	// grant is only refused for a restricted granter).
	freeUser := mustUserWithRole(t, st, tenant.ID, "grant-free", mgrRole.ID)
	freeSU := mustSessionUser(t, st, freeUser)
	_, err = users.CreateUser(tctx, freeSU, service.UserCreateInput{
		Username: "free-created", DisplayName: "Free", Password: "password123",
	})
	require.NoError(t, err)

	// conn-1::dev-1 is one of the tenant's own devices (S7).
	require.NoError(t, st.UpsertConnectionDevice(ctx, store.ConnectionDevice{
		TenantID: tenant.ID, ConnectionID: "conn-1", DeviceID: "dev-1",
		GatewayDeviceID: "dev-1", LastSeenAt: time.Now().UTC(),
	}))

	// Restricted granter (holds conn-1::dev-1 only) granting nothing:
	// 403 — granting nothing would mint an unrestricted user (Lite
	// auth-users-handlers.ts:168-173 — fix round 1, C2).
	restrictedSU, err := users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "grant-restricted", DisplayName: "Restricted", Password: "password123",
		RoleID: &mgrRole.ID, AllowedDeviceIDs: []string{"conn-1::dev-1"},
	})
	require.NoError(t, err)
	_, err = users.CreateUser(tctx, restrictedSU, service.UserCreateInput{
		Username: "no-grant", DisplayName: "No", Password: "password123",
	})
	require.ErrorIs(t, err, service.ErrForbidden)

	// ... while granting a pair it holds is fine.
	_, err = users.CreateUser(tctx, restrictedSU, service.UserCreateInput{
		Username: "ok-grant", DisplayName: "Ok", Password: "password123",
		AllowedDeviceIDs: []string{"conn-1::dev-1"},
	})
	require.NoError(t, err)

	// M2: an unrestricted user-manager may clear a user's device list
	// via PATCH (empty list → no false 403); a restricted granter may
	// not.
	withDevices, err := users.CreateUser(tctx, adminSU, service.UserCreateInput{
		Username: "has-devices", DisplayName: "Has", Password: "password123",
		AllowedDeviceIDs: []string{"conn-1::dev-1"},
	})
	require.NoError(t, err)
	_, err = users.UpdateUser(tctx, restrictedSU, withDevices.User.ID, service.UserUpdateInput{
		AllowedDeviceIDs: &[]string{},
	})
	require.ErrorIs(t, err, service.ErrForbidden)
	_, err = users.UpdateUser(tctx, freeSU, withDevices.User.ID, service.UserUpdateInput{
		AllowedDeviceIDs: &[]string{},
	})
	require.NoError(t, err)
	ids, pairs, err := st.GetUserDeviceAccess(ctx, withDevices.User.ID)
	require.NoError(t, err)
	require.Empty(t, ids)
	require.Empty(t, pairs)
}

func int64Ptr(n int64) *int64 { return &n }
func boolPtr(b bool) *bool    { return &b }
