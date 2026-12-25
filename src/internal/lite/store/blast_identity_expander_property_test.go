package store

import (
	"strings"
	"testing"
)

// Identity-classification property test (STOP/opt-in pilot,
// owner decision 2026-12-25): the blaststop core decides from
// classified records, so the classification itself — full
// (suppression) expansion vs resolved (consent-transfer)
// expansion over the phone<->LID graph — is property-tested
// here against the real expander with generated link graphs
// (proven, unproven, ambiguous in both directions). The
// invariants: resolved is always a subset of full; a resolved
// hop is always proven and unambiguous in both directions; an
// unproven or ambiguous link never resolves; full expansion
// is a closure over every candidate link. Deterministic
// fixed-seed generation, stdlib only.

type blastStopXorshift struct{ state uint64 }

func (r *blastStopXorshift) next() uint64 {
	r.state ^= r.state << 13
	r.state ^= r.state >> 7
	r.state ^= r.state << 17
	return r.state >> 32
}

func TestBlastIdentityExpanderPropertyFixedSeed(t *testing.T) {
	phones := []string{"966500000001", "966500000002", "966500000003", "966500000004"}
	lids := []string{"555001001", "555001002", "555001003", "555001004"}
	rng := &blastStopXorshift{state: 0x5eed20261225}

	for graph := 0; graph < 3000; graph++ {
		// Build the graph exactly as the loader's add does:
		// proven pairs recorded, candidate lists deduplicated.
		e := &blastIdentityExpander{
			byPhone: map[string][]string{},
			byLID:   map[string][]string{},
			proven:  map[[2]string]bool{},
		}
		add := func(phone, lid string, proven bool) {
			if proven {
				e.proven[[2]string{phone, lid}] = true
			}
			for _, existing := range e.byPhone[phone] {
				if existing == lid {
					return
				}
			}
			e.byPhone[phone] = append(e.byPhone[phone], lid)
			e.byLID[lid] = append(e.byLID[lid], phone)
		}
		links := int(rng.next() % 9) // 0..8 candidate links
		for i := 0; i < links; i++ {
			add(phones[rng.next()%uint64(len(phones))],
				lids[rng.next()%uint64(len(lids))],
				rng.next()%2 == 0)
		}

		seeds := append([]string{}, phones...)
		for _, lid := range lids {
			seeds = append(seeds, "lid:"+lid)
		}
		for _, seed := range seeds {
			full := e.expand([]string{seed})
			resolved := e.expandResolved([]string{seed})
			fullSet := map[string]bool{}
			for _, k := range full {
				fullSet[k] = true
			}
			if !fullSet[seed] {
				t.Fatalf("graph %d: full expansion %v lost seed %q", graph, full, seed)
			}
			// Full expansion is a closure: every candidate
			// neighbor of a full key is itself full
			// (suppression binds every candidate form).
			for _, k := range full {
				if strings.HasPrefix(k, "lid:") {
					for _, phone := range e.byLID[strings.TrimPrefix(k, "lid:")] {
						if !fullSet[phone] {
							t.Fatalf("graph %d: full %v missing candidate phone %q of %q",
								graph, full, phone, k)
						}
					}
				} else {
					for _, lid := range e.byPhone[k] {
						if !fullSet["lid:"+lid] {
							t.Fatalf("graph %d: full %v missing candidate lid %q of %q",
								graph, full, lid, k)
						}
					}
				}
			}
			// Resolved ⊆ full, seed included, and every
			// non-seed resolved key was reached over a proven,
			// unambiguous hop — consent can never cross an
			// unproven or ambiguous link.
			resolvedSet := map[string]bool{}
			for _, k := range resolved {
				resolvedSet[k] = true
				if !fullSet[k] {
					t.Fatalf("graph %d: resolved %v not subset of full %v (seed %q)",
						graph, resolved, full, seed)
				}
			}
			if !resolvedSet[seed] {
				t.Fatalf("graph %d: resolved %v lost seed %q", graph, resolved, seed)
			}
			if len(resolved) > 2 {
				t.Fatalf("graph %d: single-seed resolved %v larger than one hop pair (seed %q)",
					graph, resolved, seed)
			}
			for _, k := range resolved {
				if k == seed {
					continue
				}
				var phone, lid string
				if strings.HasPrefix(seed, "lid:") {
					phone, lid = k, strings.TrimPrefix(seed, "lid:")
				} else {
					phone, lid = seed, strings.TrimPrefix(k, "lid:")
				}
				if !e.proven[[2]string{phone, lid}] ||
					len(e.byPhone[phone]) != 1 || len(e.byLID[lid]) != 1 {
					t.Fatalf("graph %d: resolved hop %q -> %q not proven+unambiguous "+
						"(proven=%v byPhone=%v byLID=%v)",
						graph, seed, k, e.proven[[2]string{phone, lid}],
						e.byPhone[phone], e.byLID[lid])
				}
			}
		}

		// resolvedLIDPhone / phoneIdentityAmbiguous agree with
		// the proven+unique-both-directions rule on every node.
		for _, lid := range lids {
			phone, ok := e.resolvedLIDPhone(lid)
			candidates := e.byLID[lid]
			wantOK := len(candidates) == 1 &&
				len(e.byPhone[candidates[0]]) == 1 &&
				e.proven[[2]string{candidates[0], lid}]
			if ok != wantOK || (ok && phone != candidates[0]) {
				t.Fatalf("graph %d: resolvedLIDPhone(%q) = %q,%v want ok=%v (candidates %v)",
					graph, lid, phone, ok, wantOK, candidates)
			}
		}
		for _, phone := range phones {
			ambiguous := e.phoneIdentityAmbiguous(phone)
			candidateLIDs := e.byPhone[phone]
			wantAmbiguous := false
			if len(candidateLIDs) == 1 {
				resolvedPhone, resolved := e.resolvedLIDPhone(candidateLIDs[0])
				wantAmbiguous = !resolved || resolvedPhone != phone
			} else if len(candidateLIDs) > 1 {
				wantAmbiguous = true
			}
			if ambiguous != wantAmbiguous {
				t.Fatalf("graph %d: phoneIdentityAmbiguous(%q) = %v want %v (lids %v)",
					graph, phone, ambiguous, wantAmbiguous, candidateLIDs)
			}
		}
	}
}
