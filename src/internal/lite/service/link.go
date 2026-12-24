package service

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// SendLink sends a link message with optional custom preview
// (upstream v10.5 preview_title/preview_description/
// preview_thumbnail_url on POST /send/link). Lite never exposed
// send-link at all. Rules mirror the send family: tenancy 404,
// device grant 403 (nil fail-closed), inbox policy, idempotency
// claim/replay/unknown. Lite never fetches the URLs itself — they
// pass to the gateway, which owns download-time address/redirect
// checks; Lite only validates shape (http/https, upstream length
// Preview title/description/thumbnail are SENDER-SUPPLIED and are NOT
// verified against the site — never present them as verified; the
// real URL stays in the caption/link fields visible to recipients.
// caps) before dispatch. Status styles (background_color etc.) are
// NOT exposed: they only apply to status@broadcast and Lite has no
// status-posting surface (statuses are read-only, excluded from
// the inbox) — documented in HANDOFF §50, not invented here.

type LinkPreview struct {
	Title        string
	Description  string
	ThumbnailURL string
}

func validHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (s *SendService) SendLink(ctx context.Context, caller *store.SessionUser, deviceID, chatJID, connectionID, link, caption string, preview LinkPreview, idempotencyKey string) (SendResult, error) {
	return s.SendLinkOpts(ctx, caller, deviceID, chatJID, connectionID, link, caption, preview, idempotencyKey, false)
}

// SendLinkOpts is SendLink with the one-message agent-signature
// skip for the caption (policy permitting).
func (s *SendService) SendLinkOpts(ctx context.Context, caller *store.SessionUser, deviceID, chatJID, connectionID, link, caption string, preview LinkPreview, idempotencyKey string, skipSignature bool) (SendResult, error) {
	link = strings.TrimSpace(link)
	caption = strings.TrimSpace(caption)
	preview.Title = strings.TrimSpace(preview.Title)
	preview.Description = strings.TrimSpace(preview.Description)
	preview.ThumbnailURL = strings.TrimSpace(preview.ThumbnailURL)
	if !validHTTPURL(link) {
		return SendResult{}, &ValidationError{Msg: "link must be an http(s) URL"}
	}
	if caption == "" {
		return SendResult{}, &ValidationError{Msg: "caption is required"}
	}
	if utf8.RuneCountInString(preview.Title) > 512 {
		return SendResult{}, &ValidationError{Msg: "preview_title is too long (512 characters max)"}
	}
	if utf8.RuneCountInString(preview.Description) > 2048 {
		return SendResult{}, &ValidationError{Msg: "preview_description is too long (2048 characters max)"}
	}
	if preview.ThumbnailURL != "" && !validHTTPURL(preview.ThumbnailURL) {
		return SendResult{}, &ValidationError{Msg: "preview_thumbnail_url must be an http(s) URL"}
	}
	tenantID, target, err := s.resolveSendTargetUser(ctx, deviceID, chatJID, connectionID)
	if err != nil {
		return SendResult{}, err
	}
	if err := assertDeviceGrant(caller, target.ConnectionID, target.StorageID); err != nil {
		return SendResult{}, err
	}
	if caller == nil || caller.User == nil {
		return SendResult{}, &ValidationError{Msg: "caller is required"}
	}
	if err := s.assertChatCreateAllowed(ctx, caller.User.ID, tenantID, target, chatJID); err != nil {
		return SendResult{}, err
	}
	if err := s.verifyEmbeddedSendTarget(ctx, target, chatJID); err != nil {
		return SendResult{}, err
	}
	key := normalizeIdempotencyKey(idempotencyKey)
	hashParts := []string{link, caption, preview.Title, preview.Description, preview.ThumbnailURL}
	if skipSignature {
		hashParts = append(hashParts, "skip-agent-signature")
	}
	meta := store.IdempotencyMeta{UserID: caller.User.ID, DeviceID: target.StorageID, ChatJID: chatJID, ConnectionID: target.ConnectionID, Kind: "link",
		ContentHash: pollContentHash(hashParts...)}
	outcome, replay, err := s.st.ClaimIdempotencyKey(ctx, tenantID, key, meta)
	if err != nil {
		return SendResult{}, err
	}
	switch outcome {
	case store.ClaimReplay:
		// Replay side-effect free: no dispatch/policy/cache refill.
		return SendResult{MessageID: replay.MessageID, Status: replay.Status, IdempotencyKey: key}, nil
	case store.ClaimInProgress:
		return SendResult{}, ErrSendInProgress
	case store.ClaimConflict:
		return SendResult{}, ErrIdempotencyConflict
	}

	if err := s.enforceSendPolicy(ctx, caller.User.ID, deviceID, chatJID, connectionID); err != nil {
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, err
	}
	// Agent name: identity always recorded; caption signed only
	// in customer mode under the dedup rule (see agent_name.go).
	ident := s.resolveAgentIdentity(ctx, caller.User.ID)
	signatureApplied := false
	policy, perr := readAgentNamePolicy(ctx, s.st, tenantID)
	if perr != nil {
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, perr
	}
	if policy.Mode == AgentNameModeCustomer {
		defer lockAgentChat(tenantID, target.ConnectionID, target.StorageID, chatJID)()
	}
	decision, derr := s.decideAgentSignature(ctx, policy, tenantID, target.ConnectionID, target.StorageID, chatJID, ident, caption, skipSignature)
	if derr != nil {
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, derr
	}
	caption, signatureApplied = decision.text, decision.applied
	messageID, sendErr := executeSend(func() (string, error) {
		if target.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, target)
			if err != nil {
				return "", err
			}
			resp, err := s.sender.SendLink(sendCtx, domainSend.LinkRequest{
				BaseRequest:         domainSend.BaseRequest{Phone: chatJID},
				PreviewTitle:        preview.Title,
				PreviewDescription:  preview.Description,
				PreviewThumbnailURL: preview.ThumbnailURL,
				Caption:             caption,
				Link:                link,
			})
			return resp.MessageID, err
		}
		var out struct {
			MessageID string `json:"message_id"`
			Status    string `json:"status"`
		}
		body := map[string]any{"phone": chatJID, "link": link, "caption": caption}
		if preview.Title != "" {
			body["preview_title"] = preview.Title
		}
		if preview.Description != "" {
			body["preview_description"] = preview.Description
		}
		if preview.ThumbnailURL != "" {
			body["preview_thumbnail_url"] = preview.ThumbnailURL
		}
		err := target.Client.FetchForDevice(ctx, http.MethodPost, "/send/link", nil, body, &out, target.GatewayID)
		return out.MessageID, err
	})
	if isSendOutcomeUnknown(sendErr) {
		s.completeIdempotency(ctx, tenantID, key, "unknown", nil)
		return SendResult{Status: "unknown", IdempotencyKey: key}, nil
	}
	if sendErr != nil {
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, sendErr
	}
	s.completeIdempotency(ctx, tenantID, key, "sent",
		&store.IdempotencyResult{MessageID: messageID, Status: "sent"})
	s.cacheSentText(ctx, tenantID, caller.User.ID, connectionID, deviceID, chatJID, messageID, caption, "", ident, signatureApplied)
	return SendResult{MessageID: messageID, Status: "sent", IdempotencyKey: key}, nil
}
