package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func mustUser(t *testing.T, st *store.Store, tenantID *string, username, role string) *store.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.DefaultCost)
	require.NoError(t, err)
	u, err := st.CreateUser(context.Background(), &store.User{
		TenantID: tenantID, Username: username, DisplayName: username,
		Role: role, PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	return u
}

func TestMigration002CreatesAuthTables(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	version, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 25, version)

	// System roles are seeded by the migration (Lite rbac.ts).
	admin, err := st.GetRoleBySlug(ctx, "admin")
	require.NoError(t, err)
	require.Equal(t, "admin", admin.Slug)
	perms, err := st.GetRolePermissions(ctx, admin.ID)
	require.NoError(t, err)
	require.NotEmpty(t, perms)
	require.Contains(t, perms, "users:write")

	agent, err := st.GetRoleBySlug(ctx, "agent")
	require.NoError(t, err)
	require.True(t, agent.IsDefault)
	agentPerms, err := st.GetRolePermissions(ctx, agent.ID)
	require.NoError(t, err)
	require.Contains(t, agentPerms, "chats:read")
	require.NotContains(t, agentPerms, "users:write")

	// users gained the role_id column (Lite schema.ts guarded ALTER);
	// a legacy-role admin is backfilled to the admin role row.
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Role Co"})
	require.NoError(t, err)
	u := mustUser(t, st, &tenant.ID, "role-admin", "admin")
	require.NotNil(t, u.RoleID)
	require.Equal(t, admin.ID, *u.RoleID)
}

func TestSessionCreateResolveRevoke(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Sess Co"})
	require.NoError(t, err)
	u := mustUser(t, st, &tenant.ID, "sess-user", "admin")

	token, err := st.CreateSession(ctx, u.ID)
	require.NoError(t, err)
	require.NotEmpty(t, token)
	// Raw token is 32 random bytes as hex (Lite auth-sessions.ts); only
	// its SHA-256 hex is stored — the raw value never lands in the DB.
	require.Len(t, token, 64)
	require.NotEqual(t, token, store.HashSessionToken(token))

	resolved, err := st.GetSessionUser(ctx, token)
	require.NoError(t, err)
	require.Equal(t, u.ID, resolved.User.ID)
	require.NotNil(t, resolved.TenantID)
	require.Equal(t, tenant.ID, *resolved.TenantID)
	require.False(t, resolved.IsSuperAdmin)
	require.Equal(t, "system", resolved.Theme)
	require.Equal(t, "ar", resolved.Language)

	require.NoError(t, st.DeleteSession(ctx, token))
	_, err = st.GetSessionUser(ctx, token)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestSuperAdminSessionHasNullTenant(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.DefaultCost)
	require.NoError(t, err)
	super, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "root", DisplayName: "Root",
		PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	require.Nil(t, super.TenantID)

	token, err := st.CreateSession(ctx, super.ID)
	require.NoError(t, err)
	resolved, err := st.GetSessionUser(ctx, token)
	require.NoError(t, err)
	require.True(t, resolved.IsSuperAdmin)
	require.Nil(t, resolved.TenantID)
}

func TestAuthenticateUser(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Auth Co"})
	require.NoError(t, err)
	u := mustUser(t, st, &tenant.ID, "auth-user", "agent")

	got, err := st.AuthenticateUser(ctx, "AUTH-USER", "password123")
	require.NoError(t, err)
	require.Equal(t, u.ID, got.ID)

	_, err = st.AuthenticateUser(ctx, "auth-user", "wrong-password")
	require.ErrorIs(t, err, store.ErrInvalidCredentials)
	_, err = st.AuthenticateUser(ctx, "no-such-user", "password123")
	require.ErrorIs(t, err, store.ErrInvalidCredentials)

	require.NoError(t, st.SetUserActive(ctx, u.ID, false))
	_, err = st.AuthenticateUser(ctx, "auth-user", "password123")
	require.ErrorIs(t, err, store.ErrInvalidCredentials)
}

func TestDeleteAllSessionsForUserIsScoped(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	// Cross-tenant leak check (spec D16/R-T4): revoking tenant A's
	// sessions must never touch tenant B's sessions.
	tenantA, err := st.CreateTenant(ctx, &store.Tenant{Name: "Tenant A"})
	require.NoError(t, err)
	tenantB, err := st.CreateTenant(ctx, &store.Tenant{Name: "Tenant B"})
	require.NoError(t, err)
	userA := mustUser(t, st, &tenantA.ID, "user-a", "admin")
	userB := mustUser(t, st, &tenantB.ID, "user-b", "admin")

	tokenA1, err := st.CreateSession(ctx, userA.ID)
	require.NoError(t, err)
	tokenA2, err := st.CreateSession(ctx, userA.ID)
	require.NoError(t, err)
	tokenB, err := st.CreateSession(ctx, userB.ID)
	require.NoError(t, err)

	// Tenant A's user cannot read tenant B's user row through the
	// tenant-scoped getter — 404, never a leak.
	_, err = st.GetUserByIDScoped(ctx, tenantA.ID, userB.ID)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Logout-everywhere for A keeps A's current session, revokes A's
	// other one, and leaves B's session untouched.
	revoked, err := st.DeleteAllSessionsForUser(ctx, userA.ID, store.HashSessionToken(tokenA1))
	require.NoError(t, err)
	require.Equal(t, int64(1), revoked)
	_, err = st.GetSessionUser(ctx, tokenA1)
	require.NoError(t, err)
	_, err = st.GetSessionUser(ctx, tokenA2)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = st.GetSessionUser(ctx, tokenB)
	require.NoError(t, err)
}

func TestUserPreferencesRoundTrip(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Pref Co"})
	require.NoError(t, err)
	u := mustUser(t, st, &tenant.ID, "pref-user", "agent")

	theme, lang, err := st.GetUserPreferences(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, "system", theme)
	require.Equal(t, "ar", lang)

	require.NoError(t, st.SetUserPreferences(ctx, u.ID, "dark", "en"))
	theme, lang, err = st.GetUserPreferences(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, "dark", theme)
	require.Equal(t, "en", lang)
}

func TestExpiredSessionIsRejected(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Exp Co"})
	require.NoError(t, err)
	u := mustUser(t, st, &tenant.ID, "exp-user", "agent")
	token, err := st.CreateSession(ctx, u.ID)
	require.NoError(t, err)

	// Force the session into the past, then resolve: expired sessions
	// are deleted on sight (Lite getSessionUser) and resolve as 404.
	_, err = st.ExecForTest(ctx,
		"UPDATE sessions SET expires_at = ? WHERE token_hash = ?",
		time.Now().Add(-time.Hour).Unix(), store.HashSessionToken(token))
	require.NoError(t, err)
	_, err = st.GetSessionUser(ctx, token)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestCountSuperAdminsCountsActiveOnly(t *testing.T) {
	// C1(a): Setup counts only ACTIVE super-admins — a deactivated
	// sole super-admin must not block the recovery path forever.
	st := openTestDB(t)
	ctx := context.Background()

	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.DefaultCost)
	require.NoError(t, err)
	super, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "root", DisplayName: "Root",
		PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)

	n, err := st.CountSuperAdmins(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	// Deactivation outside the app (direct DB write — the app-level
	// guard in SetUserActive refuses this, see below) drops the count.
	_, err = st.ExecForTest(ctx, "UPDATE users SET is_active = 0 WHERE id = ?", super.ID)
	require.NoError(t, err)
	n, err = st.CountSuperAdmins(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, n)

	// Re-activation restores it.
	require.NoError(t, st.SetUserActive(ctx, super.ID, true))
	n, err = st.CountSuperAdmins(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

func TestSetUserActiveRefusesLastActiveSuperAdmin(t *testing.T) {
	// C1(b): deactivating the last active super-admin is refused
	// unless another active super-admin exists.
	st := openTestDB(t)
	ctx := context.Background()

	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.DefaultCost)
	require.NoError(t, err)
	first, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "root-1", DisplayName: "Root 1",
		PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)

	// Sole active super-admin: deactivation refused.
	require.ErrorIs(t, st.SetUserActive(ctx, first.ID, false), store.ErrLastActiveSuperAdmin)

	// Recovery path: with the first one inactive (forced by a direct
	// DB write, simulating an out-of-band change), a second
	// super-admin can be created — then the first may be re-activated,
	// and deactivating either one is allowed while the other stays up.
	_, err = st.ExecForTest(ctx, "UPDATE users SET is_active = 0 WHERE id = ?", first.ID)
	require.NoError(t, err)
	second, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "root-2", DisplayName: "Root 2",
		PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	require.NoError(t, st.SetUserActive(ctx, first.ID, true))
	require.NoError(t, st.SetUserActive(ctx, first.ID, false))
	// Now the second is the last active one: refused again.
	require.ErrorIs(t, st.SetUserActive(ctx, second.ID, false), store.ErrLastActiveSuperAdmin)
}
