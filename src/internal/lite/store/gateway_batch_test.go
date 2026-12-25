package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Group commit must preserve the single-message L-03 contract per
// event: a duplicate inside the batch is dropped, one event's persist
// failure rolls back only its own claim (savepoint), and the remaining
// events still commit together.
func TestClaimAndPersistGatewayMessagesBatchSavepoints(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	_, err := st.ExecForTest(ctx, `
CREATE TRIGGER batch_fail_insert BEFORE INSERT ON cached_messages
WHEN NEW.content = 'batch-fail'
BEGIN SELECT RAISE(ABORT, 'injected batch persist failure'); END`)
	require.NoError(t, err)

	item := func(tenantID, fingerprint, id, chat, content string) store.GatewayMessageBatchItem {
		return store.GatewayMessageBatchItem{
			TenantID:    tenantID,
			Fingerprint: fingerprint,
			Message:     evMsg(id, chat, content, false, now),
			Options:     store.UpsertCachedOptions{MarkUnreadCandidate: true},
			EventMs:     now.UnixMilli(),
		}
	}

	results := st.ClaimAndPersistGatewayMessages(ctx, []store.GatewayMessageBatchItem{
		item(evTenantA, "fp-batch-1", "batch-1", evChat1, "first"),
		// Duplicate fingerprint in the same batch: first content wins.
		item(evTenantA, "fp-batch-1", "batch-1", evChat1, "changed"),
		// Persist failure: only this claim rolls back.
		item(evTenantA, "fp-batch-fail", "batch-fail-id", evChat1, "batch-fail"),
		// Same fingerprint after the failed copy in the same batch must
		// be treated as the first successful delivery, not a duplicate.
		item(evTenantA, "fp-batch-fail", "batch-fail-id", evChat1, "recovered"),
		// Another tenant in the same commit stays isolated.
		item(evTenantB, "fp-batch-1", "batch-1", evChat2, "tenant b"),
	})
	require.Len(t, results, 5)
	require.NoError(t, results[0].Err)
	require.Equal(t, store.GatewayMessagePersisted, results[0].Outcome)
	require.NotNil(t, results[0].Stored)
	require.NoError(t, results[1].Err)
	require.Equal(t, store.GatewayMessageDuplicate, results[1].Outcome)
	require.Nil(t, results[1].Stored)
	require.Error(t, results[2].Err)
	require.Nil(t, results[2].Stored)
	require.NoError(t, results[3].Err)
	require.Equal(t, store.GatewayMessagePersisted, results[3].Outcome)
	require.NotNil(t, results[3].Stored)
	require.NoError(t, results[4].Err)
	require.Equal(t, store.GatewayMessagePersisted, results[4].Outcome)
	require.NotNil(t, results[4].Stored)

	// Global seqs are unique and assigned in batch order.
	require.Less(t, results[0].Stored.Seq, results[3].Stored.Seq)
	require.Less(t, results[3].Stored.Seq, results[4].Stored.Seq)

	got, err := st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "batch-1")
	require.NoError(t, err)
	require.Equal(t, "first", got.Content)
	got, err = st.GetCachedMessage(ctx, evTenantA, "", evDevice, evChat1, "batch-fail-id")
	require.NoError(t, err)
	require.Equal(t, "recovered", got.Content)
	gotB, err := st.GetCachedMessage(ctx, evTenantB, "", evDevice, evChat2, "batch-1")
	require.NoError(t, err)
	require.Equal(t, "tenant b", gotB.Content)
}
