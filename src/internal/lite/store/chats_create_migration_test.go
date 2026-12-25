package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Migration 030 (chats:create): a database stamped before 030 with a
// custom chats:write role and a custom role without it upgrades so
// the write holder (and the seeded admin/manager/agent) gains
// chats:create exactly once, the non-writer gains nothing, and a
// later deliberate removal is never re-granted on reopen.
func TestMigration030ChatsCreateGrantOnce(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	_, err = st.CreateTenant(ctx, &store.Tenant{ID: "tnt_cc", Name: "tnt_cc"})
	require.NoError(t, err)

	writer, err := st.CreateRole(ctx, "tnt_cc", "Writer Only", "", "custom-writer-only",
		[]string{"chats:read", "chats:write"}, false)
	require.NoError(t, err)
	reader, err := st.CreateRole(ctx, "tnt_cc", "Reader Only", "", "custom-reader-only",
		[]string{"chats:read", "notes:read"}, false)
	require.NoError(t, err)

	// Roll back to the pre-030 state: no chats:create anywhere, no
	// 030 stamp — reopening must run migration 030 for real.
	_, err = st.ExecForTest(ctx, `DELETE FROM role_permissions WHERE permission_key = 'chats:create'`)
	require.NoError(t, err)
	_, err = st.ExecForTest(ctx, `DELETE FROM schema_migrations WHERE version = 30`)
	require.NoError(t, err)
	require.NoError(t, st.Close())

	st, err = store.OpenLiteDB(path)
	require.NoError(t, err)

	perms := func(roleID int64) []string {
		got, err := st.GetRolePermissions(ctx, roleID)
		require.NoError(t, err)
		return got
	}
	require.Contains(t, perms(writer.ID), "chats:create",
		"custom chats:write role gains chats:create (backward compatibility)")
	require.NotContains(t, perms(reader.ID), "chats:create",
		"role without chats:write gains nothing")
	for _, slug := range []string{"admin", "manager", "agent"} {
		role, err := st.GetRoleBySlug(ctx, slug)
		require.NoError(t, err)
		require.Contains(t, perms(role.ID), "chats:create", "seeded %s gains chats:create", slug)
	}
	admin, err := st.GetRoleBySlug(ctx, "admin")
	require.NoError(t, err)
	require.Equal(t, store.AllPermissionKeys, perms(admin.ID),
		"admin holds exactly the 33-key catalog after migrations 030+031")

	// Deliberate removal afterwards sticks: reopening does not
	// re-grant (the migration is stamped and runs once).
	_, err = st.ExecForTest(ctx,
		`DELETE FROM role_permissions WHERE role_id = ? AND permission_key = 'chats:create'`, writer.ID)
	require.NoError(t, err)
	require.NoError(t, st.Close())

	st, err = store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	require.NotContains(t, perms(writer.ID), "chats:create",
		"deliberate removal is never re-granted on reopen")
}

// ChatKnownToTenant: Lite-row proof of an existing chat, strictly
// tenant-scoped; a deleted chat (rows wiped, tombstone + device
// state left behind) reads as not known.
func TestChatKnownToTenantIsolation(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	for _, id := range []string{"tnt_ka", "tnt_kb"} {
		_, err := st.CreateTenant(ctx, &store.Tenant{ID: id, Name: id})
		require.NoError(t, err)
	}
	seed := func(query string, args ...any) {
		_, err := st.ExecForTest(ctx, query, args...)
		require.NoError(t, err)
	}
	// Tenant B has a cached message with this chat; tenant A does not.
	seed(`INSERT INTO cached_messages
		(connection_id, device_id, chat_jid, id, seq, cached_at, updated_at, tenant_id)
		VALUES ('conn-1', 'dev-1', '966500000009@s.whatsapp.net', 'm-b', 1, 1, 1, 'tnt_kb')`)
	known, err := st.ChatKnownToTenant(ctx, "tnt_ka", "conn-1", "dev-1", "966500000009@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, known, "another tenant's chat never opens the door")
	known, err = st.ChatKnownToTenant(ctx, "tnt_kb", "conn-1", "dev-1", "966500000009@s.whatsapp.net")
	require.NoError(t, err)
	require.True(t, known)
	// Same tenant, different connection: not the same chat pair.
	known, err = st.ChatKnownToTenant(ctx, "tnt_kb", "conn-2", "dev-1", "966500000009@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, known)

	// Assignment and sync rows also prove existence.
	seed(`INSERT INTO chat_assignments (connection_id, device_id, chat_jid, updated_at, tenant_id)
		VALUES ('conn-1', 'dev-1', '966500000010@s.whatsapp.net', 1, 'tnt_ka')`)
	seed(`INSERT INTO chat_sync_state (connection_id, device_id, chat_jid, updated_at, tenant_id)
		VALUES ('conn-1', 'dev-1', '966500000011@s.whatsapp.net', 1, 'tnt_ka')`)
	for _, jid := range []string{"966500000010@s.whatsapp.net", "966500000011@s.whatsapp.net"} {
		known, err = st.ChatKnownToTenant(ctx, "tnt_ka", "conn-1", "dev-1", jid)
		require.NoError(t, err)
		require.True(t, known, jid)
	}

	// Deleted chat: tombstone + device-state row only → not known.
	seed(`INSERT INTO chat_device_states
		(connection_id, device_id, chat_jid, deleted_before_ms, updated_at, tenant_id)
		VALUES ('conn-1', 'dev-1', '966500000012@s.whatsapp.net', 1000, 1, 'tnt_ka')`)
	seed(`INSERT INTO deleted_chats
		(connection_id, device_id, chat_jid, deleted_at_ms, created_at, tenant_id)
		VALUES ('conn-1', 'dev-1', '966500000012@s.whatsapp.net', 1000, 1, 'tnt_ka')`)
	known, err = st.ChatKnownToTenant(ctx, "tnt_ka", "conn-1", "dev-1", "966500000012@s.whatsapp.net")
	require.NoError(t, err)
	require.False(t, known, "deleted chat reads as new: reviving it needs chats:create")
}
