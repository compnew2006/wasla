package store

import (
	"context"
	"database/sql"
	"errors"
)

// Agent-name attribution (owner order 2026-12-21, migration 029):
// cached_messages.agent_user_id / agent_display_name /
// agent_signature_applied record who manually sent an outgoing
// message, the display-name snapshot at send time, and whether the
// customer-visible signature was applied to the sent text. The
// snapshot is historical: renaming or deactivating the agent never
// rewrites past messages, and rows without a known sender (legacy,
// system, phone-sent) keep 0/'' — no invented names.

// addAgentNameAttribution is migration 029's apply step, guarded
// for partial legacy databases (same shape as migration 027).
func addAgentNameAttribution(tx *sql.Tx) error {
	for _, col := range []struct{ name, ddl string }{
		{"agent_user_id",
			"ALTER TABLE cached_messages ADD COLUMN agent_user_id INTEGER NOT NULL DEFAULT 0"},
		{"agent_display_name",
			"ALTER TABLE cached_messages ADD COLUMN agent_display_name TEXT NOT NULL DEFAULT ''"},
		{"agent_signature_applied",
			"ALTER TABLE cached_messages ADD COLUMN agent_signature_applied INTEGER NOT NULL DEFAULT 0"},
	} {
		if !tableExists(tx, "cached_messages") {
			return nil
		}
		rows, err := tx.Query("PRAGMA table_info(cached_messages)")
		if err != nil {
			return err
		}
		exists := false
		for rows.Next() {
			var cid int
			var name, typ string
			var notNull, pk int
			var dflt any
			if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
				_ = rows.Close()
				return err
			}
			if name == col.name {
				exists = true
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		if exists {
			continue
		}
		if _, err := tx.Exec(col.ddl); err != nil {
			return err
		}
	}
	return nil
}

// StampCachedMessageAgent fills the agent attribution of an
// already-cached message (the live event echo can cache the row
// before the send path records who sent it). Only empty
// attribution is filled — a recorded sender is never overwritten.
// Tenant-scoped; a cross-tenant row is simply not updated.
func (s *Store) StampCachedMessageAgent(ctx context.Context, tenantID, connectionID, deviceID, chatJID, id string, agentUserID int64, agentDisplayName string, signatureApplied bool) error {
	if agentUserID <= 0 || id == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE cached_messages
SET agent_user_id = ?, agent_display_name = ?, agent_signature_applied = ?
WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ? AND id = ?
  AND agent_user_id = 0`,
		agentUserID, agentDisplayName, boolToInt(signatureApplied),
		tenantID, connectionID, deviceID, CanonicalCachedJID(chatJID), id)
	return err
}

// AgentChatActivity is the signature-dedup evidence for one chat:
// the latest inbound message time and the latest agent-attributed
// outgoing message (who, when). Zero values mean none recorded.
type AgentChatActivity struct {
	LastInboundMs int64
	// Latest eligible manual team activity (any agent-attributed
	// outgoing message: signed, skipped, or dedup-unsigned). The
	// 30-minute silence gap is measured from here, so recent
	// unsigned team activity suppresses a repeat signature.
	LastAgentID    int64
	LastAgentMs    int64
	LastAgentFound bool
	// Latest customer-signed message: a one-message skip does not
	// consume the signature slot, so whether a signature is owed
	// keys off the last SIGNED message, separate from the gap
	// clock above.
	LastSignedID    int64
	LastSignedMs    int64
	LastSignedFound bool
}

// AgentChatActivityFor reads the dedup evidence for one chat on one
// device pair, tenant-scoped. Rows cached under the empty
// connection (the send path's request spelling for embedded
// devices) count alongside the resolved pair, matching how
// cacheSentText keys its rows.
func (s *Store) AgentChatActivityFor(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) (AgentChatActivity, error) {
	var out AgentChatActivity
	chatJID = CanonicalCachedJID(chatJID)
	var inbound sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
SELECT MAX(timestamp_ms) FROM cached_messages
WHERE tenant_id = ? AND device_id = ? AND chat_jid = ?
  AND connection_id IN (?, '') AND is_from_me = 0 AND is_revoked = 0`,
		tenantID, deviceID, chatJID, connectionID).Scan(&inbound)
	if err != nil {
		return out, err
	}
	if inbound.Valid {
		out.LastInboundMs = inbound.Int64
	}
	err = s.db.QueryRowContext(ctx, `
SELECT agent_user_id, timestamp_ms FROM cached_messages
WHERE tenant_id = ? AND device_id = ? AND chat_jid = ?
  AND connection_id IN (?, '') AND is_from_me = 1 AND agent_user_id > 0
ORDER BY timestamp_ms DESC, seq DESC LIMIT 1`,
		tenantID, deviceID, chatJID, connectionID).Scan(&out.LastAgentID, &out.LastAgentMs)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.LastAgentFound = true
	err = s.db.QueryRowContext(ctx, `
SELECT agent_user_id, timestamp_ms FROM cached_messages
WHERE tenant_id = ? AND device_id = ? AND chat_jid = ?
  AND connection_id IN (?, '') AND is_from_me = 1 AND agent_user_id > 0
  AND agent_signature_applied = 1
ORDER BY timestamp_ms DESC, seq DESC LIMIT 1`,
		tenantID, deviceID, chatJID, connectionID).Scan(&out.LastSignedID, &out.LastSignedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.LastSignedFound = true
	return out, nil
}
