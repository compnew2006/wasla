package store

import (
	"context"
	"database/sql"
	"errors"
)

// ChatKnownToTenant reports whether Lite already knows this chat for
// this tenant on this (connection, device) pair — the existence half
// of the chats:create permission (migration 030). A chat is "known"
// (existing, so chats:write alone may reply in it) when any of these
// tenant-scoped Lite rows exists for the exact
// (tenant_id, connection_id, device_id, chat_jid) tuple:
//
//   - cached_messages: Lite has seen at least one message in the
//     chat (ingested incoming, or a recorded outgoing send — Blast,
//     away reply, rating prompt and manual sends all cache).
//   - chat_assignments: the lifecycle layer knows the chat (claimed,
//     opened, closed, or auto-assigned on ingest/policy).
//   - chat_sync_state: history sync has visited the chat.
//
// chat_device_states is deliberately NOT proof: DeleteChatData
// leaves that row behind (with deleted_before_ms) while wiping the
// three tables above, so a deleted chat reads as not known —
// reviving it is starting a conversation again and needs
// chats:create, matching the UI where the chat is gone. Pin/block
// state alone likewise never proves a conversation happened.
//
// Limits, stated plainly: this is Lite's own data only. A chat that
// exists on a remote gateway (visible in the gateway's chat list)
// but has never produced a cached message, assignment or sync row
// in Lite reads as new, so a chats:write-only user is refused until
// a chats:create holder (or an incoming message) makes it known.
// Embedded devices are covered separately by the caller: the GOWA
// chat-storage row (VerifyEmbeddedChat) also proves existence,
// because the embedded chat list the UI shows comes from there.
// Tenant isolation is by construction: another tenant's rows for the
// same device/jid never match.
func (s *Store) ChatKnownToTenant(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) (bool, error) {
	chatJID = CanonicalCachedJID(chatJID)
	var found int
	err := s.db.QueryRowContext(ctx, `
SELECT 1 WHERE
  EXISTS (SELECT 1 FROM cached_messages
           WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?)
  OR EXISTS (SELECT 1 FROM chat_assignments
           WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?)
  OR EXISTS (SELECT 1 FROM chat_sync_state
           WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?)
LIMIT 1`,
		tenantID, connectionID, deviceID, chatJID,
		tenantID, connectionID, deviceID, chatJID,
		tenantID, connectionID, deviceID, chatJID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}
