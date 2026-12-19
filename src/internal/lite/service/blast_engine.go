package service

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Blast engine worker. One short tick claims at most one recipient
// per due campaign per pacing interval. Safety rests on the store's
// atomic final decision (DecideBlastSend): claim fencing (worker id
// + lease token + epoch), campaign running+due, tenant expiry, plan
// enabled with hard-clamped caps, creator still platform
// super-admin (logout does not stop a campaign; deactivation /
// demotion / deletion pauses it), device still the tenant's, no
// unresolved LID STOP on the device, opt-out (phone/linked
// LID/pending STOP/STOP tombstone vs opt-in), blocked, the
// pacing-slot CAS (two workers can never send inside one interval),
// and the daily-cap reservation are ALL re-decided in one
// transaction that stamps the durable send intent before the
// gateway call. Immediately before the gateway call,
// RecheckBlastSend re-decides the same blockers once more, closing
// the post-commit window as far as technically possible: a STOP or
// revocation landing after the decision commit cancels the send
// (recipient skipped with reason, reserved cap stays consumed and
// audited). During the gateway call itself a watcher polls
// campaign/opt-out state and cancels the send context on
// pause/cancel/STOP (round 3), so a sender honoring its context
// aborts mid-call; a cancelled-after-dispatch outcome is unknown
// and never resent. RESIDUAL WINDOW, documented not hidden: a
// change landing between the recheck commit and the network
// dispatch, or after dispatch inside a sender that ignores
// context cancellation, cannot be intercepted from this side —
// that is the technically unclosable remainder. A stale worker
// whose lease expired is fenced: it cannot decide, finish, fail,
// or send.
//
// DEVICE PAIR BINDING (round 4): the campaign's stored
// (connection_id, device_id) pair is fixed until execution ends.
// Before any claim/decision the engine live-resolves EXACTLY that
// pair (embedded only for connection_id == "", that connection
// only otherwise); if the pair disappeared the campaign pauses
// (audited device_pair_gone, recipients untouched) and never
// substitutes a remote gateway or another connection holding the
// same storage id. SendBlastText re-resolves the same exact pair,
// so a disappearance between the engine check and dispatch fails
// the attempt instead of rerouting it. Resume re-authorizes the
// pair; there is no automatic resume or sender migration.
//
// CANCEL/RECOVERY LIMITS (round 4, explicit): pause/cancel/STOP
// before the decision or at the pre-send recheck prevents the
// gateway call; during the call the watcher cancels the context
// and a context-honoring sender aborts, but a message already
// dispatched cannot be recalled — that recipient terminalizes
// outcome_unknown and is never resent. Crash recovery reclaims
// only after the sending lease; a recorded outcome (sent/unknown/
// failed, recipient row or idempotency record) is terminal however
// late recovery runs, and durable intent with no outcome record
// fails closed as unknown. The daily-cap reservation is never
// refunded, including recheck-cancelled sends. A file-outbox STOP
// blocks from its fsync via merged read even while DB replay
// fails; only DB+file double failure leaves a STOP undurable, and
// ingestion then errors for redelivery instead of swallowing it.
//
// Skips (opt-out/blocked) do not consume pacing; they loop within
// the tick up to a bound. The daily caps — reserved atomically in
// the decision and never refunded — are the hard bound across
// campaigns sharing a device or tenant.

func blastRandomJitter() int {
	return rand.IntN(blastMaxJitterSeconds + 1)
}

// newBlastWorkerID identifies one engine instance in claims.
func newBlastWorkerID() string {
	var b [8]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		return "blast-worker"
	}
	return "blast-" + hex.EncodeToString(b[:])
}

// StartEngine starts the worker goroutine exactly once (lazy
// wiring from RegisterSendRoutes; there is no Lite start hook in
// cmd/rest.go and D30 forbids adding one there). StopEngine stops
// it; the loop also stops itself, silently, when the store is
// closed underneath it (test teardown / shutdown) instead of
// logging forever from a leaked goroutine — the merge-CI race:
// a leaked engine ticking on a closed DB wrote into a later test's
// captured log buffer.
func (s *BlastService) StartEngine() {
	if s == nil || s.st == nil || s.sender == nil {
		return
	}
	s.startOnce.Do(func() {
		// Startup replay of the durable STOP file outbox (round
		// 3): STOPs recorded while the DB was down apply before
		// the first tick can send anything.
		if unresolved, err := s.replayBlastStopOutbox(context.Background()); err != nil || unresolved > 0 {
			log.Printf("lite blast: STOP outbox unresolved at engine start (unresolved=%d err=%v); send decisions paused until it lands", unresolved, err)
		}
		go func() {
			defer close(s.doneCh)
			ticker := time.NewTicker(blastEngineTick)
			defer ticker.Stop()
			for {
				select {
				case <-s.stopCh:
					return
				case <-ticker.C:
					stopped := false
					runBackgroundTick("blast-engine", func() {
						stopped = s.runBlastTick(context.Background(), s.now())
					})
					if stopped {
						return
					}
				}
			}
		}()
	})
}

// StopEngine stops the engine goroutine and waits for it. Safe to
// call when never started (returns immediately after signalling;
// a later StartEngine would exit at once).
func (s *BlastService) StopEngine() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() { close(s.stopCh) })
}

// isClosedStoreErr reports the sql.DB-closed error family.
func isClosedStoreErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "database is closed")
}

// RunBlastTick is one engine pass. Exported for tests; production
// runs it every blastEngineTick.
func (s *BlastService) RunBlastTick(ctx context.Context, now time.Time) {
	s.runBlastTick(ctx, now)
}

// runBlastTick returns true when the engine should stop (store
// closed underneath it).
func (s *BlastService) runBlastTick(ctx context.Context, now time.Time) bool {
	// Durable STOP file outbox replay first (round 3): a STOP
	// recorded to file while the DB was down must land before any
	// send decision this tick.
	if unresolved, err := s.replayBlastStopOutbox(ctx); err != nil || unresolved > 0 {
		// Fail-closed (Instinct on #264, round 5): an unapplied
		// OR unreadable durable STOP record pauses ALL send
		// decisions this tick — no campaign sends while
		// suppression state is incomplete. Campaigns stay
		// running; the next tick retries replay.
		log.Printf("lite blast: STOP outbox unresolved (unresolved=%d err=%v); send decisions paused (fail-closed)", unresolved, err)
		return false
	}
	// STOP outbox retry: finalize any pending opt-out whose first
	// finalize failed. Pending rows already block sends.
	if _, err := s.st.ProcessBlastOptOutPending(ctx, 100); err != nil {
		if isClosedStoreErr(err) {
			return true
		}
		log.Printf("lite blast: process pending opt-outs failed: %v", err)
	}
	// Crash recovery first: a recipient claimed by a dead worker
	// returns to pending (claim identity cleared = old worker
	// fenced). The durable idempotency key/outcome on the row
	// makes the retry replay a send that actually went out — or
	// terminalize an 'unknown' — instead of doubling it, however
	// late the recovery.
	if _, err := s.st.ReclaimStaleBlastSending(ctx, now.Add(-blastSendingLease)); err != nil {
		if isClosedStoreErr(err) {
			return true
		}
		log.Printf("lite blast: reclaim stale sending failed: %v", err)
		return false
	}
	due, err := s.st.ListDueBlastCampaigns(ctx, now, 50)
	if err != nil {
		if isClosedStoreErr(err) {
			return true
		}
		log.Printf("lite blast: list due campaigns failed: %v", err)
		return false
	}
	for _, campaign := range due {
		s.runBlastCampaign(ctx, campaign, now)
	}
	return false
}

func (s *BlastService) runBlastCampaign(ctx context.Context, campaign *store.BlastCampaign, now time.Time) {
	// Exact device-pair binding (round 4): live-resolve ONLY the
	// campaign's stored pair before claiming anything. Gone pair
	// (embedded device removed / connection deleted or disabled /
	// device no longer on that gateway) pauses the campaign
	// audited, recipients untouched, zero sends, and NEVER falls
	// back to a same-storage remote gateway or another connection.
	if s.devices != nil {
		pairCtx := WithTenant(ctx, campaign.TenantID, false)
		target, err := s.devices.ResolveDeviceExactPair(pairCtx, campaign.DeviceID, campaign.ConnectionID)
		if err != nil || target.StorageID != campaign.DeviceID || target.ConnectionID != campaign.ConnectionID {
			log.Printf("lite blast: campaign %s device pair (%q, %q) gone (%v); pausing, no substitute sender",
				campaign.ID, campaign.ConnectionID, campaign.DeviceID, err)
			if _, perr := s.st.PauseBlastCampaignSystem(ctx, campaign.TenantID, campaign.ID, "device_pair_gone", now); perr != nil {
				log.Printf("lite blast: pause campaign %s for gone device pair failed: %v", campaign.ID, perr)
			}
			return
		}
	}
	_, plan, err := s.tenantPlan(ctx, campaign.TenantID)
	if err != nil {
		log.Printf("lite blast: plan lookup for campaign %s failed: %v", campaign.ID, err)
		return
	}
	deviceCap, tenantCap, _ := blastEffectiveCaps(plan)

	for skips := 0; ; skips++ {
		recipient, err := s.st.ClaimNextBlastRecipient(ctx, campaign.TenantID, campaign.ID, s.workerID, now)
		if errors.Is(err, store.ErrNotFound) {
			// Nothing pending: complete if nothing is in flight.
			if _, err := s.st.CompleteBlastCampaignIfDone(ctx, campaign); err != nil {
				log.Printf("lite blast: complete campaign %s failed: %v", campaign.ID, err)
			}
			return
		}
		if err != nil {
			log.Printf("lite blast: claim recipient for campaign %s failed: %v", campaign.ID, err)
			return
		}

		// Merged file STOP read at decision time (round 4/5): an
		// unreadable/corrupt outbox or a failed identity expansion
		// refuses this decision outright (unclaim, retry next
		// tick) — never read as "no file STOP".
		// Round 10: recipient file STOP + unresolved-LID from ONE
		// outbox pass under one identity expansion.
		// Round 11: the INITIAL decision (skip/pause/send alike)
		// is snapshot-guarded exactly like the pre-send recheck:
		// the file read and DecideBlastSend bind to one snapshot
		// generation, and a suppression/identity change landing
		// between them (including an addressing-pair removal or
		// replacement in the identity cache) rolls the decision
		// back with no disposition and retries on the new state.
		// Exhaustion unclaims and retries next tick — fail-closed,
		// never a torn-snapshot skip/pause/send.
		var decision *store.BlastSendDecision
		for attempt := 0; ; attempt++ {
			gen, inFlight := blastStopSnapshotState()
			if inFlight > 0 {
				if attempt >= 50 {
					log.Printf("lite blast: suppression snapshot unstable for campaign %s; decision refused (fail-closed)", campaign.ID)
					s.unclaimBlastRecipientGuaranteed(ctx, recipient)
					return
				}
				time.Sleep(2 * time.Millisecond)
				continue
			}
			// Round 12: fingerprint the STOP file entries the
			// decision inputs came from. The in-transaction
			// verify re-reads ONLY the file (the store pool is
			// single-connection; a DB query inside the open
			// transaction would deadlock) and compares.
			fileFingerprint, ferr := blastStopOutboxFingerprint(s.st)
			if ferr != nil {
				log.Printf("lite blast: STOP outbox fingerprint for campaign %s failed; send decision refused (fail-closed): %v", campaign.ID, ferr)
				s.unclaimBlastRecipientGuaranteed(ctx, recipient)
				return
			}
			fileVerdict, fileUnresolved, ferr := blastFileSuppressionState(ctx, s.st,
				campaign.TenantID, recipient.Phone, recipient.JID, campaign.ConnectionID, campaign.DeviceID)
			if ferr != nil {
				log.Printf("lite blast: STOP outbox read for campaign %s failed; send decision refused (fail-closed): %v", campaign.ID, ferr)
				s.unclaimBlastRecipientGuaranteed(ctx, recipient)
				return
			}
			if s.initialDecisionHook != nil {
				s.initialDecisionHook()
			}
			// THE atomic final decision. Everything that can stop
			// this send is re-decided inside it, from current DB
			// state, before any gateway call.
			d, derr := s.st.DecideBlastSend(ctx, store.BlastSendDecisionParams{
				Recipient:      recipient,
				Now:            now,
				Lease:          blastSendingLease,
				UsageDate:      s.blastUsageDate(ctx, campaign.TenantID, now),
				DeviceCap:      deviceCap,
				TenantCap:      tenantCap,
				HardDeviceCap:  BlastHardCapDeviceDaily,
				HardTenantCap:  BlastHardCapTenantDaily,
				NextPacingAt:   now.Add(time.Duration(campaign.IntervalSeconds+s.jitter()) * time.Second),
				NextUsageDayAt: s.blastNextUsageDayStart(ctx, campaign.TenantID, now).Add(time.Duration(s.jitter()) * time.Second),
				GateOpen:       BlastFeatureGateOpen(),
				// Merged file STOP (round 4): read at decision
				// time, blocks even when DB replay is failing.
				FileStopAt:                 fileVerdict.liftableAt,
				FileUnresolvedLID:          fileUnresolved,
				FileStopUnliftable:         fileVerdict.unliftable,
				ExpectedSnapshotGeneration: &gen,
				// Round 13: the commit guard holds the STOP
				// outbox mutex from before the decision
				// transaction begins until after its Commit,
				// so the final verify below is atomic with
				// the commit — an append/rewrite arriving in
				// the verify->commit window registers
				// in-flight (verify refuses, rollback) or
				// waits until after commit, never slips a
				// stale disposition into durable state.
				CommitGuard: func() (func(), error) {
					blastStopOutboxMu.Lock()
					return blastStopOutboxMu.Unlock, nil
				},
				// Round 12: re-verify the STOP file INSIDE the
				// decision transaction, immediately before
				// commit — a STOP landing during the
				// transaction rolls the disposition back
				// (skip/pause included), never just the send.
				// Round 13: read under the commit guard above
				// (locked variant, no re-acquire).
				SnapshotVerify: func() error {
					fp, verr := blastStopOutboxFingerprintLocked(s.st)
					if verr != nil {
						return verr
					}
					if fp != fileFingerprint {
						return store.ErrBlastSnapshotChanged
					}
					return nil
				},
			})
			if errors.Is(derr, store.ErrBlastSnapshotChanged) {
				if attempt >= 50 {
					log.Printf("lite blast: suppression snapshot unstable for campaign %s; decision refused (fail-closed)", campaign.ID)
					s.unclaimBlastRecipientGuaranteed(ctx, recipient)
					return
				}
				time.Sleep(time.Millisecond)
				continue
			}
			if derr != nil {
				log.Printf("lite blast: send decision for campaign %s failed: %v", campaign.ID, derr)
				s.unclaimBlastRecipientGuaranteed(ctx, recipient)
				return
			}
			decision = d
			break
		}

		switch decision.Outcome {
		case "send":
			// Post-commit window: anything that changed since the
			// decision committed (STOP, revocation, gate, plan,
			// device, fencing) cancels this send at the final
			// recheck — the gateway is never called.
			if s.preSendHook != nil {
				s.preSendHook()
			}
			// Round 7 consistent snapshot at the recheck: file
			// reads + DB recheck must be one snapshot. If a STOP
			// write was in flight or landed across them (append ->
			// replay -> remove entirely inside the window), redo
			// the recheck on the new state; still unstable after
			// bounded retries forces the blocker (fail-closed,
			// gateway never called).
			var reason string
			var err error
			for attempt := 0; ; attempt++ {
				gen, inFlight := blastStopSnapshotState()
				// Round 10: one file pass for both halves, inside
				// the generation-checked snapshot loop.
				recheckVerdict, recheckUnresolved, ferr := blastFileSuppressionState(ctx, s.st,
					campaign.TenantID, recipient.Phone, recipient.JID, campaign.ConnectionID, campaign.DeviceID)
				if ferr != nil {
					log.Printf("lite blast: STOP outbox read at pre-send recheck for campaign %s failed; cancelling send (fail-closed): %v", campaign.ID, ferr)
					recheckUnresolved = true
				}
				if inFlight > 0 && attempt < 20 {
					time.Sleep(2 * time.Millisecond)
					continue
				}
				if attempt >= 20 {
					recheckUnresolved = true
				}
				reason, err = s.st.RecheckBlastSend(ctx, store.BlastRecheckParams{
					Recipient: recipient, Now: s.now(), Lease: blastSendingLease,
					GateOpen:           BlastFeatureGateOpen(),
					FileStopAt:         recheckVerdict.liftableAt,
					FileUnresolvedLID:  recheckUnresolved,
					FileStopUnliftable: recheckVerdict.unliftable,
				})
				if err != nil || reason != "" {
					break
				}
				gen2, inFlight2 := blastStopSnapshotState()
				if gen2 == gen && inFlight2 == 0 {
					break
				}
				if attempt >= 20 {
					// Snapshot never stabilized: force the
					// blocker so the recipient terminalizes
					// skipped + campaign pauses audited.
					reason, err = s.st.RecheckBlastSend(ctx, store.BlastRecheckParams{
						Recipient: recipient, Now: s.now(), Lease: blastSendingLease,
						GateOpen: BlastFeatureGateOpen(), FileUnresolvedLID: true,
					})
					break
				}
			}
			if err != nil {
				log.Printf("lite blast: pre-send recheck for campaign %s failed: %v", campaign.ID, err)
				return
			}
			if reason != "" {
				log.Printf("lite blast: campaign %s send cancelled at pre-send recheck (%s); reserved cap stays consumed", campaign.ID, reason)
				if _, err := s.st.CompleteBlastCampaignIfDone(ctx, campaign); err != nil {
					log.Printf("lite blast: complete campaign %s failed: %v", campaign.ID, err)
				}
				return
			}
			s.sendBlastRecipient(ctx, campaign, recipient, decision.IdempotencyKey, now)
			if _, err := s.st.CompleteBlastCampaignIfDone(ctx, campaign); err != nil {
				log.Printf("lite blast: complete campaign %s failed: %v", campaign.ID, err)
			}
			return
		case "skipped_optout", "skipped_blocked":
			// Skips do not consume pacing; keep claiming within
			// the tick, bounded.
			if skips >= blastMaxSkipsPerTick {
				return
			}
			continue
		case "paused_system":
			log.Printf("lite blast: campaign %s paused (%s)", campaign.ID, decision.Reason)
			return
		default:
			// cap_reached (deferred to next usage day),
			// pacing_lost (another worker owns this interval),
			// not_due, skipped_cancelled, unknown_outcome,
			// sent / failed_outcome (recorded outcome
			// terminalized, no gateway call), fenced:
			// disposition already applied atomically.
			return
		}
	}
}

// sendBlastRecipient performs the single gateway attempt for a
// recipient whose atomic decision returned "send" (durable intent
// + idempotency key already stamped). Outcome mapping:
//   - sent: recipient sent + message_id.
//   - outcome unknown: recipient failed with outcome_unknown and
//     is NEVER resent (durable send_outcome='unknown').
//   - in progress: back to pending; the same key replays.
//   - any other error: recipient failed + error. No automatic
//     retry: the attempt already consumed the daily cap.
//
// Finish is fenced: if this worker's lease expired during a long
// gateway call, Finish is refused and the recipient stays for
// reclaim + idempotent replay — never a double send, never a
// stale completion.
func (s *BlastService) sendBlastRecipient(ctx context.Context, campaign *store.BlastCampaign,
	recipient *store.BlastRecipient, idempotencyKey string, now time.Time) {
	vars := map[string]string{}
	if err := json.Unmarshal([]byte(recipient.VariablesJSON), &vars); err != nil {
		vars = map[string]string{}
	}
	message := renderBlastTemplate(campaign.Template, vars)
	sendCtx, cancelSend := context.WithCancel(WithTenant(ctx, campaign.TenantID, false))
	// Mid-call watcher (round 3): poll campaign + opt-out state
	// during the gateway call; a pause/cancel/STOP landing
	// mid-call cancels the send context so a context-honoring
	// sender aborts before dispatch. The residual window (change
	// after dispatch, or a sender ignoring cancellation) is
	// documented at the top of this file.
	watcherDone := make(chan struct{})
	go s.watchBlastSend(sendCtx, cancelSend, campaign, recipient, watcherDone)
	res, err := s.sender.SendBlastText(sendCtx, campaign.DeviceID, recipient.JID,
		campaign.ConnectionID, message, idempotencyKey)
	cancelledMidCall := sendCtx.Err() != nil
	cancelSend()
	<-watcherDone
	finish := func(status, messageID, errText string) {
		if ferr := s.st.FinishBlastRecipient(ctx, recipient, status, messageID, errText, s.now(), blastSendingLease, nil); ferr != nil {
			if errors.Is(ferr, store.ErrBlastFenced) {
				log.Printf("lite blast: finish recipient %s fenced (lease expired during send); reclaim will replay idempotently", recipient.ID)
				return
			}
			log.Printf("lite blast: finish recipient %s as %s failed: %v", recipient.ID, status, ferr)
		}
	}
	switch {
	case cancelledMidCall && err != nil:
		// Cancelled mid-call (pause/cancel/STOP): dispatch may or
		// may not have happened, so the outcome is unknown and the
		// recipient is NEVER resent.
		finish("failed", "", "outcome_unknown: send cancelled mid-call (pause/cancel/STOP), not resent")
	case err == nil && res.Status == "sent":
		finish("sent", res.MessageID, "")
	case err == nil && res.Status == "unknown" || errors.Is(err, ErrSendOutcomeUnknown):
		finish("failed", "", "outcome_unknown: send outcome unconfirmed, not resent")
	case errors.Is(err, ErrSendInProgress):
		s.unclaimBlastRecipientGuaranteed(ctx, recipient)
	default:
		finish("failed", "", err.Error())
	}
	_ = now
}

// watchBlastSend polls campaign status and recipient opt-out
// during one gateway call and cancels the send context when the
// campaign leaves 'running' or the recipient opts out. It exits
// when the send context ends (call finished or cancelled).
func (s *BlastService) watchBlastSend(sendCtx context.Context, cancel context.CancelFunc,
	campaign *store.BlastCampaign, recipient *store.BlastRecipient, done chan<- struct{}) {
	defer close(done)
	interval := s.sendPollInterval
	if interval <= 0 {
		interval = 200 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-sendCtx.Done():
			return
		case <-ticker.C:
			current, err := s.st.GetBlastCampaign(sendCtx, campaign.TenantID, campaign.ID)
			if err != nil {
				if sendCtx.Err() == nil {
					log.Printf("lite blast: campaign read during gateway call failed; cancelling send (fail-closed): %v", err)
					cancel()
				}
				return
			}
			if current.Status != "running" {
				log.Printf("lite blast: campaign %s left running (%s) during gateway call; cancelling send", campaign.ID, current.Status)
				cancel()
				return
			}
			// Every suppression check fails CLOSED mid-call
			// (round 5): a DB error, an unreadable/corrupt STOP
			// outbox file, or a failed identity expansion cancels
			// the send context exactly like a confirmed STOP —
			// an unprovable suppression state never lets a
			// gateway call continue. Identity expansion is the
			// shared one, so a file-only STOP under a linked LID
			// cancels the phone recipient's send.
			// Consistent read (round 6): file -> DB -> file
			// sandwich for both the recipient opt-out and the
			// unresolved-LID device pause, so a STOP replaying
			// file -> DB during this poll is seen by at least
			// one side and still cancels the call.
			optedOut, err := blastWatcherSuppressedConsistent(sendCtx, s.st,
				campaign.TenantID, recipient.Phone, recipient.JID,
				campaign.ConnectionID, campaign.DeviceID)
			if err != nil {
				if sendCtx.Err() == nil {
					log.Printf("lite blast: suppression check during gateway call failed; cancelling send (fail-closed): %v", err)
					cancel()
				}
				return
			}
			if optedOut {
				log.Printf("lite blast: recipient %s opted out during gateway call; cancelling send", recipient.ID)
				cancel()
				return
			}
		}
	}
}

// Blast returns the SendService's BlastService, constructing it
// and starting the engine exactly once. This is the Lite-internal
// wiring seam: RegisterSendRoutes mounts the Blast routes from
// here, so cmd/rest.go (GOWA-owned, D30) needs no change.
func (s *SendService) Blast() *BlastService {
	s.blastOnce.Do(func() {
		s.blastSvc = NewBlastService(s.st, s.devices, s)
		s.blastSvc.StartEngine()
	})
	return s.blastSvc
}

// unclaimBlastRecipientGuaranteed releases a claim with bounded
// retries (round 12): a single failed unclaim must not strand
// the recipient in 'sending'. If every attempt fails the claim
// lease still bounds the strand — ReclaimStaleBlastSending
// returns it to pending on a later tick — and the failure is
// logged, never silent. No send ever follows a refused
// decision, so the worst case is a delayed retry, never a
// duplicate.
var blastUnclaimAttemptHook func() error

func (s *BlastService) unclaimBlastRecipientGuaranteed(ctx context.Context, recipient *store.BlastRecipient) {
	for attempt := 0; attempt < 5; attempt++ {
		var err error
		if blastUnclaimAttemptHook != nil {
			err = blastUnclaimAttemptHook()
		} else {
			err = s.st.UnclaimBlastRecipient(ctx, recipient)
		}
		if err == nil {
			return
		}
		if attempt == 4 {
			log.Printf("lite blast: unclaim recipient %s failed after retries (lease reclaim will release it): %v", recipient.ID, err)
			return
		}
		time.Sleep(time.Duration(attempt+1) * 10 * time.Millisecond)
	}
}
