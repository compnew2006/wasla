package service_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Round 10 (Instinct on #272), blocker 1, end to end through the
// public service surface with a fake sender only: a STOP file
// entry whose evidenced pair names the phone ONLY in the
// optional field (key=lid:X, phone=P, link_evidence, no lid
// field, no prior link/cached pair) is drained file -> DB by an
// engine tick; afterwards the suppression binds the phone form
// in preview, in campaign creation, and in the engine send
// decision — the file being empty no longer loses the pair.
func TestBlastRound10PrimaryKeyPairBlocksPreviewCreateAndSendAfterDrain(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	ctx := context.Background()
	phone, lid, other := "966500000001", "123456789", "966500000002"

	// Campaign created while the recipient is still clean, so the
	// send decision itself is what must stop them later.
	campaign := env.create(t, "r10-drain-1", blastCSV(
		blastRowFor(phone, "Ali"), blastRowFor(other, "Sara")))

	// The STOP exists only in the file, pair via primary key.
	entry := fmt.Sprintf(`{"tenant_id":%q,"key":"lid:%s","phone":%q,`+
		`"keyword":"stop","fingerprint":"fp-r10-e2e","link_evidence":true,"link_evidence_version":1,`+
		`"device_id":%q,"stopped_at_unix":%d}`+"\n",
		env.tenantA.ID, lid, phone, inboxDevA, env.now.Add(-time.Hour).Unix())
	writeStopOutboxRaw(t, env.st, entry)

	// Engine tick drains file -> DB, then decides sends: the
	// stopped recipient is skipped, the clean one is sent (fake).
	env.svc.RunBlastTick(ctx, env.now)
	env.svc.RunBlastTick(ctx, env.now.Add(2*time.Minute)) // pacing slot for the second recipient
	_, statErr := os.Stat(outboxPath(env))
	require.True(t, os.IsNotExist(statErr), "outbox drained by engine tick")
	require.Equal(t, 1, env.sender.uniqueSends(), "only the clean recipient was sent")
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	byPhone := map[string]string{}
	for _, r := range recipients {
		byPhone[r.Phone] = r.Status
	}
	require.Equal(t, "skipped_optout", byPhone[phone],
		"send decision blocks the phone form after drain")
	require.Equal(t, "sent", byPhone[other])

	// Preview after drain: the phone row is excluded opted_out.
	preview, err := env.svc.Preview(env.ctxA, env.actorA, inboxDevA, "",
		"Hi {{name}}", blastCSV(blastRowFor(phone, "Ali"), blastRowFor(other, "Sara")))
	require.NoError(t, err)
	require.Equal(t, 1, preview.ValidCount)
	require.Len(t, preview.Excluded, 1)
	require.Equal(t, "opted_out", preview.Excluded[0].Reason,
		"preview blocks the phone form after drain")

	// Create after drain: the stopped phone never becomes a
	// recipient.
	campaign2, created, err := env.svc.CreateCampaign(env.ctxA, env.actorA,
		env.withPreview(t, service.BlastCampaignInput{
			Name: "Promo2", DeviceID: inboxDevA, Template: "Hi {{name}}",
			CSVText:        blastCSV(blastRowFor(phone, "Ali"), blastRowFor(other, "Sara")),
			IdempotencyKey: "r10-drain-2",
		}))
	require.NoError(t, err)
	require.True(t, created)
	_, recipients2, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign2.ID, 10, 0)
	require.NoError(t, err)
	byPhone2 := map[string]string{}
	for _, r := range recipients2 {
		byPhone2[r.Phone] = r.Status
	}
	require.Equal(t, "skipped_optout", byPhone2[phone],
		"create terminalizes the stopped phone after drain, never pending")
	require.Equal(t, "pending", byPhone2[other])
}
