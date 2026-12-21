// Package ws is the Gowa-Lite WebSocket transport (Lite event protocol).
//
// Mirrors Lite server/ws-bridge/client-hub.ts (ClientHub) + src/lib/ws.ts
// (WsClient) + src/lib/events.ts (batch frames):
//   - upgrade at /ws with a single-use ?ticket= (consumed by the auth
//     service's ConsumeWsTicket); a bad ticket is a 401 before upgrade.
//     /ws is shared with the host (GOWA) hub, registered after this
//     one: a request with NO ticket param at all is not a Lite client
//     and falls through (c.Next) to the host handler (L-01). A
//     present-but-empty ticket (?ticket=) is a bad Lite ticket: 401,
//     never fall-through.
//   - on connect the server sends a BRIDGE_STATUS frame immediately.
//   - events are batched: a flush holding exactly one event sends it
//     unwrapped; several events go out as one WS_BATCH frame.
//     MESSAGE_REACTION bypasses the batch queue (latency-sensitive).
//   - presence: CHAT_VIEWING / CHAT_VIEWING_HEARTBEAT / CHAT_LEAVING
//     frames from the client; the server broadcasts CHAT_VIEWERS per
//     chat to that chat's viewers only.
//   - every event is tenant-scoped: a client only ever receives events
//     for its own tenant. The platform super-admin owns no tenant's
//     devices and receives no tenant events.
//   - every broadcast frame is additionally filtered per recipient
//     through ContentFilter. Grant parity (full filtering): an event
//     from a device outside the recipient's device grant is dropped
//     for that recipient entirely — metadata frames included, never
//     merely redacted. Content-bearing frames (audit L-31) that pass
//     the grant are then redacted per recipient: a plain agent
//     receives a redacted frame (content fields emptied, metadata
//     kept, so list refresh/unread still work) for chats that are
//     unassigned, assigned to someone else, or closed — the same
//     rule the chat list snippet and the messages endpoint apply. A
//     hub with no filter wired redacts content frames for everyone
//     and drops every frame for grant-restricted recipients (fail
//     closed, like PresenceChecker).
//   - the session behind the ticket is revalidated for the life of
//     the socket (audit L-11): the ticket consumer returns a
//     SessionCheck closure and the hub re-runs it every
//     RevalidateInterval, closing the socket when it fails — logout,
//     password/role/device-access change, deactivation, deletion,
//     session expiry, and tenant expiry all revoke the open socket
//     within one interval instead of never.
package ws

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"time"

	"github.com/gofiber/contrib/v3/websocket"
	"github.com/gofiber/fiber/v3"
)

// WsEvent is one Lite WS frame (Lite src/lib/events.ts WsEvent).
type WsEvent struct {
	Code         string `json:"code"`
	Message      string `json:"message"`
	Result       any    `json:"result,omitempty"`
	DeviceID     string `json:"device_id,omitempty"`
	ConnectionID string `json:"connection_id,omitempty"`
}

// WsUser is the authenticated user behind one WS connection.
type WsUser struct {
	ID           int64
	Username     string
	DisplayName  string
	TenantID     *string
	IsSuperAdmin bool
	IsActive     bool
	// SupervisorView is the chat-content supervisor flag (admin role
	// or chats:view_all), resolved once at connect by the
	// UserResolver for the L-31 content filter. Staleness is bounded
	// by L-11: a user-level role/device-access change deletes the
	// session rows, so the socket closes within one
	// RevalidateInterval and the flag is recomputed on reconnect.
	SupervisorView bool
	// AllowedDevicePairs is the user's device grant (scoped keys,
	// "::device" = bare), resolved once at connect by the
	// UserResolver for the grant-parity broadcast filter. Empty =
	// unrestricted. Same L-11 staleness bound as SupervisorView: a
	// device-access change deletes the session rows, so the socket
	// closes within one RevalidateInterval.
	AllowedDevicePairs []string
}

// BridgeConnection is one upstream connection in a BRIDGE_STATUS frame.
type BridgeConnection struct {
	ConnectionID    string   `json:"connection_id"`
	ConnectionName  string   `json:"connection_name"`
	Status          string   `json:"status"`
	UpstreamDevices []string `json:"upstream_devices"`
}

// BridgeStatus is the BRIDGE_STATUS frame payload (Lite
// src/lib/bridge-status.ts).
type BridgeStatus struct {
	Message     string
	Connections []BridgeConnection
}

// SessionCheck reports whether the session that issued a WS ticket
// is still live (audit L-11). The hub runs it once before upgrade
// and then every RevalidateInterval for the life of the socket,
// closing the socket when it returns false. A nil check fails
// closed: no check, no socket.
type SessionCheck func() bool

// TicketConsumer consumes a single-use WS ticket (AuthService.
// ConsumeWsTicket) and returns the user id it was issued for plus
// the SessionCheck bound to the issuing session.
type TicketConsumer func(ticket string) (userID int64, check SessionCheck, ok bool)

// UserResolver loads the live user behind a ticket.
type UserResolver func(ctx context.Context, userID int64) (*WsUser, error)

// StatusProvider builds the BRIDGE_STATUS payload for one user.
type StatusProvider func(ctx context.Context, user *WsUser) (BridgeStatus, error)

// PresenceChecker authorizes a presence frame: the user must be allowed
// on the device and allowed to read the chat.
type PresenceChecker func(ctx context.Context, user *WsUser, connectionID, deviceID, chatJID string) bool

// ContentFilter decides, once per broadcast frame, which recipients
// get a replacement (redacted) frame instead of the original (audit
// L-31) and which get nothing at all (grant parity: the event's
// device is outside their device grant). It receives every
// recipient of the tenant so the assignment lookup happens once per
// event, not once per recipient. A user id absent from both maps
// receives the original frame; nil maps mean nobody is filtered.
// The service layer implements it over the device-grant predicate
// plus the shared chat-content predicate; the hub only knows frame
// shapes, never the access rule.
type ContentFilter func(tenantID string, event WsEvent, recipients []*WsUser) (replacements map[int64]WsEvent, drops map[int64]bool)

// Broadcaster is what services use to fan events out to WS clients.
type Broadcaster interface {
	Broadcast(tenantID string, event WsEvent)
	BroadcastBridgeStatus()
}

// wsConn is the minimal socket surface the hub needs (same shape as
// GOWA's ui/websocket hub, so tests can use fakes).
type wsConn interface {
	WriteMessage(messageType int, data []byte) error
	SetWriteDeadline(t time.Time) error
	SetReadLimit(limit int64)
	Close() error
}

const (
	// writeTimeout bounds one socket write (Lite/GOWA hub convention).
	writeTimeout = 10 * time.Second
	// defaultFlushInterval matches Lite's WS_BATCH_FLUSH_MS.
	defaultFlushInterval = 100 * time.Millisecond
	// defaultBatchMax matches Lite's WS_BATCH_MAX_EVENTS.
	defaultBatchMax = 50
	// defaultClientQueueSize matches GOWA's ws hub send buffer.
	defaultClientQueueSize = 16
	// defaultViewerTTL matches Lite's VIEWER_TTL_MS (45s).
	defaultViewerTTL = 45 * time.Second
	// defaultPresenceSweepInterval matches Lite's 15s presence sweep.
	defaultPresenceSweepInterval = 15 * time.Second
	// defaultRevalidateInterval bounds how long a revoked session
	// keeps an open socket (audit L-11): revocation closes the
	// socket within one interval. 30s keeps the per-connection
	// session+tenant lookups negligible against a local SQLite DB.
	defaultRevalidateInterval = 30 * time.Second
	// F-16 resource bounds. Client→server frames are presence only
	// (three codes + ids, well under 1 KiB), so a 64 KiB read limit
	// is generous headroom that still stops one socket forcing an
	// unbounded allocation. Connection caps: 32 sockets per user
	// (tabs/devices/reconnect storms) and 4096 per process — past
	// either, new upgrades are refused (503 before upgrade when the
	// pre-check sees it; serveConn re-checks under the hub lock and
	// closes, so racing upgrades cannot overshoot).
	defaultReadLimit      = 64 << 10
	defaultMaxConns       = 4096
	defaultMaxConnsPerUsr = 32
)

// Hub is the Lite WS hub: ticket-authenticated, tenant-scoped,
// batching event fan-out with presence.
type Hub struct {
	consume TicketConsumer
	resolve UserResolver
	status  StatusProvider

	// Tunables (defaults above; tests shrink them).
	FlushInterval         time.Duration
	BatchMax              int
	ClientQueueSize       int
	ViewerTTL             time.Duration
	PresenceSweepInterval time.Duration
	// RevalidateInterval is the L-11 session revalidation period
	// (staleness bound for revocation on an open socket).
	RevalidateInterval time.Duration
	// MaxConns / MaxConnsPerUser are the F-16 connection caps
	// (defaults above; tests shrink them).
	MaxConns        int
	MaxConnsPerUser int
	// PresenceChecker authorizes presence frames; nil denies all.
	PresenceChecker PresenceChecker
	// ContentFilter drops ungranted-device frames and redacts
	// content-bearing frames per recipient (grant parity + L-31);
	// nil drops for grant-restricted recipients and redacts content
	// for every recipient (fail closed).
	ContentFilter ContentFilter

	mu       sync.Mutex
	clients  map[*client]struct{}
	viewers  map[presenceKey]map[*client]viewer
	stopCh   chan struct{}
	stopOnce sync.Once
}

type presenceKey struct {
	connectionID string
	deviceID     string
	chatJID      string
}

type viewer struct {
	userID      int64
	displayName string
	lastSeen    time.Time
}

// NewHub builds a hub. The three funcs decouple the hub from the auth
// and device services (no service ↔ ws import cycle).
func NewHub(consume TicketConsumer, resolve UserResolver, status StatusProvider) *Hub {
	return &Hub{
		consume:               consume,
		resolve:               resolve,
		status:                status,
		FlushInterval:         defaultFlushInterval,
		BatchMax:              defaultBatchMax,
		ClientQueueSize:       defaultClientQueueSize,
		ViewerTTL:             defaultViewerTTL,
		PresenceSweepInterval: defaultPresenceSweepInterval,
		RevalidateInterval:    defaultRevalidateInterval,
		MaxConns:              defaultMaxConns,
		MaxConnsPerUser:       defaultMaxConnsPerUsr,
		clients:               make(map[*client]struct{}),
		viewers:               make(map[presenceKey]map[*client]viewer),
		stopCh:                make(chan struct{}),
	}
}

// client is one connected socket.
type client struct {
	hub       *Hub
	conn      wsConn
	user      *WsUser
	check     SessionCheck
	tenantID  string
	send      chan []byte
	done      chan struct{}
	closeOnce sync.Once
	mu        sync.Mutex
	pending   []WsEvent
}

func (h *Hub) tenantOf(user *WsUser) string {
	if user == nil || user.IsSuperAdmin || user.TenantID == nil {
		return ""
	}
	return *user.TenantID
}

// Handler is the Fiber handler for GET /ws, shared with the host
// (GOWA) hub registered after it (L-01): only a request with the
// ticket param completely absent falls through (c.Next) to the host
// handler — answering it here shadowed the host hub entirely. A
// present ticket is Lite's, even an empty one (?ticket= / ?ticket):
// 401 on a bad one (never fall-through, so a garbage or empty ticket
// cannot reach the host socket), then the upgrade check (426 when
// the request is not a WS upgrade), then the serve loop.
func (h *Hub) Handler() fiber.Handler {
	return func(c fiber.Ctx) error {
		// Presence, not value: c.Query cannot tell ?ticket= from no
		// param (both ""), the Queries map can. Value still comes
		// from c.Query so duplicate-param handling is unchanged.
		if _, present := c.Queries()["ticket"]; !present {
			return c.Next()
		}
		ticket := c.Query("ticket")
		userID, check, ok := h.consume(ticket)
		if !ok {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"code": "UNAUTHORIZED", "message": "invalid or expired ticket",
			})
		}
		if !websocket.IsWebSocketUpgrade(c) {
			return fiber.ErrUpgradeRequired
		}
		user, err := h.resolve(c.Context(), userID)
		if err != nil || user == nil || !user.IsActive {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"code": "UNAUTHORIZED", "message": "session revoked",
			})
		}
		// L-11: the issuing session must still be live at upgrade
		// (tenant expiry included) — and a missing check fails
		// closed rather than opening an unrevocable socket.
		if check == nil || !check() {
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"code": "UNAUTHORIZED", "message": "session revoked",
			})
		}
		// F-16: refuse past the connection caps before upgrading
		// (serveConn re-checks under the lock; this pre-check keeps
		// the common refusal a clean 503 instead of a dropped socket).
		if !h.admits(user.ID) {
			return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{
				"code": "TOO_MANY_CONNECTIONS", "message": "too many live connections, retry shortly",
			})
		}
		return websocket.New(func(conn *websocket.Conn) {
			h.serveConn(conn, user, check)
		})(c)
	}
}

// admits reports whether one more socket for userID fits the F-16
// caps. A non-positive cap disables that bound (tests that build a
// Hub literally); NewHub always sets the defaults.
func (h *Hub) admits(userID int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.admitsLocked(userID)
}

func (h *Hub) admitsLocked(userID int64) bool {
	if h.MaxConns > 0 && len(h.clients) >= h.MaxConns {
		return false
	}
	if h.MaxConnsPerUser > 0 {
		n := 0
		for cl := range h.clients {
			if cl.user != nil && cl.user.ID == userID {
				n++
			}
		}
		if n >= h.MaxConnsPerUser {
			return false
		}
	}
	return true
}

// serveConn runs the read loop for one socket; the write/flush pump
// runs in its own goroutine.
func (h *Hub) serveConn(conn wsConn, user *WsUser, check SessionCheck) {
	conn.SetReadLimit(defaultReadLimit)
	cl := &client{
		hub:      h,
		conn:     conn,
		user:     user,
		check:    check,
		tenantID: h.tenantOf(user),
		send:     make(chan []byte, h.ClientQueueSize),
		done:     make(chan struct{}),
	}
	h.mu.Lock()
	if !h.admitsLocked(user.ID) {
		h.mu.Unlock()
		_ = conn.Close()
		return
	}
	h.clients[cl] = struct{}{}
	h.mu.Unlock()
	defer h.removeClient(cl)

	go cl.pump()
	// The first frame is always the bridge status (Lite client-hub.ts:
	// the status frame is sent immediately on connect).
	cl.sendStatus(h)

	for {
		_, data, err := readMessage(conn)
		if err != nil {
			return
		}
		cl.handleIncoming(data)
	}
}

// readMessage is a thin wrapper so the conn stays behind the wsConn
// interface in tests (the real conn is *websocket.Conn).
func readMessage(conn wsConn) (int, []byte, error) {
	type reader interface {
		ReadMessage() (int, []byte, error)
	}
	if r, ok := conn.(reader); ok {
		return r.ReadMessage()
	}
	return 0, nil, errNoReader
}

var errNoReader = &wsError{"connection does not support reads"}

type wsError struct{ msg string }

func (e *wsError) Error() string { return e.msg }

// pump writes queued frames, flushes the batch queue on a ticker,
// and revalidates the issuing session (audit L-11): a revoked
// session closes the socket within one RevalidateInterval, so live
// events stop instead of flowing to a logged-out/deactivated/
// tenant-expired user indefinitely. disconnect closes the conn,
// which ends serveConn's read loop and removes the client.
func (c *client) pump() {
	ticker := time.NewTicker(c.hub.FlushInterval)
	defer ticker.Stop()
	revalidate := time.NewTicker(c.hub.RevalidateInterval)
	defer revalidate.Stop()
	for {
		select {
		case data := <-c.send:
			// A frame queued before disconnect must not be written
			// after it (select would otherwise pick randomly when
			// both cases are ready).
			select {
			case <-c.done:
				return
			default:
			}
			if !c.write(data) {
				return
			}
		case <-ticker.C:
			c.flushPending()
		case <-revalidate.C:
			if c.check == nil || !c.check() {
				c.disconnect()
				return
			}
		case <-c.done:
			return
		}
	}
}

func (c *client) write(data []byte) bool {
	if err := c.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		c.disconnect()
		return false
	}
	if err := c.conn.WriteMessage(websocket.TextMessage, data); err != nil {
		c.disconnect()
		return false
	}
	return true
}

// enqueue puts a serialized frame on the send channel; a slow client
// whose buffer is full is disconnected (never blocks the hub).
func (c *client) enqueue(data []byte) {
	select {
	case c.send <- data:
	default:
		c.disconnect()
	}
}

func (c *client) disconnect() {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

// flushPending sends the queued events: one event unwrapped, several
// as a single WS_BATCH frame (Lite expandWsBatchFrame).
func (c *client) flushPending() {
	c.mu.Lock()
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	if len(pending) == 1 {
		c.enqueue(mustMarshal(pending[0]))
		return
	}
	c.enqueue(mustMarshal(WsEvent{
		Code:    "WS_BATCH",
		Message: "",
		Result:  map[string]any{"events": pending},
	}))
}

// sendNow flushes any pending events first (so a latency-sensitive
// frame never overtakes earlier events), then sends the event
// immediately.
func (c *client) sendNow(event WsEvent) {
	c.flushPending()
	c.enqueue(mustMarshal(event))
}

// sendStatus recomputes the bridge status for this client and sends
// it immediately.
func (c *client) sendStatus(h *Hub) {
	if h.status == nil {
		return
	}
	st, err := h.status(context.Background(), c.user)
	if err != nil {
		return
	}
	c.sendNow(WsEvent{
		Code:    "BRIDGE_STATUS",
		Message: st.Message,
		Result: map[string]any{
			"upstream_connections": statusConnections(st.Connections),
		},
	})
}

func statusConnections(conns []BridgeConnection) []map[string]any {
	out := make([]map[string]any, 0, len(conns))
	for _, cn := range conns {
		devices := cn.UpstreamDevices
		if devices == nil {
			devices = []string{}
		}
		out = append(out, map[string]any{
			"connection_id":    cn.ConnectionID,
			"connection_name":  cn.ConnectionName,
			"status":           cn.Status,
			"upstream_devices": devices,
		})
	}
	return out
}

func mustMarshal(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		return []byte(`{"code":"INTERNAL_ERROR","message":"marshal failed"}`)
	}
	return data
}

// contentEventCodes are the broadcast frames that carry chat
// content (audit L-31 inventory). Every other broadcast frame is
// metadata-only by construction: MESSAGE_REVOKED /
// CONVERSATION_NOTE_UPDATED / CHAT_UPDATED / SCHEDULE_UPDATED carry
// ids and an action, DEVICE_* carry no chat, BRIDGE_STATUS and
// CHAT_VIEWERS never go through Broadcast. MESSAGE is the
// business-hours away reply (full text); CHAT_LIFECYCLE_UPDATED
// carries the lifecycle event's free-text note.
var contentEventCodes = map[string]bool{
	"MESSAGE_RECEIVED":       true,
	"MESSAGE_EDITED":         true,
	"MESSAGE":                true,
	"MESSAGE_REACTION":       true,
	"CHAT_LIFECYCLE_UPDATED": true,
}

// IsContentEvent reports whether a frame code carries chat content
// and must pass the L-31 per-recipient filter.
func IsContentEvent(code string) bool { return contentEventCodes[code] }

// RedactContentEvent returns a copy of a content-bearing frame with
// the content fields emptied and content_redacted/redaction_reason
// set, preserving the metadata the UI needs to refresh the chat
// list and unread counts (chat, message id, timestamp, sender,
// media type). The Lite UI already understands this shape:
// extractWsIncomingMessage refuses to patch a content_redacted
// frame (falling back to query invalidation) and notifications
// blank the body. The original event and its result map are never
// mutated — other recipients may still get the full frame.
func RedactContentEvent(event WsEvent, reason string) WsEvent {
	result, ok := event.Result.(map[string]any)
	if !ok {
		// No map payload to scrub: drop the payload entirely
		// rather than risk leaking an unrecognized shape.
		event.Result = map[string]any{
			"content_redacted": true,
			"redaction_reason": reason,
		}
		return event
	}
	redacted := make(map[string]any, len(result)+2)
	for k, v := range result {
		redacted[k] = v
	}
	switch event.Code {
	case "MESSAGE_REACTION":
		redacted["emoji"] = ""
		redacted["sender_display_name"] = ""
	case "CHAT_LIFECYCLE_UPDATED":
		// The assignment summary stays (the UI's lifecycle map and
		// list tabs need status/assignee); only the event's
		// free-text note is content, mirroring GetLifecycle.
		if ev, present := redacted["event"]; present {
			redacted["event"] = blankNoteField(ev)
		}
	default: // MESSAGE_RECEIVED / MESSAGE_EDITED / MESSAGE
		redacted["content"] = ""
		redacted["agent_display_name"] = ""
		redacted["filename"] = ""
		redacted["url"] = ""
		redacted["file_length"] = 0
		delete(redacted, "context_metadata")
	}
	redacted["content_redacted"] = true
	redacted["redaction_reason"] = reason
	event.Result = redacted
	return event
}

// blankNoteField copies a lifecycle-event payload with its Note
// blanked. The service broadcasts the store struct (or a map in
// tests); the hub cannot import the store, so the copy is made
// structurally. An unrecognized shape is dropped to nil — fail
// closed, never pass an unscrubbed payload through.
func blankNoteField(ev any) any {
	if ev == nil {
		return nil
	}
	if m, ok := ev.(map[string]any); ok {
		cp := make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
		cp["note"] = ""
		return cp
	}
	v := reflect.ValueOf(ev)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return nil
	}
	cp := reflect.New(v.Type())
	cp.Elem().Set(v)
	note := cp.Elem().FieldByName("Note")
	if !note.IsValid() || note.Kind() != reflect.String || !note.CanSet() {
		return nil
	}
	note.SetString("")
	return cp.Interface()
}

// Broadcast delivers an event to every connected client of the owning
// tenant. MESSAGE_REACTION bypasses the batch queue (Lite: reactions
// are latency-sensitive); other events accumulate for the flush.
// Every frame passes the ContentFilter once for the whole recipient
// set: grant parity drops ungranted-device events per recipient
// (metadata frames included), L-31 redacts content per recipient.
// With no filter wired, content is redacted for everyone and every
// frame is dropped for grant-restricted recipients — the hub cannot
// evaluate a grant it was never given the predicate for (fail
// closed).
func (h *Hub) Broadcast(tenantID string, event WsEvent) {
	h.mu.Lock()
	targets := make([]*client, 0, len(h.clients))
	for cl := range h.clients {
		if cl.tenantID != "" && cl.tenantID == tenantID {
			targets = append(targets, cl)
		}
	}
	h.mu.Unlock()
	var replacements map[int64]WsEvent
	var drops map[int64]bool
	if len(targets) > 0 {
		if h.ContentFilter == nil {
			drops = make(map[int64]bool, len(targets))
			for _, cl := range targets {
				if len(cl.user.AllowedDevicePairs) > 0 {
					drops[cl.user.ID] = true
				}
			}
			if IsContentEvent(event.Code) {
				redacted := RedactContentEvent(event, "pending")
				replacements = make(map[int64]WsEvent, len(targets))
				for _, cl := range targets {
					replacements[cl.user.ID] = redacted
				}
			}
		} else {
			recipients := make([]*WsUser, 0, len(targets))
			for _, cl := range targets {
				recipients = append(recipients, cl.user)
			}
			replacements, drops = h.ContentFilter(tenantID, event, recipients)
		}
	}
	for _, cl := range targets {
		if drops[cl.user.ID] {
			continue
		}
		frame := event
		if r, ok := replacements[cl.user.ID]; ok {
			frame = r
		}
		if frame.Code == "MESSAGE_REACTION" {
			cl.sendNow(frame)
			continue
		}
		cl.mu.Lock()
		cl.pending = append(cl.pending, frame)
		flush := len(cl.pending) >= h.BatchMax
		cl.mu.Unlock()
		if flush {
			cl.flushPending()
		}
	}
}

// BroadcastBridgeStatus re-sends the bridge status frame to every
// connected client (e.g. after a connection state transition).
func (h *Hub) BroadcastBridgeStatus() {
	h.mu.Lock()
	targets := make([]*client, 0, len(h.clients))
	for cl := range h.clients {
		targets = append(targets, cl)
	}
	h.mu.Unlock()
	for _, cl := range targets {
		cl.sendStatus(h)
	}
}

// ClientCount returns the number of connected sockets.
func (h *Hub) ClientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// Stop closes every client socket. The presence sweep runs lazily on
// each presence change instead of a background goroutine, so there is
// no sweeper to stop.
func (h *Hub) Stop() {
	h.stopOnce.Do(func() { close(h.stopCh) })
	h.mu.Lock()
	targets := make([]*client, 0, len(h.clients))
	for cl := range h.clients {
		targets = append(targets, cl)
	}
	h.mu.Unlock()
	for _, cl := range targets {
		cl.disconnect()
	}
}

func (h *Hub) removeClient(cl *client) {
	h.mu.Lock()
	delete(h.clients, cl)
	// Drop the client's viewer entries; re-broadcast the affected
	// chats' viewer lists.
	var keys []presenceKey
	for key, set := range h.viewers {
		if _, ok := set[cl]; ok {
			delete(set, cl)
			keys = append(keys, key)
			if len(set) == 0 {
				delete(h.viewers, key)
			}
		}
	}
	h.mu.Unlock()
	cl.disconnect()
	for _, key := range keys {
		h.broadcastViewers(key)
	}
}

// --- Presence ---

type presenceFrame struct {
	Code         string `json:"code"`
	DeviceID     string `json:"device_id"`
	ChatJID      string `json:"chat_jid"`
	ConnectionID string `json:"connection_id"`
}

// handleIncoming handles one client→server frame. Only the three
// presence codes are accepted; anything else is silently ignored
// (Lite client-hub.ts).
func (c *client) handleIncoming(data []byte) {
	var frame presenceFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		return
	}
	switch frame.Code {
	case "CHAT_VIEWING", "CHAT_VIEWING_HEARTBEAT", "CHAT_LEAVING":
	default:
		return
	}
	h := c.hub
	// I1: a nil checker denies the frame (fail closed, matching the
	// field comment) — presence without a wired checker is never
	// accepted.
	if h.PresenceChecker == nil || !h.PresenceChecker(context.Background(), c.user, frame.ConnectionID, frame.DeviceID, frame.ChatJID) {
		return
	}
	key := presenceKey{connectionID: frame.ConnectionID, deviceID: frame.DeviceID, chatJID: frame.ChatJID}
	h.mu.Lock()
	if frame.Code == "CHAT_LEAVING" {
		if set, ok := h.viewers[key]; ok {
			delete(set, c)
			if len(set) == 0 {
				delete(h.viewers, key)
			}
		}
	} else {
		set, ok := h.viewers[key]
		if !ok {
			set = make(map[*client]viewer)
			h.viewers[key] = set
		}
		set[c] = viewer{userID: c.user.ID, displayName: c.user.DisplayName, lastSeen: time.Now()}
	}
	h.mu.Unlock()
	h.sweepViewers(key)
	h.broadcastViewers(key)
}

// sweepViewers drops viewers past the TTL for one chat (Lite's 15s
// presence sweep, done lazily on each presence change).
func (h *Hub) sweepViewers(key presenceKey) {
	h.mu.Lock()
	defer h.mu.Unlock()
	set, ok := h.viewers[key]
	if !ok {
		return
	}
	cutoff := time.Now().Add(-h.ViewerTTL)
	for cl, v := range set {
		if v.lastSeen.Before(cutoff) {
			delete(set, cl)
		}
	}
	if len(set) == 0 {
		delete(h.viewers, key)
	}
}

// broadcastViewers sends the CHAT_VIEWERS frame for one chat to that
// chat's viewers only.
func (h *Hub) broadcastViewers(key presenceKey) {
	h.mu.Lock()
	set, ok := h.viewers[key]
	if !ok {
		// No viewers left: still tell the (now empty) audience — the
		// only audience is the leaver, who is gone, so nothing to send.
		h.mu.Unlock()
		return
	}
	viewers := make([]map[string]any, 0, len(set))
	targets := make([]*client, 0, len(set))
	for cl, v := range set {
		viewers = append(viewers, map[string]any{
			"user_id":      v.userID,
			"display_name": v.displayName,
		})
		targets = append(targets, cl)
	}
	h.mu.Unlock()
	event := WsEvent{
		Code:     "CHAT_VIEWERS",
		DeviceID: key.deviceID,
		Result: map[string]any{
			"device_id":     key.deviceID,
			"chat_jid":      key.chatJID,
			"connection_id": key.connectionID,
			"viewers":       viewers,
		},
	}
	if key.connectionID != "" {
		event.ConnectionID = key.connectionID
	}
	for _, cl := range targets {
		cl.sendNow(event)
	}
}
