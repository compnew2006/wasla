// Package blaststop is the single pure decision core for Blast
// STOP/opt-in suppression (owner pilot 2026-12-25: Go fuzzing and
// property tests against the real code instead of a separate
// formal model). The store and service layers classify identity
// (which STOP/opt-in records name this recipient, and whether the
// identity path between a STOP key and a consent phone is proven
// and unambiguous) and then delegate the timing/identity decision
// itself to this package, so preview, opt-out removal, pending
// STOP finalization, the file-outbox merged read, and the atomic
// send decision/recheck can never drift apart on the rule:
//
//   - a STOP blocks;
//   - an opt-in lifts a STOP only when it is STRICTLY newer than
//     the latest STOP and the identity is proven — equality
//     blocks, and an unproven identity never lifts, however new
//     the opt-in is;
//   - merging STOP records takes the LATEST stop instant, so a
//     redelivered or late-arriving OLD stop never moves the
//     latest STOP time backwards (same-event redelivery dedup by
//     fingerprint happens before records reach this package: a
//     redelivered copy never becomes a second record stamped
//     with its receipt time);
//   - merging STOP device scopes never narrows the scope: any
//     tenant-wide scope, or two different device scopes, merge
//     to tenant-wide.
//
// This package performs no I/O and knows nothing about tenants,
// campaigns, plans, or the Blast activation gate; it only
// decides suppression from already-classified records.
package blaststop

import "time"

// Stop is one classified STOP record naming a recipient.
//
// IdentityProven reports whether consent may lift this STOP at
// all: true only when the STOP key is reachable through a
// proven, unambiguous identity (the same phone form, or a
// phone<->LID link with evidenced, unambiguous pairing). A STOP
// reachable only through an unproven or ambiguous link is
// IdentityProven=false and blocks regardless of any opt-in —
// the precautionary link expands suppression fail-closed, it
// never transfers consent.
//
// A zero At means no stop instant is recorded. For a proven
// STOP that carries no timing evidence and does not block on
// its own; for an unproven STOP the classification itself is
// the blocking evidence (the file-outbox verdict can be
// unliftable with no liftable instant), so it blocks even with
// a zero At.
type Stop struct {
	At             time.Time
	IdentityProven bool
}

// OptIn is one classified consent attestation for a recipient.
// IdentityProven=false attestations (consent recorded on a
// candidate form whose link to the STOP identity is unproven
// or ambiguous) never lift anything and are ignored.
type OptIn struct {
	At             time.Time
	IdentityProven bool
}

// LatestInstant returns the latest of the given instants, or
// the zero time when none is given. Merging STOP records is a
// max, never a last-write-wins: an old STOP arriving late (or
// redelivered) cannot move the latest STOP time backwards.
func LatestInstant(instants ...time.Time) time.Time {
	var latest time.Time
	for _, at := range instants {
		if at.After(latest) {
			latest = at
		}
	}
	return latest
}

// LatestStopAt returns the latest stop instant across all the
// given STOP records, proven or not (zero when none carries an
// instant).
func LatestStopAt(stops []Stop) time.Time {
	var latest time.Time
	for _, stop := range stops {
		latest = LatestInstant(latest, stop.At)
	}
	return latest
}

// ConsentLiftsStop reports whether one consent attestation
// lifts one STOP: the attestation must exist, its identity
// must be proven, and it must be STRICTLY newer than the stop
// instant. An opt-in at exactly the stop instant does not
// lift — the STOP wins ties.
func ConsentLiftsStop(consentAt, stopAt time.Time, consentFound, identityProven bool) bool {
	return consentFound && identityProven && consentAt.After(stopAt)
}

// Suppressed is the STOP/opt-in decision for one recipient
// from its classified records:
//
//   - any unproven-identity STOP blocks outright, whatever
//     opt-ins exist;
//   - otherwise the latest proven STOP blocks unless a proven
//     opt-in is strictly newer than it;
//   - with no blocking STOP the recipient is not suppressed.
func Suppressed(stops []Stop, optIns []OptIn) bool {
	var latestLiftable time.Time
	for _, stop := range stops {
		if !stop.IdentityProven {
			return true
		}
		latestLiftable = LatestInstant(latestLiftable, stop.At)
	}
	if latestLiftable.IsZero() {
		return false
	}
	for _, optIn := range optIns {
		if ConsentLiftsStop(optIn.At, latestLiftable, true, optIn.IdentityProven) {
			return false
		}
	}
	return true
}

// Scope is a STOP record's device attribution: the
// (connection, device) pair the STOP arrived on. An empty
// DeviceID is tenant-wide — the widest scope, pausing every
// device while the stopper's identity is unresolved.
type Scope struct {
	DeviceID     string
	ConnectionID string
}

// Covers reports whether this scope pauses the given
// (connection, device) pair: tenant-wide scopes cover every
// pair, device scopes cover exactly their own pair. This
// mirrors the unresolved-LID pause predicate in the store.
func (s Scope) Covers(connectionID, deviceID string) bool {
	return s.DeviceID == "" || (s.DeviceID == deviceID && s.ConnectionID == connectionID)
}

// MergeScope unions two STOP scopes. The merge never narrows:
// if either scope is tenant-wide, or the two name different
// devices or different connections, the union is tenant-wide;
// only two copies of the same device scope stay that scope.
// This is the same union the store's SQL upserts apply when a
// repeat STOP lands on an existing opt-out/pending row, and
// the migration backfill applies when variant-form STOP rows
// collide into one canonical row.
func MergeScope(a, b Scope) Scope {
	if a.DeviceID == "" || b.DeviceID == "" ||
		a.DeviceID != b.DeviceID || a.ConnectionID != b.ConnectionID {
		return Scope{}
	}
	return b
}

// MergeScopes unions a set of STOP scopes: no scopes merge to
// tenant-wide (fail-closed), a single scope stays itself, and
// any wider combination follows MergeScope. The result covers
// every pair any input scope covered, in any input order.
func MergeScopes(scopes []Scope) Scope {
	if len(scopes) == 0 {
		return Scope{}
	}
	merged := scopes[0]
	for _, scope := range scopes[1:] {
		merged = MergeScope(merged, scope)
	}
	return merged
}
