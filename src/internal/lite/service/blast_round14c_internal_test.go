package service

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 14 follow-up (Instinct on #278): inbound STOP addressing
// is link evidence only when chat/sender/sender-alt all name
// the same party. Conflicting forms learn no link and key by
// the chat form alone (unresolved, fail-closed); consistent
// SenderAlt addressing still evidences the pair.
func TestBlastRound14StopAddressingEvidenceQuality(t *testing.T) {
	ctx := context.Background()
	phoneA, phoneB, lid := "966500000001", "966500000002", "555001001"

	// Conflicting: LID chat, sender phone A, sender-alt phone B.
	intent, ok := blastStopFromMessage(ctx, nil, "tnt", &store.CachedMessage{
		ChatJID: lid + "@lid", SenderJID: phoneA + "@s.whatsapp.net",
		Content: "STOP",
	}, phoneB+"@s.whatsapp.net", nil)
	require.True(t, ok)
	require.Equal(t, "lid:"+lid, intent.Key, "conflicting addressing keys by LID chat alone")
	require.False(t, intent.LinkEvidence, "conflicting forms are not link evidence")
	require.Equal(t, "", intent.Phone)

	// Conflicting: phone chat A, sender LID, sender-alt phone B.
	intent, ok = blastStopFromMessage(ctx, nil, "tnt", &store.CachedMessage{
		ChatJID: phoneA + "@s.whatsapp.net", SenderJID: lid + "@lid",
		Content: "STOP",
	}, phoneB+"@s.whatsapp.net", nil)
	require.True(t, ok)
	require.Equal(t, phoneA, intent.Key)
	require.False(t, intent.LinkEvidence)

	// Consistent: LID chat + SenderAlt phone = evidenced pair.
	intent, ok = blastStopFromMessage(ctx, nil, "tnt", &store.CachedMessage{
		ChatJID: lid + "@lid", SenderJID: lid + "@lid", Content: "STOP",
	}, phoneA+"@s.whatsapp.net", nil)
	require.True(t, ok)
	require.Equal(t, phoneA, intent.Key)
	require.True(t, intent.LinkEvidence, "consistent SenderAlt addressing evidences the pair")
	require.Equal(t, lid, intent.LID)
}
