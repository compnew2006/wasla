package service

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/blaststop"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Restricted Blast (owner decision 2026-12-19): bulk sending inside
// Lite only, gated per plan, hard-capped, opt-in/opt-out enforced.
//
// Deliberate boundaries:
//   - The upstream /send/blasts surface is NOT exposed (F-1); this
//     engine is Lite-owned and sends through the dedicated
//     SendService.SendBlastText path with a stable per-recipient
//     idempotency key "blast:<recipient_id>". A blast send does
//     not open or assign a conversation as an agent would (no
//     inbox policy, no claim, no read-state: userID 0), but it is
//     cached as a from-me message like every system send. An
//     opted-in recipient may have no prior conversation on the
//     device, so SendBlastText — callable only by this engine,
//     after its plan/cap/opt-in/opt-out/blocked gates — skips ONLY
//     the embedded existing-chat verification (R15) and may start
//     a new chat; tenant-from-context, expired-tenant refusal,
//     tenant-scoped device resolution, idempotency and
//     outcome-unknown terminality are unchanged. User sends and
//     the other system sends (rating prompt, away reply) keep the
//     R15 check.
//   - Blast is OFF unless the tenant's plan enables it with positive
//     caps. A blast cap of 0 means FORBIDDEN, never unlimited — the
//     opposite of the quota columns. Hard ceilings below bound even
//     a misconfigured plan.
//   - OPT-IN POLICY (explicit, round 3): every recipient needs
//     recorded opt-in evidence in the CSV (source + timestamp, not
//     in the future); opt-outs (manual or inbound keyword) and the
//     lifecycle block list are re-checked at preview, at creation,
//     and again inside the atomic final send decision. HONEST
//     LIMIT: the CSV opt-in is an UPLOADER ATTESTATION — it is NOT
//     independent proof of consent, and nothing here can make it
//     one. What the code does enforce, as auditable evidence per
//     attestation: non-empty non-generic source, the attested
//     instant, the uploader (recorded_by), the upload instant, the
//     tenant, the device PAIR it was uploaded for, and the SHA-256
//     of the exact CSV row (blast_opt_ins, migration 024).
//     Timestamp rules: RFC3339 keeps its offset; a date with no
//     hour (YYYY-MM-DD) is 00:00 in the TENANT timezone. The last
//     STOP always wins EXCEPT against a consent attestation
//     STRICTLY newer than the stop instant — so a STOP later the
//     same day beats a date-only attestation that day, and only a
//     timestamped consent after the STOP re-opens the recipient.
//     STOP instants are the original message times, so a
//     redelivered old STOP never re-blocks past a newer
//     attestation/lift, while a STOP newer than the lift blocks.
//   - PREVIEW PROOF (round 3): creation requires a server-issued
//     preview_token. POST /preview accepts the full draft
//     (scheduled_at + interval_seconds included) and computes the
//     draft hash server-side from (tenant_id, device pair,
//     template, csv_text, scheduled_at, interval_seconds), stores
//     the proof record (token hashed, tenant, actor, schedule,
//     interval, 30-minute expiry), and creation refuses with 409
//     PREVIEW_STALE when the token is missing, expired, another
//     tenant's/actor's, or ANY bound field changed since preview
//     — scheduling and pacing included.
//   - DEVICE PAIR (round 3): a sender is the pair (connection_id,
//     device_id=storage id); GET /devices returns the pair, and
//     preview/create verify ownership of exactly that pair (the
//     same storage id on two connections is two senders). Absent
//     or empty connection_id is the documented backward-compatible
//     form meaning EMBEDDED ONLY — it never guesses a remote
//     connection; a remote sender must send its pair.
//   - FEATURE GATE (separate activation lock, Instinct 2026-12-19
//     on #258): Blast is not merely default-off. The environment
//     gate LITE_BLAST_FEATURE_GATE is LOCKED unless set to exactly
//     "open". While locked: the platform plan API refuses to save
//     blast_enabled=true for any plan (BLAST_GATE_LOCKED), campaign
//     creation refuses, status reports enabled=false +
//     gate_locked=true, and the engine pauses/refuses even if a
//     stored plan row is somehow enabled. Opening the gate is an
//     OPERATIONS decision taken only after external review
//     acceptance (Instinct re-review) — never a plan toggle, never
//     a tenant action. Tests open it explicitly via t.Setenv.
//   - Blast authority is PLATFORM SUPER-ADMIN ONLY (migration 023,
//     Instinct round 2 on #259): no tenant role — not even the
//     tenant system admin — may use Blast, blast:* keys no longer
//     exist in the catalog or on any role, and there is no
//     delegation. Management lives under /api/admin/blast/*
//     (RequireSuperAdmin) with an explicit tenant_id per request;
//     the tenant surface /api/blast/* refuses everyone with 403.
//     This service re-verifies the actor is an active super-admin
//     in the DB on every operation (never a stale session claim),
//     and the engine re-verifies the campaign creator the same way
//     before every send: creator logout does NOT stop a campaign,
//     creator deactivation/demotion/deletion pauses it (audited).
//   - A send ATTEMPT consumes the daily cap even when it fails; the
//     reservation is never refunded.
//   - DEVICE PAIR FIXED TO EXECUTION (round 4): the campaign stores
//     (connection_id, device_id) and the engine live-resolves
//     exactly that pair before every decision; SendBlastText
//     re-resolves the same exact pair. If the pair disappears the
//     campaign pauses audited (device_pair_gone) with zero sends —
//     it never substitutes a remote gateway or another connection
//     holding the same storage id, and there is no automatic
//     resume/migration: resume re-authorizes the same pair.
//   - STOP FILE MERGED READ (round 4): a STOP durable only in the
//     file outbox (DB replay failing) blocks preview/create, the
//     engine decision/recheck/watcher, and away replies exactly
//     like a DB STOP, under the same identity expansion and
//     last-STOP-wins timing. A crash-truncated partial last line
//     is quarantined to a .corrupt sidecar; valid entries apply.
//   - STOP TIMING POLICY (round 4): a missing/invalid/future
//     message timestamp is treated as the RECEIPT time, so a fresh
//     STOP blocks; the same STOP event redelivered/replayed later
//     (same fingerprint) keeps its first recorded instant and
//     cannot flip a documented newer opt-in/lift — only a new STOP
//     event with a newer time can.
//   - STOP OUTBOX READ ERRORS (round 5): a missing outbox file is
//     "no file STOPs" (normal); a file that exists but cannot be
//     read completely (permission/directory/I/O/partial read) or
//     holds a corrupt/unquarantined-partial line is an explicit
//     ErrBlastStopOutboxUnreadable on EVERY decision path
//     (preview/create, engine decision/recheck/watcher, away
//     schedule/fire, opt-out removal) — never read as empty.
//   - ATOMIC RE-AUTHORIZATION (round 5): the super-admin role is
//     re-verified INSIDE the write transaction for campaign
//     creation, preview proof and campaign transitions, and the
//     idempotent replay / concurrent-conflict return re-authorizes
//     in one BEGIN IMMEDIATE transaction with a read-only device
//     resolution — a demotion landing during the request writes
//     nothing and refuses the return.
//   - FIRST STOP INSTANT WINS (round 5): the same STOP event
//     (fingerprint) keeps its earliest instant across the file
//     outbox and the DB combined, whichever copy lands second and
//     whichever identity key (phone/LID) each copy resolved to; a
//     later receipt stamp never outranks consent documented after
//     the first instant. File-STOP checks resolve identity through
//     the same BlastIdentityKeys expansion as DB checks on every
//     path, so a file-only STOP under a linked LID blocks
//     preview/create/send/watcher/away/removal identically.
//   - CANCEL/RECOVERY LIMITS (round 4, restated round 7):
//     pause/cancel/STOP before dispatch prevents the call; a
//     request already handed to the gateway CANNOT be withdrawn
//     or recalled — mid-call cancellation only helps if the
//     sender honors its context before dispatch, and the
//     outcome is then unknown (outcome_unknown, never resent),
//     including when the mid-call failure is a STOP-outbox
//     open/read filesystem error rather than corrupt content.
//     Crash recovery is lease-bound and outcome-terminal; intent
//     with no outcome record fails closed. See blast_engine.go.
//   - DEVICE PAUSE COVERS AWAY REPLIES (round 19, owner decision
//     2026-12-19 18:46 Cairo): while a device is paused by an
//     unresolved/ambiguous STOP identity (history-only STOPs
//     included, round 18), NO away reply is scheduled, fired, or
//     left running mid-call from that device — for any customer,
//     not only the STOP recipient. Away schedule/fire/mid-call
//     use the watcher's combined recipient+device-pause
//     predicate; mid-call cancellation is requested from a
//     context-honoring sender and a request already dispatched
//     to the gateway cannot be guaranteed recalled (pending row
//     dropped, never retried).
//   - NON-CANONICAL STOP IDENTITY (round 7): a STOP record that
//     is well-formed JSON but whose identity key cannot be
//     canonicalized is corrupt and fail-closed on every read/
//     check path (explicit ErrBlastStopOutboxUnreadable, replay
//     keeps it unresolved) — never read past while blocking no
//     recipient; the store likewise refuses to record one.

const (
	// Hard ceilings: no plan may exceed these, whatever the admin UI
	// or API is asked to store.
	BlastHardCapDeviceDaily        = 500
	BlastHardCapTenantDaily        = 2000
	BlastHardCapCampaignRecipients = 500
	BlastMinIntervalSeconds        = 30
	BlastMaxIntervalSeconds        = 3600
	BlastDefaultIntervalSeconds    = 60
	BlastMaxTemplateRunes          = 4096
	BlastMaxCSVBytes               = 1 << 20 // 1 MiB
	BlastMaxCSVRows                = 5000
	blastMaxJitterSeconds          = 15
	blastSendingLease              = 5 * time.Minute
	blastEngineTick                = 2 * time.Second
	blastMaxSkipsPerTick           = 100
	blastPreviewSampleSize         = 5
	// No excluded-rows cap: preview returns EVERY excluded row's
	// reason (bounded by BlastMaxCSVRows), never a silent first-N.
)

// Blast errors mapped by the handler to stable codes.
var (
	// ErrBlastNotEnabled: the tenant's plan does not enable Blast
	// (403 BLAST_NOT_ENABLED).
	ErrBlastNotEnabled = errors.New("lite blast: blast is not enabled on this plan")
	// ErrBlastIdempotencyConflict: same key, different content
	// (409 IDEMPOTENCY_KEY_CONFLICT).
	ErrBlastIdempotencyConflict = errors.New("lite blast: idempotency key belongs to a different campaign")
	// ErrBlastInvalidTransition: pause/resume/cancel from a status
	// that does not allow it (409 BLAST_INVALID_TRANSITION).
	ErrBlastInvalidTransition = errors.New("lite blast: campaign status does not allow this transition")
	// ErrBlastGateLocked: the LITE_BLAST_FEATURE_GATE activation
	// lock is closed (403 BLAST_GATE_LOCKED). Saving an enabled
	// plan, creating a campaign, and engine sends all refuse.
	ErrBlastGateLocked = errors.New("lite blast: blast feature gate is locked (LITE_BLAST_FEATURE_GATE)")
	// ErrBlastPreviewStale: creation without a live server preview
	// proof for exactly this draft (409 PREVIEW_STALE) — missing,
	// expired, another tenant's/actor's, or draft changed.
	ErrBlastPreviewStale = errors.New("lite blast: preview is stale or missing; preview the draft again")
	// ErrBlastStopOutboxUnresolved: a durable STOP file record
	// could not be applied to the DB (503 BLAST_STOP_OUTBOX_UNRESOLVED).
	// Fail-closed: no preview/create/send decision succeeds while
	// suppression state is not provably complete.
	ErrBlastStopOutboxUnresolved = errors.New("lite blast: a recorded STOP could not be applied yet; decisions are paused until it lands")
)

const (
	// BlastPreviewTTL bounds a preview proof's life.
	BlastPreviewTTL = 30 * time.Minute
)

// BlastFeatureGateEnv is the activation-lock environment variable.
const BlastFeatureGateEnv = "LITE_BLAST_FEATURE_GATE"

// BlastFeatureGateOpen reports whether the activation lock is
// open. Only the exact value "open" opens it; unset/anything else
// is locked. Read on every call so operations can lock instantly
// by restarting with the variable removed (and tests can toggle).
func BlastFeatureGateOpen() bool {
	return strings.TrimSpace(os.Getenv(BlastFeatureGateEnv)) == "open"
}

// validateBlastPlan enforces the restricted-Blast plan rules. Caps
// may be stored while disabled (pre-configuration), but they must
// always be internally consistent and inside the hard ceilings;
// enabling requires all three caps positive.
func validateBlastPlan(p *store.Plan) error {
	if p.BlastDailyCapPerDevice < 0 || p.BlastDailyCapTenant < 0 ||
		p.BlastMaxRecipientsPerCampaign < 0 {
		return &ValidationError{Msg: "blast caps must not be negative"}
	}
	if p.BlastDailyCapPerDevice > BlastHardCapDeviceDaily {
		return &ValidationError{Msg: fmt.Sprintf(
			"blast_daily_cap_per_device must not exceed %d", BlastHardCapDeviceDaily)}
	}
	if p.BlastDailyCapTenant > BlastHardCapTenantDaily {
		return &ValidationError{Msg: fmt.Sprintf(
			"blast_daily_cap_tenant must not exceed %d", BlastHardCapTenantDaily)}
	}
	if p.BlastMaxRecipientsPerCampaign > BlastHardCapCampaignRecipients {
		return &ValidationError{Msg: fmt.Sprintf(
			"blast_max_recipients_per_campaign must not exceed %d", BlastHardCapCampaignRecipients)}
	}
	if p.BlastEnabled && !BlastFeatureGateOpen() {
		// Activation lock: no plan may be saved enabled while the
		// feature gate is locked, whoever asks.
		return ErrBlastGateLocked
	}
	if p.BlastEnabled {
		// Cap 0 = forbidden (see file header): an enabled plan with
		// a zero cap would be a contradiction, so refuse to store it.
		if p.BlastDailyCapPerDevice == 0 || p.BlastDailyCapTenant == 0 ||
			p.BlastMaxRecipientsPerCampaign == 0 {
			return &ValidationError{Msg: "blast_enabled requires blast_daily_cap_per_device, " +
				"blast_daily_cap_tenant and blast_max_recipients_per_campaign all greater than 0"}
		}
	}
	if p.BlastDailyCapTenant > 0 && p.BlastDailyCapPerDevice > p.BlastDailyCapTenant {
		return &ValidationError{Msg: "blast_daily_cap_per_device must not exceed blast_daily_cap_tenant"}
	}
	if p.BlastDailyCapTenant > 0 && p.BlastMaxRecipientsPerCampaign > p.BlastDailyCapTenant {
		return &ValidationError{Msg: "blast_max_recipients_per_campaign must not exceed blast_daily_cap_tenant"}
	}
	return nil
}

// blastPlanEnabled is the single "may this tenant blast" predicate:
// flag on AND every cap positive (defense in depth against a plan
// row written before validation existed).
func blastPlanEnabled(p *store.Plan) bool {
	return BlastFeatureGateOpen() && p != nil && p.BlastEnabled &&
		p.BlastDailyCapPerDevice > 0 && p.BlastDailyCapTenant > 0 &&
		p.BlastMaxRecipientsPerCampaign > 0
}

// blastEffectiveCaps clamps stored plan caps to the hard ceilings.
// The engine enforces these itself (and the store re-clamps), so a
// plan row written above the ceilings — however it got there — can
// never widen a send bound.
func blastEffectiveCaps(p *store.Plan) (device, tenant, campaign int) {
	if p == nil {
		return 0, 0, 0
	}
	return min(p.BlastDailyCapPerDevice, BlastHardCapDeviceDaily),
		min(p.BlastDailyCapTenant, BlastHardCapTenantDaily),
		min(p.BlastMaxRecipientsPerCampaign, BlastHardCapCampaignRecipients)
}

// ErrBlastForbidden: caller is not the platform super-admin (403).
var ErrBlastForbidden = errors.New("lite blast: blast is restricted to the platform super-admin")

// ErrBlastOptOutRemovalRefused aliases the store guard (409).
var ErrBlastOptOutRemovalRefused = store.ErrBlastOptOutRemovalRefused

// ErrBlastOptOutStillSuppressed aliases the store mixed-state
// marker (round 16): the liftable record was removed (or, on
// the file side, could not be) while a STOP on an unproven
// identity link still blocks the recipient.
var ErrBlastOptOutStillSuppressed = store.ErrBlastOptOutStillSuppressed

// BlastOptOutRemoval is RemoveOptOutWithState's outcome:
// Removed reports the liftable record(s) were deleted;
// StillSuppressed reports another STOP on an unproven /
// ambiguous identity link still blocks the recipient, so the
// API answer must never read as plain success.
type BlastOptOutRemoval struct {
	Removed         bool
	StillSuppressed bool
}

// assertBlastSuperAdmin is the service-layer defense in depth, run
// on EVERY Blast operation. The target tenant travels in ctx — set
// by the admin handler from the request's explicit tenant_id, never
// from a session (the super-admin owns no tenant) — and the actor
// must be an active platform super-admin in the DB right now: a
// tenant admin/manager/agent/custom role, a stale session, or a
// demoted/deactivated super-admin all fail here regardless of
// middleware. The tenant must exist (unknown tenant_id → 404).
func (s *BlastService) assertBlastSuperAdmin(ctx context.Context, actor *store.SessionUser) (string, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil || tenantID == "" {
		return "", ErrNoTenant
	}
	if actor == nil || actor.User == nil || !actor.IsSuperAdmin {
		return "", ErrBlastForbidden
	}
	super, err := s.st.IsSuperAdminUser(ctx, actor.User.ID)
	if err != nil {
		return "", err
	}
	if !super {
		return "", ErrBlastForbidden
	}
	if _, err := s.st.GetTenant(ctx, tenantID); err != nil {
		return "", err
	}
	return tenantID, nil
}

// BlastSender is the send surface the engine needs: SendService's
// dedicated Blast path (SendBlastText — see its contract: the
// R15 existing-chat skip is valid only behind this engine's
// gates). Tests inject a fake; nothing here sends for real.
type BlastSender interface {
	SendBlastText(ctx context.Context, deviceID, chatJID, connectionID, message, idempotencyKey string) (SendResult, error)
}

// BlastService owns the Blast API logic and the engine worker.
type BlastService struct {
	st      *store.Store
	devices *DeviceService
	sender  BlastSender

	// now/jitter are injectable for deterministic engine tests.
	now    func() time.Time
	jitter func() int // seconds, 0..blastMaxJitterSeconds

	// preSendHook, when set (tests only), runs after the atomic
	// send decision commits and before the final recheck — the
	// seam that proves a STOP/revocation landing in the
	// post-commit window cancels the send. Nil in production.
	preSendHook func()

	// initialDecisionHook, when set (tests only), runs after the
	// engine's file-STOP read and before DecideBlastSend — the
	// seam that proves an identity-cache addressing change
	// landing there rolls the initial decision back and retries
	// instead of applying a torn-snapshot skip/pause. Nil in
	// production.
	initialDecisionHook func()

	// createConflictHook, when set (tests only), runs after a
	// concurrent-create unique conflict is detected and before the
	// unified replay re-authorization — the seam that proves the
	// conflict path re-checks device ownership like a normal
	// replay. Nil in production.
	createConflictHook func()

	// createBeforeInsertHook, when set (tests only), runs just
	// before the campaign insert — the seam that simulates a
	// concurrent winner landing between the replay check and the
	// insert. Nil in production.
	createBeforeInsertHook func()

	// previewBeforeProofHook / createAfterInsertHook /
	// transitionAfterWriteHook (tests only, round 6) mark the
	// authorization linearization points: demotion before the
	// atomic proof write refuses with zero writes; demotion
	// after the atomic campaign/transition commit does not
	// refuse the response. Nil in production.
	previewBeforeProofHook   func()
	createAfterInsertHook    func()
	transitionAfterWriteHook func()

	// replayHook, when set (tests only), runs inside
	// blastReplayCampaign after the read-only device resolution
	// and before the atomic return re-authorization — the seam
	// that proves a demotion landing DURING a replay/conflict
	// return refuses it with no write. Nil in production.
	replayHook func()

	// sendPollInterval is how often the engine watcher re-checks
	// campaign/opt-out state during a gateway call so a pause/STOP
	// landing mid-call cancels the send context.
	sendPollInterval time.Duration

	// workerID identifies this engine instance in recipient claims
	// (fencing); each BlastService is a distinct worker.
	workerID string

	startOnce sync.Once
	stopOnce  sync.Once
	stopCh    chan struct{}
	doneCh    chan struct{}
}

// BlastOption tunes a BlastService (tests inject clock/jitter).
type BlastOption func(*BlastService)

// WithBlastClock overrides the service clock (tests).
func WithBlastClock(now func() time.Time) BlastOption {
	return func(s *BlastService) { s.now = now }
}

// WithBlastJitter overrides the pacing jitter in seconds (tests).
func WithBlastJitter(jitter func() int) BlastOption {
	return func(s *BlastService) { s.jitter = jitter }
}

// WithBlastPreSendHook installs the post-decision test seam.
func WithBlastPreSendHook(hook func()) BlastOption {
	return func(s *BlastService) { s.preSendHook = hook }
}

// WithBlastInitialDecisionHook installs the initial-decision
// test seam (round 11).
func WithBlastInitialDecisionHook(hook func()) BlastOption {
	return func(s *BlastService) { s.initialDecisionHook = hook }
}

// WithBlastStopOutboxOpenForTest installs the STOP-outbox
// file-open seam (tests only, round 7): injects an open/read
// failure of blast-stop-outbox.jsonl DURING a gateway call to
// prove the watcher cancels to outcome_unknown with no resend —
// distinct from corrupt content. The seam is package-global;
// tests must call RestoreBlastStopOutboxOpenForTest. Nil in
// production (os.Open).
func WithBlastStopOutboxOpenForTest(open func(string) (*os.File, error)) BlastOption {
	return func(s *BlastService) {
		if open != nil {
			blastStopOutboxOpen = open
		}
	}
}

// RestoreBlastStopOutboxOpenForTest resets the seam above.
func RestoreBlastStopOutboxOpenForTest() { blastStopOutboxOpen = os.Open }

// WithBlastCreateConflictHook installs the concurrent-conflict test seam.
func WithBlastCreateConflictHook(hook func()) BlastOption {
	return func(s *BlastService) { s.createConflictHook = hook }
}

// WithBlastCreateBeforeInsertHook installs the pre-insert test seam.
func WithBlastCreateBeforeInsertHook(hook func()) BlastOption {
	return func(s *BlastService) { s.createBeforeInsertHook = hook }
}

// WithBlastReplayHook installs the replay-return test seam.
func WithBlastReplayHook(hook func()) BlastOption {
	return func(s *BlastService) { s.replayHook = hook }
}

// WithBlastPreviewBeforeProofHook installs the pre-proof test seam.
func WithBlastPreviewBeforeProofHook(hook func()) BlastOption {
	return func(s *BlastService) { s.previewBeforeProofHook = hook }
}

// WithBlastCreateAfterInsertHook installs the post-insert test seam.
func WithBlastCreateAfterInsertHook(hook func()) BlastOption {
	return func(s *BlastService) { s.createAfterInsertHook = hook }
}

// WithBlastTransitionAfterWriteHook installs the post-transition test seam.
func WithBlastTransitionAfterWriteHook(hook func()) BlastOption {
	return func(s *BlastService) { s.transitionAfterWriteHook = hook }
}

// WithBlastSendPollInterval overrides the mid-call watcher interval (tests).
func WithBlastSendPollInterval(d time.Duration) BlastOption {
	return func(s *BlastService) { s.sendPollInterval = d }
}

// NewBlastService builds the service. The engine does not run until
// StartEngine (wired lazily from RegisterSendRoutes) or a test calls
// RunBlastTick directly.
func NewBlastService(st *store.Store, devices *DeviceService, sender BlastSender, opts ...BlastOption) *BlastService {
	svc := &BlastService{
		st: st, devices: devices, sender: sender,
		now: time.Now, jitter: blastRandomJitter,
		sendPollInterval: 200 * time.Millisecond,
		workerID:         newBlastWorkerID(),
		stopCh:           make(chan struct{}),
		doneCh:           make(chan struct{}),
	}
	for _, opt := range opts {
		opt(svc)
	}
	return svc
}

// tenantPlan loads the caller's tenant + plan (plan nil when the
// tenant has none assigned — Blast is then simply not enabled).
func (s *BlastService) tenantPlan(ctx context.Context, tenantID string) (*store.Tenant, *store.Plan, error) {
	tenant, err := s.st.GetTenant(ctx, tenantID)
	if err != nil {
		return nil, nil, err
	}
	if tenant.PlanID == "" {
		return tenant, nil, nil
	}
	plan, err := s.st.GetPlan(ctx, tenant.PlanID)
	if err != nil {
		return nil, nil, err
	}
	return tenant, plan, nil
}

// resolveBlastDevice resolves the sender PAIR (connection_id,
// device_id) inside the explicit target tenant (ctx) and verifies
// ownership of exactly that pair (round 3): the same storage id on
// two connections is two different senders, and a pair the tenant
// does not own is a 404. Absent/empty connection_id is the
// documented backward-compatible form meaning EMBEDDED ONLY — it
// never guesses a remote connection (a remote sender must send the
// pair GET /devices returned). No device-grant scoping applies —
// the caller is the platform super-admin, verified by
// assertBlastSuperAdmin before this runs.
func (s *BlastService) resolveBlastDevice(ctx context.Context, actor *store.SessionUser,
	deviceID, connectionID string) (*ResolvedDevice, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil || tenantID == "" {
		return nil, ErrNoTenant
	}
	deviceID = strings.TrimSpace(deviceID)
	connectionID = strings.TrimSpace(connectionID)
	if deviceID == "" {
		return nil, &ValidationError{Msg: "device_id is required"}
	}
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if connectionID == "" && !target.Embedded {
		// Embedded-only form must not silently land on a remote
		// gateway that happens to hold the same id.
		return nil, store.ErrNotFound
	}
	if target.ConnectionID != connectionID {
		return nil, store.ErrNotFound
	}
	owned, err := s.st.BlastDeviceOwnedByTenant(ctx, tenantID, target.ConnectionID, target.StorageID)
	if err != nil {
		return nil, err
	}
	if !owned && target.ConnectionID != "" {
		// Read-only preview does not upsert the connection-device
		// cache row the pair check keys on; the live resolve above
		// already verified this storage id sits on exactly this
		// connection, so tenant mapping + that live verification is
		// the pair ownership proof here. (Create resolves
		// non-read-only and upserts the cache row the engine and
		// replay pair checks rely on.)
		owner, err := s.st.GetDeviceTenant(ctx, target.StorageID)
		if err != nil {
			return nil, err
		}
		owned = owner == tenantID
	}
	if !owned {
		return nil, store.ErrNotFound
	}
	return target, nil
}

// resolveBlastDeviceReadOnly is resolveBlastDevice with cache
// writes suppressed (preview must not write device cache; its only
// write is the preview proof record).
func (s *BlastService) resolveBlastDeviceReadOnly(ctx context.Context, actor *store.SessionUser,
	deviceID, connectionID string) (*ResolvedDevice, error) {
	return s.resolveBlastDevice(WithReadOnlyDeviceResolve(ctx), actor, deviceID, connectionID)
}

// --- Status ---

// BlastStatus is GET /blast/status.
type BlastStatus struct {
	Enabled            bool
	GateLocked         bool
	DailyCapPerDevice  int
	DailyCapTenant     int
	MaxRecipients      int
	UsageDate          string
	UsageTenant        int
	UsagePerDevice     []store.BlastUsageRow
	MinIntervalSeconds int
	MaxIntervalSeconds int
}

// Status reports plan enablement, effective (clamped) caps, and
// today's reserved usage.
func (s *BlastService) Status(ctx context.Context, actor *store.SessionUser) (*BlastStatus, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, err
	}
	_, plan, err := s.tenantPlan(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := &BlastStatus{
		GateLocked:         !BlastFeatureGateOpen(),
		MinIntervalSeconds: BlastMinIntervalSeconds,
		MaxIntervalSeconds: BlastMaxIntervalSeconds,
		UsagePerDevice:     []store.BlastUsageRow{},
	}
	if plan != nil {
		out.Enabled = blastPlanEnabled(plan)
		out.DailyCapPerDevice, out.DailyCapTenant, out.MaxRecipients = blastEffectiveCaps(plan)
	}
	out.UsageDate = s.blastUsageDate(ctx, tenantID, s.now())
	rows, total, err := s.st.BlastUsageForDate(ctx, tenantID, out.UsageDate)
	if err != nil {
		return nil, err
	}
	if rows != nil {
		out.UsagePerDevice = rows
	}
	out.UsageTenant = total
	return out, nil
}

// blastLocation is the tenant timezone for usage dates: the
// tenant's "timezone" setting (IANA name) when present and valid,
// else UTC. No other timezone source exists in Lite settings today.
func (s *BlastService) blastLocation(ctx context.Context, tenantID string) *time.Location {
	if v, ok, err := s.st.GetSetting(ctx, tenantID, "timezone"); err == nil && ok {
		if loc, err := time.LoadLocation(strings.TrimSpace(v)); err == nil {
			return loc
		}
	}
	return time.UTC
}

func (s *BlastService) blastUsageDate(ctx context.Context, tenantID string, now time.Time) string {
	return now.In(s.blastLocation(ctx, tenantID)).Format("2006-01-02")
}

// blastNextUsageDayStart is the next local midnight after now (the
// moment a fresh daily cap opens), in UTC.
func (s *BlastService) blastNextUsageDayStart(ctx context.Context, tenantID string, now time.Time) time.Time {
	loc := s.blastLocation(ctx, tenantID)
	local := now.In(loc)
	next := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, loc)
	return next.UTC()
}

// --- Phone / template / CSV ---

// NormalizeBlastPhone is the CSV/manual phone form of the ONE
// canonical recipient identity (store.CanonicalBlastIdentity):
// "+966 500…", "00966500…", "966500…" and the JID forms all name
// the same recipient everywhere (preview, creation, opt-out
// add/remove, engine).
func NormalizeBlastPhone(raw string) (string, bool) {
	if key, ok := store.CanonicalBlastIdentity(raw); ok && !strings.HasPrefix(key, "lid:") {
		return key, true
	}
	return "", false
}

var blastTemplateVar = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_]+)\s*\}\}`)

// blastTemplateVars returns the distinct {{var}} names in order, or
// an error for a malformed template (unclosed braces, empty, or
// over the length cap).
func blastTemplateVars(template string) ([]string, error) {
	if strings.TrimSpace(template) == "" {
		return nil, &ValidationError{Msg: "message_template is required"}
	}
	if utf8.RuneCountInString(template) > BlastMaxTemplateRunes {
		return nil, &ValidationError{Msg: fmt.Sprintf(
			"message_template must not exceed %d characters", BlastMaxTemplateRunes)}
	}
	// Any "{{" the regex did not consume is malformed.
	if strings.Count(template, "{{") != len(blastTemplateVar.FindAllString(template, -1)) {
		return nil, &ValidationError{Msg: "message_template has a malformed {{variable}}"}
	}
	seen := map[string]bool{}
	var vars []string
	for _, m := range blastTemplateVar.FindAllStringSubmatch(template, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			vars = append(vars, m[1])
		}
	}
	return vars, nil
}

// renderBlastTemplate substitutes {{var}} from values. Callers
// guarantee every var is present and non-empty.
func renderBlastTemplate(template string, values map[string]string) string {
	return blastTemplateVar.ReplaceAllStringFunc(template, func(match string) string {
		name := blastTemplateVar.FindStringSubmatch(match)[1]
		return values[name]
	})
}

// blastRow is one analyzed CSV data row.
type blastRow struct {
	RowNum      int // spreadsheet row (header = 1)
	PhoneRaw    string
	Phone       string // normalized, "" when invalid
	Variables   map[string]string
	OptInSource string
	OptInAt     time.Time
	RowHash     string // SHA-256 of the canonical CSV row (attestation evidence)
	Reason      string // "" = valid
	Rendered    string
}

// BlastPreview is POST /blast/preview's result. Preview writes no
// campaign/opt-in state; its only write is the server preview
// proof record behind PreviewToken (round 3).
type BlastPreview struct {
	Enabled       bool
	TotalRows     int
	ValidCount    int
	ExcludedCount int
	Excluded      []BlastExcludedRow
	Sample        []BlastSampleRow
	// PreviewToken + DraftHash + ExpiresAt are the server preview
	// proof creation requires: the hash is computed server-side
	// from (tenant_id, device pair, template, csv_text).
	PreviewToken    string
	DraftHash       string
	ExpiresAt       time.Time
	DeviceID        string
	ConnectionID    string
	ScheduledAt     *time.Time
	IntervalSeconds int
}

// BlastPreviewInput is the full preview draft: content AND
// scheduling/pacing, all bound into the proof.
type BlastPreviewInput struct {
	DeviceID        string
	ConnectionID    string
	Template        string
	CSVText         string
	ScheduledAt     *time.Time
	IntervalSeconds *int
}

type BlastExcludedRow struct {
	Row    int    `json:"row"`
	Phone  string `json:"phone"`
	Reason string `json:"reason"`
}

type BlastSampleRow struct {
	Phone    string `json:"phone"`
	Rendered string `json:"rendered"`
}

// parseBlastCSV parses and structurally validates the CSV. The
// header must carry phone,opt_in_source,opt_in_at; every other
// column is a template variable (name included). Per-row problems
// are reasons, not errors; structural problems (bad header, ragged
// rows, oversize) are 400s.
func parseBlastCSV(csvText string) (header []string, records [][]string, err error) {
	if len(csvText) > BlastMaxCSVBytes {
		return nil, nil, &ValidationError{Msg: fmt.Sprintf("csv_text must not exceed %d bytes", BlastMaxCSVBytes)}
	}
	csvText = strings.TrimPrefix(csvText, "\ufeff")
	r := csv.NewReader(strings.NewReader(csvText))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	all, err := r.ReadAll()
	if err != nil {
		return nil, nil, &ValidationError{Msg: "csv_text is not valid CSV"}
	}
	// Drop fully-empty trailing records the reader kept.
	for len(all) > 0 && len(all[len(all)-1]) == 1 && strings.TrimSpace(all[len(all)-1][0]) == "" {
		all = all[:len(all)-1]
	}
	if len(all) == 0 {
		return nil, nil, &ValidationError{Msg: "csv_text is empty"}
	}
	header = make([]string, len(all[0]))
	seen := map[string]bool{}
	for i, h := range all[0] {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			return nil, nil, &ValidationError{Msg: "csv header has an empty or duplicate column"}
		}
		seen[h] = true
		header[i] = h
	}
	for _, required := range []string{"phone", "opt_in_source", "opt_in_at"} {
		if !seen[required] {
			return nil, nil, &ValidationError{Msg: "csv header must include phone,opt_in_source,opt_in_at"}
		}
	}
	records = all[1:]
	if len(records) > BlastMaxCSVRows {
		return nil, nil, &ValidationError{Msg: fmt.Sprintf("csv_text must not exceed %d rows", BlastMaxCSVRows)}
	}
	for i, rec := range records {
		if len(rec) != len(header) {
			return nil, nil, &ValidationError{Msg: fmt.Sprintf(
				"csv row %d has %d fields, header has %d", i+2, len(rec), len(header))}
		}
	}
	return header, records, nil
}

// blastGenericOptInSources are placeholder sources that attest
// nothing: the uploader must name where consent was captured
// (e.g. "signup-form", "checkout-2026", "in-store-register").
// This does not turn the attestation into proof — it only refuses
// content-free claims.
var blastGenericOptInSources = map[string]bool{
	"csv": true, "list": true, "import": true, "manual": true,
	"unknown": true, "n/a": true, "na": true, "-": true,
	"opt-in": true, "optin": true, "opt_in": true, "consent": true,
	"database": true, "contacts": true, "crm": true, "excel": true,
	"sheet": true, "file": true, "upload": true, "other": true,
}

func blastGenericOptInSource(source string) bool {
	return blastGenericOptInSources[strings.ToLower(strings.TrimSpace(source))]
}

// parseBlastOptInAt parses the attested consent instant under the
// documented policy: RFC3339 keeps its own offset; a date with no
// hour (YYYY-MM-DD) is 00:00 in the TENANT timezone (so a STOP
// later that same day beats it — only a timestamped consent
// strictly after the STOP re-opens the recipient); a naive
// date-time is read in the tenant timezone.
func parseBlastOptInAt(raw string, loc *time.Location) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if loc == nil {
		loc = time.UTC
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.ParseInLocation("2006-01-02", raw, loc); err == nil {
		return t.UTC(), true
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", raw, loc); err == nil {
		return t.UTC(), true
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04:05", raw, loc); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

// blastCSVRowHash hashes the canonical CSV row (canonical phone,
// source, attested instant, variables in header order) — the
// attestation evidence fingerprint stored with the opt-in.
func blastCSVRowHash(header []string, rec []string, col map[string]int, phone string, optInAt time.Time) string {
	parts := []string{phone, strings.TrimSpace(rec[col["opt_in_source"]]),
		strconv.FormatInt(optInAt.UTC().Unix(), 10)}
	for _, h := range header {
		if h == "phone" || h == "opt_in_source" || h == "opt_in_at" {
			continue
		}
		parts = append(parts, h+"="+strings.TrimSpace(rec[col[h]]))
	}
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:])
}

// blastDraftHash is the server-computed preview draft hash over
// exactly (tenant_id, device pair, template, csv_text,
// scheduled_at, interval_seconds) — scheduling and pacing are
// bound to the preview like the content. interval is the
// NORMALIZED interval (absent = BlastDefaultIntervalSeconds on
// both sides); scheduled_at is unix seconds, "" when immediate.
func blastDraftHash(tenantID, connectionID, deviceID, template, csvText string,
	scheduledAt *time.Time, interval int) string {
	scheduled := ""
	if scheduledAt != nil {
		scheduled = strconv.FormatInt(scheduledAt.UTC().Unix(), 10)
	}
	h := sha256.Sum256([]byte(strings.Join([]string{
		tenantID, connectionID, deviceID, template, csvText,
		scheduled, strconv.Itoa(interval),
	}, "\x00")))
	return hex.EncodeToString(h[:])
}

// normalizeBlastInterval applies the default and range check
// shared by preview and creation.
func normalizeBlastInterval(in *int) (int, error) {
	interval := BlastDefaultIntervalSeconds
	if in != nil {
		interval = *in
	}
	if interval < BlastMinIntervalSeconds || interval > BlastMaxIntervalSeconds {
		return 0, &ValidationError{Msg: fmt.Sprintf(
			"interval_seconds must be between %d and %d", BlastMinIntervalSeconds, BlastMaxIntervalSeconds)}
	}
	return interval, nil
}

// analyzeBlastRows classifies every CSV row. Reason precedence:
// invalid_phone → duplicate → missing_opt_in → opted_out (current
// opt-out or last-STOP tombstone at/after the attestation) →
// blocked → unresolved_lid_opt_out (device-level) →
// missing_variable → over_campaign_cap. campaignCap <= 0 means no
// campaign cap applies (preview on a disabled plan); valid rows
// beyond the cap are excluded as over_campaign_cap (documented
// choice: exclusion, not whole-campaign rejection — the preview
// shows exactly who is in and who is out before anything is sent).
func (s *BlastService) analyzeBlastRows(ctx context.Context, tenantID string,
	target *ResolvedDevice, template, csvText string, campaignCap int) ([]blastRow, error) {
	// Round 7 consistent snapshot: the whole analysis (file +
	// DB + unresolved-LID + blocked reads) retries while any
	// STOP write is in flight or lands during it, so preview/
	// create never decide on a torn file/DB snapshot (a STOP
	// appended, replayed and removed mid-analysis is seen).
	return withBlastStopSnapshot(func() ([]blastRow, error) {
		return s.analyzeBlastRowsSnapshot(ctx, tenantID, target, template, csvText, campaignCap)
	})
}

func (s *BlastService) analyzeBlastRowsSnapshot(ctx context.Context, tenantID string,
	target *ResolvedDevice, template, csvText string, campaignCap int) ([]blastRow, error) {
	vars, err := blastTemplateVars(template)
	if err != nil {
		return nil, err
	}
	header, records, err := parseBlastCSV(csvText)
	if err != nil {
		return nil, err
	}
	col := map[string]int{}
	for i, h := range header {
		col[h] = i
	}
	now := s.now()
	loc := s.blastLocation(ctx, tenantID)
	rows := make([]blastRow, 0, len(records))
	seenPhones := map[string]bool{}
	var candidatePhones []string
	for i, rec := range records {
		row := blastRow{RowNum: i + 2, Variables: map[string]string{}}
		row.PhoneRaw = strings.TrimSpace(rec[col["phone"]])
		row.OptInSource = strings.TrimSpace(rec[col["opt_in_source"]])
		for _, h := range header {
			if h == "phone" || h == "opt_in_source" || h == "opt_in_at" {
				continue
			}
			row.Variables[h] = strings.TrimSpace(rec[col[h]])
		}
		phone, ok := NormalizeBlastPhone(row.PhoneRaw)
		switch {
		case !ok:
			row.Reason = "invalid_phone"
		case seenPhones[phone]:
			row.Phone = phone
			row.Reason = "duplicate"
		default:
			row.Phone = phone
			seenPhones[phone] = true
			optInAt, parsed := parseBlastOptInAt(rec[col["opt_in_at"]], loc)
			switch {
			case row.OptInSource == "" || len(row.OptInSource) > 200 ||
				blastGenericOptInSource(row.OptInSource) || !parsed || optInAt.After(now):
				// No source, a generic placeholder source ("csv",
				// "list", ...), unparseable, or future-dated consent
				// is not even an attestation of opt-in.
				row.Reason = "missing_opt_in"
			default:
				row.OptInAt = optInAt
				row.RowHash = blastCSVRowHash(header, rec, col, phone, optInAt)
				candidatePhones = append(candidatePhones, phone)
			}
		}
		rows = append(rows, row)
	}
	// Latest STOP instant per phone (row + pending original time +
	// tombstone, candidate linked LIDs included) plus the
	// unliftable set (round 15): a STOP reachable only through
	// an unproven/ambiguous link — DB or file, incl. a pre-027
	// file record's unverified pair — excludes the candidate
	// regardless of its opt-in attestation; consent transfers
	// only across a proven identity. For liftable STOPs the last
	// STOP wins unless the attestation is strictly newer; a
	// redelivered old STOP never re-blocks past a newer one.
	// Consistent read (round 6): file -> DB -> file sandwich so
	// a STOP replaying file -> DB during analysis is seen by at
	// least one side. An unreadable/corrupt outbox file refuses
	// the analysis outright — never read as "no file STOPs".
	fileFirst, fileFirstUnliftable, err := blastFileStopVerdicts(ctx, s.st, tenantID, candidatePhones)
	if err != nil {
		return nil, err
	}
	lastStops, unliftableStops, err := s.st.BlastLatestStopTimes(ctx, tenantID, candidatePhones)
	if err != nil {
		return nil, err
	}
	mergeFileVerdicts := func(liftable map[string]time.Time, unliftable map[string]bool) {
		for phone, at := range liftable {
			// DB and file STOPs merge by latest instant; an
			// old file STOP never moves it backwards.
			lastStops[phone] = blaststop.LatestInstant(lastStops[phone], at)
		}
		for phone := range unliftable {
			unliftableStops[phone] = true
		}
	}
	mergeFileVerdicts(fileFirst, fileFirstUnliftable)
	fileSecond, fileSecondUnliftable, err := blastFileStopVerdicts(ctx, s.st, tenantID, candidatePhones)
	if err != nil {
		return nil, err
	}
	mergeFileVerdicts(fileSecond, fileSecondUnliftable)
	// An unresolved LID STOP on this device excludes every
	// candidate: the stopper cannot be tied to a phone, so no
	// recipient on this device is provably not them.
	// Unresolved-LID device pause, file -> DB -> file (round 7:
	// this path previously read DB before file; unified with
	// every other suppression read, inside the snapshot guard).
	fileUnresolved, err := blastFileUnresolvedLID(ctx, s.st, tenantID, target.ConnectionID, target.StorageID)
	if err != nil {
		return nil, err
	}
	unresolvedLID, err := s.st.BlastUnresolvedLIDOptOut(ctx, tenantID, target.ConnectionID, target.StorageID)
	if err != nil {
		return nil, err
	}
	if fileUnresolved {
		unresolvedLID = true
	} else if fileUnresolved2, ferr := blastFileUnresolvedLID(ctx, s.st, tenantID, target.ConnectionID, target.StorageID); ferr != nil {
		return nil, ferr
	} else if fileUnresolved2 {
		unresolvedLID = true
	}
	// Round 14: blocked check under the send decision's identity
	// rules — a block on the evidenced linked LID only excludes
	// the candidate here exactly like the final decision refuses
	// it (no preview/execution divergence).
	blocked, err := s.st.BlastBlockedPhones(ctx, tenantID, target.ConnectionID, target.StorageID, candidatePhones)
	if err != nil {
		return nil, err
	}
	valid := 0
	for i := range rows {
		row := &rows[i]
		if row.Reason != "" {
			continue
		}
		switch {
		case blaststop.Suppressed(
			[]blaststop.Stop{{At: lastStops[row.Phone], IdentityProven: !unliftableStops[row.Phone]}},
			[]blaststop.OptIn{{At: row.OptInAt, IdentityProven: true}}):
			// STOP reachable only via an unproven link: the
			// attestation on this candidate number cannot lift
			// it until the identity is re-proven (round 15).
			// Otherwise the last STOP at/after the attestation
			// wins; only a strictly newer attestation re-opens.
			row.Reason = "opted_out"
		case blocked[row.Phone]:
			row.Reason = "blocked"
		case unresolvedLID:
			row.Reason = "unresolved_lid_opt_out"
		default:
			missing := false
			for _, v := range vars {
				if strings.TrimSpace(row.Variables[v]) == "" {
					missing = true
					break
				}
			}
			switch {
			case missing:
				row.Reason = "missing_variable"
			case campaignCap > 0 && valid >= campaignCap:
				row.Reason = "over_campaign_cap"
			default:
				valid++
				row.Rendered = renderBlastTemplate(template, row.Variables)
			}
		}
	}
	return rows, nil
}

// BlastDeviceOption is one sender-picker row for the selected
// tenant. The sender identity is the PAIR (connection_id,
// device_id): device_id is the storage id, connection_id is ”
// for embedded; id repeats device_id for older clients. The same
// storage id on two connections appears as two rows distinguished
// by connection_id, and preview/create take the pair back.
type BlastDeviceOption struct {
	ID           string `json:"id"`
	DeviceID     string `json:"device_id"`
	ConnectionID string `json:"connection_id"`
	DisplayName  string `json:"display_name,omitempty"`
	PhoneNumber  string `json:"phone_number,omitempty"`
	State        string `json:"state,omitempty"`
}

// ListDevices lists the explicit tenant's devices for the
// super-admin sender picker, each with its (connection_id,
// device_id) pair. The tenant scope comes from ctx (tenant_id),
// never from the actor: device listing filters by the ctx tenant,
// so another tenant's devices cannot appear.
func (s *BlastService) ListDevices(ctx context.Context, actor *store.SessionUser) ([]BlastDeviceOption, error) {
	if _, err := s.assertBlastSuperAdmin(ctx, actor); err != nil {
		return nil, err
	}
	infos, _, err := s.devices.ListDevices(ctx, actor)
	if err != nil {
		return nil, err
	}
	out := make([]BlastDeviceOption, 0, len(infos))
	for _, d := range infos {
		name := d.DisplayName
		if name == "" {
			name = d.ResolvedName
		}
		if name == "" {
			name = d.Alias
		}
		out = append(out, BlastDeviceOption{
			ID: d.ID, DeviceID: d.ID, ConnectionID: d.ConnectionID,
			DisplayName: name, PhoneNumber: d.PhoneNumber, State: d.State,
		})
	}
	return out, nil
}

// Preview validates a would-be campaign and issues the server
// preview proof creation requires (round 3): the draft hash is
// computed server-side from (tenant_id, device pair, template,
// csv_text), a proof record (token hashed, tenant, actor, expiry
// BlastPreviewTTL) is stored, and the raw token is returned once.
// Device resolution runs read-only (no connection-device cache
// upserts) and analysis only reads opt-out/blocked state; every
// excluded row is returned with its reason (no first-N cap). An
// undrained file-outbox STOP refuses the preview read-only
// (round 6; engine tick/start drains it).
func (s *BlastService) Preview(ctx context.Context, actor *store.SessionUser,
	deviceID, connectionID, template, csvText string) (*BlastPreview, error) {
	return s.PreviewDraft(ctx, actor, BlastPreviewInput{
		DeviceID: deviceID, ConnectionID: connectionID,
		Template: template, CSVText: csvText,
	})
}

// PreviewDraft is Preview over the full draft including
// scheduled_at + interval_seconds.
func (s *BlastService) PreviewDraft(ctx context.Context, actor *store.SessionUser,
	in BlastPreviewInput) (*BlastPreview, error) {
	deviceID, connectionID, template, csvText := in.DeviceID, in.ConnectionID, in.Template, in.CSVText
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, err
	}
	interval, err := normalizeBlastInterval(in.IntervalSeconds)
	if err != nil {
		return nil, err
	}
	if in.ScheduledAt != nil && !in.ScheduledAt.After(s.now()) {
		return nil, &ValidationError{Msg: "scheduled_at must be in the future"}
	}
	// Round 6 zero-write ordering: preview performs NO STOP
	// maintenance and NO device-cache write before its atomic
	// proof write — an undrained/unreadable outbox refuses
	// read-only here (engine tick/start drains it), so a
	// demotion during the request refuses at the proof
	// transaction with literally zero writes in the request.
	// Round 7: that includes the REMOTE sender path — resolving
	// a remote gateway decrypts its stored password read-only
	// (no chmod/create of the local settings key file), proven
	// by TestBlastRound7RemoteAuthorizationRefusalZeroWrite.
	// SCOPE (Instinct on #269): this zero-write claim covers
	// only the Blast authorization-refusal path above — it is
	// NOT a claim of zero side effects for every HTTP request
	// or every gateway resolution outside Blast.
	if err := checkBlastStopOutboxDrained(s.st); err != nil {
		return nil, err
	}
	target, err := s.resolveBlastDeviceReadOnly(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	_, plan, err := s.tenantPlan(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	enabled := blastPlanEnabled(plan)
	campaignCap := 0
	if enabled {
		_, _, campaignCap = blastEffectiveCaps(plan)
	}
	rows, err := s.analyzeBlastRows(ctx, tenantID, target, template, csvText, campaignCap)
	if err != nil {
		return nil, err
	}
	out := &BlastPreview{Enabled: enabled, TotalRows: len(rows),
		Excluded: []BlastExcludedRow{}, Sample: []BlastSampleRow{},
		DeviceID: target.StorageID, ConnectionID: target.ConnectionID,
		ScheduledAt: in.ScheduledAt, IntervalSeconds: interval}
	for _, row := range rows {
		if row.Reason == "" {
			out.ValidCount++
			if len(out.Sample) < blastPreviewSampleSize {
				out.Sample = append(out.Sample, BlastSampleRow{Phone: row.Phone, Rendered: row.Rendered})
			}
			continue
		}
		out.ExcludedCount++
		phone := row.Phone
		if phone == "" {
			phone = row.PhoneRaw
		}
		out.Excluded = append(out.Excluded, BlastExcludedRow{Row: row.RowNum, Phone: phone, Reason: row.Reason})
	}
	token, err := newBlastPreviewToken()
	if err != nil {
		return nil, err
	}
	now := s.now()
	out.DraftHash = blastDraftHash(tenantID, target.ConnectionID, target.StorageID, template, csvText,
		in.ScheduledAt, interval)
	out.ExpiresAt = now.Add(BlastPreviewTTL)
	if s.previewBeforeProofHook != nil {
		s.previewBeforeProofHook()
	}
	if err := s.st.CreateBlastPreview(ctx, tenantID, token, store.BlastPreviewRecord{
		TenantID: tenantID, ActorUserID: actor.User.ID, DraftHash: out.DraftHash,
		DeviceID: target.StorageID, ConnectionID: target.ConnectionID,
		ScheduledAt: in.ScheduledAt, IntervalSeconds: interval,
		CreatedAt: now, ExpiresAt: out.ExpiresAt,
	}); err != nil {
		if errors.Is(err, store.ErrBlastActorNotSuperAdmin) {
			return nil, ErrBlastForbidden
		}
		return nil, err
	}
	out.PreviewToken = token
	return out, nil
}

func newBlastPreviewToken() (string, error) {
	var b [32]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// validateBlastPreviewProof enforces the creation preview proof:
// a live token, issued to this tenant+actor, whose server draft
// hash matches the create draft exactly. Every failure is the
// same ErrBlastPreviewStale (409 PREVIEW_STALE) — which part
// mismatched is never leaked.
func (s *BlastService) validateBlastPreviewProof(ctx context.Context, tenantID string,
	actor *store.SessionUser, token, draftHash string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return ErrBlastPreviewStale
	}
	rec, err := s.st.GetBlastPreview(ctx, tenantID, token)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrBlastPreviewStale
		}
		return err
	}
	if rec.TenantID != tenantID || rec.ActorUserID != actor.User.ID ||
		rec.DraftHash != draftHash || !s.now().Before(rec.ExpiresAt) {
		return ErrBlastPreviewStale
	}
	return nil
}

// --- Campaign creation ---

// BlastCampaignInput is POST /blast/campaigns. PreviewToken is
// the server preview proof for exactly this draft (round 3);
// ConnectionID+DeviceID are the sender pair (empty connection =
// embedded only, documented backward compatibility).
type BlastCampaignInput struct {
	Name            string
	DeviceID        string
	ConnectionID    string
	Template        string
	CSVText         string
	ScheduledAt     *time.Time
	IntervalSeconds *int
	IdempotencyKey  string
	PreviewToken    string
}

// blastContentHash binds an idempotency key to the campaign
// content, with the device as the RESOLVED pair (connection,
// storage id) so alias/gateway-id spellings of the same sender
// hash identically.
func blastContentHash(in BlastCampaignInput, interval int, target *ResolvedDevice) string {
	scheduled := ""
	if in.ScheduledAt != nil {
		scheduled = strconv.FormatInt(in.ScheduledAt.UTC().Unix(), 10)
	}
	h := sha256.Sum256([]byte(strings.Join([]string{
		strings.TrimSpace(in.Name), target.StorageID,
		target.ConnectionID, in.Template, in.CSVText,
		strconv.Itoa(interval), scheduled,
	}, "\x00")))
	return hex.EncodeToString(h[:])
}

// blastReplayCampaign is the ONE return path for an existing
// campaign under an idempotency key — normal replay AND the
// concurrent-create unique-conflict path both funnel here (round
// 3), so both re-authorize identically against CURRENT state.
// Round 5 makes the return decision atomic and write-free:
//   - the request device is resolved READ-ONLY (no connection
//     cache upsert — the return path writes nothing at all);
//   - then store.ReauthorizeBlastCampaignReturn re-verifies, in
//     ONE BEGIN IMMEDIATE transaction, that the actor is still an
//     active platform super-admin, the campaign belongs to the
//     explicit tenant, and its exact device pair is still owned
//     by that tenant. A demotion or device withdrawal landing
//     during the request either committed before that transaction
//     (return refused) or waits for it — and since nothing is
//     written on this path, no write can land after a revocation.
//   - the content hash must still match (checked on the freshly
//     re-authorized row, after authority, so a demoted caller
//     learns nothing about the stored content).
func (s *BlastService) blastReplayCampaign(ctx context.Context, actor *store.SessionUser,
	tenantID string, existing *store.BlastCampaign, in BlastCampaignInput, hash string) (*store.BlastCampaign, bool, error) {
	if actor == nil || actor.User == nil || !actor.IsSuperAdmin {
		return nil, false, ErrBlastForbidden
	}
	target, err := s.resolveBlastDeviceReadOnly(ctx, actor, in.DeviceID, in.ConnectionID)
	if err != nil {
		return nil, false, err
	}
	if target.StorageID != existing.DeviceID || target.ConnectionID != existing.ConnectionID {
		return nil, false, store.ErrNotFound
	}
	if s.replayHook != nil {
		s.replayHook()
	}
	fresh, err := s.st.ReauthorizeBlastCampaignReturn(ctx, tenantID, existing.ID, actor.User.ID)
	if errors.Is(err, store.ErrBlastActorNotSuperAdmin) {
		return nil, false, ErrBlastForbidden
	}
	if err != nil {
		return nil, false, err
	}
	if fresh.ContentHash != hash {
		return nil, false, ErrBlastIdempotencyConflict
	}
	if fresh.DeviceID != target.StorageID || fresh.ConnectionID != target.ConnectionID {
		return nil, false, store.ErrNotFound
	}
	return fresh, false, nil
}

// CreateCampaign validates the preview proof, analyzes, and stores
// a campaign in 'running' (next_send_at = scheduled_at or now).
// Idempotency: the same key with the same content replays the
// existing campaign; the same key with different content is a 409.
func (s *BlastService) CreateCampaign(ctx context.Context, actor *store.SessionUser,
	in BlastCampaignInput) (*store.BlastCampaign, bool, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, false, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		return nil, false, &ValidationError{Msg: "name must be 1-120 characters"}
	}
	key := strings.TrimSpace(in.IdempotencyKey)
	if key == "" || len(key) > 128 {
		return nil, false, &ValidationError{Msg: "idempotency_key is required (max 128 characters)"}
	}
	interval, err := normalizeBlastInterval(in.IntervalSeconds)
	if err != nil {
		return nil, false, err
	}
	now := s.now()
	// Round 6 zero-write ordering: create performs NO STOP
	// maintenance and NO device-cache write before its atomic
	// campaign write. An undrained/unreadable STOP outbox
	// refuses read-only (engine tick/start drains it; merged
	// read still blocks sends meanwhile), and the sender pair
	// resolves READ-ONLY — so the replay return, the
	// concurrent-conflict return, and an authorization refusal
	// at the insert transaction are all provably zero-write for
	// the whole request (no campaign, no proof, no STOP
	// maintenance, no device cache). The device cache upsert
	// runs only AFTER a successful authorized insert.
	if err := checkBlastStopOutboxDrained(s.st); err != nil {
		return nil, false, err
	}

	// Resolve the sender pair first (read-only): the preview
	// draft hash and the content hash both bind the RESOLVED pair.
	target, err := s.resolveBlastDeviceReadOnly(ctx, actor, in.DeviceID, in.ConnectionID)
	if err != nil {
		return nil, false, err
	}
	draftHash := blastDraftHash(tenantID, target.ConnectionID, target.StorageID, in.Template, in.CSVText,
		in.ScheduledAt, interval)
	hash := blastContentHash(in, interval, target)

	// Idempotent replay BEFORE the scheduled_at-future and
	// preview-expiry checks: a retry of an accepted campaign
	// returns the original even after its scheduled time (and the
	// 30-minute preview proof) has passed — replay creates
	// nothing, so no fresh proof is required; it re-authorizes
	// via the unified blastReplayCampaign (same as the
	// concurrent-conflict path). A DIFFERENT draft under the same
	// key still needs a live proof for that draft first (a draft
	// modified after preview is PREVIEW_STALE), then conflicts.
	if existing, err := s.st.GetBlastCampaignByIdempotencyKey(ctx, tenantID, key); err == nil {
		if existing.ContentHash != hash {
			if err := s.validateBlastPreviewProof(ctx, tenantID, actor, in.PreviewToken, draftHash); err != nil {
				return nil, false, err
			}
		}
		return s.blastReplayCampaign(ctx, actor, tenantID, existing, in, hash)
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, false, err
	}
	// New creation requires the live server preview proof for
	// exactly this draft.
	if err := s.validateBlastPreviewProof(ctx, tenantID, actor, in.PreviewToken, draftHash); err != nil {
		return nil, false, err
	}
	if in.ScheduledAt != nil && !in.ScheduledAt.After(now) {
		return nil, false, &ValidationError{Msg: "scheduled_at must be in the future"}
	}

	_, plan, err := s.tenantPlan(ctx, tenantID)
	if err != nil {
		return nil, false, err
	}
	if !BlastFeatureGateOpen() {
		return nil, false, ErrBlastGateLocked
	}
	if !blastPlanEnabled(plan) {
		return nil, false, ErrBlastNotEnabled
	}
	_, _, campaignCap := blastEffectiveCaps(plan)
	rows, err := s.analyzeBlastRows(ctx, tenantID, target, in.Template, in.CSVText, campaignCap)
	if err != nil {
		return nil, false, err
	}
	valid := 0
	for _, row := range rows {
		if row.Reason == "" {
			valid++
		}
	}
	if valid == 0 {
		return nil, false, &ValidationError{Msg: "no valid recipients in csv_text"}
	}

	nextSend := now
	if in.ScheduledAt != nil {
		nextSend = *in.ScheduledAt
	}
	campaign := &store.BlastCampaign{
		TenantID: tenantID, DeviceID: target.StorageID, ConnectionID: target.ConnectionID,
		Name: name, Template: in.Template, Status: "running",
		IntervalSeconds: interval, ScheduledAt: in.ScheduledAt, NextSendAt: &nextSend,
		CreatedBy: actor.User.ID, IdempotencyKey: key, ContentHash: hash,
		TotalCount: len(rows), ExcludedCount: len(rows) - valid,
	}
	var recipients []*store.BlastRecipient
	var optIns []store.BlastOptIn
	audit := []store.BlastAuditEntry{
		{ActorUserID: actor.User.ID, Action: "campaign_created", CreatedAt: now,
			Detail: map[string]any{"name": name, "total": len(rows), "valid": valid,
				"excluded": len(rows) - valid, "interval_seconds": interval,
				"preview_draft_hash": draftHash}},
		{ActorUserID: actor.User.ID, Action: "campaign_launched", CreatedAt: now,
			Detail: map[string]any{"scheduled": in.ScheduledAt != nil}},
	}
	for _, row := range rows {
		// Opt-in evidence is recorded for every row that carries
		// valid evidence, even one excluded for opt-out/blocked/cap.
		if !row.OptInAt.IsZero() {
			optIns = append(optIns, store.BlastOptIn{
				Phone: row.Phone, Source: row.OptInSource,
				OptedInAt: row.OptInAt, RecordedBy: actor.User.ID,
				DeviceID: target.StorageID, ConnectionID: target.ConnectionID,
				CSVRowHash: row.RowHash, UploadedAt: now,
			})
		}
		status := ""
		switch row.Reason {
		case "":
			status = "pending"
		case "opted_out", "unresolved_lid_opt_out":
			status = "skipped_optout"
		case "blocked":
			status = "skipped_blocked"
		case "over_campaign_cap":
			status = "skipped_cap"
		default:
			// invalid_phone / duplicate / missing_opt_in /
			// missing_variable: no trustworthy recipient row; the
			// individual audit entry below is the record.
		}
		if status != "" {
			varsJSON, _ := json.Marshal(row.Variables)
			recipients = append(recipients, &store.BlastRecipient{
				Phone: row.Phone, JID: row.Phone + "@s.whatsapp.net",
				VariablesJSON: string(varsJSON), OptInSource: row.OptInSource,
				OptInAt: row.OptInAt, Status: status,
			})
		}
		if row.Reason != "" {
			audit = append(audit, store.BlastAuditEntry{
				ActorUserID: actor.User.ID, Action: "recipient_skipped", CreatedAt: now,
				Detail: map[string]any{"row": row.RowNum, "phone": row.Phone,
					"phone_raw": row.PhoneRaw, "reason": row.Reason, "phase": "creation"},
			})
		}
	}
	if s.createBeforeInsertHook != nil {
		s.createBeforeInsertHook()
	}
	if err := s.st.CreateBlastCampaign(ctx, actor.User.ID, campaign, recipients, optIns, audit); err != nil {
		if errors.Is(err, store.ErrBlastActorNotSuperAdmin) {
			// Demoted/deactivated during the request: the write
			// transaction refused, nothing was written.
			return nil, false, ErrBlastForbidden
		}
		if errors.Is(err, store.ErrBlastIdempotencyExists) {
			// Lost a concurrent create race. Round 3: this path
			// re-authorizes through the SAME unified replay as a
			// normal retry — content hash, current device-pair
			// ownership, and pair resolution are all re-checked
			// NOW, so a device withdrawn between the winner's
			// insert and this return refuses (404) instead of
			// handing back the campaign.
			if s.createConflictHook != nil {
				s.createConflictHook()
			}
			existing, gerr := s.st.GetBlastCampaignByIdempotencyKey(ctx, tenantID, key)
			if gerr != nil {
				return nil, false, gerr
			}
			return s.blastReplayCampaign(ctx, actor, tenantID, existing, in, hash)
		}
		return nil, false, err
	}
	if s.createAfterInsertHook != nil {
		s.createAfterInsertHook()
	}
	// The insert transaction was the authorization linearization
	// point (round 6): the role was verified INSIDE it, so a
	// demotion landing after that commit does not refuse this
	// response — the write was authorized when it committed, it
	// is fully audited, and the engine's creator check pauses
	// its sends if the creator is no longer super-admin. The
	// alternative (refusing the response while the campaign
	// exists) would leave an undocumented-to-the-caller write.
	// Only now, after the authorized write, refresh the remote
	// device cache the engine's pair-ownership check keys on
	// (best-effort; a miss pauses the campaign fail-closed at
	// decision time rather than sending from an unverified pair).
	if _, err := s.resolveBlastDevice(ctx, actor, in.DeviceID, in.ConnectionID); err != nil {
		log.Printf("lite blast: post-create device cache refresh for campaign %s failed: %v", campaign.ID, err)
	}
	created, err := s.st.GetBlastCampaign(ctx, tenantID, campaign.ID)
	if err != nil {
		return nil, false, err
	}
	return created, true, nil
}

// ListCampaigns returns one page of the target tenant's campaigns
// with counts plus the FULL total (explicit limit/offset pagination
// — never a silent cap). Super-admin only; no device-grant scoping
// exists for the platform authority.
func (s *BlastService) ListCampaigns(ctx context.Context, actor *store.SessionUser, limit, offset int) ([]*store.BlastCampaign, int, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, 0, err
	}
	limit, offset = NormalizeBlastPage(limit, offset)
	total, err := s.st.CountBlastCampaigns(ctx, tenantID)
	if err != nil {
		return nil, 0, err
	}
	campaigns, err := s.st.ListBlastCampaigns(ctx, tenantID, limit, offset)
	return campaigns, total, err
}

// GetCampaign returns one campaign plus a page of recipients
// (tenant-scoped: another tenant's campaign id is a 404).
func (s *BlastService) GetCampaign(ctx context.Context, actor *store.SessionUser, id string, limit, offset int) (
	*store.BlastCampaign, []*store.BlastRecipient, int, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, nil, 0, err
	}
	campaign, err := s.st.GetBlastCampaign(ctx, tenantID, id)
	if err != nil {
		return nil, nil, 0, err
	}
	limit, offset = NormalizeBlastPage(limit, offset)
	recipients, total, err := s.st.ListBlastRecipients(ctx, tenantID, id, limit, offset)
	return campaign, recipients, total, err
}

// Blast page bounds: the ONE normalization every list surface
// applies BEFORE querying, and the values echoed back in the
// {data,total,limit,offset} contract are these applied values —
// an absent limit reports the default (100), never 0, and an
// over-ceiling limit reports the ceiling (500).
const (
	BlastDefaultPageLimit = 100
	BlastMaxPageLimit     = 500
)

// NormalizeBlastPage clamps limit/offset to the applied page.
func NormalizeBlastPage(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = BlastDefaultPageLimit
	}
	if limit > BlastMaxPageLimit {
		limit = BlastMaxPageLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// PauseCampaign / ResumeCampaign / CancelCampaign are CAS status
// transitions; an impossible transition is a 409, a cross-tenant
// id a 404.
func (s *BlastService) PauseCampaign(ctx context.Context, actor *store.SessionUser, id string) (*store.BlastCampaign, error) {
	return s.transition(ctx, actor, id, []string{"running"}, "paused", "campaign_paused", nil, false)
}

func (s *BlastService) ResumeCampaign(ctx context.Context, actor *store.SessionUser, id string) (*store.BlastCampaign, error) {
	// Resume re-authorizes the campaign's exact device pair
	// (round 4): a campaign paused because its pair disappeared
	// stays paused (404) until the SAME pair is back — resume
	// never migrates it to a same-storage substitute sender.
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, err
	}
	existing, err := s.st.GetBlastCampaign(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	owned, err := s.st.BlastDeviceOwnedByTenant(ctx, tenantID, existing.ConnectionID, existing.DeviceID)
	if err != nil {
		return nil, err
	}
	if !owned {
		return nil, store.ErrNotFound
	}
	if s.devices != nil {
		target, err := s.devices.ResolveDeviceExactPair(ctx, existing.DeviceID, existing.ConnectionID)
		if err != nil {
			return nil, err
		}
		if target.StorageID != existing.DeviceID || target.ConnectionID != existing.ConnectionID {
			return nil, store.ErrNotFound
		}
	}
	now := s.now()
	return s.transition(ctx, actor, id, []string{"paused"}, "running", "campaign_resumed", &now, true)
}

func (s *BlastService) CancelCampaign(ctx context.Context, actor *store.SessionUser, id string) (*store.BlastCampaign, error) {
	return s.transition(ctx, actor, id, []string{"draft", "running", "paused"}, "cancelled", "campaign_cancelled", nil, true)
}

func (s *BlastService) transition(ctx context.Context, actor *store.SessionUser, id string,
	from []string, to, action string, nextSend *time.Time, setNext bool) (*store.BlastCampaign, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, err
	}
	existing, err := s.st.GetBlastCampaign(ctx, tenantID, id)
	if err != nil {
		return nil, err // cross-tenant = 404
	}
	moved, err := s.st.TransitionBlastCampaign(ctx, tenantID, id, from, to, nextSend, setNext,
		store.BlastAuditEntry{ActorUserID: actor.User.ID, Action: action,
			DeviceID: existing.DeviceID, CreatedAt: s.now()})
	if errors.Is(err, store.ErrBlastActorNotSuperAdmin) {
		return nil, ErrBlastForbidden
	}
	if err != nil {
		return nil, err
	}
	if !moved {
		return nil, ErrBlastInvalidTransition
	}
	if s.transitionAfterWriteHook != nil {
		s.transitionAfterWriteHook()
	}
	// Round 6 linearization: the transition transaction verified
	// the role inside the write, so a demotion after that commit
	// does not refuse this response (the audited write was
	// authorized when it committed); refusing here would report
	// failure for a state change that already happened.
	return s.st.GetBlastCampaign(ctx, tenantID, id)
}

// --- Opt-outs / opt-ins ---

// AddOptOut records a manual opt-out. Returns the row and whether
// it was newly created.
func (s *BlastService) AddOptOut(ctx context.Context, actor *store.SessionUser, rawPhone, reason string) (*store.BlastOptOut, bool, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, false, err
	}
	phone, ok := NormalizeBlastPhone(rawPhone)
	if !ok {
		return nil, false, &ValidationError{Msg: "phone must be an international number (7-15 digits)"}
	}
	// Canonical identity: "+966 500…", "00966500…", JID forms all
	// record the same opt-out key preview/engine check.
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > 200 {
		return nil, false, &ValidationError{Msg: "reason must not exceed 200 characters"}
	}
	o := store.BlastOptOut{TenantID: tenantID, Phone: phone, Source: "manual",
		Reason: reason, CreatedAt: s.now()}
	defer beginBlastStopWrite()()
	created, err := s.st.AddBlastOptOut(ctx, o, actor.User.ID)
	if errors.Is(err, store.ErrBlastActorNotSuperAdmin) {
		return nil, false, ErrBlastForbidden
	}
	if err != nil {
		return nil, false, err
	}
	if !created {
		// Return the existing row (its original source/keyword).
		existing, err := s.st.GetBlastOptOut(ctx, tenantID, phone)
		if err != nil {
			return nil, false, err
		}
		return existing, false, nil
	}
	return &o, true, nil
}

// RemoveOptOut deletes an opt-out ONLY when a strictly newer
// opt-in attestation exists (opted_in_at > latest STOP); absent
// (or cross-tenant) = 404, present but not liftable = 409
// ErrBlastOptOutRemovalRefused. The address may be any canonical
// identity form ("+966 500…", "00966500…", phone JID, "lid:<id>",
// LID JID) — the store expands linked phone/LID keys, so
// unblocking by phone lifts a LID-keyed STOP once linked. The
// removal is audited with both timestamps.
func (s *BlastService) RemoveOptOut(ctx context.Context, actor *store.SessionUser, rawPhone string) error {
	_, err := s.RemoveOptOutWithState(ctx, actor, rawPhone)
	return err
}

// RemoveOptOutWithState is RemoveOptOut plus the explicit
// post-removal state (round 16 mixed state): when a liftable
// record is deleted while a STOP on an unproven identity link
// still blocks, StillSuppressed is true and the handler
// answers 409 BLAST_OPT_OUT_STILL_SUPPRESSED with
// {removed:true, still_suppressed:true} — never a misleading
// bare success. A file-side unliftable STOP refuses before
// any deletion with ErrBlastOptOutStillSuppressed
// (Removed=false, StillSuppressed=true); round 18, a DB
// pending/history STOP that still blocks under the current
// link state with no active record to delete answers the same.
func (s *BlastService) RemoveOptOutWithState(ctx context.Context, actor *store.SessionUser, rawPhone string) (*BlastOptOutRemoval, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, err
	}
	key, ok := store.CanonicalBlastIdentity(rawPhone)
	if !ok {
		return nil, store.ErrNotFound
	}
	// Round 6 zero-write ordering: removal performs NO STOP
	// maintenance before its atomic delete — the file side is
	// read-only here (engine tick/start drains the outbox), so
	// an authorization refusal at the delete transaction is
	// zero-write for the whole request. A file STOP naming this
	// identity under any linked form (phone or LID) gates the
	// lift under the same timing rule — removal only with
	// consent strictly newer than the file STOP — and even then
	// an undrained entry refuses until replay lands it, so the
	// delete transaction decides on the complete DB history.
	// An unreadable file refuses outright. The file read is
	// repeated after the consent lookup (file -> DB -> file
	// sandwich, round 6) so a STOP moving file -> DB during the
	// check is seen by the delete transaction's own latest-stop
	// recheck or by the second file read.
	verdict, err := blastFileStopVerdictForRecipient(ctx, s.st, tenantID, key, "")
	if err != nil {
		return nil, err
	}
	if verdict.unliftable {
		// File STOP reachable only via an unproven link (or a
		// pre-027 record's unverified pair): consent on a
		// candidate form never lifts it (round 15), and the
		// recipient is explicitly still suppressed (round 16).
		return &BlastOptOutRemoval{StillSuppressed: true}, ErrBlastOptOutStillSuppressed
	}
	if !verdict.liftableAt.IsZero() {
		var optIns []blaststop.OptIn
		for _, k := range verdict.consentPhones {
			optedInAt, err := s.st.LatestBlastOptInAt(ctx, tenantID, k)
			if err != nil {
				return nil, err
			}
			optIns = append(optIns, blaststop.OptIn{At: optedInAt, IdentityProven: true})
		}
		// The file STOP stands unless strictly newer proven
		// consent lifts it (blaststop decision core).
		if blaststop.Suppressed(
			[]blaststop.Stop{{At: verdict.liftableAt, IdentityProven: true}}, optIns) {
			return nil, ErrBlastOptOutRemovalRefused
		}
	}
	if err := checkBlastStopOutboxDrained(s.st); err != nil {
		return nil, err
	}
	defer beginBlastStopWrite()()
	stillSuppressed, err := s.st.DeleteBlastOptOutWithState(ctx, tenantID, key, actor.User.ID)
	if err != nil {
		if errors.Is(err, store.ErrBlastActorNotSuperAdmin) {
			return nil, ErrBlastForbidden
		}
		if errors.Is(err, ErrBlastOptOutStillSuppressed) {
			// Round 18: no active record was deleted, but a
			// pending/history STOP still blocks under the
			// current link state — removed:false, explicit.
			return &BlastOptOutRemoval{Removed: false, StillSuppressed: true}, err
		}
		return nil, err
	}
	return &BlastOptOutRemoval{Removed: true, StillSuppressed: stillSuppressed}, nil
}

// ListOptOuts / ListOptIns are the audit read surfaces
// (tenant-wide, system-admin only).
func (s *BlastService) ListOptOuts(ctx context.Context, actor *store.SessionUser, limit, offset int) ([]store.BlastOptOut, int, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, 0, err
	}
	limit, offset = NormalizeBlastPage(limit, offset)
	return s.st.ListBlastOptOuts(ctx, tenantID, limit, offset)
}

func (s *BlastService) ListOptIns(ctx context.Context, actor *store.SessionUser, limit, offset int) ([]store.BlastOptIn, int, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, 0, err
	}
	limit, offset = NormalizeBlastPage(limit, offset)
	return s.st.ListBlastOptIns(ctx, tenantID, limit, offset)
}

// --- Inbound opt-out keyword ---

// blastOptOutKeywords are the stop words recognized on inbound 1:1
// messages (Arabic + English spellings, hamza variants included).
var blastOptOutKeywords = map[string]bool{
	"إيقاف": true, "ايقاف": true, "إلغاء": true, "الغاء": true,
	"stop": true, "unsubscribe": true, "cancel": true,
}

// blastOptOutKeyword matches a SHORT inbound text (≤3 words) that
// is exactly a stop keyword or starts with one ("stop", "إيقاف",
// "stop please"). Longer texts never match — "please stop sending
// me offers" is a conversation, not an opt-out instruction, and
// false positives would silently cut a customer off. Trailing
// punctuation on the keyword is ignored.
func blastOptOutKeyword(text string) (string, bool) {
	words := strings.Fields(strings.ToLower(strings.TrimSpace(text)))
	if len(words) == 0 || len(words) > 3 {
		return "", false
	}
	first := strings.Trim(words[0], ".!؟?،,؛;:")
	if blastOptOutKeywords[first] {
		return first, true
	}
	return "", false
}

// blastStopIntent is a recognized inbound STOP: the opt-out key
// (phone digits, or 'lid:<digits>' when only LID addressing is
// known), the keyword, and any phone/LID pair learned from the
// addressing (for blast_lid_links).
type blastStopIntent struct {
	Key     string
	Keyword string
	Phone   string // resolved phone, "" when LID-only
	LID     string // lid digits, "" when phone-addressed
	// StoppedAt is the ORIGINAL message time (round 3): stop
	// ordering against opt-in/lift compares this, never ingest
	// time, so a redelivered old STOP cannot re-block.
	StoppedAt time.Time
	// LinkEvidence marks Phone+LID as a pair learned from
	// addressing/resolver/existing-link evidence (round 8): a
	// phone and a LID that are each individually valid are NOT
	// proof they are the same person, so only an evidenced pair
	// may be linked or travel as a pair in the file outbox.
	LinkEvidence bool
	// FileOutboxed marks a STOP durably recorded in the file
	// outbox because every DB write failed; replay applies it.
	FileOutboxed bool
}

// blastLIDResolver resolves a LID to a phone JID via the device
// client's whatsmeow LID store (client.Store.LIDs.GetPNForLID, the
// pinned whatsmeow's LIDStore; GOWA chatstorage carries no LID map
// Lite can read). Set on the ingest event only for the embedded
// path; remote-gateway events rely on SenderAlt addressing. Runs in
// the ingest worker, never on the whatsmeow event loop.
type blastLIDResolver func(ctx context.Context, lidJID string) (string, error)

// blastStopFromMessage recognizes a 1:1 inbound STOP and resolves
// its identity:
//   - phone chat (@s.whatsapp.net): key = phone; a LID sender/alt
//     is captured as the link pair.
//   - LID chat (@lid): the phone is resolved, in order, from the
//     sender/alt addressing (whatsmeow SenderAlt, captured into
//     IngestEvent.SenderAltJID; webhook sender fields), the device
//     client's whatsmeow LID store (resolveLID), and locally known
//     links/cached pairs (BlastPhoneForLID). When no phone is
//     resolvable, the opt-out is keyed 'lid:<digits>' WITH the
//     device it arrived on: recipients later linked to that LID are
//     blocked individually, and until then Blast sends from that
//     device pause (unresolved_lid_opt_out) rather than risk
//     messaging the stopper — fail closed, documented.
//   - groups/newsletters/status: never an opt-out.
func blastStopFromMessage(ctx context.Context, st *store.Store, tenantID string,
	msg *store.CachedMessage, senderAltJID string, resolveLID blastLIDResolver) (*blastStopIntent, bool) {
	if msg == nil || msg.IsFromMe {
		return nil, false
	}
	keyword, ok := blastOptOutKeyword(msg.Content)
	if !ok {
		return nil, false
	}
	chatJID := msg.ChatJID
	// Round 16: ONE identity-form rule — the STOP parser accepts
	// exactly the forms the cache pair-evidence verdict accepts
	// (store.CanonicalBlastIdentity on chat/sender/sender-alt:
	// phone JID incl. AD suffix, bare/+ /00 phone, <lid>@lid
	// incl. AD suffix, lid:<digits>), so an addressing form can
	// never be evidence in the cache but invisible to the STOP
	// parser, or vice versa.
	phoneFromJID := func(jid string) (string, bool) {
		return NormalizeBlastPhone(jid)
	}
	lidFromJID := func(jid string) string {
		if key, ok := store.CanonicalBlastIdentity(jid); ok && strings.HasPrefix(key, "lid:") {
			return strings.TrimPrefix(key, "lid:")
		}
		return ""
	}
	intent := &blastStopIntent{Keyword: keyword, StoppedAt: blastMessageTime(msg)}
	// Learn any pair the addressing carries — evidence quality
	// (round 14 follow-up, Instinct on #278): this is an INBOUND
	// 1:1 message, so chat, sender and sender-alt (whatsmeow
	// SenderAlt: the sender's alternate addressing) must all
	// name the SAME remote party. The pair is evidence only
	// when every form agrees: at most one distinct phone and
	// one distinct LID across the three fields. Conflicting
	// forms (different parties in chat vs sender/alt) prove
	// nothing — no link is learned and the STOP keys by the
	// chat form alone, unresolved/fail-closed. Outgoing
	// messages never reach here (IsFromMe returns above), and
	// outgoing cached rows are not pair evidence in the store
	// expander either.
	phones := map[string]bool{}
	lids := map[string]bool{}
	for _, jid := range []string{chatJID, msg.SenderJID, senderAltJID} {
		if phone, ok := phoneFromJID(jid); ok {
			phones[phone] = true
		}
		if lid := lidFromJID(jid); lid != "" {
			lids[lid] = true
		}
	}
	addressingConsistent := len(phones) <= 1 && len(lids) <= 1
	if addressingConsistent {
		for phone := range phones {
			intent.Phone = phone
		}
		for lid := range lids {
			intent.LID = lid
		}
	}
	chatKey, chatOK := store.CanonicalBlastIdentity(chatJID)
	switch {
	case chatOK && !strings.HasPrefix(chatKey, "lid:"):
		intent.Phone, intent.Key = chatKey, chatKey
	case chatOK: // LID chat, any accepted LID form
		intent.LID = strings.TrimPrefix(chatKey, "lid:")
		if !addressingConsistent {
			// Conflicting addressing: key by the LID chat alone;
			// no resolver/link adoption on unproven identity.
			intent.Phone = ""
			intent.Key = "lid:" + intent.LID
			return intent, true
		}
		if intent.Phone == "" && resolveLID != nil {
			if pnJID, err := resolveLID(ctx, chatJID); err == nil {
				if phone, ok := phoneFromJID(pnJID); ok {
					intent.Phone = phone
				}
			}
		}
		if intent.Phone == "" && st != nil {
			if resolved, err := st.BlastPhoneForLID(ctx, tenantID, intent.LID); err == nil {
				intent.Phone = resolved
			}
		}
		if intent.Phone != "" {
			intent.Key = intent.Phone
		} else {
			intent.Key = "lid:" + intent.LID
		}
	default:
		return nil, false // groups/newsletters/status: no 1:1 identity
	}
	intent.LinkEvidence = intent.Phone != "" && intent.LID != ""
	return intent, true
}

// errBlastStopRecord marks a STOP that could be recorded NOWHERE
// durable — DB write failed AND the file outbox append failed:
// ingestion must retry/redeliver, never dedup-swallow the STOP.
// When the DB fails but the file outbox (append+fsync in the Lite
// storage directory, blast_stop_outbox.go) succeeds, the STOP is
// durable and retryable: ingestion proceeds, and replay at engine
// start/tick applies it to the DB and
// clears the file entry. A duplicate redelivery still finalizes a
// recorded pending row.
var errBlastStopRecord = errors.New("lite blast: record STOP pending failed")

// blastStopRecordHook is a test seam (white-box tests inject a
// DB-write failure); nil in production.
var blastStopRecordHook func() error

// blastStopFingerprintMsgID extracts the message-id suffix of a
// STOP fingerprint (raw gateway form or canonical form), "" when
// the fingerprint carries none.
func blastStopFingerprintMsgID(fingerprint string) string {
	if i := strings.LastIndex(fingerprint, "::"); i >= 0 && i+2 < len(fingerprint) {
		return fingerprint[i+2:]
	}
	return ""
}

// canonicalBlastDeviceScope normalizes a device id for
// same-event scope comparison (phone JID / bare digits / LID
// forms converge; anything else is its trimmed self).
func canonicalBlastDeviceScope(deviceID string) string {
	if k, ok := store.CanonicalBlastIdentity(deviceID); ok {
		return k
	}
	return strings.TrimSpace(deviceID)
}

// blastStopSameEvent reports whether a file entry and a fresh
// STOP copy are the same event: identical fingerprint, or the
// same message id under an overlapping identity key (round 6 —
// addressing-form redelivery).
func blastStopSameEvent(entry blastStopOutboxEntry, fingerprint string, intent *blastStopIntent, deviceID, connectionID string) bool {
	// Round 7 device/connection scope: identical message ids on
	// different devices/connections are different events and
	// never merge (device compared in canonical naming forms).
	if entry.ConnectionID != connectionID ||
		canonicalBlastDeviceScope(entry.DeviceID) != canonicalBlastDeviceScope(deviceID) {
		return false
	}
	entryFingerprint, entryKeys := entry.Fingerprint, entry.entryKeys()
	if entryFingerprint == fingerprint {
		return true
	}
	msgID := blastStopFingerprintMsgID(fingerprint)
	if msgID == "" || blastStopFingerprintMsgID(entryFingerprint) != msgID {
		return false
	}
	mine := map[string]bool{}
	for _, raw := range []string{intent.Key, intent.Phone} {
		if k, ok := store.CanonicalBlastIdentity(raw); ok {
			mine[k] = true
		}
	}
	if intent.LID != "" {
		mine["lid:"+intent.LID] = true
	}
	for _, k := range entryKeys {
		if mine[k] {
			return true
		}
	}
	return false
}

// canonicalBlastStopFingerprint rebuilds the STOP event
// fingerprint over canonical identity (round 6, see
// recordBlastStopPending). A fingerprint without a message id
// is returned unchanged (nothing stable to bind).
func canonicalBlastStopFingerprint(ctx context.Context, st *store.Store, tenantID,
	fingerprint string, intent *blastStopIntent, deviceID, connectionID string) string {
	msgID := blastStopFingerprintMsgID(fingerprint)
	if msgID == "" {
		return fingerprint
	}
	seen := map[string]bool{}
	var keys []string
	add := func(raw string) {
		if k, ok := store.CanonicalBlastIdentity(raw); ok && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	add(intent.Key)
	add(intent.Phone)
	if intent.LID != "" {
		add("lid:" + intent.LID)
	}
	// Expand through known links/cached pairs so a copy that
	// knows only the LID and a copy that knows only the phone
	// converge once the link exists. A lookup failure (DB down —
	// the file-outbox path) keeps the addressing-known set; the
	// store's message-id-suffix match covers the rest.
	if st != nil {
		for _, seed := range []string{intent.Key, intent.Phone} {
			if seed == "" {
				continue
			}
			if expanded, err := st.BlastIdentityKeys(ctx, tenantID, seed, ""); err == nil {
				for _, k := range expanded {
					add(k)
				}
			}
		}
	}
	sort.Strings(keys)
	device := strings.TrimSpace(deviceID)
	if k, ok := store.CanonicalBlastIdentity(device); ok {
		device = k
	}
	return "blast-stop::" + strings.TrimSpace(connectionID) + "::" + device +
		"::" + strings.Join(keys, ",") + "::" + msgID
}

// recordBlastStopPending durably records the STOP intent in the
// outbox BEFORE the message dedup claim, learns the LID link, and
// withdraws any away reply queued for this chat before the STOP.
// DB first; on DB failure the durable file outbox; only when both
// fail does ingestion fail (retry/redelivery — the message is not
// yet persisted or deduplicated, so a retry can succeed).
func recordBlastStopPending(ctx context.Context, st *store.Store, tenantID, fingerprint string,
	msg *store.CachedMessage, senderAltJID, deviceID, connectionID string,
	resolveLID blastLIDResolver) (*blastStopIntent, error) {
	intent, ok := blastStopFromMessage(ctx, st, tenantID, msg, senderAltJID, resolveLID)
	if !ok {
		return nil, nil
	}
	defer beginBlastStopWrite()()
	// Identity-stable STOP fingerprint (round 6): the raw
	// gateway fingerprint embeds the chat JID as addressed, so
	// the same STOP event redelivered under a different form
	// (LID chat vs phone chat, AD-suffixed JID) minted a
	// different fingerprint and lost first-instant dedup. The
	// canonical fingerprint binds (connection, canonical device,
	// the SORTED identity-key set — intent phone/LID expanded
	// through BlastIdentityKeys links/cached pairs — and the
	// message id), so every addressing form of the same event
	// that knows the same identity set mints the same
	// fingerprint; the store additionally matches the same
	// message-id suffix under any identity key for copies minted
	// before a link was learned.
	fingerprint = canonicalBlastStopFingerprint(ctx, st, tenantID, fingerprint, intent, deviceID, connectionID)
	// First-instant-wins across file + DB (round 5): if this same
	// STOP event (same fingerprint) is already durable in the file
	// outbox with an earlier instant — first copy arrived while
	// the DB was down, this copy reaches the DB before replay —
	// the file instant is canonical and this copy must not stamp
	// its later receipt time into the DB. (The store re-asserts
	// the same minimum at replay, covering every other order.)
	// An unreadable file does not block recording the STOP in the
	// DB: decisions fail closed on the unreadable file meanwhile.
	if fingerprint != "" {
		if entries, err := blastStopOutboxEntries(st); err == nil {
			for _, entry := range entries {
				if entry.TenantID != tenantID ||
					!blastStopSameEvent(entry, fingerprint, intent, deviceID, connectionID) {
					continue
				}
				// Adopt the first copy's fingerprint so every
				// record of this event shares one identity.
				fingerprint = entry.Fingerprint
				if at := entry.stoppedAt(); at.Before(intent.StoppedAt) {
					intent.StoppedAt = at
				}
				// Round 10: adopt from the validated identity set
				// (primary key included) — an entry naming one form
				// only in its key still carries the evidenced pair.
				if pairPhone, pairLID, paired := entry.identityPair(); paired {
					if intent.Phone == "" {
						intent.Phone = pairPhone
					}
					if intent.LID == "" {
						intent.LID = pairLID
					}
					intent.LinkEvidence = intent.Phone != "" && intent.LID != ""
				}
			}
		}
	}
	// Bind identity BEFORE comparing/recording the event (round
	// 7): when this redelivery itself reveals the phone<->LID
	// link for the first time, learn it first (evidenced pair
	// only, round 8) and pass both identity keys to the store,
	// so the first instant is found under the other key form
	// instead of adopting this copy's newer receipt stamp. A
	// link failure does not block recording: the explicit keys
	// still bind the comparison.
	if intent.LinkEvidence {
		if err := st.LinkBlastLID(ctx, tenantID, intent.Phone, intent.LID); err != nil {
			log.Printf("lite blast: learn LID link before STOP record failed (explicit identity keys still bind): %v", err)
		}
	}
	identityKeys := []string{intent.Key}
	if intent.LinkEvidence {
		identityKeys = append(identityKeys, intent.Phone, "lid:"+intent.LID)
	} else if intent.LID != "" && intent.Phone == "" {
		identityKeys = append(identityKeys, "lid:"+intent.LID)
	}
	var dbErr error
	if blastStopRecordHook != nil {
		dbErr = blastStopRecordHook()
	}
	if dbErr == nil {
		dbErr = st.RecordBlastOptOutPendingAtWithKeys(ctx, tenantID, intent.Key, intent.Keyword,
			fingerprint, deviceID, connectionID, intent.StoppedAt, identityKeys)
	}
	if dbErr != nil {
		// Every DB write failed: the file outbox is the durable,
		// retryable record (append + fsync). Replay applies it
		// when the DB recovers; its original stop time travels
		// with it, so a late replay cannot outrank newer consent.
		entry := blastStopOutboxEntry{
			TenantID: tenantID, Key: intent.Key, Keyword: intent.Keyword,
			Fingerprint: fingerprint, DeviceID: deviceID, ConnectionID: connectionID,
			StoppedAtUnix: intent.StoppedAt.Unix(),
		}
		if intent.LinkEvidence {
			entry.Phone, entry.LID, entry.LinkEvidence = intent.Phone, intent.LID, true
			entry.LinkEvidenceVersion = blastLinkEvidenceVersionCurrent
		} else if intent.Phone != "" && intent.LID == "" {
			entry.Phone = intent.Phone
		} else if intent.LID != "" && intent.Phone == "" {
			entry.LID = intent.LID
		}
		if ferr := appendBlastStopOutbox(st, entry); ferr != nil {
			return nil, fmt.Errorf("%w: db: %v; file outbox: %v", errBlastStopRecord, dbErr, ferr)
		}
		intent.FileOutboxed = true
		log.Printf("lite blast: STOP for tenant %s recorded in file outbox (DB write failed: %v); replay will apply it", tenantID, dbErr)
		return intent, nil
	}
	// Adopt the canonical first instant the store recorded for
	// this event (round 6): a redelivery under a different
	// identity form may have arrived with a receipt stamp, but
	// the pending row carries the same-event first instant.
	if at, ok, err := st.BlastPendingStopAt(ctx, tenantID, intent.Key); err == nil && ok && at.Before(intent.StoppedAt) {
		intent.StoppedAt = at
	}
	// Withdraw a queued away reply for this chat (both addressing
	// forms): a reply scheduled before the STOP must not fire
	// after it. Fire-time opt-out re-check is the backstop.
	jids := []string{msg.ChatJID}
	if intent.Phone != "" {
		jids = append(jids, intent.Phone+"@s.whatsapp.net")
	}
	if intent.LID != "" {
		jids = append(jids, intent.LID+"@lid")
	}
	if _, err := st.DeletePendingAwayRepliesForChat(ctx, tenantID, connectionID, deviceID, jids...); err != nil {
		log.Printf("lite blast: withdraw pending away reply on STOP failed (fire-time check remains): %v", err)
	}
	return intent, nil
}

// finalizeBlastStop moves a pending STOP into blast_opt_outs.
// Failure leaves the pending row (which already blocks sends) for
// the engine tick / a redelivery to retry — never silent loss. A
// file-outboxed STOP is applied by outbox replay instead.
func finalizeBlastStop(ctx context.Context, st *store.Store, tenantID string, intent *blastStopIntent) {
	if intent == nil {
		return
	}
	defer beginBlastStopWrite()()
	if intent.FileOutboxed {
		// Applied by outbox replay (engine start/tick, preview,
		// create) once the DB recovers.
		return
	}
	if _, err := st.FinalizeBlastOptOutPending(ctx, tenantID, intent.Key); err != nil {
		log.Printf("lite blast: inbound opt-out finalize failed (pending row retained, sends blocked): %v", err)
	}
}

// blastMessageTime is the STOP event's original message time:
// TimestampMs when present, else the RFC3339 Timestamp. STOP
// TIMING POLICY (round 4): a missing/invalid timestamp is treated
// as the RECEIPT time (now), and a future-skewed timestamp is
// clamped to receipt — a fresh STOP therefore blocks, and cannot
// outrank consent given after it was actually received. The same
// event redelivered later (same fingerprint) keeps its first
// recorded instant in the store, so a receipt-time STOP cannot
// flip a documented newer opt-in/lift on redelivery/replay; only
// a new STOP event with a newer time can.
func blastMessageTime(msg *store.CachedMessage) time.Time {
	now := time.Now().UTC()
	var t time.Time
	switch {
	case msg.TimestampMs > 0:
		t = time.UnixMilli(msg.TimestampMs).UTC()
	case msg.Timestamp != "":
		if parsed, err := time.Parse(time.RFC3339, msg.Timestamp); err == nil {
			t = parsed.UTC()
		}
	}
	if t.IsZero() || t.After(now) {
		return now
	}
	return t
}

// blastPhoneFromChatJID extracts the canonical opt-out key naming
// a 1:1 chat: phone digits for @s.whatsapp.net, 'lid:<digits>'
// for @lid, "" else.
func blastPhoneFromChatJID(chatJID string) string {
	key, ok := store.CanonicalBlastIdentity(chatJID)
	if !ok {
		return ""
	}
	return key
}

// isBlastStopMessage reports whether an inbound message is a STOP
// (used to suppress the away reply: a STOP never gets an automatic
// business-hours response).
func isBlastStopMessage(msg *store.CachedMessage) bool {
	if msg == nil || msg.IsFromMe {
		return false
	}
	if !strings.HasSuffix(msg.ChatJID, "@s.whatsapp.net") &&
		!strings.HasSuffix(msg.ChatJID, "@lid") {
		return false
	}
	_, ok := blastOptOutKeyword(msg.Content)
	return ok
}
