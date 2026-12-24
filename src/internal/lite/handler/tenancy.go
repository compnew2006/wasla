// Package handler is the Gowa-Lite HTTP transport (REST handlers under /api).
//
// Error mapping (shared by tenancy.go and admin.go): store.ErrNotFound →
// 404 (spec D16/R-T4 — cross-tenant access is a 404, never a 403);
// *service.QuotaError → 409 QUOTA_EXCEEDED; *service.TenantExpiredError →
// 403 TENANT_EXPIRED; service.ErrNoPlan → 409 NO_PLAN;
// *service.ValidationError → 400 VALIDATION_ERROR;
// service.ErrForbidden → 403 FORBIDDEN (schedule ownership rule, PR7);
// service.ErrDeviceForbidden → 403 DEVICE_FORBIDDEN (Lite
// assertDeviceAccess, Arabic message);
// *service.GatewayError → its status + code (gateway registry / remote
// calls); anything else → 500 INTERNAL_ERROR with a generic message
// (L-07: the raw error is logged server-side, never rendered).
// PR9 adds: *service.InvalidPermissionError → 400 INVALID_PERMISSION;
// service.ErrRoleNameTaken → 409 ROLE_NAME_TAKEN; service.ErrRoleInUse →
// 409 ROLE_IN_USE; store.ErrUsernameTaken → 409 USERNAME_TAKEN;
// store.ErrDeviceIDTaken → 409 DEVICE_ID_TAKEN (generic message);
// store.ErrPlanInUse → 409 PLAN_IN_USE; store.ErrPlanNameTaken →
// 409 PLAN_NAME_TAKEN; store.ErrChatListNameTaken →
// 409 CHAT_LIST_NAME_TAKEN (S7 unique-conflict audit);
// service.ErrSystemRoleProtected → 403 SYSTEM_ROLE_PROTECTED;
// service.ErrPrivilegeEscalation → 403 PRIVILEGE_ESCALATION_FORBIDDEN;
// service.ErrInvalidRole → 400 INVALID_ROLE;
// service.ErrCannotDeleteSelf → 400 CANNOT_DELETE_SELF;
// service.ErrLastAdminProtected → 400 LAST_ADMIN_PROTECTED;
// service.ErrTrialDisabled → 403 TRIAL_DISABLED (landing PR2);
// *service.RateLimitError → 429 RATE_LIMITED + Retry-After.
// store.ErrLastActiveSuperAdmin → 400 LAST_SUPER_ADMIN_PROTECTED.
package handler

import (
	"encoding/json"
	"errors"
	"log"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
)

// writeError renders a service/store error as a stable JSON error body.
//
// L-07: errors.Is sentinel branches render the sentinel's own fixed
// message, never err.Error() — a sentinel joined/wrapped with a raw
// internal error (e.g. DeleteUser joining ErrCannotDeleteSelf with a
// guardLastAdmin DB error) would otherwise leak the raw half.
// Byte-identical for the usual bare-sentinel returns. The two send
// idempotency branches are the deliberate exception: their wrap
// carries only the caller's own idempotency key.
func writeError(c fiber.Ctx, err error) error {
	var qErr *service.QuotaError
	var expErr *service.TenantExpiredError
	var valErr *service.ValidationError
	var gwErr *service.GatewayError
	var invPermErr *service.InvalidPermissionError
	var polErr *service.PolicyError
	var rateErr *service.RateLimitError
	switch {
	case errors.As(err, &rateErr):
		// Audit L-06 / landing D-L6: 429 + Retry-After (whole
		// seconds, at least 1). Shared here so login, setup, and
		// public signup all render the same shape.
		retryAfter := int(math.Ceil(rateErr.RetryAfter.Seconds()))
		if retryAfter < 1 {
			retryAfter = 1
		}
		c.Set("Retry-After", strconv.Itoa(retryAfter))
		return c.Status(fiber.StatusTooManyRequests).JSON(fiber.Map{
			"code": "RATE_LIMITED", "message": "too many attempts, please try again later",
		})
	case errors.Is(err, service.ErrTrialDisabled):
		// Landing PR2: signup while the owner has trials off is a
		// clear 403, never a 500.
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "TRIAL_DISABLED", "message": "free trial signup is currently disabled",
		})
	case errors.Is(err, store.ErrNotFound):
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{
			"code": "NOT_FOUND", "message": "not found",
		})
	// PR12 lifecycle sentinels (Lite chat-lifecycle-shared.ts error
	// codes): a deleted chat 404s, a closed/already-claimed chat
	// 409s, an unsupported chat type 400s, redacted content 403s.
	case errors.Is(err, service.ErrChatDeleted):
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{
			"code": "CHAT_DELETED", "message": "chat deleted",
		})
	case errors.Is(err, service.ErrChatClosed):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "CHAT_CLOSED", "message": "chat closed",
		})
	case errors.Is(err, service.ErrAlreadyClaimed):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "ALREADY_CLAIMED", "message": "chat already claimed",
		})
	case errors.Is(err, service.ErrUnsupportedChatType):
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"code": "UNSUPPORTED_CHAT_TYPE", "message": "unsupported chat type",
		})
	case errors.Is(err, service.ErrContentRedacted):
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "CHAT_CONTENT_REDACTED", "message": "chat content redacted",
		})
	case errors.As(err, &qErr):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "QUOTA_EXCEEDED", "message": qErr.Error(),
		})
	case errors.As(err, &gwErr):
		status := gwErr.Status
		if status == 0 {
			status = fiber.StatusBadGateway
		}
		return c.Status(status).JSON(fiber.Map{
			"code": gwErr.Code, "message": gwErr.Msg,
		})
	case errors.As(err, &expErr):
		// F-9: expires_at lets the UI render the translated expiry
		// screen with the date; the message carries no tenant UUID.
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "TENANT_EXPIRED", "message": expErr.Error(),
			"expires_at": formatTime(expErr.ExpiresAt),
		})
	case errors.Is(err, service.ErrNoPlan):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "NO_PLAN", "message": service.ErrNoPlan.Error(),
		})
	case errors.As(err, &valErr):
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"code": "VALIDATION_ERROR", "message": valErr.Error(),
		})
	case errors.As(err, &invPermErr):
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"code": "INVALID_PERMISSION", "message": invPermErr.Error(),
		})
	case errors.Is(err, service.ErrRoleNameTaken):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "ROLE_NAME_TAKEN", "message": service.ErrRoleNameTaken.Error(),
		})
	case errors.Is(err, service.ErrRoleInUse):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "ROLE_IN_USE", "message": service.ErrRoleInUse.Error(),
		})
	case errors.Is(err, store.ErrUsernameTaken):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "USERNAME_TAKEN", "message": store.ErrUsernameTaken.Error(),
		})
	case errors.Is(err, store.ErrPlanInUse):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "PLAN_IN_USE", "message": store.ErrPlanInUse.Error(),
		})
	case errors.Is(err, store.ErrPlanNameTaken):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "PLAN_NAME_TAKEN", "message": store.ErrPlanNameTaken.Error(),
		})
	case errors.Is(err, store.ErrChatListNameTaken):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "CHAT_LIST_NAME_TAKEN", "message": store.ErrChatListNameTaken.Error(),
		})
	case errors.Is(err, store.ErrDeviceIDTaken):
		// Fixed generic message: identical same- and cross-tenant, no
		// owner/existence detail beyond the id being unavailable.
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "DEVICE_ID_TAKEN", "message": "device id is already in use",
		})
	case errors.Is(err, service.ErrSystemRoleProtected):
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "SYSTEM_ROLE_PROTECTED", "message": service.ErrSystemRoleProtected.Error(),
		})
	case errors.Is(err, service.ErrPrivilegeEscalation):
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "PRIVILEGE_ESCALATION_FORBIDDEN", "message": service.ErrPrivilegeEscalation.Error(),
		})
	case errors.Is(err, service.ErrInvalidRole):
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"code": "INVALID_ROLE", "message": service.ErrInvalidRole.Error(),
		})
	// CANNOT_DELETE_SELF is checked before LAST_ADMIN_PROTECTED:
	// deleting yourself as the sole admin returns an error wrapping
	// both, and the self-delete code is the more specific one.
	case errors.Is(err, service.ErrCannotDeleteSelf):
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"code": "CANNOT_DELETE_SELF", "message": service.ErrCannotDeleteSelf.Error(),
		})
	case errors.Is(err, service.ErrLastAdminProtected):
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"code": "LAST_ADMIN_PROTECTED", "message": service.ErrLastAdminProtected.Error(),
		})
	case errors.Is(err, store.ErrLastActiveSuperAdmin):
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"code": "LAST_SUPER_ADMIN_PROTECTED", "message": store.ErrLastActiveSuperAdmin.Error(),
		})
	case errors.As(err, &polErr):
		// PR15 inbox-policy refusal (Lite chat-lifecycle-policy.ts
		// codes): the policy error carries its own code + status.
		status := polErr.Status
		if status == 0 {
			status = fiber.StatusConflict
		}
		return c.Status(status).JSON(fiber.Map{
			"code": polErr.Code, "message": polErr.Error(),
		})
	case errors.Is(err, service.ErrChatCreateForbidden):
		// chats:create (migration 030): first message to a
		// never-contacted chat without the permission. Arabic
		// message like DEVICE_FORBIDDEN — the UI shows it as-is.
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "CHATS_CREATE_FORBIDDEN", "message": "ليس لديك صلاحية بدء محادثة جديدة",
		})
	case errors.Is(err, service.ErrForbidden):
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "FORBIDDEN", "message": "forbidden",
		})
	case errors.Is(err, service.ErrDeviceForbidden):
		// Lite assertDeviceAccess: explicit allow-list does not cover
		// the resolved device (daily-reset + privacy routes).
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "DEVICE_FORBIDDEN", "message": "غير مصرح لك بالوصول إلى حساب واتساب هذا",
		})
	case errors.Is(err, service.ErrSendInProgress):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "SEND_ALREADY_IN_PROGRESS", "message": err.Error(),
		})
	case errors.Is(err, service.ErrDeviceNotReady):
		// Unlinked/uninitialized slot: a normal device state (409,
		// GOWA's own DEVICE_NOT_READY code), localized message, no
		// raw upstream text — never the generic 500.
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "DEVICE_NOT_READY", "message": "الحساب لسه مش مربوط بواتساب",
		})
	case errors.Is(err, service.ErrBusinessProfileNotFound):
		// Lite shared/business-profile.ts: a personal number has no
		// business profile — 404 with the Arabic message, so the UI
		// shows its informative empty state.
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{
			"code": "BUSINESS_PROFILE_NOT_FOUND", "message": "هذا الرقم ليس حساب واتساب أعمال — لا يوجد ملف أعمال لعرضه",
		})
	case errors.Is(err, service.ErrUnavailable):
		// S8/D33: a capability with no backend in this build says so
		// explicitly (501), never a misleading 403 "super-admin only".
		return c.Status(fiber.StatusNotImplemented).JSON(fiber.Map{
			"code": "NOT_AVAILABLE", "message": "غير متاح في الإصدار ده",
		})
	case errors.Is(err, service.ErrNoTenant):
		return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
			"code": "UNAUTHORIZED", "message": "authentication required",
		})
	case errors.Is(err, service.ErrBlastGateLocked):
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "BLAST_GATE_LOCKED", "message": err.Error(),
		})
	case errors.Is(err, service.ErrBlastNotEnabled):
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "BLAST_NOT_ENABLED", "message": "blast is not enabled on this plan",
		})
	case errors.Is(err, service.ErrBlastStopOutboxUnresolved), errors.Is(err, service.ErrBlastStopOutboxUnreadable):
		return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{
			"code": "BLAST_STOP_OUTBOX_UNRESOLVED", "message": err.Error(),
		})
	case errors.Is(err, service.ErrBlastPreviewStale):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "PREVIEW_STALE", "message": err.Error(),
		})
	case errors.Is(err, service.ErrBlastIdempotencyConflict):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "IDEMPOTENCY_KEY_CONFLICT", "message": err.Error(),
		})
	case errors.Is(err, service.ErrBlastInvalidTransition):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "BLAST_INVALID_TRANSITION", "message": err.Error(),
		})
	case errors.Is(err, service.ErrBlastForbidden), errors.Is(err, service.ErrBlastPermissionNotDelegable):
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "FORBIDDEN", "message": err.Error(),
		})
	case errors.Is(err, service.ErrBlastOptOutRemovalRefused):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code":    "BLAST_OPT_OUT_REMOVAL_REFUSED",
			"message": "opt-out can only be removed with an opt-in newer than the opt-out",
		})
	case errors.Is(err, service.ErrIdempotencyConflict):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{
			"code": "IDEMPOTENCY_KEY_CONFLICT", "message": err.Error(),
		})
	default:
		// L-07: never render the raw internal error (SQL text,
		// filesystem paths, driver/secret-adjacent detail) — this
		// branch is reachable from every handler, including the
		// public webhook secret lookup. Log the detail server-side
		// (method + path only: no query string, headers, or body,
		// which may carry tokens) and answer Lite's generic 500
		// (server/middleware/auth.ts handleRouteError).
		log.Printf("lite handler: internal error on %s %s: %v", c.Method(), c.Path(), err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
			"code": "INTERNAL_ERROR", "message": "حدث خطأ داخلي في الخادم",
		})
	}
}

// decodeRouteParam decodes one URL route param (Lite security.ts
// decodeRouteParam): clients send JIDs percent-encoded
// (encodeURIComponent — the Lite UI does this for every :deviceId /
// :jid), and Fiber leaves route params encoded, so a raw %40 would
// otherwise normalize into a phantom JID
// ("3333333333%40s.whatsapp.net" → "333333333340@s.whatsapp.net" —
// caught by the PR12 smoke boot). An undecodable param is a 400.
// decodedParam is decodeRouteParam for call sites that treat an
// undecodable param as simply not found downstream (D27 repair:
// inbox/send routes read :deviceId/:jid raw, so %40 JIDs 404ed
// while literal @ worked; S3 extended it to groups, schedules and
// the /devices/:id routes — group mark-read 400ed on %40g.us).
// Every handler param that can carry a device id or JID goes
// through decodedParam/decodeRouteParam; the remaining raw params
// are numeric ids (users/roles/canned/notes/chat-lists) or uuids
// (tenants/plans/gateways/webhook connection), which never encode.
func decodedParam(c fiber.Ctx, name string) string {
	decoded, err := decodeRouteParam(c, name)
	if err != nil {
		return strings.Clone(c.Params(name))
	}
	return decoded
}

func decodeRouteParam(c fiber.Ctx, name string) (string, error) {
	decoded, err := url.PathUnescape(c.Params(name))
	if err != nil {
		return "", &service.ValidationError{Msg: "invalid route param"}
	}
	// Clone: PathUnescape returns its input unallocated when there
	// is nothing to unescape, and c.Params aliases Fiber's reusable
	// request buffer — a param stored beyond the request (schedule
	// recipient phone, ownership chat_jid) was silently overwritten
	// by later requests ("628123456789@..." became
	// "les123456789@..." from a following /schedules path; found by
	// the F-18 race gate, TestScheduleInboxRoutes).
	return strings.Clone(decoded), nil
}

// decodeJSON parses a request body, or answers 400 when it is not valid JSON.
func decodeJSON(c fiber.Ctx, dst any) error {
	if len(c.Body()) == 0 {
		return nil
	}
	if err := json.Unmarshal(c.Body(), dst); err != nil {
		// Return a real error (never write-then-nil): callers halt
		// via writeError, so a rejected body can never fall through
		// into a mutation with a zero-value request.
		return &service.ValidationError{Msg: "invalid JSON body"}
	}
	return nil
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func formatTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := formatTime(*t)
	return &s
}

func parseTimePtr(s *string) (*time.Time, error) {
	if s == nil || *s == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, *s)
	if err != nil {
		return nil, &service.ValidationError{Msg: "expires_at must be an RFC3339 timestamp"}
	}
	return &t, nil
}

// --- Response shapes (password hashes are never rendered) ---

type planResponse struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	MaxDevices        int    `json:"max_devices"`
	MaxUsers          int    `json:"max_users"`
	StorageQuotaBytes int64  `json:"storage_quota_bytes"`
	DiskQuotaBytes    int64  `json:"disk_quota_bytes"`
	DurationDays      int    `json:"duration_days"`
	// Landing display fields (migration 016, spec D-L3).
	// PriceAmount is integer minor units (14900 = 149.00).
	NameAR           string `json:"name_ar"`
	NameEN           string `json:"name_en"`
	FeaturesAR       string `json:"features_ar"`
	FeaturesEN       string `json:"features_en"`
	PriceAmount      int64  `json:"price_amount"`
	PriceCurrency    string `json:"price_currency"`
	PricePeriod      string `json:"price_period"`
	VisibleOnLanding bool   `json:"visible_on_landing"`
	SortOrder        int    `json:"sort_order"`
	IsTrial          bool   `json:"is_trial"`
	// Restricted-Blast knobs (migration 021). Cap 0 = forbidden.
	BlastEnabled                  bool `json:"blast_enabled"`
	BlastDailyCapPerDevice        int  `json:"blast_daily_cap_per_device"`
	BlastDailyCapTenant           int  `json:"blast_daily_cap_tenant"`
	BlastMaxRecipientsPerCampaign int  `json:"blast_max_recipients_per_campaign"`
	// GateLocked is the LITE_BLAST_FEATURE_GATE activation lock
	// (not a stored plan field): true while Blast cannot be
	// enabled/started regardless of blast_enabled. Carried on every
	// plan response so admin clients fail closed.
	GateLocked bool   `json:"gate_locked"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

func toPlanResponse(p *store.Plan) planResponse {
	return planResponse{
		ID: p.ID, Name: p.Name, MaxDevices: p.MaxDevices, MaxUsers: p.MaxUsers,
		StorageQuotaBytes: p.StorageQuotaBytes, DiskQuotaBytes: p.DiskQuotaBytes, DurationDays: p.DurationDays,
		NameAR: p.NameAR, NameEN: p.NameEN, FeaturesAR: p.FeaturesAR, FeaturesEN: p.FeaturesEN,
		PriceAmount: p.PriceAmount, PriceCurrency: p.PriceCurrency, PricePeriod: p.PricePeriod,
		VisibleOnLanding: p.VisibleOnLanding, SortOrder: p.SortOrder, IsTrial: p.IsTrial,
		BlastEnabled: p.BlastEnabled, BlastDailyCapPerDevice: p.BlastDailyCapPerDevice,
		BlastDailyCapTenant:           p.BlastDailyCapTenant,
		BlastMaxRecipientsPerCampaign: p.BlastMaxRecipientsPerCampaign,
		GateLocked:                    !service.BlastFeatureGateOpen(),
		CreatedAt:                     formatTime(p.CreatedAt), UpdatedAt: formatTime(p.UpdatedAt),
	}
}

// trialSettingsResponse is the platform trial terms (spec D-L4),
// super-admin only via /api/admin/trial-settings. Quota 0 =
// unlimited, the existing plan convention.
type trialSettingsResponse struct {
	Enabled           bool   `json:"enabled"`
	DurationDays      int    `json:"duration_days"`
	MaxDevices        int    `json:"max_devices"`
	MaxUsers          int    `json:"max_users"`
	StorageQuotaBytes int64  `json:"storage_quota_bytes"`
	DiskQuotaBytes    int64  `json:"disk_quota_bytes"`
	UpdatedAt         string `json:"updated_at"`
}

func toTrialSettingsResponse(ts *store.TrialSettings) trialSettingsResponse {
	return trialSettingsResponse{
		Enabled: ts.Enabled, DurationDays: ts.DurationDays,
		MaxDevices: ts.MaxDevices, MaxUsers: ts.MaxUsers,
		StorageQuotaBytes: ts.StorageQuotaBytes, DiskQuotaBytes: ts.DiskQuotaBytes,
		UpdatedAt: formatTime(ts.UpdatedAt),
	}
}

type tenantResponse struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	PlanID    string  `json:"plan_id"`
	ExpiresAt *string `json:"expires_at"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
}

func toTenantResponse(t *store.Tenant) tenantResponse {
	return tenantResponse{
		ID: t.ID, Name: t.Name, PlanID: t.PlanID,
		ExpiresAt: formatTimePtr(t.ExpiresAt),
		CreatedAt: formatTime(t.CreatedAt), UpdatedAt: formatTime(t.UpdatedAt),
	}
}

type userResponse struct {
	ID          int64   `json:"id"`
	TenantID    *string `json:"tenant_id"`
	Username    string  `json:"username"`
	DisplayName string  `json:"display_name"`
	Role        string  `json:"role"`
	IsActive    bool    `json:"is_active"`
	CreatedAt   string  `json:"created_at"`
}

func toUserResponse(u *store.User) userResponse {
	return userResponse{
		ID: u.ID, TenantID: u.TenantID, Username: u.Username,
		DisplayName: u.DisplayName, Role: u.Role, IsActive: u.IsActive,
		CreatedAt: formatTime(u.CreatedAt),
	}
}

// --- Tenant-scoped tenancy routes ---

// RegisterTenancyRoutes mounts the tenant-scoped tenancy routes on the
// Lite /api group (r): GET /api/tenancy returns the caller's own tenant
// (plan, expiry, quota usage). The route is guarded by RequireTenant: the
// tenant comes from the session (PR3 sets the locals); a request with no
// tenant gets 401.
func RegisterTenancyRoutes(r fiber.Router, tenants *service.TenantService) {
	r = gated(r) // F-14: every route must declare its gate
	r.Get("/tenancy", service.RequireTenant, func(c fiber.Ctx) error {
		tenantID, isSuper, err := service.TenantFromSession(c.Context())
		if err != nil {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"code": "UNAUTHORIZED", "message": "authentication required",
			})
		}
		if isSuper {
			// The platform super-admin has no tenant of its own.
			return c.JSON(fiber.Map{"tenant_id": nil, "super_admin": true})
		}
		tenant, err := tenants.GetTenant(c.Context(), tenantID)
		if err != nil {
			return writeError(c, err)
		}
		resp := toTenantResponse(tenant)
		out := fiber.Map{
			"tenant": resp, "super_admin": false,
		}
		if tenant.PlanID != "" {
			if plan, err := tenants.Store().GetPlan(c.Context(), tenant.PlanID); err == nil {
				out["plan"] = toPlanResponse(plan)
			}
		}
		if devices, err := tenants.Store().CountDevicesByTenant(c.Context(), tenantID); err == nil {
			out["devices_used"] = devices
		}
		if users, err := tenants.Store().CountUsersByTenant(c.Context(), tenantID); err == nil {
			out["users_used"] = users
		}
		if used, err := tenants.Store().StorageUsage(c.Context(), tenantID); err == nil {
			out["storage_used_bytes"] = used
		}
		return c.JSON(out)
	})
}
