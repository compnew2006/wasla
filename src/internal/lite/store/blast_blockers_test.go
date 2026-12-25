package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Instinct blocker round (migration 022) store tests: non-delegable
// keys on upgrade, claim fencing, durable unknown outcome, purge
// exclusion, STOP outbox + LID links, guarded opt-out removal.
// Fake data only; nothing sends.

// TestBlastUpgradeV20ToV24PreservesDataAndStripsBlastKeys
// simulates a v20 database with live plans/tenants/users/roles
// (including a custom role wrongly holding blast keys, as 021
// allowed delegating), upgrades by reopening, and asserts: data
// preserved, Blast closed by default, blast keys stripped from
// EVERY tenant role including the system admin (023: super-admin
// only). Reopening again (restart) is a no-op.
func TestBlastUpgradeV20ToV24PreservesDataAndStripsBlastKeys(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)

	plan, err := st.CreatePlan(ctx, &store.Plan{Name: "upgrade-plan"})
	require.NoError(t, err)
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Upgrade Co", PlanID: plan.ID})
	require.NoError(t, err)
	adminRole, err := st.GetRoleBySlug(ctx, "admin")
	require.NoError(t, err)
	user, err := st.CreateUser(ctx, &store.User{
		TenantID: &tenant.ID, Username: "upgrade-admin", Role: "admin",
		RoleID: &adminRole.ID, PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	custom, err := st.CreateRole(ctx, tenant.ID, "Blast Delegates", "", "custom-blast-delegates",
		[]string{"chats:read", "blast:read", "blast:write", "blast:manage"}, false)
	require.NoError(t, err)

	// Roll the schema back to v20 shape: drop Blast tables/columns
	// and the 021/022 migration records, keep the custom role's
	// (delegated) blast keys as 021-era data would have them.
	for _, q := range []string{
		"DROP TABLE blast_previews",
		"DROP TABLE blast_stop_history",
		"DROP TABLE blast_opt_out_pending",
		"DROP TABLE blast_lid_links",
		"DROP TABLE blast_audit",
		"DROP TABLE blast_daily_usage",
		"DROP TABLE blast_opt_outs",
		"DROP TABLE blast_opt_ins",
		"DROP TABLE blast_recipients",
		"DROP TABLE blast_campaigns",
		"ALTER TABLE plans DROP COLUMN blast_enabled",
		"ALTER TABLE plans DROP COLUMN blast_daily_cap_per_device",
		"ALTER TABLE plans DROP COLUMN blast_daily_cap_tenant",
		"ALTER TABLE plans DROP COLUMN blast_max_recipients_per_campaign",
		"ALTER TABLE cached_messages DROP COLUMN pair_evidence",
		"ALTER TABLE cached_messages DROP COLUMN sender_alt_jid",
		"ALTER TABLE pending_away_replies DROP COLUMN claimed_at",
		"DELETE FROM schema_migrations WHERE version IN (21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31)",
	} {
		_, err := st.ExecForTest(ctx, q)
		require.NoError(t, err, q)
	}
	version, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 20, version)
	require.NoError(t, st.Close())

	// Upgrade + restart (open twice): no loss, Blast closed.
	for i := 0; i < 2; i++ {
		st, err = store.OpenLiteDB(path)
		require.NoError(t, err)
		version, err = st.SchemaVersion(ctx)
		require.NoError(t, err)
		require.Equal(t, 31, version)
		gotPlan, err := st.GetPlan(ctx, plan.ID)
		require.NoError(t, err)
		require.False(t, gotPlan.BlastEnabled, "blast must stay closed after upgrade")
		require.Zero(t, gotPlan.BlastDailyCapPerDevice)
		gotTenant, err := st.GetTenant(ctx, tenant.ID)
		require.NoError(t, err)
		require.Equal(t, "Upgrade Co", gotTenant.Name)
		gotUser, err := st.GetUserByID(ctx, user.ID)
		require.NoError(t, err)
		require.Equal(t, "upgrade-admin", gotUser.Username)
		// Delegated blast keys stripped; other keys kept.
		perms, err := st.GetRolePermissions(ctx, custom.ID)
		require.NoError(t, err)
		require.Contains(t, perms, "chats:read")
		for _, key := range []string{"blast:read", "blast:write", "blast:manage"} {
			require.NotContains(t, perms, key)
		}
		adminPerms, err := st.GetRolePermissions(ctx, adminRole.ID)
		require.NoError(t, err)
		for _, key := range []string{"blast:read", "blast:write", "blast:manage"} {
			require.NotContains(t, adminPerms, key, "system admin holds no blast keys (023)")
		}
		for _, slug := range []string{"manager", "agent"} {
			role, err := st.GetRoleBySlug(ctx, slug)
			require.NoError(t, err)
			rp, err := st.GetRolePermissions(ctx, role.ID)
			require.NoError(t, err)
			for _, key := range []string{"blast:read", "blast:write", "blast:manage"} {
				require.NotContains(t, rp, key, slug)
			}
		}
		require.NoError(t, st.Close())
	}
}

// blastStoreCampaign builds a tenant + super-admin creator +
// campaign with one pending recipient directly at store level.
func blastStoreCampaign(t *testing.T, st *store.Store) (*store.Tenant, *store.BlastCampaign, *store.BlastRecipient) {
	t.Helper()
	ctx := context.Background()
	plan, err := st.CreatePlan(ctx, &store.Plan{Name: "blast-store-plan",
		BlastEnabled: true, BlastDailyCapPerDevice: 10, BlastDailyCapTenant: 20,
		BlastMaxRecipientsPerCampaign: 5})
	require.NoError(t, err)
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Blast Store Co", PlanID: plan.ID})
	require.NoError(t, err)
	admin, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "blast-store-super", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, "dev-1", tenant.ID, ""))
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	campaign := &store.BlastCampaign{
		TenantID: tenant.ID, DeviceID: "dev-1", Name: "Promo", Template: "Hi",
		Status: "running", IntervalSeconds: 60, NextSendAt: &now,
		CreatedBy: admin.ID, IdempotencyKey: "k1", ContentHash: "h",
		TotalCount: 1,
	}
	recipient := &store.BlastRecipient{
		Phone: "966500000001", JID: "966500000001@s.whatsapp.net",
		VariablesJSON: "{}", OptInSource: "signup-form",
		OptInAt: now.Add(-24 * time.Hour), Status: "pending",
	}
	require.NoError(t, st.CreateBlastCampaign(ctx, admin.ID, campaign,
		[]*store.BlastRecipient{recipient}, nil, nil))
	return tenant, campaign, recipient
}

func TestBlastClaimFencingStaleWorkerRefused(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, campaign, _ := blastStoreCampaign(t, st)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	lease := 5 * time.Minute

	claimed, err := st.ClaimNextBlastRecipient(ctx, tenant.ID, campaign.ID, "worker-1", now)
	require.NoError(t, err)
	require.Equal(t, "worker-1", claimed.ClaimWorker)
	require.NotEmpty(t, claimed.ClaimToken)
	require.Equal(t, 1, claimed.ClaimEpoch)
	require.Equal(t, "blast:"+claimed.ID, claimed.SendIdempotencyKey)

	// Lease expired: the old worker can neither finish nor decide,
	// even before anyone reclaims.
	late := now.Add(lease + time.Second)
	err = st.FinishBlastRecipient(ctx, claimed, "sent", "mid-1", "", late, lease, nil)
	require.ErrorIs(t, err, store.ErrBlastFenced)
	decision, err := st.DecideBlastSend(ctx, store.BlastSendDecisionParams{
		Recipient: claimed, Now: late, Lease: lease, UsageDate: "2026-12-19",
		DeviceCap: 10, TenantCap: 20, HardDeviceCap: 500, HardTenantCap: 2000,
		NextPacingAt: late.Add(time.Minute), NextUsageDayAt: late.Add(24 * time.Hour), GateOpen: true,
	})
	require.NoError(t, err)
	require.Equal(t, "fenced", decision.Outcome)

	// Reclaim + a second worker claims; the first worker's token
	// stays fenced, the second decides "send".
	_, err = st.ReclaimStaleBlastSending(ctx, late.Add(-lease))
	require.NoError(t, err)
	claimed2, err := st.ClaimNextBlastRecipient(ctx, tenant.ID, campaign.ID, "worker-2", late)
	require.NoError(t, err)
	require.NotEqual(t, claimed.ClaimToken, claimed2.ClaimToken)
	require.Equal(t, 2, claimed2.ClaimEpoch)
	err = st.FinishBlastRecipient(ctx, claimed, "failed", "", "late", late, lease, nil)
	require.ErrorIs(t, err, store.ErrBlastFenced)
	decision, err = st.DecideBlastSend(ctx, store.BlastSendDecisionParams{
		Recipient: claimed2, Now: late, Lease: lease, UsageDate: "2026-12-19",
		DeviceCap: 10, TenantCap: 20, HardDeviceCap: 500, HardTenantCap: 2000,
		NextPacingAt: late.Add(time.Minute), NextUsageDayAt: late.Add(24 * time.Hour), GateOpen: true,
	})
	require.NoError(t, err)
	require.Equal(t, "send", decision.Outcome)
	require.Equal(t, "blast:"+claimed2.ID, decision.IdempotencyKey)
}

func TestBlastUnknownOutcomeDurableAndPurgeExclusion(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, campaign, recipient := blastStoreCampaign(t, st)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	claimed, err := st.ClaimNextBlastRecipient(ctx, tenant.ID, campaign.ID, "worker-1", now)
	require.NoError(t, err)
	decision, err := st.DecideBlastSend(ctx, store.BlastSendDecisionParams{
		Recipient: claimed, Now: now, Lease: 5 * time.Minute, UsageDate: "2026-12-19",
		DeviceCap: 10, TenantCap: 20, HardDeviceCap: 500, HardTenantCap: 2000,
		NextPacingAt: now.Add(time.Minute), NextUsageDayAt: now.Add(24 * time.Hour), GateOpen: true,
	})
	require.NoError(t, err)
	require.Equal(t, "send", decision.Outcome)

	// Simulate the send idempotency row, expired >24h ago, while
	// the recipient is still non-terminal: purge must keep it.
	_, err = st.ExecForTest(ctx, `
INSERT INTO sent_message_idempotency
  (tenant_id, idempotency_key, device_id, chat_jid, user_id, status, created_at, updated_at, expires_at)
VALUES (?, ?, 'dev-1', ?, 0, 'sent', ?, ?, ?)`,
		tenant.ID, decision.IdempotencyKey, recipient.JID,
		now.Add(-48*time.Hour).UnixMilli(), now.Add(-48*time.Hour).UnixMilli(),
		now.Add(-24*time.Hour).UnixMilli())
	require.NoError(t, err)
	removed, err := st.DeleteExpiredIdempotencyKeys(ctx, tenant.ID, now)
	require.NoError(t, err)
	require.Zero(t, removed, "blast key for non-terminal recipient must survive purge")

	// Outcome unknown recorded durably; a late recovery (recipient
	// somehow pending/sending again with outcome unknown) is
	// terminalized by the decision, never resent.
	require.NoError(t, st.FinishBlastRecipient(ctx, claimed, "failed", "",
		"outcome_unknown: send outcome unconfirmed, not resent", now, 5*time.Minute, nil))
	_, err = st.ExecForTest(ctx,
		"UPDATE blast_recipients SET status = 'pending' WHERE id = ?", recipient.ID)
	require.NoError(t, err)
	// Terminal now? No: pending again — purge still protects the key.
	removed, err = st.DeleteExpiredIdempotencyKeys(ctx, tenant.ID, now)
	require.NoError(t, err)
	require.Zero(t, removed)
	reclaimed, err := st.ClaimNextBlastRecipient(ctx, tenant.ID, campaign.ID, "worker-2", now.Add(48*time.Hour))
	require.NoError(t, err)
	// Campaign next_send_at was paced to now+1m; due again by +48h.
	decision, err = st.DecideBlastSend(ctx, store.BlastSendDecisionParams{
		Recipient: reclaimed, Now: now.Add(48 * time.Hour), Lease: 5 * time.Minute,
		UsageDate: "2026-12-21", DeviceCap: 10, TenantCap: 20,
		HardDeviceCap: 500, HardTenantCap: 2000,
		NextPacingAt:   now.Add(49 * time.Hour),
		NextUsageDayAt: now.Add(72 * time.Hour), GateOpen: true,
	})
	require.NoError(t, err)
	require.Equal(t, "unknown_outcome", decision.Outcome)
	got, _, err := st.ListBlastRecipients(ctx, tenant.ID, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, "failed", got[0].Status)
	require.Equal(t, "unknown", got[0].SendOutcome)
	// Recipient terminal: blast keys are STILL never purged — the
	// key row is part of the recipient's durable outcome record.
	removed, err = st.DeleteExpiredIdempotencyKeys(ctx, tenant.ID, now.Add(48*time.Hour))
	require.NoError(t, err)
	require.Zero(t, removed)
}

func TestBlastStopOutboxAndLIDLink(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, _, _ := blastStoreCampaign(t, st)

	// Pending STOP blocks before finalization.
	require.NoError(t, st.RecordBlastOptOutPending(ctx, tenant.ID, "lid:123456", "stop", "fp1", "dev-1", ""))
	blocked, err := st.IsBlastOptedOutForRecipient(ctx, tenant.ID, "966500000001", "966500000001@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, blocked, "unlinked LID does not match the phone yet")
	// Link learned: now the LID STOP blocks the phone recipient.
	require.NoError(t, st.LinkBlastLID(ctx, tenant.ID, "966500000001", "123456"))
	blocked, err = st.IsBlastOptedOutForRecipient(ctx, tenant.ID, "966500000001", "966500000001@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, blocked)
	phone, err := st.BlastPhoneForLID(ctx, tenant.ID, "123456")
	require.NoError(t, err)
	require.Equal(t, "966500000001", phone)
	// Preview path sees it too (latest STOP instant per phone).
	stopTimes, _, err := st.BlastLatestStopTimes(ctx, tenant.ID, []string{"966500000001", "966500000002"})
	require.NoError(t, err)
	require.False(t, stopTimes["966500000001"].IsZero())
	require.True(t, stopTimes["966500000002"].IsZero())

	// Finalize moves it into blast_opt_outs under the lid key.
	done, err := st.FinalizeBlastOptOutPending(ctx, tenant.ID, "lid:123456")
	require.NoError(t, err)
	require.True(t, done)
	row, err := st.GetBlastOptOut(ctx, tenant.ID, "lid:123456")
	require.NoError(t, err)
	require.Equal(t, "inbound_keyword", row.Source)
	blocked, err = st.IsBlastOptedOutForRecipient(ctx, tenant.ID, "966500000001", "966500000001@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, blocked)
	// Idempotent finalize.
	done, err = st.FinalizeBlastOptOutPending(ctx, tenant.ID, "lid:123456")
	require.NoError(t, err)
	require.False(t, done)
}

func TestBlastDeleteOptOutRequiresNewerOptIn(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, _, _ := blastStoreCampaign(t, st)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	_, err := st.AddBlastOptOut(ctx, store.BlastOptOut{
		TenantID: tenant.ID, Phone: "966500000001", Source: "manual", CreatedAt: now,
	}, 1)
	require.NoError(t, err)
	// No opt-in at all: refused.
	err = st.DeleteBlastOptOut(ctx, tenant.ID, "966500000001", 1)
	require.ErrorIs(t, err, store.ErrBlastOptOutRemovalRefused)
	// Older opt-in: refused.
	_, err = st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, recorded_by, created_at, updated_at)
VALUES (?, '966500000001', 'signup-form', ?, 1, ?, ?)`,
		tenant.ID, now.Add(-time.Hour).Unix(), now.Unix(), now.Unix())
	require.NoError(t, err)
	err = st.DeleteBlastOptOut(ctx, tenant.ID, "966500000001", 1)
	require.ErrorIs(t, err, store.ErrBlastOptOutRemovalRefused)
	// Strictly newer opt-in: allowed + audited.
	_, err = st.ExecForTest(ctx,
		"UPDATE blast_opt_ins SET opted_in_at = ? WHERE tenant_id = ? AND phone = '966500000001'",
		now.Add(time.Hour).Unix(), tenant.ID)
	require.NoError(t, err)
	require.NoError(t, st.DeleteBlastOptOut(ctx, tenant.ID, "966500000001", 1))
	_, err = st.GetBlastOptOut(ctx, tenant.ID, "966500000001")
	require.ErrorIs(t, err, store.ErrNotFound)
	// Absent: 404 semantics.
	err = st.DeleteBlastOptOut(ctx, tenant.ID, "966500000001", 1)
	require.ErrorIs(t, err, store.ErrNotFound)
}
