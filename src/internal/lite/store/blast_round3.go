package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// Round 3 (Instinct on #262): canonical recipient identity, server
// preview proof records, and STOP-time-aware stop lookups.
//
// ONE canonical identity function names a Blast recipient everywhere
// — preview/creation CSV rows, manual opt-out add/remove, inbound
// STOP keys, and the engine's pre-send check all funnel through
// CanonicalBlastIdentity / CanonicalBlastPhone, so the same person
// written differently ("+966 500…", "00966500…", "966500…@
// s.whatsapp.net", "966500…:12@s.whatsapp.net", "<lid>@lid",
// "lid:<lid>") is the same opt-out key. Phone keys are bare
// international digits; LID keys are 'lid:<digits>'.

// CanonicalBlastIdentity maps any recipient naming form to its
// canonical opt-out key: bare international digits for a phone, or
// 'lid:<digits>' for a LID. ok=false for anything that is neither a
// plausible international phone (7–15 digits, never leading 0 — a
// local-format number is ambiguous without a country and is
// rejected, never guessed) nor a numeric LID.
func CanonicalBlastIdentity(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "lid:") {
		lid := strings.TrimSpace(s[4:])
		if lid != "" && allDigits(lid) {
			return "lid:" + lid, true
		}
		return "", false
	}
	if strings.HasSuffix(lower, "@lid") {
		lid := s[:len(s)-len("@lid")]
		// Strip an AD device suffix ("<lid>:12@lid").
		if i := strings.IndexByte(lid, ':'); i >= 0 {
			lid = lid[:i]
		}
		if lid != "" && allDigits(lid) {
			return "lid:" + lid, true
		}
		return "", false
	}
	if strings.HasSuffix(lower, "@s.whatsapp.net") {
		s = s[:len(s)-len("@s.whatsapp.net")]
		// Strip an AD device suffix ("<phone>:12@s.whatsapp.net").
		if i := strings.IndexByte(s, ':'); i >= 0 {
			s = s[:i]
		}
	} else if strings.Contains(s, "@") {
		return "", false // group/newsletter/other JID: no 1:1 identity
	}
	return CanonicalBlastPhone(s)
}

// CanonicalBlastPhone normalizes an international phone number to
// bare digits: spaces/dashes/parentheses/dots dropped, a leading
// "+" or "00" international prefix removed. The result must be
// 7–15 digits and must not start with 0.
func CanonicalBlastPhone(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	s = strings.NewReplacer(" ", "", "-", "", "(", "", ")", "", ".", "", "\t", "").Replace(s)
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	} else if strings.HasPrefix(s, "00") {
		s = s[2:]
	}
	if len(s) < 7 || len(s) > 15 || strings.HasPrefix(s, "0") || !allDigits(s) {
		return "", false
	}
	return s, true
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return len(s) > 0
}

// blastIdentityKeysTx returns every opt-out key that can name this
// recipient: the canonical phone, 'lid:<digits>' for any LID linked
// to the phone (blast_lid_links or a cached_messages addressing
// pair), and — when the primary key itself is a LID — the linked
// phone. This is the single key expansion preview, opt-out removal,
// and the engine share.
func blastIdentityKeysTx(ctx context.Context, ex blastQuerier, tenantID, phone, jid string) ([]string, error) {
	seen := map[string]bool{}
	var keys []string
	add := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	primary, _ := CanonicalBlastIdentity(phone)
	add(primary)
	if jid != "" {
		if k, ok := CanonicalBlastIdentity(jid); ok {
			add(k)
		}
	}
	// Linked LIDs for the phone form, and the linked phone for a
	// LID form.
	var phones, lids []string
	for _, k := range keys {
		if strings.HasPrefix(k, "lid:") {
			lids = append(lids, strings.TrimPrefix(k, "lid:"))
		} else {
			phones = append(phones, k)
		}
	}
	for _, ph := range phones {
		rows, err := ex.QueryContext(ctx,
			"SELECT lid FROM blast_lid_links WHERE tenant_id = ? AND phone = ?", tenantID, ph)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var lid string
			if err := rows.Scan(&lid); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if d, ok := canonicalLIDDigits(lid); ok {
				add("lid:" + d)
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
		// Cached addressing pairs: a chat/sender pair where one side
		// is this phone JID and the other is a @lid names the same
		// person.
		// Round 12: stored addressing forms vary ("+966…:3@…",
		// "00966…@…", AD suffixes) — match by suffix pattern and
		// canonical-filter in Go, so a form difference can never
		// change the suppression match. The LIKE is a coarse
		// pre-filter only; the canonical equality decides.
		crows, err := ex.QueryContext(ctx, `
SELECT DISTINCT chat_jid, sender_jid FROM cached_messages
WHERE tenant_id = ? AND (chat_jid LIKE ? OR sender_jid LIKE ?)
  AND (chat_jid LIKE '%@lid' OR sender_jid LIKE '%@lid') LIMIT 200`,
			tenantID, "%"+ph+"%@s.whatsapp.net", "%"+ph+"%@s.whatsapp.net")
		if err != nil {
			return nil, err
		}
		for crows.Next() {
			var chat, sender string
			if err := crows.Scan(&chat, &sender); err != nil {
				_ = crows.Close()
				return nil, err
			}
			chatKey, _ := CanonicalBlastIdentity(chat)
			senderKey, _ := CanonicalBlastIdentity(sender)
			if chatKey != ph && senderKey != ph {
				continue
			}
			for _, k := range []string{chatKey, senderKey} {
				if strings.HasPrefix(k, "lid:") {
					add(k)
				}
			}
		}
		if err := crows.Err(); err != nil {
			_ = crows.Close()
			return nil, err
		}
		_ = crows.Close()
	}
	for _, lid := range lids {
		// Cached addressing pairs, reverse direction (round 4):
		// a LID chat whose cached messages pair it with a phone
		// JID names that phone even before a blast_lid_links row
		// exists — the same identity preview/create/send/away all
		// resolve, so a phone-keyed STOP blocks the LID chat's
		// away reply and vice versa.
		crows, err := ex.QueryContext(ctx, `
SELECT DISTINCT chat_jid, sender_jid FROM cached_messages
WHERE tenant_id = ? AND (chat_jid LIKE ? OR sender_jid LIKE ?)
  AND (chat_jid LIKE '%@s.whatsapp.net' OR sender_jid LIKE '%@s.whatsapp.net') LIMIT 200`,
			tenantID, "%"+lid+"%@lid", "%"+lid+"%@lid")
		if err != nil {
			return nil, err
		}
		for crows.Next() {
			var chat, sender string
			if err := crows.Scan(&chat, &sender); err != nil {
				_ = crows.Close()
				return nil, err
			}
			chatKey, _ := CanonicalBlastIdentity(chat)
			senderKey, _ := CanonicalBlastIdentity(sender)
			if chatKey != "lid:"+lid && senderKey != "lid:"+lid {
				continue
			}
			for _, k := range []string{chatKey, senderKey} {
				if k != "" && !strings.HasPrefix(k, "lid:") {
					add(k)
				}
			}
		}
		if err := crows.Err(); err != nil {
			_ = crows.Close()
			return nil, err
		}
		_ = crows.Close()
		rows, err := ex.QueryContext(ctx,
			"SELECT phone FROM blast_lid_links WHERE tenant_id = ? AND lid = ?", tenantID, lid)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var ph string
			if err := rows.Scan(&ph); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if k, ok := CanonicalBlastPhone(ph); ok {
				add(k)
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return keys, nil
}

// BlastIdentityKeys is blastIdentityKeysTx for callers merging
// non-DB suppression records (the STOP file outbox) under the
// same canonical identity expansion.
func (s *Store) BlastIdentityKeys(ctx context.Context, tenantID, phone, jid string) ([]string, error) {
	return blastIdentityKeysTx(ctx, s.db, tenantID, phone, jid)
}

// blastLatestStopTx returns the latest STOP instant naming any of
// keys, across ALL stop records: the opt-out row, a still-pending
// STOP (its ORIGINAL message time, migration 024), and the STOP
// tombstone history. Zero when the recipient never stopped. The
// comparison rule everywhere: the last STOP wins unless a consent
// attestation is STRICTLY newer than this instant.
func blastLatestStopTx(ctx context.Context, ex blastQuerier, tenantID string, keys []string) (time.Time, error) {
	if len(keys) == 0 {
		return time.Time{}, nil
	}
	placeholders := make([]string, len(keys))
	args := []any{tenantID}
	for i, k := range keys {
		placeholders[i] = "?"
		args = append(args, k)
	}
	in := "(" + strings.Join(placeholders, ",") + ")"
	var latest sql.NullInt64
	err := ex.QueryRowContext(ctx, `
SELECT MAX(t) FROM (
  SELECT created_at AS t FROM blast_opt_outs WHERE tenant_id = ? AND phone IN `+in+`
  UNION ALL
  SELECT CASE WHEN stopped_at > 0 THEN stopped_at ELSE created_at END
    FROM blast_opt_out_pending WHERE tenant_id = ? AND phone_key IN `+in+`
  UNION ALL
  SELECT stopped_at FROM blast_stop_history WHERE tenant_id = ? AND phone_key IN `+in+`
)`, append(append(append([]any{}, args...), args...), args...)...).Scan(&latest)
	if err != nil {
		return time.Time{}, err
	}
	if !latest.Valid {
		return time.Time{}, nil
	}
	return fromUnix(latest.Int64), nil
}

// BlastLatestStopTimes returns, per phone, the latest STOP instant
// naming that phone directly or via a linked LID key — opt-out row,
// pending STOP (original message time), and tombstone combined.
// Preview/creation compare each row's opt_in_at against it: the last
// STOP wins unless the attestation is strictly newer, even when the
// opt-out row itself was lifted, and a redelivered OLD stop (its
// original time at/before a newer attestation) never re-blocks.
func (s *Store) BlastLatestStopTimes(ctx context.Context, tenantID string, phones []string) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	for start := 0; start < len(phones); start += 400 {
		end := min(start+400, len(phones))
		chunk := phones[start:end]
		placeholders := make([]string, len(chunk))
		args := []any{tenantID}
		for i, ph := range chunk {
			placeholders[i] = "?"
			args = append(args, ph)
		}
		in := "(" + strings.Join(placeholders, ",") + ")"
		// Direct keys: row + pending + tombstone.
		rows, err := s.db.QueryContext(ctx, `
SELECT k, MAX(t) FROM (
  SELECT phone AS k, created_at AS t FROM blast_opt_outs
    WHERE tenant_id = ? AND phone IN `+in+`
  UNION ALL
  SELECT phone_key, CASE WHEN stopped_at > 0 THEN stopped_at ELSE created_at END
    FROM blast_opt_out_pending WHERE tenant_id = ? AND phone_key IN `+in+`
  UNION ALL
  SELECT phone_key, stopped_at FROM blast_stop_history
    WHERE tenant_id = ? AND phone_key IN `+in+`
) GROUP BY k`, append(append(append([]any{}, args...), args...), args...)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var phone string
			var stopped int64
			if err := rows.Scan(&phone, &stopped); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if at := fromUnix(stopped); at.After(out[phone]) {
				out[phone] = at
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
		// Linked-LID keys for the same chunk.
		lrows, err := s.db.QueryContext(ctx, `
SELECT l.phone, MAX(t) FROM blast_lid_links l JOIN (
  SELECT phone AS k, created_at AS t FROM blast_opt_outs WHERE tenant_id = ?
  UNION ALL
  SELECT phone_key, CASE WHEN stopped_at > 0 THEN stopped_at ELSE created_at END
    FROM blast_opt_out_pending WHERE tenant_id = ?
  UNION ALL
  SELECT phone_key, stopped_at FROM blast_stop_history WHERE tenant_id = ?
) s ON s.k = 'lid:' || l.lid
WHERE l.tenant_id = ? AND l.phone IN `+in+` GROUP BY l.phone`,
			append([]any{tenantID, tenantID, tenantID, tenantID}, args[1:]...)...)
		if err != nil {
			return nil, err
		}
		for lrows.Next() {
			var phone string
			var stopped int64
			if err := lrows.Scan(&phone, &stopped); err != nil {
				_ = lrows.Close()
				return nil, err
			}
			if at := fromUnix(stopped); at.After(out[phone]) {
				out[phone] = at
			}
		}
		if err := lrows.Err(); err != nil {
			_ = lrows.Close()
			return nil, err
		}
		_ = lrows.Close()
		// Cached addressing pairs (round 4 identity parity): a
		// LID-keyed STOP whose LID is paired with this phone only
		// in cached_messages (no blast_lid_links row yet) blocks
		// preview/create exactly like it blocks the engine/away
		// identity expansion.
		jidArgs := []any{tenantID}
		for _, ph := range chunk {
			jidArgs = append(jidArgs, ph+"@s.whatsapp.net")
		}
		jidArgs = append(jidArgs, jidArgs[1:]...)
		prows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT chat_jid, sender_jid FROM cached_messages
WHERE tenant_id = ? AND (chat_jid LIKE '%@lid' OR sender_jid LIKE '%@lid')
  AND (chat_jid IN `+in+` OR sender_jid IN `+in+`)`, jidArgs...)
		if err != nil {
			return nil, err
		}
		type pair struct{ phone, lid string }
		var pairs []pair
		phoneSet := map[string]bool{}
		for _, ph := range chunk {
			phoneSet[ph] = true
		}
		for prows.Next() {
			var chat, sender string
			if err := prows.Scan(&chat, &sender); err != nil {
				_ = prows.Close()
				return nil, err
			}
			var phone, lid string
			for _, side := range []string{chat, sender} {
				k, ok := CanonicalBlastIdentity(side)
				if !ok {
					continue
				}
				if strings.HasPrefix(k, "lid:") {
					lid = k
				} else if phoneSet[k] {
					phone = k
				}
			}
			if phone != "" && lid != "" {
				pairs = append(pairs, pair{phone, lid})
			}
		}
		if err := prows.Err(); err != nil {
			_ = prows.Close()
			return nil, err
		}
		_ = prows.Close()
		for _, pr := range pairs {
			var latest sql.NullInt64
			err := s.db.QueryRowContext(ctx, `
SELECT MAX(t) FROM (
  SELECT created_at AS t FROM blast_opt_outs WHERE tenant_id = ? AND phone = ?
  UNION ALL
  SELECT CASE WHEN stopped_at > 0 THEN stopped_at ELSE created_at END
    FROM blast_opt_out_pending WHERE tenant_id = ? AND phone_key = ?
  UNION ALL
  SELECT stopped_at FROM blast_stop_history WHERE tenant_id = ? AND phone_key = ?
)`, tenantID, pr.lid, tenantID, pr.lid, tenantID, pr.lid).Scan(&latest)
			if err != nil {
				return nil, err
			}
			if latest.Valid {
				if at := fromUnix(latest.Int64); at.After(out[pr.phone]) {
					out[pr.phone] = at
				}
			}
		}
	}
	return out, nil
}

// LatestBlastOptInAt returns the latest recorded consent instant
// for a phone identity (zero when none) — the merged file-STOP
// suppression check compares it against the file stop instant.
func (s *Store) LatestBlastOptInAt(ctx context.Context, tenantID, phone string) (time.Time, error) {
	key, ok := CanonicalBlastIdentity(phone)
	if !ok || strings.HasPrefix(key, "lid:") {
		return time.Time{}, nil
	}
	var optedIn sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		"SELECT opted_in_at FROM blast_opt_ins WHERE tenant_id = ? AND phone = ?",
		tenantID, key).Scan(&optedIn)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	if !optedIn.Valid {
		return time.Time{}, nil
	}
	return fromUnix(optedIn.Int64), nil
}

// --- Server-side preview proof (round 3) ---

// BlastPreviewRecord is one blast_previews row: the stored proof
// that a draft was previewed. Only the token's SHA-256 is stored.
type BlastPreviewRecord struct {
	TenantID        string
	ActorUserID     int64
	DraftHash       string
	DeviceID        string
	ConnectionID    string
	ScheduledAt     *time.Time
	IntervalSeconds int
	CreatedAt       time.Time
	ExpiresAt       time.Time
}

// BlastPreviewTokenHash hashes a raw preview token for storage /
// lookup; the raw token exists only in the preview response and the
// create request.
func BlastPreviewTokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// CreateBlastPreview stores one preview proof record, opportunistically
// dropping the tenant's expired records in the same write. The
// actor's platform super-admin role is re-verified INSIDE the
// same BEGIN IMMEDIATE transaction (round 5): a demotion landing
// during preview refuses the proof write, nothing stored.
func (s *Store) CreateBlastPreview(ctx context.Context, tenantID, token string, rec BlastPreviewRecord) error {
	rec.TenantID = tenantID
	return s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if err := requireBlastSuperAdminTx(ctx, tx, rec.ActorUserID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM blast_previews WHERE tenant_id = ? AND expires_at <= ?",
			rec.TenantID, unix(rec.CreatedAt)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO blast_previews
  (token_hash, tenant_id, actor_user_id, draft_hash, device_id, connection_id, scheduled_at, interval_seconds, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			BlastPreviewTokenHash(token), rec.TenantID, rec.ActorUserID, rec.DraftHash,
			rec.DeviceID, rec.ConnectionID, toUnixPtr(rec.ScheduledAt), rec.IntervalSeconds,
			unix(rec.CreatedAt), unix(rec.ExpiresAt))
		return err
	})
}

// GetBlastPreview returns the preview proof for a raw token under
// tenantID, or ErrNotFound (another tenant's token is
// indistinguishable from a missing one). Actor/expiry/hash
// binding is the caller's check (a mismatch is PREVIEW_STALE,
// never a leak of which part).
func (s *Store) GetBlastPreview(ctx context.Context, tenantID, token string) (*BlastPreviewRecord, error) {
	var rec BlastPreviewRecord
	var created, expires int64
	var scheduled sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
SELECT tenant_id, actor_user_id, draft_hash, device_id, connection_id, scheduled_at, interval_seconds, created_at, expires_at
FROM blast_previews WHERE token_hash = ? AND tenant_id = ?`, BlastPreviewTokenHash(token), tenantID).
		Scan(&rec.TenantID, &rec.ActorUserID, &rec.DraftHash, &rec.DeviceID,
			&rec.ConnectionID, &scheduled, &rec.IntervalSeconds, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rec.ScheduledAt = fromUnixPtr(scheduled)
	rec.CreatedAt, rec.ExpiresAt = fromUnix(created), fromUnix(expires)
	return &rec, nil
}

// canonicalLIDDigits normalizes a stored LID value — bare
// digits, "lid:<digits>", or "<lid>[:device]@lid" — to bare
// digits (round 12). Bare digits in a lid column are a LID,
// never a phone, so CanonicalBlastIdentity alone cannot be
// used on them.
func canonicalLIDDigits(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if allDigits(s) {
		return s, true
	}
	k, ok := CanonicalBlastIdentity(s)
	if !ok || !strings.HasPrefix(k, "lid:") {
		return "", false
	}
	return strings.TrimPrefix(k, "lid:"), true
}
