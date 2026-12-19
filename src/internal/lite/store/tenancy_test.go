package store_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// openTestDB opens a fresh Lite DB in a temp dir. Every test gets its own
// file so tests never share state.
func openTestDB(t *testing.T) *store.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestMigrationsApplyOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	first, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	require.NoError(t, first.Close())

	// Second open on the same file must not re-apply the migrations
	// (001 tenancy + 002 auth + 003 devices/gateways + 004 inbox read
	// + 005 send/events + 006 schedules + 007 canned responses
	// + 008 roles tenant_id + 009 roles per-tenant unique
	// + 010 lifecycle + 011 business hours + 012 dedup).
	second, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = second.Close() }()

	version, err := second.SchemaVersion(context.Background())
	require.NoError(t, err)
	require.Equal(t, 28, version)
}

func TestOpenLiteDBRejectsCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	require.NoError(t, os.WriteFile(path, []byte("this is not a sqlite database"), 0o600))
	_, err := store.OpenLiteDB(path)
	require.Error(t, err, "integrity check at boot must reject a corrupt Lite DB")
}

func TestOpenLiteDBCreatesParentDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "dir", "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	require.NoError(t, st.Close())
	require.FileExists(t, path)
}

func TestPlanCRUDRoundTrip(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	created, err := st.CreatePlan(ctx, &store.Plan{
		Name:              "Starter",
		MaxDevices:        2,
		MaxUsers:          5,
		StorageQuotaBytes: 1 << 30,
		DurationDays:      365,
	})
	require.NoError(t, err)
	require.NotEmpty(t, created.ID)

	got, err := st.GetPlan(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, "Starter", got.Name)
	require.Equal(t, 2, got.MaxDevices)
	require.Equal(t, 5, got.MaxUsers)
	require.Equal(t, int64(1<<30), got.StorageQuotaBytes)
	require.Equal(t, 365, got.DurationDays)

	plans, err := st.ListPlans(ctx)
	require.NoError(t, err)
	require.Len(t, plans, 1)

	created.MaxDevices = 3
	require.NoError(t, st.UpdatePlan(ctx, created))
	got, err = st.GetPlan(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, 3, got.MaxDevices)

	require.NoError(t, st.DeletePlan(ctx, created.ID))
	_, err = st.GetPlan(ctx, created.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestTenantIsolationAtStoreLevel(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	tenantA, err := st.CreateTenant(ctx, &store.Tenant{Name: "Tenant A"})
	require.NoError(t, err)
	tenantB, err := st.CreateTenant(ctx, &store.Tenant{Name: "Tenant B"})
	require.NoError(t, err)

	// One user per tenant.
	userA, err := st.CreateUser(ctx, &store.User{
		TenantID:     &tenantA.ID,
		Username:     "admin-a",
		DisplayName:  "Admin A",
		Role:         "admin",
		PasswordHash: "hash-a",
	})
	require.NoError(t, err)
	_, err = st.CreateUser(ctx, &store.User{
		TenantID:     &tenantB.ID,
		Username:     "admin-b",
		DisplayName:  "Admin B",
		Role:         "admin",
		PasswordHash: "hash-b",
	})
	require.NoError(t, err)

	// Tenant B must not read tenant A's user through the scoped getter:
	// cross-tenant access is ErrNotFound (→ 404), never the row.
	_, err = st.GetUserByIDScoped(ctx, tenantB.ID, userA.ID)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Scoped listing shows only the owning tenant's users.
	usersA, err := st.ListUsersByTenant(ctx, tenantA.ID)
	require.NoError(t, err)
	require.Len(t, usersA, 1)
	require.Equal(t, "admin-a", usersA[0].Username)

	usersB, err := st.ListUsersByTenant(ctx, tenantB.ID)
	require.NoError(t, err)
	require.Len(t, usersB, 1)
	require.Equal(t, "admin-b", usersB[0].Username)

	// Device→tenant mapping is tenant-scoped the same way.
	require.NoError(t, st.MapDevice(ctx, "device-1", tenantA.ID, "Main"))
	owner, err := st.GetDeviceTenant(ctx, "device-1")
	require.NoError(t, err)
	require.Equal(t, tenantA.ID, owner)

	devicesA, err := st.ListDevicesByTenant(ctx, tenantA.ID)
	require.NoError(t, err)
	require.Len(t, devicesA, 1)
	devicesB, err := st.ListDevicesByTenant(ctx, tenantB.ID)
	require.NoError(t, err)
	require.Empty(t, devicesB)

	require.NoError(t, st.UnmapDevice(ctx, "device-1"))
	_, err = st.GetDeviceTenant(ctx, "device-1")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestQuotaModelReadsFromPlan(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	plan, err := st.CreatePlan(ctx, &store.Plan{
		Name: "Small", MaxDevices: 1, MaxUsers: 1, StorageQuotaBytes: 1000,
	})
	require.NoError(t, err)
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "T", PlanID: plan.ID})
	require.NoError(t, err)

	// Counts start at zero and track mapping/user creation.
	count, err := st.CountDevicesByTenant(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 0, count)
	require.NoError(t, st.MapDevice(ctx, "dev-1", tenant.ID, ""))
	count, err = st.CountDevicesByTenant(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	users, err := st.CountUsersByTenant(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 0, users)

	used, err := st.StorageUsage(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, int64(0), used)
	require.NoError(t, st.AddStorageUsage(ctx, tenant.ID, 400))
	used, err = st.StorageUsage(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, int64(400), used)
}

func TestTenantExpiryRoundTrip(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	expires := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "T", ExpiresAt: &expires})
	require.NoError(t, err)
	require.NotNil(t, tenant.ExpiresAt)
	require.True(t, tenant.ExpiresAt.Equal(expires))

	// Clearing the expiry (NULL) means "never expires".
	require.NoError(t, st.UpdateTenant(ctx, &store.Tenant{
		ID: tenant.ID, Name: "T", ExpiresAt: nil,
	}))
	got, err := st.GetTenant(ctx, tenant.ID)
	require.NoError(t, err)
	require.Nil(t, got.ExpiresAt)
}

func TestSuperAdminHasNullTenantID(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	// The platform super-admin is the ONLY user allowed a NULL tenant_id
	// (coordinator ruling on top of spec D13/R-T1).
	super, err := st.CreateUser(ctx, &store.User{
		TenantID:     nil,
		Username:     "super",
		DisplayName:  "Super Admin",
		Role:         "super_admin",
		PasswordHash: "hash",
		IsActive:     true, // C1(a): CountSuperAdmins counts ACTIVE super-admins only
	})
	require.NoError(t, err)
	require.Nil(t, super.TenantID)

	count, err := st.CountSuperAdmins(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	// A tenant admin MUST have a tenant_id: the CHECK constraint rejects
	// a NULL tenant_id for any non-super_admin role.
	_, err = st.CreateUser(ctx, &store.User{
		TenantID:     nil,
		Username:     "orphan",
		DisplayName:  "Orphan",
		Role:         "admin",
		PasswordHash: "hash",
	})
	require.Error(t, err)
}
