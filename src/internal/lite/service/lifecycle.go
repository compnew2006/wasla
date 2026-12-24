package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	domainChat "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chat"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
)

// Lifecycle (PR12): Lite's chat lifecycle, notes, close ratings and
// chat state (Gowa-Lite @ 0814ff8, server/routes/chat-lifecycle.ts +
// inbox-notes.ts + inbox-chats.ts (archive/pin/block/clear/delete) +
// server/services/chat-lifecycle-{assign,close,access,shared}.ts +
// chat-close-rating.ts + server/db/chat-notes.ts,
// chat-device-states.ts, close-rating-repo.ts).
//
// Access model (Lite getChatContentAccessState,
// chat-lifecycle-access.ts): a supervisor (Lite hasSupervisorView —
// role admin or chats:view_all, see hasSupervisorView) always sees
// the chat; an agent sees it only while it is open AND assigned to
// them. Anything else is redacted with a reason: pending (never
// claimed), closed, or assigned_other. Closing, releasing or
// reassigning a chat revokes the previous assignee's access because
// access derives
// from the open assignment — there is no separate grant to revoke.
// Reopen restores access only by re-assigning (assign_to_self) or
// by a supervisor; a deleted chat never restores old access (the
// delete purges the assignment row, and the tombstone guard below
// refuses to recreate it).
//
// Tombstone (Lite chat-lifecycle-shared.ts assertChatNotDeleted +
// inbox-notes.ts fix 3): claim/assign/close and note create/patch/
// delete 404 CHAT_DELETED before any write, so a deleted chat can
// never resurrect its rows. Reopen/release deliberately do NOT
// guard: they return early with no row, so they cannot resurrect
// one either.
//
// Tenancy (spec D15/D16/R-T4): every row carries tenant_id NOT
// NULL (migration 010); the device is resolved first
// (DeviceService.ResolveDevice — cross-tenant → 404), and rows are
// keyed by the RESOLVED connection (embedded "" or the remote
// connection id), never by the raw request value, so a write can
// never fork a shadow '' row for a real-scoped assignment (Lite
// Stage 6/F3).
//
// Ratings: closing a chat queues a close rating (48h window, Lite
// RATING_WINDOW_MS) when the close-rating setting is enabled for the
// device (PR15: queueChatCloseRating reads
// close_rating_enabled:<pair>), unless the chat is blocked — and the
// prompt itself is then sent over the gateway
// (sendChatCloseRatingPrompt), with the 1m/5m/15m/1h retry backoff
// until 24h. Recording a rating is idempotent — one rating per
// close, a second record for the same close answers "duplicate" and
// creates no second row.
//
// Remote sync (Lite chat-state-sync.ts applyChatStateWithRemoteSync
// + gowa-guards.ts trySyncRemoteChatState): archive/pin attempt the
// remote call first; the local state is applied afterwards
// regardless of whether the account was reachable. A non-transient
// gateway error throws before the local write; a transient one
// (not configured / 502 / 503 / unreachable) only marks
// synced_remote=false. The remote call is itself the verification
// (PR6 R15): no separate pre-check round-trip. Block/clear are
// local-only in Lite and stay local-only here. Delete joined the
// sync family with upstream v10.5 chat deletion: deleting in Lite
// now also deletes the chat on WhatsApp (app-state), same
// transient/hard error rules as archive/pin.

var (
	// ErrChatDeleted is returned when a write targets a deleted chat
	// (Lite 404 CHAT_DELETED).
	ErrChatDeleted = errors.New("lite service: chat deleted")
	// ErrChatClosed is returned when an action needs an open chat
	// (Lite 409 CHAT_CLOSED).
	ErrChatClosed = errors.New("lite service: chat closed")
	// ErrAlreadyClaimed is returned when claiming an already-claimed
	// chat (Lite 409 ALREADY_CLAIMED).
	ErrAlreadyClaimed = errors.New("lite service: chat already claimed")
	// ErrUnsupportedChatType is returned for group/channel/status
	// JIDs (Lite 400 UNSUPPORTED_CHAT_TYPE).
	ErrUnsupportedChatType = errors.New("lite service: unsupported chat type")
	// ErrContentRedacted is returned when a write needs content
	// access the caller does not have (Lite 403
	// CHAT_CONTENT_REDACTED).
	ErrContentRedacted = errors.New("lite service: chat content redacted")
)

// RatingWindow is Lite's RATING_WINDOW_MS (48h): a queued rating
// expires this long after the close.
const RatingWindow = 48 * time.Hour

// MaxLifecycleNoteRunes is Lite's lifecycle note/reason cap: the
// close reason is trimmed to 500 chars (chat-lifecycle-close.ts).
const MaxLifecycleNoteRunes = 500

// MaxNoteContentRunes is Lite's note content cap (validation/
// schemas.ts conversationNoteCreateSchema: 1..4000 chars).
const MaxNoteContentRunes = 4000

// LiteChatStateUsecase is the GOWA chat usecase surface this
// service needs for archive/pin on embedded devices
// (domainChat.IChatUsecase subset, so tests can fake it).
type LiteChatStateUsecase interface {
	ArchiveChat(ctx context.Context, req domainChat.ArchiveChatRequest) (domainChat.ArchiveChatResponse, error)
	PinChat(ctx context.Context, req domainChat.PinChatRequest) (domainChat.PinChatResponse, error)
	DeleteChat(ctx context.Context, req domainChat.DeleteChatRequest) error
}

// LifecycleService serves Lite chat lifecycle, notes, ratings and
// chat state for one tenant.
type LifecycleService struct {
	st        *store.Store
	devices   *DeviceService
	chats     LiteChatStateUsecase
	deviceCtx EmbeddedDeviceContext
	hub       ws.Broadcaster

	// ratingPromptSender sends the close-rating prompt (PR15);
	// nil = no prompt goes out (queued rows stay dormant).
	ratingPromptSender RatingPromptSender
	// ratingPollSender sends the rating poll in poll mode.
	ratingPollSender RatingPollSender
}

// NewLifecycleService builds the service. chats is GOWA's chat
// usecase (embedded archive/pin); deviceCtx injects the embedded
// device into the call context (cmd/rest.go); hub may be nil (no WS
// broadcast).
func NewLifecycleService(st *store.Store, devices *DeviceService, chats LiteChatStateUsecase, deviceCtx EmbeddedDeviceContext, hub ws.Broadcaster) *LifecycleService {
	return &LifecycleService{st: st, devices: devices, chats: chats, deviceCtx: deviceCtx, hub: hub}
}

// LifecycleActionOptions are the shared lifecycle action inputs
// (Lite lifecycleActionBodySchema: note, reason, cached_title,
// assign_to_self).
type LifecycleActionOptions struct {
	Note         string
	Reason       string
	CachedTitle  string
	AssignToSelf bool
}

// LifecycleResult is one lifecycle transition: the saved assignment
// plus the event, when one was recorded (idempotent no-ops return
// the assignment with a nil event, like Lite).
type LifecycleResult struct {
	Assignment *store.ChatAssignment `json:"assignment"`
	Event      *store.LifecycleEvent `json:"event"`
}

// CloseResult is CloseChat's result: the transition plus whether a
// close rating was queued for the close.
type CloseResult struct {
	Assignment   *store.ChatAssignment `json:"assignment"`
	Event        *store.LifecycleEvent `json:"event"`
	RatingQueued bool                  `json:"rating_queued"`
}

// ContentAccess is Lite's ChatContentAccessState: whether the caller
// may see the chat's content, and why not when denied.
type ContentAccess struct {
	Allowed    bool                  `json:"allowed"`
	Reason     string                `json:"reason"` // pending | closed | assigned_other
	Assignment *store.ChatAssignment `json:"assignment"`
}

// LifecycleState is GET lifecycle's result (Lite
// chat-lifecycle.ts): the assignment plus the event list. When the
// caller may not see the content, the events are still listed but
// their notes are blanked (Lite maps note to ”).
type LifecycleState struct {
	Assignment      *store.ChatAssignment   `json:"assignment"`
	Events          []*store.LifecycleEvent `json:"events"`
	ContentRedacted bool                    `json:"content_redacted"`
	RedactionReason string                  `json:"redaction_reason"`
}

// AssignableAgent is one row of GET /api/unified/assignable-agents
// (Lite AssignableAgent).
type AssignableAgent struct {
	ID            int64  `json:"id"`
	Username      string `json:"username"`
	DisplayName   string `json:"display_name"`
	RoleSlug      string `json:"role_slug"`
	RoleName      string `json:"role_name"`
	OpenChatCount int    `json:"open_chat_count"`
}

// BulkLifecycleItem is one item of a bulk-lifecycle request (Lite
// BulkLifecycleItem).
type BulkLifecycleItem struct {
	DeviceID     string `json:"device_id"`
	ChatJID      string `json:"chat_jid"`
	ConnectionID string `json:"connection_id"`
	CachedTitle  string `json:"cached_title"`
}

// BulkLifecycleResult is the bulk outcome: per-item success or
// failure (Lite bulkChatLifecycle — one transaction for the whole
// bulk in Lite; here each item is independent, a per-item failure
// never aborts the rest, matching Lite's per-item SAVEPOINT
// behaviour).
type BulkLifecycleResult struct {
	Succeeded []BulkLifecycleSuccess `json:"succeeded"`
	Failed    []BulkLifecycleFailure `json:"failed"`
}

// BulkLifecycleSuccess is one succeeded bulk item.
type BulkLifecycleSuccess struct {
	Assignment *store.ChatAssignment `json:"assignment"`
}

// BulkLifecycleFailure is one failed bulk item.
type BulkLifecycleFailure struct {
	DeviceID string `json:"device_id"`
	ChatJID  string `json:"chat_jid"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}

// NotesResult is GET notes' result (Lite inbox-notes.ts): the notes,
// or a redaction reply when the caller may not see the content.
type NotesResult struct {
	Notes           []*store.ConversationNote `json:"notes"`
	Total           int                       `json:"total"`
	ContentRedacted bool                      `json:"content_redacted"`
	RedactionReason string                    `json:"redaction_reason"`
}

// NoteHistoryResult is GET note history's result.
type NoteHistoryResult struct {
	History         []*store.NoteEditHistoryEntry `json:"history"`
	Total           int                           `json:"total"`
	ContentRedacted bool                          `json:"content_redacted"`
	RedactionReason string                        `json:"redaction_reason"`
}

// UserRatings is one user's close-rating report (Lite
// getUserCloseRatings).
type UserRatings struct {
	UserID      int64                       `json:"user_id"`
	DisplayName string                      `json:"display_name"`
	Count       int                         `json:"count"`
	Average     float64                     `json:"average"`
	ByAccount   []store.UserRatingByAccount `json:"by_account"`
	Recent      []store.UserRatingRecent    `json:"recent"`
}

// UserRatingSummary is one row of GET /api/users/ratings (Lite
// listUsersCloseRatingSummaries).
type UserRatingSummary struct {
	UserID      int64   `json:"user_id"`
	DisplayName string  `json:"display_name"`
	Count       int     `json:"count"`
	Average     float64 `json:"average"`
}

// ChatDeviceStateResult is one chat-state mutation's result (Lite
// ChatDeviceState + the remote-sync flag of the archive/pin routes).
// Archived is the effective archive flag (the override value, false
// when no override was ever set).
type ChatDeviceStateResult struct {
	DeviceID         string `json:"device_id"`
	ChatJID          string `json:"chat_jid"`
	IsPinned         bool   `json:"is_pinned"`
	PinnedAtMs       int64  `json:"pinned_at_ms"`
	Archived         bool   `json:"archived"`
	ArchivedOverride *bool  `json:"archived_override"`
	IsBlocked        bool   `json:"is_blocked"`
	BlockedAtMs      int64  `json:"blocked_at_ms"`
	ClearedBeforeMs  int64  `json:"cleared_before_ms"`
	DeletedBeforeMs  int64  `json:"deleted_before_ms"`
	SyncedRemote     bool   `json:"synced_remote"`
}

// --- target validation ---

// normalizeLifecycleTarget validates a lifecycle target (Lite
// normalizeLifecycleTarget, chat-lifecycle-shared.ts): non-empty
// device + chat, JID normalized, groups/channels/status rejected
// with UNSUPPORTED_CHAT_TYPE.
func normalizeLifecycleTarget(deviceID, chatJID string) (string, string, error) {
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return "", "", &ValidationError{Msg: "device id and chat id are required"}
	}
	if strings.HasSuffix(strings.ToLower(chatJID), "@g.us") ||
		strings.HasSuffix(strings.ToLower(chatJID), "@newsletter") ||
		chatJID == "status@broadcast" {
		return "", "", ErrUnsupportedChatType
	}
	return deviceID, chatJID, nil
}

// isLifecycleChat reports whether a JID is a lifecycle chat at all
// (Lite isLifecycleApplicableJid): groups/channels/status are not.
func isLifecycleChat(chatJID string) bool {
	chatJID = strings.ToLower(strings.TrimSpace(chatJID))
	return chatJID != "" && !strings.HasSuffix(chatJID, "@g.us") &&
		!strings.HasSuffix(chatJID, "@newsletter") && chatJID != "status@broadcast"
}

// isExcludedFromUnifiedChats is Lite's isExcludedFromUnifiedChats
// (shared/whatsapp-identity.ts:13) extended with the system chats
// (chats-list audit P0-3): groups, newsletters, status@broadcast,
// Meta's official PSA chat (0@s.whatsapp.net, whatsmeow
// types.PSAJID), every broadcast list (@broadcast,
// types.BroadcastServer) and bot chats (@bot, types.BotServer —
// Meta AI/Muse) never enter the #/chats inbox — groups live in
// #/groups only, and system chats are not customers. The PSA
// match is exact, so a normal number starting with 0 stays.
func isExcludedFromUnifiedChats(chatJID string) bool {
	jid := strings.ToLower(strings.TrimSpace(chatJID))
	return !isLifecycleChat(jid) || jid == "0@s.whatsapp.net" ||
		strings.HasSuffix(jid, "@broadcast") || strings.HasSuffix(jid, "@bot")
}

// isIndividualChat is Lite's queueChatCloseRating JID check: a
// close rating is only queued for 1:1 chats.
func isIndividualChat(chatJID string) bool {
	return strings.HasSuffix(chatJID, "@s.whatsapp.net") || strings.HasSuffix(chatJID, "@lid")
}

// hasSupervisorView is Lite's hasSupervisorView
// (chat-lifecycle-shared.ts:36): isAdminSubject (role admin, Lite
// rbac.ts:291) or chats:view_all (R21: a holder of chats:view_all,
// or of all 32 permission keys — a real tenant admin holds the
// seeded admin set from migration 002, so this is true for every
// real admin). The role half is the schedules service's
// isScheduleSupervisor (matching canManage) — so a tenant admin is
// never manage-but-blind at a redaction call site. Correction
// (PR12): the earlier reading of hasSupervisorView as
// permission-only was wrong; Lite's code checks the admin role
// explicitly.
func hasSupervisorView(user *store.SessionUser) bool {
	// F-14 default-deny: the platform super-admin is never a tenant
	// supervisor, even though its session carries all 32 keys.
	if user == nil || user.IsSuperAdmin {
		return false
	}
	if HasPermission(user, "chats:view_all") || holdsAllPermissions(user.Permissions) {
		return true
	}
	return isScheduleSupervisor(user)
}

// contentAccessDecision is the single chat-content predicate every
// surface shares (messages list, schedules list, chat-list snippet,
// WS filter, presence). F-14: it defaults to DENY — no user, the
// platform super-admin, no tenant, or an empty/malformed JID are
// all denied (previously super-admin / empty tenant / empty JID
// were allowed, so any surface that forgot its own gate leaked
// content). A tenant user on an explicit non-lifecycle JID
// (group/newsletter/status, governed by their own permission
// gates) is allowed; everyone else goes through
// evaluateContentAccess (supervisor, or open + assigned to the
// caller). A nil assignment is the default pending one. Callers
// differ only in how they load the assignment (one row, or the
// list's batched per-device map) — never in the rule. The deny
// reason stays in the existing vocabulary ("pending") so UI
// redaction text never sees a new value.
func contentAccessDecision(user *store.SessionUser, isSuper bool, tenantID, chatJID string, assignment *store.ChatAssignment) (bool, string) {
	if user == nil || isSuper || user.IsSuperAdmin || tenantID == "" {
		return false, "pending"
	}
	if !isLifecycleChat(chatJID) {
		if isExplicitNonLifecycleJID(chatJID) {
			return true, ""
		}
		return false, "pending"
	}
	if assignment == nil {
		assignment = store.DefaultChatAssignment("", chatJID)
	}
	return evaluateContentAccess(user, assignment)
}

// isExplicitNonLifecycleJID reports whether a JID is recognizably a
// group, newsletter, or status chat — the only non-lifecycle
// shapes allowed through contentAccessDecision. Anything else
// that is not a lifecycle chat (empty, malformed) denies.
func isExplicitNonLifecycleJID(chatJID string) bool {
	chatJID = strings.ToLower(strings.TrimSpace(chatJID))
	return strings.HasSuffix(chatJID, "@g.us") ||
		strings.HasSuffix(chatJID, "@newsletter") ||
		chatJID == "status@broadcast"
}

// chatContentAccess is Lite's getChatContentAccessState for
// non-lifecycle reads (schedules list, messages list): the
// contentAccessDecision predicate, loading the one assignment row
// only when the caller is not already allowed without it (a
// role-admin is never manage-but-blind — hasSupervisorView).
func chatContentAccess(ctx context.Context, st *store.Store, tenantID, connectionID, storageID, chatJID string, user *store.SessionUser, isSuper bool) (bool, string, error) {
	// F-14: the fast path only skips the assignment load for a
	// tenant supervisor or an explicit non-lifecycle JID; the
	// default-deny cases (super-admin, no tenant, no user,
	// malformed JID) go through contentAccessDecision, which
	// denies them.
	if user != nil && !isSuper && !user.IsSuperAdmin && tenantID != "" &&
		(isExplicitNonLifecycleJID(chatJID) || hasSupervisorView(user)) {
		return true, "", nil
	}
	if !isLifecycleChat(chatJID) || user == nil || isSuper || user.IsSuperAdmin || tenantID == "" {
		allowed, reason := contentAccessDecision(user, isSuper, tenantID, chatJID, nil)
		return allowed, reason, nil
	}
	assignment, err := st.GetChatAssignment(ctx, tenantID, connectionID, storageID, chatJID)
	if errors.Is(err, store.ErrNotFound) {
		assignment = store.DefaultChatAssignment(storageID, chatJID)
	} else if err != nil {
		return false, "", err
	}
	allowed, reason := contentAccessDecision(user, isSuper, tenantID, chatJID, assignment)
	return allowed, reason, nil
}

// evaluateContentAccess is the pure access rule (Lite
// getChatContentAccessState): supervisor → allowed; open +
// assigned to the caller → allowed; otherwise denied with the
// reason (closed / assigned_other / pending).
func evaluateContentAccess(user *store.SessionUser, a *store.ChatAssignment) (bool, string) {
	if hasSupervisorView(user) {
		return true, ""
	}
	if a.Status == "open" && a.AssignedUserID != nil && user != nil && user.User != nil &&
		*a.AssignedUserID == user.User.ID {
		return true, ""
	}
	switch a.Status {
	case "closed":
		return false, "closed"
	case "open":
		return false, "assigned_other"
	default:
		return false, "pending"
	}
}

// resolveLifecycleDevice resolves the device for a lifecycle call:
// tenant-scoped (cross-tenant → 404) and returns the RESOLVED
// connection id the rows must be keyed by.
func (s *LifecycleService) resolveLifecycleDevice(ctx context.Context, deviceID, connectionID string) (*ResolvedDevice, error) {
	return s.devices.ResolveDevice(ctx, deviceID, connectionID)
}

// tenantForLifecycle resolves the caller's tenant. The platform
// super-admin owns no tenant and is denied here (fail closed, like
// CannedService — over HTTP R20 denies it at the RequirePermission
// gate first).
func (s *LifecycleService) tenantForLifecycle(ctx context.Context) (string, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return "", err
	}
	if isSuper {
		return "", store.ErrNotFound
	}
	return tenantID, nil
}

// readAssignment loads the assignment or the default pending one
// (Lite: a missing row reads as defaultChatAssignment).
func (s *LifecycleService) readAssignment(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) (*store.ChatAssignment, error) {
	a, _, err := s.readAssignmentState(ctx, tenantID, connectionID, deviceID, chatJID)
	return a, err
}

// readAssignmentState is readAssignment plus whether the row exists
// — the CAS expectation a lifecycle transition is based on (F-4):
// a no-row chat and a pending row read identically but transition
// differently (insert vs update), and only the expectation keeps a
// concurrent delete from being resurrected by an insert.
func (s *LifecycleService) readAssignmentState(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) (*store.ChatAssignment, bool, error) {
	a, err := s.st.GetChatAssignment(ctx, tenantID, connectionID, deviceID, chatJID)
	if errors.Is(err, store.ErrNotFound) {
		return store.DefaultChatAssignment(deviceID, chatJID), false, nil
	}
	if err != nil {
		return nil, false, err
	}
	a.ConnectionID = connectionID
	return a, true, nil
}

// lifecycleCASAttempts bounds the re-read/re-evaluate loop every
// lifecycle transition runs when its CAS loses to a concurrent
// transition (F-4). One retry settles the common race (the loser
// re-reads the winner's state and answers exactly what a sequential
// call would: ALREADY_CLAIMED, CHAT_CLOSED, FORBIDDEN, or the
// idempotent no-op); the bound only bites under a sustained
// transition storm on one chat, where the caller gets the same 409
// ALREADY_CLAIMED a lost claim gets instead of spinning.
const lifecycleCASAttempts = 4

// saveAssignmentCAS is SaveAssignmentEventCAS with the store's
// tombstone sentinel mapped to the service's ErrChatDeleted (404
// CHAT_DELETED). store.ErrAssignmentConflict passes through for the
// caller's retry loop.
func (s *LifecycleService) saveAssignmentCAS(ctx context.Context, tenantID string, expected store.AssignmentState, assignment *store.ChatAssignment, ev *store.LifecycleEvent) (*store.ChatAssignment, *store.LifecycleEvent, error) {
	saved, event, err := s.st.SaveAssignmentEventCAS(ctx, tenantID, expected, assignment, ev)
	if errors.Is(err, store.ErrChatDeleted) {
		return nil, nil, ErrChatDeleted
	}
	return saved, event, err
}

// saveAssignmentCASWithRating is saveAssignmentCAS for the
// rating-atomic transitions (close queues, reopen expires).
func (s *LifecycleService) saveAssignmentCASWithRating(ctx context.Context, tenantID string, expected store.AssignmentState, assignment *store.ChatAssignment, ev *store.LifecycleEvent, rating *store.CloseRating, expireRatings bool) (*store.ChatAssignment, *store.LifecycleEvent, bool, error) {
	saved, event, queued, err := s.st.SaveAssignmentEventCASWithRating(ctx, tenantID, expected, assignment, ev, rating, expireRatings)
	if errors.Is(err, store.ErrChatDeleted) {
		return nil, nil, false, ErrChatDeleted
	}
	return saved, event, queued, err
}

// assertChatNotDeleted is the tombstone guard (Lite
// assertChatNotDeleted): any write on a deleted chat 404s before
// it can resurrect a row.
func (s *LifecycleService) assertChatNotDeleted(ctx context.Context, tenantID, connectionID, deviceID, chatJID string) error {
	_, err := s.st.GetDeletedChat(ctx, tenantID, connectionID, deviceID, chatJID)
	if err == nil {
		return ErrChatDeleted
	}
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

// broadcast sends a tenant-scoped WS event when a hub is wired
// (nil hub = no broadcast, like ScheduleService).
func (s *LifecycleService) broadcast(tenantID string, event ws.WsEvent) {
	if s.hub == nil {
		return
	}
	s.hub.Broadcast(tenantID, event)
}

func lifecycleEvent(now time.Time, eventType string, actor *store.SessionUser, targetID *int64, targetName, note string) *store.LifecycleEvent {
	ev := &store.LifecycleEvent{
		EventType: eventType, Note: note,
		CreatedAt: now, CreatedAtMs: now.UnixMilli(),
	}
	if actor != nil && actor.User != nil {
		ev.ActorUserID = &actor.User.ID
		ev.ActorName = actor.User.DisplayName
	}
	if targetID != nil {
		ev.TargetUserID = targetID
		ev.TargetName = targetName
	}
	return ev
}

// GetLifecycle returns the assignment + events for a chat (Lite
// chat-lifecycle.ts GET lifecycle). Events are listed even when the
// caller may not see the content, but their notes are blanked.
func (s *LifecycleService) GetLifecycle(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string) (*LifecycleState, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID, chatJID, err = normalizeLifecycleTarget(deviceID, chatJID)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-D: tenancy resolved above (cross-tenant →
	// 404), then the actor's device grant (ungranted → 403
	// DEVICE_FORBIDDEN, nil actor fails closed, no supervisor
	// bypass) — before any state read/write, so a refused call
	// learns nothing and mutates nothing.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	a, err := s.readAssignment(ctx, tenantID, connID, storageID, chatJID)
	if err != nil {
		return nil, err
	}
	events, err := s.st.ListLifecycleEvents(ctx, tenantID, connID, storageID, chatJID, 100)
	if err != nil {
		return nil, err
	}
	allowed, reason := evaluateContentAccess(user, a)
	if !allowed {
		for _, ev := range events {
			ev.Note = ""
		}
		return &LifecycleState{Assignment: a, Events: events, ContentRedacted: true, RedactionReason: reason}, nil
	}
	return &LifecycleState{Assignment: a, Events: events}, nil
}

// ClaimChat claims a chat for the caller (Lite claimChat).
func (s *LifecycleService) ClaimChat(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, opts LifecycleActionOptions) (*LifecycleResult, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID, chatJID, err = normalizeLifecycleTarget(deviceID, chatJID)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-D: tenancy resolved above (cross-tenant →
	// 404), then the actor's device grant (ungranted → 403
	// DEVICE_FORBIDDEN, nil actor fails closed, no supervisor
	// bypass) — before any state read/write, so a refused call
	// learns nothing and mutates nothing.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	if err := s.assertChatNotDeleted(ctx, tenantID, connID, storageID, chatJID); err != nil {
		return nil, err
	}
	// F-4: the transition is a SQL CAS on the state just read; a
	// concurrent winner makes the CAS fail and the loop re-reads, so
	// exactly one of N concurrent claims succeeds and the rest answer
	// ALREADY_CLAIMED (or CHAT_CLOSED) like a sequential call.
	for attempt := 0; ; attempt++ {
		existing, exists, err := s.readAssignmentState(ctx, tenantID, connID, storageID, chatJID)
		if err != nil {
			return nil, err
		}
		if existing.Status == "closed" {
			return nil, ErrChatClosed
		}
		if existing.Status == "open" && existing.AssignedUserID != nil {
			return nil, ErrAlreadyClaimed
		}
		now := time.Now().UTC()
		actorID := user.User.ID
		assignment := &store.ChatAssignment{
			ConnectionID: connID, DeviceID: storageID, ChatJID: chatJID,
			Status: "open", AssignedUserID: &actorID,
			AssignedAt: &now, ClaimedAt: &now,
			CachedTitle:    strings.TrimSpace(opts.CachedTitle),
			LastActivityMs: existing.LastActivityMs, UpdatedAt: now,
		}
		if assignment.CachedTitle == "" {
			assignment.CachedTitle = existing.CachedTitle
		}
		saved, event, err := s.saveAssignmentCAS(ctx, tenantID, store.StateOf(existing, exists), assignment,
			lifecycleEvent(now, "claimed", user, &actorID, user.User.DisplayName, ""))
		if errors.Is(err, store.ErrAssignmentConflict) {
			if attempt == lifecycleCASAttempts-1 {
				return nil, ErrAlreadyClaimed
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		s.broadcastLifecycle(tenantID, saved, event)
		return &LifecycleResult{Assignment: saved, Event: event}, nil
	}
}

// AssignChat assigns a chat to a user (Lite assignChat). A nil
// target releases the chat instead (Lite: assign with null
// delegates to releaseChat).
func (s *LifecycleService) AssignChat(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, targetUserID *int64, opts LifecycleActionOptions) (*LifecycleResult, error) {
	if targetUserID == nil {
		return s.ReleaseChat(ctx, user, deviceID, chatJID, connectionID, opts)
	}
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID, chatJID, err = normalizeLifecycleTarget(deviceID, chatJID)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-D: tenancy resolved above (cross-tenant →
	// 404), then the actor's device grant (ungranted → 403
	// DEVICE_FORBIDDEN, nil actor fails closed, no supervisor
	// bypass) — before any state read/write, so a refused call
	// learns nothing and mutates nothing.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	if err := s.assertChatNotDeleted(ctx, tenantID, connID, storageID, chatJID); err != nil {
		return nil, err
	}
	targetUser, err := s.st.GetUserByIDScoped(ctx, tenantID, *targetUserID)
	if err != nil {
		return nil, err
	}
	if !targetUser.IsActive {
		return nil, &ValidationError{Msg: "cannot assign a chat to a deactivated user"}
	}
	if err := s.assertTargetCanUseDevice(ctx, targetUser, connID, storageID); err != nil {
		return nil, err
	}
	// F-4: CAS on the state just read (see ClaimChat); a lost race
	// re-reads, so permission, no-op and event type are all decided
	// against the winner's state, never overwritten blindly.
	for attempt := 0; ; attempt++ {
		existing, exists, err := s.readAssignmentState(ctx, tenantID, connID, storageID, chatJID)
		if err != nil {
			return nil, err
		}
		supervisor := hasSupervisorView(user)
		if !supervisor {
			if existing.Status == "closed" {
				return nil, ErrForbidden
			}
			if existing.Status == "open" && existing.AssignedUserID != nil &&
				user != nil && user.User != nil && *existing.AssignedUserID != user.User.ID {
				return nil, ErrForbidden
			}
		}
		if existing.Status == "open" && existing.AssignedUserID != nil && *existing.AssignedUserID == *targetUserID {
			return &LifecycleResult{Assignment: existing}, nil
		}
		now := time.Now().UTC()
		isTransfer := existing.Status == "open" && existing.AssignedUserID != nil && *existing.AssignedUserID != *targetUserID
		isSelfClaim := *targetUserID == user.User.ID && existing.Status != "open"
		eventType := "assigned"
		switch {
		case isTransfer:
			eventType = "transferred"
		case isSelfClaim:
			eventType = "claimed"
		}
		claimedAt := existing.ClaimedAt
		if *targetUserID == user.User.ID {
			claimedAt = &now
		}
		assignment := &store.ChatAssignment{
			ConnectionID: connID, DeviceID: storageID, ChatJID: chatJID,
			Status: "open", AssignedUserID: targetUserID,
			AssignedAt: &now, ClaimedAt: claimedAt,
			CachedTitle:    strings.TrimSpace(opts.CachedTitle),
			LastActivityMs: existing.LastActivityMs, UpdatedAt: now,
		}
		if assignment.CachedTitle == "" {
			assignment.CachedTitle = existing.CachedTitle
		}
		saved, event, err := s.saveAssignmentCAS(ctx, tenantID, store.StateOf(existing, exists), assignment,
			lifecycleEvent(now, eventType, user, targetUserID, targetUser.DisplayName, opts.Note))
		if errors.Is(err, store.ErrAssignmentConflict) {
			if attempt == lifecycleCASAttempts-1 {
				return nil, ErrAlreadyClaimed
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		s.broadcastLifecycle(tenantID, saved, event)
		return &LifecycleResult{Assignment: saved, Event: event}, nil
	}
}

// deviceGrantAllows reports whether a user's device allow-list
// covers one resolved (connection, device): an empty allow-list is
// unrestricted; a scoped grant must match the pair exactly; a bare
// grant (legacy Lite shape, connection_id = ”) names the device on
// whichever connection it resolves to in the tenant (S6). The bare
// form is how the grant was stored before connections existed, and
// inbox/claim never distinguished it — demanding an exact pair here
// made bare-grant agents silently unassignable on remote devices
// (the resolved connection is the gateway id, never ”). A bare
// grant for a different device, or a scoped grant for a different
// connection, still does not match.
func deviceGrantAllows(su *store.SessionUser, connectionID, deviceID string) bool {
	if su == nil || len(su.AllowedDevicePairs) == 0 {
		return true
	}
	for _, p := range store.NormalizeDeviceAccessEntries(su.AllowedDevicePairs) {
		if p.DeviceID != deviceID {
			continue
		}
		if p.ConnectionID == "" || p.ConnectionID == connectionID {
			return true
		}
	}
	return false
}

// ErrDeviceForbidden is Lite's assertDeviceAccess refusal
// (server/middleware/auth.ts): the caller holds an explicit device
// allow-list that does not cover the resolved (connection, device).
// Handler maps it to 403 DEVICE_FORBIDDEN with Lite's Arabic message
// «غير مصرح لك بالوصول إلى حساب واتساب هذا».
var ErrDeviceForbidden = errors.New("lite service: device forbidden")

// assertDeviceGrant enforces the per-user device allow-list for one
// resolved (connection, device) pair — the Lite assertDeviceAccess
// check account.ts runs on the daily-reset and privacy routes. An
// empty allow-list is unrestricted (deviceGrantAllows). A nil actor
// fails closed: every HTTP caller passes the session user
// (RequireAuth), so nil is a programming error, never a bypass —
// unlike the deviceGrantAllows predicate, whose nil-true serves the
// optional claim/auto-assign logic.
//
// Order: callers resolve tenancy first (cross-tenant → 404
// NOT_FOUND, the claim pattern and spec D16/R-T4), then this grant
// check (in-tenant but outside the grant → 403 DEVICE_FORBIDDEN).
// Lite asserts the grant before resolving ownership; Wasla keeps
// tenancy first so a restricted user cannot probe another tenant's
// device existence via the 403/404 split.
func assertDeviceGrant(actor *store.SessionUser, connectionID, deviceID string) error {
	if actor == nil || !deviceGrantAllows(actor, connectionID, deviceID) {
		return ErrDeviceForbidden
	}
	return nil
}

// assertDeviceGrantAny is assertDeviceGrant over every id form a
// resolved device is known by (canonical, slot/gateway id, JID): a
// stored grant may name any of them (TenantOwnsDeviceGrant
// validates all three), so any one match passes. Empty grant =
// unrestricted, nil actor fails closed.
func assertDeviceGrantAny(actor *store.SessionUser, connectionID string, deviceIDs ...string) error {
	if actor == nil {
		return ErrDeviceForbidden
	}
	if len(actor.AllowedDevicePairs) == 0 {
		return nil
	}
	for _, id := range deviceIDs {
		if id != "" && deviceGrantAllows(actor, connectionID, id) {
			return nil
		}
	}
	return ErrDeviceForbidden
}

// grantRestricted reports whether the actor carries an explicit
// device allow-list (grant parity PR-C list surfaces filter to it;
// a nil actor is restricted to nothing — fail closed).
func grantRestricted(actor *store.SessionUser) bool {
	return actor == nil || len(actor.AllowedDevicePairs) > 0
}

// grantFilterDevices keeps only the device rows the actor's grant
// covers (empty grant = all rows; nil actor = none).
func grantFilterDevices(actor *store.SessionUser, in []DeviceInfo) []DeviceInfo {
	if !grantRestricted(actor) {
		return in
	}
	out := make([]DeviceInfo, 0, len(in))
	for _, d := range in {
		// A grant may name any id form the tenant validated it
		// under (canonical, gateway id, JID — TenantOwnsDeviceGrant).
		if actor != nil && (deviceGrantAllows(actor, d.ConnectionID, d.ID) ||
			(d.GatewayDeviceID != "" && deviceGrantAllows(actor, d.ConnectionID, d.GatewayDeviceID)) ||
			(d.JID != "" && deviceGrantAllows(actor, d.ConnectionID, d.JID))) {
			out = append(out, d)
		}
	}
	return out
}

// grantFilterAccounts is grantFilterDevices for account summaries.
func grantFilterAccounts(actor *store.SessionUser, in []AccountSummary) []AccountSummary {
	if !grantRestricted(actor) {
		return in
	}
	out := make([]AccountSummary, 0, len(in))
	for _, a := range in {
		if actor != nil && (deviceGrantAllows(actor, a.ConnectionID, a.ID) ||
			(a.JID != nil && *a.JID != "" && deviceGrantAllows(actor, a.ConnectionID, *a.JID))) {
			out = append(out, a)
		}
	}
	return out
}

// grantScopedConnectionErrors keeps a down-gateway error only when
// the restricted caller actually holds a grant on that connection: a
// scoped pair naming it, or a bare pair whose device the connection
// cache last saw there. Anything else would name a connection (and
// flag partial results) for accounts the caller cannot see. An
// unrestricted caller keeps every error; a nil actor keeps none.
func grantScopedConnectionErrors(ctx context.Context, st *store.Store, tenantID string, actor *store.SessionUser, errs []ConnectionError) []ConnectionError {
	if len(errs) == 0 || !grantRestricted(actor) {
		return errs
	}
	if actor == nil {
		return []ConnectionError{}
	}
	pairs := store.NormalizeDeviceAccessEntries(actor.AllowedDevicePairs)
	kept := make([]ConnectionError, 0, len(errs))
	for _, e := range errs {
		keep := false
		for _, p := range pairs {
			if p.ConnectionID == e.ConnectionID && e.ConnectionID != "" {
				keep = true
				break
			}
		}
		if !keep && st != nil {
			if cached, err := st.ListConnectionDevices(ctx, tenantID, e.ConnectionID); err == nil {
				for _, d := range cached {
					if deviceGrantAllows(actor, e.ConnectionID, d.DeviceID) {
						keep = true
						break
					}
				}
			}
		}
		if keep {
			kept = append(kept, e)
		}
	}
	return kept
}

// assertTargetCanUseDevice enforces Lite's assign target checks:
// the target must hold a chat permission (chats:read or
// chats:write) and, when they carry an explicit device allow-list,
// the device must be on it (deviceGrantAllows).
func (s *LifecycleService) assertTargetCanUseDevice(ctx context.Context, targetUser *store.User, connectionID, deviceID string) error {
	su, err := s.st.SessionUserForUser(ctx, targetUser)
	if err != nil {
		return err
	}
	if !HasAnyPermission(su, "chats:read", "chats:write") {
		return &ValidationError{Msg: "the target user's role does not include chat access"}
	}
	if !deviceGrantAllows(su, connectionID, deviceID) {
		return ErrForbidden
	}
	return nil
}

// ReleaseChat releases a chat back to waiting (Lite releaseChat).
func (s *LifecycleService) ReleaseChat(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, opts LifecycleActionOptions) (*LifecycleResult, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID, chatJID, err = normalizeLifecycleTarget(deviceID, chatJID)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-D: tenancy resolved above (cross-tenant →
	// 404), then the actor's device grant (ungranted → 403
	// DEVICE_FORBIDDEN, nil actor fails closed, no supervisor
	// bypass) — before any state read/write, so a refused call
	// learns nothing and mutates nothing.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	// F-4: CAS on the state just read (see ClaimChat).
	for attempt := 0; ; attempt++ {
		existing, err := s.st.GetChatAssignment(ctx, tenantID, connID, storageID, chatJID)
		if errors.Is(err, store.ErrNotFound) {
			// No row: nothing to release (Lite returns the default
			// assignment with no event).
			return &LifecycleResult{Assignment: store.DefaultChatAssignment(storageID, chatJID)}, nil
		}
		if err != nil {
			return nil, err
		}
		if existing.Status == "pending" {
			return &LifecycleResult{Assignment: existing}, nil
		}
		supervisor := hasSupervisorView(user)
		if existing.Status == "closed" && !supervisor {
			return nil, ErrForbidden
		}
		if existing.Status == "open" && existing.AssignedUserID != nil &&
			user != nil && user.User != nil && *existing.AssignedUserID != user.User.ID && !supervisor {
			return nil, ErrForbidden
		}
		now := time.Now().UTC()
		assignment := &store.ChatAssignment{
			ConnectionID: connID, DeviceID: storageID, ChatJID: chatJID,
			Status:         "pending",
			CachedTitle:    strings.TrimSpace(opts.CachedTitle),
			LastActivityMs: existing.LastActivityMs, UpdatedAt: now,
		}
		if assignment.CachedTitle == "" {
			assignment.CachedTitle = existing.CachedTitle
		}
		targetName := ""
		if existing.AssignedUserName != nil {
			targetName = *existing.AssignedUserName
		}
		saved, event, err := s.saveAssignmentCAS(ctx, tenantID, store.StateOf(existing, true), assignment,
			lifecycleEvent(now, "released", user, existing.AssignedUserID, targetName, opts.Note))
		if errors.Is(err, store.ErrAssignmentConflict) {
			if attempt == lifecycleCASAttempts-1 {
				return nil, ErrAlreadyClaimed
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		s.broadcastLifecycle(tenantID, saved, event)
		return &LifecycleResult{Assignment: saved, Event: event}, nil
	}
}

// CloseChat closes a chat (Lite closeChat). A second close of an
// already-closed chat is a no-op returning the assignment (no new
// event, no new rating — Lite returns the existing row). Closing
// queues a close rating for the chat (48h window) when the
// close-rating setting is enabled for the device, and sends the
// WhatsApp prompt (PR15: sendChatCloseRatingPrompt); a failed send
// re-queues with backoff and never fails the close itself.
func (s *LifecycleService) CloseChat(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, opts LifecycleActionOptions) (*CloseResult, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID, chatJID, err = normalizeLifecycleTarget(deviceID, chatJID)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-B: closing (and the close-rating prompt it
	// queues/sends) binds the device grant like every other
	// surface — tenancy resolved above (cross-tenant → 404), then
	// the grant (ungranted → 403 DEVICE_FORBIDDEN, nil actor fails
	// closed, no supervisor bypass). Asserted before the
	// already-closed no-op so a restricted caller learns nothing
	// about the chat's state, and before any rating is queued.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	if err := s.assertChatNotDeleted(ctx, tenantID, connID, storageID, chatJID); err != nil {
		return nil, err
	}
	// F-4: CAS on the state just read (see ClaimChat); a concurrent
	// close loser re-reads "closed" and answers the idempotent
	// no-op, so exactly one close event (and rating) is recorded.
	for attempt := 0; ; attempt++ {
		existing, exists, err := s.readAssignmentState(ctx, tenantID, connID, storageID, chatJID)
		if err != nil {
			return nil, err
		}
		if existing.Status == "closed" {
			return &CloseResult{Assignment: existing}, nil
		}
		if existing.Status == "open" && existing.AssignedUserID != nil &&
			user != nil && user.User != nil && *existing.AssignedUserID != user.User.ID && !hasSupervisorView(user) {
			return nil, ErrForbidden
		}
		now := time.Now().UTC()
		reason := strings.TrimSpace(opts.Reason)
		if utf8.RuneCountInString(reason) > MaxLifecycleNoteRunes {
			reason = string([]rune(reason)[:MaxLifecycleNoteRunes])
		}
		ratedUserID := user.User.ID
		ratedUserName := user.User.DisplayName
		if existing.Status == "open" && existing.AssignedUserID != nil {
			ratedUserID = *existing.AssignedUserID
			if existing.AssignedUserName != nil {
				ratedUserName = *existing.AssignedUserName
			}
		}
		actorID := user.User.ID
		assignment := &store.ChatAssignment{
			ConnectionID: connID, DeviceID: storageID, ChatJID: chatJID,
			Status: "closed", ClosedByID: &actorID, ClosedAt: &now,
			CloseReason:    reason,
			CachedTitle:    strings.TrimSpace(opts.CachedTitle),
			LastActivityMs: existing.LastActivityMs, UpdatedAt: now,
		}
		if assignment.CachedTitle == "" {
			assignment.CachedTitle = existing.CachedTitle
		}
		var targetID *int64
		var targetName string
		if ratedUserID != actorID {
			targetID = &ratedUserID
			targetName = ratedUserName
		}
		// #147: decide the rating BEFORE the transition and queue it
		// in the same transaction — an enqueue failure rolls the
		// close back instead of leaving a closed chat with no rating.
		// PR15: Lite queues only when the close-rating setting is
		// enabled for the device (queueChatCloseRating reads
		// close_rating_enabled:<pair>).
		// Rating template always built; enable/block gate is
		// decided inside the transition tx (GateSettingKey).
		var rating *store.CloseRating
		if isIndividualChat(chatJID) {
			ratedID := ratedUserID
			rating = &store.CloseRating{
				ConnectionID:   connID,
				DeviceID:       storageID,
				ChatJID:        chatJID,
				RatedUserID:    &ratedID,
				RatedUserName:  ratedUserName,
				ClosedByUserID: &actorID,
				ExpiresAtMs:    now.Add(RatingWindow).UnixMilli(),
				GateSettingKey: closeRatingEnabledKey(connID, storageID),
			}
		}
		saved, event, ratingQueued, err := s.saveAssignmentCASWithRating(ctx, tenantID, store.StateOf(existing, exists), assignment,
			lifecycleEvent(now, "closed", user, targetID, targetName, reason), rating, false)
		if errors.Is(err, store.ErrAssignmentConflict) {
			if attempt == lifecycleCASAttempts-1 {
				return nil, ErrAlreadyClaimed
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		queued := ratingQueued && event != nil
		s.broadcastLifecycle(tenantID, saved, event)
		if queued && event != nil {
			// PR15: send the prompt now (best-effort — a failed send
			// re-queues with backoff and never fails the close).
			s.sendQueuedRatingPrompt(ctx, tenantID, event.ID, actorID)
		}
		return &CloseResult{Assignment: saved, Event: event, RatingQueued: queued}, nil
	}
}

// ReopenChat reopens a closed chat (Lite reopenChat). A chat that
// is not closed is returned as-is with no event. Reopening expires
// the close's queued rating (Lite expireChatCloseRatings).
func (s *LifecycleService) ReopenChat(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, opts LifecycleActionOptions) (*LifecycleResult, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID, chatJID, err = normalizeLifecycleTarget(deviceID, chatJID)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-D: tenancy resolved above (cross-tenant →
	// 404), then the actor's device grant (ungranted → 403
	// DEVICE_FORBIDDEN, nil actor fails closed, no supervisor
	// bypass) — before any state read/write, so a refused call
	// learns nothing and mutates nothing.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	// F-4: CAS on the state just read (see ClaimChat); a concurrent
	// reopen/claim winner makes the loser re-read and answer the
	// not-closed no-op instead of overwriting the winner.
	for attempt := 0; ; attempt++ {
		existing, exists, err := s.readAssignmentState(ctx, tenantID, connID, storageID, chatJID)
		if err != nil {
			return nil, err
		}
		if existing.Status != "closed" {
			return &LifecycleResult{Assignment: existing}, nil
		}
		// #147: rating expiry rides the transition transaction below
		// (expireRatings) — a failed/CAS-lost reopen no longer ends
		// the rating of a chat that stays closed.
		now := time.Now().UTC()
		// Assign-to-self needs the assign permission; the device
		// grant was already asserted for the actor above.
		shouldClaim := opts.AssignToSelf && HasPermission(user, "chats:assign")
		assignment := &store.ChatAssignment{
			ConnectionID: connID, DeviceID: storageID, ChatJID: chatJID,
			Status:         "pending",
			CachedTitle:    strings.TrimSpace(opts.CachedTitle),
			LastActivityMs: existing.LastActivityMs, UpdatedAt: now,
		}
		if assignment.CachedTitle == "" {
			assignment.CachedTitle = existing.CachedTitle
		}
		var targetID *int64
		var targetName string
		if shouldClaim {
			assignment.Status = "open"
			actorID := user.User.ID
			assignment.AssignedUserID = &actorID
			assignment.AssignedAt = &now
			assignment.ClaimedAt = &now
			targetID = &actorID
			targetName = user.User.DisplayName
		}
		saved, event, _, err := s.saveAssignmentCASWithRating(ctx, tenantID, store.StateOf(existing, exists), assignment,
			lifecycleEvent(now, "reopened", user, targetID, targetName, opts.Note), nil, true)
		if errors.Is(err, store.ErrAssignmentConflict) {
			if attempt == lifecycleCASAttempts-1 {
				return nil, ErrAlreadyClaimed
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		s.broadcastLifecycle(tenantID, saved, event)
		return &LifecycleResult{Assignment: saved, Event: event}, nil
	}
}

// broadcastLifecycle broadcasts CHAT_LIFECYCLE_UPDATED (Lite
// buildLifecycleWsPayload) when a hub is wired.
func (s *LifecycleService) broadcastLifecycle(tenantID string, assignment *store.ChatAssignment, event *store.LifecycleEvent) {
	if s.hub == nil || assignment == nil {
		return
	}
	result := map[string]any{
		"device_id": assignment.DeviceID, "chat_jid": assignment.ChatJID,
		"assignment": assignment,
	}
	if event != nil {
		result["event"] = event
	}
	s.broadcast(tenantID, ws.WsEvent{
		Code: "CHAT_LIFECYCLE_UPDATED", Message: assignment.Status,
		DeviceID: assignment.DeviceID, ConnectionID: assignment.ConnectionID,
		Result: result,
	})
}

// BulkLifecycle applies one action to many chats (Lite
// bulkChatLifecycle): close/release/assign/reopen, at most 100
// items, deduped. Per-item failures are collected, never aborting
// the rest.
func (s *LifecycleService) BulkLifecycle(ctx context.Context, user *store.SessionUser, items []BulkLifecycleItem, action string, assignedUserID *int64, note, reason string) (*BulkLifecycleResult, error) {
	action = strings.TrimSpace(action)
	switch action {
	case "close", "release", "assign", "reopen":
	default:
		return nil, &ValidationError{Msg: "invalid bulk lifecycle action"}
	}
	if len(items) == 0 {
		return nil, &ValidationError{Msg: "at least one chat is required"}
	}
	if len(items) > 100 {
		return nil, &ValidationError{Msg: "at most 100 chats per bulk action"}
	}
	seen := map[string]bool{}
	deduped := make([]BulkLifecycleItem, 0, len(items))
	for _, it := range items {
		dev := strings.TrimSpace(it.DeviceID)
		jid := strings.TrimSpace(it.ChatJID)
		if dev == "" || jid == "" {
			continue
		}
		conn := strings.TrimSpace(it.ConnectionID)
		key := conn + "::" + dev + "::" + jid
		if seen[key] {
			continue
		}
		seen[key] = true
		deduped = append(deduped, BulkLifecycleItem{DeviceID: dev, ChatJID: jid, ConnectionID: conn, CachedTitle: it.CachedTitle})
	}
	if len(deduped) == 0 {
		return nil, &ValidationError{Msg: "no valid chats to process"}
	}
	out := &BulkLifecycleResult{}
	for _, it := range deduped {
		opts := LifecycleActionOptions{Note: note, Reason: reason, CachedTitle: it.CachedTitle}
		var res *LifecycleResult
		var err error
		switch action {
		case "close":
			var closed *CloseResult
			closed, err = s.CloseChat(ctx, user, it.DeviceID, it.ChatJID, it.ConnectionID, opts)
			if err == nil && closed != nil {
				res = &LifecycleResult{Assignment: closed.Assignment, Event: closed.Event}
			}
		case "release":
			res, err = s.ReleaseChat(ctx, user, it.DeviceID, it.ChatJID, it.ConnectionID, opts)
		case "assign":
			res, err = s.AssignChat(ctx, user, it.DeviceID, it.ChatJID, it.ConnectionID, assignedUserID, opts)
		case "reopen":
			res, err = s.ReopenChat(ctx, user, it.DeviceID, it.ChatJID, it.ConnectionID, opts)
		}
		if err != nil {
			code := bulkFailureCode(err)
			message := err.Error()
			if code == "DEVICE_FORBIDDEN" {
				// Same Lite Arabic as writeError's 403, never the
				// internal error string.
				message = "غير مصرح لك بالوصول إلى حساب واتساب هذا"
			}
			if code == "INTERNAL_ERROR" {
				// L-07: never render the raw internal error in a
				// per-item failure (same generic message as
				// writeError's 500); log the detail server-side.
				// No intended message is lost: PolicyError (the
				// Arabic policy refusals) is produced only by
				// EnforceInboxPolicyBeforeSend on the send path —
				// bulk close/release/assign/reopen never return it.
				log.Printf("lite lifecycle: bulk %s failed for device %s chat %s: %v",
					action, it.DeviceID, it.ChatJID, err)
				message = "حدث خطأ داخلي في الخادم"
			}
			out.Failed = append(out.Failed, BulkLifecycleFailure{
				DeviceID: it.DeviceID, ChatJID: it.ChatJID,
				Code: code, Message: message,
			})
			continue
		}
		out.Succeeded = append(out.Succeeded, BulkLifecycleSuccess{Assignment: res.Assignment})
	}
	return out, nil
}

func bulkFailureCode(err error) string {
	switch {
	case errors.Is(err, ErrChatDeleted):
		return "CHAT_DELETED"
	case errors.Is(err, ErrChatClosed):
		return "CHAT_CLOSED"
	case errors.Is(err, ErrAlreadyClaimed):
		return "ALREADY_CLAIMED"
	case errors.Is(err, ErrUnsupportedChatType):
		return "UNSUPPORTED_CHAT_TYPE"
	case errors.Is(err, ErrDeviceForbidden):
		return "DEVICE_FORBIDDEN"
	case errors.Is(err, ErrForbidden):
		return "FORBIDDEN"
	case errors.Is(err, store.ErrNotFound):
		return "NOT_FOUND"
	default:
		var valErr *ValidationError
		if errors.As(err, &valErr) {
			return "VALIDATION_ERROR"
		}
		return "INTERNAL_ERROR"
	}
}

// ListAssignableAgents lists the tenant's agents who may take chats
// on a device (Lite listAssignableAgents): active, holding
// chats:read or chats:write, with device access; fewest open chats
// first, then display name.
func (s *LifecycleService) ListAssignableAgents(ctx context.Context, user *store.SessionUser, deviceID, connectionID string) ([]AssignableAgent, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return nil, &ValidationError{Msg: "device id is required"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-D: tenancy resolved above (cross-tenant →
	// 404), then the actor's device grant (ungranted → 403
	// DEVICE_FORBIDDEN, nil actor fails closed, no supervisor
	// bypass) — before any state read/write, so a refused call
	// learns nothing and mutates nothing.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	users, err := s.st.ListUsersByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	// Open counts scope to the caller's grant (empty = tenant-wide,
	// Lite's sort key; restricted = granted pairs only).
	counts, err := s.st.ListOpenChatCountsByUser(ctx, tenantID, userDevicePairs(user))
	if err != nil {
		return nil, err
	}
	out := []AssignableAgent{}
	for _, u := range users {
		if !u.IsActive {
			continue
		}
		su, err := s.st.SessionUserForUser(ctx, u)
		if err != nil {
			return nil, err
		}
		if !HasAnyPermission(su, "chats:read", "chats:write") {
			continue
		}
		if !deviceGrantAllows(su, connID, storageID) {
			continue
		}
		out = append(out, AssignableAgent{
			ID: u.ID, Username: u.Username, DisplayName: u.DisplayName,
			RoleSlug: su.RoleSlug, RoleName: su.RoleName,
			OpenChatCount: counts[u.ID],
		})
	}
	// Fewest open chats first, then display name (Lite sorts by
	// count, then locale display name — byte order here, the same
	// order for plain names; see analytics.go for the note).
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].OpenChatCount < out[i].OpenChatCount ||
				(out[j].OpenChatCount == out[i].OpenChatCount && out[j].DisplayName < out[i].DisplayName) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out, nil
}

// --- Notes ---

// ListNotes lists one chat's notes (Lite inbox-notes.ts GET). When
// the caller may not see the content, the redacted reply is
// returned instead of an error.
func (s *LifecycleService) ListNotes(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string) (*NotesResult, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return nil, &ValidationError{Msg: "device id and chat id are required"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-C: tenancy first (404), then the grant —
	// an ungranted device is 403 DEVICE_FORBIDDEN, never the
	// redacted page (PR-A rule); nil actor fails closed.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	access, err := s.accessFor(ctx, tenantID, user, connID, storageID, chatJID)
	if err != nil {
		return nil, err
	}
	if !access.Allowed {
		return &NotesResult{Notes: []*store.ConversationNote{}, ContentRedacted: true, RedactionReason: access.Reason}, nil
	}
	notes, err := s.st.ListConversationNotes(ctx, tenantID, connID, storageID, chatJID)
	if err != nil {
		return nil, err
	}
	return &NotesResult{Notes: notes, Total: len(notes)}, nil
}

// accessFor is the shared access check for the lifecycle service's
// own reads (the caller already resolved the device).
func (s *LifecycleService) accessFor(ctx context.Context, tenantID string, user *store.SessionUser, connectionID, deviceID, chatJID string) (ContentAccess, error) {
	if !isLifecycleChat(chatJID) {
		return ContentAccess{Allowed: true, Assignment: store.DefaultChatAssignment(deviceID, chatJID)}, nil
	}
	a, err := s.readAssignment(ctx, tenantID, connectionID, deviceID, chatJID)
	if err != nil {
		return ContentAccess{}, err
	}
	allowed, reason := evaluateContentAccess(user, a)
	return ContentAccess{Allowed: allowed, Reason: reason, Assignment: a}, nil
}

// validateNoteContent applies Lite's note schema (1..4000 chars,
// trimmed).
func validateNoteContent(content string) (string, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return "", &ValidationError{Msg: "note content is required"}
	}
	if utf8.RuneCountInString(content) > MaxNoteContentRunes {
		return "", &ValidationError{Msg: "note is too long (maximum 4000 characters)"}
	}
	return content, nil
}

// CreateNote adds a note (Lite inbox-notes.ts POST + P2-11: the add
// shows as a system line in the chat timeline).
func (s *LifecycleService) CreateNote(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID, content string, pinned bool) (*store.ConversationNote, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return nil, &ValidationError{Msg: "device id and chat id are required"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-C: asserted after tenancy, before the
	// tombstone guard — a restricted caller learns nothing about
	// the chat's state and writes nothing.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	if user.User == nil {
		return nil, ErrDeviceForbidden
	}
	// The tombstone guard runs before any write (Lite re-review
	// round 3, fix 3) — and before the content validation, so a
	// deleted chat answers CHAT_DELETED even for a bad body.
	if err := s.assertChatNotDeleted(ctx, tenantID, connID, storageID, chatJID); err != nil {
		return nil, err
	}
	content, err = validateNoteContent(content)
	if err != nil {
		return nil, err
	}
	access, err := s.accessFor(ctx, tenantID, user, connID, storageID, chatJID)
	if err != nil {
		return nil, err
	}
	if !access.Allowed {
		return nil, ErrContentRedacted
	}
	note, err := s.st.CreateConversationNote(ctx, tenantID, &store.ConversationNote{
		ConnectionID: connID, DeviceID: storageID, ChatJID: chatJID,
		CreatedByID: user.User.ID, CreatedByName: user.User.DisplayName,
		Content: content, IsPinned: pinned,
	})
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	_, _ = s.st.RecordChatActionEvent(ctx, tenantID, &store.LifecycleEvent{
		ConnectionID: connID, DeviceID: storageID, ChatJID: chatJID,
		EventType: "note_added", ActorUserID: &user.User.ID, ActorName: user.User.DisplayName,
		Note: excerpt(content), CreatedAt: now, CreatedAtMs: now.UnixMilli(),
	})
	s.broadcastNote(tenantID, connID, storageID, chatJID, note.ID, "created")
	return note, nil
}

// excerpt is Lite's 200-char note excerpt for system lines.
func excerpt(content string) string {
	if utf8.RuneCountInString(content) > 200 {
		return string([]rune(content)[:200])
	}
	return content
}

// canModerateNote is Lite's canModerateNotes (inbox-guard.ts): the
// notes:delete permission (admins hold it via the admin role).
func canModerateNote(user *store.SessionUser) bool {
	return HasPermission(user, "notes:delete")
}

// UpdateNote patches a note (Lite inbox-notes.ts PATCH). Only the
// author may change content, unless moderator; a pin-only toggle
// needs no authorship. A content change records history + a system
// line; a pin-only toggle records neither.
func (s *LifecycleService) UpdateNote(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, noteID int64, content *string, pinned *bool) (*store.ConversationNote, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return nil, &ValidationError{Msg: "device id and chat id are required"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-C: asserted after tenancy, before the
	// tombstone/note lookup — no probing note ids on an
	// ungranted device.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	if user.User == nil {
		return nil, ErrDeviceForbidden
	}
	if err := s.assertChatNotDeleted(ctx, tenantID, connID, storageID, chatJID); err != nil {
		return nil, err
	}
	existing, err := s.st.GetConversationNote(ctx, tenantID, connID, storageID, chatJID, noteID)
	if err != nil {
		return nil, err
	}
	if content == nil && pinned == nil {
		return nil, &ValidationError{Msg: "nothing to update"}
	}
	var cleanContent *string
	if content != nil {
		c, err := validateNoteContent(*content)
		if err != nil {
			return nil, err
		}
		cleanContent = &c
	}
	hasContent := cleanContent != nil
	if hasContent && existing.CreatedByID != user.User.ID && !canModerateNote(user) {
		return nil, ErrForbidden
	}
	access, err := s.accessFor(ctx, tenantID, user, connID, storageID, chatJID)
	if err != nil {
		return nil, err
	}
	if !access.Allowed {
		return nil, ErrContentRedacted
	}
	updated, err := s.st.UpdateConversationNote(ctx, tenantID, connID, storageID, chatJID, noteID, cleanContent, pinned, user.User.ID, user.User.DisplayName)
	if err != nil {
		return nil, err
	}
	if hasContent && *cleanContent != existing.Content {
		now := time.Now().UTC()
		_, _ = s.st.RecordChatActionEvent(ctx, tenantID, &store.LifecycleEvent{
			ConnectionID: connID, DeviceID: storageID, ChatJID: chatJID,
			EventType: "note_edited", ActorUserID: &user.User.ID, ActorName: user.User.DisplayName,
			Note: excerpt(*cleanContent), CreatedAt: now, CreatedAtMs: now.UnixMilli(),
		})
	}
	s.broadcastNote(tenantID, connID, storageID, chatJID, noteID, "updated")
	return updated, nil
}

// DeleteNote deletes a note (Lite inbox-notes.ts DELETE). Only the
// author may delete, unless moderator. The deletion leaves a system
// line carrying an excerpt of the deleted text.
func (s *LifecycleService) DeleteNote(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, noteID int64) error {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return err
	}
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return &ValidationError{Msg: "device id and chat id are required"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-C: see UpdateNote.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return err
	}
	if user.User == nil {
		return ErrDeviceForbidden
	}
	if err := s.assertChatNotDeleted(ctx, tenantID, connID, storageID, chatJID); err != nil {
		return err
	}
	existing, err := s.st.GetConversationNote(ctx, tenantID, connID, storageID, chatJID, noteID)
	if err != nil {
		return err
	}
	if existing.CreatedByID != user.User.ID && !canModerateNote(user) {
		return ErrForbidden
	}
	access, err := s.accessFor(ctx, tenantID, user, connID, storageID, chatJID)
	if err != nil {
		return err
	}
	if !access.Allowed {
		return ErrContentRedacted
	}
	deleted, err := s.st.DeleteConversationNote(ctx, tenantID, connID, storageID, chatJID, noteID)
	if err != nil {
		return err
	}
	if !deleted {
		return store.ErrNotFound
	}
	now := time.Now().UTC()
	_, _ = s.st.RecordChatActionEvent(ctx, tenantID, &store.LifecycleEvent{
		ConnectionID: connID, DeviceID: storageID, ChatJID: chatJID,
		EventType: "note_deleted", ActorUserID: &user.User.ID, ActorName: user.User.DisplayName,
		Note: excerpt(existing.Content), CreatedAt: now, CreatedAtMs: now.UnixMilli(),
	})
	s.broadcastNote(tenantID, connID, storageID, chatJID, noteID, "deleted")
	return nil
}

// ListNoteHistory returns one note's edit history (Lite
// inbox-notes.ts GET history, P2-7).
func (s *LifecycleService) ListNoteHistory(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, noteID int64) (*NoteHistoryResult, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return nil, &ValidationError{Msg: "device id and chat id are required"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-C: 403 before redaction, like ListNotes.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	access, err := s.accessFor(ctx, tenantID, user, connID, storageID, chatJID)
	if err != nil {
		return nil, err
	}
	if !access.Allowed {
		return &NoteHistoryResult{History: []*store.NoteEditHistoryEntry{}, ContentRedacted: true, RedactionReason: access.Reason}, nil
	}
	if _, err := s.st.GetConversationNote(ctx, tenantID, connID, storageID, chatJID, noteID); err != nil {
		return nil, err
	}
	history, err := s.st.ListNoteEditHistory(ctx, tenantID, connID, storageID, chatJID, noteID)
	if err != nil {
		return nil, err
	}
	return &NoteHistoryResult{History: history, Total: len(history)}, nil
}

// broadcastNote broadcasts CONVERSATION_NOTE_UPDATED (Lite
// inbox-notes.ts).
func (s *LifecycleService) broadcastNote(tenantID, connectionID, deviceID, chatJID string, noteID int64, action string) {
	if s.hub == nil {
		return
	}
	s.broadcast(tenantID, ws.WsEvent{
		Code: "CONVERSATION_NOTE_UPDATED", Message: action,
		DeviceID: deviceID, ConnectionID: connectionID,
		Result: map[string]any{"chat_jid": chatJID, "note_id": noteID},
	})
}

// --- Ratings ---

// GetMyRatings returns the caller's own close ratings (Lite
// auth-session-handlers.ts getMyRatings → getUserCloseRatings).
func (s *LifecycleService) GetMyRatings(ctx context.Context, user *store.SessionUser) (*UserRatings, error) {
	if user == nil || user.User == nil {
		return nil, &ValidationError{Msg: "session user is required"}
	}
	return s.GetUserRatings(ctx, user.User.ID)
}

// GetUserRatings returns one user's close ratings. The user must
// belong to the caller's tenant (cross-tenant → 404).
func (s *LifecycleService) GetUserRatings(ctx context.Context, userID int64) (*UserRatings, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	data, err := s.st.GetUserRatingData(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	return &UserRatings{
		UserID: data.UserID, DisplayName: data.DisplayName,
		Count: data.Count, Average: data.Average,
		ByAccount: data.ByAccount, Recent: data.Recent,
	}, nil
}

// ListUsersRatings returns one summary row per rated user of the
// tenant (Lite listUsersCloseRatingSummaries).
func (s *LifecycleService) ListUsersRatings(ctx context.Context) ([]UserRatingSummary, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.st.ListUsersRatingSummaries(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]UserRatingSummary, 0, len(rows))
	for _, r := range rows {
		out = append(out, UserRatingSummary{
			UserID: r.UserID, DisplayName: r.DisplayName,
			Count: r.Count, Average: r.Average,
		})
	}
	return out, nil
}

// RecordRating records a customer's 1–5 reply for a close (Lite
// captureChatCloseRating / recordPendingRating, minus the prompt
// guards — see the store method). Returns "recorded", "duplicate"
// or "none" (no live rating to record against: expired, reopened,
// never queued).
func (s *LifecycleService) RecordRating(ctx context.Context, deviceID, chatJID, connectionID string, score int, replyMessageID string, now time.Time) (string, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return "", err
	}
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return "", &ValidationError{Msg: "device id and chat id are required"}
	}
	if score < 1 || score > 5 {
		return "", &ValidationError{Msg: "rating score must be between 1 and 5"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return "", err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	outcome, err := s.st.RecordCloseRating(ctx, tenantID, connID, storageID, chatJID, score, replyMessageID, now)
	if err != nil {
		return "", err
	}
	if outcome == "recorded" {
		// P2-11: the submitted rating shows as a system line; the
		// score travels in the event note ("5/5" when rendered).
		evTime := now.UTC()
		_, _ = s.st.RecordChatActionEvent(ctx, tenantID, &store.LifecycleEvent{
			ConnectionID: connID, DeviceID: storageID, ChatJID: chatJID,
			EventType: "rating_submitted", Note: fmt.Sprintf("%d", score),
			CreatedAt: evTime, CreatedAtMs: evTime.UnixMilli(),
		})
	}
	return outcome, nil
}

// --- Chat state: archive / pin / block / clear / delete ---

// syncChatStateWithRemote attempts the archive/pin sync first
// (Lite trySyncRemoteChatState) through the device's DevicePort
// (F-15): embedded and remote transports live in device_port.go,
// this service is transport-blind. Returns (synced, error): a
// transient transport failure returns (false, nil) — the local
// write still applies; any other error aborts before the local
// write.
func (s *LifecycleService) syncChatStateWithRemote(ctx context.Context, target *ResolvedDevice, kind, remotePath, chatJID string, value bool) (bool, error) {
	return chatStatePort(target, s.chats, s.deviceCtx).SyncChatState(ctx, kind, remotePath, chatJID, value)
}

func toChatDeviceStateResult(st *store.ChatDeviceState, synced bool) *ChatDeviceStateResult {
	res := &ChatDeviceStateResult{
		DeviceID: st.DeviceID, ChatJID: st.ChatJID,
		IsPinned: st.IsPinned, PinnedAtMs: st.PinnedAtMs,
		ArchivedOverride: st.ArchivedOverride,
		IsBlocked:        st.IsBlocked, BlockedAtMs: st.BlockedAtMs,
		ClearedBeforeMs: st.ClearedBeforeMs, DeletedBeforeMs: st.DeletedBeforeMs,
		SyncedRemote: synced,
	}
	if st.ArchivedOverride != nil {
		res.Archived = *st.ArchivedOverride
	}
	return res
}

// SetArchive archives/unarchives a chat (Lite inbox-chats.ts
// archive: remote sync first, local override after).
func (s *LifecycleService) SetArchive(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, archived bool) (*ChatDeviceStateResult, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return nil, &ValidationError{Msg: "device id and chat id are required"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-D: tenancy resolved above (cross-tenant →
	// 404), then the actor's device grant (ungranted → 403
	// DEVICE_FORBIDDEN, nil actor fails closed, no supervisor
	// bypass) — before any state read/write, so a refused call
	// learns nothing and mutates nothing.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	synced, err := s.syncChatStateWithRemote(ctx, target,
		"archive", "/chat/"+chatJID+"/archive", chatJID, archived)
	if err != nil {
		return nil, err
	}
	nowMs := time.Now().UTC().UnixMilli()
	st, err := s.st.SetChatArchiveOverride(ctx, tenantID, connID, storageID, chatJID, archived, nowMs)
	if err != nil {
		return nil, err
	}
	s.broadcastChatUpdated(tenantID, connID, storageID, chatJID, map[bool]string{true: "archived", false: "unarchived"}[archived])
	return toChatDeviceStateResult(st, synced), nil
}

// SetPin pins/unpins a chat (Lite inbox-chats.ts pin: remote sync
// first, local state after).
func (s *LifecycleService) SetPin(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, pinned bool) (*ChatDeviceStateResult, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return nil, &ValidationError{Msg: "device id and chat id are required"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-D: tenancy resolved above (cross-tenant →
	// 404), then the actor's device grant (ungranted → 403
	// DEVICE_FORBIDDEN, nil actor fails closed, no supervisor
	// bypass) — before any state read/write, so a refused call
	// learns nothing and mutates nothing.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	synced, err := s.syncChatStateWithRemote(ctx, target,
		"pin", "/chat/"+chatJID+"/pin", chatJID, pinned)
	if err != nil {
		return nil, err
	}
	nowMs := time.Now().UTC().UnixMilli()
	st, err := s.st.SetChatPinState(ctx, tenantID, connID, storageID, chatJID, pinned, nowMs)
	if err != nil {
		return nil, err
	}
	s.broadcastChatUpdated(tenantID, connID, storageID, chatJID, map[bool]string{true: "pinned", false: "unpinned"}[pinned])
	return toChatDeviceStateResult(st, synced), nil
}

// SetBlock blocks/unblocks a chat inside the system (Lite
// inbox-chats.ts block: local-only, no remote sync).
func (s *LifecycleService) SetBlock(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, blocked bool) (*ChatDeviceStateResult, error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return nil, err
	}
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return nil, &ValidationError{Msg: "device id and chat id are required"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-D: tenancy resolved above (cross-tenant →
	// 404), then the actor's device grant (ungranted → 403
	// DEVICE_FORBIDDEN, nil actor fails closed, no supervisor
	// bypass) — before any state read/write, so a refused call
	// learns nothing and mutates nothing.
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return nil, err
	}
	nowMs := time.Now().UTC().UnixMilli()
	st, err := s.st.SetChatBlockedState(ctx, tenantID, connID, storageID, chatJID, blocked, nowMs)
	if err != nil {
		return nil, err
	}
	s.broadcastChatUpdated(tenantID, connID, storageID, chatJID, map[bool]string{true: "blocked", false: "unblocked"}[blocked])
	return toChatDeviceStateResult(st, false), nil
}

// ClearChat clears one chat's Lite-side history (Lite
// inbox-chats.ts clear: local-only).
func (s *LifecycleService) ClearChat(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string) (clearedBeforeMs int64, deletedMessages int, err error) {
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return 0, 0, err
	}
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return 0, 0, &ValidationError{Msg: "device id and chat id are required"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return 0, 0, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	// Grant parity PR-D: tenancy first (404), then the actor's
	// device grant (403 DEVICE_FORBIDDEN, nil fails closed).
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return 0, 0, err
	}
	nowMs := time.Now().UTC().UnixMilli()
	clearedBeforeMs, deletedMessages, err = s.st.ClearChatData(ctx, tenantID, connID, storageID, chatJID, nowMs)
	if err != nil {
		return 0, 0, err
	}
	s.broadcastChatUpdated(tenantID, connID, storageID, chatJID, "cleared")
	return clearedBeforeMs, deletedMessages, nil
}

// DeleteChatResult declares each side of a chat delete separately
// (Instinct #222): local Lite deletion vs WhatsApp-confirmed
// deletion are different facts and the response must say both.
// WhatsAppState: "confirmed" | "unconfirmed" (transient failure or
// lost response — the phone may or may not have deleted) | "failed"
// (hard error, nothing deleted anywhere). LocalState: "deleted" |
// "failed" | "not_deleted".
type DeleteChatResult struct {
	DeletedAtMs   int64
	LocalState    string
	WhatsAppState string
}

// chatDeleteMarkerKey records one delete operation's WhatsApp outcome
// (Instinct #229): value "<state>:<opID>:<expiryMs>", state confirmed
// or unconfirmed, bound to this operation and expiring after
// chatDeleteMarkerTTL. A retry inside the window finishes locally /
// re-declares unconfirmed WITHOUT a blind WhatsApp re-delete; an
// expired marker is stale — it never counts as confirmation for a
// new delete, which syncs fresh and declares its own outcome.
// Retained 24h (aligned with idempotency results) so a lost
// response can be retried with the same opID and re-declared
// instead of blindly re-deleting (Instinct #236).
const chatDeleteMarkerTTL = 24 * time.Hour

func chatDeleteMarkerKey(connectionID, deviceID, chatJID string) string {
	return "chat_delete_wa_confirmed:" + connectionID + ":" + deviceID + ":" + chatJID
}

// Marker value: "<state>:<opID>:<expiryMs>[:<deletedAtMs>]" — the
// optional 4th field is appended after local deletion lands, so a
// same-key replay can return the exact stored result (Instinct
// 71016) without guessing from tombstone timing.
func parseChatDeleteMarker(value string, nowMs int64) (state, opID string, valid bool) {
	parts := strings.Split(value, ":")
	if (len(parts) != 3 && len(parts) != 4) || (parts[0] != "confirmed" && parts[0] != "unconfirmed" && parts[0] != "inflight") || parts[1] == "" {
		return "", "", false
	}
	expiry, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || expiry <= nowMs {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func chatDeleteMarkerDeletedMs(value string) int64 {
	parts := strings.Split(value, ":")
	if len(parts) != 4 {
		return 0
	}
	deletedMs, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil {
		return 0
	}
	return deletedMs
}

// ErrChatDeleteInProgress: another delete operation for this chat
// holds the atomic claim; this request deleted nothing anywhere.
var ErrChatDeleteInProgress = errors.New("chat delete already in progress")

// DeleteChat deletes a chat on WhatsApp (upstream v10.5 app-state
// delete) and Lite-side with tombstone. Per-side state is always
// declared in the result, including on error: transient WhatsApp
// failure deletes locally with whatsapp_state=unconfirmed; WhatsApp
// success + local failure returns whatsapp_state=confirmed,
// local_state=failed and a marker so retry is local-only. Schedules
// targeting the chat are NOT cancelled (Lite ruling, PR12).
func (s *LifecycleService) DeleteChat(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID, opID string) (DeleteChatResult, error) {
	res := DeleteChatResult{LocalState: "not_deleted", WhatsAppState: "failed"}
	tenantID, err := s.tenantForLifecycle(ctx)
	if err != nil {
		return res, err
	}
	deviceID = strings.TrimSpace(deviceID)
	chatJID = normalizeWhatsAppJID(strings.TrimSpace(chatJID))
	if deviceID == "" || chatJID == "" {
		return res, &ValidationError{Msg: "device id and chat id are required"}
	}
	opID = strings.TrimSpace(opID)
	if opID == "" {
		// No client operation identity: every call is a NEW
		// operation and never inherits a previous marker.
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return res, err
		}
		opID = hex.EncodeToString(b[:])
	}
	if len(opID) > 64 || strings.ContainsAny(opID, ": \t\r\n") {
		return res, &ValidationError{Msg: "invalid operation id"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return res, err
	}
	connID, storageID := target.ConnectionID, target.StorageID
	if err := assertDeviceGrant(user, connID, storageID); err != nil {
		return res, err
	}
	markerKey := chatDeleteMarkerKey(connID, storageID, chatJID)
	// Atomic claim BEFORE any WhatsApp delete (Instinct #233):
	// exactly one operation syncs; a same-opID retry inside the
	// window finishes locally / re-declares without re-deleting;
	// a different opID never inherits the old state.
	claimed := false
	// sameOpFinalizedMs: when this operation's marker was finalized
	// (expiry - TTL) on a same-opID retry. A tombstone stamped at or
	// after it proves this operation already deleted locally, so the
	// replay returns the stored result untouched (Instinct 71016).
	var sameOpFinalizedMs int64
	var sameOpDeletedMs int64
	var claimedFinalMarker string
	var sameOpMarker string
	for attempt := 0; attempt < 3 && !claimed && res.WhatsAppState == "failed"; attempt++ {
		nowMs0 := time.Now().UTC().UnixMilli()
		inflight := fmt.Sprintf("inflight:%s:%d", opID, nowMs0+(2*time.Minute).Milliseconds())
		ok, err := s.st.ClaimSetting(ctx, tenantID, markerKey, inflight)
		if err != nil {
			return res, err // fail closed: no claim, no delete
		}
		if ok {
			claimed = true
			synced, err := chatStatePort(target, s.chats, s.deviceCtx).SyncChatDelete(ctx, chatJID)
			if err != nil {
				_, _ = s.st.DeleteSettingCAS(ctx, tenantID, markerKey, inflight)
				return res, err
			}
			if synced {
				res.WhatsAppState = "confirmed"
			} else {
				res.WhatsAppState = "unconfirmed"
			}
			final := fmt.Sprintf("%s:%s:%d", res.WhatsAppState, opID,
				time.Now().UTC().UnixMilli()+chatDeleteMarkerTTL.Milliseconds())
			claimedFinalMarker = final
			saved, err := s.st.ReplaceSettingCAS(ctx, tenantID, markerKey, inflight, final)
			if err != nil || !saved {
				// Marker-save failure is NOT ignored: WhatsApp
				// outcome is declared, local delete does not
				// proceed on an unrecorded operation.
				res.LocalState = "not_deleted"
				if err == nil {
					err = errors.New("chat delete marker was replaced concurrently")
				}
				return res, err
			}
			break
		}
		value, exists, err := s.st.GetSetting(ctx, tenantID, markerKey)
		if err != nil {
			return res, err
		}
		if !exists {
			continue // holder finished between claim and read
		}
		state, markerOp, valid := parseChatDeleteMarker(value, nowMs0)
		if !valid {
			// Expired marker: reconcile before allowing any fresh
			// WhatsApp delete. If the chat is tombstoned and no
			// inbound arrived after the tombstone, the previous
			// delete already completed locally — declare that
			// (WhatsApp state unconfirmed after expiry) with NO
			// gateway call, and refresh the marker. New inbound
			// after the tombstone means the chat is active again:
			// fresh sync is legitimate.
			if expState, _, wellFormed := parseChatDeleteMarker(value, 0); wellFormed && expState == "inflight" {
				// Crash-before-save: WhatsApp delete may have
				// succeeded before the marker finalize. Never
				// re-delete blindly: declare unconfirmed, finish
				// locally below, refresh marker as unconfirmed.
				fresh := fmt.Sprintf("unconfirmed:%s:%d", opID,
					nowMs0+chatDeleteMarkerTTL.Milliseconds())
				saved, rerr := s.st.ReplaceSettingCAS(ctx, tenantID, markerKey, value, fresh)
				if rerr != nil {
					return res, rerr
				}
				if !saved {
					continue
				}
				res.WhatsAppState = "unconfirmed"
				break
			}
			if expState, _, wellFormed := parseChatDeleteMarker(value, 0); wellFormed && expState != "inflight" {
				if tomb, terr := s.st.GetDeletedChat(ctx, tenantID, connID, storageID, chatJID); terr == nil {
					lastInbound, lerr := s.st.LastInboundMessageMs(ctx, tenantID, connID, storageID, chatJID)
					if lerr != nil {
						return res, lerr
					}
					if lastInbound <= tomb.DeletedAtMs {
						res.WhatsAppState = "unconfirmed"
						res.LocalState = "deleted"
						res.DeletedAtMs = tomb.DeletedAtMs
						fresh := fmt.Sprintf("unconfirmed:%s:%d", opID,
							nowMs0+chatDeleteMarkerTTL.Milliseconds())
						if _, err := s.st.ReplaceSettingCAS(ctx, tenantID, markerKey, value, fresh); err != nil {
							return res, err
						}
						return res, nil
					}
				}
			}
			// Stale/legacy marker: remove only that exact value.
			_, _ = s.st.DeleteSettingCAS(ctx, tenantID, markerKey, value)
			continue
		}
		if markerOp == opID {
			if state == "inflight" {
				res.WhatsAppState = "unconfirmed"
				return res, ErrChatDeleteInProgress
			}
			res.WhatsAppState = state // same operation retry
			sameOpMarker = value
			sameOpDeletedMs = chatDeleteMarkerDeletedMs(value)
			if parts := strings.Split(value, ":"); len(parts) >= 3 {
				if expiry, perr := strconv.ParseInt(parts[2], 10, 64); perr == nil {
					sameOpFinalizedMs = expiry - chatDeleteMarkerTTL.Milliseconds()
				}
			}
			break
		}
		if state == "inflight" {
			res.WhatsAppState = "unconfirmed"
			return res, ErrChatDeleteInProgress
		}
		// Different operation, previous one finished: take over
		// atomically and sync fresh — never inherit its state.
		if _, err := s.st.DeleteSettingCAS(ctx, tenantID, markerKey, value); err != nil {
			return res, err
		}
	}
	if !claimed && res.WhatsAppState == "failed" {
		res.WhatsAppState = "unconfirmed"
		return res, ErrChatDeleteInProgress
	}
	if !claimed {
		// Local-delete replay: return the stored result without
		// re-running local deletion (which would restamp the
		// tombstone and wipe local state that arrived after the
		// original operation — Instinct 71016). Same-operation
		// proof: tombstone stamped at/after this operation's
		// marker finalize. An older tombstone means this
		// operation's local delete never landed (e.g. it failed
		// after WhatsApp confirmed) — fall through and finish it.
		// Crash-reconcile path (no same-op finalize): keep the
		// nothing-arrived-since rule.
		if sameOpDeletedMs > 0 {
			res.LocalState = "deleted"
			res.DeletedAtMs = sameOpDeletedMs
			return res, nil
		}
		if tomb, terr := s.st.GetDeletedChat(ctx, tenantID, connID, storageID, chatJID); terr == nil {
			if sameOpFinalizedMs > 0 && tomb.DeletedAtMs >= sameOpFinalizedMs {
				res.LocalState = "deleted"
				res.DeletedAtMs = tomb.DeletedAtMs
				return res, nil
			}
			if sameOpFinalizedMs == 0 {
				lastInbound, lerr := s.st.LastInboundMessageMs(ctx, tenantID, connID, storageID, chatJID)
				if lerr != nil {
					return res, lerr
				}
				if lastInbound <= tomb.DeletedAtMs {
					res.LocalState = "deleted"
					res.DeletedAtMs = tomb.DeletedAtMs
					return res, nil
				}
			}
		}
	}
	nowMs := time.Now().UTC().UnixMilli()
	var byID *int64
	byName := ""
	if user != nil && user.User != nil {
		byID = &user.User.ID
		byName = user.User.DisplayName
		if byName == "" {
			byName = user.User.Username
		}
	}
	deletedMs, err := s.st.DeleteChatData(ctx, tenantID, connID, storageID, chatJID, byID, byName, nowMs)
	if err != nil {
		res.LocalState = "failed"
		return res, err
	}
	res.DeletedAtMs = deletedMs
	res.LocalState = "deleted"
	if !claimed && sameOpMarker != "" && sameOpDeletedMs == 0 {
		_, _ = s.st.ReplaceSettingCAS(ctx, tenantID, markerKey,
			sameOpMarker, fmt.Sprintf("%s:%d", sameOpMarker, deletedMs))
	}
	if claimed && claimedFinalMarker != "" {
		// Record the exact local result in the marker so a
		// same-key replay returns it verbatim. Best effort: on
		// failure the tombstone-timing fallback still applies.
		_, _ = s.st.ReplaceSettingCAS(ctx, tenantID, markerKey,
			claimedFinalMarker, fmt.Sprintf("%s:%d", claimedFinalMarker, deletedMs))
	}
	// Marker RETAINED until expiry (confirmed too): if this
	// response is lost, the same-opID retry re-declares the
	// outcome instead of blindly re-deleting on WhatsApp.
	s.broadcastChatUpdated(tenantID, connID, storageID, chatJID, "deleted")
	return res, nil
}

// broadcastChatUpdated broadcasts CHAT_UPDATED (Lite
// inbox-chats.ts).
func (s *LifecycleService) broadcastChatUpdated(tenantID, connectionID, deviceID, chatJID, action string) {
	if s.hub == nil {
		return
	}
	s.broadcast(tenantID, ws.WsEvent{
		Code: "CHAT_UPDATED", Message: action,
		DeviceID: deviceID, ConnectionID: connectionID,
		Result: map[string]any{"chat_jid": chatJID},
	})
}
