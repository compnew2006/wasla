// PR15 (settings KV): per-tenant settings table (migration 013).
// Lite server/db/schema.ts:136-140 (key TEXT PRIMARY KEY, value TEXT
// NOT NULL, updated_at TEXT) adapted per-tenant — PK (tenant_id, key).
package store_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// TestSettingsKVRoundTrip: set/get/delete on the settings table.
func TestSettingsKVRoundTrip(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "KV"})
	require.NoError(t, err)

	_, ok, err := st.GetSetting(ctx, tenant.ID, "missing")
	require.NoError(t, err)
	require.False(t, ok)

	require.NoError(t, st.SetSetting(ctx, tenant.ID, "gowa_url", "http://127.0.0.1:3000"))
	val, ok, err := st.GetSetting(ctx, tenant.ID, "gowa_url")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "http://127.0.0.1:3000", val)

	// Upsert overwrites.
	require.NoError(t, st.SetSetting(ctx, tenant.ID, "gowa_url", "http://127.0.0.1:3001"))
	val, ok, err = st.GetSetting(ctx, tenant.ID, "gowa_url")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "http://127.0.0.1:3001", val)

	require.NoError(t, st.DeleteSetting(ctx, tenant.ID, "gowa_url"))
	_, ok, err = st.GetSetting(ctx, tenant.ID, "gowa_url")
	require.NoError(t, err)
	require.False(t, ok)

	// Deleting a missing key is a no-op.
	require.NoError(t, st.DeleteSetting(ctx, tenant.ID, "gowa_url"))
}

// TestSettingsKVCrossTenant: the same key under two tenants holds
// two values, and neither tenant sees the other's (R-T4: 404, never
// a leak — the store returns "not found" across tenants).
func TestSettingsKVCrossTenant(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	a, err := st.CreateTenant(ctx, &store.Tenant{Name: "A"})
	require.NoError(t, err)
	b, err := st.CreateTenant(ctx, &store.Tenant{Name: "B"})
	require.NoError(t, err)

	require.NoError(t, st.SetSetting(ctx, a.ID, "inbox_policy", `{"unassigned_reply_policy":"auto_claim"}`))
	require.NoError(t, st.SetSetting(ctx, b.ID, "inbox_policy", `{"unassigned_reply_policy":"require_claim"}`))

	valA, ok, err := st.GetSetting(ctx, a.ID, "inbox_policy")
	require.NoError(t, err)
	require.True(t, ok)
	require.Contains(t, valA, "auto_claim")
	valB, ok, err := st.GetSetting(ctx, b.ID, "inbox_policy")
	require.NoError(t, err)
	require.True(t, ok)
	require.Contains(t, valB, "require_claim")

	// Deleting under A leaves B's row alone.
	require.NoError(t, st.DeleteSetting(ctx, a.ID, "inbox_policy"))
	_, ok, err = st.GetSetting(ctx, a.ID, "inbox_policy")
	require.NoError(t, err)
	require.False(t, ok)
	_, ok, err = st.GetSetting(ctx, b.ID, "inbox_policy")
	require.NoError(t, err)
	require.True(t, ok)
}

// TestMigration013CreatesSettings: a fresh store applies migration
// 013 (settings table exists, user_preferences is NOT re-created by
// it — it already exists from migration 002).
func TestMigration013CreatesSettings(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	v, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 30, v)
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "M013"})
	require.NoError(t, err)
	require.NoError(t, st.SetSetting(ctx, tenant.ID, "k", "v"))
}
