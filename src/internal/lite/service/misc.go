package service

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	domainCall "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/call"
	domainChat "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chat"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainNewsletter "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/newsletter"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	domainUser "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/user"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/utils"
)

// Misc service (S8): the Lite misc surface that was never implemented
// in Go — statuses, newsletter (channel) list/directory, call reject
// and the calls list (Gowa-Lite server/routes/misc.ts +
// server/services/misc-*-handlers.ts). Before S8 these paths fell into
// the admin group and answered 403 "super-admin only" to tenant users,
// masking the gap (D33 made the UI hide the tabs instead).
//
// Every operation is delegated, never reimplemented: embedded devices
// go through GOWA's usecases (newsletter directory, call reject/list,
// user newsletter list) or the chat-storage repo (statuses live in the
// status@broadcast chat), remote devices through the gateway's REST
// endpoints — the same paths Lite's gowaFetch calls. A capability that
// is not wired (nil usecase) answers ErrUnavailable (501
// NOT_AVAILABLE, «غير متاح في الإصدار ده») instead of a misleading 403.
//
// Scope: only the routes S8 names. The remaining newsletter subroutes
// (follow/unfollow/info/messages/message-updates/live-updates/media
// download) stay unregistered and now answer an honest 404.

// ErrUnavailable is returned when a misc capability has no backend
// wired in this build (handler maps it to 501 NOT_AVAILABLE).
var ErrUnavailable = errors.New("lite service: not available in this build")

// ErrDeviceNotReady is returned when the device exists for the
// tenant but has no live WhatsApp session yet — an unlinked or
// uninitialized slot (handler maps it to 409 DEVICE_NOT_READY, the
// same code/status GOWA's own DeviceStateError carries, with a
// localized message). It is a normal device state, never a 500.
var ErrDeviceNotReady = errors.New("lite service: device not ready")

// LiteNewsletterUsecase is the GOWA newsletter usecase surface this
// service needs (domainNewsletter.INewsletterUsecase subset).
type LiteNewsletterUsecase interface {
	Directory(ctx context.Context, req domainNewsletter.DirectoryRequest) (domainNewsletter.DirectoryResponse, error)
}

// LiteCallUsecase is the GOWA call usecase surface this service needs
// (domainCall.ICallUsecase).
type LiteCallUsecase interface {
	RejectCall(ctx context.Context, callerJID, callID string) error
	ListCallLogs(ctx context.Context, req domainCall.ListCallLogsRequest) (domainCall.ListCallLogsResponse, error)
}

// LiteUserUsecase is the GOWA user usecase surface this service
// needs: the followed-channel list, the account privacy settings and
// the account user/* routes (contacts, push name, avatar, lookups)
// (domainUser subset; svc.User in cmd/rest.go is the full
// domainUser.IUserUsecase, so it satisfies this with no wiring
// change).
type LiteUserUsecase interface {
	MyListNewsletter(ctx context.Context, req pagination.Request) (domainUser.MyListNewsletterResponse, error)
	MyPrivacySetting(ctx context.Context) (domainUser.MyPrivacySettingResponse, error)
	ChangePrivacySetting(ctx context.Context, req domainUser.ChangePrivacySettingRequest) (domainUser.MyPrivacySettingResponse, error)
	LID(ctx context.Context, req domainUser.LIDRequest) (domainUser.LIDResponse, error)
	MyListContacts(ctx context.Context, req pagination.Request) (domainUser.MyListContactsResponse, error)
	ChangePushName(ctx context.Context, req domainUser.ChangePushNameRequest) error
	ChangeAbout(ctx context.Context, req domainUser.ChangeAboutRequest) error
	ChangeAvatar(ctx context.Context, req domainUser.ChangeAvatarRequest) error
	RemoveAvatar(ctx context.Context) error
	Avatar(ctx context.Context, req domainUser.AvatarRequest) (domainUser.AvatarResponse, error)
	Info(ctx context.Context, req domainUser.InfoRequest) (domainUser.InfoResponse, error)
	IsOnWhatsApp(ctx context.Context, req domainUser.CheckRequest) (domainUser.CheckResponse, error)
	BusinessProfile(ctx context.Context, req domainUser.BusinessProfileRequest) (domainUser.BusinessProfileResponse, error)
}

// ErrBusinessProfileNotFound is returned when a business-profile
// lookup targets a number that is not a WhatsApp Business account
// (handler maps it to 404 BUSINESS_PROFILE_NOT_FOUND with Lite's
// Arabic message, shared/business-profile.ts).
var ErrBusinessProfileNotFound = errors.New("lite service: business profile not found")

type acceptLanguageKey struct{}

// WithAcceptLanguage records the request's preferred language for
// account-route validation messages: an English first tag
// ("en", "en-US;q=0.9, ar") selects English; anything else (Arabic,
// absent, unsupported) keeps Lite's exact Arabic copy.
func WithAcceptLanguage(ctx context.Context, header string) context.Context {
	first := strings.TrimSpace(strings.Split(header, ",")[0])
	first = strings.ToLower(strings.TrimSpace(strings.Split(first, ";")[0]))
	if first == "en" || strings.HasPrefix(first, "en-") {
		return context.WithValue(ctx, acceptLanguageKey{}, "en")
	}
	return ctx
}

// accountValidation is a Lite account-route validation refusal: 400
// VALIDATION_ERROR with Lite's exact Arabic message, or its English
// equivalent when the request asked for English (WithAcceptLanguage).
// It rides PolicyError (which renders Msg verbatim) because
// ValidationError's Error() prefixes "lite service: ", which would
// corrupt the exact copy — and changing that rendering globally would
// rewrite every other route's validation message in the same PR.
func accountValidation(ctx context.Context, arabic, english string) error {
	msg := arabic
	if ctx != nil && ctx.Value(acceptLanguageKey{}) == "en" {
		msg = english
	}
	return &PolicyError{Code: "VALIDATION_ERROR", Status: http.StatusBadRequest, Msg: msg}
}

// MiscService serves Lite misc (statuses/channels/calls) for one
// tenant's devices.
type MiscService struct {
	st          *store.Store
	devices     *DeviceService
	newsletters LiteNewsletterUsecase
	calls       LiteCallUsecase
	lister      LiteUserUsecase
	chatRepo    domainChatStorage.IChatStorageRepository
	deviceCtx   EmbeddedDeviceContext
}

// NewMiscService builds the service. newsletters/calls/lister are
// GOWA's usecases (embedded path); chatRepo reads embedded statuses;
// deviceCtx is injected from cmd/rest.go so this package stays free of
// the whatsapp infrastructure import. Any nil capability answers
// ErrUnavailable on the embedded path (the remote path needs only the
// gateway client).
func NewMiscService(st *store.Store, devices *DeviceService, newsletters LiteNewsletterUsecase, calls LiteCallUsecase, lister LiteUserUsecase, chatRepo domainChatStorage.IChatStorageRepository, deviceCtx EmbeddedDeviceContext) *MiscService {
	return &MiscService{
		st: st, devices: devices, newsletters: newsletters, calls: calls,
		lister: lister, chatRepo: chatRepo, deviceCtx: deviceCtx,
	}
}

func (s *MiscService) embeddedCtx(ctx context.Context, target *ResolvedDevice) (context.Context, error) {
	if s.deviceCtx == nil {
		return nil, ErrUnavailable
	}
	return s.deviceCtx(ctx, target.SlotID)
}

// --- newsletters ---

// ListNewsletters lists the channels one device follows (Lite
// listNewsletters → GOWA GET /user/my/newsletters, results = data[]).
func (s *MiscService) ListNewsletters(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) ([]domainNewsletter.Metadata, error) {
	// Grant parity PR-C: tenancy first (404), then grant (403).
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if target.Embedded {
		if s.lister == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err := s.lister.MyListNewsletter(devCtx, pagination.Request{})
		if err != nil {
			return nil, err
		}
		return nonNilMetadata(resp.Data), nil
	}
	var resp domainUser.MyListNewsletterResponse
	if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/user/my/newsletters", nil, nil, &resp, target.GatewayID); err != nil {
		return nil, err
	}
	return nonNilMetadata(resp.Data), nil
}

// --- account user/* routes (Lite server/routes/account.ts) ---
//
// The privacy route landed first (PR #117/#121/#123); its siblings —
// contacts, push name, avatar read/write, info/check/business-profile
// lookups — were never implemented in Go, so the profile tab's push
// name and avatar controls answered the unknown-route 404. Every
// route below follows the privacy pattern exactly: tenancy first
// (ResolveDevice, cross-tenant 404), then the actor's device grant
// (403 DEVICE_FORBIDDEN), embedded via the GOWA user usecase, remote
// via the gateway REST path Lite's gowaFetch calls, and a device with
// no live session is ErrDeviceNotReady (409), never a 500 — embedded
// DeviceStateError returned (ErrWaCLI, no client) or panicked
// (utils.MustLogin), remote gateway 409 DEVICE_NOT_READY. An unwired
// usecase answers ErrUnavailable (501).

// resolveAccountDevice resolves one account route's device: tenancy
// first (404), then the actor's allow-list (403 DEVICE_FORBIDDEN
// outside the grant) — see assertDeviceGrant for the order rationale.
func (s *MiscService) resolveAccountDevice(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) (*ResolvedDevice, error) {
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if err := assertDeviceGrantAny(actor, target.ConnectionID, target.StorageID, target.GatewayID, deviceID); err != nil {
		return nil, err
	}
	return target, nil
}

// callEmbeddedUser runs one embedded user usecase call, recovering
// the DeviceStateError panics utils.MustLogin raises for a slot with
// no live session and mapping a returned DeviceStateError the same
// way (both → ErrDeviceNotReady). Any other panic re-panics — a real
// bug, not a device state.
func callEmbeddedUser[T any](fn func() (T, error)) (result T, err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(pkgError.DeviceStateError); ok {
				var zero T
				result, err = zero, ErrDeviceNotReady
				return
			}
			panic(r)
		}
	}()
	result, err = fn()
	if err != nil {
		var zero T
		return zero, deviceNotReadyOr(err)
	}
	return result, nil
}

// embeddedUserCtx is embeddedCtx with the device-not-ready mapping
// the account routes share.
func (s *MiscService) embeddedUserCtx(ctx context.Context, target *ResolvedDevice) (context.Context, error) {
	devCtx, err := s.embeddedCtx(ctx, target)
	if err != nil {
		return nil, deviceNotReadyOr(err)
	}
	return devCtx, nil
}

// gatewayDeviceNotReadyOr maps a remote gateway's 409
// DEVICE_NOT_READY to ErrDeviceNotReady (localized at the handler,
// no raw upstream text) and passes every other error through.
func gatewayDeviceNotReadyOr(err error) error {
	var gwErr *GatewayError
	if errors.As(err, &gwErr) && gwErr.Code == "DEVICE_NOT_READY" {
		return ErrDeviceNotReady
	}
	return err
}

// deviceNotReadyOr maps a GOWA DeviceStateError (ErrWaCLI /
// ErrNotConnected / ErrNotLoggedIn / ErrReconnect) to
// ErrDeviceNotReady and passes every other error through.
func deviceNotReadyOr(err error) error {
	var stateErr pkgError.DeviceStateError
	if errors.As(err, &stateErr) {
		return ErrDeviceNotReady
	}
	return err
}

// AccountPrivacy returns one device's WhatsApp privacy settings
// (Lite getAccountPrivacy → GOWA GET /user/my/privacy; the response
// fields group_add/last_seen/status/profile/read_receipts are the
// UI's PrivacyResponse).
func (s *MiscService) AccountPrivacy(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) (*domainUser.MyPrivacySettingResponse, error) {
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if target.Embedded {
		if s.lister == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedUserCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err := callEmbeddedUser(func() (domainUser.MyPrivacySettingResponse, error) {
			return s.lister.MyPrivacySetting(devCtx)
		})
		if err != nil {
			return nil, err
		}
		return &resp, nil
	}
	var resp domainUser.MyPrivacySettingResponse
	if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/user/my/privacy", nil, nil, &resp, target.GatewayID); err != nil {
		return nil, gatewayDeviceNotReadyOr(err)
	}
	return &resp, nil
}

// privacySettingValues mirrors upstream's accepted setting/value
// pairs so Lite refuses an invalid change locally (localized 400)
// instead of forwarding a doomed request to WhatsApp.
var privacySettingValues = map[string]map[string]bool{
	"group_add":     {"all": true, "contacts": true, "contact_blacklist": true, "none": true},
	"last_seen":     {"all": true, "contacts": true, "contact_blacklist": true, "none": true},
	"status":        {"all": true, "contacts": true, "contact_blacklist": true, "none": true},
	"profile":       {"all": true, "contacts": true, "contact_blacklist": true, "none": true},
	"read_receipts": {"all": true, "none": true},
	"online":        {"all": true, "match_last_seen": true},
	"call_add":      {"all": true, "known": true},
	"messages":      {"all": true, "contacts": true},
	"defense":       {"on_standard": true, "off": true},
	"stickers":      {"contacts": true, "contact_allowlist": true, "none": true},
}

// ChangeAccountPrivacy changes one WhatsApp privacy setting and
// returns the full resulting settings. The route gate is the
// explicit accounts:privacy permission (not accounts:write): the
// seeded manager/agent/custom roles do not gain it implicitly.
func (s *MiscService) ChangeAccountPrivacy(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, setting, value string) (*domainUser.MyPrivacySettingResponse, error) {
	setting = strings.TrimSpace(setting)
	value = strings.TrimSpace(value)
	if !privacySettingValues[setting][value] {
		return nil, accountValidation(ctx, "إعداد الخصوصية أو قيمته غير صالحة", "Invalid privacy setting or value")
	}
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	req := domainUser.ChangePrivacySettingRequest{Setting: setting, Value: value}
	if target.Embedded {
		if s.lister == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedUserCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err := callEmbeddedUser(func() (domainUser.MyPrivacySettingResponse, error) {
			return s.lister.ChangePrivacySetting(devCtx, req)
		})
		if err != nil {
			return nil, err
		}
		return &resp, nil
	}
	var resp domainUser.MyPrivacySettingResponse
	if err := target.Client.FetchForDevice(ctx, http.MethodPost, "/user/my/privacy", nil,
		map[string]any{"setting": setting, "value": value}, &resp, target.GatewayID); err != nil {
		return nil, gatewayDeviceNotReadyOr(err)
	}
	return &resp, nil
}

// LookupAccountLID resolves a phone number, phone JID or LID to the
// contact's LID + phone JID pair on one granted device. Tenancy and
// the device grant resolve first, so another tenant's device is a
// 404 and an ungranted device is a 403 before any lookup runs.
func (s *MiscService) LookupAccountLID(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, rawPhone string) (*domainUser.LIDResponse, error) {
	phone, err := lookupPhone(ctx, rawPhone, "الرقم أو المعرّف مطلوب", "Phone number or ID is required", true)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	var resp domainUser.LIDResponse
	if target.Embedded {
		if s.lister == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedUserCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err = callEmbeddedUser(func() (domainUser.LIDResponse, error) {
			return s.lister.LID(devCtx, domainUser.LIDRequest{Phone: phone})
		})
		if err != nil {
			return nil, err
		}
	} else if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/user/lid",
		map[string]string{"phone": phone}, nil, &resp, target.GatewayID); err != nil {
		return nil, gatewayDeviceNotReadyOr(err)
	}
	return &resp, nil
}

// AccountContacts lists one device's synced contacts (Lite
// listAccountContacts → GOWA GET /user/my/contacts, results = data
// ?? []).
func (s *MiscService) AccountContacts(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) ([]domainUser.MyListContactsResponseData, error) {
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	var resp domainUser.MyListContactsResponse
	if target.Embedded {
		if s.lister == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedUserCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err = callEmbeddedUser(func() (domainUser.MyListContactsResponse, error) {
			return s.lister.MyListContacts(devCtx, pagination.Request{})
		})
		if err != nil {
			return nil, err
		}
	} else if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/user/my/contacts", nil, nil, &resp, target.GatewayID); err != nil {
		return nil, gatewayDeviceNotReadyOr(err)
	}
	if resp.Data == nil {
		return []domainUser.MyListContactsResponseData{}, nil
	}
	return resp.Data, nil
}

// ChangeAccountPushName sets one device's WhatsApp push name (Lite
// changeAccountPushName → GOWA POST /user/pushname). The name is
// trimmed and required — Lite validates before device access, so an
// empty name is a 400 even for an unknown device.
func (s *MiscService) ChangeAccountPushName(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, pushName string) error {
	pushName = strings.TrimSpace(pushName)
	if pushName == "" {
		return accountValidation(ctx, "الاسم مطلوب", "Name is required")
	}
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return err
	}
	if target.Embedded {
		if s.lister == nil {
			return ErrUnavailable
		}
		devCtx, err := s.embeddedUserCtx(ctx, target)
		if err != nil {
			return err
		}
		_, err = callEmbeddedUser(func() (struct{}, error) {
			return struct{}{}, s.lister.ChangePushName(devCtx, domainUser.ChangePushNameRequest{PushName: pushName})
		})
		return err
	}
	var out map[string]any
	if err := target.Client.FetchForDevice(ctx, http.MethodPost, "/user/pushname", nil,
		map[string]any{"push_name": pushName}, &out, target.GatewayID); err != nil {
		return gatewayDeviceNotReadyOr(err)
	}
	return nil
}

// ChangeAccountAbout sets one device's WhatsApp profile About
// (upstream v10.5 POST /user/about). Trimmed, required, max 139
// runes — upstream ValidateChangeAbout mirrored so a bad value is a
// localized 400 before device access, like push name.
func (s *MiscService) ChangeAccountAbout(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, about string) error {
	about = strings.TrimSpace(about)
	if about == "" {
		return accountValidation(ctx, "النبذة مطلوبة", "About is required")
	}
	if len([]rune(about)) > 139 {
		return accountValidation(ctx, "النبذة طويلة جدًا (139 حرف كحد أقصى)", "About is too long (139 characters max)")
	}
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return err
	}
	if target.Embedded {
		if s.lister == nil {
			return ErrUnavailable
		}
		devCtx, err := s.embeddedUserCtx(ctx, target)
		if err != nil {
			return err
		}
		_, err = callEmbeddedUser(func() (struct{}, error) {
			return struct{}{}, s.lister.ChangeAbout(devCtx, domainUser.ChangeAboutRequest{About: about})
		})
		return err
	}
	var out map[string]any
	if err := target.Client.FetchForDevice(ctx, http.MethodPost, "/user/about", nil,
		map[string]any{"about": about}, &out, target.GatewayID); err != nil {
		return gatewayDeviceNotReadyOr(err)
	}
	return nil
}

// AccountAvatarUpload is Lite's JSON base64 image payload for the
// avatar write ({filename, mimeType, dataBase64}).
type AccountAvatarUpload struct {
	Filename   string
	MimeType   string
	DataBase64 string
}

// decodeAccountAvatarUpload is Lite's decodeImageUpload
// (server/middleware/auth.ts): jpeg/jpg/png/webp/gif only, filename
// basename sanitized (default upload.png), decoded size 1..5 MiB.
// The Arabic messages are Lite's exact validation copy.
func decodeAccountAvatarUpload(ctx context.Context, up AccountAvatarUpload) (string, []byte, error) {
	mimeType := strings.ToLower(strings.TrimSpace(up.MimeType))
	dataBase64 := strings.TrimSpace(up.DataBase64)
	filename := "upload.png"
	if name := strings.TrimSpace(up.Filename); name != "" {
		filename = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
				r == '.' || r == '_' || r == '-' {
				return r
			}
			return '_'
		}, path.Base(name))
		if filename == "" || filename == "." {
			filename = "upload.png"
		}
	}
	switch mimeType {
	case "image/jpeg", "image/jpg", "image/png", "image/webp", "image/gif":
	default:
		return "", nil, accountValidation(ctx, "صيغة الصورة غير مدعومة (PNG / JPG / WEBP فقط)", "Unsupported image format (PNG / JPG / WEBP only)")
	}
	if dataBase64 == "" {
		return "", nil, accountValidation(ctx, "صيغة الصورة غير مدعومة (PNG / JPG / WEBP فقط)", "Unsupported image format (PNG / JPG / WEBP only)")
	}
	// Node's Buffer.from(base64) ignores whitespace; match it.
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, dataBase64)
	// RawStdEncoding after stripping padding matches Buffer.from's
	// leniency (unpadded input decodes; all-padding input is empty
	// and falls into the size refusal below, as in Lite).
	data, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(compact, "="))
	if err != nil {
		return "", nil, accountValidation(ctx, "صيغة الصورة غير مدعومة (PNG / JPG / WEBP فقط)", "Unsupported image format (PNG / JPG / WEBP only)")
	}
	if len(data) == 0 || len(data) > 5*1024*1024 {
		return "", nil, accountValidation(ctx, "حجم الصورة يجب ألا يتجاوز 5 ميجابايت", "Image size must not exceed 5 MB")
	}
	return filename, data, nil
}

// ChangeAccountAvatar sets one device's WhatsApp profile picture
// (Lite changeAccountAvatar → GOWA POST /user/avatar multipart field
// "avatar"). Lite asserts device access before decoding the upload,
// so tenancy/grant refusals win over a bad image. On success the
// device's cached avatars are cleared (Lite deleteCachedAvatars,
// scoped here to the resolved tenant+connection+device pair the
// cache is keyed by) so the inbox refetches the new picture.
func (s *MiscService) ChangeAccountAvatar(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string, up AccountAvatarUpload) error {
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return err
	}
	filename, data, err := decodeAccountAvatarUpload(ctx, up)
	if err != nil {
		return err
	}
	fh, err := fileHeaderFromBytes(filename, data)
	if err != nil {
		return err
	}
	if target.Embedded {
		if s.lister == nil {
			return ErrUnavailable
		}
		devCtx, err := s.embeddedUserCtx(ctx, target)
		if err != nil {
			return err
		}
		if _, err := callEmbeddedUser(func() (struct{}, error) {
			return struct{}{}, s.lister.ChangeAvatar(devCtx, domainUser.ChangeAvatarRequest{Avatar: fh})
		}); err != nil {
			return err
		}
	} else {
		var out map[string]any
		if err := target.Client.PostMultipartForDevice(ctx, "/user/avatar", "avatar", fh, nil, &out, target.GatewayID); err != nil {
			return gatewayDeviceNotReadyOr(err)
		}
	}
	s.clearCachedAvatars(ctx, target)
	return nil
}

// clearCachedAvatars drops the device's cached avatars after a
// profile-picture change/removal so the inbox refetches (Lite
// deleteCachedAvatars, scoped to the resolved
// tenant+connection+device pair the cache is keyed by).
func (s *MiscService) clearCachedAvatars(ctx context.Context, target *ResolvedDevice) {
	if tenantID, _, err := TenantFromSession(ctx); err == nil && s.st != nil {
		_ = s.st.DeleteCachedAvatars(ctx, tenantID, target.ConnectionID, target.StorageID)
	}
}

// RemoveAccountAvatar deletes one device's WhatsApp profile picture
// (upstream DELETE /user/avatar). Idempotent: removing when no
// picture is set succeeds — whatsmeow's SetGroupPhoto(nil) delete
// answers success either way, so a repeated DELETE is a success,
// never a not-found. On success the device's cached avatars are
// cleared exactly like ChangeAccountAvatar. Tenancy first (404),
// then the actor's device grant (403 DEVICE_FORBIDDEN), before any
// embedded/gateway call.
func (s *MiscService) RemoveAccountAvatar(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) error {
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return err
	}
	if target.Embedded {
		if s.lister == nil {
			return ErrUnavailable
		}
		devCtx, err := s.embeddedUserCtx(ctx, target)
		if err != nil {
			return err
		}
		if _, err := callEmbeddedUser(func() (struct{}, error) {
			return struct{}{}, s.lister.RemoveAvatar(devCtx)
		}); err != nil {
			return err
		}
	} else {
		var out map[string]any
		if err := target.Client.FetchForDevice(ctx, http.MethodDelete, "/user/avatar", nil, nil, &out, target.GatewayID); err != nil {
			return gatewayDeviceNotReadyOr(err)
		}
	}
	s.clearCachedAvatars(ctx, target)
	return nil
}

// normalizeSearchQuery is Lite's shared/whatsapp-identity.ts
// normalizeSearchQuery: Arabic-Indic digits become ASCII, a
// phone-shaped query (digits and +().- punctuation) compacts to bare
// digits, anything else (a JID) passes through trimmed.
func normalizeSearchQuery(raw string) string {
	ascii := strings.Map(func(r rune) rune {
		switch {
		case r >= '٠' && r <= '٩':
			return '0' + (r - '٠')
		case r >= '۰' && r <= '۹':
			return '0' + (r - '۰')
		}
		return r
	}, raw)
	trimmed := strings.TrimSpace(ascii)
	if trimmed == "" {
		return ""
	}
	for _, r := range trimmed {
		if r >= '0' && r <= '9' || unicode.IsSpace(r) ||
			r == '+' || r == '(' || r == ')' || r == '.' || r == '-' {
			continue
		}
		return trimmed
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '+' || r == '(' || r == ')' || r == '.' || r == '-' {
			return -1
		}
		return r
	}, trimmed)
}

// lookupPhone normalizes one lookup target and enforces Lite's
// required-phone validation (before device access, as in Lite).
// sanitize applies GOWA's REST-layer SanitizePhone (info/avatar/
// business-profile) so the embedded usecase sees the same JID the
// remote gateway's REST handler would build; check does not sanitize
// in GOWA either.
func lookupPhone(ctx context.Context, raw, emptyArabic, emptyEnglish string, sanitize bool) (string, error) {
	phone := normalizeSearchQuery(raw)
	if phone == "" {
		return "", accountValidation(ctx, emptyArabic, emptyEnglish)
	}
	if sanitize {
		utils.SanitizePhone(&phone)
	}
	return phone, nil
}

// LookupAccountAvatar returns one number/JID's avatar URL on a
// device (Lite lookupUserAvatar → GOWA GET /user/avatar).
func (s *MiscService) LookupAccountAvatar(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, rawPhone string, isPreview, isCommunity bool) (*domainUser.AvatarResponse, error) {
	phone, err := lookupPhone(ctx, rawPhone, "الرقم أو المعرّف مطلوب", "Phone number or ID is required", true)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	var resp domainUser.AvatarResponse
	if target.Embedded {
		if s.lister == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedUserCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err = callEmbeddedUser(func() (domainUser.AvatarResponse, error) {
			return s.lister.Avatar(devCtx, domainUser.AvatarRequest{
				Phone: phone, IsPreview: isPreview, IsCommunity: isCommunity,
			})
		})
		if err != nil {
			return nil, err
		}
	} else {
		query := map[string]string{"phone": phone}
		if isPreview {
			query["is_preview"] = "true"
		}
		if isCommunity {
			query["is_community"] = "true"
		}
		if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/user/avatar", query, nil, &resp, target.GatewayID); err != nil {
			return nil, gatewayDeviceNotReadyOr(err)
		}
	}
	return &resp, nil
}

// LookupAccountInfo returns one number/JID's user info on a device
// (Lite lookupUserInfo → GOWA GET /user/info; results pass through
// exactly as GOWA/Lite serve them).
func (s *MiscService) LookupAccountInfo(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, rawPhone string) (*domainUser.InfoResponse, error) {
	phone, err := lookupPhone(ctx, rawPhone, "الرقم أو المعرّف مطلوب", "Phone number or ID is required", true)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	var resp domainUser.InfoResponse
	if target.Embedded {
		if s.lister == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedUserCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err = callEmbeddedUser(func() (domainUser.InfoResponse, error) {
			return s.lister.Info(devCtx, domainUser.InfoRequest{Phone: phone})
		})
		if err != nil {
			return nil, err
		}
	} else if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/user/info",
		map[string]string{"phone": phone}, nil, &resp, target.GatewayID); err != nil {
		return nil, gatewayDeviceNotReadyOr(err)
	}
	return &resp, nil
}

// LookupAccountCheck reports whether one number is on WhatsApp
// (Lite lookupUserCheck → GOWA GET /user/check).
func (s *MiscService) LookupAccountCheck(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, rawPhone string) (*domainUser.CheckResponse, error) {
	phone, err := lookupPhone(ctx, rawPhone, "الرقم مطلوب", "Phone number is required", false)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	var resp domainUser.CheckResponse
	if target.Embedded {
		if s.lister == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedUserCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err = callEmbeddedUser(func() (domainUser.CheckResponse, error) {
			return s.lister.IsOnWhatsApp(devCtx, domainUser.CheckRequest{Phone: phone})
		})
		if err != nil {
			return nil, err
		}
	} else if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/user/check",
		map[string]string{"phone": phone}, nil, &resp, target.GatewayID); err != nil {
		return nil, gatewayDeviceNotReadyOr(err)
	}
	return &resp, nil
}

// LookupBusinessProfile returns one number's WhatsApp Business
// profile (Lite lookupBusinessProfile → GOWA GET
// /user/business-profile). A personal number has no business
// profile: whatsmeow reports exactly "missing jid in business
// profile" — that case, and only that case, becomes
// ErrBusinessProfileNotFound (404) so the UI shows its informative
// empty state; every other failure stays an error.
func (s *MiscService) LookupBusinessProfile(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, rawPhone string) (*domainUser.BusinessProfileResponse, error) {
	phone, err := lookupPhone(ctx, rawPhone, "الرقم مطلوب", "Phone number is required", true)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	var resp domainUser.BusinessProfileResponse
	if target.Embedded {
		if s.lister == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedUserCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err = callEmbeddedUser(func() (domainUser.BusinessProfileResponse, error) {
			return s.lister.BusinessProfile(devCtx, domainUser.BusinessProfileRequest{Phone: phone})
		})
		if err != nil {
			return nil, businessProfileOr(err)
		}
	} else if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/user/business-profile",
		map[string]string{"phone": phone}, nil, &resp, target.GatewayID); err != nil {
		return nil, businessProfileOr(gatewayDeviceNotReadyOr(err))
	}
	return &resp, nil
}

// businessProfileOr maps only the missing-business-profile failure
// (shared/business-profile.ts isMissingBusinessProfileErrorMessage:
// case-insensitive substring) to ErrBusinessProfileNotFound.
func businessProfileOr(err error) error {
	if strings.Contains(strings.ToLower(err.Error()), "missing jid in business profile") {
		return ErrBusinessProfileNotFound
	}
	return err
}

func nonNilMetadata(in []domainNewsletter.Metadata) []domainNewsletter.Metadata {
	if in == nil {
		return []domainNewsletter.Metadata{}
	}
	return in
}

// NewsletterDirectoryQuery is the directory search (Lite
// listNewsletterDirectory query params).
type NewsletterDirectoryQuery struct {
	View         string
	SearchText   string
	CountryCodes string // comma-separated ISO codes, as the UI sends them
	Categories   string // comma-separated, as the UI sends them
	Cursor       string
	Limit        int
}

// NewsletterDirectoryResult is the UI DirectoryResponse shape
// ({data, page_info:{has_next_page, end_cursor}}); GOWA's domain
// shape ({data, next_cursor, has_more}) is mapped onto it so embedded
// and remote answers are identical.
type NewsletterDirectoryResult struct {
	Data     []domainNewsletter.Metadata `json:"data"`
	PageInfo *struct {
		HasNextPage bool   `json:"has_next_page"`
		EndCursor   string `json:"end_cursor"`
	} `json:"page_info,omitempty"`
}

// NewsletterDirectory searches the public channel directory for one
// device (Lite listNewsletterDirectory → GOWA GET /newsletter/directory).
func (s *MiscService) NewsletterDirectory(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string, q NewsletterDirectoryQuery) (*NewsletterDirectoryResult, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	// Grant parity PR-C: tenancy first (404), then grant (403) —
	// asserted before the directory search runs on the device.
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	var resp domainNewsletter.DirectoryResponse
	if target.Embedded {
		if s.newsletters == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err = s.newsletters.Directory(devCtx, domainNewsletter.DirectoryRequest{
			View:         strings.TrimSpace(q.View),
			SearchText:   strings.TrimSpace(q.SearchText),
			CountryCodes: splitComma(q.CountryCodes),
			Categories:   splitComma(q.Categories),
			Limit:        limit,
			Cursor:       strings.TrimSpace(q.Cursor),
		})
		if err != nil {
			return nil, err
		}
	} else {
		query := map[string]string{
			"view":          strings.TrimSpace(q.View),
			"search_text":   strings.TrimSpace(q.SearchText),
			"country_codes": strings.TrimSpace(q.CountryCodes),
			"categories":    strings.TrimSpace(q.Categories),
			"cursor":        strings.TrimSpace(q.Cursor),
			"limit":         strconv.Itoa(limit),
		}
		if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/newsletter/directory", query, nil, &resp, target.GatewayID); err != nil {
			return nil, err
		}
	}
	out := &NewsletterDirectoryResult{Data: nonNilMetadata(resp.Data)}
	if resp.HasMore || resp.NextCursor != "" {
		out.PageInfo = &struct {
			HasNextPage bool   `json:"has_next_page"`
			EndCursor   string `json:"end_cursor"`
		}{HasNextPage: resp.HasMore, EndCursor: resp.NextCursor}
	}
	return out, nil
}

func splitComma(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// --- calls ---

// RejectCall rejects one incoming call on a device (Lite rejectCall →
// GOWA POST /call/reject). Both ids are required (Lite 400s otherwise).
func (s *MiscService) RejectCall(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, callerJID, callID string) error {
	callerJID = strings.TrimSpace(callerJID)
	callID = strings.TrimSpace(callID)
	if callerJID == "" || callID == "" {
		return &ValidationError{Msg: "caller_jid and call_id are required"}
	}
	// Grant parity PR-C: tenancy first (404), then grant (403) —
	// a restricted caller cannot reject calls on an ungranted
	// account.
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return err
	}
	if target.Embedded {
		if s.calls == nil {
			return ErrUnavailable
		}
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return err
		}
		return s.calls.RejectCall(devCtx, callerJID, callID)
	}
	var out map[string]any
	return target.Client.FetchForDevice(ctx, http.MethodPost, "/call/reject", nil,
		map[string]any{"caller_jid": callerJID, "call_id": callID}, &out, target.GatewayID)
}

// ListCalls lists a device's call logs, newest first (GOWA
// ListCallLogs / GET /call/logs — the synthetic call records). There
// is no Lite UI contract for this list; the GOWA shape is served as-is.
func (s *MiscService) ListCalls(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string, limit, offset int, chatJID string) (*domainCall.ListCallLogsResponse, error) {
	// Grant parity PR-C: tenancy first (404), then grant (403).
	target, err := s.resolveAccountDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if target.Embedded {
		if s.calls == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err := s.calls.ListCallLogs(devCtx, domainCall.ListCallLogsRequest{
			Limit: limit, Offset: offset, ChatJID: strings.TrimSpace(chatJID),
		})
		if err != nil {
			return nil, err
		}
		if resp.Data == nil {
			resp.Data = []domainCall.CallLogInfo{}
		}
		return &resp, nil
	}
	query := map[string]string{"chat_jid": strings.TrimSpace(chatJID)}
	if limit > 0 {
		query["limit"] = strconv.Itoa(limit)
	}
	if offset > 0 {
		query["offset"] = strconv.Itoa(offset)
	}
	var resp domainCall.ListCallLogsResponse
	if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/call/logs", query, nil, &resp, target.GatewayID); err != nil {
		return nil, err
	}
	if resp.Data == nil {
		resp.Data = []domainCall.CallLogInfo{}
	}
	return &resp, nil
}

// --- statuses ---

// StatusItem is one status (Lite UnifiedStatusItem).
type StatusItem struct {
	ID                string `json:"id"`
	ChatJID           string `json:"chat_jid"`
	SenderJID         string `json:"sender_jid"`
	SenderDisplayName string `json:"sender_display_name"`
	Content           string `json:"content"`
	Timestamp         string `json:"timestamp"`
	IsFromMe          bool   `json:"is_from_me"`
	MediaType         string `json:"media_type"`
	Filename          string `json:"filename"`
	URL               string `json:"url"`
	FileLength        uint64 `json:"file_length"`
	DeviceID          string `json:"device_id"`
	DeviceDisplayName string `json:"device_display_name"`
	DeviceState       string `json:"device_state"`
	ConnectionID      string `json:"connection_id"`
}

// StatusAccount is one account summary (Lite
// UnifiedStatusAccountSummary).
type StatusAccount struct {
	ID             string  `json:"id"`
	DisplayName    string  `json:"display_name"`
	PhoneNumber    *string `json:"phone_number,omitempty"`
	State          string  `json:"state"`
	StatusCount    int     `json:"status_count"`
	ConnectionID   string  `json:"connection_id"`
	ConnectionName string  `json:"connection_name,omitempty"`
}

// StatusesResult is GET /api/misc/statuses (Lite
// UnifiedStatusesResponse).
type StatusesResult struct {
	Data         []StatusItem         `json:"data"`
	Accounts     []StatusAccount      `json:"accounts"`
	DeviceErrors []UnifiedDeviceError `json:"device_errors"`
}

// ListStatuses merges the status@broadcast messages of the caller's
// devices (Lite getMiscStatuses): allowed-pair filtering and the
// ?deviceIds= selection follow the unified-groups rules, devices that
// are not logged in/connected are skipped, a failing device lands in
// device_errors and never fails the list, revoked statuses are
// dropped, newest first. Sender names come from the message when the
// backend carries one, else the sender's number (Lite additionally
// resolved contact names; the embedded repo carries none).
func (s *MiscService) ListStatuses(ctx context.Context, user *store.SessionUser, deviceIDs []string) (*StatusesResult, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	// Grant parity PR-C: a nil actor fails closed (it previously
	// read as unrestricted through userDevicePairs).
	if user == nil {
		return nil, ErrDeviceForbidden
	}
	pairs := userDevicePairs(user)
	restricted := len(pairs) > 0
	selected := map[string]bool{}
	for _, raw := range deviceIDs {
		if raw = strings.TrimSpace(raw); raw != "" {
			selected[raw] = true
		}
	}
	scoped, connErrs, err := s.devices.ListScopedDevices(ctx)
	if err != nil {
		return nil, err
	}
	// Tenancy first (404 cross-tenant/unknown), then grant (403).
	if err := validateDeviceSelector(selected, scoped, pairs, restricted); err != nil {
		return nil, err
	}
	accounts, err := s.devices.ListUnifiedAccounts(ctx, user)
	if err != nil {
		return nil, err
	}
	// Grant parity PR-C: down-gateway errors name only connections
	// the caller holds a grant on (accounts/items already filter).
	connErrs = grantScopedConnectionErrors(ctx, s.st, tenantID, user, connErrs)

	counts := map[string]int{}
	countKey := func(connID, deviceID string) string { return connID + "\x00" + deviceID }
	items := []StatusItem{}
	deviceErrors := make([]UnifiedDeviceError, 0, len(connErrs))
	for _, ce := range connErrs {
		deviceErrors = append(deviceErrors, UnifiedDeviceError{
			DeviceID: "", DisplayName: ce.ConnectionName, Message: ce.Message,
		})
	}
	for _, dev := range scoped {
		if restricted && !pairAllowed(pairs, dev.ConnectionID, dev.StorageID) {
			continue
		}
		if len(selected) > 0 && !matchesSelectedDevice(dev, selected, scoped) {
			continue
		}
		if dev.State != "logged_in" && dev.State != "connected" {
			continue
		}
		devItems, err := s.statusesForDevice(ctx, dev)
		if err != nil {
			deviceErrors = append(deviceErrors, UnifiedDeviceError{
				DeviceID:    dev.StorageID,
				DisplayName: firstNonEmpty(dev.DisplayName, dev.StorageID),
				Message:     err.Error(),
			})
			continue
		}
		counts[countKey(dev.ConnectionID, dev.StorageID)] = len(devItems)
		items = append(items, devItems...)
	}
	sort.SliceStable(items, func(i, j int) bool {
		return statusTime(items[i].Timestamp).After(statusTime(items[j].Timestamp))
	})

	outAccounts := []StatusAccount{}
	for _, a := range accounts {
		if restricted && !pairAllowed(pairs, a.ConnectionID, a.ID) {
			continue
		}
		if len(selected) > 0 {
			ok := false
			for raw := range selected {
				p := store.ParseDeviceAccessEntry(raw)
				if (p.ConnectionID == "" || p.ConnectionID == a.ConnectionID) && p.DeviceID == a.ID {
					ok = true
					break
				}
			}
			if !ok {
				continue
			}
		}
		outAccounts = append(outAccounts, StatusAccount{
			ID: a.ID, DisplayName: a.DisplayName, PhoneNumber: a.PhoneNumber,
			State: a.State, StatusCount: counts[countKey(a.ConnectionID, a.ID)],
			ConnectionID: a.ConnectionID, ConnectionName: a.ConnectionName,
		})
	}
	return &StatusesResult{Data: items, Accounts: outAccounts, DeviceErrors: deviceErrors}, nil
}

func statusTime(raw string) time.Time {
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t
	}
	return time.Time{}
}

// statusesForDevice reads one device's status@broadcast messages
// (Lite: GET /chat/status@broadcast/messages?limit=50; a gateway 404
// means the device has no status chat yet — empty, not an error).
func (s *MiscService) statusesForDevice(ctx context.Context, dev ScopedDevice) ([]StatusItem, error) {
	displayName := firstNonEmpty(dev.DisplayName, dev.StorageID)
	mk := func(id, senderJID, senderName, content, timestamp string, isFromMe bool, mediaType, filename, url string, fileLength uint64) StatusItem {
		name := strings.TrimSpace(senderName)
		if name == "" {
			name = strings.Split(strings.Split(senderJID, "@")[0], ":")[0]
		}
		if name == "" {
			name = displayName
		}
		return StatusItem{
			ID: id, ChatJID: "status@broadcast", SenderJID: senderJID,
			SenderDisplayName: name, Content: content, Timestamp: timestamp,
			IsFromMe: isFromMe, MediaType: mediaType, Filename: filename,
			URL: url, FileLength: fileLength,
			DeviceID: dev.StorageID, DeviceDisplayName: displayName,
			DeviceState: dev.State, ConnectionID: dev.ConnectionID,
		}
	}
	if dev.Embedded {
		if s.chatRepo == nil {
			return nil, ErrUnavailable
		}
		rows, err := s.chatRepo.GetMessages(&domainChatStorage.MessageFilter{
			DeviceID: dev.StorageID, ChatJID: "status@broadcast", Limit: 50,
		})
		if err != nil {
			return nil, err
		}
		items := []StatusItem{}
		for _, m := range rows {
			if m.ID == "" || m.MediaType == "revoked" {
				continue
			}
			items = append(items, mk(m.ID, m.Sender, "", m.Content,
				m.Timestamp.UTC().Format(time.RFC3339), m.IsFromMe,
				m.MediaType, m.Filename, m.URL, m.FileLength))
		}
		return items, nil
	}
	if dev.Client == nil {
		return nil, ErrUnavailable
	}
	var resp domainChat.GetChatMessagesResponse
	err := dev.Client.FetchForDevice(ctx, http.MethodGet,
		"/chat/status@broadcast/messages",
		map[string]string{"limit": "50", "offset": "0"}, nil, &resp, dev.GatewayID)
	if err != nil {
		var gwErr *GatewayError
		if errors.As(err, &gwErr) && gwErr.Status == http.StatusNotFound {
			return []StatusItem{}, nil
		}
		return nil, err
	}
	items := []StatusItem{}
	for _, m := range resp.Data {
		if m.ID == "" || m.MediaType == "revoked" {
			continue
		}
		items = append(items, mk(m.ID, m.SenderJID, m.SenderDisplayName, m.Content,
			m.Timestamp, m.IsFromMe, m.MediaType, m.Filename, m.URL, m.FileLength))
	}
	return items, nil
}
