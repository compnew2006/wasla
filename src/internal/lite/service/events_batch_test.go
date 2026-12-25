package service_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Group commit: concurrent ordinary deliveries all persist exactly
// once, broadcast once, and get unique seqs; a concurrent duplicate
// of one of them adds no row and no frame.
func TestIngestConcurrentOrdinaryMessagesGroupCommit(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()
	var hooks atomic.Int64
	env.ingest.BusinessHoursHook = func(context.Context, string, service.IngestEvent) { hooks.Add(1) }
	env.ingest.CloseRatingHook = func(context.Context, string, service.IngestEvent) { hooks.Add(1) }

	const n = 64
	var wg sync.WaitGroup
	errs := make([]error, n+1)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("batch-%d", i)
			errs[i] = env.ingest.Ingest(ctx, service.IngestEvent{
				DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
				Message: inboundMsg(inboxDevA, inboxChatA1, id, "hello "+id, false),
			})
		}(i)
	}
	// Concurrent duplicate of batch-0.
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs[n] = env.ingest.Ingest(ctx, service.IngestEvent{
			DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
			Message: inboundMsg(inboxDevA, inboxChatA1, "batch-0", "changed", false),
		})
	}()
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.Len(t, env.framesFor(env.tenantA.ID), n)
	require.Empty(t, env.framesFor(env.tenantB.ID))
	require.Equal(t, int64(2*n), hooks.Load())

	seqs := make(map[int64]string, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("batch-%d", i)
		got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, id)
		require.NoError(t, err)
		require.NotContains(t, seqs, got.Seq)
		seqs[got.Seq] = id
		if id == "batch-0" {
			// Whichever copy claimed first wins; the other is the
			// duplicate and writes nothing.
			require.Contains(t, []string{"hello batch-0", "changed"}, got.Content)
		}
	}
}

// Embedded queue: a backlog of ordinary messages drains in queue
// order (seqs increase with submission), and a STOP in the middle is
// a barrier — messages before it commit first, the STOP records its
// opt-out, and no away hook runs for the STOP itself.
func TestIngestQueueBatchOrderAndStopBarrier(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()
	var away atomic.Int64
	env.ingest.BusinessHoursHook = func(context.Context, string, service.IngestEvent) { away.Add(1) }

	enqueue := func(id, content string) {
		require.True(t, env.ingest.Enqueue(service.IngestEvent{
			DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: inboxChatA1,
			Message: inboundMsg(inboxDevA, inboxChatA1, id, content, false),
		}))
	}
	for i := 0; i < 10; i++ {
		enqueue(fmt.Sprintf("q-%d", i), "queued")
	}
	enqueue("q-stop", "STOP")
	for i := 10; i < 20; i++ {
		enqueue(fmt.Sprintf("q-%d", i), "queued")
	}
	// Never started: Stop drains synchronously.
	env.ingest.Stop()

	var lastSeq int64
	for i := 0; i < 20; i++ {
		got, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, fmt.Sprintf("q-%d", i))
		require.NoError(t, err)
		require.Greater(t, got.Seq, lastSeq)
		lastSeq = got.Seq
	}
	stop, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "q-stop")
	require.NoError(t, err)
	// STOP committed between q-9 and q-10.
	q9, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "q-9")
	require.NoError(t, err)
	q10, err := env.st.GetCachedMessage(ctx, env.tenantA.ID, "", inboxDevA, inboxChatA1, "q-10")
	require.NoError(t, err)
	require.Greater(t, stop.Seq, q9.Seq)
	require.Less(t, stop.Seq, q10.Seq)
	// Away hook ran for the 20 ordinary messages, never for STOP.
	require.Equal(t, int64(20), away.Load())
	require.Len(t, env.framesFor(env.tenantA.ID), 21)
}
