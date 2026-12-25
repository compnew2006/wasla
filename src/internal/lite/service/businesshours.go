// Business hours + away replies (PR13): Lite's per-device business
// hours, windows CRUD and the delayed away reply (Gowa-Lite @ 0814ff8,
// server/routes/business-hours.ts + server/services/business-hours-service.ts
// + server/db/business-hours-repo.ts + shared/business-hours.ts).
//
// Enforcement point (Lite server/ws-bridge/upstream-relay.ts:591,
// maybeScheduleBusinessHoursReply): the hook runs for every 1:1
// inbound MESSAGE frame AFTER the message was persisted (WS and
// webhook alike). The Go equivalent is EventIngest.Ingest
// (service/events.go), which both the whatsmeow sink and the webhook
// receiver flow through — see HandleIngestEvent below; registerLiteAPI
// wires it as ingest.BusinessHoursHook. The service itself never
// blocks a send: outside hours it only schedules a delayed away
// reply, exactly like Lite.
//
// Timezone: windows are evaluated in the device's utc_offset_min
// (Lite shared/business-hours.ts toLocalParts — a fixed minute
// offset from UTC, NOT a named zone; DEFAULT_UTC_OFFSET_MIN is 180,
// Riyadh). No server-timezone or device-timezone reading exists in
// Lite, and none is added here.
//
// Fail-silent rule (Lite shared/business-hours.ts): a broken config
// — empty windows, or any invalid window — reads as INSIDE hours, so
// a bad config can never spam every customer. The same rule applies
// at fire time: a reply whose world changed (disabled, back inside
// hours, agent replied since) is cancelled, never sent.
//
// Tenancy (spec D15/R-T4): settings are tenant-owned; the device is
// resolved first (DeviceService.ResolveDevice — cross-tenant → 404),
// and rows are keyed by the RESOLVED connection, never by the raw
// request value. The away-reply tables carry tenant_id NOT NULL
// (migration 011); the pending row's own tenant scopes the fire path.
package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
)

// Defaults (Lite shared/business-hours.ts).
const (
	// DefaultUTCOffsetMin is Lite's DEFAULT_UTC_OFFSET_MIN (Riyadh).
	DefaultUTCOffsetMin = 180
	// DefaultMinDelayMin / DefaultMaxDelayMin are Lite's
	// DEFAULT_MIN_DELAY_MIN / DEFAULT_MAX_DELAY_MIN.
	DefaultMinDelayMin = 2
	DefaultMaxDelayMin = 5
	// DefaultAwayMessage is Lite's DEFAULT_AWAY_MESSAGE ({open_time}
	// is rendered at send time).
	DefaultAwayMessage = "أهلاً بيك في مكتبة الأركان المثالية، إحنا حاليًا خارج مواعيد العمل، وهنفتح {open_time} وهنرد عليك أول ما نفتح."
	// MaxAwayMessages is Lite's away-messages cap (1-4 variants).
	MaxAwayMessages = 4
	// MaxAwayMessageRunes is Lite's per-variant cap (1000 chars).
	MaxAwayMessageRunes = 1000
	// MaxBusinessHourWindows is Lite's windows cap (14).
	MaxBusinessHourWindows = 14
	// MinUTCOffsetMin / MaxUTCOffsetMin bound utc_offset_min (Lite
	// businessHoursUpdateSchema: -720..840).
	MinUTCOffsetMin = -720
	MaxUTCOffsetMin = 840
	// MaxDelayMin bounds min/max_delay_min (Lite: 0..60 minutes).
	MaxDelayMin = 60
)

// DefaultBusinessHoursWindows is the library's real hours (Lite
// DEFAULT_BUSINESS_WINDOWS): Sat–Thu 08:00–15:00 and 16:00–24:00,
// Friday 16:00–24:00 — the 15:00–16:00 break stays closed. The
// negative ids are Lite's defaultBusinessHoursSettings marker for
// never-saved rows (-(index+1)).
func DefaultBusinessHoursWindows() []store.BusinessHourWindow {
	return []store.BusinessHourWindow{
		{ID: -1, Days: []int{6, 0, 1, 2, 3, 4}, StartTime: "08:00", EndTime: "15:00"},
		{ID: -2, Days: []int{6, 0, 1, 2, 3, 4}, StartTime: "16:00", EndTime: "24:00"},
		{ID: -3, Days: []int{5}, StartTime: "16:00", EndTime: "24:00"},
	}
}

// --- pure rules (Lite shared/business-hours.ts) ---

var hhmmRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// parseHHMM parses "HH:MM" to minutes since midnight. "24:00" parses
// to 1440 (valid only as a window end). Anything else is -1, ok=false.
func parseHHMM(value string) (int, bool) {
	if value == "24:00" {
		return 1440, true
	}
	m := hhmmRe.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return -1, false
	}
	h, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(value[strings.Index(value, ":")+1:])
	return h*60 + min, true
}

// isValidBusinessWindow is Lite's isValidBusinessWindow: non-empty
// unique days 0..6, start HH:MM (never 24:00), end HH:MM or 24:00,
// start != end.
func isValidBusinessWindow(w store.BusinessHourWindow) bool {
	if len(w.Days) == 0 {
		return false
	}
	seen := map[int]bool{}
	for _, d := range w.Days {
		if d < 0 || d > 6 || seen[d] {
			return false
		}
		seen[d] = true
	}
	start, ok := parseHHMM(w.StartTime)
	if !ok || start < 0 || start > 1439 {
		return false
	}
	end, ok := parseHHMM(w.EndTime)
	if !ok || end < 1 || end > 1440 {
		return false
	}
	return start != end
}

func toLocalParts(nowMs int64, utcOffsetMin int) (day int, minutes int) {
	local := time.UnixMilli(nowMs + int64(utcOffsetMin)*60_000).UTC()
	return int(local.Weekday()), local.Hour()*60 + local.Minute()
}

// IsWithinBusinessHours is Lite's isWithinBusinessHours: empty or
// broken windows read as inside hours (fail-silent). Days use JS
// getDay() numbering (0 = Sunday). Overnight windows (start > end)
// cover [start, 24:00) on their days and [00:00, end) the next day.
func IsWithinBusinessHours(windows []store.BusinessHourWindow, now time.Time, utcOffsetMin int) bool {
	if len(windows) == 0 {
		return true
	}
	nowMs := now.UnixMilli()
	day, minutes := toLocalParts(nowMs, utcOffsetMin)
	prevDay := (day + 6) % 7
	for _, w := range windows {
		if !isValidBusinessWindow(w) {
			return true
		}
		start, _ := parseHHMM(w.StartTime)
		end, _ := parseHHMM(w.EndTime)
		if start < end {
			if containsDay(w.Days, day) && minutes >= start && minutes < end {
				return true
			}
		} else {
			if containsDay(w.Days, day) && minutes >= start {
				return true
			}
			if containsDay(w.Days, prevDay) && minutes < end {
				return true
			}
		}
	}
	return false
}

func containsDay(days []int, day int) bool {
	for _, d := range days {
		if d == day {
			return true
		}
	}
	return false
}

var arabicWeekdays = []string{"الأحد", "الاثنين", "الثلاثاء", "الأربعاء", "الخميس", "الجمعة", "السبت"}

// formatOpenTimeLabel renders an opening time the way Lite's
// formatOpenTimeLabel does (ar-EG, latin digits, 12-hour): "4:00 م"
// today, "السبت 4:00 م" on another day.
func formatOpenTimeLabel(atMs int64, utcOffsetMin int, nowMs int64) string {
	open := time.UnixMilli(atMs + int64(utcOffsetMin)*60_000).UTC()
	now := time.UnixMilli(nowMs + int64(utcOffsetMin)*60_000).UTC()
	h := open.Hour()
	suffix := "ص"
	if h >= 12 {
		suffix = "م"
	}
	h12 := h % 12
	if h12 == 0 {
		h12 = 12
	}
	t := fmt.Sprintf("%d:%02d %s", h12, open.Minute(), suffix)
	if open.Year() == now.Year() && open.YearDay() == now.YearDay() {
		return t
	}
	return arabicWeekdays[open.Weekday()] + " " + t
}

// NextOpeningTime is Lite's nextOpeningTime: the next window start
// after now, with its label. No valid window → ok=false.
func NextOpeningTime(windows []store.BusinessHourWindow, now time.Time, utcOffsetMin int) (atMs int64, label string, ok bool) {
	if len(windows) == 0 {
		return 0, "", false
	}
	nowMs := now.UnixMilli()
	for _, w := range windows {
		if !isValidBusinessWindow(w) {
			return 0, "", false
		}
	}
	localMs := nowMs + int64(utcOffsetMin)*60_000
	local := time.UnixMilli(localMs).UTC()
	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC).UnixMilli()
	var best *int64
	for dayOffset := 0; dayOffset < 8; dayOffset++ {
		dayMidnight := midnight + int64(dayOffset)*86_400_000
		dayOfWeek := int(time.UnixMilli(dayMidnight).UTC().Weekday())
		for _, w := range windows {
			if !containsDay(w.Days, dayOfWeek) {
				continue
			}
			start, _ := parseHHMM(w.StartTime)
			candidate := dayMidnight + int64(start)*60_000 - int64(utcOffsetMin)*60_000
			if candidate > nowMs && (best == nil || candidate < *best) {
				c := candidate
				best = &c
			}
		}
	}
	if best == nil {
		return 0, "", false
	}
	return *best, formatOpenTimeLabel(*best, utcOffsetMin, nowMs), true
}

type dayInterval struct{ start, end int }

func dayIntervals(w store.BusinessHourWindow) map[int][]dayInterval {
	out := map[int][]dayInterval{}
	add := func(day int, iv dayInterval) { out[day] = append(out[day], iv) }
	start, _ := parseHHMM(w.StartTime)
	end, _ := parseHHMM(w.EndTime)
	for _, day := range w.Days {
		if start < end {
			add(day, dayInterval{start, end})
		} else {
			add(day, dayInterval{start, 1440})
			add((day+1)%7, dayInterval{0, end})
		}
	}
	return out
}

// windowsOverlap is Lite's windowsOverlap: true when two (individually
// valid) windows cover a common minute.
func windowsOverlap(a, b store.BusinessHourWindow) bool {
	if !isValidBusinessWindow(a) || !isValidBusinessWindow(b) {
		return false
	}
	aDays, bDays := dayIntervals(a), dayIntervals(b)
	for day, aList := range aDays {
		bList, ok := bDays[day]
		if !ok {
			continue
		}
		for _, x := range aList {
			for _, y := range bList {
				if x.start < y.end && y.start < x.end {
					return true
				}
			}
		}
	}
	return false
}

// pickVariantIndex is Lite's pickVariantIndex: uniform pick that never
// repeats the last variant sent to the same customer (when more than
// one variant exists). lastVariantIdx -1 means nothing sent yet.
func pickVariantIndex(variantCount, lastVariantIdx int, random func() float64) int {
	if variantCount <= 1 {
		return 0
	}
	if lastVariantIdx < 0 || lastVariantIdx >= variantCount {
		return int(random() * float64(variantCount))
	}
	picked := int(random() * float64(variantCount-1))
	if picked >= lastVariantIdx {
		return picked + 1
	}
	return picked
}

// sampleDelayMs is Lite's sampleDelayMs: uniform random delay in
// [minDelayMin, maxDelayMin] minutes, in ms.
func sampleDelayMs(minDelayMin, maxDelayMin int, random func() float64) int64 {
	min := minDelayMin
	if min < 0 {
		min = 0
	}
	max := maxDelayMin
	if max < min {
		max = min
	}
	return int64(math.Round((float64(min) + random()*float64(max-min)) * 60_000))
}

// renderAwayMessage renders {open_time} into an away-message variant.
func renderAwayMessage(template, openTimeLabel string) string {
	return strings.ReplaceAll(template, "{open_time}", openTimeLabel)
}

// --- service ---

// AwayReplyOutcome is FirePendingAwayReply's result (Lite
// AwayReplyOutcome).
type AwayReplyOutcome string

const (
	// AwayReplySent: the reply went out.
	AwayReplySent AwayReplyOutcome = "sent"
	// AwayReplyCancelled: the world changed (disabled / inside hours /
	// agent replied) — the pending row was dropped, nothing sent.
	AwayReplyCancelled AwayReplyOutcome = "cancelled"
	// AwayReplyFailed: the send (or the persist after it) failed —
	// the pending row was dropped with no retry queue, like Lite.
	AwayReplyFailed AwayReplyOutcome = "failed"
	// AwayReplyGone: the pending row was already gone.
	AwayReplyGone AwayReplyOutcome = "gone"
)

// AwayReplySender sends one away reply. The sender persists the sent
// message as a from-me cached message (SendService.SendSystemText
// does this in cacheSentText); the service does not cache again. The
// idempotency key is "away-reply-<pending id>", so a retried fire
// never double-sends.
type AwayReplySender interface {
	SendAwayReply(ctx context.Context, tenantID, connectionID, deviceID, jid, text, idempotencyKey string) (messageID string, err error)
}

// SendServiceAwayReplySender adapts *SendService to AwayReplySender.
// The send runs under the owning tenant (no session exists on the
// fire path) with user id 0 — the system sender: Lite's server-side
// send has no user either, and sent_message_idempotency.user_id
// carries no foreign key. It must not run the user-send inbox
// policy, which loads user 0 and fails not-found (S4), and since
// round 20 it goes through SendAwayReplyText: exact-pair
// resolution bound to the pending row's stored
// (connection_id, device_id), so the sender can never substitute
// another pair for the one the device-pause watcher checked; the
// R15 existing-chat verification is kept.
type SendServiceAwayReplySender struct{ Send *SendService }

// SendAwayReply implements AwayReplySender.
func (a SendServiceAwayReplySender) SendAwayReply(ctx context.Context, tenantID, connectionID, deviceID, jid, text, idempotencyKey string) (string, error) {
	res, err := a.Send.SendAwayReplyText(WithTenant(ctx, tenantID, false), deviceID, jid, connectionID, text, idempotencyKey)
	if err != nil {
		return "", err
	}
	return res.MessageID, nil
}

// InboundAwayReply is one inbound 1:1 message offered to the
// away-reply hook (Lite InboundMessageInput, minus the fields the Go
// ingest path already owns: internal JIDs are resolved from the
// device mapping). DeviceOwnJID carries the event's device id
// (storage JID on the sink path, possibly an alias on the webhook
// path): an additional own-device guard only — the GetDeviceTenant
// check still runs after it.
type InboundAwayReply struct {
	DeviceID     string
	ChatJID      string
	SenderJID    string
	ConnectionID string
	// DeviceOwnJID, when known, is compared against the sender.
	DeviceOwnJID string
	// IsFromMe is the sink-derived flag (Lite gatewayIsFromMe).
	IsFromMe bool
	// EventTimestampMs is the inbound event's timestamp (Lite
	// eventTimestampMs): a late event for a deleted chat is dropped
	// before any write; an absent one reads as 0, i.e. late.
	EventTimestampMs int64
}

// BusinessHoursService serves Lite business hours + away replies for
// one tenant (HTTP path) and for the ingest hook (system path, where
// the tenant comes from the device mapping, not a session).
type BusinessHoursService struct {
	st      *store.Store
	devices *DeviceService
	sender  AwayReplySender
	hub     ws.Broadcaster

	now  func() time.Time
	rand func() float64

	mu     sync.Mutex
	timers map[int64]*time.Timer
}

// BusinessHoursOption tunes a BusinessHoursService.
type BusinessHoursOption func(*BusinessHoursService)

// WithBusinessHoursNow injects the clock (tests; defaults to time.Now).
func WithBusinessHoursNow(now func() time.Time) BusinessHoursOption {
	return func(s *BusinessHoursService) { s.now = now }
}

// WithBusinessHoursRand injects the random source (tests; defaults to
// math/rand's global source via time-seeded rand.Float64 — see
// NewBusinessHoursService).
func WithBusinessHoursRand(rand func() float64) BusinessHoursOption {
	return func(s *BusinessHoursService) { s.rand = rand }
}

// NewBusinessHoursService builds the service. sender may be nil only
// in tests that never fire; hub may be nil (no WS broadcast).
func NewBusinessHoursService(st *store.Store, devices *DeviceService, sender AwayReplySender, hub ws.Broadcaster, opts ...BusinessHoursOption) *BusinessHoursService {
	s := &BusinessHoursService{
		st: st, devices: devices, sender: sender, hub: hub,
		now:    time.Now,
		rand:   defaultBusinessHoursRand,
		timers: map[int64]*time.Timer{},
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// defaultBusinessHoursRand is the production random source (Go 1.20+
// auto-seeds the global source).
func defaultBusinessHoursRand() float64 { return rand.Float64() }

// tenantForBusinessHours resolves the caller's tenant. The platform
// super-admin owns no tenant and is denied here (fail closed, like
// LifecycleService — over HTTP the RequirePermission gate denies it
// first anyway).
func (s *BusinessHoursService) tenantForBusinessHours(ctx context.Context) (string, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return "", err
	}
	if isSuper {
		return "", store.ErrNotFound
	}
	return tenantID, nil
}

// resolveBusinessHoursDevice resolves the device for a settings call:
// tenant-scoped (cross-tenant → 404) and returns the RESOLVED
// connection id the rows must be keyed by.
func (s *BusinessHoursService) resolveBusinessHoursDevice(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) (connID, storageID string, err error) {
	// Grant parity PR-C: tenancy first (cross-tenant → 404), then
	// the device grant (ungranted → 403 DEVICE_FORBIDDEN, nil
	// actor fails closed, no supervisor bypass).
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return "", "", err
	}
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return "", "", err
	}
	return target.ConnectionID, target.StorageID, nil
}

func defaultBusinessHoursSettings(deviceID string) *store.BusinessHoursSettings {
	return &store.BusinessHoursSettings{
		DeviceID: deviceID, Enabled: false,
		UTCOffsetMin: DefaultUTCOffsetMin,
		AwayMessages: []string{DefaultAwayMessage},
		MinDelayMin:  DefaultMinDelayMin, MaxDelayMin: DefaultMaxDelayMin,
		Windows: DefaultBusinessHoursWindows(),
	}
}

// GetSettings returns one device's settings (Lite
// getBusinessHoursSettings): the library defaults for a device with
// no saved row.
func (s *BusinessHoursService) GetSettings(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) (*store.BusinessHoursSettings, error) {
	tenantID, err := s.tenantForBusinessHours(ctx)
	if err != nil {
		return nil, err
	}
	connID, storageID, err := s.resolveBusinessHoursDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	settings, err := s.st.GetBusinessHoursSettings(ctx, tenantID, connID, storageID)
	if errors.Is(err, store.ErrNotFound) {
		return defaultBusinessHoursSettings(storageID), nil
	}
	if err != nil {
		return nil, err
	}
	return settings, nil
}

// validateBusinessHoursInput applies Lite's businessHoursUpdateSchema
// (validation/schemas.ts:282-326): offset -720..840; 1-4 variants of
// 1..1000 chars; delays 0..60, min <= max; at most 14 windows, each
// valid, no two overlapping (windowsOverlap).
func validateBusinessHoursInput(in store.BusinessHoursSettingsInput) (store.BusinessHoursSettingsInput, error) {
	if in.UTCOffsetMin < MinUTCOffsetMin || in.UTCOffsetMin > MaxUTCOffsetMin {
		return in, &ValidationError{Msg: "utc_offset_min must be between -720 and 840 minutes"}
	}
	if len(in.AwayMessages) < 1 || len(in.AwayMessages) > MaxAwayMessages {
		return in, &ValidationError{Msg: "at least 1 and at most 4 away message variants are required"}
	}
	clean := make([]string, 0, len(in.AwayMessages))
	for _, v := range in.AwayMessages {
		v = strings.TrimSpace(v)
		if v == "" || utf8.RuneCountInString(v) > MaxAwayMessageRunes {
			return in, &ValidationError{Msg: "away message variants must be 1..1000 characters"}
		}
		clean = append(clean, v)
	}
	in.AwayMessages = clean
	if in.MinDelayMin < 0 || in.MinDelayMin > MaxDelayMin ||
		in.MaxDelayMin < 0 || in.MaxDelayMin > MaxDelayMin {
		return in, &ValidationError{Msg: "delays must be between 0 and 60 minutes"}
	}
	if in.MinDelayMin > in.MaxDelayMin {
		return in, &ValidationError{Msg: "min_delay_min must not exceed max_delay_min"}
	}
	if len(in.Windows) > MaxBusinessHourWindows {
		return in, &ValidationError{Msg: "at most 14 windows are allowed"}
	}
	for _, w := range in.Windows {
		if !isValidBusinessWindow(w) {
			return in, &ValidationError{Msg: "invalid business hour window"}
		}
	}
	for i := 0; i < len(in.Windows); i++ {
		for j := i + 1; j < len(in.Windows); j++ {
			if windowsOverlap(in.Windows[i], in.Windows[j]) {
				return in, &ValidationError{Msg: "business hour windows must not overlap"}
			}
		}
	}
	return in, nil
}

// UpdateSettings saves the full settings object (Lite
// upsertBusinessHoursSettings): the window list is replaced.
func (s *BusinessHoursService) UpdateSettings(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string, in store.BusinessHoursSettingsInput) (*store.BusinessHoursSettings, error) {
	tenantID, err := s.tenantForBusinessHours(ctx)
	if err != nil {
		return nil, err
	}
	connID, storageID, err := s.resolveBusinessHoursDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	in, err = validateBusinessHoursInput(in)
	if err != nil {
		return nil, err
	}
	return s.st.UpsertBusinessHoursSettings(ctx, tenantID, connID, storageID, in)
}

// --- enforcement (Lite business-hours-service.ts) ---

// MaybeScheduleAwayReply is Lite's maybeScheduleAwayReply: the inbound
// hook. It schedules one delayed away reply when ALL of these hold:
// 1:1 inbound (not a group/newsletter/status, not from the device
// itself, not an internal library number, not a blocked chat), the
// device has business hours enabled, the message arrived outside
// every window, and no reply was sent/scheduled for this customer in
// the last 12h. Anything else returns (nil, nil) — fail-silent, like
// Lite: an unexpected error only logs, it never blocks ingestion.
func (s *BusinessHoursService) MaybeScheduleAwayReply(ctx context.Context, tenantID string, in InboundAwayReply) (*store.PendingAwayReply, error) {
	deviceID := strings.TrimSpace(in.DeviceID)
	chatJID := normalizeWhatsAppJID(strings.TrimSpace(in.ChatJID))
	senderJID := normalizeWhatsAppJID(strings.TrimSpace(in.SenderJID))
	if deviceID == "" || chatJID == "" || senderJID == "" {
		return nil, nil
	}
	if !isLifecycleChat(chatJID) {
		return nil, nil
	}
	if in.IsFromMe {
		return nil, nil
	}
	if own := normalizeWhatsAppJID(strings.TrimSpace(in.DeviceOwnJID)); own != "" && own == senderJID {
		return nil, nil
	}
	connID := strings.TrimSpace(in.ConnectionID)
	// Hot-path gate first (profile 2026-12-25): when business hours
	// are disabled for this device (the default) or the message
	// arrived inside a window, no away reply can schedule, so the
	// expiry/internal-number/tombstone/blocked/suppression checks
	// below would be pure cost on every inbound DM. The outcome is
	// identical; only error visibility for those checks changes,
	// and the hook is fail-silent by contract. When the gate passes,
	// every check still runs before the claim, in the same order.
	gate, err := s.st.GetBusinessHoursGate(ctx, tenantID, connID, deviceID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil // never configured: defaults are disabled
	}
	if err != nil {
		return nil, err
	}
	if !gate.Enabled {
		return nil, nil
	}
	now := s.now()
	nowMs := now.UnixMilli()
	// Broken config (incl. an empty windows list) reads as inside
	// hours, so it schedules nothing.
	if IsWithinBusinessHours(gate.Windows, now, gate.UTCOffsetMin) {
		return nil, nil
	}
	// F-9 full stop: inbound to an expired tenant schedules no
	// away reply (fail-silent, like every other skip here).
	if err := checkTenantNotExpired(ctx, s.st, tenantID); err != nil {
		return nil, nil
	}
	// An internal library number never gets a reply: the sender JID
	// resolves to a mapped device (any tenant — the mapping is the
	// library's own device list).
	if _, err := s.st.GetDeviceTenant(ctx, senderJID); err == nil {
		return nil, nil
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	// A late inbound message for a deleted chat must not schedule an
	// away reply (Lite re-review round 3, fix 1) — the guard runs
	// before claimPendingAwayReply, i.e. before any write.
	deleted, err := s.st.GetDeletedChat(ctx, tenantID, connID, deviceID, chatJID)
	if err == nil {
		if in.EventTimestampMs <= deleted.DeletedAtMs {
			return nil, nil
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	blocked, err := s.st.IsChatBlocked(ctx, tenantID, connID, deviceID, chatJID)
	if err != nil {
		return nil, err
	}
	if blocked {
		return nil, nil
	}
	// A Blast STOP (opt-out / pending / tombstone / file outbox)
	// never gets an away reply, even for a later non-STOP message.
	// Identity is canonical (round 4): a LID chat resolves through
	// linked/cached phone pairs, and a STOP durable only in the
	// file outbox blocks exactly like a DB STOP.
	// Consistent read (round 6): file -> DB -> file sandwich
	// under the shared identity expansion, so a STOP durable
	// only in the outbox under a linked LID blocks the phone
	// chat (and vice versa), a STOP replaying file -> DB during
	// this check is seen by at least one side, and an
	// unreadable/corrupt outbox propagates as an error — never
	// read as "no STOP" and never schedules the reply.
	// Round 19 (owner decision 2026-12-19 18:46 Cairo: the Blast
	// device pause covers ALL away replies): the check is the
	// watcher's combined predicate — recipient suppression OR the
	// unresolved/ambiguous-STOP device pause scoped to THIS
	// device (history-only STOPs included, round 18) — so while
	// the device is paused no customer gets an away reply from
	// it, not only the STOP recipient.
	if suppressed, err := blastWatcherSuppressedConsistent(ctx, s.st, tenantID,
		blastPhoneFromChatJID(chatJID), chatJID, connID, deviceID); err != nil {
		return nil, err
	} else if suppressed {
		return nil, nil
	}
	delayMs := sampleDelayMs(gate.MinDelayMin, gate.MaxDelayMin, s.rand)
	pending, err := s.st.ClaimPendingAwayReply(ctx, tenantID, connID, deviceID, chatJID, nowMs+delayMs, nowMs)
	if err != nil {
		return nil, err
	}
	if pending == nil {
		return nil, nil
	}
	s.armPending(pending, delayMs)
	return pending, nil
}

func (s *BusinessHoursService) armPending(pending *store.PendingAwayReply, delayMs int64) {
	if delayMs < 0 {
		delayMs = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.timers[pending.ID]; ok {
		old.Stop()
	}
	id := pending.ID
	s.timers[id] = time.AfterFunc(time.Duration(delayMs)*time.Millisecond, func() {
		runBackgroundTick("away-reply", func() {
			_, _ = s.FirePendingAwayReply(context.Background(), id)
		})
	})
}

func (s *BusinessHoursService) disarmPending(pendingID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.timers[pendingID]; ok {
		t.Stop()
		delete(s.timers, pendingID)
	}
}

// Stop disarms every armed away-reply timer (server shutdown).
func (s *BusinessHoursService) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, t := range s.timers {
		t.Stop()
		delete(s.timers, id)
	}
}

// cancelPending drops a pending row and reports it cancelled.
// Round 20: a delete failure is NOT swallowed — it returns
// AwayReplyFailed with the error. The row was already claimed
// for this fire, so even if it survives it can never re-arm or
// re-fire (fail-closed, no silent reschedule).
func (s *BusinessHoursService) cancelPending(ctx context.Context, tenantID string, pendingID int64) (AwayReplyOutcome, error) {
	if _, err := s.st.DeletePendingAwayReply(ctx, tenantID, pendingID); err != nil {
		log.Printf("[business-hours] delete pending reply %d failed (claimed, will not reschedule): %v", pendingID, err)
		return AwayReplyFailed, err
	}
	return AwayReplyCancelled, nil
}

// finishPending deletes the claimed pending row after a terminal
// outcome and reports that outcome; a delete failure downgrades
// to AwayReplyFailed with the error visible (round 20). The
// claim already prevents any reschedule/resend either way.
func (s *BusinessHoursService) finishPending(ctx context.Context, tenantID string, pendingID int64, outcome AwayReplyOutcome) (AwayReplyOutcome, error) {
	if _, err := s.st.DeletePendingAwayReply(ctx, tenantID, pendingID); err != nil {
		log.Printf("[business-hours] delete pending reply %d failed (claimed, will not reschedule): %v", pendingID, err)
		return AwayReplyFailed, err
	}
	return outcome, nil
}

// FirePendingAwayReply is Lite's firePendingAwayReply: re-check the
// world at send time (settings still enabled, still outside hours, no
// agent reply since scheduling), render {open_time} fresh, pick a
// variant that is not the last one sent to this customer, send via
// the gateway, update the log and delete the pending row. Any failure
// deletes the pending row with no retry queue.
func (s *BusinessHoursService) FirePendingAwayReply(ctx context.Context, pendingID int64) (AwayReplyOutcome, error) {
	s.disarmPending(pendingID) // the timer already fired; a no-op then
	pending, err := s.st.GetPendingAwayReply(ctx, pendingID)
	if errors.Is(err, store.ErrNotFound) {
		return AwayReplyGone, nil
	}
	if err != nil {
		return AwayReplyFailed, err
	}
	tenantID, connID := pending.TenantID, pending.ConnectionID
	// Round 20 (Instinct on #290): claim the row durably BEFORE
	// any decision/send. Exactly one fire wins; a claimed row is
	// never re-armed on restart and never re-fired, so a delete
	// failure later in this fire cannot reschedule the reply.
	// A claim failure fails closed: nothing sends.
	claimed, err := s.st.ClaimPendingAwayReplyForFire(ctx, tenantID, pendingID, s.now().UnixMilli())
	if err != nil {
		log.Printf("[business-hours] claim pending reply %d failed, not sending: %v", pendingID, err)
		return AwayReplyFailed, err
	}
	if !claimed {
		return AwayReplyGone, nil
	}
	// F-9 full stop: a reply armed before expiry never fires after
	// it — drop the pending row, send nothing.
	if err := checkTenantNotExpired(ctx, s.st, tenantID); err != nil {
		return s.cancelPending(ctx, tenantID, pendingID)
	}
	// Blast STOP after scheduling withdraws the reply: the pending
	// row is deleted at STOP-record time, and this fire-time
	// re-check is the backstop if that withdrawal raced/failed.
	// Consistent read (round 6) at fire time: file -> DB ->
	// file sandwich under the shared LID identity expansion, so
	// a file-only STOP cancels the reply and a STOP replaying
	// file -> DB during this check cannot slip between reads.
	// An unreadable/corrupt outbox also cancels (fail-closed, no
	// send) AND propagates the error so the failure is visible,
	// never a silent send.
	// Round 19 (owner decision 2026-12-19 18:46 Cairo): the same
	// combined predicate as scheduling — recipient suppression OR
	// the Blast device pause scoped to this device — so a pause
	// that appeared after scheduling withdraws every pending away
	// reply from the device at fire time.
	if suppressed, err := blastWatcherSuppressedConsistent(ctx, s.st, tenantID,
		blastPhoneFromChatJID(pending.JID), pending.JID, connID, pending.DeviceID); err != nil {
		if _, derr := s.st.DeletePendingAwayReply(ctx, tenantID, pendingID); derr != nil {
			log.Printf("[business-hours] delete pending reply %d failed (claimed, will not reschedule): %v", pendingID, derr)
		}
		return AwayReplyFailed, err
	} else if suppressed {
		return s.cancelPending(ctx, tenantID, pendingID)
	}
	settings, err := s.st.GetBusinessHoursSettings(ctx, tenantID, connID, pending.DeviceID)
	if errors.Is(err, store.ErrNotFound) {
		settings = defaultBusinessHoursSettings(pending.DeviceID)
	} else if err != nil {
		return AwayReplyFailed, err
	}
	if !settings.Enabled {
		return s.cancelPending(ctx, tenantID, pendingID)
	}
	now := s.now()
	nowMs := now.UnixMilli()
	if IsWithinBusinessHours(settings.Windows, now, settings.UTCOffsetMin) {
		return s.cancelPending(ctx, tenantID, pendingID)
	}
	replied, err := s.st.HasOutgoingMessageSince(ctx, tenantID, connID, pending.DeviceID, pending.JID, pending.CreatedAt)
	if err != nil {
		return AwayReplyFailed, err
	}
	if replied {
		return s.cancelPending(ctx, tenantID, pendingID)
	}
	_, label, ok := NextOpeningTime(settings.Windows, now, settings.UTCOffsetMin)
	if !ok {
		return s.cancelPending(ctx, tenantID, pendingID)
	}
	lastVariant := -1
	if log, err := s.st.GetAwayReplyLog(ctx, tenantID, connID, pending.DeviceID, pending.JID); err == nil {
		lastVariant = log.LastVariantIdx
	} else if !errors.Is(err, store.ErrNotFound) {
		return AwayReplyFailed, err
	}
	variantIdx := pickVariantIndex(len(settings.AwayMessages), lastVariant, s.rand)
	text := renderAwayMessage(settings.AwayMessages[variantIdx], label)
	if s.sender == nil {
		log.Printf("[business-hours] no sender wired, dropping pending reply %d", pendingID)
		return s.finishPending(ctx, tenantID, pendingID, AwayReplyFailed)
	}
	// Mid-call watcher (round 19, owner decision 2026-12-19 18:46
	// Cairo): poll the same combined suppression predicate during
	// the gateway call, exactly like the Blast engine watcher —
	// a STOP or device pause landing mid-call (incl. ambiguity
	// appearing over a history-only STOP) cancels the send
	// context so a context-honoring sender aborts before
	// dispatch. Honest limit: cancellation is REQUESTED; a
	// request already dispatched to the gateway cannot be
	// guaranteed recalled. The pending row is dropped either way
	// and never retried (the idempotency key also prevents a
	// double send), so the worst case is that one
	// already-dispatched reply. A sender that ignores
	// cancellation and reports success is recorded as sent.
	sendCtx, cancelSend := context.WithCancel(ctx)
	watcherDone := make(chan struct{})
	go s.watchAwayReply(sendCtx, cancelSend, tenantID, connID, pending, watcherDone)
	messageID, err := s.sender.SendAwayReply(sendCtx, tenantID, connID, pending.DeviceID, pending.JID, text,
		"away-reply-"+strconv.FormatInt(pending.ID, 10))
	cancelledMidCall := sendCtx.Err() != nil && ctx.Err() == nil
	cancelSend()
	<-watcherDone
	if err != nil {
		if cancelledMidCall {
			log.Printf("[business-hours] away reply %d cancelled mid-call (STOP/device pause), not retried", pendingID)
			return s.finishPending(ctx, tenantID, pendingID, AwayReplyCancelled)
		}
		log.Printf("[business-hours] send failed, dropping pending reply %d: %v", pendingID, err)
		return s.finishPending(ctx, tenantID, pendingID, AwayReplyFailed)
	}
	if strings.TrimSpace(messageID) == "" {
		messageID = "away-reply-" + strconv.FormatInt(pending.ID, 10)
	}
	// Persist the log before broadcasting (AGENTS.md): the open chat
	// updates live only after the row is durable.
	if err := s.st.UpdateAwayReplyLog(ctx, tenantID, connID, pending.DeviceID, pending.JID, nowMs, variantIdx); err != nil {
		log.Printf("[business-hours] persist after send failed: %v", err)
		if _, derr := s.st.DeletePendingAwayReply(ctx, tenantID, pendingID); derr != nil {
			log.Printf("[business-hours] delete pending reply %d failed (claimed, will not reschedule): %v", pendingID, derr)
			return AwayReplyFailed, derr
		}
		return AwayReplyFailed, nil
	}
	if _, err := s.st.DeletePendingAwayReply(ctx, tenantID, pendingID); err != nil {
		// The reply WAS sent; report the storage failure honestly
		// instead of a clean sent. The claimed row cannot resend.
		log.Printf("[business-hours] delete pending reply %d after send failed (claimed, will not resend): %v", pendingID, err)
		return AwayReplyFailed, err
	}
	if s.hub != nil {
		s.hub.Broadcast(tenantID, ws.WsEvent{
			Code: "MESSAGE", Message: "",
			DeviceID: pending.DeviceID, ConnectionID: connID,
			Result: map[string]any{
				"id": messageID, "chat_jid": pending.JID, "sender_jid": "me",
				"content": text, "timestamp": now.UTC().Format(time.RFC3339),
				"is_from_me": true, "media_type": "",
			},
		})
	}
	return AwayReplySent, nil
}

// awayReplyPollInterval is how often the mid-call away watcher
// re-checks suppression during one gateway call (same cadence as
// the Blast engine watcher).
const awayReplyPollInterval = 200 * time.Millisecond

// watchAwayReply polls the combined recipient+device-pause
// suppression predicate during one away gateway call and cancels
// the send context when it turns true or cannot be proven
// (fail-closed, like the Blast watcher). It exits when the send
// context ends (call finished or cancelled). Checks run on a
// background context so cancelling the send never poisons the
// read that triggered it.
func (s *BusinessHoursService) watchAwayReply(sendCtx context.Context, cancel context.CancelFunc,
	tenantID, connID string, pending *store.PendingAwayReply, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(awayReplyPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-sendCtx.Done():
			return
		case <-ticker.C:
			suppressed, err := blastWatcherSuppressedConsistent(context.Background(), s.st, tenantID,
				blastPhoneFromChatJID(pending.JID), pending.JID, connID, pending.DeviceID)
			if err != nil {
				if sendCtx.Err() == nil {
					log.Printf("[business-hours] suppression check during away call failed; cancelling reply (fail-closed): %v", err)
					cancel()
				}
				return
			}
			if suppressed {
				log.Printf("[business-hours] away reply %d suppressed during gateway call (STOP/device pause); cancelling", pending.ID)
				cancel()
				return
			}
		}
	}
}

// RearmPendingAwayReplies re-arms every pending row (server start):
// overdue rows fire immediately, future rows keep their remaining
// delay. Returns the armed count (Lite rearmPendingAwayReplies).
func (s *BusinessHoursService) RearmPendingAwayReplies(ctx context.Context) (int, error) {
	// Round 20: claimed rows already fired (only a delete failure
	// or crash leaves one) — clean them up, never re-arm them.
	if _, err := s.st.DeleteClaimedPendingAwayReplies(ctx); err != nil {
		log.Printf("[business-hours] claimed pending cleanup failed (rows stay claimed, never re-armed): %v", err)
	}
	pending, err := s.st.ListPendingAwayReplies(ctx)
	if err != nil {
		return 0, err
	}
	nowMs := s.now().UnixMilli()
	for _, p := range pending {
		delay := p.ScheduledAt - nowMs
		if delay < 0 {
			delay = 0
		}
		s.armPending(p, delay)
	}
	return len(pending), nil
}

// Start re-arms pending rows now and returns a stop function that
// disarms every timer (called on server shutdown — Lite
// startBusinessHoursProcessor).
func (s *BusinessHoursService) Start(ctx context.Context) func() {
	_, _ = s.RearmPendingAwayReplies(ctx)
	return s.Stop
}

// HandleIngestEvent is the EventIngest hook (Lite
// maybeScheduleBusinessHoursReply in upstream-relay.ts): called after
// a MESSAGE_RECEIVED was persisted. Fail-silent: any unexpected error
// only logs — ingestion never blocks on business hours.
func (s *BusinessHoursService) HandleIngestEvent(ctx context.Context, tenantID string, evt IngestEvent) {
	if evt.Code != "MESSAGE_RECEIVED" || evt.Message == nil {
		return
	}
	msg := evt.Message
	_, err := s.MaybeScheduleAwayReply(ctx, tenantID, InboundAwayReply{
		DeviceID: evt.DeviceID, ChatJID: evt.ChatJID, SenderJID: msg.SenderJID,
		ConnectionID: evt.ConnectionID, DeviceOwnJID: evt.DeviceID, IsFromMe: msg.IsFromMe,
		EventTimestampMs: messageTimestampMs(msg),
	})
	if err != nil {
		log.Printf("[business-hours] schedule failed: %v", err)
	}
}
