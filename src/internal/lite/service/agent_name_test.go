package service_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Agent name with the message (owner order 2026-12-21): three
// modes, identity always recorded, customer-visible signature
// with dedup, skip, and tenant isolation. Fake gateway only.

func setAgentPolicy(t *testing.T, env *sendEnv, tenantID, raw string) {
	t.Helper()
	require.NoError(t, env.st.SetSetting(context.Background(), tenantID, "agent_name_policy", raw))
}

func addAgent(t *testing.T, env *sendEnv, username, display string) *store.User {
	t.Helper()
	u, err := env.st.CreateUser(context.Background(), &store.User{
		TenantID: &env.tenantA.ID, Username: username, DisplayName: display,
		Role: "agent", PasswordHash: "x", IsActive: true,
	})
	require.NoError(t, err)
	return u
}

func cachedByID(t *testing.T, env *sendEnv, tenantID, deviceID, chatJID, id string) *store.CachedMessage {
	t.Helper()
	row, err := env.st.GetCachedMessage(context.Background(), tenantID, "", deviceID, chatJID, id)
	require.NoError(t, err)
	return row
}

func TestAgentNameInternalDefaultRecordsIdentityPlainText(t *testing.T) {
	env := newSendEnv(t)
	// No policy stored: internal is the default.
	res, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "السلام عليكم", "", "agent-internal-1")
	require.NoError(t, err)
	require.Equal(t, "السلام عليكم", env.sender.lastText.Message, "customer receives the plain message")
	row := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA1, res.MessageID)
	require.Equal(t, "السلام عليكم", row.Content, "stored text is never modified in internal mode")
	require.Equal(t, env.userA.ID, row.AgentUserID)
	require.Equal(t, "Acme Admin", row.AgentDisplayName)
	require.False(t, row.AgentSignatureApplied)

	// The bubble label surfaces through the messages overlay once
	// the gateway echo has landed the row in GOWA's store.
	require.NoError(t, env.ienv.repo.StoreMessage(&domainChatStorage.Message{
		ID: res.MessageID, ChatJID: inboxChatA1, DeviceID: inboxDevA, Sender: inboxDevA,
		Content: "السلام عليكم", Timestamp: time.Now().UTC(), IsFromMe: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}))
	page, err := env.inbox.ListMessages(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.NoError(t, err)
	found := false
	for _, m := range page.Data {
		if m.ID == res.MessageID {
			found = true
			require.Equal(t, "Acme Admin", m.AgentDisplayName)
			require.Equal(t, "السلام عليكم", m.Content)
		}
	}
	require.True(t, found, "sent message must appear in the page")
}

func TestAgentNameOffHidesLabelButRecordsIdentity(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"off","format":"prefix","allow_skip":true}`)
	res, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "agent-off-1")
	require.NoError(t, err)
	require.Equal(t, "hello", env.sender.lastText.Message)
	row := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA1, res.MessageID)
	require.Equal(t, env.userA.ID, row.AgentUserID, "identity recorded even when display is off")
	require.Equal(t, "Acme Admin", row.AgentDisplayName)

	page, err := env.inbox.ListMessages(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.NoError(t, err)
	for _, m := range page.Data {
		require.Empty(t, m.AgentDisplayName, "off mode withholds the label")
	}
}

func TestAgentNameCustomerPrefixDedupAndSwitch(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"prefix","allow_skip":true}`)
	other := addAgent(t, env, "sara", "سارة")

	// First manual message: signed.
	res1, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "السلام عليكم", "", "agent-cust-1")
	require.NoError(t, err)
	require.Equal(t, "*Acme Admin:* السلام عليكم", env.sender.lastText.Message)
	row1 := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA1, res1.MessageID)
	require.True(t, row1.AgentSignatureApplied)
	require.Equal(t, "*Acme Admin:* السلام عليكم", row1.Content)

	// Consecutive message from the same agent: unsigned.
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "أقدر أساعدك إزاي؟", "", "agent-cust-2")
	require.NoError(t, err)
	require.Equal(t, "أقدر أساعدك إزاي؟", env.sender.lastText.Message)

	// A different agent speaks: signed with their name.
	_, err = env.svc.SendText(env.ctxA, other.ID, inboxDevA, inboxChatA1, "", "معاك سارة", "", "agent-cust-3")
	require.NoError(t, err)
	require.Equal(t, "*سارة:* معاك سارة", env.sender.lastText.Message)

	// Customer replies; the same agent's next message signs again.
	now := time.Now().UTC()
	_, err = env.st.UpsertCachedMessages(context.Background(), env.tenantA.ID, []store.CachedMessage{{
		ConnectionID: "", DeviceID: inboxDevA, ChatJID: inboxChatA1, ID: "inbound-after",
		SenderJID: inboxChatA1, Content: "شكرًا", Timestamp: now.Format(time.RFC3339),
		TimestampMs: now.Add(time.Second).UnixMilli(), IsFromMe: false,
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	_, err = env.svc.SendText(env.ctxA, other.ID, inboxDevA, inboxChatA1, "", "العفو", "", "agent-cust-4")
	require.NoError(t, err)
	require.Equal(t, "*سارة:* العفو", env.sender.lastText.Message)

	// Team silence beyond the gap signs again (backdate the last
	// agent row past 30 minutes, no customer reply since).
	_, err = env.st.ExecForTest(context.Background(),
		`UPDATE cached_messages SET timestamp_ms = ? WHERE tenant_id = ? AND agent_user_id > 0`,
		now.Add(-31*time.Minute).UnixMilli(), env.tenantA.ID)
	require.NoError(t, err)
	_, err = env.svc.SendText(env.ctxA, other.ID, inboxDevA, inboxChatA1, "", "لسه معاك", "", "agent-cust-5")
	require.NoError(t, err)
	require.Equal(t, "*سارة:* لسه معاك", env.sender.lastText.Message)
}

func TestAgentNameCustomerSuffixSkipAndSelfSigned(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"suffix","allow_skip":true}`)

	_, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "السلام عليكم", "", "agent-suffix-1")
	require.NoError(t, err)
	require.Equal(t, "السلام عليكم\n— Acme Admin", env.sender.lastText.Message)

	// One-message skip: no signature even though it would sign
	// (different chat, so dedup would otherwise apply).
	_, err = env.svc.SendTextOpts(env.ctxA, env.userA.ID, inboxDevA, inboxChatA2, "", "رسالة رسمية", "", "agent-skip-1", true)
	require.NoError(t, err)
	require.Equal(t, "رسالة رسمية", env.sender.lastText.Message)

	// The agent signed it themselves: never double.
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA2, "", "*Acme Admin:* أهلًا", "", "agent-self-1")
	require.NoError(t, err)
	require.Equal(t, "*Acme Admin:* أهلًا", env.sender.lastText.Message)

	// Skip forbidden by policy: explicit error, nothing sent.
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"suffix","allow_skip":false}`)
	before, _, _ := env.sender.calls()
	_, err = env.svc.SendTextOpts(env.ctxA, env.userA.ID, inboxDevA, inboxChatA2, "", "بدون اسم", "", "agent-skip-2", true)
	require.Error(t, err)
	after, _, _ := env.sender.calls()
	require.Equal(t, before, after)
}

func TestAgentNameReplayNeverDoubleSignsOrResends(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"prefix","allow_skip":true}`)
	res1, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "agent-replay-1")
	require.NoError(t, err)
	require.Equal(t, "*Acme Admin:* hello", env.sender.lastText.Message)
	res2, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "hello", "", "agent-replay-1")
	require.NoError(t, err)
	require.Equal(t, res1.MessageID, res2.MessageID)
	text, _, _ := env.sender.calls()
	require.Equal(t, 1, text, "replay dispatches nothing")
	row := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA1, res1.MessageID)
	require.Equal(t, "*Acme Admin:* hello", row.Content, "exactly one signature")
}

func TestAgentNameMediaCaptionAndEmptyCaption(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"prefix","allow_skip":true}`)
	fh := realFileHeader(t, "photo.png", "image/png", sizedBytes(64, 1))
	res, err := env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "",
		service.MediaUpload{File: fh, Filename: "photo.png", MIMEType: "image/png", Caption: "الصورة المطلوبة"}, "agent-media-1")
	require.NoError(t, err)
	require.Equal(t, "*Acme Admin:* الصورة المطلوبة", env.sender.lastCaption)
	row := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA1, res.MessageID)
	require.True(t, row.AgentSignatureApplied)
	require.Equal(t, env.userA.ID, row.AgentUserID)

	// No caption: none invented, identity still recorded.
	fh2 := realFileHeader(t, "photo2.png", "image/png", sizedBytes(64, 2))
	res2, err := env.svc.SendMedia(env.ctxA, env.userA.ID, inboxDevA, inboxChatA2, "",
		service.MediaUpload{File: fh2, Filename: "photo2.png", MIMEType: "image/png", Caption: ""}, "agent-media-2")
	require.NoError(t, err)
	require.Equal(t, "", env.sender.lastCaption)
	row2 := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA2, res2.MessageID)
	require.Equal(t, "", row2.Content)
	require.Equal(t, env.userA.ID, row2.AgentUserID)
	require.False(t, row2.AgentSignatureApplied)
}

func TestAgentNameForwardAndSystemNeverSigned(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"prefix","allow_skip":true}`)

	res, err := env.svc.ForwardMessage(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "m1",
		inboxDevA, inboxChatA2, "", "hello world", "", "", "agent-fwd-1")
	require.NoError(t, err)
	row := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA2, res.MessageID)
	require.Equal(t, "hello world", row.Content, "forward content is never signed")
	require.Equal(t, env.userA.ID, row.AgentUserID, "who forwarded is recorded")
	require.False(t, row.AgentSignatureApplied)

	// System send (away/rating shape): no identity, no signature.
	res2, err := env.svc.SendSystemText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "رد آلي", "agent-sys-1")
	require.NoError(t, err)
	require.Equal(t, "رد آلي", env.sender.lastText.Message)
	row2 := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA1, res2.MessageID)
	require.Equal(t, int64(0), row2.AgentUserID)
	require.Empty(t, row2.AgentDisplayName)
}

func TestAgentNamePolicyTenantIsolation(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"prefix","allow_skip":true}`)
	// Tenant B has no policy: internal default, plain text, and
	// A's customer mode never leaks into B's sends.
	res, err := env.svc.SendText(env.ctxB, env.userB.ID, inboxDevB, inboxChatB1, "", "hello B", "", "agent-iso-1")
	require.NoError(t, err)
	require.Equal(t, "hello B", env.sender.lastText.Message)
	row := cachedByID(t, env, env.tenantB.ID, inboxDevB, inboxChatB1, res.MessageID)
	require.Equal(t, "Beta Admin", row.AgentDisplayName)
	require.False(t, row.AgentSignatureApplied)
}

func TestAgentNameSnippetStripsSignature(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"prefix","allow_skip":true}`)
	_, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "عرض اليوم", "", "agent-snippet-1")
	require.NoError(t, err)
	chats, err := env.inbox.ListChats(env.ctxA, env.ienv.sessionA(), service.ChatListQuery{})
	require.NoError(t, err)
	found := false
	for _, c := range chats.Data {
		if c.JID == inboxChatA1 {
			found = true
			require.Equal(t, "عرض اليوم", c.LastMessageText, "signature must not swallow the snippet")
		}
	}
	require.True(t, found)
}

func TestAgentNameSettingsService(t *testing.T) {
	env := newSendEnv(t)
	settings := service.NewSettingsService(env.st, env.ienv.gateways, env.ienv.devices)
	caller := env.ienv.sessionA()

	got, err := settings.GetAgentNamePolicy(env.ctxA, caller)
	require.NoError(t, err)
	require.Equal(t, service.AgentNameModeInternal, got.Mode, "internal is the default")
	require.Equal(t, service.AgentNameFormatPrefix, got.Format)
	require.True(t, got.AllowSkip)
	require.Equal(t, "Acme Admin", got.DisplayName)

	mode, format, allow := service.AgentNameModeCustomer, service.AgentNameFormatSuffix, false
	got, err = settings.UpdateAgentNamePolicy(env.ctxA, caller, &mode, &format, &allow)
	require.NoError(t, err)
	require.Equal(t, service.AgentNameModeCustomer, got.Mode)
	require.Equal(t, service.AgentNameFormatSuffix, got.Format)
	require.False(t, got.AllowSkip)

	// Invalid values are a validation error, nothing stored.
	bad := "visible"
	_, err = settings.UpdateAgentNamePolicy(env.ctxA, caller, &bad, nil, nil)
	require.Error(t, err)
	got, err = settings.GetAgentNamePolicy(env.ctxA, caller)
	require.NoError(t, err)
	require.Equal(t, service.AgentNameModeCustomer, got.Mode)

	// Tenant B is unaffected; the super-admin owns no tenant policy.
	gotB, err := settings.GetAgentNamePolicy(env.ctxB, env.ienv.sessionB())
	require.NoError(t, err)
	require.Equal(t, service.AgentNameModeInternal, gotB.Mode)
	_, err = settings.GetAgentNamePolicy(service.WithTenant(context.Background(), "", true), caller)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestAgentNameScheduledSignedAtCreation(t *testing.T) {
	env := newScheduleTestEnv(t, "agentname")
	require.NoError(t, env.st.SetSetting(context.Background(), env.tenant.ID, "agent_name_policy",
		`{"mode":"customer","format":"prefix","allow_skip":true}`))
	resp, err := env.svc.CreateDeviceSchedule(env.ctx, env.adminUser(), "dev-agentname", "",
		futureInput("628123456789", "تذكير بالموعد"), nil)
	require.NoError(t, err)
	require.NotEmpty(t, resp.ScheduleID)
	require.Len(t, env.backend.created, 1)
	require.Equal(t, "*Sched Admin:* تذكير بالموعد", env.backend.created[0].message,
		"scheduled text is signed at creation (execution is inside GOWA, D30)")
	owner, err := env.st.GetScheduleOwnership(context.Background(), env.tenant.ID, "", resp.ScheduleID, "dev-agentname")
	require.NoError(t, err)
	require.Equal(t, env.admin.ID, owner.CreatedByUserID)
	require.Equal(t, "Sched Admin", owner.CreatedByName)

	// Internal mode stores the plain text.
	env2 := newScheduleTestEnv(t, "agentname2")
	_, err = env2.svc.CreateDeviceSchedule(env2.ctx, env2.adminUser(), "dev-agentname2", "",
		futureInput("628123456789", "تذكير"), nil)
	require.NoError(t, err)
	require.Equal(t, "تذكير", env2.backend.created[0].message)
}

// Regression (Instinct blocker on #292): the automatic
// close-rating poll is a system message — it must carry no agent
// identity, while a manual poll records its creator. Away and
// Blast sends likewise record no identity.
func TestAgentNameSystemPollAwayBlastNoIdentity(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"prefix","allow_skip":true}`)

	// Manual poll: creator recorded, question never signed.
	res, err := env.svc.SendPoll(env.ctxA, env.ienv.sessionA(), inboxDevA, inboxChatA1, "",
		"كيف كانت الخدمة؟", []string{"ممتازة", "ضعيفة"}, 1, "agent-poll-manual")
	require.NoError(t, err)
	row := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA1, res.MessageID)
	require.Equal(t, env.userA.ID, row.AgentUserID)
	require.Equal(t, "Acme Admin", row.AgentDisplayName)
	require.Equal(t, "كيف كانت الخدمة؟", row.Content)
	require.False(t, row.AgentSignatureApplied)

	// Automatic close-rating poll (system): no agent identity.
	env.sender.nextID = ""
	res2, err := env.svc.SendSystemPoll(env.ctxA, env.userA.ID, inboxDevA, inboxChatA2, "",
		"قيّم خدمتنا", []string{"5", "4", "3", "2", "1"}, "agent-poll-system")
	require.NoError(t, err)
	row2 := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA2, res2.MessageID)
	require.Equal(t, int64(0), row2.AgentUserID, "system poll must not be attributed to an agent")
	require.Empty(t, row2.AgentDisplayName)
	require.False(t, row2.AgentSignatureApplied)

	// Away reply: no identity, no signature.
	res3, err := env.svc.SendAwayReplyText(env.ctxA, inboxDevA, inboxChatA1, "", "نحن خارج أوقات العمل", "agent-away-1")
	require.NoError(t, err)
	require.Equal(t, "نحن خارج أوقات العمل", env.sender.lastText.Message)
	row3 := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA1, res3.MessageID)
	require.Equal(t, int64(0), row3.AgentUserID)
	require.Empty(t, row3.AgentDisplayName)

	// Blast send: no identity, no signature.
	res4, err := env.svc.SendBlastText(env.ctxA, inboxDevA, inboxChatA1, "", "عرض خاص", "agent-blast-1")
	require.NoError(t, err)
	require.Equal(t, "عرض خاص", env.sender.lastText.Message)
	row4 := cachedByID(t, env, env.tenantA.ID, inboxDevA, inboxChatA1, res4.MessageID)
	require.Equal(t, int64(0), row4.AgentUserID)
	require.Empty(t, row4.AgentDisplayName)
}

// A one-message skip does not consume the signature slot: the
// next consecutive message from the same agent still signs, and
// only then does dedup silence the following ones.
func TestAgentNameSkipDoesNotConsumeSignatureSlot(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"prefix","allow_skip":true}`)
	_, err := env.svc.SendTextOpts(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "رسالة رسمية", "", "agent-skip-first", true)
	require.NoError(t, err)
	require.Equal(t, "رسالة رسمية", env.sender.lastText.Message)
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "السلام عليكم", "", "agent-after-skip")
	require.NoError(t, err)
	require.Equal(t, "*Acme Admin:* السلام عليكم", env.sender.lastText.Message)
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "أقدر أساعدك؟", "", "agent-after-sign")
	require.NoError(t, err)
	require.Equal(t, "أقدر أساعدك؟", env.sender.lastText.Message)
}

// Regression (Instinct retest blocker on d79b1545): signed at
// minute 0, unsigned reply at minute 29, reply at minute 31
// signed again even though team activity was 2 minutes earlier.
// The 30-minute gap runs from the last eligible manual team
// activity, not from the last signed message. Deterministic:
// cached rows are backdated to the exact scenario minutes.
func TestAgentNameGapCountsFromLastTeamActivity(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"prefix","allow_skip":true}`)
	backdate := func(id string, ago time.Duration) {
		t.Helper()
		_, err := env.st.ExecForTest(context.Background(),
			`UPDATE cached_messages SET timestamp_ms = ? WHERE tenant_id = ? AND id = ?`,
			time.Now().UTC().Add(-ago).UnixMilli(), env.tenantA.ID, id)
		require.NoError(t, err)
	}

	// Minute 0: signed.
	res1, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "السلام عليكم", "", "agent-gap-0")
	require.NoError(t, err)
	require.Equal(t, "*Acme Admin:* السلام عليكم", env.sender.lastText.Message)

	// Minute 29: unsigned dedup reply (signed row backdated 29m).
	backdate(res1.MessageID, 29*time.Minute)
	res2, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "أقدر أساعدك؟", "", "agent-gap-29")
	require.NoError(t, err)
	require.Equal(t, "أقدر أساعدك؟", env.sender.lastText.Message)

	// Minute 31: signed row is 31m old but team activity is 2m
	// old — must stay unsigned (the blocker signed here).
	backdate(res1.MessageID, 31*time.Minute)
	backdate(res2.MessageID, 2*time.Minute)
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "لسه معاك", "", "agent-gap-31")
	require.NoError(t, err)
	require.Equal(t, "لسه معاك", env.sender.lastText.Message,
		"gap counts from last team activity (2m), not last signed message (31m)")

	// Real silence: every agent row older than 30m signs again.
	_, err = env.st.ExecForTest(context.Background(),
		`UPDATE cached_messages SET timestamp_ms = ? WHERE tenant_id = ? AND agent_user_id > 0`,
		time.Now().UTC().Add(-31*time.Minute).UnixMilli(), env.tenantA.ID)
	require.NoError(t, err)
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "رجعنا", "", "agent-gap-real")
	require.NoError(t, err)
	require.Equal(t, "*Acme Admin:* رجعنا", env.sender.lastText.Message)
}

// The skip variant of the same blocker: a skipped reply is team
// activity for the silence clock (minute 31 stays unsigned) but
// does not consume an owed signature slot (after a customer
// reply, the next unskipped message still signs).
func TestAgentNameSkipResetsSilenceButNotSlot(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"prefix","allow_skip":true}`)
	backdate := func(id string, ago time.Duration) {
		t.Helper()
		_, err := env.st.ExecForTest(context.Background(),
			`UPDATE cached_messages SET timestamp_ms = ? WHERE tenant_id = ? AND id = ?`,
			time.Now().UTC().Add(-ago).UnixMilli(), env.tenantA.ID, id)
		require.NoError(t, err)
	}

	res1, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "السلام عليكم", "", "agent-skipgap-0")
	require.NoError(t, err)
	require.Equal(t, "*Acme Admin:* السلام عليكم", env.sender.lastText.Message)

	// Minute 29: one-message skip.
	backdate(res1.MessageID, 29*time.Minute)
	res2, err := env.svc.SendTextOpts(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "رسالة رسمية", "", "agent-skipgap-29", true)
	require.NoError(t, err)
	require.Equal(t, "رسالة رسمية", env.sender.lastText.Message)

	// Minute 31: skip was team activity 2m ago — unsigned.
	backdate(res1.MessageID, 31*time.Minute)
	backdate(res2.MessageID, 2*time.Minute)
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "متابعة", "", "agent-skipgap-31")
	require.NoError(t, err)
	require.Equal(t, "متابعة", env.sender.lastText.Message,
		"skip resets the silence clock without consuming the slot")

	// Customer replies; agent skips the first answer; the next
	// unskipped message still signs (slot not consumed).
	now := time.Now().UTC()
	_, err = env.st.UpsertCachedMessages(context.Background(), env.tenantA.ID, []store.CachedMessage{{
		ConnectionID: "", DeviceID: inboxDevA, ChatJID: inboxChatA1, ID: "inbound-skip-slot",
		SenderJID: inboxChatA1, Content: "تمام", Timestamp: now.Format(time.RFC3339),
		TimestampMs: now.Add(time.Second).UnixMilli(), IsFromMe: false,
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	_, err = env.svc.SendTextOpts(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "رد رسمي", "", "agent-skipgap-skip", true)
	require.NoError(t, err)
	require.Equal(t, "رد رسمي", env.sender.lastText.Message)
	_, err = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "العفو", "", "agent-skipgap-after")
	require.NoError(t, err)
	require.Equal(t, "*Acme Admin:* العفو", env.sender.lastText.Message,
		"owed signature survives an intervening skip")
}

// 25 simultaneous first messages from the same agent sign
// exactly once (per-chat lock), and a same-key replay after
// them dispatches nothing.
func TestAgentNameConcurrentFirstMessagesSignOnce(t *testing.T) {
	env := newSendEnv(t)
	setAgentPolicy(t, env, env.tenantA.ID, `{"mode":"customer","format":"prefix","allow_skip":true}`)
	const n = 25
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "",
				fmt.Sprintf("رسالة %d", i), "", fmt.Sprintf("agent-conc-%d", i))
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "send %d", i)
	}
	env.sender.mu.Lock()
	texts := append([]string(nil), env.sender.texts...)
	env.sender.mu.Unlock()
	require.Len(t, texts, n)
	signed := 0
	for _, text := range texts {
		if strings.HasPrefix(text, "*Acme Admin:* ") {
			signed++
		}
	}
	require.Equal(t, 1, signed, "exactly one of 25 concurrent first messages carries the signature")

	// Replay of an existing key: no dispatch, no second signature.
	_, err := env.svc.SendText(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", "رسالة 0", "", "agent-conc-0")
	require.NoError(t, err)
	text, _, _ := env.sender.calls()
	require.Equal(t, n, text, "replay dispatches nothing")
}
