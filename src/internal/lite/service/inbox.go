// InboxService is the unified inbox (read) for the Lite UI (PR5).
//
// It merges the tenant's devices — the embedded manager plus every
// enabled remote gateway — into one chat list, and reads messages and
// media through the same device scope the DeviceService enforces:
// every query is filtered by tenant AND device, a cross-tenant chat
// read is 404, and a cross-device leak is invisible. Device-scoped
// reads go through IChatStorageRepository (embedded) or the remote
// gateway's device-scoped endpoints (remote); the global lookups
// (GetChat/GetMessageByID) are never used for user-facing flows.
//
// Per-user rows (read states, preferences, chat lists) live in the
// Lite DB (migration 004). Lifecycle assignments are read here for
// two things: snippet redaction (owner decision 2026-12-12:
// «اخفي المقتطف عن غير المسندة ليه» — last_message_text is served
// only when the messages endpoint would serve content to the caller,
// contentAccessDecision) and the lifecycle tabs/filters + tab_counts
// (S1: pending/me/open/closed and the assigned_to filter over the
// merged embedded+remote list, Lite unified-chats-tabs semantics).
package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	domainChat "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chat"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/mediastore"
	"golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

// EmbeddedMediaFetcher resolves one message's downloadable media on
// the embedded device: (mimeType, filePath, size, err). The filePath
// is the file the message usecase download wrote (under the media
// dir); the service reads it from disk.
type EmbeddedMediaFetcher func(ctx context.Context, deviceID, chatJID, messageID string) (string, string, int64, error)

// EmbeddedAvatarFetcher fetches one JID's avatar on the embedded
// device: (contentType, bytes, err). Any error means "no avatar".
type EmbeddedAvatarFetcher func(ctx context.Context, deviceID, jid string) (string, []byte, error)

// InboxService is the unified inbox (read) service.
type InboxService struct {
	st          *store.Store
	tenants     *TenantService
	devices     *DeviceService
	gateways    *GatewayService
	chatRepo    domainChatStorage.IChatStorageRepository
	mediaFetch  EmbeddedMediaFetcher
	avatarFetch EmbeddedAvatarFetcher

	thumbMu    sync.Mutex
	thumbCache map[string]*thumbEntry
	thumbBytes int64
	thumbSeq   uint64
}

func NewInboxService(st *store.Store, tenants *TenantService, devices *DeviceService, gateways *GatewayService, chatRepo domainChatStorage.IChatStorageRepository, mediaFetcher EmbeddedMediaFetcher, avatarFetcher EmbeddedAvatarFetcher) *InboxService {
	return &InboxService{
		st: st, tenants: tenants, devices: devices, gateways: gateways,
		chatRepo: chatRepo, mediaFetch: mediaFetcher, avatarFetch: avatarFetcher,
		thumbCache: map[string]*thumbEntry{},
	}
}

// --- Query + result types ---

// ChatListQuery is the unified chat-list query (Lite's
// parseUnifiedChatsQuery: default limit 100, max 100).
type ChatListQuery struct {
	Limit      int
	Offset     int
	Search     string
	Tab        string // all | pending | me | open | closed ("" = all)
	AssignedTo string // all | me | unassigned | <user id> ("" = all)
	ListID     int64
	HasMedia   bool // has_media=true: only chats containing media
	// UnreadOnly/FavouritesOnly are the toolbar chips (chats-list
	// audit P1-6): server-side like the tabs, so results and total
	// cover every chat, not just the loaded pages the old client
	// filter saw. They intersect tab/assigned/list for data+total;
	// tab_counts stay scoped by search/has_media only (the same
	// rule list_id/assigned_to already had).
	UnreadOnly     bool // unread_only=true: unread_count > 0 after enrichment (incl. the GOWA-store fallback)
	FavouritesOnly bool // favourites_only=true: the caller's is_favourite pref
	// Archived is the archived scope (chats-list audit P2-7):
	// "exclude" = plain inbox, "only" = archived folder,
	// ""/"include" = every chat (legacy callers: forward picker,
	// nav badge; the UI also sends include under search/chips so
	// an archived match surfaces with its row marker). Decision:
	// exclude server-side rather than show archived in the plain
	// inbox — archiving keeps the inbox clear, and total/tab
	// counts then match the visible rows.
	Archived string
}

// UnifiedChat is one chat in the unified list.
type UnifiedChat struct {
	DeviceID string `json:"device_id"`
	// PR26 (D27): account identity per chat — the Lite UI names the
	// account in the row + conversation header when more than one
	// number is in the inbox.
	DeviceDisplayName string `json:"device_display_name"`
	DeviceState       string `json:"device_state"`
	ConnectionID      string `json:"connection_id"`
	ConnectionName    string `json:"connection_name,omitempty"`
	JID               string `json:"jid"`
	Name              string `json:"name"`
	LastMessageTime   string `json:"last_message_time,omitempty"`
	LastMessageText   string `json:"last_message_text,omitempty"`
	LastMessageType   string `json:"last_message_type,omitempty"`
	// LastMessageRevoked: the snippet message was deleted for
	// everyone; LastMessageText is its retained content (served
	// only when snippetVisible allows, like any snippet) and the
	// UI marks it deleted in red. The flag/at are metadata (type/
	// time class), served even when the text is redacted.
	LastMessageRevoked   bool   `json:"last_message_revoked,omitempty"`
	LastMessageRevokedAt string `json:"last_message_revoked_at,omitempty"`
	Archived             bool   `json:"archived"`
	// S5: pin/block state from chat_device_states (Lite UnifiedChat
	// is_pinned/pinned_at_ms/is_blocked) — the UI's pin badge,
	// blocked badge and pin/unpin menu state. Pinned-first ordering
	// is this service's sort (below), not a UI re-sort.
	IsPinned     bool    `json:"is_pinned"`
	PinnedAtMs   int64   `json:"pinned_at_ms"`
	IsBlocked    bool    `json:"is_blocked"`
	UnreadCount  int     `json:"unread_count"`
	IsFavourite  bool    `json:"is_favourite"`
	IsMuted      bool    `json:"is_muted"`
	MutedUntilMs int64   `json:"muted_until_ms"`
	ListIDs      []int64 `json:"list_ids"`
	// Lifecycle is the chat's assignment summary (Lite
	// ChatAssignmentSummary); omitted when the chat has no
	// assignment row — the UI reads that as pending
	// (chat.lifecycle?.status ?? 'pending').
	Lifecycle *ChatAssignmentSummary `json:"lifecycle,omitempty"`
}

// ChatAssignmentSummary mirrors Lite's ChatAssignmentSummary
// (src/api/contracts/chats.ts) exactly: the row lifecycle badge
// reads status + assigned/closed-by names from it.
type ChatAssignmentSummary struct {
	Status           string     `json:"status"`
	AssignedUserID   *int64     `json:"assigned_user_id"`
	AssignedUserName *string    `json:"assigned_user_name"`
	ClosedByID       *int64     `json:"closed_by_id"`
	ClosedByName     *string    `json:"closed_by_name"`
	ClosedAt         *time.Time `json:"closed_at"`
	CloseReason      string     `json:"close_reason"`
}

// lifecycleSummary projects a loaded assignment row onto the list
// contract; nil (no row) stays nil so the field is omitted and the
// UI's pending default applies. Zero extra queries: assignments are
// already batched in chatEnrichment for tabs/redaction.
func lifecycleSummary(a *store.ChatAssignment) *ChatAssignmentSummary {
	if a == nil {
		return nil
	}
	// Normalize to the tab predicates' reading (PR #92 review P2):
	// open-but-unassigned is pending, assignee fields show only on
	// open rows, closed fields only on closed rows — stale fields
	// from an earlier state never reach the row.
	status := a.Status
	if status == "open" && a.AssignedUserID == nil {
		status = "pending"
	}
	sum := &ChatAssignmentSummary{Status: status}
	if status == "open" {
		sum.AssignedUserID, sum.AssignedUserName = a.AssignedUserID, a.AssignedUserName
	}
	if status == "closed" {
		sum.ClosedByID, sum.ClosedByName = a.ClosedByID, a.ClosedByName
		sum.ClosedAt, sum.CloseReason = a.ClosedAt, a.CloseReason
	}
	return sum
}

// ChatsPagination is the page window of the unified chat list
// (Lite UnifiedChatsPagination).
type ChatsPagination struct {
	Limit      int  `json:"limit"`
	Offset     int  `json:"offset"`
	Total      int  `json:"total"`
	HasMore    bool `json:"has_more"`
	NextOffset int  `json:"next_offset"`
}

// UnifiedChatsResult is the unified list page.
type UnifiedChatsResult struct {
	Data  []UnifiedChat `json:"data"`
	Total int           `json:"total"`
	// TotalUnread is the nav-badge sum (Lite chats.ts total_unread,
	// read by use-paginated-chats/app-shell from the default
	// unfiltered query): unread summed over every collected chat
	// matching the query, before pagination — never just the page,
	// or the badge would shrink to the first page's unread and the
	// UI's read-decrement would drive it negative-clamped wrong.
	// The per-device collection cap (fetchLimit) bounds it like the
	// list itself; tab/search/list filters scope it to that query.
	TotalUnread int `json:"total_unread"`
	// ArchivedCount is the archived-folder badge: effectively
	// archived DMs matching search/has_media + tab/assigned/list/
	// favourites, counted during the walk over every DM (never
	// just the loaded pages). unread_only is not applied (unread
	// is known only after enrichment; the folder entry is hidden
	// under that chip anyway).
	ArchivedCount    int               `json:"archived_count"`
	Pagination       ChatsPagination   `json:"pagination"`
	TabCounts        map[string]int    `json:"tab_counts,omitempty"`
	MutedKeys        []string          `json:"muted_keys,omitempty"`
	Accounts         []AccountSummary  `json:"accounts"`
	DeviceErrors     []ConnectionError `json:"device_errors"`
	ConnectionErrors []ConnectionError `json:"connection_errors,omitempty"`
	// The embedded server is always an enabled connection in the
	// single binary, so this stays false; the field keeps the Lite
	// contract (its no-enabled-connections empty state).
	NoEnabledConnections bool `json:"no_enabled_connections"`
	PartialResults       bool `json:"partial_results"`
}

// ReactionInfo is one emoji reaction on a message (Lite
// ReactionInfo, src/api/contracts/chats.ts).
type ReactionInfo struct {
	Emoji             string `json:"emoji"`
	SenderJID         string `json:"sender_jid"`
	SenderDisplayName string `json:"sender_display_name,omitempty"`
	IsFromMe          bool   `json:"is_from_me"`
	Timestamp         string `json:"timestamp"`
}

// UnifiedMessage is one message in a chat (Lite MessageInfo).
// SenderDisplayName / Reactions / IsRevoked / IsEdited (S5) come
// from the live row where it carries them (gateway MessageInfo,
// embedded reactions table) and from the cached_messages overlay
// where it does not (Lite syncAndMergeChatMessages).
type UnifiedMessage struct {
	ID                string `json:"id"`
	ChatJID           string `json:"chat_jid"`
	DeviceID          string `json:"device_id,omitempty"`
	SenderJID         string `json:"sender_jid"`
	SenderDisplayName string `json:"sender_display_name,omitempty"`
	// AgentDisplayName is the internal agent label (owner order
	// 2026-12-21): present only in internal mode on a manual
	// outgoing message with a recorded sender. In customer mode
	// the name is already inside Content; in off mode it is
	// withheld. The identity is recorded regardless of mode.
	AgentDisplayName string         `json:"agent_display_name,omitempty"`
	Content          string         `json:"content"`
	Timestamp        string         `json:"timestamp"`
	IsFromMe         bool           `json:"is_from_me"`
	MediaType        string         `json:"media_type"`
	Reactions        []ReactionInfo `json:"reactions"`
	Filename         string         `json:"filename"`
	URL              string         `json:"url"`
	FileLength       uint64         `json:"file_length"`
	IsRevoked        bool           `json:"is_revoked,omitempty"`
	RevokedAt        string         `json:"revoked_at,omitempty"`
	RevokedBy        string         `json:"revoked_by,omitempty"`
	IsEdited         bool           `json:"is_edited,omitempty"`
	EditedAt         string         `json:"edited_at,omitempty"`
}

// Pagination is the page window of a message list.
type Pagination struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
	Total  int `json:"total"`
}

// ChatMessagesResult is one chat's message page. ContentRedacted is
// Lite inbox-message-fetch.ts:92: a caller without chat-content
// access gets an empty page with the redaction reason, never the
// messages.
type ChatMessagesResult struct {
	Data            []UnifiedMessage `json:"data"`
	Pagination      Pagination       `json:"pagination"`
	ContentRedacted bool             `json:"content_redacted,omitempty"`
	RedactionReason string           `json:"redaction_reason,omitempty"`
}

// DownloadedMedia is the result of a media download: the file the
// /file route streams, plus the proxy URL the UI uses to fetch it.
// The URL is unsigned on purpose: the /file route is behind
// RequireAuth and re-validates device access per request.
type DownloadedMedia struct {
	MessageID   string `json:"message_id"`
	MediaType   string `json:"media_type"`
	ContentType string `json:"content_type"`
	FilePath    string `json:"file_path"`
	FileSize    int64  `json:"file_size"`
	ProxyURL    string `json:"proxy_url"`
}

// ImageThumbnail is a resized image for the thumbnail route.
type ImageThumbnail struct {
	ContentType string
	Width       int
	Height      int
	Data        []byte
}

// chatEnrichment is the batched Lite-table enrichment for one device's
// chats (preferences + read states + list memberships), fetched once
// per device per list call so one chat never costs a query.
type chatEnrichment struct {
	prefs       map[string]store.ChatPreferences
	reads       map[string]store.ChatReadState
	lists       map[string][]int64
	assignments map[string]*store.ChatAssignment
	states      map[string]store.ChatDeviceState
}

// listedChat is one merged-list chat with its lifecycle assignment
// (nil = no row = pending), carried through sorting/filtering so tab
// predicates and tab_counts read the same rows snippet redaction did.
type listedChat struct {
	chat       UnifiedChat
	assignment *store.ChatAssignment
	// sortTime is chat.LastMessageTime parsed for ordering (zero
	// when unparseable); filled just before the merged sort.
	sortTime time.Time
}

// parseChatTime parses a chat's last_message_time for ordering.
// Embedded rows are RFC3339 UTC; a remote gateway renders RFC3339
// in its own local offset, and older gateways may send a naive
// "2006-01-02 15:04:05" (read as UTC — only its order against
// other rows matters). Anything else is the zero time: sorts last.
func parseChatTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t
	}
	if t, err := time.Parse("2006-01-02 15:04:05", raw); err == nil {
		return t
	}
	return time.Time{}
}

// chatSearch is the list search predicate (chats-list audit P1-6):
// the placeholder promises "search by name or number", but the old
// path passed q.Search to GOWA's name-LIKE (embedded) / the gateway
// (remote), so a number-only match never reached Lite. Matching now
// happens in the Lite scan itself — no GOWA SQL touch (D30): a
// phone-like query (digits and +()-. spacing only, Arabic-Indic
// digits normalized) matches the phone digits of a personal JID
// (@s.whatsapp.net/@c.us) by substring, with a leading 00 or trunk
// 0 stripped as a second variant; an @lid JID is a linked identity,
// never a phone, so its digits never match. Any other query is the
// old name substring, case-insensitive. Message-text search stays
// deferred (audit §7). A phone-like query under 3 digits matches
// only a name containing it (with a letter, so a digit pushname or
// a stored LID-as-name cannot leak in as a number match).
type chatSearch struct {
	lower     string // normalized query, lowercased
	digits    string // query digits ("" unless phone-like)
	phoneLike bool
}

func newChatSearch(raw string) chatSearch {
	q := strings.TrimSpace(strings.Map(arabicDigitToASCII, raw))
	s := chatSearch{lower: strings.ToLower(q)}
	if q != "" && strings.IndexFunc(q, func(r rune) bool {
		return !(r >= '0' && r <= '9') && !strings.ContainsRune("+().- ", r)
	}) == -1 {
		s.phoneLike = true
		s.digits = digitsOf(q)
	}
	return s
}

func (s chatSearch) matches(name, jid string) bool {
	if s.lower == "" {
		return true
	}
	if s.phoneLike && len(s.digits) >= 3 {
		if phone := phoneDigitsFromJID(jid); phone != "" {
			for _, variant := range []string{s.digits,
				strings.TrimPrefix(s.digits, "00"),
				strings.TrimLeft(s.digits, "0")} {
				if len(variant) >= 3 && strings.Contains(phone, variant) {
					return true
				}
			}
		}
	}
	// Name substring (the pre-P1-6 behaviour). For a phone-like
	// query the name must carry a letter: a pure-digit name is a
	// pushname/LID leak, not a name match (see chatSearch).
	if s.phoneLike && strings.IndexFunc(name, unicode.IsLetter) == -1 {
		return false
	}
	return strings.Contains(
		strings.ToLower(strings.Map(arabicDigitToASCII, name)), s.lower)
}

// phoneDigitsFromJID returns the phone digits of a personal JID
// (@s.whatsapp.net/@c.us, device suffix stripped), or "" for any
// other JID — @lid above all: a linked identity is not a number.
func phoneDigitsFromJID(jid string) string {
	jid = strings.ToLower(strings.TrimSpace(jid))
	for _, suffix := range []string{"@s.whatsapp.net", "@c.us"} {
		if strings.HasSuffix(jid, suffix) {
			local := strings.TrimSuffix(jid, suffix)
			if i := strings.IndexByte(local, ':'); i >= 0 {
				local = local[:i]
			}
			if local != "" && digitsOf(local) == local {
				return local
			}
			return ""
		}
	}
	return ""
}

func clampChatLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 100 {
		return 100
	}
	return limit
}

// maxListOffset caps pagination depth (F-16). ListChats collection
// is capped per device at max(1000, limit+offset), so an unbounded
// offset (e.g. 10^9) defeated the collection cap and forced
// unbounded enrichment memory; message offsets scan in SQL. 10k is
// far past any real paging depth (100 pages of chats) and bounds
// the worst case. Past it the offset clamps — the page is empty or
// the deepest page, never an error the UI cannot render. Measured
// 2026-12-14 (50k chats, one device): offset 0 ≈ 0.5s (the honest
// full-scan counts), offset 9900 ≈ 2.4s, offset 49000 ≈ 9s — deep
// paging is enrichment-bound, so the cap sits at 10k (100 pages);
// search/filters are the way to reach deeper chats.
const maxListOffset = 10000

func clampOffset(offset int) int {
	if offset < 0 {
		return 0
	}
	if offset > maxListOffset {
		return maxListOffset
	}
	return offset
}

// ListChats returns the unified chat list across the caller's devices:
// embedded chats from the chat-storage repo, remote chats from each
// enabled gateway (device-scoped by header). A down gateway
// contributes a connection error, never its chats. The caller is the
// full session user (not just an id) because snippet redaction and
// the lifecycle tabs need the supervisor/view-all half of
// contentAccessDecision — the same predicate the messages endpoint
// applies, so the list never shows text the conversation view would
// redact.
//
// Order (Instinct PR #97): pinned first (pinned_at_ms desc), then
// parsed last-message instant desc, deterministic tie-break —
// decided here before pagination, single-page and multi-page alike;
// the UI preserves this order and never re-sorts.
//
// Search + chips (chats-list audit P1-6): search matches name or
// phone digits in this scan (chatSearch — no GOWA SQL, D30);
// unread_only/favourites_only are server filters intersecting
// tab/assigned/list for data and total. tab_counts keep their
// established scope — search/has_media applied, tab/assigned/list
// not — and the chips join list/assigned on the not-applied side,
// so a tab badge never promises the chip-filtered total.
//
// Lifecycle tabs (S1, Lite unified-chats-tabs.ts semantics over the
// merged list; a chat with no assignment row is pending):
//
//	pending  no row, status pending, or open-but-unassigned
//	me       open + assigned to the caller
//	open     open + assigned (supervisor: anyone; agent: own only)
//	closed   closed (supervisor: anyone; agent: closed_by = caller)
//	all / "" every chat on the scoped devices, agents included
//	         (this product's divergence from Lite, which 403s tab=all
//	         for non-supervisors — snippet redaction is what protects
//	         content here, and the scenario harness pins it)
//
// The assigned_to filter intersects the tab: <user id> and me match
// open chats assigned to that user, unassigned matches the pending
// set, all/"" is no filter. A non-supervisor may only name themself
// by id — assigned_to=<other id> matches nothing, so the filter
// cannot bypass the open tab's own-only rule (S1 review). tab_counts
// apply the same predicates to the whole DM universe
// (search/has_media applied, tab/assigned/list not), with all = the
// true DM total across devices.
//
// Groups/newsletters/status and system chats (PSA, broadcast
// lists, bots) never enter the inbox (Lite
// isExcludedFromUnifiedChats, unified-chats-fetch.ts:131): they are
// dropped at read time, so rows already in the chat storage / a
// remote gateway heal without cleanup. A group can never hold an
// assignment (lifecycle rejects @g.us), so without this every group
// read as pending forever.
//
// The exclusion must run BEFORE the per-device fetch cap, not after
// it (Instinct on PR #80: 1001 newer groups filled the whole
// 1000-row window, the older DMs never entered the list, and
// total/tab_counts counted the phantom window). The chat-storage
// query that could exclude them in SQL is GOWA-owned and its
// ChatFilter has no JID-suffix filter (D30: no touching GOWA), so
// Lite pages through each source instead — embedded in repo-max
// pages, remote in gateway-max pages — counting every DM for
// total/tab_counts and collecting only the newest fetchLimit
// filter-matching DMs per device for enrichment. The scan is
// O(rows per device); devices under the cap pay exactly what they
// paid before (one short page ends the walk), and only a device
// past the cap pays extra pages — the case that was wrong before.
func (s *InboxService) ListChats(ctx context.Context, user *store.SessionUser, q ChatListQuery) (*UnifiedChatsResult, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	var userID int64
	var userCreated time.Time
	if user != nil && user.User != nil {
		userID = user.User.ID
		userCreated = user.User.CreatedAt
	}
	limit := clampChatLimit(q.Limit)
	offset := clampOffset(q.Offset)
	// Validate tab/assigned_to up front (Lite parseUnifiedChatsQuery
	// 400s on unknown values; silently emptying the list hid S1).
	tab := strings.ToLower(strings.TrimSpace(q.Tab))
	switch tab {
	case "", "all", "pending", "me", "open", "closed":
	default:
		return nil, &ValidationError{Msg: "invalid tab: " + q.Tab + " (allowed: all, me, open, pending, closed)"}
	}
	assigned := strings.ToLower(strings.TrimSpace(q.AssignedTo))
	var assignedID int64
	switch assigned {
	case "", "all", "me", "unassigned":
	default:
		id, err := strconv.ParseInt(assigned, 10, 64)
		if err != nil || id <= 0 {
			return nil, &ValidationError{Msg: "invalid assigned_to: " + q.AssignedTo}
		}
		assignedID = id
	}
	archivedMode := strings.ToLower(strings.TrimSpace(q.Archived))
	switch archivedMode {
	case "", "include", "exclude", "only":
	default:
		return nil, &ValidationError{Msg: "invalid archived: " + q.Archived + " (allowed: exclude, only, include)"}
	}
	// F-14: the super-admin is not a tenant supervisor; snippets
	// redact via contentAccessDecision and tabs filter as a plain
	// agent (over HTTP the gate denies it before this runs).
	supervisor := hasSupervisorView(user)
	search := newChatSearch(q.Search)

	// D27 repair + S1: tab/assignee/list filtering and tab_counts are
	// in-memory over the merged set, so walk the full DM set on every
	// list call — counts must be honest on the default all/pending
	// tabs too, not just filtered ones. Collection (enrichment) is
	// capped per device at fetchLimit matching DMs; limit+offset
	// still wins when paging deeper than the cap.
	fetchLimit := max(1000, limit+offset)
	scoped, connErrs, err := s.devices.ListScopedDevices(ctx)
	if err != nil {
		return nil, err
	}
	// Grant parity (owner chose full filtering): a restricted caller
	// walks only granted accounts, so rows, total, tab_counts,
	// search, archived_count, total_unread and accounts[] are all
	// scoped by construction — an ungranted account contributes
	// nothing, not even a count. Empty grant = unrestricted; bare
	// grant covers the device on any connection; no supervisor
	// bypass over an explicit restriction (the claim rule). A nil
	// user fails closed (assertDeviceGrant semantics): no devices.
	if user == nil {
		scoped = nil
		connErrs = nil
	} else if len(user.AllowedDevicePairs) > 0 {
		granted := scoped[:0]
		for _, dev := range scoped {
			if deviceGrantAllows(user, dev.ConnectionID, dev.StorageID) {
				granted = append(granted, dev)
			}
		}
		scoped = granted
		connErrs = s.grantScopedConnErrs(ctx, tenantID, user, connErrs)
	}

	// Enrichment is batched per device so one chat never costs a query.
	enrich := map[string]*chatEnrichment{}
	enrichKey := func(connID, deviceID string) string { return connID + "\x00" + deviceID }
	enrichFor := func(dev ScopedDevice) *chatEnrichment {
		key := enrichKey(dev.ConnectionID, dev.StorageID)
		if e, ok := enrich[key]; ok {
			return e
		}
		e := &chatEnrichment{
			prefs:       map[string]store.ChatPreferences{},
			reads:       map[string]store.ChatReadState{},
			lists:       map[string][]int64{},
			assignments: map[string]*store.ChatAssignment{},
			states:      map[string]store.ChatDeviceState{},
		}
		// Assignments drive snippet redaction and the lifecycle
		// tabs/counts. A load error degrades to the empty map —
		// every chat reads as pending, so agent snippets redact
		// (fail closed) while supervisors, who need no assignment
		// row, still see theirs.
		if rows, err := s.st.ListChatAssignments(ctx, tenantID, dev.ConnectionID, dev.StorageID); err == nil {
			e.assignments = rows
		}
		if rows, err := s.st.ListChatPreferences(ctx, tenantID, userID, dev.ConnectionID, dev.StorageID); err == nil {
			for _, r := range rows {
				e.prefs[r.ChatJID] = r
			}
		}
		if rows, err := s.st.ListChatReadStates(ctx, tenantID, userID, dev.ConnectionID, dev.StorageID); err == nil {
			for _, r := range rows {
				e.reads[r.ChatJID] = r
			}
		}
		if m, err := s.st.ListChatListMemberships(ctx, tenantID, userID, dev.ConnectionID, dev.StorageID); err == nil {
			e.lists = m
		}
		// Pin/block state (S5). A load error degrades to no states —
		// every chat reads unpinned/unblocked rather than failing
		// the whole list, like the other enrichment maps.
		if m, err := s.st.ListChatDeviceStates(ctx, tenantID, dev.ConnectionID, dev.StorageID); err == nil {
			e.states = m
		}
		enrich[key] = e
		return e
	}

	// Lifecycle predicates over one chat's assignment row (nil =
	// pending). Shared by the tab filter, the assigned_to filter and
	// tab_counts so the three can never disagree.
	isPending := func(a *store.ChatAssignment) bool {
		return a == nil || a.Status == "pending" ||
			(a.Status == "open" && a.AssignedUserID == nil)
	}
	isOpenAssignedTo := func(a *store.ChatAssignment, id int64) bool {
		return a != nil && a.Status == "open" && a.AssignedUserID != nil &&
			*a.AssignedUserID == id
	}
	isOpen := func(a *store.ChatAssignment) bool {
		if a == nil || a.Status != "open" || a.AssignedUserID == nil {
			return false
		}
		return supervisor || *a.AssignedUserID == userID
	}
	isClosed := func(a *store.ChatAssignment) bool {
		if a == nil || a.Status != "closed" {
			return false
		}
		return supervisor || (a.ClosedByID != nil && *a.ClosedByID == userID)
	}
	inTab := func(a *store.ChatAssignment) bool {
		switch tab {
		case "pending":
			return isPending(a)
		case "me":
			return isOpenAssignedTo(a, userID)
		case "open":
			return isOpen(a)
		case "closed":
			return isClosed(a)
		default: // "", "all"
			return true
		}
	}
	matchesAssigned := func(a *store.ChatAssignment) bool {
		switch assigned {
		case "me":
			return isOpenAssignedTo(a, userID)
		case "unassigned":
			return isPending(a)
		case "", "all":
			return true
		default: // <user id>
			// S1 review: a non-supervisor naming another user must
			// not enumerate that user's open chats (tab=all/""
			// would otherwise bypass open's own-only rule).
			// Empty result, not an error — and tab_counts, computed
			// over the whole universe, are unchanged.
			if !supervisor && assignedID != userID {
				return false
			}
			return isOpenAssignedTo(a, assignedID)
		}
	}

	// tab_counts/dmTotal/matchingTotal are counted during the
	// per-device walk below, over every DM in the source (before
	// tab/assigned/list filtering for tab_counts; matchingTotal
	// after it) — never over just the collected window, so counts
	// stay exact however many excluded rows or DMs sit past the
	// collection cap. tab_counts.all is set from dmTotal below.
	tabCounts := map[string]int{"all": 0, "pending": 0, "me": 0, "open": 0, "closed": 0}
	dmTotal := 0
	matchingTotal := 0
	archivedCount := 0
	// considerDM counts one DM (already known not excluded) and
	// reports whether the caller should collect it for enrichment:
	// it must match tab/assigned/list and fit the per-device
	// collection cap (collected is that device's running count).
	// archived is the effective state (Lite override wins over the
	// source row — see effectiveArchived).
	considerDM := func(collected *int, jid string, e *chatEnrichment, archived bool) bool {
		a := e.assignments[jid]
		matches := inTab(a) && matchesAssigned(a)
		if matches && q.ListID != 0 {
			found := false
			for _, id := range e.lists[jid] {
				if id == q.ListID {
					found = true
					break
				}
			}
			matches = found
		}
		// Favourite is known before the scan (the caller's prefs
		// are batched per device), so the chip filters here, ahead
		// of the collection cap, and total stays exact.
		if matches && q.FavouritesOnly && !e.prefs[jid].IsFavourite {
			matches = false
		}
		if archived && matches {
			archivedCount++
		}
		// Archived scope (P2-7): out-of-scope rows leave data,
		// total and tab_counts together, so the badges never
		// promise rows the inbox/folder cannot show.
		if (archivedMode == "exclude" && archived) ||
			(archivedMode == "only" && !archived) {
			return false
		}
		dmTotal++
		if isPending(a) {
			tabCounts["pending"]++
		}
		if isOpenAssignedTo(a, userID) {
			tabCounts["me"]++
		}
		if isOpen(a) {
			tabCounts["open"]++
		}
		if isClosed(a) {
			tabCounts["closed"]++
		}
		if !matches {
			return false
		}
		matchingTotal++
		// Unread is only known after enrichment (cache counts +
		// the embedded GOWA-store fallback), so unread_only
		// collects every otherwise-matching DM past the cap and
		// drops the read ones after enrichment (matchingTotal is
		// corrected by the drop count below). The cost is bounded
		// by the matching set and paid only with the chip on —
		// the same enrichment the capped list already runs.
		// Pinned chats are likewise exempt from the cap (pin state
		// is batched before the scan): pinned-first is global, so
		// a pinned chat older than the collected window must still
		// lead the first page instead of surfacing only when the
		// walk reaches it (Instinct PR #97).
		if !q.UnreadOnly && *collected >= fetchLimit && !e.states[jid].IsPinned {
			return false
		}
		*collected++
		return true
	}

	var chats []listedChat
	unreadDropped := 0 // matching DMs enrichment proved read (unread_only)
	for _, dev := range scoped {
		e := enrichFor(dev)
		// Snippet visibility per chat on this device: the messages
		// endpoint's own predicate over the batched assignments
		// (missing row = pending = redacted for a plain agent).
		snippetVisible := func(chatJID string) bool {
			allowed, _ := contentAccessDecision(user, isSuper, tenantID, chatJID, e.assignments[chatJID])
			return allowed
		}
		if dev.Embedded {
			// Page through the repo (1000 = its per-query max)
			// until exhaustion: excluded rows are skipped before
			// the collection cap, so however many groups sit
			// ahead of the DMs they cannot starve the list.
			collected := 0
			var rows []*domainChatStorage.Chat
			for pageOffset := 0; ; {
				// No SearchName: GOWA's name-LIKE cannot match a
				// phone number and its SQL is GOWA-owned (D30), so
				// search matches in this scan (chatSearch). The
				// walk already visits every row for tab_counts.
				page, err := s.chatRepo.GetChats(&domainChatStorage.ChatFilter{
					DeviceID: dev.StorageID, Limit: 1000, Offset: pageOffset,
					HasMedia: q.HasMedia,
				})
				if err != nil {
					return nil, err
				}
				for _, row := range page {
					if isExcludedFromUnifiedChats(row.JID) || !search.matches(row.Name, row.JID) {
						continue
					}
					if considerDM(&collected, row.JID, e, effectiveArchived(e, row.JID, row.Archived)) {
						rows = append(rows, row)
					}
				}
				pageOffset += len(page)
				if len(page) < 1000 {
					break
				}
			}
			unread, previews := s.cachedEnrichment(ctx, tenantID, userID, dev, chatJIDs(rows))
			// Snippet/unread fallback (chats-list audit P0-2): a chat
			// whose history lives only in the GOWA store (first
			// link/import, relay downtime) has no cached preview and
			// read as blank + 0 unread however many messages it
			// holds. Fill preview + unread from the read-only
			// chatRepo for exactly those rows; the snippet still
			// passes snippetVisible in enrichEmbeddedChat, and a
			// manual-unread cache count is never lowered. Remote
			// chats keep the cache path (their store is the
			// gateway's, reached only via its message endpoints).
			for _, row := range rows {
				key := store.CachedChatKey(store.CachedChatRef{ConnectionID: dev.ConnectionID, DeviceID: dev.StorageID, ChatJID: row.JID})
				if _, ok := previews[key]; ok {
					continue
				}
				// Unread boundary mirrors GetUnreadCounts: after
				// the user's last read of this chat, else from
				// user creation (imported history older than the
				// account is not unread; a missing user counts
				// all, as the cache path does). A manual-unread
				// row carries last_read_at = epoch, so it falls
				// through to user creation.
				boundary := userCreated
				if rs, ok := e.reads[row.JID]; ok && rs.LastReadAt.Unix() > 0 {
					boundary = rs.LastReadAt
				}
				if p, n, found := s.embeddedStoreFallback(dev, row.JID, boundary); found || n > unread[key] {
					if found {
						previews[key] = p
					}
					if n > unread[key] {
						unread[key] = n
					}
				}
			}
			for _, row := range rows {
				c := s.enrichEmbeddedChat(ctx, dev, row, e, unread, previews, snippetVisible)
				if q.UnreadOnly && c.UnreadCount == 0 {
					unreadDropped++
					continue
				}
				chats = append(chats, listedChat{chat: c, assignment: e.assignments[row.JID]})
			}
			continue
		}
		if dev.Client == nil {
			continue
		}
		// A gateway that dies mid-walk contributes a connection
		// error, never partial chats or counts: snapshot the
		// counters considerDM is about to move and roll back on
		// error.
		savedCounts := make(map[string]int, len(tabCounts))
		for k, v := range tabCounts {
			savedCounts[k] = v
		}
		savedDMTotal, savedMatchingTotal, savedArchivedCount := dmTotal, matchingTotal, archivedCount
		collected := 0
		infos, err := fetchRemoteChats(ctx, dev, q, func(info domainChat.ChatInfo) bool {
			if isExcludedFromUnifiedChats(info.JID) || !search.matches(info.Name, info.JID) {
				return false
			}
			return considerDM(&collected, info.JID, e, effectiveArchived(e, info.JID, info.Archived))
		})
		if err != nil {
			tabCounts, dmTotal, matchingTotal, archivedCount = savedCounts, savedDMTotal, savedMatchingTotal, savedArchivedCount
			connErrs = append(connErrs, ConnectionError{ConnectionID: dev.ConnectionID, ConnectionName: dev.ConnectionName, Message: err.Error()})
			continue
		}
		unread, previews := s.cachedEnrichment(ctx, tenantID, userID, dev, remoteChatJIDs(infos))
		for _, info := range infos {
			c := s.enrichRemoteChat(dev, info, e, unread, previews, snippetVisible)
			if q.UnreadOnly && c.UnreadCount == 0 {
				unreadDropped++
				continue
			}
			chats = append(chats, listedChat{chat: c, assignment: e.assignments[info.JID]})
		}
	}

	// Pinned first (most-recently-pinned first among pinned), then
	// newest first across devices, with a unique tie-break after
	// the timestamp (connection, device, JID — together unique per
	// chat): equal-time chats must page in one deterministic order
	// regardless of source/device iteration order, or size-N
	// pagination can repeat or skip rows between pages.
	// Pinned-first used to be a UI re-sort applied only when merging
	// pages (Instinct PR #97): pinned chats sat below unpinned ones
	// on a single page and rose only after «load more», and the UI's
	// Date parsing diverged from this order (naive gateway times
	// read as local, whitespace-padded nanoseconds unparseable).
	// The order is decided here, before pagination; the UI preserves
	// it exactly.
	// Compare parsed instants, not strings (chats-list audit P1-5):
	// embedded rows render RFC3339 UTC ("…T08:00:00Z") while a
	// remote gateway renders its own local offset
	// ("…T10:00:00+03:00" = 07:00Z), so string order put the
	// older remote chat first. Unparseable/empty times parse to
	// the zero time and sort last, tie-break still deciding.
	for i := range chats {
		chats[i].sortTime = parseChatTime(chats[i].chat.LastMessageTime)
	}
	sort.SliceStable(chats, func(i, j int) bool {
		a, b := chats[i].chat, chats[j].chat
		if a.IsPinned != b.IsPinned {
			return a.IsPinned
		}
		if a.IsPinned && a.PinnedAtMs != b.PinnedAtMs {
			return a.PinnedAtMs > b.PinnedAtMs
		}
		if !chats[i].sortTime.Equal(chats[j].sortTime) {
			return chats[i].sortTime.After(chats[j].sortTime)
		}
		if a.ConnectionID != b.ConnectionID {
			return a.ConnectionID < b.ConnectionID
		}
		if a.DeviceID != b.DeviceID {
			return a.DeviceID < b.DeviceID
		}
		return a.JID < b.JID
	})

	var filtered []UnifiedChat
	for _, lc := range chats {
		if !inTab(lc.assignment) || !matchesAssigned(lc.assignment) {
			continue
		}
		if q.ListID != 0 {
			found := false
			for _, id := range lc.chat.ListIDs {
				if id == q.ListID {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if q.UnreadOnly && lc.chat.UnreadCount == 0 {
			continue
		}
		if q.FavouritesOnly && !lc.chat.IsFavourite {
			continue
		}
		filtered = append(filtered, lc.chat)
	}
	n := len(filtered)

	// Totals counted during the walk: all = every DM across
	// devices, total = the DMs matching tab/assigned/list (the
	// same number when unfiltered). Excluded rows were never
	// counted, so no subtraction from a raw source total — the
	// phantom-total half of the PR #80 defect.
	tabCounts["all"] = dmTotal
	// matchingTotal counted every otherwise-matching DM during the
	// walk; unread_only's read drops (known only after enrichment)
	// come back out so total is the chip-filtered truth.
	total := matchingTotal - unreadDropped
	totalUnread := 0
	for _, lc := range chats {
		totalUnread += lc.chat.UnreadCount
	}
	if offset > 0 {
		if offset >= n {
			filtered = nil
		} else {
			filtered = filtered[offset:]
		}
	}
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	if filtered == nil {
		filtered = []UnifiedChat{}
	}

	mutedKeys, _ := s.st.ListMutedChatKeys(ctx, tenantID, userID, time.Now().UnixMilli())
	// Muted keys name (connection, device, chat): a restricted
	// caller keeps only keys on granted accounts, so a mute set
	// before the restriction cannot leak an ungranted chat's JID.
	if user != nil && len(user.AllowedDevicePairs) > 0 {
		kept := mutedKeys[:0]
		for _, key := range mutedKeys {
			parts := strings.SplitN(key, "::", 3)
			if len(parts) == 3 && deviceGrantAllows(user, parts[0], parts[1]) {
				kept = append(kept, key)
			}
		}
		mutedKeys = kept
	}
	if mutedKeys == nil {
		mutedKeys = []string{}
	}
	if connErrs == nil {
		connErrs = []ConnectionError{}
	}
	accounts := make([]AccountSummary, 0, len(scoped))
	for _, dev := range scoped {
		var phone *string
		if dev.PhoneNumber != "" {
			p := dev.PhoneNumber
			phone = &p
		}
		name := dev.DisplayName
		if name == "" {
			name = dev.StorageID
		}
		accounts = append(accounts, AccountSummary{
			ID: dev.StorageID, DisplayName: name, PhoneNumber: phone,
			State: dev.State, ConnectionID: dev.ConnectionID,
			ConnectionName: dev.ConnectionName,
		})
	}
	return &UnifiedChatsResult{
		Data:          filtered,
		Total:         total,
		TotalUnread:   totalUnread,
		ArchivedCount: archivedCount,
		Pagination: ChatsPagination{
			Limit: limit, Offset: offset, Total: total,
			HasMore: offset+len(filtered) < total, NextOffset: offset + limit,
		},
		TabCounts:        tabCounts,
		MutedKeys:        mutedKeys,
		Accounts:         accounts,
		DeviceErrors:     []ConnectionError{},
		ConnectionErrors: connErrs,
	}, nil
}

// grantScopedConnErrs is grantScopedConnectionErrors bound to the
// inbox store (grant parity PR-A; shared with PR-C list surfaces).
// Errors appended during the chat walk need no filtering — that walk
// already runs over granted devices only.
func (s *InboxService) grantScopedConnErrs(ctx context.Context, tenantID string, user *store.SessionUser, errs []ConnectionError) []ConnectionError {
	return grantScopedConnectionErrors(ctx, s.st, tenantID, user, errs)
}

// enrichEmbeddedChat applies the Lite-table enrichment to one
// embedded chat row and computes its unread count.
// cachedEnrichment loads the exact seq-based unread counts and
// last-message previews for one device's chats in two batched store
// calls (no N+1). A store error degrades to empty maps (unread 0, no
// preview) rather than failing the whole list.
func (s *InboxService) cachedEnrichment(ctx context.Context, tenantID string, userID int64, dev ScopedDevice, jids []string) (map[string]int, map[string]store.LastMessagePreview) {
	refs := make([]store.CachedChatRef, 0, len(jids))
	for _, jid := range jids {
		refs = append(refs, store.CachedChatRef{ConnectionID: dev.ConnectionID, DeviceID: dev.StorageID, ChatJID: jid})
	}
	unread, _ := s.st.GetUnreadCounts(ctx, tenantID, userID, refs)
	previews, _ := s.st.GetLastMessagePreviews(ctx, tenantID, refs)
	if unread == nil {
		unread = map[string]int{}
	}
	if previews == nil {
		previews = map[string]store.LastMessagePreview{}
	}
	return unread, previews
}

// embeddedStoreFallback reads one embedded chat's last-message
// preview and unread count from the GOWA store through the existing
// read-only chatRepo interface (D30: no GOWA files touched). The
// interface has no batched last-message/unread query — GetMessages
// and GetFilteredMessageCount are per-chat — so this is a bounded
// N+1: only collected rows (fetchLimit cap per device) whose cache
// preview is absent pay the two calls, and the preview scan stops
// at the newest 20 messages (latest with text or media, mirroring
// GetLastMessagePreviews; a chat whose newest 20 are all empty
// system rows keeps no preview). Unread counts incoming messages
// at/after boundary. Either call failing degrades that half to
// absent/0 rather than failing the list, like cachedEnrichment.
func (s *InboxService) embeddedStoreFallback(dev ScopedDevice, chatJID string, boundary time.Time) (store.LastMessagePreview, int, bool) {
	var preview store.LastMessagePreview
	found := false
	if msgs, err := s.chatRepo.GetMessages(&domainChatStorage.MessageFilter{
		DeviceID: dev.StorageID, ChatJID: chatJID, Limit: 20,
	}); err == nil {
		for _, m := range msgs {
			if m.Content != "" || m.MediaType != "" {
				preview = store.LastMessagePreview{Text: m.Content, MediaType: m.MediaType}
				found = true
				break
			}
		}
	}
	incoming := false
	count, err := s.chatRepo.GetFilteredMessageCount(&domainChatStorage.MessageFilter{
		DeviceID: dev.StorageID, ChatJID: chatJID,
		IsFromMe: &incoming, StartTime: &boundary,
	})
	if err != nil {
		count = 0
	}
	return preview, int(count), found
}

func chatJIDs(rows []*domainChatStorage.Chat) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.JID)
	}
	return out
}

func remoteChatJIDs(infos []domainChat.ChatInfo) []string {
	out := make([]string, 0, len(infos))
	for _, info := range infos {
		out = append(out, info.JID)
	}
	return out
}

// effectiveArchived is a chat's archived state as the list must
// read it: the Lite override when one was set (SetArchive writes
// it even when the WhatsApp sync fails offline — the local write
// still applies), else the source row's flag. The override used
// to be ignored here, so an offline-archived chat stayed in the
// inbox unmarked and an offline-unarchived one stayed hidden.
func effectiveArchived(e *chatEnrichment, jid string, source bool) bool {
	if st, ok := e.states[jid]; ok && st.ArchivedOverride != nil {
		return *st.ArchivedOverride
	}
	return source
}

func (s *InboxService) enrichEmbeddedChat(ctx context.Context, dev ScopedDevice, row *domainChatStorage.Chat, e *chatEnrichment, unread map[string]int, previews map[string]store.LastMessagePreview, snippetVisible func(string) bool) UnifiedChat {
	c := UnifiedChat{
		DeviceID: dev.StorageID, DeviceDisplayName: dev.DisplayName, DeviceState: dev.State,
		ConnectionID: dev.ConnectionID, ConnectionName: dev.ConnectionName,
		JID: row.JID, Name: row.Name, Archived: effectiveArchived(e, row.JID, row.Archived),
		LastMessageTime: row.LastMessageTime.UTC().Format(time.RFC3339),
		ListIDs:         e.lists[row.JID],
		Lifecycle:       lifecycleSummary(e.assignments[row.JID]),
	}
	if c.ListIDs == nil {
		c.ListIDs = []int64{}
	}
	if p, ok := e.prefs[row.JID]; ok {
		c.IsFavourite = p.IsFavourite
		c.MutedUntilMs = p.MutedUntilMs
		c.IsMuted = p.MutedUntilMs == -1 || p.MutedUntilMs > time.Now().UnixMilli()
	}
	// Unread (PR6, exact): seq-based counts from cached_messages
	// (Lite countUnreadScoped); a manual-unread flag forces at least 1
	// inside GetUnreadCounts. The preview is the latest cached
	// message with text or media, revoked included and flagged.
	if st, ok := e.states[row.JID]; ok {
		c.IsPinned = st.IsPinned
		c.PinnedAtMs = st.PinnedAtMs
		c.IsBlocked = st.IsBlocked
	}
	key := store.CachedChatKey(store.CachedChatRef{ConnectionID: dev.ConnectionID, DeviceID: dev.StorageID, ChatJID: row.JID})
	c.UnreadCount = unread[key]
	if p, ok := previews[key]; ok {
		// Type/time/unread stay (owner decision); only the text is
		// content, and it follows the messages endpoint's rule.
		c.LastMessageType = p.MediaType
		c.LastMessageRevoked = p.IsRevoked
		c.LastMessageRevokedAt = p.RevokedAt
		if snippetVisible(row.JID) {
			c.LastMessageText = snippetText(p)
		}
	}
	return c
}

// enrichRemoteChat applies the Lite-table enrichment to one remote
// chat. Remote unread counts come from the same cached_messages store
// (remote messages land there via the webhook/event sink); a chat with
// no cached rows shows 0, as in PR5.
func (s *InboxService) enrichRemoteChat(dev ScopedDevice, info domainChat.ChatInfo, e *chatEnrichment, unread map[string]int, previews map[string]store.LastMessagePreview, snippetVisible func(string) bool) UnifiedChat {
	c := UnifiedChat{
		DeviceID: dev.StorageID, DeviceDisplayName: dev.DisplayName, DeviceState: dev.State,
		ConnectionID: dev.ConnectionID, ConnectionName: dev.ConnectionName,
		JID: info.JID, Name: info.Name, Archived: effectiveArchived(e, info.JID, info.Archived),
		LastMessageTime: info.LastMessageTime,
		ListIDs:         e.lists[info.JID],
		Lifecycle:       lifecycleSummary(e.assignments[info.JID]),
	}
	if c.ListIDs == nil {
		c.ListIDs = []int64{}
	}
	if p, ok := e.prefs[info.JID]; ok {
		c.IsFavourite = p.IsFavourite
		c.MutedUntilMs = p.MutedUntilMs
		c.IsMuted = p.MutedUntilMs == -1 || p.MutedUntilMs > time.Now().UnixMilli()
	}
	if st, ok := e.states[info.JID]; ok {
		c.IsPinned = st.IsPinned
		c.PinnedAtMs = st.PinnedAtMs
		c.IsBlocked = st.IsBlocked
	}
	key := store.CachedChatKey(store.CachedChatRef{ConnectionID: dev.ConnectionID, DeviceID: dev.StorageID, ChatJID: info.JID})
	c.UnreadCount = unread[key]
	if p, ok := previews[key]; ok {
		c.LastMessageType = p.MediaType
		c.LastMessageRevoked = p.IsRevoked
		c.LastMessageRevokedAt = p.RevokedAt
		if snippetVisible(info.JID) {
			c.LastMessageText = snippetText(p)
		}
	}
	return c
}

// snippetText is the chat-list preview text: a customer-visible
// agent signature is stripped so it cannot swallow the snippet;
// internal mode never enters the content, so nothing to strip.
func snippetText(p store.LastMessagePreview) string {
	if p.AgentSignatureApplied {
		return stripAgentSignature(p.Text, p.AgentDisplayName)
	}
	return p.Text
}

// --- Messages ---

// ListMessages reads one chat's messages, newest first. The device is
// resolved first (tenancy enforced: a device the caller cannot see is
// 404), then the chat is looked up device-scoped — never globally.
func (s *InboxService) ListMessages(ctx context.Context, userID int64, deviceID, chatJID, connectionID string, limit, offset int, search string, mediaOnly bool) (*ChatMessagesResult, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	offset = clampOffset(offset)
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	return s.listMessagesForTarget(ctx, target, chatJID, limit, offset, strings.TrimSpace(search), mediaOnly)
}

// ListMessagesForUser is ListMessages with the device-grant check
// (ungranted in-tenant device → ErrDeviceForbidden; cross-tenant
// stays 404) and the chat-content redaction
// (Lite inbox-message-fetch.ts:57-95): a caller without content
// access gets an empty page with content_redacted + redaction_reason,
// never the messages. Non-lifecycle JIDs (groups, channels, status)
// are always allowed, matching the lifecycle service. The safe chat
// identity Lite also returns (jid + cached title) is already visible
// via the chat list, so no chat_info is added here.
func (s *InboxService) ListMessagesForUser(ctx context.Context, user *store.SessionUser, deviceID, chatJID, connectionID string, limit, offset int, search string, mediaOnly bool) (*ChatMessagesResult, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	offset = clampOffset(offset)
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	// Grant parity: tenancy resolved above (cross-tenant → 404),
	// then the device grant — an in-tenant but ungranted device is
	// 403 DEVICE_FORBIDDEN, never the redacted page (the chat does
	// not exist for this caller at all; full filtering). Empty
	// grant = unrestricted, bare grant = any connection, nil actor
	// fails closed (assertDeviceGrant).
	if err := assertDeviceGrant(user, target.ConnectionID, target.StorageID); err != nil {
		return nil, err
	}
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if allowed, reason, err := chatContentAccess(ctx, s.st, tenantID, target.ConnectionID, target.StorageID, chatJID, user, isSuper); err != nil {
		return nil, err
	} else if !allowed {
		return &ChatMessagesResult{
			Data:            []UnifiedMessage{},
			Pagination:      Pagination{Limit: limit, Offset: offset, Total: 0},
			ContentRedacted: true,
			RedactionReason: reason,
		}, nil
	}
	return s.listMessagesForTarget(ctx, target, chatJID, limit, offset, strings.TrimSpace(search), mediaOnly)
}

func (s *InboxService) listMessagesForTarget(ctx context.Context, target *ResolvedDevice, chatJID string, limit, offset int, search string, mediaOnly bool) (*ChatMessagesResult, error) {
	// Deleted-for-everyone retention (owner order): GOWA deletes
	// the row from its own store on revoke, so a revoked message
	// survives only in cached_messages. Merge those rows into the
	// live page (content retained, is_revoked + revoked_at set).
	// This runs only on the content path — ListMessagesForUser
	// returns the empty redacted page before reaching here, and
	// the device grant was already asserted — so retained content
	// reaches exactly the prior viewers, nobody new.
	revoked := s.revokedCachedMessages(ctx, target, chatJID, search, mediaOnly)
	fetchLimit, fetchOffset := limit, offset
	if len(revoked) > 0 {
		// Widen the live window so interleaving the revoked rows
		// and slicing [offset, offset+limit) stays correct.
		fetchLimit, fetchOffset = limit+offset+len(revoked), 0
	}
	var res *ChatMessagesResult
	var err error
	if target.Embedded {
		res, err = s.listEmbeddedMessages(ctx, target.StorageID, chatJID, fetchLimit, fetchOffset, search, mediaOnly)
	} else {
		res, err = s.listRemoteMessages(ctx, target, chatJID, fetchLimit, fetchOffset, search, mediaOnly)
	}
	if err != nil {
		return nil, err
	}
	s.overlayCachedMessageFields(ctx, target, chatJID, res.Data)
	if len(revoked) == 0 {
		return res, nil
	}
	liveIDs := make(map[string]bool, len(res.Data))
	for _, m := range res.Data {
		liveIDs[m.ID] = true
	}
	merged := res.Data
	added := 0
	showAgent := s.agentLabelVisible(ctx)
	for _, c := range revoked {
		if liveIDs[c.ID] {
			continue // live row wins; overlay already flagged it
		}
		merged = append(merged, cachedToUnifiedMessage(target.StorageID, c, showAgent))
		added++
	}
	sort.SliceStable(merged, func(i, j int) bool {
		return parseChatTime(merged[i].Timestamp).After(parseChatTime(merged[j].Timestamp))
	})
	total := res.Pagination.Total + added
	if offset > len(merged) {
		merged = []UnifiedMessage{}
	} else {
		end := offset + limit
		if end > len(merged) {
			end = len(merged)
		}
		merged = merged[offset:end]
	}
	if merged == nil {
		merged = []UnifiedMessage{}
	}
	return &ChatMessagesResult{
		Data:       merged,
		Pagination: Pagination{Limit: limit, Offset: offset, Total: total},
	}, nil
}

// revokedCachedMessages loads the chat's revoked cached rows,
// filtered like the live query (search matches retained content;
// mediaOnly requires retained media). A cache error degrades to
// the live page alone, never fails it (overlay convention).
func (s *InboxService) revokedCachedMessages(ctx context.Context, target *ResolvedDevice, chatJID, search string, mediaOnly bool) []store.CachedMessage {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return nil
	}
	rows, err := s.st.ListRevokedCachedMessages(ctx, tenantID, target.ConnectionID, target.StorageID, chatJID)
	if err != nil {
		return nil
	}
	out := rows[:0]
	for _, c := range rows {
		if mediaOnly && c.MediaType == "" {
			continue
		}
		if search != "" && !strings.Contains(strings.ToLower(c.Content), strings.ToLower(search)) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// cachedToUnifiedMessage projects a retained revoked row onto the
// message contract. A placeholder (unknown message) carries empty
// content/media — the UI renders the deleted-no-content line.
func cachedToUnifiedMessage(deviceID string, c store.CachedMessage, showAgent bool) UnifiedMessage {
	reactions := []ReactionInfo{}
	if c.ReactionsJSON != "" && c.ReactionsJSON != "[]" {
		var parsed []ReactionInfo
		if err := json.Unmarshal([]byte(c.ReactionsJSON), &parsed); err == nil && parsed != nil {
			reactions = parsed
		}
	}
	fileLength := uint64(0)
	if c.FileLength > 0 {
		fileLength = uint64(c.FileLength)
	}
	agentName := ""
	if showAgent {
		agentName = c.AgentDisplayName
	}
	return UnifiedMessage{
		ID: c.ID, ChatJID: c.ChatJID, DeviceID: deviceID,
		SenderJID: c.SenderJID, SenderDisplayName: c.SenderDisplayName,
		AgentDisplayName: agentName,
		Content:          c.Content, Timestamp: c.Timestamp, IsFromMe: c.IsFromMe,
		MediaType: c.MediaType, Reactions: reactions,
		Filename: c.Filename, URL: c.URL, FileLength: fileLength,
		IsRevoked: true, RevokedAt: c.RevokedAt, RevokedBy: c.RevokedBy,
		IsEdited: c.IsEdited, EditedAt: c.EditedAt,
	}
}

// overlayCachedMessageFields folds the cached_messages row into each
// message of the page (S5; Lite syncAndMergeChatMessages' enrich
// step): the revoked/edited flags exist only in the cache (the
// gateway MessageInfo and the embedded message row carry neither),
// the sender display name falls back to the cached one, and
// reactions fall back to reactions_json when the live row carries
// none (a gateway that omits the field; webhook reaction merges keep
// the cache current, so a removal is already reflected there). This
// runs only on the content path — ListMessagesForUser returns the
// empty redacted page before reaching here, so no reaction or sender
// content leaks to a caller without content access. A cache error
// degrades to the live rows alone, never fails the page.
func (s *InboxService) overlayCachedMessageFields(ctx context.Context, target *ResolvedDevice, chatJID string, msgs []UnifiedMessage) {
	if len(msgs) == 0 {
		return
	}
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return
	}
	ids := make([]string, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	cached, err := s.st.ListCachedMessagesByIDs(ctx, tenantID, target.ConnectionID, target.StorageID, chatJID, ids)
	if err != nil {
		return
	}
	showAgent := false
	if policy, perr := readAgentNamePolicy(ctx, s.st, tenantID); perr == nil {
		showAgent = policy.Mode == AgentNameModeInternal
	}
	for i := range msgs {
		c, ok := cached[msgs[i].ID]
		if !ok {
			continue
		}
		if msgs[i].SenderDisplayName == "" {
			msgs[i].SenderDisplayName = c.SenderDisplayName
		}
		if len(msgs[i].Reactions) == 0 && c.ReactionsJSON != "" && c.ReactionsJSON != "[]" {
			var reactions []ReactionInfo
			if err := json.Unmarshal([]byte(c.ReactionsJSON), &reactions); err == nil && reactions != nil {
				msgs[i].Reactions = reactions
			}
		}
		msgs[i].IsRevoked = c.IsRevoked
		msgs[i].RevokedAt = c.RevokedAt
		msgs[i].RevokedBy = c.RevokedBy
		if c.IsRevoked {
			// Retention: a gateway that kept the row but blanked
			// its payload gets the retained fields back from cache.
			if msgs[i].Content == "" {
				msgs[i].Content = c.Content
			}
			if msgs[i].MediaType == "" {
				msgs[i].MediaType = c.MediaType
			}
			if msgs[i].Filename == "" {
				msgs[i].Filename = c.Filename
			}
			if msgs[i].URL == "" {
				msgs[i].URL = c.URL
			}
			if msgs[i].FileLength == 0 && c.FileLength > 0 {
				msgs[i].FileLength = uint64(c.FileLength)
			}
			if msgs[i].SenderJID == "" {
				msgs[i].SenderJID = c.SenderJID
			}
		}
		msgs[i].IsEdited = c.IsEdited
		msgs[i].EditedAt = c.EditedAt
		if showAgent && msgs[i].IsFromMe {
			msgs[i].AgentDisplayName = c.AgentDisplayName
		}
	}
}

// agentLabelVisible reports whether the internal agent label may
// show for the caller's tenant (internal mode only). Any doubt
// hides it — the recorded identity is unaffected.
func (s *InboxService) agentLabelVisible(ctx context.Context) bool {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return false
	}
	policy, err := readAgentNamePolicy(ctx, s.st, tenantID)
	return err == nil && policy.Mode == AgentNameModeInternal
}

// VerifyEmbeddedChat verifies one chat exists on one embedded device
// (storage id). It is the send service's R15 check: embedded sends
// verify chat existence before the gateway call. A missing chat (or a
// chat on another device) is store.ErrNotFound.
func (s *InboxService) VerifyEmbeddedChat(ctx context.Context, storageID, chatJID string) error {
	return s.requireEmbeddedChat(ctx, storageID, chatJID)
}

// VerifyRemoteChat verifies one chat exists on one remote device: the
// remote gateway call itself is the verification (R15 — no separate
// pre-check round-trip exists for remote chats, and the Lite cache
// cannot prove a chat the gateway knows). A limit-1 message fetch is
// the cheapest read; any gateway error (unknown chat, down gateway)
// denies the check. Used by the WS PresenceChecker (fix round 1, I1).
func (s *InboxService) VerifyRemoteChat(ctx context.Context, target *ResolvedDevice, chatJID string) error {
	if target == nil || target.Client == nil {
		return store.ErrNotFound
	}
	var resp domainChat.GetChatMessagesResponse
	return target.Client.FetchForDevice(ctx, http.MethodGet,
		"/chat/"+url.PathEscape(chatJID)+"/messages",
		map[string]string{"limit": "1"}, nil, &resp, target.GatewayID)
}

// requireEmbeddedChat verifies one chat exists on one device.
// GetChatByDevice returns (nil, nil) — not an error — when the chat
// is absent, so the nil check is the 404.
func (s *InboxService) requireEmbeddedChat(ctx context.Context, storageID, chatJID string) error {
	chat, err := s.chatRepo.GetChatByDevice(storageID, chatJID)
	if err != nil {
		return err
	}
	if chat == nil {
		return store.ErrNotFound
	}
	return nil
}

// fetchRemoteChats pages a remote gateway's /chats list to
// exhaustion, keeping only the rows keep() accepts (the caller's
// exclusion + filter + collection cap, applied per row before any
// cap — PR #80's defect was capping raw rows first). GOWA v10 caps
// limit at 100, so one request per 100 rows. The gateway has no
// DM-filtered count — its pagination total includes groups and
// may not reflect search/has_media — so the total is never read:
// the cursor is exhausted (a short or empty page ends the walk)
// and the caller counts the DMs it actually saw; has_more/total
// are never guessed from the gateway's number. Works against v9
// gateways too, which accept the same limit/offset pair. A gateway
// that ignores offset would repeat its first page forever (and
// double-count it in keep): a repeated page head ends the walk
// instead, before that page is counted.
func fetchRemoteChats(ctx context.Context, dev ScopedDevice, q ChatListQuery, keep func(domainChat.ChatInfo) bool) ([]domainChat.ChatInfo, error) {
	var infos []domainChat.ChatInfo
	seen := 0
	prevHead := ""
	for {
		query := map[string]string{
			"limit":  "100",
			"offset": fmt.Sprint(seen),
		}
		// No search param: the gateway's name search cannot match
		// a phone number, so the caller matches name/phone in the
		// Lite scan over the full walk (chatSearch, audit P1-6).
		if q.HasMedia {
			query["has_media"] = "true"
		}
		var resp domainChat.ListChatsResponse
		if err := dev.Client.FetchForDevice(ctx, http.MethodGet, "/chats", query, nil, &resp, dev.GatewayID); err != nil {
			return nil, err
		}
		if len(resp.Data) > 0 && resp.Data[0].JID == prevHead {
			break
		}
		if len(resp.Data) > 0 {
			prevHead = resp.Data[0].JID
		}
		seen += len(resp.Data)
		for _, info := range resp.Data {
			if keep(info) {
				infos = append(infos, info)
			}
		}
		if len(resp.Data) < 100 {
			break
		}
	}
	return infos, nil
}

func (s *InboxService) listEmbeddedMessages(ctx context.Context, storageID, chatJID string, limit, offset int, search string, mediaOnly bool) (*ChatMessagesResult, error) {
	if err := s.requireEmbeddedChat(ctx, storageID, chatJID); err != nil {
		return nil, err
	}
	if search != "" {
		// v10 folded message search into GetMessages' filter; the
		// count query gives the real total (the old SearchMessages
		// path reported only the fetched window).
		filter := &domainChatStorage.MessageFilter{
			DeviceID: storageID, ChatJID: chatJID, Search: search,
			Limit: limit, Offset: offset,
		}
		rows, err := s.chatRepo.GetMessages(filter)
		if err != nil {
			return nil, err
		}
		total, err := s.chatRepo.GetFilteredMessageCount(filter)
		if err != nil {
			return nil, err
		}
		return &ChatMessagesResult{Data: mapMessages(storageID, rows), Pagination: Pagination{Limit: limit, Offset: offset, Total: int(total)}}, nil
	}
	total, err := s.chatRepo.GetFilteredMessageCount(&domainChatStorage.MessageFilter{
		DeviceID: storageID, ChatJID: chatJID,
	})
	if err != nil {
		return nil, err
	}
	rows, err := s.chatRepo.GetMessages(&domainChatStorage.MessageFilter{
		DeviceID: storageID, ChatJID: chatJID, Limit: limit, Offset: offset, MediaOnly: mediaOnly,
	})
	if err != nil {
		return nil, err
	}
	return &ChatMessagesResult{Data: mapMessages(storageID, rows), Pagination: Pagination{Limit: limit, Offset: offset, Total: int(total)}}, nil
}

func (s *InboxService) listRemoteMessages(ctx context.Context, target *ResolvedDevice, chatJID string, limit, offset int, search string, mediaOnly bool) (*ChatMessagesResult, error) {
	query := map[string]string{
		"limit": fmt.Sprint(limit), "offset": fmt.Sprint(offset),
	}
	if search != "" {
		query["search"] = search
	}
	if mediaOnly {
		query["media_only"] = "true"
	}
	var resp domainChat.GetChatMessagesResponse
	if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/chat/"+url.PathEscape(chatJID)+"/messages", query, nil, &resp, target.GatewayID); err != nil {
		return nil, err
	}
	msgs := make([]UnifiedMessage, 0, len(resp.Data))
	for _, m := range resp.Data {
		// The gateway omits reactions when there are none (Lite
		// inbox-message-fetch.ts:111); normalize to [] so the UI
		// always reads an array.
		reactions := make([]ReactionInfo, 0, len(m.Reactions))
		for _, r := range m.Reactions {
			reactions = append(reactions, ReactionInfo{
				Emoji: r.Emoji, SenderJID: r.SenderJID,
				SenderDisplayName: r.SenderDisplayName,
				IsFromMe:          r.IsFromMe, Timestamp: r.Timestamp,
			})
		}
		msgs = append(msgs, UnifiedMessage{
			ID: m.ID, ChatJID: m.ChatJID, DeviceID: target.StorageID,
			SenderJID: m.SenderJID, SenderDisplayName: m.SenderDisplayName,
			Content: m.Content, Timestamp: m.Timestamp,
			IsFromMe: m.IsFromMe, MediaType: m.MediaType, Reactions: reactions,
			Filename: m.Filename, URL: m.URL, FileLength: m.FileLength,
		})
	}
	return &ChatMessagesResult{Data: msgs, Pagination: Pagination{Limit: resp.Pagination.Limit, Offset: resp.Pagination.Offset, Total: resp.Pagination.Total}}, nil
}

func mapMessages(deviceID string, rows []*domainChatStorage.Message) []UnifiedMessage {
	out := make([]UnifiedMessage, 0, len(rows))
	for _, m := range rows {
		// Embedded reactions are hydrated by the chatstorage repo
		// (loadMessageReactions); they carry no display name — the
		// cached overlay fills sender names where it has them.
		reactions := make([]ReactionInfo, 0, len(m.Reactions))
		for _, r := range m.Reactions {
			reactions = append(reactions, ReactionInfo{
				Emoji: r.Emoji, SenderJID: r.ReactorJID,
				IsFromMe:  r.IsFromMe,
				Timestamp: r.Timestamp.UTC().Format(time.RFC3339),
			})
		}
		out = append(out, UnifiedMessage{
			ID: m.ID, ChatJID: m.ChatJID, DeviceID: deviceID,
			SenderJID: m.Sender, Content: m.Content,
			Timestamp: m.Timestamp.UTC().Format(time.RFC3339),
			IsFromMe:  m.IsFromMe, MediaType: m.MediaType, Reactions: reactions,
			Filename: m.Filename, URL: m.URL, FileLength: m.FileLength,
		})
	}
	return out
}

// --- Chat lists ---

// ListChatLists returns the caller's own chat lists. Grant parity
// PR-C: each list's chat_count counts only memberships on devices
// the caller's grant covers (a membership added before the
// restriction must not leak even a count); a nil actor fails
// closed. The lists themselves are the caller's own rows.
func (s *InboxService) ListChatLists(ctx context.Context, actor *store.SessionUser) ([]store.ChatList, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if actor == nil || actor.User == nil {
		return nil, ErrDeviceForbidden
	}
	lists, err := s.st.ListChatLists(ctx, tenantID, actor.User.ID, store.NormalizeDeviceAccessEntries(actor.AllowedDevicePairs))
	if err != nil {
		return nil, err
	}
	if lists == nil {
		lists = []store.ChatList{}
	}
	return lists, nil
}

// CreateChatList creates one chat list for the caller. The name is
// required; a duplicate name (case-insensitive, per user) errors.
func (s *InboxService) CreateChatList(ctx context.Context, userID int64, name string) (*store.ChatList, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, &ValidationError{Msg: "list name is required"}
	}
	return s.st.CreateChatList(ctx, tenantID, userID, name)
}

// DeleteChatList deletes one of the caller's lists (false = not theirs).
func (s *InboxService) DeleteChatList(ctx context.Context, userID int64, listID int64) (bool, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return false, err
	}
	return s.st.DeleteChatList(ctx, tenantID, userID, listID)
}

// SetChatListMembership replaces the lists one chat belongs to. Only
// the caller's own lists are assignable; the chat must be one the
// caller can read (device resolution first → 404 otherwise).
func (s *InboxService) SetChatListMembership(ctx context.Context, actor *store.SessionUser, deviceID, chatJID, connectionID string, listIDs []int64) ([]int64, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	// Grant parity PR-C: tenancy first (404), then the grant
	// (403 DEVICE_FORBIDDEN, nil actor fails closed) — before the
	// embedded-chat check, so nothing about the chat leaks.
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return nil, err
	}
	if actor.User == nil {
		return nil, ErrDeviceForbidden
	}
	userID := actor.User.ID
	if target.Embedded {
		if err := s.requireEmbeddedChat(ctx, target.StorageID, chatJID); err != nil {
			return nil, err
		}
	}
	return s.st.SetChatListMembership(ctx, tenantID, userID, target.ConnectionID, target.StorageID, chatJID, listIDs)
}

// --- Read / favourite / mute ---

// MarkChatRead records the chat as read (last-read time = now) and
// returns the read seq. The seq is the message count in PR5 — a
// monotonic proxy until PR6 populates cached_messages with real seqs.
func (s *InboxService) MarkChatRead(ctx context.Context, actor *store.SessionUser, deviceID, chatJID, connectionID string) (int64, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return 0, err
	}
	// Grant parity PR-D: tenancy first (404), then the actor's
	// device grant (403 DEVICE_FORBIDDEN, nil fails closed) —
	// before the embedded-chat check or any read-state write.
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return 0, err
	}
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return 0, err
	}
	if actor.User == nil {
		return 0, ErrDeviceForbidden
	}
	userID := actor.User.ID
	now := time.Now().UTC()
	if target.Embedded {
		if err := s.requireEmbeddedChat(ctx, target.StorageID, chatJID); err != nil {
			return 0, err
		}
	}
	seq, err := s.st.MaxCachedSeq(ctx)
	if err != nil {
		return 0, err
	}
	if err := s.st.MarkChatRead(ctx, tenantID, userID, target.ConnectionID, target.StorageID, chatJID, seq, now); err != nil {
		return 0, err
	}
	return seq, nil
}

// MarkChatUnread flags the chat as manually unread (the list shows it
// as unread until it is read again).
func (s *InboxService) MarkChatUnread(ctx context.Context, actor *store.SessionUser, deviceID, chatJID, connectionID string) error {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return err
	}
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return err
	}
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return err
	}
	if actor.User == nil {
		return ErrDeviceForbidden
	}
	userID := actor.User.ID
	if target.Embedded {
		if err := s.requireEmbeddedChat(ctx, target.StorageID, chatJID); err != nil {
			return err
		}
	}
	return s.st.MarkChatUnread(ctx, tenantID, userID, target.ConnectionID, target.StorageID, chatJID)
}

// SetChatFavourite sets or clears the favourite flag on one chat.
func (s *InboxService) SetChatFavourite(ctx context.Context, actor *store.SessionUser, deviceID, chatJID, connectionID string, favourite bool) error {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return err
	}
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return err
	}
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return err
	}
	if actor.User == nil {
		return ErrDeviceForbidden
	}
	userID := actor.User.ID
	if target.Embedded {
		if err := s.requireEmbeddedChat(ctx, target.StorageID, chatJID); err != nil {
			return err
		}
	}
	return s.st.SetChatFavourite(ctx, tenantID, userID, target.ConnectionID, target.StorageID, chatJID, favourite)
}

// SetChatMute mutes (or unmutes) one chat and returns the resulting
// muted_until in unix milliseconds: 8h → now+8h, 1w → now+7d,
// always → -1, unmute → 0. Any other duration is a validation error
// (after tenancy + grant, grant parity PR-D).
func (s *InboxService) SetChatMute(ctx context.Context, actor *store.SessionUser, deviceID, chatJID, connectionID, duration string) (int64, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return 0, err
	}
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return 0, err
	}
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return 0, err
	}
	if actor.User == nil {
		return 0, ErrDeviceForbidden
	}
	userID := actor.User.ID
	var mutedUntilMs int64
	switch strings.ToLower(strings.TrimSpace(duration)) {
	case "8h":
		mutedUntilMs = time.Now().Add(8 * time.Hour).UnixMilli()
	case "1w":
		mutedUntilMs = time.Now().Add(7 * 24 * time.Hour).UnixMilli()
	case "always":
		mutedUntilMs = -1
	case "unmute", "":
		mutedUntilMs = 0
	default:
		return 0, &ValidationError{Msg: "unknown mute duration: " + duration}
	}
	if target.Embedded {
		if err := s.requireEmbeddedChat(ctx, target.StorageID, chatJID); err != nil {
			return 0, err
		}
	}
	if err := s.st.SetChatMute(ctx, tenantID, userID, target.ConnectionID, target.StorageID, chatJID, mutedUntilMs); err != nil {
		return 0, err
	}
	return mutedUntilMs, nil
}

// --- Media ---

// mediaProxyURL is the unsigned proxy URL the UI uses to fetch one
// message's media through the /file route (which re-validates device
// access per request — see DownloadedMedia). The query keys are
// camelCase to match the /file handler (deviceId/chatJid/messageId);
// connection_id stays snake_case to match requestConnectionID.
func mediaProxyURL(connectionID, deviceID, chatJID, messageID string) string {
	q := url.Values{}
	q.Set("connection_id", connectionID)
	q.Set("deviceId", deviceID)
	q.Set("chatJid", chatJID)
	q.Set("messageId", messageID)
	return "/api/unified/media/file?" + q.Encode()
}

// assertMediaContentAccess applies the chat-content policy to media
// (Instinct batches 1-4): device grant alone is not enough — a caller
// whose message list is redacted (pending / closed / assigned to
// another agent, no supervisor view) must not fetch the chat's media
// bytes, thumbnail, or download descriptor either. Denial is
// ErrContentRedacted (403 CHAT_CONTENT_REDACTED), consistent with
// other content-gated writes; group/newsletter/status media keeps
// the non-lifecycle allowance inside chatContentAccess.
func (s *InboxService) assertMediaContentAccess(ctx context.Context, actor *store.SessionUser, target *ResolvedDevice, chatJID string) error {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return err
	}
	allowed, _, err := chatContentAccess(ctx, s.st, tenantID, target.ConnectionID, target.StorageID, chatJID, actor, isSuper)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrContentRedacted
	}
	return nil
}

// embeddedMediaMessage resolves media type + filename for an
// embedded message, falling back to the Lite cache for revoked
// (deleted-for-everyone) messages whose GOWA row is gone: owner
// retention keeps them visible to prior authorized viewers, and
// the content policy was already asserted by the caller, so the
// fallback follows the same policy. Tenant-scoped cache lookup.
func (s *InboxService) embeddedMediaMessage(ctx context.Context, target *ResolvedDevice, chatJID, messageID string) (string, string, error) {
	msg, err := s.findEmbeddedMessage(ctx, target.StorageID, chatJID, messageID)
	if err == nil {
		if msg.MediaType == "" {
			return "", "", store.ErrNotFound
		}
		return msg.MediaType, msg.Filename, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return "", "", err
	}
	tenantID, _, terr := TenantFromSession(ctx)
	if terr != nil {
		return "", "", terr
	}
	cached, cerr := s.st.GetCachedMessage(ctx, tenantID, target.ConnectionID, target.StorageID, chatJID, messageID)
	if cerr != nil {
		return "", "", cerr
	}
	if !cached.IsRevoked || cached.MediaType == "" {
		return "", "", store.ErrNotFound
	}
	return cached.MediaType, cached.Filename, nil
}

// DownloadMedia resolves one message's media and returns the proxy
// URL the UI fetches it through. The file itself is NOT downloaded
// here (the /file route streams it via MediaFile).
func (s *InboxService) DownloadMedia(ctx context.Context, actor *store.SessionUser, deviceID, chatJID, messageID, connectionID string) (*DownloadedMedia, error) {
	// Grant parity PR-C: tenancy first (404), then grant (403),
	// before any message lookup.
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return nil, err
	}
	if err := s.assertMediaContentAccess(ctx, actor, target, chatJID); err != nil {
		return nil, err
	}
	if target.Embedded {
		mediaType, _, err := s.embeddedMediaMessage(ctx, target, chatJID, messageID)
		if err != nil {
			return nil, err
		}
		mimeType, filePath, size, err := s.mediaFetch(ctx, target.StorageID, chatJID, messageID)
		if err != nil {
			return nil, err
		}
		return &DownloadedMedia{
			MessageID: messageID, MediaType: mediaType, ContentType: mimeType,
			FilePath: filePath, FileSize: size,
			ProxyURL: mediaProxyURL(target.ConnectionID, target.StorageID, chatJID, messageID),
		}, nil
	}
	msg, err := s.findRemoteMessage(ctx, target, chatJID, messageID)
	if err != nil {
		return nil, err
	}
	if msg.MediaType == "" {
		return nil, store.ErrNotFound
	}
	var resp struct {
		FilePath string `json:"file_path"`
		FileURL  string `json:"file_url"`
		MIMEType string `json:"mime_type"`
		FileSize int64  `json:"file_size"`
	}
	if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/message/"+url.PathEscape(messageID)+"/download",
		map[string]string{"phone": chatJID}, nil, &resp, target.GatewayID); err != nil {
		return nil, err
	}
	return &DownloadedMedia{
		MessageID: messageID, MediaType: msg.MediaType,
		ContentType: firstNonEmpty(resp.MIMEType, "application/octet-stream"),
		FilePath:    resp.FilePath, FileSize: resp.FileSize,
		ProxyURL: mediaProxyURL(target.ConnectionID, target.StorageID, chatJID, messageID),
	}, nil
}

// MediaFile streams one message's media bytes (the /file route's
// backend). Returns (contentType, filename, bytes, err).
func (s *InboxService) MediaFile(ctx context.Context, actor *store.SessionUser, deviceID, chatJID, messageID, connectionID string) (string, string, []byte, error) {
	// Grant parity PR-C: tenancy first (404), then grant (403) —
	// the proxy URL DownloadMedia mints re-asserts here per fetch.
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return "", "", nil, err
	}
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return "", "", nil, err
	}
	if err := s.assertMediaContentAccess(ctx, actor, target, chatJID); err != nil {
		return "", "", nil, err
	}
	if target.Embedded {
		_, filename, err := s.embeddedMediaMessage(ctx, target, chatJID, messageID)
		if err != nil {
			return "", "", nil, err
		}
		mimeType, filePath, _, err := s.mediaFetch(ctx, target.StorageID, chatJID, messageID)
		if err != nil {
			return "", "", nil, err
		}
		data, err := readMediaFile(ctx, filePath)
		if err != nil {
			return "", "", nil, err
		}
		return firstNonEmpty(mimeType, "application/octet-stream"), firstNonEmpty(filename, messageID), data, nil
	}
	msg, err := s.findRemoteMessage(ctx, target, chatJID, messageID)
	if err != nil {
		return "", "", nil, err
	}
	if msg.MediaType == "" {
		return "", "", nil, store.ErrNotFound
	}
	var resp struct {
		FilePath string `json:"file_path"`
		FileURL  string `json:"file_url"`
		MIMEType string `json:"mime_type"`
		FileSize int64  `json:"file_size"`
	}
	if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/message/"+url.PathEscape(messageID)+"/download",
		map[string]string{"phone": chatJID}, nil, &resp, target.GatewayID); err != nil {
		return "", "", nil, err
	}
	if resp.FileURL == "" {
		return "", "", nil, gatewayError(502, "GOWA_HTTP_ERROR", "remote download returned no file URL")
	}
	ct, data, err := target.Client.FetchBinaryForDevice(ctx, resp.FileURL, target.GatewayID)
	if err != nil {
		return "", "", nil, err
	}
	return firstNonEmpty(ct, firstNonEmpty(resp.MIMEType, "application/octet-stream")), firstNonEmpty(msg.Filename, messageID), data, nil
}

// FindEmbeddedMessage loads one message device-scoped (exported for
// the send service's revoke ownership fallback: messages that predate
// the Lite cache are proven in GOWA's chat storage instead).
func (s *InboxService) FindEmbeddedMessage(ctx context.Context, storageID, chatJID, messageID string) (*domainChatStorage.Message, error) {
	return s.findEmbeddedMessage(ctx, storageID, chatJID, messageID)
}

// findEmbeddedMessage loads one message device-scoped, via the
// repo's device-scoped ID lookup (GetMessageByIDAndDevice — the
// global GetMessageByID is not for user-facing flows), then verifies
// it belongs to the requested chat: a message id from another chat on
// the same device is a 404 here.
func (s *InboxService) findEmbeddedMessage(ctx context.Context, storageID, chatJID, messageID string) (*domainChatStorage.Message, error) {
	if err := s.requireEmbeddedChat(ctx, storageID, chatJID); err != nil {
		return nil, err
	}
	msg, err := s.chatRepo.GetMessageByIDAndDevice(storageID, messageID)
	if err != nil {
		return nil, err
	}
	if msg == nil || msg.ChatJID != chatJID {
		return nil, store.ErrNotFound
	}
	return msg, nil
}

// findRemoteMessage loads one message from the remote gateway's
// newest page (limit 100) and scans it. Same bound as the embedded
// path, on the remote side.
func (s *InboxService) findRemoteMessage(ctx context.Context, target *ResolvedDevice, chatJID, messageID string) (*domainChat.MessageInfo, error) {
	var resp domainChat.GetChatMessagesResponse
	if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/chat/"+url.PathEscape(chatJID)+"/messages",
		map[string]string{"limit": "100", "offset": "0"}, nil, &resp, target.GatewayID); err != nil {
		return nil, err
	}
	for i := range resp.Data {
		if resp.Data[i].ID == messageID {
			return &resp.Data[i], nil
		}
	}
	return nil, store.ErrNotFound
}

// --- Thumbnails ---

const (
	thumbMaxDimension = 320 // mirrors Lite's THUMBNAIL_MAX_DIMENSION
	thumbJPEGQuality  = 72  // mirrors Lite's sharp quality 72
	thumbMaxEntries   = 200
	thumbMaxBytes     = 24 << 20 // 24 MiB, mirrors Lite's cache bounds
	thumbTTL          = 10 * time.Minute
)

type thumbEntry struct {
	thumb     *ImageThumbnail
	size      int64
	expiresAt time.Time
	seq       uint64
}

// MediaThumbnail returns a JPEG thumbnail (max 320px, fit-inside, no
// enlargement) for one image message. Non-image media is 415
// THUMBNAIL_UNSUPPORTED; a text message or an unknown message is 404.
func (s *InboxService) MediaThumbnail(ctx context.Context, actor *store.SessionUser, deviceID, chatJID, messageID, connectionID string) (*ImageThumbnail, error) {
	// Grant parity PR-C: tenancy first (404), then grant (403),
	// before the thumbnail cache is consulted.
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return nil, err
	}
	if err := s.assertMediaContentAccess(ctx, actor, target, chatJID); err != nil {
		return nil, err
	}
	key := target.ConnectionID + "::" + target.StorageID + "::" + chatJID + "::" + messageID
	if cached := s.thumbGet(key); cached != nil {
		return cached, nil
	}
	var data []byte
	if target.Embedded {
		mediaType, _, err := s.embeddedMediaMessage(ctx, target, chatJID, messageID)
		if err != nil {
			return nil, err
		}
		if mediaType != "image" {
			return nil, gatewayError(415, "THUMBNAIL_UNSUPPORTED", "only image messages have thumbnails")
		}
		_, filePath, _, err := s.mediaFetch(ctx, target.StorageID, chatJID, messageID)
		if err != nil {
			return nil, err
		}
		data, err = readMediaFile(ctx, filePath)
		if err != nil {
			return nil, err
		}
	} else {
		msg, err := s.findRemoteMessage(ctx, target, chatJID, messageID)
		if err != nil {
			return nil, err
		}
		if msg.MediaType == "" {
			return nil, store.ErrNotFound
		}
		if msg.MediaType != "image" {
			return nil, gatewayError(415, "THUMBNAIL_UNSUPPORTED", "only image messages have thumbnails")
		}
		_, _, data, err = s.MediaFile(ctx, actor, deviceID, chatJID, messageID, connectionID)
		if err != nil {
			return nil, err
		}
	}
	thumb, err := makeThumbnail(data)
	if err != nil {
		return nil, err
	}
	s.thumbPut(key, thumb)
	return thumb, nil
}

func (s *InboxService) thumbGet(key string) *ImageThumbnail {
	s.thumbMu.Lock()
	defer s.thumbMu.Unlock()
	e, ok := s.thumbCache[key]
	if !ok || time.Now().After(e.expiresAt) {
		if ok {
			delete(s.thumbCache, key)
			s.thumbBytes -= e.size
		}
		return nil
	}
	return e.thumb
}

func (s *InboxService) thumbPut(key string, thumb *ImageThumbnail) {
	s.thumbMu.Lock()
	defer s.thumbMu.Unlock()
	size := int64(len(thumb.Data))
	if old, ok := s.thumbCache[key]; ok {
		s.thumbBytes -= old.size
	}
	s.thumbSeq++
	s.thumbCache[key] = &thumbEntry{thumb: thumb, size: size, expiresAt: time.Now().Add(thumbTTL), seq: s.thumbSeq}
	s.thumbBytes += size
	for (len(s.thumbCache) > thumbMaxEntries || s.thumbBytes > thumbMaxBytes) && len(s.thumbCache) > 0 {
		var oldestKey string
		var oldestSeq uint64 = ^uint64(0)
		for k, e := range s.thumbCache {
			if e.seq < oldestSeq {
				oldestSeq, oldestKey = e.seq, k
			}
		}
		s.thumbBytes -= s.thumbCache[oldestKey].size
		delete(s.thumbCache, oldestKey)
	}
}

// makeThumbnail decodes an image and scales it to fit inside
// 320x320 (no enlargement) as JPEG q72. Supported: jpeg/png/webp/
// gif/bmp. EXIF rotation is skipped (no EXIF dep in the module) and
// AVIF is unsupported (Lite supports it via sharp) — both are
// recorded gaps, and an unsupported type is 415.
func makeThumbnail(data []byte) (*ImageThumbnail, error) {
	format := sniffImageFormat(data)
	var img image.Image
	var err error
	switch format {
	case "jpeg", "png", "gif":
		img, _, err = image.Decode(bytes.NewReader(data))
	case "webp":
		img, err = webp.Decode(bytes.NewReader(data))
	case "bmp":
		img, err = bmp.Decode(bytes.NewReader(data))
	default:
		return nil, gatewayError(415, "THUMBNAIL_UNSUPPORTED", "unsupported image type for thumbnail")
	}
	if err != nil {
		return nil, gatewayError(415, "THUMBNAIL_UNSUPPORTED", "image could not be decoded for thumbnail")
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, gatewayError(415, "THUMBNAIL_UNSUPPORTED", "image has no pixels")
	}
	scale := 1.0
	if w > thumbMaxDimension || h > thumbMaxDimension {
		sw := float64(thumbMaxDimension) / float64(w)
		sh := float64(thumbMaxDimension) / float64(h)
		scale = sw
		if sh < sw {
			scale = sh
		}
	}
	nw := int(float64(w)*scale + 0.5)
	nh := int(float64(h)*scale + 0.5)
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: thumbJPEGQuality}); err != nil {
		return nil, err
	}
	return &ImageThumbnail{ContentType: "image/jpeg", Width: nw, Height: nh, Data: buf.Bytes()}, nil
}

// sniffImageFormat returns the image format by magic bytes.
func sniffImageFormat(data []byte) string {
	if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff {
		return "jpeg"
	}
	if len(data) >= 8 && data[0] == 0x89 && data[1] == 'P' && data[2] == 'N' && data[3] == 'G' {
		return "png"
	}
	if len(data) >= 6 && data[0] == 'G' && data[1] == 'I' && data[2] == 'F' && data[3] == '8' {
		return "gif"
	}
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "webp"
	}
	if len(data) >= 2 && data[0] == 'B' && data[1] == 'M' {
		return "bmp"
	}
	return ""
}

// --- Avatars ---

const (
	avatarOKTTL   = 24 * time.Hour
	avatarNoneTTL = time.Hour
)

// Avatar returns one JID's avatar (contentType, bytes, found, err).
// status@broadcast never has one. Results are cached in
// contact_avatars (24h for a hit, 1h for a miss); force skips the
// cache read. A missing avatar is (found=false, err=nil) — the route
// answers 204.
func (s *InboxService) Avatar(ctx context.Context, actor *store.SessionUser, deviceID, jid, connectionID string, force bool) (ct string, data []byte, found bool, err error) {
	// PR26 (D27, proven live): the embedded avatar fetch reaches
	// GOWA's MustLogin, which PANICS ErrNotConnected for a
	// disconnected device; Fiber's recover turned it into an auth
	// error and the Lite http interceptor logged the
	// operator out of the inbox. A missing avatar is never an error
	// (or a panic) to the caller.
	defer func() {
		if r := recover(); r != nil {
			if authErr, ok := r.(pkgError.DeviceStateError); ok &&
				(authErr == pkgError.ErrNotConnected || authErr == pkgError.ErrNotLoggedIn) {
				ct, data, found, err = "", nil, false, nil
				return
			}
			panic(r)
		}
	}()
	if jid == "status@broadcast" {
		return "", nil, false, nil
	}
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return "", nil, false, err
	}
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		// PR26 (D27): an unresolvable/disconnected device is "no
		// avatar", never an error — a 401 here made the Lite http
		// interceptor log the operator out of the inbox. Cross-tenant
		// devices answer the same 204, leaking nothing.
		return "", nil, false, nil
	}
	// Grant parity PR-C: an in-tenant device outside the caller's
	// grant (or a nil actor) answers the same 204 as cross-tenant
	// — fail closed with no data and no existence signal, keeping
	// the D27 never-an-error avatar contract instead of the 403
	// every other surface returns.
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return "", nil, false, nil
	}
	now := time.Now().UTC()
	if !force {
		if cached, err := s.st.GetCachedAvatar(ctx, tenantID, target.ConnectionID, target.StorageID, jid); err == nil {
			ttl := avatarOKTTL
			if cached.Status == "none" {
				ttl = avatarNoneTTL
			}
			if now.Before(cached.UpdatedAt.Add(ttl)) {
				if cached.Status == "ok" {
					return cached.ContentType, cached.Image, true, nil
				}
				return "", nil, false, nil
			}
		}
	}
	var avatarURL string
	if target.Embedded {
		ct, data, err = s.avatarFetch(ctx, target.StorageID, jid)
	} else {
		var resp struct {
			URL string `json:"url"`
		}
		if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/user/avatar",
			map[string]string{"phone": jid}, nil, &resp, target.GatewayID); err != nil {
			// S9: a remote no-avatar answers 404 on the gateway;
			// that is a miss (cached below, route answers 204),
			// never an error to the UI — same rule as the embedded
			// path. Any other remote failure is also "no avatar"
			// for this call, just not cached as a miss.
			var gwErr *GatewayError
			if errors.As(err, &gwErr) && gwErr.Status == http.StatusNotFound {
				err = ErrAvatarNotSet
			}
			if errors.Is(err, ErrAvatarNotSet) {
				_ = s.st.UpsertCachedAvatar(ctx, tenantID, &store.CachedAvatar{
					ConnectionID: target.ConnectionID, DeviceID: target.StorageID, JID: jid,
					Status: "none", UpdatedAt: now,
				})
			}
			return "", nil, false, nil
		}
		avatarURL = resp.URL
		if avatarURL == "" {
			err = ErrAvatarNotSet
		} else {
			ct, data, err = FetchPublicImage(ctx, avatarURL)
		}
	}
	if err != nil {
		// A missing avatar is cached as a 1h miss (never an error to
		// the caller); a fetch failure is not cached.
		if errors.Is(err, ErrAvatarNotSet) {
			_ = s.st.UpsertCachedAvatar(ctx, tenantID, &store.CachedAvatar{
				ConnectionID: target.ConnectionID, DeviceID: target.StorageID, JID: jid,
				AvatarURL: avatarURL, Status: "none", UpdatedAt: now,
			})
		}
		return "", nil, false, nil
	}
	_ = s.st.UpsertCachedAvatar(ctx, tenantID, &store.CachedAvatar{
		ConnectionID: target.ConnectionID, DeviceID: target.StorageID, JID: jid,
		AvatarURL: avatarURL, Image: data, ContentType: ct, Status: "ok", UpdatedAt: now,
	})
	return ct, data, true, nil
}

// ErrAvatarNotSet is the sentinel an avatar fetcher returns when the
// JID simply has no avatar (as opposed to a fetch failure, which is
// not cached as a miss).
var ErrAvatarNotSet = errors.New("avatar not set")

// --- SSRF-safe public image fetch ---

const (
	publicFetchTimeout  = 15 * time.Second
	publicFetchMaxBody  = 16 << 20 // 16 MiB
	publicFetchMaxRedir = 3
)

// FetchPublicImage fetches an image URL that came from a third party
// (an avatar CDN URL): http(s) only, public IPs only (Lite's
// assertPublicHttpUrl), at most 3 redirects, 16 MiB cap, 15s timeout.
// Exported so the embedded avatar fetcher wiring in cmd/rest.go can
// reuse the same guard.
func FetchPublicImage(ctx context.Context, rawURL string) (string, []byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", nil, &ValidationError{Msg: "not a public http(s) image URL"}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if !isPublicIP(ip) {
					return nil, &ValidationError{Msg: "image host does not resolve to a public address"}
				}
			}
			if len(ips) == 0 {
				return nil, &ValidationError{Msg: "image host did not resolve"}
			}
			// Dial the validated IP directly (no second lookup).
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
		},
		TLSHandshakeTimeout: 10 * time.Second,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   publicFetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= publicFetchMaxRedir {
				return errors.New("too many redirects fetching image")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Accept", "image/*")
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", nil, gatewayError(502, "GOWA_HTTP_ERROR", fmt.Sprintf("image fetch answered %d", resp.StatusCode))
	}
	if resp.ContentLength > publicFetchMaxBody {
		return "", nil, &ValidationError{Msg: "image exceeds the 16 MiB fetch limit"}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, publicFetchMaxBody+1))
	if err != nil {
		return "", nil, err
	}
	if int64(len(data)) > publicFetchMaxBody {
		return "", nil, &ValidationError{Msg: "image exceeds the 16 MiB fetch limit"}
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/octet-stream"
	}
	return ct, data, nil
}

// isPublicIP rejects loopback, private, link-local, multicast and
// unspecified addresses (both families, incl. CGNAT 100.64/10).
func isPublicIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsPrivate() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return false // CGNAT 100.64.0.0/10
		}
		if v4[0] == 192 && v4[1] == 0 && v4[2] == 0 {
			return false // 192.0.0.0/24 (incl. 192.0.0.170/171)
		}
		if v4[0] == 198 && (v4[1] == 18 || v4[1] == 19) {
			return false // benchmarking 198.18.0.0/15
		}
	}
	return true
}

// readMediaFile reads downloaded media through mediastore so
// S3-stored files (MEDIA_STORAGE=s3) resolve from the bucket when
// they are not on local disk (Instinct #218 blocker). Local files
// keep working exactly as before (mediastore checks disk first).
func readMediaFile(ctx context.Context, filePath string) ([]byte, error) {
	f, err := mediastore.OpenMedia(ctx, filePath)
	if err != nil {
		// OpenMedia confines to the downloaded-media tree; a
		// local path outside it (legacy/test layouts) reads
		// directly from disk as before.
		if errors.Is(err, fs.ErrInvalid) {
			return os.ReadFile(filePath)
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}
