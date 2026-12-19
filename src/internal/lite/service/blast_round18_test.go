package service_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Round 18 (Instinct on #288): a trusted STOP restored while a
// strictly newer consent already stands is superseded into
// history only (no active/pending row, file drained). If identity
// ambiguity appears AFTER that drain, the history STOP must be
// re-evaluated under the new link state: the device pause returns
// and the newer consent no longer lifts the recipient while the
// identity is ambiguous/unproven. Clearing the ambiguity makes
// the same history STOP liftable again — it is never dropped.
// Fake sender only; Blast stays gate-locked in production.
func TestBlastRound18HistoryOnlyStopReevaluatedWhenAmbiguityAppears(t *testing.T) {
	for _, keyForm := range []string{"phone", "lid"} {
		for _, ambiguity := range []string{"competing-phone", "second-lid", "unproven-candidate"} {
			t.Run(keyForm+"-keyed restore/"+ambiguity, func(t *testing.T) {
				env := newBlastEnv(t)
				env.enableBlast(t, 500, 2000, 500)
				ctx := context.Background()
				phone, lid := "966500000001", "555001001"
				competingPhone := "966500000099"
				stoppedAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
				consentAt := stoppedAt.Add(24 * time.Hour)

				// Newer documented consent already stands at restore.
				_, err := env.st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, ?, ?)`,
					env.tenantA.ID, phone, consentAt.Unix(), consentAt.Unix(), consentAt.Unix())
				require.NoError(t, err)

				key := phone
				if keyForm == "lid" {
					key = "lid:" + lid
				}
				line := fmt.Sprintf(
					`{"tenant_id":%q,"key":%q,"phone":%q,"lid":%q,"keyword":"stop",`+
						`"fingerprint":"fp-r18-history","link_evidence":true,`+
						`"link_evidence_version":1,"device_id":%q,"stopped_at_unix":%s}`+"\n",
					env.tenantA.ID, key, phone, lid, inboxDevA,
					strconv.FormatInt(stoppedAt.Unix(), 10))
				require.NoError(t, os.WriteFile(outboxPath(env), []byte(line), 0o600))

				// Engine tick replays/drains: trusted + unambiguous at
				// restore, newer consent supersedes -> history only.
				env.svc.RunBlastTick(ctx, env.now)
				_, statErr := os.Stat(outboxPath(env))
				require.True(t, os.IsNotExist(statErr), "outbox drained")
				_, err = env.st.GetBlastOptOut(ctx, env.tenantA.ID, key)
				require.Error(t, err, "no active opt-out row: STOP is history-only")
				stops, unliftable, err := env.st.BlastLatestStopTimes(ctx, env.tenantA.ID, []string{phone})
				require.NoError(t, err)
				require.Equal(t, stoppedAt.Unix(), stops[phone].Unix(), "history STOP retained")
				require.False(t, unliftable[phone], "unambiguous identity: consent may lift")
				pause, err := env.st.BlastUnresolvedLIDOptOut(ctx, env.tenantA.ID, "", inboxDevA)
				require.NoError(t, err)
				require.False(t, pause, "no device pause while identity is proven")
				optedOut, err := env.st.IsBlastOptedOutForRecipient(ctx, env.tenantA.ID, phone, phone+"@s.whatsapp.net")
				require.NoError(t, err)
				require.False(t, optedOut, "newer consent lifts while identity is proven")

				csvText := blastCSV(fmt.Sprintf("%s,signup-form,2026-12-02,Ali", phone))
				campaign := env.create(t, "r18-history-"+keyForm+"-"+ambiguity, csvText)

				// Ambiguity appears after the drain.
				ambiguityPhone, ambiguityLID := competingPhone, lid
				switch ambiguity {
				case "competing-phone":
					require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, competingPhone, lid))
				case "second-lid":
					ambiguityPhone, ambiguityLID = phone, "555001099"
					require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, phone, ambiguityLID))
				case "unproven-candidate":
					ambiguityPhone, ambiguityLID = phone, "555001099"
					require.NoError(t, env.st.LinkBlastLIDUnproven(ctx, env.tenantA.ID, phone, ambiguityLID))
				}

				pause, err = env.st.BlastUnresolvedLIDOptOut(ctx, env.tenantA.ID, "", inboxDevA)
				require.NoError(t, err)
				require.True(t, pause, "history-only STOP pauses its device once identity is ambiguous")
				pause, err = env.st.BlastUnresolvedLIDOptOut(ctx, env.tenantA.ID, "", "2222222222@s.whatsapp.net")
				require.NoError(t, err)
				require.False(t, pause, "history scope preserved: other device not paused")
				pause, err = env.st.BlastUnresolvedLIDOptOut(ctx, env.tenantB.ID, "", inboxDevA)
				require.NoError(t, err)
				require.False(t, pause, "history STOP is tenant-scoped")
				pause, err = env.st.BlastUnresolvedLIDOptOut(ctx, env.tenantA.ID, "conn-x", inboxDevA)
				require.NoError(t, err)
				require.False(t, pause, "history connection scope preserved")

				optedOut, err = env.st.IsBlastOptedOutForRecipient(ctx, env.tenantA.ID, phone, phone+"@s.whatsapp.net")
				require.NoError(t, err)
				require.True(t, optedOut, "consent does not lift through ambiguous identity")
				stops, unliftable, err = env.st.BlastLatestStopTimes(ctx, env.tenantA.ID, []string{phone})
				require.NoError(t, err)
				require.Equal(t, stoppedAt.Unix(), stops[phone].Unix(), "STOP not dropped under ambiguity")
				require.True(t, unliftable[phone], "preview/create classification agrees: unliftable")

				preview, err := env.svc.PreviewDraft(env.ctxA, env.actorA, service.BlastPreviewInput{
					DeviceID: inboxDevA, Template: "Hi {{name}}", CSVText: csvText,
				})
				require.NoError(t, err)
				require.Zero(t, preview.ValidCount, "preview excludes under ambiguity")
				require.Len(t, preview.Excluded, 1)
				require.Equal(t, "opted_out", preview.Excluded[0].Reason)

				// Removal honesty: no active record exists, but the
				// history STOP still blocks — explicit still-suppressed,
				// nothing deleted, never a bare not-found.
				removal, err := env.svc.RemoveOptOutWithState(env.ctxA, env.actorA, phone)
				require.ErrorIs(t, err, service.ErrBlastOptOutStillSuppressed)
				require.False(t, removal.Removed)
				require.True(t, removal.StillSuppressed)

				// Send decision: campaign pauses fail-closed, fake
				// gateway is never called.
				env.svc.RunBlastTick(ctx, env.now)
				got, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
				require.NoError(t, err)
				require.Equal(t, "paused", got.Status, "engine pauses on history-only STOP + ambiguity")
				require.Len(t, recipients, 1)
				require.Equal(t, "pending", recipients[0].Status)
				require.Zero(t, env.sender.uniqueSends(), "fake gateway never called under ambiguity")

				// Ambiguity clears: the same history STOP is liftable
				// by the newer consent again (re-evaluated, not dropped).
				_, err = env.st.ExecForTest(ctx,
					`DELETE FROM blast_lid_links WHERE tenant_id = ? AND phone = ? AND lid = ?`,
					env.tenantA.ID, ambiguityPhone, ambiguityLID)
				require.NoError(t, err)
				pause, err = env.st.BlastUnresolvedLIDOptOut(ctx, env.tenantA.ID, "", inboxDevA)
				require.NoError(t, err)
				require.False(t, pause, "pause lifts when identity is proven again")
				optedOut, err = env.st.IsBlastOptedOutForRecipient(ctx, env.tenantA.ID, phone, phone+"@s.whatsapp.net")
				require.NoError(t, err)
				require.False(t, optedOut, "newer consent lifts again once identity is proven")
				stops, unliftable, err = env.st.BlastLatestStopTimes(ctx, env.tenantA.ID, []string{phone})
				require.NoError(t, err)
				require.Equal(t, stoppedAt.Unix(), stops[phone].Unix(), "history STOP still retained")
				require.False(t, unliftable[phone])

				_, err = env.svc.ResumeCampaign(env.ctxA, env.actorA, campaign.ID)
				require.NoError(t, err)
				env.svc.RunBlastTick(ctx, env.now.Add(2*time.Minute))
				got, recipients, _, err = env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
				require.NoError(t, err)
				require.Equal(t, "completed", got.Status)
				require.Equal(t, "sent", recipients[0].Status, "send proceeds via fake gateway after re-proof")
				require.Equal(t, 1, env.sender.uniqueSends())
			})
		}
	}
}
