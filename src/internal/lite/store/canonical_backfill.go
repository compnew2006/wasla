package store

import (
	"database/sql"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/blaststop"
)

// Round 13 (Instinct on #275, blocker 2): migration 025
// backfills legacy rows stored in variant address forms
// ("+966…:3@s.whatsapp.net", "00966…@s.whatsapp.net",
// "<lid>:4@lid", "lid:<lid>", bare "+966…"/"00966…") to the one
// canonical form every write/lookup now uses. It runs once,
// inside the migration transaction (pre-migration backup hook
// applies), and is idempotent: canonical rows are untouched,
// unparseable values are left exactly as stored (they name
// nobody provably; canonical-filtered lookups already skip
// them), and a variant row colliding with an existing canonical
// row merges into it instead of failing or duplicating —
// suppression state only ever strengthens (latest STOP wins,
// blocked ORs, tombstone max), never weakens.
func backfillCanonicalAddressForms(tx *sql.Tx) error {
	// A partial legacy database may lack some tables entirely
	// (their creating migration is recorded/applied around this
	// one); a missing table has no rows to backfill.
	steps := []struct {
		table string
		step  func(*sql.Tx) error
	}{
		{"blast_lid_links", backfillBlastLIDLinks},
		{"blast_opt_outs", backfillBlastOptOuts},
		{"blast_opt_ins", backfillBlastOptIns},
		{"blast_opt_out_pending", backfillBlastOptOutPending},
		{"blast_stop_history", backfillBlastStopHistory},
		{"cached_messages", backfillCachedMessages},
		{"chat_device_states", backfillChatDeviceStates},
		{"deleted_chats", backfillDeletedChats},
		{"message_reaction_changes", backfillReactionChanges},
		{"chat_sync_state", backfillChatSyncState},
		{"user_chat_read_states", backfillReadStates},
	}
	for _, s := range steps {
		var exists int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master
			WHERE type = 'table' AND name = ?`, s.table).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			continue
		}
		if err := s.step(tx); err != nil {
			return err
		}
	}
	return nil
}

func tableExists(tx *sql.Tx, table string) bool {
	var exists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'table' AND name = ?`, table).Scan(&exists); err != nil {
		return false
	}
	return exists > 0
}

func backfillBlastLIDLinks(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT tenant_id, phone, lid, created_at FROM blast_lid_links`)
	if err != nil {
		return err
	}
	type row struct {
		tenant, phone, lid string
		created            int64
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.tenant, &r.phone, &r.lid, &r.created); err != nil {
			_ = rows.Close()
			return err
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, r := range all {
		phoneKey, phoneOK := CanonicalBlastIdentity(r.phone)
		lidDigits, lidOK := canonicalLIDDigits(r.lid)
		if !phoneOK || strings.HasPrefix(phoneKey, "lid:") || !lidOK {
			continue
		}
		if phoneKey == r.phone && lidDigits == r.lid {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO blast_lid_links
			(tenant_id, phone, lid, created_at) VALUES (?, ?, ?, ?)`,
			r.tenant, phoneKey, lidDigits, r.created); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM blast_lid_links
			WHERE tenant_id = ? AND phone = ? AND lid = ?`,
			r.tenant, r.phone, r.lid); err != nil {
			return err
		}
	}
	return nil
}

// backfillKeyedRows canonicalizes a (tenant_id, key) primary-key
// table: groups naming one canonical key merge to the row with
// the greatest stamp (latest STOP / latest consent), rewritten
// under the canonical key; groups already canonical are
// untouched. Round 14 (Instinct on #277): when unionScope is set
// (STOP tables), the merged row keeps the UNION of every merged
// record's device/connection scope — the latest STOP wins by
// timing, but an older tenant-wide (” scope) or other-device
// STOP is never narrowed by a newer narrower one. Differing
// device scopes union to the tenant-wide ” scope (the single
// scope column cannot name a set; ” is the fail-closed superset
// the unresolved-LID pause already treats as every device).
func backfillKeyedRows(tx *sql.Tx, table, keyCol, stampCol string, columns []string, unionScope bool) error {
	rows, err := tx.Query(`SELECT ` + strings.Join(columns, ", ") + ` FROM ` + table)
	if err != nil {
		return err
	}
	var all [][]any
	for rows.Next() {
		vals := make([]any, len(columns))
		ptrs := make([]any, len(columns))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			_ = rows.Close()
			return err
		}
		all = append(all, vals)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	tenantIdx, keyIdx, stampIdx, deviceIdx, connectionIdx := -1, -1, -1, -1, -1
	for i, c := range columns {
		switch c {
		case "tenant_id":
			tenantIdx = i
		case keyCol:
			keyIdx = i
		case stampCol:
			stampIdx = i
		case "device_id":
			deviceIdx = i
		case "connection_id":
			connectionIdx = i
		}
	}
	type group struct {
		winner  []any
		variant bool
		keys    []string
		scopes  map[[2]string]bool
	}
	groups := map[string]*group{}
	var order []string
	for _, vals := range all {
		tenant, _ := vals[tenantIdx].(string)
		key, _ := vals[keyIdx].(string)
		canonical, ok := CanonicalBlastIdentity(key)
		if !ok {
			continue
		}
		gid := tenant + "\x00" + canonical
		g, seen := groups[gid]
		if !seen {
			g = &group{}
			groups[gid] = g
			order = append(order, gid)
		}
		if key != canonical {
			g.variant = true
		}
		g.keys = append(g.keys, key)
		if unionScope && deviceIdx >= 0 {
			if g.scopes == nil {
				g.scopes = map[[2]string]bool{}
			}
			device, _ := vals[deviceIdx].(string)
			connection, _ := vals[connectionIdx].(string)
			g.scopes[[2]string{device, connection}] = true
		}
		if g.winner == nil || asInt64(vals[stampIdx]) > asInt64(g.winner[stampIdx]) {
			cp := make([]any, len(vals))
			copy(cp, vals)
			cp[keyIdx] = canonical
			g.winner = cp
		}
	}
	for _, gid := range order {
		g := groups[gid]
		if !g.variant {
			continue
		}
		if unionScope && deviceIdx >= 0 && len(g.scopes) > 0 {
			device, connection := unionStopScope(g.scopes)
			g.winner[deviceIdx] = device
			g.winner[connectionIdx] = connection
		}
		tenant, _ := g.winner[tenantIdx].(string)
		for _, key := range g.keys {
			if _, err := tx.Exec(`DELETE FROM `+table+`
				WHERE tenant_id = ? AND `+keyCol+` = ?`, tenant, key); err != nil {
				return err
			}
		}
		placeholders := make([]string, len(columns))
		for i := range placeholders {
			placeholders[i] = "?"
		}
		if _, err := tx.Exec(`INSERT INTO `+table+`
			(`+strings.Join(columns, ", ")+`) VALUES (`+
			strings.Join(placeholders, ", ")+`)`, g.winner...); err != nil {
			return err
		}
	}
	return nil
}

// unionStopScope unions STOP device scopes: any tenant-wide
// (”) scope, or more than one distinct device scope, unions to
// tenant-wide ”; a single device scope stays itself. The union
// itself is the blaststop core the runtime SQL scope merges
// are conformance-tested against, so migration and runtime
// merges can never disagree on narrowing.
func unionStopScope(scopes map[[2]string]bool) (string, string) {
	list := make([]blaststop.Scope, 0, len(scopes))
	for scope := range scopes {
		list = append(list, blaststop.Scope{DeviceID: scope[0], ConnectionID: scope[1]})
	}
	merged := blaststop.MergeScopes(list)
	return merged.DeviceID, merged.ConnectionID
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return 0
}

func backfillBlastOptOuts(tx *sql.Tx) error {
	return backfillKeyedRows(tx, "blast_opt_outs", "phone", "created_at",
		[]string{"tenant_id", "phone", "source", "keyword", "reason",
			"created_at", "device_id", "connection_id"}, true)
}

func backfillBlastOptIns(tx *sql.Tx) error {
	return backfillKeyedRows(tx, "blast_opt_ins", "phone", "opted_in_at",
		[]string{"tenant_id", "phone", "source", "opted_in_at", "recorded_by",
			"created_at", "updated_at", "device_id", "connection_id",
			"csv_row_hash", "uploaded_at"}, false)
}

func backfillBlastOptOutPending(tx *sql.Tx) error {
	return backfillKeyedRows(tx, "blast_opt_out_pending", "phone_key", "stopped_at",
		[]string{"tenant_id", "phone_key", "keyword", "fingerprint",
			"created_at", "device_id", "connection_id", "stopped_at"}, true)
}

func backfillBlastStopHistory(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT id, phone_key FROM blast_stop_history`)
	if err != nil {
		return err
	}
	type row struct {
		id  int64
		key string
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.key); err != nil {
			_ = rows.Close()
			return err
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, r := range all {
		if canonical, ok := CanonicalBlastIdentity(r.key); ok && canonical != r.key {
			if _, err := tx.Exec(`UPDATE blast_stop_history
				SET phone_key = ? WHERE id = ?`, canonical, r.id); err != nil {
				return err
			}
		}
	}
	return nil
}

func backfillCachedMessages(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT rowid, connection_id, device_id, chat_jid, id, sender_jid
		FROM cached_messages`)
	if err != nil {
		return err
	}
	type row struct {
		rowid                  int64
		conn, device, chat, id string
		sender                 string
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.rowid, &r.conn, &r.device, &r.chat, &r.id, &r.sender); err != nil {
			_ = rows.Close()
			return err
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, r := range all {
		chat := CanonicalCachedJID(r.chat)
		sender := CanonicalCachedJID(r.sender)
		if chat == r.chat && sender == r.sender {
			continue
		}
		if chat != r.chat {
			var exists int
			err := tx.QueryRow(`SELECT COUNT(*) FROM cached_messages
				WHERE connection_id = ? AND device_id = ? AND chat_jid = ? AND id = ?`,
				r.conn, r.device, chat, r.id).Scan(&exists)
			if err != nil {
				return err
			}
			if exists > 0 {
				// Same message already stored canonical: fill its
				// blanks from the variant row, OR the revoked flag,
				// then drop the variant duplicate.
				if _, err := tx.Exec(`UPDATE cached_messages SET
					sender_jid = CASE WHEN sender_jid = '' THEN ? ELSE sender_jid END,
					content = CASE WHEN content = '' THEN
						(SELECT content FROM cached_messages WHERE rowid = ?) ELSE content END,
					media_type = CASE WHEN media_type = '' THEN
						(SELECT media_type FROM cached_messages WHERE rowid = ?) ELSE media_type END,
					is_revoked = MAX(is_revoked,
						(SELECT is_revoked FROM cached_messages WHERE rowid = ?))
					WHERE connection_id = ? AND device_id = ? AND chat_jid = ? AND id = ?`,
					sender, r.rowid, r.rowid, r.rowid,
					r.conn, r.device, chat, r.id); err != nil {
					return err
				}
				if _, err := tx.Exec(`DELETE FROM cached_messages WHERE rowid = ?`,
					r.rowid); err != nil {
					return err
				}
				continue
			}
		}
		if _, err := tx.Exec(`UPDATE cached_messages
			SET chat_jid = ?, sender_jid = ? WHERE rowid = ?`,
			chat, sender, r.rowid); err != nil {
			return err
		}
	}
	return nil
}

func backfillChatDeviceStates(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT tenant_id, connection_id, device_id, chat_jid
		FROM chat_device_states`)
	if err != nil {
		return err
	}
	type row struct{ tenant, conn, device, chat string }
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.tenant, &r.conn, &r.device, &r.chat); err != nil {
			_ = rows.Close()
			return err
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, r := range all {
		chat := CanonicalCachedJID(r.chat)
		if chat == r.chat {
			continue
		}
		var exists int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM chat_device_states
			WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			r.tenant, r.conn, r.device, chat).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			if _, err := tx.Exec(`UPDATE chat_device_states SET chat_jid = ?
				WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
				chat, r.tenant, r.conn, r.device, r.chat); err != nil {
				return err
			}
			continue
		}
		// Merge into the canonical row: blocked/pin OR, stamps MAX.
		if _, err := tx.Exec(`UPDATE chat_device_states SET
			is_blocked = MAX(is_blocked, (SELECT is_blocked FROM chat_device_states
				WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?)),
			blocked_at_ms = MAX(blocked_at_ms, (SELECT blocked_at_ms FROM chat_device_states
				WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?)),
			is_pinned = MAX(is_pinned, (SELECT is_pinned FROM chat_device_states
				WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?)),
			cleared_before_ms = MAX(cleared_before_ms, (SELECT cleared_before_ms FROM chat_device_states
				WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?)),
			deleted_before_ms = MAX(deleted_before_ms, (SELECT deleted_before_ms FROM chat_device_states
				WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?))
			WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			r.tenant, r.conn, r.device, r.chat,
			r.tenant, r.conn, r.device, r.chat,
			r.tenant, r.conn, r.device, r.chat,
			r.tenant, r.conn, r.device, r.chat,
			r.tenant, r.conn, r.device, r.chat,
			r.tenant, r.conn, r.device, chat); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM chat_device_states
			WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			r.tenant, r.conn, r.device, r.chat); err != nil {
			return err
		}
	}
	return nil
}

func backfillDeletedChats(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT tenant_id, connection_id, device_id, chat_jid, deleted_at_ms
		FROM deleted_chats`)
	if err != nil {
		return err
	}
	type row struct {
		tenant, conn, device, chat string
		deletedAt                  int64
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.tenant, &r.conn, &r.device, &r.chat, &r.deletedAt); err != nil {
			_ = rows.Close()
			return err
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, r := range all {
		chat := CanonicalCachedJID(r.chat)
		if chat == r.chat {
			continue
		}
		var exists int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM deleted_chats
			WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			r.tenant, r.conn, r.device, chat).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			if _, err := tx.Exec(`UPDATE deleted_chats SET chat_jid = ?
				WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
				chat, r.tenant, r.conn, r.device, r.chat); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(`UPDATE deleted_chats
			SET deleted_at_ms = MAX(deleted_at_ms, ?)
			WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			r.deletedAt, r.tenant, r.conn, r.device, chat); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM deleted_chats
			WHERE tenant_id = ? AND connection_id = ? AND device_id = ? AND chat_jid = ?`,
			r.tenant, r.conn, r.device, r.chat); err != nil {
			return err
		}
	}
	return nil
}

func backfillReactionChanges(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT rowid, connection_id, device_id, chat_jid,
		message_id, actor, sender_jid, timestamp_ms FROM message_reaction_changes`)
	if err != nil {
		return err
	}
	type row struct {
		rowid                          int64
		conn, device, chat, msg, actor string
		sender                         string
		ts                             int64
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.rowid, &r.conn, &r.device, &r.chat, &r.msg,
			&r.actor, &r.sender, &r.ts); err != nil {
			_ = rows.Close()
			return err
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, r := range all {
		chat := CanonicalCachedJID(r.chat)
		actor := CanonicalCachedJID(r.actor)
		sender := CanonicalCachedJID(r.sender)
		if chat == r.chat && actor == r.actor && sender == r.sender {
			continue
		}
		var otherRowid sql.NullInt64
		var otherTs sql.NullInt64
		err := tx.QueryRow(`SELECT rowid, timestamp_ms FROM message_reaction_changes
			WHERE connection_id = ? AND device_id = ? AND chat_jid = ?
			  AND message_id = ? AND actor = ? AND rowid != ?`,
			r.conn, r.device, chat, r.msg, actor, r.rowid).Scan(&otherRowid, &otherTs)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if otherRowid.Valid {
			// Newest change wins (RecordReactionChange semantics).
			drop := r.rowid
			if r.ts > otherTs.Int64 {
				drop = otherRowid.Int64
				if _, err := tx.Exec(`DELETE FROM message_reaction_changes WHERE rowid = ?`,
					drop); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE message_reaction_changes
					SET chat_jid = ?, actor = ?, sender_jid = ? WHERE rowid = ?`,
					chat, actor, sender, r.rowid); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.Exec(`DELETE FROM message_reaction_changes WHERE rowid = ?`,
				drop); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(`UPDATE message_reaction_changes
			SET chat_jid = ?, actor = ?, sender_jid = ? WHERE rowid = ?`,
			chat, actor, sender, r.rowid); err != nil {
			return err
		}
	}
	return nil
}

func backfillChatSyncState(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT connection_id, device_id, chat_jid FROM chat_sync_state`)
	if err != nil {
		return err
	}
	type row struct{ conn, device, chat string }
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.conn, &r.device, &r.chat); err != nil {
			_ = rows.Close()
			return err
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, r := range all {
		chat := CanonicalCachedJID(r.chat)
		if chat == r.chat {
			continue
		}
		var exists int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM chat_sync_state
			WHERE connection_id = ? AND device_id = ? AND chat_jid = ?`,
			r.conn, r.device, chat).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			if _, err := tx.Exec(`UPDATE chat_sync_state SET chat_jid = ?
				WHERE connection_id = ? AND device_id = ? AND chat_jid = ?`,
				chat, r.conn, r.device, r.chat); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(`UPDATE chat_sync_state SET
			has_messages = MAX(COALESCE(has_messages, 0), COALESCE(
				(SELECT has_messages FROM chat_sync_state
				 WHERE connection_id = ? AND device_id = ? AND chat_jid = ?), 0)),
			last_message_ms = MAX(last_message_ms,
				(SELECT last_message_ms FROM chat_sync_state
				 WHERE connection_id = ? AND device_id = ? AND chat_jid = ?)),
			needs_catchup = MAX(needs_catchup,
				(SELECT needs_catchup FROM chat_sync_state
				 WHERE connection_id = ? AND device_id = ? AND chat_jid = ?))
			WHERE connection_id = ? AND device_id = ? AND chat_jid = ?`,
			r.conn, r.device, r.chat, r.conn, r.device, r.chat,
			r.conn, r.device, r.chat, r.conn, r.device, chat); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM chat_sync_state
			WHERE connection_id = ? AND device_id = ? AND chat_jid = ?`,
			r.conn, r.device, r.chat); err != nil {
			return err
		}
	}
	return nil
}

func backfillReadStates(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT connection_id, user_id, device_id, chat_jid
		FROM user_chat_read_states`)
	if err != nil {
		return err
	}
	type row struct {
		conn, device, chat string
		userID             int64
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.conn, &r.userID, &r.device, &r.chat); err != nil {
			_ = rows.Close()
			return err
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, r := range all {
		chat := CanonicalCachedJID(r.chat)
		if chat == r.chat {
			continue
		}
		var exists int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM user_chat_read_states
			WHERE connection_id = ? AND user_id = ? AND device_id = ? AND chat_jid = ?`,
			r.conn, r.userID, r.device, chat).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			if _, err := tx.Exec(`UPDATE user_chat_read_states SET chat_jid = ?
				WHERE connection_id = ? AND user_id = ? AND device_id = ? AND chat_jid = ?`,
				chat, r.conn, r.userID, r.device, r.chat); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(`UPDATE user_chat_read_states SET
			last_read_seq = MAX(last_read_seq,
				(SELECT last_read_seq FROM user_chat_read_states
				 WHERE connection_id = ? AND user_id = ? AND device_id = ? AND chat_jid = ?)),
			manual_unread = MAX(manual_unread,
				(SELECT manual_unread FROM user_chat_read_states
				 WHERE connection_id = ? AND user_id = ? AND device_id = ? AND chat_jid = ?))
			WHERE connection_id = ? AND user_id = ? AND device_id = ? AND chat_jid = ?`,
			r.conn, r.userID, r.device, r.chat,
			r.conn, r.userID, r.device, r.chat,
			r.conn, r.userID, r.device, chat); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM user_chat_read_states
			WHERE connection_id = ? AND user_id = ? AND device_id = ? AND chat_jid = ?`,
			r.conn, r.userID, r.device, r.chat); err != nil {
			return err
		}
	}
	return nil
}

// repairStopScopesAndBackfill is migration 026 (round 14): a
// database that already ran the pre-fix migration 025 may have
// merged STOP records keeping only the newest scope. The STOP
// tombstone history retains every STOP's device/connection, so
// the union scope is recoverable: re-run the canonical backfill
// (idempotent; also canonicalizes variant rows written since
// 025), then widen each surviving opt-out/pending row's scope to
// the union of its own scope and every history scope naming the
// same canonical key. Widening is fail-closed only (” pauses
// every device for an unresolved LID until link/operator
// review); it never narrows and never creates a STOP row.
func repairStopScopesAndBackfill(tx *sql.Tx) error {
	if err := backfillCanonicalAddressForms(tx); err != nil {
		return err
	}
	if !tableExists(tx, "blast_stop_history") {
		return nil
	}
	type scopeKey struct{ tenant, key string }
	historyScopes := map[scopeKey]map[[2]string]bool{}
	rows, err := tx.Query(
		"SELECT tenant_id, phone_key, device_id, connection_id FROM blast_stop_history")
	if err != nil {
		return err
	}
	for rows.Next() {
		var tenant, stored, device, connection string
		if err := rows.Scan(&tenant, &stored, &device, &connection); err != nil {
			_ = rows.Close()
			return err
		}
		key, ok := CanonicalBlastIdentity(stored)
		if !ok {
			continue
		}
		sk := scopeKey{tenant, key}
		if historyScopes[sk] == nil {
			historyScopes[sk] = map[[2]string]bool{}
		}
		historyScopes[sk][[2]string{device, connection}] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, table := range []struct{ name, keyCol string }{
		{"blast_opt_outs", "phone"},
		{"blast_opt_out_pending", "phone_key"},
	} {
		if !tableExists(tx, table.name) {
			continue
		}
		trows, err := tx.Query(`SELECT tenant_id, ` + table.keyCol +
			`, device_id, connection_id FROM ` + table.name)
		if err != nil {
			return err
		}
		type rowScope struct {
			tenant, stored, device, connection string
		}
		var existing []rowScope
		for trows.Next() {
			var r rowScope
			if err := trows.Scan(&r.tenant, &r.stored, &r.device, &r.connection); err != nil {
				_ = trows.Close()
				return err
			}
			existing = append(existing, r)
		}
		if err := trows.Err(); err != nil {
			_ = trows.Close()
			return err
		}
		_ = trows.Close()
		for _, r := range existing {
			key, ok := CanonicalBlastIdentity(r.stored)
			if !ok {
				continue
			}
			scopes := map[[2]string]bool{{r.device, r.connection}: true}
			for scope := range historyScopes[scopeKey{r.tenant, key}] {
				scopes[scope] = true
			}
			device, connection := unionStopScope(scopes)
			if device == r.device && connection == r.connection {
				continue
			}
			if _, err := tx.Exec(`UPDATE `+table.name+`
				SET device_id = ?, connection_id = ?
				WHERE tenant_id = ? AND `+table.keyCol+` = ?`,
				device, connection, r.tenant, r.stored); err != nil {
				return err
			}
		}
	}
	return nil
}

// addLinkEvidenceProvenance is migration 027's apply step:
// provenance columns, guarded for partial legacy databases
// missing a table (and idempotent if a column already exists).
func addLinkEvidenceProvenance(tx *sql.Tx) error {
	for _, col := range []struct{ table, name, ddl string }{
		{"blast_lid_links", "evidence",
			"ALTER TABLE blast_lid_links ADD COLUMN evidence TEXT NOT NULL DEFAULT ''"},
		{"cached_messages", "pair_evidence",
			"ALTER TABLE cached_messages ADD COLUMN pair_evidence INTEGER NOT NULL DEFAULT 0"},
		{"cached_messages", "sender_alt_jid",
			"ALTER TABLE cached_messages ADD COLUMN sender_alt_jid TEXT NOT NULL DEFAULT ''"},
	} {
		if !tableExists(tx, col.table) {
			continue
		}
		rows, err := tx.Query("PRAGMA table_info(" + col.table + ")")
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

// addPendingAwayClaimedAt is migration 028's apply step: the
// claimed_at column on pending_away_replies, guarded for partial
// legacy databases missing the table (and idempotent if the
// column already exists).
func addPendingAwayClaimedAt(tx *sql.Tx) error {
	if !tableExists(tx, "pending_away_replies") {
		return nil
	}
	rows, err := tx.Query("PRAGMA table_info(pending_away_replies)")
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
		if name == "claimed_at" {
			exists = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if exists {
		return nil
	}
	_, err = tx.Exec(
		"ALTER TABLE pending_away_replies ADD COLUMN claimed_at INTEGER NOT NULL DEFAULT 0")
	return err
}
