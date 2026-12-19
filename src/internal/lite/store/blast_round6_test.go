package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 6 store guarantees: opt-out add/remove verify the actor
// inside the write transaction (demotion = zero writes), and a
// STOP event redelivered under a different fingerprint form
// (same message-id suffix, overlapping identity keys) keeps its
// first instant.

func TestBlastRound6StoreOptOutWriteTxRoleCheck(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Atomic OptOut Co"})
	require.NoError(t, err)
	admin, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "atomic-optout-super", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	phone := "966500000001"

	// Demoted: add refuses, no opt-out row, no tombstone effect.
	_, err = st.ExecForTest(ctx,
		`UPDATE users SET role = 'admin', tenant_id = ? WHERE id = ?`, tenant.ID, admin.ID)
	require.NoError(t, err)
	_, err = st.AddBlastOptOut(ctx, store.BlastOptOut{
		TenantID: tenant.ID, Phone: phone, Source: "manual", CreatedAt: now,
	}, admin.ID)
	require.ErrorIs(t, err, store.ErrBlastActorNotSuperAdmin)
	_, err = st.GetBlastOptOut(ctx, tenant.ID, phone)
	require.ErrorIs(t, err, store.ErrNotFound, "demoted actor add-opt-out writes nothing")
	stops, _, err := st.BlastLatestStopTimes(ctx, tenant.ID, []string{phone})
	require.NoError(t, err)
	require.True(t, stops[phone].IsZero(), "no tombstone from a refused add")

	// Restore: add + newer consent, demote again: remove refuses
	// and the row remains.
	_, err = st.ExecForTest(ctx,
		`UPDATE users SET role = 'super_admin', tenant_id = NULL WHERE id = ?`, admin.ID)
	require.NoError(t, err)
	created, err := st.AddBlastOptOut(ctx, store.BlastOptOut{
		TenantID: tenant.ID, Phone: phone, Source: "manual", CreatedAt: now,
	}, admin.ID)
	require.NoError(t, err)
	require.True(t, created)
	consentAt := now.Add(time.Hour)
	_, err = st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, recorded_by, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, ?, ?, ?)`,
		tenant.ID, phone, consentAt.Unix(), admin.ID, consentAt.Unix(), consentAt.Unix())
	require.NoError(t, err)
	_, err = st.ExecForTest(ctx,
		`UPDATE users SET role = 'admin', tenant_id = ? WHERE id = ?`, tenant.ID, admin.ID)
	require.NoError(t, err)
	err = st.DeleteBlastOptOut(ctx, tenant.ID, phone, admin.ID)
	require.ErrorIs(t, err, store.ErrBlastActorNotSuperAdmin)
	row, err := st.GetBlastOptOut(ctx, tenant.ID, phone)
	require.NoError(t, err)
	require.Equal(t, phone, row.Phone, "demoted actor remove-opt-out writes nothing")
}

// Same message id, different fingerprint forms: first copy
// LID-keyed with the LID-form fingerprint at t1; link learned;
// redelivery phone-keyed with the phone-form fingerprint at t2
// (receipt stamp). First instant t1 wins for the latest-stop
// decision.
func TestBlastRound6StoreSameEventDifferentFingerprintForm(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Same Event Co"})
	require.NoError(t, err)
	phone, lid := "966500000001", "123456789"
	t1 := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(2 * time.Hour)

	require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, tenant.ID,
		"lid:"+lid, "stop", "::dev-1::"+lid+"@lid::msg-form-1", "dev-1", "", t1))
	_, err = st.FinalizeBlastOptOutPending(ctx, tenant.ID, "lid:"+lid)
	require.NoError(t, err)

	require.NoError(t, st.LinkBlastLID(ctx, tenant.ID, phone, lid))
	require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, tenant.ID,
		phone, "stop", "::dev-1::"+phone+"@s.whatsapp.net::msg-form-1", "dev-1", "", t2))
	at, ok, err := st.BlastPendingStopAt(ctx, tenant.ID, phone)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, t1.Unix(), at.Unix(),
		"pending row carries the first instant, not the redelivery receipt stamp")
	_, err = st.FinalizeBlastOptOutPending(ctx, tenant.ID, phone)
	require.NoError(t, err)

	stops, _, err := st.BlastLatestStopTimes(ctx, tenant.ID, []string{phone})
	require.NoError(t, err)
	require.Equal(t, t1.Unix(), stops[phone].Unix(),
		"latest stop is the first instant across fingerprint forms")

	// A genuinely new STOP (different message id) at t2 still
	// outranks: first-instant dedup is per event, not per person.
	require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, tenant.ID,
		phone, "stop", "::dev-1::"+phone+"@s.whatsapp.net::msg-form-2", "dev-1", "", t2))
	_, err = st.FinalizeBlastOptOutPending(ctx, tenant.ID, phone)
	require.NoError(t, err)
	stops, _, err = st.BlastLatestStopTimes(ctx, tenant.ID, []string{phone})
	require.NoError(t, err)
	require.Equal(t, t2.Unix(), stops[phone].Unix(), "new STOP event stamps its own instant")
}
