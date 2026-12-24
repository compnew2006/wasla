package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	domainMessage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/message"
	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Poll create + vote (upstream v10.5 poll votes; poll create existed
// upstream as POST /send/poll but Lite never exposed either). Both
// routes ride the send family rules: tenancy 404 first, then the
// device grant (nil caller fails closed), then the inbox send policy
// — a poll is a message in the chat, a vote acts on one.

// pollContentHash binds an idempotency key to the exact poll/vote
// content first claimed (Instinct #221): same key + different content
// conflicts instead of replaying another send.
func pollContentHash(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:])
}

// cleanPollOptions trims options and rejects blanks/duplicates
// (upstream ValidateSendPoll uniqueness).
func cleanPollOptions(options []string) ([]string, error) {
	clean := make([]string, 0, len(options))
	seen := map[string]bool{}
	for _, o := range options {
		o = strings.TrimSpace(o)
		if o == "" {
			return nil, &ValidationError{Msg: "poll options must not be blank"}
		}
		if seen[o] {
			return nil, &ValidationError{Msg: "poll options must be unique"}
		}
		seen[o] = true
		clean = append(clean, o)
	}
	return clean, nil
}

// SendPoll creates a poll in one chat. Idempotency mirrors SendText:
// claim before dispatch, replay returns the stored result, unknown is
// terminal (never auto-resent). The question is cached as the sent
// message content so the chat list/timeline show it immediately.
func (s *SendService) SendPoll(ctx context.Context, caller *store.SessionUser, deviceID, chatJID, connectionID, question string, options []string, maxAnswer int, idempotencyKey string) (SendResult, error) {
	return s.sendPoll(ctx, caller, deviceID, chatJID, connectionID, question, options, maxAnswer, idempotencyKey, true)
}

// SendSystemPoll is SendPoll for system flows (close-rating poll):
// skips grant + inbox policy like SendSystemText, keeps tenancy,
// validation and idempotency. Unknown outcome signals
// ErrSendOutcomeUnknown so retry queues never double-prompt.
func (s *SendService) SendSystemPoll(ctx context.Context, userID int64, deviceID, chatJID, connectionID, question string, options []string, idempotencyKey string) (SendResult, error) {
	caller := &store.SessionUser{User: &store.User{ID: userID}}
	res, err := s.sendPoll(ctx, caller, deviceID, chatJID, connectionID, question, options, 1, idempotencyKey, false)
	if err == nil && res.Status == "unknown" {
		return res, ErrSendOutcomeUnknown
	}
	return res, err
}

func (s *SendService) sendPoll(ctx context.Context, caller *store.SessionUser, deviceID, chatJID, connectionID, question string, options []string, maxAnswer int, idempotencyKey string, enforce bool) (SendResult, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return SendResult{}, &ValidationError{Msg: "poll question is required"}
	}
	clean, err := cleanPollOptions(options)
	if err != nil {
		return SendResult{}, err
	}
	if len(clean) == 0 {
		return SendResult{}, &ValidationError{Msg: "poll options are required"}
	}
	if maxAnswer < 1 || maxAnswer > len(clean) {
		return SendResult{}, &ValidationError{Msg: "max_answer must be between 1 and the number of options"}
	}
	// User polls (enforce) resolve like user text sends: grant →
	// chats:create → R15 embedded verify. The system close-rating
	// poll keeps the original resolve and is exempt (no acting user;
	// the chat exists by construction).
	var tenantID string
	var target *ResolvedDevice
	if enforce {
		tenantID, target, err = s.resolveSendTargetUser(ctx, deviceID, chatJID, connectionID)
	} else {
		tenantID, target, err = s.resolveSendTarget(ctx, deviceID, chatJID, connectionID)
	}
	if err != nil {
		return SendResult{}, err
	}
	if enforce {
		if err := assertDeviceGrant(caller, target.ConnectionID, target.StorageID); err != nil {
			return SendResult{}, err
		}
	}
	if caller == nil || caller.User == nil {
		return SendResult{}, &ValidationError{Msg: "caller is required"}
	}
	if enforce {
		if err := s.assertChatCreateAllowed(ctx, caller.User.ID, tenantID, target, chatJID); err != nil {
			return SendResult{}, err
		}
		if err := s.verifyEmbeddedSendTarget(ctx, target, chatJID); err != nil {
			return SendResult{}, err
		}
	}
	key := normalizeIdempotencyKey(idempotencyKey)
	metaUserID := caller.User.ID
	if !enforce {
		metaUserID = 0 // system poll: retry user may differ (see sendText)
	}
	meta := store.IdempotencyMeta{UserID: metaUserID, DeviceID: target.StorageID, ChatJID: chatJID, ConnectionID: target.ConnectionID, Kind: "poll",
		ContentHash: pollContentHash(question, strings.Join(clean, "\x00"), fmt.Sprint(maxAnswer))}
	outcome, replay, err := s.st.ClaimIdempotencyKey(ctx, tenantID, key, meta)
	if err != nil {
		return SendResult{}, err
	}
	switch outcome {
	case store.ClaimReplay:
		// Replay has no side effects: no dispatch, no policy
		// re-trigger, no re-cache. Tenancy + grant above still ran.
		return SendResult{MessageID: replay.MessageID, Status: replay.Status, IdempotencyKey: key}, nil
	case store.ClaimInProgress:
		return SendResult{}, ErrSendInProgress
	case store.ClaimConflict:
		return SendResult{}, ErrIdempotencyConflict
	}

	// Policy runs only for a fresh claim, never on replay
	// (system polls skip it, SendSystemText parity).
	if enforce {
		if err := s.enforceSendPolicy(ctx, caller.User.ID, deviceID, chatJID, connectionID); err != nil {
			s.completeIdempotency(ctx, tenantID, key, "failed", nil)
			return SendResult{}, err
		}
	}
	messageID, sendErr := executeSend(func() (string, error) {
		if target.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, target)
			if err != nil {
				return "", err
			}
			resp, err := s.sender.SendPoll(sendCtx, domainSend.PollRequest{
				BaseRequest: domainSend.BaseRequest{Phone: chatJID},
				Question:    question,
				Options:     clean,
				MaxAnswer:   maxAnswer,
			})
			return resp.MessageID, err
		}
		var out struct {
			MessageID string `json:"message_id"`
			Status    string `json:"status"`
		}
		err := target.Client.FetchForDevice(ctx, http.MethodPost, "/send/poll", nil,
			map[string]any{"phone": chatJID, "question": question, "options": clean, "max_answer": maxAnswer},
			&out, target.GatewayID)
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
	// Agent identity only for a MANUAL poll (enforce): the
	// automatic close-rating poll is a system message and must
	// carry no agent name, internally or externally (Instinct
	// blocker on #292). Away/Blast/system text already pass
	// manual=false through sendText and record no identity.
	ident := agentIdentity{}
	if enforce {
		ident = s.resolveAgentIdentity(ctx, caller.User.ID)
	}
	s.cacheSentText(ctx, tenantID, caller.User.ID, connectionID, deviceID, chatJID, messageID, question, "", ident, false)
	return SendResult{MessageID: messageID, Status: "sent", IdempotencyKey: key}, nil
}

// VotePoll votes in a poll message (upstream v10.5
// POST /message/:id/poll-vote). Retract happens ONLY on an explicit
// empty options list; a missing/null options field (nil) is a 400,
// never a silent retract. Idempotency mirrors SendPoll: key bound to
// message+options hash, replay dispatches nothing, tenancy+grant
// still run on replay, policy only on a fresh claim.
func (s *SendService) VotePoll(ctx context.Context, caller *store.SessionUser, deviceID, chatJID, connectionID, messageID string, options *[]string, idempotencyKey string) (SendResult, error) {
	if options == nil {
		return SendResult{}, &ValidationError{Msg: "options is required (send [] to retract)"}
	}
	clean := make([]string, 0, len(*options))
	for _, o := range *options {
		o = strings.TrimSpace(o)
		if o == "" {
			return SendResult{}, &ValidationError{Msg: "poll vote options must not be blank"}
		}
		clean = append(clean, o)
	}
	tenantID, target, err := s.resolveSendTarget(ctx, deviceID, chatJID, connectionID)
	if err != nil {
		return SendResult{}, err
	}
	if err := assertDeviceGrant(caller, target.ConnectionID, target.StorageID); err != nil {
		return SendResult{}, err
	}
	if caller == nil || caller.User == nil {
		return SendResult{}, &ValidationError{Msg: "caller is required"}
	}
	// Revoked check is cache-bound (documented limit): Lite only
	// knows revocations it ingested into its cache. On cache miss
	// the vote proceeds and WhatsApp/the gateway is authoritative —
	// a revoked poll's vote is rejected there, never silently
	// accepted by Lite as recorded.
	if cached, err := s.st.GetCachedMessage(ctx, tenantID, connectionID, deviceID, chatJID, messageID); err == nil && cached.IsRevoked {
		return SendResult{}, &ValidationError{Msg: "cannot vote in a revoked poll"}
	}
	key := normalizeIdempotencyKey(idempotencyKey)
	meta := store.IdempotencyMeta{UserID: caller.User.ID, DeviceID: target.StorageID, ChatJID: chatJID, ConnectionID: target.ConnectionID, Kind: "poll-vote",
		ContentHash: pollContentHash(messageID, strings.Join(clean, "\x00"))}
	outcome, replay, err := s.st.ClaimIdempotencyKey(ctx, tenantID, key, meta)
	if err != nil {
		return SendResult{}, err
	}
	switch outcome {
	case store.ClaimReplay:
		return SendResult{MessageID: messageID, Status: replay.Status, IdempotencyKey: key}, nil
	case store.ClaimInProgress:
		return SendResult{}, ErrSendInProgress
	case store.ClaimConflict:
		return SendResult{}, ErrIdempotencyConflict
	}
	if err := s.enforceSendPolicy(ctx, caller.User.ID, deviceID, chatJID, connectionID); err != nil {
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, err
	}
	_, voteErr := executeSend(func() (string, error) {
		if target.Embedded {
			sendCtx, err := s.embeddedSendCtx(ctx, target)
			if err != nil {
				return "", err
			}
			_, err = s.messenger.PollVote(sendCtx, domainMessage.PollVoteRequest{
				MessageID: messageID, Phone: chatJID, Options: clean,
			})
			return "", err
		}
		var out domainMessage.GenericResponse
		err := target.Client.FetchForDevice(ctx, http.MethodPost,
			"/message/"+url.PathEscape(messageID)+"/poll-vote", nil,
			map[string]any{"phone": chatJID, "options": clean}, &out, target.GatewayID)
		return "", err
	})
	if isSendOutcomeUnknown(voteErr) {
		s.completeIdempotency(ctx, tenantID, key, "unknown", nil)
		return SendResult{MessageID: messageID, Status: "unknown", IdempotencyKey: key}, nil
	}
	if voteErr != nil {
		s.completeIdempotency(ctx, tenantID, key, "failed", nil)
		return SendResult{}, voteErr
	}
	s.completeIdempotency(ctx, tenantID, key, "sent",
		&store.IdempotencyResult{MessageID: messageID, Status: "ok"})
	return SendResult{MessageID: messageID, Status: "ok", IdempotencyKey: key}, nil
}
