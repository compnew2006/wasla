package handler_test

// Env-gated isolated load/permissions harness for Wasla.
//
// It is intentionally a test file: it can mount the real Lite HTTP
// surface with fake embedded devices/sender/group/schedule backends
// and a fake remote GOWA gateway over loopback HTTP, while keeping
// every byte of state in a caller-provided temporary Lite DB. It
// never links a real WhatsApp device and never enables Blast.
//
// Run example (from src/):
//   WASLA_LOAD=1 WASLA_LOAD_STAGE=smoke WASLA_LOAD_TENANTS=10 \
//   WASLA_LOAD_USERS=100 WASLA_LOAD_MESSAGES=10000 \
//   WASLA_LOAD_DB=/abs/path/load.db WASLA_LOAD_OUT=/abs/path/smoke.json \
//   go test ./internal/lite/handler -run TestWaslaLoadPermissionsHarness -count=1 -timeout 30m -v

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	domainChat "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chat"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	domainMessage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/message"
	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/gofiber/fiber/v3"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

type loadConfig struct {
	Stage        string
	Tenants      int
	Users        int
	Messages     int
	Concurrency  int
	ChatsPerTen  int
	FuzzPercent  int
	Permissions  bool
	Mixed        bool
	DBPath       string
	OutPath      string
	MaxDBBytes   int64
	MinFreeBytes int64
	// Resume/chunking: a long stage runs as documented chunks
	// against ONE DB. Offset is the global message index this chunk
	// starts at; IDs/fuzz/duplicates derive from the global index,
	// so re-running a chunk after a cell restart dedups instead of
	// recounting. Resume reloads the seeded tenants/users from the
	// existing DB instead of deleting and reseeding it.
	Resume      bool
	Offset      int
	UsersLoad   bool
	Verify      bool
	ReloadUsers bool
	MixedSuffix string
}

type loadTenant struct {
	Index        int
	ID           string
	Name         string
	AdminID      int64
	AdminToken   string
	ConnectionID string
	Secret       string
	DeviceID     string // storage JID
	SlotID       string
	Canary       string
	RoleIDs      map[string]int64
}

type loadUser struct {
	ID       int64
	Tenant   int
	Username string
	Token    string
	Role     string
}

type loadEnv struct {
	t            *testing.T
	cfg          loadConfig
	st           *store.Store
	app          *fiber.App
	gateway      *fakeGateway
	sender       *countingSender
	hub          *teeHub
	realHub      *ws.Hub
	tenants      []*loadTenant
	users        []loadUser
	superToken   string
	passwordHash string
	started      time.Time
	result       *loadResult
}

type loadResult struct {
	Stage        string         `json:"stage"`
	StartedAt    string         `json:"started_at"`
	FinishedAt   string         `json:"finished_at,omitempty"`
	Config       map[string]any `json:"config"`
	Seed         map[string]any `json:"seed,omitempty"`
	Permissions  map[string]any `json:"permissions,omitempty"`
	Security     map[string]any `json:"security,omitempty"`
	UsersLoad    map[string]any `json:"users_load,omitempty"`
	MessagesLoad map[string]any `json:"messages_load,omitempty"`
	MixedLoad    map[string]any `json:"mixed_load,omitempty"`
	Verification map[string]any `json:"verification,omitempty"`
	Resources    map[string]any `json:"resources,omitempty"`
	Failures     []string       `json:"failures,omitempty"`
	Notes        []string       `json:"notes,omitempty"`
}

// teeHub counts broadcasts and forwards them to the real WS hub, so
// load phases measure broadcast volume while WS probes exercise the
// production hub/filter/ticket path.
type teeHub struct {
	real       *ws.Hub
	broadcasts atomic.Int64
}

func (h *teeHub) Broadcast(tenantID string, ev ws.WsEvent) {
	h.broadcasts.Add(1)
	if h.real != nil {
		h.real.Broadcast(tenantID, ev)
	}
}
func (h *teeHub) BroadcastBridgeStatus() {
	if h.real != nil {
		h.real.BroadcastBridgeStatus()
	}
}

type countingSender struct {
	seq        atomic.Int64
	textCalls  atomic.Int64
	otherCalls atomic.Int64
}

func (s *countingSender) next(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, s.seq.Add(1))
}
func (s *countingSender) SendText(_ context.Context, _ domainSend.MessageRequest) (domainSend.GenericResponse, error) {
	s.textCalls.Add(1)
	return domainSend.GenericResponse{MessageID: s.next("emb"), Status: "Message sent"}, nil
}
func (s *countingSender) SendImage(_ context.Context, _ domainSend.ImageRequest) (domainSend.GenericResponse, error) {
	s.otherCalls.Add(1)
	return domainSend.GenericResponse{MessageID: s.next("img"), Status: "Message sent"}, nil
}
func (s *countingSender) SendFile(_ context.Context, _ domainSend.FileRequest) (domainSend.GenericResponse, error) {
	s.otherCalls.Add(1)
	return domainSend.GenericResponse{MessageID: s.next("file"), Status: "Message sent"}, nil
}
func (s *countingSender) SendVideo(_ context.Context, _ domainSend.VideoRequest) (domainSend.GenericResponse, error) {
	s.otherCalls.Add(1)
	return domainSend.GenericResponse{MessageID: s.next("vid"), Status: "Message sent"}, nil
}
func (s *countingSender) SendAudio(_ context.Context, _ domainSend.AudioRequest) (domainSend.GenericResponse, error) {
	s.otherCalls.Add(1)
	return domainSend.GenericResponse{MessageID: s.next("aud"), Status: "Message sent"}, nil
}
func (s *countingSender) SendForward(_ context.Context, req domainSend.ForwardRequest) (domainSend.GenericResponse, error) {
	s.otherCalls.Add(1)
	return domainSend.GenericResponse{MessageID: "fwd-" + req.MessageID, Status: "Message sent"}, nil
}
func (s *countingSender) SendPoll(_ context.Context, _ domainSend.PollRequest) (domainSend.GenericResponse, error) {
	s.otherCalls.Add(1)
	return domainSend.GenericResponse{MessageID: s.next("poll"), Status: "Message sent"}, nil
}
func (s *countingSender) SendLink(_ context.Context, _ domainSend.LinkRequest) (domainSend.GenericResponse, error) {
	s.otherCalls.Add(1)
	return domainSend.GenericResponse{MessageID: s.next("link"), Status: "Message sent"}, nil
}

func (s *countingSender) SendChatPresence(_ context.Context, _ domainSend.ChatPresenceRequest) (domainSend.GenericResponse, error) {
	s.otherCalls.Add(1)
	return domainSend.GenericResponse{Status: "ok"}, nil
}

type countingMessenger struct{ calls atomic.Int64 }

func (m *countingMessenger) ReactMessage(_ context.Context, _ domainMessage.ReactionRequest) (domainMessage.GenericResponse, error) {
	m.calls.Add(1)
	return domainMessage.GenericResponse{MessageID: "react-1", Status: "ok"}, nil
}
func (m *countingMessenger) RevokeMessage(_ context.Context, _ domainMessage.RevokeRequest) (domainMessage.GenericResponse, error) {
	m.calls.Add(1)
	return domainMessage.GenericResponse{MessageID: "revoke-1", Status: "ok"}, nil
}
func (m *countingMessenger) UpdateMessage(_ context.Context, req domainMessage.UpdateMessageRequest) (domainMessage.GenericResponse, error) {
	m.calls.Add(1)
	return domainMessage.GenericResponse{MessageID: req.MessageID, Status: "ok"}, nil
}
func (m *countingMessenger) PollVote(_ context.Context, req domainMessage.PollVoteRequest) (domainMessage.GenericResponse, error) {
	m.calls.Add(1)
	return domainMessage.GenericResponse{MessageID: req.MessageID, Status: "ok"}, nil
}

type loadCountingChatter struct{}

func (loadCountingChatter) RequestChatHistory(_ context.Context, req domainChat.RequestChatHistoryRequest) (domainChat.RequestChatHistoryResponse, error) {
	return domainChat.RequestChatHistoryResponse{Status: "ok", ChatJID: req.ChatJID, RequestedCount: req.Count}, nil
}

// fakeGateway is a loopback-only GOWA-shaped HTTP server. The Basic
// Auth username selects the tenant's device list, so one server can
// stand in for many isolated remote gateways without cross-tenant
// device visibility in the harness itself.
type fakeGateway struct {
	srv           *httptest.Server
	mu            sync.Mutex
	devicesByUser map[string][]map[string]any
	sendCalls     atomic.Int64
	deviceCalls   atomic.Int64
	otherCalls    atomic.Int64
	seq           atomic.Int64
}

func newFakeGateway(t *testing.T) *fakeGateway {
	t.Helper()
	g := &fakeGateway{devicesByUser: map[string][]map[string]any{}}
	mux := http.NewServeMux()
	writeEnv := func(w http.ResponseWriter, results any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "SUCCESS", "message": "ok", "results": results})
	}
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		g.deviceCalls.Add(1)
		user, _, _ := r.BasicAuth()
		g.mu.Lock()
		devices := append([]map[string]any(nil), g.devicesByUser[user]...)
		g.mu.Unlock()
		if devices == nil {
			devices = []map[string]any{}
		}
		writeEnv(w, map[string]any{
			"data":       devices,
			"pagination": map[string]any{"limit": len(devices), "offset": 0, "total": len(devices)},
		})
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, _ *http.Request) {
		writeEnv(w, map[string]any{"version": "load-fake", "os": "linux", "base_path": "", "max_file_size": 20971520, "max_video_size": 20971520, "max_image_size": 20971520})
	})
	mux.HandleFunc("/send/message", func(w http.ResponseWriter, r *http.Request) {
		g.sendCalls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		n := g.seq.Add(1)
		results := map[string]any{"message_id": fmt.Sprintf("gw-%d", n), "status": "Message sent"}
		if strings.Contains(string(raw), "scheduled_at") {
			results["schedule_id"] = fmt.Sprintf("sch-gw-%d", n)
			results["status"] = "Message scheduled"
		}
		writeEnv(w, results)
	})
	mux.HandleFunc("/send/schedules", func(w http.ResponseWriter, _ *http.Request) {
		writeEnv(w, map[string]any{"data": []any{}, "pagination": map[string]any{"limit": 25, "offset": 0, "total": 0}})
	})
	mux.HandleFunc("/send/schedules/", func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		id := ""
		if len(parts) >= 3 {
			id = parts[2]
		}
		writeEnv(w, map[string]any{"id": id, "message_type": "text", "phone": "966600000000", "summary": "fake", "status": "active"})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		g.otherCalls.Add(1)
		// Generic successful GOWA-shaped response for status/login/
		// chats/groups/newsletters/calls probes. Functional assertions
		// in this harness do not depend on these payloads beyond the
		// Lite gate/service accepting the fake gateway answer.
		switch {
		case strings.HasSuffix(r.URL.Path, "/status"):
			writeEnv(w, map[string]any{"device_id": r.Header.Get("X-Device-Id"), "is_connected": true, "is_logged_in": true, "is_business": false})
		case strings.HasSuffix(r.URL.Path, "/login/code"):
			writeEnv(w, map[string]any{"device_id": "slot", "pair_code": "1234-5678"})
		case strings.HasSuffix(r.URL.Path, "/login"):
			writeEnv(w, map[string]any{"device_id": "slot", "qr_link": g.srv.URL + "/statics/qrcode/fake.png", "qr_duration": 30})
		case strings.HasPrefix(r.URL.Path, "/chat/") && strings.HasSuffix(r.URL.Path, "/messages"):
			// Simulated remote history: one message whose content the
			// view_all / redaction probes look for.
			writeEnv(w, map[string]any{"data": []map[string]any{{
				"id": "remote-history-1", "chat_jid": "9666000000000@s.whatsapp.net",
				"sender_jid": "9666000000000@s.whatsapp.net", "content": "remote-history-secret",
				"timestamp": "2026-12-25T00:00:00Z", "is_from_me": false, "media_type": "",
				"filename": "", "url": "", "file_length": 0,
				"created_at": "2026-12-25T00:00:00Z", "updated_at": "2026-12-25T00:00:00Z",
			}}, "pagination": map[string]any{"limit": 50, "offset": 0, "total": 1}})
		case r.URL.Path == "/chats":
			writeEnv(w, map[string]any{"data": []any{}, "pagination": map[string]any{"limit": 50, "offset": 0, "total": 0}})
		default:
			writeEnv(w, map[string]any{})
		}
	})
	g.srv = httptest.NewServer(mux)
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGateway) addDevice(username, slotID, storageJID, phone string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.devicesByUser[username] = append(g.devicesByUser[username], map[string]any{
		"id": slotID, "phone_number": phone, "display_name": "Load " + slotID,
		"state": "logged_in", "jid": storageJID, "created_at": "2026-12-25T00:00:00Z",
	})
}

func loadEnvInt(name string, def int) int {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func loadConfigFromEnv(t *testing.T) loadConfig {
	t.Helper()
	cfg := loadConfig{
		Stage:        os.Getenv("WASLA_LOAD_STAGE"),
		Tenants:      loadEnvInt("WASLA_LOAD_TENANTS", 10),
		Users:        loadEnvInt("WASLA_LOAD_USERS", 100),
		Messages:     loadEnvInt("WASLA_LOAD_MESSAGES", 10000),
		Concurrency:  loadEnvInt("WASLA_LOAD_CONCURRENCY", 32),
		ChatsPerTen:  loadEnvInt("WASLA_LOAD_CHATS_PER_TENANT", 100),
		FuzzPercent:  loadEnvInt("WASLA_LOAD_FUZZ_PERCENT", 2),
		Permissions:  os.Getenv("WASLA_LOAD_PERMISSIONS") != "0",
		Mixed:        os.Getenv("WASLA_LOAD_MIXED") != "0",
		DBPath:       os.Getenv("WASLA_LOAD_DB"),
		OutPath:      os.Getenv("WASLA_LOAD_OUT"),
		MaxDBBytes:   int64(loadEnvInt("WASLA_LOAD_MAX_DB_MB", 8192)) << 20,
		MinFreeBytes: int64(loadEnvInt("WASLA_LOAD_MIN_FREE_MB", 10240)) << 20,
		Resume:       os.Getenv("WASLA_LOAD_RESUME") == "1",
		Offset:       loadEnvInt("WASLA_LOAD_OFFSET", 0),
		UsersLoad:    os.Getenv("WASLA_LOAD_USERS_LOAD") != "0",
		Verify:       os.Getenv("WASLA_LOAD_VERIFY") != "0",
		ReloadUsers:  os.Getenv("WASLA_LOAD_RELOAD_USERS") != "0",
		MixedSuffix:  os.Getenv("WASLA_LOAD_MIXED_SUFFIX"),
	}
	if cfg.Stage == "" {
		cfg.Stage = "smoke"
	}
	require.Greater(t, cfg.Tenants, 1)
	require.GreaterOrEqual(t, cfg.Users, cfg.Tenants)
	require.GreaterOrEqual(t, cfg.Messages, 0)
	require.GreaterOrEqual(t, cfg.Offset, 0)
	require.Greater(t, cfg.Concurrency, 0)
	require.NotEmpty(t, cfg.DBPath, "WASLA_LOAD_DB is required")
	require.NotEmpty(t, cfg.OutPath, "WASLA_LOAD_OUT is required")
	require.True(t, filepath.IsAbs(cfg.DBPath))
	require.True(t, filepath.IsAbs(cfg.OutPath))
	// Hard guard: the harness DB must live under the workspace load
	// results area, never a production-looking path.
	require.Contains(t, cfg.DBPath, "wasla-load-results")
	return cfg
}

func TestWaslaLoadPermissionsHarness(t *testing.T) {
	if os.Getenv("WASLA_LOAD") != "1" {
		t.Skip("set WASLA_LOAD=1 to run the isolated load/permissions harness")
	}
	// Blast must stay locked in every harness run.
	t.Setenv(service.BlastFeatureGateEnv, "")
	cfg := loadConfigFromEnv(t)
	env := &loadEnv{t: t, cfg: cfg, started: time.Now().UTC()}
	env.result = &loadResult{
		Stage: cfg.Stage, StartedAt: env.started.Format(time.RFC3339),
		Config: map[string]any{
			"tenants": cfg.Tenants, "users_target": cfg.Users, "messages_target": cfg.Messages,
			"concurrency": cfg.Concurrency, "chats_per_tenant": cfg.ChatsPerTen,
			"fuzz_percent": cfg.FuzzPercent, "permissions": cfg.Permissions, "mixed": cfg.Mixed,
			"db_path": cfg.DBPath, "max_db_bytes": cfg.MaxDBBytes, "min_free_bytes": cfg.MinFreeBytes,
			"resume": cfg.Resume, "offset": cfg.Offset,
			"go_version": runtime.Version(), "gomaxprocs": runtime.GOMAXPROCS(0), "num_cpu": runtime.NumCPU(),
		},
		Notes: []string{
			"Synthetic data only; loopback fake GOWA gateway; no real WhatsApp device/message; Blast gate locked.",
			"Bulk users/sessions are seeded through store APIs with one precomputed bcrypt hash to avoid measuring 10k bcrypt hashes as permission throughput; sampled real HTTP login and HTTP user creation are measured separately.",
			"Messages enter through signed HTTP webhooks (HMAC + handler + EventIngest + SQLite + broadcast counter). Whatsmeow/live WhatsApp and external network are bypassed.",
			"Outbound sends in functional/mixed phases go to the fake gateway HTTP server or fake embedded sender, never WhatsApp.",
		},
	}
	defer env.writeResult()

	env.setup()
	env.seed()

	if cfg.Permissions {
		env.runPermissionMatrix()
		env.runSecurityProbes()
		env.runWSProbes()
	}
	if cfg.UsersLoad {
		env.runUsersLoad()
	}
	if cfg.Messages > 0 {
		env.runMessagesLoad()
	}
	if cfg.Mixed && cfg.Messages > 0 {
		env.runMixedLoad()
	}
	if cfg.Verify {
		env.verifyFinal()
	}
	env.result.Resources = env.resourceSnapshot("final")
	env.result.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	if len(env.result.Failures) > 0 {
		t.Fatalf("load harness failures: %s", strings.Join(env.result.Failures, "; "))
	}
}

func (e *loadEnv) fail(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	e.result.Failures = append(e.result.Failures, msg)
	e.t.Logf("FAIL: %s", msg)
}

func (e *loadEnv) writeResult() {
	if e.result.FinishedAt == "" {
		e.result.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if err := os.MkdirAll(filepath.Dir(e.cfg.OutPath), 0o700); err != nil {
		e.t.Logf("write result mkdir: %v", err)
		return
	}
	raw, err := json.MarshalIndent(e.result, "", "  ")
	if err != nil {
		e.t.Logf("marshal result: %v", err)
		return
	}
	if err := os.WriteFile(e.cfg.OutPath, append(raw, '\n'), 0o600); err != nil {
		e.t.Logf("write result: %v", err)
	}
}

func (e *loadEnv) setup() {
	t := e.t
	require.NoError(t, os.MkdirAll(filepath.Dir(e.cfg.DBPath), 0o700))
	if !e.cfg.Resume {
		for _, suffix := range []string{"", "-wal", "-shm", ".key"} {
			_ = os.Remove(e.cfg.DBPath + suffix)
		}
	}
	st, err := store.OpenLiteDB(e.cfg.DBPath)
	require.NoError(t, err)
	e.st = st
	t.Cleanup(func() { _ = st.Close() })

	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.DefaultCost)
	require.NoError(t, err)
	e.passwordHash = string(hash)
	e.gateway = newFakeGateway(t)
	e.sender = &countingSender{}
	e.hub = &teeHub{}

	chatDB, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	chatDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = chatDB.Close() })
	repo := chatstorage.NewStorageRepository(chatDB)
	require.NoError(t, repo.InitializeSchema())

	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	fakeDevices := newHandlerFakeDevices()
	devices := service.NewDeviceService(st, tenants, fakeDevices, gateways)
	inbox := service.NewInboxService(st, tenants, devices, gateways, repo, nil, nil)
	realHub := ws.NewHub(auth.ConsumeWsTicket, service.NewWsUserResolver(st), service.NewBridgeStatusProvider(devices))
	realHub.PresenceChecker = service.NewPresenceChecker(devices, inbox)
	realHub.ContentFilter = service.NewWsContentFilter(st)
	e.realHub = realHub
	e.hub.real = realHub
	t.Cleanup(func() { realHub.Stop() })
	lifecycle := service.NewLifecycleService(st, devices, &handlerFakeChatUsecase{},
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }, e.hub)
	sendSvc := service.NewSendService(st, tenants, devices, gateways, inbox,
		e.sender, &countingMessenger{}, loadCountingChatter{}, e.hub,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })
	sendSvc.SetPolicyEnforcer(lifecycle.EnforceSendPolicy)
	groupsFake := newFakeGroupHandlerUsecase()
	ingest := service.NewEventIngest(st, tenants, e.hub)

	app := fiber.New()
	app.Get("/ws", realHub.Handler())
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	handler.RegisterPublicRoutes(api, service.NewPublicService(st))
	handler.RegisterWebhookRoutes(api, ingest, gateways)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterTenancyRoutes(authed, tenants)
	handler.RegisterDeviceRoutes(authed, devices)
	handler.RegisterGatewayRoutes(authed, gateways)
	handler.RegisterInboxRoutes(authed, inbox)
	handler.RegisterSendRoutes(authed, sendSvc)
	handler.RegisterBusinessHoursRoutes(authed, service.NewBusinessHoursService(st, devices, nil, e.hub))
	handler.RegisterScheduleRoutes(authed, service.NewScheduleService(st, devices, newHandlerFakeScheduleBackend(), e.hub))
	handler.RegisterCannedRoutes(authed, service.NewCannedService(st))
	handler.RegisterUserRoutes(authed, service.NewUserService(st, tenants))
	handler.RegisterRoleRoutes(authed, service.NewRoleService(st))
	handler.RegisterAnalyticsRoutes(authed, service.NewAnalyticsService(st))
	handler.RegisterGroupRoutes(authed, service.NewGroupService(st, devices, groupsFake, groupsFake, testGroupDeviceCtx))
	handler.RegisterLifecycleRoutes(authed, lifecycle)
	handler.RegisterSettingsRoutes(authed, service.NewSettingsService(st, gateways, devices))
	handler.RegisterMiscRoutes(authed, service.NewMiscService(st, devices, nil, nil, nil, repo,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }))
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	e.app = app

	if e.cfg.Resume {
		root, err := st.GetUserByUsername(context.Background(), "root")
		require.NoError(t, err)
		e.superToken, err = st.CreateSession(context.Background(), root.ID)
		require.NoError(t, err)
	} else {
		// Super-admin through the real setup HTTP route.
		e.superToken = setupSuperAdmin(t, app, "load-bootstrap-passcode")
	}
}

func (e *loadEnv) seed() {
	if e.cfg.Resume {
		e.reloadSeed()
		return
	}
	t := e.t
	ctx := context.Background()
	start := time.Now()
	plan, err := e.st.CreatePlan(ctx, &store.Plan{Name: "load-unlimited-" + e.cfg.Stage})
	require.NoError(t, err)

	roleTemplates := map[string][]string{
		"load-reader":    {"chats:read", "notes:read", "groups:read", "schedules:read", "accounts:read"},
		"load-responder": {"chats:read", "chats:write", "chats:create", "chats:assign", "chats:close", "notes:read", "notes:write", "groups:read", "schedules:read", "schedules:write", "accounts:read"},
		"load-no-perm":   {},
	}

	for i := 0; i < e.cfg.Tenants; i++ {
		phone := fmt.Sprintf("9665%07d", 1000000+i)
		deviceID := phone + "@s.whatsapp.net"
		slotID := fmt.Sprintf("slot-%d", i)
		tenant, admin, err := e.st.CreateTenantWithAdmin(ctx,
			&store.Tenant{Name: fmt.Sprintf("Load Tenant %d", i), PlanID: plan.ID},
			&store.User{Username: fmt.Sprintf("load-admin-%d", i), DisplayName: fmt.Sprintf("Load Admin %d", i),
				Role: "admin", PasswordHash: e.passwordHash, IsActive: true})
		require.NoError(t, err)
		adminToken, err := e.st.CreateSession(ctx, admin.ID)
		require.NoError(t, err)

		lt := &loadTenant{
			Index: i, ID: tenant.ID, Name: tenant.Name, AdminID: admin.ID, AdminToken: adminToken,
			Secret: fmt.Sprintf("load-secret-%d-%s", i, e.cfg.Stage), DeviceID: deviceID, SlotID: slotID,
			Canary: fmt.Sprintf("CANARY-TENANT-%d-%s", i, e.cfg.Stage), RoleIDs: map[string]int64{},
		}
		// System roles.
		roles, err := e.st.ListRoles(ctx, tenant.ID)
		require.NoError(t, err)
		for _, r := range roles {
			lt.RoleIDs[r.Slug] = r.ID
		}
		for slug, perms := range roleTemplates {
			role, err := e.st.CreateRole(ctx, tenant.ID, slug, "load harness", slug, perms, false)
			require.NoError(t, err)
			lt.RoleIDs[slug] = role.ID
		}
		// Fake gateway device + connection + tenant mapping.
		gwUser := fmt.Sprintf("load-gw-%d", i)
		e.gateway.addDevice(gwUser, slotID, deviceID, phone)
		gateways := service.NewGatewayService(e.st)
		conn, err := gateways.CreateConnection(service.WithTenant(ctx, tenant.ID, false), service.GatewayConnectionInput{
			Name: fmt.Sprintf("Fake GW %d", i), URL: e.gateway.srv.URL,
			Username: gwUser, Password: "fake", WebhookSecret: lt.Secret, Enabled: true,
		})
		require.NoError(t, err)
		lt.ConnectionID = conn.ID
		require.NoError(t, e.st.MapDevice(ctx, deviceID, tenant.ID, fmt.Sprintf("Load Line %d", i)))
		e.tenants = append(e.tenants, lt)
		e.users = append(e.users, loadUser{ID: admin.ID, Tenant: i, Username: admin.Username, Token: adminToken, Role: "admin"})
	}

	// Bulk users to reach the target (admins included in target).
	roleCycle := []string{"agent", "load-responder", "manager", "load-reader", "agent", "load-responder", "load-no-perm", "agent"}
	seq := 0
	for len(e.users) < e.cfg.Users {
		ti := seq % e.cfg.Tenants
		lt := e.tenants[ti]
		roleSlug := roleCycle[seq%len(roleCycle)]
		roleID := lt.RoleIDs[roleSlug]
		legacy := "agent"
		if roleSlug == "admin" {
			legacy = "admin"
		}
		username := fmt.Sprintf("load-u-%d", seq)
		var pairs []store.DeviceAccessPair
		if seq%2 == 0 {
			// Half the bulk users are restricted to their tenant device.
			pairs = []store.DeviceAccessPair{{ConnectionID: lt.ConnectionID, DeviceID: lt.DeviceID}}
		}
		user, err := e.st.CreateUserWithDeviceAccess(ctx, &store.User{
			TenantID: &lt.ID, Username: username, DisplayName: "Load User " + username,
			Role: legacy, RoleID: &roleID, PasswordHash: e.passwordHash, IsActive: true,
		}, pairs)
		require.NoError(t, err)
		token, err := e.st.CreateSession(ctx, user.ID)
		require.NoError(t, err)
		e.users = append(e.users, loadUser{ID: user.ID, Tenant: ti, Username: username, Token: token, Role: roleSlug})
		seq++
	}

	e.result.Seed = map[string]any{
		"duration_ms": time.Since(start).Milliseconds(),
		"tenants":     len(e.tenants), "users": len(e.users),
		"db_bytes": e.dbBytes(), "rss_mb": rssMB(),
		"method": "store CreateTenantWithAdmin/CreateRole/CreateUserWithDeviceAccess/CreateSession + GatewayService.CreateConnection + MapDevice; one bcrypt hash reused",
	}
	e.t.Logf("seeded tenants=%d users=%d in %s db=%d rss=%.1fMB", len(e.tenants), len(e.users), time.Since(start), e.dbBytes(), rssMB())
}

// reloadSeed reconstructs the in-memory tenant/user fixtures from an
// existing harness DB (same stage name: secrets/canaries derive from
// it deterministically). Sessions are recreated; nothing is reseeded.
func (e *loadEnv) reloadSeed() {
	t := e.t
	ctx := context.Background()
	start := time.Now()
	tenants, err := e.st.ListTenants(ctx)
	require.NoError(t, err)
	byName := map[string]*store.Tenant{}
	for _, tenant := range tenants {
		byName[tenant.Name] = tenant
	}
	for i := 0; i < e.cfg.Tenants; i++ {
		phone := fmt.Sprintf("9665%07d", 1000000+i)
		deviceID := phone + "@s.whatsapp.net"
		slotID := fmt.Sprintf("slot-%d", i)
		tenant := byName[fmt.Sprintf("Load Tenant %d", i)]
		require.NotNil(t, tenant, "resume: tenant %d not in DB", i)
		admin, err := e.st.GetUserByUsername(ctx, fmt.Sprintf("load-admin-%d", i))
		require.NoError(t, err)
		adminToken, err := e.st.CreateSession(ctx, admin.ID)
		require.NoError(t, err)
		lt := &loadTenant{
			Index: i, ID: tenant.ID, Name: tenant.Name, AdminID: admin.ID, AdminToken: adminToken,
			Secret: fmt.Sprintf("load-secret-%d-%s", i, e.cfg.Stage), DeviceID: deviceID, SlotID: slotID,
			Canary: fmt.Sprintf("CANARY-TENANT-%d-%s", i, e.cfg.Stage), RoleIDs: map[string]int64{},
		}
		roles, err := e.st.ListRoles(ctx, tenant.ID)
		require.NoError(t, err)
		for _, r := range roles {
			lt.RoleIDs[r.Slug] = r.ID
		}
		e.gateway.addDevice(fmt.Sprintf("load-gw-%d", i), slotID, deviceID, phone)
		conns, err := e.st.ListGatewayConnections(ctx, tenant.ID)
		require.NoError(t, err)
		require.NotEmpty(t, conns, "resume: tenant %d has no connection", i)
		lt.ConnectionID = conns[0].ID
		// The stored connection URL points at the seeding
		// process's fake gateway port, dead by resume time:
		// repoint it at this process's fake gateway, or mixed
		// sends/reads silently fail against a dead port.
		_, err = e.st.ExecForTest(ctx, "UPDATE gowa_connections SET url = ? WHERE id = ?", e.gateway.srv.URL, lt.ConnectionID)
		require.NoError(t, err)
		e.tenants = append(e.tenants, lt)
		e.users = append(e.users, loadUser{ID: admin.ID, Tenant: i, Username: admin.Username, Token: adminToken, Role: "admin"})
	}
	if e.cfg.ReloadUsers {
		roleCycle := []string{"agent", "load-responder", "manager", "load-reader", "agent", "load-responder", "load-no-perm", "agent"}
		for seq := 0; len(e.users) < e.cfg.Users; seq++ {
			username := fmt.Sprintf("load-u-%d", seq)
			user, err := e.st.GetUserByUsername(ctx, username)
			require.NoError(t, err, "resume: user %s", username)
			token, err := e.st.CreateSession(ctx, user.ID)
			require.NoError(t, err)
			e.users = append(e.users, loadUser{
				ID: user.ID, Tenant: seq % e.cfg.Tenants, Username: username,
				Token: token, Role: roleCycle[seq%len(roleCycle)],
			})
		}
	}
	e.result.Seed = map[string]any{
		"duration_ms": time.Since(start).Milliseconds(), "resumed": true,
		"tenants": len(e.tenants), "users": len(e.users),
		"db_bytes": e.dbBytes(), "rss_mb": rssMB(),
		"method": "reload tenants/admins/connections from existing DB; sessions recreated; bulk users reloaded only when WASLA_LOAD_RELOAD_USERS != 0",
	}
	e.t.Logf("reloaded tenants=%d users=%d in %s db=%d rss=%.1fMB", len(e.tenants), len(e.users), time.Since(start), e.dbBytes(), rssMB())
}

// --- HTTP helpers (goroutine-safe) ---

func (e *loadEnv) do(method, path string, body []byte, token string, headers map[string]string) (int, []byte, time.Duration, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	start := time.Now()
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 60 * time.Second, FailOnTimeout: true})
	dur := time.Since(start)
	if err != nil {
		return 0, nil, dur, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	return resp.StatusCode, raw, dur, err
}

func jsonBytes(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}

func bodyCode(raw []byte) string {
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return ""
	}
	code, _ := decoded["code"].(string)
	return code
}

func (e *loadEnv) chatJID(tenantIdx, chatIdx int) string {
	return fmt.Sprintf("9666%03d%06d@s.whatsapp.net", tenantIdx, chatIdx)
}

func (e *loadEnv) webhookBody(lt *loadTenant, msgID, chatJID, content string, ts time.Time) []byte {
	return jsonBytes(map[string]any{
		"event": "message", "device_id": lt.DeviceID,
		"payload": map[string]any{
			"id": msgID, "chat_id": chatJID, "from": chatJID,
			"body": content, "is_from_me": false,
			"timestamp": ts.UTC().Format(time.RFC3339),
		},
	})
}

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (e *loadEnv) postWebhook(lt *loadTenant, body []byte, secret string) (int, []byte, time.Duration, error) {
	return e.do(http.MethodPost, "/api/webhooks/gowa/"+lt.ConnectionID, body, "",
		map[string]string{"X-Hub-Signature-256": sign(secret, body)})
}

// seedChatMessage ingests one valid message so a chat exists.
func (e *loadEnv) seedChatMessage(lt *loadTenant, chatIdx int, content string) string {
	chat := e.chatJID(lt.Index, chatIdx)
	msgID := fmt.Sprintf("seed-%s-%d-%d", e.cfg.Stage, lt.Index, chatIdx)
	body := e.webhookBody(lt, msgID, chat, content, time.Now().UTC())
	status, raw, _, err := e.postWebhook(lt, body, lt.Secret)
	require.NoError(e.t, err)
	require.Equal(e.t, http.StatusOK, status, "seed webhook tenant %d chat %d: %s", lt.Index, chatIdx, raw)
	return chat
}

func percentile(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(p * float64(len(sorted)-1))
	return sorted[idx]
}

func latencyStats(durs []time.Duration) map[string]any {
	if len(durs) == 0 {
		return map[string]any{"count": 0}
	}
	us := make([]int64, len(durs))
	var total int64
	for i, d := range durs {
		us[i] = d.Microseconds()
		total += us[i]
	}
	sort.Slice(us, func(i, j int) bool { return us[i] < us[j] })
	return map[string]any{
		"count":   len(us),
		"p50_ms":  float64(percentile(us, 0.50)) / 1000,
		"p95_ms":  float64(percentile(us, 0.95)) / 1000,
		"p99_ms":  float64(percentile(us, 0.99)) / 1000,
		"max_ms":  float64(us[len(us)-1]) / 1000,
		"mean_ms": float64(total) / float64(len(us)) / 1000,
	}
}

func rssMB() float64 {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, _ := strconv.ParseFloat(fields[1], 64)
				return kb / 1024
			}
		}
	}
	return 0
}

func cpuSeconds() float64 {
	raw, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return 0
	}
	// Fields after comm: utime=14, stime=15 (1-based overall).
	s := string(raw)
	if idx := strings.LastIndex(s, ")"); idx >= 0 {
		s = s[idx+2:]
	}
	fields := strings.Fields(s)
	if len(fields) < 13 {
		return 0
	}
	utime, _ := strconv.ParseFloat(fields[11], 64)
	stime, _ := strconv.ParseFloat(fields[12], 64)
	return (utime + stime) / 100 // USER_HZ=100 on Linux x86_64
}

func (e *loadEnv) dbBytes() int64 {
	var total int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if info, err := os.Stat(e.cfg.DBPath + suffix); err == nil {
			total += info.Size()
		}
	}
	return total
}

func diskFreeBytes(path string) int64 {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(filepath.Dir(path), &stat); err != nil {
		return 0
	}
	return int64(stat.Bavail) * int64(stat.Bsize)
}

func (e *loadEnv) resourceSnapshot(label string) map[string]any {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	return map[string]any{
		"label": label, "db_bytes": e.dbBytes(), "disk_free_bytes": diskFreeBytes(e.cfg.DBPath),
		"rss_mb": rssMB(), "cpu_seconds": cpuSeconds(), "goroutines": runtime.NumGoroutine(),
		"go_heap_alloc_mb": float64(mem.Alloc) / (1 << 20), "go_sys_mb": float64(mem.Sys) / (1 << 20),
		"hub_broadcasts": e.hub.broadcasts.Load(), "fake_gateway_sends": e.gateway.sendCalls.Load(),
		"embedded_fake_sends": e.sender.textCalls.Load(),
	}
}

func (e *loadEnv) checkResourceCaps(where string) bool {
	db := e.dbBytes()
	free := diskFreeBytes(e.cfg.DBPath)
	if db > e.cfg.MaxDBBytes {
		e.fail("%s: DB size %d exceeds cap %d", where, db, e.cfg.MaxDBBytes)
		return false
	}
	if free > 0 && free < e.cfg.MinFreeBytes {
		e.fail("%s: disk free %d below floor %d", where, free, e.cfg.MinFreeBytes)
		return false
	}
	return true
}

func esc(s string) string { return url.PathEscape(s) }

var _ = domainChatStorage.Chat{}
var _ = domainDevice.AddRequest{}
