package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Lifecycle tables (PR12, migration 010).
//
// Mirrors Lite server/db/schema.ts (chat_assignments,
// chat_lifecycle_events, conversation_notes, note_edit_history,
// chat_device_states, deleted_chats, chat_close_ratings) +
// server/db/lifecycle-assignments.ts, lifecycle-events.ts,
// chat-notes.ts, chat-device-states.ts, close-rating-repo.ts and
// analytics-repo.ts — PLUS a NOT NULL tenant_id per spec D15/R-T3
// on every table. Every query below is tenant-scoped; a row of
// another tenant is ErrNotFound, never a leak (spec R-T4).
//
// Timestamps: INTEGER unix seconds for created_at/updated_at/
// assigned_at/claimed_at/closed_at/rated_at (the Go convention),
// INTEGER milliseconds for *_ms columns (Lite compares those in ms:
// the rating window, the tombstone guard, pin/block ordering).

// ChatAssignment is one chat_assignments row (Lite
// ChatAssignmentInfo). AssignedUserName / ClosedByName come from a
// users join on read; nil timestamps mean "never".
type ChatAssignment struct {
	ConnectionID     string     `json:"connection_id"`
	DeviceID         string     `json:"device_id"`
	ChatJID          string     `json:"chat_jid"`
	Status           string     `json:"status"` // pending | open | closed
	AssignedUserID   *int64     `json:"assigned_user_id"`
	AssignedUserName *string    `json:"assigned_user_name"`
	AssignedAt       *time.Time `json:"assigned_at"`
	ClaimedAt        *time.Time `json:"claimed_at"`
	ClosedByID       *int64     `json:"closed_by_id"`
	ClosedByName     *string    `json:"closed_by_name"`
	ClosedAt         *time.Time `json:"closed_at"`
	CloseReason      string     `json:"close_reason"`
	CachedTitle      string     `json:"cached_title"`
	LastActivityMs   int64      `json:"last_activity_ms"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

const chatAssignmentColumns = `
  ca.connection_id, ca.device_id, ca.chat_jid, ca.status,
  ca.assigned_user_id, ua.display_name AS assigned_user_name,
  ca.assigned_at, ca.claimed_at,
  ca.closed_by_id, uc.display_name AS closed_by_name,
  ca.closed_at, ca.close_reason, ca.cached_title,
  ca.last_activity_ms, ca.updated_at`

const chatAssignmentJoins = `
  FROM chat_assignments ca
  LEFT JOIN users ua ON ua.id = ca.assigned_user_id
  LEFT JOIN users uc ON uc.id = ca.closed_by_id`

// scanChatAssignmentRow scans one assignment row selected with
// chatAssignmentColumns (updated_at as INTEGER seconds).
func scanChatAssignmentRow(row interface{ Scan(...any) error }) (*ChatAssignment, error) {
	var a ChatAssignment
	var assignedID, closedByID sql.NullInt64
	var assignedAt, claimedAt, closedAt, updatedAt sql.NullInt64
	err := row.Scan(
		&a.ConnectionID, &a.DeviceID, &a.ChatJID, &a.Status,
		&assignedID, &a.AssignedUserName,
		&assignedAt, &claimedAt,
		&closedByID, &a.ClosedByName,
		&closedAt, &a.CloseReason, &a.CachedTitle,
		&a.LastActivityMs, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if assignedID.Valid {
		a.AssignedUserID = &assignedID.Int64
	}
	if closedByID.Valid {
		a.ClosedByID = &closedByID.Int64
	}
	if assignedAt.Valid {
		t := time.Unix(assignedAt.Int64, 0).UTC()
		a.AssignedAt = &t
	}
	if claimedAt.Valid {
		t := time.Unix(claimedAt.Int64, 0).UTC()
		a.ClaimedAt = &t
	}
	if closedAt.Valid {
		t := time.Unix(closedAt.Int64, 0).UTC()
		a.ClosedAt = &t
	}
	a.UpdatedAt = time.Unix(updatedAt.Int64, 0).UTC()
	return &a, nil
}

// DefaultChatAssignment is the no-row assignment (Lite
// defaultChatAssignment): pending, nobody assigned.
func DefaultChatAssignment(deviceID, chatJID string) *ChatAssignment {
	return &ChatAssignment{
		DeviceID: deviceID, ChatJID: chatJID, Status: "pending",
		UpdatedAt: time.Now().UTC(),
	}
}

// GetChatAssignment returns one tenant's assignment row, or
// ErrNotFound when the chat has none (also when it belongs to
// another tenant).
func (s *Store) GetChatAssignment(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) (*ChatAssignment, error) {
	return scanChatAssignmentRow(s.db.QueryRowContext(ctx, `
SELECT `+chatAssignmentColumns+chatAssignmentJoins+`
WHERE ca.tenant_id = ? AND ca.connection_id = ? AND ca.device_id = ? AND ca.chat_jid = ?`,
		tenantID, connectionID, deviceID, chatJID))
}

// ListChatAssignments returns one tenant's assignment rows for one
// device, keyed by chat JID — the batched read behind the chat
// list's snippet redaction (one query per device, like the other
// list enrichments; a chat with no row is absent from the map and
// reads as the default pending assignment).
func (s *Store) ListChatAssignments(ctx context.Context, tenantID, connectionID, deviceID string) (map[string]*ChatAssignment, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT `+chatAssignmentColumns+chatAssignmentJoins+`
WHERE ca.tenant_id = ? AND ca.connection_id = ? AND ca.device_id = ?`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]*ChatAssignment{}
	for rows.Next() {
		a, err := scanChatAssignmentRow(rows)
		if err != nil {
			return nil, err
		}
		out[a.ChatJID] = a
	}
	return out, rows.Err()
}

// ErrAssignmentConflict is returned by SaveAssignmentEventCAS when
// the assignment row no longer matches the expected state the caller
// based its transition on: a concurrent lifecycle transition (claim,
// assign, release, close, reopen, daily reset, delete) landed first.
// The caller re-reads and re-evaluates instead of silently
// overwriting that transition (F-4).
var ErrAssignmentConflict = errors.New("lite store: assignment state changed concurrently")

// ErrChatDeleted is returned by SaveAssignmentEventCAS when the
// chat's tombstone exists at write time, so a transition racing a
// delete can never resurrect the purged assignment row.
var ErrChatDeleted = errors.New("lite store: chat deleted")

// AssignmentState is the compare-and-swap expectation for one
// assignment row: whether the row exists at all, plus the two fields
// every lifecycle transition changes — status and assignee. A
// transition based on a stale read fails the CAS instead of
// overwriting the winner.
type AssignmentState struct {
	Exists         bool
	Status         string
	AssignedUserID *int64
}

// StateOf is the AssignmentState of a row the caller just read
// (exists=false for the no-row default pending assignment).
func StateOf(a *ChatAssignment, exists bool) AssignmentState {
	if !exists {
		return AssignmentState{}
	}
	return AssignmentState{Exists: true, Status: a.Status, AssignedUserID: a.AssignedUserID}
}

// SaveAssignmentEventCAS applies one lifecycle transition and
// inserts its event in a single transaction, but only while the
// assignment still matches expected (F-4: the check used to run in
// memory and the upsert was unconditional, so two agents claiming
// one chat both succeeded and the last write silently won). The
// compare-and-swap is in the SQL itself: an expected-absent row is
// INSERT ... ON CONFLICT DO NOTHING, an expected-present row is an
// UPDATE gated on status + assignee; zero rows affected means a
// concurrent transition won and ErrAssignmentConflict is returned
// with no event written. The deleted-chat tombstone is re-checked
// inside the same transaction (ErrChatDeleted), so a transition
// racing a delete cannot resurrect the row. The returned event
// carries its id.
func (s *Store) SaveAssignmentEventCAS(ctx context.Context, tenantID string, expected AssignmentState, a *ChatAssignment, ev *LifecycleEvent) (*ChatAssignment, *LifecycleEvent, error) {
	saved, event, _, err := s.saveAssignmentEventCAS(ctx, tenantID, expected, a, ev, nil, false)
	return saved, event, err
}

// AssignmentEventCAS is one planned lifecycle transition for
// SaveAssignmentEventsCAS.
type AssignmentEventCAS struct {
	Expected   AssignmentState
	Assignment *ChatAssignment
	Event      *LifecycleEvent
}

// SaveAssignmentEventsCAS applies several lifecycle transitions in
// ONE transaction (forward source+destination policy, Instinct
// #248 note): any tombstone/CAS failure rolls every transition
// back, so a rejected forward never leaves one end reopened or
// auto-claimed. Returned slices align with items.
func (s *Store) SaveAssignmentEventsCAS(ctx context.Context, tenantID string, items []AssignmentEventCAS) ([]*ChatAssignment, []*LifecycleEvent, error) {
	saved := make([]*ChatAssignment, len(items))
	events := make([]*LifecycleEvent, len(items))
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		for i, item := range items {
			a, ev := item.Assignment, item.Event
			if _, err := getDeletedChat(ctx, tx, tenantID, a.ConnectionID, a.DeviceID, a.ChatJID); err == nil {
				return ErrChatDeleted
			} else if !errors.Is(err, ErrNotFound) {
				return err
			}
			if err := casChatAssignmentTx(ctx, tx, tenantID, item.Expected, a); err != nil {
				return err
			}
			saved[i] = a
			if ev != nil {
				ev.TenantID = tenantID
				ev.ConnectionID = a.ConnectionID
				ev.DeviceID = a.DeviceID
				ev.ChatJID = a.ChatJID
				id, err := insertLifecycleEventTx(ctx, tx, ev)
				if err != nil {
					return err
				}
				ev.ID = id
				events[i] = ev
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return saved, events, nil
}

// SaveAssignmentEventCASWithRating is SaveAssignmentEventCAS plus the
// close-rating side effect in the SAME transaction (Instinct #147):
// rating != nil queues it for the inserted event (expiring any live
// rating first, QueueCloseRating semantics); expireRatings expires
// the chat's live ratings (reopen). A rating write failure rolls
// the transition back, and a CAS conflict leaves ratings untouched —
// no closed-without-rating, no ended-rating-on-still-closed.
// Returns ratingQueued: false when the in-tx gate (setting off /
// chat blocked) suppressed the queue.
func (s *Store) SaveAssignmentEventCASWithRating(ctx context.Context, tenantID string, expected AssignmentState, a *ChatAssignment, ev *LifecycleEvent, rating *CloseRating, expireRatings bool) (*ChatAssignment, *LifecycleEvent, bool, error) {
	return s.saveAssignmentEventCAS(ctx, tenantID, expected, a, ev, rating, expireRatings)
}

func (s *Store) saveAssignmentEventCAS(ctx context.Context, tenantID string, expected AssignmentState, a *ChatAssignment, ev *LifecycleEvent, rating *CloseRating, expireRatings bool) (*ChatAssignment, *LifecycleEvent, bool, error) {
	var savedEvent *LifecycleEvent
	ratingQueued := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := getDeletedChat(ctx, tx, tenantID, a.ConnectionID, a.DeviceID, a.ChatJID); err == nil {
			return ErrChatDeleted
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		if err := casChatAssignmentTx(ctx, tx, tenantID, expected, a); err != nil {
			return err
		}
		if ev != nil {
			ev.TenantID = tenantID
			ev.ConnectionID = a.ConnectionID
			ev.DeviceID = a.DeviceID
			ev.ChatJID = a.ChatJID
			id, err := insertLifecycleEventTx(ctx, tx, ev)
			if err != nil {
				return err
			}
			ev.ID = id
			savedEvent = ev
		}
		// In-tx gate (Instinct #206): enable/block read here, not
		// pre-transaction, so a toggle/block racing the close is
		// decided atomically with the transition.
		if rating != nil && rating.GateSettingKey != "" {
			var val string
			err := tx.QueryRowContext(ctx,
				"SELECT value FROM settings WHERE tenant_id = ? AND key = ?",
				tenantID, rating.GateSettingKey).Scan(&val)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			var blocked int
			err = tx.QueryRowContext(ctx, `
SELECT is_blocked FROM chat_device_states
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
				tenantID, a.ConnectionID, a.DeviceID, a.ChatJID).Scan(&blocked)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if val != "true" || blocked == 1 {
				rating = nil
			}
		}
		if expireRatings || rating != nil {
			if _, err := tx.ExecContext(ctx, `
UPDATE chat_close_ratings SET status = 'expired'
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND status IN ('queued', 'sending', 'pending')`,
				tenantID, a.ConnectionID, a.DeviceID, a.ChatJID); err != nil {
				return err
			}
		}
		if rating != nil {
			if savedEvent == nil {
				return errors.New("lite store: rating queue needs a lifecycle event")
			}
			rating.ClosedEventID = savedEvent.ID
			ratingQueued = true
			if _, err := tx.ExecContext(ctx, `
INSERT INTO chat_close_ratings
  (closed_event_id, tenant_id, connection_id, device_id, chat_jid,
   rated_user_id, rated_user_name, closed_by_user_id,
   status, expires_at, next_retry_at, retry_count)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'queued', ?, 0, 0)`,
				rating.ClosedEventID, tenantID, rating.ConnectionID, rating.DeviceID, rating.ChatJID,
				nullableID(rating.RatedUserID), rating.RatedUserName, nullableID(rating.ClosedByUserID),
				rating.ExpiresAtMs); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, false, err
	}
	saved, err := s.GetChatAssignment(ctx, tenantID, a.ConnectionID, a.DeviceID, a.ChatJID)
	if err != nil {
		return nil, nil, false, err
	}
	return saved, savedEvent, ratingQueued, nil
}

func nullableTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Unix()
}

func nullableID(id *int64) any {
	if id == nil {
		return nil
	}
	return *id
}

// casChatAssignmentTx is the SQL compare-and-swap behind
// SaveAssignmentEventCAS (see its doc). assigned_user_id IS ? matches
// both NULL and a concrete id in SQLite, so one predicate covers the
// unassigned and assigned expectations.
func casChatAssignmentTx(ctx context.Context, tx *sql.Tx, tenantID string, expected AssignmentState, a *ChatAssignment) error {
	var res sql.Result
	var err error
	if !expected.Exists {
		res, err = tx.ExecContext(ctx, `
INSERT INTO chat_assignments
  (tenant_id, connection_id, device_id, chat_jid, status,
   assigned_user_id, assigned_at, claimed_at,
   closed_by_id, closed_at, close_reason, cached_title,
   last_activity_ms, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, connection_id, device_id, chat_jid) DO NOTHING`,
			tenantID, a.ConnectionID, a.DeviceID, a.ChatJID, a.Status,
			nullableID(a.AssignedUserID), nullableTime(a.AssignedAt), nullableTime(a.ClaimedAt),
			nullableID(a.ClosedByID), nullableTime(a.ClosedAt), a.CloseReason, a.CachedTitle,
			a.LastActivityMs, a.UpdatedAt.Unix())
	} else {
		res, err = tx.ExecContext(ctx, `
UPDATE chat_assignments SET
  status = ?, assigned_user_id = ?, assigned_at = ?, claimed_at = ?,
  closed_by_id = ?, closed_at = ?, close_reason = ?, cached_title = ?,
  last_activity_ms = ?, updated_at = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND status = ? AND assigned_user_id IS ?`,
			a.Status, nullableID(a.AssignedUserID), nullableTime(a.AssignedAt), nullableTime(a.ClaimedAt),
			nullableID(a.ClosedByID), nullableTime(a.ClosedAt), a.CloseReason, a.CachedTitle,
			a.LastActivityMs, a.UpdatedAt.Unix(),
			tenantID, a.ConnectionID, a.DeviceID, a.ChatJID,
			expected.Status, nullableID(expected.AssignedUserID))
	}
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrAssignmentConflict
	}
	return nil
}

// LifecycleEvent is one chat_lifecycle_events row (Lite
// ChatLifecycleEvent). EventType covers Lite's eight transitions
// plus the P2-11 system lines (note_added, schedule_created, ...).
type LifecycleEvent struct {
	ID           int64     `json:"id"`
	TenantID     string    `json:"tenant_id"`
	ConnectionID string    `json:"connection_id"`
	DeviceID     string    `json:"device_id"`
	ChatJID      string    `json:"chat_jid"`
	EventType    string    `json:"event_type"`
	ActorUserID  *int64    `json:"actor_user_id"`
	ActorName    string    `json:"actor_name"`
	TargetUserID *int64    `json:"target_user_id"`
	TargetName   string    `json:"target_name"`
	Note         string    `json:"note"`
	CreatedAt    time.Time `json:"created_at"`
	CreatedAtMs  int64     `json:"created_at_ms"`
}

const lifecycleEventColumns = `
  id, connection_id, device_id, chat_jid, event_type,
  actor_user_id, actor_name, target_user_id, target_name,
  note, created_at, created_at_ms`

func scanLifecycleEvent(row interface{ Scan(...any) error }) (*LifecycleEvent, error) {
	var ev LifecycleEvent
	var actorID, targetID sql.NullInt64
	var createdAt int64
	err := row.Scan(
		&ev.ID, &ev.ConnectionID, &ev.DeviceID, &ev.ChatJID, &ev.EventType,
		&actorID, &ev.ActorName, &targetID, &ev.TargetName,
		&ev.Note, &createdAt, &ev.CreatedAtMs,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if actorID.Valid {
		ev.ActorUserID = &actorID.Int64
	}
	if targetID.Valid {
		ev.TargetUserID = &targetID.Int64
	}
	ev.CreatedAt = time.Unix(createdAt, 0).UTC()
	return &ev, nil
}

// execer is the *sql.DB / *sql.Tx surface the lifecycle writers
// need (both satisfy it).
type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertLifecycleEventTx(ctx context.Context, ex execer, ev *LifecycleEvent) (int64, error) {
	res, err := ex.ExecContext(ctx, `
INSERT INTO chat_lifecycle_events
  (tenant_id, connection_id, device_id, chat_jid, event_type,
   actor_user_id, actor_name, target_user_id, target_name,
   note, created_at, created_at_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.TenantID, ev.ConnectionID, ev.DeviceID, ev.ChatJID, ev.EventType,
		nullableID(ev.ActorUserID), ev.ActorName, nullableID(ev.TargetUserID), ev.TargetName,
		ev.Note, ev.CreatedAt.Unix(), ev.CreatedAtMs)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// RecordChatActionEvent inserts one system-line event (Lite P2-11
// recordChatActionEvent: note_added, schedule_created, ...). Unlike
// SaveAssignmentEventCAS it does not touch the assignment row.
func (s *Store) RecordChatActionEvent(ctx context.Context, tenantID string, ev *LifecycleEvent) (*LifecycleEvent, error) {
	ev.TenantID = tenantID
	id, err := insertLifecycleEventTx(ctx, s.db, ev)
	if err != nil {
		return nil, err
	}
	return s.getLifecycleEventByID(ctx, tenantID, id)
}

func (s *Store) getLifecycleEventByID(ctx context.Context, tenantID string, id int64) (*LifecycleEvent, error) {
	ev, err := scanLifecycleEvent(s.db.QueryRowContext(ctx, `
SELECT `+lifecycleEventColumns+`
FROM chat_lifecycle_events WHERE tenant_id = ? AND id = ?`, tenantID, id))
	if err != nil {
		return nil, err
	}
	ev.TenantID = tenantID
	return ev, nil
}

// ListLifecycleEvents returns one chat's events, oldest first
// (Lite listChatLifecycleEventRows, limit 100 default).
func (s *Store) ListLifecycleEvents(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, limit int) ([]*LifecycleEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT `+lifecycleEventColumns+`
FROM chat_lifecycle_events
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
ORDER BY id ASC LIMIT ?`, tenantID, connectionID, deviceID, chatJID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*LifecycleEvent{}
	for rows.Next() {
		ev, err := scanLifecycleEvent(rows)
		if err != nil {
			return nil, err
		}
		ev.TenantID = tenantID
		out = append(out, ev)
	}
	return out, rows.Err()
}

// --- Conversation notes (Lite server/db/chat-notes.ts) ---

// ConversationNote is one conversation_notes row.
type ConversationNote struct {
	ID            int64     `json:"id"`
	ConnectionID  string    `json:"connection_id"`
	DeviceID      string    `json:"device_id"`
	ChatJID       string    `json:"chat_jid"`
	CreatedByID   int64     `json:"created_by_id"`
	CreatedByName string    `json:"created_by_name"`
	Content       string    `json:"content"`
	IsPinned      bool      `json:"is_pinned"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

const conversationNoteColumns = `
  id, connection_id, device_id, chat_jid, created_by_id, created_by_name,
  content, is_pinned, created_at, updated_at`

func scanConversationNote(row interface{ Scan(...any) error }) (*ConversationNote, error) {
	var n ConversationNote
	var pinned int
	var createdAt, updatedAt int64
	err := row.Scan(
		&n.ID, &n.ConnectionID, &n.DeviceID, &n.ChatJID,
		&n.CreatedByID, &n.CreatedByName, &n.Content, &pinned,
		&createdAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	n.IsPinned = pinned == 1
	n.CreatedAt = time.Unix(createdAt, 0).UTC()
	n.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return &n, nil
}

// ListConversationNotes returns one chat's notes, pinned first then
// newest (Lite listConversationNotes).
func (s *Store) ListConversationNotes(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) ([]*ConversationNote, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT `+conversationNoteColumns+`
FROM conversation_notes
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
ORDER BY is_pinned DESC, updated_at DESC, id DESC`,
		tenantID, connectionID, deviceID, chatJID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*ConversationNote{}
	for rows.Next() {
		n, err := scanConversationNote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// GetConversationNote returns one note, or ErrNotFound (also when it
// belongs to another tenant).
func (s *Store) GetConversationNote(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, noteID int64) (*ConversationNote, error) {
	return scanConversationNote(s.db.QueryRowContext(ctx, `
SELECT `+conversationNoteColumns+`
FROM conversation_notes
WHERE tenant_id = ? AND id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
		tenantID, noteID, connectionID, deviceID, chatJID))
}

// CreateConversationNote inserts a note (Lite createConversationNote).
func (s *Store) CreateConversationNote(ctx context.Context, tenantID string, n *ConversationNote) (*ConversationNote, error) {
	now := time.Now().UTC().Unix()
	res, err := s.db.ExecContext(ctx, `
INSERT INTO conversation_notes
  (tenant_id, connection_id, device_id, chat_jid, created_by_id, created_by_name,
   content, is_pinned, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		tenantID, n.ConnectionID, n.DeviceID, n.ChatJID,
		n.CreatedByID, n.CreatedByName, n.Content, boolToInt(n.IsPinned), now, now)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return s.GetConversationNote(ctx, tenantID, n.ConnectionID, n.DeviceID, n.ChatJID, id)
}

// NoteEditHistoryEntry is one note_edit_history row (Lite P2-7).
type NoteEditHistoryEntry struct {
	ID              int64     `json:"id"`
	NoteID          int64     `json:"note_id"`
	ConnectionID    string    `json:"connection_id"`
	DeviceID        string    `json:"device_id"`
	ChatJID         string    `json:"chat_jid"`
	EditedByID      int64     `json:"edited_by_id"`
	EditedByName    string    `json:"edited_by_name"`
	PreviousContent string    `json:"previous_content"`
	NewContent      string    `json:"new_content"`
	EditedAt        time.Time `json:"edited_at"`
}

const noteEditHistoryColumns = `
  id, note_id, connection_id, device_id, chat_jid,
  edited_by_id, edited_by_name, previous_content, new_content, edited_at`

func scanNoteEditHistory(row interface{ Scan(...any) error }) (*NoteEditHistoryEntry, error) {
	var h NoteEditHistoryEntry
	var editedAt int64
	err := row.Scan(
		&h.ID, &h.NoteID, &h.ConnectionID, &h.DeviceID, &h.ChatJID,
		&h.EditedByID, &h.EditedByName, &h.PreviousContent, &h.NewContent, &editedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	h.EditedAt = time.Unix(editedAt, 0).UTC()
	return &h, nil
}

// ListNoteEditHistory returns one note's edit history, newest first.
// Only genuine content edits are recorded (see
// UpdateConversationNote).
func (s *Store) ListNoteEditHistory(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, noteID int64) ([]*NoteEditHistoryEntry, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT `+noteEditHistoryColumns+`
FROM note_edit_history
WHERE tenant_id = ? AND note_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
ORDER BY edited_at DESC, id DESC`,
		tenantID, noteID, connectionID, deviceID, chatJID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []*NoteEditHistoryEntry{}
	for rows.Next() {
		h, err := scanNoteEditHistory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// UpdateConversationNote applies a partial patch in one transaction
// with the history row (Lite updateConversationNote, P2-7): only a
// real content change writes history; a pin-only toggle or an edit
// to identical text records nothing. updated_at moves only on a
// content change. Returns ErrNotFound for an unknown note.
//
// NOTE: every read inside the transaction uses the tx, never s.db —
// the store opens with MaxOpenConns(1), so a pool query inside the
// tx would deadlock waiting for the tx's connection.
func (s *Store) UpdateConversationNote(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, noteID int64, content *string, pinned *bool, editorID int64, editorName string) (*ConversationNote, error) {
	var updated *ConversationNote
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		current, err := scanConversationNote(tx.QueryRowContext(ctx, `
SELECT `+conversationNoteColumns+`
FROM conversation_notes
WHERE tenant_id = ? AND id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			tenantID, noteID, connectionID, deviceID, chatJID))
		if err != nil {
			return err
		}
		nextContent := current.Content
		if content != nil {
			nextContent = *content
		}
		nextPinned := current.IsPinned
		if pinned != nil {
			nextPinned = *pinned
		}
		contentChanged := content != nil && *content != current.Content
		nextUpdatedAt := current.UpdatedAt.Unix()
		if contentChanged {
			nextUpdatedAt = time.Now().UTC().Unix()
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE conversation_notes
SET content = ?, is_pinned = ?, updated_at = ?
WHERE tenant_id = ? AND id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			nextContent, boolToInt(nextPinned), nextUpdatedAt,
			tenantID, noteID, connectionID, deviceID, chatJID); err != nil {
			return err
		}
		if contentChanged {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO note_edit_history
  (tenant_id, note_id, connection_id, device_id, chat_jid,
   edited_by_id, edited_by_name, previous_content, new_content, edited_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				tenantID, noteID, connectionID, deviceID, chatJID,
				editorID, editorName, current.Content, *content, nextUpdatedAt); err != nil {
				return err
			}
		}
		updated = &ConversationNote{
			ID: current.ID, ConnectionID: current.ConnectionID,
			DeviceID: current.DeviceID, ChatJID: current.ChatJID,
			CreatedByID: current.CreatedByID, CreatedByName: current.CreatedByName,
			Content: nextContent, IsPinned: nextPinned,
			CreatedAt: current.CreatedAt,
			UpdatedAt: time.Unix(nextUpdatedAt, 0).UTC(),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// DeleteConversationNote deletes a note and its edit history in one
// transaction (Lite deleteConversationNote). Returns false when the
// note did not exist.
func (s *Store) DeleteConversationNote(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, noteID int64) (bool, error) {
	deleted := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
DELETE FROM note_edit_history
WHERE tenant_id = ? AND note_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			tenantID, noteID, connectionID, deviceID, chatJID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
DELETE FROM conversation_notes
WHERE tenant_id = ? AND id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			tenantID, noteID, connectionID, deviceID, chatJID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		deleted = n > 0
		return nil
	})
	return deleted, err
}

// --- Chat device states (Lite server/db/chat-device-states.ts) ---

// ChatDeviceState is one chat_device_states row. ArchivedOverride
// is nil when no override was ever set (Lite: NULL default).
type ChatDeviceState struct {
	ConnectionID     string    `json:"connection_id"`
	DeviceID         string    `json:"device_id"`
	ChatJID          string    `json:"chat_jid"`
	IsPinned         bool      `json:"is_pinned"`
	PinnedAtMs       int64     `json:"pinned_at_ms"`
	ArchivedOverride *bool     `json:"archived_override"`
	IsBlocked        bool      `json:"is_blocked"`
	BlockedAtMs      int64     `json:"blocked_at_ms"`
	ClearedBeforeMs  int64     `json:"cleared_before_ms"`
	DeletedBeforeMs  int64     `json:"deleted_before_ms"`
	UpdatedAt        time.Time `json:"updated_at"`
}

const chatDeviceStateColumns = `
  connection_id, device_id, chat_jid, is_pinned, pinned_at_ms,
  archived_override, is_blocked, blocked_at_ms,
  cleared_before_ms, deleted_before_ms, updated_at`

func scanChatDeviceState(row interface{ Scan(...any) error }) (*ChatDeviceState, error) {
	var st ChatDeviceState
	var pinned, blocked int
	var archived sql.NullInt64
	var updatedAt int64
	err := row.Scan(
		&st.ConnectionID, &st.DeviceID, &st.ChatJID, &pinned, &st.PinnedAtMs,
		&archived, &blocked, &st.BlockedAtMs,
		&st.ClearedBeforeMs, &st.DeletedBeforeMs, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	st.IsPinned = pinned == 1
	st.IsBlocked = blocked == 1
	if archived.Valid {
		b := archived.Int64 == 1
		st.ArchivedOverride = &b
	}
	st.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return &st, nil
}

// GetChatDeviceState returns one chat's device state, or
// ErrNotFound when no state row exists yet.
func (s *Store) GetChatDeviceState(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) (*ChatDeviceState, error) {
	chatJID = CanonicalCachedJID(chatJID)
	st, err := scanChatDeviceState(s.db.QueryRowContext(ctx, `
SELECT `+chatDeviceStateColumns+`
FROM chat_device_states
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
		tenantID, connectionID, deviceID, chatJID))
	if err == nil {
		return st, nil
	}
	if err != ErrNotFound {
		return nil, err
	}
	// Legacy variant-stored row (round 13): canonical-match scan.
	rows, qerr := s.db.QueryContext(ctx, `
SELECT `+chatDeviceStateColumns+`
FROM chat_device_states
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, connectionID, deviceID)
	if qerr != nil {
		return nil, qerr
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		row, serr := scanChatDeviceState(rows)
		if serr != nil {
			return nil, serr
		}
		if CanonicalCachedJID(row.ChatJID) == chatJID {
			row.ChatJID = chatJID
			return row, nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return nil, ErrNotFound
}

// ListChatDeviceStates returns every chat_device_states row for one
// device, keyed by chat JID — the chat list's batched pin/block
// enrichment (S5; Lite getChatDeviceStatesMap). A chat with no row is
// absent from the map (not pinned, not blocked).
func (s *Store) ListChatDeviceStates(ctx context.Context, tenantID, connectionID, deviceID string) (map[string]ChatDeviceState, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT `+chatDeviceStateColumns+`
FROM chat_device_states
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]ChatDeviceState{}
	for rows.Next() {
		st, err := scanChatDeviceState(rows)
		if err != nil {
			return nil, err
		}
		out[st.ChatJID] = *st
	}
	return out, rows.Err()
}

// SetChatPinState upserts the pin (Lite setChatPinState): unpinning
// zeroes pinned_at_ms.
func (s *Store) SetChatPinState(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, pinned bool, nowMs int64) (*ChatDeviceState, error) {
	chatJID = CanonicalCachedJID(chatJID)
	pinnedAt := int64(0)
	if pinned {
		pinnedAt = nowMs
	}
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO chat_device_states (tenant_id, connection_id, device_id, chat_jid, is_pinned, pinned_at_ms, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, connection_id, device_id, chat_jid) DO UPDATE SET
  is_pinned = excluded.is_pinned,
  pinned_at_ms = CASE WHEN excluded.is_pinned = 1 THEN excluded.pinned_at_ms ELSE 0 END,
  updated_at = excluded.updated_at`,
		tenantID, connectionID, deviceID, chatJID, boolToInt(pinned), pinnedAt, nowMs/1000); err != nil {
		return nil, err
	}
	return s.GetChatDeviceState(ctx, tenantID, connectionID, deviceID, chatJID)
}

// SetChatArchiveOverride upserts the archive override (Lite
// setChatArchiveOverride).
func (s *Store) SetChatArchiveOverride(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, archived bool, nowMs int64) (*ChatDeviceState, error) {
	chatJID = CanonicalCachedJID(chatJID)
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO chat_device_states (tenant_id, connection_id, device_id, chat_jid, archived_override, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, connection_id, device_id, chat_jid) DO UPDATE SET
  archived_override = excluded.archived_override,
  updated_at = excluded.updated_at`,
		tenantID, connectionID, deviceID, chatJID, boolToInt(archived), nowMs/1000); err != nil {
		return nil, err
	}
	return s.GetChatDeviceState(ctx, tenantID, connectionID, deviceID, chatJID)
}

// SetChatBlockedState upserts the block (Lite setChatBlockedState):
// unblocking zeroes blocked_at_ms.
func (s *Store) SetChatBlockedState(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, blocked bool, nowMs int64) (*ChatDeviceState, error) {
	chatJID = CanonicalCachedJID(chatJID)
	blockedAt := int64(0)
	if blocked {
		blockedAt = nowMs
	}
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO chat_device_states (tenant_id, connection_id, device_id, chat_jid, is_blocked, blocked_at_ms, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, connection_id, device_id, chat_jid) DO UPDATE SET
  is_blocked = excluded.is_blocked,
  blocked_at_ms = CASE WHEN excluded.is_blocked = 1 THEN excluded.blocked_at_ms ELSE 0 END,
  updated_at = excluded.updated_at`,
		tenantID, connectionID, deviceID, chatJID, boolToInt(blocked), blockedAt, nowMs/1000); err != nil {
		return nil, err
	}
	return s.GetChatDeviceState(ctx, tenantID, connectionID, deviceID, chatJID)
}

// IsChatBlocked reports the exact-scope block (Lite isChatBlocked:
// a block on one connection never blocks the same chat on another).
func (s *Store) IsChatBlocked(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) (bool, error) {
	chatJID = CanonicalCachedJID(chatJID)
	// Canonical-match stored rows (round 13): a block stored in
	// variant form binds exactly like a canonical row.
	rows, err := s.db.QueryContext(ctx, `
SELECT chat_jid, is_blocked FROM chat_device_states
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var jid string
		var blocked int
		if err := rows.Scan(&jid, &blocked); err != nil {
			return false, err
		}
		if CanonicalCachedJID(jid) == chatJID && blocked == 1 {
			return true, nil
		}
	}
	return false, rows.Err()
}

// ClearChatData clears one chat's Lite-side history (Lite
// clearChatHistoryInDb): stamps cleared_before_ms (MAX, never
// backwards), deletes cached messages + reactions, resets manual
// unread and the sync-state has_messages flag. Returns the stamp
// and the number of cached messages deleted. GOWA chat storage is
// untouched — Lite's clear only ever touched its own cache.
func (s *Store) ClearChatData(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, nowMs int64) (clearedBeforeMs int64, deletedMessages int, err error) {
	chatJID = CanonicalCachedJID(chatJID)
	defer BeginBlastSuppressionWrite()() // round 10: cached-row deletion can drop an identity pair
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO chat_device_states (tenant_id, connection_id, device_id, chat_jid, cleared_before_ms, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, connection_id, device_id, chat_jid) DO UPDATE SET
  cleared_before_ms = MAX(chat_device_states.cleared_before_ms, excluded.cleared_before_ms),
  updated_at = excluded.updated_at`,
			tenantID, connectionID, deviceID, chatJID, nowMs, nowMs/1000); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
DELETE FROM cached_messages
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			tenantID, connectionID, deviceID, chatJID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		deletedMessages = int(n)
		if _, err := tx.ExecContext(ctx, `
DELETE FROM message_reaction_changes
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			tenantID, connectionID, deviceID, chatJID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE user_chat_read_states SET manual_unread = 0, updated_at = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			nowMs/1000, tenantID, connectionID, deviceID, chatJID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE chat_sync_state SET has_messages = 0, updated_at = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			nowMs/1000, tenantID, connectionID, deviceID, chatJID); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return nowMs, deletedMessages, nil
}

// --- Deleted chats (Lite server/db/chat-device-states.ts) ---

// DeletedChat is one deleted_chats tombstone row.
type DeletedChat struct {
	ConnectionID    string    `json:"connection_id"`
	DeviceID        string    `json:"device_id"`
	ChatJID         string    `json:"chat_jid"`
	DeletedAtMs     int64     `json:"deleted_at_ms"`
	DeletedByUserID *int64    `json:"deleted_by_user_id"`
	DeletedByName   string    `json:"deleted_by_name"`
	CreatedAt       time.Time `json:"created_at"`
}

// GetDeletedChat returns the tombstone for a chat, or ErrNotFound
// when the chat was never deleted (or belongs to another tenant).
func (s *Store) GetDeletedChat(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) (*DeletedChat, error) {
	return getDeletedChat(ctx, s.db, tenantID, connectionID, deviceID, chatJID)
}

// rowQuerier is the *sql.DB / *sql.Tx surface getDeletedChat needs
// (both satisfy it), so the tombstone check can run inside the
// claim+persist transaction (L-03) or standalone.
type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func getDeletedChat(ctx context.Context, q rowQuerier, tenantID, connectionID, deviceID, chatJID string) (*DeletedChat, error) {
	chatJID = CanonicalCachedJID(chatJID)
	var d DeletedChat
	var byID sql.NullInt64
	var createdAt int64
	err := q.QueryRowContext(ctx, `
SELECT connection_id, device_id, chat_jid, deleted_at_ms, deleted_by_user_id, deleted_by_name, created_at
FROM deleted_chats
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
		tenantID, connectionID, deviceID, chatJID).Scan(
		&d.ConnectionID, &d.DeviceID, &d.ChatJID, &d.DeletedAtMs, &byID, &d.DeletedByName, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if byID.Valid {
		d.DeletedByUserID = &byID.Int64
	}
	d.CreatedAt = time.Unix(createdAt, 0).UTC()
	return &d, nil
}

// DeleteChatData deletes everything one chat owns Lite-side and
// writes the tombstone, in one transaction (Lite deleteChatInDb):
// cached messages, reactions, assignments, lifecycle events, sync
// state, read states, preferences, list items, notes + history,
// close ratings, plus the device-state reset (pin off, archive
// override cleared, cleared/deleted stamps MAXed). A second delete
// re-stamps the tombstone. Schedule ownership rows are KEPT (Lite
// keeps them; managing such a schedule 404s CHAT_DELETED instead).
// GOWA chat storage is untouched.
func (s *Store) DeleteChatData(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, deletedByID *int64, deletedByName string, nowMs int64) (int64, error) {
	chatJID = CanonicalCachedJID(chatJID)
	defer BeginBlastSuppressionWrite()() // round 10: cached-row deletion can drop an identity pair
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO chat_device_states (
  tenant_id, connection_id, device_id, chat_jid, is_pinned, pinned_at_ms, archived_override,
  cleared_before_ms, deleted_before_ms, updated_at
)
VALUES (?, ?, ?, ?, 0, 0, NULL, ?, ?, ?)
ON CONFLICT(tenant_id, connection_id, device_id, chat_jid) DO UPDATE SET
  is_pinned = 0,
  pinned_at_ms = 0,
  archived_override = NULL,
  cleared_before_ms = MAX(chat_device_states.cleared_before_ms, excluded.cleared_before_ms),
  deleted_before_ms = MAX(chat_device_states.deleted_before_ms, excluded.deleted_before_ms),
  updated_at = excluded.updated_at`,
			tenantID, connectionID, deviceID, chatJID, nowMs, nowMs, nowMs/1000); err != nil {
			return err
		}
		deletes := []string{
			`DELETE FROM cached_messages WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			`DELETE FROM message_reaction_changes WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			`DELETE FROM chat_assignments WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			`DELETE FROM chat_lifecycle_events WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			`DELETE FROM chat_sync_state WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			`DELETE FROM user_chat_read_states WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			`DELETE FROM user_chat_preferences WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			`DELETE FROM chat_list_items WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			`DELETE FROM note_edit_history WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			`DELETE FROM conversation_notes WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			`DELETE FROM chat_close_ratings WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
		}
		for _, q := range deletes {
			if _, err := tx.ExecContext(ctx, q, tenantID, connectionID, deviceID, chatJID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO deleted_chats
  (tenant_id, connection_id, device_id, chat_jid, deleted_at_ms, deleted_by_user_id, deleted_by_name, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, connection_id, device_id, chat_jid) DO UPDATE SET
  deleted_at_ms = excluded.deleted_at_ms,
  deleted_by_user_id = excluded.deleted_by_user_id,
  deleted_by_name = excluded.deleted_by_name,
  created_at = excluded.created_at`,
			tenantID, connectionID, deviceID, chatJID, nowMs, nullableID(deletedByID), deletedByName, nowMs/1000); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return nowMs, nil
}

// --- Close ratings (Lite server/db/close-rating-repo.ts) ---

// CloseRating is one chat_close_ratings row. Status is one of
// queued/sending/pending/rated/expired/failed (Lite CHECK).
type CloseRating struct {
	ClosedEventID   int64      `json:"closed_event_id"`
	ConnectionID    string     `json:"connection_id"`
	DeviceID        string     `json:"device_id"`
	ChatJID         string     `json:"chat_jid"`
	RatedUserID     *int64     `json:"rated_user_id"`
	RatedUserName   string     `json:"rated_user_name"`
	ClosedByUserID  *int64     `json:"closed_by_user_id"`
	Status          string     `json:"status"`
	ExpiresAtMs     int64      `json:"expires_at_ms"`
	NextRetryAtMs   int64      `json:"next_retry_at_ms"`
	RetryCount      int        `json:"retry_count"`
	SentAtMs        *int64     `json:"sent_at_ms"`
	PromptMessageID *string    `json:"prompt_message_id"`
	ReplyMessageID  *string    `json:"reply_message_id"`
	Score           *int       `json:"score"`
	RatedAt         *time.Time `json:"rated_at"`
	// GateSettingKey, when set, makes the queue decision inside
	// the transition transaction: the rating queues only if this
	// setting is "true" and the chat is not blocked, both read in
	// the same tx (Instinct #206 caveat). Transient, not persisted.
	GateSettingKey string `json:"-"`
}

// QueueCloseRating expires any live rating for the chat, then
// inserts the queued row for this close (Lite queueChatCloseRating
// + insertQueuedRating). The caller passes the already-computed
// expiry (now + 48h, Lite RATING_WINDOW_MS).
func (s *Store) QueueCloseRating(ctx context.Context, tenantID string, r *CloseRating) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
UPDATE chat_close_ratings SET status = 'expired'
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND status IN ('queued', 'sending', 'pending')`,
			tenantID, r.ConnectionID, r.DeviceID, r.ChatJID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO chat_close_ratings
  (closed_event_id, tenant_id, connection_id, device_id, chat_jid,
   rated_user_id, rated_user_name, closed_by_user_id,
   status, expires_at, next_retry_at, retry_count)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'queued', ?, 0, 0)`,
			r.ClosedEventID, tenantID, r.ConnectionID, r.DeviceID, r.ChatJID,
			nullableID(r.RatedUserID), r.RatedUserName, nullableID(r.ClosedByUserID),
			r.ExpiresAtMs)
		return err
	})
}

// ExpireCloseRatings expires every live rating for a chat (Lite
// expireChatCloseRatings — called on reopen).
func (s *Store) ExpireCloseRatings(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE chat_close_ratings SET status = 'expired'
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND status IN ('queued', 'sending', 'pending')`,
		tenantID, connectionID, deviceID, chatJID)
	return err
}

// RecordCloseRating records a customer's 1–5 reply against the
// chat's live rating row (Lite recordPendingRating, minus the
// prompt-send guards: sent_at/quote belong to the prompt-send step,
// deferred to PR15 with the settings it needs).
//
// Guards kept: the row must be live (queued/pending) and unexpired,
// and the chat must still be closed. Returns ("recorded", nil) on
// the first rating, ("duplicate", nil) when this close already has
// a rated row (or the same reply id), and ("none", nil) when there
// is no live row and no prior rating (expired, reopened, never
// queued). A second rating for the same close never creates a
// second row — the one-rating-per-close idempotency.
func (s *Store) RecordCloseRating(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, score int, replyMessageID string, now time.Time) (string, error) {
	nowMs := now.UnixMilli()
	res, err := s.db.ExecContext(ctx, `
UPDATE chat_close_ratings
SET status = 'rated', score = ?, reply_message_id = ?, rated_at = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND status IN ('queued', 'pending') AND expires_at > ?
  AND EXISTS (
    SELECT 1 FROM chat_assignments a
    WHERE a.tenant_id = chat_close_ratings.tenant_id
      AND a.connection_id = chat_close_ratings.connection_id
      AND a.device_id = chat_close_ratings.device_id
      AND a.chat_jid = chat_close_ratings.chat_jid AND a.status = 'closed'
  )`,
		score, replyMessageID, now.Unix(),
		tenantID, connectionID, deviceID, chatJID, nowMs)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n > 0 {
		return "recorded", nil
	}
	// No live row matched: a rated row for this chat means this
	// close was already rated (duplicate); otherwise nothing to
	// record.
	var rated int
	if err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM chat_close_ratings
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND status = 'rated'`,
		tenantID, connectionID, deviceID, chatJID).Scan(&rated); err != nil {
		return "", err
	}
	if rated > 0 {
		return "duplicate", nil
	}
	return "none", nil
}

// UserRatingSummary is one row of the all-users ratings list
// (Lite listUsersCloseRatingSummaries).
type UserRatingSummary struct {
	UserID      int64
	DisplayName string
	Count       int
	Average     float64
}

// ListUsersRatingSummaries returns one row per rated user of the
// tenant (Lite listUsersCloseRatingSummaries), most ratings first.
func (s *Store) ListUsersRatingSummaries(ctx context.Context, tenantID string) ([]UserRatingSummary, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT r.rated_user_id,
       COALESCE(u.display_name, NULLIF(r.rated_user_name, ''), '') AS user_name,
       COUNT(r.score) AS count, AVG(r.score) AS average
FROM chat_close_ratings r
LEFT JOIN users u ON u.id = r.rated_user_id
WHERE r.tenant_id = ? AND r.status = 'rated' AND r.rated_user_id IS NOT NULL
GROUP BY r.rated_user_id, user_name
ORDER BY count DESC, average DESC`,
		tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []UserRatingSummary{}
	for rows.Next() {
		var row UserRatingSummary
		var avg sql.NullFloat64
		if err := rows.Scan(&row.UserID, &row.DisplayName, &row.Count, &avg); err != nil {
			return nil, err
		}
		if avg.Valid {
			row.Average = avg.Float64
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// UserRatingData is the per-user ratings report (Lite
// getUserRatingRows + getUserCloseRatings): summary, recent rated
// rows (20), and per-device counts.
type UserRatingData struct {
	UserID      int64                 `json:"user_id"`
	DisplayName string                `json:"display_name"`
	Count       int                   `json:"count"`
	Average     float64               `json:"average"`
	ByAccount   []UserRatingByAccount `json:"by_account"`
	Recent      []UserRatingRecent    `json:"recent"`
}

// UserRatingByAccount is one device's slice of a user's ratings.
type UserRatingByAccount struct {
	DeviceID string  `json:"device_id"`
	Count    int     `json:"count"`
	Average  float64 `json:"average"`
}

// UserRatingRecent is one rated close, newest first.
type UserRatingRecent struct {
	ID       int64     `json:"id"` // closed_event_id
	Score    int       `json:"score"`
	RatedAt  time.Time `json:"rated_at"`
	DeviceID string    `json:"device_id"`
	ChatJID  string    `json:"chat_jid"`
}

// GetUserRatingData returns one user's ratings (Lite
// getUserRatingRows). The caller checks the user belongs to the
// tenant first (GetUserByIDScoped) — a cross-tenant user is
// ErrNotFound there, never an empty report here.
func (s *Store) GetUserRatingData(ctx context.Context, tenantID string, userID int64) (*UserRatingData, error) {
	user, err := s.GetUserByIDScoped(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	out := &UserRatingData{UserID: user.ID, DisplayName: user.DisplayName}
	var avg sql.NullFloat64
	if err := s.db.QueryRowContext(ctx, `
SELECT COUNT(score), AVG(score) FROM chat_close_ratings
WHERE tenant_id = ? AND rated_user_id = ? AND status = 'rated'`,
		tenantID, userID).Scan(&out.Count, &avg); err != nil {
		return nil, err
	}
	if avg.Valid {
		out.Average = avg.Float64
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT closed_event_id, score, rated_at, device_id, chat_jid
FROM chat_close_ratings
WHERE tenant_id = ? AND rated_user_id = ? AND status = 'rated'
ORDER BY rated_at DESC, closed_event_id DESC LIMIT 20`,
		tenantID, userID)
	if err != nil {
		return nil, err
	}
	out.Recent = []UserRatingRecent{}
	for rows.Next() {
		var r UserRatingRecent
		var ratedAt sql.NullInt64
		if err := rows.Scan(&r.ID, &r.Score, &ratedAt, &r.DeviceID, &r.ChatJID); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if ratedAt.Valid {
			r.RatedAt = time.Unix(ratedAt.Int64, 0).UTC()
		}
		out.Recent = append(out.Recent, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	byRows, err := s.db.QueryContext(ctx, `
SELECT device_id, COUNT(score) AS count, AVG(score) AS average
FROM chat_close_ratings
WHERE tenant_id = ? AND rated_user_id = ? AND status = 'rated'
GROUP BY device_id ORDER BY count DESC, average DESC`,
		tenantID, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = byRows.Close() }()
	out.ByAccount = []UserRatingByAccount{}
	for byRows.Next() {
		var b UserRatingByAccount
		var bAvg sql.NullFloat64
		if err := byRows.Scan(&b.DeviceID, &b.Count, &bAvg); err != nil {
			return nil, err
		}
		if bAvg.Valid {
			b.Average = bAvg.Float64
		}
		out.ByAccount = append(out.ByAccount, b)
	}
	return out, byRows.Err()
}

// --- Analytics counts (Lite server/db/analytics-repo.ts) ---

// lifecyclePairClause is devicePairClause for the lifecycle counts
// (bare pair = device on any connection, grant parity PR-D).
func lifecyclePairClause(pairs []DeviceAccessPair, args *[]any) string {
	return devicePairClause(pairs, args)
}

// CountOpenChats counts status='open' assignments (Lite
// countOpenChats).
func (s *Store) CountOpenChats(ctx context.Context, tenantID string, pairs []DeviceAccessPair) (int, error) {
	args := []any{tenantID}
	q := `SELECT COUNT(*) FROM chat_assignments WHERE tenant_id = ? AND status = 'open'` + lifecyclePairClause(pairs, &args)
	var n int
	if err := s.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// CountWaitingChats counts pending assignments with nobody assigned
// (Lite countWaitingChats).
func (s *Store) CountWaitingChats(ctx context.Context, tenantID string, pairs []DeviceAccessPair) (int, error) {
	args := []any{tenantID}
	q := `SELECT COUNT(*) FROM chat_assignments
WHERE tenant_id = ? AND status = 'pending' AND assigned_user_id IS NULL` + lifecyclePairClause(pairs, &args)
	var n int
	if err := s.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// CountClosedChatsToday counts distinct chats with a 'closed' event
// inside [startMs, endMs) (Lite countClosedChatsToday — closing the
// same chat twice in one day is one chat closed today).
func (s *Store) CountClosedChatsToday(ctx context.Context, tenantID string, pairs []DeviceAccessPair, startMs, endMs int64) (int, error) {
	args := []any{tenantID, startMs, endMs}
	q := `SELECT COUNT(*) FROM (
  SELECT DISTINCT connection_id, device_id, chat_jid FROM chat_lifecycle_events
  WHERE tenant_id = ? AND event_type = 'closed' AND created_at_ms >= ? AND created_at_ms < ?` + lifecyclePairClause(pairs, &args) + `
)`
	var n int
	if err := s.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// AssignedChatCountRow is one row of the per-user open-assignment
// counts (Lite listAssignedChatCountsByUser).
type AssignedChatCountRow struct {
	AssignedUserID int64
	N              int
}

// ListAssignedChatCountsByUser counts open chats per assignee (Lite
// listAssignedChatCountsByUser).
func (s *Store) ListAssignedChatCountsByUser(ctx context.Context, tenantID string, pairs []DeviceAccessPair) ([]AssignedChatCountRow, error) {
	args := []any{tenantID}
	q := `SELECT assigned_user_id, COUNT(*) AS n FROM chat_assignments
WHERE tenant_id = ? AND status = 'open' AND assigned_user_id IS NOT NULL` + lifecyclePairClause(pairs, &args) + `
GROUP BY assigned_user_id`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []AssignedChatCountRow{}
	for rows.Next() {
		var r AssignedChatCountRow
		if err := rows.Scan(&r.AssignedUserID, &r.N); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ClosedChatCountRow is one row of the per-actor close counts (Lite
// listClosedChatCountsByActor).
type ClosedChatCountRow struct {
	ActorUserID int64
	N           int
}

// ListClosedChatCountsByActor counts distinct chats closed per actor
// inside [startMs, endMs) (Lite listClosedChatCountsByActor — the
// overview counts every close including actor-less ones; the
// per-agent table counts only closes with an actor).
func (s *Store) ListClosedChatCountsByActor(ctx context.Context, tenantID string, pairs []DeviceAccessPair, startMs, endMs int64) ([]ClosedChatCountRow, error) {
	args := []any{tenantID, startMs, endMs}
	q := `SELECT actor_user_id, COUNT(*) AS n FROM (
  SELECT DISTINCT connection_id, device_id, chat_jid, actor_user_id FROM chat_lifecycle_events
  WHERE tenant_id = ? AND event_type = 'closed' AND created_at_ms >= ? AND created_at_ms < ?
    AND actor_user_id IS NOT NULL` + lifecyclePairClause(pairs, &args) + `
) GROUP BY actor_user_id`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []ClosedChatCountRow{}
	for rows.Next() {
		var r ClosedChatCountRow
		if err := rows.Scan(&r.ActorUserID, &r.N); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListOpenChatCountsByUser counts open chats per assignee (Lite
// getOpenChatCountsByUser — the assignable-agents sort key). pairs
// scopes the counts to the caller's grant (grant parity PR-D: a
// restricted caller must not learn workload on ungranted accounts);
// empty pairs = unrestricted.
func (s *Store) ListOpenChatCountsByUser(ctx context.Context, tenantID string, pairs []DeviceAccessPair) (map[int64]int, error) {
	args := []any{tenantID}
	rows, err := s.db.QueryContext(ctx, `
SELECT assigned_user_id, COUNT(*) AS n FROM chat_assignments
WHERE tenant_id = ? AND status = 'open' AND assigned_user_id IS NOT NULL`+lifecyclePairClause(pairs, &args)+`
GROUP BY assigned_user_id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// --- Close-rating prompt send (PR15, Lite server/db/close-rating-repo.ts) ---

// ratingRetryDelaysMs is Lite's RATING_RETRY_DELAYS_MS (Task 4.10,
// R13): the delay after failure N+1 is delays[min(N, 3)] — 1m, 5m,
// 15m, 1h, then hourly.
var ratingRetryDelaysMs = []int64{60_000, 5 * 60_000, 15 * 60_000, 60 * 60_000}

// ratingRetryDelayMs returns the backoff after the retryIndex-th
// failure (0-based), capped at the last (hourly) delay.
func ratingRetryDelayMs(retryIndex int) int64 {
	if retryIndex < 0 {
		retryIndex = 0
	}
	if retryIndex >= len(ratingRetryDelaysMs) {
		retryIndex = len(ratingRetryDelaysMs) - 1
	}
	return ratingRetryDelaysMs[retryIndex]
}

// ratingRetryExhausted is Lite's ratingRetryExhausted: true once the
// delays already spent reach the 24h window.
func ratingRetryExhausted(retryCount int) bool {
	var spentMs int64
	for i := 0; i < retryCount; i++ {
		spentMs += ratingRetryDelayMs(i)
	}
	return spentMs >= 24*60*60*1000
}

// GetCloseRatingByEvent returns one tenant's rating row by its
// closed event id, or ErrNotFound.
func (s *Store) GetCloseRatingByEvent(ctx context.Context, tenantID string, closedEventID int64) (*CloseRating, error) {
	var r CloseRating
	var sentAt sql.NullInt64
	var promptID, replyID sql.NullString
	var score sql.NullInt64
	var ratedAt sql.NullInt64
	var ratedID, closedByID sql.NullInt64
	var tenantIDCol string
	err := s.db.QueryRowContext(ctx, `
SELECT closed_event_id, connection_id, device_id, chat_jid,
  rated_user_id, rated_user_name, closed_by_user_id, status,
  expires_at, next_retry_at, retry_count,
  sent_at, prompt_message_id, reply_message_id, score, rated_at,
  tenant_id
FROM chat_close_ratings
WHERE tenant_id = ? AND closed_event_id = ?`,
		tenantID, closedEventID).Scan(
		&r.ClosedEventID, &r.ConnectionID, &r.DeviceID, &r.ChatJID,
		&ratedID, &r.RatedUserName, &closedByID, &r.Status,
		&r.ExpiresAtMs, &r.NextRetryAtMs, &r.RetryCount,
		&sentAt, &promptID, &replyID, &score, &ratedAt, &tenantIDCol)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if ratedID.Valid {
		r.RatedUserID = &ratedID.Int64
	}
	if closedByID.Valid {
		r.ClosedByUserID = &closedByID.Int64
	}
	if sentAt.Valid {
		r.SentAtMs = &sentAt.Int64
	}
	if promptID.Valid {
		r.PromptMessageID = &promptID.String
	}
	if replyID.Valid {
		r.ReplyMessageID = &replyID.String
	}
	if score.Valid {
		v := int(score.Int64)
		r.Score = &v
	}
	if ratedAt.Valid {
		t := time.Unix(ratedAt.Int64, 0).UTC()
		r.RatedAt = &t
	}
	return &r, nil
}

// ratingSendingLeaseMs is how long a claimed ('sending') row may
// sit before the resume tick treats the claim as abandoned (L-16:
// crash/restart or a post-claim error between claim and mark/fail
// otherwise leaves the row 'sending' forever — nothing else ever
// transitions it out). The lease rides in next_retry_at, which has
// no other meaning while 'sending': claim stamps it now+lease,
// MarkRatingPromptSent/FailRatingPrompt overwrite it on the way
// out. Generous vs a gateway send so a slow-but-live send is not
// reclaimed (and re-sent) underneath itself; still far inside the
// 48h rating window.
const ratingSendingLeaseMs = 15 * 60_000

// ClaimQueuedRating claims one queued rating for sending (Lite
// claimQueuedRating): the row moves queued → sending, only when it
// is unexpired, its retry is due, and the chat is still closed.
// The claim stamps the sending lease into next_retry_at (L-16).
// It returns ErrNotFound when there is nothing to claim. SQLite has
// no RETURNING support in the mattn driver path used here, so the
// claim is an UPDATE followed by a read of the claimed row.
func (s *Store) ClaimQueuedRating(ctx context.Context, tenantID string, closedEventID int64, nowMs int64) (*CloseRating, error) {
	res, err := s.db.ExecContext(ctx, `
UPDATE chat_close_ratings SET status = 'sending', next_retry_at = ?
WHERE tenant_id = ? AND closed_event_id = ? AND status = 'queued'
  AND expires_at > ? AND next_retry_at <= ?
  AND EXISTS (
    SELECT 1 FROM chat_assignments a
    WHERE a.tenant_id = chat_close_ratings.tenant_id
      AND a.connection_id = chat_close_ratings.connection_id
      AND a.device_id = chat_close_ratings.device_id
      AND a.chat_jid = chat_close_ratings.chat_jid AND a.status = 'closed'
  )`,
		nowMs+ratingSendingLeaseMs, tenantID, closedEventID, nowMs, nowMs)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrNotFound
	}
	return s.GetCloseRatingByEvent(ctx, tenantID, closedEventID)
}

// MarkRatingPromptSent marks a claimed (sending) row as pending
// with its gateway message id (Lite markRatingPromptSent): the
// rating window restarts at the send, retries reset.
func (s *Store) MarkRatingPromptSent(ctx context.Context, tenantID string, closedEventID int64, messageID string, sentAtMs, expiresAtMs int64) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE chat_close_ratings
SET status = 'pending', prompt_message_id = ?, sent_at = ?, expires_at = ?,
    retry_count = 0, next_retry_at = 0
WHERE tenant_id = ? AND closed_event_id = ? AND status = 'sending'`,
		messageID, sentAtMs, expiresAtMs, tenantID, closedEventID)
	return err
}

// FailRatingPrompt re-queues a claimed (sending) row with backoff
// (Lite failRatingPrompt): retry_count + 1, next_retry_at = now +
// delay; after 24h of retries the row is terminal 'failed'.
// Returns "retried", "failed", or "" when the row was not sending.
func (s *Store) FailRatingPrompt(ctx context.Context, tenantID string, closedEventID int64, nowMs int64) (string, error) {
	row, err := s.GetCloseRatingByEvent(ctx, tenantID, closedEventID)
	if err != nil {
		return "", err
	}
	if row.Status != "sending" {
		return "", nil
	}
	retryCount := row.RetryCount + 1
	if ratingRetryExhausted(retryCount) {
		_, err := s.db.ExecContext(ctx, `
UPDATE chat_close_ratings SET status = 'failed', retry_count = ?, next_retry_at = 0
WHERE tenant_id = ? AND closed_event_id = ? AND status = 'sending'`,
			retryCount, tenantID, closedEventID)
		if err != nil {
			return "", err
		}
		return "failed", nil
	}
	nextRetryAt := nowMs + ratingRetryDelayMs(retryCount-1)
	_, err = s.db.ExecContext(ctx, `
UPDATE chat_close_ratings SET status = 'queued', retry_count = ?, next_retry_at = ?
WHERE tenant_id = ? AND closed_event_id = ? AND status = 'sending'`,
		retryCount, nextRetryAt, tenantID, closedEventID)
	if err != nil {
		return "", err
	}
	return "retried", nil
}

// ReclaimStaleSendingRatings unsticks one tenant's abandoned
// claims (L-16): 'sending' rows whose lease (next_retry_at, stamped
// by ClaimQueuedRating) has lapsed — the send that claimed them
// crashed, restarted, or errored before mark/fail, and no other
// path ever moves them out of 'sending'. Each goes through
// FailRatingPrompt, so a reclaim counts as a failed attempt:
// re-queued with the usual backoff, terminal 'failed' after 24h of
// retries. A fresh claim (lease still running) is untouched.
// Rows claimed before the lease existed carry a due next_retry_at,
// so they reclaim on the first tick after upgrade.
func (s *Store) ReclaimStaleSendingRatings(ctx context.Context, tenantID string, nowMs int64) error {
	rows, err := s.db.QueryContext(ctx, `
SELECT closed_event_id FROM chat_close_ratings
WHERE tenant_id = ? AND status = 'sending' AND next_retry_at <= ?
ORDER BY closed_event_id`,
		tenantID, nowMs)
	if err != nil {
		return err
	}
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := s.FailRatingPrompt(ctx, tenantID, id, nowMs); err != nil {
			return err
		}
	}
	return nil
}

// ListQueuedRatingEvents returns the closed event ids whose prompt
// is queued and due (Lite listQueuedRatingEvents), oldest first.
func (s *Store) ListQueuedRatingEvents(ctx context.Context, tenantID string, nowMs int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT closed_event_id FROM chat_close_ratings
WHERE tenant_id = ? AND status = 'queued' AND expires_at > ? AND next_retry_at <= ?
ORDER BY closed_event_id`,
		tenantID, nowMs, nowMs)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// HasPendingCloseRating reports whether a chat has a live (pending)
// rating prompt awaiting a reply (Lite hasPendingChatCloseRating).
func (s *Store) HasPendingCloseRating(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, nowMs int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM chat_close_ratings
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND status = 'pending' AND expires_at > ?`,
		tenantID, connectionID, deviceID, chatJID, nowMs).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// AccountRatingByUser is one user's slice of a device's ratings
// (Lite getAccountRatingRows byUser).
type AccountRatingByUser struct {
	UserID   *int64  `json:"user_id"`
	UserName string  `json:"user_name"`
	Count    int     `json:"count"`
	Average  float64 `json:"average"`
}

// AccountRatingRecent is one rated close, newest first (Lite
// getAccountRatingRows recent).
type AccountRatingRecent struct {
	ID       int64     `json:"id"`
	Score    int       `json:"score"`
	RatedAt  time.Time `json:"rated_at"`
	ChatJID  string    `json:"chat_jid"`
	UserID   *int64    `json:"user_id"`
	UserName string    `json:"user_name"`
}

// AccountRatingData is one device's rating report (Lite
// getAccountRatingRows: summary + recent + byUser).
type AccountRatingData struct {
	Count   int                   `json:"count"`
	Average float64               `json:"average"`
	ByUser  []AccountRatingByUser `json:"by_user"`
	Recent  []AccountRatingRecent `json:"recent"`
}

// GetAccountRatingData returns one device's rating report (Lite
// getAccountRatingRows). The caller resolves the device first — a
// cross-tenant device is ErrNotFound there, never an empty report
// here.
func (s *Store) GetAccountRatingData(ctx context.Context, tenantID, connectionID, deviceID string) (*AccountRatingData, error) {
	out := &AccountRatingData{ByUser: []AccountRatingByUser{}, Recent: []AccountRatingRecent{}}
	var avg sql.NullFloat64
	if err := s.db.QueryRowContext(ctx, `
SELECT COUNT(score), AVG(score) FROM chat_close_ratings
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND status = 'rated'`,
		tenantID, connectionID, deviceID).Scan(&out.Count, &avg); err != nil {
		return nil, err
	}
	if avg.Valid {
		out.Average = avg.Float64
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT r.closed_event_id, r.score, r.rated_at, r.chat_jid,
       r.rated_user_id, COALESCE(u.display_name, NULLIF(r.rated_user_name, ''), '') AS user_name
FROM chat_close_ratings r
LEFT JOIN users u ON u.id = r.rated_user_id
WHERE r.tenant_id = ? AND r.connection_id = ? AND r.device_id = ? AND r.status = 'rated'
ORDER BY r.rated_at DESC, r.closed_event_id DESC LIMIT 10`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r AccountRatingRecent
		var ratedAt sql.NullInt64
		var userID sql.NullInt64
		if err := rows.Scan(&r.ID, &r.Score, &ratedAt, &r.ChatJID, &userID, &r.UserName); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if ratedAt.Valid {
			r.RatedAt = time.Unix(ratedAt.Int64, 0).UTC()
		}
		if userID.Valid {
			r.UserID = &userID.Int64
		}
		out.Recent = append(out.Recent, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	byRows, err := s.db.QueryContext(ctx, `
SELECT r.rated_user_id,
       COALESCE(u.display_name, NULLIF(r.rated_user_name, ''), '') AS user_name,
       COUNT(r.score) AS count, AVG(r.score) AS average
FROM chat_close_ratings r
LEFT JOIN users u ON u.id = r.rated_user_id
WHERE r.tenant_id = ? AND r.connection_id = ? AND r.device_id = ? AND r.status = 'rated'
GROUP BY r.rated_user_id, user_name
ORDER BY count DESC, average DESC`,
		tenantID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = byRows.Close() }()
	for byRows.Next() {
		var b AccountRatingByUser
		var bAvg sql.NullFloat64
		var userID sql.NullInt64
		if err := byRows.Scan(&userID, &b.UserName, &b.Count, &bAvg); err != nil {
			return nil, err
		}
		if userID.Valid {
			b.UserID = &userID.Int64
		}
		if bAvg.Valid {
			b.Average = bAvg.Float64
		}
		out.ByUser = append(out.ByUser, b)
	}
	return out, byRows.Err()
}

// RecordCloseRatingByPoll records (or updates) the rating for the
// close whose prompt was the poll message pollID. First vote:
// pending row with prompt_message_id = pollID inside its window and
// the chat still closed (RecordCloseRating parity) → "recorded".
// Vote change inside the window: the rated row for the same poll
// updates its score → "updated" (last vote wins). Removal never
// reaches here (documented: it does not erase a recorded rating).
// Anything else → "none".
func (s *Store) RecordCloseRatingByPoll(ctx context.Context, tenantID, connectionID, deviceID, chatJID, pollID string, score int, replyMessageID string, now time.Time) (string, error) {
	nowMs := now.UnixMilli()
	res, err := s.db.ExecContext(ctx, `
UPDATE chat_close_ratings
SET status = 'rated', score = ?, reply_message_id = ?, rated_at = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND prompt_message_id = ? AND status = 'pending' AND expires_at > ?
  AND EXISTS (
    SELECT 1 FROM chat_assignments a
    WHERE a.tenant_id = chat_close_ratings.tenant_id
      AND a.connection_id = chat_close_ratings.connection_id
      AND a.device_id = chat_close_ratings.device_id
      AND a.chat_jid = chat_close_ratings.chat_jid AND a.status = 'closed'
  )`,
		score, replyMessageID, now.Unix(),
		tenantID, connectionID, deviceID, chatJID, pollID, nowMs)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", err
	} else if n > 0 {
		return "recorded", nil
	}
	res, err = s.db.ExecContext(ctx, `
UPDATE chat_close_ratings
SET score = ?, reply_message_id = ?, rated_at = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND prompt_message_id = ? AND status = 'rated' AND expires_at > ?`,
		score, replyMessageID, now.Unix(),
		tenantID, connectionID, deviceID, chatJID, pollID, nowMs)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", err
	} else if n > 0 {
		return "updated", nil
	}
	return "none", nil
}

// LastRatingPromptSentMs returns when a rating prompt (text or
// poll) was last sent to this chat on this device, excluding the
// given close event (0 when never). Drives the poll-rating
// frequency cooldown.
func (s *Store) LastRatingPromptSentMs(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, excludeEventID int64) (int64, error) {
	var sent sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
SELECT MAX(sent_at) FROM chat_close_ratings
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND closed_event_id != ? AND sent_at IS NOT NULL`,
		tenantID, connectionID, deviceID, chatJID, excludeEventID).Scan(&sent)
	if err != nil {
		return 0, err
	}
	if sent.Valid {
		return sent.Int64, nil
	}
	return 0, nil
}

// LastInboundMessageMs returns the newest cached inbound message
// timestamp for the chat (0 when none). Drives the poll-rating
// recent-contact guardrail (≤24h, mirroring the official window).
func (s *Store) LastInboundMessageMs(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) (int64, error) {
	var ts sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
SELECT MAX(timestamp_ms) FROM cached_messages
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND is_from_me = 0`,
		tenantID, connectionID, deviceID, chatJID).Scan(&ts)
	if err != nil {
		return 0, err
	}
	if ts.Valid {
		return ts.Int64, nil
	}
	return 0, nil
}
