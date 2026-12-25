package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Group commit for ordinary inbound messages.
//
// Profile (2026-12-25, cell disk): one MESSAGE_RECEIVED paid one
// SQLite transaction commit (WAL append + fsync on slow disk) plus a
// MAX(seq) lookup and a chat_sync_state rewrite; at 50 tenants/20k
// messages that capped ingestion near 127 msg/s with the CPU mostly
// idle waiting on commit. Ordinary messages that are already waiting
// (concurrent webhook deliveries, or a backlog in the embedded queue)
// now share one transaction via store.ClaimAndPersistGatewayMessages,
// with a savepoint per message so every L-03 guarantee is unchanged:
// claim+persist atomic per message, duplicate dropped, tombstone-late
// dropped with claim committed, one failure rolls back only its own
// claim, and no webhook is acknowledged before the batch commits and
// its broadcast/hooks have run — exactly the single-message order.
//
// Only ordinary MESSAGE_RECEIVED with a message ID and no Blast STOP
// intent batch. STOP is a barrier on its existing single path
// (pending recorded before dedup, finalize after broadcast, never an
// away reply); edited/ID-less messages, reactions, revokes, poll
// votes and lifecycle events keep their current paths and ordering
// relative to the batch (the embedded worker flushes the pending
// batch before any of them).
//
// Bounds: at most maxIngestBatchItems messages and
// maxIngestBatchBytes estimated payload per commit; the webhook
// waiter queue is capped (maxIngestBatchPending items/bytes) and a
// full queue answers ErrIngestBatchBusy (webhook 503, sender
// redelivers) instead of growing memory or dropping silently. A lone
// message never waits for batch mates; only when a backlog already
// exists does the leader top the batch up for at most
// ingestBatchTopUpWait. Crash behavior is unchanged: nothing is
// acknowledged before commit, an uncommitted batch redelivers as
// first deliveries, and a committed batch redelivers as duplicates.
const (
	maxIngestBatchItems   = 32
	maxIngestBatchBytes   = 256 << 10
	maxIngestBatchPending = 1024
	maxIngestBatchQueueB  = 8 << 20
	ingestBatchTopUpWait  = 2 * time.Millisecond
)

// ErrIngestBatchBusy is returned when the bounded group-commit waiter
// queue is full: explicit backpressure, the sender must redeliver.
var ErrIngestBatchBusy = errors.New("lite events: ingest batch queue full")

// ingestBatchItem is one prepared ordinary message awaiting commit.
type ingestBatchItem struct {
	tenantID    string
	evt         IngestEvent
	msg         store.CachedMessage
	fingerprint string
	eventMs     int64
	size        int
	done        chan error // webhook waiters; nil for embedded worker items
	lead        chan struct{}
}

func ingestBatchItemSize(msg store.CachedMessage) int {
	return len(msg.Content) + len(msg.ContextMetadata) + len(msg.ID) +
		len(msg.ChatJID) + len(msg.DeviceID) + len(msg.ConnectionID) +
		len(msg.SenderJID) + len(msg.Filename) + len(msg.URL) + 256
}

// prepareOrdinaryMessage resolves tenant/expiry and normalizes one
// MESSAGE_RECEIVED for group commit. handled=false means the event
// must take the existing single path (Blast STOP); the caller then
// runs Ingest's normal flow, which re-resolves and records the STOP
// pending before dedup exactly as before.
func (e *EventIngest) prepareOrdinaryMessage(ctx context.Context, evt IngestEvent) (*ingestBatchItem, bool, error) {
	tenantID, expiresAt, err := e.st.GetDeviceTenantExpiry(ctx, evt.DeviceID)
	if errors.Is(err, store.ErrNotFound) {
		log.Printf("lite events: dropping %s for unknown device %s", evt.Code, evt.DeviceID)
		return nil, true, nil // handled: silent drop, as Ingest does
	}
	if err != nil {
		return nil, false, fmt.Errorf("lite events: resolve device tenant: %w", err)
	}
	if expiresAt != nil && time.Now().After(*expiresAt) {
		log.Printf("lite events: dropping %s for expired tenant device %s (full stop)", evt.Code, evt.DeviceID)
		return nil, true, nil
	}
	msg := *evt.Message
	msg.SenderAltJID = evt.SenderAltJID
	msg.ConnectionID = evt.ConnectionID
	if msg.DeviceID == "" {
		msg.DeviceID = evt.DeviceID
	}
	if msg.ChatJID == "" {
		msg.ChatJID = evt.ChatJID
	}
	// STOP barrier: recognition only here (no side effects); a STOP
	// goes through the single path that records pending first.
	if _, isStop := blastStopFromMessage(ctx, e.st, tenantID, &msg, evt.SenderAltJID, evt.resolveLID); isStop {
		return nil, false, nil
	}
	return &ingestBatchItem{
		tenantID:    tenantID,
		evt:         evt,
		msg:         msg,
		fingerprint: evt.ConnectionID + "::" + evt.DeviceID + "::" + evt.ChatJID + "::" + msg.ID,
		eventMs:     messageTimestampMs(evt.Message),
		size:        ingestBatchItemSize(msg),
	}, true, nil
}

// submitOrdinaryMessage queues one prepared message for group commit
// and waits for its commit + broadcast/hooks before returning, so the
// webhook acknowledgement keeps its exact meaning. The first waiter
// leads one batch, then hands leadership to the next waiter, so no
// request is stuck draining the whole backlog.
func (e *EventIngest) submitOrdinaryMessage(ctx context.Context, item *ingestBatchItem) error {
	item.done = make(chan error, 1)
	item.lead = make(chan struct{}, 1)
	e.batchMu.Lock()
	if len(e.batchPending) >= maxIngestBatchPending || e.batchPendingBytes+item.size > maxIngestBatchQueueB {
		e.batchMu.Unlock()
		return ErrIngestBatchBusy
	}
	e.batchPending = append(e.batchPending, item)
	e.batchPendingBytes += item.size
	e.notifyBatchLocked()
	leader := false
	if !e.batchRunning {
		e.batchRunning = true
		leader = true
	}
	e.batchMu.Unlock()

	if leader {
		e.runIngestBatchLeader()
	}
	for {
		select {
		case err := <-item.done:
			return err
		case <-item.lead:
			// Leadership handed to us: run one batch (ours is in
			// it), then keep waiting for our own result. Even a
			// cancelled waiter must not strand the queue.
			e.runIngestBatchLeader()
		case <-ctx.Done():
			// The batch may still commit; a redelivery then reads
			// as a duplicate. If leadership was already handed to
			// us, drain it first so waiters behind us progress.
			select {
			case <-item.lead:
				e.runIngestBatchLeader()
			default:
			}
			select {
			case err := <-item.done:
				return err
			default:
				return ctx.Err()
			}
		}
	}
}

func (e *EventIngest) notifyBatchLocked() {
	if e.batchNotify != nil {
		close(e.batchNotify)
		e.batchNotify = nil
	}
}

// runIngestBatchLeader executes exactly one batch from the pending
// queue, then hands leadership to the next waiter (or marks the
// pipeline idle). A lone item executes immediately; an existing
// backlog tops up briefly toward the batch bounds.
func (e *EventIngest) runIngestBatchLeader() {
	e.batchMu.Lock()
	batch := e.takeBatchLocked()
	if len(batch) > 1 && len(batch) < maxIngestBatchItems {
		deadline := time.Now().Add(ingestBatchTopUpWait)
		for len(batch) < maxIngestBatchItems && time.Now().Before(deadline) {
			if e.batchNotify == nil {
				e.batchNotify = make(chan struct{})
			}
			notify := e.batchNotify
			e.batchMu.Unlock()
			timer := time.NewTimer(time.Until(deadline))
			select {
			case <-notify:
				timer.Stop()
			case <-timer.C:
			}
			e.batchMu.Lock()
			batch = append(batch, e.takeBatchLockedN(maxIngestBatchItems-len(batch), batchBytes(batch))...)
		}
	}
	e.batchMu.Unlock()

	if len(batch) > 0 {
		errs := e.executeMessageBatch(batch)
		for i, item := range batch {
			if item.done != nil {
				item.done <- errs[i]
			}
		}
	}

	e.batchMu.Lock()
	if len(e.batchPending) > 0 {
		next := e.batchPending[0]
		e.batchMu.Unlock()
		next.lead <- struct{}{}
		return
	}
	e.batchRunning = false
	e.batchMu.Unlock()
}

func batchBytes(batch []*ingestBatchItem) int {
	n := 0
	for _, item := range batch {
		n += item.size
	}
	return n
}

// takeBatchLocked removes up to the batch bounds from the queue head.
func (e *EventIngest) takeBatchLocked() []*ingestBatchItem {
	return e.takeBatchLockedN(maxIngestBatchItems, 0)
}

func (e *EventIngest) takeBatchLockedN(maxItems, alreadyBytes int) []*ingestBatchItem {
	var batch []*ingestBatchItem
	bytes := alreadyBytes
	for len(e.batchPending) > 0 && len(batch) < maxItems {
		item := e.batchPending[0]
		if len(batch) > 0 && bytes+item.size > maxIngestBatchBytes {
			break
		}
		batch = append(batch, item)
		bytes += item.size
		e.batchPending = e.batchPending[1:]
		e.batchPendingBytes -= item.size
	}
	if len(e.batchPending) == 0 {
		e.batchPending = nil
		e.batchPendingBytes = 0
	}
	return batch
}

// executeMessageBatch rechecks device ownership and tenant expiry at
// execution time (a queued message must not land after its tenant
// expired or its device was remapped), commits the survivors in one
// transaction, then runs broadcast + hooks per persisted message in
// batch order. Returns one error per item; nil includes the silent
// drops (unknown/expired/duplicate/tombstone), exactly as Ingest.
func (e *EventIngest) executeMessageBatch(batch []*ingestBatchItem) []error {
	errs := make([]error, len(batch))
	ctx, cancel := context.WithTimeout(context.Background(), ingestEventTimeout)
	defer cancel()

	type deviceState struct {
		tenantID  string
		expiresAt *time.Time
		err       error
	}
	devices := make(map[string]deviceState)
	var items []store.GatewayMessageBatchItem
	var index []int
	for i, item := range batch {
		state, ok := devices[item.evt.DeviceID]
		if !ok {
			state.tenantID, state.expiresAt, state.err = e.st.GetDeviceTenantExpiry(ctx, item.evt.DeviceID)
			devices[item.evt.DeviceID] = state
		}
		if state.err != nil {
			if errors.Is(state.err, store.ErrNotFound) {
				continue // device unmapped while queued: silent drop
			}
			errs[i] = fmt.Errorf("lite events: resolve device tenant: %w", state.err)
			continue
		}
		if state.tenantID != item.tenantID {
			continue // device remapped while queued: never cross tenants
		}
		if state.expiresAt != nil && time.Now().After(*state.expiresAt) {
			continue // expired while queued: full-stop drop
		}
		items = append(items, store.GatewayMessageBatchItem{
			TenantID:    item.tenantID,
			Fingerprint: item.fingerprint,
			Message:     item.msg,
			Options:     store.UpsertCachedOptions{MarkUnreadCandidate: true},
			EventMs:     item.eventMs,
		})
		index = append(index, i)
	}
	if len(items) == 0 {
		return errs
	}

	results := e.st.ClaimAndPersistGatewayMessages(ctx, items)
	for j, result := range results {
		i := index[j]
		item := batch[i]
		if result.Err != nil {
			errs[i] = result.Err
			continue
		}
		if result.Outcome != store.GatewayMessagePersisted || result.Stored == nil {
			continue // duplicate/tombstone: no broadcast, no hooks
		}
		e.broadcast(item.tenantID, item.evt, e.messageResult(ctx, item.tenantID, *result.Stored))
		if e.BusinessHoursHook != nil && !isBlastStopMessage(&item.msg) {
			e.BusinessHoursHook(ctx, item.tenantID, item.evt)
		}
		if e.CloseRatingHook != nil {
			e.CloseRatingHook(ctx, item.tenantID, item.evt)
		}
	}
	return errs
}

// ingestCollected processes one group of events already dequeued by
// the embedded worker: consecutive ordinary messages share a commit;
// any other event flushes the pending batch first, preserving queue
// order and the STOP barrier.
func (e *EventIngest) ingestCollected(events []IngestEvent) {
	var pending []*ingestBatchItem
	flush := func() {
		if len(pending) == 0 {
			return
		}
		errs := e.executeMessageBatch(pending)
		for i, err := range errs {
			if err != nil {
				log.Printf("lite events: ingest %s failed: %v", pending[i].evt.Code, err)
			}
		}
		pending = nil
	}
	for _, evt := range events {
		if evt.Code == "MESSAGE_RECEIVED" && evt.Message != nil && evt.Message.ID != "" {
			ctx, cancel := context.WithTimeout(context.Background(), ingestEventTimeout)
			item, handled, err := e.prepareOrdinaryMessage(ctx, evt)
			cancel()
			if err != nil {
				flush()
				log.Printf("lite events: ingest %s failed: %v", evt.Code, err)
				continue
			}
			if handled {
				if item != nil {
					pending = append(pending, item)
					if len(pending) >= maxIngestBatchItems || batchBytes(pending) >= maxIngestBatchBytes {
						flush()
					}
				}
				continue
			}
		}
		flush()
		e.ingestOne(evt)
	}
	flush()
}

// collectQueued takes first plus whatever is already queued, up to
// the batch bound, without waiting.
func (e *EventIngest) collectQueued(first IngestEvent) []IngestEvent {
	events := []IngestEvent{first}
	for len(events) < maxIngestBatchItems {
		select {
		case evt := <-e.queue:
			events = append(events, evt)
		default:
			return events
		}
	}
	return events
}
