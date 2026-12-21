package store_test

import (
	"context"
	"sync"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// PR12: migration 010 creates the 7 lifecycle tables, all tenant_id
// NOT NULL with ON DELETE CASCADE. The store methods below exercise
// one row each, proving the tables (and their FK/indexes) apply.
func TestMigration010CreatesLifecycleTables(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	version, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 29, version)

	// The tenant + a real user are needed for the tenant_id and
	// created_by_id / rated_user_id FKs.
	_, admin, err := st.CreateTenantWithAdmin(ctx,
		&store.Tenant{ID: "tnt_life", Name: "Life"},
		&store.User{Username: "life-admin", DisplayName: "Life Admin", Role: "admin", IsActive: true})
	require.NoError(t, err)
	tenantID := "tnt_life"
	uid := admin.ID

	// Assignment + event round-trip.
	saved, event, err := st.SaveAssignmentEventCAS(ctx, tenantID, store.AssignmentState{},
		&store.ChatAssignment{
			ConnectionID: "", DeviceID: "111@s.whatsapp.net",
			ChatJID: "222@s.whatsapp.net", Status: "open",
			CachedTitle: "Alice",
		},
		&store.LifecycleEvent{EventType: "claimed", ActorName: "A"},
	)
	require.NoError(t, err)
	require.NotNil(t, saved)
	require.NotNil(t, event)
	require.Positive(t, event.ID)

	// Note round-trip.
	note, err := st.CreateConversationNote(ctx, tenantID, &store.ConversationNote{
		ConnectionID: "", DeviceID: "111@s.whatsapp.net",
		ChatJID: "222@s.whatsapp.net", CreatedByID: uid, CreatedByName: "Admin",
		Content: "hello",
	})
	require.NoError(t, err)
	require.Positive(t, note.ID)

	// Device state + tombstone round-trip.
	_, err = st.SetChatArchiveOverride(ctx, tenantID, "", "111@s.whatsapp.net",
		"222@s.whatsapp.net", true, 1_700_000_000_000)
	require.NoError(t, err)
	_, err = st.DeleteChatData(ctx, tenantID, "", "111@s.whatsapp.net",
		"222@s.whatsapp.net", intPtr(uid), "Admin", 1_700_000_000_000)
	require.NoError(t, err)
	deleted, err := st.GetDeletedChat(ctx, tenantID, "", "111@s.whatsapp.net", "222@s.whatsapp.net")
	require.NoError(t, err)
	require.NotNil(t, deleted)

	// Close-rating queue round-trip.
	require.NoError(t, st.QueueCloseRating(ctx, tenantID, &store.CloseRating{
		ClosedEventID: event.ID, ConnectionID: "", DeviceID: "111@s.whatsapp.net",
		ChatJID: "222@s.whatsapp.net", RatedUserID: intPtr(uid),
		ClosedByUserID: intPtr(uid), Status: "queued",
		ExpiresAtMs: 1_700_000_000_000 + 48*60*60*1000,
	}))
	// The delete purged the queued rating's chat rows but the new
	// queue above is a fresh row for the same close event.
	rows, err := st.ListUsersRatingSummaries(ctx, tenantID)
	require.NoError(t, err)
	require.Empty(t, rows)
}

func intPtr(i int64) *int64 { return &i }

// F-4: SaveAssignmentEventCAS only applies a transition while the
// row still matches the expected state; a stale expectation (or a
// deleted chat) writes neither the assignment nor its event.
func TestSaveAssignmentEventCAS(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	_, admin, err := st.CreateTenantWithAdmin(ctx,
		&store.Tenant{ID: "tnt_cas", Name: "CAS"},
		&store.User{Username: "cas-admin", DisplayName: "CAS Admin", Role: "admin", IsActive: true})
	require.NoError(t, err)
	uid := admin.ID
	assignment := func(status string, assignee *int64) *store.ChatAssignment {
		return &store.ChatAssignment{
			ConnectionID: "", DeviceID: "111@s.whatsapp.net",
			ChatJID: "222@s.whatsapp.net", Status: status, AssignedUserID: assignee,
		}
	}
	event := func() *store.LifecycleEvent {
		return &store.LifecycleEvent{EventType: "claimed", ActorName: "A"}
	}

	// Insert-if-absent wins once; the same expectation then conflicts
	// and records no second event.
	_, _, err = st.SaveAssignmentEventCAS(ctx, "tnt_cas", store.AssignmentState{},
		assignment("open", &uid), event())
	require.NoError(t, err)
	_, _, err = st.SaveAssignmentEventCAS(ctx, "tnt_cas", store.AssignmentState{},
		assignment("open", &uid), event())
	require.ErrorIs(t, err, store.ErrAssignmentConflict)

	// A stale (status, assignee) expectation conflicts; the exact
	// current state transitions.
	_, _, err = st.SaveAssignmentEventCAS(ctx, "tnt_cas",
		store.AssignmentState{Exists: true, Status: "pending"},
		assignment("closed", nil), event())
	require.ErrorIs(t, err, store.ErrAssignmentConflict)
	other := uid + 100
	_, _, err = st.SaveAssignmentEventCAS(ctx, "tnt_cas",
		store.AssignmentState{Exists: true, Status: "open", AssignedUserID: &other},
		assignment("closed", nil), event())
	require.ErrorIs(t, err, store.ErrAssignmentConflict)
	saved, _, err := st.SaveAssignmentEventCAS(ctx, "tnt_cas",
		store.AssignmentState{Exists: true, Status: "open", AssignedUserID: &uid},
		assignment("pending", nil), event())
	require.NoError(t, err)
	require.Equal(t, "pending", saved.Status)
	require.Nil(t, saved.AssignedUserID)

	events, err := st.ListLifecycleEvents(ctx, "tnt_cas", "", "111@s.whatsapp.net", "222@s.whatsapp.net", 100)
	require.NoError(t, err)
	require.Len(t, events, 2, "conflicting transitions must not record events")

	// After a delete, no expectation resurrects the row.
	_, err = st.DeleteChatData(ctx, "tnt_cas", "", "111@s.whatsapp.net",
		"222@s.whatsapp.net", &uid, "Admin", 1_700_000_000_000)
	require.NoError(t, err)
	_, _, err = st.SaveAssignmentEventCAS(ctx, "tnt_cas", store.AssignmentState{},
		assignment("open", &uid), event())
	require.ErrorIs(t, err, store.ErrChatDeleted)
	_, err = st.GetChatAssignment(ctx, "tnt_cas", "", "111@s.whatsapp.net", "222@s.whatsapp.net")
	require.ErrorIs(t, err, store.ErrNotFound)
}

// F-4 acceptance at the store layer (the package CI race-tests):
// 50 goroutines CAS-claim one absent chat, exactly one wins.
func TestSaveAssignmentEventCASConcurrentOneWinner(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	_, admin, err := st.CreateTenantWithAdmin(ctx,
		&store.Tenant{ID: "tnt_cas_race", Name: "CAS Race"},
		&store.User{Username: "cas-race-admin", DisplayName: "CAS Race Admin", Role: "admin", IsActive: true})
	require.NoError(t, err)
	uid := admin.ID

	const goroutines = 50
	start := make(chan struct{})
	errs := make([]error, goroutines)
	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, errs[i] = st.SaveAssignmentEventCAS(ctx, "tnt_cas_race", store.AssignmentState{},
				&store.ChatAssignment{
					ConnectionID: "", DeviceID: "111@s.whatsapp.net",
					ChatJID: "222@s.whatsapp.net", Status: "open", AssignedUserID: &uid,
				},
				&store.LifecycleEvent{EventType: "claimed", ActorName: "A"})
		}()
	}
	close(start)
	wg.Wait()

	winners := 0
	for i, err := range errs {
		if err == nil {
			winners++
			continue
		}
		require.ErrorIs(t, err, store.ErrAssignmentConflict, "goroutine %d", i)
	}
	require.Equal(t, 1, winners)
	events, err := st.ListLifecycleEvents(ctx, "tnt_cas_race", "", "111@s.whatsapp.net", "222@s.whatsapp.net", 100)
	require.NoError(t, err)
	require.Len(t, events, 1)
}
