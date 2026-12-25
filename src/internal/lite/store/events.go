package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// cached_messages population, seq-based unread counts and last-message
// previews (PR6).
//
// Mirrors Lite server/db/messages-repo.ts (upsertCachedMessages,
// nextMessageSeq), messages-unread.ts (countUnreadScoped) and
// messages-previews.ts (getLastMessagePreviews). Seqs are GLOBAL
// (MAX(seq)+1 across all tenants, Lite semantics) and assigned inside
// the upsert transaction, which the store serializes (single writer
// connection); migration 005 also enforces uniqueness with a UNIQUE
// index as defense-in-depth.

// CachedMessage is one row of cached_messages (Lite's message cache).
// Timestamp is ISO-8601 text; TimestampMs is the same instant in unix
// milliseconds; CachedAt/UpdatedAt are unix seconds (Go convention).
type CachedMessage struct {
	ConnectionID string
	DeviceID     string
	ChatJID      string
	ID           string
	Seq          int64
	SenderJID    string
	// SenderAltJID is the sender's alternate addressing
	// (whatsmeow SenderAlt) at ingest; transient — it feeds
	// the pair-evidence verdict stored in PairEvidence.
	SenderAltJID string
	// PairEvidence is the stored link-evidence verdict:
	// 1 proven consistent incoming pair, -1 rejected
	// conflicting forms, 0 unknown/no pair (incl. pre-027
	// legacy rows, which are not link evidence).
	PairEvidence      int64
	SenderDisplayName string
	Content           string
	Timestamp         string
	TimestampMs       int64
	IsFromMe          bool
	MediaType         string
	ReactionsJSON     string
	ContextMetadata   string
	Filename          string
	URL               string
	FileLength        int64
	IsRevoked         bool
	RevokedAt         string
	RevokedBy         string
	IsEdited          bool
	EditedAt          string
	IsUnreadCandidate bool
	// Agent attribution (migration 029): who manually sent this
	// outgoing message (0 = unknown/system/legacy), the
	// display-name snapshot at send time, and whether the
	// customer-visible agent signature was applied to Content.
	AgentUserID           int64
	AgentDisplayName      string
	AgentSignatureApplied bool
	CachedAt              int64
	UpdatedAt             int64
}

// UpsertCachedOptions controls the unread marking of newly cached
// messages.
type UpsertCachedOptions struct {
	// MarkUnreadCandidate flags inbound (not from-me) messages as
	// unread candidates, like Lite's markUnreadCandidate on relay.
	MarkUnreadCandidate bool
}

// UpsertCachedMessages inserts or merges messages, assigning a fresh
// global seq to each new row and keeping the seq of an existing row.
// Merge rules (Lite upsertCachedMessages): incoming non-blank
// content/media/filename/url/context/sender wins, else the existing
// value; is_revoked and is_edited are sticky; a message whose existing
// row had payload but whose incoming row has none is treated as
// revoked ("disappeared content"). Returns the stored rows in input
// order, with their seqs.
func (s *Store) UpsertCachedMessages(ctx context.Context, tenantID string, msgs []CachedMessage, opts UpsertCachedOptions) ([]CachedMessage, error) {
	// Round 10/11: a row carrying a phone<->LID addressing pair
	// is identity-link cache — the upsert funnel registers under
	// the suppression snapshot guard on any addressing change
	// (create/remove/replace); finish runs after commit.
	reg := &blastSuppressionWriteReg{}
	defer reg.finish()
	now := time.Now().UTC()
	batch := newCachedMessageBatchState()
	stored := make([]CachedMessage, 0, len(msgs))
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		for _, msg := range msgs {
			msg.ChatJID = CanonicalCachedJID(msg.ChatJID)
			msg.SenderJID = CanonicalCachedJID(msg.SenderJID)
			row, err := s.upsertCachedMessageTx(ctx, tx, tenantID, msg, opts, now, reg, batch)
			if err != nil {
				return err
			}
			stored = append(stored, row)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return stored, nil
}

// cachedMessageBatchState carries the per-transaction work that a
// group commit can safely share: the next global seq (loaded once
// from MAX(seq), then incremented in memory in submission order) and
// the set of chats whose chat_sync_state row this transaction has
// already marked has_messages=1. It is only valid inside the one
// transaction that created it; a rolled-back savepoint releases its
// seq (see releaseSeq) and never records a touch, so a later item in
// the same batch redoes both.
type cachedMessageBatchState struct {
	nextSeq   int64
	seqLoaded bool
	touched   map[string]struct{}
}

func newCachedMessageBatchState() *cachedMessageBatchState {
	return &cachedMessageBatchState{touched: make(map[string]struct{})}
}

func (b *cachedMessageBatchState) allocateSeq(ctx context.Context, tx *sql.Tx) (int64, error) {
	if b == nil {
		var maxSeq sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(seq) FROM cached_messages`).Scan(&maxSeq); err != nil {
			return 0, err
		}
		if maxSeq.Valid {
			return maxSeq.Int64 + 1, nil
		}
		return 1, nil
	}
	if !b.seqLoaded {
		var maxSeq sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(seq) FROM cached_messages`).Scan(&maxSeq); err != nil {
			return 0, err
		}
		b.nextSeq = 1
		if maxSeq.Valid {
			b.nextSeq = maxSeq.Int64 + 1
		}
		b.seqLoaded = true
	}
	seq := b.nextSeq
	b.nextSeq++
	return seq, nil
}

// releaseSeq returns the most recently allocated seq after its insert
// rolled back (savepoint), so a failed item leaves no seq gap and the
// next successful item takes the same value the single-message path
// would have assigned.
func (b *cachedMessageBatchState) releaseSeq(seq int64) {
	if b != nil && b.seqLoaded && seq == b.nextSeq-1 {
		b.nextSeq--
	}
}

func (s *Store) upsertCachedMessageTx(ctx context.Context, tx *sql.Tx, tenantID string, msg CachedMessage, opts UpsertCachedOptions, now time.Time, reg *blastSuppressionWriteReg, batch *cachedMessageBatchState) (CachedMessage, error) {
	// Round 13 (Instinct on #275): canonicalize at the funnel
	// itself, so EVERY writer stores one form — batch upsert
	// (round 12), gateway-event claim+persist, and outgoing
	// RecordSentMessage alike. A spelling difference can never
	// split one chat/identity into two rows.
	msg.ChatJID = CanonicalCachedJID(msg.ChatJID)
	msg.SenderJID = CanonicalCachedJID(msg.SenderJID)
	msg.SenderAltJID = CanonicalCachedJID(msg.SenderAltJID)
	msg.PairEvidence = pairEvidenceVerdict(msg.ChatJID, msg.SenderJID, msg.SenderAltJID, msg.IsFromMe)
	existing, err := s.getCachedMessageTx(ctx, tx, tenantID, msg.ConnectionID, msg.DeviceID, msg.ChatJID, msg.ID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return CachedMessage{}, err
	}
	if existing != nil {
		merged := *existing
		merged.SenderJID = firstNonBlank(msg.SenderJID, existing.SenderJID)
		merged.SenderAltJID = firstNonBlank(msg.SenderAltJID, existing.SenderAltJID)
		merged.SenderDisplayName = firstNonBlank(msg.SenderDisplayName, existing.SenderDisplayName)
		// Agent attribution is a historical snapshot: the first
		// recorded sender wins, an echo without attribution never
		// erases it, and a later stamp only fills an empty one.
		if existing.AgentUserID == 0 && msg.AgentUserID > 0 {
			merged.AgentUserID = msg.AgentUserID
			merged.AgentDisplayName = msg.AgentDisplayName
			merged.AgentSignatureApplied = msg.AgentSignatureApplied
		}
		merged.Content = firstNonBlank(msg.Content, existing.Content)
		merged.MediaType = firstNonBlank(msg.MediaType, existing.MediaType)
		merged.Filename = firstNonBlank(msg.Filename, existing.Filename)
		merged.URL = firstNonBlank(msg.URL, existing.URL)
		// Deleted-for-everyone retention (owner order): once a row is
		// revoked with retained payload, no later upsert (edit-after-
		// delete, history-sync stub) may overwrite that payload. An
		// empty revoked placeholder still accepts the late original.
		if existing.IsRevoked && (existing.Content != "" || existing.MediaType != "") {
			merged.Content = existing.Content
			merged.MediaType = existing.MediaType
			merged.Filename = existing.Filename
			merged.URL = existing.URL
			merged.FileLength = existing.FileLength
		}
		merged.ContextMetadata = firstNonBlank(msg.ContextMetadata, existing.ContextMetadata)
		if msg.ReactionsJSON != "" && msg.ReactionsJSON != "[]" {
			merged.ReactionsJSON = msg.ReactionsJSON
		}
		if msg.TimestampMs != 0 {
			merged.Timestamp = msg.Timestamp
			merged.TimestampMs = msg.TimestampMs
		}
		if msg.FileLength != 0 && !(existing.IsRevoked && (existing.Content != "" || existing.MediaType != "")) {
			merged.FileLength = msg.FileLength
		}
		merged.IsFromMe = existing.IsFromMe || msg.IsFromMe
		merged.IsRevoked = existing.IsRevoked || msg.IsRevoked
		if msg.IsRevoked {
			merged.RevokedAt = firstNonBlank(msg.RevokedAt, existing.RevokedAt)
			merged.RevokedBy = firstNonBlank(msg.RevokedBy, existing.RevokedBy)
		}
		merged.IsEdited = existing.IsEdited || msg.IsEdited
		merged.EditedAt = firstNonBlank(msg.EditedAt, existing.EditedAt)
		// Disappeared content: the row had payload, the incoming row
		// has none — the message was deleted elsewhere.
		if (existing.Content != "" || existing.MediaType != "") && msg.Content == "" && msg.MediaType == "" {
			merged.IsRevoked = true
			if merged.RevokedAt == "" {
				merged.RevokedAt = now.Format(time.RFC3339)
			}
		}
		if opts.MarkUnreadCandidate && !msg.IsFromMe && !merged.IsRevoked {
			merged.IsUnreadCandidate = true
		}
		merged.UpdatedAt = unix(now)
		// Evidence verdict merge (round 15, one classification
		// rule): the verdict is judged from the CURRENT event's
		// own addressing only — an update never inherits stored
		// sender/sender-alt addresses to classify the merged row
		// proven. Transition INTO proven (1) requires this event
		// itself to carry full, consistent evidence (the same
		// consistency rule the STOP parser applies); an
		// incomplete-evidence update leaves an unknown legacy
		// row unknown (0, precautionary candidate only). A
		// conflicting copy rejects (-1); a rejected verdict is
		// sticky against alt-less copies (omitting the
		// conflicting alt is not new evidence — only an
		// alt-carrying consistent copy re-judges). A verdict
		// already proven by an earlier full-evidence event is
		// not erased by an incomplete copy, which neither
		// proves nor disproves the pair.
		switch {
		case msg.PairEvidence == -1:
			merged.PairEvidence = -1
		case existing.PairEvidence == -1 && msg.SenderAltJID == "":
			merged.PairEvidence = -1
		case msg.PairEvidence == 1:
			merged.PairEvidence = 1
		case existing.PairEvidence == 1:
			merged.PairEvidence = 1
		default:
			merged.PairEvidence = 0
		}
		// Round 11/15: an update that removes, replaces, or
		// reclassifies the stored addressing pair (proven or
		// precautionary candidate) is an identity-link change
		// even when the incoming row carries no pair itself —
		// register before the UPDATE, finish after commit.
		if reg != nil && (cachedCandidatePairKeys(*existing) != cachedCandidatePairKeys(merged) ||
			existing.PairEvidence != merged.PairEvidence) {
			reg.ensure()
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE cached_messages SET
  sender_jid = ?, sender_display_name = ?, content = ?, timestamp = ?, timestamp_ms = ?,
  is_from_me = ?, media_type = ?, reactions_json = ?, context_metadata = ?,
  filename = ?, url = ?, file_length = ?, is_revoked = ?, revoked_at = ?, revoked_by = ?,
  is_edited = ?, edited_at = ?, is_unread_candidate = ?, updated_at = ?, pair_evidence = ?, sender_alt_jid = ?,
  agent_user_id = ?, agent_display_name = ?, agent_signature_applied = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ? AND id = ?`,
			merged.SenderJID, merged.SenderDisplayName, merged.Content, merged.Timestamp, merged.TimestampMs,
			boolToInt(merged.IsFromMe), merged.MediaType, merged.ReactionsJSON, merged.ContextMetadata,
			merged.Filename, merged.URL, merged.FileLength, boolToInt(merged.IsRevoked), merged.RevokedAt, merged.RevokedBy,
			boolToInt(merged.IsEdited), merged.EditedAt, boolToInt(merged.IsUnreadCandidate), merged.UpdatedAt, merged.PairEvidence, merged.SenderAltJID,
			merged.AgentUserID, merged.AgentDisplayName, boolToInt(merged.AgentSignatureApplied),
			tenantID, msg.ConnectionID, msg.DeviceID, msg.ChatJID, msg.ID); err != nil {
			return CachedMessage{}, err
		}
		if err := s.touchChatSyncStateTx(ctx, tx, tenantID, msg.ConnectionID, msg.DeviceID, msg.ChatJID, now, batch); err != nil {
			return CachedMessage{}, err
		}
		return merged, nil
	}

	if reg != nil && cachedCandidatePairKeys(msg) != "" {
		reg.ensure()
	}
	// New row: the next global seq (batch state loads MAX(seq)
	// once per transaction instead of once per message).
	seq, err := batch.allocateSeq(ctx, tx)
	if err != nil {
		return CachedMessage{}, err
	}
	msg.Seq = seq
	msg.IsUnreadCandidate = opts.MarkUnreadCandidate && !msg.IsFromMe && !msg.IsRevoked
	if msg.ReactionsJSON == "" {
		msg.ReactionsJSON = "[]"
	}
	msg.CachedAt = unix(now)
	msg.UpdatedAt = unix(now)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO cached_messages
  (connection_id, device_id, chat_jid, id, seq, sender_jid, sender_display_name,
   content, timestamp, timestamp_ms, is_from_me, media_type, reactions_json,
   context_metadata, filename, url, file_length, is_revoked, revoked_at, revoked_by,
   is_edited, edited_at, is_unread_candidate, cached_at, updated_at, tenant_id, pair_evidence, sender_alt_jid,
   agent_user_id, agent_display_name, agent_signature_applied)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		msg.ConnectionID, msg.DeviceID, msg.ChatJID, msg.ID, msg.Seq,
		msg.SenderJID, msg.SenderDisplayName, msg.Content, msg.Timestamp, msg.TimestampMs,
		boolToInt(msg.IsFromMe), msg.MediaType, msg.ReactionsJSON, msg.ContextMetadata,
		msg.Filename, msg.URL, msg.FileLength, boolToInt(msg.IsRevoked), msg.RevokedAt, msg.RevokedBy,
		boolToInt(msg.IsEdited), msg.EditedAt, boolToInt(msg.IsUnreadCandidate),
		msg.CachedAt, msg.UpdatedAt, tenantID, msg.PairEvidence, msg.SenderAltJID,
		msg.AgentUserID, msg.AgentDisplayName, boolToInt(msg.AgentSignatureApplied)); err != nil {
		batch.releaseSeq(seq)
		return CachedMessage{}, err
	}
	if err := s.touchChatSyncStateTx(ctx, tx, tenantID, msg.ConnectionID, msg.DeviceID, msg.ChatJID, now, batch); err != nil {
		batch.releaseSeq(seq)
		return CachedMessage{}, err
	}
	return msg, nil
}

// touchChatSyncStateTx marks the chat as having messages (Lite's
// upsertCachedMessages touches chat_sync_state with has_messages=1).
func (s *Store) touchChatSyncStateTx(ctx context.Context, tx *sql.Tx, tenantID, connectionID, deviceID, chatJID string, now time.Time, batch *cachedMessageBatchState) error {
	key := tenantID + "\x00" + connectionID + "\x00" + deviceID + "\x00" + chatJID
	if batch != nil {
		if _, done := batch.touched[key]; done {
			return nil
		}
	}
	// The conflict update only writes when has_messages actually
	// flips: once a chat is marked, re-touching it on every message
	// rewrote the row (and its indexes) for an updated_at nobody
	// reads. A missing row still inserts; a cleared row
	// (has_messages=0) still flips back to 1.
	_, err := tx.ExecContext(ctx, `
INSERT INTO chat_sync_state
  (connection_id, device_id, chat_jid, last_message_time, last_message_ms, needs_catchup, catchup_prev_ms, has_messages, updated_at, tenant_id)
VALUES (?, ?, ?, '', 0, 0, 0, 1, ?, ?)
ON CONFLICT(connection_id, device_id, chat_jid) DO UPDATE SET has_messages = 1, updated_at = excluded.updated_at
WHERE chat_sync_state.has_messages IS NOT 1`,
		connectionID, deviceID, chatJID, unix(now), tenantID)
	if err != nil {
		return err
	}
	if batch != nil {
		batch.touched[key] = struct{}{}
	}
	return nil
}

func firstNonBlank(incoming, existing string) string {
	if strings.TrimSpace(incoming) != "" {
		return incoming
	}
	return existing
}

// MaxCachedSeq returns the highest assigned seq (0 when the cache is
// empty). MarkChatRead targets this value (Lite markChatReadForUser).
func (s *Store) MaxCachedSeq(ctx context.Context) (int64, error) {
	var max sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(seq) FROM cached_messages`).Scan(&max); err != nil {
		return 0, err
	}
	if !max.Valid {
		return 0, nil
	}
	return max.Int64, nil
}

// ListCachedGroupChatRefs lists the distinct group chats
// (chat_jid LIKE '%@g.us') with cached messages for one tenant (PR11
// groups unread: Lite getGroupUnreadSummaryForUser counts group chats
// from the message cache, never from a live WhatsApp call). A
// non-empty pairs list scopes to those (connection_id, device_id)
// pairs (same pairClause shape as CountCachedMessagesByDay); empty
// pairs mean unrestricted. Ordered for deterministic tests.
func (s *Store) ListCachedGroupChatRefs(ctx context.Context, tenantID string, pairs []DeviceAccessPair) ([]CachedChatRef, error) {
	args := []any{tenantID}
	pairSQL := devicePairClause(pairs, &args)
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT connection_id, device_id, chat_jid
FROM cached_messages
WHERE tenant_id = ? AND chat_jid LIKE '%@g.us'`+pairSQL+`
ORDER BY connection_id, device_id, chat_jid`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CachedChatRef
	for rows.Next() {
		var ref CachedChatRef
		if err := rows.Scan(&ref.ConnectionID, &ref.DeviceID, &ref.ChatJID); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if out == nil {
		out = []CachedChatRef{}
	}
	return out, nil
}

// PruneCachedMessagesForRemovedDevices deletes, for one tenant,
// every cached_messages row whose device_id no longer has a
// tenant_devices row for that tenant — the device was removed (PR18,
// spec D32 R-B2). Existence is by device_id only: tenant_devices has
// no connection_id column, and the device_id is the storage identity
// (spec D7) — the same id ingest resolves through GetDeviceTenant, so
// a cached row can only exist while that mapping exists. Returns the
// pruned row count. Single statement, tenant-scoped by construction.
func (s *Store) PruneCachedMessagesForRemovedDevices(ctx context.Context, tenantID string) (int64, error) {
	defer BeginBlastSuppressionWrite()() // round 10: row removal can drop an identity pair
	res, err := s.db.ExecContext(ctx, `
DELETE FROM cached_messages
WHERE tenant_id = ?
  AND NOT EXISTS (
    SELECT 1 FROM tenant_devices
    WHERE tenant_devices.tenant_id = cached_messages.tenant_id
      AND tenant_devices.device_id = cached_messages.device_id
  )`, tenantID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CountCachedMessagesByDay counts cached messages in one direction
// inside a [startMs, endMs) window (PR10 analytics, Lite
// countMessagesToday in server/db/analytics-repo.ts): tenant-scoped,
// revoked excluded, messages without a timestamp never counted
// (timestamp_ms 0 is outside any real day window). A non-empty pairs
// list scopes the count to those (connection_id, device_id) pairs
// (Lite's pairClause); empty pairs mean unrestricted.
func (s *Store) CountCachedMessagesByDay(ctx context.Context, tenantID string, pairs []DeviceAccessPair, isFromMe bool, startMs, endMs int64) (int, error) {
	args := []any{tenantID, boolToInt(isFromMe), startMs, endMs}
	pairSQL := devicePairClause(pairs, &args)
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cached_messages
WHERE tenant_id = ? AND is_from_me = ? AND is_revoked = 0
  AND timestamp_ms >= ? AND timestamp_ms < ?`+pairSQL, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// GetCachedMessage returns one cached message, or ErrNotFound (also
// when the row belongs to another tenant).
func (s *Store) GetCachedMessage(ctx context.Context, tenantID, connectionID, deviceID, chatJID, id string) (*CachedMessage, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	return s.getCachedMessageTx(ctx, tx, tenantID, connectionID, deviceID, chatJID, id)
}

const cachedMessageColumns = `
  connection_id, device_id, chat_jid, id, seq, sender_jid, sender_display_name,
  content, timestamp, timestamp_ms, is_from_me, media_type, reactions_json,
  context_metadata, filename, url, file_length, is_revoked, revoked_at, revoked_by,
  is_edited, edited_at, is_unread_candidate, cached_at, updated_at, pair_evidence, sender_alt_jid,
  agent_user_id, agent_display_name, agent_signature_applied`

func scanCachedMessage(row interface{ Scan(...any) error }) (*CachedMessage, error) {
	var m CachedMessage
	var isFromMe, isRevoked, isEdited, isUnread, agentSigned int64
	var revokedAt, revokedBy, editedAt sql.NullString
	err := row.Scan(
		&m.ConnectionID, &m.DeviceID, &m.ChatJID, &m.ID, &m.Seq,
		&m.SenderJID, &m.SenderDisplayName, &m.Content, &m.Timestamp, &m.TimestampMs,
		&isFromMe, &m.MediaType, &m.ReactionsJSON, &m.ContextMetadata,
		&m.Filename, &m.URL, &m.FileLength, &isRevoked, &revokedAt, &revokedBy,
		&isEdited, &editedAt, &isUnread, &m.CachedAt, &m.UpdatedAt, &m.PairEvidence, &m.SenderAltJID,
		&m.AgentUserID, &m.AgentDisplayName, &agentSigned)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	m.IsFromMe = isFromMe != 0
	m.IsRevoked = isRevoked != 0
	m.IsEdited = isEdited != 0
	m.IsUnreadCandidate = isUnread != 0
	m.AgentSignatureApplied = agentSigned != 0
	if revokedAt.Valid {
		m.RevokedAt = revokedAt.String
	}
	if revokedBy.Valid {
		m.RevokedBy = revokedBy.String
	}
	if editedAt.Valid {
		m.EditedAt = editedAt.String
	}
	return &m, nil
}

func (s *Store) getCachedMessageTx(ctx context.Context, tx *sql.Tx, tenantID, connectionID, deviceID, chatJID, id string) (*CachedMessage, error) {
	chatJID = CanonicalCachedJID(chatJID)
	return scanCachedMessage(tx.QueryRowContext(ctx, `
SELECT `+cachedMessageColumns+`
FROM cached_messages
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ? AND id = ?`,
		tenantID, connectionID, deviceID, chatJID, id))
}

// ListCachedMessagesByIDs returns the cached rows for one page of
// message ids in one chat, keyed by id — the messages endpoint's
// batched overlay source (S5: sender display name, reactions_json,
// revoked/edited flags the live row may not carry; Lite
// syncAndMergeChatMessages' cachedPage). Ids with no cached row are
// absent from the map.
func (s *Store) ListCachedMessagesByIDs(ctx context.Context, tenantID, connectionID, deviceID, chatJID string, ids []string) (map[string]CachedMessage, error) {
	chatJID = CanonicalCachedJID(chatJID)
	out := map[string]CachedMessage{}
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+4)
	args = append(args, tenantID, connectionID, deviceID, chatJID)
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT `+cachedMessageColumns+`
FROM cached_messages
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND id IN (`+strings.Join(placeholders, ", ")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		m, err := scanCachedMessage(rows)
		if err != nil {
			return nil, err
		}
		out[m.ID] = *m
	}
	return out, rows.Err()
}

// MarkCachedMessageRevoked flags a cached message as revoked,
// retaining its content (deleted-for-everyone stays visible on our
// side, marked deleted — owner order). With placeholder=true (a
// delete-for-everyone of a message we never cached) it inserts an
// empty revoked stub — no invented content — timestamped at the
// revoke, unless the chat history was cleared/deleted at or after
// that instant (a deliberate clear must not resurrect). A
// delete-for-me (placeholder=false) of an unknown message stays a
// no-op. Returns true when a row was newly flagged or created;
// an already-revoked row keeps its first revoked_at/by.
func (s *Store) MarkCachedMessageRevoked(ctx context.Context, tenantID, connectionID, deviceID, chatJID, id, by string, at time.Time, placeholder bool) (bool, error) {
	chatJID = CanonicalCachedJID(chatJID)
	by = CanonicalCachedJID(by) // "me" and other non-identities pass through
	// Round 10: the placeholder stub can create an addressing pair.
	defer beginBlastSuppressionWriteForCached(CachedMessage{ChatJID: chatJID, SenderJID: by})()
	if id == "" || chatJID == "" {
		return false, nil
	}
	changed := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		existing, err := s.getCachedMessageTx(ctx, tx, tenantID, connectionID, deviceID, chatJID, id)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		now := time.Now().UTC()
		if existing != nil {
			if existing.IsRevoked {
				return nil
			}
			if _, err := tx.ExecContext(ctx, `
UPDATE cached_messages
SET is_revoked = 1, revoked_at = ?, revoked_by = ?, is_unread_candidate = 0, updated_at = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ? AND id = ? AND is_revoked = 0`,
				at.UTC().Format(time.RFC3339), by, unix(now), tenantID, connectionID, deviceID, chatJID, id); err != nil {
				return err
			}
			changed = true
			return nil
		}
		if !placeholder {
			return nil
		}
		// Cleared/deleted history guard: the revoke predates (or
		// equals) a deliberate clear/delete stamp — no stub.
		var clearedMs, deletedMs sql.NullInt64
		_ = tx.QueryRowContext(ctx, `
SELECT cleared_before_ms FROM chat_device_states
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			tenantID, connectionID, deviceID, chatJID).Scan(&clearedMs)
		_ = tx.QueryRowContext(ctx, `
SELECT deleted_at_ms FROM deleted_chats
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			tenantID, connectionID, deviceID, chatJID).Scan(&deletedMs)
		if (clearedMs.Valid && clearedMs.Int64 >= at.UnixMilli()) ||
			(deletedMs.Valid && deletedMs.Int64 >= at.UnixMilli()) {
			return nil
		}
		var maxSeq sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(seq) FROM cached_messages`).Scan(&maxSeq); err != nil {
			return err
		}
		seq := int64(1)
		if maxSeq.Valid {
			seq = maxSeq.Int64 + 1
		}
		senderJID := ""
		if strings.Contains(by, "@") {
			senderJID = by
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO cached_messages
  (connection_id, device_id, chat_jid, id, seq, sender_jid, sender_display_name,
   content, timestamp, timestamp_ms, is_from_me, media_type, reactions_json,
   context_metadata, filename, url, file_length, is_revoked, revoked_at, revoked_by,
   is_edited, edited_at, is_unread_candidate, cached_at, updated_at, tenant_id)
VALUES (?, ?, ?, ?, ?, ?, '', '', ?, ?, ?, '', '[]', '', '', '', 0, 1, ?, ?, 0, NULL, 0, ?, ?, ?)`,
			connectionID, deviceID, chatJID, id, seq, senderJID,
			at.UTC().Format(time.RFC3339), at.UnixMilli(), boolToInt(by == "me"),
			at.UTC().Format(time.RFC3339), by, unix(now), unix(now), tenantID); err != nil {
			return err
		}
		if err := s.touchChatSyncStateTx(ctx, tx, tenantID, connectionID, deviceID, chatJID, now, nil); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

// ListRevokedCachedMessages returns every revoked cached row of one
// chat, newest first — the messages endpoint merges these into the
// live page because GOWA deletes the row from its own store on
// revoke, so retained content exists only here.
func (s *Store) ListRevokedCachedMessages(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) ([]CachedMessage, error) {
	chatJID = CanonicalCachedJID(chatJID)
	rows, err := s.db.QueryContext(ctx, `
SELECT `+cachedMessageColumns+`
FROM cached_messages
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ? AND is_revoked = 1
ORDER BY timestamp_ms DESC, seq DESC`, tenantID, connectionID, deviceID, chatJID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CachedMessage
	for rows.Next() {
		m, err := scanCachedMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

// MarkCachedMessageEdited applies an own-message edit to the cached
// row (S8 edit-send): new content plus the edited marker, mirroring
// what MESSAGE_EDITED ingest stores. Returns false when the message
// was never cached (no-op).
func (s *Store) MarkCachedMessageEdited(ctx context.Context, tenantID, connectionID, deviceID, chatJID, id, content string, at time.Time) (bool, error) {
	chatJID = CanonicalCachedJID(chatJID)
	res, err := s.db.ExecContext(ctx, `
UPDATE cached_messages
SET content = ?, is_edited = 1, edited_at = ?, updated_at = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ? AND id = ? AND is_revoked = 0`,
		content, at.UTC().Format(time.RFC3339), unix(time.Now().UTC()), tenantID, connectionID, deviceID, chatJID, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// RecordReactionChange stores one reaction change (Lite
// storeMessageReaction). Newer timestamps win; an equal timestamp with
// a different emoji also wins; an empty emoji is a removal (the row is
// kept with an empty emoji so the removal itself is ordered). Returns
// whether the row changed.
func (s *Store) RecordReactionChange(ctx context.Context, tenantID, connectionID, deviceID, chatJID, messageID, actor, emoji, senderJID, senderDisplayName string, isFromMe bool, timestampMs int64) (bool, error) {
	chatJID = CanonicalCachedJID(chatJID)
	senderJID = CanonicalCachedJID(senderJID)
	actor = CanonicalCachedJID(actor)
	now := time.Now().UTC().UnixMilli()
	res, err := s.db.ExecContext(ctx, `
INSERT INTO message_reaction_changes
  (connection_id, device_id, chat_jid, message_id, actor, emoji, sender_jid,
   sender_display_name, is_from_me, timestamp_ms, received_at, tenant_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(connection_id, device_id, chat_jid, message_id, actor) DO UPDATE SET
  emoji = excluded.emoji, sender_jid = excluded.sender_jid,
  sender_display_name = excluded.sender_display_name, is_from_me = excluded.is_from_me,
  timestamp_ms = excluded.timestamp_ms, received_at = excluded.received_at
WHERE excluded.timestamp_ms > message_reaction_changes.timestamp_ms
   OR (excluded.timestamp_ms = message_reaction_changes.timestamp_ms
       AND excluded.emoji <> message_reaction_changes.emoji)`,
		connectionID, deviceID, chatJID, messageID, actor, emoji, senderJID,
		senderDisplayName, boolToInt(isFromMe), timestampMs, now, tenantID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// StoredReactionChange is the persisted state of one actor's reaction
// on a message: the newest change RecordReactionChange accepted for
// that actor. An empty Emoji is a removal.
type StoredReactionChange struct {
	Emoji             string
	SenderJID         string
	SenderDisplayName string
	IsFromMe          bool
	TimestampMs       int64
}

// GetReactionChange returns the persisted change for one actor, or
// ErrNotFound when none is recorded (never recorded, or cleaned up).
func (s *Store) GetReactionChange(ctx context.Context, tenantID, connectionID, deviceID, chatJID, messageID, actor string) (*StoredReactionChange, error) {
	chatJID = CanonicalCachedJID(chatJID)
	actor = CanonicalCachedJID(actor)
	var c StoredReactionChange
	var displayName sql.NullString
	var isFromMe int64
	err := s.db.QueryRowContext(ctx, `
SELECT emoji, sender_jid, sender_display_name, is_from_me, timestamp_ms
FROM message_reaction_changes
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ? AND message_id = ? AND actor = ?`,
		tenantID, connectionID, deviceID, chatJID, messageID, actor).Scan(
		&c.Emoji, &c.SenderJID, &displayName, &isFromMe, &c.TimestampMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.SenderDisplayName = displayName.String
	c.IsFromMe = isFromMe != 0
	return &c, nil
}

// MergeCachedReactions folds one change into a cached message's
// reactions_json in a single transaction: merge receives the row's
// current snapshot and returns its replacement. The read and the
// write cannot interleave with another store write (the transaction
// holds the store's single connection), and no other column is
// touched — unlike a full-row upsert of a snapshot read earlier,
// which writes stale content/timestamp back over a concurrent edit
// and cannot clear the last reaction ("[]" is a no-op there).
// Returns false when the message was never cached.
func (s *Store) MergeCachedReactions(ctx context.Context, tenantID, connectionID, deviceID, chatJID, id string, merge func(snapshot string) (string, error)) (bool, error) {
	chatJID = CanonicalCachedJID(chatJID)
	found := false
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		existing, err := s.getCachedMessageTx(ctx, tx, tenantID, connectionID, deviceID, chatJID, id)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		merged, err := merge(existing.ReactionsJSON)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE cached_messages SET reactions_json = ?, updated_at = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ? AND id = ?`,
			merged, unix(time.Now().UTC()), tenantID, connectionID, deviceID, chatJID, id); err != nil {
			return err
		}
		found = true
		return nil
	})
	return found, err
}

// CachedChatRef identifies one chat for batched unread/preview queries.
type CachedChatRef struct {
	ConnectionID string
	DeviceID     string
	ChatJID      string
}

// CachedChatKey is the map key for a chat ref: connection::device::chat
// (Lite's scopedChatKey).
func CachedChatKey(ref CachedChatRef) string {
	return ref.ConnectionID + "::" + ref.DeviceID + "::" + ref.ChatJID
}

// chatMatchKeys returns the keys under which a chat's rows
// (cached messages, read states) match a chat ref (round 14,
// Instinct on #277): for a 1:1 chat, every evidenced identity
// key naming the same person (phone + linked LID, canonical on
// every side — variant spellings collapse to the same key); for
// groups/newsletters/other JIDs, the single canonical chat form.
// No link without evidence: an unlinked LID chat never matches
// a phone chat.
func chatMatchKeys(expander *blastIdentityExpander, chatJID string) []string {
	if key, ok := CanonicalBlastIdentity(chatJID); ok {
		return expander.expandResolved([]string{key})
	}
	return []string{"chat:" + CanonicalCachedJID(chatJID)}
}

// chatFormForIdentityKey renders an identity key as its
// canonical chat JID.
func chatFormForIdentityKey(key string) string {
	if strings.HasPrefix(key, "lid:") {
		return strings.TrimPrefix(key, "lid:") + "@lid"
	}
	return key + "@s.whatsapp.net"
}

// GetUnreadCounts returns the exact unread count per chat: unread
// candidates with seq past the user's read seq (Lite
// countUnreadScoped). A chat with no read row counts every candidate
// cached after the user was created; a missing user counts all
// candidates. A manual-unread flag forces at least 1.
//
// Round 14: matching is canonical + evidenced-identity based, the
// same rules as Blast suppression — a read state or cached
// message stored under the linked LID form (or any variant
// spelling) counts for the phone chat and vice versa, scoped to
// the one tenant/connection/device/user. The device cache is
// scanned and canonical-filtered in Go because no literal
// chat_jid predicate can name every stored spelling.
func (s *Store) GetUnreadCounts(ctx context.Context, tenantID string, userID int64, refs []CachedChatRef) (map[string]int, error) {
	var userCreated int64
	err := s.db.QueryRowContext(ctx, `SELECT created_at FROM users WHERE id = ?`, userID).Scan(&userCreated)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	out := make(map[string]int, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	expander, err := loadBlastIdentityExpander(ctx, s.db, tenantID)
	if err != nil {
		return nil, err
	}
	// Duplicate-copy rule (round 14 follow-up 2, Instinct on
	// #279): the same message cached under linked phone/LID
	// forms is ONE message. It counts unread only when EVERY
	// copy is past the read cursor (min copy seq > cursor) —
	// if any copy sits at/before the cursor the user has seen
	// that message, and a later re-cached copy must not revive
	// it. The rule is a pure function of the copy set (min seq
	// / min cached_at), never of row scan order. Without a
	// read row the same all-copies rule applies to the
	// user-creation threshold.
	type copyAgg struct {
		minSeq      int64
		minCachedAt int64
	}
	type refState struct {
		lastReadSeq int64
		manual      bool
		hasRow      bool
		copies      map[string]*copyAgg
	}
	states := make([]*refState, len(refs))
	for i := range refs {
		states[i] = &refState{copies: map[string]*copyAgg{}}
	}
	// Group refs by connection/device: one read-state scan and
	// one cached-message scan per device.
	type deviceKey struct{ connection, device string }
	groups := map[deviceKey][]int{}
	var groupOrder []deviceKey
	for i, ref := range refs {
		dk := deviceKey{ref.ConnectionID, ref.DeviceID}
		if _, seen := groups[dk]; !seen {
			groupOrder = append(groupOrder, dk)
		}
		groups[dk] = append(groups[dk], i)
	}
	for _, dk := range groupOrder {
		indices := groups[dk]
		byKey := map[string][]int{}
		for _, i := range indices {
			for _, k := range chatMatchKeys(expander, refs[i].ChatJID) {
				byKey[k] = append(byKey[k], i)
			}
		}
		// Read states for this user/device, canonical/identity
		// matched (max seq, manual-unread OR across forms).
		rrows, err := s.db.QueryContext(ctx, `
SELECT chat_jid, last_read_seq, manual_unread FROM user_chat_read_states
WHERE tenant_id = ? AND user_id = ? AND connection_id = ? AND device_id = ?`,
			tenantID, userID, dk.connection, dk.device)
		if err != nil {
			return nil, err
		}
		for rrows.Next() {
			var chatJID string
			var lastReadSeq, manual int64
			if err := rrows.Scan(&chatJID, &lastReadSeq, &manual); err != nil {
				_ = rrows.Close()
				return nil, err
			}
			for _, k := range chatMatchKeys(expander, chatJID) {
				for _, i := range byKey[k] {
					st := states[i]
					st.hasRow = true
					if lastReadSeq > st.lastReadSeq {
						st.lastReadSeq = lastReadSeq
					}
					if manual != 0 {
						st.manual = true
					}
				}
			}
		}
		if err := rrows.Err(); err != nil {
			_ = rrows.Close()
			return nil, err
		}
		_ = rrows.Close()
		// Cached unread candidates for this device.
		mrows, err := s.db.QueryContext(ctx, `
SELECT id, chat_jid, seq, cached_at FROM cached_messages
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?
  AND is_from_me = 0 AND is_revoked = 0 AND is_unread_candidate = 1`,
			tenantID, dk.connection, dk.device)
		if err != nil {
			return nil, err
		}
		for mrows.Next() {
			var id, chatJID string
			var seq, cachedAt int64
			if err := mrows.Scan(&id, &chatJID, &seq, &cachedAt); err != nil {
				_ = mrows.Close()
				return nil, err
			}
			matched := map[int]bool{}
			for _, k := range chatMatchKeys(expander, chatJID) {
				for _, i := range byKey[k] {
					matched[i] = true
				}
			}
			for i := range matched {
				st := states[i]
				agg, seen := st.copies[id]
				if !seen {
					agg = &copyAgg{minSeq: seq, minCachedAt: cachedAt}
					st.copies[id] = agg
					continue
				}
				if seq < agg.minSeq {
					agg.minSeq = seq
				}
				if cachedAt < agg.minCachedAt {
					agg.minCachedAt = cachedAt
				}
			}
		}
		if err := mrows.Err(); err != nil {
			_ = mrows.Close()
			return nil, err
		}
		_ = mrows.Close()
	}
	for i, ref := range refs {
		st := states[i]
		count := 0
		for _, agg := range st.copies {
			if st.hasRow {
				if agg.minSeq > st.lastReadSeq {
					count++
				}
			} else if agg.minSeq > 0 && agg.minCachedAt >= userCreated {
				count++
			}
		}
		if st.manual && count < 1 {
			count = 1
		}
		out[CachedChatKey(ref)] = count
	}
	return out, nil
}

// LastMessagePreview is the inbox list's last-message text + media type
// for one chat.
type LastMessagePreview struct {
	Text      string
	MediaType string
	// IsRevoked/RevokedAt: the latest message was deleted for
	// everyone; Text is its retained content (snippet visibility
	// still gates it) and the UI marks it deleted in red. An
	// unknown-message placeholder has empty Text/MediaType.
	IsRevoked bool
	RevokedAt string
	// Agent attribution of the preview message (migration 029) so
	// the snippet can strip a customer-visible signature instead
	// of letting it swallow the preview text.
	AgentDisplayName      string
	AgentSignatureApplied bool
}

// GetLastMessagePreviews returns, per chat, the latest message that
// has text or media — revoked included, flagged (deleted-for-
// everyone retention: the snippet shows the retained text marked
// deleted instead of silently falling back to an older message).
// Latest by timestamp_ms then seq. Round 14: canonical +
// evidenced-identity matching like GetUnreadCounts — the newest
// message stored under the linked LID form (or a variant
// spelling) is the phone chat's preview and vice versa, scoped
// to the one tenant/connection/device.
func (s *Store) GetLastMessagePreviews(ctx context.Context, tenantID string, refs []CachedChatRef) (map[string]LastMessagePreview, error) {
	out := make(map[string]LastMessagePreview, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	expander, err := loadBlastIdentityExpander(ctx, s.db, tenantID)
	if err != nil {
		return nil, err
	}
	type best struct {
		preview     LastMessagePreview
		timestampMs int64
		seq         int64
		found       bool
	}
	bests := make([]best, len(refs))
	type deviceKey struct{ connection, device string }
	groups := map[deviceKey][]int{}
	var groupOrder []deviceKey
	for i, ref := range refs {
		dk := deviceKey{ref.ConnectionID, ref.DeviceID}
		if _, seen := groups[dk]; !seen {
			groupOrder = append(groupOrder, dk)
		}
		groups[dk] = append(groups[dk], i)
	}
	for _, dk := range groupOrder {
		byKey := map[string][]int{}
		for _, i := range groups[dk] {
			for _, k := range chatMatchKeys(expander, refs[i].ChatJID) {
				byKey[k] = append(byKey[k], i)
			}
		}
		rows, err := s.db.QueryContext(ctx, `
SELECT chat_jid, content, media_type, is_revoked, revoked_at, timestamp_ms, seq, agent_display_name, agent_signature_applied
FROM cached_messages
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?
  AND (content != '' OR media_type != '' OR is_revoked = 1)`,
			tenantID, dk.connection, dk.device)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var chatJID, text, mediaType, agentName string
			var isRevoked, timestampMs, seq, agentSigned int64
			var revokedAt sql.NullString
			if err := rows.Scan(&chatJID, &text, &mediaType, &isRevoked, &revokedAt, &timestampMs, &seq, &agentName, &agentSigned); err != nil {
				_ = rows.Close()
				return nil, err
			}
			matched := map[int]bool{}
			for _, k := range chatMatchKeys(expander, chatJID) {
				for _, i := range byKey[k] {
					matched[i] = true
				}
			}
			for i := range matched {
				b := &bests[i]
				if b.found && (timestampMs < b.timestampMs ||
					(timestampMs == b.timestampMs && seq <= b.seq)) {
					continue
				}
				*b = best{
					preview: LastMessagePreview{
						Text: text, MediaType: mediaType,
						IsRevoked: isRevoked != 0, RevokedAt: revokedAt.String,
						AgentDisplayName: agentName, AgentSignatureApplied: agentSigned != 0,
					},
					timestampMs: timestampMs, seq: seq, found: true,
				}
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	for i, ref := range refs {
		if bests[i].found {
			out[CachedChatKey(ref)] = bests[i].preview
		}
	}
	return out, nil
}

// RecordSentMessage caches a just-sent message (from-me) and marks the
// chat read up to its seq, in one transaction (Lite's send route does
// upsertCachedMessages + markChatReadForUser in a single transaction).
// Returns the sent message's seq.
//
// userID 0 is a system send (business-hours away reply, close-rating
// prompt with no surviving rated/closed-by user): there is no user to
// mark read for, so the read-state write is skipped and only the
// message row is saved. Writing it anyway inserts
// user_chat_read_states.user_id = 0, whose FK to users(id) fails and
// rolls the whole transaction back — losing the cached message while
// the send itself already succeeded (S4 cache blocker).
func (s *Store) RecordSentMessage(ctx context.Context, tenantID string, userID int64, msg CachedMessage) (int64, error) {
	reg := &blastSuppressionWriteReg{} // round 10/11 identity-pair cache
	defer reg.finish()
	var seq int64
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		row, err := s.upsertCachedMessageTx(ctx, tx, tenantID, msg, UpsertCachedOptions{}, time.Now().UTC(), reg, nil)
		if err != nil {
			return err
		}
		seq = row.Seq
		if userID <= 0 {
			return nil // system send: no user-linked read state
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO user_chat_read_states (connection_id, user_id, device_id, chat_jid, last_read_seq, last_read_at, manual_unread, updated_at, tenant_id)
VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)
ON CONFLICT(connection_id, user_id, device_id, chat_jid) DO UPDATE SET
  last_read_seq = MAX(user_chat_read_states.last_read_seq, excluded.last_read_seq),
  last_read_at = excluded.last_read_at,
  manual_unread = 0,
  updated_at = excluded.updated_at`,
			msg.ConnectionID, userID, msg.DeviceID, CanonicalCachedJID(msg.ChatJID), seq, unix(time.Now().UTC()), unix(time.Now().UTC()), tenantID)
		return err
	})
	if err != nil {
		return 0, err
	}
	return seq, nil
}
