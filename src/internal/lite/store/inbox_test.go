package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// PR5 (inbox read) store tests: migration 004 tables (the PR2 inventory's
// PR5-owned tables + the per-connection device cache rows R8/I2 need).

func TestMigration004CreatesInboxTables(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()

	version, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 28, version)
	// Version 4 implies every CREATE in migration 004 ran (a failed
	// CREATE fails the migration transaction); each table is exercised
	// by its own test below.
}

func mustInboxTenants(t *testing.T, st *store.Store) (string, string) {
	t.Helper()
	ctx := context.Background()
	for _, id := range []string{"tnt_inbox_a", "tnt_inbox_b"} {
		_, err := st.CreateTenant(ctx, &store.Tenant{ID: id, Name: "Tenant " + id})
		require.NoError(t, err)
	}
	// The 004 tables FK user_id → users(id): the tests' users 101/102
	// must exist as real rows, not bare ids.
	now := time.Now().Unix()
	for _, id := range []int64{101, 102} {
		_, err := st.ExecForTest(ctx,
			`INSERT INTO users (id, tenant_id, username, display_name, role, password_hash, is_active, created_at)
			 VALUES (?, 'tnt_inbox_a', ?, ?, 'agent', 'x', 1, ?)`,
			id, fmt.Sprintf("inbox-user-%d", id), fmt.Sprintf("User %d", id), now)
		require.NoError(t, err)
	}
	return "tnt_inbox_a", "tnt_inbox_b"
}

func TestChatListsCRUD(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()
	tenantA, tenantB := mustInboxTenants(t, st)

	created, err := st.CreateChatList(ctx, tenantA, 101, "Family")
	require.NoError(t, err)
	require.NotZero(t, created.ID)
	require.Equal(t, "Family", created.Name)
	require.Equal(t, int64(101), created.UserID)

	// Duplicate name for the same user → error (Lite UNIQUE(user_id, name)).
	_, err = st.CreateChatList(ctx, tenantA, 101, "family")
	require.Error(t, err)

	// Same name for another user is fine.
	_, err = st.CreateChatList(ctx, tenantA, 102, "Family")
	require.NoError(t, err)

	lists, err := st.ListChatLists(ctx, tenantA, 101, nil)
	require.NoError(t, err)
	require.Len(t, lists, 1)
	require.Equal(t, 0, lists[0].ChatCount)

	// Tenant B sees none of tenant A's lists.
	lists, err = st.ListChatLists(ctx, tenantB, 101, nil)
	require.NoError(t, err)
	require.Empty(t, lists)

	deleted, err := st.DeleteChatList(ctx, tenantA, 101, created.ID)
	require.NoError(t, err)
	require.True(t, deleted)

	deleted, err = st.DeleteChatList(ctx, tenantA, 101, created.ID)
	require.NoError(t, err)
	require.False(t, deleted)

	// Another tenant cannot delete the list (404-equivalent: false).
	other, err := st.CreateChatList(ctx, tenantA, 101, "Work")
	require.NoError(t, err)
	deleted, err = st.DeleteChatList(ctx, tenantB, 101, other.ID)
	require.NoError(t, err)
	require.False(t, deleted)
}

func TestChatListMembership(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()
	tenantA, _ := mustInboxTenants(t, st)

	l1, err := st.CreateChatList(ctx, tenantA, 101, "A")
	require.NoError(t, err)
	l2, err := st.CreateChatList(ctx, tenantA, 101, "B")
	require.NoError(t, err)

	saved, err := st.SetChatListMembership(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net", []int64{l1.ID, l2.ID})
	require.NoError(t, err)
	require.ElementsMatch(t, []int64{l1.ID, l2.ID}, saved)

	ids, err := st.ListIDsForChat(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net")
	require.NoError(t, err)
	require.ElementsMatch(t, []int64{l1.ID, l2.ID}, ids)

	// chat_count follows membership.
	lists, err := st.ListChatLists(ctx, tenantA, 101, nil)
	require.NoError(t, err)
	for _, l := range lists {
		require.Equal(t, 1, l.ChatCount, "list %s", l.Name)
	}

	// Replacing the membership prunes the old rows.
	saved, err = st.SetChatListMembership(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net", []int64{l2.ID})
	require.NoError(t, err)
	require.Equal(t, []int64{l2.ID}, saved)
	lists, err = st.ListChatLists(ctx, tenantA, 101, nil)
	require.NoError(t, err)
	for _, l := range lists {
		if l.ID == l1.ID {
			require.Equal(t, 0, l.ChatCount)
		}
		if l.ID == l2.ID {
			require.Equal(t, 1, l.ChatCount)
		}
	}

	// Membership is scoped by (connection, device, chat): another device
	// does not inherit it.
	ids, err = st.ListIDsForChat(ctx, tenantA, 101, "", "dev-b", "111@s.whatsapp.net")
	require.NoError(t, err)
	require.Empty(t, ids)
}

// Fix round 1 (Important 1): one user's reassignment must not wipe
// another user's membership rows for the same chat (Lite scopes the
// DELETE to the caller's own lists).
func TestChatListMembershipIsPerUser(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()
	tenantA, _ := mustInboxTenants(t, st)

	listA, err := st.CreateChatList(ctx, tenantA, 101, "Agent A list")
	require.NoError(t, err)
	listB, err := st.CreateChatList(ctx, tenantA, 102, "Agent B list")
	require.NoError(t, err)

	// Both agents assign their own list to the same chat.
	saved, err := st.SetChatListMembership(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net", []int64{listA.ID})
	require.NoError(t, err)
	require.Equal(t, []int64{listA.ID}, saved)
	saved, err = st.SetChatListMembership(ctx, tenantA, 102, "", "dev-a", "111@s.whatsapp.net", []int64{listB.ID})
	require.NoError(t, err)
	require.Equal(t, []int64{listB.ID}, saved)

	// Agent A clears their own assignment: agent B's row must survive.
	saved, err = st.SetChatListMembership(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net", []int64{})
	require.NoError(t, err)
	require.Empty(t, saved)

	ids, err := st.ListIDsForChat(ctx, tenantA, 102, "", "dev-a", "111@s.whatsapp.net")
	require.NoError(t, err)
	require.Equal(t, []int64{listB.ID}, ids)
	ids, err = st.ListIDsForChat(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net")
	require.NoError(t, err)
	require.Empty(t, ids)
}

func TestChatReadStates(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()
	tenantA, tenantB := mustInboxTenants(t, st)

	// No row yet.
	_, err := st.GetChatReadState(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net")
	require.ErrorIs(t, err, store.ErrNotFound)

	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, st.MarkChatRead(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net", 42, now))
	rs, err := st.GetChatReadState(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net")
	require.NoError(t, err)
	require.Equal(t, int64(42), rs.LastReadSeq)
	require.Equal(t, now.Unix(), rs.LastReadAt.Unix())
	require.False(t, rs.ManualUnread)

	// Mark unread: manual flag set, seq kept.
	require.NoError(t, st.MarkChatUnread(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net"))
	rs, err = st.GetChatReadState(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, rs.ManualUnread)
	require.Equal(t, int64(42), rs.LastReadSeq)

	// Mark read again clears the manual flag.
	require.NoError(t, st.MarkChatRead(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net", 43, now))
	rs, err = st.GetChatReadState(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, rs.ManualUnread)
	require.Equal(t, int64(43), rs.LastReadSeq)

	// Tenant B has no row for the same chat.
	_, err = st.GetChatReadState(ctx, tenantB, 101, "", "dev-a", "111@s.whatsapp.net")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestChatPreferences(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()
	tenantA, _ := mustInboxTenants(t, st)

	_, err := st.GetChatPreferences(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net")
	require.ErrorIs(t, err, store.ErrNotFound)

	require.NoError(t, st.SetChatFavourite(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net", true))
	p, err := st.GetChatPreferences(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, p.IsFavourite)
	require.Equal(t, int64(0), p.MutedUntilMs)

	// Mute 8h → now+8h (within a minute of tolerance); 'always' → -1;
	// 'unmute' → 0. The store takes the already-computed ms value.
	muteUntil := time.Now().Add(8 * time.Hour).UnixMilli()
	require.NoError(t, st.SetChatMute(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net", muteUntil))
	p, err = st.GetChatPreferences(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, p.IsFavourite, "mute must not clobber favourite")
	require.InDelta(t, muteUntil, p.MutedUntilMs, 1000)

	require.NoError(t, st.SetChatMute(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net", -1))
	p, err = st.GetChatPreferences(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net")
	require.NoError(t, err)
	require.Equal(t, int64(-1), p.MutedUntilMs)

	require.NoError(t, st.SetChatMute(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net", 0))
	p, err = st.GetChatPreferences(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net")
	require.NoError(t, err)
	require.Equal(t, int64(0), p.MutedUntilMs)

	require.NoError(t, st.SetChatFavourite(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net", false))
	p, err = st.GetChatPreferences(ctx, tenantA, 101, "", "dev-a", "111@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, p.IsFavourite)
}

func TestConnectionDevices(t *testing.T) {
	st := openTestDB(t)
	ctx := context.Background()
	tenantA, tenantB := mustInboxTenants(t, st)

	// Empty to start.
	n, err := st.CountConnectionDevices(ctx, tenantA, "conn-1")
	require.NoError(t, err)
	require.Equal(t, 0, n)

	// Replace-all upsert: two devices, then one — the stale row is pruned.
	now := time.Now().UTC()
	require.NoError(t, st.UpsertConnectionDevices(ctx, tenantA, "conn-1", []store.ConnectionDevice{
		{TenantID: tenantA, ConnectionID: "conn-1", DeviceID: "966500000001@s.whatsapp.net", GatewayDeviceID: "remote-1", JID: "966500000001@s.whatsapp.net", DisplayName: "Remote 1", State: "logged_in", LastSeenAt: now},
		{TenantID: tenantA, ConnectionID: "conn-1", DeviceID: "966500000002@s.whatsapp.net", GatewayDeviceID: "remote-2", JID: "966500000002@s.whatsapp.net", DisplayName: "Remote 2", State: "logged_in", LastSeenAt: now},
	}))
	n, err = st.CountConnectionDevices(ctx, tenantA, "conn-1")
	require.NoError(t, err)
	require.Equal(t, 2, n)

	require.NoError(t, st.UpsertConnectionDevices(ctx, tenantA, "conn-1", []store.ConnectionDevice{
		{TenantID: tenantA, ConnectionID: "conn-1", DeviceID: "966500000001@s.whatsapp.net", GatewayDeviceID: "remote-1", JID: "966500000001@s.whatsapp.net", DisplayName: "Remote 1", State: "logged_in", LastSeenAt: now},
	}))
	n, err = st.CountConnectionDevices(ctx, tenantA, "conn-1")
	require.NoError(t, err)
	require.Equal(t, 1, n)

	// Find by canonical id, by gateway id, and by JID.
	for _, id := range []string{"966500000001@s.whatsapp.net", "remote-1"} {
		found, err := st.FindDeviceConnection(ctx, tenantA, id)
		require.NoError(t, err, "id %s", id)
		require.Equal(t, "conn-1", found.ConnectionID)
		require.Equal(t, "966500000001@s.whatsapp.net", found.DeviceID)
	}
	_, err = st.FindDeviceConnection(ctx, tenantA, "966500000002@s.whatsapp.net")
	require.ErrorIs(t, err, store.ErrNotFound, "pruned device must not resolve")

	// Tenant B cannot see tenant A's cached device (same connection id,
	// different tenant rows are independent).
	_, err = st.FindDeviceConnection(ctx, tenantB, "966500000001@s.whatsapp.net")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Super-admin lookup (empty tenant) searches across tenants.
	found, err := st.FindDeviceConnection(ctx, "", "966500000001@s.whatsapp.net")
	require.NoError(t, err)
	require.Equal(t, tenantA, found.TenantID)

	// Delete one device, then the whole connection's rows.
	require.NoError(t, st.DeleteConnectionDevice(ctx, tenantA, "conn-1", "966500000001@s.whatsapp.net"))
	n, err = st.CountConnectionDevices(ctx, tenantA, "conn-1")
	require.NoError(t, err)
	require.Equal(t, 0, n)

	require.NoError(t, st.UpsertConnectionDevices(ctx, tenantA, "conn-1", []store.ConnectionDevice{
		{TenantID: tenantA, ConnectionID: "conn-1", DeviceID: "966500000001@s.whatsapp.net", GatewayDeviceID: "remote-1", LastSeenAt: now},
	}))
	require.NoError(t, st.DeleteConnectionDevices(ctx, tenantA, "conn-1"))
	n, err = st.CountConnectionDevices(ctx, tenantA, "conn-1")
	require.NoError(t, err)
	require.Equal(t, 0, n)
}
