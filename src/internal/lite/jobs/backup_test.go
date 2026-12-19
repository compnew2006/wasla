// PR15 (backups): scheduled + pre-migration backup of gowa-lite.db,
// ported from Lite scripts/backup-db.ts (VACUUM INTO + integrity_check,
// never a bare copy) and server/db/migrate-multi-gateway.ts
// (makeBackup) + server.ts (6h maintenance tick). Tests run against
// real temp DBs — no mocks.
package jobs_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"errors"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/jobs"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/stretchr/testify/require"
)

// backupFileNames lists the files in dir.
func backupFileNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// TestBackupCreatesRestorableFile: BackupNow writes a file into
// <dbDir>/backups that verifies (integrity ok, row counts equal) and
// restores to an equal DB when opened as a Lite store.
func TestBackupCreatesRestorableFile(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant")
	ctx := context.Background()
	require.NoError(t, st.SetSetting(ctx, ids[0], "inbox_policy", `{"unassigned_reply_policy":"require_claim","closed_reply_policy":"block"}`))
	dbPath := st.Path()
	destDir := filepath.Join(filepath.Dir(dbPath), "backups")

	result, err := jobs.BackupDatabase(dbPath, destDir)
	require.NoError(t, err)
	require.NotEmpty(t, result.Path)
	require.Equal(t, "ok", result.Integrity)
	require.NotEmpty(t, result.SHA256)
	require.Equal(t, 1, result.RowCounts["settings"])

	// Restore: open the backup file as a Lite store and compare.
	restoredPath := filepath.Join(t.TempDir(), "restored.db")
	require.NoError(t, copyFile(t, result.Path, restoredPath))
	restored, err := store.OpenLiteDB(restoredPath)
	require.NoError(t, err)
	defer func() { _ = restored.Close() }()
	tenants, err := restored.ListTenants(ctx)
	require.NoError(t, err)
	require.Len(t, tenants, 1)
	val, ok, err := restored.GetSetting(ctx, ids[0], "inbox_policy")
	require.NoError(t, err)
	require.True(t, ok)
	require.Contains(t, val, "require_claim")
}

// TestBackupFilenameUsesRealMilliseconds (fix round 1, M4): the stamp
// carries the real milliseconds (Lite backup-db.ts) — two backups in
// the same second with the same label must not collide.
func TestBackupFilenameUsesRealMilliseconds(t *testing.T) {
	st, _ := openDedupStore(t, "Tenant")
	dbPath := st.Path()
	destDir := filepath.Join(filepath.Dir(dbPath), "backups")

	at := func(ms int) func() time.Time {
		return func() time.Time {
			return time.Date(2026, 12, 11, 10, 0, 0, ms*int(time.Millisecond), time.UTC)
		}
	}
	first, err := jobs.BackupDatabase(dbPath, destDir, jobs.WithBackupLabel("periodic"), jobs.WithBackupNow(at(123)))
	require.NoError(t, err)
	require.Contains(t, filepath.Base(first.Path), "2026-12-11T10-00-00-123Z")
	second, err := jobs.BackupDatabase(dbPath, destDir, jobs.WithBackupLabel("periodic"), jobs.WithBackupNow(at(456)))
	require.NoError(t, err, "same-second backup with different ms must not collide")
	require.Contains(t, filepath.Base(second.Path), "2026-12-11T10-00-00-456Z")
	require.NotEqual(t, first.Path, second.Path)
}

var errTestHookFailed = errors.New("test hook failed")

func copyFile(t *testing.T, src, dst string) error {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o600)
}

// TestBackupRestoreKeepsTenantBoundaries: after a backup/restore
// round-trip, tenant A's data is still invisible to tenant B.
func TestBackupRestoreKeepsTenantBoundaries(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant A", "Tenant B")
	ctx := context.Background()
	require.NoError(t, st.SetSetting(ctx, ids[0], "secret-a", "aaa"))
	require.NoError(t, st.SetSetting(ctx, ids[1], "secret-b", "bbb"))
	dbPath := st.Path()
	destDir := filepath.Join(filepath.Dir(dbPath), "backups")

	result, err := jobs.BackupDatabase(dbPath, destDir)
	require.NoError(t, err)

	restoredPath := filepath.Join(t.TempDir(), "restored.db")
	require.NoError(t, copyFile(t, result.Path, restoredPath))
	restored, err := store.OpenLiteDB(restoredPath)
	require.NoError(t, err)
	defer func() { _ = restored.Close() }()

	// Tenant A sees its own key, not B's; tenant B sees its own, not A's.
	_, ok, err := restored.GetSetting(ctx, ids[0], "secret-b")
	require.NoError(t, err)
	require.False(t, ok, "tenant B's setting must be invisible to tenant A after restore")
	_, ok, err = restored.GetSetting(ctx, ids[1], "secret-a")
	require.NoError(t, err)
	require.False(t, ok, "tenant A's setting must be invisible to tenant B after restore")
	val, ok, err := restored.GetSetting(ctx, ids[0], "secret-a")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "aaa", val)
}

// TestBackupUnderWriteLoad: a backup taken while settings are being
// written concurrently still verifies — VACUUM INTO reads through
// the pager, a bare copy would risk a corrupt snapshot.
func TestBackupUnderWriteLoad(t *testing.T) {
	st, ids := openDedupStore(t, "Tenant")
	ctx := context.Background()
	dbPath := st.Path()
	destDir := filepath.Join(filepath.Dir(dbPath), "backups")

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		i := 0
		for {
			select {
			case <-done:
				return
			default:
				_ = st.SetSetting(ctx, ids[0], "load-key", "v")
				i++
				_ = i
			}
		}
	}()
	result, err := jobs.BackupDatabase(dbPath, destDir)
	close(done)
	wg.Wait()
	require.NoError(t, err)
	require.True(t, jobs.VerifyBackup(result.Path, nil), "backup taken under write load must verify")
}

// TestPruneBackups: periodic backups live 7 days, pre-migration
// backups 30 days; unknown labels and non-matching files are kept.
func TestPruneBackups(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	stamp := func(d time.Duration) string {
		return now.Add(-d).Format("2006-01-02T15-04-05-000Z")
	}
	writeBackup := func(name string, age time.Duration) {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
		mtime := now.Add(-age)
		require.NoError(t, os.Chtimes(p, mtime, mtime))
	}
	writeBackup("gowa-lite.db.periodic-"+stamp(8*24*time.Hour)+".bak.db", 8*24*time.Hour)
	writeBackup("gowa-lite.db.periodic-"+stamp(1*time.Hour)+".bak.db", 1*time.Hour)
	writeBackup("gowa-lite.db.pre-migration-"+stamp(10*24*time.Hour)+".bak.db", 10*24*time.Hour)
	writeBackup("gowa-lite.db.pre-migration-"+stamp(40*24*time.Hour)+".bak.db", 40*24*time.Hour)
	writeBackup("gowa-lite.db.other-"+stamp(400*24*time.Hour)+".bak.db", 400*24*time.Hour)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("keep"), 0o644))

	deleted, kept := jobs.PruneBackups(dir, now)
	require.ElementsMatch(t, []string{
		"gowa-lite.db.periodic-" + stamp(8*24*time.Hour) + ".bak.db",
		"gowa-lite.db.pre-migration-" + stamp(40*24*time.Hour) + ".bak.db",
	}, deleted)
	require.Equal(t, 4, kept)
	require.Len(t, backupFileNames(t, dir), 4)
}

// TestBackupJobTick: the 6h job writes a periodic backup on its tick.
func TestBackupJobTick(t *testing.T) {
	st, _ := openDedupStore(t, "Tenant")
	dbPath := st.Path()
	destDir := filepath.Join(filepath.Dir(dbPath), "backups")
	job := jobs.NewBackupJob(dbPath,
		jobs.WithBackupInterval(30*time.Millisecond),
		jobs.WithBackupStartupDelay(5*time.Millisecond))
	stop := job.Start(context.Background())
	defer stop()
	require.Eventually(t, func() bool {
		entries, err := os.ReadDir(destDir)
		return err == nil && len(entries) > 0
	}, 5*time.Second, 10*time.Millisecond, "no periodic backup appeared on schedule tick")
}

// TestPreMigrationHookRunsBeforeMigrations: the hook registered in
// the store runs before the first migration transaction — at hook
// time no migration version is recorded yet — and a hook error aborts
// the open before any migration applies.
func TestPreMigrationHookRunsBeforeMigrations(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gowa-lite.db")

	// The hook observes the pre-migration state, then takes the real
	// pre-migration backup.
	oldHook := store.MigrationBackupHook
	t.Cleanup(func() { store.MigrationBackupHook = oldHook })
	var observedVersion int
	var observedErr error
	store.MigrationBackupHook = func(path string, version int, name string) error {
		db, err := sql.Open(sqlite.DriverName, sqlite.FormatChatStorageURI("file:"+path, true, true))
		if err != nil {
			observedErr = err
			return err
		}
		defer func() { _ = db.Close() }()
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil {
			observedErr = err
			return err
		}
		observedVersion = count
		return jobs.BackupBeforeMigration(path, version, name)
	}
	st, err := store.OpenLiteDB(dbPath)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	require.NoError(t, observedErr)
	require.Equal(t, 0, observedVersion, "hook must run before any migration is recorded")
	require.Equal(t, 28, mustSchemaVersion(t, st))
	names := backupFileNames(t, filepath.Join(dir, "backups"))
	require.Len(t, names, 1, "exactly one pre-migration backup, got %v", names)
	require.Contains(t, names[0], ".pre-migration-")

	// A failing hook aborts the open before any migration applies.
	dbPath2 := filepath.Join(dir, "gowa-lite-2.db")
	store.MigrationBackupHook = func(string, int, string) error {
		return errTestHookFailed
	}
	_, err = store.OpenLiteDB(dbPath2)
	require.Error(t, err)
	// The failed open applied zero migrations: the file still holds
	// an empty schema_migrations table (fix round 1, M5).
	failed, err := sql.Open(sqlite.DriverName, sqlite.FormatChatStorageURI("file:"+dbPath2, true, true))
	require.NoError(t, err)
	var applied int
	require.NoError(t, failed.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&applied))
	require.NoError(t, failed.Close())
	require.Equal(t, 0, applied, "failing hook must leave zero migrations applied")
	// Re-open with no hook: the failed open applied nothing, so the
	// full migration run still succeeds from scratch.
	store.MigrationBackupHook = nil
	st2, err := store.OpenLiteDB(dbPath2)
	require.NoError(t, err)
	defer func() { _ = st2.Close() }()
	require.Equal(t, 28, mustSchemaVersion(t, st2))
}

func mustSchemaVersion(t *testing.T, st *store.Store) int {
	t.Helper()
	v, err := st.SchemaVersion(context.Background())
	require.NoError(t, err)
	return v
}
