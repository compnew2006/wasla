package handler_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// PR9 (RBAC) role-route tests: the permission catalog, role CRUD over
// HTTP, system-role protection, and tenant scoping of custom roles.

func TestRoleRoutesCRUD(t *testing.T) {
	st := openTestStore(t)
	app := testUsersApp(st)
	mustTenantAdminHTTP(t, st, "Roles HTTP Co", "roles-http-admin", nil)
	adminToken := loginAs(t, app, "roles-http-admin", "password123")
	agentToken := mustAgentToken(t, app, adminToken, "roles-http-agent")
	managerToken := mustManagerToken(t, app, adminToken, "roles-http-manager")

	// GET /api/permissions: agent → 403 (none of roles:read /
	// users:read / users:write); manager → 200 (roles:read) with the
	// 10-group catalog (Lite exact; no blast group — super-admin only).
	status, _, _ := doReq(t, app, "GET", "/api/permissions", nil, agentToken)
	require.Equal(t, http.StatusForbidden, status)
	status, body, _ := doReq(t, app, "GET", "/api/permissions", nil, managerToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	groups, _ := body["results"].([]any)
	require.Len(t, groups, 10)
	first, _ := groups[0].(map[string]any)
	require.Equal(t, "chats", first["resource"])

	// GET /api/roles: manager → 200 (roles:read), three system roles.
	status, body, _ = doReq(t, app, "GET", "/api/roles", nil, managerToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	list, _ := body["results"].([]any)
	require.Len(t, list, 3)
	adminRow, _ := list[0].(map[string]any)
	require.Equal(t, "admin", adminRow["slug"])
	require.True(t, adminRow["is_system"].(bool))
	perms, _ := adminRow["permissions"].([]any)
	require.Len(t, perms, 33)

	// POST /api/roles: manager → 403 (no roles:write); admin → 201.
	status, body, _ = doReq(t, app, "POST", "/api/roles",
		map[string]any{"name": "Support", "permissions": []string{"chats:read"}}, managerToken)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	status, body, _ = doReq(t, app, "POST", "/api/roles",
		map[string]any{"name": "Support", "description": "support team", "permissions": []string{"chats:read", "notes:read"}}, adminToken)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, "custom-support", results["slug"])
	require.Equal(t, "support team", results["description"])
	id, _ := results["id"].(float64)
	require.NotZero(t, id)
	path := "/api/roles/" + itoaID(id)

	// Unknown permission → 400 INVALID_PERMISSION.
	status, body, _ = doReq(t, app, "POST", "/api/roles",
		map[string]any{"name": "Bad", "permissions": []string{"nope:read"}}, adminToken)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	require.Equal(t, "INVALID_PERMISSION", body["code"])

	// Duplicate name → 409 ROLE_NAME_TAKEN.
	status, body, _ = doReq(t, app, "POST", "/api/roles",
		map[string]any{"name": "Support", "permissions": []string{"chats:read"}}, adminToken)
	require.Equal(t, http.StatusConflict, status, "body: %v", body)
	require.Equal(t, "ROLE_NAME_TAKEN", body["code"])

	// PATCH the custom role → 200; PATCH a system role → 403.
	status, body, _ = doReq(t, app, "PATCH", path,
		map[string]any{"description": "support team v2"}, adminToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, "support team v2", results["description"])
	status, body, _ = doReq(t, app, "GET", "/api/roles", nil, adminToken)
	require.Equal(t, http.StatusOK, status)
	list, _ = body["results"].([]any)
	adminID, _ := list[0].(map[string]any)["id"].(float64)
	status, body, _ = doReq(t, app, "PATCH", "/api/roles/"+itoaID(adminID),
		map[string]any{"description": "hacked"}, adminToken)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	require.Equal(t, "SYSTEM_ROLE_PROTECTED", body["code"])

	// DELETE the custom role → 200; again → 404.
	status, body, _ = doReq(t, app, "DELETE", path, nil, adminToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, _, _ = doReq(t, app, "DELETE", path, nil, adminToken)
	require.Equal(t, http.StatusNotFound, status)
}

func TestRoleRoutesInUseAndTenantScoping(t *testing.T) {
	st := openTestStore(t)
	app := testUsersApp(st)
	mustTenantAdminHTTP(t, st, "Roles A HTTP", "roles-a-admin", nil)
	mustTenantAdminHTTP(t, st, "Roles B HTTP", "roles-b-admin", nil)
	tokenA := loginAs(t, app, "roles-a-admin", "password123")
	tokenB := loginAs(t, app, "roles-b-admin", "password123")

	// Tenant A creates a custom role + assigns it to a user.
	status, body, _ := doReq(t, app, "POST", "/api/roles",
		map[string]any{"name": "A Role", "permissions": []string{"chats:read"}}, tokenA)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	roleID, _ := results["id"].(float64)
	rolePath := "/api/roles/" + itoaID(roleID)

	status, body, _ = doReq(t, app, "POST", "/api/users",
		map[string]any{"username": "a-role-user", "display_name": "A Role User", "password": "password123", "role_id": roleID}, tokenA)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)

	// Tenant B's role list has only the system roles.
	status, body, _ = doReq(t, app, "GET", "/api/roles", nil, tokenB)
	require.Equal(t, http.StatusOK, status)
	list, _ := body["results"].([]any)
	require.Len(t, list, 3)

	// Tenant B touching A's role → 404; A deleting its in-use role → 409.
	status, _, _ = doReq(t, app, "DELETE", rolePath, nil, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	status, body, _ = doReq(t, app, "DELETE", rolePath, nil, tokenA)
	require.Equal(t, http.StatusConflict, status, "body: %v", body)
	require.Equal(t, "ROLE_IN_USE", body["code"])
}
