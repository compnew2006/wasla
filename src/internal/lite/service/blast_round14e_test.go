package service_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 14 follow-up 3 (Instinct on #280): an event rejected
// as link evidence (conflicting addressing) is cached but
// produces no link in preview/create/send paths; a legacy
// unproven wrong link does not make the number eligible or
// lift the STOP.
func TestBlastRound14RejectedEventAndLegacyLinkNoEligibility(t *testing.T) {
	ctx := context.Background()
	phoneA, phoneB, lid := "966500000001", "966500000002", "555001001"

	t.Run("conflicting STOP event cached, no link anywhere", func(t *testing.T) {
		env := newBlastEnv(t)
		env.enableBlast(t, 500, 2000, 500)
		ingest := service.NewEventIngest(env.st, service.NewTenantService(env.st), nil)
		require.NoError(t, ingest.Ingest(ctx, service.IngestEvent{
			DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED",
			ChatJID: lid + "@lid", SenderAltJID: phoneB + "@s.whatsapp.net",
			Message: &store.CachedMessage{
				DeviceID: inboxDevA, ChatJID: lid + "@lid", ID: "conflict-stop",
				SenderJID: phoneA + "@s.whatsapp.net", Content: "stop",
				TimestampMs: env.now.UnixMilli(),
			},
		}))
		resolved, err := env.st.BlastPhoneForLID(ctx, env.tenantA.ID, lid)
		require.NoError(t, err)
		require.Equal(t, "", resolved, "rejected event creates no link")
		// Preview: neither candidate eligible (unresolved LID
		// STOP pauses the device; no link picks a winner).
		preview, err := env.svc.PreviewDraft(env.ctxA, env.actorA, service.BlastPreviewInput{
			DeviceID: inboxDevA, Template: "Hi {{name}}",
			CSVText: blastCSV(blastRowFor(phoneA, "A"), blastRowFor(phoneB, "B")),
		})
		require.NoError(t, err)
		require.Equal(t, 0, preview.ValidCount)
		for _, row := range preview.Excluded {
			require.Equal(t, "unresolved_lid_opt_out", row.Reason)
		}
		// Lift attempt by phone form must not lift the LID STOP.
		_ = env.svc.RemoveOptOut(env.ctxA, env.actorA, phoneA)
		preview, err = env.svc.PreviewDraft(env.ctxA, env.actorA, service.BlastPreviewInput{
			DeviceID: inboxDevA, Template: "Hi {{name}}",
			CSVText: blastCSV(blastRowFor(phoneA, "A")),
		})
		require.NoError(t, err)
		require.Equal(t, 0, preview.ValidCount, "STOP lift via unproven form does not lift")
	})

	t.Run("legacy wrong sole link does not make eligible", func(t *testing.T) {
		env := newBlastEnv(t)
		env.enableBlast(t, 500, 2000, 500)
		_, err := env.st.ExecForTest(ctx,
			`INSERT INTO blast_lid_links (tenant_id, phone, lid, created_at, evidence)
			 VALUES (?, ?, ?, 100, '')`, env.tenantA.ID, phoneA, lid)
		require.NoError(t, err)
		_, err = env.st.ExecForTest(ctx,
			`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
			 VALUES (?, ?, 'inbound_keyword', ?, ?, '')`,
			env.tenantA.ID, "lid:"+lid, env.now.Unix(), inboxDevA)
		require.NoError(t, err)
		preview, err := env.svc.PreviewDraft(env.ctxA, env.actorA, service.BlastPreviewInput{
			DeviceID: inboxDevA, Template: "Hi {{name}}",
			CSVText: blastCSV(blastRowFor(phoneA, "A"), blastRowFor(phoneB, "B")),
		})
		require.NoError(t, err)
		require.Equal(t, 0, preview.ValidCount,
			"legacy-linked candidate excluded; unresolved pause excludes the rest")
		resolved, err := env.st.BlastPhoneForLID(ctx, env.tenantA.ID, lid)
		require.NoError(t, err)
		require.Equal(t, "", resolved)
	})
}
