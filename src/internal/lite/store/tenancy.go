package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrSuperAdminExists is returned when a platform super-admin already
// exists and another bootstrap is attempted.
var ErrSuperAdminExists = errors.New("lite store: a super-admin already exists")

// ErrUsernameTaken is returned when a username is already used (Lite:
// USERNAME_TAKEN; usernames are globally unique, COLLATE NOCASE).
var ErrUsernameTaken = errors.New("lite store: username already taken")

// ErrDeviceIDTaken is returned when a device id is already mapped to a
// tenant (Lite: DEVICE_ID_TAKEN; device ids are a global namespace).
// The message names no owner: same-tenant and cross-tenant collisions
// are indistinguishable to the caller.
var ErrDeviceIDTaken = errors.New("lite store: device id already taken")

// ErrPlanNameTaken is returned when a plan name is already used
// (plans.name is UNIQUE COLLATE NOCASE; → 409 PLAN_NAME_TAKEN).
var ErrPlanNameTaken = errors.New("lite store: plan name already taken")

// ErrPlanInUse is returned when a plan still assigned to tenants is
// deleted (→ 409 PLAN_IN_USE). Unassigning tenants silently would
// leave them planless and every quota check failing.
var ErrPlanInUse = errors.New("lite store: plan is assigned to tenants")

// isUniqueViolation reports whether err is a SQLite UNIQUE constraint
// failure.
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// Plan is one row of plans: the four super-admin knobs (spec D14/R-T2) —
// max WhatsApp devices/accounts, max Lite users, storage quota in bytes,
// and the plan duration in days (informational; expiry itself lives on
// the tenant as expires_at).
type Plan struct {
	ID                string
	Name              string
	MaxDevices        int
	MaxUsers          int
	StorageQuotaBytes int64
	// DiskQuotaBytes caps inbound downloaded media on disk (PR23,
	// spec D22); 0 = unlimited. StorageQuotaBytes above keeps its
	// outbound-sent-media meaning — the two are never merged.
	DiskQuotaBytes int64
	DurationDays   int
	// Blast knobs (migration 021, restricted Blast): bulk sending is
	// OFF unless BlastEnabled is set AND every cap is positive.
	// WARNING, opposite convention: a blast cap of 0 means FORBIDDEN
	// (no sends), never unlimited — unlike MaxDevices/quotas above
	// where 0 = unlimited. Defaults keep every existing/trial plan
	// closed.
	BlastEnabled                  bool
	BlastDailyCapPerDevice        int
	BlastDailyCapTenant           int
	BlastMaxRecipientsPerCampaign int
	// Landing display fields (migration 016, spec D-L3). Name above
	// stays the internal/admin name; the landing page shows NameAR or
	// NameEN (whichever is filled) + FeaturesAR/FeaturesEN.
	NameAR     string
	NameEN     string
	FeaturesAR string
	FeaturesEN string
	// PriceAmount is INTEGER MINOR units (halalas/cents: 14900 =
	// 149.00) — money never floats. PriceCurrency is a short display
	// code (SAR/EGP/USD); PricePeriod is '' (unset) | month | year |
	// once. Display only: no payment collection (spec D-L7).
	PriceAmount      int64
	PriceCurrency    string
	PricePeriod      string
	VisibleOnLanding bool
	SortOrder        int
	// IsTrial marks a per-signup trial snapshot plan (spec D-L8, see
	// CreateTrialPlanSnapshot) or a plan the super-admin flagged.
	IsTrial   bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Tenant is one row of tenants: a customer organisation with a plan and
// an optional expiry. ExpiresAt nil means "never expires".
type Tenant struct {
	ID        string
	Name      string
	PlanID    string
	ExpiresAt *time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// User is one row of users (Lite shape: INTEGER id, bcrypt password_hash).
// TenantID is nil ONLY for the platform super-admin (role super_admin);
// every other user belongs to exactly one tenant. RoleID points at the
// roles row (migration 002, Lite's role_id column); it is NULL for the
// super-admin, which is not a Lite role.
type User struct {
	ID           int64
	TenantID     *string
	Username     string
	DisplayName  string
	Role         string // admin | agent | super_admin
	RoleID       *int64
	PasswordHash string
	IsActive     bool
	// Email/EmailVerified are legacy (migration 017): signup stopped
	// collecting an email in F-12 (stored unverified, never used —
	// no mail sender), so new users always have ""/false. The
	// columns stay so pre-F-12 rows keep their data; nothing reads
	// these fields for auth or recovery.
	Email         string
	EmailVerified bool
	CreatedAt     time.Time
}

// DeviceMapping is one row of tenant_devices: a GOWA device storage ID
// (client.Store.ID.ToNonAD().String(), spec D7/D19) mapped to its tenant.
type DeviceMapping struct {
	DeviceID  string
	TenantID  string
	Alias     string
	CreatedAt time.Time
}

func newID(prefix string) string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("lite store: random id: %v", err))
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}

func unix(t time.Time) int64 { return t.Unix() }

func fromUnix(sec int64) time.Time { return time.Unix(sec, 0).UTC() }

func fromUnixPtr(sec sql.NullInt64) *time.Time {
	if !sec.Valid {
		return nil
	}
	t := fromUnix(sec.Int64)
	return &t
}

func toUnixPtr(t *time.Time) sql.NullInt64 {
	if t == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: t.Unix(), Valid: true}
}

func toNullString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

type rowScanner interface {
	Scan(dest ...any) error
}

// planColumns is the one SELECT column list for plans, in scanPlan
// order — every plan read uses it so a new column lands in one place.
const planColumns = `id, name, max_devices, max_users, storage_quota_bytes,
  disk_quota_bytes, duration_days, name_ar, name_en, features_ar, features_en,
  price_amount, price_currency, price_period, visible_on_landing, sort_order,
  is_trial, blast_enabled, blast_daily_cap_per_device, blast_daily_cap_tenant,
  blast_max_recipients_per_campaign, created_at, updated_at`

func scanPlan(row rowScanner) (*Plan, error) {
	var p Plan
	var visible, isTrial, blastEnabled int
	var created, updated int64
	if err := row.Scan(&p.ID, &p.Name, &p.MaxDevices, &p.MaxUsers,
		&p.StorageQuotaBytes, &p.DiskQuotaBytes, &p.DurationDays,
		&p.NameAR, &p.NameEN, &p.FeaturesAR, &p.FeaturesEN,
		&p.PriceAmount, &p.PriceCurrency, &p.PricePeriod,
		&visible, &p.SortOrder, &isTrial, &blastEnabled,
		&p.BlastDailyCapPerDevice, &p.BlastDailyCapTenant,
		&p.BlastMaxRecipientsPerCampaign, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	p.VisibleOnLanding = visible != 0
	p.IsTrial = isTrial != 0
	p.BlastEnabled = blastEnabled != 0
	p.CreatedAt = fromUnix(created)
	p.UpdatedAt = fromUnix(updated)
	return &p, nil
}

func scanTenant(row rowScanner) (*Tenant, error) {
	var t Tenant
	var planID sql.NullString
	var expires sql.NullInt64
	var created, updated int64
	if err := row.Scan(&t.ID, &t.Name, &planID, &expires, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	t.PlanID = planID.String
	t.ExpiresAt = fromUnixPtr(expires)
	t.CreatedAt = fromUnix(created)
	t.UpdatedAt = fromUnix(updated)
	return &t, nil
}

// userColumns is the one SELECT column list for users, in scanUser
// order — every user read uses it so a new column lands in one place.
const userColumns = `id, tenant_id, username, display_name, role, role_id,
  password_hash, is_active, email, email_verified, created_at`

func scanUser(row rowScanner) (*User, error) {
	var u User
	var tenantID sql.NullString
	var roleID sql.NullInt64
	var email sql.NullString
	var created int64
	var active, emailVerified int
	if err := row.Scan(&u.ID, &tenantID, &u.Username, &u.DisplayName,
		&u.Role, &roleID, &u.PasswordHash, &active, &email, &emailVerified,
		&created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if tenantID.Valid {
		u.TenantID = &tenantID.String
	}
	if roleID.Valid {
		u.RoleID = &roleID.Int64
	}
	u.IsActive = active != 0
	u.Email = email.String
	u.EmailVerified = emailVerified != 0
	u.CreatedAt = fromUnix(created)
	return &u, nil
}

// --- Plans ---

// CreatePlan inserts a plan, generating its ID and timestamps when empty.
func (s *Store) CreatePlan(ctx context.Context, p *Plan) (*Plan, error) {
	if err := insertPlan(ctx, s.db, p); err != nil {
		return nil, err
	}
	return p, nil
}

// insertPlan inserts one plan row on ex (DB or transaction),
// generating its ID and timestamps when empty.
func insertPlan(ctx context.Context, ex execer, p *Plan) error {
	if p.ID == "" {
		p.ID = newID("plan")
	}
	now := time.Now().UTC()
	p.CreatedAt = now
	p.UpdatedAt = now
	_, err := ex.ExecContext(ctx, `
INSERT INTO plans (id, name, max_devices, max_users, storage_quota_bytes, disk_quota_bytes, duration_days,
  name_ar, name_en, features_ar, features_en, price_amount, price_currency, price_period,
  visible_on_landing, sort_order, is_trial, blast_enabled, blast_daily_cap_per_device,
  blast_daily_cap_tenant, blast_max_recipients_per_campaign, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.MaxDevices, p.MaxUsers, p.StorageQuotaBytes, p.DiskQuotaBytes, p.DurationDays,
		p.NameAR, p.NameEN, p.FeaturesAR, p.FeaturesEN, p.PriceAmount, p.PriceCurrency, p.PricePeriod,
		boolInt(p.VisibleOnLanding), p.SortOrder, boolInt(p.IsTrial), boolInt(p.BlastEnabled),
		p.BlastDailyCapPerDevice, p.BlastDailyCapTenant, p.BlastMaxRecipientsPerCampaign,
		unix(p.CreatedAt), unix(p.UpdatedAt))
	if err != nil {
		if isUniqueViolation(err) {
			return ErrPlanNameTaken
		}
		return fmt.Errorf("lite store: create plan: %w", err)
	}
	return nil
}

// GetPlan returns one plan by ID, or ErrNotFound.
func (s *Store) GetPlan(ctx context.Context, id string) (*Plan, error) {
	return scanPlan(s.db.QueryRowContext(ctx,
		"SELECT "+planColumns+" FROM plans WHERE id = ?", id))
}

// ListPlans returns all plans ordered by name.
func (s *Store) ListPlans(ctx context.Context) ([]*Plan, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+planColumns+" FROM plans ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*Plan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListLandingPlans returns the plans the public landing page may
// show (landing PR2, spec D-L5): visible_on_landing only, ordered by
// sort_order (name breaks ties). Trial snapshot rows (is_trial) are
// ALWAYS excluded, even if visible_on_landing was flipped on one —
// a snapshot is one tenant's frozen trial terms, not a public offer,
// and listing it would leak that a trial tenant exists on those
// terms. No tenant data is read here at all.
func (s *Store) ListLandingPlans(ctx context.Context) ([]*Plan, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+planColumns+` FROM plans
WHERE visible_on_landing = 1 AND is_trial = 0
ORDER BY sort_order, name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*Plan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpdatePlan rewrites a plan's limits (matched by ID).
func (s *Store) UpdatePlan(ctx context.Context, p *Plan) error {
	p.UpdatedAt = time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
UPDATE plans SET name = ?, max_devices = ?, max_users = ?, storage_quota_bytes = ?,
  disk_quota_bytes = ?, duration_days = ?, name_ar = ?, name_en = ?,
  features_ar = ?, features_en = ?, price_amount = ?, price_currency = ?,
  price_period = ?, visible_on_landing = ?, sort_order = ?, is_trial = ?,
  blast_enabled = ?, blast_daily_cap_per_device = ?, blast_daily_cap_tenant = ?,
  blast_max_recipients_per_campaign = ?, updated_at = ? WHERE id = ?`,
		p.Name, p.MaxDevices, p.MaxUsers, p.StorageQuotaBytes, p.DiskQuotaBytes, p.DurationDays,
		p.NameAR, p.NameEN, p.FeaturesAR, p.FeaturesEN, p.PriceAmount, p.PriceCurrency, p.PricePeriod,
		boolInt(p.VisibleOnLanding), p.SortOrder, boolInt(p.IsTrial), boolInt(p.BlastEnabled),
		p.BlastDailyCapPerDevice, p.BlastDailyCapTenant, p.BlastMaxRecipientsPerCampaign,
		unix(p.UpdatedAt), p.ID)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrPlanNameTaken
		}
		return fmt.Errorf("lite store: update plan: %w", err)
	}
	return expectOneRow(res, "plan")
}

// DeletePlan removes a plan. It refuses while any tenant still references
// the plan — unassigning tenants silently would leave them planless and
// every quota check failing.
func (s *Store) DeletePlan(ctx context.Context, id string) error {
	var n int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM tenants WHERE plan_id = ?", id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: plan %s still assigned to %d tenant(s)", ErrPlanInUse, id, n)
	}
	res, err := s.db.ExecContext(ctx, "DELETE FROM plans WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("lite store: delete plan: %w", err)
	}
	return expectOneRow(res, "plan")
}

// --- Tenants ---

// CreateTenant inserts a tenant, generating its ID and timestamps when
// empty. An empty PlanID stores NULL (no plan assigned yet).
func (s *Store) CreateTenant(ctx context.Context, t *Tenant) (*Tenant, error) {
	if t.ID == "" {
		t.ID = newID("tnt")
	}
	now := time.Now().UTC()
	t.CreatedAt = now
	t.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
INSERT INTO tenants (id, name, plan_id, expires_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name, toNullString(t.PlanID), toUnixPtr(t.ExpiresAt),
		unix(t.CreatedAt), unix(t.UpdatedAt))
	if err != nil {
		return nil, fmt.Errorf("lite store: create tenant: %w", err)
	}
	return t, nil
}

// CreateTenantWithAdmin inserts a tenant and its first admin in one
// transaction: the two rows appear together or not at all.
func (s *Store) CreateTenantWithAdmin(ctx context.Context, t *Tenant, admin *User) (*Tenant, *User, error) {
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		return insertTenantWithAdminTx(ctx, tx, t, admin)
	})
	if err != nil {
		return nil, nil, err
	}
	return t, admin, nil
}

// insertTenantWithAdminTx inserts the tenant and its first admin on
// tx. The admin's TenantID is forced to the new tenant (never nil,
// so this path can never mint a super-admin — the DB CHECK backs
// that), and a duplicate username fails the whole transaction, so
// no partial tenant (or, in signup, snapshot plan) is left behind.
// F-12: email is no longer collected at signup (it was stored
// unverified and never used), so new admins store NULL; the
// migration-017 columns stay for rows created before the removal.
func insertTenantWithAdminTx(ctx context.Context, tx *sql.Tx, t *Tenant, admin *User) error {
	if t.ID == "" {
		t.ID = newID("tnt")
	}
	now := time.Now().UTC()
	t.CreatedAt = now
	t.UpdatedAt = now
	if _, err := tx.ExecContext(ctx, `
INSERT INTO tenants (id, name, plan_id, expires_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name, toNullString(t.PlanID), toUnixPtr(t.ExpiresAt),
		unix(t.CreatedAt), unix(t.UpdatedAt)); err != nil {
		return fmt.Errorf("lite store: create tenant: %w", err)
	}
	admin.TenantID = &t.ID
	admin.CreatedAt = now
	res, err := tx.ExecContext(ctx, `
INSERT INTO users (tenant_id, username, display_name, role, role_id, password_hash, is_active, created_at)
VALUES (?, ?, ?, ?, (SELECT id FROM roles WHERE slug = ?), ?, ?, ?)`,
		admin.TenantID, admin.Username, admin.DisplayName, admin.Role, admin.Role,
		admin.PasswordHash, boolInt(admin.IsActive), unix(now))
	if err != nil {
		if isUniqueViolation(err) {
			return ErrUsernameTaken
		}
		return fmt.Errorf("lite store: create tenant admin: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	admin.ID = id
	var roleID int64
	if err := tx.QueryRowContext(ctx,
		"SELECT id FROM roles WHERE slug = ?", admin.Role).Scan(&roleID); err == nil {
		admin.RoleID = &roleID
	}
	return nil
}

// GetTenant returns one tenant by ID, or ErrNotFound.
func (s *Store) GetTenant(ctx context.Context, id string) (*Tenant, error) {
	return scanTenant(s.db.QueryRowContext(ctx, `
SELECT id, name, plan_id, expires_at, created_at, updated_at
FROM tenants WHERE id = ?`, id))
}

// ListTenants returns all tenants ordered by creation time.
func (s *Store) ListTenants(ctx context.Context) ([]*Tenant, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, plan_id, expires_at, created_at, updated_at
FROM tenants ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*Tenant
	for rows.Next() {
		t, err := scanTenant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// UpdateTenant rewrites a tenant's name/plan/expiry (matched by ID).
func (s *Store) UpdateTenant(ctx context.Context, t *Tenant) error {
	t.UpdatedAt = time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
UPDATE tenants SET name = ?, plan_id = ?, expires_at = ?, updated_at = ? WHERE id = ?`,
		t.Name, toNullString(t.PlanID), toUnixPtr(t.ExpiresAt), unix(t.UpdatedAt), t.ID)
	if err != nil {
		return fmt.Errorf("lite store: update tenant: %w", err)
	}
	return expectOneRow(res, "tenant")
}

// DeleteTenant removes a tenant; its users, device mappings and storage
// usage go with it via ON DELETE CASCADE. (Data-retention on expiry is a
// different rule — expiry blocks access, it never deletes; see service.)
func (s *Store) DeleteTenant(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM tenants WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("lite store: delete tenant: %w", err)
	}
	return expectOneRow(res, "tenant")
}

// --- Users (tenant-scoped repository helpers, spec D16) ---

// CreateUser inserts a user. The password_hash must already be set by the
// caller (service hashes with bcrypt). A nil TenantID is rejected for any
// role other than super_admin — the DB CHECK enforces the same rule, this
// check just fails with a clearer error first. An explicit RoleID (PR9:
// assigning a custom role) is used as-is; otherwise role_id resolves
// from the legacy role column's system role (admin/agent).
//
// CreateUser does NOT charge the max_users quota: tenant user
// creation goes through CreateUserWithDeviceAccess (quota decided
// inside its transaction). This path is for seeds and identity rows
// the quota does not govern.
func (s *Store) CreateUser(ctx context.Context, u *User) (*User, error) {
	var created *User
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var err error
		created, err = insertUserTx(ctx, tx, u)
		return err
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// CreateUserWithDeviceAccess inserts a tenant user and its device
// grant in ONE transaction (F-5): if the grant write fails, no user
// row survives — a half-created user with an empty (unrestricted)
// grant must never exist. pairs is the complete allow-list (nil or
// empty = unrestricted, as everywhere else).
//
// The max_users quota is re-checked inside the same BEGIN IMMEDIATE
// transaction, before the insert: the service's pre-check (before
// the bcrypt hash, so a full tenant fails fast) is advisory only —
// concurrent creates each pass it, and this in-transaction decision
// is the one that admits exactly the creates that fit. The password
// hash arrives precomputed, so no transaction is ever held across
// bcrypt. A tenant with no plan is ErrNoPlan; over quota is
// *QuotaExceededError.
func (s *Store) CreateUserWithDeviceAccess(ctx context.Context, u *User, pairs []DeviceAccessPair) (*User, error) {
	if u.TenantID == nil {
		return nil, fmt.Errorf("lite store: user %q needs a tenant_id to hold a device grant", u.Username)
	}
	var created *User
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if err := checkUserQuotaTx(ctx, tx, *u.TenantID); err != nil {
			return err
		}
		var err error
		created, err = insertUserTx(ctx, tx, u)
		if err != nil {
			return err
		}
		return setUserDeviceAccessTx(ctx, tx, *u.TenantID, created.ID, pairs)
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func insertUserTx(ctx context.Context, tx querier, u *User) (*User, error) {
	if u.TenantID == nil && u.Role != "super_admin" {
		return nil, fmt.Errorf("lite store: user %q needs a tenant_id (only super_admin may have none)", u.Username)
	}
	u.CreatedAt = time.Now().UTC()
	var res sql.Result
	var err error
	if u.RoleID != nil {
		res, err = tx.ExecContext(ctx, `
INSERT INTO users (tenant_id, username, display_name, role, role_id, password_hash, is_active, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			nullableString(u.TenantID), u.Username, u.DisplayName, u.Role, *u.RoleID,
			u.PasswordHash, boolInt(u.IsActive), unix(u.CreatedAt))
	} else {
		res, err = tx.ExecContext(ctx, `
INSERT INTO users (tenant_id, username, display_name, role, role_id, password_hash, is_active, created_at)
VALUES (?, ?, ?, ?, (SELECT id FROM roles WHERE slug = ?), ?, ?, ?)`,
			nullableString(u.TenantID), u.Username, u.DisplayName, u.Role, u.Role,
			u.PasswordHash, boolInt(u.IsActive), unix(u.CreatedAt))
	}
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrUsernameTaken
		}
		return nil, fmt.Errorf("lite store: create user: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	u.ID = id
	if u.RoleID == nil && u.Role != "super_admin" {
		var roleID int64
		if err := tx.QueryRowContext(ctx,
			"SELECT id FROM roles WHERE slug = ?", u.Role).Scan(&roleID); err != nil {
			return nil, fmt.Errorf("lite store: resolve role for new user: %w", err)
		}
		u.RoleID = &roleID
	}
	return u, nil
}

// UpdateUser applies a full-row update to a tenant-scoped user (the
// service resolves "keep current" for unset fields before calling).
// Unknown id or another tenant's user → ErrNotFound. Sessions are NOT
// revoked here — the service revokes them when the password, role, or
// device access changed or the user was deactivated (Lite Task 1.1/S4);
// the user-edit path goes through UpdateUserAtomic so the row, the
// grant, and the revocation commit together (F-5) and the last-admin
// guard decides inside the transaction. UpdateUser has no such
// guard: never use it for user management.
func (s *Store) UpdateUser(ctx context.Context, tenantID string, id int64, u *User) (*User, error) {
	var updated *User
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var err error
		updated, err = updateUserTx(ctx, tx, tenantID, id, u)
		return err
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// UserUpdateAtomic bundles one user edit: the full-row user update,
// an optional device-grant replacement, and an optional revocation
// of every session of the user. UpdateUserAtomic applies all of it
// in a single transaction (F-5).
type UserUpdateAtomic struct {
	User           *User
	Pairs          []DeviceAccessPair // complete new allow-list, when ReplaceGrants
	ReplaceGrants  bool
	RevokeSessions bool
}

// UpdateUserAtomic applies a user edit atomically (F-5): user row +
// grant replacement + session revocation commit together or not at
// all. A failure at any step — including the revocation — rolls the
// whole edit back, so e.g. a password change can never land while
// the old sessions stay live, and a grant change can never land
// without its revocation (or vice versa).
//
// The last-admin guard runs inside the same BEGIN IMMEDIATE
// transaction, against the row as re-read under the write lock:
// demoting or deactivating the tenant's last active admin is
// ErrLastAdminProtected, and two concurrent removals of the last
// two admins admit exactly one (the service's pre-check is advisory
// fast-fail only).
func (s *Store) UpdateUserAtomic(ctx context.Context, tenantID string, id int64, upd UserUpdateAtomic) (*User, error) {
	var updated *User
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		current, err := scanUser(tx.QueryRowContext(ctx,
			"SELECT "+userColumns+" FROM users WHERE id = ? AND tenant_id = ?", id, tenantID))
		if err != nil {
			return err
		}
		if err := guardLastAdminTx(ctx, tx, tenantID, current, upd.User); err != nil {
			return err
		}
		updated, err = updateUserTx(ctx, tx, tenantID, id, upd.User)
		if err != nil {
			return err
		}
		if upd.ReplaceGrants {
			if err := setUserDeviceAccessTx(ctx, tx, tenantID, id, upd.Pairs); err != nil {
				return err
			}
		}
		if upd.RevokeSessions {
			if _, err := deleteAllSessions(ctx, tx, id, ""); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func updateUserTx(ctx context.Context, tx querier, tenantID string, id int64, u *User) (*User, error) {
	res, err := tx.ExecContext(ctx, `
UPDATE users
SET display_name = ?, role = ?, role_id = ?, password_hash = ?, is_active = ?
WHERE id = ? AND tenant_id = ?`,
		u.DisplayName, u.Role, u.RoleID, u.PasswordHash, boolInt(u.IsActive), id, tenantID)
	if err != nil {
		return nil, fmt.Errorf("lite store: update user: %w", err)
	}
	if err := expectOneRow(res, "user"); err != nil {
		return nil, err
	}
	return scanUser(tx.QueryRowContext(ctx,
		"SELECT "+userColumns+" FROM users WHERE id = ? AND tenant_id = ?", id, tenantID))
}

// DeleteUser deletes a tenant-scoped user. Sessions, preferences, and
// device grants cascade (FKs are on). Unknown id or another tenant's
// user → false, nil — the service maps it to ErrNotFound.
//
// Deleting the tenant's last active admin is ErrLastAdminProtected,
// decided inside the same BEGIN IMMEDIATE transaction as the delete
// (guardLastAdminTx): concurrent deletions/demotions of the last
// two admins admit exactly one removal.
func (s *Store) DeleteUser(ctx context.Context, tenantID string, id int64) (bool, error) {
	deleted := false
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		current, err := scanUser(tx.QueryRowContext(ctx,
			"SELECT "+userColumns+" FROM users WHERE id = ? AND tenant_id = ?", id, tenantID))
		if errors.Is(err, ErrNotFound) {
			return nil // unknown/cross-tenant: deleted stays false
		}
		if err != nil {
			return err
		}
		if err := guardLastAdminTx(ctx, tx, tenantID, current, nil); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			"DELETE FROM users WHERE id = ? AND tenant_id = ?", id, tenantID)
		if err != nil {
			return fmt.Errorf("lite store: delete user: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		deleted = n > 0
		return nil
	})
	if err != nil {
		return false, err
	}
	return deleted, nil
}

// CountActiveAdmins counts a tenant's active users on the admin system
// role (Lite countActiveAdmins, tenant-scoped): the last-admin
// protection's input.
func (s *Store) CountActiveAdmins(ctx context.Context, tenantID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM users u
LEFT JOIN roles r ON r.id = u.role_id
WHERE u.tenant_id = ? AND u.is_active = 1
  AND (r.slug = 'admin' OR (u.role_id IS NULL AND u.role = 'admin'))`, tenantID).Scan(&n)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// CreateSuperAdmin inserts a platform super-admin (NULL tenant_id) only
// when no ACTIVE super-admin exists yet (C1(a): the check counts active
// rows only, so a zero-active state re-opens Setup as the recovery
// path); otherwise ErrSuperAdminExists. The check and the insert run
// in one BEGIN IMMEDIATE transaction, so concurrent bootstraps admit
// exactly one.
func (s *Store) CreateSuperAdmin(ctx context.Context, u *User) (*User, error) {
	u.Role = "super_admin"
	u.TenantID = nil
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var n int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM users WHERE role = 'super_admin' AND is_active = 1").Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrSuperAdminExists
		}
		u.CreatedAt = time.Now().UTC()
		res, err := tx.ExecContext(ctx, `
INSERT INTO users (tenant_id, username, display_name, role, password_hash, is_active, created_at)
VALUES (NULL, ?, ?, 'super_admin', ?, ?, ?)`,
			u.Username, u.DisplayName, u.PasswordHash, boolInt(u.IsActive), unix(u.CreatedAt))
		if err != nil {
			if isUniqueViolation(err) {
				return ErrUsernameTaken
			}
			return fmt.Errorf("lite store: create super-admin: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		u.ID = id
		return nil
	})
	if err != nil {
		return nil, err
	}
	return u, nil
}

// CountSuperAdmins returns how many ACTIVE platform super-admins
// exist (C1(a): inactive rows do not count — a zero-active state
// re-opens Setup as the recovery path).
func (s *Store) CountSuperAdmins(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM users WHERE role = 'super_admin' AND is_active = 1").Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// SetUserActive activates or deactivates a user by ID. Deactivation is
// enforced by ValidateUserSession for every role, super-admin included.
// C1(b): deactivating the last active super-admin is refused with
// ErrLastActiveSuperAdmin — unless another active super-admin exists.
// (No HTTP route can target a super-admin today — tenant user routes
// are tenant-scoped and /api/admin has no user management — so this
// guard is defense-in-depth at the lowest layer where deactivation is
// possible; any future super-admin management route inherits it.)
func (s *Store) SetUserActive(ctx context.Context, id int64, active bool) error {
	// Check and update in one BEGIN IMMEDIATE transaction:
	// deactivating the last two super-admins concurrently must
	// leave at least one active (check-then-act admitted both).
	return s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if !active {
			if err := assertNotLastActiveSuperAdminTx(ctx, tx, id); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx,
			"UPDATE users SET is_active = ? WHERE id = ?", boolInt(active), id)
		if err != nil {
			return fmt.Errorf("lite store: set user active: %w", err)
		}
		return expectOneRow(res, "user")
	})
}

// assertNotLastActiveSuperAdminTx refuses when id is the last active
// super-admin, read on q inside the caller's transaction.
// Non-super-admin users and already-inactive rows always pass.
func assertNotLastActiveSuperAdminTx(ctx context.Context, q querier, id int64) error {
	var role string
	var isActive int
	if err := q.QueryRowContext(ctx,
		"SELECT role, is_active FROM users WHERE id = ?", id).Scan(&role, &isActive); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if role != "super_admin" || isActive == 0 {
		return nil
	}
	n, err := countTx(ctx, q,
		"SELECT COUNT(*) FROM users WHERE role = 'super_admin' AND is_active = 1")
	if err != nil {
		return err
	}
	if n <= 1 {
		return ErrLastActiveSuperAdmin
	}
	return nil
}

// GetUserByID returns a user by ID, or ErrNotFound. This is the
// unscoped lookup used by session resolution (PR3): the row itself
// carries its tenant_id, which is how the tenant is resolved.
func (s *Store) GetUserByID(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM users WHERE id = ?", id))
}

// GetUserByUsername returns a user by username (case-insensitive, Lite
// semantics), or ErrNotFound. Unscoped by necessity: login looks the user
// up before any tenant is known; the tenant comes from the returned row.
func (s *Store) GetUserByUsername(ctx context.Context, username string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM users WHERE username = ? COLLATE NOCASE", username))
}

// GetUserByIDScoped is THE tenant-scoped user getter (spec D16): it
// returns the user only when the user belongs to tenantID, and
// ErrNotFound otherwise — a tenant A caller asking for a tenant B user
// gets the same answer as for a missing user (→ 404).
func (s *Store) GetUserByIDScoped(ctx context.Context, tenantID string, id int64) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM users WHERE id = ? AND tenant_id = ?", id, tenantID))
}

// ListUsersByTenant returns the users of one tenant only.
func (s *Store) ListUsersByTenant(ctx context.Context, tenantID string) ([]*User, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+userColumns+" FROM users WHERE tenant_id = ? ORDER BY username", tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// CountUsersByTenant returns how many users a tenant has (quota input).
func (s *Store) CountUsersByTenant(ctx context.Context, tenantID string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM users WHERE tenant_id = ?", tenantID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// --- Device → tenant mapping (spec D19) ---

// MapDevice maps a GOWA device storage ID to a tenant. A device belongs
// to exactly one tenant: mapping it elsewhere is an error, re-mapping it
// to the same tenant only updates the alias.
//
// MapDevice does NOT charge the max_devices quota. Quota-bearing
// creation/adoption must use MapDeviceWithinQuota (the check and the
// insert in one BEGIN IMMEDIATE transaction); this path is for alias
// updates, alias→JID migration of an already-counted row, and seeds.
func (s *Store) MapDevice(ctx context.Context, deviceID, tenantID, alias string) error {
	return s.withTx(ctx, func(tx *sql.Tx) error {
		var owner string
		err := tx.QueryRowContext(ctx,
			"SELECT tenant_id FROM tenant_devices WHERE device_id = ?", deviceID).Scan(&owner)
		switch {
		case err == nil && owner != tenantID:
			return ErrDeviceIDTaken
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return err
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO tenant_devices (device_id, tenant_id, alias, created_at)
VALUES (?, ?, ?, strftime('%s','now'))
ON CONFLICT(device_id) DO UPDATE SET tenant_id = excluded.tenant_id, alias = excluded.alias`,
			deviceID, tenantID, alias)
		return err
	})
}

// MigrateDeviceMapping moves a device mapping from one id to another
// for the same tenant — the alias→JID migration when a slot pairs
// (spec D7: the API id becomes the storage id once the device logs in).
// It is one BEGIN IMMEDIATE transaction: the new row is upserted
// (refusing a move to another tenant, like MapDevice) and the stale
// old row is deleted, so one paired device never counts twice against
// max_devices and never appears twice in assignable-accounts (fix
// round 1, C2). When the ids are equal it behaves exactly like
// MapDevice.
//
// The migration is conditional on the old row still being the
// tenant's: if it vanished concurrently (device deleted/unmapped
// between the caller's read and here) and the new id is not already
// the tenant's, this is ErrNotFound, never a net-new mapping — a
// migration must not mint a device row the max_devices quota never
// admitted (MapDeviceWithinQuota is the only net-new path).
func (s *Store) MigrateDeviceMapping(ctx context.Context, oldDeviceID, newDeviceID, tenantID, alias string) error {
	if oldDeviceID == newDeviceID {
		return s.MapDevice(ctx, newDeviceID, tenantID, alias)
	}
	return s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var owner string
		err := tx.QueryRowContext(ctx,
			"SELECT tenant_id FROM tenant_devices WHERE device_id = ?", newDeviceID).Scan(&owner)
		switch {
		case err == nil && owner != tenantID:
			return ErrDeviceIDTaken
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return err
		}
		newOwned := err == nil
		var oldOwner string
		err = tx.QueryRowContext(ctx,
			"SELECT tenant_id FROM tenant_devices WHERE device_id = ?", oldDeviceID).Scan(&oldOwner)
		switch {
		case err == nil && oldOwner != tenantID:
			return ErrDeviceIDTaken
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return err
		case err != nil && !newOwned:
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO tenant_devices (device_id, tenant_id, alias, created_at)
VALUES (?, ?, ?, strftime('%s','now'))
ON CONFLICT(device_id) DO UPDATE SET tenant_id = excluded.tenant_id, alias = excluded.alias`,
			newDeviceID, tenantID, alias); err != nil {
			return err
		}
		// Drop the stale alias row: without this the tenant holds two
		// rows for one device (quota double-count + duplicate account).
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM tenant_devices WHERE device_id = ? AND tenant_id = ?",
			oldDeviceID, tenantID); err != nil {
			return err
		}
		return nil
	})
}

// UnmapDevice removes a device→tenant mapping. Unknown devices are
// ErrNotFound.
func (s *Store) UnmapDevice(ctx context.Context, deviceID string) error {
	res, err := s.db.ExecContext(ctx,
		"DELETE FROM tenant_devices WHERE device_id = ?", deviceID)
	if err != nil {
		return fmt.Errorf("lite store: unmap device: %w", err)
	}
	return expectOneRow(res, "device mapping")
}

// GetDeviceTenant returns the tenant owning a device, or ErrNotFound when
// the device is unmapped — the same answer as "no such device" (→ 404).
func (s *Store) GetDeviceTenant(ctx context.Context, deviceID string) (string, error) {
	var tenantID string
	err := s.db.QueryRowContext(ctx,
		"SELECT tenant_id FROM tenant_devices WHERE device_id = ?", deviceID).Scan(&tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return tenantID, err
}

// GetDeviceTenantExpiry resolves a device's tenant and that tenant's
// expiry in ONE query: the ingest hot path previously paid
// GetDeviceTenant + GetTenant (expiry check) per message, serialized
// on the single store connection. ErrNotFound for an unmapped device.
func (s *Store) GetDeviceTenantExpiry(ctx context.Context, deviceID string) (string, *time.Time, error) {
	var tenantID string
	var expires sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
SELECT td.tenant_id, t.expires_at
FROM tenant_devices td JOIN tenants t ON t.id = td.tenant_id
WHERE td.device_id = ?`, deviceID).Scan(&tenantID, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	if err != nil {
		return "", nil, err
	}
	return tenantID, fromUnixPtr(expires), nil
}

// ListDevicesByTenant returns the device mappings of one tenant only.
func (s *Store) ListDevicesByTenant(ctx context.Context, tenantID string) ([]DeviceMapping, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT device_id, tenant_id, alias, created_at
FROM tenant_devices WHERE tenant_id = ? ORDER BY device_id`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DeviceMapping
	for rows.Next() {
		var m DeviceMapping
		var created int64
		if err := rows.Scan(&m.DeviceID, &m.TenantID, &m.Alias, &created); err != nil {
			return nil, err
		}
		m.CreatedAt = fromUnix(created)
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListAllDeviceMappings returns every device mapping (platform scope —
// the super-admin device list, spec D20). Tenant callers must use
// ListDevicesByTenant.
func (s *Store) ListAllDeviceMappings(ctx context.Context) ([]DeviceMapping, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT device_id, tenant_id, alias, created_at
FROM tenant_devices ORDER BY device_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DeviceMapping
	for rows.Next() {
		var m DeviceMapping
		var created int64
		if err := rows.Scan(&m.DeviceID, &m.TenantID, &m.Alias, &created); err != nil {
			return nil, err
		}
		m.CreatedAt = fromUnix(created)
		out = append(out, m)
	}
	return out, rows.Err()
}

// CountDevicesByTenant returns how many devices a tenant has (quota input).
func (s *Store) CountDevicesByTenant(ctx context.Context, tenantID string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM tenant_devices WHERE tenant_id = ?", tenantID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// --- Storage usage (quota input) ---

// StorageUsage returns a tenant's counted media/storage bytes (0 when no
// row exists yet).
func (s *Store) StorageUsage(ctx context.Context, tenantID string) (int64, error) {
	var used sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		"SELECT used_bytes FROM tenant_storage_usage WHERE tenant_id = ?", tenantID).Scan(&used)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return used.Int64, nil
}

// SetStorageUsage sets a tenant's counted bytes absolutely.
func (s *Store) SetStorageUsage(ctx context.Context, tenantID string, usedBytes int64) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO tenant_storage_usage (tenant_id, used_bytes, updated_at)
VALUES (?, ?, strftime('%s','now'))
ON CONFLICT(tenant_id) DO UPDATE SET used_bytes = excluded.used_bytes, updated_at = excluded.updated_at`,
		tenantID, usedBytes)
	return err
}

// AddStorageUsage adjusts a tenant's counted bytes by delta (negative
// deltas free space; the CHECK constraint rejects a negative total).
// Raw accounting primitive: it does not decide the storage quota —
// media dispatch charges through ReserveStorageQuota (decision and
// increment in one transaction) and refunds through
// ReleaseStorageQuota.
func (s *Store) AddStorageUsage(ctx context.Context, tenantID string, delta int64) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO tenant_storage_usage (tenant_id, used_bytes, updated_at)
VALUES (?, ?, strftime('%s','now'))
ON CONFLICT(tenant_id) DO UPDATE SET
  used_bytes = tenant_storage_usage.used_bytes + excluded.used_bytes,
  updated_at = excluded.updated_at`,
		tenantID, delta)
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullableString(s *string) sql.NullString {
	if s == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *s, Valid: true}
}

// expectOneRow maps a zero-row write to ErrNotFound (update/delete of a
// missing row is a 404, not a silent success).
func expectOneRow(res sql.Result, what string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%s: %w", what, ErrNotFound)
	}
	return nil
}

// SetDeviceExpiryDisconnected marks/unmarks a mapped device as
// disconnected by Lite for tenant expiry (renewal reconnect set).
func (s *Store) SetDeviceExpiryDisconnected(ctx context.Context, tenantID, deviceID string, disconnected bool) error {
	v := 0
	if disconnected {
		v = 1
	}
	_, err := s.db.ExecContext(ctx,
		"UPDATE tenant_devices SET expiry_disconnected = ? WHERE device_id = ? AND tenant_id = ?", v, deviceID, tenantID)
	return err
}

// ListExpiryDisconnectedDevices returns expiry-disconnected
// mappings whose tenant is currently live (renewed).
func (s *Store) ListExpiryDisconnectedDevices(ctx context.Context) ([]DeviceMapping, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT td.device_id, td.tenant_id, td.alias, td.created_at
FROM tenant_devices td JOIN tenants t ON t.id = td.tenant_id
WHERE td.expiry_disconnected = 1
  AND (t.expires_at IS NULL OR t.expires_at > strftime('%s','now'))
ORDER BY td.device_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DeviceMapping
	for rows.Next() {
		var m DeviceMapping
		var created int64
		if err := rows.Scan(&m.DeviceID, &m.TenantID, &m.Alias, &created); err != nil {
			return nil, err
		}
		m.CreatedAt = fromUnix(created)
		out = append(out, m)
	}
	return out, rows.Err()
}
