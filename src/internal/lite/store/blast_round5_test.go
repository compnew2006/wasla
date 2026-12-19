package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 5 store guarantees: actor role checked inside the write
// transaction (campaign create, preview proof, campaign return
// re-authorization), and the first STOP instant for a fingerprint
// wins across copies recorded under different identity keys.

func TestBlastRound5StoreWriteTxRoleCheck(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Atomic Co"})
	require.NoError(t, err)
	admin, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "atomic-super", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, "dev-1", tenant.ID, ""))
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	// Demote, then attempt every actor write: all refuse, no rows.
	_, err = st.ExecForTest(ctx,
		`UPDATE users SET role = 'admin', tenant_id = ? WHERE id = ?`, tenant.ID, admin.ID)
	require.NoError(t, err)
	campaign := &store.BlastCampaign{
		TenantID: tenant.ID, DeviceID: "dev-1", Name: "Promo", Template: "Hi",
		Status: "running", IntervalSeconds: 60, NextSendAt: &now,
		CreatedBy: admin.ID, IdempotencyKey: "atomic-1", ContentHash: "h", TotalCount: 0,
	}
	err = st.CreateBlastCampaign(ctx, admin.ID, campaign, nil, nil, nil)
	require.ErrorIs(t, err, store.ErrBlastActorNotSuperAdmin)
	total, err := st.CountBlastCampaigns(ctx, tenant.ID)
	require.NoError(t, err)
	require.Zero(t, total, "demoted actor create writes nothing")

	err = st.CreateBlastPreview(ctx, tenant.ID, "tok", store.BlastPreviewRecord{
		TenantID: tenant.ID, ActorUserID: admin.ID, DraftHash: "h",
		DeviceID: "dev-1", IntervalSeconds: 60,
		CreatedAt: now, ExpiresAt: now.Add(30 * time.Minute),
	})
	require.ErrorIs(t, err, store.ErrBlastActorNotSuperAdmin)
	_, err = st.GetBlastPreview(ctx, tenant.ID, "tok")
	require.ErrorIs(t, err, store.ErrNotFound, "demoted actor preview proof writes nothing")

	// Restore, create, demote again: return re-authorization and
	// transition both refuse inside their transactions.
	_, err = st.ExecForTest(ctx,
		`UPDATE users SET role = 'super_admin', tenant_id = NULL WHERE id = ?`, admin.ID)
	require.NoError(t, err)
	require.NoError(t, st.CreateBlastCampaign(ctx, admin.ID, campaign, nil, nil, nil))
	fresh, err := st.ReauthorizeBlastCampaignReturn(ctx, tenant.ID, campaign.ID, admin.ID)
	require.NoError(t, err)
	require.Equal(t, campaign.ID, fresh.ID)

	_, err = st.ExecForTest(ctx,
		`UPDATE users SET is_active = 0 WHERE id = ?`, admin.ID)
	require.NoError(t, err)
	_, err = st.ReauthorizeBlastCampaignReturn(ctx, tenant.ID, campaign.ID, admin.ID)
	require.ErrorIs(t, err, store.ErrBlastActorNotSuperAdmin,
		"deactivated actor return re-authorization refuses")
	moved, err := st.TransitionBlastCampaign(ctx, tenant.ID, campaign.ID,
		[]string{"running"}, "paused", nil, false,
		store.BlastAuditEntry{ActorUserID: admin.ID, Action: "campaign_paused", CreatedAt: now})
	require.ErrorIs(t, err, store.ErrBlastActorNotSuperAdmin)
	require.False(t, moved)
	got, err := st.GetBlastCampaign(ctx, tenant.ID, campaign.ID)
	require.NoError(t, err)
	require.Equal(t, "running", got.Status, "demoted actor transition writes nothing")
}

// First instant wins even when the two copies resolved identity
// differently: DB copy phone-keyed at t2 finalized, file copy
// LID-keyed at t1 replayed after the link is known — tombstone,
// pending and opt-out rows all end at t1.
func TestBlastRound5FirstInstantAcrossIdentityKeys(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "First Instant Co"})
	require.NoError(t, err)
	phone, lid := "966500000001", "123456789"
	t1 := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(2 * time.Hour)

	// DB copy first (phone-keyed, receipt stamp t2), finalized.
	require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, tenant.ID,
		phone, "stop", "fp-cross-key", "dev-1", "", t2))
	_, err = st.FinalizeBlastOptOutPending(ctx, tenant.ID, phone)
	require.NoError(t, err)

	// Link learned, then the earlier file copy (LID-keyed, t1)
	// replays: record + finalize under the LID key.
	require.NoError(t, st.LinkBlastLID(ctx, tenant.ID, phone, lid))
	require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, tenant.ID,
		"lid:"+lid, "stop", "fp-cross-key", "dev-1", "", t1))
	_, err = st.FinalizeBlastOptOutPending(ctx, tenant.ID, "lid:"+lid)
	require.NoError(t, err)

	stops, _, err := st.BlastLatestStopTimes(ctx, tenant.ID, []string{phone})
	require.NoError(t, err)
	require.Equal(t, t1.Unix(), stops[phone].Unix(),
		"latest stop is the first instant, not the t2 receipt stamp")
	row, err := st.GetBlastOptOut(ctx, tenant.ID, phone)
	require.NoError(t, err)
	require.Equal(t, t1.Unix(), row.CreatedAt.Unix(), "phone row lowered to t1")
	row, err = st.GetBlastOptOut(ctx, tenant.ID, "lid:"+lid)
	require.NoError(t, err)
	require.Equal(t, t1.Unix(), row.CreatedAt.Unix(), "LID row at t1")
}
