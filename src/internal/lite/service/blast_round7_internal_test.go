package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"time"

	"github.com/stretchr/testify/require"
)

// Round 7 (Instinct on #267) white-box tests, part 1: a STOP
// record that is well-formed JSON but whose identity key cannot
// be canonicalized must fail closed on EVERY read/check path —
// never be read past while blocking no recipient. Fake data
// only; Blast stays gate-locked.

func TestBlastRound7NonCanonicalStopIdentityFailClosed(t *testing.T) {
	ctx := context.Background()
	st, tenantID, dir := round6Store(t)
	path := filepath.Join(dir, blastStopOutboxFileName)
	phone := "966500000001"

	bad := []string{
		// Key not canonicalizable at all.
		`{"tenant_id":"` + tenantID + `","key":"not-a-phone!!","keyword":"stop","fingerprint":"fp-bad-1","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}`,
		// Local-format key (leading 0, ambiguous country).
		`{"tenant_id":"` + tenantID + `","key":"0500000001","keyword":"stop","fingerprint":"fp-bad-2","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}`,
		// Group JID key: no 1:1 identity.
		`{"tenant_id":"` + tenantID + `","key":"120363000000000000@g.us","keyword":"stop","fingerprint":"fp-bad-3","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}`,
		// Canonical key but non-canonicalizable phone field.
		`{"tenant_id":"` + tenantID + `","key":"` + phone + `","keyword":"stop","fingerprint":"fp-bad-4","phone":"call-me","stopped_at_unix":1700000000}`,
		// Canonical key contradicted by its phone field.
		`{"tenant_id":"` + tenantID + `","key":"` + phone + `","keyword":"stop","fingerprint":"fp-bad-5","phone":"966500000002","stopped_at_unix":1700000000}`,
		// LID key contradicted by its LID field.
		`{"tenant_id":"` + tenantID + `","key":"lid:123456789","keyword":"stop","fingerprint":"fp-bad-6","lid":"987654321","stopped_at_unix":1700000000}`,
		// Non-numeric LID field.
		`{"tenant_id":"` + tenantID + `","key":"lid:123456789","keyword":"stop","fingerprint":"fp-bad-7","lid":"abc","stopped_at_unix":1700000000}`,
	}
	for _, line := range bad {
		if _, ok := parseBlastStopOutboxLine(line); ok {
			t.Fatalf("non-canonical STOP identity parsed as valid: %s", line)
		}
	}

	// Every decision read path refuses with the explicit
	// unreadable error while such a record sits in the file.
	require.NoError(t, os.WriteFile(path, []byte(bad[0]+"\n"), 0o600))
	_, err := blastStopOutboxEntries(st)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "entries read refuses")
	require.ErrorIs(t, checkBlastStopOutboxDrained(st), ErrBlastStopOutboxUnreadable,
		"actor drained check refuses")
	_, _, ferr := blastFileStopVerdicts(ctx, st, tenantID, []string{phone})
	require.ErrorIs(t, ferr,
		ErrBlastStopOutboxUnreadable, "preview/create stop verdicts refuse")
	_, err = blastFileUnresolvedLID(ctx, st, tenantID, "", "1111111111@s.whatsapp.net")
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "unresolved-LID check refuses")
	_, err = blastFileStopVerdictForRecipient(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "recipient file check refuses")
	_, err = blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "away consistent check refuses")
	_, err = blastWatcherSuppressedConsistent(ctx, st, tenantID, phone,
		phone+"@s.whatsapp.net", "", "1111111111@s.whatsapp.net")
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "watcher consistent check refuses")

	// Replay keeps it unresolved with the explicit error and
	// does NOT drop or apply it.
	applied, unresolved, err := replayBlastStopOutboxFileStatus(ctx, st)
	require.Zero(t, applied)
	require.Positive(t, unresolved, "replay keeps non-canonical record unresolved")
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable)
	raw, rerr := os.ReadFile(path)
	require.NoError(t, rerr)
	require.Contains(t, string(raw), "not-a-phone", "record kept for operator review")

	// The store itself refuses to record a non-canonical STOP.
	err = st.RecordBlastOptOutPendingAt(ctx, tenantID, "not-a-phone!!", "stop",
		"fp-bad-store", "1111111111@s.whatsapp.net", "", time.Now().UTC())
	require.Error(t, err, "store refuses non-canonical STOP identity")

	// A canonical record still parses and blocks normally.
	good := `{"tenant_id":"` + tenantID + `","key":"` + phone +
		`","keyword":"stop","fingerprint":"fp-good","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}`
	entry, ok := parseBlastStopOutboxLine(good)
	require.True(t, ok, "canonical STOP record parses")
	require.Equal(t, phone, entry.Key)
	require.NoError(t, os.WriteFile(path, []byte(good+"\n"), 0o600))
	optedOut, err := blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, optedOut, "canonical file STOP blocks its recipient")
}

// Open/read failure of the outbox file (round 7): distinct from
// corrupt content — an injected open error and an injected
// mid-read error both surface as ErrBlastStopOutboxUnreadable
// on the decision reads, never as "no records".
func TestBlastRound7OutboxOpenReadFailureFailClosed(t *testing.T) {
	st, tenantID, dir := round6Store(t)
	path := filepath.Join(dir, blastStopOutboxFileName)
	good := `{"tenant_id":"` + tenantID + `","key":"966500000001","keyword":"stop",` +
		`"fingerprint":"fp-open","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(good), 0o600))

	// Open failure.
	blastStopOutboxOpen = func(string) (*os.File, error) {
		return nil, errors.New("injected open failure")
	}
	t.Cleanup(func() { blastStopOutboxOpen = os.Open })
	_, err := blastStopOutboxEntries(st)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "open failure refuses, not empty")
	_, _, err = replayBlastStopOutboxFileStatus(context.Background(), st)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "replay open failure unresolved")

	// Mid-read failure: open succeeds on a directory, read fails.
	blastStopOutboxOpen = func(string) (*os.File, error) { return os.Open(dir) }
	_, err = blastStopOutboxEntries(st)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "read failure refuses, not empty")

	blastStopOutboxOpen = os.Open
	entries, err := blastStopOutboxEntries(st)
	require.NoError(t, err)
	require.Len(t, entries, 1, "file readable again after seam restore")
}

// Round 7/8: a STOP appended to the file, replayed into the DB
// and removed from the file ENTIRELY inside one suppression
// check (between the DB read and the second file read — the
// interleaving the round-6 sandwich alone loses) is still seen:
// the generation guard forces a retry on the new snapshot.
func TestBlastRound7StopTransferInsideCheckNeverLost(t *testing.T) {
	ctx := context.Background()
	st, tenantID, _ := round6Store(t)
	phone := "966500000001"
	jid := phone + "@s.whatsapp.net"
	entry := blastStopOutboxEntry{
		TenantID: tenantID, Key: phone, Keyword: "stop",
		Fingerprint:   "blast-stop::::1111111111::" + phone + "::msg-transfer-1",
		DeviceID:      "1111111111@s.whatsapp.net",
		StoppedAtUnix: time.Now().UTC().Add(-time.Hour).Unix(),
	}
	blastConsistentReadHook = func() {
		blastConsistentReadHook = nil
		require.NoError(t, appendBlastStopOutbox(st, entry))
		applied, unresolved, err := replayBlastStopOutboxFileStatus(ctx, st)
		require.NoError(t, err)
		require.Equal(t, 1, applied, "STOP transferred file -> DB inside the check")
		require.Zero(t, unresolved)
	}
	t.Cleanup(func() { blastConsistentReadHook = nil })
	optedOut, err := blastOptedOutConsistent(ctx, st, tenantID, phone, jid)
	require.NoError(t, err)
	require.True(t, optedOut, "STOP transferred inside the same check is not lost")
	// Watcher variant of the same interleaving.
	phone2 := "966500000002"
	entry2 := entry
	entry2.Key = phone2
	entry2.Fingerprint = "blast-stop::::1111111111::" + phone2 + "::msg-transfer-2"
	blastConsistentReadHook = nil // watcher sandwich has no hook; transfer via goroutine-free pre-state below
	require.NoError(t, appendBlastStopOutbox(st, entry2))
	suppressed, err := blastWatcherSuppressedConsistent(ctx, st, tenantID, phone2,
		phone2+"@s.whatsapp.net", "", "1111111111@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, suppressed, "file STOP suppresses watcher before transfer")
	replayBlastStopOutboxFile(ctx, st)
	suppressed, err = blastWatcherSuppressedConsistent(ctx, st, tenantID, phone2,
		phone2+"@s.whatsapp.net", "", "1111111111@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, suppressed, "DB STOP suppresses watcher after transfer")
}

// Round 7/8: the redelivery ITSELF reveals the phone<->LID link
// for the first time (no link row, no cached pair before it).
// Identity is bound before event comparison, so the first
// instant t1 wins and consent documented after t1 stands.
func TestBlastRound7RedeliveryRevealsLinkFirstTimeKeepsFirstInstant(t *testing.T) {
	ctx := context.Background()
	st, tenantID, _ := round6Store(t)
	phone, lid := "966500000001", "123456789"
	deviceID := "1111111111@s.whatsapp.net"
	t1 := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	consentAt := t1.Add(time.Hour)

	lidMsg := &store.CachedMessage{
		DeviceID: deviceID, ChatJID: lid + "@lid", ID: "stop-reveal-1",
		SenderJID: lid + "@lid", Content: "stop", TimestampMs: t1.UnixMilli(),
	}
	intent, err := recordBlastStopPending(ctx, st, tenantID,
		"::"+deviceID+"::"+lid+"@lid::stop-reveal-1", lidMsg, "", deviceID, "", nil)
	require.NoError(t, err)
	finalizeBlastStop(ctx, st, tenantID, intent)
	// No link exists yet — this is the point of the test.
	linked, err := st.BlastPhoneForLID(ctx, tenantID, lid)
	require.NoError(t, err)
	require.Empty(t, linked, "link unknown before the redelivery")
	_, err = st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, recorded_by, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, 0, ?, ?)`,
		tenantID, phone, consentAt.Unix(), consentAt.Unix(), consentAt.Unix())
	require.NoError(t, err)

	// Redelivery: phone chat + sender-alt LID reveals the pair
	// for the first time; no message timestamp (receipt stamp).
	phoneMsg := &store.CachedMessage{
		DeviceID: deviceID, ChatJID: phone + "@s.whatsapp.net", ID: "stop-reveal-1",
		SenderJID: phone + "@s.whatsapp.net", Content: "stop",
	}
	intent2, err := recordBlastStopPending(ctx, st, tenantID,
		"::"+deviceID+"::"+phone+"@s.whatsapp.net::stop-reveal-1",
		phoneMsg, lid+"@lid", deviceID, "", nil)
	require.NoError(t, err)
	require.Equal(t, t1.Unix(), intent2.StoppedAt.Unix(),
		"first instant wins when the redelivery itself reveals the link")
	finalizeBlastStop(ctx, st, tenantID, intent2)
	optedOut, err := st.IsBlastOptedOutForRecipient(ctx, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, optedOut, "consent after the first instant stands")
}

// Round 7/8: identical message id on a DIFFERENT device is a
// different STOP event — instants never merge across devices.
func TestBlastRound7SameMessageIDifferentDevicesNeverMerge(t *testing.T) {
	ctx := context.Background()
	st, tenantID, _ := round6Store(t)
	phone := "966500000001"
	devA, devB := "1111111111@s.whatsapp.net", "2222222222@s.whatsapp.net"
	t1 := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	consentAt := t1.Add(time.Hour)

	msgA := &store.CachedMessage{
		DeviceID: devA, ChatJID: phone + "@s.whatsapp.net", ID: "stop-dev-1",
		SenderJID: phone + "@s.whatsapp.net", Content: "stop", TimestampMs: t1.UnixMilli(),
	}
	intent, err := recordBlastStopPending(ctx, st, tenantID,
		"::"+devA+"::"+phone+"@s.whatsapp.net::stop-dev-1", msgA, "", devA, "", nil)
	require.NoError(t, err)
	finalizeBlastStop(ctx, st, tenantID, intent)
	_, err = st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, recorded_by, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, 0, ?, ?)`,
		tenantID, phone, consentAt.Unix(), consentAt.Unix(), consentAt.Unix())
	require.NoError(t, err)

	// Same message id, other device, receipt stamp now: a NEW
	// event on devB — it must NOT adopt devA's t1.
	msgB := &store.CachedMessage{
		DeviceID: devB, ChatJID: phone + "@s.whatsapp.net", ID: "stop-dev-1",
		SenderJID: phone + "@s.whatsapp.net", Content: "stop",
	}
	intent2, err := recordBlastStopPending(ctx, st, tenantID,
		"::"+devB+"::"+phone+"@s.whatsapp.net::stop-dev-1", msgB, "", devB, "", nil)
	require.NoError(t, err)
	require.True(t, intent2.StoppedAt.After(consentAt),
		"different-device event keeps its own instant, never merges with devA")
	finalizeBlastStop(ctx, st, tenantID, intent2)
	optedOut, err := st.IsBlastOptedOutForRecipient(ctx, tenantID, phone, phone+"@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, optedOut, "new STOP on the other device blocks past the consent")
}

// Round 8: complete-JSON invalid-meaning record WITHOUT trailing
// newline stays in the outbox and keeps blocking (never
// quarantined away); an unevidenced phone+LID pair is corrupt
// and replay never links on assertion alone.
func TestBlastRound8UnterminatedInvalidRecordKeepsBlocking(t *testing.T) {
	ctx := context.Background()
	st, tenantID, dir := round6Store(t)
	path := filepath.Join(dir, blastStopOutboxFileName)
	phone := "966500000001"

	invalid := `{"tenant_id":"` + tenantID + `","key":"not-a-phone!!","keyword":"stop","fingerprint":"fp-unterm","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}`
	require.NoError(t, os.WriteFile(path, []byte(invalid), 0o600)) // no trailing newline
	applied, unresolved, err := replayBlastStopOutboxFileStatus(ctx, st)
	require.Zero(t, applied)
	require.Positive(t, unresolved)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable)
	raw, rerr := os.ReadFile(path)
	require.NoError(t, rerr)
	require.Contains(t, string(raw), "not-a-phone", "invalid record stays in outbox, block preserved")
	_, serr := os.Stat(path + ".corrupt")
	require.True(t, os.IsNotExist(serr), "complete-JSON invalid record is not quarantined")
	_, err = blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "decision still refused")

	// Unevidenced pair: phone and LID each valid, no link
	// evidence — corrupt, and replay creates no link.
	pair := `{"tenant_id":"` + tenantID + `","key":"` + phone + `","keyword":"stop","fingerprint":"fp-pair","phone":"` + phone + `","lid":"123456789","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(pair), 0o600))
	_, err = blastStopOutboxEntries(st)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "unevidenced pair is corrupt")
	applied, unresolved, err = replayBlastStopOutboxFileStatus(ctx, st)
	require.Zero(t, applied)
	require.Positive(t, unresolved)
	require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable)
	linked, err := st.BlastPhoneForLID(ctx, tenantID, "123456789")
	require.NoError(t, err)
	require.Empty(t, linked, "replay never links identity on assertion alone")
}

// Round 9 (Instinct on #270): link-evidence validation covers
// EVERY identity field including the primary key. Key=lid:X
// with a Phone field, or Key=phone with a LID field, asserts an
// unevidenced pair exactly like Phone+LID fields together —
// corrupt, decision-refusing, and matching never treats the
// two identities as one person.
func TestBlastRound9UnevidencedPairViaPrimaryKeyRejected(t *testing.T) {
	ctx := context.Background()
	st, tenantID, dir := round6Store(t)
	path := filepath.Join(dir, blastStopOutboxFileName)
	phone, lid := "966500000001", "123456789"
	bad := []string{
		`{"tenant_id":"` + tenantID + `","key":"lid:` + lid + `","keyword":"stop","fingerprint":"fp-pk-1","phone":"` + phone + `","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}`,
		`{"tenant_id":"` + tenantID + `","key":"` + phone + `","keyword":"stop","fingerprint":"fp-pk-2","lid":"` + lid + `","device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}`,
	}
	for _, line := range bad {
		if _, ok := parseBlastStopOutboxLine(line); ok {
			t.Fatalf("unevidenced pair via primary key parsed as valid: %s", line)
		}
		require.NoError(t, os.WriteFile(path, []byte(line+"\n"), 0o600))
		_, err := blastStopOutboxEntries(st)
		require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "decision read refuses")
		_, err = blastOptedOutConsistent(ctx, st, tenantID, phone, phone+"@s.whatsapp.net")
		require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable, "suppression check refuses, never matches as linked")
		applied, unresolved, err := replayBlastStopOutboxFileStatus(ctx, st)
		require.Zero(t, applied)
		require.Positive(t, unresolved)
		require.ErrorIs(t, err, ErrBlastStopOutboxUnreadable)
		linked, err := st.BlastPhoneForLID(ctx, tenantID, lid)
		require.NoError(t, err)
		require.Empty(t, linked, "no link stored from unevidenced pair")
	}
	// entryKeys defense: even bypassing parse, both forms are
	// never emitted without evidence.
	keys := blastStopOutboxEntry{Key: "lid:" + lid, Phone: phone}.entryKeys()
	require.Equal(t, []string{"lid:" + lid}, keys)
	keys = blastStopOutboxEntry{Key: phone, LID: lid}.entryKeys()
	require.Equal(t, []string{phone}, keys)
	// Evidenced pair via primary key still parses and matches.
	good := `{"tenant_id":"` + tenantID + `","key":"lid:` + lid + `","keyword":"stop","fingerprint":"fp-pk-3","phone":"` + phone + `","link_evidence":true,"link_evidence_version":1,"device_id":"1111111111@s.whatsapp.net","stopped_at_unix":1700000000}`
	entry, ok := parseBlastStopOutboxLine(good)
	require.True(t, ok, "evidenced pair parses")
	require.ElementsMatch(t, []string{"lid:" + lid, phone}, entry.entryKeys())
}

// Round 9: snapshot state is one atomic composite; a STOP write
// landing between the decision read and the FINAL verification
// forces a retry — a stale decision is never accepted after
// the state changed.
func TestBlastRound9SnapshotChangeAtFinalVerificationRetries(t *testing.T) {
	value := 1
	blastStopSnapshotAfterFnHook = func() {
		blastStopSnapshotAfterFnHook = nil
		done := beginBlastStopWrite()
		value = 2 // suppression state changed at final verification
		done()
	}
	t.Cleanup(func() { blastStopSnapshotAfterFnHook = nil })
	out, err := withBlastStopSnapshot(func() (int, error) { return value, nil })
	require.NoError(t, err)
	require.Equal(t, 2, out, "stale snapshot decision never accepted; retry sees new state")

	// In-flight write at decision start: decision waits/retries
	// until it completes, then reads the new state.
	done := beginBlastStopWrite()
	go func() {
		time.Sleep(20 * time.Millisecond)
		value = 3
		done()
	}()
	out, err = withBlastStopSnapshot(func() (int, error) { return value, nil })
	require.NoError(t, err)
	require.Equal(t, 3, out, "decision never reads across an in-flight STOP write")
}
