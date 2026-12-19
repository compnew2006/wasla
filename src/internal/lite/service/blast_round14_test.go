package service_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Round 14 part 2 (Instinct on #277): preview/create must not
// mark a number eligible when the block is on its evidenced
// linked LID only — the same result the final send decision
// gives (skipped_blocked), no preview/execution divergence. An
// unlinked LID block excludes nobody.
func TestBlastRound14PreviewCreateLinkedLIDBlockParity(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 500, 2000, 500)
	ctx := context.Background()
	blockedPhone, okPhone := "966500000001", "966500000002"
	lid := "555001001"
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, blockedPhone, lid))
	// Block ONLY the linked LID chat on the sender device.
	_, err := env.st.SetChatBlockedState(ctx, env.tenantA.ID, "", inboxDevA, lid+"@lid", true, 1000)
	require.NoError(t, err)
	// Unlinked LID block on the same device.
	_, err = env.st.SetChatBlockedState(ctx, env.tenantA.ID, "", inboxDevA, "555009999@lid", true, 1000)
	require.NoError(t, err)

	csvText := blastCSV(blastRowFor(blockedPhone, "Blocked"), blastRowFor(okPhone, "Ok"))
	preview, err := env.svc.PreviewDraft(env.ctxA, env.actorA, service.BlastPreviewInput{
		DeviceID: inboxDevA, Template: "Hi {{name}}", CSVText: csvText,
	})
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount,
		"linked-LID-blocked number is not eligible in preview")
	require.Len(t, preview.Excluded, 1)
	require.Equal(t, blockedPhone, preview.Excluded[0].Phone)
	require.Equal(t, "blocked", preview.Excluded[0].Reason)

	// Create agrees with preview: only the unblocked recipient
	// is persisted as sendable; the blocked row is excluded with
	// the blocked disposition, never sent.
	campaign := env.create(t, "r14-blocked-parity", csvText)
	recipients, total, err := env.st.ListBlastRecipients(ctx, env.tenantA.ID, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Equal(t, 2, total)
	byPhone := map[string]string{}
	for _, r := range recipients {
		byPhone[r.Phone] = r.Status
	}
	require.Equal(t, "skipped_blocked", byPhone[blockedPhone],
		"create disposition matches preview exclusion and send decision")
	require.NotEqual(t, "skipped_blocked", byPhone[okPhone])
	require.Equal(t, 0, env.sender.uniqueSends(), "nothing sent by preview/create")
}
