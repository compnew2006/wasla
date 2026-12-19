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

// blastIdentityExpander is the tenant's evidenced phone<->LID
// identity graph (blast_lid_links + cached addressing pairs),
// loaded once and canonicalized on every side (round 14: no
// literal LIKE pre-filter — a pair stored bare ("9665…",
// "<lid>") or in any variant spelling expands exactly like a
// canonical JID pair; only evidenced pairs expand, never a
// guess).
//
// Evidence quality (round 14 follow-up, Instinct on #278): a
// cached pair is evidence ONLY on an INCOMING 1:1 row, where
// chat and sender address the same remote party in two forms
// (whatsmeow SenderAlt addressing captured into sender_jid).
// An OUTGOING row's chat is the recipient and its sender is
// the device owner — different parties — so outgoing
// chat+sender NEVER creates a link. blast_lid_links rows are
// written only from evidenced pairs (inbound STOP addressing
// with consistent forms, SenderAlt, whatsmeow LID-store
// resolver, validated STOP-outbox identity set).
//
// Ambiguity: a LID with multiple candidate phones (or a phone
// with multiple candidate LIDs) is UNRESOLVED. Suppression
// expansion still includes every candidate (fail-closed: a
// STOP/block on any form blocks every candidate form), but
// identity resolution never picks the first candidate —
// BlastPhoneForLID answers "" and the unresolved-LID pause
// stays up. Non-suppression matching (read state / preview)
// uses expandResolved, which only follows unambiguous pairs.
type blastIdentityExpander struct {
	byPhone map[string][]string // phone -> lid digits
	byLID   map[string][]string // lid digits -> phones
}

func loadBlastIdentityExpander(ctx context.Context, ex blastQuerier, tenantID string) (*blastIdentityExpander, error) {
	e := &blastIdentityExpander{
		byPhone: map[string][]string{},
		byLID:   map[string][]string{},
	}
	add := func(phone, lid string) {
		for _, existing := range e.byPhone[phone] {
			if existing == lid {
				return
			}
		}
		e.byPhone[phone] = append(e.byPhone[phone], lid)
		e.byLID[lid] = append(e.byLID[lid], phone)
	}
	links, err := blastLIDLinksTx(ctx, ex, tenantID)
	if err != nil {
		return nil, err
	}
	for _, link := range links {
		add(link.phone, link.lid)
	}
	// Incoming rows only: outgoing chat (recipient) + sender
	// (device owner) are different parties, never link evidence.
	rows, err := ex.QueryContext(ctx, `
SELECT DISTINCT chat_jid, sender_jid FROM cached_messages
WHERE tenant_id = ? AND is_from_me = 0`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var chat, sender string
		if err := rows.Scan(&chat, &sender); err != nil {
			return nil, err
		}
		chatKey, chatOK := CanonicalBlastIdentity(chat)
		senderKey, senderOK := CanonicalBlastIdentity(sender)
		if !chatOK || !senderOK {
			continue
		}
		chatLID := strings.HasPrefix(chatKey, "lid:")
		senderLID := strings.HasPrefix(senderKey, "lid:")
		if chatLID == senderLID {
			continue // not a phone<->LID pair
		}
		if chatLID {
			add(senderKey, strings.TrimPrefix(chatKey, "lid:"))
		} else {
			add(chatKey, strings.TrimPrefix(senderKey, "lid:"))
		}
	}
	return e, rows.Err()
}

// expand returns every identity key naming the same person as
// the given canonical keys (the keys themselves plus evidenced
// linked forms, transitive closure — the same expansion
// preview/create/send/away share).
func (e *blastIdentityExpander) expand(keys []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, k := range keys {
		add(k)
	}
	// Transitive closure: under ambiguity a STOP/block recorded
	// under one candidate phone must bind the co-candidate too
	// (phone -> LID -> co-candidate phone), fail-closed.
	for i := 0; i < len(out); i++ {
		k := out[i]
		if strings.HasPrefix(k, "lid:") {
			for _, phone := range e.byLID[strings.TrimPrefix(k, "lid:")] {
				add(phone)
			}
		} else {
			for _, lid := range e.byPhone[k] {
				add("lid:" + lid)
			}
		}
	}
	return out
}

// expandResolved is expand restricted to unambiguous pairs: a
// phone<->LID link is followed only when the LID has exactly
// one candidate phone AND that phone has exactly one candidate
// LID. Used where merging two people's state would be wrong
// (read state / last-message preview); suppression uses the
// fail-closed expand instead.
func (e *blastIdentityExpander) expandResolved(keys []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, k := range keys {
		add(k)
	}
	for _, k := range keys {
		if strings.HasPrefix(k, "lid:") {
			lid := strings.TrimPrefix(k, "lid:")
			if phones := e.byLID[lid]; len(phones) == 1 && len(e.byPhone[phones[0]]) == 1 {
				add(phones[0])
			}
		} else {
			if lids := e.byPhone[k]; len(lids) == 1 && len(e.byLID[lids[0]]) == 1 {
				add("lid:" + lids[0])
			}
		}
	}
	return out
}

func blastIdentityKeysTx(ctx context.Context, ex blastQuerier, tenantID, phone, jid string) ([]string, error) {
	var keys []string
	if primary, ok := CanonicalBlastIdentity(phone); ok {
		keys = append(keys, primary)
	}
	if jid != "" {
		if k, ok := CanonicalBlastIdentity(jid); ok {
			keys = append(keys, k)
		}
	}
	expander, err := loadBlastIdentityExpander(ctx, ex, tenantID)
	if err != nil {
		return nil, err
	}
	return expander.expand(keys), nil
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
		// Linked-LID keys for the same chunk (round 14: evidenced
		// identity expander, canonical on every side, no literal
		// LIKE pre-filter — bare/variant stored pairs bind too).
		expander, err := loadBlastIdentityExpander(ctx, s.db, tenantID)
		if err != nil {
			return nil, err
		}
		for _, ph := range chunk {
			// Every expanded key (linked LID and, under
			// ambiguity, co-candidate phones): preview/create
			// must see the same latest STOP the send decision's
			// identity expansion sees.
			for _, k := range expander.expand([]string{ph}) {
				if at, ok := latestByKey[k]; ok {
					if t := fromUnix(at); t.After(out[ph]) {
						out[ph] = t
					}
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
