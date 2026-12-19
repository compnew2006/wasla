// PR13: migration 011 creates the 6 business-hours tables, all
// tenant_id NOT NULL with ON DELETE CASCADE. The store methods below
// exercise the settings + pending rows, proving the tables (and their
// indexes) apply.
package store_test

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func TestMigration011CreatesBusinessHoursTables(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	version, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 28, version)

	// One settings round-trip + one pending claim through the store:
	// both fail if the migration-011 tables (or their columns) did
	// not apply.
	tenantA, err := st.CreateTenant(ctx, &store.Tenant{Name: "Tenant A"})
	require.NoError(t, err)
	saved, err := st.UpsertBusinessHoursSettings(ctx, tenantA.ID, "", "1111111111@s.whatsapp.net",
		store.BusinessHoursSettingsInput{
			Enabled: true, UTCOffsetMin: 180,
			AwayMessages: []string{"Away {open_time}"},
			MinDelayMin:  2, MaxDelayMin: 5,
			Windows: []store.BusinessHourWindow{
				{Days: []int{1}, StartTime: "08:00", EndTime: "15:00"},
			},
		})
	require.NoError(t, err)
	require.True(t, saved.Enabled)
	require.Len(t, saved.Windows, 1)

	pending, err := st.ClaimPendingAwayReply(ctx, tenantA.ID, "", "1111111111@s.whatsapp.net",
		"3333333333@s.whatsapp.net", 1_000_000, 900_000)
	require.NoError(t, err)
	require.NotNil(t, pending)
	// The cooldown is reserved at claim time: a second claim is refused.
	again, err := st.ClaimPendingAwayReply(ctx, tenantA.ID, "", "1111111111@s.whatsapp.net",
		"3333333333@s.whatsapp.net", 1_000_000, 900_001)
	require.NoError(t, err)
	require.Nil(t, again)

	// Tenant-scoped delete: another tenant cannot delete the row.
	deleted, err := st.DeletePendingAwayReply(ctx, "tenant-other", pending.ID)
	require.NoError(t, err)
	require.False(t, deleted)
	deleted, err = st.DeletePendingAwayReply(ctx, tenantA.ID, pending.ID)
	require.NoError(t, err)
	require.True(t, deleted)
}

// TestClaimPendingAwayReplyConcurrent (fix round 1, I-1): the claim
// must be atomic — N concurrent claims for the same customer schedule
// exactly one reply. Two Store handles on the SAME file DB: each
// handle owns a single-connection pool, so the claims run on two real
// SQLite connections. (One handle's MaxOpenConns(1) pool would
// serialize the claims and hide the race entirely.) Ten rounds with a
// fresh customer each: a single round can pass on the racy code when
// the goroutines happen to serialize, so the rounds together make a
// duplicate row near-certain on the old deferred transaction.
func TestClaimPendingAwayReplyConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st1, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = st1.Close() })
	st2, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = st2.Close() })

	ctx := context.Background()
	tenant, err := st1.CreateTenant(ctx, &store.Tenant{Name: "Tenant A"})
	require.NoError(t, err)

	for round := 0; round < 10; round++ {
		jid := fmt.Sprintf("900000000%d@s.whatsapp.net", round)
		const n = 8
		claims := make([]*store.PendingAwayReply, n)
		errs := make([]error, n)
		ready := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-ready
				st := st1
				if i%2 == 1 {
					st = st2
				}
				p, err := st.ClaimPendingAwayReply(ctx, tenant.ID, "", "1111111111@s.whatsapp.net", jid, 1_000_000, 900_000)
				claims[i] = p
				errs[i] = err
			}(i)
		}
		close(ready)
		wg.Wait()
		for _, err := range errs {
			require.NoError(t, err)
		}
		claimed := 0
		for _, p := range claims {
			if p != nil {
				claimed++
			}
		}
		require.Equal(t, 1, claimed, "round %d: concurrent claims must yield exactly one pending row", round)
		rows, err := st1.ListPendingAwayReplies(ctx)
		require.NoError(t, err)
		forJID := 0
		for _, r := range rows {
			if r.JID == jid {
				forJID++
			}
		}
		require.Equal(t, 1, forJID, "round %d: exactly one pending row stored for the customer", round)
	}
}
