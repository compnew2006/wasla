package service_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 12 (Instinct on #274): a STOP landing DURING the initial
// decision transaction — after the disposition was computed,
// before commit — must roll the disposition back via the
// in-transaction file re-verify, then retry on the new state.
// Here the recipient has no STOP at decision start (would send);
// a file STOP for the phone lands before commit. Expected: no
// send, retry terminalizes skipped_optout on the fresh state.
func TestBlastRound12StopDuringDecisionTxRollsBack(t *testing.T) {
	env := newBlastEnv(t)
	env.enableBlast(t, 100, 300, 200)
	phone := "966500000001"
	campaign := env.create(t, "r12-midtx-1", blastCSV(blastRowFor(phone, "Ali")))

	appended := false
	store.SetBlastDecideBeforeCommitHookForTest(func() {
		if appended {
			return
		}
		appended = true
		// Append a durable file STOP directly (registered write
		// happens in production append; here the file change
		// alone must be caught by the in-tx re-verify).
		path := filepath.Join(filepath.Dir(env.st.Path()), "blast-stop-outbox.jsonl")
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		require.NoError(t, err)
		line := `{"tenant_id":"` + env.tenantA.ID + `","key":"` + phone +
			`","keyword":"stop","fingerprint":"fp-r12-midtx","device_id":"` + inboxDevA +
			`","stopped_at_unix":` + itoa(env.now.Add(-time.Minute).Unix()) + "}\n"
		_, err = f.WriteString(line)
		require.NoError(t, err)
		require.NoError(t, f.Close())
	})
	defer store.SetBlastDecideBeforeCommitHookForTest(nil)

	env.svc.RunBlastTick(context.Background(), env.now)
	require.True(t, appended, "STOP landed inside the decision transaction")
	require.Equal(t, 0, env.sender.uniqueSends(), "stale send decision rolled back, never dispatched")
	_, recipients, _, err := env.svc.GetCampaign(env.ctxA, env.actorA, campaign.ID, 10, 0)
	require.NoError(t, err)
	require.Len(t, recipients, 1)
	require.Equal(t, "skipped_optout", recipients[0].Status,
		"retry on fresh state terminalizes on the STOP that landed mid-transaction")
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b []byte
	for v > 0 {
		b = append([]byte{byte('0' + v%10)}, b...)
		v /= 10
	}
	if neg {
		return "-" + string(b)
	}
	return string(b)
}
