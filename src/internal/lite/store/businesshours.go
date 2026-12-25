// Business-hours persistence (PR13): Lite's device_business_settings,
// business_hour_windows, away_reply_log and pending_away_replies
// (Gowa-Lite @ 0814ff8, server/db/schema.ts:605-657 +
// server/db/business-hours-repo.ts), plus the migration-011 tables
// device_daily_reset_settings and call_auto_reject_logs, which are
// schema-only here (their routes land in later PRs).
//
// Tenancy (spec D15/R-T3): every row carries tenant_id NOT NULL and
// every method below scopes by it. Rows are keyed by the RESOLVED
// connection (embedded "" or the remote connection id), never by a raw
// request value (Lite Stage 6/F3, PR12 convention).
//
// Timestamps: updated_at is INTEGER unix seconds (Go convention);
// last_sent_at / scheduled_at / created_at (pending) are INTEGER ms,
// because Lite compares them in ms (12h cooldown, timer arming).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"
)

// BusinessHourWindow is one flexible window: days use JS getDay()
// numbering (0 = Sunday .. 6 = Saturday, Lite shared/business-hours.ts)
// and times are "HH:MM", except an end of "24:00" (midnight).
type BusinessHourWindow struct {
	ID        int64  `json:"id"`
	Days      []int  `json:"days"`
	StartTime string `json:"start_time"`
	EndTime   string `json:"end_time"`
}

// BusinessHoursSettings is one device's business-hours + auto-reply
// settings with its windows (Lite BusinessHoursSettings).
type BusinessHoursSettings struct {
	DeviceID     string               `json:"device_id"`
	Enabled      bool                 `json:"enabled"`
	UTCOffsetMin int                  `json:"utc_offset_min"`
	AwayMessages []string             `json:"away_messages"`
	MinDelayMin  int                  `json:"min_delay_min"`
	MaxDelayMin  int                  `json:"max_delay_min"`
	Windows      []BusinessHourWindow `json:"windows"`
}

// BusinessHoursSettingsInput is the PUT body (Lite
// BusinessHoursSettingsInput): the full settings object, windows
// included — a PUT replaces the window list entirely.
type BusinessHoursSettingsInput struct {
	Enabled      bool                 `json:"enabled"`
	UTCOffsetMin int                  `json:"utc_offset_min"`
	AwayMessages []string             `json:"away_messages"`
	MinDelayMin  int                  `json:"min_delay_min"`
	MaxDelayMin  int                  `json:"max_delay_min"`
	Windows      []BusinessHourWindow `json:"windows"`
}

// PendingAwayReply is one scheduled away reply (Lite PendingAwayReply).
type PendingAwayReply struct {
	ID           int64  `json:"id"`
	TenantID     string `json:"tenant_id"`
	ConnectionID string `json:"connection_id"`
	DeviceID     string `json:"device_id"`
	JID          string `json:"jid"`
	ScheduledAt  int64  `json:"scheduled_at"`
	CreatedAt    int64  `json:"created_at"`
	// ClaimedAt (round 20) is set atomically when a fire starts:
	// a claimed row is never re-armed or re-fired, so a delete
	// failure after the fire can never reschedule the reply.
	ClaimedAt int64 `json:"claimed_at"`
}

// AwayReplyLogEntry is one customer's away-reply state (Lite
// AwayReplyLogEntry): last_sent_at is set at schedule time (the 12h
// cooldown is reserved when the reply is scheduled, not when it
// fires); last_variant_idx drives the no-immediate-repeat rotation
// (-1 = nothing sent yet).
type AwayReplyLogEntry struct {
	DeviceID       string `json:"device_id"`
	JID            string `json:"jid"`
	LastSentAt     int64  `json:"last_sent_at"`
	LastVariantIdx int    `json:"last_variant_idx"`
}

// businessHoursCooldownMs is Lite's BUSINESS_HOURS_COOLDOWN_MS (12h):
// at most one away reply per customer per 12 hours.
const businessHoursCooldownMs = 12 * 60 * 60 * 1000

func parseWindowDays(raw string) []int {
	var days []int
	if err := json.Unmarshal([]byte(raw), &days); err != nil {
		return []int{}
	}
	out := days[:0]
	for _, d := range days {
		if d >= 0 && d <= 6 {
			out = append(out, d)
		}
	}
	if out == nil {
		return []int{}
	}
	return out
}

func canonicalDays(days []int) string {
	sorted := append([]int(nil), days...)
	sort.Ints(sorted)
	b, _ := json.Marshal(sorted)
	return string(b)
}

func parseAwayMessages(raw string) []string {
	var parsed []string
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return []string{}
	}
	out := make([]string, 0, len(parsed))
	for _, v := range parsed {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// GetBusinessHoursSettings reads one device's settings. ErrNotFound
// when no row was ever saved (the service answers the Lite library
// defaults then).
func (s *Store) GetBusinessHoursSettings(ctx context.Context, tenantID, connectionID, deviceID string) (*BusinessHoursSettings, error) {
	var row struct {
		enabled      int
		utcOffsetMin int
		awayMessages string
		minDelayMin  int
		maxDelayMin  int
	}
	err := s.db.QueryRowContext(ctx, `
SELECT enabled, utc_offset_min, away_messages, min_delay_min, max_delay_min
  FROM device_business_settings
 WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, connectionID, deviceID).Scan(
		&row.enabled, &row.utcOffsetMin, &row.awayMessages, &row.minDelayMin, &row.maxDelayMin)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	windows, err := s.listBusinessHourWindows(ctx, tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	return &BusinessHoursSettings{
		DeviceID: deviceID, Enabled: row.enabled == 1,
		UTCOffsetMin: row.utcOffsetMin,
		AwayMessages: parseAwayMessages(row.awayMessages),
		MinDelayMin:  row.minDelayMin, MaxDelayMin: row.maxDelayMin,
		Windows: windows,
	}, nil
}

// BusinessHoursGate is the ingest hot-path view of a device's
// business-hours settings: everything MaybeScheduleAwayReply needs
// to decide, without loading away-message text, and without the
// windows query when the feature is disabled (the common case —
// every inbound DM paid both queries plus the suppression checks
// before this gate existed).
type BusinessHoursGate struct {
	Enabled      bool
	UTCOffsetMin int
	MinDelayMin  int
	MaxDelayMin  int
	Windows      []BusinessHourWindow
}

// GetBusinessHoursGate reads the gate for one device. ErrNotFound
// when no row was ever saved (defaults are disabled).
func (s *Store) GetBusinessHoursGate(ctx context.Context, tenantID, connectionID, deviceID string) (*BusinessHoursGate, error) {
	var enabled int
	gate := &BusinessHoursGate{}
	err := s.db.QueryRowContext(ctx, `
SELECT enabled, utc_offset_min, min_delay_min, max_delay_min
  FROM device_business_settings
 WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, connectionID, deviceID).Scan(
		&enabled, &gate.UTCOffsetMin, &gate.MinDelayMin, &gate.MaxDelayMin)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	gate.Enabled = enabled == 1
	if !gate.Enabled {
		return gate, nil
	}
	windows, err := s.listBusinessHourWindows(ctx, tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	gate.Windows = windows
	return gate, nil
}

func (s *Store) listBusinessHourWindows(ctx context.Context, tenantID, connectionID, deviceID string) ([]BusinessHourWindow, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, days, start_time, end_time FROM business_hour_windows
 WHERE tenant_id = ? AND connection_id = ? AND device_id = ? ORDER BY id ASC`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	windows := []BusinessHourWindow{}
	for rows.Next() {
		var w BusinessHourWindow
		var days string
		if err := rows.Scan(&w.ID, &days, &w.StartTime, &w.EndTime); err != nil {
			return nil, err
		}
		w.Days = parseWindowDays(days)
		windows = append(windows, w)
	}
	return windows, rows.Err()
}

// UpsertBusinessHoursSettings saves the full settings object and
// replaces the window list (Lite upsertBusinessHoursSettings): the
// days are canonicalised (sorted) and exact duplicates skipped, so
// [2,1] and [1,2] are the same window (Lite Task 3.8/D11).
func (s *Store) UpsertBusinessHoursSettings(ctx context.Context, tenantID, connectionID, deviceID string, in BusinessHoursSettingsInput) (*BusinessHoursSettings, error) {
	awayJSON, err := json.Marshal(in.AwayMessages)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Unix()
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO device_business_settings
  (tenant_id, connection_id, device_id, enabled, utc_offset_min, away_messages, min_delay_min, max_delay_min, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, connection_id, device_id) DO UPDATE SET
  enabled = excluded.enabled,
  utc_offset_min = excluded.utc_offset_min,
  away_messages = excluded.away_messages,
  min_delay_min = excluded.min_delay_min,
  max_delay_min = excluded.max_delay_min,
  updated_at = excluded.updated_at`,
			tenantID, connectionID, deviceID, boolToInt(in.Enabled), in.UTCOffsetMin,
			string(awayJSON), in.MinDelayMin, in.MaxDelayMin, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM business_hour_windows WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
			tenantID, connectionID, deviceID); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, w := range in.Windows {
			key := canonicalDays(w.Days) + "|" + w.StartTime + "|" + w.EndTime
			if seen[key] {
				continue
			}
			seen[key] = true
			if _, err := tx.ExecContext(ctx, `
INSERT INTO business_hour_windows (tenant_id, connection_id, device_id, days, start_time, end_time)
VALUES (?, ?, ?, ?, ?, ?)`,
				tenantID, connectionID, deviceID, canonicalDays(w.Days), w.StartTime, w.EndTime); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetBusinessHoursSettings(ctx, tenantID, connectionID, deviceID)
}

// ClaimPendingAwayReply is Lite's claimPendingAwayReply: the cooldown
// check + pending reservation in ONE immediate (BEGIN IMMEDIATE)
// transaction, so two concurrent inbound messages for the same
// customer can never schedule two replies. It reserves the 12h
// cooldown at schedule time (last_sent_at = nowMs) and refuses when a
// pending row already exists. A last_sent_at in the future (clock
// skew) never blocks. Nil (no error) means: cooldown active, or a
// reply is already pending for this customer.
func (s *Store) ClaimPendingAwayReply(ctx context.Context, tenantID, connectionID, deviceID, jid string, scheduledAtMs, nowMs int64) (*PendingAwayReply, error) {
	var claimed *PendingAwayReply
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var lastSentAt int64
		err := tx.QueryRowContext(ctx, `
SELECT last_sent_at FROM away_reply_log
 WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND jid = ?`,
			tenantID, connectionID, deviceID, jid).Scan(&lastSentAt)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && nowMs >= lastSentAt && nowMs-lastSentAt < businessHoursCooldownMs {
			return nil
		}
		var existing int64
		err = tx.QueryRowContext(ctx, `
SELECT id FROM pending_away_replies
 WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND jid = ? LIMIT 1`,
			tenantID, connectionID, deviceID, jid).Scan(&existing)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			return nil
		}
		res, err := tx.ExecContext(ctx, `
INSERT INTO pending_away_replies (tenant_id, connection_id, device_id, jid, scheduled_at, created_at)
VALUES (?, ?, ?, ?, ?, ?)`,
			tenantID, connectionID, deviceID, jid, scheduledAtMs, nowMs)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO away_reply_log (tenant_id, connection_id, device_id, jid, last_sent_at, last_variant_idx)
VALUES (?, ?, ?, ?, ?, -1)
ON CONFLICT(tenant_id, connection_id, device_id, jid) DO UPDATE SET last_sent_at = excluded.last_sent_at`,
			tenantID, connectionID, deviceID, jid, nowMs); err != nil {
			return err
		}
		claimed = &PendingAwayReply{
			ID: id, TenantID: tenantID, ConnectionID: connectionID,
			DeviceID: deviceID, JID: jid, ScheduledAt: scheduledAtMs, CreatedAt: nowMs,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// ListPendingAwayReplies lists every pending away reply, all tenants:
// the boot re-arm (Lite listPendingAwayReplies, also global). It is a
// system-scope read — the fire path re-checks each row under its own
// tenant before sending anything.
func (s *Store) ListPendingAwayReplies(ctx context.Context) ([]*PendingAwayReply, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, tenant_id, connection_id, device_id, jid, scheduled_at, created_at, claimed_at
  FROM pending_away_replies WHERE claimed_at = 0 ORDER BY scheduled_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*PendingAwayReply{}
	for rows.Next() {
		var p PendingAwayReply
		if err := rows.Scan(&p.ID, &p.TenantID, &p.ConnectionID, &p.DeviceID, &p.JID, &p.ScheduledAt, &p.CreatedAt, &p.ClaimedAt); err != nil {
			return nil, err
		}
		out = append(out, &p)
	}
	return out, rows.Err()
}

// GetPendingAwayReply reads one pending row by id (ErrNotFound when it
// was already sent, cancelled or never existed).
func (s *Store) GetPendingAwayReply(ctx context.Context, id int64) (*PendingAwayReply, error) {
	var p PendingAwayReply
	err := s.db.QueryRowContext(ctx, `
SELECT id, tenant_id, connection_id, device_id, jid, scheduled_at, created_at, claimed_at
  FROM pending_away_replies WHERE id = ?`, id).
		Scan(&p.ID, &p.TenantID, &p.ConnectionID, &p.DeviceID, &p.JID, &p.ScheduledAt, &p.CreatedAt, &p.ClaimedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// ClaimPendingAwayReplyForFire atomically claims one pending row
// for firing (round 20): claimed_at flips 0 -> nowMs in a single
// UPDATE, so exactly one fire wins and a claimed row is excluded
// from ListPendingAwayReplies (never re-armed after a restart) and
// refused by a second fire. False means another fire already
// claimed it (or it is gone). This is what makes a later delete
// failure safe: the row may survive, but it can never reschedule
// or resend the reply.
func (s *Store) ClaimPendingAwayReplyForFire(ctx context.Context, tenantID string, id, nowMs int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_away_replies SET claimed_at = ?
 WHERE tenant_id = ? AND id = ? AND claimed_at = 0`, nowMs, tenantID, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// DeleteClaimedPendingAwayReplies removes claimed rows (a fire
// already ran for them; only a delete failure or a crash between
// claim and delete leaves one). Boot cleanup so a surviving
// claimed row never blocks a future schedule for that customer.
// It never touches an unclaimed (still scheduled) row.
func (s *Store) DeleteClaimedPendingAwayReplies(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM pending_away_replies WHERE claimed_at != 0`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeletePendingAwayReply deletes one pending row, tenant-scoped (a
// row of another tenant is never touched — and reports not deleted).
func (s *Store) DeletePendingAwayReply(ctx context.Context, tenantID string, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM pending_away_replies WHERE tenant_id = ? AND id = ?`, tenantID, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// DeletePendingAwayRepliesForChat withdraws every queued away reply
// for one chat on one scoped device (Blast STOP: a reply queued
// before the STOP must never fire after it). The armed timer, when
// it fires, finds no row and sends nothing; FirePendingAwayReply
// additionally re-checks the opt-out at fire time. Returns the
// number of rows withdrawn.
func (s *Store) DeletePendingAwayRepliesForChat(ctx context.Context, tenantID, connectionID, deviceID string, jids ...string) (int64, error) {
	var total int64
	for _, jid := range jids {
		if jid == "" {
			continue
		}
		res, err := s.db.ExecContext(ctx, `
DELETE FROM pending_away_replies
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND jid = ?`,
			tenantID, connectionID, deviceID, jid)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// GetAwayReplyLog reads one customer's away-reply state (ErrNotFound
// when nothing was ever sent to them).
func (s *Store) GetAwayReplyLog(ctx context.Context, tenantID, connectionID, deviceID, jid string) (*AwayReplyLogEntry, error) {
	var log AwayReplyLogEntry
	err := s.db.QueryRowContext(ctx, `
SELECT device_id, jid, last_sent_at, last_variant_idx FROM away_reply_log
 WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND jid = ?`,
		tenantID, connectionID, deviceID, jid).
		Scan(&log.DeviceID, &log.JID, &log.LastSentAt, &log.LastVariantIdx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &log, nil
}

// UpdateAwayReplyLog records a sent away reply (Lite
// updateAwayReplyLog): last_sent_at and the variant actually sent.
func (s *Store) UpdateAwayReplyLog(ctx context.Context, tenantID, connectionID, deviceID, jid string, lastSentAtMs int64, lastVariantIdx int) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO away_reply_log (tenant_id, connection_id, device_id, jid, last_sent_at, last_variant_idx)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, connection_id, device_id, jid) DO UPDATE SET
  last_sent_at = excluded.last_sent_at,
  last_variant_idx = excluded.last_variant_idx`,
		tenantID, connectionID, deviceID, jid, lastSentAtMs, lastVariantIdx)
	return err
}

// HasOutgoingMessageSince is Lite's hasAgentRepliedSince: true when an
// outgoing (agent or system) message was cached after sinceMs.
func (s *Store) HasOutgoingMessageSince(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, sinceMs int64) (bool, error) {
	chatJID = CanonicalCachedJID(chatJID)
	var found int
	err := s.db.QueryRowContext(ctx, `
SELECT 1 FROM cached_messages
 WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
   AND is_from_me = 1 AND timestamp_ms > ? LIMIT 1`,
		tenantID, connectionID, deviceID, chatJID, sinceMs).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// --- Call auto-reject logs (PR15: the settings live in the PR15
// settings KV; this table only holds the recent log rows the
// settings GET returns — Lite server/db/call-reject-repo.ts
// listRecentCallRejections, LIMIT 15, newest first). ---

// CallRejectLogEntry is one call_auto_reject_logs row (Lite
// CallAutoRejectLogEntry).
type CallRejectLogEntry struct {
	DeviceID     string `json:"device_id"`
	CallID       string `json:"call_id"`
	CallerJID    string `json:"caller_jid"`
	CallerName   string `json:"caller_name"`
	RejectStatus string `json:"reject_status"`
	ReplyStatus  string `json:"reply_status"`
	ReplyMessage string `json:"reply_message"`
	CreatedAt    string `json:"created_at"`
}

// ListRecentCallRejections returns the newest call-reject log rows
// for one device (Lite listRecentCallRejections, LIMIT 15).
func (s *Store) ListRecentCallRejections(ctx context.Context, tenantID, connectionID, deviceID string) ([]CallRejectLogEntry, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT device_id, call_id, caller_jid, caller_name,
       reject_status, reply_status, reply_message, created_at
FROM call_auto_reject_logs
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?
ORDER BY created_at_ms DESC
LIMIT 15`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []CallRejectLogEntry{}
	for rows.Next() {
		var e CallRejectLogEntry
		if err := rows.Scan(&e.DeviceID, &e.CallID, &e.CallerJID, &e.CallerName,
			&e.RejectStatus, &e.ReplyStatus, &e.ReplyMessage, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
