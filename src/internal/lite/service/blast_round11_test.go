package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 11 (Instinct on #273), end to end with a fake sender
// only: the INITIAL engine decision (skip/pause/send) is
// snapshot-guarded like the pre-send recheck. A recipient whose
// phone is linked (cached addressing pair only) to a STOPped
// LID would be skipped_optout; if that pair is REMOVED between
// the engine's file-STOP read and DecideBlastSend, the stale
// decision must roll back with no disposition and retry on the
// new state — here the link evidence is gone, so the retry
// legitimately pauses as unresolved-LID (the STOPped LID is
// now unlinked on this device) instead of terminalizing the
// recipient as skipped_optout on a torn snapshot.
func TestBlastRound11PairRemovalDuringInitialDecisionRetries(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	phone, lid := "966500000001", "123456789"

	campaign := env.create(t, "r11-initial-1", blastCSV(blastRowFor(phone, "Ali")))

	// STOP under the LID (DB), pair evidence ONLY in the cached
	// addressing row — no blast_lid_links row.
	require.NoError(t, env.st.RecordBlastOptOutPendingAt(ctx, env.tenantA.ID,
		"lid:"+lid, "stop", "fp-r11-initial", inboxDevA, "",
		env.now.Add(-time.Hour)))
	_, err := env.st.FinalizeBlastOptOutPending(ctx, env.tenantA.ID, "lid:"+lid)
	require.NoError(t, err)
	_, err = env.st.UpsertCachedMessages(ctx, env.tenantA.ID, []store.CachedMessage{{
		DeviceID: inboxDevA, ChatJID: lid + "@lid", ID: "pair-r11-e2e",
		SenderJID: phone + "@s.whatsapp.net", Content: "hi",
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)

	// Mid-decision (after the file read, before Decide): the
	// pair is removed by an ordinary cached-row update.
	removed := false
	attempts := 0
	env.svc = service.NewBlastService(env.st, env.devices, env.sender,
		service.WithBlastClock(func() time.Time { return env.now }),
		service.WithBlastJitter(func() int { return 0 }),
		service.WithBlastInitialDecisionHook(func() {
			attempts++
			if removed {
				return
			}
			removed = true
			_, herr := env.st.UpsertCachedMessages(ctx, env.tenantA.ID, []store.CachedMessage{{
				DeviceID: inboxDevA, ChatJID: lid + "@lid", ID: "pair-r11-e2e",
				SenderJID: lid + "@lid", Content: "hi",
			}}, store.UpsertCachedOptions{})
			require.NoError(t, herr)
		}))

	env.svc.RunBlastTick(ctx, env.now)
	require.True(t, removed, "hook landed the removal mid-decision")
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Len(t, recipients, 1)
	require.Equal(t, "pending", recipients[0].Status,
		"stale skip rolled back; retry paused on the new identity state, recipient not terminalized")
	require.Equal(t, 0, env.sender.uniqueSends(), "fail-closed: no send either way")
	require.GreaterOrEqual(t, attempts, 2,
		"round 12: stale decision explicitly refused (ErrBlastSnapshotChanged) and retried, not silently accepted")
}
