package handler

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
)

// Restricted-Blast routes (migrations 021-023), mounted from
// RegisterSendRoutes so cmd/rest.go (GOWA-owned, D30) is untouched.
//
// Authority (round 2): PLATFORM SUPER-ADMIN ONLY. Management lives
// under /api/admin/blast/* (GateSuperAdmin in the gate table —
// RequireAuth/RequireSuperAdmin enforce it regardless of group
// registration order) with an EXPLICIT tenant_id on every request
// (query parameter, or JSON body field on POSTs; both accepted).
// The tenant surface /api/blast/* stays mounted only to refuse
// everyone with 403 BLAST_SUPER_ADMIN_ONLY: no tenant role — not
// even the tenant system admin — has Blast, and no blast:*
// permission key exists. Cross-tenant ids answer 404.

// blastCampaignResponse is the ONE public campaign contract
// (shared with the Lite UI): counts = {total, pending, sent,
// failed, skipped} — sending folds into pending, total is the CSV
// row total, and skipped is DEFINED as every row that is not
// pending/sent/failed: opt-out, blocked, over-cap, cancelled and
// pre-send-recheck skips, plus creation-time exclusions with no
// recipient row (invalid_phone, duplicate, missing_opt_in,
// missing_variable, unresolved_lid_opt_out). Failed is separate
// (an attempt was made). The identity
// total = pending + sent + failed + skipped therefore always
// holds. No total_count/excluded_count duplicates in the surface.
func blastCampaignResponse(c *store.BlastCampaign) fiber.Map {
	pending := c.Counts["pending"] + c.Counts["sending"]
	sent := c.Counts["sent"]
	failed := c.Counts["failed"]
	skipped := c.TotalCount - pending - sent - failed
	if skipped < 0 {
		skipped = 0
	}
	counts := fiber.Map{
		"total":   c.TotalCount,
		"pending": pending,
		"sent":    sent,
		"failed":  failed,
		"skipped": skipped,
	}
	return fiber.Map{
		"id": c.ID, "name": c.Name, "device_id": c.DeviceID,
		"connection_id": c.ConnectionID, "message_template": c.Template,
		"status": c.Status, "interval_seconds": c.IntervalSeconds,
		"scheduled_at": formatTimePtr(c.ScheduledAt),
		"next_send_at": formatTimePtr(c.NextSendAt),
		"created_by":   c.CreatedBy,
		"counts":       counts,
		"created_at":   formatTime(c.CreatedAt), "updated_at": formatTime(c.UpdatedAt),
	}
}

func blastRecipientResponse(r *store.BlastRecipient) fiber.Map {
	return fiber.Map{
		"id": r.ID, "phone": r.Phone, "jid": r.JID, "status": r.Status,
		"opt_in_source": r.OptInSource, "opt_in_at": formatTime(r.OptInAt),
		"message_id": r.MessageID, "error": r.Error, "attempts": r.Attempts,
		"sent_at": formatTimePtr(r.SentAt),
	}
}

// blastPageParams parses and NORMALIZES limit/offset before any
// query: the values echoed in the list contract are the applied
// values (absent limit → default 100, never 0; over-ceiling → 500;
// negative offset → 0).
func blastPageParams(c fiber.Ctx) (limit, offset int) {
	limit, _ = strconv.Atoi(c.Query("limit"))
	offset, _ = strconv.Atoi(c.Query("offset"))
	return service.NormalizeBlastPage(limit, offset)
}

// blastListResponse is the ONE paged-list contract shared with the
// Lite UI (campaigns / opt-outs / opt-ins): the page and its
// pagination live inside results — {code, message,
// results:{data,total,limit,offset}} — never as siblings of results.
func blastListResponse(c fiber.Ctx, data []fiber.Map, total, limit, offset int) error {
	return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
		"data": data, "total": total, "limit": limit, "offset": offset,
	}})
}

// blastTenantContext resolves the explicit tenant_id (query first,
// then the JSON body's tenant_id when the handler already decoded
// one) and returns a context carrying it as the target tenant. The
// super-admin session itself carries no tenant; this explicit
// value is the only tenant a Blast operation can touch. Missing
// tenant_id is a 400; an unknown one is a 404 from the service.
func blastTenantContext(c fiber.Ctx, bodyTenantID string) (context.Context, error) {
	tenantID := strings.TrimSpace(c.Query("tenant_id"))
	if tenantID == "" {
		tenantID = strings.TrimSpace(bodyTenantID)
	}
	if tenantID == "" {
		return nil, &service.ValidationError{Msg: "tenant_id is required"}
	}
	return service.WithTenant(c.Context(), tenantID, false), nil
}

// blastForbidden is the tenant-surface refusal: 403 for every
// tenant caller, whatever their role (the gate table already
// denies the super-admin on these GateTenant routes).
func blastForbidden(c fiber.Ctx) error {
	return c.Status(fiber.StatusForbidden).JSON(fiber.Map{
		"code":    "BLAST_SUPER_ADMIN_ONLY",
		"message": "blast is restricted to the platform super-admin",
	})
}

// RegisterBlastRoutes mounts /api/admin/blast/* (super-admin) and
// the refusing /api/blast/* tenant surface on the authed group.
func RegisterBlastRoutes(r fiber.Router, svc *service.BlastService) {
	r = gated(r) // F-14: every route must declare its gate

	// Tenant surface: mounted only to refuse (403 always).
	tenant := r.Group("/blast")
	tenant.Get("/status", blastForbidden)
	tenant.Get("/devices", blastForbidden)
	tenant.Post("/preview", blastForbidden)
	tenant.Post("/campaigns", blastForbidden)
	tenant.Get("/campaigns", blastForbidden)
	tenant.Get("/campaigns/:id", blastForbidden)
	tenant.Post("/campaigns/:id/pause", blastForbidden)
	tenant.Post("/campaigns/:id/resume", blastForbidden)
	tenant.Post("/campaigns/:id/cancel", blastForbidden)
	tenant.Get("/opt-outs", blastForbidden)
	tenant.Post("/opt-outs", blastForbidden)
	tenant.Delete("/opt-outs/:phone", blastForbidden)
	tenant.Get("/opt-ins", blastForbidden)

	blast := r.Group("/admin/blast")

	blast.Get("/status", func(c fiber.Ctx) error {
		ctx, err := blastTenantContext(c, "")
		if err != nil {
			return writeError(c, err)
		}
		status, err := svc.Status(ctx, service.SessionUserFromLocals(c))
		if err != nil {
			return writeError(c, err)
		}
		perDevice := make([]fiber.Map, 0, len(status.UsagePerDevice))
		for _, row := range status.UsagePerDevice {
			perDevice = append(perDevice, fiber.Map{
				"device_id": row.DeviceID, "used": row.ReservedCount,
			})
		}
		// ONE public status contract (shared with the Lite UI):
		// caps = {daily_per_device, daily_tenant,
		// max_recipients_per_campaign}, usage_today.tenant +
		// usage_today.per_device[].used, enabled + gate_locked.
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
			"enabled":     status.Enabled,
			"gate_locked": status.GateLocked,
			"caps": fiber.Map{
				"daily_per_device":            status.DailyCapPerDevice,
				"daily_tenant":                status.DailyCapTenant,
				"max_recipients_per_campaign": status.MaxRecipients,
			},
			"usage_today": fiber.Map{
				"date": status.UsageDate, "tenant": status.UsageTenant,
				"per_device": perDevice,
			},
			"min_interval_seconds": status.MinIntervalSeconds,
			"max_interval_seconds": status.MaxIntervalSeconds,
		}})
	})

	// Sender picker for the selected tenant: each row carries the
	// sender PAIR {connection_id, device_id} (id repeats device_id
	// for older clients); preview/create take the pair back, and
	// absent connection_id means embedded only.
	blast.Get("/devices", func(c fiber.Ctx) error {
		ctx, err := blastTenantContext(c, "")
		if err != nil {
			return writeError(c, err)
		}
		devices, err := svc.ListDevices(ctx, service.SessionUserFromLocals(c))
		if err != nil {
			return writeError(c, err)
		}
		if devices == nil {
			devices = []service.BlastDeviceOption{}
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok",
			"results": fiber.Map{"devices": devices}})
	})

	blast.Post("/preview", func(c fiber.Ctx) error {
		var body struct {
			TenantID        string `json:"tenant_id"`
			DeviceID        string `json:"device_id"`
			ConnectionID    string `json:"connection_id"`
			MessageTemplate string `json:"message_template"`
			CSVText         string `json:"csv_text"`
			ScheduledAt     string `json:"scheduled_at"`
			IntervalSeconds *int   `json:"interval_seconds"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		ctx, err := blastTenantContext(c, body.TenantID)
		if err != nil {
			return writeError(c, err)
		}
		var scheduledAt *time.Time
		if strings.TrimSpace(body.ScheduledAt) != "" {
			t, err := time.Parse(time.RFC3339, strings.TrimSpace(body.ScheduledAt))
			if err != nil {
				return writeError(c, &service.ValidationError{Msg: "scheduled_at must be an RFC3339 timestamp"})
			}
			scheduledAt = &t
		}
		preview, err := svc.PreviewDraft(ctx, service.SessionUserFromLocals(c),
			service.BlastPreviewInput{
				DeviceID: body.DeviceID, ConnectionID: body.ConnectionID,
				Template: body.MessageTemplate, CSVText: body.CSVText,
				ScheduledAt: scheduledAt, IntervalSeconds: body.IntervalSeconds,
			})
		if err != nil {
			return writeError(c, err)
		}
		// Server preview proof (round 3): creation must present
		// preview_token for exactly this draft (tenant, device
		// pair, template, csv_text, scheduled_at,
		// interval_seconds) before preview_expires_at, or it
		// refuses 409 PREVIEW_STALE.
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
			"blast_enabled":      preview.Enabled,
			"total_rows":         preview.TotalRows,
			"valid_count":        preview.ValidCount,
			"excluded_count":     preview.ExcludedCount,
			"excluded":           preview.Excluded,
			"sample":             preview.Sample,
			"preview_token":      preview.PreviewToken,
			"draft_hash":         preview.DraftHash,
			"preview_expires_at": formatTime(preview.ExpiresAt),
			"device_id":          preview.DeviceID,
			"connection_id":      preview.ConnectionID,
			"scheduled_at":       formatTimePtr(preview.ScheduledAt),
			"interval_seconds":   preview.IntervalSeconds,
		}})
	})

	blast.Post("/campaigns", func(c fiber.Ctx) error {
		var body struct {
			TenantID        string `json:"tenant_id"`
			Name            string `json:"name"`
			DeviceID        string `json:"device_id"`
			ConnectionID    string `json:"connection_id"`
			MessageTemplate string `json:"message_template"`
			CSVText         string `json:"csv_text"`
			ScheduledAt     string `json:"scheduled_at"`
			IntervalSeconds *int   `json:"interval_seconds"`
			IdempotencyKey  string `json:"idempotency_key"`
			PreviewToken    string `json:"preview_token"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		ctx, err := blastTenantContext(c, body.TenantID)
		if err != nil {
			return writeError(c, err)
		}
		var scheduledAt *time.Time
		if strings.TrimSpace(body.ScheduledAt) != "" {
			t, err := time.Parse(time.RFC3339, strings.TrimSpace(body.ScheduledAt))
			if err != nil {
				return writeError(c, &service.ValidationError{Msg: "scheduled_at must be an RFC3339 timestamp"})
			}
			scheduledAt = &t
		}
		campaign, created, err := svc.CreateCampaign(ctx, service.SessionUserFromLocals(c),
			service.BlastCampaignInput{
				Name: body.Name, DeviceID: body.DeviceID, ConnectionID: body.ConnectionID,
				Template: body.MessageTemplate, CSVText: body.CSVText,
				ScheduledAt: scheduledAt, IntervalSeconds: body.IntervalSeconds,
				IdempotencyKey: body.IdempotencyKey, PreviewToken: body.PreviewToken,
			})
		if err != nil {
			return writeError(c, err)
		}
		status := fiber.StatusOK // idempotent replay
		if created {
			status = fiber.StatusCreated
		}
		return c.Status(status).JSON(fiber.Map{
			"code": "SUCCESS", "message": "ok", "results": blastCampaignResponse(campaign),
		})
	})

	blast.Get("/campaigns", func(c fiber.Ctx) error {
		ctx, err := blastTenantContext(c, "")
		if err != nil {
			return writeError(c, err)
		}
		limit, offset := blastPageParams(c)
		campaigns, total, err := svc.ListCampaigns(ctx, service.SessionUserFromLocals(c), limit, offset)
		if err != nil {
			return writeError(c, err)
		}
		out := make([]fiber.Map, 0, len(campaigns))
		for _, campaign := range campaigns {
			out = append(out, blastCampaignResponse(campaign))
		}
		return blastListResponse(c, out, total, limit, offset)
	})

	blast.Get("/campaigns/:id", func(c fiber.Ctx) error {
		ctx, err := blastTenantContext(c, "")
		if err != nil {
			return writeError(c, err)
		}
		limit, offset := blastPageParams(c)
		campaign, recipients, total, err := svc.GetCampaign(ctx, service.SessionUserFromLocals(c), c.Params("id"), limit, offset)
		if err != nil {
			return writeError(c, err)
		}
		out := make([]fiber.Map, 0, len(recipients))
		for _, recipient := range recipients {
			out = append(out, blastRecipientResponse(recipient))
		}
		resp := blastCampaignResponse(campaign)
		resp["recipients"] = out
		resp["recipients_total"] = total
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": resp})
	})

	transition := func(fn func(context.Context, *store.SessionUser, string) (*store.BlastCampaign, error)) fiber.Handler {
		return func(c fiber.Ctx) error {
			var body struct {
				TenantID string `json:"tenant_id"`
			}
			// Body is optional (tenant_id may ride the query).
			_ = decodeJSON(c, &body)
			ctx, err := blastTenantContext(c, body.TenantID)
			if err != nil {
				return writeError(c, err)
			}
			campaign, err := fn(ctx, service.SessionUserFromLocals(c), c.Params("id"))
			if err != nil {
				return writeError(c, err)
			}
			return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": blastCampaignResponse(campaign)})
		}
	}
	blast.Post("/campaigns/:id/pause", transition(svc.PauseCampaign))
	blast.Post("/campaigns/:id/resume", transition(svc.ResumeCampaign))
	blast.Post("/campaigns/:id/cancel", transition(svc.CancelCampaign))

	blast.Get("/opt-outs", func(c fiber.Ctx) error {
		ctx, err := blastTenantContext(c, "")
		if err != nil {
			return writeError(c, err)
		}
		limit, offset := blastPageParams(c)
		rows, total, err := svc.ListOptOuts(ctx, service.SessionUserFromLocals(c), limit, offset)
		if err != nil {
			return writeError(c, err)
		}
		out := make([]fiber.Map, 0, len(rows))
		for _, row := range rows {
			out = append(out, fiber.Map{
				"phone": row.Phone, "source": row.Source, "keyword": row.Keyword,
				"reason": row.Reason, "created_at": formatTime(row.CreatedAt),
				"device_id": row.DeviceID, "connection_id": row.ConnectionID,
			})
		}
		return blastListResponse(c, out, total, limit, offset)
	})

	blast.Post("/opt-outs", func(c fiber.Ctx) error {
		var body struct {
			TenantID string `json:"tenant_id"`
			Phone    string `json:"phone"`
			Reason   string `json:"reason"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		ctx, err := blastTenantContext(c, body.TenantID)
		if err != nil {
			return writeError(c, err)
		}
		row, created, err := svc.AddOptOut(ctx, service.SessionUserFromLocals(c), body.Phone, body.Reason)
		if err != nil {
			return writeError(c, err)
		}
		status := fiber.StatusOK
		if created {
			status = fiber.StatusCreated
		}
		return c.Status(status).JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
			"phone": row.Phone, "source": row.Source, "keyword": row.Keyword,
			"reason": row.Reason, "created_at": formatTime(row.CreatedAt),
			"device_id": row.DeviceID, "connection_id": row.ConnectionID,
		}})
	})

	blast.Delete("/opt-outs/:phone", func(c fiber.Ctx) error {
		ctx, err := blastTenantContext(c, "")
		if err != nil {
			return writeError(c, err)
		}
		// Round 16 mixed state: deleting the liftable record
		// while a STOP on an unproven identity link still
		// blocks must never answer bare success. The body
		// always states the outcome explicitly:
		// {removed, still_suppressed, warning?}; still
		// suppressed answers 409 BLAST_OPT_OUT_STILL_SUPPRESSED.
		// Round 17 UI-compat check (pinned Gowa-Lite 7873354):
		// deleteBlastOptOut awaits the DELETE and ignores the
		// body, and axios resolves any 2xx, so the normal
		// 200 JSON (removed:true, still_suppressed:false) is
		// compatible with the old 204 expectation; but a 409
		// rejected into a generic error toast with no list
		// invalidation even when the record WAS removed — the
		// UI now reads {removed, still_suppressed} and warns
		// honestly (Gowa-Lite fix + pin rebuild, round 17).
		removal, err := svc.RemoveOptOutWithState(ctx, service.SessionUserFromLocals(c), decodedParam(c, "phone"))
		if err != nil && removal == nil {
			return writeError(c, err)
		}
		results := fiber.Map{
			"removed":          removal.Removed,
			"still_suppressed": removal.StillSuppressed,
		}
		if removal.StillSuppressed {
			// Round 17: the warning must match what actually
			// happened — the file-side refusal deletes NOTHING
			// (removed:false), so it must never claim a record
			// was removed.
			if removal.Removed {
				results["warning"] = "opt-out record removed, but the recipient is still suppressed by a STOP on an unproven identity link; sends remain blocked until the identity is proven and consent postdates that STOP"
			} else {
				results["warning"] = "opt-out record was NOT removed: the recipient is still suppressed by a STOP on an unproven identity link, so nothing was deleted; sends remain blocked until the identity is proven and consent postdates that STOP"
			}
			return c.Status(fiber.StatusConflict).JSON(fiber.Map{
				"code":    "BLAST_OPT_OUT_STILL_SUPPRESSED",
				"message": "recipient is still suppressed by a STOP on an unproven identity link",
				"results": results,
			})
		}
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": results})
	})

	blast.Get("/opt-ins", func(c fiber.Ctx) error {
		ctx, err := blastTenantContext(c, "")
		if err != nil {
			return writeError(c, err)
		}
		limit, offset := blastPageParams(c)
		rows, total, err := svc.ListOptIns(ctx, service.SessionUserFromLocals(c), limit, offset)
		if err != nil {
			return writeError(c, err)
		}
		out := make([]fiber.Map, 0, len(rows))
		for _, row := range rows {
			out = append(out, fiber.Map{
				"phone": row.Phone, "source": row.Source,
				"opted_in_at": formatTime(row.OptedInAt), "recorded_by": row.RecordedBy,
				"device_id": row.DeviceID, "connection_id": row.ConnectionID,
				"csv_row_hash": row.CSVRowHash, "uploaded_at": formatTime(row.UploadedAt),
			})
		}
		return blastListResponse(c, out, total, limit, offset)
	})
}
