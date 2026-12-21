package service

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Agent name with the message (owner order 2026-12-21, D30: Lite
// only). One tenant-level policy, three modes:
//
//   - off:      the customer receives the plain message and no
//     agent label shows in our bubble.
//   - internal: (default) we see a small agent label with the
//     bubble; the customer receives the plain message. The stored
//     and sent text is NEVER modified in this mode.
//   - customer: the signature is applied to the actual sent text
//     ("*أحمد:* السلام عليكم" or a trailing "— أحمد"), so it shows
//     everywhere the message shows, including the phone.
//
// Whatever the mode, every manual outgoing message records the
// sender identity (agent id + display-name snapshot, migration
// 029) so turning the label on later works on history. System
// sends (away reply, close rating), Blast and automation carry no
// agent identity and are never signed. A forward records who
// forwarded it internally and is never signed externally — the
// content is not theirs.
//
// Customer-mode dedup: the signature appears on the first manual
// message after the customer's reply, when the agent changes, or
// after agentSignatureGap of silence from the team; consecutive
// messages from the same agent go unsigned. The silence gap is
// measured from the last eligible manual team activity — signed,
// skipped, or unsigned by dedup alike — never from the last
// signed message alone: an unsigned reply at minute 29 means the
// team was active then, so a reply at minute 31 must not sign
// again (Instinct retest blocker on d79b1545). A one-message
// skip is team activity for the gap but does not consume the
// signature slot: when a signature is owed (none signed yet, or
// the customer replied since the last signed message), the next
// unskipped message still signs. The decision reads the cached
// history (store.AgentChatActivityFor) under a per-chat lock, so
// two simultaneous first messages cannot both sign, and an
// idempotency replay never re-decides (it returns the stored
// result before this code runs).

const (
	AgentNameModeOff      = "off"
	AgentNameModeInternal = "internal"
	AgentNameModeCustomer = "customer"

	AgentNameFormatPrefix = "prefix"
	AgentNameFormatSuffix = "suffix"
)

// agentSignatureGap is the team-silence gap after which a
// customer-visible signature is shown again even from the same
// agent with no customer reply in between.
const agentSignatureGap = 30 * time.Minute

const agentNamePolicyKey = "agent_name_policy"

// AgentNamePolicy is the tenant's stored policy. DisplayName is
// not stored: GET fills it with the caller's own snapshot name so
// the composer can preview exactly what the customer will see.
type AgentNamePolicy struct {
	Mode        string `json:"mode"`
	Format      string `json:"format"`
	AllowSkip   bool   `json:"allow_skip"`
	DisplayName string `json:"display_name,omitempty"`
}

func defaultAgentNamePolicy() AgentNamePolicy {
	return AgentNamePolicy{Mode: AgentNameModeInternal, Format: AgentNameFormatPrefix, AllowSkip: true}
}

var (
	validAgentNameModes   = map[string]bool{AgentNameModeOff: true, AgentNameModeInternal: true, AgentNameModeCustomer: true}
	validAgentNameFormats = map[string]bool{AgentNameFormatPrefix: true, AgentNameFormatSuffix: true}
)

// readAgentNamePolicy reads one tenant's policy; absent or corrupt
// stored values fall back to the default (internal label), the
// same fail-soft shape as readInboxPolicy.
func readAgentNamePolicy(ctx context.Context, st *store.Store, tenantID string) (AgentNamePolicy, error) {
	policy := defaultAgentNamePolicy()
	raw, ok, err := st.GetSetting(ctx, tenantID, agentNamePolicyKey)
	if err != nil {
		return policy, err
	}
	if !ok || strings.TrimSpace(raw) == "" {
		return policy, nil
	}
	var parsed struct {
		Mode      *string `json:"mode"`
		Format    *string `json:"format"`
		AllowSkip *bool   `json:"allow_skip"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return policy, nil
	}
	if parsed.Mode != nil && validAgentNameModes[*parsed.Mode] {
		policy.Mode = *parsed.Mode
	}
	if parsed.Format != nil && validAgentNameFormats[*parsed.Format] {
		policy.Format = *parsed.Format
	}
	if parsed.AllowSkip != nil {
		policy.AllowSkip = *parsed.AllowSkip
	}
	return policy, nil
}

// GetAgentNamePolicy returns the caller's tenant policy plus the
// caller's own display-name snapshot for the composer preview.
func (s *SettingsService) GetAgentNamePolicy(ctx context.Context, caller *store.SessionUser) (*AgentNamePolicy, error) {
	tenantID, err := s.tenantForSettings(ctx)
	if err != nil {
		return nil, err
	}
	policy, err := readAgentNamePolicy(ctx, s.st, tenantID)
	if err != nil {
		return nil, err
	}
	if caller != nil && caller.User != nil {
		policy.DisplayName = agentDisplayName(caller.User)
	}
	return &policy, nil
}

// UpdateAgentNamePolicy patches the tenant policy (nil keeps the
// current value; an invalid value is a 400). The route gates this
// behind settings:write — the tenant admin decides, agents cannot.
func (s *SettingsService) UpdateAgentNamePolicy(ctx context.Context, caller *store.SessionUser, mode, format *string, allowSkip *bool) (*AgentNamePolicy, error) {
	tenantID, err := s.tenantForSettings(ctx)
	if err != nil {
		return nil, err
	}
	policy, err := readAgentNamePolicy(ctx, s.st, tenantID)
	if err != nil {
		return nil, err
	}
	if mode != nil {
		if !validAgentNameModes[*mode] {
			return nil, &ValidationError{Msg: "حالة اسم الوكيل غير صالحة"}
		}
		policy.Mode = *mode
	}
	if format != nil {
		if !validAgentNameFormats[*format] {
			return nil, &ValidationError{Msg: "شكل اسم الوكيل غير صالح"}
		}
		policy.Format = *format
	}
	if allowSkip != nil {
		policy.AllowSkip = *allowSkip
	}
	raw, err := json.Marshal(struct {
		Mode      string `json:"mode"`
		Format    string `json:"format"`
		AllowSkip bool   `json:"allow_skip"`
	}{policy.Mode, policy.Format, policy.AllowSkip})
	if err != nil {
		return nil, err
	}
	if err := s.st.SetSetting(ctx, tenantID, agentNamePolicyKey, string(raw)); err != nil {
		return nil, err
	}
	if caller != nil && caller.User != nil {
		policy.DisplayName = agentDisplayName(caller.User)
	}
	return &policy, nil
}

// agentDisplayName is the snapshot name for one user: the editable
// display name when set, else the username, sanitized so it can
// never break the signature format (no WhatsApp markup, no
// newlines, no leading/trailing colon) and capped in length.
func agentDisplayName(u *store.User) string {
	if u == nil {
		return ""
	}
	name := strings.TrimSpace(u.DisplayName)
	if name == "" {
		name = strings.TrimSpace(u.Username)
	}
	name = strings.Map(func(r rune) rune {
		switch r {
		case '*', '_', '~', '`', '\n', '\r', '\t':
			return ' '
		}
		return r
	}, name)
	name = strings.Join(strings.Fields(name), " ")
	name = strings.Trim(name, " :")
	if utf8.RuneCountInString(name) > 60 {
		name = strings.TrimSpace(string([]rune(name)[:60]))
	}
	return name
}

// applyAgentSignature renders the customer-visible signature.
// Prefix: "*أحمد:* السلام عليكم" (WhatsApp bold; the colon sits
// inside the bold run so RTL and LTR names both read naturally).
// Suffix: the message, then "— أحمد" on its own line.
func applyAgentSignature(message, name, format string) string {
	if name == "" || message == "" {
		return message
	}
	if format == AgentNameFormatSuffix {
		return message + "\n— " + name
	}
	return "*" + name + ":* " + message
}

// hasAgentSignature reports whether the text already carries this
// agent's signature in either format — the agent typed it
// themselves, or a scheduled message was signed at creation and
// is being rescheduled. Signing again would double it.
func hasAgentSignature(message, name string) bool {
	if name == "" {
		return false
	}
	trimmed := strings.TrimSpace(message)
	if strings.HasPrefix(trimmed, "*"+name+":*") || strings.HasPrefix(trimmed, name+":") {
		return true
	}
	return strings.HasSuffix(trimmed, "\n— "+name) || strings.HasSuffix(trimmed, "\n- "+name)
}

// stripAgentSignature removes a customer-visible signature for
// the chat-list snippet, so the preview shows the message itself
// instead of being swallowed by the name. Only the exact recorded
// snapshot name is stripped, never a guessed pattern.
func stripAgentSignature(text, name string) string {
	if name == "" {
		return text
	}
	if rest, ok := strings.CutPrefix(text, "*"+name+":* "); ok {
		return rest
	}
	if rest, ok := strings.CutSuffix(text, "\n— "+name); ok {
		return rest
	}
	return text
}

// agentIdentity is the recorded sender of one manual send.
type agentIdentity struct {
	userID int64
	name   string
}

// resolveAgentIdentity loads the sender snapshot for a manual
// send. A missing user row yields the id with an empty name —
// attribution by id still beats inventing a name.
func (s *SendService) resolveAgentIdentity(ctx context.Context, userID int64) agentIdentity {
	id := agentIdentity{userID: userID}
	if userID <= 0 {
		return agentIdentity{}
	}
	if u, err := s.st.GetUserByID(ctx, userID); err == nil && u != nil {
		id.name = agentDisplayName(u)
	}
	return id
}

// signatureDecision is the outcome for one manual send: the text
// to dispatch and whether a customer-visible signature was
// applied to it.
type signatureDecision struct {
	text    string
	applied bool
}

// decideAgentSignature applies the tenant policy to one manual
// message/caption. Only customer mode can change the text, only
// when the dedup rule says this message carries the name, and
// never when the agent skipped it (policy permitting) or already
// signed it themselves. An empty caption is never signed — no
// invented caption for a photo without one.
func (s *SendService) decideAgentSignature(ctx context.Context, policy AgentNamePolicy, tenantID, connectionID, deviceID, chatJID string, ident agentIdentity, text string, skip bool) (signatureDecision, error) {
	if strings.TrimSpace(text) == "" || ident.name == "" {
		return signatureDecision{text: text}, nil
	}
	if skip && !policy.AllowSkip {
		return signatureDecision{}, &ValidationError{Msg: "إرسال الرسالة بدون اسم الوكيل غير مسموح في إعدادات الشركة"}
	}
	if policy.Mode != AgentNameModeCustomer || skip || hasAgentSignature(text, ident.name) {
		return signatureDecision{text: text}, nil
	}
	act, err := s.st.AgentChatActivityFor(ctx, tenantID, connectionID, deviceID, chatJID)
	if err != nil {
		return signatureDecision{}, err
	}
	if !shouldSign(act, ident.userID, time.Now().UTC()) {
		return signatureDecision{text: text}, nil
	}
	return signatureDecision{text: applyAgentSignature(text, ident.name, policy.Format), applied: true}, nil
}

// shouldSign is the dedup rule, pure for tests: sign when no
// signed message is recorded yet, the customer replied since
// the last signed message, a different agent than the last
// signer is speaking now, or the team has been silent for
// agentSignatureGap. The silence clock runs from the last
// eligible manual team activity (LastAgentMs: signed, skipped,
// or dedup-unsigned), separate from the signature slot — a skip
// resets the silence clock without consuming the slot, and an
// unsigned dedup reply at minute 29 keeps minute 31 unsigned.
func shouldSign(act store.AgentChatActivity, userID int64, now time.Time) bool {
	if !act.LastSignedFound {
		// Nothing signed yet — including when earlier messages
		// were sent with the one-message skip: the skip does not
		// consume the signature slot.
		return true
	}
	if act.LastInboundMs > act.LastSignedMs {
		// A signature is owed since the customer's reply; an
		// intervening skip does not consume that slot either.
		return true
	}
	if act.LastSignedID != userID {
		return true
	}
	lastTeamMs := act.LastSignedMs
	if act.LastAgentFound && act.LastAgentMs > lastTeamMs {
		lastTeamMs = act.LastAgentMs
	}
	return now.UnixMilli()-lastTeamMs >= agentSignatureGap.Milliseconds()
}

// Per-chat send locks: the dedup decision and the cache write it
// depends on must be atomic per chat, or two simultaneous first
// messages from the same agent would both sign. Locks are never
// deleted; the map is bounded by the number of chats ever sent
// to in customer mode, each entry a single mutex.
var agentChatLocks sync.Map // string -> *sync.Mutex

func lockAgentChat(tenantID, connectionID, deviceID, chatJID string) func() {
	key := tenantID + "\x00" + connectionID + "\x00" + deviceID + "\x00" + chatJID
	mu, _ := agentChatLocks.LoadOrStore(key, &sync.Mutex{})
	m := mu.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}
