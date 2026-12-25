package blaststop_test

import "testing"

// FuzzBlastStopDecision is the native Go fuzz target for the
// STOP/opt-in decision core (owner pilot 2026-12-25). Inputs
// decode as STOP/opt-in/scope event sequences (see
// checkBlastStopSequence) and assert, after every event:
// adding a STOP never un-suppresses, an old STOP never moves
// the latest STOP instant backwards, an unproven opt-in never
// changes the decision, scope merging never narrows and is
// order-independent, and the decision matches the rule
// statement (STOP blocks; only a strictly newer proven opt-in
// lifts; equality blocks; unproven identity never lifts).
//
// Seed corpus: the boundary cases below run as ordinary tests
// on every `go test`, and seed the fuzzer under `-fuzz`.
// Event encoding is [kind, index, proven] triples; time
// indexes are 0=zero, 1=-1s, 2=999, 3=1000, 4=1001, 5=1500,
// 6=2000; scope indexes follow blastStopTestScopes.
func FuzzBlastStopDecision(f *testing.F) {
	seeds := [][]byte{
		{},                          // no events
		{0, 3, 1},                   // proven STOP at 1000 blocks
		{0, 3, 1, 1, 3, 1},          // opt-in equal to STOP: still blocks
		{0, 3, 1, 1, 4, 1},          // opt-in 1001 > STOP 1000: lifts
		{0, 3, 1, 1, 2, 1},          // opt-in 999 < STOP 1000: blocks
		{0, 3, 0, 1, 6, 1},          // unproven STOP, opt-in 2000: blocks
		{0, 3, 1, 1, 6, 0},          // unproven opt-in 2000: never lifts
		{0, 0, 0, 1, 6, 1},          // unproven STOP, no instant: blocks
		{0, 0, 1},                   // proven STOP, no instant: no block
		{0, 6, 1, 0, 3, 1, 1, 5, 1}, // old STOP redelivered, opt-in 1500: blocks
		{0, 6, 1, 0, 3, 1, 1, 6, 1}, // opt-in equal to latest STOP: blocks
		{1, 6, 1, 0, 3, 1},          // opt-in first, older STOP after: lifts
		{0, 3, 1, 1, 4, 1, 0, 5, 1}, // lift, then newer STOP 1500: blocks again
		{0, 1, 1, 1, 0, 1},          // pre-epoch STOP, zero-time opt-in: blocks
		{2, 0, 0, 2, 1, 0},          // wide + dev-1 scope merge
		{2, 1, 0, 2, 2, 0},          // dev-1 + dev-2 scope merge widens
		{2, 1, 0, 2, 1, 0},          // identical scopes stay narrow
		{2, 5, 0, 2, 1, 0},          // connection-only + dev-1 merge
		{2, 4, 0, 2, 4, 0},          // device-only identical scopes
		{2, 1, 0, 2, 3, 0, 2, 2, 0}, // three scopes, mixed connections
		{0, 3, 0, 0, 6, 1, 1, 6, 1}, // unproven + proven STOP, equal opt-in
		{1, 4, 0, 1, 6, 1, 0, 3, 1}, // unproven then proven opt-in vs STOP
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 3*64 {
			data = data[:3*64] // bound sequence length; properties are per-event
		}
		checkBlastStopSequence(t, data)
	})
}
