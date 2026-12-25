package service_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	domainCall "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/call"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainNewsletter "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/newsletter"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	domainUser "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/user"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/types"
)

// Misc (S8): statuses / newsletters list+directory / call reject /
// calls list, embedded (fake usecases + chat repo) and remote (stub
// gateway). Cross-tenant device → 404; nil capability →
// ErrUnavailable (501), never a misleading 403.

type fakeNewsletterUsecase struct {
	lastDir domainNewsletter.DirectoryRequest
}

func (f *fakeNewsletterUsecase) Directory(_ context.Context, req domainNewsletter.DirectoryRequest) (domainNewsletter.DirectoryResponse, error) {
	f.lastDir = req
	m := domainNewsletter.Metadata{ID: "120363000000000001@newsletter"}
	m.ThreadMeta.Name.Text = "Dir Channel"
	return domainNewsletter.DirectoryResponse{
		Data: []domainNewsletter.Metadata{m}, NextCursor: "cur-2", HasMore: true,
	}, nil
}

type fakeCallUsecase struct {
	rejectCaller, rejectCall string
}

func (f *fakeCallUsecase) RejectCall(_ context.Context, callerJID, callID string) error {
	f.rejectCaller, f.rejectCall = callerJID, callID
	return nil
}

func (f *fakeCallUsecase) ListCallLogs(_ context.Context, req domainCall.ListCallLogsRequest) (domainCall.ListCallLogsResponse, error) {
	return domainCall.ListCallLogsResponse{
		Data: []domainCall.CallLogInfo{{
			ID: "call-1", ChatJID: "3333333333@s.whatsapp.net",
			SenderJID: "3333333333@s.whatsapp.net", Timestamp: "2026-12-13T00:00:00Z",
			CallMetadata: domainCall.CallMetadata{CallID: "CALL1", AutoRejected: true},
		}},
		Pagination: pagination.Metadata{Limit: req.Limit, Offset: req.Offset, Total: 1},
	}, nil
}

// fakeAccountUser is the embedded GOWA user usecase stub: canned
// success answers, captured requests, and err/panicErr injection for
// the device-not-ready states (returned ErrWaCLI, panicked
// MustLogin errors).
type fakeAccountUser struct {
	err      error
	panicErr error

	pushName       string
	about          string
	avatarFilename string
	avatarBytes    []byte
	avatarReq      domainUser.AvatarRequest
	removeCalls    int
	infoReq        domainUser.InfoRequest
	checkReq       domainUser.CheckRequest
	businessReq    domainUser.BusinessProfileRequest
	privacyReq     domainUser.ChangePrivacySettingRequest
	lidReq         domainUser.LIDRequest
}

func (f *fakeAccountUser) gate() error {
	if f.panicErr != nil {
		panic(f.panicErr)
	}
	return f.err
}

func (f *fakeAccountUser) MyPrivacySetting(_ context.Context) (domainUser.MyPrivacySettingResponse, error) {
	if err := f.gate(); err != nil {
		return domainUser.MyPrivacySettingResponse{}, err
	}
	return domainUser.MyPrivacySettingResponse{
		GroupAdd: "contacts", LastSeen: "contacts", Status: "all",
		Profile: "contacts", ReadReceipts: "all",
	}, nil
}

func (f *fakeAccountUser) ChangePrivacySetting(_ context.Context, req domainUser.ChangePrivacySettingRequest) (domainUser.MyPrivacySettingResponse, error) {
	if err := f.gate(); err != nil {
		return domainUser.MyPrivacySettingResponse{}, err
	}
	f.privacyReq = req
	resp, _ := f.MyPrivacySetting(context.Background())
	switch req.Setting {
	case "last_seen":
		resp.LastSeen = req.Value
	case "online":
		resp.Online = req.Value
	}
	return resp, nil
}

func (f *fakeAccountUser) LID(_ context.Context, req domainUser.LIDRequest) (domainUser.LIDResponse, error) {
	if err := f.gate(); err != nil {
		return domainUser.LIDResponse{}, err
	}
	f.lidReq = req
	return domainUser.LIDResponse{LID: "123456789012345@lid", PN: "3333333333@s.whatsapp.net"}, nil
}

func (f *fakeAccountUser) MyListNewsletter(_ context.Context, _ pagination.Request) (domainUser.MyListNewsletterResponse, error) {
	if err := f.gate(); err != nil {
		return domainUser.MyListNewsletterResponse{}, err
	}
	m := domainNewsletter.Metadata{ID: "120363000000000002@newsletter"}
	m.ThreadMeta.Name.Text = "Followed"
	return domainUser.MyListNewsletterResponse{
		Data: []domainNewsletter.Metadata{m},
	}, nil
}

func (f *fakeAccountUser) MyListContacts(_ context.Context, _ pagination.Request) (domainUser.MyListContactsResponse, error) {
	if err := f.gate(); err != nil {
		return domainUser.MyListContactsResponse{}, err
	}
	jid, _ := types.ParseJID("3333333333@s.whatsapp.net")
	return domainUser.MyListContactsResponse{
		Data: []domainUser.MyListContactsResponseData{{JID: jid, Name: "Contact One"}},
	}, nil
}

func (f *fakeAccountUser) ChangePushName(_ context.Context, req domainUser.ChangePushNameRequest) error {
	if err := f.gate(); err != nil {
		return err
	}
	f.pushName = req.PushName
	return nil
}

func (f *fakeAccountUser) ChangeAbout(_ context.Context, req domainUser.ChangeAboutRequest) error {
	if err := f.gate(); err != nil {
		return err
	}
	f.about = req.About
	return nil
}

func (f *fakeAccountUser) ChangeAvatar(_ context.Context, req domainUser.ChangeAvatarRequest) error {
	if err := f.gate(); err != nil {
		return err
	}
	f.avatarFilename = req.Avatar.Filename
	file, err := req.Avatar.Open()
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	f.avatarBytes, err = io.ReadAll(file)
	return err
}

func (f *fakeAccountUser) RemoveAvatar(_ context.Context) error {
	if err := f.gate(); err != nil {
		return err
	}
	f.removeCalls++
	return nil
}

func (f *fakeAccountUser) Avatar(_ context.Context, req domainUser.AvatarRequest) (domainUser.AvatarResponse, error) {
	if err := f.gate(); err != nil {
		return domainUser.AvatarResponse{}, err
	}
	f.avatarReq = req
	return domainUser.AvatarResponse{URL: "https://cdn.example/avatar.jpg", ID: "pic-1", Type: "image"}, nil
}

func (f *fakeAccountUser) Info(_ context.Context, req domainUser.InfoRequest) (domainUser.InfoResponse, error) {
	if err := f.gate(); err != nil {
		return domainUser.InfoResponse{}, err
	}
	f.infoReq = req
	return domainUser.InfoResponse{Data: []domainUser.InfoResponseData{
		{VerifiedName: "Shop", Status: "open"},
	}}, nil
}

func (f *fakeAccountUser) IsOnWhatsApp(_ context.Context, req domainUser.CheckRequest) (domainUser.CheckResponse, error) {
	if err := f.gate(); err != nil {
		return domainUser.CheckResponse{}, err
	}
	f.checkReq = req
	return domainUser.CheckResponse{IsOnWhatsApp: true}, nil
}

func (f *fakeAccountUser) BusinessProfile(_ context.Context, req domainUser.BusinessProfileRequest) (domainUser.BusinessProfileResponse, error) {
	if err := f.gate(); err != nil {
		return domainUser.BusinessProfileResponse{}, err
	}
	f.businessReq = req
	return domainUser.BusinessProfileResponse{
		JID: req.Phone, Email: "shop@example.com",
		Categories: []domainUser.BusinessProfileCategory{{ID: "1", Name: "Retail"}},
	}, nil
}

func newMiscService(env *inboxEnv) (*service.MiscService, *fakeNewsletterUsecase, *fakeCallUsecase, *fakeAccountUser) {
	nl := &fakeNewsletterUsecase{}
	calls := &fakeCallUsecase{}
	user := &fakeAccountUser{}
	svc := service.NewMiscService(env.st, env.devices, nl, calls,
		user, env.repo, groupTestDeviceCtx)
	return svc, nl, calls, user
}

func TestMiscEmbeddedNewslettersAndCalls(t *testing.T) {
	env := newInboxEnv(t)
	svc, nl, calls, _ := newMiscService(env)
	ctx := env.ctxA

	list, err := svc.ListNewsletters(ctx, &store.SessionUser{}, inboxDevA, "")
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "Followed", list[0].ThreadMeta.Name.Text)

	dir, err := svc.NewsletterDirectory(ctx, &store.SessionUser{}, inboxDevA, "", service.NewsletterDirectoryQuery{
		View: "TRENDING", CountryCodes: "EG,SA", Limit: 500,
	})
	require.NoError(t, err)
	require.Len(t, dir.Data, 1)
	require.NotNil(t, dir.PageInfo)
	require.True(t, dir.PageInfo.HasNextPage)
	require.Equal(t, "cur-2", dir.PageInfo.EndCursor)
	require.Equal(t, []string{"EG", "SA"}, nl.lastDir.CountryCodes)
	require.Equal(t, 50, nl.lastDir.Limit) // clamped

	require.NoError(t, svc.RejectCall(ctx, &store.SessionUser{}, inboxDevA, "", "3333333333@s.whatsapp.net", "CALL1"))
	require.Equal(t, "3333333333@s.whatsapp.net", calls.rejectCaller)
	require.Equal(t, "CALL1", calls.rejectCall)

	// Missing ids → validation, gateway/usecase untouched.
	err = svc.RejectCall(ctx, &store.SessionUser{}, inboxDevA, "", "", "")
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)

	logs, err := svc.ListCalls(ctx, &store.SessionUser{}, inboxDevA, "", 10, 0, "")
	require.NoError(t, err)
	require.Len(t, logs.Data, 1)
	require.Equal(t, "CALL1", logs.Data[0].CallMetadata.CallID)
	require.Equal(t, 1, logs.Pagination.Total)

	// Account privacy (embedded, connection_id omitted and explicit "").
	for _, connID := range []string{"", ""} {
		priv, err := svc.AccountPrivacy(ctx, &store.SessionUser{User: env.userA}, inboxDevA, connID)
		require.NoError(t, err)
		require.Equal(t, "contacts", priv.GroupAdd)
		require.Equal(t, "contacts", priv.LastSeen)
		require.Equal(t, "all", priv.Status)
		require.Equal(t, "contacts", priv.Profile)
		require.Equal(t, "all", priv.ReadReceipts)
	}

	changed, err := svc.ChangeAccountPrivacy(ctx, &store.SessionUser{User: env.userA}, inboxDevA, "", "last_seen", "none")
	require.NoError(t, err)
	require.Equal(t, "none", changed.LastSeen)
	_, err = svc.ChangeAccountPrivacy(ctx, &store.SessionUser{User: env.userA}, inboxDevA, "", "last_seen", "known")
	require.Error(t, err)
	lid, err := svc.LookupAccountLID(ctx, &store.SessionUser{User: env.userA}, inboxDevA, "", "3333333333")
	require.NoError(t, err)
	require.Equal(t, "123456789012345@lid", lid.LID)
	require.Equal(t, "3333333333@s.whatsapp.net", lid.PN)

	// Cross-tenant device → 404 on every misc route.
	_, err = svc.AccountPrivacy(env.ctxB, &store.SessionUser{User: env.userB}, inboxDevA, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.ListNewsletters(env.ctxB, &store.SessionUser{}, inboxDevA, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.ListCalls(env.ctxB, &store.SessionUser{}, inboxDevA, "", 10, 0, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, svc.RejectCall(env.ctxB, &store.SessionUser{}, inboxDevA, "", "x@s.whatsapp.net", "C"), store.ErrNotFound)
}

// Unlinked/uninitialized embedded slot → ErrDeviceNotReady (409
// DEVICE_NOT_READY at the handler), never a 500: GOWA returns
// ErrWaCLI when the slot has no client and panics
// ErrNotConnected/ErrNotLoggedIn (utils.MustLogin) when it has one
// that is not logged in. A genuine failure passes through.
func TestMiscAccountPrivacyDeviceNotReady(t *testing.T) {
	env := newInboxEnv(t)
	mk := func(lister service.LiteUserUsecase) *service.MiscService {
		return service.NewMiscService(env.st, env.devices, nil, nil, lister, nil, groupTestDeviceCtx)
	}

	for _, lister := range []*fakeAccountUser{
		{err: pkgError.ErrWaCLI},
		{panicErr: pkgError.ErrNotConnected},
		{panicErr: pkgError.ErrNotLoggedIn},
	} {
		_, err := mk(lister).AccountPrivacy(env.ctxA, &store.SessionUser{User: env.userA}, inboxDevA, "")
		require.ErrorIs(t, err, service.ErrDeviceNotReady)
	}

	// Genuine internal failure: unchanged (handler 500 generic).
	boom := errors.New("privacy boom")
	_, err := mk(&fakeAccountUser{err: boom}).AccountPrivacy(env.ctxA, &store.SessionUser{User: env.userA}, inboxDevA, "")
	require.ErrorIs(t, err, boom)
	require.NotErrorIs(t, err, service.ErrDeviceNotReady)

	// Cross-tenant stays 404 even when the device is not ready.
	_, err = mk(&fakeAccountUser{err: pkgError.ErrWaCLI}).AccountPrivacy(env.ctxB, &store.SessionUser{User: env.userB}, inboxDevA, "")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestMiscUnavailableWhenNotWired(t *testing.T) {
	env := newInboxEnv(t)
	svc := service.NewMiscService(env.st, env.devices, nil, nil, nil, nil, groupTestDeviceCtx)
	ctx := env.ctxA
	_, err := svc.ListNewsletters(ctx, &store.SessionUser{}, inboxDevA, "")
	require.ErrorIs(t, err, service.ErrUnavailable)
	_, err = svc.NewsletterDirectory(ctx, &store.SessionUser{}, inboxDevA, "", service.NewsletterDirectoryQuery{})
	require.ErrorIs(t, err, service.ErrUnavailable)
	require.ErrorIs(t, svc.RejectCall(ctx, &store.SessionUser{}, inboxDevA, "", "x@s.whatsapp.net", "C"), service.ErrUnavailable)
	_, err = svc.ListCalls(ctx, &store.SessionUser{}, inboxDevA, "", 10, 0, "")
	require.ErrorIs(t, err, service.ErrUnavailable)
	actor := &store.SessionUser{User: env.userA}
	_, err = svc.AccountPrivacy(ctx, actor, inboxDevA, "")
	require.ErrorIs(t, err, service.ErrUnavailable)
	_, err = svc.AccountContacts(ctx, actor, inboxDevA, "")
	require.ErrorIs(t, err, service.ErrUnavailable)
	require.ErrorIs(t, svc.ChangeAccountPushName(ctx, actor, inboxDevA, "", "Name"), service.ErrUnavailable)
	require.ErrorIs(t, svc.ChangeAccountAvatar(ctx, actor, inboxDevA, "", service.AccountAvatarUpload{
		Filename: "a.png", MimeType: "image/png", DataBase64: "aGk=",
	}), service.ErrUnavailable)
	_, err = svc.LookupAccountAvatar(ctx, actor, inboxDevA, "", "3333333333", false, false)
	require.ErrorIs(t, err, service.ErrUnavailable)
	_, err = svc.LookupAccountInfo(ctx, actor, inboxDevA, "", "3333333333")
	require.ErrorIs(t, err, service.ErrUnavailable)
	_, err = svc.LookupAccountCheck(ctx, actor, inboxDevA, "", "3333333333")
	require.ErrorIs(t, err, service.ErrUnavailable)
	_, err = svc.LookupBusinessProfile(ctx, actor, inboxDevA, "", "3333333333")
	require.ErrorIs(t, err, service.ErrUnavailable)
	_, err = svc.ChangeAccountPrivacy(ctx, actor, inboxDevA, "", "online", "all")
	require.ErrorIs(t, err, service.ErrUnavailable)
	_, err = svc.LookupAccountLID(ctx, actor, inboxDevA, "", "3333333333")
	require.ErrorIs(t, err, service.ErrUnavailable)
}

func TestMiscStatusesEmbedded(t *testing.T) {
	env := newInboxEnv(t)
	svc, _, _, _ := newMiscService(env)
	now := time.Now().UTC()
	seed := func(id, sender, content, mediaType string, ts time.Time) {
		require.NoError(t, env.repo.StoreMessage(&domainChatStorage.Message{
			ID: id, ChatJID: "status@broadcast", DeviceID: inboxDevA,
			Sender: sender, Content: content, MediaType: mediaType,
			Timestamp: ts, CreatedAt: ts, UpdatedAt: ts,
		}))
	}
	seed("s1", "5555555555@s.whatsapp.net", "older status", "", now.Add(-2*time.Hour))
	seed("s2", "6666666666@s.whatsapp.net", "newer status", "image", now.Add(-time.Hour))
	seed("s3", "5555555555@s.whatsapp.net", "revoked status", "revoked", now)

	res, err := svc.ListStatuses(env.ctxA, env.sessionA(), nil)
	require.NoError(t, err)
	require.Len(t, res.Data, 2)            // revoked dropped
	require.Equal(t, "s2", res.Data[0].ID) // newest first
	require.Equal(t, "6666666666", res.Data[0].SenderDisplayName)
	require.Equal(t, inboxDevA, res.Data[0].DeviceID)
	require.Equal(t, "status@broadcast", res.Data[0].ChatJID)
	require.Len(t, res.Accounts, 1)
	require.Equal(t, 2, res.Accounts[0].StatusCount)
	require.Empty(t, res.DeviceErrors)

	// Tenant B sees none of A's statuses/accounts.
	resB, err := svc.ListStatuses(env.ctxB, env.sessionB(), nil)
	require.NoError(t, err)
	require.Empty(t, resB.Data)
	for _, a := range resB.Accounts {
		require.NotEqual(t, inboxDevA, a.ID)
	}
}

func TestMiscRemote(t *testing.T) {
	env := newInboxEnv(t)
	svc, _, _, _ := newMiscService(env)
	ctx := env.ctxA

	var rejectBody map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_in",
				"jid": "966500000001@s.whatsapp.net", "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	mux.HandleFunc("/user/my/newsletters", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{{"id": "120363000000000003@newsletter"}},
		})
	})
	privacyNotReady := false
	var privacyBody map[string]any
	mux.HandleFunc("/user/lid", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		require.Equal(t, "3333333333@s.whatsapp.net", r.URL.Query().Get("phone"))
		writeGowaEnvelope(w, map[string]any{"lid": "123456789012345@lid", "pn": "3333333333@s.whatsapp.net"})
	})
	mux.HandleFunc("/user/my/privacy", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
			require.NoError(t, json.NewDecoder(r.Body).Decode(&privacyBody))
			writeGowaEnvelope(w, map[string]any{
				"group_add": "all", "last_seen": "none", "status": "contacts",
				"profile": "all", "read_receipts": "none", "online": "match_last_seen",
			})
			return
		}
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		if privacyNotReady {
			// A remote GOWA answers an unlinked slot with its own
			// 409 DEVICE_NOT_READY (English message).
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "DEVICE_NOT_READY", "message": "WhatsApp is not logged in",
			})
			return
		}
		writeGowaEnvelope(w, map[string]any{
			"group_add": "all", "last_seen": "none", "status": "contacts",
			"profile": "all", "read_receipts": "none",
		})
	})
	mux.HandleFunc("/newsletter/directory", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		require.Equal(t, "books", r.URL.Query().Get("search_text"))
		writeGowaEnvelope(w, map[string]any{
			"data":        []map[string]any{{"id": "120363000000000004@newsletter"}},
			"next_cursor": "cur-r", "has_more": true,
		})
	})
	mux.HandleFunc("/call/reject", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&rejectBody))
		writeGowaEnvelope(w, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("/call/logs", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{{
				"id": "call-r", "chat_jid": "3333333333@s.whatsapp.net",
				"sender_jid": "3333333333@s.whatsapp.net",
				"timestamp":  "2026-12-13T00:00:00Z", "is_from_me": false,
				"call_metadata": map[string]any{"call_id": "CALLR"},
			}},
			"pagination": map[string]any{"limit": 10, "offset": 0, "total": 1},
		})
	})
	mux.HandleFunc("/chat/status@broadcast/messages", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{{
				"id": "rs1", "chat_jid": "status@broadcast",
				"sender_jid": "7777777777@s.whatsapp.net", "sender_display_name": "Remote Sender",
				"content": "remote status", "timestamp": "2026-12-13T01:00:00Z",
				"is_from_me": false, "media_type": "", "filename": "", "url": "", "file_length": 0,
			}},
			"pagination": map[string]any{"limit": 50, "offset": 0, "total": 1},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := env.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, "966500000001@s.whatsapp.net", env.tenantA.ID, "Remote 1"))
	dev := "966500000001@s.whatsapp.net"

	priv, err := svc.AccountPrivacy(ctx, &store.SessionUser{User: env.userA}, dev, conn.ID)
	require.NoError(t, err)
	require.Equal(t, "all", priv.GroupAdd)
	require.Equal(t, "none", priv.LastSeen)
	require.Equal(t, "contacts", priv.Status)
	require.Equal(t, "all", priv.Profile)
	require.Equal(t, "none", priv.ReadReceipts)

	// Cross-tenant remote device → 404, gateway never answers for B.
	_, err = svc.AccountPrivacy(env.ctxB, &store.SessionUser{User: env.userB}, dev, conn.ID)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Remote unlinked slot: gateway 409 DEVICE_NOT_READY maps to
	// ErrDeviceNotReady (localized at the handler, no raw English).
	privacyNotReady = true
	_, err = svc.AccountPrivacy(ctx, &store.SessionUser{User: env.userA}, dev, conn.ID)
	require.ErrorIs(t, err, service.ErrDeviceNotReady)
	privacyNotReady = false

	changed, err := svc.ChangeAccountPrivacy(ctx, &store.SessionUser{User: env.userA}, dev, conn.ID, "online", "match_last_seen")
	require.NoError(t, err)
	require.Equal(t, "match_last_seen", changed.Online)
	require.Equal(t, map[string]any{"setting": "online", "value": "match_last_seen"}, privacyBody)
	lid, err := svc.LookupAccountLID(ctx, &store.SessionUser{User: env.userA}, dev, conn.ID, "3333333333")
	require.NoError(t, err)
	require.Equal(t, "123456789012345@lid", lid.LID)

	list, err := svc.ListNewsletters(ctx, &store.SessionUser{}, dev, conn.ID)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "120363000000000003@newsletter", list[0].ID)

	dir, err := svc.NewsletterDirectory(ctx, &store.SessionUser{}, dev, conn.ID,
		service.NewsletterDirectoryQuery{SearchText: "books"})
	require.NoError(t, err)
	require.Len(t, dir.Data, 1)
	require.Equal(t, "cur-r", dir.PageInfo.EndCursor)

	require.NoError(t, svc.RejectCall(ctx, &store.SessionUser{}, dev, conn.ID, "3333333333@s.whatsapp.net", "CALLR"))
	require.Equal(t, "CALLR", rejectBody["call_id"])

	logs, err := svc.ListCalls(ctx, &store.SessionUser{}, dev, conn.ID, 10, 0, "")
	require.NoError(t, err)
	require.Len(t, logs.Data, 1)
	require.Equal(t, "CALLR", logs.Data[0].CallMetadata.CallID)

	res, err := svc.ListStatuses(ctx, env.sessionA(), []string{conn.ID + "::" + dev})
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
	require.Equal(t, "Remote Sender", res.Data[0].SenderDisplayName)
	require.Equal(t, conn.ID, res.Data[0].ConnectionID)
	require.Len(t, res.Accounts, 1)
	require.Equal(t, 1, res.Accounts[0].StatusCount)
}

// Account user/* routes, embedded: every sibling of privacy answers
// through the GOWA user usecase with Lite's normalization (Arabic
// digits, phone punctuation, SanitizePhone parity for
// info/avatar/business but not check), and the avatar write clears
// the device's cached avatars.
func TestAccountUserRoutesEmbedded(t *testing.T) {
	env := newInboxEnv(t)
	svc, _, _, user := newMiscService(env)
	ctx := env.ctxA
	actor := env.sessionA()

	contacts, err := svc.AccountContacts(ctx, actor, inboxDevA, "")
	require.NoError(t, err)
	require.Len(t, contacts, 1)
	require.Equal(t, "3333333333@s.whatsapp.net", contacts[0].JID.String())
	require.Equal(t, "Contact One", contacts[0].Name)

	require.NoError(t, svc.ChangeAccountPushName(ctx, actor, inboxDevA, "", "  متجر الاختبار  "))
	require.Equal(t, "متجر الاختبار", user.pushName)

	require.NoError(t, svc.ChangeAccountAbout(ctx, actor, inboxDevA, "", "  متاح من 8 صباحًا  "))
	require.Equal(t, "متاح من 8 صباحًا", user.about)

	// Seed a cached avatar for this device and another tenant/device:
	// only this pair's rows clear on a successful avatar change.
	now := time.Now().UTC()
	for _, row := range []struct{ tenant, conn, device string }{
		{env.tenantA.ID, "", inboxDevA},
		{env.tenantA.ID, "", inboxDevB},
		{env.tenantB.ID, "", inboxDevA},
	} {
		require.NoError(t, env.st.UpsertCachedAvatar(ctx, row.tenant, &store.CachedAvatar{
			ConnectionID: row.conn, DeviceID: row.device,
			JID: "3333333333@s.whatsapp.net", Status: "ok", UpdatedAt: now,
		}))
	}
	png := []byte{0x89, 'P', 'N', 'G'}
	require.NoError(t, svc.ChangeAccountAvatar(ctx, actor, inboxDevA, "", service.AccountAvatarUpload{
		Filename: "../my pic!.png", MimeType: " Image/PNG ",
		DataBase64: base64.StdEncoding.EncodeToString(png),
	}))
	require.Equal(t, "my_pic_.png", user.avatarFilename) // basename + sanitized
	require.Equal(t, png, user.avatarBytes)
	_, err = env.st.GetCachedAvatar(ctx, env.tenantA.ID, "", inboxDevA, "3333333333@s.whatsapp.net")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = env.st.GetCachedAvatar(ctx, env.tenantA.ID, "", inboxDevB, "3333333333@s.whatsapp.net")
	require.NoError(t, err)
	_, err = env.st.GetCachedAvatar(ctx, env.tenantB.ID, "", inboxDevA, "3333333333@s.whatsapp.net")
	require.NoError(t, err)

	// Default filename when none is sent.
	require.NoError(t, svc.ChangeAccountAvatar(ctx, actor, inboxDevA, "", service.AccountAvatarUpload{
		MimeType: "image/jpeg", DataBase64: base64.StdEncoding.EncodeToString(png),
	}))
	require.Equal(t, "upload.png", user.avatarFilename)

	// Remove avatar: success, cached avatars cleared for this pair
	// only, and a repeated removal (no picture left) still succeeds.
	require.NoError(t, env.st.UpsertCachedAvatar(ctx, env.tenantA.ID, &store.CachedAvatar{
		ConnectionID: "", DeviceID: inboxDevA,
		JID: "3333333333@s.whatsapp.net", Status: "ok", UpdatedAt: now,
	}))
	require.NoError(t, svc.RemoveAccountAvatar(ctx, actor, inboxDevA, ""))
	require.Equal(t, 1, user.removeCalls)
	_, err = env.st.GetCachedAvatar(ctx, env.tenantA.ID, "", inboxDevA, "3333333333@s.whatsapp.net")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = env.st.GetCachedAvatar(ctx, env.tenantA.ID, "", inboxDevB, "3333333333@s.whatsapp.net")
	require.NoError(t, err)
	require.NoError(t, svc.RemoveAccountAvatar(ctx, actor, inboxDevA, ""))
	require.Equal(t, 2, user.removeCalls)

	avatar, err := svc.LookupAccountAvatar(ctx, actor, inboxDevA, "", "+966 500-000-001", true, false)
	require.NoError(t, err)
	require.Equal(t, "https://cdn.example/avatar.jpg", avatar.URL)
	require.Equal(t, "966500000001@s.whatsapp.net", user.avatarReq.Phone)
	require.True(t, user.avatarReq.IsPreview)
	require.False(t, user.avatarReq.IsCommunity)

	info, err := svc.LookupAccountInfo(ctx, actor, inboxDevA, "", "٩٦٦٥٠٠٠٠٠٠٠١")
	require.NoError(t, err)
	require.Len(t, info.Data, 1)
	require.Equal(t, "Shop", info.Data[0].VerifiedName)
	require.Equal(t, "966500000001@s.whatsapp.net", user.infoReq.Phone)

	check, err := svc.LookupAccountCheck(ctx, actor, inboxDevA, "", "(966) 500.000.001")
	require.NoError(t, err)
	require.True(t, check.IsOnWhatsApp)
	require.Equal(t, "966500000001", user.checkReq.Phone) // check: no SanitizePhone

	biz, err := svc.LookupBusinessProfile(ctx, actor, inboxDevA, "", "966500000001@s.whatsapp.net")
	require.NoError(t, err)
	require.Equal(t, "shop@example.com", biz.Email)
	require.Equal(t, "966500000001@s.whatsapp.net", user.businessReq.Phone)

	// Cross-tenant device → 404 on every route, usecase untouched.
	actorB := env.sessionB()
	_, err = svc.AccountContacts(env.ctxB, actorB, inboxDevA, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, svc.ChangeAccountPushName(env.ctxB, actorB, inboxDevA, "", "X"), store.ErrNotFound)
	require.ErrorIs(t, svc.ChangeAccountAbout(env.ctxB, actorB, inboxDevA, "", "X"), store.ErrNotFound)
	require.ErrorIs(t, svc.ChangeAccountAvatar(env.ctxB, actorB, inboxDevA, "", service.AccountAvatarUpload{
		MimeType: "image/png", DataBase64: "aGk=",
	}), store.ErrNotFound)
	require.ErrorIs(t, svc.RemoveAccountAvatar(env.ctxB, actorB, inboxDevA, ""), store.ErrNotFound)
	require.Equal(t, 2, user.removeCalls) // usecase untouched cross-tenant
	_, err = svc.LookupAccountAvatar(env.ctxB, actorB, inboxDevA, "", "3333333333", false, false)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.LookupAccountInfo(env.ctxB, actorB, inboxDevA, "", "3333333333")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.LookupAccountCheck(env.ctxB, actorB, inboxDevA, "", "3333333333")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.LookupBusinessProfile(env.ctxB, actorB, inboxDevA, "", "3333333333")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Restricted grant outside this device → 403 DEVICE_FORBIDDEN.
	restricted := env.sessionA()
	restricted.AllowedDevicePairs = []string{"9999999999@s.whatsapp.net"}
	_, err = svc.AccountContacts(ctx, restricted, inboxDevA, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	require.ErrorIs(t, svc.ChangeAccountPushName(ctx, restricted, inboxDevA, "", "X"),
		service.ErrDeviceForbidden)
	require.ErrorIs(t, svc.ChangeAccountAbout(ctx, restricted, inboxDevA, "", "X"),
		service.ErrDeviceForbidden)
	require.ErrorIs(t, svc.RemoveAccountAvatar(ctx, restricted, inboxDevA, ""),
		service.ErrDeviceForbidden)
	require.Equal(t, 2, user.removeCalls) // usecase untouched outside grant
	_, err = svc.LookupAccountCheck(ctx, restricted, inboxDevA, "", "3333333333")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
}

// Lite validation copy, exact: empty push name, empty lookup phone
// (per-route message), avatar mime/size. Validation wins before
// device resolution for push name and lookups (Lite order); the
// avatar decode runs after tenancy/grant (Lite asserts access
// first), so a cross-tenant bad image is a 404, not a 400.
func TestAccountUserRoutesValidation(t *testing.T) {
	env := newInboxEnv(t)
	svc, _, _, _ := newMiscService(env)
	ctx := env.ctxA
	actor := env.sessionA()

	var valErr *service.PolicyError
	err := svc.ChangeAccountPushName(ctx, actor, inboxDevA, "", "   ")
	require.ErrorAs(t, err, &valErr)
	require.Equal(t, "VALIDATION_ERROR", valErr.Code)
	require.Equal(t, http.StatusBadRequest, valErr.Status)
	require.Equal(t, "الاسم مطلوب", valErr.Msg)
	// Even for an unknown device (Lite validates first).
	err = svc.ChangeAccountPushName(ctx, actor, "nope@s.whatsapp.net", "", "")
	require.ErrorAs(t, err, &valErr)
	require.Equal(t, "الاسم مطلوب", valErr.Msg)

	err = svc.ChangeAccountAbout(ctx, actor, inboxDevA, "", "   ")
	require.ErrorAs(t, err, &valErr)
	require.Equal(t, "النبذة مطلوبة", valErr.Msg)
	long := ""
	for len([]rune(long)) <= 139 {
		long += "ن"
	}
	err = svc.ChangeAccountAbout(ctx, actor, inboxDevA, "", long)
	require.ErrorAs(t, err, &valErr)
	require.Contains(t, valErr.Msg, "139")

	for _, tc := range []struct {
		name string
		call func() error
		msg  string
	}{
		{"avatar lookup", func() error {
			_, err := svc.LookupAccountAvatar(ctx, actor, inboxDevA, "", " +()-. ", false, false)
			return err
		}, "الرقم أو المعرّف مطلوب"},
		{"info", func() error {
			_, err := svc.LookupAccountInfo(ctx, actor, inboxDevA, "", "")
			return err
		}, "الرقم أو المعرّف مطلوب"},
		{"check", func() error {
			_, err := svc.LookupAccountCheck(ctx, actor, inboxDevA, "", "")
			return err
		}, "الرقم مطلوب"},
		{"business", func() error {
			_, err := svc.LookupBusinessProfile(ctx, actor, inboxDevA, "", "")
			return err
		}, "الرقم مطلوب"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			var valErr *service.PolicyError
			require.ErrorAs(t, err, &valErr)
			require.Equal(t, tc.msg, valErr.Msg)
		})
	}

	big := base64.StdEncoding.EncodeToString(make([]byte, 5*1024*1024+1))
	for _, tc := range []struct {
		name string
		up   service.AccountAvatarUpload
		msg  string
	}{
		{"bad mime", service.AccountAvatarUpload{
			Filename: "a.bmp", MimeType: "image/bmp", DataBase64: "aGk=",
		}, "صيغة الصورة غير مدعومة (PNG / JPG / WEBP فقط)"},
		{"empty data", service.AccountAvatarUpload{
			Filename: "a.png", MimeType: "image/png", DataBase64: "  ",
		}, "صيغة الصورة غير مدعومة (PNG / JPG / WEBP فقط)"},
		{"bad base64", service.AccountAvatarUpload{
			Filename: "a.png", MimeType: "image/png", DataBase64: "!!!",
		}, "صيغة الصورة غير مدعومة (PNG / JPG / WEBP فقط)"},
		{"empty decoded", service.AccountAvatarUpload{
			Filename: "a.png", MimeType: "image/png", DataBase64: "====",
		}, "حجم الصورة يجب ألا يتجاوز 5 ميجابايت"},
		{"too big", service.AccountAvatarUpload{
			Filename: "a.png", MimeType: "image/png", DataBase64: big,
		}, "حجم الصورة يجب ألا يتجاوز 5 ميجابايت"},
	} {
		t.Run("avatar "+tc.name, func(t *testing.T) {
			err := svc.ChangeAccountAvatar(ctx, actor, inboxDevA, "", tc.up)
			var valErr *service.PolicyError
			require.ErrorAs(t, err, &valErr)
			require.Equal(t, tc.msg, valErr.Msg)
		})
	}

	// Cross-tenant + bad image: tenancy first (404), decode never runs.
	err = svc.ChangeAccountAvatar(env.ctxB, env.sessionB(), inboxDevA, "", service.AccountAvatarUpload{
		MimeType: "image/bmp", DataBase64: "aGk=",
	})
	require.ErrorIs(t, err, store.ErrNotFound)
}

// Unlinked slot on every account user route: returned ErrWaCLI and
// panicked MustLogin errors both map to ErrDeviceNotReady; a genuine
// failure passes through unchanged.
func TestAccountUserRoutesDeviceNotReady(t *testing.T) {
	env := newInboxEnv(t)
	actor := env.sessionA()
	calls := func(svc *service.MiscService) []func() error {
		return []func() error{
			func() error { _, err := svc.AccountContacts(env.ctxA, actor, inboxDevA, ""); return err },
			func() error { return svc.ChangeAccountPushName(env.ctxA, actor, inboxDevA, "", "Name") },
			func() error {
				return svc.ChangeAccountAvatar(env.ctxA, actor, inboxDevA, "", service.AccountAvatarUpload{
					MimeType: "image/png", DataBase64: "aGk=",
				})
			},
			func() error { return svc.RemoveAccountAvatar(env.ctxA, actor, inboxDevA, "") },
			func() error {
				_, err := svc.LookupAccountAvatar(env.ctxA, actor, inboxDevA, "", "3333333333", false, false)
				return err
			},
			func() error {
				_, err := svc.LookupAccountInfo(env.ctxA, actor, inboxDevA, "", "3333333333")
				return err
			},
			func() error {
				_, err := svc.LookupAccountCheck(env.ctxA, actor, inboxDevA, "", "3333333333")
				return err
			},
			func() error {
				_, err := svc.LookupBusinessProfile(env.ctxA, actor, inboxDevA, "", "3333333333")
				return err
			},
		}
	}
	for _, user := range []*fakeAccountUser{
		{err: pkgError.ErrWaCLI},
		{panicErr: pkgError.ErrNotConnected},
		{panicErr: pkgError.ErrNotLoggedIn},
	} {
		svc := service.NewMiscService(env.st, env.devices, nil, nil, user, nil, groupTestDeviceCtx)
		for i, call := range calls(svc) {
			require.ErrorIs(t, call(), service.ErrDeviceNotReady, "call %d", i)
		}
	}
	boom := errors.New("user boom")
	svc := service.NewMiscService(env.st, env.devices, nil, nil,
		&fakeAccountUser{err: boom}, nil, groupTestDeviceCtx)
	for i, call := range calls(svc) {
		err := call()
		require.ErrorIs(t, err, boom, "call %d", i)
		require.NotErrorIs(t, err, service.ErrDeviceNotReady, "call %d", i)
	}
}

// Business profile: only the missing-business-profile failure maps
// to ErrBusinessProfileNotFound (case-insensitive); other failures
// stay errors.
func TestAccountBusinessProfileNotFoundMapping(t *testing.T) {
	env := newInboxEnv(t)
	actor := env.sessionA()
	for _, tc := range []struct {
		err    error
		notFnd bool
	}{
		{errors.New("missing jid in business profile"), true},
		{errors.New("GetBusinessProfile: Missing JID In Business Profile"), true},
		{errors.New("missing jid"), false},
		{errors.New("business profile unavailable"), false},
	} {
		svc := service.NewMiscService(env.st, env.devices, nil, nil,
			&fakeAccountUser{err: tc.err}, nil, groupTestDeviceCtx)
		_, err := svc.LookupBusinessProfile(env.ctxA, actor, inboxDevA, "", "3333333333")
		if tc.notFnd {
			require.ErrorIs(t, err, service.ErrBusinessProfileNotFound, tc.err)
		} else {
			require.ErrorIs(t, err, tc.err)
			require.NotErrorIs(t, err, service.ErrBusinessProfileNotFound)
		}
	}
}

// Account user/* routes, remote: the fake gateway sees Lite's GOWA
// paths with X-Device-Id, the avatar write as multipart field
// "avatar", and its 409 DEVICE_NOT_READY / missing-business-profile
// 500 map exactly like the embedded states.
func TestAccountUserRoutesRemote(t *testing.T) {
	env := newInboxEnv(t)
	svc, _, _, _ := newMiscService(env)
	ctx := env.ctxA
	actor := env.sessionA()

	notReady := false
	businessMissing := false
	var pushBody map[string]any
	var avatarField, avatarFilename string
	avatarDeletes := 0
	var avatarBytes []byte
	queries := map[string]string{}
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_in",
				"jid": "966500000001@s.whatsapp.net", "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	guard := func(w http.ResponseWriter, r *http.Request) bool {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"), r.URL.Path)
		queries[r.URL.Path] = r.URL.RawQuery
		if notReady {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "DEVICE_NOT_READY", "message": "WhatsApp is not logged in",
			})
			return false
		}
		return true
	}
	mux.HandleFunc("/user/my/contacts", func(w http.ResponseWriter, r *http.Request) {
		if !guard(w, r) {
			return
		}
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{{"jid": "3333333333@s.whatsapp.net", "name": "Remote Contact"}},
		})
	})
	mux.HandleFunc("/user/pushname", func(w http.ResponseWriter, r *http.Request) {
		if !guard(w, r) {
			return
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&pushBody))
		writeGowaEnvelope(w, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("/user/avatar", func(w http.ResponseWriter, r *http.Request) {
		if !guard(w, r) {
			return
		}
		if r.Method == http.MethodDelete {
			avatarDeletes++
			writeGowaEnvelope(w, map[string]any{"status": "ok"})
			return
		}
		if r.Method == http.MethodPost {
			require.NoError(t, r.ParseMultipartForm(1<<20))
			files := r.MultipartForm.File["avatar"]
			require.Len(t, files, 1)
			avatarField = "avatar"
			avatarFilename = files[0].Filename
			f, err := files[0].Open()
			require.NoError(t, err)
			defer func() { _ = f.Close() }()
			avatarBytes, err = io.ReadAll(f)
			require.NoError(t, err)
			writeGowaEnvelope(w, map[string]any{"status": "ok"})
			return
		}
		writeGowaEnvelope(w, map[string]any{
			"url": "https://cdn.example/remote.jpg", "id": "pic-r", "type": "image",
		})
	})
	mux.HandleFunc("/user/info", func(w http.ResponseWriter, r *http.Request) {
		if !guard(w, r) {
			return
		}
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{{"verified_name": "Remote Shop", "status": "open"}},
		})
	})
	mux.HandleFunc("/user/check", func(w http.ResponseWriter, r *http.Request) {
		if !guard(w, r) {
			return
		}
		writeGowaEnvelope(w, map[string]any{"is_on_whatsapp": true})
	})
	mux.HandleFunc("/user/business-profile", func(w http.ResponseWriter, r *http.Request) {
		if !guard(w, r) {
			return
		}
		if businessMissing {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "ERROR", "message": "missing jid in business profile",
			})
			return
		}
		writeGowaEnvelope(w, map[string]any{
			"jid": "966500000001@s.whatsapp.net", "email": "remote@example.com",
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := env.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, "966500000001@s.whatsapp.net", env.tenantA.ID, "Remote 1"))
	dev := "966500000001@s.whatsapp.net"

	contacts, err := svc.AccountContacts(ctx, actor, dev, conn.ID)
	require.NoError(t, err)
	require.Len(t, contacts, 1)
	require.Equal(t, "Remote Contact", contacts[0].Name)

	require.NoError(t, svc.ChangeAccountPushName(ctx, actor, dev, conn.ID, " Remote Name "))
	require.Equal(t, "Remote Name", pushBody["push_name"])

	// Seed + clear the remote pair's cached avatars on avatar change.
	require.NoError(t, env.st.UpsertCachedAvatar(ctx, env.tenantA.ID, &store.CachedAvatar{
		ConnectionID: conn.ID, DeviceID: dev,
		JID: "3333333333@s.whatsapp.net", Status: "ok", UpdatedAt: time.Now().UTC(),
	}))
	png := []byte{0x89, 'P', 'N', 'G'}
	require.NoError(t, svc.ChangeAccountAvatar(ctx, actor, dev, conn.ID, service.AccountAvatarUpload{
		Filename: "pic.png", MimeType: "image/png",
		DataBase64: base64.StdEncoding.EncodeToString(png),
	}))
	require.Equal(t, "avatar", avatarField)
	require.Equal(t, "pic.png", avatarFilename)
	require.Equal(t, png, avatarBytes)
	_, err = env.st.GetCachedAvatar(ctx, env.tenantA.ID, conn.ID, dev, "3333333333@s.whatsapp.net")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Remove avatar remotely: DELETE /user/avatar with X-Device-Id,
	// cached avatars cleared, repeated removal still succeeds.
	require.NoError(t, env.st.UpsertCachedAvatar(ctx, env.tenantA.ID, &store.CachedAvatar{
		ConnectionID: conn.ID, DeviceID: dev,
		JID: "3333333333@s.whatsapp.net", Status: "ok", UpdatedAt: time.Now().UTC(),
	}))
	require.NoError(t, svc.RemoveAccountAvatar(ctx, actor, dev, conn.ID))
	require.Equal(t, 1, avatarDeletes)
	_, err = env.st.GetCachedAvatar(ctx, env.tenantA.ID, conn.ID, dev, "3333333333@s.whatsapp.net")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.NoError(t, svc.RemoveAccountAvatar(ctx, actor, dev, conn.ID))
	require.Equal(t, 2, avatarDeletes)

	// Grant parity: restricted actor without a grant on this device
	// → 403 DEVICE_FORBIDDEN and the gateway is never called.
	restricted := env.sessionA()
	restricted.AllowedDevicePairs = []string{"9999999999@s.whatsapp.net"}
	require.ErrorIs(t, svc.RemoveAccountAvatar(ctx, restricted, dev, conn.ID),
		service.ErrDeviceForbidden)
	require.Equal(t, 2, avatarDeletes)

	avatar, err := svc.LookupAccountAvatar(ctx, actor, dev, conn.ID, "966500000002", true, true)
	require.NoError(t, err)
	require.Equal(t, "https://cdn.example/remote.jpg", avatar.URL)
	require.Contains(t, queries["/user/avatar"], "is_preview=true")
	require.Contains(t, queries["/user/avatar"], "is_community=true")
	require.Contains(t, queries["/user/avatar"], "phone=966500000002%40s.whatsapp.net")

	info, err := svc.LookupAccountInfo(ctx, actor, dev, conn.ID, "966500000002")
	require.NoError(t, err)
	require.Equal(t, "Remote Shop", info.Data[0].VerifiedName)

	check, err := svc.LookupAccountCheck(ctx, actor, dev, conn.ID, "966500000002")
	require.NoError(t, err)
	require.True(t, check.IsOnWhatsApp)
	require.Equal(t, "phone=966500000002", queries["/user/check"])

	biz, err := svc.LookupBusinessProfile(ctx, actor, dev, conn.ID, "966500000002")
	require.NoError(t, err)
	require.Equal(t, "remote@example.com", biz.Email)

	// Missing business profile on the gateway (500 + whatsmeow
	// message) → ErrBusinessProfileNotFound, not a 502 passthrough.
	businessMissing = true
	_, err = svc.LookupBusinessProfile(ctx, actor, dev, conn.ID, "966500000002")
	require.ErrorIs(t, err, service.ErrBusinessProfileNotFound)
	businessMissing = false

	// Remote unlinked slot: gateway 409 DEVICE_NOT_READY maps to
	// ErrDeviceNotReady on every route.
	notReady = true
	_, err = svc.AccountContacts(ctx, actor, dev, conn.ID)
	require.ErrorIs(t, err, service.ErrDeviceNotReady)
	require.ErrorIs(t, svc.ChangeAccountPushName(ctx, actor, dev, conn.ID, "Name"),
		service.ErrDeviceNotReady)
	require.ErrorIs(t, svc.ChangeAccountAvatar(ctx, actor, dev, conn.ID, service.AccountAvatarUpload{
		MimeType: "image/png", DataBase64: "aGk=",
	}), service.ErrDeviceNotReady)
	require.ErrorIs(t, svc.RemoveAccountAvatar(ctx, actor, dev, conn.ID),
		service.ErrDeviceNotReady)
	_, err = svc.LookupAccountAvatar(ctx, actor, dev, conn.ID, "966500000002", false, false)
	require.ErrorIs(t, err, service.ErrDeviceNotReady)
	_, err = svc.LookupAccountInfo(ctx, actor, dev, conn.ID, "966500000002")
	require.ErrorIs(t, err, service.ErrDeviceNotReady)
	_, err = svc.LookupAccountCheck(ctx, actor, dev, conn.ID, "966500000002")
	require.ErrorIs(t, err, service.ErrDeviceNotReady)
	_, err = svc.LookupBusinessProfile(ctx, actor, dev, conn.ID, "966500000002")
	require.ErrorIs(t, err, service.ErrDeviceNotReady)
	notReady = false

	// Cross-tenant remote device → 404, gateway never answers for B.
	_, err = svc.AccountContacts(env.ctxB, env.sessionB(), dev, conn.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	deletesBefore := avatarDeletes
	require.ErrorIs(t, svc.RemoveAccountAvatar(env.ctxB, env.sessionB(), dev, conn.ID),
		store.ErrNotFound)
	require.Equal(t, deletesBefore, avatarDeletes)
}
