package handler

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
)

// Misc routes (S8, inventory misc.ts/statuses.ts/calls.ts): statuses,
// newsletter list/directory, call reject and the calls list. All
// behind RequireAuth (the shared authed group) + the inventory's
// misc:* permission. Before S8 none of these were registered and a
// tenant user got the admin group's 403 "super-admin only".
//
// Envelopes mirror Lite: {code: "SUCCESS", message, results}.
func RegisterMiscRoutes(r fiber.Router, svc *service.MiscService) {
	r = gated(r) // F-14: every route must declare its gate
	statusRead := service.RequirePermission("misc", "status.read")
	channels := service.RequirePermission("misc", "channels.manage")
	callsReject := service.RequirePermission("misc", "calls.reject")
	accountsRead := service.RequirePermission("accounts", "read")
	accountsWrite := service.RequirePermission("accounts", "write")
	accountsPrivacy := service.RequirePermission("accounts", "privacy")

	r.Get("/misc/statuses", statusRead, func(c fiber.Ctx) error {
		res, err := svc.ListStatuses(c.Context(), service.SessionUserFromLocals(c),
			splitComma(c.Query("deviceIds")))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// Account privacy (Lite account.ts): accounts:read, not misc:*.
	// Registered here because MiscService already holds svc.User —
	// zero GOWA-owned file changes.
	r.Get("/devices/:deviceId/user/privacy", accountsRead, func(c fiber.Ctx) error {
		res, err := svc.AccountPrivacy(c.Context(),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Post("/devices/:deviceId/user/privacy", accountsPrivacy, func(c fiber.Ctx) error {
		var body struct {
			Setting any `json:"setting"`
			Value   any `json:"value"`
		}
		if len(c.Body()) > 0 {
			if err := json.Unmarshal(c.Body(), &body); err != nil {
				return writeError(c, &service.ValidationError{Msg: "invalid JSON body"})
			}
		}
		setting, _ := body.Setting.(string)
		value, _ := body.Value.(string)
		res, err := svc.ChangeAccountPrivacy(service.WithAcceptLanguage(c.Context(), c.Get("Accept-Language")),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c), setting, value)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث إعدادات الخصوصية", "results": res})
	})

	r.Get("/devices/:deviceId/user/lid", accountsRead, func(c fiber.Ctx) error {
		res, err := svc.LookupAccountLID(service.WithAcceptLanguage(c.Context(), c.Get("Accept-Language")),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c), c.Query("phone"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	// Account user/* siblings of privacy (Lite account.ts):
	// contacts, push name, avatar read/write and the info/check/
	// business-profile lookups. Same registration rationale as
	// privacy — MiscService holds svc.User, zero GOWA-owned changes.
	// connection_id arrives per the UI (query for contacts/avatar
	// lookup, body for pushname/avatar write, absent for
	// info/check/business-profile) and requestConnectionID +
	// ResolveDevice handle absent exactly as the privacy route does.
	r.Get("/devices/:deviceId/user/contacts", accountsRead, func(c fiber.Ctx) error {
		res, err := svc.AccountContacts(c.Context(),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Post("/devices/:deviceId/user/pushname", accountsWrite, func(c fiber.Ctx) error {
		// Lite reads push_name as unknown: a non-string is empty and
		// fails the required-name validation, not JSON decoding.
		var body struct {
			PushName any `json:"push_name"`
		}
		if len(c.Body()) > 0 {
			if err := json.Unmarshal(c.Body(), &body); err != nil {
				return writeError(c, &service.ValidationError{Msg: "invalid JSON body"})
			}
		}
		pushName, _ := body.PushName.(string)
		if err := svc.ChangeAccountPushName(service.WithAcceptLanguage(c.Context(), c.Get("Accept-Language")),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c), pushName); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث اسم الحساب"})
	})

	r.Post("/devices/:deviceId/user/about", accountsWrite, func(c fiber.Ctx) error {
		var body struct {
			About any `json:"about"`
		}
		if len(c.Body()) > 0 {
			if err := json.Unmarshal(c.Body(), &body); err != nil {
				return writeError(c, &service.ValidationError{Msg: "invalid JSON body"})
			}
		}
		about, _ := body.About.(string)
		if err := svc.ChangeAccountAbout(service.WithAcceptLanguage(c.Context(), c.Get("Accept-Language")),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c), about); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث النبذة"})
	})

	r.Post("/devices/:deviceId/user/avatar", accountsWrite, func(c fiber.Ctx) error {
		var body struct {
			Filename   any `json:"filename"`
			MimeType   any `json:"mimeType"`
			DataBase64 any `json:"dataBase64"`
		}
		if len(c.Body()) > 0 {
			if err := json.Unmarshal(c.Body(), &body); err != nil {
				return writeError(c, &service.ValidationError{Msg: "invalid JSON body"})
			}
		}
		str := func(v any) string { s, _ := v.(string); return s }
		if err := svc.ChangeAccountAvatar(service.WithAcceptLanguage(c.Context(), c.Get("Accept-Language")),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c),
			service.AccountAvatarUpload{
				Filename:   str(body.Filename),
				MimeType:   str(body.MimeType),
				DataBase64: str(body.DataBase64),
			}); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث الصورة الشخصية"})
	})

	r.Delete("/devices/:deviceId/user/avatar", accountsWrite, func(c fiber.Ctx) error {
		if err := svc.RemoveAccountAvatar(c.Context(),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c)); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم حذف الصورة الشخصية"})
	})

	r.Get("/devices/:deviceId/user/avatar", accountsRead, func(c fiber.Ctx) error {
		res, err := svc.LookupAccountAvatar(service.WithAcceptLanguage(c.Context(), c.Get("Accept-Language")),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c),
			c.Query("phone"), c.Query("is_preview") == "true", c.Query("is_community") == "true")
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Get("/devices/:deviceId/user/info", accountsRead, func(c fiber.Ctx) error {
		res, err := svc.LookupAccountInfo(service.WithAcceptLanguage(c.Context(), c.Get("Accept-Language")),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c), c.Query("phone"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Get("/devices/:deviceId/user/check", accountsRead, func(c fiber.Ctx) error {
		res, err := svc.LookupAccountCheck(service.WithAcceptLanguage(c.Context(), c.Get("Accept-Language")),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c), c.Query("phone"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Get("/devices/:deviceId/user/business-profile", accountsRead, func(c fiber.Ctx) error {
		res, err := svc.LookupBusinessProfile(service.WithAcceptLanguage(c.Context(), c.Get("Accept-Language")),
			service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c), c.Query("phone"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Get("/devices/:deviceId/newsletters", channels, func(c fiber.Ctx) error {
		res, err := svc.ListNewsletters(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Get("/devices/:deviceId/newsletters/directory", channels, func(c fiber.Ctx) error {
		limit, _ := strconv.Atoi(strings.TrimSpace(c.Query("limit")))
		res, err := svc.NewsletterDirectory(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c),
			service.NewsletterDirectoryQuery{
				View:         c.Query("view"),
				SearchText:   c.Query("search_text"),
				CountryCodes: c.Query("country_codes"),
				Categories:   c.Query("categories"),
				Cursor:       c.Query("cursor"),
				Limit:        limit,
			})
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})

	r.Post("/devices/:deviceId/call/reject", callsReject, func(c fiber.Ctx) error {
		var body struct {
			CallerJID string `json:"caller_jid"`
			CallID    string `json:"call_id"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if err := svc.RejectCall(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c), body.CallerJID, body.CallID); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم رفض المكالمة"})
	})

	r.Get("/devices/:deviceId/calls", callsReject, func(c fiber.Ctx) error {
		limit, _ := strconv.Atoi(strings.TrimSpace(c.Query("limit")))
		offset, _ := strconv.Atoi(strings.TrimSpace(c.Query("offset")))
		res, err := svc.ListCalls(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c),
			limit, offset, c.Query("chat_jid"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})
}
