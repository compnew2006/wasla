package service

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 10 (Instinct on #272), blocker 1: an evidenced identity
// pair naming one form ONLY in the primary key (key=lid:X with
// just a phone field, or key=phone with just a lid field) must
// survive the file -> DB transfer. The reader already recognizes
// the pair (validated identity set incl. primary key, round 9),
// but replay used to learn the link only when BOTH optional
// fields were present — after the file drained, with no prior
// link/cached pair, suppression bound only the key form. Now
// replay learns from the validated set, so both forms stay
// blocked after the file is empty. Fake data only; gate locked.
func TestBlastRound10PrimaryKeyPairRestoreKeepsBothFormsBlocked(t *testing.T) {
	ctx := context.Background()
	phone, lid := "966500000001", "123456789"
	deviceID := "1111111111@s.whatsapp.net"
	stoppedAt := time.Now().UTC().Add(-time.Hour).Unix()

	variants := map[string]string{
		"lid key + phone field only": `{"key":"lid:` + lid + `","phone":"` + phone + `"}`,
		"phone key + lid field only": `{"key":"` + phone + `","lid":"` + lid + `"}`,
	}
	for name, identity := range variants {
		t.Run(name, func(t *testing.T) {
			st, tenantID, dir := round6Store(t)
			path := filepath.Join(dir, blastStopOutboxFileName)
			// No prior link and no cached pair: the file entry is
			// the only place the pair exists.
			linked, err := st.BlastPhoneForLID(ctx, tenantID, lid)
			require.NoError(t, err)
			require.Empty(t, linked, "no link before restore")

			line := `{"tenant_id":"` + tenantID + `",` + identity[1:len(identity)-1] +
				`,"keyword":"stop","fingerprint":"fp-r10-` + name +
				`","link_evidence":true,"link_evidence_version":1,"device_id":"` + deviceID +
				`","stopped_at_unix":` + strconv.FormatInt(stoppedAt, 10) + `}` + "\n"
			require.NoError(t, os.WriteFile(path, []byte(line), 0o600))

			applied, unresolved, err := replayBlastStopOutboxFileStatus(ctx, st)
			require.NoError(t, err)
			require.Equal(t, 1, applied)
			require.Zero(t, unresolved)
			_, statErr := os.Stat(path)
			require.True(t, os.IsNotExist(statErr), "outbox file drained/removed")

			// The link was learned from the validated set.
			linked, err = st.BlastPhoneForLID(ctx, tenantID, lid)
			require.NoError(t, err)
			require.Equal(t, phone, linked, "link learned at restore from primary-key pair")

			// Suppression binds BOTH forms with the file empty:
			// DB recipient check, consistent check, watcher, and
			// the preview/create latest-stop map.
			for _, form := range []struct{ phone, jid string }{
				{phone, phone + "@s.whatsapp.net"},
				{"lid:" + lid, lid + "@lid"},
			} {
				optedOut, err := st.IsBlastOptedOutForRecipient(ctx, tenantID, form.phone, form.jid)
				require.NoError(t, err)
				require.True(t, optedOut, "DB check blocks %s after drain", form.phone)
				optedOut, err = blastOptedOutConsistent(ctx, st, tenantID, form.phone, form.jid)
				require.NoError(t, err)
				require.True(t, optedOut, "consistent check blocks %s after drain", form.phone)
				suppressed, err := blastWatcherSuppressedConsistent(ctx, st, tenantID,
					form.phone, form.jid, "", deviceID)
				require.NoError(t, err)
				require.True(t, suppressed, "watcher suppresses %s after drain", form.phone)
			}
			stops, _, err := st.BlastLatestStopTimes(ctx, tenantID, []string{phone})
			require.NoError(t, err)
			require.Equal(t, stoppedAt, stops[phone].Unix(),
				"preview/create stop map sees the restored STOP under the phone form")
		})
	}
}

// Round 10, blocker 2: the identity-link cache (cached_messages
// addressing pairs + blast_lid_links) can no longer change
// outside the snapshot guard, and the watcher reads recipient
// suppression + unresolved-LID as ONE consistent decision. A
// pair learned DURING the watcher check — between its DB
// recipient read and its DB unresolved-LID read — must force a
// retry that sees the recipient as opted out under the newly
// linked LID, never accept the stale mixed-state verdict.
func TestBlastRound10WatcherLinkCacheChangeMidDecisionRetries(t *testing.T) {
	ctx := context.Background()
	st, tenantID, _ := round6Store(t)
	phone, lid := "966500000001", "123456789"
	ourDevice := "1111111111@s.whatsapp.net"
	otherDevice := "2222222222@s.whatsapp.net"

	// STOP under the LID, attributed to ANOTHER device: not an
	// unresolved-LID pause for our device, and the recipient
	// phone is not yet linked to the LID — baseline verdict is
	// legitimately "not suppressed".
	require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, tenantID, "lid:"+lid,
		"stop", "fp-r10-watcher", otherDevice, "", time.Now().UTC().Add(-time.Hour)))
	_, err := st.FinalizeBlastOptOutPending(ctx, tenantID, "lid:"+lid)
	require.NoError(t, err)
	suppressed, err := blastWatcherSuppressedConsistent(ctx, st, tenantID,
		phone, phone+"@s.whatsapp.net", "", ourDevice)
	require.NoError(t, err)
	require.False(t, suppressed, "baseline: unlinked recipient, other-device LID STOP")

	// Mid-decision: ordinary ingest learns the phone<->LID pair
	// into the cached_messages identity cache (the real store
	// funnel, not a test-only registration).
	blastWatcherMidDecisionHook = func() {
		blastWatcherMidDecisionHook = nil
		_, err := st.UpsertCachedMessages(ctx, tenantID, []store.CachedMessage{{
			DeviceID: ourDevice, ChatJID: lid + "@lid", ID: "pair-r10-1",
			SenderJID: phone + "@s.whatsapp.net", Content: "hi",
		}}, store.UpsertCachedOptions{})
		require.NoError(t, err)
	}
	t.Cleanup(func() { blastWatcherMidDecisionHook = nil })
	suppressed, err = blastWatcherSuppressedConsistent(ctx, st, tenantID,
		phone, phone+"@s.whatsapp.net", "", ourDevice)
	require.NoError(t, err)
	require.True(t, suppressed,
		"link learned mid-decision forces retry; stale mixed-state verdict never accepted")
}

// Round 10, blocker 2 (registration completeness): every
// identity-link cache mutation bumps the snapshot generation at
// the store funnel — pair upsert, link row, prune — while
// ordinary non-pair traffic does not churn it.
func TestBlastRound10IdentityCacheMutationsRegisterSnapshot(t *testing.T) {
	ctx := context.Background()
	st, tenantID, _ := round6Store(t)
	phone, lid := "966500000001", "123456789"
	deviceID := "1111111111@s.whatsapp.net"

	gen := func() uint64 {
		g, inFlight := blastStopSnapshotState()
		require.Zero(t, inFlight, "no write left in flight")
		return g
	}

	// Non-pair traffic: no identity evidence, no bump.
	before := gen()
	_, err := st.UpsertCachedMessages(ctx, tenantID, []store.CachedMessage{{
		DeviceID: deviceID, ChatJID: phone + "@s.whatsapp.net", ID: "plain-1",
		SenderJID: phone + "@s.whatsapp.net", Content: "hi",
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	require.Equal(t, before, gen(), "non-pair cached traffic does not churn the snapshot")

	// Pair upsert (ingest learning): bump.
	_, err = st.UpsertCachedMessages(ctx, tenantID, []store.CachedMessage{{
		DeviceID: deviceID, ChatJID: lid + "@lid", ID: "pair-1",
		SenderJID: phone + "@s.whatsapp.net", Content: "hi",
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	require.Greater(t, gen(), before, "cached pair write registers under the snapshot guard")

	// blast_lid_links write: bump.
	before = gen()
	require.NoError(t, st.LinkBlastLID(ctx, tenantID, phone, lid))
	require.Greater(t, gen(), before, "link row write registers under the snapshot guard")

	// Prune (row removal can drop a pair): bump.
	before = gen()
	_, err = st.PruneCachedMessagesForRemovedDevices(ctx, tenantID)
	require.NoError(t, err)
	require.Greater(t, gen(), before, "cached-row prune registers under the snapshot guard")

	// Chat clear/delete (row removal): bump.
	before = gen()
	_, _, err = st.ClearChatData(ctx, tenantID, "", deviceID, lid+"@lid", time.Now().UnixMilli())
	require.NoError(t, err)
	require.Greater(t, gen(), before, "chat clear registers under the snapshot guard")
}
