package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/blaststop"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// STOP/opt-in pilot conformance (owner decision 2026-12-25):
// the pure blaststop decision core is fuzz/property tested in
// its own package; these tests prove the REAL SQLite paths
// agree with it — recipient suppression and latest-STOP
// classification across direct/proven/unproven/no identity
// links, and the SQL scope merges (manual add, pending merge,
// finalize-into-existing) against blaststop.MergeScope. Blast
// itself stays closed: no plan is enabled here, no campaign
// is created, nothing is sent.

// TestBlastStopDecisionConformanceSQLite drives generated
// stop/opt-in instants (older, equal, strictly newer, absent)
// through IsBlastOptedOutForRecipient and BlastLatestStopTimes
// for each identity classification and compares against the
// blaststop core fed the same classified records.
func TestBlastStopDecisionConformanceSQLite(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	phone, lid := "966500000001", "555001001"
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}

	scenarios := []struct {
		name       string
		stopKey    string
		link       string // "", "proven", "unproven"
		provenStop bool   // classification the core must receive
		names      bool   // stop names this recipient at all
	}{
		{"direct phone STOP", phone, "", true, true},
		{"LID STOP, proven link", "lid:" + lid, "proven", true, true},
		{"LID STOP, unproven link", "lid:" + lid, "unproven", false, true},
		{"LID STOP, no link", "lid:" + lid, "", false, false},
	}
	caseNum := 0
	for _, scenario := range scenarios {
		for _, stopAt := range []int64{1000, 2000} {
			for _, optInAt := range []int64{0, 500, 999, 1000, 1001, 1999, 2000, 2001} {
				caseNum++
				tenant := fmt.Sprintf("tnt_conf_%d", caseNum)
				_, err := st.CreateTenant(ctx, &store.Tenant{ID: tenant, Name: tenant})
				require.NoError(t, err)
				switch scenario.link {
				case "proven":
					require.NoError(t, st.LinkBlastLID(ctx, tenant, phone, lid))
				case "unproven":
					require.NoError(t, st.LinkBlastLIDUnproven(ctx, tenant, phone, lid))
				}
				seed(`INSERT INTO blast_opt_outs (tenant_id, phone, source, created_at, device_id, connection_id)
					VALUES (?, ?, 'inbound_keyword', ?, 'dev-1', 'conn-1')`,
					tenant, scenario.stopKey, stopAt)
				var optIns []blaststop.OptIn
				if optInAt > 0 {
					seed(`INSERT INTO blast_opt_ins (tenant_id, phone, source, opted_in_at, created_at, updated_at)
						VALUES (?, ?, 'signup-form', ?, ?, ?)`,
						tenant, phone, optInAt, optInAt, optInAt)
					optIns = append(optIns, blaststop.OptIn{
						At: time.Unix(optInAt, 0).UTC(), IdentityProven: true})
				}
				var stops []blaststop.Stop
				if scenario.names {
					stops = append(stops, blaststop.Stop{
						At: time.Unix(stopAt, 0).UTC(), IdentityProven: scenario.provenStop})
				}
				want := blaststop.Suppressed(stops, optIns)

				got, err := st.IsBlastOptedOutForRecipient(ctx, tenant, phone, phone+"@s.whatsapp.net")
				require.NoError(t, err)
				require.Equal(t, want, got,
					"%s stop=%d optin=%d: recipient check must match blaststop core",
					scenario.name, stopAt, optInAt)

				latest, unliftable, err := st.BlastLatestStopTimes(ctx, tenant, []string{phone})
				require.NoError(t, err)
				if scenario.names {
					require.Equal(t, stopAt, latest[phone].Unix(),
						"%s: latest STOP instant", scenario.name)
					require.Equal(t, !scenario.provenStop, unliftable[phone],
						"%s: unliftable classification", scenario.name)
				} else {
					require.NotContains(t, latest, phone,
						"%s: unlinked LID STOP names nobody", scenario.name)
					require.False(t, unliftable[phone])
				}
			}
		}
	}
}

// TestBlastStopScopeMergeConformanceSQLite proves every SQL
// scope merge in the store — AddBlastOptOut repeat STOP,
// RecordBlastOptOutPendingAt repeat pending STOP, and
// FinalizeBlastOptOutPending into an existing opt-out row —
// produces exactly blaststop.MergeScope for every scope pair,
// with the latest STOP instant winning regardless of arrival
// order (an old STOP arriving late never moves it backwards
// and never narrows the scope).
func TestBlastStopScopeMergeConformanceSQLite(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	admin, err := st.CreateSuperAdmin(ctx, &store.User{
		Username: "scope-conf-super", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	scopes := []blaststop.Scope{
		{},
		{DeviceID: "dev-1", ConnectionID: "conn-1"},
		{DeviceID: "dev-2", ConnectionID: "conn-2"},
		{DeviceID: "dev-1", ConnectionID: "conn-2"},
		{DeviceID: "dev-1"},
		{ConnectionID: "conn-1"},
	}
	caseNum := 0
	nextPhone := func() string {
		caseNum++
		return fmt.Sprintf("9665%07d", caseNum)
	}
	addOptOut := func(phone string, scope blaststop.Scope, at int64) {
		_, err := st.AddBlastOptOut(ctx, store.BlastOptOut{
			TenantID: "tnt_a", Phone: phone, Source: "manual",
			DeviceID: scope.DeviceID, ConnectionID: scope.ConnectionID,
			CreatedAt: time.Unix(at, 0).UTC(),
		}, admin.ID)
		require.NoError(t, err)
	}
	requireScope := func(phone string, want blaststop.Scope, wantAt int64, path string) {
		row, err := st.GetBlastOptOut(ctx, "tnt_a", phone)
		require.NoError(t, err)
		require.Equal(t, want, blaststop.Scope{DeviceID: row.DeviceID, ConnectionID: row.ConnectionID},
			"%s: merged scope must equal blaststop.MergeScope", path)
		require.Equal(t, wantAt, row.CreatedAt.Unix(),
			"%s: latest STOP instant wins", path)
	}

	for _, a := range scopes {
		for _, b := range scopes {
			want := blaststop.MergeScope(a, b)

			// Manual add, newer STOP second.
			phone := nextPhone()
			addOptOut(phone, a, 1000)
			addOptOut(phone, b, 2000)
			requireScope(phone, want, 2000, "AddBlastOptOut newer second")

			// Manual add, OLD STOP arriving late: instant
			// stays at the newer STOP, scope still unions.
			phone = nextPhone()
			addOptOut(phone, a, 2000)
			addOptOut(phone, b, 1000)
			requireScope(phone, want, 2000, "AddBlastOptOut old late")

			// Pending merge, then finalize.
			phone = nextPhone()
			require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, "tnt_a", phone,
				"stop", fmt.Sprintf("fp-pend-a-%d", caseNum),
				a.DeviceID, a.ConnectionID, time.Unix(1000, 0).UTC()))
			require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, "tnt_a", phone,
				"stop", fmt.Sprintf("fp-pend-b-%d", caseNum),
				b.DeviceID, b.ConnectionID, time.Unix(2000, 0).UTC()))
			done, err := st.FinalizeBlastOptOutPending(ctx, "tnt_a", phone)
			require.NoError(t, err)
			require.True(t, done)
			requireScope(phone, want, 2000, "pending merge + finalize")

			// Finalize into an existing opt-out row.
			phone = nextPhone()
			addOptOut(phone, a, 1000)
			require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, "tnt_a", phone,
				"stop", fmt.Sprintf("fp-fin-%d", caseNum),
				b.DeviceID, b.ConnectionID, time.Unix(2000, 0).UTC()))
			done, err = st.FinalizeBlastOptOutPending(ctx, "tnt_a", phone)
			require.NoError(t, err)
			require.True(t, done)
			requireScope(phone, want, 2000, "finalize into existing")
		}
	}
}

// TestBlastStopRedeliveryLatestConformanceSQLite: distinct
// STOPs merge by latest instant in the pending row — an old
// STOP recorded after a newer one never moves the pending
// instant backwards — while a same-fingerprint redelivery
// keeps the event's first instant in both arrival orders.
func TestBlastStopRedeliveryLatestConformanceSQLite(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// Distinct STOPs: newer first, old second.
	phone := "966500000101"
	require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, "tnt_a", phone,
		"stop", "fp-new-first", "dev-1", "conn-1", time.Unix(2000, 0).UTC()))
	require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, "tnt_a", phone,
		"stop", "fp-old-second", "dev-1", "conn-1", time.Unix(1000, 0).UTC()))
	pendingAt, found, err := st.BlastPendingStopAt(ctx, "tnt_a", phone)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, int64(2000), pendingAt.Unix(),
		"old STOP arriving late must not move latest STOP backwards")

	// Same event redelivered with a later receipt stamp: the
	// first instant stands (it must not outrank consent
	// documented after the original STOP).
	phone = "966500000102"
	require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, "tnt_a", phone,
		"stop", "fp-same-event", "dev-1", "conn-1", time.Unix(1000, 0).UTC()))
	require.NoError(t, st.RecordBlastOptOutPendingAt(ctx, "tnt_a", phone,
		"stop", "fp-same-event", "dev-1", "conn-1", time.Unix(2000, 0).UTC()))
	pendingAt, found, err = st.BlastPendingStopAt(ctx, "tnt_a", phone)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, int64(1000), pendingAt.Unix(),
		"same-event redelivery keeps the first instant")
}
