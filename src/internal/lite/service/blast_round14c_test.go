package service_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Round 14 follow-up (Instinct on #278): a LID with two
// candidate phones stays unresolved — preview/create exclude
// BOTH candidates when the LID is blocked, and the send
// decision refuses both; no first-candidate pick anywhere.
func TestBlastRound14AmbiguousLIDBlocksBothCandidates(t *testing.T) {
	ctx := context.Background()
	phoneA, phoneB, lid := "966500000001", "966500000002", "555001001"

	t.Run("preview and create exclude both", func(t *testing.T) {
		env := newBlastEnv(t)
		env.enableBlast(t, 500, 2000, 500)
		require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, phoneA, lid))
		require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, phoneB, lid))
		resolved, err := env.st.BlastPhoneForLID(ctx, env.tenantA.ID, lid)
		require.NoError(t, err)
		require.Equal(t, "", resolved, "ambiguous LID unresolved")
		_, err = env.st.SetChatBlockedState(ctx, env.tenantA.ID, "", inboxDevA, lid+"@lid", true, 1000)
		require.NoError(t, err)
		csvText := blastCSV(blastRowFor(phoneA, "A"), blastRowFor(phoneB, "B"))
		preview, err := env.svc.PreviewDraft(env.ctxA, env.actorA, service.BlastPreviewInput{
			DeviceID: inboxDevA, Template: "Hi {{name}}", CSVText: csvText,
		})
		require.NoError(t, err)
		require.Equal(t, 0, preview.ValidCount, "both candidates excluded in preview")
		require.Len(t, preview.Excluded, 2)
		for _, row := range preview.Excluded {
			require.Equal(t, "blocked", row.Reason)
		}
		// Create with a third valid recipient: both candidates
		// persist as skipped_blocked, never sendable.
		phoneC := "966500000003"
		campaign := env.create(t, "r14c-ambiguous",
			blastCSV(blastRowFor(phoneA, "A"), blastRowFor(phoneB, "B"), blastRowFor(phoneC, "C")))
		recipients, _, err := env.st.ListBlastRecipients(ctx, env.tenantA.ID, campaign.ID, 10, 0)
		require.NoError(t, err)
		byPhone := map[string]string{}
		for _, r := range recipients {
			byPhone[r.Phone] = r.Status
		}
		require.Equal(t, "skipped_blocked", byPhone[phoneA])
		require.Equal(t, "skipped_blocked", byPhone[phoneB])
		require.NotEqual(t, "skipped_blocked", byPhone[phoneC])
		require.Equal(t, 0, env.sender.uniqueSends())
	})

	t.Run("send decision refuses both after LID block", func(t *testing.T) {
		env := newBlastEnv(t)
		env.enableBlast(t, 500, 2000, 500)
		require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, phoneA, lid))
		require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, phoneB, lid))
		campaign := env.create(t, "r14c-send",
			blastCSV(blastRowFor(phoneA, "A"), blastRowFor(phoneB, "B")))
		_, err := env.st.SetChatBlockedState(ctx, env.tenantA.ID, "", inboxDevA, lid+"@lid", true, 1000)
		require.NoError(t, err)
		env.svc.RunBlastTick(ctx, env.now)
		require.Equal(t, 0, env.sender.uniqueSends(),
			"ambiguous LID block refuses both candidates at send time")
		got, _, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
		require.NoError(t, err)
		require.Equal(t, 2, got.Counts["skipped_blocked"])
	})
}
