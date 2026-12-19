package service_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Round 15 (Instinct on #282), blockers 1+2 end to end through
// preview/create/send-decision with a fake sender and the test
// gate only (needs-browser/needs-live-test still owed):
//   - a legacy unknown-provenance cached pair (pair_evidence=0)
//     makes a LID-only block bind the candidate phone in
//     preview and create, exactly like the send decision;
//   - a newer opt-in on a phone linked to a STOP's LID only by
//     an unproven candidate does NOT lift the STOP in preview,
//     create, or the engine send decision; across a proven
//     link the same newer consent lifts it and the fake send
//     proceeds.
func TestBlastRound15LegacyCandidateBlockAndConsentLiftRules(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 500, 2000, 500)
	ctx := context.Background()
	seed := func(query string, args ...any) {
		_, err := env.st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}
	optInRow := func(phone, name string) string {
		// Consent attested 2026-12-01, after every STOP below.
		return fmt.Sprintf("%s,signup-form,2026-12-01,%s", phone, name)
	}

	// (1) Legacy cached pair + LID-only block.
	blockedPhone, okPhone := "966500000001", "966500000002"
	blockedLID := "555001001"
	seed(`INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, sender_jid, content,
		 timestamp, timestamp_ms, cached_at, updated_at, tenant_id, is_from_me, pair_evidence)
		VALUES ('', ?, ?, 'legacy-r15-svc', 9301, ?, 'hi', '', 1000, 1, 1, ?, 0, 0)`,
		inboxDevA, blockedLID+"@lid", blockedPhone+"@s.whatsapp.net", env.tenantA.ID)
	_, err := env.st.SetChatBlockedState(ctx, env.tenantA.ID, "", inboxDevA, blockedLID+"@lid", true, 1000)
	require.NoError(t, err)

	csvText := blastCSV(optInRow(blockedPhone, "Blocked"), optInRow(okPhone, "Ok"))
	preview, err := env.svc.PreviewDraft(env.ctxA, env.actorA, service.BlastPreviewInput{
		DeviceID: inboxDevA, Template: "Hi {{name}}", CSVText: csvText,
	})
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount,
		"legacy-candidate LID block excludes the phone in preview")
	require.Len(t, preview.Excluded, 1)
	require.Equal(t, blockedPhone, preview.Excluded[0].Phone)
	require.Equal(t, "blocked", preview.Excluded[0].Reason)

	campaign := env.create(t, "r15-legacy-block", csvText)
	recipients, _, err := env.st.ListBlastRecipients(ctx, env.tenantA.ID, campaign.ID, 10, 0)
	require.NoError(t, err)
	byPhone := map[string]string{}
	for _, r := range recipients {
		byPhone[r.Phone] = r.Status
	}
	require.Equal(t, "skipped_blocked", byPhone[blockedPhone],
		"create disposition matches preview for legacy-candidate block")
	require.Equal(t, 0, env.sender.uniqueSends(), "nothing sent by preview/create")

	// (2) Unproven candidate link + LID STOP + newer consent:
	// STOP stands in preview/create. STOP is attributed to
	// another device so the unresolved-LID device pause does
	// not mask the recipient-level verdict.
	stopPhone, stopLID := "966500000003", "555001003"
	require.NoError(t, env.st.LinkBlastLIDUnproven(ctx, env.tenantA.ID, stopPhone, stopLID))
	stopAt := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES (?, ?, 'inbound_keyword', ?, 'other-dev', '')`,
		env.tenantA.ID, "lid:"+stopLID, stopAt.Unix())

	csvStop := blastCSV(optInRow(stopPhone, "Stopped"), optInRow(okPhone, "Ok"))
	preview, err = env.svc.PreviewDraft(env.ctxA, env.actorA, service.BlastPreviewInput{
		DeviceID: inboxDevA, Template: "Hi {{name}}", CSVText: csvStop,
	})
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount,
		"newer consent via unproven link does not make the phone eligible")
	require.Len(t, preview.Excluded, 1)
	require.Equal(t, stopPhone, preview.Excluded[0].Phone)
	require.Equal(t, "opted_out", preview.Excluded[0].Reason,
		"STOP stands across an unproven link despite newer consent")

	campaign2 := env.create(t, "r15-unproven-stop", csvStop)
	recipients, _, err = env.st.ListBlastRecipients(ctx, env.tenantA.ID, campaign2.ID, 10, 0)
	require.NoError(t, err)
	byPhone = map[string]string{}
	for _, r := range recipients {
		byPhone[r.Phone] = r.Status
	}
	require.Equal(t, "skipped_optout", byPhone[stopPhone],
		"create terminalizes the unliftable STOP, never pending")

	// Send decision: campaign created while clean, then the
	// unproven candidate + LID STOP land; the engine must skip
	// the recipient (fake sender never called for them) even
	// though their attested consent postdates the STOP.
	sendPhone, sendLID := "966500000004", "555001004"
	campaign3 := env.create(t, "r15-send-decision",
		blastCSV(optInRow(sendPhone, "Send"), optInRow(okPhone, "Ok")))
	require.NoError(t, env.st.LinkBlastLIDUnproven(ctx, env.tenantA.ID, sendPhone, sendLID))
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES (?, ?, 'inbound_keyword', ?, 'other-dev', '')`,
		env.tenantA.ID, "lid:"+sendLID, stopAt.Unix())
	env.svc.RunBlastTick(ctx, env.now)
	env.svc.RunBlastTick(ctx, env.now.Add(2*time.Minute))
	_, recipients3, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign3.ID, 10, 0)
	require.NoError(t, err)
	byPhone = map[string]string{}
	for _, r := range recipients3 {
		byPhone[r.Phone] = r.Status
	}
	require.Equal(t, "skipped_optout", byPhone[sendPhone],
		"send decision: unproven link never transfers consent to lift STOP")
	require.Equal(t, "sent", byPhone[okPhone], "clean recipient sent via fake sender")

	// Proven link: the same newer consent lifts the STOP —
	// preview eligible and the fake send proceeds.
	provenPhone, provenLID := "966500000005", "555001005"
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, provenPhone, provenLID))
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES (?, ?, 'inbound_keyword', ?, 'other-dev', '')`,
		env.tenantA.ID, "lid:"+provenLID, stopAt.Unix())
	csvProven := blastCSV(optInRow(provenPhone, "Proven"))
	preview, err = env.svc.PreviewDraft(env.ctxA, env.actorA, service.BlastPreviewInput{
		DeviceID: inboxDevA, Template: "Hi {{name}}", CSVText: csvProven,
	})
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount,
		"newer consent across proven identity lifts the STOP in preview")
	campaign4 := env.create(t, "r15-proven-lift", csvProven)
	sendsBefore := env.sender.uniqueSends()
	env.svc.RunBlastTick(ctx, env.now.Add(4*time.Minute))
	_, recipients4, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign4.ID, 10, 0)
	require.NoError(t, err)
	require.Len(t, recipients4, 1)
	require.Equal(t, "sent", recipients4[0].Status,
		"send decision: proven identity + newer consent sends (fake)")
	require.Equal(t, sendsBefore+1, env.sender.uniqueSends())
}
