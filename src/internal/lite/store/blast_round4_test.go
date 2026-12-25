package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 4 operational test: upgrade 023 -> 024 with live Blast
// data (campaign, recipient, opt-in, opt-out, pending STOP)
// preserves everything, backfills pending stopped_at from
// created_at, and creates the preview-proof table. Blast stays
// closed (plan flags untouched by the migration).
func TestBlastUpgradeV23ToV24PreservesData(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	tenant, campaign, recipient := blastStoreCampaign(t, st)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, tenant.ID,
		"966500000777", "stop", "fp-v23", "dev-1", "", now.Add(-time.Hour)))
	created, err := st.AddBlastOptOut(ctx, store.BlastOptOut{
		TenantID: tenant.ID, Phone: "966500000888", Source: "manual",
		CreatedAt: now.Add(-2 * time.Hour),
	}, campaign.CreatedBy)
	require.NoError(t, err)
	require.True(t, created)

	// Roll back to the v23 shape, keeping the data.
	for _, q := range []string{
		"DROP TABLE blast_previews",
		"ALTER TABLE blast_opt_ins DROP COLUMN csv_row_hash",
		"ALTER TABLE blast_opt_ins DROP COLUMN uploaded_at",
		"ALTER TABLE blast_opt_out_pending DROP COLUMN stopped_at",
		"ALTER TABLE blast_lid_links DROP COLUMN evidence",
		"ALTER TABLE cached_messages DROP COLUMN pair_evidence",
		"ALTER TABLE cached_messages DROP COLUMN sender_alt_jid",
		"ALTER TABLE pending_away_replies DROP COLUMN claimed_at",
		"DELETE FROM schema_migrations WHERE version IN (24, 25, 26, 27, 28, 29, 30, 31)",
	} {
		_, err := st.ExecForTest(ctx, q)
		require.NoError(t, err, q)
	}
	version, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 23, version)
	require.NoError(t, st.Close())

	// Upgrade by reopening (twice: restart is a no-op).
	for i := 0; i < 2; i++ {
		st, err = store.OpenLiteDB(path)
		require.NoError(t, err)
		version, err = st.SchemaVersion(ctx)
		require.NoError(t, err)
		require.Equal(t, 31, version)
		got, err := st.GetBlastCampaign(ctx, tenant.ID, campaign.ID)
		require.NoError(t, err)
		require.Equal(t, "Promo", got.Name)
		recipients, total, err := st.ListBlastRecipients(ctx, tenant.ID, campaign.ID, 10, 0)
		require.NoError(t, err)
		require.Equal(t, 1, total)
		require.Equal(t, recipient.Phone, recipients[0].Phone)
		optOut, err := st.GetBlastOptOut(ctx, tenant.ID, "966500000888")
		require.NoError(t, err)
		require.Equal(t, "manual", optOut.Source)
		// Pending STOP survived with stopped_at backfilled.
		done, err := st.FinalizeBlastOptOutPending(ctx, tenant.ID, "966500000777")
		require.NoError(t, err)
		if i == 0 {
			require.True(t, done, "pending STOP from v23 finalizes after upgrade")
			row, err := st.GetBlastOptOut(ctx, tenant.ID, "966500000777")
			require.NoError(t, err)
			require.False(t, row.CreatedAt.IsZero())
		}
		require.NoError(t, st.Close())
	}
}
