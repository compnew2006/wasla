package handler

import (
	"github.com/gofiber/fiber/v3"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
)

// RegisterSettingsRoutes mounts the Lite settings APIs (PR15). The
// routes follow Lite's server/routes/auth.ts:46-48 (GOWA settings),
// chat-lifecycle.ts:38,47 (inbox policy), account.ts:43,63 (close
// ratings) and misc.ts:49-50 (call auto-reject). Gates come from the
// PR9 RBAC inventory; the cross-tenant 404 comes from the device
// resolution, not from a permission check (R-T4).
func RegisterSettingsRoutes(r fiber.Router, settings *service.SettingsService) {
	r = gated(r) // F-14: every route must declare its gate
	gowa := r.Group("/settings/gowa")
	gowa.Get("/", service.RequirePermission("settings", "read"), func(c fiber.Ctx) error {
		got, err := settings.GetGowaSettings(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم جلب إعدادات خادم gowa", "results": got})
	})
	gowa.Put("/", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		var body struct {
			URL           *string `json:"gowa_url"`
			Username      *string `json:"gowa_username"`
			Password      *string `json:"gowa_password"`
			ClearPassword bool    `json:"clear_password"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		got, err := settings.UpdateGowaSettings(c.Context(), service.GowaSettingsInput{
			URL: body.URL, Username: body.Username, Password: body.Password, ClearPassword: body.ClearPassword,
		})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم حفظ إعدادات خادم gowa", "results": got})
	})
	gowa.Post("/test", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		var body struct {
			URL      *string `json:"gowa_url"`
			Username *string `json:"gowa_username"`
			Password *string `json:"gowa_password"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		got, err := settings.TestGowaSettings(c.Context(), service.GowaSettingsInput{
			URL: body.URL, Username: body.Username, Password: body.Password,
		})
		if err != nil {
			return writeError(c, err)
		}
		if got.OK {
			return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم الاتصال بنجاح", "results": got})
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تعذر الاتصال بخادم gowa", "results": got})
	})

	policy := r.Group("/settings/inbox-policy")
	policy.Get("/", service.RequireAnyPermission("chats:read", "settings:read", "settings:write"), func(c fiber.Ctx) error {
		got, err := settings.GetInboxPolicy(c.Context())
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم جلب سياسة البريد", "results": got})
	})
	policy.Put("/", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		var body struct {
			Unassigned *string `json:"unassigned_reply_policy"`
			Closed     *string `json:"closed_reply_policy"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		got, err := settings.UpdateInboxPolicy(c.Context(), body.Unassigned, body.Closed)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم حفظ سياسة البريد", "results": got})
	})

	// Agent name with the message (owner order 2026-12-21): any
	// chat reader may GET it (the composer preview needs mode,
	// format and the caller's own display name); only
	// settings:write (tenant admin) may change the policy.
	agentName := r.Group("/settings/agent-name")
	agentName.Get("/", service.RequireAnyPermission("chats:read", "settings:read", "settings:write"), func(c fiber.Ctx) error {
		got, err := settings.GetAgentNamePolicy(c.Context(), service.SessionUserFromLocals(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم جلب إعدادات اسم الوكيل", "results": got})
	})
	agentName.Put("/", service.RequirePermission("settings", "write"), func(c fiber.Ctx) error {
		var body struct {
			Mode      *string `json:"mode"`
			Format    *string `json:"format"`
			AllowSkip *bool   `json:"allow_skip"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		got, err := settings.UpdateAgentNamePolicy(c.Context(), service.SessionUserFromLocals(c), body.Mode, body.Format, body.AllowSkip)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم حفظ إعدادات اسم الوكيل", "results": got})
	})

	devices := r.Group("/devices/:deviceId")
	devices.Get("/close-ratings", service.RequirePermission("accounts", "read"), func(c fiber.Ctx) error {
		deviceID, err := decodeRouteParam(c, "deviceId")
		if err != nil {
			return writeError(c, err)
		}
		connID := requestConnectionID(c)
		got, err := settings.GetCloseRatings(c.Context(), deviceID, connID)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم جلب إعدادات التقييم", "results": got})
	})
	devices.Put("/close-ratings", service.RequirePermission("accounts", "write"), func(c fiber.Ctx) error {
		deviceID, err := decodeRouteParam(c, "deviceId")
		if err != nil {
			return writeError(c, err)
		}
		connID := requestConnectionID(c)
		var body struct {
			Enabled      *bool   `json:"enabled"`
			Prompt       *string `json:"prompt_message"`
			PromptLegacy *string `json:"prompt"`
			Mode         *string `json:"mode"`
			CooldownDays *int    `json:"cooldown_days"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		prompt := body.Prompt
		if prompt == nil {
			prompt = body.PromptLegacy
		}
		got, err := settings.UpdateCloseRatings(c.Context(), deviceID, connID, body.Enabled, prompt, body.Mode, body.CooldownDays)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم حفظ إعدادات التقييم", "results": got})
	})
	devices.Get("/call/auto-reject", service.RequirePermission("misc", "calls.reject"), func(c fiber.Ctx) error {
		deviceID, err := decodeRouteParam(c, "deviceId")
		if err != nil {
			return writeError(c, err)
		}
		connID := requestConnectionID(c)
		got, err := settings.GetCallAutoReject(c.Context(), deviceID, connID)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم جلب إعدادات الرفض التلقائي", "results": got})
	})
	devices.Put("/call/auto-reject", service.RequirePermission("misc", "calls.reject"), func(c fiber.Ctx) error {
		deviceID, err := decodeRouteParam(c, "deviceId")
		if err != nil {
			return writeError(c, err)
		}
		connID := requestConnectionID(c)
		var body struct {
			Enabled      *bool   `json:"enabled"`
			ReplyMessage *string `json:"reply_message"`
			ResetMessage bool    `json:"reset_message"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		got, err := settings.UpdateCallAutoReject(c.Context(), deviceID, connID, body.Enabled, body.ReplyMessage, body.ResetMessage)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم حفظ إعدادات الرفض التلقائي للمكالمات", "results": got})
	})
}
