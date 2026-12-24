package store_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/stretchr/testify/require"
)

// TestMigration016UpgradeOnExistingDB builds a pre-016 database shape
// (migrations 1–15 recorded, plans in its migration-014 shape with a
// live row, users in its pre-017 shape with a live row), then opens
// it through OpenLiteDB: migrations 016+017 must apply, the existing
// plan must survive with display defaults (hidden, no price), trial
// settings must read as the seeded defaults (disabled, 14 days, 1
// device, 3 users, quotas 0 = unlimited), and the existing user must
// survive with email "" / unverified (migration 017).
func TestMigration016UpgradeOnExistingDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	raw, err := sql.Open(sqlite.DriverName, "file:"+path)
	require.NoError(t, err)
	_, err = raw.Exec(`
CREATE TABLE schema_migrations (
  version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL);
CREATE TABLE plans (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE COLLATE NOCASE,
  max_devices INTEGER NOT NULL DEFAULT 0 CHECK(max_devices >= 0),
  max_users INTEGER NOT NULL DEFAULT 0 CHECK(max_users >= 0),
  storage_quota_bytes INTEGER NOT NULL DEFAULT 0 CHECK(storage_quota_bytes >= 0),
  duration_days INTEGER NOT NULL DEFAULT 0 CHECK(duration_days >= 0),
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  disk_quota_bytes INTEGER NOT NULL DEFAULT 0 CHECK(disk_quota_bytes >= 0)
);
INSERT INTO plans (id, name, max_devices, max_users, storage_quota_bytes,
  duration_days, created_at, updated_at, disk_quota_bytes)
VALUES ('plan_old', 'Legacy', 2, 5, 1073741824, 365, 1700000000, 1700000000, 0);
CREATE TABLE users (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  tenant_id TEXT,
  username TEXT NOT NULL UNIQUE COLLATE NOCASE,
  display_name TEXT NOT NULL DEFAULT '',
  role TEXT NOT NULL CHECK(role IN ('admin', 'agent', 'super_admin')),
  password_hash TEXT NOT NULL,
  is_active INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL,
  role_id INTEGER
);
INSERT INTO users (tenant_id, username, display_name, role, password_hash, is_active, created_at)
VALUES (NULL, 'root', 'Root', 'super_admin', 'hash', 1, 1700000000);
CREATE TABLE schedule_ownership (
  connection_id TEXT NOT NULL DEFAULT '', schedule_id TEXT NOT NULL,
  device_id TEXT NOT NULL, created_by_user_id INTEGER NOT NULL,
  created_by_name TEXT NOT NULL DEFAULT '', chat_jid TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, tenant_id TEXT NOT NULL,
  PRIMARY KEY (connection_id, schedule_id));
INSERT INTO schedule_ownership (connection_id, schedule_id, device_id,
  created_by_user_id, created_by_name, chat_jid, created_at, tenant_id)
VALUES ('', 'sch-legacy', 'dev-legacy', 1, 'Root', '628@s.whatsapp.net', 1700000000, 'tnt-legacy');
CREATE TABLE tenant_devices (
  device_id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL,
  alias TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL);
CREATE TABLE tenants (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, plan_id TEXT,
  expires_at INTEGER, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE roles (
  id INTEGER PRIMARY KEY AUTOINCREMENT, slug TEXT NOT NULL,
  name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
  is_system INTEGER NOT NULL DEFAULT 0, is_default INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
INSERT INTO roles (slug, name, is_system, created_at, updated_at)
VALUES ('admin', 'Admin', 1, 1700000000, 1700000000),
       ('manager', 'Manager', 1, 1700000000, 1700000000),
       ('agent', 'Agent', 1, 1700000000, 1700000000);
CREATE TABLE role_permissions (
  role_id INTEGER NOT NULL, permission_key TEXT NOT NULL,
  PRIMARY KEY (role_id, permission_key));
CREATE TABLE sent_message_idempotency (
  tenant_id TEXT NOT NULL, idempotency_key TEXT NOT NULL,
  user_id INTEGER NOT NULL, device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL, connection_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT 'text', status TEXT NOT NULL DEFAULT 'pending',
  result_json TEXT, created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL, expires_at INTEGER NOT NULL,
  PRIMARY KEY (tenant_id, idempotency_key));`)
	require.NoError(t, err)
	for v := 1; v <= 15; v++ {
		_, err = raw.Exec(
			"INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, 'pre016', 1700000000)", v)
		require.NoError(t, err)
	}
	require.NoError(t, raw.Close())

	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	ctx := context.Background()

	version, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 30, version)

	plan, err := st.GetPlan(ctx, "plan_old")
	require.NoError(t, err)
	require.Equal(t, "Legacy", plan.Name)
	require.Equal(t, 2, plan.MaxDevices)
	require.Empty(t, plan.NameAR)
	require.Empty(t, plan.NameEN)
	require.Empty(t, plan.FeaturesAR)
	require.Empty(t, plan.FeaturesEN)
	require.Zero(t, plan.PriceAmount)
	require.Empty(t, plan.PriceCurrency)
	require.Empty(t, plan.PricePeriod)
	require.False(t, plan.VisibleOnLanding)
	require.Zero(t, plan.SortOrder)
	require.False(t, plan.IsTrial)
	// Migration 021: the legacy plan stays Blast-closed.
	require.False(t, plan.BlastEnabled)
	require.Zero(t, plan.BlastDailyCapPerDevice)
	require.Zero(t, plan.BlastDailyCapTenant)
	require.Zero(t, plan.BlastMaxRecipientsPerCampaign)

	ts, err := st.GetTrialSettings(ctx)
	require.NoError(t, err)
	require.False(t, ts.Enabled, "trial must default to disabled")
	require.Equal(t, 14, ts.DurationDays)
	require.Equal(t, 1, ts.MaxDevices)
	require.Equal(t, 3, ts.MaxUsers)
	require.Zero(t, ts.StorageQuotaBytes)
	require.Zero(t, ts.DiskQuotaBytes)

	// Migration 018: legacy ownership row survives with unknown
	// provenance defaults (user_paused=1, next_run_at=0) for the
	// guard to classify against the backend.
	rows, err := st.ListAllScheduleOwnership(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "sch-legacy", rows[0].ScheduleID)
	require.True(t, rows[0].UserPaused)
	require.Zero(t, rows[0].NextRunAt)

	// Migration 017: existing user survives, email empty/unverified.
	root, err := st.GetUserByUsername(ctx, "root")
	require.NoError(t, err)
	require.Empty(t, root.Email)
	require.False(t, root.EmailVerified)
}

// TestTrialSettingsUpdateAndSnapshotNonRetroactive pins spec
// D-L4/D-L8: a snapshot plan freezes the terms at materialization;
// later settings changes affect only future snapshots.
func TestTrialSettingsUpdateAndSnapshotNonRetroactive(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	require.NoError(t, st.UpdateTrialSettings(ctx, &store.TrialSettings{
		Enabled: true, DurationDays: 14, MaxDevices: 1, MaxUsers: 3,
		StorageQuotaBytes: 1 << 30, DiskQuotaBytes: 2 << 30,
	}))
	ts, err := st.GetTrialSettings(ctx)
	require.NoError(t, err)
	require.True(t, ts.Enabled)
	require.Equal(t, 14, ts.DurationDays)

	first, err := st.CreateTrialPlanSnapshot(ctx, ts)
	require.NoError(t, err)
	require.True(t, first.IsTrial)
	require.False(t, first.VisibleOnLanding)
	require.Equal(t, 1, first.MaxDevices)
	require.Equal(t, 3, first.MaxUsers)
	require.Equal(t, int64(1<<30), first.StorageQuotaBytes)
	require.Equal(t, int64(2<<30), first.DiskQuotaBytes)
	require.Equal(t, 14, first.DurationDays)

	// Owner changes the offer: existing snapshot must not move.
	require.NoError(t, st.UpdateTrialSettings(ctx, &store.TrialSettings{
		Enabled: true, DurationDays: 30, MaxDevices: 5, MaxUsers: 10,
	}))
	again, err := st.GetPlan(ctx, first.ID)
	require.NoError(t, err)
	require.Equal(t, 1, again.MaxDevices, "settings change retroactively changed an existing trial plan")
	require.Equal(t, 3, again.MaxUsers)
	require.Equal(t, 14, again.DurationDays)
	require.Equal(t, int64(1<<30), again.StorageQuotaBytes)

	// A new snapshot picks up the new terms, with a distinct row/name.
	ts2, err := st.GetTrialSettings(ctx)
	require.NoError(t, err)
	second, err := st.CreateTrialPlanSnapshot(ctx, ts2)
	require.NoError(t, err)
	require.NotEqual(t, first.ID, second.ID)
	require.NotEqual(t, first.Name, second.Name)
	require.Equal(t, 5, second.MaxDevices)
	require.Equal(t, 30, second.DurationDays)
}
