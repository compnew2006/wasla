package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
)

// Quota atomicity: a limit check and the write it guards must commit
// together or not at all. Checking first and writing later
// (check-then-act) lets N concurrent operations each observe
// "under the limit" and all land, overshooting the plan. Every
// quota-bearing write below therefore re-reads the plan limits and
// the current usage INSIDE a BEGIN IMMEDIATE transaction
// (withImmediateTx — the write lock is taken before the first read,
// so a concurrent writer waits instead of interleaving), decides
// with the pure functions in this file, and only then writes.
//
// Semantics are unchanged from the service checks they back:
// a 0 limit means UNLIMITED for the ordinary plan quotas
// (max_devices / max_users / storage / disk), a tenant with no plan
// is refused (ErrNoPlan), and Blast caps keep their opposite
// convention (0 = forbidden) in the service layer, where the
// reservation was already atomic (ReserveBlastDailyCap).

// ErrNoPlan is returned by quota-guarded writes when the tenant has
// no plan assigned: without a plan there is no limit to check
// against, so quota-controlled creation is refused until the
// super-admin assigns one. The service maps it to its own sentinel
// at the boundary (service.ErrNoPlan).
var ErrNoPlan = errors.New("lite store: tenant has no plan assigned")

// ErrLastAdminProtected is returned when an update or delete would
// leave a tenant with no active admin. The service maps it to
// service.ErrLastAdminProtected at the boundary.
var ErrLastAdminProtected = errors.New("lite store: cannot remove the last active admin")

// QuotaExceededError names the resource and the limit that was hit,
// mirroring service.QuotaError (which the service maps this to).
type QuotaExceededError struct {
	Resource string // "devices" | "users" | "storage" | "disk"
	Limit    int64
	Current  int64
}

func (e *QuotaExceededError) Error() string {
	return fmt.Sprintf("lite store: %s quota exceeded: limit %d, current %d",
		e.Resource, e.Limit, e.Current)
}

// QuotaVerdict is the outcome of a pure quota decision.
type QuotaVerdict int

const (
	// QuotaAllow: the operation fits (or the limit is unlimited).
	QuotaAllow QuotaVerdict = iota
	// QuotaExceeded: the operation would pass the limit.
	QuotaExceeded
	// QuotaNoPlan: no plan assigned — refused whatever the limit
	// would have been, unlimited included.
	QuotaNoPlan
)

// DecideCountQuota is the pure count-quota decision (devices,
// users): may one more row be created when count rows exist?
// limit 0 means UNLIMITED; a negative limit (a corrupt plan row —
// validation refuses to store one) refuses, exactly as the old
// count >= limit comparison did. count is a COUNT(*) and never
// negative in practice; a negative count is treated as corrupt
// state and refused rather than admitted.
func DecideCountQuota(hasPlan bool, limit, count int64) QuotaVerdict {
	if !hasPlan {
		return QuotaNoPlan
	}
	if limit == 0 {
		return QuotaAllow
	}
	if count < 0 || count >= limit {
		return QuotaExceeded
	}
	return QuotaAllow
}

// DecideBytesQuota is the pure byte-quota decision (storage, disk):
// may bytes more be admitted when used bytes are already counted?
// limit 0 means UNLIMITED. The comparison is overflow-safe: it
// never forms used+bytes, so a huge announced size (or a used
// counter near MaxInt64) cannot wrap negative and slip through —
// the old used+bytes > limit check admitted exactly that. A
// negative bytes (an announced uint64 size that overflowed int64)
// is refused under any finite limit; bytes == 0 is the disk
// guard's "unknown size" and only an already-over-quota tenant is
// refused. A negative used is corrupt state (the counters carry
// CHECK >= 0 / sum non-negative rows) and is clamped to 0 so the
// arithmetic stays sound.
func DecideBytesQuota(hasPlan bool, limit, used, bytes int64) QuotaVerdict {
	if !hasPlan {
		return QuotaNoPlan
	}
	if limit == 0 {
		return QuotaAllow
	}
	if bytes < 0 {
		return QuotaExceeded
	}
	if used < 0 {
		used = 0
	}
	if used > limit || bytes > limit-used {
		return QuotaExceeded
	}
	return QuotaAllow
}

// SaturatingAdd adds two byte counts without wrapping: quota error
// reporting (current = used + bytes) must never render a negative
// current for an absurd announced size.
func SaturatingAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

// querier is the *sql.Tx / *sql.Conn surface the quota-guarded
// writers need, so the same helpers run inside a deferred
// transaction (withTx) and a BEGIN IMMEDIATE one (withImmediateTx,
// which drives a dedicated connection).
type querier interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// planLimits is a tenant's plan limits as read inside a transaction.
type planLimits struct {
	maxDevices   int64
	maxUsers     int64
	storageBytes int64
	diskBytes    int64
}

// planLimitsTx reads the tenant's plan limits on q. A missing
// tenant is ErrNotFound; a tenant with no plan (or a plan row that
// no longer exists) is ErrNoPlan — the same answers the service
// quota checks give, but read under the caller's write lock so the
// decision and the write it guards see one plan.
func planLimitsTx(ctx context.Context, q querier, tenantID string) (planLimits, error) {
	var planID sql.NullString
	var lim planLimits
	var maxDevices, maxUsers, storage, disk sql.NullInt64
	err := q.QueryRowContext(ctx, `
SELECT t.plan_id, p.max_devices, p.max_users, p.storage_quota_bytes, p.disk_quota_bytes
FROM tenants t LEFT JOIN plans p ON p.id = t.plan_id
WHERE t.id = ?`, tenantID).Scan(&planID, &maxDevices, &maxUsers, &storage, &disk)
	if errors.Is(err, sql.ErrNoRows) {
		return lim, ErrNotFound
	}
	if err != nil {
		return lim, err
	}
	if !planID.Valid || planID.String == "" || !maxDevices.Valid {
		return lim, ErrNoPlan
	}
	lim.maxDevices = maxDevices.Int64
	lim.maxUsers = maxUsers.Int64
	lim.storageBytes = storage.Int64
	lim.diskBytes = disk.Int64
	return lim, nil
}

// countTx is one COUNT(*) on q.
func countTx(ctx context.Context, q querier, query string, args ...any) (int64, error) {
	var n int64
	err := q.QueryRowContext(ctx, query, args...).Scan(&n)
	return n, err
}

// checkUserQuotaTx decides max_users on q (inside the caller's
// BEGIN IMMEDIATE transaction, before the insert).
func checkUserQuotaTx(ctx context.Context, q querier, tenantID string) error {
	lim, err := planLimitsTx(ctx, q, tenantID)
	if err != nil {
		return err
	}
	count, err := countTx(ctx, q,
		"SELECT COUNT(*) FROM users WHERE tenant_id = ?", tenantID)
	if err != nil {
		return err
	}
	if DecideCountQuota(true, lim.maxUsers, count) == QuotaExceeded {
		return &QuotaExceededError{Resource: "users", Limit: lim.maxUsers, Current: count}
	}
	return nil
}

// MapDeviceWithinQuota maps a device to a tenant under the
// max_devices quota, atomically: the owner check, the plan-limit
// read, the device count, and the mapping insert all run inside
// one BEGIN IMMEDIATE transaction, so concurrent creations and
// adoptions cannot each pass the check and overshoot the plan.
// Re-mapping a device the tenant already owns only updates the
// alias and is never charged again (the count does not change);
// mapping another tenant's device is ErrDeviceIDTaken, naming no
// owner. A tenant with no plan is ErrNoPlan.
//
// This is the ONLY mapping path quota-bearing creation may use.
// MapDevice stays for paths that must not charge quota: alias
// updates on an owned device, alias→JID migration of an already
// counted row, and test/provisioning seeds.
func (s *Store) MapDeviceWithinQuota(ctx context.Context, tenantID, deviceID, alias string) error {
	return s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var owner string
		err := tx.QueryRowContext(ctx,
			"SELECT tenant_id FROM tenant_devices WHERE device_id = ?", deviceID).Scan(&owner)
		switch {
		case err == nil && owner != tenantID:
			return ErrDeviceIDTaken
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return err
		case err == nil:
			// Already this tenant's: alias update, no quota charge.
			_, err = tx.ExecContext(ctx,
				"UPDATE tenant_devices SET alias = ? WHERE device_id = ? AND tenant_id = ?",
				alias, deviceID, tenantID)
			return err
		}
		lim, err := planLimitsTx(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		count, err := countTx(ctx, tx,
			"SELECT COUNT(*) FROM tenant_devices WHERE tenant_id = ?", tenantID)
		if err != nil {
			return err
		}
		if DecideCountQuota(true, lim.maxDevices, count) == QuotaExceeded {
			return &QuotaExceededError{Resource: "devices", Limit: lim.maxDevices, Current: count}
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO tenant_devices (device_id, tenant_id, alias, created_at)
VALUES (?, ?, ?, strftime('%s','now'))`, deviceID, tenantID, alias)
		return err
	})
}

// ReserveStorageQuota atomically charges bytes against the tenant's
// storage quota BEFORE the media dispatch it pays for: the plan
// read, the usage read, the decision, and the usage increment run
// inside one BEGIN IMMEDIATE transaction, so concurrent sends
// cannot each pass the check and together overshoot the quota.
// The reservation IS the accounting (there is no second add after
// the send): a definitively failed dispatch refunds it with
// ReleaseStorageQuota, while a successful or outcome-unknown
// dispatch keeps it — the bytes may have gone out, so they stay
// counted. A process crash between reserve and dispatch leaves the
// charge in place (conservative over-count, the same contract as
// the Blast daily-cap reservation). A tenant with no plan is
// ErrNoPlan; a 0 limit is unlimited but the usage is still counted.
func (s *Store) ReserveStorageQuota(ctx context.Context, tenantID string, bytes int64) error {
	if bytes < 0 {
		return fmt.Errorf("lite store: reserve storage quota: negative bytes %d", bytes)
	}
	return s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		lim, err := planLimitsTx(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		var used int64
		err = tx.QueryRowContext(ctx,
			"SELECT used_bytes FROM tenant_storage_usage WHERE tenant_id = ?",
			tenantID).Scan(&used)
		if errors.Is(err, sql.ErrNoRows) {
			used = 0
		} else if err != nil {
			return err
		}
		if DecideBytesQuota(true, lim.storageBytes, used, bytes) == QuotaExceeded {
			return &QuotaExceededError{
				Resource: "storage", Limit: lim.storageBytes,
				Current: SaturatingAdd(used, bytes),
			}
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO tenant_storage_usage (tenant_id, used_bytes, updated_at)
VALUES (?, ?, strftime('%s','now'))
ON CONFLICT(tenant_id) DO UPDATE SET
  used_bytes = tenant_storage_usage.used_bytes + excluded.used_bytes,
  updated_at = excluded.updated_at`, tenantID, bytes)
		return err
	})
}

// ReleaseStorageQuota refunds a ReserveStorageQuota charge whose
// dispatch definitively did not happen. The counter floors at 0:
// usage may have been reset by an operator between reserve and
// refund, and a refund must never drive it negative (the CHECK
// would refuse the write and strand the refund).
func (s *Store) ReleaseStorageQuota(ctx context.Context, tenantID string, bytes int64) error {
	if bytes < 0 {
		return fmt.Errorf("lite store: release storage quota: negative bytes %d", bytes)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO tenant_storage_usage (tenant_id, used_bytes, updated_at)
VALUES (?, 0, strftime('%s','now'))
ON CONFLICT(tenant_id) DO UPDATE SET
  used_bytes = MAX(tenant_storage_usage.used_bytes - ?, 0),
  updated_at = excluded.updated_at`, tenantID, bytes)
	return err
}

// countActiveAdminsTx counts a tenant's active admins on q — the
// CountActiveAdmins query, inside the caller's transaction.
func countActiveAdminsTx(ctx context.Context, q querier, tenantID string) (int64, error) {
	return countTx(ctx, q, `
SELECT COUNT(*) FROM users u
LEFT JOIN roles r ON r.id = u.role_id
WHERE u.tenant_id = ? AND u.is_active = 1
  AND (r.slug = 'admin' OR (u.role_id IS NULL AND u.role = 'admin'))`, tenantID)
}

// userIsAdminTx reports whether a user row resolves to the admin
// system role, read on q: the role row's slug when role_id is set,
// the legacy role column otherwise (the service isAdmin rule).
func userIsAdminTx(ctx context.Context, q querier, u *User) (bool, error) {
	if u.RoleID == nil {
		return u.Role == "admin", nil
	}
	var slug string
	err := q.QueryRowContext(ctx,
		"SELECT slug FROM roles WHERE id = ?", *u.RoleID).Scan(&slug)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	return slug == "admin", nil
}

// guardLastAdminTx refuses, inside the caller's BEGIN IMMEDIATE
// transaction, a change that would leave the tenant with no active
// admin. current is the target row as re-read inside the
// transaction (never the caller's stale copy); next is the row the
// update would write, or nil for a delete. Only removing an
// active admin (demote, deactivate, delete) can trip it.
func guardLastAdminTx(ctx context.Context, q querier, tenantID string, current, next *User) error {
	if !current.IsActive {
		return nil
	}
	currentAdmin, err := userIsAdminTx(ctx, q, current)
	if err != nil {
		return err
	}
	if !currentAdmin {
		return nil
	}
	if next != nil && next.IsActive {
		nextAdmin, err := userIsAdminTx(ctx, q, next)
		if err != nil {
			return err
		}
		if nextAdmin {
			return nil // still an active admin
		}
	}
	n, err := countActiveAdminsTx(ctx, q, tenantID)
	if err != nil {
		return err
	}
	if n <= 1 {
		return ErrLastAdminProtected
	}
	return nil
}
