package service

import (
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Deterministic fake-clock regression tests for the signature
// dedup rule (Instinct retest blocker on d79b1545): the
// 30-minute silence gap runs from the last eligible manual team
// activity — signed, skipped, or dedup-unsigned — separate from
// the signature slot a skip must not consume.
func TestShouldSignGapFromLastTeamActivity(t *testing.T) {
	base := time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC)
	at := func(min int) int64 { return base.Add(time.Duration(min) * time.Minute).UnixMilli() }
	now := func(min int) time.Time { return base.Add(time.Duration(min) * time.Minute) }

	cases := []struct {
		name   string
		act    store.AgentChatActivity
		userID int64
		nowMin int
		want   bool
	}{
		{
			// The exact Instinct scenario: signed at 0, unsigned
			// dedup reply at 29, reply at 31 — team activity was
			// 2 minutes ago, so no second signature.
			name: "signed 0 unsigned 29 reply 31 stays unsigned",
			act: store.AgentChatActivity{
				LastAgentID: 7, LastAgentMs: at(29), LastAgentFound: true,
				LastSignedID: 7, LastSignedMs: at(0), LastSignedFound: true,
			},
			userID: 7, nowMin: 31, want: false,
		},
		{
			// Same shape with the minute-29 reply sent via the
			// one-message skip: the skip is team activity and
			// resets the silence clock.
			name: "signed 0 skipped 29 reply 31 stays unsigned",
			act: store.AgentChatActivity{
				LastAgentID: 7, LastAgentMs: at(29), LastAgentFound: true,
				LastSignedID: 7, LastSignedMs: at(0), LastSignedFound: true,
			},
			userID: 7, nowMin: 31, want: false,
		},
		{
			// Skip first: no signature owed slot consumed, the
			// next unskipped message signs even 1 minute later.
			name: "skip first then next message signs",
			act: store.AgentChatActivity{
				LastAgentID: 7, LastAgentMs: at(0), LastAgentFound: true,
			},
			userID: 7, nowMin: 1, want: true,
		},
		{
			// Customer replied since the last signed message and
			// the agent skipped the first answer: the slot is
			// still owed, next message signs.
			name: "customer reply then skip then next signs",
			act: store.AgentChatActivity{
				LastInboundMs: at(5),
				LastAgentID:   7, LastAgentMs: at(6), LastAgentFound: true,
				LastSignedID: 7, LastSignedMs: at(0), LastSignedFound: true,
			},
			userID: 7, nowMin: 7, want: true,
		},
		{
			name: "customer reply signs again",
			act: store.AgentChatActivity{
				LastInboundMs: at(10),
				LastAgentID:   7, LastAgentMs: at(0), LastAgentFound: true,
				LastSignedID: 7, LastSignedMs: at(0), LastSignedFound: true,
			},
			userID: 7, nowMin: 11, want: true,
		},
		{
			name: "agent switch signs",
			act: store.AgentChatActivity{
				LastAgentID: 7, LastAgentMs: at(0), LastAgentFound: true,
				LastSignedID: 7, LastSignedMs: at(0), LastSignedFound: true,
			},
			userID: 8, nowMin: 1, want: true,
		},
		{
			// Another agent's skipped message is team activity;
			// the last signer speaking again right after does not
			// re-sign (the customer last saw their name).
			name: "other agent skip then last signer stays unsigned",
			act: store.AgentChatActivity{
				LastAgentID: 8, LastAgentMs: at(5), LastAgentFound: true,
				LastSignedID: 7, LastSignedMs: at(0), LastSignedFound: true,
			},
			userID: 7, nowMin: 6, want: false,
		},
		{
			name: "real silence over 30 minutes signs again",
			act: store.AgentChatActivity{
				LastAgentID: 7, LastAgentMs: at(29), LastAgentFound: true,
				LastSignedID: 7, LastSignedMs: at(0), LastSignedFound: true,
			},
			userID: 7, nowMin: 60, want: true,
		},
		{
			name: "exactly 30 minutes of silence signs again",
			act: store.AgentChatActivity{
				LastAgentID: 7, LastAgentMs: at(0), LastAgentFound: true,
				LastSignedID: 7, LastSignedMs: at(0), LastSignedFound: true,
			},
			userID: 7, nowMin: 30, want: true,
		},
		{
			name: "29 minutes of silence stays unsigned",
			act: store.AgentChatActivity{
				LastAgentID: 7, LastAgentMs: at(0), LastAgentFound: true,
				LastSignedID: 7, LastSignedMs: at(0), LastSignedFound: true,
			},
			userID: 7, nowMin: 29, want: false,
		},
		{
			name:   "no history signs",
			act:    store.AgentChatActivity{},
			userID: 7, nowMin: 0, want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldSign(tc.act, tc.userID, now(tc.nowMin)); got != tc.want {
				t.Fatalf("shouldSign(%+v, %d, +%dm) = %v, want %v", tc.act, tc.userID, tc.nowMin, got, tc.want)
			}
		})
	}
}
