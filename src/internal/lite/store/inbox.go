package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Inbox store (PR5, migration 004): the Lite tables the unified inbox
// reads and writes — chat lists, per-user read states and preferences,
// the contact-avatar cache — plus the per-connection device cache
// (connection_devices) the R8 gate and the I2 resolution follow-up read
// from local data.
//
// Every method is tenant-scoped (spec D15/D16): a row belongs to exactly
// one tenant, and a lookup under the wrong tenant answers ErrNotFound,
// never another tenant's row.

// ErrChatListNameTaken is returned when a user already has a chat
// list with that name (UNIQUE(user_id, name) COLLATE NOCASE;
// → 409 CHAT_LIST_NAME_TAKEN).
var ErrChatListNameTaken = errors.New("lite store: chat list name already taken")

// --- Chat lists ---

// ChatList is one user chat list (Lite's ChatListSummary + owner).
type ChatList struct {
	ID        int64
	TenantID  string
	UserID    int64
	Name      string
	ChatCount int
	CreatedAt time.Time
	UpdatedAt time.Time
}

// CreateChatList creates a list for one user. Lite enforces
// UNIQUE(user_id, name) (case-insensitive); a duplicate name errors.
func (s *Store) CreateChatList(ctx context.Context, tenantID string, userID int64, name string) (*ChatList, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
INSERT INTO chat_lists (user_id, name, created_at, updated_at, tenant_id)
VALUES (?, ?, ?, ?, ?)`,
		userID, name, unix(now), unix(now), tenantID)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrChatListNameTaken
		}
		return nil, fmt.Errorf("lite store: create chat list: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &ChatList{ID: id, TenantID: tenantID, UserID: userID, Name: name, CreatedAt: now, UpdatedAt: now}, nil
}

// ListChatLists returns one user's lists with each list's chat
// count. pairs is the caller's device grant (grant parity PR-C):
// empty = unrestricted count; otherwise only memberships on a
// granted (connection, device) count — a bare pair (empty
// connection) matches the device on any connection, a scoped pair
// must match exactly.
func (s *Store) ListChatLists(ctx context.Context, tenantID string, userID int64, pairs []DeviceAccessPair) ([]ChatList, error) {
	countWhere := ""
	args := []any{}
	if len(pairs) > 0 {
		conds := make([]string, 0, len(pairs))
		for _, p := range pairs {
			if p.ConnectionID == "" {
				conds = append(conds, "i.device_id = ?")
				args = append(args, p.DeviceID)
			} else {
				conds = append(conds, "(i.connection_id = ? AND i.device_id = ?)")
				args = append(args, p.ConnectionID, p.DeviceID)
			}
		}
		countWhere = " AND (" + strings.Join(conds, " OR ") + ")"
	}
	args = append(args, tenantID, userID)
	rows, err := s.db.QueryContext(ctx, `
SELECT l.id, l.user_id, l.name, l.created_at, l.updated_at,
  (SELECT COUNT(*) FROM chat_list_items i WHERE i.list_id = l.id AND i.tenant_id = l.tenant_id`+countWhere+`)
FROM chat_lists l WHERE l.tenant_id = ? AND l.user_id = ? ORDER BY l.id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]ChatList, 0)
	for rows.Next() {
		var l ChatList
		var created, updated int64
		if err := rows.Scan(&l.ID, &l.UserID, &l.Name, &created, &updated, &l.ChatCount); err != nil {
			return nil, err
		}
		l.TenantID = tenantID
		l.CreatedAt = fromUnix(created)
		l.UpdatedAt = fromUnix(updated)
		out = append(out, l)
	}
	return out, rows.Err()
}

// DeleteChatList deletes one user's list (its items cascade). It reports
// whether a row was deleted — false is the cross-tenant answer (404).
func (s *Store) DeleteChatList(ctx context.Context, tenantID string, userID int64, listID int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		"DELETE FROM chat_lists WHERE id = ? AND tenant_id = ? AND user_id = ?",
		listID, tenantID, userID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// SetChatListMembership replaces the lists one chat belongs to (for one
// user on one connection+device). Unknown list ids are ignored — only
// the caller's own lists can be assigned. It returns the saved ids.
func (s *Store) SetChatListMembership(ctx context.Context, tenantID string, userID int64, connectionID, deviceID, chatJID string, listIDs []int64) ([]int64, error) {
	var saved []int64
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		// Lite parity (server/db/chat-lists.ts): the DELETE is scoped
		// to the caller's own lists, so one agent's reassignment can
		// never wipe another agent's membership rows for the same chat.
		if _, err := tx.ExecContext(ctx, `
DELETE FROM chat_list_items
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?
  AND list_id IN (SELECT id FROM chat_lists WHERE user_id = ?)`,
			tenantID, connectionID, deviceID, chatJID, userID); err != nil {
			return err
		}
		// chat_list_items carries no user_id column (Lite's shape); the
		// membership is owned through the list row, so only the
		// caller's own lists may be assigned here.
		saved = make([]int64, 0, len(listIDs))
		for _, id := range listIDs {
			var owner string
			var ownerUser int64
			err := tx.QueryRowContext(ctx,
				"SELECT tenant_id, user_id FROM chat_lists WHERE id = ?", id).Scan(&owner, &ownerUser)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if owner != tenantID || ownerUser != userID {
				continue
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO chat_list_items (connection_id, list_id, device_id, chat_jid, added_at, tenant_id)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(connection_id, list_id, device_id, chat_jid) DO NOTHING`,
				connectionID, id, deviceID, chatJID, unix(time.Now().UTC()), tenantID); err != nil {
				return err
			}
			saved = append(saved, id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}

// ListIDsForChat returns the list ids one chat belongs to (for one user
// on one connection+device).
func (s *Store) ListIDsForChat(ctx context.Context, tenantID string, userID int64, connectionID, deviceID, chatJID string) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT i.list_id FROM chat_list_items i
JOIN chat_lists l ON l.id = i.list_id
WHERE i.tenant_id = ? AND l.user_id = ? AND i.connection_id = ? AND i.device_id = ? AND i.chat_jid = ?
ORDER BY i.list_id`, tenantID, userID, connectionID, deviceID, chatJID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ListChatListMemberships returns, for one device, every chat's list ids
// (one query for list enrichment).
func (s *Store) ListChatListMemberships(ctx context.Context, tenantID string, userID int64, connectionID, deviceID string) (map[string][]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT i.chat_jid, i.list_id FROM chat_list_items i
JOIN chat_lists l ON l.id = i.list_id
WHERE i.tenant_id = ? AND l.user_id = ? AND i.connection_id = ? AND i.device_id = ?
ORDER BY i.chat_jid, i.list_id`, tenantID, userID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]int64{}
	for rows.Next() {
		var chatJID string
		var id int64
		if err := rows.Scan(&chatJID, &id); err != nil {
			return nil, err
		}
		out[chatJID] = append(out[chatJID], id)
	}
	return out, rows.Err()
}

// --- Read states ---

// ChatReadState is one user's read position in one chat (Lite's
// user_chat_read_states; last_read_at is a time, stored as unix seconds).
type ChatReadState struct {
	ConnectionID string
	DeviceID     string
	ChatJID      string
	LastReadSeq  int64
	LastReadAt   time.Time
	ManualUnread bool
	UpdatedAt    time.Time
}

// MarkChatRead records that the user read the chat: the read seq moves
// forward only (Lite's MAX(last_read_seq, …)) and the manual-unread
// flag is cleared. Round 14 follow-up 2 (Instinct on #279): the
// clear applies to EVERY linked form's stored row (phone, LID,
// variant spellings) for this tenant/user/connection/device —
// clearing from one form zeroes the unread counter for all
// forms, a manual flag left on a linked row must not keep the
// chat unread. Each cleared row's seq also advances to at
// least the read seq.
func (s *Store) MarkChatRead(ctx context.Context, tenantID string, userID int64, connectionID, deviceID, chatJID string, lastReadSeq int64, lastReadAt time.Time) error {
	canonical := CanonicalCachedJID(chatJID)
	now := time.Now().UTC()
	return s.withTx(ctx, func(tx *sql.Tx) error {
		expander, err := loadBlastIdentityExpander(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		want := map[string]bool{}
		for _, k := range chatMatchKeys(expander, chatJID) {
			want[k] = true
		}
		rows, err := tx.QueryContext(ctx, `
SELECT chat_jid FROM user_chat_read_states
WHERE tenant_id = ? AND user_id = ? AND connection_id = ? AND device_id = ?`,
			tenantID, userID, connectionID, deviceID)
		if err != nil {
			return err
		}
		var storedForms []string
		for rows.Next() {
			var stored string
			if err := rows.Scan(&stored); err != nil {
				_ = rows.Close()
				return err
			}
			for _, k := range chatMatchKeys(expander, stored) {
				if want[k] {
					storedForms = append(storedForms, stored)
					break
				}
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		for _, stored := range storedForms {
			if _, err := tx.ExecContext(ctx, `
UPDATE user_chat_read_states
SET last_read_seq = MAX(last_read_seq, ?), last_read_at = ?,
    manual_unread = 0, updated_at = ?
WHERE tenant_id = ? AND user_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
				lastReadSeq, unix(lastReadAt), unix(now),
				tenantID, userID, connectionID, deviceID, stored); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO user_chat_read_states (connection_id, user_id, device_id, chat_jid, last_read_seq, last_read_at, manual_unread, updated_at, tenant_id)
VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)
ON CONFLICT(connection_id, user_id, device_id, chat_jid) DO UPDATE SET
  last_read_seq = MAX(user_chat_read_states.last_read_seq, excluded.last_read_seq),
  last_read_at = excluded.last_read_at,
  manual_unread = 0,
  updated_at = excluded.updated_at`,
			connectionID, userID, deviceID, canonical, lastReadSeq, unix(lastReadAt), unix(now), tenantID)
		return err
	})
}

// MarkChatUnread flags the chat as manually unread (Lite's
// markChatUnreadForUser: manual_unread = 1, seq kept).
func (s *Store) MarkChatUnread(ctx context.Context, tenantID string, userID int64, connectionID, deviceID, chatJID string) error {
	chatJID = CanonicalCachedJID(chatJID) // round 14: one stored form
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO user_chat_read_states (connection_id, user_id, device_id, chat_jid, last_read_seq, last_read_at, manual_unread, updated_at, tenant_id)
VALUES (?, ?, ?, ?, 0, 0, 1, ?, ?)
ON CONFLICT(connection_id, user_id, device_id, chat_jid) DO UPDATE SET
  manual_unread = 1,
  updated_at = excluded.updated_at`,
		connectionID, userID, deviceID, chatJID, unix(now), tenantID)
	return err
}

// GetChatReadState returns one user's read state, or ErrNotFound when
// the chat was never read/unread by them. Round 14: canonical +
// evidenced-identity matching — a state stored under the linked
// LID form (or a variant spelling) is this chat's state (max
// seq, manual-unread OR), scoped to tenant/user/connection/device.
func (s *Store) GetChatReadState(ctx context.Context, tenantID string, userID int64, connectionID, deviceID, chatJID string) (*ChatReadState, error) {
	expander, err := loadBlastIdentityExpander(ctx, s.db, tenantID)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, k := range chatMatchKeys(expander, chatJID) {
		want[k] = true
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT chat_jid, last_read_seq, last_read_at, manual_unread, updated_at
FROM user_chat_read_states
WHERE tenant_id = ? AND user_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, userID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var best *ChatReadState
	for rows.Next() {
		var stored string
		var lastReadSeq, lastReadAt, manual, updated int64
		if err := rows.Scan(&stored, &lastReadSeq, &lastReadAt, &manual, &updated); err != nil {
			return nil, err
		}
		matched := false
		for _, k := range chatMatchKeys(expander, stored) {
			if want[k] {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		if best == nil {
			best = &ChatReadState{
				ConnectionID: connectionID, DeviceID: deviceID,
				ChatJID: CanonicalCachedJID(chatJID),
			}
		}
		if lastReadSeq > best.LastReadSeq {
			best.LastReadSeq = lastReadSeq
		}
		if manual != 0 {
			best.ManualUnread = true
		}
		if t := fromUnix(lastReadAt); t.After(best.LastReadAt) {
			best.LastReadAt = t
		}
		if t := fromUnix(updated); t.After(best.UpdatedAt) {
			best.UpdatedAt = t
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

// ListChatReadStates returns all of one user's read states for one
// device (one query for list enrichment). Round 14: entries are
// canonical and identity-expanded — a state stored under the
// linked LID form also appears under the phone chat form (and
// vice versa, merged max seq / manual-unread OR), so list
// enrichment keyed by either chat form finds it. No link without
// evidence; tenant/user/connection/device scope unchanged.
func (s *Store) ListChatReadStates(ctx context.Context, tenantID string, userID int64, connectionID, deviceID string) ([]ChatReadState, error) {
	expander, err := loadBlastIdentityExpander(ctx, s.db, tenantID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT connection_id, device_id, chat_jid, last_read_seq, last_read_at, manual_unread, updated_at
FROM user_chat_read_states
WHERE tenant_id = ? AND user_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, userID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	byChat := map[string]*ChatReadState{}
	var order []string
	merge := func(chatJID string, rs ChatReadState) {
		existing, seen := byChat[chatJID]
		if !seen {
			cp := rs
			cp.ChatJID = chatJID
			byChat[chatJID] = &cp
			order = append(order, chatJID)
			return
		}
		if rs.LastReadSeq > existing.LastReadSeq {
			existing.LastReadSeq = rs.LastReadSeq
		}
		if rs.ManualUnread {
			existing.ManualUnread = true
		}
		if rs.LastReadAt.After(existing.LastReadAt) {
			existing.LastReadAt = rs.LastReadAt
		}
		if rs.UpdatedAt.After(existing.UpdatedAt) {
			existing.UpdatedAt = rs.UpdatedAt
		}
	}
	for rows.Next() {
		var rs ChatReadState
		var lastReadAt, updated, manual int64
		if err := rows.Scan(&rs.ConnectionID, &rs.DeviceID, &rs.ChatJID,
			&rs.LastReadSeq, &lastReadAt, &manual, &updated); err != nil {
			return nil, err
		}
		rs.LastReadAt = fromUnix(lastReadAt)
		rs.ManualUnread = manual != 0
		rs.UpdatedAt = fromUnix(updated)
		if key, ok := CanonicalBlastIdentity(rs.ChatJID); ok {
			for _, k := range expander.expandResolved([]string{key}) {
				merge(chatFormForIdentityKey(k), rs)
			}
		} else {
			merge(CanonicalCachedJID(rs.ChatJID), rs)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]ChatReadState, 0, len(order))
	for _, chatJID := range order {
		out = append(out, *byChat[chatJID])
	}
	return out, nil
}

// --- Preferences (favourite / mute) ---

// ChatPreferences is one user's favourite/mute row for one chat (Lite's
// user_chat_preferences; muted_until_ms -1 means muted forever).
type ChatPreferences struct {
	ConnectionID string
	DeviceID     string
	ChatJID      string
	IsFavourite  bool
	MutedUntilMs int64
	UpdatedAt    time.Time
}

// SetChatFavourite sets the favourite flag, keeping the mute value.
func (s *Store) SetChatFavourite(ctx context.Context, tenantID string, userID int64, connectionID, deviceID, chatJID string, favourite bool) error {
	fav := 0
	if favourite {
		fav = 1
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO user_chat_preferences (connection_id, user_id, device_id, chat_jid, is_favourite, updated_at, tenant_id)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(connection_id, user_id, device_id, chat_jid) DO UPDATE SET
  is_favourite = excluded.is_favourite,
  updated_at = excluded.updated_at`,
		connectionID, userID, deviceID, chatJID, fav, unix(time.Now().UTC()), tenantID)
	return err
}

// SetChatMute sets muted_until_ms (milliseconds since epoch; -1 =
// muted forever, 0 = unmuted), keeping the favourite flag.
func (s *Store) SetChatMute(ctx context.Context, tenantID string, userID int64, connectionID, deviceID, chatJID string, mutedUntilMs int64) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO user_chat_preferences (connection_id, user_id, device_id, chat_jid, muted_until_ms, updated_at, tenant_id)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(connection_id, user_id, device_id, chat_jid) DO UPDATE SET
  muted_until_ms = excluded.muted_until_ms,
  updated_at = excluded.updated_at`,
		connectionID, userID, deviceID, chatJID, mutedUntilMs, unix(time.Now().UTC()), tenantID)
	return err
}

// GetChatPreferences returns one user's preference row, or ErrNotFound.
func (s *Store) GetChatPreferences(ctx context.Context, tenantID string, userID int64, connectionID, deviceID, chatJID string) (*ChatPreferences, error) {
	var p ChatPreferences
	var fav int64
	var updated int64
	err := s.db.QueryRowContext(ctx, `
SELECT connection_id, device_id, chat_jid, is_favourite, muted_until_ms, updated_at
FROM user_chat_preferences
WHERE tenant_id = ? AND user_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
		tenantID, userID, connectionID, deviceID, chatJID).Scan(
		&p.ConnectionID, &p.DeviceID, &p.ChatJID, &fav, &p.MutedUntilMs, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.IsFavourite = fav != 0
	p.UpdatedAt = fromUnix(updated)
	return &p, nil
}

// ListChatPreferences returns all of one user's preference rows for one
// device (one query for list enrichment).
func (s *Store) ListChatPreferences(ctx context.Context, tenantID string, userID int64, connectionID, deviceID string) ([]ChatPreferences, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT connection_id, device_id, chat_jid, is_favourite, muted_until_ms, updated_at
FROM user_chat_preferences
WHERE tenant_id = ? AND user_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, userID, connectionID, deviceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]ChatPreferences, 0)
	for rows.Next() {
		var p ChatPreferences
		var fav int64
		var updated int64
		if err := rows.Scan(&p.ConnectionID, &p.DeviceID, &p.ChatJID, &fav, &p.MutedUntilMs, &updated); err != nil {
			return nil, err
		}
		p.IsFavourite = fav != 0
		p.UpdatedAt = fromUnix(updated)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListMutedChatKeys returns the scoped chat keys
// (connection::device::chat) the user currently has muted, for the
// muted_keys field of the unified list (Lite's getUserMutedChatKeys).
func (s *Store) ListMutedChatKeys(ctx context.Context, tenantID string, userID int64, nowMs int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT connection_id, device_id, chat_jid FROM user_chat_preferences
WHERE tenant_id = ? AND user_id = ? AND (muted_until_ms = -1 OR muted_until_ms > ?)`,
		tenantID, userID, nowMs)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]string, 0)
	for rows.Next() {
		var conn, device, chat string
		if err := rows.Scan(&conn, &device, &chat); err != nil {
			return nil, err
		}
		out = append(out, conn+"::"+device+"::"+chat)
	}
	return out, rows.Err()
}

// --- Contact avatars ---

// CachedAvatar is one cached contact avatar (Lite's contact_avatars;
// status "ok" carries image bytes, "none" means the JID has no avatar).
type CachedAvatar struct {
	ConnectionID string
	DeviceID     string
	JID          string
	AvatarURL    string
	Image        []byte
	ContentType  string
	Status       string
	UpdatedAt    time.Time
}

// GetCachedAvatar returns the cached avatar row, or ErrNotFound.
func (s *Store) GetCachedAvatar(ctx context.Context, tenantID, connectionID, deviceID, jid string) (*CachedAvatar, error) {
	var a CachedAvatar
	var updated int64
	err := s.db.QueryRowContext(ctx, `
SELECT connection_id, device_id, jid, avatar_url, image_blob, content_type, status, updated_at
FROM contact_avatars
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND jid = ?`,
		tenantID, connectionID, deviceID, jid).Scan(
		&a.ConnectionID, &a.DeviceID, &a.JID, &a.AvatarURL, &a.Image, &a.ContentType, &a.Status, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.UpdatedAt = fromUnix(updated)
	return &a, nil
}

// UpsertCachedAvatar stores (or replaces) one cached avatar row.
func (s *Store) UpsertCachedAvatar(ctx context.Context, tenantID string, a *CachedAvatar) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO contact_avatars (connection_id, device_id, jid, avatar_url, image_blob, content_type, status, updated_at, tenant_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(connection_id, device_id, jid) DO UPDATE SET
  avatar_url = excluded.avatar_url,
  image_blob = excluded.image_blob,
  content_type = excluded.content_type,
  status = excluded.status,
  updated_at = excluded.updated_at,
  tenant_id = excluded.tenant_id`,
		a.ConnectionID, a.DeviceID, a.JID, a.AvatarURL, a.Image, a.ContentType, a.Status, unix(a.UpdatedAt), tenantID)
	return err
}

// DeleteCachedAvatars clears every cached avatar for one
// tenant+connection+device (Lite deleteCachedAvatars after an avatar
// change, scoped to the pair the cache is keyed by).
func (s *Store) DeleteCachedAvatars(ctx context.Context, tenantID, connectionID, deviceID string) error {
	_, err := s.db.ExecContext(ctx, `
DELETE FROM contact_avatars
WHERE tenant_id = ? AND connection_id = ? AND device_id = ?`,
		tenantID, connectionID, deviceID)
	return err
}

// --- Per-connection device cache (R8 + I2) ---

// ConnectionDevice is one device as last seen live on one gateway,
// cached under the tenant that discovered it.
type ConnectionDevice struct {
	TenantID        string
	ConnectionID    string
	DeviceID        string // canonical id (storage JID when known)
	GatewayDeviceID string // the id the gateway lists it under
	JID             string
	DisplayName     string
	PhoneNumber     string
	State           string
	LastSeenAt      time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// UpsertConnectionDevices replaces, in one transaction, every cached
// row of one tenant+connection with the given live list — a device the
// gateway no longer lists is pruned, so the cache cannot keep a
// deleted device (and the R8 gate cannot block on one).
func (s *Store) UpsertConnectionDevices(ctx context.Context, tenantID, connectionID string, devices []ConnectionDevice) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM connection_devices WHERE tenant_id = ? AND connection_id = ?",
			tenantID, connectionID); err != nil {
			return err
		}
		now := time.Now().UTC()
		for _, d := range devices {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO connection_devices (tenant_id, connection_id, device_id, gateway_device_id, jid, display_name, phone_number, state, last_seen_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				tenantID, connectionID, d.DeviceID, d.GatewayDeviceID, d.JID, d.DisplayName, d.PhoneNumber, d.State, unix(d.LastSeenAt), unix(now), unix(now)); err != nil {
				return err
			}
		}
		return nil
	})
}

// UpsertConnectionDevice stores or refreshes one cached device row
// (a single device learned outside a full list refresh, e.g. just
// created on the gateway).
func (s *Store) UpsertConnectionDevice(ctx context.Context, d ConnectionDevice) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO connection_devices (tenant_id, connection_id, device_id, gateway_device_id, jid, display_name, phone_number, state, last_seen_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(tenant_id, connection_id, device_id) DO UPDATE SET
  gateway_device_id = excluded.gateway_device_id,
  jid = excluded.jid,
  display_name = excluded.display_name,
  phone_number = excluded.phone_number,
  state = excluded.state,
  last_seen_at = excluded.last_seen_at,
  updated_at = excluded.updated_at`,
		d.TenantID, d.ConnectionID, d.DeviceID, d.GatewayDeviceID, d.JID, d.DisplayName, d.PhoneNumber, d.State, unix(d.LastSeenAt), unix(now), unix(now))
	return err
}

// ListConnectionDevices returns the cached devices of one
// tenant+connection.
func (s *Store) ListConnectionDevices(ctx context.Context, tenantID, connectionID string) ([]ConnectionDevice, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT tenant_id, connection_id, device_id, gateway_device_id, jid, display_name, phone_number, state, last_seen_at, created_at, updated_at
FROM connection_devices WHERE tenant_id = ? AND connection_id = ? ORDER BY device_id`,
		tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanConnectionDevices(rows)
}

// ListAllConnectionDevices returns every cached device row of one
// connection across tenants (platform scope — the super-admin path).
func (s *Store) ListAllConnectionDevices(ctx context.Context, connectionID string) ([]ConnectionDevice, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT tenant_id, connection_id, device_id, gateway_device_id, jid, display_name, phone_number, state, last_seen_at, created_at, updated_at
FROM connection_devices WHERE connection_id = ? ORDER BY device_id`,
		connectionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanConnectionDevices(rows)
}

// FindDeviceConnection resolves a device id (canonical id, gateway id,
// or JID) to the connection it was last seen on. An empty tenantID
// searches across tenants (platform scope — the super-admin path);
// otherwise only that tenant's rows match.
func (s *Store) FindDeviceConnection(ctx context.Context, tenantID, deviceID string) (*ConnectionDevice, error) {
	var row *sql.Row
	if tenantID == "" {
		row = s.db.QueryRowContext(ctx, `
SELECT tenant_id, connection_id, device_id, gateway_device_id, jid, display_name, phone_number, state, last_seen_at, created_at, updated_at
FROM connection_devices
WHERE device_id = ? OR gateway_device_id = ? OR jid = ?
ORDER BY updated_at DESC LIMIT 1`,
			deviceID, deviceID, deviceID)
	} else {
		row = s.db.QueryRowContext(ctx, `
SELECT tenant_id, connection_id, device_id, gateway_device_id, jid, display_name, phone_number, state, last_seen_at, created_at, updated_at
FROM connection_devices
WHERE tenant_id = ? AND (device_id = ? OR gateway_device_id = ? OR jid = ?)
ORDER BY updated_at DESC LIMIT 1`,
			tenantID, deviceID, deviceID, deviceID)
	}
	d, err := scanConnectionDeviceRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

// FindCachedDevicesByGateway returns every cached device row (across
// tenants and connections) whose gateway slot id matches
// gatewayDeviceID, or whose JID matches jid when jid is non-empty.
// Adoption ownership checks use it to resolve a live device whose JID
// has gone missing (logout/unpaired) back to the mapping recorded
// under that JID while it was paired. Empty keys never match: a
// missing JID must not match every unpaired cache row.
func (s *Store) FindCachedDevicesByGateway(ctx context.Context, gatewayDeviceID, jid string) ([]ConnectionDevice, error) {
	if gatewayDeviceID == "" && jid == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT tenant_id, connection_id, device_id, gateway_device_id, jid, display_name, phone_number, state, last_seen_at, created_at, updated_at
FROM connection_devices
WHERE (gateway_device_id = ? AND ? <> '') OR (jid = ? AND ? <> '')
ORDER BY device_id`,
		gatewayDeviceID, gatewayDeviceID, jid, jid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanConnectionDevices(rows)
}

// CountConnectionDevices counts the cached devices of one
// tenant+connection — the R8 gate input.
func (s *Store) CountConnectionDevices(ctx context.Context, tenantID, connectionID string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM connection_devices WHERE tenant_id = ? AND connection_id = ?",
		tenantID, connectionID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// DeleteConnectionDevices drops every cached row of one
// tenant+connection (connection delete cleanup).
func (s *Store) DeleteConnectionDevices(ctx context.Context, tenantID, connectionID string) error {
	_, err := s.db.ExecContext(ctx,
		"DELETE FROM connection_devices WHERE tenant_id = ? AND connection_id = ?",
		tenantID, connectionID)
	return err
}

// DeleteConnectionDevice drops one cached device row (device delete
// cleanup).
func (s *Store) DeleteConnectionDevice(ctx context.Context, tenantID, connectionID, deviceID string) error {
	_, err := s.db.ExecContext(ctx,
		"DELETE FROM connection_devices WHERE tenant_id = ? AND connection_id = ? AND (device_id = ? OR gateway_device_id = ? OR jid = ?)",
		tenantID, connectionID, deviceID, deviceID, deviceID)
	return err
}

func scanConnectionDevices(rows *sql.Rows) ([]ConnectionDevice, error) {
	out := make([]ConnectionDevice, 0)
	for rows.Next() {
		var d ConnectionDevice
		var lastSeen, created, updated int64
		if err := rows.Scan(&d.TenantID, &d.ConnectionID, &d.DeviceID, &d.GatewayDeviceID, &d.JID, &d.DisplayName, &d.PhoneNumber, &d.State, &lastSeen, &created, &updated); err != nil {
			return nil, err
		}
		d.LastSeenAt = fromUnix(lastSeen)
		d.CreatedAt = fromUnix(created)
		d.UpdatedAt = fromUnix(updated)
		out = append(out, d)
	}
	return out, rows.Err()
}

func scanConnectionDeviceRow(row *sql.Row) (*ConnectionDevice, error) {
	var d ConnectionDevice
	var lastSeen, created, updated int64
	if err := row.Scan(&d.TenantID, &d.ConnectionID, &d.DeviceID, &d.GatewayDeviceID, &d.JID, &d.DisplayName, &d.PhoneNumber, &d.State, &lastSeen, &created, &updated); err != nil {
		return nil, err
	}
	d.LastSeenAt = fromUnix(lastSeen)
	d.CreatedAt = fromUnix(created)
	d.UpdatedAt = fromUnix(updated)
	return &d, nil
}
