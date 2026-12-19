package service

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 17 (Instinct on #284), previously unverified: crash /
// failure between saving the phone row and the LID row while
// restoring a pre-027 STOP file record (both forms are written).
// Simulated with a trigger that aborts the LID-row insert after
// the phone row finalized — the entry must stay in the outbox,
// suppression must never lapse, and after close/reopen (process
// restart) + recovery the restore completes with both rows,
// scope and instant preserved. Fake data only; gate locked.
func TestBlastRound17CrashBetweenPhoneAndLIDRestoreRows(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gowa-lite.db")
	st, err := store.OpenLiteDB(dbPath)
	require.NoError(t, err)
	plan, err := st.CreatePlan(ctx, &store.Plan{Name: "round17-crash"})
	require.NoError(t, err)
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Round17 Co", PlanID: plan.ID})
	require.NoError(t, err)
	tenantID := tenant.ID

	phone, lid := "966500000001", "555001001"
	deviceID := "1111111111@s.whatsapp.net"
	stoppedAt := time.Now().UTC().Add(-2 * time.Hour).Unix()
	outboxPath := filepath.Join(dir, blastStopOutboxFileName)
	line := `{"tenant_id":"` + tenantID + `","key":"` + phone + `","phone":"` + phone +
		`","lid":"` + lid + `","keyword":"stop","fingerprint":"fp-r17-crash","link_evidence":true,` +
		`"device_id":"` + deviceID + `","stopped_at_unix":` +
		strconv.FormatInt(stoppedAt, 10) + `}` + "\n"
	require.NoError(t, os.WriteFile(outboxPath, []byte(line), 0o600))

	// Newer consent: must never lift before re-proof, crash or not.
	_, err = st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, ?, ?)`,
		tenantID, phone, stoppedAt+3600, stoppedAt+3600, stoppedAt+3600)
	require.NoError(t, err)

	// Inject failure on the SECOND row save (LID form).
	_, err = st.ExecForTest(ctx, `
CREATE TRIGGER r17_fail_lid_insert BEFORE INSERT ON blast_opt_out_pending
WHEN NEW.phone_key LIKE 'lid:%'
BEGIN SELECT RAISE(ABORT, 'injected crash between phone and LID rows'); END`)
	require.NoError(t, err)

	applied, unresolvedCount, err := replayBlastStopOutboxFileStatus(ctx, st)
	require.NoError(t, err)
	require.Zero(t, applied, "entry not applied while the LID row cannot save")
	require.Equal(t, 1, unresolvedCount, "entry kept for retry, never dropped")
	_, statErr := os.Stat(outboxPath)
	require.NoError(t, statErr, "outbox entry survives the failed restore")

	// Phone row landed; suppression + device pause never lapse.
	phoneRow, err := st.GetBlastOptOut(ctx, tenantID, phone)
	require.NoError(t, err, "phone-form row saved before the failure")
	require.Equal(t, stoppedAt, phoneRow.CreatedAt.Unix())
	require.Equal(t, deviceID, phoneRow.DeviceID)
	optedOut, err := blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, optedOut, "STOP binds after the mid-restore failure")
	filePause, err := blastFileUnresolvedLID(ctx, st, tenantID, "", deviceID)
	require.NoError(t, err)
	require.True(t, filePause, "device pause stands via the surviving file entry")

	// Process restart: close + reopen the same DB directory.
	require.NoError(t, st.Close())
	st, err = store.OpenLiteDB(dbPath)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	optedOut, err = blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, optedOut, "STOP not lost across reopen")
	filePause, err = blastFileUnresolvedLID(ctx, st, tenantID, "", deviceID)
	require.NoError(t, err)
	require.True(t, filePause, "device pause not lost across reopen")

	// Recovery: failure cleared, replay completes both forms.
	_, err = st.ExecForTest(ctx, `DROP TRIGGER r17_fail_lid_insert`)
	require.NoError(t, err)
	applied, unresolvedCount, err = replayBlastStopOutboxFileStatus(ctx, st)
	require.NoError(t, err)
	require.Equal(t, 1, applied)
	require.Zero(t, unresolvedCount)
	_, statErr = os.Stat(outboxPath)
	require.True(t, os.IsNotExist(statErr), "outbox drained after recovery")

	lidRow, err := st.GetBlastOptOut(ctx, tenantID, "lid:"+lid)
	require.NoError(t, err, "LID-form row restored after recovery")
	require.Equal(t, stoppedAt, lidRow.CreatedAt.Unix(), "original instant preserved")
	require.Equal(t, deviceID, lidRow.DeviceID, "device scope preserved")
	phoneRow, err = st.GetBlastOptOut(ctx, tenantID, phone)
	require.NoError(t, err)
	require.Equal(t, stoppedAt, phoneRow.CreatedAt.Unix())
	pause, err := st.BlastUnresolvedLIDOptOut(ctx, tenantID, "", deviceID)
	require.NoError(t, err)
	require.True(t, pause, "DB device pause stands after completed restore")
	optedOut, err = blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, optedOut, "newer consent still does not lift before re-proof")
}
