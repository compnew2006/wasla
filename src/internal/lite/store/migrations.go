package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Tenancy inventory (PR2, Step 1).
//
// Source: Gowa-Lite @ 0814ff8, server/db/schema.ts (function
// bootstrapSchemaTables) + server/db/*.ts repos. 34 tables exist in Lite's
// schema — verified by counting the CREATE TABLE statements in schema.ts
// (no other server file creates a real table; foreign-keys-migration.ts
// only rewrites DDL text). The per-PR list below enumerates all 34 Lite
// tables plus the 4 tables new in this repo, i.e. 38 rows in total.
// live in GOWA (ScheduleService) — Lite owns only schedule_ownership.
// Chats/messages live in GOWA's chat storage; Lite's cached_messages /
// message_* tables are Lite-side caches and read states.
//
// Rule (spec D15/R-T3): every tenant-owned table carries a NOT NULL
// tenant_id. The single exception is users.tenant_id, which is NULLABLE
// only for the platform super-admin (coordinator ruling, PR2; enforced by
// a CHECK constraint in migration 001, not by convention). Each table
// below gets its tenant_id column in the migration of the PR that creates
// it; this migration (001) creates only the tenancy foundation + users.
//
// Tables new in this repo (not in Lite): tenants, plans, tenant_devices,
// tenant_storage_usage (4 tables).
//
//   - PR2 (this migration): tenants, plans, tenant_devices,
//     tenant_storage_usage, users.
//   - PR3 (auth): sessions (tenant-scoped via users.user_id; PR3 decides
//     whether to denormalize tenant_id), roles, role_permissions.
//   - PR4 (devices/gateways): gowa_connections, user_device_access.
//   - PR5 (inbox read): cached_messages, chat_sync_state,
//     user_chat_read_states, message_reaction_changes, contact_avatars,
//     chat_lists, chat_list_items, user_chat_preferences.
//   - PR6 (send/WS): sent_message_idempotency, processed_gateway_events.
//   - PR7 (schedules): schedule_ownership.
//   - PR8 (canned): canned_responses.
//   - PR12 (lifecycle): conversation_notes, note_edit_history,
//     chat_assignments, chat_lifecycle_events, chat_device_states,
//     deleted_chats, chat_close_ratings. Created by migration 010;
//     no later PR re-creates them.
//   - PR13 (business hours): device_business_settings,
//     business_hour_windows, away_reply_log, pending_away_replies,
//     device_daily_reset_settings, call_auto_reject_logs. Created by
//     migration 011; no later PR re-creates them.
//   - PR14 (dedup): media_dedup. Created by migration 012; no later PR
//     re-creates it.
//   - PR15 (backups/settings): settings (per-tenant: key becomes
//     (tenant_id, key)). Created by migration 013; no later PR
//     re-creates it. user_preferences is NOT re-created here — PR3
//     created it in migration 002 (PR3 R2).
//   - PR23 (disk quota, spec D22): plans.disk_quota_bytes (separate
//     from storage_quota_bytes, which keeps its outbound meaning) +
//     tenant_media_inventory. Created by migration 014; no later PR
//     re-creates them. The inventory starts empty: pre-existing media
//     files are grandfathered/uncounted (R-S5).
//   - L-05 (ingest drops): ingest_dropped_events. Created by
//     migration 015; no later PR re-creates it. tenant_id is NULLABLE
//     only for unknown-device drops (no tenant owns the device, so no
//     tenant may see the row — tenant-scoped reads filter it out),
//     the same deliberate platform-scope exception as
//     users/sessions.tenant_id for the super-admin.
//
// Auth inventory (PR3, Step 1).
//
// Source: Gowa-Lite @ 0814ff8 — server/db/schema.ts (users/sessions/roles/
// role_permissions/user_preferences DDL), server/db/auth-sessions.ts,
// server/db/auth-users.ts, server/db/auth-roles.ts,
// server/middleware/auth.ts, server/services/auth-session-handlers.ts,
// server/db/crypto.ts, server/rbac.ts, server/ws-bridge/tickets.ts.
// Frontend contract: src/lib/http.ts (axios baseURL '/api',
// withCredentials, Bearer token from the auth store) + src/stores/auth.ts.
//
// Tables inventoried (Lite shape → Go shape):
//   - sessions: Lite (token_hash TEXT PK, user_id INTEGER FK users,
//     expires_at INTEGER ms, created_at INTEGER ms). Go: same columns
//     PLUS a denormalized tenant_id (decision: denormalize — the tenant
//     is resolved from the session on every request without joining
//     users, and the tenant is needed before any user row is read).
//     tenant_id is NULLABLE, and NULL means platform scope: it is NULL
//     ONLY for super-admin sessions, mirroring the users.tenant_id
//     exception in migration 001 (spec R-T1). All other sessions carry
//     a NOT NULL tenant_id (spec R-T3). Timestamps are INTEGER unix
//     seconds (Go convention), not Lite's ms.
//   - roles: Lite (id INTEGER PK, slug/name UNIQUE COLLATE NOCASE,
//     description, is_system, is_default, created_at/updated_at TEXT).
//     Go: same, INTEGER timestamps. Seeded with Lite's three system
//     roles from server/rbac.ts SYSTEM_ROLE_DEFINITIONS: admin (all 31
//     permission keys — Lite has 31 keys in total, not 32; the "32"
//     figure in the plan/brief is a miscount, the seed is Lite-exact;
//     migration 030 later adds chats:create as the 32nd key),
//   - role_permissions: Lite (role_id INTEGER FK roles ON DELETE
//     CASCADE, permission_key TEXT, PK (role_id, permission_key)).
//     Go: identical.
//   - user_preferences: Lite (user_id INTEGER PK FK users, theme
//     CHECK(light/dark/system) DEFAULT 'system', language
//     CHECK(ar/en) DEFAULT 'ar', updated_at TEXT). Go: identical
//     shape, INTEGER updated_at. Created HERE, not in PR15: the PR3
//     route PUT /api/me/preferences and GET /api/auth/me (which joins
//     preferences, like Lite getSessionUser) need the table now; PR15
//     must not re-create it.
//   - users.role_id: Lite adds this by guarded ALTER (schema.ts:762):
//     role_id INTEGER REFERENCES roles(id). Migration 002 adds the
//     column the same way and backfills it from the legacy role column
//     (admin → admin role, agent → agent role); super_admin keeps NULL.
//     Migration 001 is NOT edited.
//
// Session mechanism the vendored Lite UI login expects:
//   - Cookie name: gowa_session (server/security.ts
//     SESSION_COOKIE_NAME). Set on login/setup: Path=/,
//     Max-Age=604800 (7 days), HttpOnly; https → Secure + SameSite=None
//   - Partitioned, http → SameSite=Lax (middleware/auth.ts
//     setSessionCookie). Cleared on logout / expired session.
//   - Token format: 32 random bytes as lowercase hex (64 chars,
//     crypto.randomBytes(32).toString('hex')); the DB stores ONLY the
//     SHA-256 hex of the token (db/crypto.ts hashSessionToken). The raw
//     token is returned once, in the login/setup response body
//     (results.token), and the UI auth store also sends it as
//     `Authorization: Bearer <token>` (src/lib/http.ts interceptor).
//     The server accepts Bearer first, cookie second
//     (extractAuthToken); either is a valid session.
//   - TTL: 7 days (SESSION_TTL_MS). Expired sessions are deleted on
//     sight and answer 401 SESSION_EXPIRED (cookie cleared).
//   - Passwords: bcrypt (db/crypto.ts hashPasswordAsync). Login is
//     case-insensitive on username (UNIQUE COLLATE NOCASE).
//   - WS ticket: POST /api/auth/ws-ticket issues a 48-hex-char ticket
//     from the live session, 30s TTL, single-use, bound to the session
//     hash (ws-bridge/tickets.ts). PR6 owns the WS handshake that
//     consumes it; PR3 only issues.
//   - Passcode bootstrap (Lite Task 1.4/S7): ADMIN_PASSCODE is a
//     first-admin credential only — dead the moment an active admin
//     exists. POST /api/auth/setup creates the PLATFORM super-admin
//     (tenant_id NULL) while no super-admin exists; afterwards the
//     passcode can neither bootstrap nor log anyone in. The passcode
//     is always required: with no ADMIN_PASSCODE configured setup is
//     disabled (ErrSetupDisabled), never granted to the first
//     visitor. Boot logs a
//     warning when ADMIN_PASSCODE is set but a super-admin already
//     exists (see registerLiteAPI).
//
// Devices/gateways inventory (PR4, Step 1).
//
// Source: Gowa-Lite @ 0814ff8 — server/db/schema.ts (gowa_connections /
// user_device_access DDL), server/gowa/{types,transport,probe,config,
// url-validation,auth}.ts (remote client semantics), server/routes/
// devices.ts + gateway-connections.ts, server/services/
// device-{accounts,login,manage}-handlers.ts + connection-device-list.ts
// + gateway-binding.ts, server/db/gateway-registry-repo.ts,
// server/db/config-repo.ts (account aliases live in the settings JSON
// key 'account_aliases' — NOT a table).
//
// Tables created by migration 003 (this PR):
//   - gowa_connections: Lite DDL verbatim PLUS a NOT NULL tenant_id
//     (spec D15/R-T3 — gateway connections are tenant-owned; Lite's
//     global UNIQUE(name) becomes UNIQUE(tenant_id, name) so two
//     tenants may both name a connection "Main"). Passwords and
//     webhook secrets are stored AES-256-GCM encrypted (enc:v1:…,
//     mirroring Lite server/db/crypto.ts; key from GOWA_SETTINGS_SECRET
//     or a <dbPath>.key file, mode 0600). Timestamps are INTEGER unix
//     seconds (Go convention), not Lite's TEXT datetimes.
//   - user_device_access: Lite DDL verbatim (connection_id, user_id,
//     device_id — PK on all three) PLUS a NOT NULL tenant_id (D15).
//     PR4 creates the table only: per-user device access enforcement
//     lands in PR9 (roles/permissions), which adds the helpers.
//   - tenant_devices (migration 001) already carries the per-tenant
//     device alias — Lite's settings-JSON aliases are NOT ported.
//
// The embedded device manager is the DEFAULT connection (spec D8): it
// has no gowa_connections row. Its id in API responses is "" — Lite's
// TRANSITIONAL_CONNECTION_ID (shared/gateway-identity.ts) — and its
// display name is "Embedded".
//
// Remote client semantics mirrored from Lite's gowa-client.ts:
//   - Base URL + Basic Auth (username+password both set, else no
//     header), Accept: application/json, 15s default timeout,
//     16 MiB JSON cap / 64 MiB asset cap.
//   - GOWA envelope {code, message, results}: 401 → GOWA_UNAUTHORIZED
//     (502), 504/520–524 → GOWA_UNREACHABLE (timed out), other
//     non-2xx → upstream status when 4xx else 502, missing/invalid
//     envelope → NOT_GOWA_SERVER (502).
//   - Probe = GET /devices (8s) + GET /app/info (6s, best-effort).
//   - URL validation: http/https only, metadata/link-local hosts
//     always blocked, private/loopback hosts blocked by default
//     (BLOCK_PRIVATE_GOWA_URL=false opts out, GOWA_URL_ALLOWLIST
//     admits literal IPs only); dials and redirects are re-vetted
//     against what the host resolves to (SSRF guard, F-3).
//   - Probing is IMPLICIT on save: creating/updating an enabled
//     connection probes it and rejects a failed probe with 400
//     CONNECTION_PROBE_FAILED; a disabled connection is never probed.
//     POST /:id/test probes saved values (merged with body overrides)
//     and updates the stored status; POST /test probes candidates only.
//
// Conventions for every migration in this file:
//   - Timestamps are INTEGER unix seconds (Lite mixes TEXT datetime and
//     INTEGER; the Go side uses INTEGER everywhere for unambiguous
//     comparison, e.g. tenants.expires_at vs time.Now()).
//   - IDs are TEXT (plan_ / tnt_ prefixed random IDs, see tenancy.go),
//     except users.id which stays INTEGER AUTOINCREMENT like Lite, so
//     Lite's session/user references keep their shape.
//   - Append-only: never reorder, rewrite, or delete an applied entry.
//     A later migration may only ADD tables/columns/indexes.
type migration struct {
	version int
	name    string
	sql     string
	// disableFK, when true, runs the migration with foreign keys OFF
	// (step 1 of SQLite's 12-step table-rebuild procedure). The
	// pragma is a no-op inside a transaction, so the runner toggles
	// it around the migration transaction; the store opens with
	// MaxOpenConns(1), so the toggle and the transaction share the
	// one connection. Only rebuilds need this — a DROP TABLE on a
	// referenced parent fires ON DELETE CASCADE/SET NULL on its
	// children while FK is on (proven: migration 009 wiped
	// role_permissions and nulled users.role_id before this flag).
	disableFK bool
	// apply, when set, runs Go code inside the migration
	// transaction after sql (round 13 migration 025: canonical
	// address backfill needs the Go canonicalization rules, not
	// SQL string surgery). Same atomicity/backup discipline.
	apply func(tx *sql.Tx) error
}

var migrations = []migration{
	{
		version: 1,
		name:    "001_tenancy",
		sql: `
CREATE TABLE IF NOT EXISTS plans (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE COLLATE NOCASE,
  max_devices INTEGER NOT NULL DEFAULT 0 CHECK(max_devices >= 0),
  max_users INTEGER NOT NULL DEFAULT 0 CHECK(max_users >= 0),
  storage_quota_bytes INTEGER NOT NULL DEFAULT 0 CHECK(storage_quota_bytes >= 0),
  duration_days INTEGER NOT NULL DEFAULT 0 CHECK(duration_days >= 0),
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS tenants (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  plan_id TEXT REFERENCES plans(id) ON DELETE SET NULL,
  expires_at INTEGER,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tenants_plan_id ON tenants(plan_id);

CREATE TABLE IF NOT EXISTS users (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  tenant_id TEXT REFERENCES tenants(id) ON DELETE CASCADE,
  -- Username is GLOBALLY unique (not per-tenant) by design, inherited
  -- from single-tenant Lite: login resolves the user before any tenant
  -- is known, so the login identifier must identify the user on its own;
  -- per-tenant usernames would need a tenant selector at login, which is
  -- not in the spec (coordinator ruling, fix round 1, Finding 5).
  username TEXT NOT NULL UNIQUE COLLATE NOCASE,
  display_name TEXT NOT NULL DEFAULT '',
  role TEXT NOT NULL CHECK(role IN ('admin', 'agent', 'super_admin')),
  password_hash TEXT NOT NULL,
  is_active INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL,
  CHECK (tenant_id IS NOT NULL OR role = 'super_admin')
);
CREATE INDEX IF NOT EXISTS idx_users_tenant_id ON users(tenant_id);

CREATE TABLE IF NOT EXISTS tenant_devices (
  device_id TEXT PRIMARY KEY,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  alias TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tenant_devices_tenant_id ON tenant_devices(tenant_id);

CREATE TABLE IF NOT EXISTS tenant_storage_usage (
  tenant_id TEXT PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
  used_bytes INTEGER NOT NULL DEFAULT 0 CHECK(used_bytes >= 0),
  updated_at INTEGER NOT NULL
);
`,
	},
	{
		version: 2,
		name:    "002_auth",
		sql: `
CREATE TABLE IF NOT EXISTS sessions (
  token_hash TEXT PRIMARY KEY,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  -- Denormalized from users at login (PR3 decision, see the auth
  -- inventory above). NULL ONLY for super-admin sessions (platform
  -- scope, spec R-T1); every tenant session carries a NOT NULL
  -- tenant_id (spec R-T3).
  tenant_id TEXT REFERENCES tenants(id) ON DELETE CASCADE,
  expires_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);
CREATE INDEX IF NOT EXISTS idx_sessions_tenant_id ON sessions(tenant_id);

CREATE TABLE IF NOT EXISTS roles (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  slug TEXT NOT NULL UNIQUE COLLATE NOCASE,
  name TEXT NOT NULL UNIQUE COLLATE NOCASE,
  description TEXT NOT NULL DEFAULT '',
  is_system INTEGER NOT NULL DEFAULT 0,
  is_default INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS role_permissions (
  role_id INTEGER NOT NULL REFERENCES roles(id) ON DELETE CASCADE,
  permission_key TEXT NOT NULL,
  PRIMARY KEY (role_id, permission_key)
);

CREATE TABLE IF NOT EXISTS user_preferences (
  user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  theme TEXT NOT NULL DEFAULT 'system' CHECK(theme IN ('light', 'dark', 'system')),
  language TEXT NOT NULL DEFAULT 'ar' CHECK(language IN ('ar', 'en')),
  updated_at INTEGER NOT NULL
);

-- Lite's guarded ALTER (schema.ts:762): users gains role_id.
ALTER TABLE users ADD COLUMN role_id INTEGER REFERENCES roles(id) ON DELETE SET NULL;

-- System roles, seeded from Lite server/rbac.ts SYSTEM_ROLE_DEFINITIONS.
INSERT INTO roles (slug, name, description, is_system, is_default, created_at, updated_at) VALUES
('admin', 'مسؤول النظام', 'صلاحيات كاملة لإدارة النظام والأدوار والمستخدمين والحسابات', 1, 0, strftime('%s','now'), strftime('%s','now')),
('manager', 'مشرف الفريق', 'إدارة المحادثات والمجموعات والجدولة والحسابات ومراقبة الفريق', 1, 0, strftime('%s','now'), strftime('%s','now')),
('agent', 'وكيل خدمة', 'الرد على المحادثات وإضافة الملاحظات والجدولة وقراءة الحسابات المصرح بها', 1, 1, strftime('%s','now'), strftime('%s','now'));

-- admin: all 31 permission keys (Lite's ALL_PERMISSION_KEYS).
INSERT INTO role_permissions (role_id, permission_key)
SELECT r.id, p.column1 FROM roles r, (VALUES
('chats:read'), ('chats:write'), ('chats:revoke'), ('chats:revoke_own'), ('chats:view_all'), ('chats:assign'), ('chats:close'),
('notes:read'), ('notes:write'), ('notes:delete'),
('schedules:read'), ('schedules:write'), ('schedules:manage'),
('groups:read'), ('groups:write'), ('groups:manage'),
('accounts:read'), ('accounts:write'), ('accounts:assign'),
('misc:status.read'), ('misc:channels.manage'), ('misc:calls.reject'),
('users:read'), ('users:write'), ('users:delete'),
('roles:read'), ('roles:write'), ('roles:delete'),
('settings:read'), ('settings:write'),
('analytics:read')) AS p
WHERE r.slug = 'admin';

-- manager: 24 keys (Lite rbac.ts).
INSERT INTO role_permissions (role_id, permission_key)
SELECT r.id, p.column1 FROM roles r, (VALUES
('chats:read'), ('chats:write'), ('chats:revoke'), ('chats:view_all'), ('chats:assign'), ('chats:close'),
('notes:read'), ('notes:write'), ('notes:delete'),
('schedules:read'), ('schedules:write'), ('schedules:manage'),
('groups:read'), ('groups:write'), ('groups:manage'),
('accounts:read'), ('accounts:write'), ('accounts:assign'),
('misc:status.read'), ('misc:channels.manage'), ('misc:calls.reject'),
('users:read'), ('roles:read'), ('settings:read')) AS p
WHERE r.slug = 'manager';

-- agent: 11 keys (Lite rbac.ts, the default role).
INSERT INTO role_permissions (role_id, permission_key)
SELECT r.id, p.column1 FROM roles r, (VALUES
('chats:read'), ('chats:write'), ('chats:revoke_own'), ('chats:assign'), ('chats:close'),
('notes:read'), ('notes:write'),
('schedules:read'), ('schedules:write'), ('schedules:manage'),
('accounts:read')) AS p
WHERE r.slug = 'agent';

-- Backfill role_id from the legacy role column. super_admin keeps NULL.
UPDATE users SET role_id = (SELECT id FROM roles WHERE slug = 'admin') WHERE role = 'admin' AND role_id IS NULL;
UPDATE users SET role_id = (SELECT id FROM roles WHERE slug = 'agent') WHERE role = 'agent' AND role_id IS NULL;
`,
	},
	{
		version: 3,
		name:    "003_devices_gateways",
		sql: `
CREATE TABLE IF NOT EXISTS gowa_connections (
  id TEXT PRIMARY KEY,
  -- Tenant owner (spec D15/R-T3). Lite has no tenant_id; the Go side
  -- adds it — a connection belongs to exactly one tenant.
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  name TEXT NOT NULL COLLATE NOCASE,
  url TEXT NOT NULL,
  username TEXT NOT NULL DEFAULT '',
  -- AES-256-GCM ciphertext (enc:v1:…), see service/gateway.go. Never
  -- plaintext, never rendered to the API (only has_password is).
  password_enc TEXT NOT NULL DEFAULT '',
  webhook_secret_enc TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 1,
  status TEXT NOT NULL DEFAULT 'unknown'
    CHECK(status IN ('unknown', 'connected', 'connecting', 'unreachable', 'auth_failed', 'disabled')),
  last_error TEXT NOT NULL DEFAULT '',
  last_checked_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  UNIQUE(tenant_id, name)
);
CREATE INDEX IF NOT EXISTS idx_gowa_connections_tenant_id ON gowa_connections(tenant_id);
CREATE INDEX IF NOT EXISTS idx_gowa_connections_enabled ON gowa_connections(enabled);

CREATE TABLE IF NOT EXISTS user_device_access (
  connection_id TEXT NOT NULL DEFAULT '',
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  device_id TEXT NOT NULL,
  -- Tenant owner (spec D15/R-T3). Lite has no tenant_id; the Go side
  -- adds it. PR9 owns the access helpers for this table.
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (connection_id, user_id, device_id)
);
CREATE INDEX IF NOT EXISTS idx_user_device_access_user ON user_device_access(connection_id, user_id);
CREATE INDEX IF NOT EXISTS idx_user_device_access_tenant ON user_device_access(tenant_id);
`,
	},
	{
		version: 4,
		name:    "004_inbox_read",
		sql: `
-- PR5 inbox tables (Lite server/db/schema.ts shapes + NOT NULL
-- tenant_id per spec D15; INTEGER unix seconds per the Go convention;
-- user_chat_read_states also gains Lite's guarded-ALTER column
-- manual_unread directly in the CREATE).
CREATE TABLE IF NOT EXISTS cached_messages (
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  sender_jid TEXT NOT NULL DEFAULT '',
  sender_display_name TEXT NOT NULL DEFAULT '',
  content TEXT NOT NULL DEFAULT '',
  timestamp TEXT NOT NULL DEFAULT '',
  timestamp_ms INTEGER NOT NULL DEFAULT 0,
  is_from_me INTEGER NOT NULL DEFAULT 0,
  media_type TEXT NOT NULL DEFAULT '',
  reactions_json TEXT NOT NULL DEFAULT '[]',
  context_metadata TEXT NOT NULL DEFAULT '',
  filename TEXT NOT NULL DEFAULT '',
  url TEXT NOT NULL DEFAULT '',
  file_length INTEGER NOT NULL DEFAULT 0,
  is_revoked INTEGER NOT NULL DEFAULT 0,
  revoked_at TEXT,
  revoked_by TEXT,
  is_unread_candidate INTEGER NOT NULL DEFAULT 0,
  cached_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (connection_id, device_id, chat_jid, id)
);
CREATE INDEX IF NOT EXISTS idx_cached_messages_chat_ts
  ON cached_messages(connection_id, device_id, chat_jid, timestamp_ms DESC);
CREATE INDEX IF NOT EXISTS idx_cached_messages_device_id
  ON cached_messages(connection_id, device_id, id);
CREATE INDEX IF NOT EXISTS idx_cached_messages_seq
  ON cached_messages(seq DESC);
CREATE INDEX IF NOT EXISTS idx_cached_messages_unread_active
  ON cached_messages(connection_id, device_id, chat_jid, seq, cached_at)
  WHERE is_from_me = 0 AND is_revoked = 0 AND is_unread_candidate = 1;

CREATE TABLE IF NOT EXISTS chat_sync_state (
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  last_message_time TEXT NOT NULL DEFAULT '',
  last_message_ms INTEGER NOT NULL DEFAULT 0,
  needs_catchup INTEGER NOT NULL DEFAULT 0,
  catchup_prev_ms INTEGER NOT NULL DEFAULT 0,
  has_messages INTEGER,
  updated_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (connection_id, device_id, chat_jid)
);
CREATE INDEX IF NOT EXISTS idx_chat_sync_state_needs_catchup
  ON chat_sync_state (needs_catchup, last_message_ms);

CREATE TABLE IF NOT EXISTS user_chat_read_states (
  connection_id TEXT NOT NULL DEFAULT '',
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  last_read_seq INTEGER NOT NULL DEFAULT 0,
  last_read_at INTEGER NOT NULL DEFAULT 0,
  manual_unread INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (connection_id, user_id, device_id, chat_jid)
);
CREATE INDEX IF NOT EXISTS idx_user_chat_read_states_user
  ON user_chat_read_states(connection_id, user_id, device_id, chat_jid);

CREATE TABLE IF NOT EXISTS message_reaction_changes (
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  message_id TEXT NOT NULL,
  actor TEXT NOT NULL,
  emoji TEXT NOT NULL,
  sender_jid TEXT NOT NULL,
  sender_display_name TEXT,
  is_from_me INTEGER NOT NULL,
  timestamp_ms INTEGER NOT NULL,
  received_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (connection_id, device_id, chat_jid, message_id, actor)
);
CREATE INDEX IF NOT EXISTS idx_message_reaction_changes_expiry
  ON message_reaction_changes (received_at) WHERE is_from_me = 0;

CREATE TABLE IF NOT EXISTS contact_avatars (
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  jid TEXT NOT NULL,
  avatar_url TEXT NOT NULL DEFAULT '',
  image_blob BLOB,
  content_type TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL CHECK(status IN ('ok', 'none')),
  updated_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (connection_id, device_id, jid)
);

CREATE TABLE IF NOT EXISTS chat_lists (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  UNIQUE (user_id, name COLLATE NOCASE)
);
CREATE INDEX IF NOT EXISTS idx_chat_lists_user
  ON chat_lists(user_id, id ASC);

CREATE TABLE IF NOT EXISTS chat_list_items (
  connection_id TEXT NOT NULL DEFAULT '',
  list_id INTEGER NOT NULL REFERENCES chat_lists(id) ON DELETE CASCADE,
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  added_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (connection_id, list_id, device_id, chat_jid)
);
CREATE INDEX IF NOT EXISTS idx_chat_list_items_chat
  ON chat_list_items(connection_id, device_id, chat_jid);

CREATE TABLE IF NOT EXISTS user_chat_preferences (
  connection_id TEXT NOT NULL DEFAULT '',
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  is_favourite INTEGER NOT NULL DEFAULT 0,
  muted_until_ms INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL DEFAULT 0,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (connection_id, user_id, device_id, chat_jid)
);
CREATE INDEX IF NOT EXISTS idx_user_chat_prefs_user
  ON user_chat_preferences(connection_id, user_id, is_favourite, muted_until_ms);

-- connection_devices is NOT a Lite table: it is the Go-side
-- per-connection device cache (PR5 carried items R8 + I2). A row is one
-- device as last seen live on one gateway, owned by the tenant that
-- discovered it (two tenants sharing one gateway cache their own
-- rows). It lets connection-less resolution and the
-- CONNECTION_HAS_DEVICES gate read local data instead of fanning out
-- live ListDevices calls. Rows are written by list refreshes (replace-
-- all per tenant+connection), device create/delete, and dropped when
-- their connection is deleted.
CREATE TABLE IF NOT EXISTS connection_devices (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  connection_id TEXT NOT NULL,
  device_id TEXT NOT NULL,
  gateway_device_id TEXT NOT NULL DEFAULT '',
  jid TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL DEFAULT '',
  phone_number TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT '',
  last_seen_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (tenant_id, connection_id, device_id)
);
CREATE INDEX IF NOT EXISTS idx_connection_devices_tenant_device
  ON connection_devices(tenant_id, device_id);
`,
	},
	{
		version: 5,
		name:    "005_send_events",
		sql: `
-- PR6 send + event tables (Lite server/db/schema.ts shapes + NOT NULL
-- tenant_id per spec D15). Timestamps in THESE TWO tables are INTEGER
-- unix MILLISECONDS, matching Lite's ms convention there (unlike the
-- Go seconds convention elsewhere in this DB).
CREATE TABLE IF NOT EXISTS sent_message_idempotency (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  idempotency_key TEXT NOT NULL,
  user_id INTEGER NOT NULL,
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  connection_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT 'text',
  status TEXT NOT NULL DEFAULT 'pending',
  result_json TEXT,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  PRIMARY KEY (tenant_id, idempotency_key)
);
CREATE INDEX IF NOT EXISTS idx_sent_message_idempotency_expires
  ON sent_message_idempotency(expires_at);

CREATE TABLE IF NOT EXISTS processed_gateway_events (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  fingerprint TEXT NOT NULL,
  received_at INTEGER NOT NULL,
  PRIMARY KEY (tenant_id, fingerprint)
);
CREATE INDEX IF NOT EXISTS idx_processed_gateway_events_received
  ON processed_gateway_events(received_at);

-- Lite's guarded unique-seq upgrade (schema.ts Task 3.9/D12): the seq
-- index on cached_messages becomes UNIQUE now that PR6 populates the
-- table with globally assigned seqs. Safe: PR5 never wrote rows here,
-- so no database that applied 001-004 in order can hold duplicates;
-- a failure rolls the whole 005 transaction back loudly instead of
-- silently leaving a plain index.
DROP INDEX IF EXISTS idx_cached_messages_seq;
CREATE UNIQUE INDEX IF NOT EXISTS idx_cached_messages_seq
  ON cached_messages(seq);

-- Lite's guarded ALTER (schema.ts:870-875): cached_messages gains the
-- edit markers used by MESSAGE_EDITED handling.
ALTER TABLE cached_messages ADD COLUMN is_edited INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cached_messages ADD COLUMN edited_at TEXT;
`,
	},
	{
		version: 6,
		name:    "006_schedules",
		sql: `
-- PR7 schedule ownership (Lite server/db/schema.ts schedule_ownership
-- DDL + server/db/schedule-ownership-repo.ts, PLUS a NOT NULL
-- tenant_id per spec D15/R-T3; INTEGER unix seconds per the Go
-- convention, not Lite's TEXT created_at). The gateway schedule rows
-- themselves live in GOWA's chat storage (usecase.ScheduleService);
-- Lite owns ONLY the ownership rows: who created each schedule, on
-- which connection/device, for which chat — the P0-2 ownership rule
-- (an agent manages only their own schedules; admins/supervisors
-- manage all) and the can_manage list annotation.
--
-- Deliberate deviation from Lite's DDL: NO foreign key on
-- connection_id. Lite references gowa_connections(id), but the
-- embedded connection ("", spec D8) has no row there; an FK would
-- reject every embedded-device ownership stamp. No FK on
-- created_by_user_id either (Lite Task 3.2/D5: ownership history
-- must survive its creator's deletion).
CREATE TABLE IF NOT EXISTS schedule_ownership (
  connection_id TEXT NOT NULL DEFAULT '',
  schedule_id TEXT NOT NULL,
  device_id TEXT NOT NULL,
  created_by_user_id INTEGER NOT NULL,
  created_by_name TEXT NOT NULL DEFAULT '',
  chat_jid TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (connection_id, schedule_id)
);
CREATE INDEX IF NOT EXISTS idx_schedule_ownership_tenant_device
  ON schedule_ownership(tenant_id, device_id);
CREATE INDEX IF NOT EXISTS idx_schedule_ownership_creator
  ON schedule_ownership(created_by_user_id);
`,
	},
	{
		version: 7,
		name:    "007_canned_responses",
		sql: `
-- PR8 canned responses (Lite server/db/schema.ts canned_responses
-- DDL + server/db/canned-responses-repo.ts, PLUS a NOT NULL
-- tenant_id per spec D15/R-T3; INTEGER unix seconds per the Go
-- convention, not Lite's TEXT created_at/updated_at). Lite Task
-- 3.2/D5: created_by is ON DELETE SET NULL so a response survives
-- its author being deleted; the author name is denormalized into
-- created_by_name for the same reason.
CREATE TABLE IF NOT EXISTS canned_responses (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  title TEXT NOT NULL,
  body TEXT NOT NULL,
  created_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
  created_by_name TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_canned_responses_tenant_id
  ON canned_responses(tenant_id);
CREATE INDEX IF NOT EXISTS idx_canned_responses_title
  ON canned_responses(title COLLATE NOCASE);
`,
	},
	{
		version: 8,
		name:    "008_roles_tenant_id",
		sql: `
-- PR9 roles tenancy (plan Task 9: "roles/permissions are
-- tenant-scoped"). roles gains a tenant_id: NULL = a shared system
-- role (admin/manager/agent, seeded by 002 — one shared set, looked
-- up by slug); a custom role carries its creator tenant, and a tenant
-- sees the system roles plus its own custom roles only. This is the
-- same deliberate NULL exception as users.tenant_id for the platform
-- super-admin (migration 001): a NOT NULL tenant_id would force a
-- copy of the three system roles per tenant. role_permissions follows
-- the role (keyed by role_id) and needs no change. The name/slug
-- UNIQUE constraints stay global (SQLite cannot ALTER them without a
-- table rebuild): two tenants cannot both name a custom role
-- "Support" — the second create fails with ROLE_NAME_TAKEN.
ALTER TABLE roles ADD COLUMN tenant_id TEXT REFERENCES tenants(id) ON DELETE CASCADE;
CREATE INDEX IF NOT EXISTS idx_roles_tenant_id ON roles(tenant_id);
`,
	},
	{
		version:   9,
		name:      "009_roles_per_tenant_unique",
		disableFK: true,
		sql: `
-- PR9 fix round 1 (I3): role name/slug uniqueness is per-tenant,
-- not global. The global UNIQUE constraints from 002 (UNIQUE(name),
-- UNIQUE(slug)) let one tenant's role name block another tenant's
-- legitimate create with a confusing 409 ROLE_NAME_TAKEN — a spec
-- deviation (roles are tenant-scoped, D15/R-T3). SQLite cannot ALTER
-- a UNIQUE constraint, so the table is rebuilt with the standard
-- 12-step pattern (new table + copy + drop + rename + indexes),
-- inside the migration transaction, with foreign keys DISABLED by
-- the runner (disableFK) for the whole migration. That step is
-- load-bearing, not belt-and-braces: with FK on, DROP TABLE roles
-- fires the children's ON DELETE actions — role_permissions rows
-- cascade away and users.role_id is set NULL — which silently
-- strips every role of its permissions (proven in a scratch
-- reproduction before this flag existed). After the rebuild the
-- runner re-enables FK and runs foreign_key_check, which must be
-- clean (all role ids are copied verbatim, so role_permissions and
-- users.role_id keep resolving).
-- New shape: UNIQUE(tenant_id, name COLLATE NOCASE) and
-- UNIQUE(tenant_id, slug COLLATE NOCASE); NULL tenant = the shared
-- system roles (seeded once by 002, never created at runtime, so the
-- SQLite NULLs-are-distinct rule for system rows is inert).
CREATE TABLE roles_new (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  slug TEXT NOT NULL,
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  is_system INTEGER NOT NULL DEFAULT 0,
  is_default INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  tenant_id TEXT REFERENCES tenants(id) ON DELETE CASCADE
);
INSERT INTO roles_new (id, slug, name, description, is_system, is_default, created_at, updated_at, tenant_id)
  SELECT id, slug, name, description, is_system, is_default, created_at, updated_at, tenant_id FROM roles;
DROP TABLE roles;
ALTER TABLE roles_new RENAME TO roles;
CREATE UNIQUE INDEX idx_roles_tenant_slug ON roles(tenant_id, slug COLLATE NOCASE);
CREATE UNIQUE INDEX idx_roles_tenant_name ON roles(tenant_id, name COLLATE NOCASE);
CREATE INDEX idx_roles_tenant_id ON roles(tenant_id);
`,
	},
	{
		version: 10,
		name:    "010_lifecycle",
		sql: `
-- PR12 lifecycle tables (Lite server/db/schema.ts DDL for the seven
-- tables + server/db/chat-notes.ts, chat-device-states.ts,
-- close-rating-repo.ts, lifecycle-repo.ts, PLUS a NOT NULL
-- tenant_id per spec D15/R-T3 on every table; INTEGER unix seconds
-- per the Go convention for created_at/updated_at/assigned_at/
-- claimed_at/closed_at/rated_at, while *_ms columns keep Lite's
-- millisecond values — last_activity_ms, created_at_ms, expires_at,
-- sent_at, pinned_at_ms, blocked_at_ms, cleared_before_ms,
-- deleted_before_ms, deleted_at_ms — because Lite compares them in
-- ms (rating window, tombstone guard, pin/block ordering).
--
-- Deliberate deviations from Lite's DDL (same reasons as PR7's
-- schedule_ownership): NO foreign key on connection_id — Lite
-- references gowa_connections(id), but the embedded connection ("",
-- spec D8) has no row there; an FK would reject every
-- embedded-device row. No FK on note_edit_history.edited_by_id
-- either (Lite Task 3.2/D5: history must survive its editor's
-- deletion; the column is NOT NULL so SET NULL is impossible).
-- The chat_close_ratings PK stays closed_event_id alone (Lite
-- shape): lifecycle event ids come from one shared AUTOINCREMENT
-- sequence, so they are globally unique across tenants.
CREATE TABLE IF NOT EXISTS conversation_notes (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  created_by_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_by_name TEXT NOT NULL,
  content TEXT NOT NULL,
  is_pinned INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_conversation_notes_chat
  ON conversation_notes(tenant_id, connection_id, device_id, chat_jid, is_pinned DESC, updated_at DESC);

CREATE TABLE IF NOT EXISTS note_edit_history (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  note_id INTEGER NOT NULL REFERENCES conversation_notes(id) ON DELETE CASCADE,
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  edited_by_id INTEGER NOT NULL,
  edited_by_name TEXT NOT NULL,
  previous_content TEXT NOT NULL,
  new_content TEXT NOT NULL,
  edited_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_note_edit_history_note
  ON note_edit_history(tenant_id, note_id, edited_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS chat_assignments (
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending', 'open', 'closed')),
  assigned_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
  assigned_at INTEGER,
  claimed_at INTEGER,
  closed_by_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
  closed_at INTEGER,
  close_reason TEXT NOT NULL DEFAULT '',
  cached_title TEXT NOT NULL DEFAULT '',
  last_activity_ms INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (tenant_id, connection_id, device_id, chat_jid)
);
CREATE INDEX IF NOT EXISTS idx_chat_assignments_status_owner
  ON chat_assignments(tenant_id, status, assigned_user_id, last_activity_ms DESC);
CREATE INDEX IF NOT EXISTS idx_chat_assignments_status_device_activity
  ON chat_assignments(tenant_id, connection_id, status, device_id, last_activity_ms DESC);

CREATE TABLE IF NOT EXISTS chat_lifecycle_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  event_type TEXT NOT NULL,
  actor_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
  actor_name TEXT NOT NULL DEFAULT '',
  target_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
  target_name TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  created_at_ms INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_chat_lifecycle_events_chat
  ON chat_lifecycle_events(tenant_id, connection_id, device_id, chat_jid, id ASC);

CREATE TABLE IF NOT EXISTS chat_device_states (
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  is_pinned INTEGER NOT NULL DEFAULT 0,
  pinned_at_ms INTEGER NOT NULL DEFAULT 0,
  archived_override INTEGER,
  is_blocked INTEGER NOT NULL DEFAULT 0,
  blocked_at_ms INTEGER NOT NULL DEFAULT 0,
  cleared_before_ms INTEGER NOT NULL DEFAULT 0,
  deleted_before_ms INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (tenant_id, connection_id, device_id, chat_jid)
);
CREATE INDEX IF NOT EXISTS idx_chat_device_states_pinned
  ON chat_device_states(tenant_id, connection_id, device_id, is_pinned DESC, pinned_at_ms DESC);

CREATE TABLE IF NOT EXISTS deleted_chats (
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  deleted_at_ms INTEGER NOT NULL,
  deleted_by_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
  deleted_by_name TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (tenant_id, connection_id, device_id, chat_jid)
);

CREATE TABLE IF NOT EXISTS chat_close_ratings (
  closed_event_id INTEGER PRIMARY KEY,
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  chat_jid TEXT NOT NULL,
  rated_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
  rated_user_name TEXT NOT NULL DEFAULT '',
  closed_by_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
  status TEXT NOT NULL CHECK(status IN ('queued', 'sending', 'pending', 'rated', 'expired', 'failed')),
  expires_at INTEGER NOT NULL,
  next_retry_at INTEGER NOT NULL DEFAULT 0,
  retry_count INTEGER NOT NULL DEFAULT 0,
  sent_at INTEGER,
  prompt_message_id TEXT,
  reply_message_id TEXT,
  score INTEGER CHECK(score BETWEEN 1 AND 5),
  rated_at INTEGER,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_close_rating_pending_chat
  ON chat_close_ratings (tenant_id, connection_id, device_id, chat_jid) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS idx_close_rating_queued
  ON chat_close_ratings (closed_event_id) WHERE status = 'queued';
CREATE INDEX IF NOT EXISTS idx_close_rating_pending_webhook
  ON chat_close_ratings (chat_jid, expires_at) WHERE status = 'pending';
CREATE UNIQUE INDEX IF NOT EXISTS idx_close_rating_reply
  ON chat_close_ratings (tenant_id, connection_id, device_id, chat_jid, reply_message_id) WHERE reply_message_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_close_rating_report
  ON chat_close_ratings (tenant_id, connection_id, device_id, rated_at DESC) WHERE status = 'rated';
CREATE INDEX IF NOT EXISTS idx_close_rating_device_status
  ON chat_close_ratings (tenant_id, device_id, status, rated_at DESC);
CREATE INDEX IF NOT EXISTS idx_close_rating_user_report
  ON chat_close_ratings (tenant_id, rated_user_id, rated_at DESC) WHERE status = 'rated';
`,
	},
	{
		version: 11,
		name:    "011_business_hours",
		sql: `
-- PR13 business-hours tables (Lite server/db/schema.ts DDL for the six
-- tables + server/db/business-hours-repo.ts, PLUS a NOT NULL tenant_id
-- per spec D15/R-T3 on every table; INTEGER unix seconds per the Go
-- convention for updated_at, while *_ms columns keep Lite's
-- millisecond values — last_sent_at, scheduled_at, created_at (pending),
-- created_at_ms (call logs) — because Lite compares them in ms
-- (12h cooldown, timer arming, log ordering).
--
-- Deliberate deviations from Lite's DDL (same reasons as PR12):
-- NO foreign key on connection_id — Lite references
-- gowa_connections(id), but the embedded connection ("", spec D8)
-- has no row there; an FK would reject every embedded-device row.
-- device_daily_reset_settings.last_run_date / last_run_at stay TEXT
-- (Lite stores ISO date/datetime strings there; no Go code reads them
-- yet — the daily-reset routes land in a later PR).
-- call_auto_reject_logs.created_at stays TEXT for the same reason
-- (Lite ISO string); created_at_ms is the ms value queries sort on.
-- The business_hour_windows UNIQUE index carries tenant_id (Lite's
-- is (connection_id, device_id, days, start_time, end_time)); the
-- service canonicalises days (sorted) on write, like Lite's repo
-- dedup, so [2,1] and [1,2] are the same window.
-- Only the business-hours settings + windows + away-reply tables get
-- a service in this PR; device_daily_reset_settings and
-- call_auto_reject_logs are schema-only here (their routes land in
-- later PRs: daily-reset in account.ts, call auto-reject in misc.ts).
CREATE TABLE IF NOT EXISTS device_business_settings (
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 0,
  utc_offset_min INTEGER NOT NULL DEFAULT 180,
  away_messages TEXT NOT NULL DEFAULT '[]',
  min_delay_min INTEGER NOT NULL DEFAULT 2,
  max_delay_min INTEGER NOT NULL DEFAULT 5,
  updated_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (tenant_id, connection_id, device_id)
);

CREATE TABLE IF NOT EXISTS business_hour_windows (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  days TEXT NOT NULL DEFAULT '[]',
  start_time TEXT NOT NULL,
  end_time TEXT NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_business_hour_windows_device
  ON business_hour_windows(tenant_id, connection_id, device_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_business_hour_windows_unique
  ON business_hour_windows (tenant_id, connection_id, device_id, days, start_time, end_time);

CREATE TABLE IF NOT EXISTS away_reply_log (
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  jid TEXT NOT NULL,
  last_sent_at INTEGER NOT NULL,
  last_variant_idx INTEGER NOT NULL DEFAULT -1,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (tenant_id, connection_id, device_id, jid)
);

CREATE TABLE IF NOT EXISTS pending_away_replies (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  jid TEXT NOT NULL,
  scheduled_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_pending_away_replies_device_jid
  ON pending_away_replies(tenant_id, connection_id, device_id, jid);
CREATE INDEX IF NOT EXISTS idx_pending_away_replies_scheduled
  ON pending_away_replies(tenant_id, scheduled_at);

CREATE TABLE IF NOT EXISTS device_daily_reset_settings (
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 0,
  reset_hour INTEGER NOT NULL DEFAULT 2 CHECK(reset_hour BETWEEN 0 AND 23),
  timezone TEXT NOT NULL DEFAULT '',
  last_run_date TEXT NOT NULL DEFAULT '',
  last_run_at TEXT,
  last_reset_count INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (tenant_id, connection_id, device_id)
);

CREATE TABLE IF NOT EXISTS call_auto_reject_logs (
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL,
  call_id TEXT NOT NULL,
  caller_jid TEXT NOT NULL,
  caller_name TEXT NOT NULL DEFAULT '',
  reject_status TEXT NOT NULL CHECK(reject_status IN ('pending', 'rejected', 'already_rejected', 'failed')),
  reply_status TEXT NOT NULL CHECK(reply_status IN ('pending', 'sent', 'failed', 'no_message', 'skipped')),
  reply_message TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  created_at_ms INTEGER NOT NULL,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  PRIMARY KEY (tenant_id, connection_id, device_id, call_id)
);
CREATE INDEX IF NOT EXISTS idx_call_auto_reject_logs_device
  ON call_auto_reject_logs(tenant_id, connection_id, device_id, created_at_ms DESC);
`,
	},
	{
		version: 12,
		name:    "012_dedup",
		sql: `
-- PR14 dedup index (Lite server/db/schema.ts media_dedup DDL +
-- server/db/media-dedup-repo.ts, PLUS a NOT NULL tenant_id per spec
-- D15/R-T3; INTEGER unix seconds for first_seen_at/updated_at per
-- the Go convention, while mtime_ms keeps Lite's millisecond value
-- because the sweep compares it against the file's mtime in ms.
--
-- Deliberate deviation from Lite's DDL: the PRIMARY KEY is
-- (tenant_id, path), not path alone — Lite is single-tenant, so its
-- path PK is enough there; here two tenants' rows must coexist for
-- the same path, and every lookup is tenant-scoped (spec D16/R-T4).
-- The sha256 index carries tenant_id for the same reason: a hash
-- lookup must never return another tenant's rows. first_seen_at is
-- set on insert and kept on upsert (Lite's ON CONFLICT rule); it
-- orders canonical promotion (oldest surviving copy wins).
CREATE TABLE IF NOT EXISTS media_dedup (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  path TEXT NOT NULL,
  sha256 TEXT NOT NULL,
  size_bytes INTEGER NOT NULL,
  mtime_ms INTEGER NOT NULL,
  is_canonical INTEGER NOT NULL DEFAULT 0,
  first_seen_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (tenant_id, path)
);
CREATE INDEX IF NOT EXISTS idx_media_dedup_tenant_sha256
  ON media_dedup(tenant_id, sha256);
`,
	},
	{
		version: 13,
		name:    "013_settings",
		sql: `
-- PR15 settings KV (Lite server/db/schema.ts:136-140 settings DDL:
-- key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT).
-- Adapted per-tenant (spec D15/R-T3): the PRIMARY KEY is
-- (tenant_id, key), so two tenants may hold the same key with
-- different values and every read/write is tenant-scoped (R-T4).
-- updated_at is INTEGER unix seconds per the Go convention.
-- user_preferences is deliberately NOT re-created here: PR3
-- created it in migration 002 (PR3 R2).
CREATE TABLE IF NOT EXISTS settings (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  key TEXT NOT NULL,
  value TEXT NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (tenant_id, key)
);
CREATE INDEX IF NOT EXISTS idx_settings_tenant_id ON settings(tenant_id);
`,
	},
	{
		version: 14,
		name:    "014_disk_quota",
		sql: `
-- PR23 real per-tenant disk quota (spec D22/R-S1-R-S5).
-- plans.disk_quota_bytes is a SEPARATE field: storage_quota_bytes keeps
-- its existing outbound-sent-media meaning and is not redefined.
-- Default 0 = unlimited (R-S4), so no existing tenant is affected until
-- the super-admin sets a quota (R-S5).
ALTER TABLE plans ADD COLUMN disk_quota_bytes INTEGER NOT NULL DEFAULT 0
  CHECK(disk_quota_bytes >= 0);

-- Per-tenant inventory of inbound media downloaded for the tenant's
-- devices, recorded at download time. Usage is computed as
-- SUM(size_bytes) (R-S2), never a manual counter; the reconciliation
-- job prunes rows whose file is gone, so every delete path lowers
-- usage automatically. tenant_id NOT NULL (R-T3); the PRIMARY KEY is
-- (tenant_id, path) like media_dedup, so tenants' rows never collide.
-- Starts empty: pre-existing files are grandfathered/uncounted (R-S5).
CREATE TABLE IF NOT EXISTS tenant_media_inventory (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  path TEXT NOT NULL,
  size_bytes INTEGER NOT NULL CHECK(size_bytes >= 0),
  created_at INTEGER NOT NULL,
  PRIMARY KEY (tenant_id, path)
);
CREATE INDEX IF NOT EXISTS idx_tenant_media_inventory_tenant_id
  ON tenant_media_inventory(tenant_id);
`,
	},
	{
		version: 15,
		name:    "015_ingest_drops",
		sql: `
-- L-05 durable ingest-drop records: an event dropped because the
-- bounded ingest queue was full (or enqueued after Stop) leaves one
-- row here instead of only a log line, so the loss is countable and
-- attributable after a restart. tenant_id is NULLABLE only for
-- unknown-device drops (no tenant owns the device); every
-- tenant-scoped read filters WHERE tenant_id = ?, so a NULL row is
-- invisible to all tenants and can never leak into one. Identity
-- columns are best-effort (empty when the event carried none);
-- dropped_at_ms is unix milliseconds (drops can burst within one
-- second, and ordering by id already gives arrival order).
CREATE TABLE IF NOT EXISTS ingest_dropped_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  tenant_id TEXT REFERENCES tenants(id) ON DELETE CASCADE,
  connection_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL DEFAULT '',
  code TEXT NOT NULL DEFAULT '',
  chat_jid TEXT NOT NULL DEFAULT '',
  message_id TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL CHECK(reason IN ('queue_full', 'stopped')),
  dropped_at_ms INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_ingest_dropped_events_tenant_id
  ON ingest_dropped_events(tenant_id, id DESC);
`,
	},
	{
		version: 16,
		name:    "016_landing_plans_trial",
		sql: `
-- Landing PR1 (spec D-L3/D-L4): plan display fields for the public
-- pricing table + platform trial settings. Existing Name stays the
-- internal/admin name; display falls back to whichever language is
-- filled. price_amount is INTEGER MINOR units (halalas/cents:
-- 14900 = 149.00) so money never floats; price_currency is a short
-- display code (SAR/EGP/USD, service-capped); price_period '' means
-- unset (internal/free plans), else month/year/once. Defaults keep
-- every existing plan hidden from the landing page.
ALTER TABLE plans ADD COLUMN name_ar TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN name_en TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN features_ar TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN features_en TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN price_amount INTEGER NOT NULL DEFAULT 0
  CHECK(price_amount >= 0);
ALTER TABLE plans ADD COLUMN price_currency TEXT NOT NULL DEFAULT '';
ALTER TABLE plans ADD COLUMN price_period TEXT NOT NULL DEFAULT ''
  CHECK(price_period IN ('', 'month', 'year', 'once'));
ALTER TABLE plans ADD COLUMN visible_on_landing INTEGER NOT NULL DEFAULT 0
  CHECK(visible_on_landing IN (0, 1));
ALTER TABLE plans ADD COLUMN sort_order INTEGER NOT NULL DEFAULT 0
  CHECK(sort_order >= 0);
ALTER TABLE plans ADD COLUMN is_trial INTEGER NOT NULL DEFAULT 0
  CHECK(is_trial IN (0, 1));

-- Platform trial settings (spec D-L4): exactly one row (id = 1),
-- super-admin only via /api/admin. Not the per-tenant settings KV
-- (tenant_id NOT NULL FK tenants — a sentinel would need a fake
-- tenant). Quota 0 = unlimited, the existing plan convention.
-- Defaults: trial DISABLED until the owner configures it, 14 days,
-- 1 device, 3 users, storage/disk unlimited (0).
CREATE TABLE IF NOT EXISTS platform_trial_settings (
  id INTEGER PRIMARY KEY CHECK(id = 1),
  enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN (0, 1)),
  duration_days INTEGER NOT NULL DEFAULT 14 CHECK(duration_days >= 0),
  max_devices INTEGER NOT NULL DEFAULT 1 CHECK(max_devices >= 0),
  max_users INTEGER NOT NULL DEFAULT 3 CHECK(max_users >= 0),
  storage_quota_bytes INTEGER NOT NULL DEFAULT 0
    CHECK(storage_quota_bytes >= 0),
  disk_quota_bytes INTEGER NOT NULL DEFAULT 0
    CHECK(disk_quota_bytes >= 0),
  updated_at INTEGER NOT NULL DEFAULT 0
);
INSERT OR IGNORE INTO platform_trial_settings (id, updated_at)
VALUES (1, strftime('%s','now'));
`,
	},
	{
		version: 17,
		name:    "017_user_email",
		sql: `
-- Landing PR2 (spec D-L5/D-L6): public signup may collect an email.
-- users had no email column. Nullable (existing users and signups
-- without an email store NULL); email_verified defaults 0 and no
-- code path in PR2 sets it — verification is optional/default-off
-- (no guaranteed SMTP), so a collected email is stored unverified
-- and never blocks signup. Email is NOT a login identifier and is
-- deliberately not unique.
ALTER TABLE users ADD COLUMN email TEXT;
ALTER TABLE users ADD COLUMN email_verified INTEGER NOT NULL DEFAULT 0
  CHECK(email_verified IN (0, 1));
`,
	},
	{
		version: 18,
		name:    "018_schedule_execution_guard",
		sql: `
-- Instinct batches1-4: execution-time schedule guard. Lite holds
-- owned schedules paused in the backend and releases them only
-- after re-checking creator grant + tenant expiry at fire time.
-- user_paused distinguishes a user pause (never auto-release) from
-- a guard hold; existing rows default to user_paused=1 (unknown
-- provenance: a pre-guard paused schedule must not auto-fire; the
-- guard adopts still-active rows by holding them). next_run_at is
-- the guard due index (unix seconds, 0 = unknown/legacy).
ALTER TABLE schedule_ownership ADD COLUMN user_paused INTEGER NOT NULL DEFAULT 1
  CHECK(user_paused IN (0, 1));
ALTER TABLE schedule_ownership ADD COLUMN next_run_at INTEGER NOT NULL DEFAULT 0;
`,
	},
	{
		version: 19,
		name:    "019_expiry_disconnected_device",
		sql: `
-- Instinct #202 caveat: remember which embedded devices Lite
-- disconnected for tenant expiry, so renewal (even after a
-- restart) auto-reconnects exactly those — never a user-logged-out
-- or remote-gateway device.
ALTER TABLE tenant_devices ADD COLUMN expiry_disconnected INTEGER NOT NULL DEFAULT 0
  CHECK(expiry_disconnected IN (0, 1));
`,
	},
	{
		version: 20,
		name:    "020_idempotency_content_hash",
		sql: `
-- Instinct #221: an idempotency key is bound to the content it first
-- claimed; same key + different content is a conflict, never a replay
-- of another send. Legacy rows keep '' (unbound, pre-existing kinds).
ALTER TABLE sent_message_idempotency ADD COLUMN content_hash TEXT NOT NULL DEFAULT '';
`,
	},
	{
		version: 21,
		name:    "021_blast_restricted",
		sql: `
-- Restricted Blast (owner decision 2026-12-19): a Lite-owned bulk
-- send engine, gated per plan with hard daily caps and recorded
-- opt-in/opt-out. It deliberately does NOT expose the upstream
-- /send/blasts surface (F-1); sends go through SendService's system
-- path with a per-recipient idempotency key.
--
-- Plan knobs default OFF/0 for every existing and trial plan.
-- WARNING, opposite convention: a blast cap of 0 means FORBIDDEN
-- (no sends at all), never unlimited — unlike the quota columns
-- above where 0 = unlimited. Blast is opt-in per plan, so the safe
-- default must be closed.
ALTER TABLE plans ADD COLUMN blast_enabled INTEGER NOT NULL DEFAULT 0
  CHECK(blast_enabled IN (0, 1));
ALTER TABLE plans ADD COLUMN blast_daily_cap_per_device INTEGER NOT NULL DEFAULT 0
  CHECK(blast_daily_cap_per_device >= 0);
ALTER TABLE plans ADD COLUMN blast_daily_cap_tenant INTEGER NOT NULL DEFAULT 0
  CHECK(blast_daily_cap_tenant >= 0);
ALTER TABLE plans ADD COLUMN blast_max_recipients_per_campaign INTEGER NOT NULL DEFAULT 0
  CHECK(blast_max_recipients_per_campaign >= 0);

CREATE TABLE IF NOT EXISTS blast_campaigns (
  id TEXT PRIMARY KEY,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  -- Device storage id + connection id ('' = embedded), the same
  -- scoped-device identity the rest of Lite keys on.
  device_id TEXT NOT NULL,
  connection_id TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL,
  template TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'draft'
    CHECK(status IN ('draft','running','paused','cancelled','completed','failed')),
  interval_seconds INTEGER NOT NULL DEFAULT 60 CHECK(interval_seconds >= 30),
  scheduled_at INTEGER,
  next_send_at INTEGER,
  created_by INTEGER NOT NULL DEFAULT 0,
  idempotency_key TEXT NOT NULL,
  content_hash TEXT NOT NULL DEFAULT '',
  total_count INTEGER NOT NULL DEFAULT 0,
  excluded_count INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  UNIQUE(tenant_id, idempotency_key)
);
CREATE INDEX IF NOT EXISTS idx_blast_campaigns_tenant
  ON blast_campaigns(tenant_id, created_at);
CREATE INDEX IF NOT EXISTS idx_blast_campaigns_due
  ON blast_campaigns(status, next_send_at);

CREATE TABLE IF NOT EXISTS blast_recipients (
  id TEXT PRIMARY KEY,
  campaign_id TEXT NOT NULL REFERENCES blast_campaigns(id) ON DELETE CASCADE,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  phone TEXT NOT NULL,
  jid TEXT NOT NULL,
  variables_json TEXT NOT NULL DEFAULT '{}',
  opt_in_source TEXT NOT NULL DEFAULT '',
  opt_in_at INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT 'pending'
    CHECK(status IN ('pending','sending','sent','failed',
      'skipped_optout','skipped_blocked','skipped_cap','skipped_cancelled')),
  message_id TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 0,
  claimed_at INTEGER,
  sent_at INTEGER,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  UNIQUE(campaign_id, phone)
);
CREATE INDEX IF NOT EXISTS idx_blast_recipients_campaign
  ON blast_recipients(campaign_id, status, created_at);
CREATE INDEX IF NOT EXISTS idx_blast_recipients_tenant
  ON blast_recipients(tenant_id, campaign_id);

CREATE TABLE IF NOT EXISTS blast_opt_ins (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  phone TEXT NOT NULL,
  source TEXT NOT NULL,
  opted_in_at INTEGER NOT NULL,
  recorded_by INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (tenant_id, phone)
);

CREATE TABLE IF NOT EXISTS blast_opt_outs (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  phone TEXT NOT NULL,
  source TEXT NOT NULL CHECK(source IN ('manual','inbound_keyword')),
  keyword TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  PRIMARY KEY (tenant_id, phone)
);

-- One row per (tenant, device, usage date). reserved_count is
-- incremented atomically BEFORE each send attempt and is never
-- refunded: an attempt consumes the cap even when it fails, so a
-- failing device cannot be retried past the daily ceiling.
CREATE TABLE IF NOT EXISTS blast_daily_usage (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  device_id TEXT NOT NULL,
  usage_date TEXT NOT NULL,
  reserved_count INTEGER NOT NULL DEFAULT 0 CHECK(reserved_count >= 0),
  PRIMARY KEY (tenant_id, device_id, usage_date)
);

CREATE TABLE IF NOT EXISTS blast_audit (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  actor_user_id INTEGER NOT NULL DEFAULT 0,
  action TEXT NOT NULL,
  campaign_id TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL DEFAULT '',
  detail_json TEXT NOT NULL DEFAULT '{}',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_blast_audit_tenant
  ON blast_audit(tenant_id, created_at);
CREATE INDEX IF NOT EXISTS idx_blast_audit_campaign
  ON blast_audit(campaign_id, created_at);

-- Blast permissions go to the system admin role ONLY (not manager,
-- not agent): bulk sending is an admin-grade capability. A tenant
-- admin may delegate them to a custom role explicitly.
INSERT OR IGNORE INTO role_permissions (role_id, permission_key)
SELECT r.id, p.column1 FROM roles r, (VALUES
('blast:read'), ('blast:write'), ('blast:manage')) AS p
WHERE r.slug = 'admin';
`,
	},
	{
		version: 22,
		name:    "022_blast_instinct_blockers",
		sql: `
-- Blast stays OFF by default (plan flags untouched). Instinct
-- external-review blockers, round 2:
-- 1) Blast permission keys are NON-DELEGABLE: only the tenant's
--    system admin role (slug 'admin', is_system=1 — the tenant
--    system administrator, NOT the platform super-admin, who stays
--    blocked from tenant routes per R20) may hold them. Strip any
--    blast key a custom/manager/agent role was granted under 021.
DELETE FROM role_permissions
WHERE permission_key IN ('blast:read', 'blast:write', 'blast:manage')
  AND role_id NOT IN (SELECT id FROM roles WHERE slug = 'admin' AND is_system = 1);
-- Re-assert the system admin holds them (idempotent).
INSERT OR IGNORE INTO role_permissions (role_id, permission_key)
SELECT r.id, p.column1 FROM roles r, (VALUES
('blast:read'), ('blast:write'), ('blast:manage')) AS p
WHERE r.slug = 'admin' AND r.is_system = 1;

-- 2) Recipient claim fencing: every claim carries worker id, a
--    random lease token and a monotonic epoch; the durable send
--    intent/outcome lives on the recipient row itself so it
--    survives idempotency-key purge and late (>24h) recovery.
ALTER TABLE blast_recipients ADD COLUMN claim_worker TEXT NOT NULL DEFAULT '';
ALTER TABLE blast_recipients ADD COLUMN claim_token TEXT NOT NULL DEFAULT '';
ALTER TABLE blast_recipients ADD COLUMN claim_epoch INTEGER NOT NULL DEFAULT 0;
ALTER TABLE blast_recipients ADD COLUMN send_idempotency_key TEXT NOT NULL DEFAULT '';
ALTER TABLE blast_recipients ADD COLUMN send_outcome TEXT NOT NULL DEFAULT '';

-- 3) Opt-in evidence binds to the device it was uploaded for
--    (tenant was already the PK scope). It remains an uploader
--    attestation (source + timestamp), never independent proof.
ALTER TABLE blast_opt_ins ADD COLUMN device_id TEXT NOT NULL DEFAULT '';
ALTER TABLE blast_opt_ins ADD COLUMN connection_id TEXT NOT NULL DEFAULT '';

-- 4) STOP outbox: an inbound stop keyword is recorded here BEFORE
--    the message dedup claim, then finalized into blast_opt_outs.
--    A finalize failure leaves the pending row for the engine tick
--    / redelivery to retry — the opt-out can no longer be lost
--    behind a persisted, deduplicated message.
CREATE TABLE IF NOT EXISTS blast_opt_out_pending (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  phone_key TEXT NOT NULL,
  keyword TEXT NOT NULL DEFAULT '',
  fingerprint TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  PRIMARY KEY (tenant_id, phone_key)
);

-- 5) LID <-> phone links learned from inbound addressing
--    (whatsmeow SenderAlt / sender fields). A STOP that arrives
--    under a @lid chat with no resolvable phone is stored in
--    blast_opt_outs under phone='lid:<digits>'; this link table
--    lets the engine match that opt-out to a phone recipient (and
--    vice versa) whenever a link is known.
CREATE TABLE IF NOT EXISTS blast_lid_links (
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  phone TEXT NOT NULL,
  lid TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (tenant_id, phone, lid)
);
CREATE INDEX IF NOT EXISTS idx_blast_lid_links_lid
  ON blast_lid_links(tenant_id, lid);
`,
	},
	{
		version: 23,
		name:    "023_blast_super_admin_round2",
		sql: `
-- Blast authority moves from the tenant system admin to the PLATFORM
-- super-admin only (Instinct round 2 on #259): no tenant role — not
-- even the system admin role — may hold a blast:* key, and the keys
-- leave the permission catalog entirely (back to Lite's 31). Blast
-- management lives under /api/admin/blast/* behind RequireSuperAdmin
-- with an explicit tenant_id; /api/blast/* refuses everyone.
DELETE FROM role_permissions
WHERE permission_key IN ('blast:read', 'blast:write', 'blast:manage');

-- Opt-out device attribution: an unresolved LID STOP (phone unknown)
-- pauses Blast sends from the device it arrived on until the LID is
-- resolved or an operator reviews it — sending anyway could message
-- exactly the person who said STOP. Rows written before this
-- migration carry '' (unknown device) and pause every device of the
-- tenant (fail closed).
ALTER TABLE blast_opt_outs ADD COLUMN device_id TEXT NOT NULL DEFAULT '';
ALTER TABLE blast_opt_outs ADD COLUMN connection_id TEXT NOT NULL DEFAULT '';
ALTER TABLE blast_opt_out_pending ADD COLUMN device_id TEXT NOT NULL DEFAULT '';
ALTER TABLE blast_opt_out_pending ADD COLUMN connection_id TEXT NOT NULL DEFAULT '';

-- STOP history tombstones: every STOP (manual or inbound keyword) is
-- appended here and NEVER deleted by an opt-out removal. The latest
-- STOP wins over any opt-in attestation that is not strictly newer —
-- even if the blast_opt_outs row was lifted/removed — in preview and
-- in the engine's send decision. fingerprint deduplicates inbound
-- redeliveries ('' for manual entries, which may repeat).
CREATE TABLE IF NOT EXISTS blast_stop_history (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  phone_key TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT '',
  keyword TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL DEFAULT '',
  connection_id TEXT NOT NULL DEFAULT '',
  fingerprint TEXT NOT NULL DEFAULT '',
  stopped_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_blast_stop_history_key
  ON blast_stop_history(tenant_id, phone_key, stopped_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_blast_stop_history_fingerprint
  ON blast_stop_history(tenant_id, fingerprint) WHERE fingerprint != '';
-- Backfill tombstones for opt-outs recorded before this migration so
-- lifting one of those rows later cannot resurrect a pre-STOP opt-in.
INSERT OR IGNORE INTO blast_stop_history
  (tenant_id, phone_key, source, keyword, device_id, connection_id, fingerprint, stopped_at)
SELECT tenant_id, phone, source, keyword, device_id, connection_id, '', created_at
FROM blast_opt_outs;
INSERT OR IGNORE INTO blast_stop_history
  (tenant_id, phone_key, source, keyword, device_id, connection_id, fingerprint, stopped_at)
SELECT tenant_id, phone_key, 'inbound_keyword', keyword, device_id, connection_id,
       fingerprint, created_at
FROM blast_opt_out_pending;
`,
	},
	{
		version: 24,
		name:    "024_blast_round3_preview_stop_timing",
		sql: `
-- Blast round 3 (Instinct on #262). Blast stays gate-locked.
-- 1) Server-side preview proof: POST /preview stores a short-lived
--    record keyed by the SHA-256 of the issued token (the raw token
--    is never stored) bound to tenant + actor + the server-computed
--    draft hash (tenant, device pair, template, csv_text,
--    scheduled_at, interval_seconds). Campaign
--    creation requires a live token whose hash matches the create
--    draft exactly, else 409 PREVIEW_STALE.
CREATE TABLE IF NOT EXISTS blast_previews (
  token_hash TEXT PRIMARY KEY,
  tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  actor_user_id INTEGER NOT NULL,
  draft_hash TEXT NOT NULL,
  device_id TEXT NOT NULL,
  connection_id TEXT NOT NULL DEFAULT '',
  -- The proof binds scheduling too: creation with a different
  -- scheduled_at / interval_seconds than previewed is stale.
  scheduled_at INTEGER,
  interval_seconds INTEGER NOT NULL DEFAULT 60,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_blast_previews_tenant_expiry
  ON blast_previews(tenant_id, expires_at);

-- 2) Auditable opt-in attestation: the CSV row hash and the upload
--    instant join source/opted_in_at/recorded_by/device/tenant, so
--    every recorded consent claim names exactly which row attested
--    it, who uploaded it, and when. (Still an attestation, never
--    independent proof — see service policy.)
ALTER TABLE blast_opt_ins ADD COLUMN csv_row_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE blast_opt_ins ADD COLUMN uploaded_at INTEGER NOT NULL DEFAULT 0;

-- 3) STOP events carry the ORIGINAL message time, not the ingest
--    time: a redelivered old STOP must not outrank a newer opt-in /
--    lift, and a STOP newer than the lift still blocks. Pending rows
--    recorded before this migration backfill stopped_at = created_at
--    (their best known time).
ALTER TABLE blast_opt_out_pending ADD COLUMN stopped_at INTEGER NOT NULL DEFAULT 0;
UPDATE blast_opt_out_pending SET stopped_at = created_at WHERE stopped_at = 0;
`,
	},
	{
		version: 25,
		name:    "025_canonical_address_backfill",
		sql: `
-- Blast round 13 (Instinct on #275). Legacy rows stored in
-- variant address forms are backfilled to canonical form by the
-- Go apply step below (canonical_backfill.go): blast_lid_links,
-- blast_opt_outs/opt_ins/opt_out_pending/stop_history,
-- cached_messages, chat_device_states, deleted_chats,
-- message_reaction_changes, chat_sync_state,
-- user_chat_read_states. Collisions merge (latest STOP /
-- blocked OR / tombstone max); unparseable values stay as
-- stored. Blast stays gate-locked.
SELECT 1;
`,
		apply: backfillCanonicalAddressForms,
	},
	{
		version: 26,
		name:    "026_stop_scope_union_repair",
		sql: `
-- Blast round 14 (Instinct on #277). Migration 025's keyed merge
-- kept only the newest STOP record's device scope, which could
-- narrow an older tenant-wide/other-device STOP. The Go apply
-- step re-runs the canonical backfill (now scope-unioning) and
-- repairs already-merged scopes from the STOP tombstone history
-- (fail-closed widening only). Blast stays gate-locked.
SELECT 1;
`,
		apply: repairStopScopesAndBackfill,
	},
	{
		version: 27,
		name:    "027_link_evidence_provenance",
		sql: `
-- Blast round 14 follow-up 3 (Instinct on #280). One evidence
-- rule from ingest to cache: cached_messages.pair_evidence is
-- the ingest verdict for the row's addressing (1 = proven
-- consistent incoming phone<->LID pair, -1 = rejected
-- conflicting forms, 0 = unknown/no pair; pre-027 rows are
-- unknown provenance and are NOT link evidence until
-- re-proven). blast_lid_links.evidence marks provenance:
-- 'evidenced' rows were written from a proven pair; legacy
-- rows ('' ) are unproven candidates — they still bind
-- suppression fail-closed but never resolve identity or lift
-- an unresolved-LID pause until re-proven. Blast gate-locked.
SELECT 1;
`,
		apply: addLinkEvidenceProvenance,
	},
	{
		version: 28,
		name:    "028_pending_away_claimed_at",
		sql: `
-- Blast round 20 (Instinct on #290). Away-reply fire claims its
-- pending row durably (claimed_at) before any send decision, so
-- a delete failure after the fire can never reschedule/resend
-- the reply on restart. The Go apply step adds the column
-- guarded for partial legacy databases. Blast stays gate-locked.
SELECT 1;
`,
		apply: addPendingAwayClaimedAt,
	},
	{
		version: 29,
		name:    "029_agent_name_attribution",
		sql: `
-- Agent name with the message (owner order 2026-12-21): every
-- manual outgoing message records WHO sent it (agent user id +
-- display-name snapshot at send time + whether the customer-visible
-- signature was applied to the sent text), whatever the tenant's
-- display mode is, so enabling the internal label later works on
-- history and accountability never depends on the display setting.
-- Legacy rows keep 0/''/0 — no invented names. The Go apply step
-- adds the columns guarded for partial legacy databases.
SELECT 1;
`,
		apply: addAgentNameAttribution,
	},
	{
		version: 30,
		name:    "030_chats_create_permission",
		sql: `
-- chats:create (owner order 2026-12-24): starting a conversation
-- with a chat the tenant has never talked to is its own permission,
-- separate from chats:write (replies in existing chats). Backward
-- compatibility: every existing role that can already send
-- (chats:write) — the seeded admin/manager/agent system roles and
-- any custom role — is granted chats:create once, here, so nobody
-- loses a capability they had yesterday. The grant is one-time by
-- construction (this migration runs once and is stamped): removing
-- chats:create from a role afterwards is a deliberate owner/admin
-- decision and is never re-granted on reopen/upgrade. Roles without
-- chats:write gain nothing.
INSERT OR IGNORE INTO role_permissions (role_id, permission_key)
SELECT role_id, 'chats:create' FROM role_permissions
WHERE permission_key = 'chats:write';
`,
	},
	{
		version: 31,
		name:    "031_accounts_privacy_permission",
		sql: `
-- accounts:privacy (owner order 2026-12-25): changing WhatsApp
-- privacy is sensitive and explicit. Only the seeded tenant-admin
-- system role receives it; manager/agent/custom roles that already
-- hold accounts:write do NOT gain it implicitly. An admin may grant
-- it deliberately through a custom role afterwards.
INSERT OR IGNORE INTO role_permissions (role_id, permission_key)
SELECT id, 'accounts:privacy' FROM roles WHERE slug = 'admin';
`,
	},
}

// MigrationBackupHook, when set, runs once before the first pending
// migration transaction (PR15: the pre-migration backup — Lite
// server/db/migrate-multi-gateway.ts makeBackup). It receives the
// database path and the first pending migration's version/name. A
// hook error aborts the open before any migration applies, so a
// failed migration can never run without its backup already on disk.
// Set by cmd/rest.go at boot (jobs.BackupBeforeMigration); nil in
// tests and in any other opener, where migrations run unbacked.
var MigrationBackupHook func(dbPath string, version int, name string) error

// applyMigrations applies, in order and each inside its own transaction,
// every migration whose version is not recorded in schema_migrations.
// It is idempotent: re-opening an up-to-date database applies nothing.
// Before the first pending migration, MigrationBackupHook (when set)
// takes the pre-migration backup; a failed migration still leaves
// that backup file in place, and a failed hook aborts before any
// migration transaction starts.
func applyMigrations(db *sql.DB, dbPath string) error {
	if _, err := db.Exec(`
CREATE TABLE IF NOT EXISTS schema_migrations (
  version INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  applied_at INTEGER NOT NULL
)`); err != nil {
		return fmt.Errorf("lite store: create schema_migrations: %w", err)
	}
	// Collect the pending migrations first: the backup hook runs
	// once per open, before the first of them — not once per
	// migration (a fresh install would otherwise write 13 backups
	// of an empty database).
	var pending []migration
	for _, m := range migrations {
		var exists int
		err := db.QueryRow(
			"SELECT COUNT(*) FROM schema_migrations WHERE version = ?", m.version,
		).Scan(&exists)
		if err != nil {
			return fmt.Errorf("lite store: check migration %d: %w", m.version, err)
		}
		if exists == 0 {
			pending = append(pending, m)
		}
	}
	if len(pending) > 0 && MigrationBackupHook != nil {
		if err := MigrationBackupHook(dbPath, pending[0].version, pending[0].name); err != nil {
			return fmt.Errorf("lite store: pre-migration backup before migration %d (%s): %w",
				pending[0].version, pending[0].name, err)
		}
	}
	for _, m := range pending {
		if m.disableFK {
			// Step 1 of the 12-step rebuild: foreign keys OFF
			// BEFORE the transaction starts — the pragma is a
			// no-op inside a transaction. The store opens with
			// MaxOpenConns(1), so this Exec and the transaction
			// below share the one connection. Restored (and
			// checked) after commit; also restored on every
			// failure path below so a failed rebuild never leaves
			// the connection without FK enforcement.
			if _, err := db.Exec("PRAGMA foreign_keys=OFF"); err != nil {
				return fmt.Errorf("lite store: disable foreign keys for migration %d: %w", m.version, err)
			}
		}
		tx, err := db.Begin()
		if err != nil {
			if m.disableFK {
				_, _ = db.Exec("PRAGMA foreign_keys=ON")
			}
			return fmt.Errorf("lite store: begin migration %d: %w", m.version, err)
		}
		if _, err := tx.Exec(m.sql); err != nil {
			_ = tx.Rollback()
			if m.disableFK {
				_, _ = db.Exec("PRAGMA foreign_keys=ON")
			}
			return fmt.Errorf("lite store: apply migration %d (%s): %w", m.version, m.name, err)
		}
		if m.apply != nil {
			if err := m.apply(tx); err != nil {
				_ = tx.Rollback()
				if m.disableFK {
					_, _ = db.Exec("PRAGMA foreign_keys=ON")
				}
				return fmt.Errorf("lite store: apply migration %d (%s): %w", m.version, m.name, err)
			}
		}
		if _, err := tx.Exec(
			"INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, strftime('%s','now'))",
			m.version, m.name,
		); err != nil {
			_ = tx.Rollback()
			if m.disableFK {
				_, _ = db.Exec("PRAGMA foreign_keys=ON")
			}
			return fmt.Errorf("lite store: record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			if m.disableFK {
				_, _ = db.Exec("PRAGMA foreign_keys=ON")
			}
			return fmt.Errorf("lite store: commit migration %d: %w", m.version, err)
		}
		if m.disableFK {
			if _, err := db.Exec("PRAGMA foreign_keys=ON"); err != nil {
				return fmt.Errorf("lite store: re-enable foreign keys after migration %d: %w", m.version, err)
			}
			// A rebuild must leave no dangling references.
			rows, err := db.Query("PRAGMA foreign_key_check")
			if err != nil {
				return fmt.Errorf("lite store: foreign key check after migration %d: %w", m.version, err)
			}
			violations := 0
			for rows.Next() {
				violations++
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return fmt.Errorf("lite store: foreign key check after migration %d: %w", m.version, err)
			}
			_ = rows.Close()
			if violations > 0 {
				return fmt.Errorf("lite store: migration %d (%s) left %d foreign key violations", m.version, m.name, violations)
			}
		}
	}
	return nil
}

// withImmediateTx runs fn inside a BEGIN IMMEDIATE transaction (Lite's
// withImmediateTransaction): the write lock is taken before the first
// read, so two concurrent claims for the same key cannot both read
// "no row" and both insert. A deferred transaction (withTx) takes no
// lock until its first write — in WAL mode the second writer then
// fails with SQLITE_BUSY_SNAPSHOT ("database is locked") instead of
// waiting. database/sql has no TxOptions for this, so the transaction
// is driven explicitly on one dedicated connection; the DSN's 30s
// busy timeout lets a second BEGIN IMMEDIATE wait for the first
// writer to commit.
func (s *Store) withImmediateTx(ctx context.Context, fn func(*sql.Conn) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	if err := fn(conn); err != nil {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		return err
	}
	return nil
}

// withTx runs fn inside a transaction, committing on success and rolling
// back on error. Used by multi-row service operations (e.g. tenant +
// its admin must appear together or not at all).
func (s *Store) withTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// withTxVerify is withTx with a verify step between fn and
// commit (round 12): verify runs while the transaction is still
// open, so state outside the DB (the STOP file outbox) can veto
// the commit and roll every disposition back.
//
// Round 13 (Instinct on #275): verify-then-commit alone left a
// window — the STOP file could change after verify returned and
// before Commit landed, persisting a stale disposition. The
// optional guard closes it: guard is acquired BEFORE BeginTx
// (so waiting on it never holds the single pool connection —
// a STOP replay holding the outbox mutex while applying to the
// DB can still finish; acquiring it inside the transaction
// would deadlock against that replay) and held across fn,
// verify AND Commit, released only after the commit/rollback
// outcome is durable. A STOP append arriving in the window
// therefore either registers in-flight before verify (verify
// refuses, whole transaction rolls back) or waits on the guard
// until after commit (it linearizes after the decision; the
// pre-send recheck then sees it). No interleaving persists a
// decision whose snapshot was already stale at commit time.
func (s *Store) withTxVerify(ctx context.Context, guard func() (func(), error), verify func() error, fn func(*sql.Tx) error) error {
	if guard != nil {
		release, err := guard()
		if err != nil {
			return err
		}
		defer release()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if verify != nil {
		if err := verify(); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}
