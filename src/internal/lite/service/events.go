package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/utils"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// Event ingestion (PR6): the Lite side of inbound WhatsApp events.
//
// Two sources feed the same path: the live whatsmeow event sink
// (HandleWhatsmeowEvent, registered on GOWA's event handler) and the
// GOWA webhook receiver (IngestWebhook). Both normalize to IngestEvent,
// then Ingest persists to cached_messages (real seqs) and broadcasts
// to the owning tenant's WS subscribers.
//
// The sink NEVER blocks the whatsmeow event loop: HandleWhatsmeowEvent
// only normalizes cheaply (protobuf access, no I/O) and enqueues to a
// bounded channel; a worker goroutine does the store + broadcast work.
// A full queue drops instead of stalling dispatch — whatsmeow calls
// handlers synchronously in the dispatching goroutine (client.go
// dispatchEvent), so a slow handler would stall the socket. A drop is
// never silent (L-05): it increments DroppedEvents and an async
// recorder persists it to ingest_dropped_events (no I/O, not even
// logging, on the enqueue path; durable once the recorder flushes,
// so a crash in that window loses row and counter). Stop drains the
// queue: every accepted event is ingested before Stop returns, and
// every drop refused up to Stop's flush snapshot is recorded.
//
// Mirrors Lite server/ws-bridge/upstream-relay.ts (relayScopedEvent +
// claimGatewayEvent), server/db/messages-repo.ts (upsertCachedMessages,
// storeMessageReaction, mergeMessageReactions) and
// server/routes/gowa-webhook.ts.

// IngestEvent is one normalized inbound event.
type IngestEvent struct {
	ConnectionID string
	DeviceID     string
	Code         string
	ChatJID      string
	// SenderAltJID is the alternative addressing of the sender
	// (whatsmeow MessageInfo.SenderAlt): when ChatJID is a @lid,
	// this usually carries the phone JID (and vice versa). Used
	// only to resolve Blast STOP identity; never stored as-is.
	SenderAltJID string
	// resolveLID resolves a @lid chat to its phone JID via the
	// device client's whatsmeow LID store (embedded path only;
	// Blast STOP identity). Runs in the ingest worker.
	resolveLID blastLIDResolver
	Message    *store.CachedMessage
	Reaction   *ReactionChange
	Revoke     *RevokeChange
	PollVote   *PollVoteChange
}

// PollVoteChange is one poll vote (upstream v10.5). SelectedOptions
// carries decrypted option names when known (remote webhook payload
// or embedded decryption in the ingest worker); empty = vote
// removal. decrypt, when set, resolves names in the worker — never
// on the whatsmeow event loop.
type PollVoteChange struct {
	ChatJID         string
	MessageID       string
	PollID          string
	SelectedOptions []string
	IsFromMe        bool
	Timestamp       time.Time
	decrypt         func(ctx context.Context) ([]string, error)
}

// ReactionChange is one reaction (or removal, empty Emoji) on a message.
type ReactionChange struct {
	ChatJID           string
	MessageID         string
	ActorJID          string
	Emoji             string
	SenderDisplayName string
	IsFromMe          bool
	Timestamp         time.Time
}

// RevokeChange is one message revocation.
type RevokeChange struct {
	ChatJID   string
	MessageID string
	RevokedBy string
	RevokedAt time.Time
	// ForEveryone distinguishes delete-for-everyone (protocol
	// REVOKE, webhook message.revoked) from delete-for-me
	// (events.DeleteForMe, webhook message.deleted). Only the
	// former creates a retained placeholder for a message we
	// never cached; both flag a cached row revoked, content
	// retained either way.
	ForEveryone bool
}

// GowaWebhookEnvelope is the GOWA webhook body (docs/webhook-payload.md).
// GOWA v10: device_id is the REST device ID (slot id) and the account
// JID moved to device_jid; session_id was removed. v9 senders put the
// account JID in device_id (and session_id). Lite's canonical device
// identity is the storage JID, so resolution prefers device_jid and
// falls back to the v9 fields — a v10 remote gateway and a v9 one both
// ingest under the same identity.
type GowaWebhookEnvelope struct {
	Event     string         `json:"event"`
	DeviceID  string         `json:"device_id"`
	DeviceJID string         `json:"device_jid"`
	SessionID string         `json:"session_id"`
	Payload   map[string]any `json:"payload"`
}

// StripRawPayload removes payload.raw from the envelope. Upstream's
// WHATSAPP_WEBHOOK_INCLUDE_RAW (default off) puts whatsmeow message
// info + protojson — media keys, messageSecret — into message events
// for every device with no per-tenant isolation. Lite must never
// store, log or broadcast it, so the receiver strips it defensively
// on arrival even if an operator enables the flag by mistake on a
// Wasla deployment. No other payload field is touched.
func (env *GowaWebhookEnvelope) StripRawPayload() {
	delete(env.Payload, "raw")
}

// CanonicalDeviceID resolves the envelope's device identity (storage
// JID) across GOWA v9 and v10 senders; "" when none is present.
func (env GowaWebhookEnvelope) CanonicalDeviceID() string {
	if id := strings.TrimSpace(env.DeviceJID); id != "" {
		return id
	}
	if id := strings.TrimSpace(env.DeviceID); id != "" {
		return id
	}
	return strings.TrimSpace(env.SessionID)
}

// EventIngestOption tunes an EventIngest.
type EventIngestOption func(*EventIngest)

// WithQueueSize sets the bounded ingest queue depth (default 256).
func WithQueueSize(n int) EventIngestOption {
	return func(e *EventIngest) {
		if n > 0 {
			e.queueSize = n
		}
	}
}

// DefaultDedupPurgeInterval is the dedup-state purge cadence (L-03):
// hourly against 24h retentions, first run at Start so a backlog from
// downtime clears at boot instead of up to an hour later.
const DefaultDedupPurgeInterval = time.Hour

// WithDedupPurgeInterval overrides the purge cadence (tests).
func WithDedupPurgeInterval(d time.Duration) EventIngestOption {
	return func(e *EventIngest) {
		if d > 0 {
			e.purgeInterval = d
		}
	}
}

// EventIngest is the bounded-async inbound event pipeline.
type EventIngest struct {
	st      *store.Store
	tenants *TenantService
	hub     ws.Broadcaster

	// BusinessHoursHook, when set, is called after a MESSAGE_RECEIVED
	// is persisted and broadcast (Lite upstream-relay.ts
	// maybeScheduleBusinessHoursReply — the business-hours enforcement
	// point). It runs on the ingest worker goroutine, never on the
	// whatsmeow event loop, and must not block ingestion: the hook is
	// fail-silent (see BusinessHoursService.HandleIngestEvent). Set
	// once at boot, before the worker starts.
	BusinessHoursHook func(ctx context.Context, tenantID string, evt IngestEvent)

	// CloseRatingHook, when set, is called after a MESSAGE_RECEIVED
	// is persisted and broadcast (PR15: Lite captureChatCloseRating
	// via chat-sync.ts — a customer's 1–5 reply to a sent prompt
	// records the rating). Same fail-silent contract as
	// BusinessHoursHook (see
	// LifecycleService.HandleCloseRatingIngest).
	CloseRatingHook func(ctx context.Context, tenantID string, evt IngestEvent)

	queueSize     int
	purgeInterval time.Duration
	queue         chan IngestEvent
	done          chan struct{}
	wg            sync.WaitGroup

	// L-05 drop accounting + lifecycle gate. mu serializes the
	// stopped check with the non-blocking queue send in Enqueue and
	// with Stop flipping stopped, so an event is either accepted
	// before Stop (and drained by it) or refused after Stop (and
	// recorded as dropped) — never accepted-then-abandoned.
	// pendingDrops is the recorder's backlog, capped at
	// maxPendingDrops. Every appended drop takes the next dropSeq
	// under mu, atomically with the refusal decision in Enqueue;
	// the recorder publishes resolvedDropSeq (highest seq persisted
	// or counted unrecorded) and broadcasts on cond. Stop's flush
	// snapshots dropSeq and waits only for that seq — drops refused
	// after the snapshot (a producer still enqueueing through Stop)
	// are recorded asynchronously and can never hang Stop.
	// nextDropLog/overflowUnlogged drive the recorder-side summary
	// log (first drop, then powers of ten; overflow counts), so the
	// Enqueue caller path does no logging I/O at all.
	mu               sync.Mutex
	cond             *sync.Cond
	started          bool
	stopped          bool
	pendingDrops     []store.IngestDrop
	recorderRunning  bool
	dropSeq          int64
	resolvedDropSeq  int64
	nextDropLog      int64
	overflowUnlogged int64
	drainOnce        sync.Once

	dropped           atomic.Int64
	droppedUnrecorded atomic.Int64

	// Group-commit coordinator (events_batch.go): bounded waiter
	// queue for ordinary messages sharing one SQLite commit.
	batchMu           sync.Mutex
	batchPending      []*ingestBatchItem
	batchPendingBytes int
	batchRunning      bool
	batchNotify       chan struct{}
}

// maxPendingDrops caps the in-memory drop backlog awaiting the async
// recorder. Under sustained overload beyond it, drops still increment
// DroppedEvents (and DroppedUnrecordedEvents, summarised loudly by
// the recorder), but no durable row is written — bounded memory
// beats an unbounded slice, and the counter keeps the loss
// observable, never silent.
const maxPendingDrops = 4096

// NewEventIngest builds the ingest pipeline (not started: call Start).
func NewEventIngest(st *store.Store, tenants *TenantService, hub ws.Broadcaster, opts ...EventIngestOption) *EventIngest {
	e := &EventIngest{st: st, tenants: tenants, hub: hub, queueSize: 256, purgeInterval: DefaultDedupPurgeInterval}
	for _, opt := range opts {
		opt(e)
	}
	e.queue = make(chan IngestEvent, e.queueSize)
	e.done = make(chan struct{})
	e.cond = sync.NewCond(&e.mu)
	e.nextDropLog = 1
	return e
}

// DroppedEvents is the observable count of events Enqueue refused
// (queue full or after Stop) since boot. A refused event's durable
// ingest_dropped_events row is written asynchronously by the
// recorder (Stop flushes everything refused up to its snapshot), so
// a process crash between refusal and recorder flush loses both the
// row and this in-memory counter — the record is durable once
// flushed, not at refusal time.
func (e *EventIngest) DroppedEvents() int64 { return e.dropped.Load() }

// DroppedUnrecordedEvents counts drops with no tenant-visible
// durable record: pending-backlog overflow under sustained
// overload, a recorder DB failure, or a tenant-resolution DB error
// (that row is written unattributed/NULL, invisible to the owning
// tenant). All three are summarised loudly by the recorder. Zero in
// normal operation.
func (e *EventIngest) DroppedUnrecordedEvents() int64 { return e.droppedUnrecorded.Load() }

// Start launches the worker goroutine and the dedup-state purge
// goroutine (L-03). Production wiring already calls Start/Stop from
// cmd/rest.go, so the purge needs no GOWA-owned wiring change (D30).
// Idempotent, and a no-op after Stop (a stopped pipeline stays
// stopped; Enqueue keeps refusing + recording drops).
func (e *EventIngest) Start() {
	e.mu.Lock()
	if e.started || e.stopped {
		e.mu.Unlock()
		return
	}
	e.started = true
	e.wg.Add(2)
	e.mu.Unlock()
	go e.run()
	go e.purgeLoop()
}

// Stop refuses new enqueues, drains every event accepted before it
// (ingested, or logged on failure, before Stop returns), flushes
// drop records refused up to its flush snapshot to the DB, and
// waits for the worker and the purge goroutine to exit. Idempotent
// and safe before Start (the queue is drained synchronously here)
// and when repeated. An Enqueue racing Stop is either
// accepted-and-drained or refused-and-recorded (see the mu gate);
// drops refused after the flush snapshot — a producer still
// enqueueing through Stop — are recorded asynchronously and never
// delay Stop's return.
func (e *EventIngest) Stop() {
	e.mu.Lock()
	started := e.started
	if !e.stopped {
		e.stopped = true
		close(e.done)
	}
	e.mu.Unlock()

	if started {
		e.wg.Wait() // run() drains the queue before exiting
	} else {
		// Never started: no worker will drain, so do it here, once.
		e.drainOnce.Do(e.drainQueue)
	}
	e.flushDrops()
}

// ingestEventTimeout bounds one queued event's store/hook work
// (F-16): the single worker must not stall behind one slow event
// while the bounded queue drops everything behind it. 30s matches
// the store busy timeout; a timed-out event is logged and the
// worker moves on (the drop counter covers queue-full refusals,
// this covers accepted-but-stuck work).
const ingestEventTimeout = 30 * time.Second

// ingestOne ingests one queued event under the background-tick
// recover: a panicking event must not kill the ingest worker (or
// the process); the next event still processes.
func (e *EventIngest) ingestOne(evt IngestEvent) {
	runBackgroundTick("events-ingest", func() {
		ctx, cancel := context.WithTimeout(context.Background(), ingestEventTimeout)
		defer cancel()
		err := e.Ingest(ctx, evt)
		// A Blast STOP whose outbox write failed must not be lost:
		// the embedded whatsmeow path has no redelivery, so retry
		// the whole event here (nothing was persisted or
		// deduplicated yet — the STOP record precedes the dedup
		// claim — so the retry cannot double-apply). Bounded
		// attempts with backoff inside the ingest timeout; the
		// webhook path instead answers 503 for sender redelivery.
		for attempt := 1; err != nil && errors.Is(err, errBlastStopRecord) && attempt <= 5; attempt++ {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(time.Duration(attempt) * 200 * time.Millisecond):
				err = e.Ingest(ctx, evt)
			}
		}
		if err != nil {
			log.Printf("lite events: ingest %s failed: %v", evt.Code, err)
		}
	})
}

// drainQueue ingests everything currently queued, in order. Only
// called once Stop has flipped stopped, so no new event can be
// accepted behind it.
func (e *EventIngest) drainQueue() {
	for {
		select {
		case evt := <-e.queue:
			e.ingestCollected(e.collectQueued(evt))
		default:
			return
		}
	}
}

// purgeLoop purges expired gateway-event fingerprints and idempotency
// keys across all tenants (store.PurgeExpiredDedupState): once at
// Start, then every purgeInterval. One goroutine, so purges never
// overlap; Stop closes done and waits for it, so none leaks. A failed
// purge logs and retries next tick.
func (e *EventIngest) purgeLoop() {
	defer e.wg.Done()
	select {
	case <-e.done: // Stop beat Start: purge nothing
		return
	default:
	}
	runBackgroundTick("events-purge", e.purgeDedupState)
	ticker := time.NewTicker(e.purgeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			runBackgroundTick("events-purge", e.purgeDedupState)
		case <-e.done:
			return
		}
	}
}

func (e *EventIngest) purgeDedupState() {
	gatewayEvents, idempotencyKeys, err := e.st.PurgeExpiredDedupState(context.Background(), time.Now().UTC())
	if err != nil {
		log.Printf("lite events: dedup purge failed: %v", err)
		return
	}
	if gatewayEvents > 0 || idempotencyKeys > 0 {
		log.Printf("lite events: dedup purge removed %d gateway events, %d idempotency keys",
			gatewayEvents, idempotencyKeys)
	}
}

func (e *EventIngest) run() {
	defer e.wg.Done()
	for {
		select {
		case evt := <-e.queue:
			e.ingestCollected(e.collectQueued(evt))
		case <-e.done:
			// Stop: ingest everything accepted before it, then exit.
			// stopped already flipped under mu, so the queue can
			// only shrink from here.
			e.drainQueue()
			return
		}
	}
}

// Enqueue offers one event to the worker without blocking (never
// block the caller — the whatsmeow event loop). False means the
// event was dropped: the queue was full, or the pipeline is
// stopped. The refusal decision and the drop record append happen
// in the same mu critical section, so a drop racing Stop is always
// inside Stop's flush snapshot or strictly after it — never in
// between. Enqueue does no I/O at all (no logging either): a mutex,
// a non-blocking send and, on drop, a capped slice append; the
// async recorder persists the record and logs summaries (L-05).
func (e *EventIngest) Enqueue(evt IngestEvent) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopped {
		e.refuseLocked(evt, "stopped")
		return false
	}
	select {
	case e.queue <- evt:
		return true
	default:
		e.refuseLocked(evt, "queue_full")
		return false
	}
}

// refuseLocked counts one refused event and queues its durable
// record for the async recorder, starting it if needed. Caller holds
// mu: the seq assignment and append are atomic with Enqueue's
// refusal decision. Overflow drops take no seq — they are counted
// unrecorded on the spot, so a flush snapshot never waits for them;
// the recorder summarises them loudly. The recorder is deliberately
// not tied to Start/Stop: a drop before Start or after Stop is
// recorded exactly like one in between, and the goroutine exits as
// soon as the backlog is empty (no leak). Tenant resolution happens
// in the recorder, never here.
func (e *EventIngest) refuseLocked(evt IngestEvent, reason string) {
	e.dropped.Add(1)
	if len(e.pendingDrops) >= maxPendingDrops {
		e.droppedUnrecorded.Add(1)
		e.overflowUnlogged++
		return
	}
	drop := store.IngestDrop{
		ConnectionID: evt.ConnectionID,
		DeviceID:     evt.DeviceID,
		Code:         evt.Code,
		ChatJID:      evt.ChatJID,
		MessageID:    ingestEventMessageID(evt),
		Reason:       reason,
		DroppedAtMs:  time.Now().UTC().UnixMilli(),
	}
	if drop.ChatJID == "" {
		drop.ChatJID = ingestEventChatJID(evt)
	}
	e.dropSeq++
	e.pendingDrops = append(e.pendingDrops, drop)
	if !e.recorderRunning {
		e.recorderRunning = true
		go e.dropRecorder()
	}
}

// dropRecorder persists pending drop records in batches until the
// backlog is empty, then exits. After each batch it publishes
// resolvedDropSeq (the batch's last seq — batches are taken whole
// and in seq order by this single goroutine, so the seq captured at
// take time is exactly the batch's last) whether the insert
// succeeded or was counted unrecorded, and broadcasts for
// flushDrops. A DB failure logs loudly and counts the batch
// unrecorded; it never blocks Enqueue and never retries forever
// against a dead DB, so Stop cannot hang on it beyond one batch
// write. Summary logging lives here, never on the Enqueue caller
// path: first drop, then powers of ten, plus overflow counts.
func (e *EventIngest) dropRecorder() {
	for {
		e.mu.Lock()
		if len(e.pendingDrops) == 0 {
			e.recorderRunning = false
			summary := e.takeDropSummaryLocked()
			e.cond.Broadcast()
			e.mu.Unlock()
			logDropSummary(summary)
			return
		}
		batch := e.pendingDrops
		batchSeq := e.dropSeq
		e.pendingDrops = nil
		e.mu.Unlock()

		ctx := context.Background()
		// One tenant lookup per device per batch: a drop burst is
		// usually one hot device, and the DB is already the
		// bottleneck. Failures cache "" too — a dead DB must not
		// turn one batch into thousands of sequential failing
		// lookups delaying the flush.
		tenants := make(map[string]string)
		unattributed := 0
		for i := range batch {
			if tenantID, ok := tenants[batch[i].DeviceID]; ok {
				batch[i].TenantID = tenantID
				continue
			}
			tenantID, err := e.st.GetDeviceTenant(ctx, batch[i].DeviceID)
			switch {
			case err == nil:
				batch[i].TenantID = tenantID
				tenants[batch[i].DeviceID] = tenantID
			case errors.Is(err, store.ErrNotFound):
				// Unknown device: tenant stays "" (NULL row,
				// invisible to every tenant). Recorded as
				// designed, not counted unrecorded.
				tenants[batch[i].DeviceID] = ""
			default:
				// Resolution failed: the row is still written
				// unattributed (NULL), but no tenant can see it,
				// so it counts unrecorded — observable, not
				// silently misfiled.
				tenants[batch[i].DeviceID] = ""
				unattributed++
				log.Printf("lite events: WARNING resolving tenant for dropped %s device %s failed, recording unattributed: %v",
					batch[i].Code, batch[i].DeviceID, err)
			}
		}
		if unattributed > 0 {
			e.droppedUnrecorded.Add(int64(unattributed))
		}
		if err := e.st.RecordIngestDrops(ctx, batch); err != nil {
			e.droppedUnrecorded.Add(int64(len(batch)))
			log.Printf("lite events: WARNING recording %d ingest drops failed (unrecorded total %d): %v",
				len(batch), e.droppedUnrecorded.Load(), err)
		}

		e.mu.Lock()
		if batchSeq > e.resolvedDropSeq {
			e.resolvedDropSeq = batchSeq
		}
		summary := e.takeDropSummaryLocked()
		e.cond.Broadcast()
		e.mu.Unlock()
		logDropSummary(summary)
	}
}

// dropSummary is one recorder-side log emission, captured under mu
// and logged after unlocking.
type dropSummary struct {
	droppedTotal int64 // >0: log the running drop total
	overflow     int64 // >0: drops skipped for a full backlog
	unrecorded   int64
}

// takeDropSummaryLocked decides whether a summary is due: the drop
// total crossed the next power-of-ten threshold, or overflow drops
// accumulated since the last summary. Caller holds mu.
func (e *EventIngest) takeDropSummaryLocked() dropSummary {
	var summary dropSummary
	if total := e.dropped.Load(); total >= e.nextDropLog {
		summary.droppedTotal = total
		for e.nextDropLog <= total {
			e.nextDropLog *= 10
		}
	}
	if e.overflowUnlogged > 0 {
		summary.overflow = e.overflowUnlogged
		e.overflowUnlogged = 0
	}
	if summary.droppedTotal > 0 || summary.overflow > 0 {
		summary.unrecorded = e.droppedUnrecorded.Load()
	}
	return summary
}

func logDropSummary(summary dropSummary) {
	if summary.droppedTotal > 0 {
		log.Printf("lite events: ingest drops total %d (unrecorded %d); durable records in ingest_dropped_events",
			summary.droppedTotal, summary.unrecorded)
	}
	if summary.overflow > 0 {
		log.Printf("lite events: WARNING drop backlog full (%d), %d durable records skipped (unrecorded total %d)",
			maxPendingDrops, summary.overflow, summary.unrecorded)
	}
}

// flushDrops waits until every drop refused up to this call's
// snapshot has been persisted or counted unrecorded. Snapshot
// semantics: the target seq is read under mu at flush start, and
// refusals are atomic under the same mu, so every refusal that
// began before the snapshot is covered — and refusals after it
// (a producer still enqueueing through Stop) never extend the
// wait, so Stop returns even under continuous post-Stop enqueue
// attempts. Called by Stop so a clean shutdown never abandons a
// drop record refused before it.
func (e *EventIngest) flushDrops() {
	e.mu.Lock()
	defer e.mu.Unlock()
	target := e.dropSeq
	if len(e.pendingDrops) > 0 && !e.recorderRunning {
		e.recorderRunning = true
		go e.dropRecorder()
	}
	for e.resolvedDropSeq < target {
		e.cond.Wait()
	}
}

// ingestEventMessageID is the dropped event's message identity,
// where it carries one.
func ingestEventMessageID(evt IngestEvent) string {
	switch {
	case evt.Message != nil:
		return evt.Message.ID
	case evt.Reaction != nil:
		return evt.Reaction.MessageID
	case evt.Revoke != nil:
		return evt.Revoke.MessageID
	default:
		return ""
	}
}

func ingestEventChatJID(evt IngestEvent) string {
	switch {
	case evt.Message != nil:
		return evt.Message.ChatJID
	case evt.Reaction != nil:
		return evt.Reaction.ChatJID
	case evt.Revoke != nil:
		return evt.Revoke.ChatJID
	default:
		return ""
	}
}

// Ingest persists one normalized event and broadcasts it to the owning
// tenant. Unknown devices are dropped silently (no tenant owns them).
// MESSAGE_RECEIVED with a message ID claims its gateway fingerprint
// and persists in one transaction (Lite D14 + L-03); a redelivery is
// dropped before any side effect, and a persist failure rolls the
// claim back so the redelivery can succeed. Broadcast and hooks run
// only after that commit.
func (e *EventIngest) Ingest(ctx context.Context, evt IngestEvent) error {
	// Ordinary messages group-commit with concurrent deliveries
	// (events_batch.go); STOP and every other code keep the single
	// path below, in order.
	if evt.Code == "MESSAGE_RECEIVED" && evt.Message != nil && evt.Message.ID != "" {
		item, handled, err := e.prepareOrdinaryMessage(ctx, evt)
		if err != nil {
			return err
		}
		if handled {
			if item == nil {
				return nil // unknown device / expired tenant drop
			}
			return e.submitOrdinaryMessage(ctx, item)
		}
	}
	tenantID, err := e.st.GetDeviceTenant(ctx, evt.DeviceID)
	if errors.Is(err, store.ErrNotFound) {
		// Permanent: no tenant owns this device, drop silently.
		log.Printf("lite events: dropping %s for unknown device %s", evt.Code, evt.DeviceID)
		return nil
	}
	if err != nil {
		// Transient lookup failure (L-29): do not mask it as an
		// unknown-device drop — the webhook route answers 503 so
		// the sender redelivers; the queue worker logs it.
		return fmt.Errorf("lite events: resolve device tenant: %w", err)
	}
	// Expiry full stop (Instinct #202 caveat): drop events for an
	// expired tenant — not cached, not broadcast, hooks not run.
	// Dropped, not queued: replaying stale events after renewal
	// would resurrect a stopped period. Transient expiry-lookup
	// failure propagates (503/redelivery), never silently drops.
	if err := checkTenantNotExpired(ctx, e.st, tenantID); err != nil {
		var expErr *TenantExpiredError
		if errors.As(err, &expErr) {
			log.Printf("lite events: dropping %s for expired tenant device %s (full stop)", evt.Code, evt.DeviceID)
			return nil
		}
		return fmt.Errorf("lite events: check tenant expiry: %w", err)
	}
	switch evt.Code {
	case "MESSAGE_RECEIVED", "MESSAGE_EDITED":
		if evt.Message == nil {
			return nil
		}
		msg := *evt.Message
		// Sender-alt addressing travels into the cache write so
		// the pair-evidence verdict sees the same fields the
		// STOP parser judged (one rule ingest->cache).
		msg.SenderAltJID = evt.SenderAltJID
		// Group/newsletter/status messages are cached like DMs on
		// purpose: the #/groups screen's unread counts and message
		// view read cached_messages (ListCachedGroupChatRefs).
		// Ingest creates no assignment/lifecycle row for any chat
		// (pending = no row), and ListChats drops non-DM JIDs at
		// read time, so a group message never surfaces in #/chats
		// or its tab_counts.
		// The cached row is keyed by the event's connection (M4): a
		// webhook message lands under the connection that verified
		// its signature, so enrichment/lookup keys built from the
		// scoped device (connection, device, chat) find it. The live
		// sink carries "" (the embedded connection) either way.
		msg.ConnectionID = evt.ConnectionID
		if msg.DeviceID == "" {
			msg.DeviceID = evt.DeviceID
		}
		if msg.ChatJID == "" {
			msg.ChatJID = evt.ChatJID
		}
		if evt.Code == "MESSAGE_EDITED" {
			msg.IsEdited = true
			if msg.EditedAt == "" {
				msg.EditedAt = time.Now().UTC().Format(time.RFC3339)
			}
		}
		// Restricted Blast STOP: record the opt-out intent in the
		// outbox BEFORE the dedup claim/persist. A failure here
		// fails ingestion (503/redelivery) while nothing is stored
		// or deduplicated yet, so the retry can succeed; the
		// pending row alone already blocks Blast sends, and
		// finalization is retried by redelivery + the engine tick.
		var stopIntent *blastStopIntent
		if evt.Code == "MESSAGE_RECEIVED" {
			fingerprint := evt.ConnectionID + "::" + evt.DeviceID + "::" + evt.ChatJID + "::" + msg.ID
			intent, err := recordBlastStopPending(ctx, e.st, tenantID, fingerprint, &msg,
				evt.SenderAltJID, evt.DeviceID, evt.ConnectionID, evt.resolveLID)
			if err != nil {
				return fmt.Errorf("lite events: record blast stop pending: %w", err)
			}
			stopIntent = intent
		}
		var stored store.CachedMessage
		if evt.Code == "MESSAGE_RECEIVED" && msg.ID != "" {
			// L-03: claim + tombstone guard + upsert in one
			// transaction. PR12 tombstone semantics are preserved
			// inside it: a late event for a deleted chat (timestamp
			// at or before deleted_at_ms, or no usable timestamp)
			// is dropped before it can cache, rate, watermark or
			// resurrect anything (Lite chat-sync.ts:423,508,
			// decision D6), with the claim committed so redelivery
			// stays dropped; a genuinely new message passes and
			// brings the chat back as an empty shell. A duplicate
			// fingerprint likewise writes nothing.
			fingerprint := evt.ConnectionID + "::" + evt.DeviceID + "::" + evt.ChatJID + "::" + msg.ID
			outcome, row, err := e.st.ClaimAndPersistGatewayMessage(ctx, tenantID, fingerprint, msg,
				store.UpsertCachedOptions{MarkUnreadCandidate: true}, messageTimestampMs(evt.Message))
			if err != nil {
				return err
			}
			if outcome != store.GatewayMessagePersisted {
				// Duplicate/tombstone redelivery: still finalize a
				// STOP recorded above (idempotent) — a first
				// finalize failure is healed by redelivery even
				// though the message itself is deduplicated.
				finalizeBlastStop(ctx, e.st, tenantID, stopIntent)
				return nil
			}
			stored = *row
		} else {
			// MESSAGE_EDITED (never fingerprint-claimed: an edit of an
			// already-claimed message must still apply) and id-less
			// MESSAGE_RECEIVED keep the standalone tombstone guard +
			// upsert.
			if dropped, err := e.droppedByTombstone(ctx, tenantID, evt, evt.ChatJID, messageTimestampMs(evt.Message)); err != nil {
				return err
			} else if dropped {
				return nil
			}
			rows, err := e.st.UpsertCachedMessages(ctx, tenantID, []store.CachedMessage{msg},
				store.UpsertCachedOptions{MarkUnreadCandidate: true})
			if err != nil {
				return err
			}
			stored = rows[0]
		}
		e.broadcast(tenantID, evt, e.messageResult(ctx, tenantID, stored))
		// Restricted Blast: finalize the STOP opt-out recorded
		// before persist (no automatic reply, ever).
		if evt.Code == "MESSAGE_RECEIVED" {
			finalizeBlastStop(ctx, e.st, tenantID, stopIntent)
		}
		// PR13: the business-hours away-reply hook runs after the
		// message was persisted (Lite upstream-relay.ts:591 — WS and
		// webhook alike flow through Ingest). The hook itself only
		// acts on MESSAGE_RECEIVED, and is fail-silent by contract.
		// A Blast STOP never receives an away reply.
		if e.BusinessHoursHook != nil && !isBlastStopMessage(&msg) {
			e.BusinessHoursHook(ctx, tenantID, evt)
		}
		// PR15: the close-rating capture hook runs after the message
		// was persisted (Lite chat-sync.ts — a "5" reply to a sent
		// prompt records the rating). Fail-silent by contract.
		if e.CloseRatingHook != nil {
			e.CloseRatingHook(ctx, tenantID, evt)
		}
		return nil
	case "MESSAGE_REVOKED":
		if evt.Revoke != nil {
			// PR12: a late revoke for a deleted chat is dropped
			// before markCachedMessageRevoked — its UPDATE hits no
			// row, so the fallback upsert would recreate the message
			// as a revoked stub (Lite chat-sync.ts:375). The
			// broadcast is skipped with it: there is no chat to
			// patch. An unparseable timestamp is treated as late.
			if dropped, err := e.droppedByTombstone(ctx, tenantID, evt, evt.Revoke.ChatJID, evt.Revoke.RevokedAt.UnixMilli()); err != nil {
				return err
			} else if dropped {
				return nil
			}
			if _, err := e.st.MarkCachedMessageRevoked(ctx, tenantID, evt.ConnectionID, evt.DeviceID,
				evt.Revoke.ChatJID, evt.Revoke.MessageID, evt.Revoke.RevokedBy, evt.Revoke.RevokedAt, evt.Revoke.ForEveryone); err != nil {
				// Transient persist failure (L-29): propagate so
				// the webhook sender redelivers; the mark is
				// idempotent (is_revoked = 0 guard).
				return err
			}
			// No content in the frame: the retained body reaches a
			// client only through the content-gated messages
			// endpoint (grant + redaction rules unchanged).
			e.broadcast(tenantID, evt, map[string]any{
				"chat_jid":            evt.Revoke.ChatJID,
				"message_id":          evt.Revoke.MessageID,
				"revoked_by":          evt.Revoke.RevokedBy,
				"revoked_at":          evt.Revoke.RevokedAt.UTC().Format(time.RFC3339),
				"is_revoked":          true,
				"delete_for_everyone": evt.Revoke.ForEveryone,
			})
		} else {
			e.broadcast(tenantID, evt, nil)
		}
		return nil
	case "MESSAGE_REACTION":
		if evt.Reaction != nil {
			effective, err := e.recordReaction(ctx, tenantID, evt)
			if err != nil {
				return err
			}
			// Broadcast the effective (newest persisted) change, not
			// the delivery's payload: a stale redelivery must not
			// regress live clients either (B1).
			e.broadcast(tenantID, evt, map[string]any{
				"chat_jid":            effective.ChatJID,
				"message_id":          effective.MessageID,
				"emoji":               effective.Emoji,
				"sender_jid":          effective.ActorJID,
				"sender_display_name": effective.SenderDisplayName,
				"is_from_me":          effective.IsFromMe,
				"timestamp":           effective.Timestamp.UTC().Format(time.RFC3339),
			})
		} else {
			e.broadcast(tenantID, evt, nil)
		}
		return nil
	case "MESSAGE_POLL_VOTE":
		if evt.PollVote != nil {
			if evt.PollVote.decrypt != nil && evt.PollVote.SelectedOptions == nil {
				names, err := evt.PollVote.decrypt(ctx)
				if err != nil {
					log.Printf("lite events: poll vote decrypt failed for poll %s: %v", evt.PollVote.PollID, err)
					return nil
				}
				evt.PollVote.SelectedOptions = names
			}
			if e.CloseRatingHook != nil {
				e.CloseRatingHook(ctx, tenantID, evt)
			}
		}
		return nil
	default:
		// Device lifecycle + anything else: broadcast only, no store write.
		e.broadcast(tenantID, evt, nil)
		return nil
	}
}

// droppedByTombstone reports whether an event for a deleted chat is
// late: its timestamp is at or before the tombstone's deleted_at_ms
// (Lite chat-sync.ts:375,423,508). No tombstone → not dropped. The
// device id is the storage identity (spec D7), the same key the
// lifecycle service writes tombstones under.
func (e *EventIngest) droppedByTombstone(ctx context.Context, tenantID string, evt IngestEvent, chatJID string, eventMs int64) (bool, error) {
	if chatJID == "" {
		chatJID = evt.ChatJID
	}
	if chatJID == "" {
		return false, nil
	}
	deleted, err := e.st.GetDeletedChat(ctx, tenantID, evt.ConnectionID, evt.DeviceID, chatJID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return eventMs <= deleted.DeletedAtMs, nil
}

// messageTimestampMs is the message's event time in ms (Lite
// parseTimestampMs): the numeric field when present, else the RFC3339
// string, else 0 (unparseable — treated as late by the tombstone
// guard, exactly like Lite).
func messageTimestampMs(msg *store.CachedMessage) int64 {
	if msg == nil {
		return 0
	}
	if msg.TimestampMs != 0 {
		return msg.TimestampMs
	}
	if ts := strings.TrimSpace(msg.Timestamp); ts != "" {
		if t, err := time.Parse(time.RFC3339, ts); err == nil {
			return t.UnixMilli()
		}
		if ms, err := strconv.ParseInt(ts, 10, 64); err == nil {
			return ms
		}
	}
	return 0
}

func (e *EventIngest) broadcast(tenantID string, evt IngestEvent, result map[string]any) {
	if e.hub == nil {
		return
	}
	e.hub.Broadcast(tenantID, ws.WsEvent{
		Code:         evt.Code,
		DeviceID:     evt.DeviceID,
		ConnectionID: evt.ConnectionID,
		Result:       result,
	})
}

// messageResult shapes a cached message like Lite's normalized
// incoming message (extractWsIncomingMessage in src/lib/events.ts).
// The internal agent label rides along only in internal mode; the
// hub redacts it with the content for recipients without access.
func (e *EventIngest) messageResult(ctx context.Context, tenantID string, m store.CachedMessage) map[string]any {
	result := map[string]any{
		"id":                  m.ID,
		"chat_jid":            m.ChatJID,
		"sender_jid":          m.SenderJID,
		"sender_display_name": m.SenderDisplayName,
		"content":             m.Content,
		"timestamp":           m.Timestamp,
		"is_from_me":          m.IsFromMe,
		"media_type":          m.MediaType,
		"filename":            m.Filename,
		"url":                 m.URL,
		"file_length":         m.FileLength,
	}
	if strings.TrimSpace(m.ContextMetadata) != "" {
		result["context_metadata"] = m.ContextMetadata
	}
	if m.IsFromMe && m.AgentDisplayName != "" {
		if policy, err := readAgentNamePolicy(ctx, e.st, tenantID); err == nil && policy.Mode == AgentNameModeInternal {
			result["agent_display_name"] = m.AgentDisplayName
		}
	}
	return result
}

// recordReaction stores the change (newer timestamp wins, empty emoji
// removes) and folds the effective change into the cached message's
// reactions_json (Lite storeMessageReaction + mergeMessageReactions).
// It returns the effective change for the broadcast. A message that
// was never cached merges into nothing: the change row is enough.
func (e *EventIngest) recordReaction(ctx context.Context, tenantID string, evt IngestEvent) (*ReactionChange, error) {
	r := evt.Reaction
	changed, err := e.st.RecordReactionChange(ctx, tenantID, evt.ConnectionID, evt.DeviceID,
		r.ChatJID, r.MessageID, reactionActor(r.ActorJID, r.IsFromMe), r.Emoji, r.ActorJID,
		r.SenderDisplayName, r.IsFromMe, r.Timestamp.UnixMilli())
	if err != nil {
		return nil, err
	}
	effective, err := effectiveReactionChange(ctx, e.st, tenantID, evt.ConnectionID, evt.DeviceID, *r, changed)
	if err != nil {
		return nil, err
	}
	if _, err := e.st.MergeCachedReactions(ctx, tenantID, evt.ConnectionID, evt.DeviceID, r.ChatJID, r.MessageID,
		mergeReactionsJSON(effective)); err != nil {
		return nil, err
	}
	return &effective, nil
}

// effectiveReactionChange resolves which change to merge and
// broadcast after RecordReactionChange. When the store accepted the
// delivery (changed), it is the delivery itself. When it did not —
// an identical redelivery, or an older event redelivered after a
// newer one already landed — the persisted row is authoritative
// (B1): merging the stale payload would regress reactions_json to
// the older emoji, while merging the persisted state still completes
// a merge that failed on first delivery (L-29) and can only move the
// display forward.
func effectiveReactionChange(ctx context.Context, st *store.Store, tenantID, connectionID, deviceID string, change ReactionChange, changed bool) (ReactionChange, error) {
	if changed {
		return change, nil
	}
	persisted, err := st.GetReactionChange(ctx, tenantID, connectionID, deviceID,
		change.ChatJID, change.MessageID, reactionActor(change.ActorJID, change.IsFromMe))
	if err != nil {
		// Includes ErrNotFound: !changed means a row existed at
		// record time, so a missing row is a concurrent cleanup —
		// a transient inconsistency the sender should redeliver,
		// never a reason to merge the stale payload.
		return ReactionChange{}, err
	}
	return ReactionChange{
		ChatJID:           change.ChatJID,
		MessageID:         change.MessageID,
		ActorJID:          persisted.SenderJID,
		Emoji:             persisted.Emoji,
		SenderDisplayName: persisted.SenderDisplayName,
		IsFromMe:          persisted.IsFromMe,
		Timestamp:         time.UnixMilli(persisted.TimestampMs).UTC(),
	}, nil
}

// mergeReactionsJSON adapts mergeReactions to the store's
// transactional snapshot merge (MergeCachedReactions).
func mergeReactionsJSON(change ReactionChange) func(snapshot string) (string, error) {
	return func(snapshot string) (string, error) {
		merged, err := mergeReactions(snapshot, change)
		if err != nil {
			return "", err
		}
		raw, err := json.Marshal(merged)
		return string(raw), err
	}
}

// reactionActor is Lite's reactionActor: 'me' for own reactions, else
// the normalized sender JID.
func reactionActor(senderJID string, isFromMe bool) string {
	if isFromMe {
		return "me"
	}
	return strings.ToLower(senderJID)
}

// cachedReaction is one entry of a cached message's reactions_json
// (Lite CachedReactionLike).
type cachedReaction struct {
	Emoji             string `json:"emoji"`
	SenderJID         string `json:"sender_jid"`
	SenderDisplayName string `json:"sender_display_name,omitempty"`
	IsFromMe          bool   `json:"is_from_me"`
	Timestamp         string `json:"timestamp"`
}

// mergeReactions folds one reaction change into a snapshot, keyed by
// actor (Lite mergeMessageReactions). An empty emoji removes the
// actor's reaction.
func mergeReactions(snapshot string, change ReactionChange) ([]cachedReaction, error) {
	var reactions []cachedReaction
	if strings.TrimSpace(snapshot) != "" && snapshot != "[]" {
		if err := json.Unmarshal([]byte(snapshot), &reactions); err != nil {
			return nil, err
		}
	}
	actor := reactionActor(change.ActorJID, change.IsFromMe)
	out := make([]cachedReaction, 0, len(reactions)+1)
	found := false
	for _, r := range reactions {
		if reactionActor(r.SenderJID, r.IsFromMe) == actor {
			found = true
			if change.Emoji == "" {
				continue // removal
			}
			out = append(out, cachedReaction{
				Emoji:             change.Emoji,
				SenderJID:         change.ActorJID,
				SenderDisplayName: change.SenderDisplayName,
				IsFromMe:          change.IsFromMe,
				Timestamp:         change.Timestamp.UTC().Format(time.RFC3339),
			})
			continue
		}
		out = append(out, r)
	}
	if !found && change.Emoji != "" {
		out = append(out, cachedReaction{
			Emoji:             change.Emoji,
			SenderJID:         change.ActorJID,
			SenderDisplayName: change.SenderDisplayName,
			IsFromMe:          change.IsFromMe,
			Timestamp:         change.Timestamp.UTC().Format(time.RFC3339),
		})
	}
	return out, nil
}

// --- whatsmeow normalization ---

// HandleWhatsmeowEvent normalizes one raw whatsmeow event and enqueues
// it. Cheap only (protobuf access, no I/O) — it must return
// immediately so the event loop is never blocked.
func (e *EventIngest) HandleWhatsmeowEvent(deviceID string, raw any) {
	e.HandleWhatsmeowEventWithClient(deviceID, raw, nil)
}

// HandleWhatsmeowEventWithClient is HandleWhatsmeowEvent with the
// device client, needed to decrypt poll votes (the creation message
// secret lives on the creating device). Decryption itself runs in
// the ingest worker, never here.
func (e *EventIngest) HandleWhatsmeowEventWithClient(deviceID string, raw any, client *whatsmeow.Client) {
	evt, ok := e.normalizeWhatsmeowEvent(deviceID, raw)
	if !ok {
		return
	}
	if client != nil && client.Store != nil && client.Store.LIDs != nil {
		// Blast STOP LID resolution via the pinned whatsmeow LID
		// store (GetPNForLID); executed in the ingest worker.
		evt.resolveLID = func(ctx context.Context, lidJID string) (string, error) {
			jid, err := types.ParseJID(lidJID)
			if err != nil {
				return "", err
			}
			pn, err := client.Store.LIDs.GetPNForLID(ctx, jid)
			if err != nil || pn.IsEmpty() {
				return "", err
			}
			return pn.ToNonAD().String(), nil
		}
	}
	if evt.PollVote != nil && client != nil {
		if msgEvt, isMsg := raw.(*events.Message); isMsg {
			evt.PollVote.decrypt = func(ctx context.Context) ([]string, error) {
				vote, err := client.DecryptPollVote(ctx, msgEvt)
				if err != nil {
					return nil, err
				}
				// Selected options arrive as hashes; map the known
				// rating labels (unknown hashes stay unmatched and
				// record nothing).
				hashes := whatsmeow.HashPollOptions(RatingPollOptions)
				var names []string
				for _, sel := range vote.GetSelectedOptions() {
					for i, h := range hashes {
						if string(sel) == string(h) {
							names = append(names, RatingPollOptions[i])
						}
					}
				}
				return names, nil
			}
		}
	}
	e.Enqueue(evt)
}

func (e *EventIngest) normalizeWhatsmeowEvent(deviceID string, raw any) (IngestEvent, bool) {
	switch evt := raw.(type) {
	case *events.Message:
		return e.normalizeWhatsmeowMessage(deviceID, evt)
	case *events.DeleteForMe:
		// Own-device deletion of a message (revoke for me).
		return IngestEvent{
			DeviceID: deviceID, Code: "MESSAGE_REVOKED", ChatJID: evt.ChatJID.ToNonAD().String(),
			Revoke: &RevokeChange{
				ChatJID:   evt.ChatJID.ToNonAD().String(),
				MessageID: evt.MessageID,
				RevokedBy: evt.SenderJID.ToNonAD().String(),
				RevokedAt: evt.Timestamp,
			},
		}, true
	case *events.LoggedOut:
		return IngestEvent{DeviceID: deviceID, Code: "DEVICE_LOGGED_OUT"}, true
	case *events.TemporaryBan:
		return IngestEvent{DeviceID: deviceID, Code: "DEVICE_TEMPORARY_BAN"}, true
	case *events.StreamReplaced:
		return IngestEvent{DeviceID: deviceID, Code: "DEVICE_STREAM_REPLACED"}, true
	case *events.NotifyAccountReachoutTimelock:
		return IngestEvent{DeviceID: deviceID, Code: "DEVICE_REACHOUT_TIMELOCK"}, true
	case *events.Connected:
		// The link came back: refresh every client's bridge status.
		if e.hub != nil {
			e.hub.BroadcastBridgeStatus()
		}
		return IngestEvent{}, false
	case *events.GroupInfo:
		return IngestEvent{
			DeviceID: deviceID, Code: "CHAT_UPDATED",
			ChatJID: evt.JID.ToNonAD().String(),
		}, true
	default:
		// Receipts, HistorySync, presence and everything else: the
		// Lite inbox does not consume them.
		return IngestEvent{}, false
	}
}

func (e *EventIngest) normalizeWhatsmeowMessage(deviceID string, evt *events.Message) (IngestEvent, bool) {
	chatJID := evt.Info.Chat.ToNonAD().String()
	// Status broadcasts are not inbox chats.
	if chatJID == "status@broadcast" {
		return IngestEvent{}, false
	}
	msg := utils.UnwrapMessage(evt.Message)
	if msg == nil {
		return IngestEvent{}, false
	}
	base := IngestEvent{DeviceID: deviceID, ChatJID: chatJID,
		SenderAltJID: evt.Info.SenderAlt.ToNonAD().String()}

	// Poll vote (upstream v10.5): encrypted update; names resolve
	// in the worker via the device client (see
	// HandleWhatsmeowEventWithClient).
	if update := msg.GetPollUpdateMessage(); update != nil {
		base.Code = "MESSAGE_POLL_VOTE"
		base.PollVote = &PollVoteChange{
			ChatJID:   chatJID,
			MessageID: evt.Info.ID,
			PollID:    update.GetPollCreationMessageKey().GetID(),
			IsFromMe:  evt.Info.IsFromMe,
			Timestamp: evt.Info.Timestamp,
		}
		return base, true
	}

	// Reaction (GOWA event_message.go: reaction check first).
	if reaction := msg.GetReactionMessage(); reaction != nil {
		targetID := ""
		if key := reaction.GetKey(); key != nil {
			targetID = key.GetID()
		}
		base.Code = "MESSAGE_REACTION"
		base.Reaction = &ReactionChange{
			ChatJID:           chatJID,
			MessageID:         targetID,
			ActorJID:          evt.Info.Sender.ToNonAD().String(),
			Emoji:             reaction.GetText(),
			SenderDisplayName: evt.Info.PushName,
			IsFromMe:          evt.Info.IsFromMe,
			Timestamp:         evt.Info.Timestamp,
		}
		return base, true
	}

	// Protocol messages: revoke / edit (GOWA event_message.go).
	if protocol := msg.GetProtocolMessage(); protocol != nil {
		switch protocol.GetType() {
		case waE2E.ProtocolMessage_REVOKE:
			targetID := ""
			if key := protocol.GetKey(); key != nil {
				targetID = key.GetID()
			}
			base.Code = "MESSAGE_REVOKED"
			base.Revoke = &RevokeChange{
				ChatJID:     chatJID,
				MessageID:   targetID,
				RevokedBy:   evt.Info.Sender.ToNonAD().String(),
				RevokedAt:   evt.Info.Timestamp,
				ForEveryone: true,
			}
			return base, true
		case waE2E.ProtocolMessage_MESSAGE_EDIT:
			edited := protocol.GetEditedMessage()
			base.Code = "MESSAGE_EDITED"
			base.Message = &store.CachedMessage{
				DeviceID:          deviceID,
				ChatJID:           chatJID,
				ID:                evt.Info.ID,
				SenderJID:         evt.Info.Sender.ToNonAD().String(),
				SenderDisplayName: evt.Info.PushName,
				Content:           utils.ExtractMessageTextFromProto(edited),
				Timestamp:         evt.Info.Timestamp.UTC().Format(time.RFC3339),
				TimestampMs:       evt.Info.Timestamp.UnixMilli(),
				IsFromMe:          evt.Info.IsFromMe,
				IsEdited:          true,
			}
			return base, true
		}
	}

	// Regular message (IsEdit covers clients that set the flag without
	// a protocol wrapper).
	mediaType, filename, mediaURL, _, _, _, _, fileLength := utils.ExtractMediaInfo(evt.Message)
	base.Code = "MESSAGE_RECEIVED"
	if evt.IsEdit {
		base.Code = "MESSAGE_EDITED"
	}
	base.Message = &store.CachedMessage{
		DeviceID:          deviceID,
		ChatJID:           chatJID,
		ID:                evt.Info.ID,
		SenderJID:         evt.Info.Sender.ToNonAD().String(),
		SenderDisplayName: evt.Info.PushName,
		Content:           utils.ExtractMessageTextFromProto(evt.Message),
		Timestamp:         evt.Info.Timestamp.UTC().Format(time.RFC3339),
		TimestampMs:       evt.Info.Timestamp.UnixMilli(),
		IsFromMe:          evt.Info.IsFromMe,
		MediaType:         mediaType,
		Filename:          filename,
		URL:               mediaURL,
		FileLength:        int64(fileLength),
		ContextMetadata:   utils.ExtractContextMetadata(evt.Message),
		IsEdited:          evt.IsEdit,
	}
	return base, true
}

// --- Webhook ingestion ---

// ErrWebhookMalformed marks a permanently malformed webhook envelope
// (no device id, or a message payload with no message id): the route
// answers 400 and the sender must not retry. Every other error out
// of IngestWebhook is a transient store failure — the route answers
// 503 so the sender redelivers (L-29). Permanent drops (unknown or
// cross-tenant device, duplicate, tombstone, unknown event) return
// nil and are acknowledged 200/204.
var ErrWebhookMalformed = errors.New("lite events: malformed webhook envelope")

// IngestWebhook maps one GOWA webhook envelope (docs/webhook-payload.md)
// onto the normalized path. Unknown event codes are a no-op (the
// route answers 204).
func (e *EventIngest) IngestWebhook(ctx context.Context, connectionID string, env GowaWebhookEnvelope) error {
	// Defense in depth: the route already stripped payload.raw right
	// after decoding; strip again so no caller can carry it into
	// storage, logs or WS broadcast (see StripRawPayload).
	env.StripRawPayload()
	deviceID := env.CanonicalDeviceID()
	if deviceID == "" {
		return fmt.Errorf("%w: webhook envelope has no device_jid, device_id or session_id", ErrWebhookMalformed)
	}
	// I2: the connection whose secret verified this delivery must own
	// the device it names — a secret from tenant B never ingests into
	// tenant A's inbox. Drop + log on mismatch (the route still
	// answers 200: the delivery was well-formed, never retry it).
	if strings.TrimSpace(connectionID) != "" {
		owns, err := e.webhookConnectionOwnsDevice(ctx, connectionID, deviceID)
		if err != nil {
			// Transient lookup failure (L-29): propagate so the
			// route answers 503 and the sender redelivers, instead
			// of masking it as a cross-tenant drop.
			return err
		}
		if !owns {
			log.Printf("lite events: dropping webhook %s for device %s: connection %s belongs to another tenant",
				env.Event, deviceID, connectionID)
			return nil
		}
	}
	payload := env.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	chatJID := webhookString(payload, "chat_id", "chat_jid")
	switch strings.ToLower(strings.TrimSpace(env.Event)) {
	case "message":
		if pollRaw, ok := payload["poll"].(map[string]any); ok && webhookString(pollRaw, "type") == "vote" {
			var selected []string
			if arr, ok := pollRaw["selected_options"].([]any); ok {
				for _, v := range arr {
					if name, ok := v.(string); ok {
						selected = append(selected, name)
					}
				}
			}
			return e.Ingest(ctx, IngestEvent{
				ConnectionID: connectionID, DeviceID: deviceID,
				Code: "MESSAGE_POLL_VOTE", ChatJID: chatJID,
				PollVote: &PollVoteChange{
					ChatJID:         chatJID,
					MessageID:       webhookString(payload, "id", "message_id"),
					PollID:          webhookString(pollRaw, "poll_id"),
					SelectedOptions: selected,
					IsFromMe:        webhookBool(payload, "is_from_me", "from_me"),
					Timestamp:       webhookTime(payload, "timestamp"),
				},
			})
		}
		msg := webhookCachedMessage(deviceID, chatJID, payload)
		if msg == nil {
			return fmt.Errorf("%w: message webhook without an id", ErrWebhookMalformed)
		}
		return e.Ingest(ctx, IngestEvent{
			ConnectionID: connectionID, DeviceID: deviceID,
			Code: "MESSAGE_RECEIVED", ChatJID: chatJID, Message: msg,
			SenderAltJID: webhookString(payload, "sender_alt_jid", "sender_alt", "from_alt"),
		})
	case "message.edited":
		msg := webhookCachedMessage(deviceID, chatJID, payload)
		if msg == nil {
			return fmt.Errorf("%w: edited webhook without an id", ErrWebhookMalformed)
		}
		return e.Ingest(ctx, IngestEvent{
			ConnectionID: connectionID, DeviceID: deviceID,
			Code: "MESSAGE_EDITED", ChatJID: chatJID, Message: msg,
		})
	case "message.deleted", "message.revoked":
		// message.revoked = deleted for everyone; message.deleted
		// = deleted for the user only (docs/webhook-payload.md).
		return e.Ingest(ctx, IngestEvent{
			ConnectionID: connectionID, DeviceID: deviceID,
			Code: "MESSAGE_REVOKED", ChatJID: chatJID,
			Revoke: &RevokeChange{
				ChatJID:     chatJID,
				MessageID:   webhookString(payload, "id", "message_id"),
				RevokedBy:   webhookString(payload, "from", "sender_jid"),
				RevokedAt:   webhookTime(payload, "timestamp"),
				ForEveryone: strings.ToLower(strings.TrimSpace(env.Event)) == "message.revoked",
			},
		})
	case "message.reaction":
		return e.Ingest(ctx, IngestEvent{
			ConnectionID: connectionID, DeviceID: deviceID,
			Code: "MESSAGE_REACTION", ChatJID: chatJID,
			Reaction: &ReactionChange{
				ChatJID:           chatJID,
				MessageID:         webhookString(payload, "reacted_message_id", "target_message_id", "message_id"),
				ActorJID:          webhookString(payload, "from", "sender_jid"),
				Emoji:             webhookString(payload, "reaction", "emoji"),
				SenderDisplayName: webhookString(payload, "sender_display_name", "pushname"),
				IsFromMe:          webhookBool(payload, "is_from_me", "from_me"),
				Timestamp:         webhookTime(payload, "timestamp"),
			},
		})
	case "device.logged_out":
		return e.Ingest(ctx, IngestEvent{ConnectionID: connectionID, DeviceID: deviceID, Code: "DEVICE_LOGGED_OUT"})
	case "device.temporary_ban":
		return e.Ingest(ctx, IngestEvent{ConnectionID: connectionID, DeviceID: deviceID, Code: "DEVICE_TEMPORARY_BAN"})
	case "device.reachout_timelock":
		return e.Ingest(ctx, IngestEvent{ConnectionID: connectionID, DeviceID: deviceID, Code: "DEVICE_REACHOUT_TIMELOCK"})
	default:
		return nil
	}
}

// webhookConnectionOwnsDevice verifies the connection that verified
// a webhook signature belongs to the same tenant as the device named
// in the envelope (fix round 1, I2). Both live in the Lite DB — no
// live fetch. Unknown connection or device → (false, nil): a
// permanent drop. A store failure → (false, err) so the caller can
// ask the sender to redeliver instead of dropping (L-29).
func (e *EventIngest) webhookConnectionOwnsDevice(ctx context.Context, connectionID, deviceID string) (bool, error) {
	owns, err := e.st.ConnectionOwnsDevice(ctx, connectionID, deviceID)
	if err != nil {
		return false, fmt.Errorf("lite events: resolve connection/device tenant: %w", err)
	}
	return owns, nil
}

// webhookCachedMessage maps a webhook message payload onto a cached
// message (body → content, chat_id → chat_jid, per the payload
// contract). Returns nil when the payload carries no message id.
func webhookCachedMessage(deviceID, chatJID string, payload map[string]any) *store.CachedMessage {
	id := webhookString(payload, "id", "message_id")
	if id == "" {
		return nil
	}
	ts := webhookTime(payload, "timestamp")
	content := webhookString(payload, "body", "content")
	mediaType := webhookString(payload, "media_type")
	contextMetadata := ""
	if replyID := webhookString(payload, "replied_to_id", "replied_id"); replyID != "" {
		raw, err := json.Marshal(map[string]any{"replied_to_id": replyID})
		if err == nil {
			contextMetadata = string(raw)
		}
	}
	return &store.CachedMessage{
		DeviceID:          deviceID,
		ChatJID:           chatJID,
		ID:                id,
		SenderJID:         webhookString(payload, "from", "sender_jid"),
		SenderDisplayName: webhookString(payload, "sender_display_name", "from_name", "pushname"),
		Content:           content,
		Timestamp:         ts.UTC().Format(time.RFC3339),
		TimestampMs:       ts.UnixMilli(),
		IsFromMe:          webhookBool(payload, "is_from_me", "from_me"),
		MediaType:         mediaType,
		Filename:          webhookString(payload, "filename"),
		URL:               webhookString(payload, "url"),
		FileLength:        int64(webhookInt(payload, "file_length")),
		ContextMetadata:   contextMetadata,
	}
}

func webhookString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := payload[key]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func webhookBool(payload map[string]any, keys ...string) bool {
	for _, key := range keys {
		if v, ok := payload[key]; ok {
			if b, ok := v.(bool); ok {
				return b
			}
		}
	}
	return false
}

func webhookInt(payload map[string]any, keys ...string) int64 {
	for _, key := range keys {
		if v, ok := payload[key]; ok {
			switch n := v.(type) {
			case float64:
				return int64(n)
			case int64:
				return n
			case json.Number:
				if i, err := n.Int64(); err == nil {
					return i
				}
			}
		}
	}
	return 0
}

// webhookTime parses an RFC3339 timestamp string, a unix-seconds
// number, or a unix-milliseconds number; zero when absent.
func webhookTime(payload map[string]any, keys ...string) time.Time {
	for _, key := range keys {
		v, ok := payload[key]
		if !ok {
			continue
		}
		switch t := v.(type) {
		case string:
			if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(t)); err == nil {
				return parsed
			}
		case float64:
			if t > 1e12 {
				return time.UnixMilli(int64(t)).UTC()
			}
			return time.Unix(int64(t), 0).UTC()
		}
	}
	return time.Time{}
}
