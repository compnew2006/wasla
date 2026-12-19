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
// blastLIDLink is one canonical phone<->LID link.
type blastLIDLink struct{ phone, lid string }

// blastLIDLinksTx returns the tenant's links with BOTH sides
// canonicalized (round 13): stored rows in variant forms
// ("+966…:3@s.whatsapp.net", "00966…", "<lid>:4@lid", "lid:<lid>")
// — written before canonical storage or by any bypass — match
// the canonical lookup keys exactly like canonical rows. Link
// lookups never match the stored value literally again; the
// table is per-tenant learned links, scanned whole.
func blastLIDLinksTx(ctx context.Context, ex blastQuerier, tenantID string) ([]blastLIDLink, error) {
	rows, err := ex.QueryContext(ctx,
		"SELECT phone, lid FROM blast_lid_links WHERE tenant_id = ?", tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []blastLIDLink
	for rows.Next() {
		var phone, lid string
		if err := rows.Scan(&phone, &lid); err != nil {
			return nil, err
		}
		phoneKey, phoneOK := CanonicalBlastIdentity(phone)
		lidDigits, lidOK := canonicalLIDDigits(lid)
		if !phoneOK || strings.HasPrefix(phoneKey, "lid:") || !lidOK {
			continue // unparseable stored form names nobody provably
		}
		out = append(out, blastLIDLink{phone: phoneKey, lid: lidDigits})
	}
	return out, rows.Err()
}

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
	links, err := blastLIDLinksTx(ctx, ex, tenantID)
	if err != nil {
		return nil, err
	}
	for _, ph := range phones {
		for _, link := range links {
			if link.phone == ph {
				add("lid:" + link.lid)
			}
		}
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
		for _, link := range links {
			if link.lid == lid {
				add(link.phone)
			}
		}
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
// blastStopRow is one STOP record with its stored key and the
// canonical identity key it names.
type blastStopRow struct {
	storedKey string
	key       string
	at        int64
}

// blastStopRowsTx scans the tenant's STOP records (opt-out row,
// pending, tombstone) canonicalizing every stored key (round
// 13): a legacy variant-form row binds exactly like a canonical
// one; no suppression lookup matches the stored value literally.
func blastStopRowsTx(ctx context.Context, ex blastQuerier, tenantID string) ([]blastStopRow, error) {
	var out []blastStopRow
	for _, q := range []string{
		`SELECT phone, created_at FROM blast_opt_outs WHERE tenant_id = ?`,
		`SELECT phone_key, CASE WHEN stopped_at > 0 THEN stopped_at ELSE created_at END
		 FROM blast_opt_out_pending WHERE tenant_id = ?`,
		`SELECT phone_key, stopped_at FROM blast_stop_history WHERE tenant_id = ?`,
	} {
		rows, err := ex.QueryContext(ctx, q, tenantID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var stored string
			var at int64
			if err := rows.Scan(&stored, &at); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if key, ok := CanonicalBlastIdentity(stored); ok {
				out = append(out, blastStopRow{storedKey: stored, key: key, at: at})
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

// blastOptInLatestTx returns the latest consent attestation
// naming any phone key in keys, canonical-matching stored rows
// (round 13).
func blastOptInLatestTx(ctx context.Context, ex blastQuerier, tenantID string, keys []string) (int64, string, bool, error) {
	keySet := map[string]bool{}
	for _, k := range keys {
		if !strings.HasPrefix(k, "lid:") {
			keySet[k] = true
		}
	}
	if len(keySet) == 0 {
		return 0, "", false, nil
	}
	rows, err := ex.QueryContext(ctx,
		"SELECT phone, opted_in_at, source FROM blast_opt_ins WHERE tenant_id = ?", tenantID)
	if err != nil {
		return 0, "", false, err
	}
	defer func() { _ = rows.Close() }()
	var latest int64
	var source string
	found := false
	for rows.Next() {
		var stored, src string
		var at int64
		if err := rows.Scan(&stored, &at, &src); err != nil {
			return 0, "", false, err
		}
		if k, ok := CanonicalBlastIdentity(stored); ok && keySet[k] && (!found || at > latest) {
			latest, source, found = at, src, true
		}
	}
	return latest, source, found, rows.Err()
}

func blastLatestStopTx(ctx context.Context, ex blastQuerier, tenantID string, keys []string) (time.Time, error) {
	if len(keys) == 0 {
		return time.Time{}, nil
	}
	keySet := map[string]bool{}
	for _, k := range keys {
		keySet[k] = true
	}
	rows, err := blastStopRowsTx(ctx, ex, tenantID)
	if err != nil {
		return time.Time{}, err
	}
	var latest int64
	for _, row := range rows {
		if keySet[row.key] && row.at > latest {
			latest = row.at
		}
	}
	if latest == 0 {
		return time.Time{}, nil
	}
	return fromUnix(latest), nil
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
	stopRows, err := blastStopRowsTx(ctx, s.db, tenantID)
	if err != nil {
		return nil, err
	}
	latestByKey := map[string]int64{}
	for _, row := range stopRows {
		if row.at > latestByKey[row.key] {
			latestByKey[row.key] = row.at
		}
	}
	for start := 0; start < len(phones); start += 400 {
		end := min(start+400, len(phones))
		chunk := phones[start:end]
		// Direct keys: row + pending + tombstone, canonical-matched.
		for _, ph := range chunk {
			if at, ok := latestByKey[ph]; ok {
				if t := fromUnix(at); t.After(out[ph]) {
					out[ph] = t
				}
			}
		}
		// Linked-LID keys for the same chunk (round 13: canonical
		// link scan — a stored link in variant form binds exactly
		// like a canonical one; no literal stored-value match).
		type pair struct{ phone, lid string }
		var pairs []pair
		phoneSet := map[string]bool{}
		for _, ph := range chunk {
			phoneSet[ph] = true
		}
		links, err := blastLIDLinksTx(ctx, s.db, tenantID)
		if err != nil {
			return nil, err
		}
		for _, link := range links {
			if phoneSet[link.phone] {
				pairs = append(pairs, pair{link.phone, "lid:" + link.lid})
			}
		}
		// Cached addressing pairs (round 4 identity parity): a
		// LID-keyed STOP whose LID is paired with this phone only
		// in cached_messages (no blast_lid_links row yet) blocks
		// preview/create exactly like it blocks the engine/away
		// identity expansion. Round 13: scan distinct 1:1 pairs
		// and canonical-filter — variant stored forms
		// ("+966…:3@…", "<lid>:4@lid") pair identically.
		prows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT chat_jid, sender_jid FROM cached_messages
WHERE tenant_id = ?
  AND (chat_jid LIKE '%@lid' OR sender_jid LIKE '%@lid')
  AND (chat_jid LIKE '%@s.whatsapp.net' OR sender_jid LIKE '%@s.whatsapp.net')`, tenantID)
		if err != nil {
			return nil, err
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
			if at, ok := latestByKey[pr.lid]; ok {
				if t := fromUnix(at); t.After(out[pr.phone]) {
					out[pr.phone] = t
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
	rows, err := s.db.QueryContext(ctx,
		"SELECT phone, opted_in_at FROM blast_opt_ins WHERE tenant_id = ?", tenantID)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = rows.Close() }()
	var latest int64
	for rows.Next() {
		var stored string
		var optedIn int64
		if err := rows.Scan(&stored, &optedIn); err != nil {
			return time.Time{}, err
		}
		if k, ok := CanonicalBlastIdentity(stored); ok && k == key && optedIn > latest {
			latest = optedIn
		}
	}
	if err := rows.Err(); err != nil {
		return time.Time{}, err
	}
	if latest == 0 {
		return time.Time{}, nil
	}
	return fromUnix(latest), nil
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
