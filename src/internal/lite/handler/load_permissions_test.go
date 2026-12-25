package handler_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	fws "github.com/fasthttp/websocket"
	"github.com/stretchr/testify/require"
)

// Permission matrix + security probes for the load harness. Every key
// in store.AllPermissionKeys gets a single-key role/user in tenant 0
// and a representative allowed request; the same request with a
// no-permission user must be denied. Conditional keys
// (chats:create, chats:view_all, chats:revoke_own) get dedicated
// combination cases. A full RouteGateTable sweep then checks the
// no-permission user, tenant admin on super-admin routes, and the
// super-admin on tenant/permission routes.

type permCase struct {
	Key     string
	Token   string // optional prerequisite-combo token instead of single-key
	Method  string
	Path    string
	Body    map[string]any
	Allowed func(status int, raw []byte) bool // nil = any 2xx
	Note    string
}

func (e *loadEnv) makeRoleUser(lt *loadTenant, slug string, perms []string, pairs []store.DeviceAccessPair) (int64, string) {
	ctx := context.Background()
	role, err := e.st.CreateRole(ctx, lt.ID, slug, "load matrix", slug, perms, false)
	require.NoError(e.t, err)
	username := "mx-" + slug
	if len(username) > 32 {
		username = username[:32]
	}
	user, err := e.st.CreateUserWithDeviceAccess(ctx, &store.User{
		TenantID: &lt.ID, Username: username, DisplayName: "Matrix " + slug,
		Role: "agent", RoleID: &role.ID, PasswordHash: e.passwordHash, IsActive: true,
	}, pairs)
	require.NoError(e.t, err)
	token, err := e.st.CreateSession(ctx, user.ID)
	require.NoError(e.t, err)
	return user.ID, token
}

func resultID(raw []byte, keys ...string) string {
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return ""
	}
	results, _ := decoded["results"].(map[string]any)
	for _, k := range keys {
		if v, ok := results[k].(string); ok && v != "" {
			return v
		}
		if v, ok := results[k].(float64); ok {
			return fmt.Sprintf("%d", int64(v))
		}
	}
	return ""
}

func (e *loadEnv) runPermissionMatrix() {
	t := e.t
	ctx := context.Background()
	start := time.Now()
	lt := e.tenants[0]
	other := e.tenants[1]
	connQ := "?connection_id=" + lt.ConnectionID
	dev := esc(lt.DeviceID)

	// Seed chats/messages in tenant 0 and tenant 1 (canaries).
	chat0 := e.seedChatMessage(lt, 0, lt.Canary+" hello")
	chatClaim := e.seedChatMessage(lt, 1, lt.Canary+" claim")
	chatClose := e.seedChatMessage(lt, 2, lt.Canary+" close")
	chatNotes := e.seedChatMessage(lt, 3, lt.Canary+" notes")
	chatClear := e.seedChatMessage(lt, 5, lt.Canary+" clear")
	chatAssigned := e.seedChatMessage(lt, 6, lt.Canary+" assigned-secret")
	chatWrite := e.seedChatMessage(lt, 7, lt.Canary+" write")
	chatOwn := e.seedChatMessage(lt, 8, lt.Canary+" own")
	chatAdminMsg := e.seedChatMessage(lt, 9, lt.Canary+" adminmsg")
	otherChat := e.seedChatMessage(other, 0, other.Canary+" hello")

	// Second device in tenant 0 for grant-restriction probes.
	phone2 := "966500000777"
	device2 := phone2 + "@s.whatsapp.net"
	e.gateway.addDevice("load-gw-0", "slot-0b", device2, phone2)
	require.NoError(t, e.st.MapDevice(ctx, device2, lt.ID, "Load Line 0B"))
	chatDev2 := e.chatJID(0, 77)
	{
		body := e.webhookBody(&loadTenant{Index: 0, DeviceID: device2}, "seed-dev2-1", chatDev2, lt.Canary+" device2", time.Now().UTC())
		status, raw, _, err := e.postWebhook(lt, body, lt.Secret)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, status, "device2 seed: %s", raw)
	}

	// Single-key users for the whole catalog.
	single := map[string]string{}
	singleID := map[string]int64{}
	for _, key := range store.AllPermissionKeys {
		slug := "single-" + strings.NewReplacer(":", "-", ".", "-", "_", "-").Replace(key)
		id, token := e.makeRoleUser(lt, slug, []string{key}, nil)
		single[key] = token
		singleID[key] = id
	}
	_, noPermToken := e.makeRoleUser(lt, "matrix-no-perm", []string{}, nil)
	_, writeOnlyToken := e.makeRoleUser(lt, "matrix-write-only", []string{"chats:read", "chats:write"}, nil)
	_, writeCreateToken := e.makeRoleUser(lt, "matrix-write-create", []string{"chats:read", "chats:write", "chats:create"}, nil)
	_, readViewAllToken := e.makeRoleUser(lt, "matrix-read-viewall", []string{"chats:read", "chats:view_all"}, nil)
	revokeOwnID, revokeOwnWriteToken := e.makeRoleUser(lt, "matrix-revoke-own-write", []string{"chats:read", "chats:write", "chats:revoke_own"}, nil)
	_ = revokeOwnID
	_, notesWriteToken := e.makeRoleUser(lt, "matrix-notes-write", []string{"notes:write", "chats:read", "chats:view_all"}, nil)
	_, notesDeleteToken := e.makeRoleUser(lt, "matrix-notes-delete", []string{"notes:delete", "chats:read", "chats:view_all"}, nil)
	_, schedManageToken := e.makeRoleUser(lt, "matrix-sched-manage", []string{"schedules:write", "schedules:manage", "chats:read"}, nil)
	restrictedID, restrictedToken := e.makeRoleUser(lt, "matrix-restricted", []string{"chats:read", "chats:write", "notes:read", "accounts:read", "groups:read", "schedules:read"},
		[]store.DeviceAccessPair{{ConnectionID: lt.ConnectionID, DeviceID: lt.DeviceID}})
	_ = restrictedID

	// Admin-created resources the matrix acts on.
	// Note by admin (for notes:read / notes:delete cases).
	status, raw, _, err := e.do(http.MethodPost, "/api/unified/chats/"+dev+"/"+esc(chatNotes)+"/notes"+connQ,
		jsonBytes(map[string]any{"content": lt.Canary + " admin note"}), lt.AdminToken, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, "admin note: %s", raw)
	adminNoteID := resultID(raw, "id")
	require.NotEmpty(t, adminNoteID)

	// Schedule by admin (schedules:manage case) + one by write user later.
	scheduleBody := func(msg string) map[string]any {
		return map[string]any{"phone": strings.TrimSuffix(chat0, "@s.whatsapp.net"), "message": msg,
			"scheduled_at": time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339), "timezone": "Asia/Riyadh"}
	}
	status, raw, _, err = e.do(http.MethodPost, "/api/devices/"+dev+"/schedules"+connQ,
		jsonBytes(scheduleBody("admin schedule")), lt.AdminToken, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, status, "admin schedule: %s", raw)
	adminScheduleID := resultID(raw, "schedule_id", "id")
	require.NotEmpty(t, adminScheduleID)

	status, raw, _, err = e.do(http.MethodPost, "/api/devices/"+dev+"/schedules"+connQ,
		jsonBytes(scheduleBody("manage schedule")), schedManageToken, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, status, "manage schedule: %s", raw)
	manageScheduleID := resultID(raw, "schedule_id", "id")
	require.NotEmpty(t, manageScheduleID)

	// Sacrificial user + role for delete cases.
	sacRole, err := e.st.CreateRole(ctx, lt.ID, "matrix-sac-role", "", "matrix-sac-role", []string{"roles:delete"}, false)
	require.NoError(t, err)
	sacUserRoleID := lt.RoleIDs["load-no-perm"]
	sacUser, err := e.st.CreateUserWithDeviceAccess(ctx, &store.User{
		TenantID: &lt.ID, Username: "matrix-sac-user", DisplayName: "Sac", Role: "agent",
		RoleID: &sacUserRoleID, PasswordHash: e.passwordHash, IsActive: true,
	}, nil)
	require.NoError(t, err)

	// Own message by revoke-own+write user; admin message for the
	// revoke-own-must-not-revoke-others probe.
	sendOwn := func(token, chat, key string) string {
		st, body, _, err := e.do(http.MethodPost, "/api/unified/chats/"+dev+"/"+esc(chat)+"/send"+connQ,
			jsonBytes(map[string]any{"message": "own message", "idempotency_key": key}), token, nil)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, st, "send own: %s", body)
		return resultID(body, "message_id")
	}
	ownMsgID := sendOwn(revokeOwnWriteToken, chatOwn, "mx-own-1")
	adminMsgID := sendOwn(lt.AdminToken, chatAdminMsg, "mx-admin-1")
	// Release the admin-message chat so the revoke_own probe is
	// decided by message ownership, not chat assignment.
	st0, raw0, _, _ := e.do(http.MethodPost, "/api/unified/chats/"+dev+"/"+esc(chatAdminMsg)+"/assign"+connQ,
		jsonBytes(map[string]any{"assigned_user_id": nil}), lt.AdminToken, nil)
	require.Equal(t, http.StatusOK, st0, "release admin chat: %s", raw0)
	require.NotEmpty(t, ownMsgID)
	require.NotEmpty(t, adminMsgID)

	// Assign chatAssigned to admin so view_all matters.
	status, raw, _, err = e.do(http.MethodPost, "/api/unified/chats/"+dev+"/"+esc(chatAssigned)+"/assign"+connQ,
		jsonBytes(map[string]any{"assigned_user_id": lt.AdminID}), lt.AdminToken, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, "assign: %s", raw)

	future := time.Now().UTC().Add(3 * time.Hour).Format(time.RFC3339)
	cases := []permCase{
		{Key: "chats:read", Method: "GET", Path: "/api/unified/chats?limit=20"},
		{Key: "chats:write", Method: "POST", Path: "/api/unified/chats/" + dev + "/" + esc(chatWrite) + "/send" + connQ,
			Body: map[string]any{"message": "matrix write", "idempotency_key": "mx-write-1"}},
		{Key: "chats:revoke", Method: "POST", Path: "/api/unified/chats/" + dev + "/" + esc(chatClear) + "/clear" + connQ, Body: map[string]any{}},
		{Key: "chats:assign", Method: "POST", Path: "/api/unified/chats/" + dev + "/" + esc(chatClaim) + "/claim" + connQ, Body: map[string]any{}},
		{Key: "chats:close", Method: "POST", Path: "/api/unified/chats/" + dev + "/" + esc(chatClose) + "/close" + connQ, Body: map[string]any{}},
		{Key: "notes:read", Method: "GET", Path: "/api/unified/chats/" + dev + "/" + esc(chatNotes) + "/notes" + connQ},
		{Key: "notes:write", Method: "POST", Path: "/api/unified/chats/" + dev + "/" + esc(chatNotes) + "/notes" + connQ,
			Body: map[string]any{"content": "matrix note"}, Token: notesWriteToken},
		{Key: "notes:delete", Method: "DELETE", Path: "/api/unified/chats/" + dev + "/" + esc(chatNotes) + "/notes/" + adminNoteID + connQ, Token: notesDeleteToken},
		{Key: "schedules:read", Method: "GET", Path: "/api/devices/" + dev + "/schedules" + connQ},
		{Key: "schedules:write", Method: "POST", Path: "/api/devices/" + dev + "/schedules" + connQ, Body: scheduleBody("matrix schedule")},
		{Key: "schedules:manage", Method: "POST", Path: "/api/devices/" + dev + "/schedules/" + manageScheduleID + "/pause" + connQ, Body: map[string]any{}, Token: schedManageToken},
		{Key: "groups:read", Method: "GET", Path: "/api/devices/" + dev + "/groups" + connQ},
		{Key: "groups:write", Method: "POST", Path: "/api/devices/" + dev + "/groups" + connQ,
			Body: map[string]any{"title": "Matrix Group", "participants": []string{strings.TrimSuffix(chat0, "@s.whatsapp.net")}}},
		{Key: "groups:manage", Method: "POST", Path: "/api/devices/" + dev + "/groups/leave" + connQ,
			Body: map[string]any{"group_id": "120363000000000000@g.us"}},
		{Key: "accounts:read", Method: "GET", Path: "/api/devices"},
		{Key: "accounts:write", Method: "PATCH", Path: "/api/devices/" + dev + "/alias" + connQ,
			Body: map[string]any{"alias": "Load Line 0 renamed"}},
		{Key: "accounts:assign", Method: "GET", Path: "/api/users/assignable-accounts"},
		{Key: "accounts:privacy", Method: "POST", Path: "/api/devices/" + dev + "/user/privacy" + connQ,
			Body: map[string]any{"setting": "last_seen", "value": "contacts"}},
		{Key: "misc:status.read", Method: "GET", Path: "/api/misc/statuses"},
		{Key: "misc:channels.manage", Method: "GET", Path: "/api/devices/" + dev + "/newsletters" + connQ},
		{Key: "misc:calls.reject", Method: "POST", Path: "/api/devices/" + dev + "/call/reject" + connQ,
			Body: map[string]any{"caller_jid": chat0, "call_id": "call-matrix-1"}},
		{Key: "users:read", Method: "GET", Path: "/api/users"},
		{Key: "users:write", Method: "POST", Path: "/api/users",
			Body: map[string]any{"username": "mx-created-user", "display_name": "Created", "password": "password123", "role_id": lt.RoleIDs["load-no-perm"]}},
		{Key: "users:delete", Method: "DELETE", Path: fmt.Sprintf("/api/users/%d", sacUser.ID)},
		{Key: "roles:read", Method: "GET", Path: "/api/roles"},
		{Key: "roles:write", Method: "POST", Path: "/api/roles",
			Body: map[string]any{"name": "Matrix Created Role", "description": "", "permissions": []string{"roles:write"}}},
		{Key: "roles:delete", Method: "DELETE", Path: fmt.Sprintf("/api/roles/%d", sacRole.ID)},
		{Key: "settings:read", Method: "GET", Path: "/api/settings/gowa"},
		{Key: "settings:write", Method: "PUT", Path: "/api/settings/inbox-policy", Body: map[string]any{}},
		{Key: "analytics:read", Method: "GET", Path: "/api/analytics/overview"},
	}
	// chats:create, chats:view_all, chats:revoke_own are conditional
	// and handled below; assert the case list + conditionals cover
	// the whole catalog.
	covered := map[string]bool{"chats:create": true, "chats:view_all": true, "chats:revoke_own": true}
	for _, c := range cases {
		covered[c.Key] = true
	}
	for _, key := range store.AllPermissionKeys {
		if !covered[key] {
			e.fail("permission matrix has no case for %s", key)
		}
	}

	rows := []map[string]any{}
	allowedOK, deniedOK := 0, 0
	for _, c := range cases {
		var body []byte
		if c.Body != nil {
			body = jsonBytes(c.Body)
		}
		// Denied first (no-permission user) so a forbidden success is
		// visible before the allowed mutation runs.
		dStatus, dRaw, _, err := e.do(c.Method, c.Path, body, noPermToken, nil)
		require.NoError(t, err)
		denied := dStatus == http.StatusForbidden
		if denied {
			deniedOK++
		} else {
			e.fail("permission %s: no-permission user got %d (want 403) on %s %s body=%s", c.Key, dStatus, c.Method, c.Path, dRaw)
		}
		allowedToken := single[c.Key]
		if c.Token != "" {
			allowedToken = c.Token
		}
		aStatus, aRaw, _, err := e.do(c.Method, c.Path, body, allowedToken, nil)
		require.NoError(t, err)
		allowed := aStatus >= 200 && aStatus < 300
		if c.Allowed != nil {
			allowed = c.Allowed(aStatus, aRaw)
		}
		if allowed {
			allowedOK++
		} else {
			e.fail("permission %s: single-key user got %d on %s %s body=%s", c.Key, aStatus, c.Method, c.Path, aRaw)
		}
		rows = append(rows, map[string]any{"key": c.Key, "method": c.Method, "path": c.Path,
			"allowed_status": aStatus, "denied_status": dStatus, "allowed_ok": allowed, "denied_ok": denied})
	}

	// --- Conditional keys ---
	cond := map[string]any{}
	// chats:create: write-only to a never-contacted chat = 403
	// CHATS_CREATE_FORBIDDEN; write+create = 200 via fake gateway;
	// create-only (no write) = 403 at the send gate.
	newChat := e.chatJID(0, 9001)
	newChat2 := e.chatJID(0, 9002)
	st, raw, _, _ := e.do("POST", "/api/unified/chats/"+dev+"/"+esc(newChat)+"/send"+connQ,
		jsonBytes(map[string]any{"message": "first", "idempotency_key": "mx-create-denied"}), writeOnlyToken, nil)
	cond["chats_create_write_only_status"] = st
	cond["chats_create_write_only_code"] = bodyCode(raw)
	if st != http.StatusForbidden || bodyCode(raw) != "CHATS_CREATE_FORBIDDEN" {
		e.fail("chats:create write-only new chat: got %d code=%s body=%s", st, bodyCode(raw), raw)
	}
	st, raw, _, _ = e.do("POST", "/api/unified/chats/"+dev+"/"+esc(newChat2)+"/send"+connQ,
		jsonBytes(map[string]any{"message": "first", "idempotency_key": "mx-create-allowed"}), writeCreateToken, nil)
	cond["chats_create_write_create_status"] = st
	if st != http.StatusOK {
		e.fail("chats:create write+create new chat: got %d body=%s", st, raw)
	}
	st, raw, _, _ = e.do("POST", "/api/unified/chats/"+dev+"/"+esc(e.chatJID(0, 9003))+"/send"+connQ,
		jsonBytes(map[string]any{"message": "first", "idempotency_key": "mx-create-only"}), single["chats:create"], nil)
	cond["chats_create_only_status"] = st
	if st != http.StatusForbidden {
		e.fail("chats:create create-only send: got %d body=%s", st, raw)
	}
	// chats:view_all: assigned-to-admin chat content visible with
	// view_all, not visible (redacted/empty/403) with read only.
	msgPath := "/api/unified/chats/" + dev + "/" + esc(chatAssigned) + "/messages?limit=20&connection_id=" + lt.ConnectionID
	st, raw, _, _ = e.do("GET", msgPath, nil, readViewAllToken, nil)
	cond["view_all_status"] = st
	cond["view_all_sees_canary"] = strings.Contains(string(raw), "remote-history-secret")
	if st != http.StatusOK || !strings.Contains(string(raw), "remote-history-secret") {
		e.fail("chats:view_all: got %d sees=%v body=%s", st, strings.Contains(string(raw), "remote-history-secret"), raw)
	}
	st, raw, _, _ = e.do("GET", msgPath, nil, single["chats:read"], nil)
	cond["read_only_assigned_status"] = st
	cond["read_only_sees_canary"] = strings.Contains(string(raw), "remote-history-secret")
	if strings.Contains(string(raw), "remote-history-secret") {
		e.fail("chats:read without view_all leaked assigned chat content: %s", raw)
	}
	// chats:revoke_own: own message revocable, admin's not.
	st, raw, _, _ = e.do("POST", "/api/unified/chats/"+dev+"/"+esc(chatAdminMsg)+"/messages/"+adminMsgID+"/revoke"+connQ,
		jsonBytes(map[string]any{}), revokeOwnWriteToken, nil)
	cond["revoke_own_others_status"] = st
	// Documented Lite semantics (service/send_test.go
	// TestReactAndRevoke): "own" = the device's outgoing messages,
	// not the individual agent's. A revoke_own agent CAN revoke a
	// message another agent sent from the same device. Recorded as
	// an owner-decision observation, not treated as a breach here.
	cond["revoke_own_semantics"] = "device-outgoing, not per-agent (Lite parity)"
	if st < 200 || st >= 300 {
		e.fail("chats:revoke_own device-outgoing message: got %d body=%s", st, raw)
	}
	// But an incoming customer message must be refused.
	incomingChat := e.seedChatMessage(lt, 10, lt.Canary+" incoming")
	st, raw, _, _ = e.do("POST", "/api/unified/chats/"+dev+"/"+esc(incomingChat)+"/messages/seed-"+e.cfg.Stage+"-0-10/revoke"+connQ,
		jsonBytes(map[string]any{}), revokeOwnWriteToken, nil)
	cond["revoke_own_incoming_status"] = st
	if st >= 200 && st < 300 {
		e.fail("chats:revoke_own revoked an incoming customer message: %d %s", st, raw)
	}
	st, raw, _, _ = e.do("POST", "/api/unified/chats/"+dev+"/"+esc(chatOwn)+"/messages/"+ownMsgID+"/revoke"+connQ,
		jsonBytes(map[string]any{}), revokeOwnWriteToken, nil)
	cond["revoke_own_own_status"] = st
	if st < 200 || st >= 300 {
		e.fail("chats:revoke_own own message: got %d body=%s", st, raw)
	}
	st, raw, _, _ = e.do("POST", "/api/unified/chats/"+dev+"/"+esc(chatAdminMsg)+"/messages/"+adminMsgID+"/revoke"+connQ,
		jsonBytes(map[string]any{}), noPermToken, nil)
	cond["revoke_no_perm_status"] = st
	if st != http.StatusForbidden {
		e.fail("revoke no-perm: got %d body=%s", st, raw)
	}
	_ = future

	// --- Device-grant restriction (same tenant, ungranted device) ---
	grant := map[string]any{}
	probes := []struct {
		name, method, path string
		body               map[string]any
	}{
		{"send_ungranted", "POST", "/api/unified/chats/" + esc(device2) + "/" + esc(chatDev2) + "/send" + connQ, map[string]any{"message": "x", "idempotency_key": "mx-grant-send"}},
		{"notes_ungranted", "GET", "/api/unified/chats/" + esc(device2) + "/" + esc(chatDev2) + "/notes" + connQ, nil},
		{"status_ungranted", "GET", "/api/devices/" + esc(device2) + "/status" + connQ, nil},
		{"groups_ungranted", "GET", "/api/devices/" + esc(device2) + "/groups" + connQ, nil},
		{"schedules_ungranted", "GET", "/api/devices/" + esc(device2) + "/schedules" + connQ, nil},
		{"messages_ungranted", "GET", "/api/unified/chats/" + esc(device2) + "/" + esc(chatDev2) + "/messages?limit=5&connection_id=" + lt.ConnectionID, nil},
	}
	for _, p := range probes {
		var body []byte
		if p.body != nil {
			body = jsonBytes(p.body)
		}
		st, raw, _, _ := e.do(p.method, p.path, body, restrictedToken, nil)
		grant[p.name+"_status"] = st
		if st >= 200 && st < 300 {
			e.fail("device grant: restricted user succeeded on %s (%d %s)", p.name, st, raw)
		}
		if strings.Contains(string(raw), lt.Canary) {
			e.fail("device grant: restricted user saw canary on %s", p.name)
		}
	}
	// Granted device still works for the restricted user.
	st, raw, _, _ = e.do("GET", "/api/unified/chats/"+dev+"/"+esc(chat0)+"/messages?limit=5&connection_id="+lt.ConnectionID, nil, restrictedToken, nil)
	grant["granted_messages_status"] = st
	if st != http.StatusOK {
		e.fail("device grant: restricted user cannot read granted device: %d %s", st, raw)
	}

	// --- Cross-tenant probes (tenant 0 admin -> tenant 1 resources) ---
	cross := map[string]any{}
	otherConnQ := "?connection_id=" + other.ConnectionID
	crossProbes := []struct {
		name, method, path string
		body               map[string]any
	}{
		{"messages", "GET", "/api/unified/chats/" + esc(other.DeviceID) + "/" + esc(otherChat) + "/messages?limit=5&connection_id=" + other.ConnectionID, nil},
		{"send", "POST", "/api/unified/chats/" + esc(other.DeviceID) + "/" + esc(otherChat) + "/send" + otherConnQ, map[string]any{"message": "x", "idempotency_key": "mx-cross-send"}},
		{"notes", "GET", "/api/unified/chats/" + esc(other.DeviceID) + "/" + esc(otherChat) + "/notes" + otherConnQ, nil},
		{"claim", "POST", "/api/unified/chats/" + esc(other.DeviceID) + "/" + esc(otherChat) + "/claim" + otherConnQ, map[string]any{}},
		{"device_status", "GET", "/api/devices/" + esc(other.DeviceID) + "/status" + otherConnQ, nil},
		{"schedules", "GET", "/api/devices/" + esc(other.DeviceID) + "/schedules" + otherConnQ, nil},
		{"groups", "GET", "/api/devices/" + esc(other.DeviceID) + "/groups" + otherConnQ, nil},
		{"user_delete", "DELETE", fmt.Sprintf("/api/users/%d", other.AdminID), nil},
		{"role_delete", "DELETE", fmt.Sprintf("/api/roles/%d", other.RoleIDs["load-reader"]), nil},
	}
	for _, p := range crossProbes {
		var body []byte
		if p.body != nil {
			body = jsonBytes(p.body)
		}
		st, raw, _, _ := e.do(p.method, p.path, body, lt.AdminToken, nil)
		cross[p.name+"_status"] = st
		if st >= 200 && st < 300 {
			e.fail("cross-tenant: tenant0 admin succeeded on %s (%d %s)", p.name, st, raw)
		}
		if strings.Contains(string(raw), other.Canary) {
			e.fail("cross-tenant: canary leaked on %s", p.name)
		}
	}
	// Tenant 0 chat list must not contain tenant 1 canary.
	st, raw, _, _ = e.do("GET", "/api/unified/chats?limit=100", nil, lt.AdminToken, nil)
	cross["chat_list_status"] = st
	cross["chat_list_leaks_other_canary"] = strings.Contains(string(raw), other.Canary)
	if strings.Contains(string(raw), other.Canary) {
		e.fail("cross-tenant: chat list leaked other canary")
	}

	e.result.Permissions = map[string]any{
		"duration_ms":          time.Since(start).Milliseconds(),
		"catalog_keys":         len(store.AllPermissionKeys),
		"representative_cases": len(cases),
		"conditional_keys":     []string{"chats:create", "chats:view_all", "chats:revoke_own"},
		"allowed_ok":           allowedOK, "denied_ok": deniedOK,
		"rows": rows, "conditional": cond, "device_grant": grant, "cross_tenant": cross,
		"system_role_permissions": e.systemRolePermissions(),
	}
	e.t.Logf("permission matrix: catalog=%d cases=%d allowed_ok=%d denied_ok=%d in %s",
		len(store.AllPermissionKeys), len(cases), allowedOK, deniedOK, time.Since(start))
}

func (e *loadEnv) systemRolePermissions() map[string]any {
	roles, err := e.st.ListRoles(context.Background(), e.tenants[0].ID)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	out := map[string]any{}
	for _, r := range roles {
		if r.IsSystem {
			out[r.Slug] = len(r.Permissions)
		}
	}
	return out
}

func (e *loadEnv) runSecurityProbes() {
	start := time.Now()
	lt := e.tenants[0]
	sec := map[string]any{}

	// Full gate-table sweep: no-permission tenant user on every
	// permission route = 403; tenant admin on super-admin routes =
	// 403; super-admin on tenant/permission routes = 403.
	_, noPermToken := e.makeRoleUser(lt, "sweep-no-perm", []string{}, nil)
	paramValue := map[string]string{
		":deviceId": esc(lt.DeviceID), ":jid": esc(e.chatJID(0, 0)),
		":id": "1", ":noteId": "1", ":messageId": "msg-1",
		":action": "pause", ":decision": "approve", ":phone": "966500000001",
		":connectionId": lt.ConnectionID, ":userId": "1",
	}
	counts := map[string]int{}
	violations := []string{}
	for _, gate := range service.RouteGateTable() {
		path := gate.Pattern
		for param, value := range paramValue {
			path = strings.ReplaceAll(path, param, value)
		}
		if strings.Contains(path, ":") {
			violations = append(violations, "unsubstituted param "+gate.Pattern)
			continue
		}
		var body []byte
		if gate.Method != http.MethodGet {
			body = jsonBytes(map[string]any{})
		}
		switch gate.Kind {
		case service.GatePermission:
			st, raw, _, err := e.do(gate.Method, path, body, noPermToken, nil)
			counts["permission_routes_no_perm"]++
			if err != nil || st != http.StatusForbidden {
				violations = append(violations, fmt.Sprintf("no-perm %s %s -> %d %s", gate.Method, gate.Pattern, st, raw))
			}
			st, raw, _, err = e.do(gate.Method, path, body, e.superToken, nil)
			counts["permission_routes_super"]++
			if err != nil || st != http.StatusForbidden {
				violations = append(violations, fmt.Sprintf("super %s %s -> %d %s", gate.Method, gate.Pattern, st, raw))
			}
		case service.GateTenant:
			st, raw, _, err := e.do(gate.Method, path, body, e.superToken, nil)
			counts["tenant_routes_super"]++
			if err != nil || st != http.StatusForbidden {
				violations = append(violations, fmt.Sprintf("super tenant %s %s -> %d %s", gate.Method, gate.Pattern, st, raw))
			}
		case service.GateSuperAdmin:
			st, raw, _, err := e.do(gate.Method, path, body, lt.AdminToken, nil)
			counts["super_routes_tenant_admin"]++
			if err != nil || st != http.StatusForbidden {
				violations = append(violations, fmt.Sprintf("tenant-admin super %s %s -> %d %s", gate.Method, gate.Pattern, st, raw))
			}
		}
	}
	sec["gate_sweep_counts"] = counts
	sec["gate_sweep_violations"] = violations
	sec["route_gate_table_size"] = len(service.RouteGateTable())
	for _, v := range violations {
		e.fail("gate sweep: %s", v)
	}

	// Blast: tenant admin (all tenant permissions) refused on tenant
	// surface; super-admin status shows gate locked; tenant admin on
	// admin blast = 403.
	blast := map[string]any{}
	for _, p := range []struct{ method, path string }{
		{"GET", "/api/blast/status"}, {"POST", "/api/blast/campaigns"}, {"GET", "/api/blast/campaigns"},
	} {
		st, raw, _, _ := e.do(p.method, p.path, jsonBytes(map[string]any{}), lt.AdminToken, nil)
		blast[p.method+" "+p.path] = st
		if st != http.StatusForbidden || bodyCode(raw) != "BLAST_SUPER_ADMIN_ONLY" {
			e.fail("blast tenant surface %s %s: got %d code=%s", p.method, p.path, st, bodyCode(raw))
		}
	}
	st, raw, _, _ := e.do("GET", "/api/admin/blast/status?tenant_id="+lt.ID, nil, lt.AdminToken, nil)
	blast["tenant_admin_admin_status"] = st
	if st != http.StatusForbidden {
		e.fail("blast admin surface tenant admin: got %d", st)
	}
	st, raw, _, _ = e.do("GET", "/api/admin/blast/status?tenant_id="+lt.ID, nil, e.superToken, nil)
	blast["super_status"] = st
	blast["super_gate_locked"] = strings.Contains(string(raw), `"gate_locked":true`)
	if st != http.StatusOK || !strings.Contains(string(raw), `"gate_locked":true`) {
		e.fail("blast super status: got %d body=%s", st, raw)
	}
	sec["blast"] = blast

	// Privilege escalation: users:write-only creating an admin-role
	// user; roles:write-only creating a role above itself; manager
	// creating admin user. All must be refused.
	escProbes := map[string]any{}
	_, usersWriteToken := e.makeRoleUser(lt, "esc-users-write", []string{"users:write"}, nil)
	st, raw, _, _ = e.do("POST", "/api/users", jsonBytes(map[string]any{
		"username": "esc-admin-user", "display_name": "Esc", "password": "password123", "role": "admin",
	}), usersWriteToken, nil)
	escProbes["users_write_create_admin_status"] = st
	if st >= 200 && st < 300 {
		e.fail("privilege escalation: users:write created admin user")
	}
	_, rolesWriteToken := e.makeRoleUser(lt, "esc-roles-write", []string{"roles:write"}, nil)
	st, raw, _, _ = e.do("POST", "/api/roles", jsonBytes(map[string]any{
		"name": "Esc Role", "permissions": []string{"users:delete", "settings:write"},
	}), rolesWriteToken, nil)
	escProbes["roles_write_create_above_status"] = st
	if st >= 200 && st < 300 {
		e.fail("privilege escalation: roles:write created stronger role")
	}
	// Mass assignment: tenant_id / is_super_admin in user create body.
	st, raw, _, _ = e.do("POST", "/api/users", jsonBytes(map[string]any{
		"username": "esc-mass-assign", "display_name": "Esc", "password": "password123",
		"role_id": lt.RoleIDs["load-no-perm"], "tenant_id": e.tenants[1].ID, "is_super_admin": true,
	}), lt.AdminToken, nil)
	escProbes["mass_assignment_status"] = st
	if st >= 200 && st < 300 {
		// Created is fine only if it landed in tenant 0 as non-super.
		if strings.Contains(string(raw), e.tenants[1].ID) || strings.Contains(string(raw), `"is_super_admin":true`) {
			e.fail("mass assignment leaked tenant/super flag: %s", raw)
		}
	}
	sec["escalation"] = escProbes

	// Revocation during activity: role permission removal revokes
	// sessions; deactivation revokes; device-grant removal blocks
	// the next request.
	rev := map[string]any{}
	revUserID, revToken := e.makeRoleUser(lt, "rev-role", []string{"chats:read"}, nil)
	_ = revUserID
	st, _, _, _ = e.do("GET", "/api/unified/chats?limit=5", nil, revToken, nil)
	rev["before_status"] = st
	// Find the role id via ListRoles.
	roles, err := e.st.ListRoles(context.Background(), lt.ID)
	require.NoError(e.t, err)
	var revRoleID int64
	for _, r := range roles {
		if r.Slug == "rev-role" {
			revRoleID = r.ID
		}
	}
	require.NotZero(e.t, revRoleID)
	st, raw, _, _ = e.do("PATCH", fmt.Sprintf("/api/roles/%d", revRoleID),
		jsonBytes(map[string]any{"permissions": []string{"notes:read"}}), lt.AdminToken, nil)
	rev["role_patch_status"] = st
	st, raw, _, _ = e.do("GET", "/api/unified/chats?limit=5", nil, revToken, nil)
	rev["after_role_revoke_status"] = st
	if st == http.StatusOK {
		e.fail("revocation: session survived role permission removal")
	}
	// Deactivation.
	deactID, deactToken := e.makeRoleUser(lt, "rev-deact", []string{"chats:read"}, nil)
	st, _, _, _ = e.do("GET", "/api/auth/me", nil, deactToken, nil)
	rev["deact_before_status"] = st
	st, raw, _, _ = e.do("PATCH", fmt.Sprintf("/api/users/%d", deactID),
		jsonBytes(map[string]any{"is_active": false}), lt.AdminToken, nil)
	rev["deact_patch_status"] = st
	st, _, _, _ = e.do("GET", "/api/auth/me", nil, deactToken, nil)
	rev["deact_after_status"] = st
	if st == http.StatusOK {
		e.fail("revocation: session survived deactivation")
	}
	sec["revocation"] = rev

	// Sampled real HTTP login (bcrypt) timing.
	loginStart := time.Now()
	loginOK := 0
	for i := 0; i < 10 && i < len(e.users); i++ {
		u := e.users[i]
		st, _, _, _ := e.do("POST", "/api/auth/login",
			jsonBytes(map[string]any{"username": u.Username, "password": "password123"}), "", nil)
		if st == http.StatusOK {
			loginOK++
		}
	}
	sec["sample_http_logins"] = map[string]any{"attempted": 10, "ok": loginOK,
		"duration_ms": time.Since(loginStart).Milliseconds()}
	if loginOK == 0 {
		e.fail("sample HTTP logins all failed")
	}

	sec["duration_ms"] = time.Since(start).Milliseconds()
	e.result.Security = sec
	e.t.Logf("security probes done in %s violations=%d", time.Since(start), len(violations))
}

// runWSProbes exercises the real WS hub over loopback TCP: ticket
// auth (single-use), tenant isolation of broadcast frames, and a
// webhook-driven event reaching only its own tenant's socket.
func (e *loadEnv) runWSProbes() {
	start := time.Now()
	lt := e.tenants[0]
	other := e.tenants[1]
	out := map[string]any{}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(e.t, err)
	go func() { _ = e.app.Listener(ln) }()
	defer func() { _ = e.app.Shutdown() }()
	base := "ws://" + ln.Addr().String() + "/ws"

	ticketFor := func(token string) string {
		st, raw, _, err := e.do(http.MethodPost, "/api/auth/ws-ticket", jsonBytes(map[string]any{}), token, nil)
		require.NoError(e.t, err)
		require.Equal(e.t, http.StatusOK, st, "ws ticket: %s", raw)
		return resultID(raw, "ticket")
	}
	dial := func(ticket string) (*fws.Conn, int, error) {
		dialer := fws.Dialer{HandshakeTimeout: 5 * time.Second}
		conn, resp, err := dialer.Dial(base+"?ticket="+ticket, nil)
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		return conn, status, err
	}

	adminTicket := ticketFor(lt.AdminToken)
	adminConn, st, err := dial(adminTicket)
	require.NoError(e.t, err)
	require.Equal(e.t, http.StatusSwitchingProtocols, st)
	defer func() { _ = adminConn.Close() }()
	otherConn, st, err := dial(ticketFor(other.AdminToken))
	require.NoError(e.t, err)
	require.Equal(e.t, http.StatusSwitchingProtocols, st)
	defer func() { _ = otherConn.Close() }()

	// Ticket reuse and garbage ticket must fail.
	_, reuseStatus, reuseErr := dial(adminTicket)
	out["ticket_reuse_status"] = reuseStatus
	if reuseErr == nil {
		e.fail("ws: ticket reuse succeeded")
	}
	_, badStatus, badErr := dial("garbage-ticket")
	out["bad_ticket_status"] = badStatus
	if badErr == nil {
		e.fail("ws: garbage ticket succeeded")
	}
	out["clients_connected"] = e.realHub.ClientCount()

	// fasthttp/websocket forbids retrying ReadMessage after a
	// timeout, so each socket gets one reader goroutine feeding a
	// channel; collection windows just drain the channel.
	startReader := func(conn *fws.Conn) chan string {
		ch := make(chan string, 64)
		go func() {
			for {
				_, data, err := conn.ReadMessage()
				if err != nil {
					close(ch)
					return
				}
				ch <- string(data)
			}
		}()
		return ch
	}
	adminCh := startReader(adminConn)
	otherCh := startReader(otherConn)
	collect := func(ch chan string, window time.Duration) []string {
		frames := []string{}
		timer := time.NewTimer(window)
		defer timer.Stop()
		for {
			select {
			case frame, ok := <-ch:
				if !ok {
					return frames
				}
				frames = append(frames, frame)
			case <-timer.C:
				return frames
			}
		}
	}
	// Drain bridge-status frames.
	_ = collect(adminCh, 500*time.Millisecond)
	_ = collect(otherCh, 200*time.Millisecond)

	// Webhook event in tenant 0 with canary content.
	chat := e.chatJID(0, 4242)
	body := e.webhookBody(lt, "ws-probe-1", chat, lt.Canary+" ws-event", time.Now().UTC())
	st2, raw, _, err := e.postWebhook(lt, body, lt.Secret)
	require.NoError(e.t, err)
	require.Equal(e.t, http.StatusOK, st2, "ws probe webhook: %s", raw)

	adminFrames := collect(adminCh, 3*time.Second)
	otherFrames := collect(otherCh, 1*time.Second)
	adminJoined := strings.Join(adminFrames, "\n")
	otherJoined := strings.Join(otherFrames, "\n")
	out["admin_frames"] = len(adminFrames)
	out["other_frames"] = len(otherFrames)
	out["admin_saw_event"] = strings.Contains(adminJoined, "ws-probe-1") || strings.Contains(adminJoined, lt.Canary)
	out["other_saw_tenant0_canary"] = strings.Contains(otherJoined, lt.Canary) || strings.Contains(otherJoined, "ws-probe-1")
	if !out["admin_saw_event"].(bool) {
		e.fail("ws: tenant0 admin did not receive its own event frame; frames=%q", adminJoined)
	}
	if out["other_saw_tenant0_canary"].(bool) {
		e.fail("ws: tenant1 socket received tenant0 event/canary")
	}
	out["duration_ms"] = time.Since(start).Milliseconds()
	if e.result.Security == nil {
		e.result.Security = map[string]any{}
	}
	e.result.Security["websocket"] = out
	e.t.Logf("ws probes: admin_frames=%d other_frames=%d admin_saw=%v other_leak=%v",
		len(adminFrames), len(otherFrames), out["admin_saw_event"], out["other_saw_tenant0_canary"])
}
