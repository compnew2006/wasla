package service

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/blaststop"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Durable STOP file outbox (round 3, Instinct on #262; round 4
// merged-read): when every DB write for an inbound STOP fails, the
// STOP is appended to a JSONL file in the Lite storage directory
// (next to gowa-lite.db) with fsync before ingestion proceeds —
// the opt-out is durable and retryable even with the DB down.
// Replay runs at engine start and on every engine tick ONLY
// (round 6: actor requests never perform STOP maintenance —
// preview/create/opt-out-removal refuse read-only while an
// entry is undrained, so an authorization refusal there is
// zero-write for the whole request): each entry is recorded
// as a pending STOP with
// its ORIGINAL message time and finalized; applied entries are
// removed from the file (rewrite via temp file + rename + fsync),
// unapplied entries are kept, never silently dropped. Replay is
// idempotent (pending PK + fingerprint-deduplicated tombstone +
// stop-time comparison), so a crash mid-replay replays safely and
// a late replay of an old STOP cannot outrank newer consent.
//
// MERGED READ (round 4): suppression never waits for replay to
// succeed. Every suppression check — preview/create analysis, the
// engine send decision and pre-send recheck, the mid-call watcher,
// and the away-reply guard — merges the file entries with the DB
// state at check time, so a STOP whose DB replay is still failing
// blocks exactly like a DB STOP. Round 6: reads are NEVER cached
// by (size, mtime) — every check opens and reads the file in
// full, so a file that becomes unreadable (or is replaced with
// different content) at the same size and mtime is detected on
// the very next watcher/away/decision check. The outbox holds at
// most a handful of undrained STOP records, so a full read per
// check is cheap; correctness (fail-closed) wins over caching.
//
// PARTIAL LAST LINE (round 4): a crash mid-append can leave a
// truncated final line (no trailing newline, unparseable). It
// never poisons earlier entries: valid lines still apply/block,
// the partial tail is quarantined to blast-stop-outbox.corrupt
// (append + fsync, logged as audit) and removed from the outbox,
// and appends first terminate any unterminated tail with a
// newline so a new entry can never concatenate onto a partial
// line. A complete JSON entry missing only its newline still
// applies. Newline-terminated corrupt lines are kept in place
// (never silently dropped) and logged on every replay.
//
// CANCEL/RECOVERY LIMITS (documented, round 4): a file STOP blocks
// future decisions from the moment it is fsynced; it cannot recall
// a message already dispatched to the gateway, and a send already
// inside the gateway call is cancelled only if the sender honors
// context cancellation (else outcome_unknown, never resent). If
// BOTH the DB and the file append fail, ingestion errors for
// redelivery — that is the only path where a STOP is not yet
// durable, and it is never dedup-swallowed.

// UNREADABLE FILE (round 5): a MISSING outbox file means "no file
// STOPs" and is normal. A file that EXISTS but cannot be opened/
// read (permission, a directory squatting on the path, an I/O
// error or partial read mid-file), or that contains a corrupt or
// crash-truncated line not yet quarantined by replay, is an
// explicit ErrBlastStopOutboxUnreadable error on EVERY decision
// path — preview/create analysis, engine decision/recheck/
// watcher, away schedule/fire, opt-out removal. It is never
// silently read as "no records": suppression state is not
// provably complete, so the decision refuses/cancels
// (fail-closed) until replay quarantines the partial tail or an
// operator makes the file readable. Replay itself distinguishes
// the same cases: missing = nothing to do; unreadable =
// unresolved + error, pausing send decisions like an unapplied
// record.
//
// CONSISTENT SNAPSHOT (round 7, Instinct on #267): the round-6
// file -> DB -> file sandwich alone is NOT one snapshot — a STOP
// appended to the file, replayed into the DB, and removed from
// the file entirely between the DB read and the second file read
// falls between the reads. Every suppression decision therefore
// also runs under a generation guard: each STOP-writing path
// (inbound record incl. link learning, file append, replay
// transfer, finalize, manual opt-out add/remove) registers
// in-flight before it writes and bumps the generation when it
// finishes. A decision reads (generation, in-flight) before and
// after its combined file+DB reads and retries while either
// moved or a write is in flight; bounded retries exhausted =
// explicit fail-closed refusal, never a decision on a torn
// snapshot. A STOP whose write completed before the decision
// starts is in the DB or the file the decision reads; one that
// starts or finishes during the decision forces a retry that
// sees it. The sandwich stays as defense in depth inside the
// snapshot. Identity is bound BEFORE event comparison (link
// learned first, identity keys passed to the store), and
// same-event matching is scoped to the explicit (connection,
// device) pair — events from different devices never merge.
//
// CONSISTENT READ (round 6): a STOP moving file -> DB (replay
// commits the DB record, then removes the file entry) must never
// fall between a DB read and a file read. Every combined
// DB+file suppression check therefore sandwiches the DB read
// between two file reads (file -> DB -> file): a STOP present in
// the file at check start is seen by the first file read unless
// replay already removed it, in which case its DB commit already
// landed and the DB read sees it; the second file read catches
// an entry appended during the check. The same sandwich wraps
// preview/create analysis and opt-out removal.
//
// NON-CANONICAL IDENTITY (round 7, Instinct on #267): a record
// that is well-formed JSON but whose identity key cannot be
// canonicalized (key/phone/LID not a plausible phone or numeric
// LID, or key contradicting its phone/LID fields) is CORRUPT,
// not "a STOP for nobody": parseBlastStopOutboxLine rejects it,
// so every read path above refuses with
// ErrBlastStopOutboxUnreadable and replay keeps it unresolved
// for an operator — it is never silently read past while
// blocking no recipient.
//
// UNTERMINATED INVALID RECORD (round 8, Instinct on #268): a
// complete-JSON record with invalid meaning and NO trailing
// newline is NOT quarantined to .corrupt — quarantine preserves
// the bytes but would lift the fail-closed block. Only a
// crash-truncated tail (not valid JSON) is quarantined; a
// complete-but-invalid record stays in the outbox, corrupt and
// decision-refusing, until an operator resolves it. Likewise a
// phone+LID pair without link_evidence is corrupt: individually
// valid identifiers do not prove one person, and replay never
// links identity on assertion alone.
//
// IDENTITY RESTORE + LINK CACHE (round 10, Instinct on #272):
// an evidenced pair may name one identity ONLY in the primary
// key (key=lid:X + phone field, or key=phone + lid field — the
// reader's validated identity set). Replay therefore learns the
// link from that validated set (entry.identityPair), never from
// the two optional fields alone: after the file drains, the
// learned blast_lid_links row keeps suppression binding BOTH
// forms in preview/create/send/watcher even with no prior link
// or cached pair. And every identity-link cache mutation —
// blast_lid_links and cached_messages addressing pairs alike —
// registers under the same generation/in-flight snapshot state
// at the store funnel (store.BeginBlastSuppressionWrite), so a
// link learned/pruned by ordinary ingest can no longer change
// identity expansion outside the guard mid-decision. The
// watcher reads recipient suppression + unresolved-LID as ONE
// decision: one file pass per side, DB reads inside the same
// snapshot, retry-or-refuse on any registered change.
//
// EVIDENCE PROVENANCE (round 15, Instinct on #282): a file
// record's link_evidence flag written before migration 027 has
// unverified provenance — the pair it asserts was never judged
// by the one evidence rule. Such a record keeps its STOP, scope
// (both forms bind suppression fail-closed) and original
// instant across upgrade/restore, but the pair stays UNPROVEN:
// it never resolves identity, lifts the unresolved-LID pause,
// or transfers consent until re-proven by a new evidenced
// event. Records written by current code stamp
// link_evidence_version; only that stamped, evidenced pair is
// trusted (identityPair). Replay of a legacy record learns the
// pair as an unproven candidate link, never an evidenced one.
//
// IDENTITY (round 5): every file-STOP check resolves the recipient
// through the same canonical identity expansion as the DB checks
// (store.BlastIdentityKeys: phone + linked/cached LIDs, and
// LID -> linked phone), so a STOP that exists only in the file
// under a linked LID blocks preview/create, send, watcher, away
// and opt-out removal exactly like a DB STOP under that LID.

const blastStopOutboxFileName = "blast-stop-outbox.jsonl"

// blastLinkEvidenceVersionCurrent is the evidence-rule version
// current writers stamp on an evidenced pair. A record without
// it (pre-027 file) or with an unknown version is unproven.
const blastLinkEvidenceVersionCurrent = 1

// ErrBlastStopOutboxUnreadable: the STOP outbox file exists but
// cannot be read completely (or holds a corrupt/partial line
// replay has not quarantined yet). Fail-closed on every decision
// path (503, same code family as ErrBlastStopOutboxUnresolved);
// never treated as an empty outbox.
var ErrBlastStopOutboxUnreadable = errors.New("lite blast: STOP outbox file cannot be read completely; decisions are paused until it is readable")

func blastStopOutboxUnreadableErr(err error) error {
	return fmt.Errorf("%w: %v", ErrBlastStopOutboxUnreadable, err)
}

// blastStopOutboxEntry is one durable STOP record.
type blastStopOutboxEntry struct {
	TenantID     string `json:"tenant_id"`
	Key          string `json:"key"`
	Keyword      string `json:"keyword"`
	Fingerprint  string `json:"fingerprint"`
	DeviceID     string `json:"device_id"`
	ConnectionID string `json:"connection_id"`
	Phone        string `json:"phone,omitempty"`
	LID          string `json:"lid,omitempty"`
	// LinkEvidence: Phone+LID were learned as a pair from
	// addressing/resolver/existing-link evidence (round 8). A
	// record asserting both without it is corrupt — two
	// individually valid identifiers are not proof of one
	// person, and replay must never link on assertion alone.
	LinkEvidence bool `json:"link_evidence,omitempty"`
	// LinkEvidenceVersion stamps the evidence rule the pair was
	// judged under (round 15). Absent/0 = pre-027 record whose
	// link_evidence provenance is unverified: the pair is a
	// precautionary candidate only, never trusted identity.
	LinkEvidenceVersion int   `json:"link_evidence_version,omitempty"`
	StoppedAtUnix       int64 `json:"stopped_at_unix"`
}

// blastStopOutboxMu serializes appends/replays in-process (the
// single Lite process owns the storage directory).
var blastStopOutboxMu sync.Mutex

// The consistent-snapshot guard (round 7; one atomic composite
// state round 9) lives in the store since round 10, because the
// identity-link cache it must also cover (blast_lid_links +
// cached_messages addressing pairs) is store state mutated by
// ordinary ingest — see store/blast_snapshot.go. These are the
// service-layer names for the same state; registration is
// nestable, so service paths wrapping a store write simply nest
// inside the store funnel's own registration.
func beginBlastStopWrite() func() {
	return store.BeginBlastSuppressionWrite()
}

// blastStopSnapshotState reads (generation, inFlight) as one
// atomic composite state.
func blastStopSnapshotState() (uint64, int64) {
	return store.BlastSuppressionSnapshotState()
}

// blastStopSnapshotAfterFnHook is a test seam (white-box tests
// land a STOP write between the decision read and the final
// snapshot verification); nil in production.
var blastStopSnapshotAfterFnHook func()

// withBlastStopSnapshot runs fn (a combined file+DB suppression
// decision read) until it completes on a stable snapshot: no
// STOP write in flight at either end and no generation change
// across the read. Retries are bounded; exhaustion is an
// explicit fail-closed error (ErrBlastStopOutboxUnresolved),
// never a torn-snapshot decision. fn must not itself perform a
// registered STOP write (decisions only read).
func withBlastStopSnapshot[T any](fn func() (T, error)) (T, error) {
	var zero T
	for attempt := 0; attempt < 50; attempt++ {
		gen, inFlight := blastStopSnapshotState()
		if inFlight > 0 {
			time.Sleep(2 * time.Millisecond)
			continue
		}
		out, err := fn()
		if err != nil {
			return zero, err
		}
		if blastStopSnapshotAfterFnHook != nil {
			blastStopSnapshotAfterFnHook()
		}
		gen2, inFlight2 := blastStopSnapshotState()
		if gen2 == gen && inFlight2 == 0 {
			return out, nil
		}
		time.Sleep(time.Millisecond)
	}
	return zero, ErrBlastStopOutboxUnresolved
}

// blastStopOutboxPath is the outbox file next to the Lite DB, or
// "" for an in-memory DB (no durable storage exists to outbox to;
// DB failure there is unrecoverable by construction and ingestion
// retries instead).
func blastStopOutboxPath(st *store.Store) string {
	if st == nil {
		return ""
	}
	dbPath := st.Path()
	if dbPath == "" || dbPath == ":memory:" {
		return ""
	}
	return filepath.Join(filepath.Dir(dbPath), blastStopOutboxFileName)
}

// appendBlastStopOutbox appends one entry and fsyncs file + dir
// before returning: once this succeeds the STOP survives a crash.
func appendBlastStopOutbox(st *store.Store, entry blastStopOutboxEntry) error {
	defer beginBlastStopWrite()()
	path := blastStopOutboxPath(st)
	if path == "" {
		return os.ErrInvalid
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	blastStopOutboxMu.Lock()
	defer blastStopOutboxMu.Unlock()
	// Crash-truncated partial tail: quarantine it now (audit
	// sidecar) and truncate it away, so this entry never
	// concatenates onto it and it cannot fail-close decisions
	// forever. A complete JSON entry missing only its newline is
	// terminated and kept.
	existing, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		// Exists but unreadable: appending blind could concatenate
		// onto an unknown partial tail. Fail so ingestion retries.
		return readErr
	}
	if readErr == nil && len(existing) > 0 &&
		existing[len(existing)-1] != '\n' {
		tailStart := strings.LastIndexByte(string(existing), '\n') + 1
		tail := strings.TrimSpace(string(existing[tailStart:]))
		if tail != "" {
			// Round 8: only a crash-truncated tail (not valid
			// JSON at all) is quarantined. A complete-JSON record
			// whose meaning is invalid (non-canonical identity,
			// unevidenced pair) stays in the outbox so the
			// fail-closed block remains in force — quarantining
			// it would preserve the record but lift the block.
			if _, ok := parseBlastStopOutboxLine(tail); !ok && !json.Valid([]byte(tail)) {
				// Round 6: any quarantine failure (including
				// the sidecar directory fsync) aborts the
				// append — ingestion retries instead of
				// concatenating onto, or silently dropping,
				// the partial tail.
				if err := quarantineBlastStopPartial(path, tail); err != nil {
					return err
				}
				if err := os.Truncate(path, int64(tailStart)); err != nil {
					return err
				}
			}
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	if info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, info.Size()-1); err != nil {
			_ = f.Close()
			return err
		} else if last[0] != '\n' {
			if _, err := f.Write([]byte{'\n'}); err != nil {
				_ = f.Close()
				return err
			}
		}
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return blastSyncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// blastStopOutboxLine is one physical line plus whether it was
// newline-terminated (an unterminated unparseable LAST line is a
// crash-truncated partial, quarantined — see file header).
type blastStopOutboxLine struct {
	text       string
	terminated bool
}

// blastStopOutboxOpen is the file-open seam (white-box tests
// inject an open/read failure DURING a gateway call — round 7:
// distinct from corrupt content, the watcher must cancel to
// outcome_unknown and never resend; a request already handed to
// the gateway cannot be recalled, only cancelled if the sender
// honors its context). Production is os.Open.
var blastStopOutboxOpen = os.Open

// readBlastStopOutboxLines reads every line without a scanner
// length cap silently truncating the tail.
func readBlastStopOutboxLines(path string) ([]blastStopOutboxLine, error) {
	f, err := blastStopOutboxOpen(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var lines []blastStopOutboxLine
	reader := bufio.NewReader(f)
	for {
		raw, err := reader.ReadString('\n')
		if raw != "" {
			terminated := strings.HasSuffix(raw, "\n")
			if text := strings.TrimSpace(raw); text != "" {
				lines = append(lines, blastStopOutboxLine{text: text, terminated: terminated})
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return lines, nil
			}
			return lines, err
		}
	}
}

// parseBlastStopOutboxLine parses AND identity-validates one
// record (round 7): well-formed JSON whose identity key cannot
// be canonicalized is corrupt (fail-closed everywhere), never a
// STOP that silently blocks nobody. The key must canonicalize
// (phone digits or lid:<digits>); a present phone must be a
// canonicalizable phone, a present LID numeric, and neither may
// contradict the key's own form. Keyword must be present and
// the stop instant non-negative (0 = legacy receipt-time).
func parseBlastStopOutboxLine(text string) (blastStopOutboxEntry, bool) {
	var entry blastStopOutboxEntry
	if err := json.Unmarshal([]byte(text), &entry); err != nil ||
		entry.TenantID == "" || entry.Key == "" ||
		entry.Keyword == "" || entry.StoppedAtUnix < 0 ||
		entry.LinkEvidenceVersion < 0 {
		return blastStopOutboxEntry{}, false
	}
	key, ok := store.CanonicalBlastIdentity(entry.Key)
	if !ok {
		return blastStopOutboxEntry{}, false
	}
	if entry.Phone != "" {
		phone, ok := store.CanonicalBlastPhone(entry.Phone)
		if !ok {
			return blastStopOutboxEntry{}, false
		}
		if !strings.HasPrefix(key, "lid:") && key != phone {
			return blastStopOutboxEntry{}, false
		}
	}
	// Round 9 (Instinct on #270): the identity SET includes the
	// primary key itself. Key=lid:X with a Phone field, or
	// Key=phone with a LID field, asserts the same unevidenced
	// pair as Phone+LID fields together — corrupt without
	// link_evidence, so matching can never treat phone and LID
	// as linked on assertion alone, stored link or not.
	identityForms := map[string]bool{}
	if strings.HasPrefix(key, "lid:") {
		identityForms["lid"] = true
	} else {
		identityForms["phone"] = true
	}
	if entry.Phone != "" {
		identityForms["phone"] = true
	}
	if entry.LID != "" {
		identityForms["lid"] = true
	}
	if identityForms["phone"] && identityForms["lid"] && !entry.LinkEvidence {
		return blastStopOutboxEntry{}, false
	}
	if entry.LID != "" {
		lidKey, ok := store.CanonicalBlastIdentity("lid:" + entry.LID)
		if !ok {
			return blastStopOutboxEntry{}, false
		}
		if strings.HasPrefix(key, "lid:") && key != lidKey {
			return blastStopOutboxEntry{}, false
		}
	}
	return entry, true
}

// blastSyncDir is the directory-fsync seam (tests inject a
// failure to prove quarantine sync errors fail closed).
var blastSyncDir = syncDir

// quarantineBlastStopPartial appends a crash-truncated partial
// line to the .corrupt sidecar (fsync file + fsync directory) as
// its audit record. Round 6: EVERY failure — open, write, file
// fsync, close, and the directory fsync after writing the
// sidecar — is returned as an error and the caller keeps the
// line in the outbox / refuses the decision (fail-closed). A
// quarantine whose directory entry is not durably synced must
// never be reported as done: after a crash the sidecar could
// vanish while the outbox line was already removed, losing the
// only audit record of the partial STOP.
func quarantineBlastStopPartial(path, line string) error {
	sidecar := path + ".corrupt"
	f, err := os.OpenFile(sidecar, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("lite blast: quarantine partial STOP outbox line failed (kept in outbox): %v", err)
		return err
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		_ = f.Close()
		log.Printf("lite blast: quarantine partial STOP outbox line failed (kept in outbox): %v", err)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		log.Printf("lite blast: quarantine partial STOP outbox line fsync failed (kept in outbox): %v", err)
		return err
	}
	if err := f.Close(); err != nil {
		log.Printf("lite blast: quarantine partial STOP outbox line close failed (kept in outbox): %v", err)
		return err
	}
	if err := blastSyncDir(filepath.Dir(path)); err != nil {
		log.Printf("lite blast: quarantine partial STOP outbox line dir-sync failed (kept in outbox, decision refused): %v", err)
		return err
	}
	log.Printf("lite blast: quarantined partial STOP outbox line to %s: %q", sidecar, line)
	return nil
}

// --- Merged read (round 4): file entries at suppression time ---

// blastStopOutboxEntries returns the valid file entries by
// OPENING AND READING THE FILE IN FULL on every call (round 6:
// no (size, mtime) cache — a file that becomes unreadable, or is
// replaced with different content at the same size and mtime,
// must be detected by the next watcher/away/decision check, and
// only an actual open/read proves readability). The outbox holds
// at most a handful of undrained records, so the full read is
// cheap even at the watcher's poll interval.
// Error contract (round 5): a MISSING file is (nil, nil) — no
// file STOPs, normal. A file that exists but cannot be stat'ed/
// opened/read completely, is a directory, or contains a corrupt
// or crash-truncated (partial) line replay has not quarantined
// yet, is an explicit ErrBlastStopOutboxUnreadable — the valid
// entries read so far are returned alongside it, but every
// caller must refuse the decision on the error, never read it as
// "empty". The read runs under the outbox mutex so it can never
// observe a torn append/replay rewrite.
func blastStopOutboxEntries(st *store.Store) ([]blastStopOutboxEntry, error) {
	path := blastStopOutboxPath(st)
	if path == "" {
		return nil, nil
	}
	blastStopOutboxMu.Lock()
	defer blastStopOutboxMu.Unlock()
	return blastStopOutboxEntriesLocked(path)
}

// blastStopOutboxEntriesLocked is blastStopOutboxEntries with the
// outbox mutex already held (replay/append paths).
func blastStopOutboxEntriesLocked(path string) ([]blastStopOutboxEntry, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, blastStopOutboxUnreadableErr(err)
	}
	if info.IsDir() {
		return nil, blastStopOutboxUnreadableErr(
			errors.New("STOP outbox path is a directory"))
	}
	lines, err := readBlastStopOutboxLines(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // drained between stat and open: no records
	}
	if err != nil {
		// Open/read failure or partial read: the entries read so
		// far are NOT a complete suppression state.
		return nil, blastStopOutboxUnreadableErr(err)
	}
	var entries []blastStopOutboxEntry
	corrupt := 0
	for _, line := range lines {
		if entry, ok := parseBlastStopOutboxLine(line.text); ok {
			entries = append(entries, entry)
		} else {
			corrupt++
		}
	}
	if corrupt > 0 {
		// Corrupt newline-terminated lines and an unquarantined
		// partial tail alike: an unparseable STOP record may name
		// anyone, so no decision may proceed on the valid subset.
		// Replay quarantines a partial tail (then this clears);
		// a corrupt complete line stays until an operator acts.
		return entries, blastStopOutboxUnreadableErr(fmt.Errorf(
			"%d corrupt/partial STOP outbox line(s)", corrupt))
	}
	return entries, nil
}

// checkBlastStopOutboxDrained is the READ-ONLY unresolved check
// actor-driven requests (preview/create/opt-out removal) run
// instead of performing STOP maintenance themselves (round 6):
// any undrained valid entry refuses with
// ErrBlastStopOutboxUnresolved, an unreadable/corrupt file with
// ErrBlastStopOutboxUnreadable. Draining is engine maintenance
// (start + every tick), never a side write inside an actor
// request — so an authorization refusal in that request is
// provably zero-write (no campaign, no proof, no STOP
// maintenance, no device cache).
func checkBlastStopOutboxDrained(st *store.Store) error {
	entries, err := blastStopOutboxEntries(st)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return ErrBlastStopOutboxUnresolved
	}
	return nil
}

// entryKeys is every canonical identity key a file entry names
// (its key plus the learned phone/LID pair).
func (e blastStopOutboxEntry) entryKeys() []string {
	seen := map[string]bool{}
	var keys []string
	add := func(raw string) {
		if k, ok := store.CanonicalBlastIdentity(raw); ok && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	add(e.Key)
	if e.LinkEvidence {
		add(e.Phone)
		if e.LID != "" {
			add("lid:" + e.LID)
		}
		return keys
	}
	// Round 9 defense in depth (parse already rejects): without
	// link evidence, emit only the primary key's own form — a
	// Phone field beside a LID key (or vice versa) must not make
	// matching treat the two identities as one person.
	key, _ := store.CanonicalBlastIdentity(e.Key)
	if strings.HasPrefix(key, "lid:") {
		if e.LID != "" {
			add("lid:" + e.LID)
		}
	} else {
		add(e.Phone)
	}
	return keys
}

// identityPair returns the TRUSTED evidenced phone<->LID pair
// from the entry's validated identity set (round 10: entryKeys
// includes the primary key itself, so key=lid:X with only a
// Phone field, and key=phone with only a LID field, both yield
// the pair) — but only when the record stamps the current
// evidence-rule version (round 15). A pre-027 record's
// link_evidence flag has unverified provenance: identityPair
// refuses it, so restore/replay can never upgrade it into a
// trusted link, resolved identity, or consent transfer.
func (e blastStopOutboxEntry) identityPair() (phone, lid string, ok bool) {
	if !e.LinkEvidence || e.LinkEvidenceVersion != blastLinkEvidenceVersionCurrent {
		return "", "", false
	}
	return e.candidatePair()
}

// candidatePair returns the phone<->LID pair the record asserts
// regardless of evidence provenance: trusted when identityPair
// accepts it, otherwise a precautionary candidate that expands
// suppression fail-closed (both forms bind) but resolves
// nothing and lifts nothing until re-proven by a new event.
func (e blastStopOutboxEntry) candidatePair() (phone, lid string, ok bool) {
	if !e.LinkEvidence {
		return "", "", false
	}
	for _, k := range e.entryKeys() {
		if strings.HasPrefix(k, "lid:") {
			lid = strings.TrimPrefix(k, "lid:")
		} else {
			phone = k
		}
	}
	return phone, lid, phone != "" && lid != ""
}

func (e blastStopOutboxEntry) stoppedAt() time.Time {
	if e.StoppedAtUnix == 0 {
		// Legacy entry without a stop instant: receipt-time
		// policy — treated as now at read time, so it blocks
		// until replay stamps it durably.
		return time.Now().UTC()
	}
	return time.Unix(e.StoppedAtUnix, 0).UTC()
}

// blastFileStopVerdict is the file side of one recipient's
// suppression state under the round-15 classification rule:
// liftableAt is the latest file STOP instant consent may lift
// (STOP identity reachable through a proven, unambiguous
// identity, or a current-version evidenced pair in the record
// itself); unliftable reports a file STOP naming the recipient
// only through an unproven/ambiguous link or a pre-027 record's
// unverified pair — it blocks regardless of any opt-in on a
// candidate form. consentPhones are the phone forms whose
// recorded consent may lift liftableAt (resolved phones plus a
// trusted record pair's phone).
type blastFileStopVerdict struct {
	liftableAt    time.Time
	unliftable    bool
	consentPhones []string
}

// blastPairUnambiguousFunc checks a file record's proven pair
// against the DB's current identity state (round 17): proven
// evidence in the record is not enough on its own — a competing
// link learned after the file was written (another phone for the
// LID, or another LID for the phone) makes the identity
// ambiguous, exactly as the DB-side resolution rule
// (resolvedLIDPhone: proven + unique in both directions) would
// judge the drained record. File and DB resolution must agree.
type blastPairUnambiguousFunc func(phone, lid string) (bool, error)

// blastPairChecker is blastPairUnambiguousFunc over the store,
// memoized per pair within one file pass.
func blastPairChecker(ctx context.Context, st *store.Store, tenantID string) blastPairUnambiguousFunc {
	cache := map[[2]string]bool{}
	return func(phone, lid string) (bool, error) {
		key := [2]string{phone, lid}
		if v, ok := cache[key]; ok {
			return v, nil
		}
		v, err := st.BlastPairUnambiguousInDB(ctx, tenantID, phone, lid)
		if err != nil {
			return false, err
		}
		cache[key] = v
		return v, nil
	}
}

func blastFileStopVerdictInEntries(entries []blastStopOutboxEntry,
	tenantID string, full, resolved []string,
	pairUnambiguous blastPairUnambiguousFunc) (blastFileStopVerdict, error) {
	fullSet := map[string]bool{}
	for _, k := range full {
		fullSet[k] = true
	}
	resolvedSet := map[string]bool{}
	var verdict blastFileStopVerdict
	for _, k := range resolved {
		resolvedSet[k] = true
		if !strings.HasPrefix(k, "lid:") {
			verdict.consentPhones = append(verdict.consentPhones, k)
		}
	}
	for _, entry := range entries {
		if entry.TenantID != tenantID {
			continue
		}
		keys := entry.entryKeys()
		names := false
		for _, k := range keys {
			if fullSet[k] {
				names = true
				break
			}
		}
		if !names {
			continue
		}
		primary, _ := store.CanonicalBlastIdentity(entry.Key)
		trustedPhone, trustedLID, trusted := entry.identityPair()
		if trusted {
			// Round 17: the record's proven pair must still be
			// unambiguous against the DB's current links — a
			// competing link learned after the file was written
			// demotes it to unproven for resolution/consent
			// (suppression still binds fail-closed), matching
			// the DB-side rule for the drained record.
			unambiguous, err := pairUnambiguous(trustedPhone, trustedLID)
			if err != nil {
				return blastFileStopVerdict{}, err
			}
			if !unambiguous {
				trusted = false
			}
		}
		// Round 16: a pre-027 record asserting an unproven
		// candidate pair is unliftable WHATEVER its primary key
		// form — the old writer could key a LID-origin STOP by
		// phone, and that phone form is not proven identity, so
		// consent on it must not lift the STOP before re-proof.
		// Round 17: a proven pair demoted by a competing DB link
		// is unliftable the same way until ambiguity clears.
		if _, _, candidate := entry.candidatePair(); candidate && !trusted {
			verdict.unliftable = true
			continue
		}
		liftable := resolvedSet[primary]
		if !liftable && trusted {
			for _, k := range keys {
				if resolvedSet[k] {
					liftable = true
					break
				}
			}
		}
		if !liftable {
			verdict.unliftable = true
			continue
		}
		// Latest liftable file STOP wins; an old redelivered
		// entry never moves it backwards (blaststop core).
		verdict.liftableAt = blaststop.LatestInstant(verdict.liftableAt, entry.stoppedAt())
		if trusted {
			seen := false
			for _, k := range verdict.consentPhones {
				if k == trustedPhone {
					seen = true
				}
			}
			if !seen {
				verdict.consentPhones = append(verdict.consentPhones, trustedPhone)
			}
		}
	}
	return verdict, nil
}

// blastFileStopVerdictForRecipient reads the outbox once and
// classifies its STOPs for one recipient under the store's
// full/resolved identity key sets. A file read error propagates.
func blastFileStopVerdictForRecipient(ctx context.Context, st *store.Store,
	tenantID, phone, jid string) (blastFileStopVerdict, error) {
	full, resolved, err := st.BlastIdentityKeySets(ctx, tenantID, phone, jid)
	if err != nil {
		return blastFileStopVerdict{}, err
	}
	entries, err := blastStopOutboxEntries(st)
	if err != nil {
		return blastFileStopVerdict{}, err
	}
	return blastFileStopVerdictInEntries(entries, tenantID, full, resolved,
		blastPairChecker(ctx, st, tenantID))
}

// blastFileStopVerdicts classifies file STOPs for preview/create
// candidates in one outbox read: per phone, the latest liftable
// file STOP instant and whether an unliftable file STOP binds
// the phone (consent on the candidate form cannot lift it).
func blastFileStopVerdicts(ctx context.Context, st *store.Store,
	tenantID string, phones []string) (map[string]time.Time, map[string]bool, error) {
	liftable := map[string]time.Time{}
	unliftable := map[string]bool{}
	entries, err := blastStopOutboxEntries(st)
	if err != nil {
		return nil, nil, err
	}
	if len(entries) == 0 {
		return liftable, unliftable, nil
	}
	for _, phone := range phones {
		full, resolved, err := st.BlastIdentityKeySets(ctx, tenantID, phone, phone+"@s.whatsapp.net")
		if err != nil {
			return nil, nil, err
		}
		verdict, err := blastFileStopVerdictInEntries(entries, tenantID, full, resolved,
			blastPairChecker(ctx, st, tenantID))
		if err != nil {
			return nil, nil, err
		}
		if !verdict.liftableAt.IsZero() {
			liftable[phone] = verdict.liftableAt
		}
		if verdict.unliftable {
			unliftable[phone] = true
		}
	}
	return liftable, unliftable, nil
}

// blastFileUnresolvedLIDInEntries is the unresolved-LID
// predicate over ONE already-read entries slice (round 10: the
// watcher/engine decision computes recipient suppression and
// unresolved-LID from the same file pass, never two reads that
// could straddle a link-cache change).
func blastFileUnresolvedLIDInEntries(ctx context.Context, st *store.Store,
	entries []blastStopOutboxEntry, tenantID, connectionID, deviceID string) (bool, error) {
	for _, entry := range entries {
		if entry.TenantID != tenantID {
			continue
		}
		// Round 10/15: only a TRUSTED evidenced pair in the
		// validated identity set (primary key included, current
		// evidence version) is resolved/recipient-scoped. A
		// pre-027 record's unverified pair does not lift the
		// pause; a proven DB link still can (checked below).
		// Round 17: the trusted pair must ALSO still be
		// unambiguous against the DB's current links (proven +
		// unique in both directions, the DB-side rule) — a
		// competing link learned after the file was written
		// keeps the device pause, exactly as the drained DB
		// record would; file and DB resolution never disagree.
		if pairPhone, pairLID, paired := entry.identityPair(); paired {
			unambiguous, err := st.BlastPairUnambiguousInDB(ctx, tenantID, pairPhone, pairLID)
			if err != nil {
				return false, err
			}
			if unambiguous {
				continue
			}
			if entry.DeviceID == "" ||
				(entry.DeviceID == deviceID && entry.ConnectionID == connectionID) {
				return true, nil
			}
			continue
		}
		// Round 16: a pre-027 record with an unproven candidate
		// pair pauses the device WHATEVER its key form — the
		// old writer could key a LID-origin STOP by phone, and
		// the phone form must not hide the unresolved LID from
		// the device check before the file drains. A proven,
		// unambiguous DB link for the same pair (re-proof)
		// resolves it recipient-scoped, like the LID-key path.
		if candPhone, candLID, candidate := entry.candidatePair(); candidate {
			resolvedPhone, err := st.BlastPhoneForLID(ctx, tenantID, candLID)
			if err != nil {
				return false, err
			}
			if resolvedPhone == candPhone {
				continue
			}
			if entry.DeviceID == "" ||
				(entry.DeviceID == deviceID && entry.ConnectionID == connectionID) {
				return true, nil
			}
			continue
		}
		key, ok := store.CanonicalBlastIdentity(entry.Key)
		if !ok {
			// Round 7 defense in depth: parse validation makes
			// this unreachable; if it ever happens, refuse the
			// decision instead of skipping a STOP that names
			// nobody canonical.
			return false, blastStopOutboxUnreadableErr(
				errors.New("STOP outbox entry identity key is not canonicalizable"))
		}
		if !strings.HasPrefix(key, "lid:") {
			continue
		}
		phone, err := st.BlastPhoneForLID(ctx, tenantID, strings.TrimPrefix(key, "lid:"))
		if err != nil {
			return false, err
		}
		if phone != "" {
			continue
		}
		if entry.DeviceID == "" ||
			(entry.DeviceID == deviceID && entry.ConnectionID == connectionID) {
			return true, nil
		}
	}
	return false, nil
}

// blastFileUnresolvedLID reports whether a file entry is an
// unresolved LID STOP attributed to this device pair (or unknown
// device, fail closed like the DB rule). Identity resolution is
// the shared one (round 5): a LID paired with a phone in
// blast_lid_links/cached_messages (BlastPhoneForLID) is resolved
// and recipient-scoped, matching the DB rule; a lookup or file
// error propagates so the caller fails closed instead of guessing.
func blastFileUnresolvedLID(ctx context.Context, st *store.Store, tenantID, connectionID, deviceID string) (bool, error) {
	entries, err := blastStopOutboxEntries(st)
	if err != nil {
		return false, err
	}
	return blastFileUnresolvedLIDInEntries(ctx, st, entries, tenantID, connectionID, deviceID)
}

// blastFileSuppressionState is the file side of ONE suppression
// decision (round 10): the recipient's file STOP verdict AND
// the unresolved-LID device state from a SINGLE outbox read
// under a single identity classification — the two halves can
// never come from different file/link states. Callers still run
// it inside the snapshot guard (or the engine's
// generation-checked recheck loop) so the DB half joins the
// same snapshot.
func blastFileSuppressionState(ctx context.Context, st *store.Store,
	tenantID, phone, jid, connectionID, deviceID string) (blastFileStopVerdict, bool, error) {
	full, resolved, err := st.BlastIdentityKeySets(ctx, tenantID, phone, jid)
	if err != nil {
		return blastFileStopVerdict{}, false, err
	}
	entries, err := blastStopOutboxEntries(st)
	if err != nil {
		return blastFileStopVerdict{}, false, err
	}
	verdict, err := blastFileStopVerdictInEntries(entries, tenantID, full, resolved,
		blastPairChecker(ctx, st, tenantID))
	if err != nil {
		return blastFileStopVerdict{}, false, err
	}
	unresolved, err := blastFileUnresolvedLIDInEntries(ctx, st, entries, tenantID, connectionID, deviceID)
	return verdict, unresolved, err
}

// blastFileOptedOut is the merged-read suppression predicate for
// callers outside the store transaction (away reply, watcher):
// a file STOP blocks unless a strictly newer consent is recorded
// in the DB (same timing rule as everywhere) AND the STOP is
// liftable — reachable through a proven identity (round 15: an
// unproven link or pre-027 record pair expands suppression but
// never transfers consent). Every error — file
// unreadable/corrupt, identity expansion, consent lookup —
// propagates so the caller fails closed instead of sending.
func blastFileOptedOut(ctx context.Context, st *store.Store, tenantID, phone, jid string) (bool, error) {
	verdict, err := blastFileStopVerdictForRecipient(ctx, st, tenantID, phone, jid)
	if err != nil {
		return false, err
	}
	return blastFileVerdictOptedOut(ctx, st, tenantID, verdict)
}

// blastFileVerdictOptedOut applies the blaststop decision core
// to one classified file verdict: an unliftable file STOP
// (unproven identity) blocks regardless of consent; a liftable
// one stands unless strictly newer consent is recorded on a
// resolved/trusted phone form. Consent lookups run only when
// they can change the answer, preserving the previous error
// surface exactly.
func blastFileVerdictOptedOut(ctx context.Context, st *store.Store, tenantID string, verdict blastFileStopVerdict) (bool, error) {
	var optIns []blaststop.OptIn
	if !verdict.unliftable && !verdict.liftableAt.IsZero() {
		for _, k := range verdict.consentPhones {
			optedInAt, err := st.LatestBlastOptInAt(ctx, tenantID, k)
			if err != nil {
				return false, err
			}
			optIns = append(optIns, blaststop.OptIn{At: optedInAt, IdentityProven: true})
		}
	}
	return blaststop.Suppressed(
		[]blaststop.Stop{{At: verdict.liftableAt, IdentityProven: !verdict.unliftable}},
		optIns), nil
}

// blastOptedOutConsistent is THE combined DB+file recipient
// suppression check for callers outside a store transaction
// (round 6; away schedule/fire moved to the combined
// recipient+device-pause predicate in round 19): file -> DB ->
// file sandwich, so
// a STOP replaying file -> DB during the check is seen by at
// least one side (see CONSISTENT READ in the file header). Any
// error on either side propagates — the caller fails closed.
// blastConsistentReadHook is a test seam (white-box tests move
// a STOP file -> DB, or append one, between the DB read and the
// second file read); nil in production.
var blastConsistentReadHook func()

func blastOptedOutConsistent(ctx context.Context, st *store.Store, tenantID, phone, jid string) (bool, error) {
	return withBlastStopSnapshot(func() (bool, error) {
		return blastOptedOutSandwich(ctx, st, tenantID, phone, jid)
	})
}

func blastOptedOutSandwich(ctx context.Context, st *store.Store, tenantID, phone, jid string) (bool, error) {
	if optedOut, err := blastFileOptedOut(ctx, st, tenantID, phone, jid); err != nil || optedOut {
		return optedOut, err
	}
	if optedOut, err := st.IsBlastOptedOutForRecipient(ctx, tenantID, phone, jid); err != nil || optedOut {
		return optedOut, err
	}
	if blastConsistentReadHook != nil {
		blastConsistentReadHook()
	}
	return blastFileOptedOut(ctx, st, tenantID, phone, jid)
}

// blastWatcherMidDecisionHook is a test seam (white-box tests
// land an identity-link cache change between the watcher's DB
// recipient read and its DB unresolved-LID read); nil in
// production.
var blastWatcherMidDecisionHook func()

// blastWatcherSuppressedConsistent is the mid-call watcher's
// combined check: recipient suppression AND unresolved-LID
// device pause as ONE consistent decision (round 10). Each file
// side is a single outbox pass (blastFileSuppressionState), the
// DB recipient + unresolved reads sit between the two file
// passes, and the whole sandwich runs inside the snapshot
// guard — which since round 10 also covers every identity-link
// cache mutation (blast_lid_links + cached_messages pairs, at
// the store funnel). Any registered change landing mid-decision
// (STOP write, link learned/pruned, consent) moves the
// generation and forces a retry on the new state; exhaustion
// refuses fail-closed. A stale "not suppressed" verdict from
// mixed identity states is never accepted. Any error
// propagates; the watcher cancels the send context.
func blastWatcherSuppressedConsistent(ctx context.Context, st *store.Store,
	tenantID, phone, jid, connectionID, deviceID string) (bool, error) {
	return withBlastStopSnapshot(func() (bool, error) {
		return blastWatcherSuppressedSandwich(ctx, st, tenantID, phone, jid, connectionID, deviceID)
	})
}

func blastWatcherSuppressedSandwich(ctx context.Context, st *store.Store,
	tenantID, phone, jid, connectionID, deviceID string) (bool, error) {
	fileSide := func() (bool, error) {
		verdict, unresolved, err := blastFileSuppressionState(ctx, st, tenantID, phone, jid, connectionID, deviceID)
		if err != nil || unresolved {
			return unresolved, err
		}
		// File STOP stands unless strictly newer consent on a
		// resolved/trusted phone form (same blaststop decision
		// as blastFileOptedOut).
		return blastFileVerdictOptedOut(ctx, st, tenantID, verdict)
	}
	if suppressed, err := fileSide(); err != nil || suppressed {
		return suppressed, err
	}
	if optedOut, err := st.IsBlastOptedOutForRecipient(ctx, tenantID, phone, jid); err != nil || optedOut {
		return optedOut, err
	}
	if blastWatcherMidDecisionHook != nil {
		blastWatcherMidDecisionHook()
	}
	if unresolved, err := st.BlastUnresolvedLIDOptOut(ctx, tenantID, connectionID, deviceID); err != nil || unresolved {
		return unresolved, err
	}
	return fileSide()
}

// replayBlastStopOutboxFile applies every file-outboxed STOP to
// the DB and removes the applied entries. Quiet when no file
// exists; failures keep their entries for the next replay
// (suppression merges the file meanwhile — round 4). A
// crash-truncated partial last line is quarantined; valid entries
// before it still apply. Returns how many entries were applied.
func replayBlastStopOutboxFile(ctx context.Context, st *store.Store) int {
	applied, _, _ := replayBlastStopOutboxFileStatus(ctx, st)
	return applied
}

// replayBlastStopOutboxFileStatus is replayBlastStopOutboxFile
// plus the unresolved count and an explicit error. FAIL-CLOSED
// (Instinct on #264, completed round 5): while unresolved > 0 or
// err != nil, no preview/create/send decision may succeed —
// merged read still blocks the named recipient as defense in
// depth, but an unapplied or unreadable STOP record means
// suppression state is not provably complete, so decisions refuse
// outright until replay lands or an operator fixes the file.
// A MISSING file is (0, 0, nil): no records, normal. A file that
// exists but cannot be opened/read (permission, directory, I/O
// or partial-read error) is unresolved=1 with
// ErrBlastStopOutboxUnreadable — never "nothing to replay".
// Rewrite/remove/sync failures after applying are likewise
// errors with unresolved >= 1: the file state is not what the
// DB state claims, so decisions pause until a replay drains it.
func replayBlastStopOutboxFileStatus(ctx context.Context, st *store.Store) (int, int, error) {
	defer beginBlastStopWrite()()
	path := blastStopOutboxPath(st)
	if path == "" {
		return 0, 0, nil
	}
	blastStopOutboxMu.Lock()
	defer blastStopOutboxMu.Unlock()
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return 0, 1, blastStopOutboxUnreadableErr(
			errors.New("STOP outbox path is a directory"))
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, 1, blastStopOutboxUnreadableErr(err)
	}
	lines, err := readBlastStopOutboxLines(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil // no outbox file: nothing to replay
	}
	if err != nil {
		return 0, 1, blastStopOutboxUnreadableErr(err)
	}
	if len(lines) == 0 {
		return 0, 0, nil
	}
	var remaining []string
	applied := 0
	changed := false
	corruptRemaining := 0
	var quarantineErr error
	for i, line := range lines {
		entry, ok := parseBlastStopOutboxLine(line.text)
		if !ok {
			if i == len(lines)-1 && !line.terminated && !json.Valid([]byte(line.text)) {
				// Crash mid-append: quarantine the partial
				// tail (audit sidecar), keep applying the
				// valid entries around it.
				if qerr := quarantineBlastStopPartial(path, line.text); qerr == nil {
					changed = true
					continue
				} else {
					// Round 6: quarantine failure (incl. the
					// sidecar directory fsync) is an explicit
					// unresolved error — the line stays and
					// decisions refuse until it lands.
					quarantineErr = blastStopOutboxUnreadableErr(qerr)
				}
			}
			// Corrupt entry: keep it (never silently drop a
			// STOP) and surface it in the log for an operator.
			log.Printf("lite blast: keeping corrupt STOP outbox entry: %q", line.text)
			corruptRemaining++
			remaining = append(remaining, line.text)
			continue
		}
		// Learn the phone<->LID pair BEFORE recording (round 5):
		// the record's first-instant canonicalization expands
		// identity through the link, so a second copy recorded
		// under the other key form is lowered to this entry's
		// earlier instant too. A link failure keeps the entry.
		// Round 10: learn from the validated identity set
		// (primary key included), not the optional fields alone.
		if phone, lid, ok := entry.identityPair(); ok {
			if err := st.LinkBlastLID(ctx, entry.TenantID, phone, lid); err != nil {
				log.Printf("lite blast: STOP outbox replay link failed (kept for retry): %v", err)
				remaining = append(remaining, line.text)
				continue
			}
		} else if phone, lid, ok := entry.candidatePair(); ok {
			// Round 15: pre-027 record — preserve the STOP's
			// scope after the file drains by learning the pair
			// as an UNPROVEN candidate (suppression binds both
			// forms), never as evidenced identity. It resolves
			// nothing and lifts nothing until a new evidenced
			// event re-proves it.
			if err := st.LinkBlastLIDUnproven(ctx, entry.TenantID, phone, lid); err != nil {
				log.Printf("lite blast: STOP outbox replay candidate link failed (kept for retry): %v", err)
				remaining = append(remaining, line.text)
				continue
			}
		}
		stoppedAt := entry.stoppedAt()
		// Round 16: restore preserves origin, scope and instant
		// in BOTH forms for an unproven candidate pair (pre-027
		// record, either key form): the DB gets a STOP row
		// under the phone key AND under lid:<digits>, same
		// device scope and original instant. The LID row keeps
		// the unresolved-device pause and the unliftable
		// classification alive after the file drains (consent
		// on the phone form cannot lift it until re-proof);
		// the phone row keeps the candidate scope even if the
		// unproven link row is later pruned. A trusted pair
		// keeps the single primary-key record — identity is
		// proven, expansion binds both forms.
		recordKeys := []string{entry.Key}
		if candPhone, candLID, candidate := entry.candidatePair(); candidate {
			if _, _, trusted := entry.identityPair(); !trusted {
				recordKeys = []string{candPhone, "lid:" + candLID}
			} else if unambiguous, uerr := st.BlastPairUnambiguousInDB(ctx, entry.TenantID, candPhone, candLID); uerr != nil {
				// Round 17 follow-up: cannot prove the pair is
				// unambiguous against current DB links — keep the
				// entry for retry rather than restoring one form
				// and losing the device pause after drain.
				log.Printf("lite blast: STOP outbox replay ambiguity check failed (kept for retry): %v", uerr)
				remaining = append(remaining, line.text)
				continue
			} else if !unambiguous {
				// Trusted pair, but a competing link makes the
				// identity ambiguous NOW: restore BOTH forms
				// (phone + lid:, same scope/instant, consent
				// supersedes neither) like an unproven candidate,
				// so the DB device check finds the unresolved
				// LID after the file drains — whichever form the
				// record was keyed by. An unambiguous trusted
				// pair keeps the single primary-key record.
				recordKeys = []string{candPhone, "lid:" + candLID}
			}
		}
		replayFailed := false
		for _, recordKey := range recordKeys {
			if err := st.RecordBlastOptOutPendingAtWithKeys(ctx, entry.TenantID, recordKey, entry.Keyword,
				entry.Fingerprint, entry.DeviceID, entry.ConnectionID, stoppedAt, entry.entryKeys()); err != nil {
				log.Printf("lite blast: STOP outbox replay record failed (kept for retry; merged read still blocks): %v", err)
				remaining = append(remaining, line.text)
				replayFailed = true
				break
			}
			finalize := st.FinalizeBlastOptOutPending
			if len(recordKeys) > 1 {
				// Unproven candidate pair: consent on the phone
				// form supersedes neither form before re-proof.
				finalize = st.FinalizeBlastOptOutPendingWithoutSupersede
			}
			if _, err := finalize(ctx, entry.TenantID, recordKey); err != nil {
				log.Printf("lite blast: STOP outbox replay finalize failed (pending row retained): %v", err)
				// The pending row now blocks by stop time; keep the
				// entry so a later replay re-asserts finalization.
				remaining = append(remaining, line.text)
				replayFailed = true
				break
			}
		}
		if replayFailed {
			continue
		}
		applied++
		changed = true
	}
	corruptErr := func() error {
		if quarantineErr != nil {
			return quarantineErr
		}
		if corruptRemaining == 0 {
			return nil
		}
		return blastStopOutboxUnreadableErr(fmt.Errorf(
			"%d corrupt STOP outbox line(s) kept for operator review", corruptRemaining))
	}
	if !changed {
		return 0, len(remaining), corruptErr()
	}
	// Rewrite with only the remaining entries (or remove the file
	// when all applied), atomically: temp file + fsync + rename +
	// dir fsync. A crash before the rename replays applied entries
	// idempotently.
	rewriteErr := func(err error) (int, int, error) {
		log.Printf("lite blast: STOP outbox rewrite/remove failed (decisions paused): %v", err)
		unresolved := len(remaining)
		if unresolved == 0 {
			unresolved = 1
		}
		return applied, unresolved, fmt.Errorf("%w: %v", ErrBlastStopOutboxUnresolved, err)
	}
	if len(remaining) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return rewriteErr(err)
		}
		if err := blastSyncDir(filepath.Dir(path)); err != nil {
			return rewriteErr(err)
		}
		return applied, 0, corruptErr()
	}
	tmp := path + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return rewriteErr(err)
	}
	for _, line := range remaining {
		if _, err := out.WriteString(line + "\n"); err != nil {
			_ = out.Close()
			return rewriteErr(err)
		}
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return rewriteErr(err)
	}
	if err := out.Close(); err != nil {
		return rewriteErr(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return rewriteErr(err)
	}
	if err := blastSyncDir(filepath.Dir(path)); err != nil {
		return rewriteErr(err)
	}
	return applied, len(remaining), corruptErr()
}

// replayBlastStopOutbox is the BlastService seam (engine
// start/tick only, round 6). Callers must refuse the decision
// on unresolved > 0 OR err != nil.
func (s *BlastService) replayBlastStopOutbox(ctx context.Context) (int, error) {
	if s == nil || s.st == nil {
		return 0, nil
	}
	_, unresolved, err := replayBlastStopOutboxFileStatus(ctx, s.st)
	return unresolved, err
}

// blastStopOutboxFingerprint hashes the current STOP file
// entries (round 12). The engine binds its initial decision to
// this fingerprint and re-verifies it inside the decision
// transaction before commit — file-only, no DB access, so it is
// safe while the single-connection store transaction is open.
// Any append/drain/quarantine change moves the fingerprint and
// forces a retry on fresh state.
func blastStopOutboxFingerprint(st *store.Store) (string, error) {
	entries, err := blastStopOutboxEntries(st)
	if err != nil {
		return "", err
	}
	return blastStopOutboxFingerprintOf(entries), nil
}

// blastStopOutboxFingerprintLocked is blastStopOutboxFingerprint
// with blastStopOutboxMu already held (round 13): the engine's
// in-transaction verify runs under the commit guard (the same
// mutex, held across verify+commit), so it must not re-acquire.
func blastStopOutboxFingerprintLocked(st *store.Store) (string, error) {
	path := blastStopOutboxPath(st)
	if path == "" {
		return blastStopOutboxFingerprintOf(nil), nil
	}
	entries, err := blastStopOutboxEntriesLocked(path)
	if err != nil {
		return "", err
	}
	return blastStopOutboxFingerprintOf(entries), nil
}

func blastStopOutboxFingerprintOf(entries []blastStopOutboxEntry) string {
	h := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(h, "%s|%s|%s|%s|%s|%s|%s|%t|%d|%d\n",
			e.TenantID, e.Key, e.Fingerprint, e.DeviceID, e.ConnectionID,
			e.Phone, e.LID, e.LinkEvidence, e.LinkEvidenceVersion, e.StoppedAtUnix)
	}
	return hex.EncodeToString(h.Sum(nil))
}
