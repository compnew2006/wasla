package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/jobs"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
)

// Schedules (PR7): Lite's schedules + inbox-schedules routes
// (server/routes/schedules.ts, server/routes/inbox-schedules.ts) over
// GOWA's ScheduleService (jobs.Scheduler adapter). The gateway rows
// live in GOWA's chat storage; Lite owns only the ownership rows
// (store/schedules.go), the Lite input validation, tenancy, the
// recreate-then-cancel reschedule, and WS broadcast.
//
// Permission checks (schedules:read/write/manage) are enforced by
// PR9's RBAC middleware — until then the routes sit behind RequireAuth
// like PR4–PR6, and this service enforces Lite's OWNERSHIP rule
// (P0-2): an agent manages only their own schedules; admins and
// supervisors (chats:view_all) manage all. All seeded roles carry
// schedules:manage, so the ownership rule is the operative gate in
// this PR.
//
// Tenancy (spec D15/D16/R-T4): schedules are tenant-owned through
// the device→tenant mapping (ResolveDevice 404s cross-tenant before
// any gateway call) and every ownership row is tenant-scoped; a
// cross-tenant schedule read is a 404, never a 403.
//
// Deviations from Lite recorded here (see the task report):
//   - GOWA has no PATCH schedule endpoint, so PATCH always takes the
//     recreate-then-cancel path Lite only uses as a fallback.
//   - The deleted-chat tombstone check (CHAT_DELETED) and the
//     content-redaction reply belong to PR12 (deleted_chats /
//     chat-lifecycle access tables do not exist yet).
//   - scheduled_at must be RFC3339 (GOWA's rule); Lite accepted more
//     timestamp shapes.
//
// Delivery semantics (F-19): schedules are AT-LEAST-ONCE. The
// gateway row and the Lite ownership row cannot commit atomically
// (different stores), and reschedule is recreate-then-cancel, so a
// crash/failure between steps can leave a duplicate or an
// admin-only orphan — never a silently lost schedule. Ownership
// recording is a condition of success: create rolls the gateway
// schedule back when ownership cannot be recorded, reschedule
// rolls back when the recreated schedule cannot be re-paused or
// the old one cannot be cancelled, and every partial failure
// answers an explicit error naming the ids involved instead of
// swallowing the ownership error.

// ErrForbidden is returned when the caller may not manage a schedule
// (ownership rule). The handler maps it to 403 FORBIDDEN.
var ErrForbidden = errors.New("lite service: forbidden")

// ScheduleBackend is the GOWA schedule surface the lite service needs:
// jobs.Scheduler (embedded) or remoteScheduleBackend (remote gateway)
// in production, a fake in tests.
type ScheduleBackend interface {
	CreateText(ctx context.Context, deviceID, phone, message string, opts domainSend.ScheduleOptions) (domainSend.GenericResponse, error)
	CreateMedia(ctx context.Context, deviceID, phone string, media jobs.MediaScheduleInput, opts domainSend.ScheduleOptions) (domainSend.GenericResponse, error)
	List(ctx context.Context, deviceID string, filter domainSend.ScheduleFilter) (domainSend.ScheduleListResponse, error)
	Get(ctx context.Context, deviceID, id string) (*domainSend.Schedule, error)
	Pause(ctx context.Context, deviceID, id string) error
	Resume(ctx context.Context, deviceID, id string) error
	Cancel(ctx context.Context, deviceID, id string) error
}

// CreateScheduleInput is a validated Lite schedule create (Lite
// ScheduleInputBody + validateAndBuildSchedulePayload).
type CreateScheduleInput struct {
	Phone           string
	Message         string
	ScheduledAt     string
	Timezone        string
	Recurrence      string
	Weekdays        []int
	DayOfMonth      int
	EndAt           string
	OccurrenceLimit int
}

// MediaScheduleUpload is one scheduled media send: the multipart file
// plus its metadata (Lite's multer `file` field, 20 MiB cap).
type MediaScheduleUpload struct {
	File     *multipart.FileHeader
	Filename string
	MIMEType string
	Caption  string
}

// AnnotatedSchedule is a GOWA schedule plus Lite's can_manage flag
// (and, for the all-devices chat scan, the device it came from).
type AnnotatedSchedule struct {
	domainSend.Schedule
	CanManage  bool   `json:"can_manage"`
	DeviceID   string `json:"device_id,omitempty"`
	DeviceName string `json:"device_name,omitempty"`
}

// ScheduleList is a Lite schedule list envelope (GOWA's
// ScheduleListResponse shape + can_manage annotation). ContentRedacted
// is Lite inbox-schedules.ts:193: a caller without chat-content
// access gets an empty list with the redaction reason, never the
// schedule messages.
type ScheduleList struct {
	Data            []AnnotatedSchedule `json:"data"`
	Pagination      pagination.Metadata `json:"pagination"`
	ContentRedacted bool                `json:"content_redacted,omitempty"`
	RedactionReason string              `json:"redaction_reason,omitempty"`
}

// ScheduleService serves Lite schedules for one tenant's devices.
type ScheduleService struct {
	st        *store.Store
	devices   *DeviceService
	scheduler ScheduleBackend
	hub       ws.Broadcaster
}

// NewScheduleService builds the service. scheduler is the embedded
// backend (jobs.Scheduler); hub may be nil (no WS broadcast).
func NewScheduleService(st *store.Store, devices *DeviceService, scheduler ScheduleBackend, hub ws.Broadcaster) *ScheduleService {
	svc := &ScheduleService{st: st, devices: devices, scheduler: scheduler, hub: hub}
	svc.startScheduleGuard()
	return svc
}

// CancelSchedulesOutsideCreatorGrant is the schedule fire guard
// (grant parity PR-B): a schedule created while its creator held
// the device grant must not fire after that grant is revoked (or
// the creator is deactivated/deleted). The durable worker is
// GOWA's and offers no lite hook at fire time (D30), so lite
// cancels such schedules ahead of firing: every ownership row is
// re-checked against its creator's CURRENT grant on the resolved
// (connection, device) pair, and a schedule outside it is
// cancelled on its backend and its ownership row dropped.
// Schedules with no ownership row cannot be attributed to a
// creator and are left alone (admin-only, as before). Returns how
// many schedules were cancelled. One row's failure never stops
// the sweep; the row is retried next round.
func (s *ScheduleService) CancelSchedulesOutsideCreatorGrant(ctx context.Context) (int, error) {
	rows, err := s.st.ListAllScheduleOwnership(ctx)
	if err != nil {
		return 0, err
	}
	cancelled := 0
	for _, row := range rows {
		// F-9 full stop: a schedule belonging to an expired tenant
		// is cancelled ahead of firing, same as a revoked grant —
		// the GOWA worker has no lite fire-time hook (D30), so the
		// sweep is the gate. A tenant lookup error keeps the row
		// (never cancel on a transient failure).
		expired := false
		if err := checkTenantNotExpired(ctx, s.st, row.TenantID); err != nil {
			var expErr *TenantExpiredError
			if errors.As(err, &expErr) {
				expired = true
			} else {
				continue
			}
		}
		if !expired && s.scheduleCreatorStillGranted(ctx, row) {
			continue
		}
		tctx := WithTenant(ctx, row.TenantID, false)
		t, err := s.resolveTarget(tctx, row.DeviceID, row.ConnectionID)
		if err != nil {
			// Device gone/unresolvable in its tenant: nothing can
			// fire from lite's side; keep the row for a later round
			// (a transient gateway resolution failure must not
			// silently drop the guard).
			continue
		}
		if err := t.backend.Cancel(ctx, t.backendDeviceID, row.ScheduleID); err != nil {
			// Drop the row only on definitive evidence the schedule
			// can no longer fire: Get succeeds and shows a terminal
			// status, or Get definitively reports not-found
			// (embedded ErrScheduledSendNotFound, remote 404). Any
			// other Get outcome — a transient backend/gateway
			// failure, or a nil schedule with no error — keeps the
			// row so the next sweep retries the cancel; deleting
			// here would silently disarm the fire guard while the
			// schedule may still be active.
			cur, gerr := t.backend.Get(ctx, t.backendDeviceID, row.ScheduleID)
			if scheduleDefinitivelyNotFound(gerr) ||
				(gerr == nil && cur != nil &&
					(cur.Status == "cancelled" || cur.Status == "completed" || cur.Status == "failed")) {
				if err := s.st.DeleteScheduleOwnership(ctx, row.TenantID, row.ScheduleID, row.ConnectionID); err != nil {
					log.Printf("[schedules] sweep: ownership delete failed for %s (retried next round): %v", row.ScheduleID, err)
				}
			}
			continue
		}
		if err := s.st.DeleteScheduleOwnership(ctx, row.TenantID, row.ScheduleID, row.ConnectionID); err != nil {
			log.Printf("[schedules] sweep: ownership delete failed for %s (retried next round): %v", row.ScheduleID, err)
		}
		s.broadcastSchedule(t, row.DeviceID, "cancel", row.ChatJID)
		cancelled++
	}
	// F-9: ownership rows only cover Lite-created schedules. An
	// unowned schedule (created on the GOWA surface before Lite
	// owned the device) on an expired tenant's embedded device
	// must not fire either, so sweep the expired tenants' devices
	// directly and cancel everything still active or paused.
	cancelled += s.cancelExpiredTenantDeviceSchedules(ctx)
	return cancelled, nil
}

// cancelExpiredTenantDeviceSchedules cancels every active/paused
// schedule on every embedded device of every expired tenant
// (F-9). One device's failure never stops the sweep; the next
// round retries. Remote-gateway schedules always carry a Lite
// ownership row (created through Lite), so the ownership loop
// above covers them.
func (s *ScheduleService) cancelExpiredTenantDeviceSchedules(ctx context.Context) int {
	tenants, err := s.st.ListTenants(ctx)
	if err != nil {
		return 0
	}
	cancelled := 0
	for _, tenant := range tenants {
		if tenant.ExpiresAt == nil || !time.Now().After(*tenant.ExpiresAt) {
			continue
		}
		mappings, err := s.st.ListDevicesByTenant(ctx, tenant.ID)
		if err != nil {
			continue
		}
		for _, mapping := range mappings {
			tctx := WithTenant(ctx, tenant.ID, false)
			t, err := s.resolveTarget(tctx, mapping.DeviceID, "")
			if err != nil {
				continue
			}
			for _, status := range []string{"active", "paused"} {
				for {
					list, err := t.backend.List(ctx, t.backendDeviceID,
						domainSend.ScheduleFilter{Status: status, Limit: 100})
					if err != nil || len(list.Data) == 0 {
						break
					}
					progress := false
					for _, item := range list.Data {
						if err := t.backend.Cancel(ctx, t.backendDeviceID, item.ID); err != nil {
							continue
						}
						if err := s.st.DeleteScheduleOwnership(ctx, tenant.ID, item.ID, t.connectionID); err != nil {
							log.Printf("[schedules] sweep: ownership delete failed for %s (retried next round): %v", item.ID, err)
						}
						progress = true
						cancelled++
					}
					if !progress {
						break // backend refusing: retry next sweep, never spin
					}
				}
			}
		}
	}
	return cancelled
}

// scheduleDefinitivelyNotFound reports whether a backend Get error
// proves the schedule no longer exists: the embedded backend's
// ErrScheduledSendNotFound, or a remote gateway's 404 (surfaced as
// GatewayError with Status 404). Every other error is treated as
// transient by the fire-guard sweep.
func scheduleDefinitivelyNotFound(err error) bool {
	if errors.Is(err, pkgError.ErrScheduledSendNotFound) {
		return true
	}
	var gwErr *GatewayError
	return errors.As(err, &gwErr) && gwErr.Status == http.StatusNotFound
}

// scheduleCreatorStillGranted reports whether the schedule's
// creator may still use its device: the creator must exist, be
// active, belong to the row's tenant (or be the super-admin), and
// hold a grant covering the resolved pair. A grant-load failure
// counts as NOT granted (F-5 fail-closed: an unreadable grant must
// never read as the empty, unrestricted one — the sweep then tries
// to cancel, and if device resolution is down too the row is kept
// and retried next round). Device-resolution failure alone still
// counts as granted (fail-safe: never cancel on a transient
// lookup error — the next sweep re-checks).
func (s *ScheduleService) scheduleCreatorStillGranted(ctx context.Context, row store.ScheduleOwnershipRow) bool {
	creator, err := s.st.GetUserByID(ctx, row.CreatedByUserID)
	if err != nil {
		// Deleted creator: no one is authorized for this schedule
		// any more. A transient lookup error fails safe (keep).
		return !errors.Is(err, store.ErrNotFound)
	}
	if !creator.IsActive {
		return false
	}
	if creator.TenantID != nil && *creator.TenantID != row.TenantID {
		return false
	}
	su, err := s.st.SessionUserForUser(ctx, creator)
	if err != nil {
		// F-5 fail-closed: the creator's grant (or role) could not
		// be loaded, so authorization is unproven — never treat it
		// as the empty, unrestricted grant.
		return false
	}
	if len(su.AllowedDevicePairs) == 0 {
		return true // unrestricted: no resolution needed
	}
	tctx := WithTenant(ctx, row.TenantID, false)
	t, err := s.resolveTarget(tctx, row.DeviceID, row.ConnectionID)
	if err != nil {
		return true
	}
	return deviceGrantAllows(su, t.target.ConnectionID, t.target.StorageID)
}

// --- Lite input validation (schedule-service.ts) ---

// validateScheduleInput mirrors Lite's validateAndBuildSchedulePayload:
// phone + message required (unless allowEmptyMessage, i.e. a media
// schedule), scheduled_at required and more than 30s in the future,
// recurrence in {once,daily,weekly,monthly}, weekdays 0-6, day_of_month
// 1-31, end_at after scheduled_at, occurrence_limit positive, and a
// recurrence must end (end_at or occurrence_limit, Lite P1-21).
// GOWA's own validation (RFC3339, timezone required, weekly needs
// weekdays, monthly needs day_of_month) still runs underneath and its
// errors are converted by convertGowaError.
func validateScheduleInput(input CreateScheduleInput, allowEmptyMessage bool, now time.Time) (domainSend.ScheduleOptions, error) {
	phone := strings.TrimSpace(input.Phone)
	message := strings.TrimSpace(input.Message)
	scheduledAtRaw := strings.TrimSpace(input.ScheduledAt)
	if phone == "" {
		return domainSend.ScheduleOptions{}, &ValidationError{Msg: "phone is required"}
	}
	// F-20: a bare number starting with 0 is a local number without
	// its country code — scheduling to it messages a different
	// person. Reject before any gateway call (mirrors Lite
	// normalizeWhatsAppJid).
	if !strings.Contains(phone, "@") && strings.HasPrefix(digitsOf(phone), "0") {
		return domainSend.ScheduleOptions{}, &ValidationError{Msg: "phone must include the country code without a leading 0"}
	}
	if message == "" && !allowEmptyMessage {
		return domainSend.ScheduleOptions{}, &ValidationError{Msg: "message is required"}
	}
	if scheduledAtRaw == "" {
		return domainSend.ScheduleOptions{}, &ValidationError{Msg: "scheduled_at is required"}
	}
	scheduledAt, err := time.Parse(time.RFC3339, scheduledAtRaw)
	if err != nil {
		return domainSend.ScheduleOptions{}, &ValidationError{Msg: "scheduled_at must be an RFC3339 timestamp"}
	}
	if !scheduledAt.After(now.Add(30 * time.Second)) {
		return domainSend.ScheduleOptions{}, &ValidationError{Msg: "scheduled_at must be more than 30 seconds in the future"}
	}
	recurrence := strings.ToLower(strings.TrimSpace(input.Recurrence))
	if recurrence == "" {
		recurrence = "once"
	}
	switch recurrence {
	case "once", "daily", "weekly", "monthly":
	default:
		return domainSend.ScheduleOptions{}, &ValidationError{Msg: "recurrence must be once, daily, weekly, or monthly"}
	}
	weekdays := make([]int, 0, len(input.Weekdays))
	seen := map[int]bool{}
	for _, d := range input.Weekdays {
		if d < 0 || d > 6 || seen[d] {
			continue
		}
		seen[d] = true
		weekdays = append(weekdays, d)
	}
	if len(input.Weekdays) > 0 && len(weekdays) == 0 {
		return domainSend.ScheduleOptions{}, &ValidationError{Msg: "weekdays must contain values from 0 to 6"}
	}
	if input.DayOfMonth != 0 && (input.DayOfMonth < 1 || input.DayOfMonth > 31) {
		return domainSend.ScheduleOptions{}, &ValidationError{Msg: "day_of_month must be between 1 and 31"}
	}
	endAtRaw := strings.TrimSpace(input.EndAt)
	if endAtRaw != "" {
		endAt, err := time.Parse(time.RFC3339, endAtRaw)
		if err != nil {
			return domainSend.ScheduleOptions{}, &ValidationError{Msg: "end_at must be an RFC3339 timestamp"}
		}
		if !endAt.After(scheduledAt) {
			return domainSend.ScheduleOptions{}, &ValidationError{Msg: "end_at must be after scheduled_at"}
		}
	}
	if input.OccurrenceLimit < 0 {
		return domainSend.ScheduleOptions{}, &ValidationError{Msg: "occurrence_limit must be a positive integer"}
	}
	if recurrence != "once" && endAtRaw == "" && input.OccurrenceLimit == 0 {
		return domainSend.ScheduleOptions{}, &ValidationError{Msg: "recurrence requires an end date or an occurrence limit"}
	}
	return domainSend.ScheduleOptions{
		ScheduledAt:     scheduledAtRaw,
		Timezone:        strings.TrimSpace(input.Timezone),
		Recurrence:      recurrence,
		Weekdays:        weekdays,
		DayOfMonth:      input.DayOfMonth,
		EndAt:           endAtRaw,
		OccurrenceLimit: input.OccurrenceLimit,
	}, nil
}

// normalizePhoneSearch mirrors Lite's normalizePhoneQueryForGowa:
// Arabic-Indic digits to ASCII, phone-like queries stripped of
// spaces/+/()/-, leading zeros stripped.
func normalizePhoneSearch(raw string) string {
	s := strings.Map(arabicDigitToASCII, strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	phoneLike := true
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r == ' ' || r == '+' || r == '(' || r == ')' || r == '-' || r == '.') {
			phoneLike = false
			break
		}
	}
	if phoneLike {
		s = strings.Map(func(r rune) rune {
			if r == ' ' || r == '+' || r == '(' || r == ')' || r == '-' || r == '.' {
				return -1
			}
			return r
		}, s)
		if len(s) > 1 && s[0] == '0' {
			if stripped := strings.TrimLeft(s, "0"); len(stripped) >= 3 {
				return stripped
			}
		}
	}
	return s
}

func arabicDigitToASCII(r rune) rune {
	switch {
	case r >= '٠' && r <= '٩':
		return '0' + (r - '٠')
	case r >= '۰' && r <= '۹':
		return '0' + (r - '۰')
	default:
		return r
	}
}

// digitsOf strips everything but ASCII digits (Lite schedule-ownership
// digitsOf).
func digitsOf(s string) string {
	var b strings.Builder
	for _, r := range strings.Map(arabicDigitToASCII, s) {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// normalizeWhatsAppJID turns a recipient phone into a chat JID (Lite
// normalizeWhatsAppJid, minimal form): a value that already carries a
// domain is kept; a bare phone becomes <digits>@s.whatsapp.net.
func normalizeWhatsAppJID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "@") {
		return raw
	}
	digits := digitsOf(raw)
	if strings.HasPrefix(digits, "0") {
		// F-20: local number without country code — no honest JID.
		return ""
	}
	return digits + "@s.whatsapp.net"
}

// recipientMatchesChatJID reports whether a schedule's recipient phone
// is the chat JID (Lite recipientMatchesChatJid): digit equality on
// the JID's local part.
func recipientMatchesChatJID(phone, chatJID string) bool {
	local := chatJID
	if at := strings.Index(local, "@"); at != -1 {
		local = local[:at]
	}
	if i := strings.Index(local, ":"); i != -1 {
		local = local[:i]
	}
	a, b := digitsOf(phone), digitsOf(local)
	return a != "" && a == b
}

// convertGowaError maps GOWA schedule errors onto lite errors:
// ErrScheduledSendNotFound → store.ErrNotFound (404, spec R-T4);
// pkgError.ValidationError → *ValidationError (400). Anything else
// passes through.
// convertGowaResult is convertGowaError for (value, error) embedded
// usecase calls (group member/photo parity, Instinct #226 caveat).
func convertGowaResult[T any](v T, err error) (T, error) {
	return v, convertGowaError(err)
}

func convertGowaError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pkgError.ErrScheduledSendNotFound) {
		return store.ErrNotFound
	}
	var validationErr pkgError.ValidationError
	if errors.As(err, &validationErr) {
		return &ValidationError{Msg: validationErr.Error()}
	}
	return err
}

// --- backend resolution ---

// scheduleTarget is a resolved device plus the backend that serves its
// schedules and the device id that backend expects.
type scheduleTarget struct {
	tenantID        string
	isSuperAdmin    bool
	target          *ResolvedDevice
	backend         ScheduleBackend
	backendDeviceID string
	connectionID    string
}

func (s *ScheduleService) resolveTarget(ctx context.Context, deviceID, connectionID string) (*scheduleTarget, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	t := &scheduleTarget{tenantID: tenantID, isSuperAdmin: isSuper, target: target, connectionID: target.ConnectionID}
	if target.Embedded {
		t.backend = s.scheduler
		t.backendDeviceID = target.StorageID
	} else {
		t.backend = &remoteScheduleBackend{client: target.Client}
		t.backendDeviceID = target.GatewayID
	}
	return t, nil
}

// assertGrant binds the device grant on one resolved schedule
// target (grant parity PR-B): tenancy already resolved in
// resolveTarget (cross-tenant → 404), then the grant — empty
// allow-list unrestricted, scoped grant exact (connection, device),
// bare grant the device on any connection, nil actor fails closed,
// no supervisor bypass (assertDeviceGrant semantics).
func (s *ScheduleService) assertGrant(user *store.SessionUser, t *scheduleTarget) error {
	return assertDeviceGrant(user, t.target.ConnectionID, t.target.StorageID)
}

// ownershipTenant is the tenant an ownership row is stamped with: the
// caller's tenant, or — for the platform super-admin, who has none —
// the device's owning tenant. "" means "do not record" (fail closed).
func (s *ScheduleService) ownershipTenant(ctx context.Context, t *scheduleTarget, deviceID string) string {
	if !t.isSuperAdmin {
		return t.tenantID
	}
	if dt, err := s.st.GetDeviceTenant(ctx, t.target.StorageID); err == nil && dt != "" {
		return dt
	}
	if dt, err := s.st.GetDeviceTenant(ctx, deviceID); err == nil && dt != "" {
		return dt
	}
	return ""
}

// --- ownership policy (Lite canManageSchedule) ---

func isScheduleSupervisor(user *store.SessionUser) bool {
	// F-14 default-deny: the platform super-admin supervises no
	// tenant's schedules (R20); tenant admins/supervisors only.
	if user == nil || user.IsSuperAdmin {
		return false
	}
	if user.RoleSlug == "admin" {
		return true
	}
	if user.User != nil && user.User.Role == "admin" {
		return true
	}
	for _, p := range user.Permissions {
		if p == "chats:view_all" {
			return true
		}
	}
	return false
}

// canManage reports whether the user may pause/resume/cancel/reschedule
// one schedule: supervisors manage all; anyone else only their own
// (an unowned schedule — no row — is admin-only, fail closed).
func (s *ScheduleService) canManage(ctx context.Context, t *scheduleTarget, user *store.SessionUser, deviceID, scheduleID string) (bool, error) {
	if isScheduleSupervisor(user) {
		return true, nil
	}
	if user == nil || user.User == nil || scheduleID == "" {
		return false, nil
	}
	ownerTenant := s.ownershipTenant(ctx, t, deviceID)
	if ownerTenant == "" {
		return false, nil
	}
	owner, err := s.st.GetScheduleOwnership(ctx, ownerTenant, t.connectionID, scheduleID, deviceID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return owner.CreatedByUserID == user.User.ID, nil
}

func (s *ScheduleService) annotate(ctx context.Context, t *scheduleTarget, user *store.SessionUser, deviceID string, items []domainSend.Schedule) []AnnotatedSchedule {
	out := make([]AnnotatedSchedule, 0, len(items))
	if len(items) == 0 {
		return out
	}
	supervisor := isScheduleSupervisor(user)
	var owners map[string]int64
	var guard map[string]bool
	if ownerTenant := s.ownershipTenant(ctx, t, deviceID); ownerTenant != "" {
		guard, _ = s.st.ListScheduleGuardByDevice(ctx, ownerTenant, t.connectionID, deviceID)
		if !supervisor {
			owners, _ = s.st.ListScheduleOwnersByDevice(ctx, ownerTenant, t.connectionID, deviceID)
		}
	}
	userID := int64(0)
	if user != nil && user.User != nil {
		userID = user.User.ID
	}
	for _, item := range items {
		// Execution guard: held-paused reads active; only a user
		// pause reads paused.
		if item.Status == "paused" {
			if userPaused, owned := guard[item.ID]; owned && !userPaused {
				item.Status = "active"
			}
		}
		ann := AnnotatedSchedule{Schedule: item}
		if supervisor {
			ann.CanManage = true
		} else if owners != nil {
			ann.CanManage = owners[item.ID] == userID
		}
		out = append(out, ann)
	}
	return out
}

// recordCreatedOwnership stamps the creator row for a just-created
// schedule and returns its id. F-19: ownership is a condition of
// success — an unrecordable row (store error, undeterminable id,
// no owning tenant) is an error the caller rolls back on, never a
// silently admin-only orphan. (Lite's recordCreatedScheduleOwnership
// never threw; that is the gap this closes.)
func (s *ScheduleService) recordCreatedOwnership(ctx context.Context, t *scheduleTarget, deviceID string, user *store.SessionUser, phone, message, scheduledAt string, resp domainSend.GenericResponse) (string, error) {
	if user == nil || user.User == nil {
		return "", fmt.Errorf("lite service: schedule created without a creator to own it")
	}
	ownerTenant := s.ownershipTenant(ctx, t, deviceID)
	if ownerTenant == "" {
		return "", fmt.Errorf("lite service: schedule created on a device with no owning tenant")
	}
	scheduleID := strings.TrimSpace(resp.ScheduleID)
	if scheduleID == "" {
		scheduleID = s.resolveCreatedScheduleID(ctx, t, phone, message, scheduledAt)
		if scheduleID == "" {
			return "", fmt.Errorf("lite service: created schedule id could not be determined")
		}
	}
	chatJID := normalizeWhatsAppJID(phone)
	if err := s.st.RecordScheduleOwnership(ctx, ownerTenant, t.connectionID, scheduleID, deviceID, user.User.ID, agentDisplayName(user.User), chatJID); err != nil {
		return scheduleID, err
	}
	return scheduleID, nil
}

// resolveCreatedScheduleID is Lite's findCreatedScheduleByListMatch:
// list the device's schedules and match phone + scheduled_at + message
// created within ~60s. Exactly one unambiguous match wins.
func (s *ScheduleService) resolveCreatedScheduleID(ctx context.Context, t *scheduleTarget, phone, message, scheduledAt string) string {
	phoneDigits := digitsOf(phone)
	scheduled, err := time.Parse(time.RFC3339, scheduledAt)
	if err != nil || phoneDigits == "" || strings.TrimSpace(message) == "" {
		return ""
	}
	list, err := t.backend.List(ctx, t.backendDeviceID, domainSend.ScheduleFilter{Search: phoneDigits, Limit: 100})
	if err != nil {
		return ""
	}
	now := time.Now().UTC()
	var match string
	matches := 0
	for _, item := range list.Data {
		if digitsOf(item.Phone) != phoneDigits {
			continue
		}
		if !item.ScheduledAt.Equal(scheduled) {
			continue
		}
		if strings.TrimSpace(item.Summary) != strings.TrimSpace(message) {
			continue
		}
		if item.CreatedAt.After(now.Add(5*time.Second)) || now.Sub(item.CreatedAt) > time.Minute {
			continue
		}
		match, matches = item.ID, matches+1
	}
	if matches != 1 {
		return ""
	}
	return match
}

// broadcastSchedule sends a SCHEDULE_UPDATED frame to the tenant's WS
// subscribers (Lite createScheduleViaGowa / executeScheduleAction).
func (s *ScheduleService) broadcastSchedule(t *scheduleTarget, deviceID, action, chatJID string) {
	if s.hub == nil {
		return
	}
	result := map[string]any{}
	if chatJID != "" {
		result["chat_jid"] = chatJID
	}
	s.hub.Broadcast(t.tenantID, ws.WsEvent{
		Code: "SCHEDULE_UPDATED", Message: action,
		DeviceID: deviceID, ConnectionID: t.connectionID, Result: result,
	})
}

// --- device-scoped schedules (routes/schedules.ts) ---

// ListDeviceSchedules lists one device's schedules, annotated with
// can_manage (Lite GET /api/devices/:deviceId/schedules).
func (s *ScheduleService) ListDeviceSchedules(ctx context.Context, user *store.SessionUser, deviceID, connectionID string, filter domainSend.ScheduleFilter) (ScheduleList, error) {
	t, err := s.resolveTarget(ctx, deviceID, connectionID)
	if err != nil {
		return ScheduleList{}, err
	}
	if err := s.assertGrant(user, t); err != nil {
		return ScheduleList{}, err
	}
	if filter.Status == "all" {
		filter.Status = ""
	}
	if filter.MessageType == "all" {
		filter.MessageType = ""
	}
	if filter.Search != "" {
		filter.Search = normalizePhoneSearch(filter.Search)
	}
	if filter.Limit == 0 {
		filter.Limit = 25
	}
	if filter.Limit < 1 {
		filter.Limit = 1
	}
	if filter.Limit > 100 {
		filter.Limit = 100
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	// Execution guard: status filter matches presented status
	// (held reads active), so fetch unfiltered and filter after
	// annotate when the caller asked for active/paused.
	presentedStatus := ""
	backendFilter := filter
	if filter.Status == "active" || filter.Status == "paused" {
		presentedStatus = filter.Status
		backendFilter.Status = ""
		backendFilter.Limit = 100
		backendFilter.Offset = 0
	}
	list, err := t.backend.List(ctx, t.backendDeviceID, backendFilter)
	if err != nil {
		return ScheduleList{}, convertGowaError(err)
	}
	annotated := s.annotate(ctx, t, user, deviceID, list.Data)
	if presentedStatus != "" {
		kept := annotated[:0]
		for _, item := range annotated {
			if item.Status == presentedStatus {
				kept = append(kept, item)
			}
		}
		annotated = kept
		list.Pagination.Total = len(annotated)
		if filter.Offset > 0 {
			if filter.Offset >= len(annotated) {
				annotated = []AnnotatedSchedule{}
			} else {
				annotated = annotated[filter.Offset:]
			}
		}
		if len(annotated) > filter.Limit {
			annotated = annotated[:filter.Limit]
		}
	}
	// F-14: unify with the chat-scoped list's redaction. The
	// device list previously returned every schedule's phone +
	// message summary to any schedules:read holder, including
	// chats the caller has no content access to (pending /
	// assigned to another agent / closed) — the chat drawer
	// redacted those, the device page did not. Now the same
	// contentAccessDecision predicate filters per item; dropped
	// items set content_redacted + the first reason, and the
	// page total is reduced by the dropped count so it never
	// promises rows the caller cannot see.
	visible, redacted, reason, err := s.filterSchedulesByContentAccess(ctx, t, user, deviceID, annotated)
	if err != nil {
		return ScheduleList{}, err
	}
	pagination := list.Pagination
	if dropped := len(annotated) - len(visible); dropped > 0 {
		pagination.Total -= dropped
		if pagination.Total < len(visible) {
			pagination.Total = len(visible)
		}
	}
	return ScheduleList{
		Data:            visible,
		Pagination:      pagination,
		ContentRedacted: redacted,
		RedactionReason: reason,
	}, nil
}

// filterSchedulesByContentAccess drops schedules whose chat the
// caller has no content access to (contentAccessDecision via
// chatContentAccess — the chat-scoped list's predicate). One
// deliberate exception: the schedule's creator keeps seeing their
// own schedule (they wrote the message and entered the phone, and
// can_manage already lets them manage it); everyone else needs
// supervisor view or an open assignment to themselves. The
// super-admin owns no tenant content and is denied like any
// non-assignee (its own created rows, if any, are the only ones
// it could see — over HTTP the gate denies it first).
func (s *ScheduleService) filterSchedulesByContentAccess(ctx context.Context, t *scheduleTarget, user *store.SessionUser, deviceID string, items []AnnotatedSchedule) ([]AnnotatedSchedule, bool, string, error) {
	if hasSupervisorView(user) {
		return items, false, "", nil
	}
	var owners map[string]int64
	if ownerTenant := s.ownershipTenant(ctx, t, deviceID); ownerTenant != "" {
		owners, _ = s.st.ListScheduleOwnersByDevice(ctx, ownerTenant, t.connectionID, deviceID)
	}
	userID := int64(0)
	if user != nil && user.User != nil {
		userID = user.User.ID
	}
	decisions := map[string]struct {
		allowed bool
		reason  string
	}{}
	visible := make([]AnnotatedSchedule, 0, len(items))
	redacted := false
	reason := ""
	for _, item := range items {
		if userID != 0 && owners[item.ID] == userID {
			visible = append(visible, item)
			continue
		}
		chatJID := normalizeWhatsAppJID(item.Phone)
		d, seen := decisions[chatJID]
		if !seen {
			allowed, r, err := chatContentAccess(ctx, s.st, s.ownershipTenant(ctx, t, deviceID), t.connectionID, t.target.StorageID, chatJID, user, t.isSuperAdmin)
			if err != nil {
				return nil, false, "", err
			}
			d = struct {
				allowed bool
				reason  string
			}{allowed, r}
			decisions[chatJID] = d
		}
		if d.allowed {
			visible = append(visible, item)
			continue
		}
		redacted = true
		if reason == "" {
			reason = d.reason
		}
	}
	return visible, redacted, reason, nil
}

// CreateDeviceSchedule creates a schedule on a device (Lite POST
// /api/devices/:deviceId/schedules). media == nil means a text
// schedule; otherwise a media schedule (caption may be empty).
func (s *ScheduleService) CreateDeviceSchedule(ctx context.Context, user *store.SessionUser, deviceID, connectionID string, input CreateScheduleInput, media *MediaScheduleUpload) (domainSend.GenericResponse, error) {
	return s.createSchedule(ctx, user, deviceID, connectionID, input, media, "")
}

// RescheduleDeviceSchedule reschedules a text schedule (Lite PATCH
// /api/devices/:deviceId/schedules/:id). message "" keeps the current
// text. GOWA has no PATCH, so this always recreates then cancels the
// old one (Lite's fallback path), transferring ownership.
func (s *ScheduleService) RescheduleDeviceSchedule(ctx context.Context, user *store.SessionUser, deviceID, connectionID, scheduleID, scheduledAt, message string) (domainSend.GenericResponse, error) {
	return s.rescheduleSchedule(ctx, user, deviceID, connectionID, scheduleID, scheduledAt, message, "")
}

// ScheduleAction pauses, resumes, or cancels a schedule (Lite POST
// /api/devices/:deviceId/schedules/:id/:action). Cancel deletes the
// ownership row.
func (s *ScheduleService) ScheduleAction(ctx context.Context, user *store.SessionUser, deviceID, connectionID, scheduleID, action string) error {
	return s.scheduleAction(ctx, user, deviceID, connectionID, scheduleID, action, "")
}

// --- chat-scoped schedules (routes/inbox-schedules.ts) ---

// ListChatSchedules lists one chat's schedules (Lite GET
// /api/unified/chats/:deviceId/:jid/schedules). With scanAll it scans
// the caller's embedded devices (current first, capped at 10 — Lite
// P1-1, default-connection-only scan); otherwise just this device.
// checkChatNotDeleted returns ErrChatDeleted when the chat has a
// tombstone under the resolved connection (Lite schedules.ts:100,183:
// a deleted chat 404s before any gateway call). An unknown chat has
// no tombstone to check. The device id is the resolved storage id —
// the same key the lifecycle service writes tombstones under.
func (s *ScheduleService) checkChatNotDeleted(ctx context.Context, t *scheduleTarget, deviceID, chatJID string) error {
	if chatJID == "" {
		return nil
	}
	tenantID := s.ownershipTenant(ctx, t, deviceID)
	if tenantID == "" {
		return nil
	}
	deleted, err := s.st.GetDeletedChat(ctx, tenantID, t.connectionID, t.target.StorageID, chatJID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if deleted != nil {
		return ErrChatDeleted
	}
	return nil
}

func (s *ScheduleService) ListChatSchedules(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID, status string, scanAll bool) (ScheduleList, error) {
	t, err := s.resolveTarget(ctx, deviceID, connectionID)
	if err != nil {
		return ScheduleList{}, err
	}
	// Grant before content redaction: an ungranted device is 403
	// DEVICE_FORBIDDEN, never the redacted empty list (PR-A rule).
	if err := s.assertGrant(user, t); err != nil {
		return ScheduleList{}, err
	}
	// PR12: a caller without chat-content access gets an empty list
	// with the redaction reason (Lite inbox-schedules.ts:193).
	if allowed, reason, err := chatContentAccess(ctx, s.st, s.ownershipTenant(ctx, t, deviceID), t.connectionID, t.target.StorageID, chatJID, user, t.isSuperAdmin); err != nil {
		return ScheduleList{}, err
	} else if !allowed {
		return ScheduleList{
			Data:            []AnnotatedSchedule{},
			Pagination:      pagination.Metadata{Limit: 100, Offset: 0, Total: 0},
			ContentRedacted: true,
			RedactionReason: reason,
		}, nil
	}
	if status == "all" {
		status = ""
	}
	at := strings.Index(chatJID, "@")
	local := chatJID
	if at != -1 {
		local = chatJID[:at]
	}
	searchKey := strings.Split(local, ":")[0]
	if searchKey == "" {
		searchKey = chatJID
	}

	var items []AnnotatedSchedule
	if !scanAll {
		backendStatus := status
		if status == "active" || status == "paused" {
			backendStatus = ""
		}
		list, err := t.backend.List(ctx, t.backendDeviceID, domainSend.ScheduleFilter{Status: backendStatus, Search: searchKey, Limit: 100})
		if err != nil {
			return ScheduleList{}, convertGowaError(err)
		}
		matched := make([]domainSend.Schedule, 0, len(list.Data))
		for _, item := range list.Data {
			if recipientMatchesChatJID(item.Phone, chatJID) {
				matched = append(matched, item)
			}
		}
		items = s.annotate(ctx, t, user, deviceID, matched)
		if status == "active" || status == "paused" {
			kept := items[:0]
			for _, item := range items {
				if item.Status == status {
					kept = append(kept, item)
				}
			}
			items = kept
		}
		for i := range items {
			items[i].DeviceID = deviceID
		}
	} else {
		items, err = s.scanChatSchedules(ctx, user, t, deviceID, chatJID, searchKey, status)
		if err != nil {
			return ScheduleList{}, err
		}
	}
	sortChatSchedules(items)
	return ScheduleList{
		Data:       items,
		Pagination: pagination.Metadata{Limit: 100, Offset: 0, Total: len(items)},
	}, nil
}

// scanChatSchedules fans out over the caller's embedded devices
// (Lite's all_devices scan, capped at 10, current device first). A
// device that fails is skipped, never fails the drawer. Remote devices
// are not scanned (Lite scans the default connection only).
func (s *ScheduleService) scanChatSchedules(ctx context.Context, user *store.SessionUser, t *scheduleTarget, deviceID, chatJID, searchKey, status string) ([]AnnotatedSchedule, error) {
	devices, _, err := s.devices.listDevices(ctx)
	if err != nil {
		return nil, err
	}
	ordered := []DeviceInfo{}
	seen := map[string]bool{}
	for _, d := range devices {
		if d.ConnectionID != "" {
			continue // remote: Lite scans the default connection only
		}
		if seen[d.ID] {
			continue
		}
		seen[d.ID] = true
		if d.ID == deviceID {
			ordered = append([]DeviceInfo{d}, ordered...)
		} else {
			ordered = append(ordered, d)
		}
	}
	if len(ordered) == 0 {
		ordered = []DeviceInfo{{ID: deviceID}}
	}
	if len(ordered) > 10 {
		ordered = ordered[:10]
	}
	merged := []AnnotatedSchedule{}
	seenKeys := map[string]bool{}
	for _, d := range ordered {
		// Each scanned device resolves through the same tenant gate;
		// a device the caller lost access to is skipped.
		dt, err := s.resolveTarget(ctx, d.ID, "")
		if err != nil {
			continue
		}
		// Grant parity: the all-devices scan never surfaces
		// schedules from a device outside the caller's grant.
		if err := s.assertGrant(user, dt); err != nil {
			continue
		}
		list, err := dt.backend.List(ctx, dt.backendDeviceID, domainSend.ScheduleFilter{Status: status, Search: searchKey, Limit: 100})
		if err != nil {
			continue
		}
		matched := make([]domainSend.Schedule, 0, len(list.Data))
		for _, item := range list.Data {
			if recipientMatchesChatJID(item.Phone, chatJID) {
				matched = append(matched, item)
			}
		}
		annotated := s.annotate(ctx, dt, user, d.ID, matched)
		name := d.ResolvedName
		if name == "" {
			name = d.DisplayName
		}
		for _, item := range annotated {
			key := d.ID + ":" + item.ID
			if seenKeys[key] {
				continue
			}
			seenKeys[key] = true
			item.DeviceID = d.ID
			item.DeviceName = name
			merged = append(merged, item)
		}
	}
	return merged, nil
}

// sortChatSchedules orders the drawer list like Lite: active/running
// first by next run ascending, paused next, terminal last by next run
// descending.
func sortChatSchedules(items []AnnotatedSchedule) {
	priority := func(st string) int {
		switch st {
		case "active", "running":
			return 0
		case "paused":
			return 1
		default:
			return 2
		}
	}
	nextRun := func(item AnnotatedSchedule) time.Time {
		if item.NextRunAt != nil {
			return *item.NextRunAt
		}
		return item.ScheduledAt
	}
	sort.SliceStable(items, func(i, j int) bool {
		pi, pj := priority(items[i].Status), priority(items[j].Status)
		if pi != pj {
			return pi < pj
		}
		ti, tj := nextRun(items[i]), nextRun(items[j])
		if pi < 2 {
			return ti.Before(tj)
		}
		return tj.Before(ti)
	})
}

// CreateChatSchedule creates a schedule in a chat drawer (Lite POST
// /api/unified/chats/:deviceId/:jid/schedules). The phone is fixed to
// the chat JID; media comes from the multipart `file` field.
func (s *ScheduleService) CreateChatSchedule(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, input CreateScheduleInput, media *MediaScheduleUpload) (domainSend.GenericResponse, error) {
	input.Phone = chatJID
	return s.createSchedule(ctx, user, deviceID, connectionID, input, media, chatJID)
}

// RescheduleChatSchedule reschedules a chat-drawer schedule (Lite
// PATCH /api/unified/chats/:deviceId/:jid/schedules/:id).
func (s *ScheduleService) RescheduleChatSchedule(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID, scheduleID, scheduledAt, message string) (domainSend.GenericResponse, error) {
	return s.rescheduleSchedule(ctx, user, deviceID, connectionID, scheduleID, scheduledAt, message, chatJID)
}

// ChatScheduleAction pauses, resumes, or cancels a chat-drawer
// schedule (Lite POST
// /api/unified/chats/:deviceId/:jid/schedules/:id/:action).
func (s *ScheduleService) ChatScheduleAction(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID, scheduleID, action string) error {
	return s.scheduleAction(ctx, user, deviceID, connectionID, scheduleID, action, chatJID)
}

// --- shared create / reschedule / action cores ---

// signScheduledText applies the customer-visible agent signature
// to a scheduled message/caption at CREATION time. Execution
// happens inside GOWA's schedule worker, which offers no Lite
// fire-time hook (D30 — the same residual the execution guard
// documents), so the signature cannot be decided at fire time
// without touching GOWA: the stored text is signed up front, a
// later policy change does not rewrite already-created
// schedules, and the dedup rule does not apply (a scheduled
// message is a standalone future send). Internal/off modes store
// the plain text; the creator identity lives in the ownership
// row either way. An empty caption is never invented.
func (s *ScheduleService) signScheduledText(ctx context.Context, tenantID, name, text string) string {
	if strings.TrimSpace(text) == "" || name == "" || tenantID == "" {
		return text
	}
	policy, err := readAgentNamePolicy(ctx, s.st, tenantID)
	if err != nil || policy.Mode != AgentNameModeCustomer || hasAgentSignature(text, name) {
		return text
	}
	return applyAgentSignature(text, name, policy.Format)
}

func (s *ScheduleService) createSchedule(ctx context.Context, user *store.SessionUser, deviceID, connectionID string, input CreateScheduleInput, media *MediaScheduleUpload, chatJID string) (domainSend.GenericResponse, error) {
	t, err := s.resolveTarget(ctx, deviceID, connectionID)
	if err == nil {
		// F-9: no new schedule for an expired tenant (the owning
		// tenant, so a super-admin cannot arm one either).
		err = checkTenantNotExpired(ctx, s.st, s.ownershipTenant(ctx, t, deviceID))
	}
	if err != nil {
		return domainSend.GenericResponse{}, err
	}
	if err := s.assertGrant(user, t); err != nil {
		return domainSend.GenericResponse{}, err
	}
	opts, err := validateScheduleInput(input, media != nil, time.Now().UTC())
	if err != nil {
		return domainSend.GenericResponse{}, err
	}
	phone := strings.TrimSpace(input.Phone)
	// PR12: creating a schedule for a deleted chat 404s before any
	// gateway call (Lite schedules.ts:100). The chat comes from the
	// recipient phone; an unknown recipient has no tombstone.
	jid := normalizeWhatsAppJID(phone)
	if jid != "" {
		if err := s.checkChatNotDeleted(ctx, t, deviceID, jid); err != nil {
			return domainSend.GenericResponse{}, err
		}
	}
	// chats:create (migration 030): scheduling the first message to
	// a never-contacted chat starts that conversation, so creation
	// is gated like an interactive first send — otherwise schedules
	// would bypass the send gate. Reschedule/fire/pause/resume/
	// cancel of existing schedules are exempt (the creating act was
	// checked, or predates the permission). Permissions are re-read
	// from the DB role, like the send family. No embedded
	// chat-storage proof is wired here, so existence is Lite's own
	// rows only (store.ChatKnownToTenant limits apply). An
	// unparseable recipient (jid == "") can never prove an existing
	// chat, so it needs chats:create too.
	if user != nil && user.User != nil {
		fresh, ferr := s.st.GetUserByID(ctx, user.User.ID)
		if ferr != nil {
			return domainSend.GenericResponse{}, ferr
		}
		su, ferr := s.st.SessionUserForUser(ctx, fresh)
		if ferr != nil {
			return domainSend.GenericResponse{}, ferr
		}
		if err := assertChatCreatePermission(ctx, s.st, su, s.ownershipTenant(ctx, t, deviceID), t.target, jid, nil); err != nil {
			return domainSend.GenericResponse{}, err
		}
	}
	creatorName := ""
	if user != nil && user.User != nil {
		creatorName = agentDisplayName(user.User)
	}
	ownerTenant := s.ownershipTenant(ctx, t, deviceID)
	var resp domainSend.GenericResponse
	if media == nil {
		resp, err = t.backend.CreateText(ctx, t.backendDeviceID, phone,
			s.signScheduledText(ctx, ownerTenant, creatorName, strings.TrimSpace(input.Message)), opts)
	} else {
		if media.File != nil && media.File.Size > MaxMediaUploadBytes {
			return domainSend.GenericResponse{}, &ValidationError{Msg: fmt.Sprintf("file exceeds the %d byte media limit", MaxMediaUploadBytes)}
		}
		resp, err = t.backend.CreateMedia(ctx, t.backendDeviceID, phone, jobs.MediaScheduleInput{
			Kind: mediaKindFor(media.MIMEType), File: media.File,
			Filename: media.Filename, MIMEType: media.MIMEType,
			Caption: s.signScheduledText(ctx, ownerTenant, creatorName, media.Caption),
		}, opts)
	}
	if err != nil {
		return domainSend.GenericResponse{}, convertGowaError(err)
	}
	scheduleID, err := s.recordCreatedOwnership(ctx, t, deviceID, user, phone, strings.TrimSpace(input.Message), opts.ScheduledAt, resp)
	if err != nil {
		// Roll the gateway schedule back so a failed create never
		// leaves an unowned schedule that still fires. With no id
		// there is nothing to cancel — say so explicitly
		// (at-least-once: check the schedule list manually).
		if scheduleID != "" {
			if rerr := t.backend.Cancel(ctx, t.backendDeviceID, scheduleID); rerr == nil {
				return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "SCHEDULE_OWNERSHIP_FAILED",
					Msg: fmt.Sprintf("could not record schedule ownership; the schedule was rolled back (id %s): %v", scheduleID, err)}
			}
			return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "SCHEDULE_OWNERSHIP_FAILED",
				Msg: fmt.Sprintf("could not record schedule ownership and could not roll back — the schedule may still fire; cancel it manually (id %s): %v", scheduleID, err)}
		}
		return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "SCHEDULE_OWNERSHIP_FAILED",
			Msg: fmt.Sprintf("schedule may have been created without an ownership record; check the schedule list and cancel it manually if present: %v", err)}
	}
	// Execution guard: hold the new schedule paused until the guard
	// releases it at fire time. A hold failure rolls the create
	// back — never leave an unguarded armed schedule.
	if scheduleID != "" {
		if err := s.holdCreatedSchedule(ctx, t, s.ownershipTenant(ctx, t, deviceID), scheduleID, resp, opts.ScheduledAt); err != nil {
			if rerr := t.backend.Cancel(ctx, t.backendDeviceID, scheduleID); rerr == nil {
				_ = s.st.DeleteScheduleOwnership(ctx, s.ownershipTenant(ctx, t, deviceID), scheduleID, t.connectionID)
				return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "SCHEDULE_GUARD_FAILED",
					Msg: fmt.Sprintf("could not hold the schedule for the execution guard; the schedule was rolled back (id %s): %v", scheduleID, err)}
			}
			return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "SCHEDULE_GUARD_FAILED",
				Msg: fmt.Sprintf("could not hold the schedule for the execution guard and could not roll back — cancel it manually (id %s): %v", scheduleID, err)}
		}
	}
	if chatJID != "" {
		s.broadcastSchedule(t, deviceID, "created", chatJID)
	}
	return resp, nil
}

func (s *ScheduleService) rescheduleSchedule(ctx context.Context, user *store.SessionUser, deviceID, connectionID, scheduleID, scheduledAt, message, chatJID string) (domainSend.GenericResponse, error) {
	t, err := s.resolveTarget(ctx, deviceID, connectionID)
	if err == nil {
		err = checkTenantNotExpired(ctx, s.st, s.ownershipTenant(ctx, t, deviceID)) // F-9
	}
	if err != nil {
		return domainSend.GenericResponse{}, err
	}
	if err := s.assertGrant(user, t); err != nil {
		return domainSend.GenericResponse{}, err
	}
	// PR12: a reschedule for a deleted chat 404s (the brief extends
	// Lite schedules.ts:183's action guard to reschedule; Lite itself
	// guards only create + action). The chat comes from the drawer
	// param or the ownership row when the page route carries none.
	checkJID := chatJID
	if checkJID == "" {
		checkJID = s.st.GetScheduleChatJID(ctx, s.ownershipTenant(ctx, t, deviceID), t.connectionID, scheduleID, deviceID)
	}
	if err := s.checkChatNotDeleted(ctx, t, deviceID, checkJID); err != nil {
		return domainSend.GenericResponse{}, err
	}
	allowed, err := s.canManage(ctx, t, user, deviceID, scheduleID)
	if err != nil {
		return domainSend.GenericResponse{}, err
	}
	if !allowed {
		return domainSend.GenericResponse{}, ErrForbidden
	}
	current, err := t.backend.Get(ctx, t.backendDeviceID, scheduleID)
	if err != nil {
		return domainSend.GenericResponse{}, convertGowaError(err)
	}
	// Ownership rows created before the chat_jid column existed have
	// no known chat — the schedule's own recipient is authoritative.
	if jid := normalizeWhatsAppJID(current.Phone); jid != "" && jid != checkJID {
		if err := s.checkChatNotDeleted(ctx, t, deviceID, jid); err != nil {
			return domainSend.GenericResponse{}, err
		}
	}
	// GOWA has no PATCH: only text schedules can be recreated (Lite's
	// fallback rejects non-text with RESCHEDULE_NOT_SUPPORTED — the
	// asset is not recoverable from the stored row).
	if current.MessageType != "text" {
		return domainSend.GenericResponse{}, &ValidationError{Msg: "this schedule type cannot be rescheduled directly"}
	}
	finalMessage := strings.TrimSpace(message)
	if finalMessage == "" {
		finalMessage = current.Summary
	}
	endAt := ""
	if current.EndAt != nil {
		endAt = current.EndAt.Format(time.RFC3339)
	}
	// Agent signature: the recreated text carries the original
	// creator's name in customer mode; an already-signed text is
	// never signed twice (see signScheduledText).
	creatorName := ""
	if user != nil {
		creatorName = agentDisplayName(user.User)
	}
	if owner, oerr := s.st.GetScheduleOwnership(ctx, s.ownershipTenant(ctx, t, deviceID), t.connectionID, scheduleID, deviceID); oerr == nil && owner.CreatedByName != "" {
		creatorName = owner.CreatedByName
	}
	finalMessage = s.signScheduledText(ctx, s.ownershipTenant(ctx, t, deviceID), creatorName, finalMessage)
	input := CreateScheduleInput{
		Phone:           current.Phone,
		Message:         finalMessage,
		ScheduledAt:     strings.TrimSpace(scheduledAt),
		Timezone:        current.Timezone,
		Recurrence:      current.Recurrence,
		Weekdays:        current.Weekdays,
		DayOfMonth:      current.DayOfMonth,
		EndAt:           endAt,
		OccurrenceLimit: current.OccurrenceLimit,
	}
	opts, err := validateScheduleInput(input, false, time.Now().UTC())
	if err != nil {
		return domainSend.GenericResponse{}, err
	}
	created, err := t.backend.CreateText(ctx, t.backendDeviceID, input.Phone, finalMessage, opts)
	if err != nil {
		return domainSend.GenericResponse{}, convertGowaError(err)
	}
	newID := strings.TrimSpace(created.ScheduleID)
	ownerTenant := s.ownershipTenant(ctx, t, deviceID)
	// Idempotent/atomic reschedule (batch3 duplicate risk): ownership
	// moves to the new schedule FIRST, the new schedule is held
	// paused by the execution guard, and only then is the old one
	// paused+cancelled. Every partial failure therefore leaves at
	// most one firing schedule, and a retry sees a consistent owner.
	// A user-paused old schedule stays user-paused (guard state is
	// preserved by the transfer); a held old schedule's replacement
	// is held too.
	if ownerTenant != "" && newID != "" {
		if err := s.st.TransferScheduleOwnership(ctx, ownerTenant, deviceID, scheduleID, newID, t.connectionID); err != nil {
			if rerr := t.backend.Cancel(ctx, t.backendDeviceID, newID); rerr != nil {
				return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "RESCHEDULE_ROLLBACK_FAILED",
					Msg: fmt.Sprintf("could not transfer schedule ownership and could not roll back the new schedule — cancel it manually (old %s, new %s): %v", scheduleID, newID, err)}
			}
			return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "SCHEDULE_OWNERSHIP_FAILED",
				Msg: fmt.Sprintf("could not transfer schedule ownership; the change was rolled back (old %s, new %s): %v", scheduleID, newID, err)}
		}
	}
	if newID != "" {
		// Hold the replacement (also when user-paused: backend must
		// be paused either way). Preserve user_paused from transfer.
		userPaused := false
		if ownerTenant != "" {
			if guard, gerr := s.st.ListScheduleGuardByDevice(ctx, ownerTenant, t.connectionID, deviceID); gerr == nil {
				userPaused = guard[newID]
			}
		}
		if err := t.backend.Pause(ctx, t.backendDeviceID, newID); err != nil {
			if rerr := t.backend.Cancel(ctx, t.backendDeviceID, newID); rerr != nil {
				return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "RESCHEDULE_ROLLBACK_FAILED",
					Msg: fmt.Sprintf("could not hold the recreated schedule and could not roll it back — it may fire; cancel it manually (old %s, new %s)", scheduleID, newID)}
			}
			// Roll ownership back to the still-live old schedule.
			if ownerTenant != "" {
				_ = s.st.TransferScheduleOwnership(ctx, ownerTenant, deviceID, newID, scheduleID, t.connectionID)
			}
			return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "RESCHEDULE_PAUSE_FAILED",
				Msg: fmt.Sprintf("could not hold the recreated schedule; the change was rolled back (old %s, new %s)", scheduleID, newID)}
		}
		if ownerTenant != "" {
			next := int64(0)
			if at, perr := time.Parse(time.RFC3339, opts.ScheduledAt); perr == nil {
				next = at.Unix()
			}
			_ = s.st.SetScheduleGuard(ctx, ownerTenant, t.connectionID, newID, userPaused, next)
		}
	}
	// Pause the old schedule before cancelling, and VERIFY it
	// (Instinct #201 retest): an unverified pause failure followed
	// by cancel could leave both firing or lose the old schedule.
	// Already-paused (guard-held/user-paused) counts as paused.
	// On failure abort: roll back the replacement and ownership,
	// leaving the old schedule intact.
	if err := t.backend.Pause(ctx, t.backendDeviceID, scheduleID); err != nil {
		paused := false
		if cur, gerr := t.backend.Get(ctx, t.backendDeviceID, scheduleID); gerr == nil && cur != nil && cur.Status == "paused" {
			paused = true
		}
		if !paused {
			if newID != "" {
				if rerr := t.backend.Cancel(ctx, t.backendDeviceID, newID); rerr != nil {
					return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "RESCHEDULE_ROLLBACK_FAILED",
						Msg: fmt.Sprintf("could not pause the old schedule and could not roll back the new one — cancel it manually (old %s, new %s)", scheduleID, newID)}
				}
				if ownerTenant != "" {
					if terr := s.st.TransferScheduleOwnership(ctx, ownerTenant, deviceID, newID, scheduleID, t.connectionID); terr != nil {
						return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "RESCHEDULE_ROLLBACK_FAILED",
							Msg: fmt.Sprintf("could not pause the old schedule; replacement cancelled but ownership restore failed — ownership row may still point at the cancelled replacement (old %s, new %s)", scheduleID, newID)}
					}
				}
			}
			return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "RESCHEDULE_PAUSE_FAILED",
				Msg: fmt.Sprintf("could not pause the old schedule; reschedule aborted, old schedule intact (old %s, new %s)", scheduleID, newID)}
		}
	}
	if err := t.backend.Cancel(ctx, t.backendDeviceID, scheduleID); err != nil {
		return domainSend.GenericResponse{}, &GatewayError{Status: 502, Code: "RESCHEDULE_CANCEL_FAILED",
			Msg: fmt.Sprintf("schedule rescheduled but the old schedule could not be cancelled; it is paused and will not fire — cancel it manually (old %s, new %s)", scheduleID, newID)}
	}
	broadcastChat := chatJID
	if broadcastChat == "" {
		broadcastChat = s.st.GetScheduleChatJID(ctx, s.ownershipTenant(ctx, t, deviceID), t.connectionID, newID, deviceID)
	}
	if broadcastChat != "" {
		s.broadcastSchedule(t, deviceID, "updated", broadcastChat)
	}
	return created, nil
}

func (s *ScheduleService) scheduleAction(ctx context.Context, user *store.SessionUser, deviceID, connectionID, scheduleID, action, chatJID string) error {
	switch action {
	case "pause", "resume", "cancel":
	default:
		return &ValidationError{Msg: "invalid schedule action"}
	}
	t, err := s.resolveTarget(ctx, deviceID, connectionID)
	if err != nil {
		return err
	}
	// F-9: resume re-arms a send (an overdue once-job fires at
	// once), so it refuses for an expired tenant; pause/cancel
	// stay available — stopping must always be possible.
	if action == "resume" {
		if err := checkTenantNotExpired(ctx, s.st, s.ownershipTenant(ctx, t, deviceID)); err != nil {
			return err
		}
	}
	// Grant before the deleted-chat/manage checks: pause, resume
	// (resuming an overdue once-job fires it immediately) and
	// cancel all bind the grant.
	if err := s.assertGrant(user, t); err != nil {
		return err
	}
	// PR12: a schedule action on a deleted chat 404s before the
	// gateway call and before the manage check (Lite
	// schedules.ts:183). The chat comes from the ownership record
	// (no chat in the page URL); a schedule with no known chat has
	// no tombstone to check.
	if chatJID == "" {
		chatJID = s.st.GetScheduleChatJID(ctx, s.ownershipTenant(ctx, t, deviceID), t.connectionID, scheduleID, deviceID)
	}
	if err := s.checkChatNotDeleted(ctx, t, deviceID, chatJID); err != nil {
		return err
	}
	allowed, err := s.canManage(ctx, t, user, deviceID, scheduleID)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrForbidden
	}
	var actionErr error
	ownerTenant := s.ownershipTenant(ctx, t, deviceID)
	switch action {
	case "pause":
		// User pause: mark it so the guard never auto-releases.
		// Backend may already be guard-held paused — that is success.
		actionErr = t.backend.Pause(ctx, t.backendDeviceID, scheduleID)
		if actionErr != nil {
			if cur, gerr := t.backend.Get(ctx, t.backendDeviceID, scheduleID); gerr == nil && cur != nil && cur.Status == "paused" {
				actionErr = nil
			}
		}
		if actionErr == nil && ownerTenant != "" {
			rows, _ := s.st.ListAllScheduleOwnership(ctx)
			for _, r := range rows {
				if r.TenantID == ownerTenant && r.ConnectionID == t.connectionID && r.ScheduleID == scheduleID {
					_ = s.st.SetScheduleGuard(ctx, ownerTenant, t.connectionID, scheduleID, true, r.NextRunAt)
				}
			}
		}
	case "resume":
		// User resume clears the user pause; the execution guard
		// releases at fire time after re-checking grant+expiry.
		// Unowned (admin-only legacy) schedules resume directly.
		if ownerTenant != "" {
			if _, gerr := s.st.GetScheduleOwnership(ctx, ownerTenant, t.connectionID, scheduleID, deviceID); gerr == nil {
				rows, _ := s.st.ListAllScheduleOwnership(ctx)
				next := int64(0)
				for _, r := range rows {
					if r.TenantID == ownerTenant && r.ConnectionID == t.connectionID && r.ScheduleID == scheduleID {
						next = r.NextRunAt
					}
				}
				if next == 0 {
					if cur, cerr := t.backend.Get(ctx, t.backendDeviceID, scheduleID); cerr == nil && cur != nil {
						next = scheduleNextRun(cur).Unix()
					}
				}
				actionErr = s.st.SetScheduleGuard(ctx, ownerTenant, t.connectionID, scheduleID, false, next)
				// Release immediately if already due (guard check
				// included); otherwise the ticker releases at due.
				if actionErr == nil {
					s.RunScheduleGuardOnce(ctx, time.Now().UTC())
				}
				break
			}
		}
		actionErr = t.backend.Resume(ctx, t.backendDeviceID, scheduleID)
	case "cancel":
		actionErr = t.backend.Cancel(ctx, t.backendDeviceID, scheduleID)
	}
	if actionErr != nil {
		return convertGowaError(actionErr)
	}
	if action == "cancel" {
		if ownerTenant := s.ownershipTenant(ctx, t, deviceID); ownerTenant != "" {
			if err := s.st.DeleteScheduleOwnership(ctx, ownerTenant, scheduleID, t.connectionID); err != nil {
				// The schedule is cancelled; the stale row is
				// dropped by the fire-guard sweep on its next
				// round (terminal-status evidence). Say so.
				return &GatewayError{Status: 502, Code: "SCHEDULE_OWNERSHIP_FAILED",
					Msg: fmt.Sprintf("schedule cancelled but its ownership row could not be deleted; it will be cleaned up by the sweep (id %s): %v", scheduleID, err)}
			}
		}
	}
	if chatJID != "" {
		s.broadcastSchedule(t, deviceID, action, chatJID)
	}
	return nil
}

// --- remote gateway backend (Lite gowaFetch, PR4 client) ---

// remoteScheduleBackend serves schedules on a remote GOWA connection
// via the PR4 gateway client. deviceID is the remote gateway's device
// id (sent as X-Device-Id, like every other remote call).
type remoteScheduleBackend struct {
	client *GowaClient
}

func (b *remoteScheduleBackend) CreateText(ctx context.Context, deviceID, phone, message string, opts domainSend.ScheduleOptions) (domainSend.GenericResponse, error) {
	var out domainSend.GenericResponse
	err := b.client.FetchForDevice(ctx, http.MethodPost, "/send/message", nil,
		scheduleOptionsBody(phone, message, opts), &out, deviceID)
	return out, err
}

func (b *remoteScheduleBackend) CreateMedia(ctx context.Context, deviceID, phone string, media jobs.MediaScheduleInput, opts domainSend.ScheduleOptions) (domainSend.GenericResponse, error) {
	path, field, supportsCaption := remoteMediaTarget(media.Kind)
	fields := map[string][]string{
		"phone":        {phone},
		"scheduled_at": {opts.ScheduledAt},
		"recurrence":   {opts.Recurrence},
	}
	if opts.Timezone != "" {
		fields["timezone"] = []string{opts.Timezone}
	}
	for _, d := range opts.Weekdays {
		fields["weekdays"] = append(fields["weekdays"], strconv.Itoa(d))
	}
	if opts.DayOfMonth != 0 {
		fields["day_of_month"] = []string{strconv.Itoa(opts.DayOfMonth)}
	}
	if opts.EndAt != "" {
		fields["end_at"] = []string{opts.EndAt}
	}
	if opts.OccurrenceLimit != 0 {
		fields["occurrence_limit"] = []string{strconv.Itoa(opts.OccurrenceLimit)}
	}
	if supportsCaption && media.Caption != "" {
		fields["caption"] = []string{media.Caption}
	}
	var out domainSend.GenericResponse
	err := b.client.PostMultipartMultiForDevice(ctx, path, field, media.File, fields, &out, deviceID)
	return out, err
}

func (b *remoteScheduleBackend) List(ctx context.Context, deviceID string, filter domainSend.ScheduleFilter) (domainSend.ScheduleListResponse, error) {
	query := map[string]string{}
	if filter.Status != "" {
		query["status"] = filter.Status
	}
	if filter.Search != "" {
		query["search"] = filter.Search
	}
	if filter.MessageType != "" {
		query["message_type"] = filter.MessageType
	}
	query["limit"] = strconv.Itoa(filter.Limit)
	query["offset"] = strconv.Itoa(filter.Offset)
	var out domainSend.ScheduleListResponse
	err := b.client.FetchForDevice(ctx, http.MethodGet, "/send/schedules", query, nil, &out, deviceID)
	return out, err
}

func (b *remoteScheduleBackend) Get(ctx context.Context, deviceID, id string) (*domainSend.Schedule, error) {
	var out domainSend.Schedule
	err := b.client.FetchForDevice(ctx, http.MethodGet,
		"/send/schedules/"+url.PathEscape(id), nil, nil, &out, deviceID)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (b *remoteScheduleBackend) Pause(ctx context.Context, deviceID, id string) error {
	return b.action(ctx, deviceID, id, "pause")
}

func (b *remoteScheduleBackend) Resume(ctx context.Context, deviceID, id string) error {
	return b.action(ctx, deviceID, id, "resume")
}

func (b *remoteScheduleBackend) Cancel(ctx context.Context, deviceID, id string) error {
	return b.action(ctx, deviceID, id, "cancel")
}

func (b *remoteScheduleBackend) action(ctx context.Context, deviceID, id, action string) error {
	var out domainSend.GenericResponse
	return b.client.FetchForDevice(ctx, http.MethodPost,
		"/send/schedules/"+url.PathEscape(id)+"/"+action, nil, nil, &out, deviceID)
}

// scheduleOptionsBody is the JSON create body for a remote text
// schedule (Lite createScheduleViaGowa: POST /send/message).
func scheduleOptionsBody(phone, message string, opts domainSend.ScheduleOptions) map[string]any {
	body := map[string]any{
		"phone": phone, "message": message,
		"scheduled_at": opts.ScheduledAt, "recurrence": opts.Recurrence,
	}
	if opts.Timezone != "" {
		body["timezone"] = opts.Timezone
	}
	if len(opts.Weekdays) > 0 {
		body["weekdays"] = opts.Weekdays
	}
	if opts.DayOfMonth != 0 {
		body["day_of_month"] = opts.DayOfMonth
	}
	if opts.EndAt != "" {
		body["end_at"] = opts.EndAt
	}
	if opts.OccurrenceLimit != 0 {
		body["occurrence_limit"] = opts.OccurrenceLimit
	}
	return body
}

// remoteMediaTarget maps a media kind to the remote media endpoint +
// form field + whether it carries a caption (Lite
// resolveGowaMediaTarget / PR6 sendMediaRemote).
func remoteMediaTarget(kind string) (path, field string, supportsCaption bool) {
	switch kind {
	case "image":
		return "/send/image", "image", true
	case "video":
		return "/send/video", "video", true
	case "audio":
		return "/send/audio", "audio", false
	default:
		return "/send/file", "file", true
	}
}
