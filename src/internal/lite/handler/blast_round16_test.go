package handler_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Round 16 (Instinct on #283), blocker 2 at the API surface:
// mixed STOP removal (liftable phone record + STOP on an
// unproven identity link still blocking) must not answer bare
// success. DELETE answers 409 BLAST_OPT_OUT_STILL_SUPPRESSED
// with {removed:true, still_suppressed:true, warning} in the
// body, the remaining STOP row is still listed, and preview
// (token + device pair, isolated API alternative to the
// browser walk — needs-browser still owed) still excludes the
// recipient. Fake data only; gate locked by default.
func TestBlastRound16MixedOptOutRemovalAPI(t *testing.T) {
	t.Setenv(service.BlastFeatureGateEnv, "open")
	st, _, _, _, app, tokenA, _ := seedSendEnv(t)
	tenantA := tenantIDForToken(t, app, tokenA)
	superToken := setupSuperAdmin(t, app, "blast-super-passcode")
	admin := "/api/admin/blast"
	qA := "?tenant_id=" + tenantA
	ctx := context.Background()
	enableBlastForTenant(t, st, tenantA)

	phone, lid := "966500000005", "555001005"
	stopAt := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC).Unix()
	require.NoError(t, st.LinkBlastLIDUnproven(ctx, tenantA, phone, lid))
	for _, q := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
			VALUES (?, ?, 'manual', ?, '', '')`, []any{tenantA, phone, stopAt}},
		{`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
			VALUES (?, ?, 'inbound_keyword', ?, 'other-dev', '')`, []any{tenantA, "lid:" + lid, stopAt}},
		{`INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
			VALUES (?, ?, 'signup-form', ?, ?, ?)`, []any{tenantA, phone, stopAt + 3600, stopAt + 3600, stopAt + 3600}},
	} {
		_, err := st.ExecForTest(ctx, q.query, q.args...)
		require.NoError(t, err)
	}

	status, body, _ := doReq(t, app, "DELETE", admin+"/opt-outs/"+phone+qA, nil, superToken)
	require.Equal(t, http.StatusConflict, status,
		"mixed removal is not a bare success: %v", body)
	require.Equal(t, "BLAST_OPT_OUT_STILL_SUPPRESSED", body["code"])
	results, _ := body["results"].(map[string]any)
	require.Equal(t, true, results["removed"], "liftable record was deleted")
	require.Equal(t, true, results["still_suppressed"],
		"body explicitly says the recipient is still suppressed")
	require.NotEmpty(t, results["warning"], "explicit warning in the response body")
	require.Contains(t, results["warning"], "record removed, but",
		"round 17: mixed-removal warning matches removed:true")

	// The unproven-link STOP row remains listed.
	status, body, _ = doReq(t, app, "GET", admin+"/opt-outs"+qA, nil, superToken)
	require.Equal(t, http.StatusOK, status)
	list, _ := body["results"].(map[string]any)
	require.Equal(t, float64(1), list["total"], "only the liftable record was removed")
	data, _ := list["data"].([]any)
	require.Len(t, data, 1)
	require.Equal(t, "lid:"+lid, data[0].(map[string]any)["phone"])

	// Preview with token + device pair (isolated API
	// alternative; browser walk NOT claimed): still excluded.
	csvText := "phone,opt_in_source,opt_in_at,name\n" +
		phone + ",signup-form,2026-12-01,Mix\n" +
		"966500000002,signup-form,2026-12-01,Sara\n"
	status, body, _ = doReq(t, app, "POST", admin+"/preview"+qA, map[string]any{
		"device_id": hInboxDevA, "connection_id": "",
		"message_template": "Hi {{name}}", "csv_text": csvText,
	}, superToken)
	require.Equal(t, http.StatusOK, status, "preview body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.NotEmpty(t, results["preview_token"], "preview proof issued")
	require.Equal(t, float64(1), results["valid_count"],
		"still-suppressed recipient excluded in preview after mixed removal")
}
