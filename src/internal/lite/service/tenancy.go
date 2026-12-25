// Package service holds the Gowa-Lite business logic (auth, devices, chats).
//
// Tenancy (spec D13–D20): TenantService owns tenants, their admins, plan
// assignment, expiry, and the three quota checks; PlanService owns plans.
// Quota and expiry errors are typed sentinels so handlers can map them to
// stable API codes (QUOTA_EXCEEDED, TENANT_EXPIRED) without string
// matching.
package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"golang.org/x/crypto/bcrypt"
)

// Sentinel errors. Handlers map these to HTTP statuses/codes; services
// and later PRs test them with errors.Is / errors.As.
var (
	// ErrInvalidPasscode is returned when the bootstrap passcode does not
	// match ADMIN_PASSCODE.
	ErrInvalidPasscode = errors.New("lite service: invalid admin passcode")
	// ErrSetupDisabled is returned when no ADMIN_PASSCODE is configured:
	// first-admin setup is disabled outright, never granted to the
	// first visitor (hosted bootstrap race). The operator must set
	// ADMIN_PASSCODE and restart, then complete setup with it.
	ErrSetupDisabled = errors.New("lite service: setup is disabled because ADMIN_PASSCODE is not configured")
	// ErrAlreadyBootstrapped is returned when a super-admin already
	// exists and another bootstrap is attempted.
	ErrAlreadyBootstrapped = errors.New("lite service: a super-admin already exists")
	// ErrTenantExpired is returned when a tenant's expires_at has passed.
	// The wrapped *TenantExpiredError carries the tenant and expiry and
	// renders the TENANT_EXPIRED code + renewal notice.
	ErrTenantExpired = errors.New("lite service: tenant expired")
	// ErrSessionInvalid marks authoritative session refusals that
	// are not store failures (inactive user, tenant-less user) so
	// RequireAuth can answer 401 for them and 503 for a store
	// outage instead of masking both as SESSION_EXPIRED (F-19).
	ErrSessionInvalid = errors.New("lite service: session invalid")
	// ErrTrialDisabled is returned when the owner has not enabled
	// free trials (landing spec D-L4). It aliases the store sentinel
	// so the atomic signup path (store.CreateTrialSignup, which
	// re-checks inside its transaction) and the service checks raise
	// the exact same error; the handler maps it to 403
	// TRIAL_DISABLED.
	ErrTrialDisabled = store.ErrTrialDisabled
	// ErrNoPlan is returned by quota checks when a tenant has no plan
	// assigned: without a plan there is no limit to check against, so
	// quota-controlled creation is refused until the super-admin assigns
	// one.
	ErrNoPlan = errors.New("lite service: tenant has no plan assigned")
)

// ValidationError is an input-validation failure (→ HTTP 400).
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return "lite service: " + e.Msg }

// QuotaError names the resource and the limit that was hit (spec D17/R-T5:
// the error must name the limit so the caller can act on it).
type QuotaError struct {
	Resource string // "devices" | "users" | "storage" | "disk"
	Limit    int64
	Current  int64
}

func (e *QuotaError) Error() string {
	return fmt.Sprintf("lite service: %s quota exceeded: limit %d, current %d",
		e.Resource, e.Limit, e.Current)
}

// TenantExpiredError is the expired-tenant block (spec D18/R-T6): login is
// refused with code TENANT_EXPIRED and a renewal notice; the tenant's data
// is retained and the super-admin can restore access with ExtendExpiry.
type TenantExpiredError struct {
	TenantID  string
	ExpiresAt time.Time
}

func (e *TenantExpiredError) Error() string {
	// F-9: never render the raw tenant UUID — this message reaches
	// the login/expiry screen verbatim. The UI translates by the
	// TENANT_EXPIRED code; the date is the only detail it needs.
	return fmt.Sprintf("lite service: subscription expired on %s (TENANT_EXPIRED): "+
		"access is blocked until the plan is renewed — contact the administrator to renew",
		e.ExpiresAt.Format("2006-01-02"))
}

// checkTenantNotExpired is the F-9 full-stop gate shared by every
// background/operational path (system sends, schedules, away
// replies, rating prompts, inbound media download, daily reset):
// an expired tenant's operations stop, not just its login. It
// returns *TenantExpiredError when the tenant's expires_at has
// passed, nil when the tenant is live (or has no expiry), and the
// store error otherwise — callers decide fail-open vs fail-closed
// per path (sends fail closed; the media guard keeps its
// documented fail-open on lookup errors).
func checkTenantNotExpired(ctx context.Context, st *store.Store, tenantID string) error {
	if tenantID == "" {
		return nil // platform scope: no tenant to expire
	}
	tenant, err := st.GetTenant(ctx, tenantID)
	if err != nil {
		return err
	}
	if tenant.ExpiresAt != nil && time.Now().After(*tenant.ExpiresAt) {
		return &TenantExpiredError{TenantID: tenant.ID, ExpiresAt: *tenant.ExpiresAt}
	}
	return nil
}

// TenantExpiresAt returns a tenant's expiry (nil = never expires),
// for the expiry countdown the UI shows before the stop (F-9).
func (s *TenantService) TenantExpiresAt(ctx context.Context, tenantID string) (*time.Time, error) {
	if tenantID == "" {
		return nil, nil
	}
	tenant, err := s.store.GetTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return tenant.ExpiresAt, nil
}

// Unwrap lets errors.Is(err, ErrTenantExpired) work.
func (e *TenantExpiredError) Unwrap() error { return ErrTenantExpired }

// TenantService owns tenants, their admins, plan assignment, expiry, and
// quota enforcement.
type TenantService struct {
	store *store.Store
	// Super-admin password-reset limiter (F-12): its own
	// attemptLimiter on the login window. Field cap so tests can
	// shrink it.
	resetLimiter       *attemptLimiter
	passwordResetLimit int
	// mediaGuardFailOpen counts GuardMediaDownload decisions that
	// allowed a download because a check errored (F-17): fail-open
	// must be countable, not just a log line nobody aggregates.
	mediaGuardFailOpen atomic.Int64
	// Inbound disk-quota reservations (see GuardMediaDownload):
	// announced bytes admitted by the guard but not yet recorded,
	// per tenant. Guarded by diskMu, which is also held across the
	// usage read / inventory write so a decision never mixes a
	// stale usage with a fresh reservation set.
	diskMu           sync.Mutex
	diskReservations map[string][]diskReservation
	// diskReservationTTL bounds how long an admitted-but-never-
	// recorded download (failed, skipped downstream, process
	// hiccup) keeps consuming headroom. Field so tests can shrink
	// it; production uses defaultDiskReservationTTL.
	diskReservationTTL time.Duration
	now                func() time.Time
}

// diskReservation is one guard admission awaiting its recorder.
type diskReservation struct {
	bytes   int64
	expires time.Time
}

// defaultDiskReservationTTL: a media download that has not recorded
// within 15 minutes is treated as never landing and its headroom is
// released. Longer than any healthy download, short enough that a
// failed one cannot lock a tenant out of its quota for long.
const defaultDiskReservationTTL = 15 * time.Minute

// MediaGuardFailOpenCount is the number of media downloads allowed
// by a guard error since boot (F-17). Zero in healthy operation; a
// rising count means quota/expiry enforcement is degraded.
func (s *TenantService) MediaGuardFailOpenCount() int64 {
	return s.mediaGuardFailOpen.Load()
}

// NewTenantService builds a TenantService over a Lite store.
func NewTenantService(s *store.Store) *TenantService {
	return &TenantService{
		store:              s,
		resetLimiter:       newAttemptLimiter(defaultLoginWindow),
		passwordResetLimit: defaultPasswordResetLimit,
		diskReservations:   map[string][]diskReservation{},
		diskReservationTTL: defaultDiskReservationTTL,
		now:                time.Now,
	}
}

// Store exposes the underlying store for handlers that need tenant-scoped
// reads (e.g. listing a tenant's users/devices). All such reads go through
// the store's tenant-scoped helpers, never raw queries.
func (s *TenantService) Store() *store.Store { return s.store }

// CreateTenant creates a tenant. planID "" means "no plan yet" (quota
// checks refuse until one is assigned). expiresAt nil means "never
// expires".
func (s *TenantService) CreateTenant(ctx context.Context, name, planID string, expiresAt *time.Time) (*store.Tenant, error) {
	if strings.TrimSpace(name) == "" {
		return nil, &ValidationError{Msg: "tenant name is required"}
	}
	if planID != "" {
		if _, err := s.store.GetPlan(ctx, planID); err != nil {
			return nil, fmt.Errorf("lite service: create tenant: %w", err)
		}
	}
	return s.store.CreateTenant(ctx, &store.Tenant{
		Name: name, PlanID: planID, ExpiresAt: expiresAt,
	})
}

// CreateTenantWithAdmin creates a tenant and its first admin atomically.
// No user-quota check applies here: provisioning must succeed — a tenant
// cannot exist without an admin. But max_users INCLUDES the tenant admin
// (coordinator ruling, fix round 1, Finding 6): CheckUserQuota counts
// the admin, so a plan with max_users=1 leaves no room for further users
// (PR9 enforces max_users on later user creation). The admin password is
// bcrypt-hashed (spec D6).
func (s *TenantService) CreateTenantWithAdmin(ctx context.Context, name, planID string, expiresAt *time.Time, adminUsername, adminPassword, adminDisplayName string) (*store.Tenant, *store.User, error) {
	if strings.TrimSpace(adminUsername) == "" {
		return nil, nil, &ValidationError{Msg: "tenant admin username is required"}
	}
	if adminPassword == "" {
		return nil, nil, &ValidationError{Msg: "tenant admin password is required"}
	}
	if planID != "" {
		if _, err := s.store.GetPlan(ctx, planID); err != nil {
			return nil, nil, fmt.Errorf("lite service: create tenant: %w", err)
		}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(adminPassword), BcryptCost)
	if err != nil {
		return nil, nil, fmt.Errorf("lite service: hash admin password: %w", err)
	}
	if adminDisplayName == "" {
		adminDisplayName = adminUsername
	}
	// One transaction in the store: tenant + admin appear together or
	// not at all.
	return s.store.CreateTenantWithAdmin(ctx,
		&store.Tenant{Name: name, PlanID: planID, ExpiresAt: expiresAt},
		&store.User{
			Username:     adminUsername,
			DisplayName:  adminDisplayName,
			Role:         "admin",
			PasswordHash: string(hash),
			IsActive:     true,
		})
}

// GetTenant returns one tenant by ID, or store.ErrNotFound.
func (s *TenantService) GetTenant(ctx context.Context, tenantID string) (*store.Tenant, error) {
	return s.store.GetTenant(ctx, tenantID)
}

// ListTenants returns all tenants (super-admin scope only).
func (s *TenantService) ListTenants(ctx context.Context) ([]*store.Tenant, error) {
	return s.store.ListTenants(ctx)
}

// ListTenantUsers returns the users of one tenant (super-admin scope, or
// the tenant's own admin in later PRs).
func (s *TenantService) ListTenantUsers(ctx context.Context, tenantID string) ([]*store.User, error) {
	if _, err := s.store.GetTenant(ctx, tenantID); err != nil {
		return nil, err
	}
	return s.store.ListUsersByTenant(ctx, tenantID)
}

// ResetTenantAdminPassword is the super-admin recovery path (F-12):
// set a tenant admin's password and revoke all of that admin's
// sessions atomically (store.ResetTenantAdminPassword — a
// non-admin, another tenant's user, or an unknown id is
// ErrNotFound and revokes nothing). The route is GateSuperAdmin;
// actorID is the super-admin making the call, recorded in the audit
// log line (no audit-log table exists in Lite; ids only, never the
// password). Every attempt counts against the per-actor + per-IP
// cap — including successes and not-founds — so a hijacked
// super-admin session cannot reset passwords unboundedly.
// Validation runs before the limiter so a typo never burns budget.
func (s *TenantService) ResetTenantAdminPassword(ctx context.Context, actorID int64, tenantID string, userID int64, newPassword, clientIP string) (int64, error) {
	if err := validateNewPassword(newPassword); err != nil {
		return 0, err
	}
	keys := []limitKey{{key: passwordResetActorKey(actorID), limit: s.passwordResetLimit}}
	if clientIP != "" {
		keys = append(keys, limitKey{key: passwordResetIPKey(clientIP), limit: s.passwordResetLimit})
	}
	if _, err := s.resetLimiter.reserve(keys); err != nil {
		return 0, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), BcryptCost)
	if err != nil {
		return 0, fmt.Errorf("lite service: hash reset password: %w", err)
	}
	revoked, err := s.store.ResetTenantAdminPassword(ctx, tenantID, userID, string(hash))
	if err != nil {
		return 0, err
	}
	log.Printf("lite audit: tenant admin password reset by super-admin %d for user %d in tenant %s, %d session(s) revoked",
		actorID, userID, tenantID, revoked)
	return revoked, nil
}

// DeleteTenant removes a tenant and everything it owns (cascade).
func (s *TenantService) DeleteTenant(ctx context.Context, tenantID string) error {
	return s.store.DeleteTenant(ctx, tenantID)
}

// AssignPlan moves a tenant onto another plan. The plan must exist.
func (s *TenantService) AssignPlan(ctx context.Context, tenantID, planID string) error {
	if _, err := s.store.GetPlan(ctx, planID); err != nil {
		return fmt.Errorf("lite service: assign plan: %w", err)
	}
	tenant, err := s.store.GetTenant(ctx, tenantID)
	if err != nil {
		return err
	}
	tenant.PlanID = planID
	return s.store.UpdateTenant(ctx, tenant)
}

// ExtendExpiry sets a tenant's expiry (nil clears it: never expires).
// This is how a super-admin restores an expired tenant's access.
func (s *TenantService) ExtendExpiry(ctx context.Context, tenantID string, expiresAt *time.Time) error {
	tenant, err := s.store.GetTenant(ctx, tenantID)
	if err != nil {
		return err
	}
	tenant.ExpiresAt = expiresAt
	return s.store.UpdateTenant(ctx, tenant)
}

// planForQuota loads a tenant and its plan for a quota check.
func (s *TenantService) planForQuota(ctx context.Context, tenantID string) (*store.Plan, error) {
	tenant, err := s.store.GetTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if tenant.PlanID == "" {
		return nil, ErrNoPlan
	}
	plan, err := s.store.GetPlan(ctx, tenant.PlanID)
	if err != nil {
		return nil, fmt.Errorf("lite service: tenant plan %q: %w", tenant.PlanID, err)
	}
	return plan, nil
}

// mapQuotaErr translates the store's quota refusals (raised inside
// the BEGIN IMMEDIATE transaction that guards the write) to the
// service sentinels handlers already map. Every quota-bearing
// service call passes its store error through here.
func mapQuotaErr(err error) error {
	if err == nil {
		return nil
	}
	var qErr *store.QuotaExceededError
	if errors.As(err, &qErr) {
		return &QuotaError{Resource: qErr.Resource, Limit: qErr.Limit, Current: qErr.Current}
	}
	if errors.Is(err, store.ErrNoPlan) {
		return ErrNoPlan
	}
	if errors.Is(err, store.ErrLastAdminProtected) {
		return ErrLastAdminProtected
	}
	return err
}

// The Check*Quota functions are advisory fast-fail reads: they let
// a caller refuse before expensive work (bcrypt, an external device
// creation, a dispatch). They are NOT the enforcement — between a
// check and the write it guards, concurrent operations can each
// pass and together overshoot the plan (check-then-act). The
// authoritative decision is re-made inside the write's BEGIN
// IMMEDIATE transaction in the store (CreateUserWithDeviceAccess,
// MapDeviceWithinQuota, ReserveStorageQuota) or, for inbound disk
// quota, by the guard's reservation below. Decisions themselves
// are the store's pure Decide*Quota functions, shared by both
// layers so they can never drift: 0 limit = UNLIMITED (coordinator
// ruling, fix round 1 — 0 is also what an omitted JSON field
// decodes to, so 0-as-deny would silently break every plan created
// without explicit limits), no plan = refused, byte comparisons
// overflow-safe.

// CheckDeviceQuota refuses device creation when the tenant already
// uses its plan's max_devices (spec D17/R-T5).
func (s *TenantService) CheckDeviceQuota(ctx context.Context, tenantID string) error {
	plan, err := s.planForQuota(ctx, tenantID)
	if err != nil {
		return err
	}
	if plan.MaxDevices == 0 {
		return nil
	}
	count, err := s.store.CountDevicesByTenant(ctx, tenantID)
	if err != nil {
		return err
	}
	if store.DecideCountQuota(true, int64(plan.MaxDevices), int64(count)) == store.QuotaExceeded {
		return &QuotaError{Resource: "devices", Limit: int64(plan.MaxDevices), Current: int64(count)}
	}
	return nil
}

// CheckUserQuota refuses user creation when the tenant already uses
// its plan's max_users.
func (s *TenantService) CheckUserQuota(ctx context.Context, tenantID string) error {
	plan, err := s.planForQuota(ctx, tenantID)
	if err != nil {
		return err
	}
	if plan.MaxUsers == 0 {
		return nil
	}
	count, err := s.store.CountUsersByTenant(ctx, tenantID)
	if err != nil {
		return err
	}
	if store.DecideCountQuota(true, int64(plan.MaxUsers), int64(count)) == store.QuotaExceeded {
		return &QuotaError{Resource: "users", Limit: int64(plan.MaxUsers), Current: int64(count)}
	}
	return nil
}

// CheckStorageQuota refuses a media upload of bytes when the
// tenant's counted usage plus bytes would exceed its plan's
// storage quota. The send path charges through ReserveStorageQuota
// instead; this read remains for callers that only need the
// decision.
func (s *TenantService) CheckStorageQuota(ctx context.Context, tenantID string, bytes int64) error {
	plan, err := s.planForQuota(ctx, tenantID)
	if err != nil {
		return err
	}
	if plan.StorageQuotaBytes == 0 {
		return nil
	}
	used, err := s.store.StorageUsage(ctx, tenantID)
	if err != nil {
		return err
	}
	if store.DecideBytesQuota(true, plan.StorageQuotaBytes, used, bytes) == store.QuotaExceeded {
		return &QuotaError{Resource: "storage", Limit: plan.StorageQuotaBytes, Current: store.SaturatingAdd(used, bytes)}
	}
	return nil
}

// ReserveStorageQuota charges bytes against the tenant's storage
// quota atomically, before the dispatch it pays for (see
// store.ReserveStorageQuota for the contract). ReleaseStorageQuota
// refunds a charge whose dispatch definitively did not happen.
func (s *TenantService) ReserveStorageQuota(ctx context.Context, tenantID string, bytes int64) error {
	return mapQuotaErr(s.store.ReserveStorageQuota(ctx, tenantID, bytes))
}

// ReleaseStorageQuota refunds a ReserveStorageQuota charge.
func (s *TenantService) ReleaseStorageQuota(ctx context.Context, tenantID string, bytes int64) error {
	return s.store.ReleaseStorageQuota(ctx, tenantID, bytes)
}

// CheckDiskQuota refuses an inbound media download of bytes when
// the tenant's computed disk usage (SUM over tenant_media_inventory,
// spec D22/R-S2) plus bytes would exceed its plan's
// disk_quota_bytes — a separate field from storage_quota_bytes,
// which keeps counting outbound sent media only (R-S1). bytes is
// the size the message announces; 0 means unknown, in which case
// only an already-over-quota tenant is refused and the recorded
// actual size governs the next download. Advisory read: the
// guard's reservation (reserveDiskQuota) is the enforcement.
func (s *TenantService) CheckDiskQuota(ctx context.Context, tenantID string, bytes int64) error {
	plan, err := s.planForQuota(ctx, tenantID)
	if err != nil {
		return err
	}
	if plan.DiskQuotaBytes == 0 {
		return nil
	}
	used, err := s.store.TenantDiskUsage(ctx, tenantID)
	if err != nil {
		return err
	}
	if store.DecideBytesQuota(true, plan.DiskQuotaBytes, used, bytes) == store.QuotaExceeded {
		return &QuotaError{Resource: "disk", Limit: plan.DiskQuotaBytes, Current: store.SaturatingAdd(used, bytes)}
	}
	return nil
}

// GuardMediaDownload is the Lite decision behind GOWA's media-download
// guard hook (F-9: expired tenant → skip; spec D22 disk quota below).
// guard hook (spec D22/R-S3, D30 exception): cmd/rest.go registers it
// with pkg/utils, which consults it before any download bytes are
// written. The tenant is resolved from the receiving device and only
// that tenant's usage/quota is checked, so one tenant's overage never
// blocks another. A non-nil return skips the download; the message
// itself is still stored/delivered by the caller.
//
// Admission RESERVES the announced bytes (reserveDiskQuota): the
// download itself happens outside Lite, between this guard and
// RecordMediaDownload, so a bare check would let every concurrent
// download observe the same headroom and all land (check-then-act).
// The reservation is in-memory and per-process — Lite is a single
// binary over one SQLite file, and the hook API carries no token
// the recorder could present — so it bounds concurrent downloads
// within this process; it cannot see another process sharing the
// DB (not a supported deployment), a download announcing 0/unknown
// size reserves nothing, and an actual size larger than announced
// is only accounted when recorded. Those residuals are bounded by
// the recorded-usage check every later download still faces.
//
// Fail-open cases, logged: a device with no tenant mapping (standalone
// GOWA use — nothing to attribute, tenant_id is NOT NULL), a tenant
// with no plan (no quota configured, R-S5), and unexpected store
// errors. Only an authoritative over-quota decision refuses.
func (s *TenantService) GuardMediaDownload(ctx context.Context, deviceID string, sizeBytes int64) error {
	if deviceID == "" {
		return nil
	}
	tenantID, err := s.store.GetDeviceTenant(ctx, deviceID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		n := s.mediaGuardFailOpen.Add(1)
		log.Printf("lite disk quota: device %s tenant lookup failed, allowing download (fail-open #%d): %v", deviceID, n, err)
		return nil
	}
	// F-9 full stop: an expired tenant downloads no inbound media.
	// An authoritative expiry refuses; a lookup error keeps the
	// guard's fail-open contract (logged, download allowed).
	if err := checkTenantNotExpired(ctx, s.store, tenantID); err != nil {
		var expErr *TenantExpiredError
		if errors.As(err, &expErr) {
			log.Printf("lite expiry: skipping %d-byte download for expired tenant (device %s)", sizeBytes, deviceID)
			return expErr
		}
		n := s.mediaGuardFailOpen.Add(1)
		log.Printf("lite expiry: tenant check for device %s failed, allowing download (fail-open #%d): %v", deviceID, n, err)
		return nil
	}
	err = s.reserveDiskQuota(ctx, tenantID, sizeBytes)
	if err == nil || errors.Is(err, ErrNoPlan) {
		return nil
	}
	var qErr *QuotaError
	if errors.As(err, &qErr) {
		log.Printf("lite disk quota: skipping %d-byte download for tenant %s (device %s): %v",
			sizeBytes, tenantID, deviceID, qErr)
		return qErr
	}
	n := s.mediaGuardFailOpen.Add(1)
	log.Printf("lite disk quota: check for tenant %s failed, allowing download (fail-open #%d): %v", tenantID, n, err)
	return nil
}

// reserveDiskQuota decides admission against recorded usage PLUS
// outstanding guard reservations, and on admission records the
// reservation — decision and reservation under one lock, with the
// usage read inside it, so concurrent guards serialize and each
// sees the others' admitted bytes. The recorder releases the
// oldest reservation when the actual file lands (the hook carries
// no token to match on; FIFO is exact when announced == actual and
// self-corrects through recorded usage otherwise). A reservation
// whose download never records expires after diskReservationTTL.
func (s *TenantService) reserveDiskQuota(ctx context.Context, tenantID string, sizeBytes int64) error {
	plan, err := s.planForQuota(ctx, tenantID)
	if err != nil {
		return err // ErrNoPlan keeps the guard's fail-open contract
	}
	if plan.DiskQuotaBytes == 0 {
		return nil // unlimited: nothing to reserve against
	}
	s.diskMu.Lock()
	defer s.diskMu.Unlock()
	used, err := s.store.TenantDiskUsage(ctx, tenantID)
	if err != nil {
		return err
	}
	reserved := s.pruneDiskReservationsLocked(tenantID)
	committed := store.SaturatingAdd(used, reserved)
	if store.DecideBytesQuota(true, plan.DiskQuotaBytes, committed, sizeBytes) == store.QuotaExceeded {
		return &QuotaError{
			Resource: "disk", Limit: plan.DiskQuotaBytes,
			Current: store.SaturatingAdd(committed, sizeBytes),
		}
	}
	if sizeBytes > 0 {
		s.diskReservations[tenantID] = append(s.diskReservations[tenantID], diskReservation{
			bytes: sizeBytes, expires: s.now().Add(s.diskReservationTTL),
		})
	}
	return nil
}

// pruneDiskReservationsLocked drops expired reservations for the
// tenant and returns the still-outstanding reserved bytes.
// Callers hold diskMu.
func (s *TenantService) pruneDiskReservationsLocked(tenantID string) int64 {
	now := s.now()
	kept := s.diskReservations[tenantID][:0]
	var total int64
	for _, r := range s.diskReservations[tenantID] {
		if now.Before(r.expires) {
			kept = append(kept, r)
			total = store.SaturatingAdd(total, r.bytes)
		}
	}
	if len(kept) == 0 {
		delete(s.diskReservations, tenantID)
	} else {
		s.diskReservations[tenantID] = kept
	}
	return total
}

// RecordMediaDownload records one successfully downloaded media file in
// the receiving device's tenant inventory (spec D22/R-S2). Registered
// with pkg/utils beside GuardMediaDownload. Unknown devices record
// nothing. A record failure is returned for the caller to log; it never
// undoes the download. The tenant's oldest guard reservation is
// released in the same critical section as the inventory write, so
// a concurrent guard never counts both the reservation and the
// recorded file (or neither).
func (s *TenantService) RecordMediaDownload(ctx context.Context, deviceID, path string, sizeBytes int64) error {
	if deviceID == "" {
		return nil
	}
	tenantID, err := s.store.GetDeviceTenant(ctx, deviceID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	s.diskMu.Lock()
	defer s.diskMu.Unlock()
	if err := s.store.RecordTenantMedia(ctx, tenantID, path, sizeBytes); err != nil {
		return err
	}
	s.pruneDiskReservationsLocked(tenantID)
	if queue := s.diskReservations[tenantID]; len(queue) > 0 {
		queue = queue[1:]
		if len(queue) == 0 {
			delete(s.diskReservations, tenantID)
		} else {
			s.diskReservations[tenantID] = queue
		}
	}
	return nil
}

// ValidateTenantSession validates a tenant for session use: the tenant
// must exist and must not be expired (spec D18/R-T6). It never deletes
// anything — an expired tenant's data stays until renewed.
func (s *TenantService) ValidateTenantSession(ctx context.Context, tenantID string) error {
	return checkTenantNotExpired(ctx, s.store, tenantID)
}

// ValidateUserSession validates the tenant of the user owning a session
// (what PR3's login/session check calls). An inactive user is refused
// whatever the role; an active platform super-admin has no tenant and
// always passes.
func (s *TenantService) ValidateUserSession(ctx context.Context, userID int64) error {
	user, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	// Deactivation applies to every role, super-admin included: the
	// IsActive check runs BEFORE the super-admin bypass (fix round 1,
	// Finding 3 — a deactivated super-admin must not pass validation).
	if !user.IsActive {
		return fmt.Errorf("%w: user %d is inactive", ErrSessionInvalid, userID)
	}
	if user.Role == "super_admin" {
		return nil
	}
	if user.TenantID == nil {
		return fmt.Errorf("%w: user %d has no tenant", ErrSessionInvalid, userID)
	}
	return s.ValidateTenantSession(ctx, *user.TenantID)
}

// PlanService owns plan CRUD.
type PlanService struct {
	store *store.Store
}

// NewPlanService builds a PlanService over a Lite store.
func NewPlanService(s *store.Store) *PlanService { return &PlanService{store: s} }

// CreatePlan creates a plan (ID generated when empty). Limits must not be
// negative; a zero limit means UNLIMITED for that resource (coordinator
// ruling, fix round 1, Finding 2).
// validatePlan checks a plan payload (limits + landing display
// fields, spec D-L3) and normalizes the price fields in place:
// period trimmed/lowercased, currency trimmed/uppercased.
func validatePlan(p *store.Plan) error {
	if strings.TrimSpace(p.Name) == "" {
		return &ValidationError{Msg: "plan name is required"}
	}
	if p.MaxDevices < 0 || p.MaxUsers < 0 || p.StorageQuotaBytes < 0 || p.DiskQuotaBytes < 0 || p.DurationDays < 0 {
		return &ValidationError{Msg: "plan limits must not be negative"}
	}
	if err := validateBlastPlan(p); err != nil {
		return err
	}
	if p.PriceAmount < 0 {
		return &ValidationError{Msg: "price_amount must not be negative"}
	}
	if p.SortOrder < 0 {
		return &ValidationError{Msg: "sort_order must not be negative"}
	}
	p.PricePeriod = strings.ToLower(strings.TrimSpace(p.PricePeriod))
	switch p.PricePeriod {
	case "", "month", "year", "once":
	default:
		return &ValidationError{Msg: "price_period must be month, year, once, or empty"}
	}
	p.PriceCurrency = strings.ToUpper(strings.TrimSpace(p.PriceCurrency))
	if len([]rune(p.PriceCurrency)) > 16 {
		return &ValidationError{Msg: "price_currency is too long (max 16 characters)"}
	}
	return nil
}

func (s *PlanService) CreatePlan(ctx context.Context, p *store.Plan) (*store.Plan, error) {
	if err := validatePlan(p); err != nil {
		return nil, err
	}
	return s.store.CreatePlan(ctx, p)
}

// GetPlan returns one plan by ID, or store.ErrNotFound.
func (s *PlanService) GetPlan(ctx context.Context, id string) (*store.Plan, error) {
	return s.store.GetPlan(ctx, id)
}

// ListPlans returns all plans ordered by name.
func (s *PlanService) ListPlans(ctx context.Context) ([]*store.Plan, error) {
	return s.store.ListPlans(ctx)
}

// UpdatePlan rewrites a plan's limits (matched by ID).
func (s *PlanService) UpdatePlan(ctx context.Context, id string, p *store.Plan) (*store.Plan, error) {
	if err := validatePlan(p); err != nil {
		return nil, err
	}
	existing, err := s.store.GetPlan(ctx, id)
	if err != nil {
		return nil, err
	}
	existing.Name = p.Name
	existing.MaxDevices = p.MaxDevices
	existing.MaxUsers = p.MaxUsers
	existing.StorageQuotaBytes = p.StorageQuotaBytes
	existing.DiskQuotaBytes = p.DiskQuotaBytes
	existing.DurationDays = p.DurationDays
	existing.NameAR = p.NameAR
	existing.NameEN = p.NameEN
	existing.FeaturesAR = p.FeaturesAR
	existing.FeaturesEN = p.FeaturesEN
	existing.PriceAmount = p.PriceAmount
	existing.PriceCurrency = p.PriceCurrency
	existing.PricePeriod = p.PricePeriod
	existing.VisibleOnLanding = p.VisibleOnLanding
	existing.SortOrder = p.SortOrder
	existing.IsTrial = p.IsTrial
	existing.BlastEnabled = p.BlastEnabled
	existing.BlastDailyCapPerDevice = p.BlastDailyCapPerDevice
	existing.BlastDailyCapTenant = p.BlastDailyCapTenant
	existing.BlastMaxRecipientsPerCampaign = p.BlastMaxRecipientsPerCampaign
	if err := s.store.UpdatePlan(ctx, existing); err != nil {
		return nil, err
	}
	return existing, nil
}

// DeletePlan removes a plan. The store refuses while any tenant still
// references it.
func (s *PlanService) DeletePlan(ctx context.Context, id string) error {
	return s.store.DeletePlan(ctx, id)
}

// GetTrialSettings returns the platform trial settings (spec D-L4).
// Super-admin only — enforced by the /api/admin route guard; there
// is no tenant-scoped path to these values.
func (s *PlanService) GetTrialSettings(ctx context.Context) (*store.TrialSettings, error) {
	return s.store.GetTrialSettings(ctx)
}

// UpdateTrialSettings validates and saves the platform trial
// settings. Changes affect NEW trials only (existing trial tenants
// keep their snapshot plan — see store.CreateTrialPlanSnapshot).
// Quota 0 = unlimited, the existing plan convention; an enabled
// trial must have a positive duration.
func (s *PlanService) UpdateTrialSettings(ctx context.Context, ts *store.TrialSettings) (*store.TrialSettings, error) {
	if ts.DurationDays < 0 || ts.MaxDevices < 0 || ts.MaxUsers < 0 ||
		ts.StorageQuotaBytes < 0 || ts.DiskQuotaBytes < 0 {
		return nil, &ValidationError{Msg: "trial settings must not be negative"}
	}
	if ts.Enabled && ts.DurationDays == 0 {
		return nil, &ValidationError{Msg: "duration_days must be at least 1 when trial is enabled"}
	}
	if ts.DurationDays > store.MaxTrialDurationDays {
		return nil, &ValidationError{Msg: "duration_days must not exceed 3650"}
	}
	if err := s.store.UpdateTrialSettings(ctx, ts); err != nil {
		return nil, err
	}
	return ts, nil
}

// SnapshotTrialPlan materializes the current trial terms as a new
// per-signup snapshot plan row (spec D-L8; mechanism documented on
// store.CreateTrialPlanSnapshot). Landing PR2's signup flow assigns
// the returned plan to the new trial tenant with expiry
// now+DurationDays. Refuses with ErrTrialDisabled while the owner
// has trials turned off, so a disabled trial can never materialize.
func (s *PlanService) SnapshotTrialPlan(ctx context.Context) (*store.Plan, error) {
	ts, err := s.store.GetTrialSettings(ctx)
	if err != nil {
		return nil, err
	}
	if !ts.Enabled {
		return nil, ErrTrialDisabled
	}
	return s.store.CreateTrialPlanSnapshot(ctx, ts)
}
