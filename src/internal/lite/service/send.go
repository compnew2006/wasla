package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	domainChat "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chat"
	domainMessage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/message"
	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/google/uuid"
)

// Send service (PR6): Lite send/reaction/revoke/forward/history.
//
// Mirrors Lite server/services/inbox-message-send.ts (Task 0.4/R1
// idempotency) and server/routes/inbox-messages.ts. The service owns
// idempotency, tenancy, quotas and the Lite cache writes; the actual
// delivery is delegated to GOWA's send/message/chat usecases (embedded
// devices) or to the remote gateway over HTTP (remote devices). It never
// reimplements sending.
//
// Idempotency contract (Lite): the key is claimed pending BEFORE the
// gateway call. A retry replays the stored result without a second
// gateway call. 'failed' (a definitive rejection: validation, a
// gateway 4xx, device not ready) may re-attempt; 'unknown' (the
// outcome is unconfirmed: timeout/cancel, a gateway 5xx or
// transport failure after dispatch, an embedded send error that is
// not a definitive rejection, or a claim abandoned mid-send) is
// terminal — never auto-resend, replay 'unknown' until the send is
// reconciled (store.ResolveUnknownIdempotencyKey). A key for a
// different send is a 409 conflict.

// ErrSendInProgress is returned when the idempotency key is already
// claimed by a send in flight (HTTP 409 SEND_ALREADY_IN_PROGRESS).
var ErrSendInProgress = errors.New("lite send: send already in progress")

// ErrIdempotencyConflict is returned when the key belongs to a
// different send (HTTP 409 IDEMPOTENCY_KEY_CONFLICT).
var ErrIdempotencyConflict = errors.New("lite send: idempotency key belongs to a different send")

// ErrPolicyEnforcerNotWired is returned by user sends when no inbox
// policy enforcer is wired: fail closed, never silently skip the
// policy (S2). System sends (SendSystemText) do not need one.
var ErrPolicyEnforcerNotWired = errors.New("lite send: inbox policy enforcer not wired")

// ErrSendOutcomeUnknown marks a system send whose outcome is
// unconfirmed (status 'unknown'): the message may already have
// gone out, so callers with a retry queue (close-rating prompt,
// away reply) must NOT automatically resend it. User sends surface
// 'unknown' as a result status instead (SEND_STATUS_UNKNOWN).
var ErrSendOutcomeUnknown = errors.New("lite send: send outcome unknown, not resending")

// errSendNotDispatched wraps a failure before any gateway dispatch
// (building the embedded device context): definitively not sent,
// so the claim completes 'failed' and may re-attempt.
var errSendNotDispatched = errors.New("lite send: not dispatched")

// errSendPanicked marks a send dispatch that panicked with something
// other than a device state: the message may or may not have gone
// out, so the outcome is 'unknown' (terminal, never auto-resent).
var errSendPanicked = errors.New("lite send: dispatch panicked")

// mapSendError maps a not-ready device to ErrDeviceNotReady (409
// DEVICE_NOT_READY, localized at the handler — the same mapping the
// privacy/account routes use, PR #121): an embedded DeviceStateError
// (returned, or panicked by utils.MustLogin and recovered in
// executeSend) and a remote gateway's 409 DEVICE_NOT_READY. Every
// other error passes through unchanged.
func mapSendError(err error) error {
	if err == nil {
		return nil
	}
	if mapped := deviceNotReadyOr(err); errors.Is(mapped, ErrDeviceNotReady) {
		return mapped
	}
	return gatewayDeviceNotReadyOr(err)
}

// executeSend runs one send dispatch (embedded usecase or remote
// gateway call) under a recover, so a panic can never strand the
// idempotency claim pending or kill the caller: a DeviceStateError
// panic (utils.MustLogin on an unlinked slot) is ErrDeviceNotReady
// (definitively not sent, 'failed', may re-attempt); any other panic
// is errSendPanicked (outcome unconfirmed, 'unknown', never
// auto-resent). Returned errors go through mapSendError.
func executeSend(fn func() (string, error)) (messageID string, err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(pkgError.DeviceStateError); ok {
				messageID, err = "", ErrDeviceNotReady
				return
			}
			log.Printf("lite send: dispatch panicked, outcome unknown: %v\n%s", r, debug.Stack())
			messageID, err = "", fmt.Errorf("%w: %v", errSendPanicked, r)
		}
	}()
	messageID, err = fn()
	return messageID, mapSendError(err)
}

// completeIdempotency records a claimed key's terminal state on
// every send branch (sent / failed / unknown). A completion failure
// is logged loudly: the claim stays pending and later resolves
// 'unknown' (never auto-resent), which is safe but must be visible.
func (s *SendService) completeIdempotency(ctx context.Context, tenantID, key, status string, result *store.IdempotencyResult) {
	if err := s.st.CompleteIdempotencyKey(ctx, tenantID, key, status, result); err != nil {
		log.Printf("lite send: complete idempotency key %s as %s failed: %v", key, status, err)
	}
}

// embeddedSendCtx builds the embedded device context for a dispatch:
// a not-ready device is ErrDeviceNotReady; any other failure is
// definitively not dispatched ('failed', may re-attempt).
func (s *SendService) embeddedSendCtx(ctx context.Context, target *ResolvedDevice) (context.Context, error) {
	sendCtx, err := s.deviceCtx(ctx, target.StorageID)
	if err != nil {
		if mapped := mapSendError(err); errors.Is(mapped, ErrDeviceNotReady) {
			return nil, mapped
		}
		return nil, fmt.Errorf("%w: %v", errSendNotDispatched, err)
	}
	return sendCtx, nil
}

// MaxMediaUploadBytes is Lite's 20 MiB media cap.
const MaxMediaUploadBytes = 20 * 1024 * 1024

// MaxCaptionLength is Lite's 4096-char caption cap.
const MaxCaptionLength = 4096

// LiteSender is the GOWA send usecase surface this service needs
// (domainSend.ISendUsecase, subset).
type LiteSender interface {
	SendText(ctx context.Context, req domainSend.MessageRequest) (domainSend.GenericResponse, error)
	SendImage(ctx context.Context, req domainSend.ImageRequest) (domainSend.GenericResponse, error)
	SendFile(ctx context.Context, req domainSend.FileRequest) (domainSend.GenericResponse, error)
	SendVideo(ctx context.Context, req domainSend.VideoRequest) (domainSend.GenericResponse, error)
	SendAudio(ctx context.Context, req domainSend.AudioRequest) (domainSend.GenericResponse, error)
	SendForward(ctx context.Context, req domainSend.ForwardRequest) (domainSend.GenericResponse, error)
	SendPoll(ctx context.Context, req domainSend.PollRequest) (domainSend.GenericResponse, error)
	SendLink(ctx context.Context, req domainSend.LinkRequest) (domainSend.GenericResponse, error)
	SendChatPresence(ctx context.Context, req domainSend.ChatPresenceRequest) (domainSend.GenericResponse, error)
}

// LiteMessenger is the GOWA message usecase surface this service needs.
type LiteMessenger interface {
	ReactMessage(ctx context.Context, req domainMessage.ReactionRequest) (domainMessage.GenericResponse, error)
	RevokeMessage(ctx context.Context, req domainMessage.RevokeRequest) (domainMessage.GenericResponse, error)
	UpdateMessage(ctx context.Context, req domainMessage.UpdateMessageRequest) (domainMessage.GenericResponse, error)
	PollVote(ctx context.Context, req domainMessage.PollVoteRequest) (domainMessage.GenericResponse, error)
}

// LiteChatter is the GOWA chat usecase surface this service needs.
type LiteChatter interface {
	RequestChatHistory(ctx context.Context, req domainChat.RequestChatHistoryRequest) (domainChat.RequestChatHistoryResponse, error)
}

// EmbeddedDeviceContext returns a context carrying the embedded GOWA
// device (whatsapp.ContextWithDevice), given the device's storage id.
// Injected from rest.go so this package stays free of the whatsapp
// infrastructure import.
type EmbeddedDeviceContext func(ctx context.Context, deviceID string) (context.Context, error)

// SendResult is the outcome of a send (Lite IdempotentSendResult).
type SendResult struct {
	MessageID      string `json:"message_id"`
	Status         string `json:"status"`
	IdempotencyKey string `json:"idempotency_key"`
}

// MediaUpload is one media send: the multipart file plus its metadata.
// The FileHeader is passed through to the GOWA usecase (embedded) or
// re-uploaded as multipart (remote); its Size drives the quota check.
type MediaUpload struct {
	File     *multipart.FileHeader
	Filename string
	MIMEType string
	Caption  string
	// AsNote sends a video as a round WhatsApp video note. It is
	// video-only and cannot carry a caption (upstream validation).
	AsNote bool
}

// SendService sends on behalf of one tenant's devices.
type SendService struct {
	st        *store.Store
	tenants   *TenantService
	devices   *DeviceService
	gateways  *GatewayService
	inbox     *InboxService
	sender    LiteSender
	messenger LiteMessenger
	chatter   LiteChatter
	hub       ws.Broadcaster
	deviceCtx EmbeddedDeviceContext

	// policyEnforcer enforces the inbox policy before a user send
	// (PR15: Lite enforceInboxPolicyBeforeSend, wired from
	// cmd/rest.go to LifecycleService.EnforceSendPolicy). It is
	// required for user sends — text, media, reaction, forward and
	// revoke all run it (S2); a nil enforcer fails closed with
	// ErrPolicyEnforcerNotWired. System sends (rating prompts,
	// away replies) bypass it via SendSystemText.
	policyEnforcer func(ctx context.Context, userID int64, deviceID, chatJID, connectionID string) error
	// policyChecker is the no-state-change access check (forward).
	policyChecker func(ctx context.Context, userID int64, deviceID, chatJID, connectionID string) error
	// policyPair is the atomic both-ends forward policy (Instinct
	// #248 note), built in NewSendService from the same store /
	// devices / hub — the policy path never touches the chat
	// usecase, so no extra wiring seam is needed. Used only when
	// a policy enforcer is wired (fail-closed preserved).
	policyPair *LifecycleService

	// blastSvc is the restricted-Blast service built lazily over
	// this SendService (its SendBlastText path is the engine's
	// sender); see Blast() in blast_engine.go.
	blastOnce sync.Once
	blastSvc  *BlastService
}

// SetPolicyEnforcer wires the inbox-policy hook. Passing nil does
// not disable the policy: user sends then fail closed.
func (s *SendService) SetPolicyEnforcer(fn func(ctx context.Context, userID int64, deviceID, chatJID, connectionID string) error) {
	s.policyEnforcer = fn
}

// SetPolicyChecker wires the access-check-only policy hook.
func (s *SendService) SetPolicyChecker(fn func(ctx context.Context, userID int64, deviceID, chatJID, connectionID string) error) {
	s.policyChecker = fn
}

func (s *SendService) checkSendPolicy(ctx context.Context, userID int64, deviceID, chatJID, connectionID string) error {
	if s.policyChecker == nil {
		// No checker wired: fall back to enforcer presence check
		// only — never run state changes pre-claim.
		if s.policyEnforcer == nil {
			return ErrPolicyEnforcerNotWired
		}
		return nil
	}
	return s.policyChecker(ctx, userID, deviceID, chatJID, connectionID)
}

// enforceSendPolicy runs the inbox policy for one user send,
// failing closed when no enforcer is wired.
// assertSendGrant re-checks the device grant for a user send
// BEFORE the idempotency claim, so a replay after grant revocation
// never returns the stored result (Instinct #234). Tenancy was
// already resolved (404 before 403).
func (s *SendService) assertSendGrant(ctx context.Context, userID int64, target *ResolvedDevice) error {
	su, err := s.sessionUserForID(ctx, userID)
	if err != nil {
		return err
	}
	return assertDeviceGrant(su, target.ConnectionID, target.StorageID)
}

func (s *SendService) enforceSendPolicy(ctx context.Context, userID int64, deviceID, chatJID, connectionID string) error {
	if s.policyEnforcer == nil {
		return ErrPolicyEnforcerNotWired
	}
	return s.policyEnforcer(ctx, userID, deviceID, chatJID, connectionID)
}

// sessionUserForID loads the caller's session user (role, permissions
// and the device allow-list) for one user id — the same shape the
// policy enforcer builds (LifecycleService.EnforceSendPolicy,
// service/lifecycle_policy.go:407). A surface that must assert the
// device grant but does not run the inbox policy (the history route)
// needs the allow-list, so it loads it the same way.
func (s *SendService) sessionUserForID(ctx context.Context, userID int64) (*store.SessionUser, error) {
	u, err := s.st.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.st.SessionUserForUser(ctx, u)
}

// SendSystemText sends one text message as the system (PR15: the
// close-rating prompt; S4: the business-hours away reply). It skips
// the inbox-policy enforcement — the prompt goes to a closed chat,
// which the policy blocks for users by design, and a system send
// has no user for the policy to evaluate — but keeps idempotency,
// tenancy and caching. The caller passes a fresh idempotency key
// per attempt (the away reply passes its pending-row key, so a
// retried fire replays instead of double-sending).
func (s *SendService) SendSystemText(ctx context.Context, userID int64, deviceID, chatJID, connectionID, message, idempotencyKey string) (SendResult, error) {
	res, err := s.sendText(ctx, userID, deviceID, chatJID, connectionID, message, "", idempotencyKey, sendTextOptions{})
	if err == nil && res.Status == "unknown" {
		// Unconfirmed: signal it as an error so retry queues stop
		// instead of resending a prompt/reply that may already
		// have gone out (the rating prompt passes no stable
		// idempotency key through the rest.go closure, so the
		// queue itself is the resend risk).
		return res, ErrSendOutcomeUnknown
	}
	return res, err
}

// SendBlastText sends one restricted-Blast message. It is ONLY for
// the Blast engine, after that engine's gates have all passed for
// this recipient (plan enabled, daily caps reserved, recorded
// opt-in, not opted out, chat not blocked — see blast_engine.go).
// An opted-in Blast recipient may have no prior conversation on
// the device, so this is the single send path allowed to start a
// new chat: it skips ONLY the embedded existing-chat verification
// (R15). Every other guarantee is unchanged — tenant from context,
// expired-tenant refusal, tenant-scoped device resolution,
// unsuitable-chat refusal, idempotency (the engine's stable
// "blast:<recipient_id>" key), outcome-unknown terminality, and
// from-me caching with userID 0 (no inbox policy, no assignment,
// no read-state, like every system send). User sends and the
// other system sends (rating prompt, away reply) keep the R15
// existing-chat check; do not call this from anywhere but the
// Blast engine.
func (s *SendService) SendBlastText(ctx context.Context, deviceID, chatJID, connectionID, message, idempotencyKey string) (SendResult, error) {
	res, err := s.sendText(ctx, 0, deviceID, chatJID, connectionID, message, "", idempotencyKey,
		sendTextOptions{allowNewChat: true, exactPair: true})
	if err == nil && res.Status == "unknown" {
		// Same contract as SendSystemText: unconfirmed outcome is
		// terminal, the engine must never resend it.
		return res, ErrSendOutcomeUnknown
	}
	return res, err
}

// SendAwayReplyText sends one business-hours away reply bound to
// the pending row's stored (connection_id, device_id) pair (round
// 20, Instinct on #290): exact-pair resolution only, so an embedded
// device that disappeared never falls back to a remote gateway (or
// another connection) holding the same storage id — the pair the
// device-pause watcher checked is the pair that sends, or nothing
// sends. Unlike SendBlastText it keeps the R15 existing-chat
// verification (allowNewChat stays false): an away reply only ever
// answers an existing conversation.
func (s *SendService) SendAwayReplyText(ctx context.Context, deviceID, chatJID, connectionID, message, idempotencyKey string) (SendResult, error) {
	res, err := s.sendText(ctx, 0, deviceID, chatJID, connectionID, message, "", idempotencyKey,
		sendTextOptions{exactPair: true})
	if err == nil && res.Status == "unknown" {
		return res, ErrSendOutcomeUnknown
	}
	return res, err
}

// NewSendService builds the send service. sender/messenger/chatter are
// GOWA's usecases (embedded path); gateways serves the remote path.
func NewSendService(st *store.Store, tenants *TenantService, devices *DeviceService, gateways *GatewayService, inbox *InboxService, sender LiteSender, messenger LiteMessenger, chatter LiteChatter, hub ws.Broadcaster, deviceCtx EmbeddedDeviceContext) *SendService {
	return &SendService{
		st: st, tenants: tenants, devices: devices, gateways: gateways, inbox: inbox,
		sender: sender, messenger: messenger, chatter: chatter, hub: hub, deviceCtx: deviceCtx,
		policyPair: NewLifecycleService(st, devices, nil, deviceCtx, hub),
	}
}

// SendText sends one text message. ReplyTo is "" for a plain message.
// A gateway timeout returns status "unknown" with no error (the
// message may already have gone out).
func (s *SendService) SendText(ctx context.Context, userID int64, deviceID, chatJID, connectionID, message, replyTo, idempotencyKey string) (SendResult, error) {
	return s.SendTextOpts(ctx, userID, deviceID, chatJID, connectionID, message, replyTo, idempotencyKey, false)
}

// SendTextOpts is SendText with the one-message agent-signature
// skip (honoured only when the tenant policy allows it).
func (s *SendService) SendTextOpts(ctx context.Context, userID int64, deviceID, chatJID, connectionID, message, replyTo, idempotencyKey string, skipSignature bool) (SendResult, error) {
	return s.sendText(ctx, userID, deviceID, chatJID, connectionID, message, replyTo, idempotencyKey,
		sendTextOptions{enforcePolicy: true, manual: true, skipSignature: skipSignature})
}

// sendTextOptions selects the sendText variant. The zero value is
// the plain system send (rating prompt, away reply): no inbox
// policy, R15 existing-chat verification kept.
type sendTextOptions struct {
	// enforcePolicy runs the grant re-check + inbox policy (user
	// sends only, PR15/S2).
	enforcePolicy bool
	// allowNewChat skips ONLY the embedded existing-chat
	// verification (R15) so the send may start a new conversation.
	// Set exclusively by SendBlastText for the Blast engine after
	// its gates; every other caller leaves it false.
	allowNewChat bool
	// exactPair (Blast round 4; away replies round 20) resolves
	// ONLY the stored (connection_id, device_id) pair via
	// ResolveDeviceExactPair: an embedded sender whose device
	// disappeared must never fall back to a remote gateway holding
	// the same storage id, and a remote sender sends via its own
	// connection only. The general resolution (embedded-then-remote
	// for an absent connection_id) is a UI convenience and is
	// forbidden on these execution paths.
	exactPair bool
	// manual marks a human agent send (agent-name attribution +
	// customer-visible signature per tenant policy). System,
	// away and Blast sends leave it false: no identity, no
	// signature, ever.
	manual bool
	// skipSignature is the composer's one-message opt-out of the
	// customer-visible signature (policy permitting).
	skipSignature bool
}

// sendText is SendText with variant options: user sends enforce
// the inbox policy (PR15), system sends do not, and only the
// Blast variant may start a new chat (see SendBlastText).
func (s *SendService) sendText(ctx context.Context, userID int64, deviceID, chatJID, connectionID, message, replyTo, idempotencyKey string, opts sendTextOptions) (SendResult, error) {
	enforcePolicy := opts.enforcePolicy
	message = strings.TrimSpace(message)
	if message == "" {
		return SendResult{}, &ValidationError{Msg: "message is required"}
	}
	// Interactive user sends resolve without the embedded chat
	// verification, then grant → chats:create → R15 verify (see
	// resolveSendTargetUser). System/away/Blast sends keep the
	// original resolve (Blast allowNewChat, away/system R15) and are
	// exempt from chats:create: no acting tenant user (chats_create.go).
	var tenantID string
	var target *ResolvedDevice
	var err error
	if enforcePolicy {
		tenantID, target, err = s.resolveSendTargetUser(ctx, deviceID, chatJID, connectionID)
	} else {
		tenantID, target, err = s.resolveSendTargetMode(ctx, deviceID, chatJID, connectionID, opts.allowNewChat, opts.exactPair, false)
	}
	if err != nil {
		return SendResult{}, err
	}
	if enforcePolicy {
		if err := s.assertSendGrant(ctx, userID, target); err != nil {
			return SendResult{}, err
		}
		if err := s.assertChatCreateAllowed(ctx, userID, tenantID, target, chatJID); err != nil {
			return SendResult{}, err
		}
		if err := s.verifyEmbeddedSendTarget(ctx, target, chatJID); err != nil {
			return SendResult{}, err
		}
	}
	key := normalizeIdempotencyKey(idempotencyKey)
	// System sends (rating prompt) retry under a possibly different
	// user id (closer vs rated agent): identity must not include
	// the user or the retry conflicts instead of replaying.
	metaUserID := userID
	if !enforcePolicy {
		metaUserID = 0
	}
	hashParts := []string{message, replyTo}
	if opts.skipSignature {
		hashParts = append(hashParts, "skip-agent-signature")
	}
	meta := store.IdempotencyMeta{UserID: metaUserID, DeviceID: target.StorageID, ChatJID: chatJID, ConnectionID: target.ConnectionID, Kind: "text",
		ContentHash: pollContentHash(hashParts...)}
	outcome, replay, err := s.st.ClaimIdempotencyKey(ctx, tenantID, key, meta)
	if err != nil {
		return SendResult{}, err
	}
	switch outcome {
	case store.ClaimReplay:
		// Replay side-effect free (no policy/cache refill);
		// tenancy resolution above still ran.
		return SendResult{MessageID: replay.MessageID, Status: replay.Status, IdempotencyKey: key}, nil
	case store.ClaimInProgress:
		return SendResult{}, fmt.Errorf("send %s: %w", key, ErrSendInProgress)
	case store.ClaimConflict:
		return SendResult{}, fmt.Errorf("send %s: %w", key, ErrIdempotencyConflict)
	}

	if enforcePolicy {
		if err := s.enforceSendPolicy(ctx, userID, deviceID, chatJID, connectionID); err != nil {
			s.completeIdempotency(ctx, tenantID, key, "failed", nil)
			return SendResult{}, err
		}
	}
	// Agent name (manual sends only): record the sender snapshot
	// whatever the mode; customer mode may sign the dispatched
	// text. The per-chat lock spans decision -> dispatch -> cache
	// so the dedup rule is atomic per chat. A replay returned
	// above and never reaches this decision again.
	var ident agentIdentity
	signatureApplied := false
	if opts.manual {
		ident = s.resolveAgentIdentity(ctx, userID)
		policy, perr := readAgentNamePolicy(ctx, s.st, tenantID)
		if perr != nil {
			s.completeIdempotency(ctx, tenantID, key, "failed", nil)
			return SendResult{}, perr
		}
		if policy.Mode == AgentNameModeCustomer {
			defer lockAgentChat(tenantID, target.ConnectionID, target.StorageID, chatJID)()
		}
		decision, derr := s.decideAgentSignature(ctx, policy, tenantID, target.ConnectionID, target.StorageID, chatJID, ident, message, opts.skipSignature)
		if derr != nil {
			s.completeIdempotency(ctx, tenantID, key, "failed", nil)
			return SendResult{}, derr
		}
		message, signatureApplied = decision.text, decision.applied
	}
	messageID, sendErr := executeSend(func() (string, error) {
		if target.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, target)
			if err != nil {
				return "", err
			}
			var reply *string
			if replyTo != "" {
				reply = &replyTo
			}
			resp, err := s.sender.SendText(sendCtx, domainSend.MessageRequest{
				BaseRequest:    domainSend.BaseRequest{Phone: chatJID},
				Message:        message,
				ReplyMessageID: reply,
			})
			return resp.MessageID, err
		}
		body := map[string]any{"phone": chatJID, "message": message}
		if replyTo != "" {
			body["reply_message_id"] = replyTo
		}
		var out struct {
			MessageID string `json:"message_id"`
			Status    string `json:"status"`
		}
		err := target.Client.FetchForDevice(ctx, http.MethodPost, "/send/message", nil, body, &out, target.GatewayID)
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
	s.cacheSentText(ctx, tenantID, userID, connectionID, deviceID, chatJID, messageID, message, replyTo, ident, signatureApplied)
	return SendResult{MessageID: messageID, Status: "sent", IdempotencyKey: key}, nil
}

// hashUploadFile content-hashes an upload for idempotency binding.
func hashUploadFile(fh *multipart.FileHeader) (string, string, error) {
	f, err := fh.Open()
	if err != nil {
		// No weak name+size fallback: different bytes with the
		// same name/size must never collide (Instinct #234).
		return "", "", &ValidationError{Msg: "uploaded file could not be read"}
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	h.Write(head)
	if _, err := io.Copy(h, f); err != nil {
		return "", "", err
	}
	// Sniffed type: the gateway's final MIME on audio/document
	// paths when no explicit type is supplied.
	return hex.EncodeToString(h.Sum(nil)), http.DetectContentType(head), nil
}

// SendMedia sends one media message, routed by MIME type (Lite
// resolveGowaMediaTarget). The upload counts against the tenant's
// storage quota (checked before the gateway call); a replay does not
// double-charge.
func (s *SendService) SendMedia(ctx context.Context, userID int64, deviceID, chatJID, connectionID string, upload MediaUpload, idempotencyKey string) (SendResult, error) {
	return s.SendMediaOpts(ctx, userID, deviceID, chatJID, connectionID, upload, idempotencyKey, false)
}

// SendMediaOpts is SendMedia with the one-message agent-signature
// skip for the caption (policy permitting).
func (s *SendService) SendMediaOpts(ctx context.Context, userID int64, deviceID, chatJID, connectionID string, upload MediaUpload, idempotencyKey string, skipSignature bool) (SendResult, error) {
	if upload.File == nil {
		return SendResult{}, &ValidationError{Msg: "file is required"}
	}
	size := upload.File.Size
	if size > MaxMediaUploadBytes {
		return SendResult{}, &ValidationError{Msg: fmt.Sprintf("file exceeds the %d byte media limit", MaxMediaUploadBytes)}
	}
	if len(upload.Caption) > MaxCaptionLength {
		return SendResult{}, &ValidationError{Msg: "caption exceeds 4096 characters"}
	}
	tenantID, target, err := s.resolveSendTargetUser(ctx, deviceID, chatJID, connectionID)
	if err != nil {
		return SendResult{}, err
	}
	if err := s.assertSendGrant(ctx, userID, target); err != nil {
		return SendResult{}, err
	}
	if err := s.assertChatCreateAllowed(ctx, userID, tenantID, target, chatJID); err != nil {
		return SendResult{}, err
	}
	if err := s.verifyEmbeddedSendTarget(ctx, target, chatJID); err != nil {
		return SendResult{}, err
	}
	// Claim BEFORE the storage-quota check: a replay (or an
	// in-progress/conflict key) must return its stored outcome
	// even when the tenant is now over quota — quota only gates a
	// fresh dispatch, never the replay of a send that already
	// went out.
	key := normalizeIdempotencyKey(idempotencyKey)
	fileHash, sniffedMIME, hashErr := hashUploadFile(upload.File)
	if hashErr != nil {
		return SendResult{}, hashErr
	}
	// Bind the ACTUAL sent type (resolved MIME + routing kind),
	// not just the caller-declared fields.
	actualMIME := strings.TrimSpace(upload.MIMEType)
	if actualMIME == "" {
		actualMIME = upload.File.Header.Get("Content-Type")
	}
	if actualMIME == "" || actualMIME == "application/octet-stream" {
		actualMIME = sniffedMIME
	}
	upload.MIMEType = actualMIME // final gateway MIME, bound below
	if upload.AsNote && (mediaKindFor(actualMIME) != "video" || strings.TrimSpace(upload.Caption) != "") {
		return SendResult{}, &ValidationError{Msg: "video note requires a video file without a caption"}
	}
	if upload.File.Header == nil {
		upload.File.Header = make(textproto.MIMEHeader)
	}
	upload.File.Header.Set("Content-Type", actualMIME)
	hashParts := []string{upload.Filename, actualMIME, mediaKindFor(actualMIME), upload.Caption, fmt.Sprint(size), fileHash}
	if skipSignature {
		hashParts = append(hashParts, "skip-agent-signature")
	}
	if upload.AsNote {
		hashParts = append(hashParts, "as-note")
	}
	meta := store.IdempotencyMeta{UserID: userID, DeviceID: target.StorageID, ChatJID: chatJID, ConnectionID: target.ConnectionID, Kind: "media",
		ContentHash: pollContentHash(hashParts...)}
	outcome, replay, err := s.st.ClaimIdempotencyKey(ctx, tenantID, key, meta)
	if err != nil {
		return SendResult{}, err
	}
	switch outcome {
	case store.ClaimReplay:
		return SendResult{MessageID: replay.MessageID, Status: replay.Status, IdempotencyKey: key}, nil
	case store.ClaimInProgress:
		return SendResult{}, fmt.Errorf("send %s: %w", key, ErrSendInProgress)
	case store.ClaimConflict:
		return SendResult{}, fmt.Errorf("send %s: %w", key, ErrIdempotencyConflict)
	}
	if err := s.enforceSendPolicy(ctx, userID, deviceID, chatJID, connectionID); err != nil {
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, err
	}
	// Charge the storage quota atomically BEFORE dispatch: the
	// reservation is the accounting. A check here and an add after
	// the send let concurrent sends each pass and together
	// overshoot the quota (check-then-act). A definitively failed
	// dispatch refunds the charge; success and outcome-unknown
	// keep it (the bytes may have gone out).
	if err := s.tenants.ReserveStorageQuota(ctx, tenantID, size); err != nil {
		// Definitively not dispatched: complete 'failed' so the
		// same key may re-attempt once quota allows, instead of
		// stranding the claim pending.
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, err
	}
	refundStorage := func() {
		if err := s.tenants.ReleaseStorageQuota(context.WithoutCancel(ctx), tenantID, size); err != nil {
			log.Printf("lite send: storage quota refund failed for tenant %s: %v", tenantID, err)
		}
	}

	// Agent name: identity always recorded; the caption is signed
	// only in customer mode under the dedup rule, and an empty
	// caption is never invented for a photo without one.
	ident := s.resolveAgentIdentity(ctx, userID)
	signatureApplied := false
	policy, perr := readAgentNamePolicy(ctx, s.st, tenantID)
	if perr != nil {
		refundStorage()
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, perr
	}
	if policy.Mode == AgentNameModeCustomer {
		defer lockAgentChat(tenantID, target.ConnectionID, target.StorageID, chatJID)()
	}
	decision, derr := s.decideAgentSignature(ctx, policy, tenantID, target.ConnectionID, target.StorageID, chatJID, ident, upload.Caption, skipSignature)
	if derr != nil {
		refundStorage()
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, derr
	}
	upload.Caption, signatureApplied = decision.text, decision.applied

	kind := mediaKindFor(actualMIME)
	messageID, sendErr := executeSend(func() (string, error) {
		if target.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, target)
			if err != nil {
				return "", err
			}
			return s.sendMediaEmbedded(sendCtx, chatJID, kind, upload)
		}
		return s.sendMediaRemote(ctx, target, chatJID, kind, upload)
	})
	if isSendOutcomeUnknown(sendErr) {
		// The charge stays: the message may already have gone out.
		s.completeIdempotency(ctx, tenantID, key, "unknown", nil)
		return SendResult{Status: "unknown", IdempotencyKey: key}, nil
	}
	if sendErr != nil {
		refundStorage()
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, sendErr
	}
	s.completeIdempotency(ctx, tenantID, key, "sent",
		&store.IdempotencyResult{MessageID: messageID, Status: "sent"})
	s.cacheSentMedia(ctx, tenantID, userID, connectionID, deviceID, chatJID, messageID, kind, upload, size, ident, signatureApplied)
	return SendResult{MessageID: messageID, Status: "sent", IdempotencyKey: key}, nil
}

func (s *SendService) sendMediaEmbedded(ctx context.Context, chatJID, kind string, upload MediaUpload) (string, error) {
	phone := chatJID
	switch kind {
	case "image":
		resp, err := s.sender.SendImage(ctx, domainSend.ImageRequest{
			BaseRequest: domainSend.BaseRequest{Phone: phone},
			Caption:     upload.Caption, Image: upload.File,
		})
		return resp.MessageID, err
	case "video":
		resp, err := s.sender.SendVideo(ctx, domainSend.VideoRequest{
			BaseRequest: domainSend.BaseRequest{Phone: phone},
			Caption:     upload.Caption, Video: upload.File, AsNote: upload.AsNote,
		})
		return resp.MessageID, err
	case "audio":
		resp, err := s.sender.SendAudio(ctx, domainSend.AudioRequest{
			BaseRequest: domainSend.BaseRequest{Phone: phone},
			Audio:       upload.File, MIMEType: upload.MIMEType,
		})
		return resp.MessageID, err
	default:
		resp, err := s.sender.SendFile(ctx, domainSend.FileRequest{
			BaseRequest: domainSend.BaseRequest{Phone: phone},
			Caption:     upload.Caption, File: upload.File, MIMEType: upload.MIMEType,
		})
		return resp.MessageID, err
	}
}

func (s *SendService) sendMediaRemote(ctx context.Context, target *ResolvedDevice, chatJID, kind string, upload MediaUpload) (string, error) {
	var path, field string
	fields := map[string]string{"phone": chatJID}
	switch kind {
	case "image":
		path, field = "/send/image", "image"
		fields["caption"] = upload.Caption
	case "video":
		path, field = "/send/video", "video"
		if upload.AsNote {
			fields["as_note"] = "true"
		} else {
			fields["caption"] = upload.Caption
		}
	case "audio":
		path, field = "/send/audio", "audio"
	default:
		path, field = "/send/file", "file"
		fields["caption"] = upload.Caption
	}
	var out struct {
		MessageID string `json:"message_id"`
		Status    string `json:"status"`
	}
	if err := target.Client.PostMultipartForDevice(ctx, path, field, upload.File, fields, &out, target.GatewayID); err != nil {
		return "", err
	}
	return out.MessageID, nil
}

// mediaKindFor routes a MIME type to a gateway send (Lite
// resolveGowaMediaTarget): image/* (not SVG) → image, video/* →
// video, audio/* → audio, everything else → file/document.
func mediaKindFor(mime string) string {
	mime = strings.ToLower(strings.TrimSpace(mime))
	switch {
	case strings.HasPrefix(mime, "image/") && mime != "image/svg+xml":
		return "image"
	case strings.HasPrefix(mime, "video/"):
		return "video"
	case strings.HasPrefix(mime, "audio/"):
		return "audio"
	default:
		return "file"
	}
}

// SendChatPresence shows or clears WhatsApp chat presence
// (typing/recording) for one chat. It is not a message: no
// idempotency claim, cache row, quota, or agent signature. Starting
// presence follows the same grant, chats:create, embedded-chat, and
// inbox-policy checks as a user send; stopping only needs the grant
// so a stale indicator can always be cleared.
func (s *SendService) SendChatPresence(ctx context.Context, userID int64, deviceID, chatJID, connectionID, action string) error {
	action = strings.TrimSpace(action)
	if action != "start" && action != "recording" && action != "stop" {
		return &ValidationError{Msg: "action must be start, recording or stop"}
	}
	tenantID, target, err := s.resolveSendTargetUser(ctx, deviceID, chatJID, connectionID)
	if err != nil {
		return err
	}
	if err := s.assertSendGrant(ctx, userID, target); err != nil {
		return err
	}
	if action != "stop" {
		if err := s.assertChatCreateAllowed(ctx, userID, tenantID, target, chatJID); err != nil {
			return err
		}
		if err := s.verifyEmbeddedSendTarget(ctx, target, chatJID); err != nil {
			return err
		}
		if err := s.checkSendPolicy(ctx, userID, deviceID, chatJID, connectionID); err != nil {
			return err
		}
	}
	_, err = executeSend(func() (string, error) {
		if target.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, target)
			if err != nil {
				return "", err
			}
			_, err = s.sender.SendChatPresence(sendCtx, domainSend.ChatPresenceRequest{
				BaseRequest: domainSend.BaseRequest{Phone: chatJID},
				Phone:       chatJID,
				Action:      action,
			})
			return "", err
		}
		var out domainSend.GenericResponse
		err := target.Client.FetchForDevice(ctx, http.MethodPost, "/send/chat-presence", nil,
			map[string]any{"phone": chatJID, "action": action}, &out, target.GatewayID)
		return "", err
	})
	return err
}

// ReactToMessage reacts to a message (empty emoji removes the
// reaction). The reaction is recorded locally and broadcast. Like
// text/media it enforces the inbox policy first (S2): an agent may
// not react on another agent's or a closed chat; supervisors and
// groups are exempt exactly as the policy defines for text.
func (s *SendService) ReactToMessage(ctx context.Context, userID int64, deviceID, chatJID, connectionID, messageID, emoji string) (SendResult, error) {
	tenantID, target, err := s.resolveSendTarget(ctx, deviceID, chatJID, connectionID)
	if err != nil {
		return SendResult{}, err
	}
	if err := s.enforceSendPolicy(ctx, userID, deviceID, chatJID, connectionID); err != nil {
		return SendResult{}, err
	}
	if cached, err := s.st.GetCachedMessage(ctx, tenantID, connectionID, deviceID, chatJID, messageID); err == nil && cached.IsRevoked {
		return SendResult{}, &ValidationError{Msg: "cannot react to a revoked message"}
	}
	if _, err := executeSend(func() (string, error) {
		if target.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, target)
			if err != nil {
				return "", err
			}
			_, err = s.messenger.ReactMessage(sendCtx, domainMessage.ReactionRequest{
				MessageID: messageID, Phone: chatJID, Emoji: emoji,
			})
			return "", err
		}
		var out domainMessage.GenericResponse
		err := target.Client.FetchForDevice(ctx, http.MethodPost,
			"/message/"+url.PathEscape(messageID)+"/reaction", nil,
			map[string]any{"phone": chatJID, "emoji": emoji}, &out, target.GatewayID)
		return "", err
	}); err != nil {
		return SendResult{}, err
	}
	now := time.Now().UTC()
	change := ReactionChange{
		ChatJID: chatJID, MessageID: messageID, ActorJID: "me", Emoji: emoji,
		IsFromMe: true, Timestamp: now,
	}
	// Merge/broadcast the effective (newest persisted) change, not
	// blindly this one (B1): a newer own reaction may already be
	// recorded, and the merge must not write a stale full-row
	// snapshot back over the cached message.
	if changed, err := s.st.RecordReactionChange(ctx, tenantID, connectionID, deviceID,
		chatJID, messageID, "me", emoji, "me", "", true, now.UnixMilli()); err != nil {
		log.Printf("lite send: record own reaction failed: %v", err)
	} else if effective, err := effectiveReactionChange(ctx, s.st, tenantID, connectionID, deviceID, change, changed); err != nil {
		log.Printf("lite send: resolve own reaction failed: %v", err)
	} else {
		change = effective
		if _, err := s.st.MergeCachedReactions(ctx, tenantID, connectionID, deviceID, chatJID, messageID,
			mergeReactionsJSON(change)); err != nil {
			log.Printf("lite send: merge own reaction failed: %v", err)
		}
	}
	if s.hub != nil {
		s.hub.Broadcast(tenantID, ws.WsEvent{
			Code: "MESSAGE_REACTION", DeviceID: deviceID, ConnectionID: connectionID,
			Result: map[string]any{
				"chat_jid":   chatJID,
				"message_id": messageID,
				"emoji":      change.Emoji,
				"sender_jid": target.StorageID,
				"is_from_me": true,
				"timestamp":  change.Timestamp.Format(time.RFC3339),
			},
		})
	}
	return SendResult{MessageID: messageID, Status: "ok", IdempotencyKey: ""}, nil
}

// RevokeMessage revokes a message. Fail-closed (Lite
// assertCanRevokeMessage): the cached message must prove is_from_me;
// a message that was never cached (or is not ours) is refused without
// calling the gateway — UNLESS the caller holds chats:revoke (C2 /
// PR9): that permission bypasses the ownership proof entirely, the
// way Lite returns early for it in assertCanRevokeMessage.
func (s *SendService) RevokeMessage(ctx context.Context, caller *store.SessionUser, deviceID, chatJID, connectionID, messageID string) (SendResult, error) {
	tenantID, target, err := s.resolveSendTarget(ctx, deviceID, chatJID, connectionID)
	if err != nil {
		return SendResult{}, err
	}
	// Grant parity PR-B: tenancy resolved above (404), then the
	// device grant — a nil caller fails closed as 403
	// DEVICE_FORBIDDEN, never a validation error. (The policy
	// enforcer below asserts it again on the loaded user.)
	if err := assertDeviceGrant(caller, target.ConnectionID, target.StorageID); err != nil {
		return SendResult{}, err
	}
	// Same inbox policy as text/media (S2): the chats:revoke
	// ownership bypass below must not become a way to act on
	// another agent's or a closed chat.
	if caller == nil || caller.User == nil {
		return SendResult{}, &ValidationError{Msg: "caller is required"}
	}
	if err := s.enforceSendPolicy(ctx, caller.User.ID, deviceID, chatJID, connectionID); err != nil {
		return SendResult{}, err
	}
	if !HasPermission(caller, "chats:revoke") {
		if err := s.verifyRevokeOwnership(ctx, tenantID, target, connectionID, deviceID, chatJID, messageID); err != nil {
			return SendResult{}, err
		}
	}
	if _, err := executeSend(func() (string, error) {
		if target.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, target)
			if err != nil {
				return "", err
			}
			_, err = s.messenger.RevokeMessage(sendCtx, domainMessage.RevokeRequest{
				MessageID: messageID, Phone: chatJID,
			})
			return "", err
		}
		var out domainMessage.GenericResponse
		err := target.Client.FetchForDevice(ctx, http.MethodPost,
			"/message/"+url.PathEscape(messageID)+"/revoke", nil,
			map[string]any{"phone": chatJID}, &out, target.GatewayID)
		return "", err
	}); err != nil {
		return SendResult{}, err
	}
	now := time.Now().UTC()
	// Own delete-for-everyone: retain content, flag + timestamp;
	// a never-cached target (chats:revoke bypass) leaves an empty
	// deleted placeholder, never invented content.
	_, _ = s.st.MarkCachedMessageRevoked(ctx, tenantID, connectionID, deviceID, chatJID, messageID, "me", now, true)
	if s.hub != nil {
		s.hub.Broadcast(tenantID, ws.WsEvent{
			Code: "MESSAGE_REVOKED", DeviceID: deviceID, ConnectionID: connectionID,
			Result: map[string]any{
				"chat_jid":            chatJID,
				"message_id":          messageID,
				"revoked_by":          "me",
				"revoked_at":          now.Format(time.RFC3339),
				"is_revoked":          true,
				"delete_for_everyone": true,
			},
		})
	}
	return SendResult{MessageID: messageID, Status: "ok", IdempotencyKey: ""}, nil
}

// EditMessage edits an own sent message's text (S8: the edit-send
// route was missing and masked as 403 "super-admin only"). WhatsApp
// only edits own messages, so the ownership proof is the revoke one
// with no permission bypass; the inbox send policy applies like
// revoke/reaction. Embedded delegates to GOWA's UpdateMessage, remote
// to the gateway's POST /message/:id/update. On success the cached
// row takes the new content + edited marker and MESSAGE_EDITED is
// broadcast (the L-31 filter redacts it per recipient like ingest).
func (s *SendService) EditMessage(ctx context.Context, caller *store.SessionUser, deviceID, chatJID, connectionID, messageID, message string) (SendResult, error) {
	message = strings.TrimSpace(message)
	if message == "" {
		return SendResult{}, &ValidationError{Msg: "message is required"}
	}
	tenantID, target, err := s.resolveSendTarget(ctx, deviceID, chatJID, connectionID)
	if err != nil {
		return SendResult{}, err
	}
	// Grant parity PR-B: nil caller fails closed as 403
	// DEVICE_FORBIDDEN after tenancy (see RevokeMessage).
	if err := assertDeviceGrant(caller, target.ConnectionID, target.StorageID); err != nil {
		return SendResult{}, err
	}
	if caller == nil || caller.User == nil {
		return SendResult{}, &ValidationError{Msg: "caller is required"}
	}
	if err := s.enforceSendPolicy(ctx, caller.User.ID, deviceID, chatJID, connectionID); err != nil {
		return SendResult{}, err
	}
	if err := s.verifyOwnMessage(ctx, tenantID, target, connectionID, deviceID, chatJID, messageID, "edited", "edit"); err != nil {
		return SendResult{}, err
	}
	if cached, err := s.st.GetCachedMessage(ctx, tenantID, connectionID, deviceID, chatJID, messageID); err == nil && cached.IsRevoked {
		return SendResult{}, &ValidationError{Msg: "cannot edit a revoked message"}
	}
	if _, err := executeSend(func() (string, error) {
		if target.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, target)
			if err != nil {
				return "", err
			}
			_, err = s.messenger.UpdateMessage(sendCtx, domainMessage.UpdateMessageRequest{
				MessageID: messageID, Message: message, Phone: chatJID,
			})
			return "", err
		}
		var out domainMessage.GenericResponse
		err := target.Client.FetchForDevice(ctx, http.MethodPost,
			"/message/"+url.PathEscape(messageID)+"/update", nil,
			map[string]any{"phone": chatJID, "message": message}, &out, target.GatewayID)
		return "", err
	}); err != nil {
		return SendResult{}, err
	}
	now := time.Now().UTC()
	_, _ = s.st.MarkCachedMessageEdited(ctx, tenantID, connectionID, deviceID, chatJID, messageID, message, now)
	if s.hub != nil {
		s.hub.Broadcast(tenantID, ws.WsEvent{
			Code: "MESSAGE_EDITED", DeviceID: deviceID, ConnectionID: connectionID,
			Result: map[string]any{
				"chat_jid":   chatJID,
				"message_id": messageID,
				"content":    message,
				"is_edited":  true,
				"edited_at":  now.Format(time.RFC3339),
			},
		})
	}
	return SendResult{MessageID: messageID, Status: "ok", IdempotencyKey: ""}, nil
}

// ForwardMessage forwards a message by id to another chat on (possibly)
// another device of the same tenant. A cached revoked source is
// refused. Content-based forwarding (media re-upload) is not
// implemented in PR6: the gateway's by-id forward is the path.
func (s *SendService) ForwardMessage(ctx context.Context, userID int64, srcDeviceID, srcChatJID, srcConnectionID, messageID, targetDeviceID, targetChatJID, targetConnectionID, content, mediaType, filename, idempotencyKey string) (SendResult, error) {
	tenantID, src, err := s.resolveSendTarget(ctx, srcDeviceID, srcChatJID, srcConnectionID)
	if err != nil {
		return SendResult{}, err
	}
	target, err := s.devices.ResolveDevice(ctx, targetDeviceID, targetConnectionID)
	if err != nil {
		return SendResult{}, err
	}
	// Grant re-check on both ends BEFORE the claim (replay after
	// revocation returns nothing). The inbox policy itself —
	// which can reopen/reassign chats — runs only after a fresh
	// claim is accepted, so replay/conflict never changes chat
	// state (Instinct #234).
	if err := s.assertSendGrant(ctx, userID, src); err != nil {
		return SendResult{}, err
	}
	if err := s.assertSendGrant(ctx, userID, target); err != nil {
		return SendResult{}, err
	}
	// chats:create binds the TARGET chat: forwarding into a
	// never-contacted chat starts that conversation. No R15 verify
	// is added on the target (forward never had one): with
	// chats:create the forward proceeds exactly as before.
	if err := s.assertChatCreateAllowed(ctx, userID, tenantID, target, targetChatJID); err != nil {
		return SendResult{}, err
	}
	// Access check (no state change) on both ends BEFORE claim:
	// a destination rejection must not reopen/reassign source.
	if err := s.checkSendPolicy(ctx, userID, srcDeviceID, srcChatJID, srcConnectionID); err != nil {
		return SendResult{}, err
	}
	if targetDeviceID != srcDeviceID || targetChatJID != srcChatJID || targetConnectionID != srcConnectionID {
		if err := s.checkSendPolicy(ctx, userID, targetDeviceID, targetChatJID, targetConnectionID); err != nil {
			return SendResult{}, err
		}
	}
	if cached, err := s.st.GetCachedMessage(ctx, tenantID, srcConnectionID, srcDeviceID, srcChatJID, messageID); err == nil && cached.IsRevoked {
		return SendResult{}, &ValidationError{Msg: "cannot forward a revoked message"}
	}
	key := normalizeIdempotencyKey(idempotencyKey)
	meta := store.IdempotencyMeta{UserID: userID, DeviceID: src.StorageID, ChatJID: srcChatJID, ConnectionID: src.ConnectionID, Kind: "forward",
		ContentHash: pollContentHash(messageID, targetDeviceID, targetChatJID, targetConnectionID)}
	outcome, replay, err := s.st.ClaimIdempotencyKey(ctx, tenantID, key, meta)
	if err != nil {
		return SendResult{}, err
	}
	switch outcome {
	case store.ClaimReplay:
		return SendResult{MessageID: replay.MessageID, Status: replay.Status, IdempotencyKey: key}, nil
	case store.ClaimInProgress:
		return SendResult{}, fmt.Errorf("forward %s: %w", key, ErrSendInProgress)
	case store.ClaimConflict:
		return SendResult{}, fmt.Errorf("forward %s: %w", key, ErrIdempotencyConflict)
	}
	// Fresh claim accepted. Atomic both-ends policy (Instinct
	// #248 note): both transitions planned first, applied in one
	// transaction — neither end is reopened/auto-claimed when the
	// other rejects or the apply fails.
	if s.policyEnforcer == nil {
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, ErrPolicyEnforcerNotWired
	}
	if err := s.policyPair.EnforceSendPolicyPair(ctx, userID,
		srcDeviceID, srcChatJID, srcConnectionID,
		targetDeviceID, targetChatJID, targetConnectionID); err != nil {
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, err
	}

	messageIDOut, sendErr := executeSend(func() (string, error) {
		if src.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, src)
			if err != nil {
				return "", err
			}
			resp, err := s.sender.SendForward(sendCtx, domainSend.ForwardRequest{
				MessageID: messageID, Phone: targetChatJID,
			})
			return resp.MessageID, err
		}
		var out struct {
			MessageID string `json:"message_id"`
			Status    string `json:"status"`
		}
		err := src.Client.FetchForDevice(ctx, http.MethodPost,
			"/message/"+url.PathEscape(messageID)+"/forward", nil,
			map[string]any{"phone": targetChatJID}, &out, src.GatewayID)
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
		&store.IdempotencyResult{MessageID: messageIDOut, Status: "sent"})
	now := time.Now().UTC()
	// Forward: record who forwarded it (internal label), never a
	// customer-visible signature on content they did not write.
	ident := s.resolveAgentIdentity(ctx, userID)
	_, _ = s.st.RecordSentMessage(ctx, tenantID, userID, store.CachedMessage{
		ConnectionID: targetConnectionID, DeviceID: targetDeviceID, ChatJID: targetChatJID,
		ID: messageIDOut, SenderJID: "me", Content: content,
		Timestamp: time.Now().UTC().Format(time.RFC3339), TimestampMs: now.UnixMilli(),
		IsFromMe: true, MediaType: mediaType, Filename: filename,
		AgentUserID: ident.userID, AgentDisplayName: ident.name,
	})
	return SendResult{MessageID: messageIDOut, Status: "sent", IdempotencyKey: key}, nil
}

// RequestHistory asks the gateway for on-demand history (Lite
// requestChatHistory). Count is clamped to 1..200 (default 50).
func (s *SendService) RequestHistory(ctx context.Context, userID int64, deviceID, chatJID, connectionID string, count int) (domainChat.RequestChatHistoryResponse, error) {
	if count <= 0 {
		count = 50
	}
	if count > 200 {
		count = 200
	}
	tenantID, target, err := s.resolveSendTarget(ctx, deviceID, chatJID, connectionID)
	if err != nil {
		return domainChat.RequestChatHistoryResponse{}, err
	}
	_ = tenantID
	// Grant parity: the history request is a gateway call on that
	// device, so it carries the same device grant as every other send
	// surface (Lite requireDeviceParamAccess on the history route,
	// server/routes/inbox-messages.ts:111). The inbox policy does not
	// run on this route (Lite does not run it either), so the grant is
	// asserted here, exactly like RevokeMessage/EditMessage do above.
	// Tenancy resolved first (404), then the grant (403).
	su, err := s.sessionUserForID(ctx, userID)
	if err != nil {
		return domainChat.RequestChatHistoryResponse{}, err
	}
	if err := assertDeviceGrant(su, target.ConnectionID, target.StorageID); err != nil {
		return domainChat.RequestChatHistoryResponse{}, err
	}
	var resp domainChat.RequestChatHistoryResponse
	_, err = executeSend(func() (string, error) {
		if target.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, target)
			if err != nil {
				return "", err
			}
			resp, err = s.chatter.RequestChatHistory(sendCtx, domainChat.RequestChatHistoryRequest{
				ChatJID: chatJID, Count: count,
			})
			return "", err
		}
		err := target.Client.FetchForDevice(ctx, http.MethodPost,
			"/chat/"+url.PathEscape(chatJID)+"/history", nil,
			map[string]any{"count": count}, &resp, target.GatewayID)
		return "", err
	})
	return resp, err
}

// verifyRevokeOwnership proves the message is ours before the
// gateway is called (fail-closed). The Lite cache is the first proof;
// for embedded devices, GOWA's chat storage is the fallback proof for
// messages that predate the cache (live ingest + sends only populate
// it). A message with no proof at all is refused.
func (s *SendService) verifyRevokeOwnership(ctx context.Context, tenantID string, target *ResolvedDevice, connectionID, deviceID, chatJID, messageID string) error {
	return s.verifyOwnMessage(ctx, tenantID, target, connectionID, deviceID, chatJID, messageID, "revoked", "revoke")
}

// verifyOwnMessage is the fail-closed ownership proof shared by
// revoke and edit (S8): the cached message must prove is_from_me, or
// (embedded only) the chat-storage row must. A message that was never
// cached on a remote device is refused without calling the gateway.
func (s *SendService) verifyOwnMessage(ctx context.Context, tenantID string, target *ResolvedDevice, connectionID, deviceID, chatJID, messageID, pastTense, verb string) error {
	cached, err := s.st.GetCachedMessage(ctx, tenantID, connectionID, deviceID, chatJID, messageID)
	if err == nil {
		if cached.IsRevoked {
			// Already deleted for everyone (retained row or empty
			// placeholder): never an ownership proof — a placeholder
			// created by a chats:revoke bypass must not let a
			// revoke_own agent pass on a second attempt.
			return &ValidationError{Msg: "message already revoked"}
		}
		if !cached.IsFromMe {
			return &ValidationError{Msg: "only your own messages can be " + pastTense}
		}
		return nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if !target.Embedded {
		return &ValidationError{Msg: "cannot " + verb + " a message this device did not send"}
	}
	repoMsg, err := s.inbox.FindEmbeddedMessage(ctx, target.StorageID, chatJID, messageID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &ValidationError{Msg: "cannot " + verb + " a message this device did not send"}
		}
		return err
	}
	if !repoMsg.IsFromMe && repoMsg.Sender != target.StorageID {
		return &ValidationError{Msg: "only your own messages can be " + pastTense}
	}
	return nil
}

// resolveSendTarget resolves the device (tenant-scoped 404) and
// verifies the chat exists for embedded sends (R15: embedded sends
// verify before the gateway call; the remote gateway call itself is
// the verification for remote devices). Newsletter/status JIDs are
// never sendable.
func (s *SendService) resolveSendTarget(ctx context.Context, deviceID, chatJID, connectionID string) (string, *ResolvedDevice, error) {
	return s.resolveSendTargetOpts(ctx, deviceID, chatJID, connectionID, false)
}

// resolveSendTargetOpts is resolveSendTarget with the Blast-only
// allowNewChat escape: when true it skips ONLY the embedded
// existing-chat verification below. Tenant-from-context, the
// expired-tenant full stop, the unsuitable-chat refusal and
// tenant-scoped device resolution run identically either way.
func (s *SendService) resolveSendTargetOpts(ctx context.Context, deviceID, chatJID, connectionID string, allowNewChat bool) (string, *ResolvedDevice, error) {
	return s.resolveSendTargetMode(ctx, deviceID, chatJID, connectionID, allowNewChat, false, false)
}

// resolveSendTargetUser is resolveSendTarget for interactive user
// sends that can start a conversation (text/media/link/poll): it
// skips ONLY the embedded existing-chat verification here so the
// caller can run, in order, the device grant, the chats:create gate
// (403 for a never-contacted chat without the permission — the one
// additional embedded refusal), and then the same R15 embedded
// verification itself (404 exactly as before when the user holds
// chats:create but the embedded chat does not exist). Tenancy,
// expiry, unsuitable-chat and device resolution are unchanged.
func (s *SendService) resolveSendTargetUser(ctx context.Context, deviceID, chatJID, connectionID string) (string, *ResolvedDevice, error) {
	return s.resolveSendTargetMode(ctx, deviceID, chatJID, connectionID, false, false, true)
}

// verifyEmbeddedSendTarget is the R15 embedded existing-chat check,
// run by interactive user sends after the chats:create gate (see
// resolveSendTargetUser). Remote targets pass: the gateway send is
// their verification, and a remote first send is exactly what
// chats:create authorizes.
func (s *SendService) verifyEmbeddedSendTarget(ctx context.Context, target *ResolvedDevice, chatJID string) error {
	if target.Embedded {
		return s.inbox.VerifyEmbeddedChat(ctx, target.StorageID, chatJID)
	}
	return nil
}

func (s *SendService) resolveSendTargetMode(ctx context.Context, deviceID, chatJID, connectionID string, allowNewChat, exactPair, skipEmbeddedVerify bool) (string, *ResolvedDevice, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return "", nil, err
	}
	// F-9 full stop: every send through this choke point — user
	// text/media/react/revoke/edit/forward AND the background
	// system sends (away reply, close-rating prompt) — refuses
	// once the tenant has expired, even with no session behind it.
	// Fail closed: an unreadable tenant row must not send either.
	if err := checkTenantNotExpired(ctx, s.st, tenantID); err != nil {
		return "", nil, err
	}
	if isUnsuitableChat(chatJID) {
		return "", nil, &ValidationError{Msg: "messages cannot be sent to this chat"}
	}
	var target *ResolvedDevice
	if exactPair {
		target, err = s.devices.ResolveDeviceExactPair(ctx, deviceID, connectionID)
	} else {
		target, err = s.devices.ResolveDevice(ctx, deviceID, connectionID)
	}
	if err != nil {
		return "", nil, err
	}
	if exactPair && (target.StorageID != deviceID || target.ConnectionID != connectionID) {
		return "", nil, store.ErrNotFound
	}
	if target.Embedded && !allowNewChat && !skipEmbeddedVerify {
		if err := s.inbox.VerifyEmbeddedChat(ctx, target.StorageID, chatJID); err != nil {
			return "", nil, err
		}
	}
	return tenantID, target, nil
}

// isUnsuitableChat reports whether a chat JID is not a sendable inbox
// chat (newsletter channel, status broadcast).
func isUnsuitableChat(chatJID string) bool {
	return strings.HasSuffix(chatJID, "@newsletter") || chatJID == "status@broadcast"
}

// normalizeIdempotencyKey trims the client key; an absent or over-long
// key (Lite: max 128 chars) becomes a server-generated UUID, so the
// retry is a new send rather than a collision.
func normalizeIdempotencyKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" || len(key) > 128 {
		return uuid.NewString()
	}
	return key
}

// isSendOutcomeUnknown reports whether a send error leaves the
// outcome unconfirmed — the message may already have gone out, so
// the send is 'unknown' (terminal, never auto-resent), never
// 'failed' (retryable). Unconfirmed: timeout/cancel after
// dispatch; a remote gateway 5xx / transport failure / undecodable
// success envelope (GatewayError status >= 500, incl. TimedOut);
// and any embedded error that is not a definitive rejection —
// whatsmeow dispatch errors cannot prove non-delivery.
// Definitive ('failed', may re-attempt): validation, invalid JID,
// device not initialized, media-upload failure (nothing sent yet),
// reach-out timelock (WhatsApp refused), a gateway 4xx rejection.
func isSendOutcomeUnknown(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errSendNotDispatched) || errors.Is(err, ErrDeviceNotReady) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || os.IsTimeout(err) {
		return true
	}
	var gwErr *GatewayError
	if errors.As(err, &gwErr) {
		return gwErr.TimedOut || gwErr.Status >= 500
	}
	var validationErr pkgError.ValidationError
	var invalidJID pkgError.InvalidJID
	var deviceState pkgError.DeviceStateError
	var uploadErr pkgError.WaUploadMediaError
	var timelockErr pkgError.WaReachoutTimelockError
	if errors.As(err, &validationErr) || errors.As(err, &invalidJID) ||
		errors.As(err, &deviceState) || errors.As(err, &uploadErr) ||
		errors.As(err, &timelockErr) {
		return false
	}
	return true
}

// cacheSentText records a sent text message (from-me) and, for a
// user send, marks the chat read for that user; a system send
// (userID 0: away reply, rating prompt) caches the row only, with no
// user-linked read state (store.RecordSentMessage). Best-effort:
// the message already went out, so a cache failure is logged, not returned (a retry with the same key replays
// and retries the cache write).
func (s *SendService) cacheSentText(ctx context.Context, tenantID string, userID int64, connectionID, deviceID, chatJID, messageID, message, replyTo string, ident agentIdentity, signatureApplied bool) {
	if messageID == "" {
		return
	}
	if _, err := s.st.GetCachedMessage(ctx, tenantID, connectionID, deviceID, chatJID, messageID); err == nil {
		// Already cached (e.g. by the live event sink, which knows
		// no agent): fill the attribution only.
		_ = s.st.StampCachedMessageAgent(ctx, tenantID, connectionID, deviceID, chatJID, messageID, ident.userID, ident.name, signatureApplied)
		return
	}
	now := time.Now().UTC()
	contextMetadata := ""
	if replyTo != "" {
		if raw, err := json.Marshal(map[string]any{"replied_to_id": replyTo}); err == nil {
			contextMetadata = string(raw)
		}
	}
	_, err := s.st.RecordSentMessage(ctx, tenantID, userID, store.CachedMessage{
		ConnectionID: connectionID, DeviceID: deviceID, ChatJID: chatJID, ID: messageID,
		SenderJID: "me", Content: message,
		Timestamp: now.Format(time.RFC3339), TimestampMs: now.UnixMilli(),
		IsFromMe: true, ContextMetadata: contextMetadata,
		AgentUserID: ident.userID, AgentDisplayName: ident.name, AgentSignatureApplied: signatureApplied,
	})
	if err != nil {
		log.Printf("lite send: cache sent message %s failed: %v", messageID, err)
	}
}

func (s *SendService) cacheSentMedia(ctx context.Context, tenantID string, userID int64, connectionID, deviceID, chatJID, messageID, kind string, upload MediaUpload, size int64, ident agentIdentity, signatureApplied bool) {
	if messageID == "" {
		return
	}
	if _, err := s.st.GetCachedMessage(ctx, tenantID, connectionID, deviceID, chatJID, messageID); err == nil {
		_ = s.st.StampCachedMessageAgent(ctx, tenantID, connectionID, deviceID, chatJID, messageID, ident.userID, ident.name, signatureApplied)
		return
	}
	now := time.Now().UTC()
	mediaType := kind
	if kind == "file" {
		mediaType = "document"
	}
	_, err := s.st.RecordSentMessage(ctx, tenantID, userID, store.CachedMessage{
		ConnectionID: connectionID, DeviceID: deviceID, ChatJID: chatJID, ID: messageID,
		SenderJID: "me", Content: upload.Caption,
		Timestamp: now.Format(time.RFC3339), TimestampMs: now.UnixMilli(),
		IsFromMe: true, MediaType: mediaType, Filename: upload.Filename, FileLength: size,
		AgentUserID: ident.userID, AgentDisplayName: ident.name, AgentSignatureApplied: signatureApplied,
	})
	if err != nil {
		log.Printf("lite send: cache sent media %s failed: %v", messageID, err)
	}
}
