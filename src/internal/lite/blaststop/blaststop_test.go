package blaststop_test

import (
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/blaststop"
)

// Deterministic property tests for the STOP/opt-in decision
// core (owner pilot 2026-12-25). The same sequence checker
// backs the native fuzz target in blaststop_fuzz_test.go, so
// the fixed-seed run and the fuzz run assert identical
// properties against the production functions — never against
// a copy of the logic. Stdlib only.

func at(sec int64) time.Time { return time.Unix(sec, 0).UTC() }

// TestBlastStopRuleTable pins the owner's rule statement case
// by case, in plain form, before the property tests generalize
// it over generated sequences.
func TestBlastStopRuleTable(t *testing.T) {
	stop := func(sec int64, proven bool) blaststop.Stop {
		return blaststop.Stop{At: at(sec), IdentityProven: proven}
	}
	optIn := func(sec int64, proven bool) blaststop.OptIn {
		return blaststop.OptIn{At: at(sec), IdentityProven: proven}
	}
	cases := []struct {
		name  string
		stops []blaststop.Stop
		ins   []blaststop.OptIn
		want  bool
	}{
		{"no stop, no opt-in", nil, nil, false},
		{"no stop, opt-in", nil, []blaststop.OptIn{optIn(1000, true)}, false},
		{"STOP blocks", []blaststop.Stop{stop(1000, true)}, nil, true},
		{"older opt-in does not lift", []blaststop.Stop{stop(1000, true)},
			[]blaststop.OptIn{optIn(999, true)}, true},
		{"equal opt-in does not lift (STOP wins ties)", []blaststop.Stop{stop(1000, true)},
			[]blaststop.OptIn{optIn(1000, true)}, true},
		{"strictly newer proven opt-in lifts", []blaststop.Stop{stop(1000, true)},
			[]blaststop.OptIn{optIn(1001, true)}, false},
		{"newer unproven opt-in never lifts", []blaststop.Stop{stop(1000, true)},
			[]blaststop.OptIn{optIn(2000, false)}, true},
		{"unproven STOP blocks despite newer proven opt-in",
			[]blaststop.Stop{stop(1000, false)},
			[]blaststop.OptIn{optIn(2000, true)}, true},
		{"unproven STOP with no instant still blocks",
			[]blaststop.Stop{{IdentityProven: false}},
			[]blaststop.OptIn{optIn(2000, true)}, true},
		{"proven STOP with no instant does not block alone",
			[]blaststop.Stop{{IdentityProven: true}}, nil, false},
		{"old STOP redelivered after newer STOP keeps latest",
			[]blaststop.Stop{stop(2000, true), stop(1000, true)},
			[]blaststop.OptIn{optIn(1500, true)}, true},
		{"opt-in newer than every STOP lifts",
			[]blaststop.Stop{stop(2000, true), stop(1000, true)},
			[]blaststop.OptIn{optIn(2001, true)}, false},
		{"one unproven STOP among proven ones blocks",
			[]blaststop.Stop{stop(1000, true), stop(500, false)},
			[]blaststop.OptIn{optIn(2000, true)}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := blaststop.Suppressed(tc.stops, tc.ins); got != tc.want {
				t.Fatalf("Suppressed(%v, %v) = %v, want %v", tc.stops, tc.ins, got, tc.want)
			}
		})
	}

	// Latest STOP instant is a max, in any arrival order: a
	// redelivered old STOP never moves it backwards.
	stops := []blaststop.Stop{stop(2000, true), stop(1000, true), stop(1500, false)}
	if got := blaststop.LatestStopAt(stops); !got.Equal(at(2000)) {
		t.Fatalf("LatestStopAt = %v, want %v", got, at(2000))
	}
	if got := blaststop.LatestInstant(at(2000), at(1000)); !got.Equal(at(2000)) {
		t.Fatalf("LatestInstant(2000, 1000) = %v, want %v", got, at(2000))
	}

	// ConsentLiftsStop: found + proven + strictly newer, all
	// three required.
	for _, tc := range []struct {
		consent, stopAt int64
		found, proven   bool
		want            bool
	}{
		{1001, 1000, true, true, true},
		{1000, 1000, true, true, false},
		{999, 1000, true, true, false},
		{2000, 1000, false, true, false},
		{2000, 1000, true, false, false},
	} {
		if got := blaststop.ConsentLiftsStop(at(tc.consent), at(tc.stopAt), tc.found, tc.proven); got != tc.want {
			t.Fatalf("ConsentLiftsStop(%d, %d, %v, %v) = %v, want %v",
				tc.consent, tc.stopAt, tc.found, tc.proven, got, tc.want)
		}
	}
}

// TestBlastStopScopeMergeTable pins scope union: merging never
// narrows, tenant-wide wins, identical device scopes stay.
func TestBlastStopScopeMergeTable(t *testing.T) {
	wide := blaststop.Scope{}
	dev1 := blaststop.Scope{DeviceID: "dev-1", ConnectionID: "conn-1"}
	dev2 := blaststop.Scope{DeviceID: "dev-2", ConnectionID: "conn-2"}
	for _, tc := range []struct {
		name string
		a, b blaststop.Scope
		want blaststop.Scope
	}{
		{"wide + narrow = wide", wide, dev1, wide},
		{"narrow + wide = wide", dev1, wide, wide},
		{"same device scope stays", dev1, dev1, dev1},
		{"different devices widen", dev1, dev2, wide},
		{"same device, different connection widens", dev1,
			blaststop.Scope{DeviceID: "dev-1", ConnectionID: "conn-2"}, wide},
		{"device without connection, identical, stays",
			blaststop.Scope{DeviceID: "dev-1"}, blaststop.Scope{DeviceID: "dev-1"},
			blaststop.Scope{DeviceID: "dev-1"}},
		{"connection without device merges wide",
			blaststop.Scope{ConnectionID: "conn-1"},
			blaststop.Scope{ConnectionID: "conn-1"}, wide},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := blaststop.MergeScope(tc.a, tc.b); got != tc.want {
				t.Fatalf("MergeScope(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
			if got := blaststop.MergeScope(tc.b, tc.a); got != tc.want {
				t.Fatalf("MergeScope(%v, %v) = %v, want %v (commutative)", tc.b, tc.a, got, tc.want)
			}
		})
	}
	if got := blaststop.MergeScopes(nil); got != wide {
		t.Fatalf("MergeScopes(nil) = %v, want tenant-wide", got)
	}
	if got := blaststop.MergeScopes([]blaststop.Scope{dev1}); got != dev1 {
		t.Fatalf("MergeScopes([dev1]) = %v, want dev1", got)
	}
	if got := blaststop.MergeScopes([]blaststop.Scope{dev1, dev1, dev2}); got != wide {
		t.Fatalf("MergeScopes([dev1 dev1 dev2]) = %v, want tenant-wide", got)
	}
}

// --- Generated-sequence property checker (shared with fuzz) ---

// Event encoding: 3 bytes per event — [kind, index, proven].
// kind 0 = STOP, 1 = opt-in, 2 = scope; index selects from
// blastStopTestTimes (STOP/opt-in) or blastStopTestScopes
// (scope); proven != 0 marks proven identity. The small time
// set forces equality/older/newer collisions constantly.
var blastStopTestTimes = []time.Time{
	{}, at(-1), at(999), at(1000), at(1001), at(1500), at(2000),
}

var blastStopTestScopes = []blaststop.Scope{
	{},
	{DeviceID: "dev-1", ConnectionID: "conn-1"},
	{DeviceID: "dev-2", ConnectionID: "conn-2"},
	{DeviceID: "dev-1", ConnectionID: "conn-2"},
	{DeviceID: "dev-1"},
	{ConnectionID: "conn-1"},
	{DeviceID: "dev-2", ConnectionID: "conn-1"},
}

// oracleSuppressed is the rule statement written as a
// specification, independent of the implementation's shape:
// suppressed iff an unproven STOP exists, or a proven STOP
// exists and no proven opt-in is strictly newer than the
// latest proven STOP.
func oracleSuppressed(stops []blaststop.Stop, optIns []blaststop.OptIn) bool {
	latest := time.Time{}
	for _, s := range stops {
		if !s.IdentityProven {
			return true
		}
		if s.At.After(latest) {
			latest = s.At
		}
	}
	if latest.IsZero() {
		return false
	}
	for _, o := range optIns {
		if o.IdentityProven && o.At.After(latest) {
			return false
		}
	}
	return true
}

func checkBlastStopSequence(t *testing.T, data []byte) {
	t.Helper()
	var stops []blaststop.Stop
	var optIns []blaststop.OptIn
	var scopes []blaststop.Scope
	probes := [][2]string{
		{"", ""}, {"conn-1", "dev-1"}, {"conn-2", "dev-2"},
		{"conn-2", "dev-1"}, {"conn-1", "dev-2"}, {"conn-9", "dev-9"},
		{"", "dev-1"},
	}
	for i := 0; i+2 < len(data); i += 3 {
		kind, index, proven := data[i]%3, int(data[i+1]), data[i+2] != 0
		before := blaststop.Suppressed(stops, optIns)
		latestBefore := blaststop.LatestStopAt(stops)
		switch kind {
		case 0: // STOP
			stop := blaststop.Stop{
				At:             blastStopTestTimes[index%len(blastStopTestTimes)],
				IdentityProven: proven,
			}
			stops = append(stops, stop)
			// Adding a STOP never un-suppresses.
			if before && !blaststop.Suppressed(stops, optIns) {
				t.Fatalf("event %d: adding STOP %v un-suppressed (data %v)", i/3, stop, data)
			}
			// An old/equal STOP never moves the latest STOP
			// instant backwards (or anywhere).
			if !stop.At.After(latestBefore) &&
				!blaststop.LatestStopAt(stops).Equal(latestBefore) {
				t.Fatalf("event %d: old STOP %v moved latest %v -> %v (data %v)",
					i/3, stop.At, latestBefore, blaststop.LatestStopAt(stops), data)
			}
		case 1: // opt-in
			optIn := blaststop.OptIn{
				At:             blastStopTestTimes[index%len(blastStopTestTimes)],
				IdentityProven: proven,
			}
			optIns = append(optIns, optIn)
			// An unproven opt-in never changes the decision.
			if !proven && blaststop.Suppressed(stops, optIns) != before {
				t.Fatalf("event %d: unproven opt-in %v changed decision (data %v)", i/3, optIn, data)
			}
		case 2: // scope merge input
			scopes = append(scopes, blastStopTestScopes[index%len(blastStopTestScopes)])
			merged := blaststop.MergeScopes(scopes)
			// Merge never narrows: every pair any input scope
			// covered stays covered.
			for _, scope := range scopes {
				for _, probe := range probes {
					if scope.Covers(probe[0], probe[1]) && !merged.Covers(probe[0], probe[1]) {
						t.Fatalf("event %d: merged scope %v narrowed %v at %v (data %v)",
							i/3, merged, scope, probe, data)
					}
				}
			}
			// Merge order does not matter.
			reversed := make([]blaststop.Scope, len(scopes))
			for j, scope := range scopes {
				reversed[len(scopes)-1-j] = scope
			}
			if got := blaststop.MergeScopes(reversed); got != merged {
				t.Fatalf("event %d: MergeScopes order-dependent: %v vs %v (data %v)",
					i/3, merged, got, data)
			}
			// Pairwise merge is commutative and covering.
			for _, a := range scopes {
				for _, b := range scopes {
					if blaststop.MergeScope(a, b) != blaststop.MergeScope(b, a) {
						t.Fatalf("event %d: MergeScope(%v,%v) not commutative (data %v)",
							i/3, a, b, data)
					}
					mergedPair := blaststop.MergeScope(a, b)
					for _, probe := range probes {
						if (a.Covers(probe[0], probe[1]) || b.Covers(probe[0], probe[1])) &&
							!mergedPair.Covers(probe[0], probe[1]) {
							t.Fatalf("event %d: MergeScope(%v,%v)=%v narrowed at %v (data %v)",
								i/3, a, b, mergedPair, probe, data)
						}
					}
				}
			}
		}
		// The decision always matches the rule statement.
		if got, want := blaststop.Suppressed(stops, optIns), oracleSuppressed(stops, optIns); got != want {
			t.Fatalf("event %d: Suppressed(%v, %v) = %v, rule says %v (data %v)",
				i/3, stops, optIns, got, want, data)
		}
	}
}

// xorshift64 is a tiny deterministic PRNG so the property run
// is identical on every Go version and machine (fixed seed,
// no reliance on math/rand algorithm stability).
type xorshift64 struct{ state uint64 }

func (r *xorshift64) next() byte {
	r.state ^= r.state << 13
	r.state ^= r.state >> 7
	r.state ^= r.state << 17
	return byte(r.state >> 32)
}

// TestBlastStopDecisionPropertyFixedSeed runs generated
// STOP/opt-in/scope sequences through the shared checker with
// a fixed seed: same sequences, same assertions, every run.
func TestBlastStopDecisionPropertyFixedSeed(t *testing.T) {
	rng := &xorshift64{state: 0x5eed20261225}
	for seq := 0; seq < 4000; seq++ {
		length := int(rng.next()) % 25 // 0..24 events
		data := make([]byte, length*3)
		for i := range data {
			data[i] = rng.next()
		}
		checkBlastStopSequence(t, data)
	}
}
