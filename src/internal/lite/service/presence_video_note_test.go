package service_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func TestSendChatPresenceRecordingAndStop(t *testing.T) {
	env := newSendEnv(t)
	require.NoError(t, env.svc.SendChatPresence(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "recording"))
	require.Equal(t, 1, env.sender.presenceCalls)
	require.Equal(t, "recording", env.sender.lastPresence.Action)
	require.Equal(t, inboxChatA1, env.sender.lastPresence.Phone)
	require.NoError(t, env.svc.SendChatPresence(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "stop"))
	require.Equal(t, 2, env.sender.presenceCalls)

	err := env.svc.SendChatPresence(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "dancing")
	var vErr *service.ValidationError
	require.ErrorAs(t, err, &vErr)
	require.Equal(t, 2, env.sender.presenceCalls)

	// Cross-tenant device is a 404 and never reaches the sender.
	err = env.svc.SendChatPresence(env.ctxB, env.userB.ID, inboxDevA, inboxChatA1, "", "recording")
	require.True(t, errors.Is(err, store.ErrNotFound), "got %v", err)
	require.Equal(t, 2, env.sender.presenceCalls)

	// Newsletter/status are not presence targets.
	err = env.svc.SendChatPresence(env.ctxA, env.userA.ID, inboxDevA, "123@newsletter", "", "recording")
	require.ErrorAs(t, err, &vErr)
	require.Equal(t, 2, env.sender.presenceCalls)
}

func TestSendChatPresenceNewChatNeedsCreateButStopDoesNot(t *testing.T) {
	env := newSendEnv(t)
	// Write-only custom role: chats:write without chats:create.
	user, _ := chatsCreateUsers(t, env)
	newChat := "966500000099@s.whatsapp.net"
	err := env.svc.SendChatPresence(env.ctxA, user.ID, inboxDevA, newChat, "", "recording")
	require.ErrorContains(t, err, "chats:create permission")
	require.Equal(t, 0, env.sender.presenceCalls)
	// Stop always clears, even for a never-contacted chat.
	require.NoError(t, env.svc.SendChatPresence(env.ctxA, user.ID, inboxDevA, newChat, "", "stop"))
	require.Equal(t, 1, env.sender.presenceCalls)
}

func TestSendVideoNoteValidationAndIdempotencyBinding(t *testing.T) {
	env := newSendEnv(t)
	video := realFileHeader(t, "note.mp4", "video/mp4", sizedBytes(64, 7))
	res, err := env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", service.MediaUpload{
		File: video, Filename: "note.mp4", MIMEType: "video/mp4", AsNote: true,
	}, "video-note-1")
	require.NoError(t, err)
	require.Equal(t, "video", env.sender.mediaKind)
	require.True(t, env.sender.lastVideo.AsNote)
	require.Equal(t, "", env.sender.lastVideo.Caption)
	row := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA1, res.MessageID)
	require.Equal(t, "video", row.MediaType)
	require.Equal(t, "", row.Content)

	// Same key + same file WITHOUT as_note is different content.
	_, err = env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", service.MediaUpload{
		File: video, Filename: "note.mp4", MIMEType: "video/mp4",
	}, "video-note-1")
	require.Error(t, err)
	_, media, _ := env.sender.calls()
	require.Equal(t, 1, media)

	// Caption and non-video are refused before dispatch.
	_, err = env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", service.MediaUpload{
		File: video, Filename: "note.mp4", MIMEType: "video/mp4", Caption: "hi", AsNote: true,
	}, "video-note-2")
	var vErr *service.ValidationError
	require.ErrorAs(t, err, &vErr)
	img := realFileHeader(t, "x.png", "image/png", sizedBytes(64, 8))
	_, err = env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", service.MediaUpload{
		File: img, Filename: "x.png", MIMEType: "image/png", AsNote: true,
	}, "video-note-3")
	require.ErrorAs(t, err, &vErr)
	_, media, _ = env.sender.calls()
	require.Equal(t, 1, media)

	// Status/newsletter refused by the unsuitable-chat gate.
	_, err = env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, "status@broadcast", "", service.MediaUpload{
		File: video, Filename: "note.mp4", MIMEType: "video/mp4", AsNote: true,
	}, "video-note-4")
	require.ErrorAs(t, err, &vErr)
}

func TestPresenceAndVideoNoteRemoteGateway(t *testing.T) {
	env := newSendEnv(t)
	var presenceBody map[string]any
	var videoForm map[string]string
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_in",
				"jid": grantRemote, "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	mux.HandleFunc("/send/chat-presence", func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&presenceBody))
		writeGowaEnvelope(w, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("/send/video", func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseMultipartForm(1<<20))
		videoForm = map[string]string{}
		for k, vs := range r.MultipartForm.Value {
			if len(vs) > 0 {
				videoForm[k] = vs[0]
			}
		}
		writeGowaEnvelope(w, map[string]any{"message_id": "remote-note", "status": "sent"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := env.ienv.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(env.ctxA, grantRemote, env.tenantA.ID, "Remote 1"))
	_, err = env.devices.ListUnifiedAccounts(env.ctxA, &store.SessionUser{})
	require.NoError(t, err)

	require.NoError(t, env.svc.SendChatPresence(env.ctxA, env.userA.ID, grantRemote, inboxChatA1, conn.ID, "recording"))
	require.Equal(t, "recording", presenceBody["action"])
	require.Equal(t, inboxChatA1, presenceBody["phone"])

	video := realFileHeader(t, "note.mp4", "video/mp4", sizedBytes(64, 9))
	_, err = env.svc.SendMedia(env.ctxA, env.userA.ID, grantRemote, inboxChatA1, conn.ID, service.MediaUpload{
		File: video, Filename: "note.mp4", MIMEType: "video/mp4", AsNote: true,
	}, "remote-video-note-1")
	require.NoError(t, err)
	require.Equal(t, "true", videoForm["as_note"])
	_, hasCaption := videoForm["caption"]
	require.False(t, hasCaption)
}
