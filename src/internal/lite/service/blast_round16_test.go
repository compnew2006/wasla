package service_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Round 16 (Instinct on #283), blockers 1+2 end to end with a
// fake sender and the test gate only (needs-browser /
// needs-live-test still owed):
//   - ambiguous link (phone with two proven LIDs): device
//     pause, consent lift, preview, create and send decision
//     all give the same fail-closed verdict;
//   - mixed STOP removal: deleting the liftable record while
//     an unproven-link STOP still blocks reports
//     still_suppressed explicitly, and the block is real in
//     preview/create afterwards. The isolated API alternative
//     (preview with token + device pair + create) is exercised
//     here and in the handler test; no browser walk is claimed.
func TestBlastRound16AmbiguousAgreementAndMixedRemoval(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 500, 2000, 500)
	ctx := context.Background()
	seed := func(query string, args ...any) {
		_, err := env.st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}
	optInRow := func(phone, name string) string {
		return fmt.Sprintf("%s,signup-form,2026-12-01,%s", phone, name)
	}
	stopAt := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	okPhone := "966500000002"

	// (1) Ambiguous: phone with two proven LIDs, STOP on one
	// LID attributed to another device (recipient verdict, not
	// masked by the device pause). Newer consent must not lift
	// anywhere.
	ambPhone, ambLID1, ambLID2 := "966500000001", "555001001", "555001002"
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, ambPhone, ambLID1))
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, ambPhone, ambLID2))
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES (?, ?, 'inbound_keyword', ?, 'other-dev', '')`,
		env.tenantA.ID, "lid:"+ambLID1, stopAt.Unix())

	resolved, err := env.st.BlastPhoneForLID(ctx, env.tenantA.ID, ambLID1)
	require.NoError(t, err)
	require.Equal(t, "", resolved, "ambiguous link resolves for nobody")

	csvAmb := blastCSV(optInRow(ambPhone, "Amb"), optInRow(okPhone, "Ok"))
	preview, err := env.svc.PreviewDraft(env.ctxA, env.actorA, service.BlastPreviewInput{
		DeviceID: inboxDevA, Template: "Hi {{name}}", CSVText: csvAmb,
	})
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount, "preview agrees: ambiguous STOP excludes")
	require.Len(t, preview.Excluded, 1)
	require.Equal(t, "opted_out", preview.Excluded[0].Reason)

	campaign := env.create(t, "r16-ambiguous", csvAmb)
	recipients, _, err := env.st.ListBlastRecipients(ctx, env.tenantA.ID, campaign.ID, 10, 0)
	require.NoError(t, err)
	byPhone := map[string]string{}
	for _, r := range recipients {
		byPhone[r.Phone] = r.Status
	}
	require.Equal(t, "skipped_optout", byPhone[ambPhone], "create agrees with preview")

	// Send decision: campaign created clean, ambiguity + STOP
	// land after; engine skips, fake sender never called for
	// the ambiguous recipient.
	sendPhone, sendLID1, sendLID2 := "966500000003", "555001003", "555001004"
	campaign2 := env.create(t, "r16-ambiguous-send",
		blastCSV(optInRow(sendPhone, "Send"), optInRow(okPhone, "Ok")))
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, sendPhone, sendLID1))
	require.NoError(t, env.st.LinkBlastLID(ctx, env.tenantA.ID, sendPhone, sendLID2))
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES (?, ?, 'inbound_keyword', ?, 'other-dev', '')`,
		env.tenantA.ID, "lid:"+sendLID1, stopAt.Unix())
	env.svc.RunBlastTick(ctx, env.now)
	env.svc.RunBlastTick(ctx, env.now.Add(2*time.Minute))
	_, recipients2, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign2.ID, 10, 0)
	require.NoError(t, err)
	byPhone = map[string]string{}
	for _, r := range recipients2 {
		byPhone[r.Phone] = r.Status
	}
	require.Equal(t, "skipped_optout", byPhone[sendPhone],
		"send decision agrees: ambiguous STOP never lifts on newer consent")
	require.Equal(t, "sent", byPhone[okPhone], "clean recipient sent via fake sender")

	// Device pause agreement: same ambiguous STOP attributed
	// to THIS device pauses it (one-direction uniqueness does
	// not lift).
	seed(`UPDATE blast_opt_outs SET device_id = ? WHERE tenant_id = ? AND phone = ?`,
		inboxDevA, env.tenantA.ID, "lid:"+ambLID1)
	pause, err := env.st.BlastUnresolvedLIDOptOut(ctx, env.tenantA.ID, "", inboxDevA)
	require.NoError(t, err)
	require.True(t, pause, "device pause agrees: ambiguous link does not lift it")
	seed(`UPDATE blast_opt_outs SET device_id = 'other-dev' WHERE tenant_id = ? AND phone = ?`,
		env.tenantA.ID, "lid:"+ambLID1)

	// (2) Mixed removal: liftable phone record + unproven-link
	// LID STOP still blocking. Removal deletes the first and
	// MUST report still_suppressed; preview/create still block.
	mixPhone, mixLID := "966500000005", "555001005"
	require.NoError(t, env.st.LinkBlastLIDUnproven(ctx, env.tenantA.ID, mixPhone, mixLID))
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES (?, ?, 'manual', ?, '', '')`, env.tenantA.ID, mixPhone, stopAt.Unix())
	seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
		VALUES (?, ?, 'inbound_keyword', ?, 'other-dev', '')`,
		env.tenantA.ID, "lid:"+mixLID, stopAt.Unix())
	seed(`INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
		VALUES (?, ?, 'signup-form', ?, ?, ?)`,
		env.tenantA.ID, mixPhone, stopAt.Unix()+3600, stopAt.Unix()+3600, stopAt.Unix()+3600)

	removal, err := env.svc.RemoveOptOutWithState(env.ctxA, env.actorA, mixPhone)
	require.NoError(t, err)
	require.True(t, removal.Removed, "liftable record deleted")
	require.True(t, removal.StillSuppressed,
		"mixed removal explicitly reports the recipient is still suppressed")

	csvMix := blastCSV(optInRow(mixPhone, "Mix"), optInRow(okPhone, "Ok"))
	preview, err = env.svc.PreviewDraft(env.ctxA, env.actorA, service.BlastPreviewInput{
		DeviceID: inboxDevA, Template: "Hi {{name}}", CSVText: csvMix,
	})
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount, "block is real in preview after mixed removal")
	require.Len(t, preview.Excluded, 1)
	require.Equal(t, mixPhone, preview.Excluded[0].Phone)
	require.Equal(t, "opted_out", preview.Excluded[0].Reason)

	campaign3 := env.create(t, "r16-mixed-removal", csvMix)
	recipients3, _, err := env.st.ListBlastRecipients(ctx, env.tenantA.ID, campaign3.ID, 10, 0)
	require.NoError(t, err)
	byPhone = map[string]string{}
	for _, r := range recipients3 {
		byPhone[r.Phone] = r.Status
	}
	require.Equal(t, "skipped_optout", byPhone[mixPhone],
		"block is real in create/send decision after mixed removal")
}
