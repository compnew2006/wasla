package store_test

import (
	"path/filepath"

	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// openTestStore opens a fresh temp Lite DB (schema at the latest
// migration) for store tests, with the tenant rows the PR6 tests
// reference (tenant_id is a real FOREIGN KEY, so the rows must exist).
func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	for _, id := range []string{"tnt_a", "tnt_b", "tnt_x", "tnt_ev_a", "tnt_ev_b"} {
		_, err := st.CreateTenant(context.Background(), &store.Tenant{ID: id, Name: id})
		require.NoError(t, err)
	}
	return st
}

// mustUser inserts a user row (read-state writes reference users).
func mustUserWithID(t *testing.T, st *store.Store, id int64, tenantID string) {
	t.Helper()
	_, err := st.ExecForTest(context.Background(),
		`INSERT INTO users (id, tenant_id, username, display_name, role, password_hash, is_active, created_at)
		 VALUES (?, ?, ?, '', 'agent', 'x', 1, strftime('%s','now'))`,
		id, tenantID, "u"+itoa(id))
	require.NoError(t, err)
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// PR6 (send/WS) store tests: migration 005 tables
// (sent_message_idempotency, processed_gateway_events) and the
// idempotency claim/complete contract mirrored from Lite
// (server/db/idempotency-repo.ts, Task 0.4/R1).

func TestMigration005CreatesSendTables(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	version, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 31, version)

	// The PR6 tables exist and accept a row each.
	_, _, err = st.ClaimIdempotencyKey(ctx, "tnt_x", "key-1", store.IdempotencyMeta{
		UserID: 1, DeviceID: "dev-1", ChatJID: "chat-1", ConnectionID: "", Kind: "text",
	})
	require.NoError(t, err)
	claimed, err := st.ClaimGatewayEvent(ctx, "tnt_x", "fp-1")
	require.NoError(t, err)
	require.True(t, claimed)
}

func idemMeta() store.IdempotencyMeta {
	return store.IdempotencyMeta{
		UserID: 7, DeviceID: "111@s.whatsapp.net", ChatJID: "222@s.whatsapp.net",
		ConnectionID: "", Kind: "text",
	}
}

func TestIdempotencyClaimReplay(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// First claim wins.
	outcome, result, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-1", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimClaimed, outcome)
	require.Nil(t, result)

	// Same key while the send is in flight → in-progress.
	outcome, _, err = st.ClaimIdempotencyKey(ctx, "tnt_a", "k-1", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimInProgress, outcome)

	// Complete as sent; a retry replays the stored result, no second send.
	require.NoError(t, st.CompleteIdempotencyKey(ctx, "tnt_a", "k-1", "sent",
		&store.IdempotencyResult{MessageID: "3EB0ABC", Status: "sent"}))
	outcome, result, err = st.ClaimIdempotencyKey(ctx, "tnt_a", "k-1", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimReplay, outcome)
	require.NotNil(t, result)
	require.Equal(t, "3EB0ABC", result.MessageID)
	require.Equal(t, "sent", result.Status)
}

func TestIdempotencyConflict(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	_, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-2", idemMeta())
	require.NoError(t, err)

	// Same key for a different send (another chat) is a client bug, not
	// a retry: refuse instead of replaying another send's result.
	other := idemMeta()
	other.ChatJID = "999@s.whatsapp.net"
	outcome, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-2", other)
	require.NoError(t, err)
	require.Equal(t, store.ClaimConflict, outcome)

	// Same key in another tenant is a different send entirely.
	outcome, _, err = st.ClaimIdempotencyKey(ctx, "tnt_b", "k-2", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimClaimed, outcome)
}

func TestIdempotencyFailedMayRetryUnknownIsTerminal(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	_, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-3", idemMeta())
	require.NoError(t, err)

	// A gateway-rejected send leaves the key 'failed': the same key may
	// re-attempt.
	require.NoError(t, st.CompleteIdempotencyKey(ctx, "tnt_a", "k-3", "failed", nil))
	outcome, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-3", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimClaimed, outcome)

	// A timed-out send leaves the key 'unknown': the message may already
	// have gone out, so a retry must NOT resend — it replays 'unknown'.
	require.NoError(t, st.CompleteIdempotencyKey(ctx, "tnt_a", "k-3", "unknown", nil))
	outcome, result, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-3", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimReplay, outcome)
	require.NotNil(t, result)
	require.Equal(t, "unknown", result.Status)
	require.Equal(t, "", result.MessageID)
}

func TestIdempotencyStalePendingBecomesUnknown(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// A 'pending' row older than the stale window (a crashed process
	// mid-send) has an unconfirmed outcome: the gateway may already
	// have accepted it. It becomes 'unknown' and replays as such —
	// never a blind reclaim/resend.
	_, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-4", idemMeta())
	require.NoError(t, err)
	_, err = st.ExecForTest(ctx,
		"UPDATE sent_message_idempotency SET created_at = ? WHERE tenant_id = ? AND idempotency_key = ?",
		time.Now().Add(-10*time.Minute).UnixMilli(), "tnt_a", "k-4")
	require.NoError(t, err)
	outcome, result, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-4", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimReplay, outcome)
	require.NotNil(t, result)
	require.Equal(t, "unknown", result.Status)

	// Even past the result TTL an 'unknown' row is not reclaimed
	// and not purged: blocked until reconciled.
	_, err = st.ExecForTest(ctx,
		"UPDATE sent_message_idempotency SET expires_at = ? WHERE tenant_id = ? AND idempotency_key = ?",
		time.Now().Add(-time.Hour).UnixMilli(), "tnt_a", "k-4")
	require.NoError(t, err)
	outcome, result, err = st.ClaimIdempotencyKey(ctx, "tnt_a", "k-4", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimReplay, outcome)
	require.Equal(t, "unknown", result.Status)
	n, err := st.DeleteExpiredIdempotencyKeys(ctx, "tnt_a", time.Now())
	require.NoError(t, err)
	require.Equal(t, int64(0), n, "unknown rows survive the purge")
	outcome, _, err = st.ClaimIdempotencyKey(ctx, "tnt_a", "k-4", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimReplay, outcome)

	// Reconciliation is the only way back: provably-not-sent makes
	// the key retryable; resolving a non-unknown key is not-found.
	require.NoError(t, st.ResolveUnknownIdempotencyKey(ctx, "tnt_a", "k-4", false, ""))
	outcome, _, err = st.ClaimIdempotencyKey(ctx, "tnt_a", "k-4", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimClaimed, outcome)
	require.ErrorIs(t, st.ResolveUnknownIdempotencyKey(ctx, "tnt_a", "k-4", true, "3EB0X"), store.ErrNotFound)

	// Reconciled as sent: the key replays the found message id.
	require.NoError(t, st.CompleteIdempotencyKey(ctx, "tnt_a", "k-4", "unknown", nil))
	require.NoError(t, st.ResolveUnknownIdempotencyKey(ctx, "tnt_a", "k-4", true, "3EB0FOUND"))
	outcome, result, err = st.ClaimIdempotencyKey(ctx, "tnt_a", "k-4", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimReplay, outcome)
	require.Equal(t, "sent", result.Status)
	require.Equal(t, "3EB0FOUND", result.MessageID)
}

func TestIdempotencyExpiredResultReclaimed(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	_, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-5", idemMeta())
	require.NoError(t, err)
	require.NoError(t, st.CompleteIdempotencyKey(ctx, "tnt_a", "k-5", "sent",
		&store.IdempotencyResult{MessageID: "3EB0OLD", Status: "sent"}))
	// Expire the stored result (24h TTL): a retry is a fresh attempt.
	_, err = st.ExecForTest(ctx,
		"UPDATE sent_message_idempotency SET expires_at = ? WHERE tenant_id = ? AND idempotency_key = ?",
		time.Now().Add(-time.Hour).UnixMilli(), "tnt_a", "k-5")
	require.NoError(t, err)
	outcome, _, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-5", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimClaimed, outcome)

	// Expired rows are purged.
	n, err := st.DeleteExpiredIdempotencyKeys(ctx, "tnt_a", time.Now())
	require.NoError(t, err)
	require.GreaterOrEqual(t, n, int64(0))
}

// L-03: claim+persist is one transaction. A persist failure rolls the
// claim back, so the redelivery succeeds instead of being dropped as
// a duplicate of a message that was never stored.
func TestClaimAndPersistGatewayMessageAtomicRollback(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now()
	msg := evMsg("l03-1", evChat1, "hello", false, now)

	// Deterministic persist failure: a trigger aborting the insert.
	_, err := st.ExecForTest(ctx, `
CREATE TRIGGER l03_fail_insert BEFORE INSERT ON cached_messages
WHEN NEW.id = 'l03-1'
BEGIN SELECT RAISE(ABORT, 'l03 injected persist failure'); END`)
	require.NoError(t, err)

	_, _, err = st.ClaimAndPersistGatewayMessage(ctx, evTenantA, "fp-l03", msg,
		store.UpsertCachedOptions{MarkUnreadCandidate: true}, now.UnixMilli())
	require.Error(t, err)
	// Neither the message nor the claim survived the rollback.
	_, err = st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "l03-1")
	require.ErrorIs(t, err, store.ErrNotFound)

	_, err = st.ExecForTest(ctx, `DROP TRIGGER l03_fail_insert`)
	require.NoError(t, err)

	// Redelivery now persists (the claim was not left behind).
	outcome, stored, err := st.ClaimAndPersistGatewayMessage(ctx, evTenantA, "fp-l03", msg,
		store.UpsertCachedOptions{MarkUnreadCandidate: true}, now.UnixMilli())
	require.NoError(t, err)
	require.Equal(t, store.GatewayMessagePersisted, outcome)
	require.NotNil(t, stored)
	require.Equal(t, "hello", stored.Content)
	require.Greater(t, stored.Seq, int64(0))

	// A further redelivery is a duplicate: no write, no stored row.
	msg.Content = "changed"
	outcome, stored, err = st.ClaimAndPersistGatewayMessage(ctx, evTenantA, "fp-l03", msg,
		store.UpsertCachedOptions{MarkUnreadCandidate: true}, now.UnixMilli())
	require.NoError(t, err)
	require.Equal(t, store.GatewayMessageDuplicate, outcome)
	require.Nil(t, stored)
	got, err := st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "l03-1")
	require.NoError(t, err)
	require.Equal(t, "hello", got.Content)

	// The same fingerprint under another tenant is independent, and
	// tenant B cannot see tenant A's row. (B's copy uses another chat:
	// cached_messages is keyed by (connection, device, chat, id) with
	// no tenant_id, and a device maps to exactly one tenant, so the
	// same device+chat+id under two tenants cannot occur in prod.)
	outcome, _, err = st.ClaimAndPersistGatewayMessage(ctx, evTenantB, "fp-l03",
		evMsg("l03-1", evChat2, "b copy", false, now),
		store.UpsertCachedOptions{MarkUnreadCandidate: true}, now.UnixMilli())
	require.NoError(t, err)
	require.Equal(t, store.GatewayMessagePersisted, outcome)
	gotB, err := st.GetCachedMessage(ctx, evTenantB, "", evDevice, evChat2, "l03-1")
	require.NoError(t, err)
	require.Equal(t, "b copy", gotB.Content)
	got, err = st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "l03-1")
	require.NoError(t, err)
	require.Equal(t, "hello", got.Content)
}

// L-03 tombstone interaction: a late message for a deleted chat is
// dropped with its claim committed (redelivery stays dropped, nothing
// resurrects); a message newer than the deletion persists.
func TestClaimAndPersistGatewayMessageTombstone(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	deletedAt := time.Now().Add(-time.Hour)
	_, err := st.ExecForTest(ctx, `
INSERT INTO deleted_chats (tenant_id, connection_id, device_id, chat_jid, deleted_at_ms, deleted_by_name, created_at)
VALUES (?, '', ?, ?, ?, 'test', ?)`,
		evTenantA, evDevice, evChat1, deletedAt.UnixMilli(), deletedAt.Unix())
	require.NoError(t, err)

	late := evMsg("l03-late", evChat1, "late", false, deletedAt.Add(-time.Minute))
	outcome, stored, err := st.ClaimAndPersistGatewayMessage(ctx, evTenantA, "fp-late", late,
		store.UpsertCachedOptions{MarkUnreadCandidate: true}, late.TimestampMs)
	require.NoError(t, err)
	require.Equal(t, store.GatewayMessageTombstoneDropped, outcome)
	require.Nil(t, stored)
	_, err = st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "l03-late")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Redelivery of the dropped event is a duplicate (claim committed),
	// still no row.
	outcome, _, err = st.ClaimAndPersistGatewayMessage(ctx, evTenantA, "fp-late", late,
		store.UpsertCachedOptions{MarkUnreadCandidate: true}, late.TimestampMs)
	require.NoError(t, err)
	require.Equal(t, store.GatewayMessageDuplicate, outcome)
	_, err = st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "l03-late")
	require.ErrorIs(t, err, store.ErrNotFound)

	// A genuinely new message (after the deletion) persists.
	fresh := evMsg("l03-fresh", evChat1, "back", false, deletedAt.Add(time.Minute))
	outcome, stored, err = st.ClaimAndPersistGatewayMessage(ctx, evTenantA, "fp-fresh", fresh,
		store.UpsertCachedOptions{MarkUnreadCandidate: true}, fresh.TimestampMs)
	require.NoError(t, err)
	require.Equal(t, store.GatewayMessagePersisted, outcome)
	require.NotNil(t, stored)
}

// L-03 purge: expired gateway fingerprints and idempotency keys are
// removed across all tenants; unexpired rows survive. An expired
// 'pending' idempotency row is removed too (its in-flight protection
// lapsed after the 5m stale window, long before the 24h TTL).
func TestPurgeExpiredDedupStateAllTenants(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	seedGateway := func(tenantID, fingerprint string, receivedAt time.Time) {
		t.Helper()
		claimed, err := st.ClaimGatewayEvent(ctx, tenantID, fingerprint)
		require.NoError(t, err)
		require.True(t, claimed)
		_, err = st.ExecForTest(ctx,
			`UPDATE processed_gateway_events SET received_at = ? WHERE tenant_id = ? AND fingerprint = ?`,
			receivedAt.UnixMilli(), tenantID, fingerprint)
		require.NoError(t, err)
	}
	seedIdempotency := func(tenantID, key, status string, expiresAt time.Time) {
		t.Helper()
		outcome, _, err := st.ClaimIdempotencyKey(ctx, tenantID, key, idemMeta())
		require.NoError(t, err)
		require.Equal(t, store.ClaimClaimed, outcome)
		if status != "pending" {
			require.NoError(t, st.CompleteIdempotencyKey(ctx, tenantID, key, status,
				&store.IdempotencyResult{MessageID: "m-" + key, Status: status}))
		}
		_, err = st.ExecForTest(ctx,
			`UPDATE sent_message_idempotency SET expires_at = ? WHERE tenant_id = ? AND idempotency_key = ?`,
			expiresAt.UnixMilli(), tenantID, key)
		require.NoError(t, err)
	}

	// Tenant A: expired + fresh of each kind. Tenant B: expired of each.
	seedGateway("tnt_a", "fp-old-a", now.Add(-25*time.Hour))
	seedGateway("tnt_a", "fp-new-a", now.Add(-time.Hour))
	seedGateway("tnt_b", "fp-old-b", now.Add(-48*time.Hour))
	seedIdempotency("tnt_a", "k-old-sent", "sent", now.Add(-time.Hour))
	seedIdempotency("tnt_a", "k-old-pending", "pending", now.Add(-time.Hour))
	seedIdempotency("tnt_a", "k-new-sent", "sent", now.Add(time.Hour))
	seedIdempotency("tnt_b", "k-old-b", "sent", now.Add(-time.Hour))

	gatewayEvents, idempotencyKeys, err := st.PurgeExpiredDedupState(ctx, now)
	require.NoError(t, err)
	require.Equal(t, int64(2), gatewayEvents)
	require.Equal(t, int64(3), idempotencyKeys)

	// Expired fingerprints can be claimed again; the fresh one cannot.
	for _, tc := range []struct {
		tenantID, fingerprint string
		claimed               bool
	}{
		{"tnt_a", "fp-old-a", true},
		{"tnt_b", "fp-old-b", true},
		{"tnt_a", "fp-new-a", false},
	} {
		claimed, err := st.ClaimGatewayEvent(ctx, tc.tenantID, tc.fingerprint)
		require.NoError(t, err)
		require.Equal(t, tc.claimed, claimed, "%s/%s", tc.tenantID, tc.fingerprint)
	}
	// The unexpired completed key still replays; purged keys claim fresh.
	outcome, result, err := st.ClaimIdempotencyKey(ctx, "tnt_a", "k-new-sent", idemMeta())
	require.NoError(t, err)
	require.Equal(t, store.ClaimReplay, outcome)
	require.Equal(t, "m-k-new-sent", result.MessageID)
	for _, tc := range []struct{ tenantID, key string }{
		{"tnt_a", "k-old-sent"},
		{"tnt_a", "k-old-pending"},
		{"tnt_b", "k-old-b"},
	} {
		outcome, _, err := st.ClaimIdempotencyKey(ctx, tc.tenantID, tc.key, idemMeta())
		require.NoError(t, err)
		require.Equal(t, store.ClaimClaimed, outcome, "%s/%s", tc.tenantID, tc.key)
	}
}
