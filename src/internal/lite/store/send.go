package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Send idempotency + gateway-event dedup (PR6).
//
// Mirrors Lite server/db/idempotency-repo.ts (Task 0.4/R1) and
// server/db/gateway-events-repo.ts (Task 4.12/D14):
//   - one idempotency key per send press, claimed pending BEFORE the
//     gateway call; a retry replays the stored result, never resends.
//   - a gateway event fingerprint is claimed first (INSERT OR IGNORE);
//     a redelivery after a crash is dropped, never handled twice.
// Timestamps here are unix MILLISECONDS (Lite's ms convention in these
// two tables; migration 005).

// IdempotencyPendingStaleAfter is how long a 'pending' claim may
// sit before it is treated as abandoned mid-send (Lite
// IDEMPOTENCY_PENDING_STALE_MS = 5 minutes). An abandoned claim's
// outcome is unconfirmed — the process may have crashed after the
// gateway accepted the send — so it becomes 'unknown' (terminal,
// never auto-resent), not a reclaimable fresh attempt.
const IdempotencyPendingStaleAfter = 5 * time.Minute

// IdempotencyResultTTL is how long a completed result is replayable
// (Lite IDEMPOTENCY_RESULT_TTL_MS = 24 hours). 'unknown' rows are
// exempt from expiry: an unconfirmed outcome stays blocked until
// reconciled (ResolveUnknownIdempotencyKey), however old it is.
const IdempotencyResultTTL = 24 * time.Hour

// GatewayEventRetention is how long a claimed fingerprint is kept
// (Lite GATEWAY_EVENT_RETENTION_MS = 24 hours).
const GatewayEventRetention = 24 * time.Hour

// ClaimOutcome is what claiming an idempotency key found.
type ClaimOutcome string

const (
	// ClaimClaimed: the key is ours now; proceed with the gateway call.
	ClaimClaimed ClaimOutcome = "claimed"
	// ClaimReplay: a completed result exists; return it, do not resend.
	ClaimReplay ClaimOutcome = "replay"
	// ClaimInProgress: another attempt is in flight; refuse (409).
	ClaimInProgress ClaimOutcome = "in_progress"
	// ClaimConflict: the key belongs to a different send (409).
	ClaimConflict ClaimOutcome = "conflict"
)

// IdempotencyMeta identifies the send a key belongs to. A claim whose
// meta differs from the stored row is a client bug (same key reused
// for another send), not a retry.
type IdempotencyMeta struct {
	UserID       int64
	DeviceID     string
	ChatJID      string
	ConnectionID string
	Kind         string
	// ContentHash binds the key to the exact content first claimed
	// (poll question/options, vote options). Empty = unbound legacy
	// kinds. A mismatch is ClaimConflict, never a replay.
	ContentHash string
}

// IdempotencyResult is the stored outcome of a completed send.
type IdempotencyResult struct {
	MessageID string `json:"message_id"`
	Status    string `json:"status"`
}

// ClaimIdempotencyKey claims key for this send, or reports what the
// existing claim says. The claim and its follow-up reads run inside one
// transaction; the store serializes writers (single connection), so two
// concurrent claims cannot both win.
func (s *Store) ClaimIdempotencyKey(ctx context.Context, tenantID, key string, meta IdempotencyMeta) (ClaimOutcome, *IdempotencyResult, error) {
	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	var outcome ClaimOutcome
	var result *IdempotencyResult
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		// Fast path: insert the fresh pending claim.
		res, err := tx.ExecContext(ctx, `
INSERT INTO sent_message_idempotency
  (tenant_id, idempotency_key, user_id, device_id, chat_jid, connection_id, kind, content_hash, status, created_at, updated_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?, ?)
ON CONFLICT(tenant_id, idempotency_key) DO NOTHING`,
			tenantID, key, meta.UserID, meta.DeviceID, meta.ChatJID, meta.ConnectionID, meta.Kind, meta.ContentHash,
			nowMs, nowMs, nowMs+IdempotencyResultTTL.Milliseconds())
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			outcome = ClaimClaimed
			return nil
		}

		// The key already exists: read the stored claim.
		var stored IdempotencyMeta
		var status, resultJSON string
		var createdAt, expiresAt int64
		var resultNull sql.NullString
		err = tx.QueryRowContext(ctx, `
SELECT user_id, device_id, chat_jid, connection_id, kind, content_hash, status, result_json, created_at, expires_at
FROM sent_message_idempotency WHERE tenant_id = ? AND idempotency_key = ?`,
			tenantID, key).Scan(
			&stored.UserID, &stored.DeviceID, &stored.ChatJID, &stored.ConnectionID, &stored.Kind, &stored.ContentHash,
			&status, &resultNull, &createdAt, &expiresAt)
		if err != nil {
			return err
		}
		if resultNull.Valid {
			resultJSON = resultNull.String
		}

		// Blast keys are NEVER reclaimed while their recipient is
		// non-terminal (round 2): an expired 'sent' result replays
		// instead of re-arming a second send after a >24h recovery,
		// a stale 'pending' becomes 'unknown', and a recorded
		// 'failed' replays as failed — one attempt per recipient,
		// ever. The engine terminalizes the recipient from this
		// record (ReclaimStaleBlastSending / DecideBlastSend).
		if len(key) > 6 && key[:6] == "blast:" {
			var open int
			if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM blast_recipients
WHERE tenant_id = ? AND send_idempotency_key = ?
  AND status IN ('pending', 'sending')`, tenantID, key).Scan(&open); err != nil {
				return err
			}
			if open > 0 {
				switch status {
				case "sent", "unknown", "failed":
					result = &IdempotencyResult{Status: status}
					if resultJSON != "" {
						if err := json.Unmarshal([]byte(resultJSON), result); err != nil {
							return err
						}
						result.Status = status
					}
					outcome = ClaimReplay
					return nil
				case "pending":
					if createdAt <= now.Add(-IdempotencyPendingStaleAfter).UnixMilli() {
						if _, err := tx.ExecContext(ctx, `
UPDATE sent_message_idempotency
SET status = 'unknown', result_json = '{"message_id":"","status":"unknown"}', updated_at = ?
WHERE tenant_id = ? AND idempotency_key = ? AND status = 'pending'`,
							nowMs, tenantID, key); err != nil {
							return err
						}
						result = &IdempotencyResult{Status: "unknown"}
						outcome = ClaimReplay
						return nil
					}
					outcome = ClaimInProgress
					return nil
				}
			}
		}

		// Same key, different send: refuse, never replay another
		// send. Exception: a definitively-failed (or expired) claim
		// may be reclaimed with new content — nothing was dispatched.
		if stored != meta {
			sameSend := stored.UserID == meta.UserID && stored.DeviceID == meta.DeviceID &&
				stored.ChatJID == meta.ChatJID && stored.ConnectionID == meta.ConnectionID &&
				stored.Kind == meta.Kind
			if sameSend && (status == "failed" || (expiresAt <= nowMs && status != "pending" && status != "unknown")) {
				if err := s.reclaimIdempotencyTx(ctx, tx, tenantID, key, nowMs); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `
UPDATE sent_message_idempotency SET content_hash = ?
WHERE tenant_id = ? AND idempotency_key = ?`, meta.ContentHash, tenantID, key); err != nil {
					return err
				}
				outcome = ClaimClaimed
				return nil
			}
			outcome = ClaimConflict
			return nil
		}
		// An expired result is a fresh attempt (the 24h TTL
		// lapsed) — except 'unknown': an unconfirmed outcome is
		// never auto-resent, even after the TTL, until reconciled.
		if expiresAt <= nowMs && status != "pending" && status != "unknown" {
			if err := s.reclaimIdempotencyTx(ctx, tx, tenantID, key, nowMs); err != nil {
				return err
			}
			outcome = ClaimClaimed
			return nil
		}
		switch status {
		case "pending":
			if createdAt <= now.Add(-IdempotencyPendingStaleAfter).UnixMilli() {
				// Stale pending: the claiming process died (or hung)
				// mid-send. Whether the gateway accepted the send is
				// unconfirmed, so the claim becomes 'unknown' and
				// replays as such — never a blind resend. Reconcile
				// via ResolveUnknownIdempotencyKey once the chat
				// history shows whether the message went out.
				if _, err := tx.ExecContext(ctx, `
UPDATE sent_message_idempotency
SET status = 'unknown', result_json = '{"message_id":"","status":"unknown"}', updated_at = ?
WHERE tenant_id = ? AND idempotency_key = ? AND status = 'pending'`,
					nowMs, tenantID, key); err != nil {
					return err
				}
				result = &IdempotencyResult{Status: "unknown"}
				outcome = ClaimReplay
				return nil
			}
			outcome = ClaimInProgress
		case "failed":
			// A gateway-rejected send may re-attempt with the same key.
			if err := s.reclaimIdempotencyTx(ctx, tx, tenantID, key, nowMs); err != nil {
				return err
			}
			outcome = ClaimClaimed
		case "sent", "unknown":
			// Terminal: replay the stored result, never resend. An
			// 'unknown' send may already have gone out.
			result = &IdempotencyResult{Status: status}
			if resultJSON != "" {
				if err := json.Unmarshal([]byte(resultJSON), result); err != nil {
					return err
				}
			}
			outcome = ClaimReplay
		default:
			return errors.New("lite store: unknown idempotency status " + status)
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	return outcome, result, nil
}

// reclaimIdempotencyTx resets a claim row to a fresh pending claim.
func (s *Store) reclaimIdempotencyTx(ctx context.Context, tx *sql.Tx, tenantID, key string, nowMs int64) error {
	_, err := tx.ExecContext(ctx, `
UPDATE sent_message_idempotency
SET status = 'pending', result_json = NULL, created_at = ?, updated_at = ?, expires_at = ?
WHERE tenant_id = ? AND idempotency_key = ?`,
		nowMs, nowMs, nowMs+IdempotencyResultTTL.Milliseconds(), tenantID, key)
	return err
}

// CompleteIdempotencyKey records the outcome of a send. A nil result
// stores just the status (e.g. 'unknown' with no message id). Only a
// pending row is completed, so a reclaimed key cannot be overwritten
// by the attempt that lost it.
func (s *Store) CompleteIdempotencyKey(ctx context.Context, tenantID, key, status string, result *IdempotencyResult) error {
	if result == nil {
		result = &IdempotencyResult{Status: status}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	nowMs := time.Now().UTC().UnixMilli()
	_, err = s.db.ExecContext(ctx, `
UPDATE sent_message_idempotency
SET status = ?, result_json = ?, updated_at = ?, expires_at = ?
WHERE tenant_id = ? AND idempotency_key = ? AND status = 'pending'`,
		status, string(raw), nowMs, nowMs+IdempotencyResultTTL.Milliseconds(), tenantID, key)
	return err
}

// ResolveUnknownIdempotencyKey is the reconciliation path for an
// 'unknown' (unconfirmed-outcome) send: after checking the chat
// history for whether the message actually went out, an operator
// records the truth — sent=true with the message id found in the
// history (the key then replays that result), or sent=false when
// the message provably never arrived (the key becomes 'failed'
// and may re-attempt). Until this is called the key stays blocked:
// no automatic retry/resend ever re-arms it. Only an 'unknown' row
// can be resolved; anything else is ErrNotFound. There is no HTTP
// route for this yet — it is the documented manual path (see the
// PR-B notes), deliberately not a client-callable unblock.
func (s *Store) ResolveUnknownIdempotencyKey(ctx context.Context, tenantID, key string, sent bool, messageID string) error {
	status := "failed"
	result := &IdempotencyResult{Status: status}
	if sent {
		status = "sent"
		result = &IdempotencyResult{MessageID: messageID, Status: status}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	nowMs := time.Now().UTC().UnixMilli()
	res, err := s.db.ExecContext(ctx, `
UPDATE sent_message_idempotency
SET status = ?, result_json = ?, updated_at = ?, expires_at = ?
WHERE tenant_id = ? AND idempotency_key = ? AND status = 'unknown'`,
		status, string(raw), nowMs, nowMs+IdempotencyResultTTL.Milliseconds(), tenantID, key)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteExpiredIdempotencyKeys purges rows past their TTL (expires_at
// <= now) — except 'unknown' rows, whose unconfirmed outcome stays
// blocked until reconciled (ResolveUnknownIdempotencyKey); purging
// one would silently re-arm the key for an auto-resend. A 'pending'
// row carries the same 24h expires_at as a completed one, and
// deleting it then cannot break an in-flight send: pending
// protection already lapses after IdempotencyPendingStaleAfter
// (5m), when ClaimIdempotencyKey turns the claim 'unknown' — a send
// still running 24h later lost its claim long before the purge.
// Keeping expired pending rows instead would leak one row per
// crashed send forever. Returns the number of rows removed.
//
// Blast exception (Instinct blockers, rounds 1-2): a
// 'blast:<recipient_id>' key is NEVER purged — not while its
// recipient is non-terminal (a recovery after >24h must replay the
// original send, not re-arm it) and not after, either: the key row
// is part of the recipient's durable outcome record, retained with
// the recipient row itself. Blast volume is hard-capped, so the
// retention is bounded by the recipient table it mirrors.
func (s *Store) DeleteExpiredIdempotencyKeys(ctx context.Context, tenantID string, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
DELETE FROM sent_message_idempotency
WHERE tenant_id = ? AND expires_at <= ? AND status != 'unknown'
  AND idempotency_key NOT LIKE 'blast:%'`,
		tenantID, now.UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ClaimGatewayEvent claims a gateway-event fingerprint (at-most-once
// ingestion, Lite gateway-events-repo.ts). Returns true on first sight,
// false on a redelivery. Standalone claim only — production
// MESSAGE_RECEIVED ingestion uses ClaimAndPersistGatewayMessage so the
// claim and the message persist atomically (L-03).
func (s *Store) ClaimGatewayEvent(ctx context.Context, tenantID, fingerprint string) (bool, error) {
	return claimGatewayEvent(ctx, s.db, tenantID, fingerprint)
}

func claimGatewayEvent(ctx context.Context, ex execer, tenantID, fingerprint string) (bool, error) {
	res, err := ex.ExecContext(ctx, `
INSERT INTO processed_gateway_events (tenant_id, fingerprint, received_at)
VALUES (?, ?, ?)
ON CONFLICT(tenant_id, fingerprint) DO NOTHING`,
		tenantID, fingerprint, time.Now().UTC().UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// GatewayMessageOutcome is what ClaimAndPersistGatewayMessage did.
type GatewayMessageOutcome int

const (
	// GatewayMessagePersisted: first sight; the claim and the cached
	// message committed together. Broadcast/hooks may run now.
	GatewayMessagePersisted GatewayMessageOutcome = iota
	// GatewayMessageDuplicate: the fingerprint was already claimed;
	// nothing was written. No broadcast, no hooks.
	GatewayMessageDuplicate
	// GatewayMessageTombstoneDropped: a late event for a deleted chat
	// (eventMs at or before the tombstone). The claim IS committed —
	// the event was definitively processed (dropped by policy, not
	// failed), so a redelivery stays dropped even if the tombstone is
	// later cleared, and nothing resurrects. No broadcast, no hooks.
	GatewayMessageTombstoneDropped
)

// ClaimAndPersistGatewayMessage claims fingerprint and persists msg in
// ONE transaction (L-03): if the tombstone check or the upsert fails,
// the claim rolls back with it, so a redelivery can succeed instead of
// being dropped as a duplicate of a message that was never stored.
// The tombstone guard runs inside the same transaction, keyed by the
// message's (connection, device, chat); eventMs is the message's event
// time (0/unparseable counts as late, Lite semantics). Returns the
// stored row only on GatewayMessagePersisted.
func (s *Store) ClaimAndPersistGatewayMessage(ctx context.Context, tenantID, fingerprint string, msg CachedMessage, opts UpsertCachedOptions, eventMs int64) (GatewayMessageOutcome, *CachedMessage, error) {
	// Round 13: canonical addressing before the tombstone lookup
	// and persist — the gateway-event path stores/looks up the
	// same form the batch path does.
	msg.ChatJID = CanonicalCachedJID(msg.ChatJID)
	msg.SenderJID = CanonicalCachedJID(msg.SenderJID)
	reg := &blastSuppressionWriteReg{} // round 10/11 identity-pair cache
	defer reg.finish()
	outcome := GatewayMessageDuplicate
	var stored *CachedMessage
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		claimed, err := claimGatewayEvent(ctx, tx, tenantID, fingerprint)
		if err != nil {
			return err
		}
		if !claimed {
			return nil // duplicate: commit the no-op
		}
		deleted, err := getDeletedChat(ctx, tx, tenantID, msg.ConnectionID, msg.DeviceID, msg.ChatJID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if deleted != nil && eventMs <= deleted.DeletedAtMs {
			outcome = GatewayMessageTombstoneDropped
			return nil // commit the claim, persist nothing
		}
		row, err := s.upsertCachedMessageTx(ctx, tx, tenantID, msg, opts, time.Now().UTC(), reg, nil)
		if err != nil {
			return err // rolls the claim back too
		}
		outcome = GatewayMessagePersisted
		stored = &row
		return nil
	})
	if err != nil {
		return GatewayMessageDuplicate, nil, err
	}
	return outcome, stored, nil
}

// GatewayMessageBatchItem is one ordinary gateway message in a group
// commit: same fields ClaimAndPersistGatewayMessage takes singly.
type GatewayMessageBatchItem struct {
	TenantID    string
	Fingerprint string
	Message     CachedMessage
	Options     UpsertCachedOptions
	EventMs     int64
}

// GatewayMessageBatchResult is the per-item outcome of a group commit.
// Err is set when that item alone failed (its claim rolled back to its
// savepoint, so a redelivery can succeed) or when the whole batch
// failed to commit (every item then carries the commit error and
// nothing was persisted, claimed, or dropped).
type GatewayMessageBatchResult struct {
	Outcome GatewayMessageOutcome
	Stored  *CachedMessage
	Err     error
}

// ClaimAndPersistGatewayMessages is the group-commit form of
// ClaimAndPersistGatewayMessage: many ordinary messages share ONE
// SQLite transaction (one WAL commit/fsync instead of one per
// message), while each item keeps the exact single-message L-03
// contract through its own SAVEPOINT:
//
//   - items run sequentially in slice order, so a duplicate later in
//     the batch sees the first copy's claim and is dropped, and seqs
//     are assigned in submission order;
//   - one item's failure rolls back only its claim/upsert — the rest
//     still commit, and a redelivery of the failed fingerprint (even
//     later in the same batch) is a first delivery, not a duplicate;
//   - a tombstone-late item commits its claim and drops, exactly as
//     singly;
//   - if the batch commit itself fails, every item reports the error
//     and nothing is claimed or stored, so every sender redelivers.
//
// Callers must only batch ordinary messages whose post-commit effects
// (broadcast, hooks) they run after this returns, in item order, and
// only for items with Err == nil and Outcome == Persisted. STOP,
// edited/ID-less, reaction, revoke and lifecycle events stay on their
// existing single paths.
func (s *Store) ClaimAndPersistGatewayMessages(ctx context.Context, items []GatewayMessageBatchItem) []GatewayMessageBatchResult {
	results := make([]GatewayMessageBatchResult, len(items))
	for i := range results {
		results[i].Outcome = GatewayMessageDuplicate
	}
	if len(items) == 0 {
		return results
	}
	reg := &blastSuppressionWriteReg{} // one registration for the whole commit
	defer reg.finish()
	batch := newCachedMessageBatchState()
	now := time.Now().UTC()
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		for i, item := range items {
			msg := item.Message
			msg.ChatJID = CanonicalCachedJID(msg.ChatJID)
			msg.SenderJID = CanonicalCachedJID(msg.SenderJID)
			if _, err := tx.ExecContext(ctx, `SAVEPOINT gateway_batch_item`); err != nil {
				return err
			}
			outcome, stored, itemErr := func() (GatewayMessageOutcome, *CachedMessage, error) {
				claimed, err := claimGatewayEvent(ctx, tx, item.TenantID, item.Fingerprint)
				if err != nil {
					return GatewayMessageDuplicate, nil, err
				}
				if !claimed {
					return GatewayMessageDuplicate, nil, nil
				}
				deleted, err := getDeletedChat(ctx, tx, item.TenantID, msg.ConnectionID, msg.DeviceID, msg.ChatJID)
				if err != nil && !errors.Is(err, ErrNotFound) {
					return GatewayMessageDuplicate, nil, err
				}
				if deleted != nil && item.EventMs <= deleted.DeletedAtMs {
					return GatewayMessageTombstoneDropped, nil, nil
				}
				row, err := s.upsertCachedMessageTx(ctx, tx, item.TenantID, msg, item.Options, now, reg, batch)
				if err != nil {
					return GatewayMessageDuplicate, nil, err
				}
				return GatewayMessagePersisted, &row, nil
			}()
			if itemErr != nil {
				// Roll back only this item's claim/upsert; the
				// batch (and its other claims) survives.
				if _, err := tx.ExecContext(ctx, `ROLLBACK TO gateway_batch_item`); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `RELEASE gateway_batch_item`); err != nil {
					return err
				}
				results[i].Err = itemErr
				continue
			}
			if _, err := tx.ExecContext(ctx, `RELEASE gateway_batch_item`); err != nil {
				return err
			}
			results[i].Outcome = outcome
			results[i].Stored = stored
		}
		return nil
	})
	if err != nil {
		// Nothing committed: no claim, row, or tombstone drop from
		// this batch is durable, so every item must be redelivered.
		// Items that already failed keep their own error.
		for i := range results {
			if results[i].Err == nil {
				results[i].Err = err
			}
			results[i].Outcome = GatewayMessageDuplicate
			results[i].Stored = nil
		}
	}
	return results
}

// PurgeExpiredGatewayEvents deletes fingerprints older than the
// retention window (received_at strictly before the cutoff). Returns
// the number of rows removed.
func (s *Store) PurgeExpiredGatewayEvents(ctx context.Context, tenantID string, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
DELETE FROM processed_gateway_events WHERE tenant_id = ? AND received_at < ?`,
		tenantID, before.UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PurgeExpiredDedupState purges, for every tenant, gateway-event
// fingerprints older than GatewayEventRetention and idempotency keys
// past their TTL, as of now (L-03: the periodic production caller is
// the EventIngest lifecycle ticker). Each delete stays tenant-scoped;
// a tenant deleted since the last purge takes its rows with it via ON
// DELETE CASCADE, so iterating live tenants misses nothing. One
// tenant's failure does not skip the rest; failures are joined.
// Returns the rows removed from each table.
func (s *Store) PurgeExpiredDedupState(ctx context.Context, now time.Time) (gatewayEvents, idempotencyKeys int64, err error) {
	tenants, err := s.ListTenants(ctx)
	if err != nil {
		return 0, 0, err
	}
	var errs []error
	for _, tenant := range tenants {
		n, err := s.PurgeExpiredGatewayEvents(ctx, tenant.ID, now.Add(-GatewayEventRetention))
		gatewayEvents += n
		if err != nil {
			errs = append(errs, err)
		}
		n, err = s.DeleteExpiredIdempotencyKeys(ctx, tenant.ID, now)
		idempotencyKeys += n
		if err != nil {
			errs = append(errs, err)
		}
	}
	return gatewayEvents, idempotencyKeys, errors.Join(errs...)
}

// LookupIdempotency returns a key's stored status/result without
// claiming it (rating mode-switch guard: a prior poll/text prompt
// for the same closed event must block the other mode's send).
func (s *Store) LookupIdempotency(ctx context.Context, tenantID, key string) (string, *IdempotencyResult, bool, error) {
	var status string
	var resultNull sql.NullString
	err := s.db.QueryRowContext(ctx, `
SELECT status, result_json FROM sent_message_idempotency
WHERE tenant_id = ? AND idempotency_key = ?`, tenantID, key).Scan(&status, &resultNull)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, false, nil
	}
	if err != nil {
		return "", nil, false, err
	}
	var result *IdempotencyResult
	if resultNull.Valid && resultNull.String != "" {
		result = &IdempotencyResult{}
		if err := json.Unmarshal([]byte(resultNull.String), result); err != nil {
			return status, nil, true, err
		}
	}
	return status, result, true, nil
}
