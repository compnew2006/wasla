package store

import (
	"strings"
	"sync"
)

// Blast suppression snapshot state (round 10, Instinct on #272).
//
// The consistent-snapshot guard for Blast suppression decisions
// (generation + in-flight count, one mutex-guarded composite)
// lives in the store because the identity-link CACHE is store
// state too: blast_lid_links rows and cached_messages addressing
// pairs both feed BlastIdentityKeys / BlastPhoneForLID /
// blastUnresolvedLIDOptOutTx. Rounds 7-9 registered only the
// service-layer STOP-writing paths, so a cached addressing pair
// learned (or pruned/deleted) by ordinary message ingest changed
// identity expansion OUTSIDE the guard — a watcher decision
// could read the recipient opt-out under the old identity set
// and the unresolved-LID state under the new one and accept a
// torn, stale "not suppressed" verdict.
//
// Every store mutation that can change suppression state or
// identity expansion now registers here, at the store funnel
// itself, so no caller can forget:
//   - blast_lid_links writes (LinkBlastLID);
//   - cached_messages writes/deletes that can create, change or
//     remove a phone<->LID addressing pair (upsert/claim/sent/
//     revoked-stub when the row carries a pair; prune/clear/
//     delete unconditionally — they remove rows);
//   - STOP/opt-out/opt-in writes (record pending, finalize,
//     manual add/remove; campaign creation's opt-in attestations
//     register in CreateBlastCampaign).
//
// Registration is nestable (a counter, not a lock): service
// paths that already register around a store call simply nest.
// A decision reads (generation, inFlight) as one atomic
// composite before and after its combined file+DB reads and
// retries while either moved or a write is in flight; bounded
// retries exhausted is an explicit fail-closed refusal, never
// a decision on a torn snapshot.
var blastSuppressionSnapshot = struct {
	mu         sync.Mutex
	generation uint64
	inFlight   int64
}{}

// BeginBlastSuppressionWrite registers a suppression/identity
// writing path; the returned done func bumps the generation
// and unregisters, both under the snapshot lock. Callers must
// hold it for the whole write (defer the done func).
func BeginBlastSuppressionWrite() func() {
	blastSuppressionSnapshot.mu.Lock()
	blastSuppressionSnapshot.inFlight++
	blastSuppressionSnapshot.mu.Unlock()
	return func() {
		blastSuppressionSnapshot.mu.Lock()
		blastSuppressionSnapshot.generation++
		blastSuppressionSnapshot.inFlight--
		blastSuppressionSnapshot.mu.Unlock()
	}
}

// BlastSuppressionSnapshotState reads (generation, inFlight) as
// one atomic composite state.
func BlastSuppressionSnapshotState() (uint64, int64) {
	blastSuppressionSnapshot.mu.Lock()
	defer blastSuppressionSnapshot.mu.Unlock()
	return blastSuppressionSnapshot.generation, blastSuppressionSnapshot.inFlight
}

// CanonicalCachedJID maps a 1:1 addressing JID to its stored
// canonical form (round 12): "+966…:3@s.whatsapp.net" and
// "00966…@s.whatsapp.net" store as "966…@s.whatsapp.net",
// "<lid>:4@lid" as "<lid>@lid". Group/newsletter/other JIDs and
// unparseable values pass through unchanged. Storage, lookup,
// and the snapshot guard all canonicalize, so a spelling
// difference can never split one identity into two rows or
// change a suppression match.
func CanonicalCachedJID(jid string) string {
	key, ok := CanonicalBlastIdentity(jid)
	if !ok {
		return jid
	}
	if strings.HasPrefix(key, "lid:") {
		return strings.TrimPrefix(key, "lid:") + "@lid"
	}
	return key + "@s.whatsapp.net"
}

// cachedIdentityPair reports whether a cached_messages row's
// (chat_jid, sender_jid) addressing can name a phone<->LID pair
// — exactly the rows the identity expander reads as evidence:
// INCOMING rows only (round 14 follow-up: an outgoing row's
// chat is the recipient and its sender is the device owner,
// different parties, never link evidence). Only such rows can
// change identity expansion, so only they register; ordinary
// phone-chat or LID-chat traffic does not churn the snapshot
// generation.
func cachedIdentityPair(chatJID, senderJID string, isFromMe bool) bool {
	if isFromMe {
		return false
	}
	chatKey, chatOK := CanonicalBlastIdentity(chatJID)
	senderKey, senderOK := CanonicalBlastIdentity(senderJID)
	if !chatOK || !senderOK {
		return false
	}
	return strings.HasPrefix(chatKey, "lid:") != strings.HasPrefix(senderKey, "lid:")
}

// beginBlastSuppressionWriteForCached registers a cached-message
// write iff any row carries a phone<->LID addressing pair; the
// returned done func is always safe to call.
func beginBlastSuppressionWriteForCached(msgs ...CachedMessage) func() {
	for _, msg := range msgs {
		if cachedIdentityPair(msg.ChatJID, msg.SenderJID, msg.IsFromMe) {
			return BeginBlastSuppressionWrite()
		}
	}
	return func() {}
}

// cachedPairKeys is the canonical phone<->LID pair a cached row
// evidences, or "" when the row carries no pair.
func cachedPairKeys(chatJID, senderJID string, isFromMe bool) string {
	if !cachedIdentityPair(chatJID, senderJID, isFromMe) {
		return ""
	}
	chatKey, _ := CanonicalBlastIdentity(chatJID)
	senderKey, _ := CanonicalBlastIdentity(senderJID)
	if chatKey > senderKey {
		chatKey, senderKey = senderKey, chatKey
	}
	return chatKey + "|" + senderKey
}

// blastSuppressionWriteReg is a lazily-started snapshot
// registration for one store transaction: ensure() registers
// (in-flight) the moment a write inside the transaction is
// known to change suppression/identity state, and finish()
// must run only AFTER the transaction commits (or rolls back),
// so the generation bump never precedes the visible change.
//
// Round 11 (Instinct on #273): registration keyed on the
// INCOMING row alone missed updates to an EXISTING row — an
// upsert whose new sender_jid removes or replaces the stored
// phone<->LID pair carries no pair itself, so the removal
// committed outside the guard and a suppression decision could
// accept a torn snapshot across it. The upsert funnel now
// compares the stored pair with the merged pair inside the
// transaction and registers on any addressing change (create,
// remove, or replace) before the UPDATE.
type blastSuppressionWriteReg struct {
	done func()
}

func (r *blastSuppressionWriteReg) ensure() {
	if r.done == nil {
		r.done = BeginBlastSuppressionWrite()
	}
}

func (r *blastSuppressionWriteReg) finish() {
	if r.done != nil {
		r.done()
		r.done = nil
	}
}
