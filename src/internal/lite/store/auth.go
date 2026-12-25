package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Auth repository (PR3): sessions, roles, preferences.
//
// Session semantics mirror Lite (see the auth inventory at the top of
// migrations.go): a raw token is 32 random bytes as hex; the DB stores
// ONLY its SHA-256 hex. Sessions live 7 days; expired rows are deleted
// on sight when resolved.

// ErrInvalidCredentials is returned when a username/password pair does
// not authenticate (unknown user, wrong password, or inactive user —
// deliberately one error so login never reveals which one failed).
var ErrInvalidCredentials = errors.New("lite store: invalid credentials")

// SessionTTL is the Lite session lifetime (7 days, SESSION_TTL_MS).
const SessionTTL = 7 * 24 * time.Hour

// Session is one row of sessions. TenantID is nil ONLY for a
// super-admin session (platform scope); every tenant session carries
// the denormalized tenant_id of its user.
type Session struct {
	TokenHash string
	UserID    int64
	TenantID  *string
	ExpiresAt time.Time
	CreatedAt time.Time
}

// Role is one row of roles (Lite shape). TenantID is nil for a shared
// system role (migration 002 seed) and the creator tenant for a custom
// role (migration 008, PR9).
type Role struct {
	ID          int64
	Slug        string
	Name        string
	Description string
	IsSystem    bool
	IsDefault   bool
	TenantID    *string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// SessionUser is a resolved session: the user it belongs to, the tenant
// it is scoped to (nil + IsSuperAdmin for the platform super-admin),
// the user's display preferences, the effective permission keys, and
// the device allow-list (Lite PublicUser allowed_device_ids /
// allowed_device_pairs, hydrated from user_device_access).
type SessionUser struct {
	User               *User
	TenantID           *string
	IsSuperAdmin       bool
	Theme              string
	Language           string
	RoleSlug           string
	RoleName           string
	Permissions        []string
	AllowedDeviceIDs   []string
	AllowedDevicePairs []string
}

// AllPermissionKeys is Lite's ALL_PERMISSION_KEYS (server/rbac.ts)
// plus chats:create (migration 030, owner order 2026-12-24: starting
// a conversation with a chat the tenant has never talked to is its
// own permission, separate from chats:write replies): the full key
// set the admin system role — and the platform super-admin — hold.
// Blast keys were removed in migration 023 (Blast is platform
// super-admin only, no tenant permission key exists for it). Kept as
// a literal so the seed in migration 002 plus the migration-030
// grant and this list cannot drift silently; a test asserts the
// seeded admin role holds exactly this set.
var AllPermissionKeys = []string{
	"chats:read", "chats:write", "chats:create", "chats:revoke", "chats:revoke_own",
	"chats:view_all", "chats:assign", "chats:close",
	"notes:read", "notes:write", "notes:delete",
	"schedules:read", "schedules:write", "schedules:manage",
	"groups:read", "groups:write", "groups:manage",
	"accounts:read", "accounts:write", "accounts:assign", "accounts:privacy",
	"misc:status.read", "misc:channels.manage", "misc:calls.reject",
	"users:read", "users:write", "users:delete",
	"roles:read", "roles:write", "roles:delete",
	"settings:read", "settings:write",
	"analytics:read",
}

// HashSessionToken hashes a raw session token the way Lite does
// (db/crypto.ts hashSessionToken): SHA-256 hex. Only the hash is ever
// stored or compared.
func HashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// dummyPasswordHash is a precomputed bcrypt hash (DefaultCost, the
// cost every user password is hashed at) of a random throwaway
// password. AuthenticateUser compares against it when there is no
// real hash to check, so unknown/inactive usernames cost the same
// bcrypt work as a wrong password for a real user (audit L-06:
// username timing oracle). The compare result is always discarded.
const dummyPasswordHash = "$2a$10$coCWdzaafD.Rr3oC1wRtCOXalf6oAFGijrlaHgwL3CQivkbTX1P7a"

// bcryptCompare is a seam so tests can assert which hash a login
// attempt was compared against without measuring wall-clock timing.
var bcryptCompare = bcrypt.CompareHashAndPassword

// AuthenticateUser checks a username/password pair with bcrypt (spec
// D6). The lookup is case-insensitive (UNIQUE COLLATE NOCASE) and the
// tenant comes from the returned row — login resolves the user before
// any tenant is known (coordinator ruling, PR2 fix round 1). Every
// failure path runs exactly one bcrypt compare (real or dummy hash)
// so response timing does not reveal whether the username exists or
// is active (audit L-06).
func (s *Store) AuthenticateUser(ctx context.Context, username, password string) (*User, error) {
	user, err := s.GetUserByUsername(ctx, username)
	if err != nil || !user.IsActive {
		_ = bcryptCompare([]byte(dummyPasswordHash), []byte(password))
		return nil, ErrInvalidCredentials
	}
	if err := bcryptCompare([]byte(user.PasswordHash), []byte(password)); err != nil {
		return nil, ErrInvalidCredentials
	}
	return user, nil
}

// CreateSession creates a session for a user and returns the RAW token
// (the only time it exists in clear). Expired sessions are pruned first
// (Lite createSession). The tenant is denormalized from the user row:
// NULL for the super-admin, the user's tenant otherwise.
func (s *Store) CreateSession(ctx context.Context, userID int64) (string, error) {
	user, err := s.GetUserByID(ctx, userID)
	if err != nil {
		return "", err
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("lite store: create session: %w", err)
	}
	token := hex.EncodeToString(raw[:])
	now := time.Now().UTC()
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM sessions WHERE expires_at <= ?", unix(now)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO sessions (token_hash, user_id, tenant_id, expires_at, created_at)
VALUES (?, ?, ?, ?, ?)`,
			HashSessionToken(token), user.ID, nullableString(user.TenantID),
			unix(now.Add(SessionTTL)), unix(now))
		return err
	})
	if err != nil {
		return "", fmt.Errorf("lite store: create session: %w", err)
	}
	return token, nil
}

// GetSessionUser resolves a raw session token to its user (Lite
// getSessionUser): the token hash must match a live, unexpired session
// of an active user. An expired session row is deleted and the token
// resolves as ErrNotFound. Permissions resolve from the user's role:
// the admin role and the super-admin hold every key; other roles hold
// their role_permissions rows.
func (s *Store) GetSessionUser(ctx context.Context, rawToken string) (*SessionUser, error) {
	if rawToken == "" {
		return nil, ErrNotFound
	}
	tokenHash := HashSessionToken(rawToken)
	var (
		userID    int64
		tenantID  sql.NullString
		expiresAt int64
	)
	err := s.db.QueryRowContext(ctx, `
SELECT user_id, tenant_id, expires_at FROM sessions WHERE token_hash = ?`,
		tokenHash).Scan(&userID, &tenantID, &expiresAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if time.Now().After(fromUnix(expiresAt)) {
		// Expired: delete on sight (Lite getSessionUser) and refuse.
		_, _ = s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
		return nil, ErrNotFound
	}
	user, err := s.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !user.IsActive {
		// A deactivated user's sessions die with the account (Lite:
		// getSessionUser refuses is_active != 1 and deletes the row).
		_, _ = s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
		return nil, ErrNotFound
	}
	return s.SessionUserForUser(ctx, user)
}

// SessionUserForUser builds the resolved session view for a user row
// (role, permissions, preferences, tenant scope) without needing a
// session token. GetSessionUser delegates here after the token checks;
// UpdatePreferences uses it to refresh the user after a change.
func (s *Store) SessionUserForUser(ctx context.Context, user *User) (*SessionUser, error) {
	su := &SessionUser{User: user, Theme: "system", Language: "ar"}
	if user.TenantID != nil {
		su.TenantID = user.TenantID
	}
	var err error
	if user.Role == "super_admin" {
		su.IsSuperAdmin = true
		su.RoleSlug = "super_admin"
		su.RoleName = "مسؤول المنصة"
		su.Permissions = append([]string(nil), AllPermissionKeys...)
	} else {
		su.RoleSlug, su.RoleName, su.Permissions, err = s.resolveRole(ctx, user)
		if err != nil {
			return nil, err
		}
	}
	// Fail closed (F-5): an empty grant means unrestricted, so a
	// grant read error must never degrade to an empty allow-list.
	// Propagate it — every caller (session validation, WS resolver,
	// user listing, assignment/schedule checks) refuses on error
	// rather than treating the user as unrestricted.
	ids, pairs, err := s.GetUserDeviceAccess(ctx, user.ID)
	if err != nil {
		return nil, fmt.Errorf("lite store: load device grant: %w", err)
	}
	su.AllowedDeviceIDs, su.AllowedDevicePairs = ids, pairs
	if theme, lang, err := s.GetUserPreferences(ctx, user.ID); err == nil {
		su.Theme, su.Language = theme, lang
	}
	return su, nil
}

// resolveRole returns the effective role slug, display name, and
// permission keys for a tenant user. R21 (PR9): the role's
// role_permissions rows are the source of truth — there is no
// hardcoded role-name shortcut, not even for the admin slug (the
// seeded admin role holds all 32 keys in the DB (migration 030), so reading them
// gives the same set Lite's isAdminSubject shortcut gave, without
// the name check). The legacy fallback (no role_id) resolves through
// the legacy role column's system role row the same way.
func (s *Store) resolveRole(ctx context.Context, user *User) (slug, name string, perms []string, err error) {
	if user.RoleID != nil {
		role, err := s.GetRoleByID(ctx, *user.RoleID)
		if err != nil {
			return "", "", nil, err
		}
		perms, err := s.GetRolePermissions(ctx, role.ID)
		return role.Slug, role.Name, perms, err
	}
	slug = user.Role
	if slug != "admin" {
		slug = "agent"
	}
	role, err := s.GetRoleBySlug(ctx, slug)
	if err != nil {
		return "", "", nil, err
	}
	perms, err = s.GetRolePermissions(ctx, role.ID)
	return role.Slug, role.Name, perms, err
}

// DeleteSession revokes one session by its raw token (logout).
func (s *Store) DeleteSession(ctx context.Context, rawToken string) error {
	if rawToken == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		"DELETE FROM sessions WHERE token_hash = ?", HashSessionToken(rawToken))
	return err
}

// DeleteAllSessionsForUser revokes every session of a user, except the
// one whose hash is passed as keepTokenHash ("" revokes all). Returns
// how many rows were deleted. The delete is scoped to the user, so one
// tenant's logout-everywhere can never touch another tenant's sessions
// (spec D16/R-T4).
func (s *Store) DeleteAllSessionsForUser(ctx context.Context, userID int64, keepTokenHash string) (int64, error) {
	return deleteAllSessions(ctx, s.db, userID, keepTokenHash)
}

// deleteAllSessions is DeleteAllSessionsForUser over any executor, so
// the atomic user update (UpdateUserAtomic) revokes sessions inside
// the same transaction as the user row and grant writes (F-5).
func deleteAllSessions(ctx context.Context, db execer, userID int64, keepTokenHash string) (int64, error) {
	var res sql.Result
	var err error
	if keepTokenHash == "" {
		res, err = db.ExecContext(ctx,
			"DELETE FROM sessions WHERE user_id = ?", userID)
	} else {
		res, err = db.ExecContext(ctx,
			"DELETE FROM sessions WHERE user_id = ? AND token_hash != ?", userID, keepTokenHash)
	}
	if err != nil {
		return 0, fmt.Errorf("lite store: revoke sessions: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}

// HasActiveSession reports whether a session hash is live for a user
// (Lite hasActiveSession — used by the WS ticket check in PR6).
func (s *Store) HasActiveSession(ctx context.Context, tokenHash string, userID int64) bool {
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM sessions
WHERE token_hash = ? AND user_id = ? AND expires_at > ?`,
		tokenHash, userID, time.Now().Unix()).Scan(&n)
	return err == nil && n > 0
}

// GetUserPreferences reads a user's theme/language (defaults
// system/ar, Lite user_preferences). Missing rows read as defaults.
func (s *Store) GetUserPreferences(ctx context.Context, userID int64) (theme, language string, err error) {
	theme, language = "system", "ar"
	err = s.db.QueryRowContext(ctx,
		"SELECT theme, language FROM user_preferences WHERE user_id = ?", userID).
		Scan(&theme, &language)
	if errors.Is(err, sql.ErrNoRows) {
		return "system", "ar", nil
	}
	return theme, language, err
}

// SetUserPreferences upserts a user's theme/language. Empty values keep
// the stored (or default) value; the caller validates the values.
func (s *Store) SetUserPreferences(ctx context.Context, userID int64, theme, language string) error {
	curTheme, curLang, err := s.GetUserPreferences(ctx, userID)
	if err != nil {
		return err
	}
	if theme != "" {
		curTheme = theme
	}
	if language != "" {
		curLang = language
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO user_preferences (user_id, theme, language, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(user_id) DO UPDATE SET theme = excluded.theme, language = excluded.language, updated_at = excluded.updated_at`,
		userID, curTheme, curLang, time.Now().Unix())
	return err
}

// GetRoleBySlug returns one role by slug (case-insensitive).
func (s *Store) GetRoleBySlug(ctx context.Context, slug string) (*Role, error) {
	return scanRole(s.db.QueryRowContext(ctx, `
SELECT id, slug, name, description, is_system, is_default, created_at, updated_at, tenant_id
FROM roles WHERE slug = ? COLLATE NOCASE`, slug))
}

// GetRoleByID returns one role by ID.
func (s *Store) GetRoleByID(ctx context.Context, id int64) (*Role, error) {
	return scanRole(s.db.QueryRowContext(ctx, `
SELECT id, slug, name, description, is_system, is_default, created_at, updated_at, tenant_id
FROM roles WHERE id = ?`, id))
}

func scanRole(row rowScanner) (*Role, error) {
	var r Role
	var created, updated int64
	var isSystem, isDefault int
	var tenantID sql.NullString
	if err := row.Scan(&r.ID, &r.Slug, &r.Name, &r.Description,
		&isSystem, &isDefault, &created, &updated, &tenantID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.IsSystem = isSystem != 0
	r.IsDefault = isDefault != 0
	if tenantID.Valid {
		r.TenantID = &tenantID.String
	}
	r.CreatedAt = fromUnix(created)
	r.UpdatedAt = fromUnix(updated)
	return &r, nil
}

// GetRolePermissions returns a role's permission keys in Lite's
// ALL_PERMISSION_KEYS order (deterministic wire shape).
func (s *Store) GetRolePermissions(ctx context.Context, roleID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT permission_key FROM role_permissions WHERE role_id = ?", roleID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	have := make(map[string]bool)
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		have[key] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(have))
	for _, key := range AllPermissionKeys {
		if have[key] {
			out = append(out, key)
		}
	}
	return out, nil
}

// ExecForTest runs an arbitrary statement against the store. Test
// support only (e.g. forcing a session into the past); production code
// must not use it (grep-verified: callers are _test.go only). It stays
// in the production package because handler/service/jobs tests import
// it across packages — a _test.go helper in store would not be
// importable there, and exposing the raw DB handle instead would be
// a wider surface than this one method (F-21, reviewed 2026-12-14).
func (s *Store) ExecForTest(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, query, args...)
}
