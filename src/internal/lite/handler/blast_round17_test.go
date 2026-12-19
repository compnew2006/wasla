package handler_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Round 17 (Instinct on #284), defect 2 at the API surface:
// (a) normal removal answers 200 JSON {removed:true,
// still_suppressed:false} — the pinned Gowa-Lite UI (7873354)
// awaits the DELETE, ignores the body, and axios resolves any
// 2xx, so this is compatible with the old 204 expectation;
// (b) a file-side refusal (STOP in the outbox on an unproven
// identity link) answers 409 {removed:false,
// still_suppressed:true} and its warning must say NOTHING was
// removed — never claim a record was deleted. The DB record
// stays listed. Fake data only; gate opened in-test only.
func TestBlastRound17OptOutRemovalHonestWarningAPI(t *testing.T) {
	t.Setenv(service.BlastFeatureGateEnv, "open")
	st, _, _, _, app, tokenA, _ := seedSendEnv(t)
	tenantA := tenantIDForToken(t, app, tokenA)
	superToken := setupSuperAdmin(t, app, "blast-super-passcode")
	admin := "/api/admin/blast"
	qA := "?tenant_id=" + tenantA
	ctx := context.Background()
	enableBlastForTenant(t, st, tenantA)

	stopAt := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC).Unix()
	seedOptOutWithNewerOptIn := func(phone string) {
		_, err := st.ExecForTest(ctx, `
INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
VALUES (?, ?, 'manual', ?, '', '')`, tenantA, phone, stopAt)
		require.NoError(t, err)
		_, err = st.ExecForTest(ctx, `
INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
VALUES (?, ?, 'signup-form', ?, ?, ?)`,
			tenantA, phone, stopAt+3600, stopAt+3600, stopAt+3600)
		require.NoError(t, err)
	}

	// (a) Normal removal: 200 JSON, explicit outcome.
	normalPhone := "966500000007"
	seedOptOutWithNewerOptIn(normalPhone)
	status, body, _ := doReq(t, app, "DELETE", admin+"/opt-outs/"+normalPhone+qA, nil, superToken)
	require.Equal(t, http.StatusOK, status, "normal removal body: %v", body)
	require.Equal(t, "SUCCESS", body["code"])
	results, _ := body["results"].(map[string]any)
	require.Equal(t, true, results["removed"])
	require.Equal(t, false, results["still_suppressed"])
	_, hasWarning := results["warning"]
	require.False(t, hasWarning, "no warning on a clean removal")

	// (b) File-side refusal: pre-027 STOP record (unproven
	// candidate pair) in the outbox naming the recipient.
	phone, lid := "966500000008", "555001008"
	seedOptOutWithNewerOptIn(phone)
	outboxPath := filepath.Join(filepath.Dir(st.Path()), "blast-stop-outbox.jsonl")
	line := `{"tenant_id":"` + tenantA + `","key":"` + phone + `","phone":"` + phone +
		`","lid":"` + lid + `","keyword":"stop","fingerprint":"fp-r17-file-refusal",` +
		`"link_evidence":true,"device_id":"other-dev","stopped_at_unix":` +
		strconv.FormatInt(stopAt, 10) + `}` + "\n"
	require.NoError(t, os.WriteFile(outboxPath, []byte(line), 0o600))

	status, body, _ = doReq(t, app, "DELETE", admin+"/opt-outs/"+phone+qA, nil, superToken)
	require.Equal(t, http.StatusConflict, status, "file-side refusal body: %v", body)
	require.Equal(t, "BLAST_OPT_OUT_STILL_SUPPRESSED", body["code"])
	results, _ = body["results"].(map[string]any)
	require.Equal(t, false, results["removed"], "nothing was deleted")
	require.Equal(t, true, results["still_suppressed"])
	warning, _ := results["warning"].(string)
	require.Contains(t, warning, "NOT removed",
		"warning must state nothing was removed")
	require.NotContains(t, warning, "record removed, but",
		"warning must never claim a deletion that did not happen")
	require.True(t, strings.Contains(warning, "nothing was deleted"))

	// The DB record is still listed — refusal deleted nothing.
	status, body, _ = doReq(t, app, "GET", admin+"/opt-outs"+qA, nil, superToken)
	require.Equal(t, http.StatusOK, status)
	list, _ := body["results"].(map[string]any)
	require.Equal(t, float64(1), list["total"], "refused removal leaves the record listed")
}
