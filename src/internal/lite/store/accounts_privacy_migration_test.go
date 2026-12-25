package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Migration 031 (accounts:privacy): only the seeded tenant-admin
// role gains the sensitive privacy-change permission. Existing
// manager/agent/custom accounts:write holders gain nothing.
func TestMigration031AccountsPrivacyAdminOnly(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	_, err = st.CreateTenant(ctx, &store.Tenant{ID: "tnt_priv", Name: "tnt_priv"})
	require.NoError(t, err)
	custom, err := st.CreateRole(ctx, "tnt_priv", "Account Writer", "", "custom-account-writer",
		[]string{"accounts:read", "accounts:write"}, false)
	require.NoError(t, err)

	_, err = st.ExecForTest(ctx, `DELETE FROM role_permissions WHERE permission_key = 'accounts:privacy'`)
	require.NoError(t, err)
	_, err = st.ExecForTest(ctx, `DELETE FROM schema_migrations WHERE version = 31`)
	require.NoError(t, err)
	require.NoError(t, st.Close())

	st, err = store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	perms := func(roleID int64) []string {
		got, err := st.GetRolePermissions(ctx, roleID)
		require.NoError(t, err)
		return got
	}
	admin, err := st.GetRoleBySlug(ctx, "admin")
	require.NoError(t, err)
	require.Contains(t, perms(admin.ID), "accounts:privacy")
	for _, slug := range []string{"manager", "agent"} {
		role, err := st.GetRoleBySlug(ctx, slug)
		require.NoError(t, err)
		require.NotContains(t, perms(role.ID), "accounts:privacy", "%s must not gain privacy implicitly", slug)
	}
	require.NotContains(t, perms(custom.ID), "accounts:privacy",
		"custom accounts:write role must not gain privacy implicitly")
}
