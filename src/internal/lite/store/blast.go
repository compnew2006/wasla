package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/blaststop"
)

// Restricted Blast persistence (migration 021). Every row is
// tenant-scoped; cross-tenant reads are ErrNotFound (404, never a
// leak). The engine's safety rests on three atomic primitives here:
// recipient claim (CAS pending→sending), daily-cap reservation
// (one transaction, never refunded), and campaign status CAS.

var (
	// ErrBlastIdempotencyExists marks a campaign insert that lost the
	// (tenant, idempotency_key) unique race; the caller reloads the
	// winning row and compares content hashes.
	ErrBlastIdempotencyExists = errors.New("lite store: blast idempotency key already exists")
	// ErrBlastFenced marks a finish/unclaim/decision attempted by a
	// worker whose lease token no longer owns the recipient (lease
	// expired and/or reclaimed by another worker). The stale worker
	// must not complete, fail, or send.
	ErrBlastFenced = errors.New("lite store: blast recipient claim fenced (stale worker)")
	// ErrBlastOptOutRemovalRefused marks a DELETE opt-out that lacks
	// an opt-in NEWER than the opt-out (409): an old CSV attestation
	// can never silently override a later STOP.
	ErrBlastOptOutRemovalRefused = errors.New("lite store: blast opt-out removal requires a newer opt-in")
	// ErrBlastOptOutStillSuppressed marks a removal that deleted
	// the liftable record(s) while another STOP on an unproven /
	// ambiguous identity link still blocks the recipient
	// (round 16): the API must say so explicitly, never a bare
	// success. DeleteBlastOptOutWithState reports it as state,
	// not error, because the deletion itself committed.
	ErrBlastOptOutStillSuppressed = errors.New("lite store: blast opt-out removed but recipient is still suppressed by an unproven identity link")
	// ErrBlastActorNotSuperAdmin marks a Blast write whose actor is
	// not an ACTIVE platform super-admin at the instant of the
	// write transaction (round 5): the role check runs INSIDE the
	// same BEGIN IMMEDIATE transaction as the write, so a demotion
	// landing during the request either commits first (and this
	// write refuses, nothing written) or waits for this write to
	// commit (the write legitimately preceded the revocation).
	ErrBlastActorNotSuperAdmin = errors.New("lite store: blast actor is not an active platform super-admin")
	// ErrBlastSnapshotChanged marks a send decision whose
	// suppression snapshot generation moved (or a registered
	// suppression/identity write is in flight) between the
	// caller's file-STOP read and the decision transaction
	// (round 11): the transaction rolls back with NOTHING
	// applied — no skip, no pause, no send intent — and the
	// caller re-reads the file state and retries, so the
	// initial skip/stop dispositions are decided on the same
	// consistent snapshot as the final recheck.
	ErrBlastSnapshotChanged = errors.New("lite store: blast suppression snapshot changed during decision")
)

// requireBlastSuperAdminTx is the in-transaction authority check
// every actor-driven Blast write runs first (round 5). The caller
// must hold the write lock (withImmediateTx) so the check and the
// write are atomic against a concurrent demotion/deactivation.
func requireBlastSuperAdminTx(ctx context.Context, ex blastQuerier, actorUserID int64) error {
	super, err := isSuperAdminUserTx(ctx, ex, actorUserID)
	if err != nil {
		return err
	}
	if !super {
		return ErrBlastActorNotSuperAdmin
	}
	return nil
}

// BlastCampaign is one blast_campaigns row. Counts is derived from
// blast_recipients at read time (never stored, so it cannot drift);
// TotalCount/ExcludedCount freeze the creation-time CSV outcome.
type BlastCampaign struct {
	ID              string
	TenantID        string
	DeviceID        string // storage id
	ConnectionID    string // '' = embedded
	Name            string
	Template        string
	Status          string // draft|running|paused|cancelled|completed|failed
	IntervalSeconds int
	ScheduledAt     *time.Time
	NextSendAt      *time.Time
	CreatedBy       int64
	IdempotencyKey  string
	ContentHash     string
	TotalCount      int
	ExcludedCount   int
	Counts          map[string]int
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// BlastRecipient is one blast_recipients row. Excluded rows with a
// trustworthy phone (opted out / blocked / over campaign cap) are
// stored as skipped_* so the campaign detail shows them; rows with
// no valid phone or no opt-in evidence exist only in the preview
// response and the audit log.
type BlastRecipient struct {
	ID            string
	CampaignID    string
	TenantID      string
	Phone         string // normalized international digits
	JID           string
	VariablesJSON string
	OptInSource   string
	OptInAt       time.Time
	Status        string
	MessageID     string
	Error         string
	Attempts      int
	// Claim fencing (migration 022): worker id + random lease token
	// + epoch of the current claim; empty when unclaimed.
	ClaimWorker string
	ClaimToken  string
	ClaimEpoch  int
	// Durable send intent/outcome on the recipient itself:
	// SendIdempotencyKey is stamped by the atomic send decision
	// before the gateway call; SendOutcome is '' | intent | sent |
	// failed | unknown. It survives idempotency-key purge, so a
	// late recovery can never resend an unconfirmed message.
	SendIdempotencyKey string
	SendOutcome        string
	ClaimedAt          *time.Time
	SentAt             *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// BlastOptIn is one blast_opt_ins row: the recorded consent evidence
// for a phone, upserted from campaign CSVs.
type BlastOptIn struct {
	TenantID   string
	Phone      string
	Source     string
	OptedInAt  time.Time
	RecordedBy int64
	// Device the attestation was uploaded for (migration 022).
	DeviceID     string
	ConnectionID string
	// CSVRowHash + UploadedAt (migration 024): which exact CSV row
	// attested this consent and when it was uploaded — with Source,
	// OptedInAt, RecordedBy, device pair and tenant, the full
	// auditable attestation record.
	CSVRowHash string
	UploadedAt time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// BlastOptOut is one blast_opt_outs row. An opt-out always wins over
// an opt-in at send time; the opt-in row is kept as evidence.
// DeviceID/ConnectionID attribute an inbound STOP to the device it
// arrived on (migration 023): an unresolved 'lid:<digits>' opt-out
// pauses Blast sends from that device until resolved/reviewed.
type BlastOptOut struct {
	TenantID     string
	Phone        string
	Source       string // manual | inbound_keyword
	Keyword      string
	Reason       string
	DeviceID     string
	ConnectionID string
	CreatedAt    time.Time
}

// BlastUsageRow is one blast_daily_usage row (per device per date).
type BlastUsageRow struct {
	DeviceID      string
	UsageDate     string
	ReservedCount int
}

// BlastAuditEntry is one blast_audit row. ActorUserID 0 = system
// (engine transitions, inbound opt-out keyword).
type BlastAuditEntry struct {
	TenantID    string
	ActorUserID int64
	Action      string
	CampaignID  string
	DeviceID    string
	Detail      map[string]any
	CreatedAt   time.Time
}

const blastCampaignColumns = `id, tenant_id, device_id, connection_id, name, template,
  status, interval_seconds, scheduled_at, next_send_at, created_by,
  idempotency_key, content_hash, total_count, excluded_count, created_at, updated_at`

func scanBlastCampaign(row rowScanner) (*BlastCampaign, error) {
	var c BlastCampaign
	var scheduled, nextSend sql.NullInt64
	var created, updated int64
	if err := row.Scan(&c.ID, &c.TenantID, &c.DeviceID, &c.ConnectionID, &c.Name,
		&c.Template, &c.Status, &c.IntervalSeconds, &scheduled, &nextSend,
		&c.CreatedBy, &c.IdempotencyKey, &c.ContentHash, &c.TotalCount,
		&c.ExcludedCount, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	c.ScheduledAt = fromUnixPtr(scheduled)
	c.NextSendAt = fromUnixPtr(nextSend)
	c.CreatedAt = fromUnix(created)
	c.UpdatedAt = fromUnix(updated)
	c.Counts = map[string]int{}
	return &c, nil
}

const blastRecipientColumns = `id, campaign_id, tenant_id, phone, jid, variables_json,
  opt_in_source, opt_in_at, status, message_id, error, attempts,
  claimed_at, sent_at, created_at, updated_at,
  claim_worker, claim_token, claim_epoch, send_idempotency_key, send_outcome`

func scanBlastRecipient(row rowScanner) (*BlastRecipient, error) {
	var r BlastRecipient
	var optInAt, created, updated int64
	var claimed, sent sql.NullInt64
	if err := row.Scan(&r.ID, &r.CampaignID, &r.TenantID, &r.Phone, &r.JID,
		&r.VariablesJSON, &r.OptInSource, &optInAt, &r.Status, &r.MessageID,
		&r.Error, &r.Attempts, &claimed, &sent, &created, &updated,
		&r.ClaimWorker, &r.ClaimToken, &r.ClaimEpoch,
		&r.SendIdempotencyKey, &r.SendOutcome); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.OptInAt = fromUnix(optInAt)
	r.ClaimedAt = fromUnixPtr(claimed)
	r.SentAt = fromUnixPtr(sent)
	r.CreatedAt = fromUnix(created)
	r.UpdatedAt = fromUnix(updated)
	return &r, nil
}

// blastCounts fills Counts for the given campaigns from recipients.
func (s *Store) blastCounts(ctx context.Context, campaigns []*BlastCampaign) error {
	if len(campaigns) == 0 {
		return nil
	}
	byID := make(map[string]*BlastCampaign, len(campaigns))
	placeholders := make([]string, len(campaigns))
	args := make([]any, len(campaigns))
	for i, c := range campaigns {
		byID[c.ID] = c
		placeholders[i] = "?"
		args[i] = c.ID
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT campaign_id, status, COUNT(*) FROM blast_recipients
WHERE campaign_id IN (`+strings.Join(placeholders, ",")+`)
GROUP BY campaign_id, status`, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var campaignID, status string
		var n int
		if err := rows.Scan(&campaignID, &status, &n); err != nil {
			return err
		}
		if c := byID[campaignID]; c != nil {
			c.Counts[status] = n
		}
	}
	return rows.Err()
}

func insertBlastAuditTx(ctx context.Context, ex execer, e BlastAuditEntry) error {
	detail := e.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	at := e.CreatedAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err = ex.ExecContext(ctx, `
INSERT INTO blast_audit (tenant_id, actor_user_id, action, campaign_id, device_id, detail_json, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		e.TenantID, e.ActorUserID, e.Action, e.CampaignID, e.DeviceID, string(raw), unix(at))
	return err
}

// InsertBlastAudit appends one audit row.
func (s *Store) InsertBlastAudit(ctx context.Context, e BlastAuditEntry) error {
	return insertBlastAuditTx(ctx, s.db, e)
}

// CreateBlastCampaign inserts the campaign, its recipients, the
// opt-in evidence upserts, and the creation audit rows in ONE
// BEGIN IMMEDIATE transaction: a campaign never exists
// half-populated. The actor's platform super-admin role is
// re-verified INSIDE that same transaction (round 5), before any
// insert: a demotion/deactivation landing during the request
// either committed first (this refuses with
// ErrBlastActorNotSuperAdmin and writes nothing — no campaign, no
// recipients, no opt-in evidence, no audit) or waits on the write
// lock until this creation commits. IDs and timestamps are
// generated when empty.
func (s *Store) CreateBlastCampaign(ctx context.Context, actorUserID int64, c *BlastCampaign,
	recipients []*BlastRecipient, optIns []BlastOptIn, audit []BlastAuditEntry) error {
	defer BeginBlastSuppressionWrite()() // round 10: opt-in attestations change suppression
	now := time.Now().UTC()
	if c.ID == "" {
		c.ID = newID("blast")
	}
	c.CreatedAt, c.UpdatedAt = now, now
	return s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if actorUserID != c.CreatedBy {
			return ErrBlastActorNotSuperAdmin
		}
		if err := requireBlastSuperAdminTx(ctx, tx, actorUserID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO blast_campaigns (id, tenant_id, device_id, connection_id, name, template,
  status, interval_seconds, scheduled_at, next_send_at, created_by,
  idempotency_key, content_hash, total_count, excluded_count, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.TenantID, c.DeviceID, c.ConnectionID, c.Name, c.Template,
			c.Status, c.IntervalSeconds, toUnixPtr(c.ScheduledAt), toUnixPtr(c.NextSendAt),
			c.CreatedBy, c.IdempotencyKey, c.ContentHash, c.TotalCount, c.ExcludedCount,
			unix(now), unix(now))
		if err != nil {
			if isUniqueViolation(err) {
				return ErrBlastIdempotencyExists
			}
			return fmt.Errorf("lite store: create blast campaign: %w", err)
		}
		for _, r := range recipients {
			// Round 13: canonical recipient identity at the store
			// funnel, whatever spelling the caller carried.
			if k, ok := CanonicalBlastIdentity(r.Phone); ok && !strings.HasPrefix(k, "lid:") {
				r.Phone = k
			}
			r.JID = CanonicalCachedJID(r.JID)
			if r.ID == "" {
				r.ID = newID("brc")
			}
			r.CampaignID, r.TenantID = c.ID, c.TenantID
			r.CreatedAt, r.UpdatedAt = now, now
			if _, err := tx.ExecContext(ctx, `
INSERT INTO blast_recipients (id, campaign_id, tenant_id, phone, jid, variables_json,
  opt_in_source, opt_in_at, status, message_id, error, attempts, claimed_at, sent_at,
  created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', 0, NULL, NULL, ?, ?)`,
				r.ID, r.CampaignID, r.TenantID, r.Phone, r.JID, r.VariablesJSON,
				r.OptInSource, unix(r.OptInAt), r.Status, unix(now), unix(now)); err != nil {
				return fmt.Errorf("lite store: create blast recipient: %w", err)
			}
		}
		for _, oi := range optIns {
			if k, ok := CanonicalBlastIdentity(oi.Phone); ok && !strings.HasPrefix(k, "lid:") {
				oi.Phone = k
			}
			if oi.UploadedAt.IsZero() {
				oi.UploadedAt = now
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, recorded_by, created_at, updated_at, device_id, connection_id, csv_row_hash, uploaded_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, phone) DO UPDATE SET
  source = excluded.source, opted_in_at = excluded.opted_in_at,
  recorded_by = excluded.recorded_by, updated_at = excluded.updated_at,
  device_id = excluded.device_id, connection_id = excluded.connection_id,
  csv_row_hash = excluded.csv_row_hash, uploaded_at = excluded.uploaded_at
WHERE excluded.opted_in_at >= blast_opt_ins.opted_in_at`,
				c.TenantID, oi.Phone, oi.Source, unix(oi.OptedInAt), oi.RecordedBy,
				unix(now), unix(now), oi.DeviceID, oi.ConnectionID,
				oi.CSVRowHash, unix(oi.UploadedAt)); err != nil {
				return fmt.Errorf("lite store: upsert blast opt-in: %w", err)
			}
		}
		for _, e := range audit {
			e.TenantID, e.CampaignID, e.DeviceID = c.TenantID, c.ID, c.DeviceID
			if err := insertBlastAuditTx(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetBlastCampaign returns one tenant-scoped campaign with counts.
func (s *Store) GetBlastCampaign(ctx context.Context, tenantID, id string) (*BlastCampaign, error) {
	c, err := scanBlastCampaign(s.db.QueryRowContext(ctx,
		"SELECT "+blastCampaignColumns+" FROM blast_campaigns WHERE tenant_id = ? AND id = ?",
		tenantID, id))
	if err != nil {
		return nil, err
	}
	if err := s.blastCounts(ctx, []*BlastCampaign{c}); err != nil {
		return nil, err
	}
	return c, nil
}

// GetBlastCampaignByIdempotencyKey returns the campaign a tenant
// already created under key, or ErrNotFound.
func (s *Store) GetBlastCampaignByIdempotencyKey(ctx context.Context, tenantID, key string) (*BlastCampaign, error) {
	c, err := scanBlastCampaign(s.db.QueryRowContext(ctx,
		"SELECT "+blastCampaignColumns+" FROM blast_campaigns WHERE tenant_id = ? AND idempotency_key = ?",
		tenantID, key))
	if err != nil {
		return nil, err
	}
	if err := s.blastCounts(ctx, []*BlastCampaign{c}); err != nil {
		return nil, err
	}
	return c, nil
}

// ListBlastCampaigns returns a tenant's campaigns, newest first.
func (s *Store) ListBlastCampaigns(ctx context.Context, tenantID string, limit, offset int) ([]*BlastCampaign, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+blastCampaignColumns+` FROM blast_campaigns
WHERE tenant_id = ? ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`,
		tenantID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*BlastCampaign
	for rows.Next() {
		c, err := scanBlastCampaign(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.blastCounts(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListBlastRecipients returns one campaign's recipients (tenant
// scoped), oldest first, plus the total for pagination.
func (s *Store) ListBlastRecipients(ctx context.Context, tenantID, campaignID string, limit, offset int) ([]*BlastRecipient, int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM blast_recipients WHERE tenant_id = ? AND campaign_id = ?`,
		tenantID, campaignID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+blastRecipientColumns+` FROM blast_recipients
WHERE tenant_id = ? AND campaign_id = ? ORDER BY created_at, id LIMIT ? OFFSET ?`,
		tenantID, campaignID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []*BlastRecipient
	for rows.Next() {
		r, err := scanBlastRecipient(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// TransitionBlastCampaign CAS-moves a campaign from one of `from`
// to `to`, optionally rescheduling next_send_at, and writes the
// audit row in the same transaction. Cancelling also terminalizes
// pending recipients as skipped_cancelled (a recipient already
// claimed 'sending' finishes its single attempt — the send
// idempotency key makes a double send impossible). Returns false
// when the CAS lost (wrong current status or cross-tenant).
func (s *Store) TransitionBlastCampaign(ctx context.Context, tenantID, id string,
	from []string, to string, nextSendAt *time.Time, setNextSend bool,
	audit BlastAuditEntry) (bool, error) {
	now := time.Now().UTC()
	moved := false
	// Round 5: the actor role check runs inside the same BEGIN
	// IMMEDIATE transaction as the transition write, so a demotion
	// landing during the request cannot be outrun by the write.
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if err := requireBlastSuperAdminTx(ctx, tx, audit.ActorUserID); err != nil {
			return err
		}
		placeholders := make([]string, len(from))
		args := []any{to, unix(now)}
		if setNextSend {
			args = append(args, toUnixPtr(nextSendAt))
		}
		args = append(args, tenantID, id)
		for i, f := range from {
			placeholders[i] = "?"
			args = append(args, f)
		}
		setNext := ""
		if setNextSend {
			setNext = ", next_send_at = ?"
		}
		res, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET status = ?, updated_at = ?`+setNext+`
WHERE tenant_id = ? AND id = ? AND status IN (`+strings.Join(placeholders, ",")+`)`, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		moved = true
		if to == "cancelled" {
			if _, err := tx.ExecContext(ctx, `
UPDATE blast_recipients SET status = 'skipped_cancelled', updated_at = ?
WHERE campaign_id = ? AND status = 'pending'`, unix(now), id); err != nil {
				return err
			}
		}
		audit.TenantID, audit.CampaignID = tenantID, id
		return insertBlastAuditTx(ctx, tx, audit)
	})
	return moved, err
}

// PauseBlastCampaignSystem pauses a RUNNING campaign for a system
// reason (round 4: the campaign's exact device pair disappeared —
// embedded device removed, connection deleted/disabled, or the
// device gone from that gateway) with an audited reason naming the
// pair. It never substitutes another sender and never touches
// recipients: pending rows stay pending for a manual resume once
// the SAME pair is back (resume re-authorizes the pair). Returns
// false when the campaign was not running.
func (s *Store) PauseBlastCampaignSystem(ctx context.Context, tenantID, id, reason string, now time.Time) (bool, error) {
	moved := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		campaign, err := scanBlastCampaign(tx.QueryRowContext(ctx,
			"SELECT "+blastCampaignColumns+" FROM blast_campaigns WHERE tenant_id = ? AND id = ?",
			tenantID, id))
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET status = 'paused', updated_at = ?
WHERE tenant_id = ? AND id = ? AND status = 'running'`, unix(now), tenantID, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		moved = true
		return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
			TenantID: tenantID, ActorUserID: 0, Action: "campaign_paused",
			CampaignID: id, DeviceID: campaign.DeviceID, CreatedAt: now,
			Detail: map[string]any{"reason": reason,
				"connection_id": campaign.ConnectionID, "device_id": campaign.DeviceID},
		})
	})
	return moved, err
}

// CountBlastCampaigns returns a tenant's campaign total (list
// pagination total — never a silent truncation).
func (s *Store) CountBlastCampaigns(ctx context.Context, tenantID string) (int, error) {
	var total int
	err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM blast_campaigns WHERE tenant_id = ?", tenantID).Scan(&total)
	return total, err
}

// ListDueBlastCampaigns returns running campaigns whose next send
// is due (engine tick), oldest due first.
func (s *Store) ListDueBlastCampaigns(ctx context.Context, now time.Time, limit int) ([]*BlastCampaign, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+blastCampaignColumns+` FROM blast_campaigns
WHERE status = 'running' AND next_send_at IS NOT NULL AND next_send_at <= ?
ORDER BY next_send_at, id LIMIT ?`, unix(now), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*BlastCampaign
	for rows.Next() {
		c, err := scanBlastCampaign(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ReclaimStaleBlastSending recovers recipients stuck in 'sending'
// since before `before` (worker crash / lease expiry), clearing the
// claim identity so the old worker is fenced out. Recovery is
// outcome-aware (round 2): the send idempotency record is consulted
// FIRST, however old it is (blast keys are never purged while a
// recipient is non-terminal, and ClaimIdempotencyKey never reclaims
// one either) —
//   - recorded 'sent'    → recipient 'sent' with the stored
//     message_id, NO new gateway call (the success Finish that was
//     lost in the crash is reconstructed from the idempotency
//     record, even after the 24h result TTL);
//   - recorded 'unknown' → recipient failed/outcome_unknown, never
//     resent;
//   - recorded 'failed'  → recipient failed (one attempt per
//     recipient, ever);
//   - stale 'pending'    → the claiming process died mid-send; the
//     outcome is unconfirmed, so unknown/terminal, never resent;
//   - send_outcome='intent' with NO idempotency record at all →
//     the durable intent was stamped and the gateway may already
//     have been called (crash during/after the call, before the
//     outcome was saved, or the record was lost): unknown/terminal,
//     NEVER resent (round 3). Intent is stamped only immediately
//     before the gateway call, so this fails closed on exactly the
//     ambiguous window;
//   - no record and no intent → back to 'pending' for the engine
//     (the gateway was provably never called: intent precedes it).
func (s *Store) ReclaimStaleBlastSending(ctx context.Context, before time.Time) (int64, error) {
	now := time.Now().UTC()
	var total int64
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
SELECT r.id, r.send_idempotency_key, r.send_outcome, i.status, i.result_json, i.created_at
FROM blast_recipients r
LEFT JOIN sent_message_idempotency i
  ON i.tenant_id = r.tenant_id AND i.idempotency_key = r.send_idempotency_key
WHERE r.status = 'sending' AND r.claimed_at IS NOT NULL AND r.claimed_at < ?`,
			unix(before))
		if err != nil {
			return err
		}
		type stale struct {
			id, key, sendOutcome, idemStatus, resultJSON string
			idemCreatedMs                                int64
			hasIdem                                      bool
		}
		var staleRows []stale
		for rows.Next() {
			var r stale
			var status, result sql.NullString
			var created sql.NullInt64
			if err := rows.Scan(&r.id, &r.key, &r.sendOutcome, &status, &result, &created); err != nil {
				_ = rows.Close()
				return err
			}
			r.idemStatus, r.resultJSON, r.idemCreatedMs = status.String, result.String, created.Int64
			r.hasIdem = status.Valid
			staleRows = append(staleRows, r)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		for _, r := range staleRows {
			status, outcome, messageID, errText := "pending", "", "", ""
			switch r.idemStatus {
			case "sent":
				status, outcome = "sent", "sent"
				var res IdempotencyResult
				if r.resultJSON != "" && json.Unmarshal([]byte(r.resultJSON), &res) == nil {
					messageID = res.MessageID
				}
			case "unknown":
				status, outcome = "failed", "unknown"
				errText = "outcome_unknown: send outcome unconfirmed, not resent"
			case "failed":
				status, outcome = "failed", "failed"
				errText = "send_failed: recorded gateway failure, not resent"
			case "pending":
				if r.idemCreatedMs <= now.Add(-IdempotencyPendingStaleAfter).UnixMilli() {
					status, outcome = "failed", "unknown"
					errText = "outcome_unknown: send outcome unconfirmed, not resent"
				}
			default:
				// No idempotency record. A recorded outcome on the
				// row itself is terminal as recorded. With a stamped
				// intent the gateway may already have been called:
				// unknown, terminal, never resent (round 3). Without
				// intent the call provably never happened: pending.
				switch {
				case r.hasIdem:
					// Fresh pending handled above; nothing to do.
				case r.sendOutcome == "sent":
					status, outcome = "sent", "sent"
				case r.sendOutcome == "unknown" || r.sendOutcome == "intent":
					status, outcome = "failed", "unknown"
					errText = "outcome_unknown: send outcome unconfirmed, not resent"
				case r.sendOutcome == "failed":
					status, outcome = "failed", "failed"
					errText = "send_failed: recorded gateway failure, not resent"
				}
			}
			var sentAt sql.NullInt64
			if status == "sent" {
				sentAt = sql.NullInt64{Int64: unix(now), Valid: true}
			}
			res, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = ?, message_id = CASE WHEN ? != '' THEN ? ELSE message_id END,
    error = CASE WHEN ? != '' THEN ? ELSE error END, sent_at = ?,
    send_outcome = CASE WHEN ? != '' THEN ? ELSE send_outcome END,
    claimed_at = NULL, claim_worker = '', claim_token = '', updated_at = ?
WHERE id = ? AND status = 'sending'`,
				status, messageID, messageID, errText, errText, sentAt,
				outcome, outcome, unix(now), r.id)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			total += n
		}
		return nil
	})
	return total, err
}

// ClaimNextBlastRecipient atomically claims the oldest pending
// recipient of a campaign (CAS pending→sending, attempts+1,
// claimed_at lease) and stamps the claim identity: workerID, a
// fresh random lease token, and epoch = attempts. Only the holder
// of that token, inside the lease, may decide/finish the send —
// a stale worker is fenced (ErrBlastFenced). ErrNotFound when
// none is pending.
func (s *Store) ClaimNextBlastRecipient(ctx context.Context, tenantID, campaignID, workerID string, now time.Time) (*BlastRecipient, error) {
	var claimed *BlastRecipient
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		r, err := scanBlastRecipient(tx.QueryRowContext(ctx,
			"SELECT "+blastRecipientColumns+` FROM blast_recipients
WHERE tenant_id = ? AND campaign_id = ? AND status = 'pending' ORDER BY created_at, id LIMIT 1`, tenantID, campaignID))
		if err != nil {
			return err
		}
		token := newID("blease")
		res, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = 'sending', attempts = attempts + 1, claimed_at = ?, updated_at = ?,
    claim_worker = ?, claim_token = ?, claim_epoch = attempts + 1,
    send_idempotency_key = CASE WHEN send_idempotency_key = ''
      THEN 'blast:' || id ELSE send_idempotency_key END
WHERE id = ? AND status = 'pending'`, unix(now), unix(now), workerID, token, r.ID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound // lost the claim race; next tick retries
		}
		r.Status = "sending"
		r.Attempts++
		r.ClaimedAt = &now
		r.ClaimWorker, r.ClaimToken, r.ClaimEpoch = workerID, token, r.Attempts
		if r.SendIdempotencyKey == "" {
			r.SendIdempotencyKey = "blast:" + r.ID
		}
		claimed = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// FinishBlastRecipient terminalizes a claimed recipient
// (sent|failed|skipped_*) with a fenced CAS: status 'sending', the
// exact lease token, and claimed_at inside the lease window
// (claimed_at >= now-lease). A worker whose lease expired — even
// if nobody reclaimed yet — is refused with ErrBlastFenced, so it
// can never complete/fail a recipient after its turn ended. The
// durable send_outcome is stamped in the same write. A skipped
// recipient also writes its individual audit row.
func (s *Store) FinishBlastRecipient(ctx context.Context, r *BlastRecipient,
	status, messageID, errText string, now time.Time, lease time.Duration, audit *BlastAuditEntry) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		var sentAt sql.NullInt64
		outcome := ""
		switch status {
		case "sent":
			sentAt = sql.NullInt64{Int64: unix(now), Valid: true}
			outcome = "sent"
		case "failed":
			outcome = "failed"
			if strings.HasPrefix(errText, "outcome_unknown") {
				outcome = "unknown"
			}
		}
		res, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = ?, message_id = ?, error = ?, sent_at = ?, claimed_at = NULL,
    claim_worker = '', claim_token = '',
    send_outcome = CASE WHEN ? != '' THEN ? ELSE send_outcome END,
    updated_at = ?
WHERE id = ? AND status = 'sending' AND claim_token = ? AND claim_token != ''
  AND claimed_at IS NOT NULL AND claimed_at >= ?`,
			status, messageID, errText, sentAt, outcome, outcome, unix(now),
			r.ID, r.ClaimToken, unix(now.Add(-lease)))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrBlastFenced
		}
		if audit != nil {
			audit.TenantID, audit.CampaignID = r.TenantID, r.CampaignID
			return insertBlastAuditTx(ctx, tx, *audit)
		}
		return nil
	})
}

// UnclaimBlastRecipient returns a claimed recipient to pending
// without a send attempt (daily cap / pacing lost / system pause).
// Fenced by lease token like Finish: a stale worker cannot unclaim
// a recipient another worker now owns. The attempt counter stays
// incremented: it records claims, and the cap reservation — not
// this counter — is the hard bound.
func (s *Store) UnclaimBlastRecipient(ctx context.Context, r *BlastRecipient) error {
	res, err := s.db.ExecContext(ctx, `
UPDATE blast_recipients
SET status = 'pending', claimed_at = NULL, claim_worker = '', claim_token = '',
    updated_at = ?
WHERE tenant_id = ? AND id = ? AND status = 'sending' AND claim_token = ? AND claim_token != ''`,
		unix(time.Now().UTC()), r.TenantID, r.ID, r.ClaimToken)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrBlastFenced
	}
	return nil
}

// SetBlastCampaignNextSend advances next_send_at only while the
// campaign is still running (a pause/cancel during the send wins).
func (s *Store) SetBlastCampaignNextSend(ctx context.Context, tenantID, campaignID string, next time.Time) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE blast_campaigns SET next_send_at = ?, updated_at = ?
WHERE tenant_id = ? AND id = ? AND status = 'running'`, unix(next), unix(time.Now().UTC()), tenantID, campaignID)
	return err
}

// CompleteBlastCampaignIfDone moves a running campaign with no
// pending/sending recipients to completed (+audit), atomically.
// Returns whether it completed.
func (s *Store) CompleteBlastCampaignIfDone(ctx context.Context, c *BlastCampaign) (bool, error) {
	now := time.Now().UTC()
	done := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var open int
		if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM blast_recipients
WHERE campaign_id = ? AND status IN ('pending','sending')`, c.ID).Scan(&open); err != nil {
			return err
		}
		if open > 0 {
			return nil
		}
		res, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET status = 'completed', next_send_at = NULL, updated_at = ?
WHERE id = ? AND status = 'running'`, unix(now), c.ID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		done = true
		return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
			TenantID: c.TenantID, ActorUserID: 0, Action: "campaign_completed",
			CampaignID: c.ID, DeviceID: c.DeviceID, CreatedAt: now,
		})
	})
	return done, err
}

// ReserveBlastDailyCap atomically reserves one send against BOTH
// the per-device and per-tenant daily caps for usageDate. The
// reservation is taken BEFORE the send attempt and is never
// refunded — a failed attempt still consumes the cap, so retries
// can never push a device past its ceiling. Returns false when
// either cap is already reached.
func (s *Store) ReserveBlastDailyCap(ctx context.Context, tenantID, deviceID, usageDate string,
	deviceCap, tenantCap int) (bool, error) {
	reserved := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		// First write takes the SQLite write lock, serializing
		// concurrent reservations before either reads the totals.
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO blast_daily_usage (tenant_id, device_id, usage_date, reserved_count)
VALUES (?, ?, ?, 0)`, tenantID, deviceID, usageDate); err != nil {
			return err
		}
		var deviceUsed, tenantUsed int
		if err := tx.QueryRowContext(ctx, `
SELECT reserved_count FROM blast_daily_usage
WHERE tenant_id = ? AND device_id = ? AND usage_date = ?`,
			tenantID, deviceID, usageDate).Scan(&deviceUsed); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(SUM(reserved_count), 0) FROM blast_daily_usage
WHERE tenant_id = ? AND usage_date = ?`, tenantID, usageDate).Scan(&tenantUsed); err != nil {
			return err
		}
		if deviceUsed >= deviceCap || tenantUsed >= tenantCap {
			return nil
		}
		res, err := tx.ExecContext(ctx, `
UPDATE blast_daily_usage SET reserved_count = reserved_count + 1
WHERE tenant_id = ? AND device_id = ? AND usage_date = ? AND reserved_count < ?`,
			tenantID, deviceID, usageDate, deviceCap)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		reserved = n == 1
		return nil
	})
	return reserved, err
}

// BlastUsageForDate returns per-device usage rows and the tenant
// total for one usage date.
func (s *Store) BlastUsageForDate(ctx context.Context, tenantID, usageDate string) ([]BlastUsageRow, int, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT device_id, usage_date, reserved_count FROM blast_daily_usage
WHERE tenant_id = ? AND usage_date = ? ORDER BY device_id`, tenantID, usageDate)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []BlastUsageRow
	total := 0
	for rows.Next() {
		var r BlastUsageRow
		if err := rows.Scan(&r.DeviceID, &r.UsageDate, &r.ReservedCount); err != nil {
			return nil, 0, err
		}
		total += r.ReservedCount
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// insertBlastStopHistoryTx appends the STOP tombstone (migration
// 023). It is NEVER deleted by an opt-out removal: the latest STOP
// keeps winning over any opt-in that is not strictly newer. A
// non-empty fingerprint (inbound message identity) deduplicates
// redeliveries so a late redelivery cannot move the STOP time past
// a newer opt-in.
func insertBlastStopHistoryTx(ctx context.Context, ex execer, tenantID, phoneKey,
	source, keyword, deviceID, connectionID, fingerprint string, stoppedAt time.Time) error {
	_, err := ex.ExecContext(ctx, `
INSERT OR IGNORE INTO blast_stop_history
  (tenant_id, phone_key, source, keyword, device_id, connection_id, fingerprint, stopped_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		tenantID, phoneKey, source, keyword, deviceID, connectionID, fingerprint, unix(stoppedAt))
	return err
}

// AddBlastOptOut records an opt-out (+audit +STOP tombstone) unless
// Round 14: repeat STOPs union their device scope (see
// unionStopScope) — a newer narrower STOP never narrows an older
// wider one, and an older STOP arriving late still widens scope
// without moving the stop instant backwards.
// one already exists. Returns whether a new row was created. The
// tombstone is appended even when the opt-out row already exists: a
// fresh manual STOP is a fresh STOP for opt-in comparison.
func (s *Store) AddBlastOptOut(ctx context.Context, o BlastOptOut, actorUserID int64) (bool, error) {
	if k, ok := CanonicalBlastIdentity(o.Phone); ok {
		o.Phone = k
	}
	defer BeginBlastSuppressionWrite()() // round 10 snapshot guard
	now := time.Now().UTC()
	if o.CreatedAt.IsZero() {
		o.CreatedAt = now
	}
	created := false
	// Round 6: actor authority verified inside the same BEGIN
	// IMMEDIATE transaction as the write (like campaign/proof/
	// transition), so a demotion during the request refuses
	// with zero writes instead of being outrun.
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if err := requireBlastSuperAdminTx(ctx, tx, actorUserID); err != nil {
			return err
		}
		var existedCount int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM blast_opt_outs WHERE tenant_id = ? AND phone = ?",
			o.TenantID, o.Phone).Scan(&existedCount); err != nil {
			return err
		}
		existed := existedCount > 0
		if err := insertBlastStopHistoryTx(ctx, tx, o.TenantID, o.Phone, o.Source,
			o.Keyword, o.DeviceID, o.ConnectionID, "", o.CreatedAt); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
INSERT INTO blast_opt_outs
  (tenant_id, phone, source, keyword, reason, created_at, device_id, connection_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, phone) DO UPDATE SET
  source = CASE WHEN excluded.created_at >= blast_opt_outs.created_at
    THEN excluded.source ELSE blast_opt_outs.source END,
  keyword = CASE WHEN excluded.created_at >= blast_opt_outs.created_at
    THEN excluded.keyword ELSE blast_opt_outs.keyword END,
  reason = CASE WHEN excluded.created_at >= blast_opt_outs.created_at
    THEN excluded.reason ELSE blast_opt_outs.reason END,
  created_at = MAX(blast_opt_outs.created_at, excluded.created_at),
  device_id = CASE
    WHEN blast_opt_outs.device_id = '' OR excluded.device_id = ''
      OR blast_opt_outs.device_id <> excluded.device_id
      OR blast_opt_outs.connection_id <> excluded.connection_id
    THEN '' ELSE excluded.device_id END,
  connection_id = CASE
    WHEN blast_opt_outs.device_id = '' OR excluded.device_id = ''
      OR blast_opt_outs.device_id <> excluded.device_id
      OR blast_opt_outs.connection_id <> excluded.connection_id
    THEN '' ELSE excluded.connection_id END`,
			o.TenantID, o.Phone, o.Source, o.Keyword, o.Reason, unix(o.CreatedAt),
			o.DeviceID, o.ConnectionID)
		if err != nil {
			return err
		}
		// created = the row did not exist before this STOP; a repeat
		// STOP refreshes the row's stop instant (the tombstone above
		// already carries it) but is not a new row.
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		if !existed {
			created = true
			return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
				TenantID: o.TenantID, ActorUserID: actorUserID, Action: "opt_out_added",
				Detail:    map[string]any{"phone": o.Phone, "source": o.Source, "keyword": o.Keyword},
				CreatedAt: now,
			})
		}
		return nil
	})
	return created, err
}

// DeleteBlastOptOut removes a tenant's opt-out (+audit) ONLY when a
// recorded opt-in is strictly NEWER than the latest STOP naming the
// recipient under ANY of its canonical keys (phone or linked LID —
// round 3 identity unification: unblocking by phone lifts a
// LID-keyed STOP once the link is known, and vice versa). Absent
// opt-out = ErrNotFound (cross-tenant indistinguishable); present
// but not liftable = ErrBlastOptOutRemovalRefused (409). The
// tombstones are never deleted: removal lifts the row only when
// fresh consent postdates every STOP, and a later redelivery of an
// old STOP (original time at/before that consent) cannot re-block.
func (s *Store) DeleteBlastOptOut(ctx context.Context, tenantID, phone string, actorUserID int64) error {
	_, err := s.DeleteBlastOptOutWithState(ctx, tenantID, phone, actorUserID)
	return err
}

// DeleteBlastOptOutWithState is DeleteBlastOptOut plus the
// post-removal suppression state (round 16): stillSuppressed
// reports that a STOP record reachable only through an
// unproven/ambiguous identity link (opt-out row, pending STOP
// or tombstone on a full-only key) still blocks the recipient
// after the liftable record(s) were deleted. Round 18: a
// surviving history tombstone also still blocks while the
// recipient's own identity is currently ambiguous, even when
// it names the phone itself. The deletion commits either way;
// the caller must surface stillSuppressed explicitly instead
// of reporting plain success.
func (s *Store) DeleteBlastOptOutWithState(ctx context.Context, tenantID, phone string, actorUserID int64) (bool, error) {
	defer BeginBlastSuppressionWrite()() // round 10 snapshot guard
	now := time.Now().UTC()
	key, ok := CanonicalBlastIdentity(phone)
	if !ok {
		return false, ErrNotFound
	}
	stillSuppressed := false
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if err := requireBlastSuperAdminTx(ctx, tx, actorUserID); err != nil {
			return err
		}
		// Round 15: removal lifts only STOP rows reachable
		// through a proven, unambiguous identity, and only on
		// consent recorded on a resolved phone form. A STOP
		// reachable only via an unproven/ambiguous link is
		// present but not liftable (409) — consent on a
		// candidate number never deletes another form's STOP.
		fullKeys, keys, expander, err := blastIdentityKeySetsWithExpanderTx(ctx, tx, tenantID, key, "")
		if err != nil {
			return err
		}
		keySet := map[string]bool{}
		for _, k := range keys {
			keySet[k] = true
		}
		fullKeySet := map[string]bool{}
		for _, k := range fullKeys {
			fullKeySet[k] = true
		}
		// Stored keys naming this identity, any spelling (round 13).
		storedKeysIn := func(table, col string, set map[string]bool) ([]string, error) {
			rows, err := tx.QueryContext(ctx,
				"SELECT "+col+" FROM "+table+" WHERE tenant_id = ?", tenantID)
			if err != nil {
				return nil, err
			}
			defer func() { _ = rows.Close() }()
			var out []string
			for rows.Next() {
				var stored string
				if err := rows.Scan(&stored); err != nil {
					return nil, err
				}
				if k, ok := CanonicalBlastIdentity(stored); ok && set[k] {
					out = append(out, stored)
				}
			}
			return out, rows.Err()
		}
		optOutKeys, err := storedKeysIn("blast_opt_outs", "phone", keySet)
		if err != nil {
			return err
		}
		if len(optOutKeys) == 0 {
			// A STOP exists only on an unproven/ambiguous
			// candidate form: present, never liftable by
			// candidate consent.
			candidateKeys, err := storedKeysIn("blast_opt_outs", "phone", fullKeySet)
			if err != nil {
				return err
			}
			if len(candidateKeys) > 0 {
				return ErrBlastOptOutRemovalRefused
			}
			// Round 18: no active row, but a pending/history
			// STOP still blocks under the current link state
			// (history-only tombstone + ambiguity learned after
			// the consent supersede, or a full-only pending
			// STOP): report still-suppressed honestly instead
			// of a bare not-found that implies no STOP exists.
			// Nothing is deleted.
			ambiguous := expander.recipientIdentityAmbiguous(keys)
			stopRows, err := blastStopRowsTx(ctx, tx, tenantID)
			if err != nil {
				return err
			}
			for _, row := range stopRows {
				if fullKeySet[row.key] && (!keySet[row.key] || ambiguous) {
					stillSuppressed = true
					return ErrBlastOptOutStillSuppressed
				}
			}
			return ErrNotFound
		}
		lastStop, err := blastLatestStopTx(ctx, tx, tenantID, keys)
		if err != nil {
			return err
		}
		optedInAt, source, found, err := blastOptInLatestTx(ctx, tx, tenantID, keys)
		if err != nil {
			return err
		}
		// Consent recorded on a resolved (proven) phone form
		// lifts only when strictly newer than the latest STOP
		// (blaststop decision core; equality refuses).
		if !blaststop.ConsentLiftsStop(fromUnix(optedInAt), lastStop, found, true) {
			return ErrBlastOptOutRemovalRefused
		}
		// Round 16 mixed state: a STOP on a full-only
		// (unproven/ambiguous-link) key survives this deletion
		// and keeps blocking — report it, never bare success.
		// Round 18: a surviving history tombstone (never
		// deleted) also keeps blocking while the recipient's
		// identity is currently ambiguous, even on the phone
		// key itself; the active/pending rows this removal
		// deletes do not count.
		ambiguous := expander.recipientIdentityAmbiguous(keys)
		stopRows, err := blastStopRowsTx(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		for _, row := range stopRows {
			survives := row.history || !keySet[row.key]
			if survives && fullKeySet[row.key] && (!keySet[row.key] || ambiguous) {
				stillSuppressed = true
				break
			}
		}
		for _, stored := range optOutKeys {
			if _, err := tx.ExecContext(ctx,
				"DELETE FROM blast_opt_outs WHERE tenant_id = ? AND phone = ?",
				tenantID, stored); err != nil {
				return err
			}
		}
		// A pending STOP for any of the same keys must not resurrect it.
		pendingKeys, err := storedKeysIn("blast_opt_out_pending", "phone_key", keySet)
		if err != nil {
			return err
		}
		for _, stored := range pendingKeys {
			if _, err := tx.ExecContext(ctx,
				"DELETE FROM blast_opt_out_pending WHERE tenant_id = ? AND phone_key = ?",
				tenantID, stored); err != nil {
				return err
			}
		}
		return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
			TenantID: tenantID, ActorUserID: actorUserID, Action: "opt_out_removed",
			Detail: map[string]any{"phone": key,
				"opt_out_at": unixTime(unix(lastStop)), "opted_in_at": unixTime(optedInAt),
				"opt_in_source": source, "still_suppressed": stillSuppressed},
			CreatedAt: now,
		})
	})
	return stillSuppressed, err
}

func unixTime(sec int64) string { return fromUnix(sec).Format(time.RFC3339) }

// IsBlastOptedOut reports whether a phone opted out for a tenant.
func (s *Store) IsBlastOptedOut(ctx context.Context, tenantID, phone string) (bool, error) {
	key, ok := CanonicalBlastIdentity(phone)
	if !ok {
		return false, nil
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT phone FROM blast_opt_outs WHERE tenant_id = ?", tenantID)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var stored string
		if err := rows.Scan(&stored); err != nil {
			return false, err
		}
		if k, ok := CanonicalBlastIdentity(stored); ok && k == key {
			return true, nil
		}
	}
	return false, rows.Err()
}

// ListBlastOptOuts returns a tenant's opt-outs, newest first.
func (s *Store) ListBlastOptOuts(ctx context.Context, tenantID string, limit, offset int) ([]BlastOptOut, int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM blast_opt_outs WHERE tenant_id = ?", tenantID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT tenant_id, phone, source, keyword, reason, created_at, device_id, connection_id FROM blast_opt_outs
WHERE tenant_id = ? ORDER BY created_at DESC, phone LIMIT ? OFFSET ?`, tenantID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []BlastOptOut
	for rows.Next() {
		var o BlastOptOut
		var created int64
		if err := rows.Scan(&o.TenantID, &o.Phone, &o.Source, &o.Keyword, &o.Reason, &created, &o.DeviceID, &o.ConnectionID); err != nil {
			return nil, 0, err
		}
		o.CreatedAt = fromUnix(created)
		out = append(out, o)
	}
	return out, total, rows.Err()
}

// ListBlastOptIns returns a tenant's recorded opt-ins, newest
// evidence first (audit surface).
func (s *Store) ListBlastOptIns(ctx context.Context, tenantID string, limit, offset int) ([]BlastOptIn, int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM blast_opt_ins WHERE tenant_id = ?", tenantID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT tenant_id, phone, source, opted_in_at, recorded_by, created_at, updated_at, device_id, connection_id, csv_row_hash, uploaded_at
FROM blast_opt_ins WHERE tenant_id = ?
ORDER BY opted_in_at DESC, phone LIMIT ? OFFSET ?`, tenantID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []BlastOptIn
	for rows.Next() {
		var o BlastOptIn
		var optedIn, created, updated, uploaded int64
		if err := rows.Scan(&o.TenantID, &o.Phone, &o.Source, &optedIn, &o.RecordedBy, &created, &updated, &o.DeviceID, &o.ConnectionID, &o.CSVRowHash, &uploaded); err != nil {
			return nil, 0, err
		}
		o.OptedInAt, o.CreatedAt, o.UpdatedAt = fromUnix(optedIn), fromUnix(created), fromUnix(updated)
		if uploaded > 0 {
			o.UploadedAt = fromUnix(uploaded)
		}
		out = append(out, o)
	}
	return out, total, rows.Err()
}

// BlastBlockedJIDs returns the subset of chat JIDs blocked on one
// scoped device (chat_device_states, the lifecycle block list).
func (s *Store) BlastBlockedJIDs(ctx context.Context, tenantID, connectionID, deviceID string, jids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(jids) == 0 {
		return out, nil
	}
	// Round 13: canonical-match the device's blocked rows — a
	// block stored in variant form ("+966…:3@…", "<lid>:4@lid")
	// blocks the canonical candidate exactly like a canonical
	// row; no literal stored-value match.
	rows, err := s.db.QueryContext(ctx, `
SELECT chat_jid FROM chat_device_states
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND is_blocked = 1`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	blockedKeys := map[string]bool{}
	for rows.Next() {
		var jid string
		if err := rows.Scan(&jid); err != nil {
			return nil, err
		}
		if k, ok := CanonicalBlastIdentity(jid); ok {
			blockedKeys[k] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, jid := range jids {
		if k, ok := CanonicalBlastIdentity(jid); ok && blockedKeys[k] {
			out[jid] = true
			out[CanonicalCachedJID(jid)] = true
		}
	}
	return out, nil
}

// BlastBlockedPhones returns the subset of candidate phones
// blocked on one scoped device under the SAME identity rules as
// the final send decision (round 14, Instinct on #277): a block
// recorded only on the evidenced linked LID (or in any variant
// spelling) blocks the phone in preview/create exactly like it
// blocks at send time — no preview/execution divergence. An
// unlinked LID block never blocks a phone (no link without
// evidence), and the block list stays scoped to the one
// tenant/connection/device.
func (s *Store) BlastBlockedPhones(ctx context.Context, tenantID, connectionID, deviceID string, phones []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(phones) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT chat_jid FROM chat_device_states
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND is_blocked = 1`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	blockedKeys := map[string]bool{}
	for rows.Next() {
		var jid string
		if err := rows.Scan(&jid); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if k, ok := CanonicalBlastIdentity(jid); ok {
			blockedKeys[k] = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(blockedKeys) == 0 {
		return out, nil
	}
	expander, err := loadBlastIdentityExpander(ctx, s.db, tenantID)
	if err != nil {
		return nil, err
	}
	for _, phone := range phones {
		key, ok := CanonicalBlastIdentity(phone)
		if !ok {
			continue
		}
		for _, k := range expander.expand([]string{key}) {
			if blockedKeys[k] {
				out[phone] = true
				break
			}
		}
	}
	return out, nil
}

// GetBlastOptOut returns one tenant-scoped opt-out row.
func (s *Store) GetBlastOptOut(ctx context.Context, tenantID, phone string) (*BlastOptOut, error) {
	key, ok := CanonicalBlastIdentity(phone)
	if !ok {
		return nil, ErrNotFound
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT tenant_id, phone, source, keyword, reason, created_at, device_id, connection_id FROM blast_opt_outs
WHERE tenant_id = ?`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var best *BlastOptOut
	for rows.Next() {
		var o BlastOptOut
		var created int64
		if err := rows.Scan(&o.TenantID, &o.Phone, &o.Source, &o.Keyword, &o.Reason, &created, &o.DeviceID, &o.ConnectionID); err != nil {
			return nil, err
		}
		if k, ok := CanonicalBlastIdentity(o.Phone); !ok || k != key {
			continue
		}
		o.Phone = key
		o.CreatedAt = fromUnix(created)
		if best == nil || o.CreatedAt.After(best.CreatedAt) {
			cp := o
			best = &cp
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if best == nil {
		return nil, ErrNotFound
	}
	return best, nil
}

// blastQuerier is execer + reads, satisfied by *sql.DB and *sql.Tx.
type blastQuerier interface {
	execer
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// --- Platform super-admin authority (round 2) ---

// IsSuperAdminUser reports whether userID is, in the DB right now,
// an ACTIVE platform super-admin (role 'super_admin', no tenant).
// This is the ONLY Blast authority: no tenant role — not even the
// tenant system admin — qualifies, and no blast:* permission key
// exists anymore (migration 023). A deleted, deactivated, or demoted
// creator fails this check; a mere logout does not (sessions are
// never consulted for campaign continuation).
func (s *Store) IsSuperAdminUser(ctx context.Context, userID int64) (bool, error) {
	return isSuperAdminUserTx(ctx, s.db, userID)
}

func isSuperAdminUserTx(ctx context.Context, ex blastQuerier, userID int64) (bool, error) {
	if userID == 0 {
		return false, nil
	}
	var n int
	err := ex.QueryRowContext(ctx, `
SELECT COUNT(*) FROM users
WHERE id = ? AND role = 'super_admin' AND tenant_id IS NULL AND is_active = 1`,
		userID).Scan(&n)
	return n > 0, err
}

// blastDeviceOwnedTx reports whether the campaign device pair
// still belongs to the tenant (round 3 pair-exact ownership): a
// remote pair (connection_id != ”) requires the exact
// connection_devices row for THAT connection — the same storage id
// on another connection, or the tenant_devices mapping alone, does
// not own this pair. The embedded pair (connection_id == ”)
// requires the tenant_devices mapping. A device moved to another
// tenant or deleted fails closed.
func blastDeviceOwnedTx(ctx context.Context, ex blastQuerier, tenantID, connectionID, deviceID string) (bool, error) {
	var n int
	var err error
	if connectionID != "" {
		err = ex.QueryRowContext(ctx, `
SELECT COUNT(*) FROM connection_devices
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
			tenantID, connectionID, deviceID).Scan(&n)
	} else {
		err = ex.QueryRowContext(ctx, `
SELECT COUNT(*) FROM tenant_devices WHERE tenant_id = ? AND device_id = ?`,
			tenantID, deviceID).Scan(&n)
	}
	return n > 0, err
}

// BlastDeviceOwnedByTenant is blastDeviceOwnedTx for the service
// layer (idempotent-replay re-authorization).
func (s *Store) BlastDeviceOwnedByTenant(ctx context.Context, tenantID, connectionID, deviceID string) (bool, error) {
	return blastDeviceOwnedTx(ctx, s.db, tenantID, connectionID, deviceID)
}

// ReauthorizeBlastCampaignReturn is the atomic return-path
// re-authorization (round 5) for idempotent replay AND the
// concurrent-create conflict path: in ONE BEGIN IMMEDIATE
// transaction it re-verifies the actor is still an active
// platform super-admin, loads the campaign tenant-scoped, and
// re-verifies the campaign's exact device pair is still owned by
// the tenant. Holding the write lock across the checks makes the
// return decision atomic against a concurrent demotion or device
// withdrawal: either they committed first (this refuses —
// ErrBlastActorNotSuperAdmin / ErrNotFound) or they wait until
// this decision commits. The transaction writes nothing; the
// caller must likewise write nothing after it (device resolution
// on the return path is read-only), so no write can land after a
// revocation on either return path.
func (s *Store) ReauthorizeBlastCampaignReturn(ctx context.Context, tenantID, campaignID string,
	actorUserID int64) (*BlastCampaign, error) {
	var campaign *BlastCampaign
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if err := requireBlastSuperAdminTx(ctx, tx, actorUserID); err != nil {
			return err
		}
		c, err := scanBlastCampaign(tx.QueryRowContext(ctx,
			"SELECT "+blastCampaignColumns+" FROM blast_campaigns WHERE tenant_id = ? AND id = ?",
			tenantID, campaignID))
		if err != nil {
			return err
		}
		owned, err := blastDeviceOwnedTx(ctx, tx, tenantID, c.ConnectionID, c.DeviceID)
		if err != nil {
			return err
		}
		if !owned {
			return ErrNotFound
		}
		campaign = c
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.blastCounts(ctx, []*BlastCampaign{campaign}); err != nil {
		return nil, err
	}
	return campaign, nil
}

// blastUnresolvedLIDOptOutTx reports whether an unresolved LID STOP
// blocks Blast sends from this device: an opt-out, pending STOP,
// or STOP-history tombstone (round 18) keyed 'lid:<digits>' with
// NO proven unambiguous phone link (blast_lid_links or a cached
// addressing pair — round 4 identity parity), attributed to this
// (connection, device) — or to an unknown device (” rows from
// before migration 023, which fail closed for every device). The
// person who said STOP cannot be tied to a phone number, so sending
// from that device could message exactly them; the campaign pauses
// until the identity is proven unambiguous again. Round 18: the
// history tombstone is re-evaluated under the CURRENT link state
// — a STOP superseded into history by a newer consent while the
// identity was proven pauses its scoped device again if ambiguity
// appears after the file drains, and lifts when ambiguity clears;
// the STOP is never dropped and consent never lifts it through an
// unproven identity meanwhile. A STOP whose identity is proven
// unambiguous is recipient-scoped instead (blastOptedOutTx) and
// does not pause the device.
func blastUnresolvedLIDOptOutTx(ctx context.Context, ex blastQuerier, tenantID, connectionID, deviceID string) (bool, error) {
	// Round 14: canonicalize BEFORE filtering — no literal
	// 'lid:%' / '%@lid' pre-filter. A LID STOP stored as
	// 'lid:<lid>', '<lid>@lid' or '<lid>:4@lid' is the same
	// unresolved LID; scope (device/connection) is applied in
	// Go after canonicalization. Resolution uses the evidenced
	// identity expander (links + cached pairs, any spelling).
	expander, err := loadBlastIdentityExpander(ctx, ex, tenantID)
	if err != nil {
		return false, err
	}
	for _, q := range []string{
		`SELECT phone, device_id, connection_id FROM blast_opt_outs
		 WHERE tenant_id = ?`,
		`SELECT phone_key, device_id, connection_id FROM blast_opt_out_pending
		 WHERE tenant_id = ?`,
		// Round 18: history tombstones carry their original
		// device/connection scope; a history-only STOP (newer
		// consent at restore) re-enters this check whenever the
		// link state changes.
		`SELECT phone_key, device_id, connection_id FROM blast_stop_history
		 WHERE tenant_id = ?`,
	} {
		rows, err := ex.QueryContext(ctx, q, tenantID)
		if err != nil {
			return false, err
		}
		for rows.Next() {
			var stored, rowDevice, rowConnection string
			if err := rows.Scan(&stored, &rowDevice, &rowConnection); err != nil {
				_ = rows.Close()
				return false, err
			}
			if rowDevice != "" && (rowDevice != deviceID || rowConnection != connectionID) {
				continue // scoped to another device pair
			}
			key, ok := CanonicalBlastIdentity(stored)
			if !ok {
				// A LID-shaped but unparseable key cannot prove
				// a link — fail closed (unresolved).
				lower := strings.ToLower(strings.TrimSpace(stored))
				if strings.HasPrefix(lower, "lid:") || strings.HasSuffix(lower, "@lid") {
					_ = rows.Close()
					return true, nil
				}
				continue
			}
			if !strings.HasPrefix(key, "lid:") {
				// Round 17 follow-up (Instinct on #285/#286): a
				// PHONE-form STOP whose phone has candidate LIDs
				// but no proven, unambiguous identity (competing
				// link in either direction, or unproven candidate)
				// pauses the device exactly like the LID form —
				// the file-side check pauses on the same state,
				// so draining a phone-keyed STOP record (the
				// normal ingest form for an evidenced pair) can
				// never make the pause vanish while ambiguity
				// stands, whenever the competing link was learned.
				// No candidate LID, or a proven unambiguous pair,
				// stays recipient-scoped (no pause). Round 18:
				// the same test covers a history-only phone-form
				// tombstone whose identity turned ambiguous
				// after the consent supersede.
				if expander.phoneIdentityAmbiguous(key) {
					_ = rows.Close()
					return true, nil
				}
				continue
			}
			// Only a proven unambiguous candidate resolves the
			// LID; zero, multiple, or unproven-legacy candidates
			// stay unresolved (fail-closed pause, never a pick).
			if _, resolved := expander.resolvedLIDPhone(strings.TrimPrefix(key, "lid:")); !resolved {
				_ = rows.Close()
				return true, nil
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return false, err
		}
		_ = rows.Close()
	}
	return false, nil
}

// BlastUnresolvedLIDOptOut is blastUnresolvedLIDOptOutTx for the
// preview path.
func (s *Store) BlastUnresolvedLIDOptOut(ctx context.Context, tenantID, connectionID, deviceID string) (bool, error) {
	return blastUnresolvedLIDOptOutTx(ctx, s.db, tenantID, connectionID, deviceID)
}

// deviceIDFormsTx returns every id form a scoped device is known
// by (storage id plus connection_devices gateway id / JID), so a
// device grant stored under any form matches — the same parity
// assertDeviceGrantAny applies at request time.
func deviceIDFormsTx(ctx context.Context, ex blastQuerier, tenantID, connectionID, deviceID string) ([]string, error) {
	forms := []string{deviceID}
	rows, err := ex.QueryContext(ctx, `
SELECT gateway_device_id, jid FROM connection_devices
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var gw, jid string
		if err := rows.Scan(&gw, &jid); err != nil {
			return nil, err
		}
		for _, f := range []string{gw, jid} {
			if f != "" && f != deviceID {
				forms = append(forms, f)
			}
		}
	}
	return forms, rows.Err()
}

// DeviceIDForms is deviceIDFormsTx for service-layer grant checks
// on an already-stored campaign (connection, device) pair.
func (s *Store) DeviceIDForms(ctx context.Context, tenantID, connectionID, deviceID string) ([]string, error) {
	return deviceIDFormsTx(ctx, s.db, tenantID, connectionID, deviceID)
}

// --- Atomic final send decision ---

// BlastSendDecision is DecideBlastSend's outcome. Exactly one of
// the dispositions has already been applied inside the decision
// transaction, except Outcome == "send", where the caller must
// make the gateway call with IdempotencyKey and then Finish.
type BlastSendDecision struct {
	Outcome string // send|skipped_optout|skipped_blocked|skipped_cancelled|
	// paused_system|cap_reached|pacing_lost|not_due|fenced|unknown_outcome
	Reason         string // pause/skip reason detail
	IdempotencyKey string
}

// BlastSendDecisionParams carries the caller-computed pacing/cap
// inputs. Caps are the EFFECTIVE caps (service clamps plan values
// to the hard ceilings; the store re-clamps defensively via
// HardDeviceCap/HardTenantCap so a stored plan can never widen
// them, even if the service is bypassed).
type BlastSendDecisionParams struct {
	Recipient      *BlastRecipient
	Now            time.Time
	Lease          time.Duration
	UsageDate      string
	DeviceCap      int
	TenantCap      int
	HardDeviceCap  int
	HardTenantCap  int
	NextPacingAt   time.Time // next_send_at if this attempt proceeds
	NextUsageDayAt time.Time // next_send_at if the daily cap is full
	// FileStopAt / FileUnresolvedLID are the durable STOP file
	// outbox merged into this decision (round 4): a STOP that only
	// exists in the file (DB replay still failing) blocks exactly
	// like a DB STOP. The service reads the file at decision time;
	// the store applies the same timing rule (last STOP wins
	// unless the recipient opt-in is strictly newer).
	FileStopAt        time.Time
	FileUnresolvedLID bool
	// FileStopUnliftable: a file STOP naming this recipient only
	// through an unproven/ambiguous link (or a pre-027 file
	// record whose link_evidence provenance is unverified,
	// round 15) — it blocks regardless of the recipient opt-in
	// instant; consent never transfers across an unproven link.
	FileStopUnliftable bool
	// GateOpen is the LITE_BLAST_FEATURE_GATE activation lock as
	// read by the engine at decision time. False pauses the
	// campaign (blast_gate_locked) even if the stored plan is
	// enabled — the lock outranks plan data.
	GateOpen bool
	// ExpectedSnapshotGeneration, when set, binds this decision
	// to the suppression snapshot generation the caller read
	// FileStopAt/FileUnresolvedLID under (round 11). If the
	// generation moved or a registered write is in flight when
	// the decision transaction starts, it rolls back with
	// ErrBlastSnapshotChanged and applies no disposition.
	ExpectedSnapshotGeneration *uint64
	// SnapshotVerify, when set, runs INSIDE the decision
	// transaction immediately before commit (round 12): the
	// caller re-reads the STOP file and returns
	// ErrBlastSnapshotChanged if the file half moved since the
	// decision inputs were read — a STOP landing during the
	// transaction rolls the whole disposition back, skip/pause
	// included. The store additionally re-checks the snapshot
	// generation/in-flight state at the same point.
	SnapshotVerify func() error
	// CommitGuard, when set, is acquired BEFORE the decision
	// transaction begins and held across the disposition, the
	// SnapshotVerify re-check AND the SQLite Commit itself
	// (round 13): the engine passes the STOP-outbox mutex, so
	// the final check is atomic with the commit — a STOP file
	// append/rewrite can neither slip between verify and
	// commit nor be observed torn; it registers in-flight
	// (verify refuses) or waits until after commit.
	CommitGuard func() (release func(), err error)
}

// blastDecideBeforeCommitHook is a test seam (white-box tests
// land a STOP file change inside the decision transaction,
// after the disposition was computed, before commit); nil in
// production.
var blastDecideBeforeCommitHook func()

// SetBlastDecideBeforeCommitHookForTest installs the seam above;
// tests must reset it to nil.
func SetBlastDecideBeforeCommitHookForTest(hook func()) {
	blastDecideBeforeCommitHook = hook
}

// DecideBlastSend is the single atomic gate between claim and the
// gateway call. In ONE transaction it re-decides, from current DB
// state: claim fencing (token + lease), campaign still running and
// due, tenant not expired, plan still Blast-enabled, creator still
// tenant system admin with a device grant, recipient not opted out
// (phone or linked LID) and not blocked, the per-campaign pacing
// slot (CAS on next_send_at, so two workers can never send inside
// one interval), and the daily-cap reservation (clamped to the
// hard ceilings). Only then does it stamp the durable send intent
// (send_outcome='intent' + send_idempotency_key) and return
// Outcome "send" — the gateway is called strictly after commit.
//
// Non-send dispositions are applied in the same transaction:
// opt-out/blocked/cancelled terminalize the recipient (skipped_*),
// expiry/plan-off/creator-revoked pause the campaign with an
// audited reason and unclaim the recipient, cap defers the
// campaign to the next usage day, pacing-lost/not-due unclaim.
func (s *Store) DecideBlastSend(ctx context.Context, p BlastSendDecisionParams) (*BlastSendDecision, error) {
	r := p.Recipient
	now := p.Now
	decision := &BlastSendDecision{}
	err := s.withTxVerify(ctx, p.CommitGuard, func() error {
		if blastDecideBeforeCommitHook != nil {
			blastDecideBeforeCommitHook()
		}
		if p.ExpectedSnapshotGeneration != nil {
			gen, inFlight := BlastSuppressionSnapshotState()
			if gen != *p.ExpectedSnapshotGeneration || inFlight > 0 {
				return ErrBlastSnapshotChanged
			}
		}
		if p.SnapshotVerify != nil {
			return p.SnapshotVerify()
		}
		return nil
	}, func(tx *sql.Tx) error {
		// Round 11 snapshot binding: the file-STOP half of this
		// decision was read under ExpectedSnapshotGeneration;
		// if suppression/identity state moved since (including
		// an addressing-pair removal/replacement in the identity
		// cache), refuse and roll back before any disposition —
		// the initial skip/pause is snapshot-guarded exactly
		// like the pre-send recheck.
		if p.ExpectedSnapshotGeneration != nil {
			gen, inFlight := BlastSuppressionSnapshotState()
			if gen != *p.ExpectedSnapshotGeneration || inFlight > 0 {
				return ErrBlastSnapshotChanged
			}
		}
		// First write takes the SQLite write lock, serializing
		// concurrent decisions before any of them reads state.
		if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO blast_daily_usage (tenant_id, device_id, usage_date, reserved_count)
SELECT tenant_id, device_id, ?, 0 FROM blast_campaigns WHERE id = ?`,
			p.UsageDate, r.CampaignID); err != nil {
			return err
		}
		campaign, err := scanBlastCampaign(tx.QueryRowContext(ctx,
			"SELECT "+blastCampaignColumns+" FROM blast_campaigns WHERE tenant_id = ? AND id = ?",
			r.TenantID, r.CampaignID))
		if err != nil {
			return err
		}
		recipient, err := scanBlastRecipient(tx.QueryRowContext(ctx,
			"SELECT "+blastRecipientColumns+" FROM blast_recipients WHERE tenant_id = ? AND id = ?",
			r.TenantID, r.ID))
		if err != nil {
			return err
		}
		// Fencing: only the current lease holder, inside its lease.
		if recipient.Status != "sending" || recipient.ClaimToken == "" ||
			recipient.ClaimToken != r.ClaimToken || recipient.ClaimedAt == nil ||
			recipient.ClaimedAt.Before(now.Add(-p.Lease)) {
			decision.Outcome = "fenced"
			return nil
		}
		unclaim := func() error {
			_, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = 'pending', claimed_at = NULL, claim_worker = '', claim_token = '', updated_at = ?
WHERE id = ? AND status = 'sending' AND claim_token = ?`,
				unix(now), r.ID, r.ClaimToken)
			return err
		}
		skip := func(status, reason string) error {
			if _, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = ?, error = ?, claimed_at = NULL, claim_worker = '', claim_token = '', updated_at = ?
WHERE id = ? AND status = 'sending' AND claim_token = ?`,
				status, reason, unix(now), r.ID, r.ClaimToken); err != nil {
				return err
			}
			decision.Outcome, decision.Reason = status, reason
			return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
				TenantID: r.TenantID, ActorUserID: 0, Action: "recipient_skipped",
				CampaignID: campaign.ID, DeviceID: campaign.DeviceID, CreatedAt: now,
				Detail: map[string]any{"phone": recipient.Phone, "reason": reason, "phase": "send"},
			})
		}
		pauseSystem := func(reason string) error {
			if err := unclaim(); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET status = 'paused', updated_at = ?
WHERE id = ? AND status = 'running'`, unix(now), campaign.ID); err != nil {
				return err
			}
			decision.Outcome, decision.Reason = "paused_system", reason
			return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
				TenantID: r.TenantID, ActorUserID: 0, Action: "campaign_paused",
				CampaignID: campaign.ID, DeviceID: campaign.DeviceID, CreatedAt: now,
				Detail: map[string]any{"reason": reason},
			})
		}

		// A recorded outcome is terminal: never resend, however
		// late the recovery. The recipient row's send_outcome is
		// the durable record; when the crash lost the Finish write,
		// the send idempotency record (never purged for blast keys,
		// never reclaimed by ClaimIdempotencyKey) reconstructs it —
		// 'sent' marks the recipient sent with the stored message
		// id and NO new gateway call, even after the 24h TTL.
		if done, err := terminalizeRecordedBlastOutcomeTx(ctx, tx, recipient, now); err != nil {
			return err
		} else if done != "" {
			decision.Outcome, decision.Reason = done, done
			return nil
		}

		// Campaign state, re-decided now (pause/cancel between
		// claim and decision wins).
		switch {
		case campaign.Status == "cancelled":
			return skip("skipped_cancelled", "cancelled")
		case campaign.Status != "running" || campaign.NextSendAt == nil ||
			campaign.NextSendAt.After(now):
			if err := unclaim(); err != nil {
				return err
			}
			decision.Outcome = "not_due"
			return nil
		}

		// Shared pre-send blockers, re-decided from current DB
		// state: activation lock, tenant expiry, plan, creator
		// still platform super-admin, device still the tenant's,
		// no unresolved LID STOP on this device, opt-out/STOP
		// tombstone, blocked. The post-commit recheck
		// (RecheckBlastSend) runs the identical checks immediately
		// before the gateway call.
		blocker, planDeviceCap, planTenantCap, err := blastSendBlockerTx(ctx, tx, campaign, recipient, now, p.GateOpen, p.FileStopAt, p.FileUnresolvedLID, p.FileStopUnliftable)
		if err != nil {
			return err
		}
		deviceCap, tenantCap := p.DeviceCap, p.TenantCap
		if p.HardDeviceCap > 0 && deviceCap > p.HardDeviceCap {
			deviceCap = p.HardDeviceCap
		}
		if p.HardTenantCap > 0 && tenantCap > p.HardTenantCap {
			tenantCap = p.HardTenantCap
		}
		// The engine enforces min(plan, hard) itself: a stored
		// plan above the ceilings (or a caller passing wider caps)
		// cannot widen the bound.
		if planDeviceCap > 0 && planDeviceCap < deviceCap {
			deviceCap = planDeviceCap
		}
		if planTenantCap > 0 && planTenantCap < tenantCap {
			tenantCap = planTenantCap
		}
		switch blocker {
		case "":
			// proceed to pacing + cap reservation below
		case "opted_out":
			return skip("skipped_optout", "opted_out")
		case "blocked":
			return skip("skipped_blocked", "blocked")
		default:
			return pauseSystem(blocker)
		}

		// Pacing slot CAS: exactly one worker advances next_send_at
		// from the due value; a second worker inside the same
		// interval loses and unclaims without sending.
		res, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET next_send_at = ?, updated_at = ?
WHERE id = ? AND status = 'running' AND next_send_at = ? AND next_send_at <= ?`,
			unix(p.NextPacingAt), unix(now), campaign.ID,
			unix(*campaign.NextSendAt), unix(now))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			if err := unclaim(); err != nil {
				return err
			}
			decision.Outcome = "pacing_lost"
			return nil
		}

		// Daily-cap reservation (device + tenant), never refunded.
		var deviceUsed, tenantUsed int
		if err := tx.QueryRowContext(ctx, `
SELECT reserved_count FROM blast_daily_usage
WHERE tenant_id = ? AND device_id = ? AND usage_date = ?`,
			r.TenantID, campaign.DeviceID, p.UsageDate).Scan(&deviceUsed); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(SUM(reserved_count), 0) FROM blast_daily_usage
WHERE tenant_id = ? AND usage_date = ?`, r.TenantID, p.UsageDate).Scan(&tenantUsed); err != nil {
			return err
		}
		if deviceUsed >= deviceCap || tenantUsed >= tenantCap {
			if err := unclaim(); err != nil {
				return err
			}
			// Defer to the next usage day (still running; the
			// pacing CAS above already moved next_send_at, this
			// overwrites it with the day boundary).
			if _, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET next_send_at = ?, updated_at = ?
WHERE id = ? AND status = 'running'`,
				unix(p.NextUsageDayAt), unix(now), campaign.ID); err != nil {
				return err
			}
			decision.Outcome, decision.Reason = "cap_reached", "daily_cap"
			return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
				TenantID: r.TenantID, ActorUserID: 0, Action: "campaign_daily_cap_reached",
				CampaignID: campaign.ID, DeviceID: campaign.DeviceID, CreatedAt: now,
				Detail: map[string]any{"usage_date": p.UsageDate},
			})
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE blast_daily_usage SET reserved_count = reserved_count + 1
WHERE tenant_id = ? AND device_id = ? AND usage_date = ? AND reserved_count < ?`,
			r.TenantID, campaign.DeviceID, p.UsageDate, deviceCap); err != nil {
			return err
		}

		// Stamp the durable send intent BEFORE the gateway call.
		key := recipient.SendIdempotencyKey
		if key == "" {
			key = "blast:" + recipient.ID
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET send_idempotency_key = ?, send_outcome = 'intent', updated_at = ?
WHERE id = ? AND status = 'sending' AND claim_token = ?`,
			key, unix(now), r.ID, r.ClaimToken); err != nil {
			return err
		}
		decision.Outcome = "send"
		decision.IdempotencyKey = key
		return nil
	})
	if err != nil {
		return nil, err
	}
	return decision, nil
}

// blastSendBlockerTx is the shared pre-send blocker check run by
// BOTH the atomic decision (DecideBlastSend, before pacing/cap
// reservation) and the post-commit final recheck (RecheckBlastSend,
// immediately before the gateway call). It re-reads current DB
// state: activation lock, tenant expiry, plan enablement (returning
// the stored plan caps for the caller's clamping), creator still an
// active platform super-admin (logout never blocks; deactivation /
// demotion / deletion does), device still owned by the tenant, no
// unresolved LID STOP on this device, recipient opt-out/STOP
// tombstone, and the lifecycle block list. Returns "" when the send
// may proceed, "opted_out"/"blocked" for a recipient skip, or a
// pause reason otherwise.
func blastSendBlockerTx(ctx context.Context, ex blastQuerier, campaign *BlastCampaign,
	recipient *BlastRecipient, now time.Time, gateOpen bool,
	fileStopAt time.Time, fileUnresolvedLID bool, fileStopUnliftable bool) (string, int, int, error) {
	if !gateOpen {
		return "blast_gate_locked", 0, 0, nil
	}
	var expiresAt sql.NullInt64
	var planID sql.NullString
	if err := ex.QueryRowContext(ctx,
		"SELECT expires_at, plan_id FROM tenants WHERE id = ?", campaign.TenantID).
		Scan(&expiresAt, &planID); err != nil {
		return "", 0, 0, err
	}
	if expiresAt.Valid && expiresAt.Int64 <= unix(now) {
		return "tenant_expired", 0, 0, nil
	}
	planDevice, planTenant := 0, 0
	planEnabled := false
	if planID.Valid && planID.String != "" {
		var enabled, planCampaign int
		err := ex.QueryRowContext(ctx, `
SELECT blast_enabled, blast_daily_cap_per_device, blast_daily_cap_tenant,
       blast_max_recipients_per_campaign FROM plans WHERE id = ?`, planID.String).
			Scan(&enabled, &planDevice, &planTenant, &planCampaign)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", 0, 0, err
		}
		if err == nil && enabled == 1 && planDevice > 0 && planTenant > 0 && planCampaign > 0 {
			planEnabled = true
		}
	}
	if !planEnabled {
		return "blast_not_enabled", 0, 0, nil
	}
	creator, err := isSuperAdminUserTx(ctx, ex, campaign.CreatedBy)
	if err != nil {
		return "", 0, 0, err
	}
	if !creator {
		return "creator_not_super_admin", 0, 0, nil
	}
	owned, err := blastDeviceOwnedTx(ctx, ex, campaign.TenantID, campaign.ConnectionID, campaign.DeviceID)
	if err != nil {
		return "", 0, 0, err
	}
	if !owned {
		return "device_not_in_tenant", 0, 0, nil
	}
	unresolved, err := blastUnresolvedLIDOptOutTx(ctx, ex, campaign.TenantID, campaign.ConnectionID, campaign.DeviceID)
	if err != nil {
		return "", 0, 0, err
	}
	if unresolved || fileUnresolvedLID {
		return "unresolved_lid_opt_out", 0, 0, nil
	}
	// File-outbox STOP merged with the DB state (round 4): the
	// same last-STOP-wins timing rule — a file STOP at/after the
	// recipient's opt-in attestation blocks even when its DB
	// replay has not landed. Round 15: a file STOP reachable
	// only via an unproven link (fileStopUnliftable) blocks
	// regardless of the recipient's newer opt-in. Both halves
	// are the blaststop decision core over the classified file
	// STOP and the recipient's attestation.
	if blaststop.Suppressed(
		[]blaststop.Stop{{At: fileStopAt, IdentityProven: !fileStopUnliftable}},
		[]blaststop.OptIn{{At: recipient.OptInAt, IdentityProven: true}},
	) {
		return "opted_out", planDevice, planTenant, nil
	}
	optedOut, err := blastOptedOutTx(ctx, ex, campaign.TenantID, recipient.Phone, recipient.JID, recipient.OptInAt)
	if err != nil {
		return "", 0, 0, err
	}
	if optedOut {
		return "opted_out", planDevice, planTenant, nil
	}
	// Blocked (round 13 canonical): a block stored under any
	// spelling of any identity key naming this recipient (phone
	// or linked LID) blocks — no literal chat_jid match.
	identityKeys, err := blastIdentityKeysTx(ctx, ex, campaign.TenantID, recipient.Phone, recipient.JID)
	if err != nil {
		return "", 0, 0, err
	}
	keySet := map[string]bool{}
	for _, k := range identityKeys {
		keySet[k] = true
	}
	brows, err := ex.QueryContext(ctx, `
SELECT chat_jid FROM chat_device_states
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND is_blocked = 1`,
		campaign.TenantID, campaign.ConnectionID, campaign.DeviceID)
	if err != nil {
		return "", 0, 0, err
	}
	blocked := false
	for brows.Next() {
		var jid string
		if err := brows.Scan(&jid); err != nil {
			_ = brows.Close()
			return "", 0, 0, err
		}
		if k, ok := CanonicalBlastIdentity(jid); ok && keySet[k] {
			blocked = true
		}
	}
	if err := brows.Err(); err != nil {
		_ = brows.Close()
		return "", 0, 0, err
	}
	_ = brows.Close()
	if blocked {
		return "blocked", planDevice, planTenant, nil
	}
	return "", planDevice, planTenant, nil
}

// terminalizeRecordedBlastOutcomeTx applies a recorded send outcome
// to a claimed recipient and reports the disposition ("sent" |
// "unknown_outcome" | "failed_outcome"), or "" when no outcome is
// recorded and the send decision may proceed. Sources, in order:
// the recipient row's durable send_outcome, then the send
// idempotency record for the recipient's key (the crash-lost-Finish
// reconstruction; blast keys are never purged and never reclaimed,
// so this holds after the 24h TTL too). A stale idempotency
// 'pending' is an unconfirmed outcome: unknown, never resent.
func terminalizeRecordedBlastOutcomeTx(ctx context.Context, tx *sql.Tx,
	recipient *BlastRecipient, now time.Time) (string, error) {
	status, outcome, messageID, errText := "", "", "", ""
	switch recipient.SendOutcome {
	case "sent":
		status, outcome = "sent", "sent"
	case "unknown":
		status, outcome = "failed", "unknown"
		errText = "outcome_unknown: send outcome unconfirmed, not resent"
	case "failed":
		status, outcome = "failed", "failed"
		errText = "send_failed: recorded gateway failure, not resent"
	}
	if status == "" && recipient.SendIdempotencyKey != "" {
		var idemStatus string
		var result sql.NullString
		var createdMs int64
		err := tx.QueryRowContext(ctx, `
SELECT status, result_json, created_at FROM sent_message_idempotency
WHERE tenant_id = ? AND idempotency_key = ?`,
			recipient.TenantID, recipient.SendIdempotencyKey).Scan(&idemStatus, &result, &createdMs)
		if errors.Is(err, sql.ErrNoRows) && recipient.SendOutcome == "intent" {
			// Round 3: durable intent stamped, idempotency record
			// missing (crash during/after the gateway call before
			// the outcome was saved, or the record was lost). The
			// gateway may already have the message: unknown,
			// terminal, NEVER resent.
			status, outcome = "failed", "unknown"
			errText = "outcome_unknown: send outcome unconfirmed, not resent"
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if err == nil {
			switch idemStatus {
			case "sent":
				status, outcome = "sent", "sent"
				var res IdempotencyResult
				if result.Valid && result.String != "" &&
					json.Unmarshal([]byte(result.String), &res) == nil {
					messageID = res.MessageID
				}
			case "unknown":
				status, outcome = "failed", "unknown"
				errText = "outcome_unknown: send outcome unconfirmed, not resent"
			case "failed":
				status, outcome = "failed", "failed"
				errText = "send_failed: recorded gateway failure, not resent"
			case "pending":
				if createdMs <= now.Add(-IdempotencyPendingStaleAfter).UnixMilli() {
					status, outcome = "failed", "unknown"
					errText = "outcome_unknown: send outcome unconfirmed, not resent"
				}
			}
		}
	}
	if status == "" {
		return "", nil
	}
	var sentAt sql.NullInt64
	if status == "sent" {
		sentAt = sql.NullInt64{Int64: unix(now), Valid: true}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = ?, message_id = CASE WHEN ? != '' THEN ? ELSE message_id END,
    error = CASE WHEN ? != '' THEN ? ELSE error END, sent_at = ?,
    send_outcome = ?, claimed_at = NULL, claim_worker = '', claim_token = '',
    updated_at = ?
WHERE id = ? AND status = 'sending' AND claim_token = ?`,
		status, messageID, messageID, errText, errText, sentAt, outcome,
		unix(now), recipient.ID, recipient.ClaimToken); err != nil {
		return "", err
	}
	switch outcome {
	case "sent":
		return "sent", nil
	case "unknown":
		return "unknown_outcome", nil
	default:
		return "failed_outcome", nil
	}
}

// BlastRecheckParams carries the post-commit final recheck inputs.
type BlastRecheckParams struct {
	Recipient *BlastRecipient
	Now       time.Time
	Lease     time.Duration
	GateOpen  bool
	// FileStopAt / FileUnresolvedLID: durable STOP file outbox
	// merged at recheck time (round 4, see BlastSendDecisionParams).
	FileStopAt         time.Time
	FileUnresolvedLID  bool
	FileStopUnliftable bool
}

// RecheckBlastSend is the FINAL check immediately before the gateway
// call, closing the post-commit window as far as technically
// possible: DecideBlastSend committed (pacing slot + daily cap
// reserved, durable intent stamped), and anything that changed
// since — STOP/opt-out, creator super-admin revoked, gate locked,
// plan disabled, tenant expired, device moved, unresolved LID STOP,
// blocked, campaign paused/cancelled, lease fencing lost — cancels
// this send. The recipient is terminalized skipped with the reason
// (error + audit, phase=pre_send_recheck); the reserved daily cap
// stays consumed (never refunded, documented) and system reasons
// also pause the campaign. Returns ("", nil) when the gateway call
// may proceed.
//
// HONEST LIMIT: a change landing between this recheck's commit and
// the gateway network call itself cannot be intercepted — that
// residual window (one DB commit → one network dispatch) is
// technically unclosable from this side; it is documented, not
// hidden. Everything before it is re-decided here.
func (s *Store) RecheckBlastSend(ctx context.Context, p BlastRecheckParams) (string, error) {
	r := p.Recipient
	now := p.Now
	reason := ""
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		// First write takes the SQLite write lock, serializing the
		// recheck against a concurrent STOP/revocation write.
		if _, err := tx.ExecContext(ctx, `
UPDATE blast_recipients SET updated_at = updated_at WHERE id = ?`, r.ID); err != nil {
			return err
		}
		campaign, err := scanBlastCampaign(tx.QueryRowContext(ctx,
			"SELECT "+blastCampaignColumns+" FROM blast_campaigns WHERE tenant_id = ? AND id = ?",
			r.TenantID, r.CampaignID))
		if err != nil {
			return err
		}
		recipient, err := scanBlastRecipient(tx.QueryRowContext(ctx,
			"SELECT "+blastRecipientColumns+" FROM blast_recipients WHERE tenant_id = ? AND id = ?",
			r.TenantID, r.ID))
		if err != nil {
			return err
		}
		skipWith := func(status, why string, pause bool) error {
			if _, err := tx.ExecContext(ctx, `
UPDATE blast_recipients
SET status = ?, error = ?, claimed_at = NULL, claim_worker = '', claim_token = '', updated_at = ?
WHERE id = ? AND status = 'sending' AND claim_token = ?`,
				status, "pre_send_recheck:"+why, unix(now), r.ID, r.ClaimToken); err != nil {
				return err
			}
			if pause {
				if _, err := tx.ExecContext(ctx, `
UPDATE blast_campaigns SET status = 'paused', updated_at = ?
WHERE id = ? AND status = 'running'`, unix(now), campaign.ID); err != nil {
					return err
				}
			}
			reason = why
			return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
				TenantID: r.TenantID, ActorUserID: 0, Action: "recipient_skipped",
				CampaignID: campaign.ID, DeviceID: campaign.DeviceID, CreatedAt: now,
				Detail: map[string]any{"phone": recipient.Phone, "reason": why,
					"phase": "pre_send_recheck", "cap_consumed": true,
					"campaign_paused": pause},
			})
		}
		// Fencing: only the current lease holder may send.
		if recipient.Status != "sending" || recipient.ClaimToken == "" ||
			recipient.ClaimToken != r.ClaimToken || recipient.ClaimedAt == nil ||
			recipient.ClaimedAt.Before(now.Add(-p.Lease)) {
			reason = "fenced"
			return nil
		}
		if campaign.Status != "running" {
			return skipWith("skipped_cancelled", "campaign_"+campaign.Status, false)
		}
		blocker, _, _, err := blastSendBlockerTx(ctx, tx, campaign, recipient, now, p.GateOpen, p.FileStopAt, p.FileUnresolvedLID, p.FileStopUnliftable)
		if err != nil {
			return err
		}
		switch blocker {
		case "":
			return nil
		case "opted_out":
			return skipWith("skipped_optout", blocker, false)
		case "blocked":
			return skipWith("skipped_blocked", blocker, false)
		default:
			return skipWith("skipped_cancelled", blocker, true)
		}
	})
	return reason, err
}

// blastOptedOutTx decides opt-out for one recipient under the
// round-3 timing policy, shared by preview/creation analysis (via
// BlastLatestStopTimes), the engine decision/recheck, and the
// away-reply guard: expand the recipient to every canonical
// identity key (phone + candidate linked LIDs), take the LATEST
// stop instant across opt-out row / pending STOP (original
// message time) / tombstone, and block unless the consent
// attestation is STRICTLY newer than that instant AND the STOP
// is reachable through a proven, unambiguous identity (round
// 15: an unproven link expands suppression but never transfers
// consent, so its STOP stands until the link is re-proven). A redelivered old STOP therefore never
// re-blocks past a newer attestation/lift, and a STOP newer than
// the attestation always blocks. optInAt zero (away-reply caller)
// compares against the latest recorded opt-in instead, so a lifted
// STOP with fresh consent does not block replies forever, while a
// STOP with no newer consent still does.
func blastOptedOutTx(ctx context.Context, ex blastQuerier, tenantID, phone, jid string, optInAt time.Time) (bool, error) {
	full, resolved, expander, err := blastIdentityKeySetsWithExpanderTx(ctx, ex, tenantID, phone, jid)
	if err != nil {
		return false, err
	}
	if len(full) == 0 {
		return false, nil
	}
	// Round 15: consent transfers only across a proven,
	// unambiguous identity. A STOP naming a key reachable only
	// through an unproven/ambiguous link blocks regardless of
	// any opt-in on a candidate form — the precautionary link
	// expands suppression, it never lifts it. Round 18: the
	// same holds when the recipient's own phone identity is
	// currently ambiguous and the STOP names the phone itself
	// (history-only after a newer-consent supersede, ambiguity
	// learned after the drain) — the tombstone is re-evaluated
	// under the current link state and consent stops lifting
	// it until the ambiguity clears. Classification happens
	// here; the timing/identity decision itself is the
	// blaststop core shared with every other suppression path.
	resolvedSet := map[string]bool{}
	for _, k := range resolved {
		resolvedSet[k] = true
	}
	ambiguous := expander.recipientIdentityAmbiguous(resolved)
	stopRows, err := blastStopRowsTx(ctx, ex, tenantID)
	if err != nil {
		return false, err
	}
	fullSet := map[string]bool{}
	for _, k := range full {
		fullSet[k] = true
	}
	var stops []blaststop.Stop
	for _, row := range stopRows {
		if !fullSet[row.key] {
			continue
		}
		// A non-positive stored instant carries no timing
		// evidence (legacy/corrupt row): it neither sets the
		// latest STOP nor blocks on its own, exactly as the
		// previous latest-stop scan treated it. It still
		// counts as an unproven STOP beside a real one.
		var at time.Time
		if row.at > 0 {
			at = fromUnix(row.at)
		}
		stops = append(stops, blaststop.Stop{
			At:             at,
			IdentityProven: resolvedSet[row.key] && !ambiguous,
		})
	}
	if blaststop.LatestStopAt(stops).IsZero() {
		return false, nil
	}
	if optInAt.IsZero() {
		// Latest recorded consent for a RESOLVED phone form of
		// the identity (never a co-candidate's consent).
		latest, _, found, err := blastOptInLatestTx(ctx, ex, tenantID, resolved)
		if err != nil {
			return false, err
		}
		if found && fromUnix(latest).After(optInAt) {
			optInAt = fromUnix(latest)
		}
	}
	// Last STOP wins unless proven consent is strictly newer.
	return blaststop.Suppressed(stops,
		[]blaststop.OptIn{{At: optInAt, IdentityProven: true}}), nil
}

// IsBlastOptedOutForRecipient is blastOptedOutTx for callers
// outside a transaction.
func (s *Store) IsBlastOptedOutForRecipient(ctx context.Context, tenantID, phone, jid string) (bool, error) {
	return blastOptedOutTx(ctx, s.db, tenantID, phone, jid, time.Time{})
}

// --- STOP outbox + LID links ---

// RecordBlastOptOutPending records a STOP with ingest time as its
// stop instant (legacy callers/tests); production ingest uses
// RecordBlastOptOutPendingAt with the ORIGINAL message time.
func (s *Store) RecordBlastOptOutPending(ctx context.Context, tenantID, phoneKey, keyword, fingerprint, deviceID, connectionID string) error {
	return s.RecordBlastOptOutPendingAt(ctx, tenantID, phoneKey, keyword, fingerprint, deviceID, connectionID, time.Now().UTC())
}

// RecordBlastOptOutPendingAt durably records an inbound STOP intent
// BEFORE the message dedup claim (idempotent per tenant+key), with
// the device it arrived on, its ORIGINAL message time (stoppedAt,
// round 3), and its STOP tombstone, in one transaction. The pending
// row blocks sends by stop-time comparison (blastOptedOutTx), so a
// redelivered old STOP does not re-block past a newer attestation.
// A repeat STOP while one is pending keeps the NEWER stop instant.
// The tombstone is fingerprint-deduplicated: a redelivery of the
// same STOP message never moves the STOP time.
func (s *Store) RecordBlastOptOutPendingAt(ctx context.Context, tenantID, phoneKey, keyword, fingerprint, deviceID, connectionID string, stoppedAt time.Time) error {
	return s.RecordBlastOptOutPendingAtWithKeys(ctx, tenantID, phoneKey, keyword,
		fingerprint, deviceID, connectionID, stoppedAt, nil)
}

// RecordBlastOptOutPendingAtWithKeys is RecordBlastOptOutPendingAt
// with the caller's known identity-key set (round 7): when the
// redelivery itself reveals the phone<->LID link for the first
// time, the caller passes BOTH keys so same-event matching binds
// identity BEFORE comparing the event — the first instant is
// found under the other key form even though no link row existed
// when the first copy landed. Same-event matching is additionally
// scoped to the explicit (connection_id, device_id) pair: the
// same message id arriving on a different device/connection is a
// different event and never merges instants.
func (s *Store) RecordBlastOptOutPendingAtWithKeys(ctx context.Context, tenantID, phoneKey, keyword, fingerprint, deviceID, connectionID string, stoppedAt time.Time, identityKeys []string) error {
	defer BeginBlastSuppressionWrite()() // round 10 snapshot guard
	now := time.Now().UTC()
	if stoppedAt.IsZero() {
		stoppedAt = now
	}
	key, ok := CanonicalBlastIdentity(phoneKey)
	if !ok {
		// Round 7: a STOP whose identity key cannot be
		// canonicalized would block nobody — refuse to record
		// it as if it were suppression state (fail-closed;
		// callers keep/retry the durable record instead).
		return errors.New("lite store: blast STOP identity key is not canonicalizable")
	}
	phoneKey = key
	return s.withTx(ctx, func(tx *sql.Tx) error {
		// STOP timing policy (round 4, completed round 5): a
		// missing/invalid/future message timestamp is treated as
		// the RECEIPT time (the caller passes it as stoppedAt) — a
		// fresh STOP therefore blocks. But the SAME STOP event
		// (same fingerprint) carries no newer time evidence on
		// redelivery/replay: its FIRST stop instant is canonical
		// across the file outbox and the DB combined, whichever
		// copy lands second. Two orders must both end at the
		// earliest instant:
		//   - DB first at t1, file replay/redelivery at t2>t1:
		//     the recorded t1 wins (round 4).
		//   - File first at t1 (DB down), second copy reaching the
		//     DB at t2>t1 before the file replay runs, then replay
		//     of the t1 entry: the replay must LOWER the tombstone,
		//     the pending row (same fingerprint), and any opt-out
		//     row the t2 copy already finalized back to t1 — the
		//     t2 receipt stamp must not outrank consent documented
		//     between t1 and t2 (round 5).
		// Only a genuinely new STOP (new fingerprint) can outrank
		// a documented newer opt-in/lift. Lowering the opt-out
		// row's created_at here cannot lose a different newer
		// STOP: that STOP's own tombstone retains its instant and
		// every latest-stop decision reads tombstones too.
		if fingerprint != "" {
			// Round 6 identity-stable event matching: the same
			// STOP event redelivered under a different addressing
			// form (LID chat vs phone chat, AD-suffixed JID, a
			// link learned between copies) must still be ONE
			// event for first-instant purposes. The service
			// canonicalizes the fingerprint over the sorted
			// identity-key set, and here the match ALSO accepts
			// the same message-id suffix under any identity key
			// of this recipient — so even a fingerprint minted
			// before the phone<->LID link was known deduplicates
			// against the copy minted after.
			keys, kerr := blastIdentityKeysTx(ctx, tx, tenantID, phoneKey, "")
			if kerr != nil {
				return kerr
			}
			// Round 7: caller-known identity keys (the link this
			// very redelivery revealed) join the match set before
			// any event comparison.
			seenKey := map[string]bool{}
			for _, k := range keys {
				seenKey[k] = true
			}
			for _, raw := range identityKeys {
				if k, ok := CanonicalBlastIdentity(raw); ok && !seenKey[k] {
					seenKey[k] = true
					keys = append(keys, k)
				}
			}
			if len(keys) == 0 {
				keys = []string{phoneKey}
			}
			placeholders := make([]string, len(keys))
			keyArgs := make([]any, len(keys))
			for i, k := range keys {
				placeholders[i] = "?"
				keyArgs[i] = k
			}
			inKeys := "(" + strings.Join(placeholders, ",") + ")"
			msgSuffix := ""
			if i := strings.LastIndex(fingerprint, "::"); i >= 0 && i+2 < len(fingerprint) {
				msgSuffix = fingerprint[i:] // "::" + message id
			}
			// sameEvent matches history/pending rows of this event
			// under either fingerprint form. phoneCol differs per
			// table (phone_key in both history and pending).
			// Round 7 device/connection scope: same-event rows must
			// carry this explicit (connection_id, device_id) pair —
			// device in any of its naming forms (raw, canonical
			// identity, phone JID) — so identical message ids on
			// different devices/connections never merge. The
			// canonical fingerprint already embeds the pair; this
			// scopes the comparison itself, legacy rows included.
			deviceForms := []string{deviceID}
			if k, ok := CanonicalBlastIdentity(deviceID); ok {
				deviceForms = append(deviceForms, k)
				if !strings.HasPrefix(k, "lid:") {
					deviceForms = append(deviceForms, k+"@s.whatsapp.net")
				}
			}
			devPlaceholders := make([]string, len(deviceForms))
			devArgs := make([]any, len(deviceForms))
			for i, d := range deviceForms {
				devPlaceholders[i] = "?"
				devArgs[i] = d
			}
			scope := " AND connection_id = ? AND device_id IN (" +
				strings.Join(devPlaceholders, ",") + ")"
			scopeArgs := append([]any{connectionID}, devArgs...)
			sameEvent := "fingerprint = ?"
			sameArgs := []any{fingerprint}
			if msgSuffix != "" {
				sameEvent = "(fingerprint = ? OR (phone_key IN " + inKeys +
					" AND substr(fingerprint, length(fingerprint) - length(?) + 1) = ?))"
				sameArgs = append([]any{fingerprint}, keyArgs...)
				sameArgs = append(sameArgs, msgSuffix, msgSuffix)
			}
			sameEvent = "(" + sameEvent + scope + ")"
			sameArgs = append(sameArgs, scopeArgs...)
			var recorded sql.NullInt64
			qargs := append([]any{tenantID}, sameArgs...)
			err := tx.QueryRowContext(ctx, `
SELECT MIN(stopped_at) FROM blast_stop_history
WHERE tenant_id = ? AND `+sameEvent, qargs...).Scan(&recorded)
			if err != nil {
				return err
			}
			if recorded.Valid && recorded.Int64 > 0 {
				if fromUnix(recorded.Int64).Before(stoppedAt) {
					stoppedAt = fromUnix(recorded.Int64)
				} else if stoppedAt.Before(fromUnix(recorded.Int64)) {
					// This copy is EARLIER than the DB record: it
					// is the first instant, recorded late (file
					// replay after a DB copy). Lower every DB
					// record of this same event — under either
					// fingerprint form — to it.
					for _, table := range []string{"blast_stop_history", "blast_opt_out_pending"} {
						uargs := append([]any{unix(stoppedAt), tenantID}, sameArgs...)
						uargs = append(uargs, unix(stoppedAt))
						if _, err := tx.ExecContext(ctx, `
UPDATE `+table+` SET stopped_at = ?
WHERE tenant_id = ? AND `+sameEvent+` AND stopped_at > ?`, uargs...); err != nil {
							return err
						}
					}
					// The two copies may have resolved identity
					// differently (first copy LID-keyed in the
					// file, second phone-keyed in the DB): lower
					// the opt-out row under EVERY identity key of
					// this recipient, not just this copy's key.
					oargs := append([]any{unix(stoppedAt), tenantID}, keyArgs...)
					oargs = append(oargs, unix(stoppedAt))
					if _, err := tx.ExecContext(ctx, `
UPDATE blast_opt_outs SET created_at = ?
WHERE tenant_id = ? AND phone IN `+inKeys+`
  AND source = 'inbound_keyword' AND created_at > ?`, oargs...); err != nil {
						return err
					}
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO blast_opt_out_pending
  (tenant_id, phone_key, keyword, fingerprint, created_at, device_id, connection_id, stopped_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, phone_key) DO UPDATE SET
  keyword = CASE WHEN excluded.stopped_at > blast_opt_out_pending.stopped_at
    THEN excluded.keyword ELSE blast_opt_out_pending.keyword END,
  fingerprint = CASE WHEN excluded.stopped_at > blast_opt_out_pending.stopped_at
    THEN excluded.fingerprint ELSE blast_opt_out_pending.fingerprint END,
  device_id = CASE
    WHEN blast_opt_out_pending.device_id = '' OR excluded.device_id = ''
      OR blast_opt_out_pending.device_id <> excluded.device_id
      OR blast_opt_out_pending.connection_id <> excluded.connection_id
    THEN '' ELSE excluded.device_id END,
  connection_id = CASE
    WHEN blast_opt_out_pending.device_id = '' OR excluded.device_id = ''
      OR blast_opt_out_pending.device_id <> excluded.device_id
      OR blast_opt_out_pending.connection_id <> excluded.connection_id
    THEN '' ELSE excluded.connection_id END,
  stopped_at = MAX(blast_opt_out_pending.stopped_at, excluded.stopped_at)`,
			tenantID, phoneKey, keyword, fingerprint, unix(now), deviceID, connectionID, unix(stoppedAt)); err != nil {
			return err
		}
		return insertBlastStopHistoryTx(ctx, tx, tenantID, phoneKey, "inbound_keyword",
			keyword, deviceID, connectionID, fingerprint, stoppedAt)
	})
}

// BlastPendingStopAt returns the pending STOP instant recorded
// for a key (the canonical first instant after same-event
// lowering), or false when no pending row exists.
func (s *Store) BlastPendingStopAt(ctx context.Context, tenantID, phoneKey string) (time.Time, bool, error) {
	if key, ok := CanonicalBlastIdentity(phoneKey); ok {
		phoneKey = key
	}
	var stopped int64
	err := s.db.QueryRowContext(ctx, `
SELECT stopped_at FROM blast_opt_out_pending
WHERE tenant_id = ? AND phone_key = ?`, tenantID, phoneKey).Scan(&stopped)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return fromUnix(stopped), true, nil
}

// FinalizeBlastOptOutPending moves one pending STOP into
// blast_opt_outs (+audit, device attribution and ORIGINAL stop time
// carried over) and drops the pending row, atomically. When a
// recorded opt-in is STRICTLY newer than the stop instant, the STOP
// is superseded: no opt-out row is (re)created — a redelivered old
// STOP never re-blocks past a newer attestation/lift — the
// tombstone stays as history, and the supersede is audited. Returns
// false when no pending row exists (already finalized).
func (s *Store) FinalizeBlastOptOutPending(ctx context.Context, tenantID, phoneKey string) (bool, error) {
	return s.finalizeBlastOptOutPending(ctx, tenantID, phoneKey, true)
}

// FinalizeBlastOptOutPendingWithoutSupersede finalizes without
// the newer-consent supersede (round 16): restoring a pre-027
// unproven candidate pair in both forms — consent recorded on
// the phone form cannot supersede either form's STOP before
// the identity is re-proven, so both rows must land.
func (s *Store) FinalizeBlastOptOutPendingWithoutSupersede(ctx context.Context, tenantID, phoneKey string) (bool, error) {
	return s.finalizeBlastOptOutPending(ctx, tenantID, phoneKey, false)
}

func (s *Store) finalizeBlastOptOutPending(ctx context.Context, tenantID, phoneKey string, allowSupersede bool) (bool, error) {
	defer BeginBlastSuppressionWrite()() // round 10 snapshot guard
	now := time.Now().UTC()
	if key, ok := CanonicalBlastIdentity(phoneKey); ok {
		phoneKey = key
	}
	done := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var keyword, fingerprint, deviceID, connectionID string
		var created, stopped int64
		err := tx.QueryRowContext(ctx, `
SELECT keyword, created_at, fingerprint, device_id, connection_id, stopped_at FROM blast_opt_out_pending
WHERE tenant_id = ? AND phone_key = ?`, tenantID, phoneKey).
			Scan(&keyword, &created, &fingerprint, &deviceID, &connectionID, &stopped)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if stopped == 0 {
			stopped = created
		}
		if err := insertBlastStopHistoryTx(ctx, tx, tenantID, phoneKey, "inbound_keyword",
			keyword, deviceID, connectionID, fingerprint, fromUnix(stopped)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM blast_opt_out_pending WHERE tenant_id = ? AND phone_key = ?",
			tenantID, phoneKey); err != nil {
			return err
		}
		done = true
		// Superseded by strictly newer consent? Consent is keyed by
		// phone and transfers only across a proven, unambiguous
		// identity (round 15): an opt-in on a phone linked to
		// this STOP's LID only by an unproven candidate never
		// supersedes it — the STOP finalizes and stands.
		_, resolvedKeys, err := blastIdentityKeySetsTx(ctx, tx, tenantID, phoneKey, "")
		if err != nil {
			return err
		}
		if latest, _, found, err := blastOptInLatestTx(ctx, tx, tenantID, resolvedKeys); !allowSupersede {
			// Round 16 unproven-pair restore: consent never
			// supersedes, either form (see WithoutSupersede).
		} else if err != nil {
			return err
		} else if blaststop.ConsentLiftsStop(fromUnix(latest), fromUnix(stopped), found, true) {
			// Strictly newer consent on a resolved (proven)
			// phone form supersedes; equality finalizes.
			return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
				TenantID: tenantID, ActorUserID: 0, Action: "opt_out_superseded",
				DeviceID: deviceID,
				Detail: map[string]any{"phone": phoneKey, "source": "inbound_keyword",
					"keyword": keyword, "stopped_at": unixTime(stopped),
					"opted_in_at": unixTime(latest)},
				CreatedAt: now,
			})
		}
		// Round 14: scope unions even when a newer opt-out row
		// already stands (its timing/fields win; this STOP's
		// device scope must not be lost).
		var existingCreated sql.NullInt64
		if err := tx.QueryRowContext(ctx, `
SELECT created_at FROM blast_opt_outs WHERE tenant_id = ? AND phone = ?`,
			tenantID, phoneKey).Scan(&existingCreated); err != nil &&
			!errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO blast_opt_outs
  (tenant_id, phone, source, keyword, reason, created_at, device_id, connection_id)
VALUES (?, ?, 'inbound_keyword', ?, '', ?, ?, ?)
ON CONFLICT(tenant_id, phone) DO UPDATE SET
  source = CASE WHEN excluded.created_at > blast_opt_outs.created_at
    THEN excluded.source ELSE blast_opt_outs.source END,
  keyword = CASE WHEN excluded.created_at > blast_opt_outs.created_at
    THEN excluded.keyword ELSE blast_opt_outs.keyword END,
  created_at = MAX(blast_opt_outs.created_at, excluded.created_at),
  device_id = CASE
    WHEN blast_opt_outs.device_id = '' OR excluded.device_id = ''
      OR blast_opt_outs.device_id <> excluded.device_id
      OR blast_opt_outs.connection_id <> excluded.connection_id
    THEN '' ELSE excluded.device_id END,
  connection_id = CASE
    WHEN blast_opt_outs.device_id = '' OR excluded.device_id = ''
      OR blast_opt_outs.device_id <> excluded.device_id
      OR blast_opt_outs.connection_id <> excluded.connection_id
    THEN '' ELSE excluded.connection_id END`,
			tenantID, phoneKey, keyword, stopped, deviceID, connectionID); err != nil {
			return err
		}
		if existingCreated.Valid && existingCreated.Int64 >= stopped {
			return nil // a newer opt-out row already stands (scope unioned)
		}
		return insertBlastAuditTx(ctx, tx, BlastAuditEntry{
			TenantID: tenantID, ActorUserID: 0, Action: "opt_out_added",
			DeviceID:  deviceID,
			Detail:    map[string]any{"phone": phoneKey, "source": "inbound_keyword", "keyword": keyword},
			CreatedAt: now,
		})
	})
	return done, err
}

// ProcessBlastOptOutPending finalizes every pending STOP (engine
// tick retry path). One row's failure does not stop the rest.
func (s *Store) ProcessBlastOptOutPending(ctx context.Context, limit int) (int, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT tenant_id, phone_key FROM blast_opt_out_pending
ORDER BY created_at LIMIT ?`, limit)
	if err != nil {
		return 0, err
	}
	type key struct{ tenant, phone string }
	var keys []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.tenant, &k.phone); err != nil {
			_ = rows.Close()
			return 0, err
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	done := 0
	var errs []error
	for _, k := range keys {
		ok, err := s.FinalizeBlastOptOutPending(ctx, k.tenant, k.phone)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			done++
		}
	}
	return done, errors.Join(errs...)
}

// LinkBlastLID records a learned phone<->LID pair for a tenant.
func (s *Store) LinkBlastLID(ctx context.Context, tenantID, phone, lid string) error {
	defer BeginBlastSuppressionWrite()() // round 10: identity-link cache under the snapshot guard
	// Round 12: store ONLY canonical forms — a link learned as
	// "+966…:3@s.whatsapp.net" / "<lid>:4@lid" must match the
	// canonical lookup keys every suppression query uses.
	phoneKey, phoneOK := CanonicalBlastIdentity(phone)
	if !phoneOK || strings.HasPrefix(phoneKey, "lid:") {
		return nil
	}
	// The lid argument may be bare digits, "lid:<digits>", or
	// "<lid>[:device]@lid" — all name the same LID.
	lidDigits, lidOK := canonicalLIDDigits(lid)
	if !lidOK {
		return nil
	}
	phone, lid = phoneKey, lidDigits
	// Callers pass only evidenced pairs; writing one re-proves
	// a legacy unproven row for the same pair.
	_, err := s.db.ExecContext(ctx, `
INSERT INTO blast_lid_links (tenant_id, phone, lid, created_at, evidence)
VALUES (?, ?, ?, ?, 'evidenced')
ON CONFLICT(tenant_id, phone, lid) DO UPDATE SET evidence = 'evidenced'`,
		tenantID, phone, lid, unix(time.Now().UTC()))
	return err
}

// LinkBlastLIDUnproven records a precautionary phone<->LID
// candidate whose evidence provenance is unverified (round 15:
// a pre-027 STOP file record's link_evidence flag). The pair
// expands suppression fail-closed but never resolves identity
// or transfers consent until re-proven by an evidenced pair.
// It never downgrades an existing evidenced row.
func (s *Store) LinkBlastLIDUnproven(ctx context.Context, tenantID, phone, lid string) error {
	defer BeginBlastSuppressionWrite()() // identity-link cache under the snapshot guard
	phoneKey, phoneOK := CanonicalBlastIdentity(phone)
	if !phoneOK || strings.HasPrefix(phoneKey, "lid:") {
		return nil
	}
	lidDigits, lidOK := canonicalLIDDigits(lid)
	if !lidOK {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO blast_lid_links (tenant_id, phone, lid, created_at, evidence)
VALUES (?, ?, ?, ?, '')
ON CONFLICT(tenant_id, phone, lid) DO NOTHING`,
		tenantID, phoneKey, lidDigits, unix(time.Now().UTC()))
	return err
}

// BlastPairUnambiguousInDB reports whether a proven phone<->LID
// pair asserted OUTSIDE the DB (a current-version evidenced STOP
// file-outbox record, round 17) stays unambiguous against the
// DB's current identity state: no OTHER candidate phone for the
// LID and no OTHER candidate LID for the phone (unproven
// candidates count — they make the DB-side resolution ambiguous
// too). The pair itself need not be in the DB yet: the file
// record is the proven evidence, and this checks only that no
// competing link learned since the file was written contradicts
// it, so file-side and DB-side resolution can never disagree.
func (s *Store) BlastPairUnambiguousInDB(ctx context.Context, tenantID, phone, lid string) (bool, error) {
	phoneKey, ok := CanonicalBlastIdentity(phone)
	if !ok || strings.HasPrefix(phoneKey, "lid:") {
		return false, nil
	}
	lidDigits, ok := canonicalLIDDigits(lid)
	if !ok {
		return false, nil
	}
	expander, err := loadBlastIdentityExpander(ctx, s.db, tenantID)
	if err != nil {
		return false, err
	}
	for _, candidate := range expander.byLID[lidDigits] {
		if candidate != phoneKey {
			return false, nil
		}
	}
	for _, candidate := range expander.byPhone[phoneKey] {
		if candidate != lidDigits {
			return false, nil
		}
	}
	return true, nil
}

// BlastPhoneForLID resolves a LID to a known phone for the tenant,
// or "" when no link is known locally.
func (s *Store) BlastPhoneForLID(ctx context.Context, tenantID, lid string) (string, error) {
	lidDigits, ok := canonicalLIDDigits(lid)
	if !ok {
		return "", nil
	}
	expander, err := loadBlastIdentityExpander(ctx, s.db, tenantID)
	if err != nil {
		return "", err
	}
	// Ambiguous or unproven-legacy LID: unresolved — never
	// return a candidate as if it were proven.
	if phone, ok := expander.resolvedLIDPhone(lidDigits); ok {
		return phone, nil
	}
	return "", nil
}
