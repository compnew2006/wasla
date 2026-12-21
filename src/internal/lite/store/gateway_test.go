package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func TestGatewayConnectionStoreIsTenantScoped(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	// Migration 003 created the PR4 tables.
	version, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 29, version)

	tenantA, tenantB := "tnt_aaa", "tnt_bbb"
	for _, id := range []string{tenantA, tenantB} {
		_, err := st.CreateTenant(ctx, &store.Tenant{ID: id, Name: "Tenant " + id})
		require.NoError(t, err)
	}
	connA, err := st.CreateGatewayConnection(ctx, &store.GatewayConnection{
		TenantID: tenantA, Name: "Main", URL: "http://127.0.0.1:3000/",
		Username: "u", PasswordEnc: "enc:v1:x", Enabled: true, Status: "unknown",
	})
	require.NoError(t, err)
	require.NotEmpty(t, connA.ID)

	// Same name in another tenant is fine (uniqueness is per tenant).
	_, err = st.CreateGatewayConnection(ctx, &store.GatewayConnection{
		TenantID: tenantB, Name: "Main", URL: "http://127.0.0.1:3001/",
		Enabled: true, Status: "unknown",
	})
	require.NoError(t, err)

	// Same name twice in one tenant → name-taken.
	_, err = st.CreateGatewayConnection(ctx, &store.GatewayConnection{
		TenantID: tenantA, Name: "Main", URL: "http://127.0.0.1:3002/",
		Enabled: true, Status: "unknown",
	})
	require.ErrorIs(t, err, store.ErrConnectionNameTaken)

	// Cross-tenant reads are ErrNotFound, never a leak.
	_, err = st.GetGatewayConnection(ctx, tenantB, connA.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = st.GetGatewayConnectionByName(ctx, tenantB, "Main")
	require.NoError(t, err, "tenant B has its own 'Main'")

	listA, err := st.ListGatewayConnections(ctx, tenantA)
	require.NoError(t, err)
	require.Len(t, listA, 1)
	listB, err := st.ListGatewayConnections(ctx, tenantB)
	require.NoError(t, err)
	require.Len(t, listB, 1)

	// Status + enabled setters (Lite: 'unknown' on re-enable, 'disabled' on disable).
	updated, err := st.SetGatewayConnectionStatus(ctx, tenantA, connA.ID, "connected", "")
	require.NoError(t, err)
	require.Equal(t, "connected", updated.Status)
	updated, err = st.SetGatewayConnectionEnabled(ctx, tenantA, connA.ID, false)
	require.NoError(t, err)
	require.False(t, updated.Enabled)
	require.Equal(t, "disabled", updated.Status)
	updated, err = st.SetGatewayConnectionEnabled(ctx, tenantA, connA.ID, true)
	require.NoError(t, err)
	require.True(t, updated.Enabled)
	require.Equal(t, "unknown", updated.Status)

	// Cross-tenant writes are ErrNotFound too.
	require.ErrorIs(t, st.DeleteGatewayConnection(ctx, tenantB, connA.ID), store.ErrNotFound)
	require.NoError(t, st.DeleteGatewayConnection(ctx, tenantA, connA.ID))
	_, err = st.GetGatewayConnection(ctx, tenantA, connA.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestDeviceAliasIsTenantScoped(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	_, err = st.CreateTenant(ctx, &store.Tenant{ID: "tnt_aaa", Name: "Tenant A"})
	require.NoError(t, err)
	_, err = st.CreateTenant(ctx, &store.Tenant{ID: "tnt_bbb", Name: "Tenant B"})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, "dev-1", "tnt_aaa", "Old"))
	require.NoError(t, st.SetDeviceAlias(ctx, "dev-1", "tnt_aaa", "New"))
	mappings, err := st.ListDevicesByTenant(ctx, "tnt_aaa")
	require.NoError(t, err)
	require.Len(t, mappings, 1)
	require.Equal(t, "New", mappings[0].Alias)

	// Another tenant cannot rewrite the alias (and learns nothing).
	require.ErrorIs(t, st.SetDeviceAlias(ctx, "dev-1", "tnt_bbb", "Hijack"), store.ErrNotFound)
	mappings, err = st.ListDevicesByTenant(ctx, "tnt_aaa")
	require.NoError(t, err)
	require.Equal(t, "New", mappings[0].Alias)
}
