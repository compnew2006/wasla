package handler

import (
	"mime"
	"mime/multipart"
	"path/filepath"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
)

// Send routes (PR6): the Lite inbox send endpoints
// (server/routes/inbox-messages.ts). All behind RequireAuth (the
// shared authed group); tenancy is enforced in the service.
// Permission gates (PR9) apply per the inventory: send / send-media /
// reaction / forward are chats:write, revoke is any-permission
// chats:create (migration 030) is conditional — it binds only the
// first send to a never-contacted chat — so it cannot be a route
// gate; the service enforces it (403 CHATS_CREATE_FORBIDDEN).
// chats:revoke | chats:revoke_own (the ownership proof inside the
// service still applies to revoke_own callers — C2), history is
// any-permission chats:read | groups:read.
func RegisterSendRoutes(r fiber.Router, svc *service.SendService) {
	// Restricted Blast (migration 021) mounts here — the Lite
	// wiring seam — so cmd/rest.go (GOWA-owned, D30) is untouched.
	// svc.Blast() also starts the engine worker exactly once.
	RegisterBlastRoutes(r, svc.Blast())
	r = gated(r) // F-14: every route must declare its gate
	r.Post("/unified/chats/:deviceId/:jid/send", service.RequirePermission("chats", "write"), func(c fiber.Ctx) error {
		userID := service.SessionUserFromLocals(c).User.ID
		var body struct {
			Message            string `json:"message"`
			ReplyMessageID     string `json:"reply_message_id"`
			IdempotencyKey     string `json:"idempotency_key"`
			SkipAgentSignature bool   `json:"skip_agent_signature"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.SendTextOpts(c.Context(), userID,
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c),
			body.Message, body.ReplyMessageID, body.IdempotencyKey, body.SkipAgentSignature)
		if err != nil {
			return writeError(c, err)
		}
		// A gateway timeout is not an error: 200 with
		// SEND_STATUS_UNKNOWN (Lite inbox-messages.ts).
		code := "SUCCESS"
		if res.Status == "unknown" {
			code = "SEND_STATUS_UNKNOWN"
		}
		return c.JSON(fiber.Map{"code": code, "message": "ok", "results": fiber.Map{
			"message_id": res.MessageID, "status": res.Status, "idempotency_key": res.IdempotencyKey,
		}})
	})

	r.Post("/unified/chats/:deviceId/:jid/send-media", service.RequirePermission("chats", "write"), func(c fiber.Ctx) error {
		userID := service.SessionUserFromLocals(c).User.ID
		fh, err := c.FormFile("file")
		if err != nil || fh == nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "VALIDATION_ERROR", "message": "file is required",
			})
		}
		res, err := svc.SendMediaOpts(c.Context(), userID,
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c),
			service.MediaUpload{
				File:     fh,
				Filename: fh.Filename,
				MIMEType: mediaUploadMIME(c, fh),
				Caption:  strings.TrimSpace(c.FormValue("caption")),
				AsNote:   c.FormValue("as_note") == "true",
			}, strings.TrimSpace(c.FormValue("idempotency_key")),
			c.FormValue("skip_agent_signature") == "true")
		if err != nil {
			return writeError(c, err)
		}
		code := "SUCCESS"
		if res.Status == "unknown" {
			code = "SEND_STATUS_UNKNOWN"
		}
		// The idempotency key is NOT echoed back for media (Lite).
		return c.JSON(fiber.Map{"code": code, "message": "ok", "results": fiber.Map{
			"message_id": res.MessageID, "status": res.Status,
		}})
	})

	r.Post("/unified/chats/:deviceId/:jid/presence", service.RequirePermission("chats", "write"), func(c fiber.Ctx) error {
		var body struct {
			Action string `json:"action"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if err := svc.SendChatPresence(c.Context(), service.SessionUserFromLocals(c).User.ID,
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c), body.Action); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{"action": body.Action}})
	})

	r.Post("/unified/chats/:deviceId/:jid/send-link", service.RequirePermission("chats", "write"), func(c fiber.Ctx) error {
		var body struct {
			Link                string `json:"link"`
			Caption             string `json:"caption"`
			PreviewTitle        string `json:"preview_title"`
			PreviewDescription  string `json:"preview_description"`
			PreviewThumbnailURL string `json:"preview_thumbnail_url"`
			IdempotencyKey      string `json:"idempotency_key"`
			SkipAgentSignature  bool   `json:"skip_agent_signature"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.SendLinkOpts(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c),
			body.Link, body.Caption,
			service.LinkPreview{Title: body.PreviewTitle, Description: body.PreviewDescription, ThumbnailURL: body.PreviewThumbnailURL},
			body.IdempotencyKey, body.SkipAgentSignature)
		if err != nil {
			return writeError(c, err)
		}
		code := "SUCCESS"
		if res.Status == "unknown" {
			code = "SEND_STATUS_UNKNOWN"
		}
		return c.JSON(fiber.Map{"code": code, "message": "ok", "results": fiber.Map{
			"message_id": res.MessageID, "status": res.Status, "idempotency_key": res.IdempotencyKey,
		}})
	})

	r.Post("/unified/chats/:deviceId/:jid/messages/:messageId/reaction", service.RequirePermission("chats", "write"), func(c fiber.Ctx) error {
		userID := service.SessionUserFromLocals(c).User.ID
		var body struct {
			Emoji string `json:"emoji"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.ReactToMessage(c.Context(), userID,
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c),
			decodedParam(c, "messageId"), body.Emoji)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
			"message_id": res.MessageID, "status": res.Status,
		}})
	})

	r.Post("/unified/chats/:deviceId/:jid/poll", service.RequirePermission("chats", "write"), func(c fiber.Ctx) error {
		var body struct {
			Question       string   `json:"question"`
			Options        []string `json:"options"`
			MaxAnswer      int      `json:"max_answer"`
			IdempotencyKey string   `json:"idempotency_key"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.SendPoll(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c),
			body.Question, body.Options, body.MaxAnswer, body.IdempotencyKey)
		if err != nil {
			return writeError(c, err)
		}
		code := "SUCCESS"
		if res.Status == "unknown" {
			code = "SEND_STATUS_UNKNOWN"
		}
		return c.JSON(fiber.Map{"code": code, "message": "ok", "results": fiber.Map{
			"message_id": res.MessageID, "status": res.Status, "idempotency_key": res.IdempotencyKey,
		}})
	})

	r.Post("/unified/chats/:deviceId/:jid/messages/:messageId/poll-vote", service.RequirePermission("chats", "write"), func(c fiber.Ctx) error {
		var body struct {
			Options        *[]string `json:"options"`
			IdempotencyKey string    `json:"idempotency_key"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.VotePoll(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c),
			decodedParam(c, "messageId"), body.Options, body.IdempotencyKey)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
			"message_id": res.MessageID, "status": res.Status, "idempotency_key": res.IdempotencyKey,
		}})
	})

	r.Post("/unified/chats/:deviceId/:jid/messages/:messageId/revoke", service.RequireAnyPermission("chats:revoke", "chats:revoke_own"), func(c fiber.Ctx) error {
		res, err := svc.RevokeMessage(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c),
			decodedParam(c, "messageId"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
			"message_id": res.MessageID, "status": res.Status,
		}})
	})

	r.Post("/unified/chats/:deviceId/:jid/messages/:messageId/edit", service.RequirePermission("chats", "write"), func(c fiber.Ctx) error {
		var body struct {
			Message string `json:"message"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.EditMessage(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c),
			decodedParam(c, "messageId"), body.Message)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
			"message_id": res.MessageID, "status": res.Status,
		}})
	})

	r.Post("/unified/chats/:deviceId/:jid/messages/:messageId/forward", service.RequirePermission("chats", "write"), func(c fiber.Ctx) error {
		userID := service.SessionUserFromLocals(c).User.ID
		var body struct {
			TargetDeviceID   string `json:"target_device_id"`
			TargetJID        string `json:"target_jid"`
			TargetConnection string `json:"target_connection_id"`
			Content          string `json:"content"`
			MediaType        string `json:"media_type"`
			Filename         string `json:"filename"`
			IdempotencyKey   string `json:"idempotency_key"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		if strings.TrimSpace(body.TargetJID) == "" {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "VALIDATION_ERROR", "message": "target_jid is required",
			})
		}
		res, err := svc.ForwardMessage(c.Context(), userID,
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c),
			decodedParam(c, "messageId"),
			body.TargetDeviceID, body.TargetJID, body.TargetConnection,
			body.Content, body.MediaType, body.Filename, body.IdempotencyKey)
		if err != nil {
			return writeError(c, err)
		}
		code := "SUCCESS"
		if res.Status == "unknown" {
			code = "SEND_STATUS_UNKNOWN"
		}
		return c.JSON(fiber.Map{"code": code, "message": "ok", "results": fiber.Map{
			"message_id": res.MessageID, "status": res.Status, "idempotency_key": res.IdempotencyKey,
		}})
	})

	r.Post("/unified/chats/:deviceId/:jid/history", service.RequireAnyPermission("chats:read", "groups:read"), func(c fiber.Ctx) error {
		userID := service.SessionUserFromLocals(c).User.ID
		var body struct {
			Count int `json:"count"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		res, err := svc.RequestHistory(c.Context(), userID,
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c), body.Count)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": res})
	})
}

// mediaUploadMIME resolves the upload's MIME type the way Lite does
// (inbox-message-send.ts: uploaded mimetype, then the mimeType form
// field), plus one Go-side fallback Lite never needs: the filename
// extension, for clients whose multipart part carries the generic
// application/octet-stream.
func mediaUploadMIME(c fiber.Ctx, fh *multipart.FileHeader) string {
	if mt := strings.TrimSpace(fh.Header.Get("Content-Type")); mt != "" && mt != "application/octet-stream" {
		return mt
	}
	if mt := strings.TrimSpace(c.FormValue("mimeType")); mt != "" {
		return mt
	}
	if ext := strings.ToLower(filepath.Ext(fh.Filename)); ext != "" {
		if mt := mime.TypeByExtension(ext); mt != "" {
			return strings.Split(mt, ";")[0]
		}
	}
	return "application/octet-stream"
}
