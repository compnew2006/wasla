package service

import (
	"context"
	"errors"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 12 (Instinct on #274, canonicalization scope): stored
// addressing forms vary ("+966…:3@s.whatsapp.net", "<lid>:4@lid")
// while suppression queries match canonical keys. A form
// difference must never change the block result nor escape the
// snapshot registration.
func TestBlastRound12CanonicalAddressForms(t *testing.T) {
	ctx := context.Background()
	st, tenantID, _ := round6Store(t)
	phone, lid := "966500000001", "123456789"
	deviceID := "1111111111@s.whatsapp.net"

	// Pair stored ONLY in variant forms.
	_, err := st.UpsertCachedMessages(ctx, tenantID, []store.CachedMessage{{
		DeviceID: deviceID, ChatJID: lid + ":4@lid", ID: "pair-r12",
		SenderJID: "+" + phone + ":3@s.whatsapp.net", Content: "hi",
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)

	keys, err := st.BlastIdentityKeys(ctx, tenantID, phone, "")
	require.NoError(t, err)
	require.Contains(t, keys, "lid:"+lid, "variant stored pair still expands phone -> LID")
	keys, err = st.BlastIdentityKeys(ctx, tenantID, "lid:"+lid, "")
	require.NoError(t, err)
	require.Contains(t, keys, phone, "variant stored pair still expands LID -> phone")

	resolved, err := st.BlastPhoneForLID(ctx, tenantID, lid+":4@lid")
	require.NoError(t, err)
	require.Equal(t, phone, resolved, "variant queried LID resolves canonical phone")

	// Link learned in variant forms is stored canonical and
	// matches canonical lookup.
	require.NoError(t, st.LinkBlastLID(ctx, tenantID, "00"+phone+"@s.whatsapp.net", lid+":9@lid"))
	keys, err = st.BlastIdentityKeys(ctx, tenantID, "+"+phone, "")
	require.NoError(t, err)
	require.Contains(t, keys, "lid:"+lid)

	// Form-only update of the cached row (same canonical pair,
	// different spelling) does not change the match — and a
	// removal in variant spelling still registers.
	gen := func() uint64 {
		g, inFlight := blastStopSnapshotState()
		require.Zero(t, inFlight)
		return g
	}
	before := gen()
	_, err = st.UpsertCachedMessages(ctx, tenantID, []store.CachedMessage{{
		DeviceID: deviceID, ChatJID: lid + "@lid", ID: "pair-r12",
		SenderJID: lid + ":7@lid", Content: "hi",
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	require.Greater(t, gen(), before,
		"pair removal written in variant form still registers under the snapshot guard")
}

// Round 12: unclaim on decision exhaustion retries — a single
// failed release must not strand the recipient; persistent
// failure is bounded (lease reclaim is the durable backstop).
func TestBlastRound12UnclaimRetries(t *testing.T) {
	svc := &BlastService{}
	recipient := &store.BlastRecipient{ID: "r12-unclaim"}

	calls := 0
	blastUnclaimAttemptHook = func() error {
		calls++
		if calls < 3 {
			return errors.New("transient")
		}
		return nil
	}
	defer func() { blastUnclaimAttemptHook = nil }()
	svc.unclaimBlastRecipientGuaranteed(context.Background(), recipient)
	require.Equal(t, 3, calls, "release retried until success")

	calls = 0
	blastUnclaimAttemptHook = func() error {
		calls++
		return errors.New("down")
	}
	svc.unclaimBlastRecipientGuaranteed(context.Background(), recipient)
	require.Equal(t, 5, calls, "persistent failure bounded; lease reclaim releases later, no send follows")
}
