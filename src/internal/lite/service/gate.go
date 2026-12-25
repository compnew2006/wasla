package service

import (
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// Default-deny route gate (F-14). Every Lite /api route declares its
// gate in routeGateTable below — the single declarative inventory.
// Registration (handler.gated) panics on a route with no declared
// gate, so a new route cannot silently ship ungated, and the gate
// middleware enforces the declaration per route, so enforcement no
// longer depends on Fiber group registration order in cmd/rest.go
// (group middleware leaks onto routes registered after the group;
// RequireAuth / RequireSuperAdmin now consult this table instead of
// sniffing the path or assuming an order).
//
// Gate kinds:
//   - GatePublic: no session (login/setup/status, public landing).
//   - GateWebhook: no session; the handler verifies the HMAC
//     signature itself.
//   - GateSelf: authenticated self-service, the ONLY authenticated
//     kind the platform super-admin may use besides GateSuperAdmin
//     (logout, me, preferences, ws-ticket, own-tenancy probe). This
//     is the super-admin allowlist.
//   - GateTenant: authenticated tenant route with no permission key
//     (session-only in the RBAC inventory); the super-admin is
//     denied (R20 is now the default, not an opt-in per route).
//   - GatePermission: tenant route requiring any of Keys; the
//     super-admin is denied even though its session carries all
//     keys (R20).
//   - GateSuperAdmin: platform routes; tenant users are denied.
//
// The zero value is deliberately undeclared: a table entry (or a
// registration) without a kind is a programming error, never an
// implicit allow.
type GateKind int

const (
	GateUndeclared GateKind = iota
	GatePublic
	GateWebhook
	GateSelf
	GateTenant
	GatePermission
	GateSuperAdmin
)

// RouteGate is one declared route gate. Pattern is the full Lite
// pattern including the /api mount; ":param" segments match one
// path segment.
type RouteGate struct {
	Method  string
	Pattern string
	Kind    GateKind
	Keys    []string // GatePermission only: any-of permission keys
}

// routeGateTable is the declarative gate inventory for every Lite
// route, grouped by the handler file that registers it. Adding a
// route without adding its gate here panics at registration.
var routeGateTable = []RouteGate{

	// admin.go
	{Method: "POST", Pattern: "/api/admin/plans", Kind: GateSuperAdmin},
	{Method: "GET", Pattern: "/api/admin/plans", Kind: GateSuperAdmin},
	{Method: "GET", Pattern: "/api/admin/plans/:id", Kind: GateSuperAdmin},
	{Method: "PUT", Pattern: "/api/admin/plans/:id", Kind: GateSuperAdmin},
	{Method: "DELETE", Pattern: "/api/admin/plans/:id", Kind: GateSuperAdmin},
	{Method: "GET", Pattern: "/api/admin/trial-settings", Kind: GateSuperAdmin},
	{Method: "PUT", Pattern: "/api/admin/trial-settings", Kind: GateSuperAdmin},
	{Method: "POST", Pattern: "/api/admin/tenants", Kind: GateSuperAdmin},
	{Method: "GET", Pattern: "/api/admin/tenants", Kind: GateSuperAdmin},
	{Method: "GET", Pattern: "/api/admin/tenants/:id", Kind: GateSuperAdmin},
	{Method: "DELETE", Pattern: "/api/admin/tenants/:id", Kind: GateSuperAdmin},
	{Method: "PUT", Pattern: "/api/admin/tenants/:id/plan", Kind: GateSuperAdmin},
	{Method: "PUT", Pattern: "/api/admin/tenants/:id/expiry", Kind: GateSuperAdmin},
	{Method: "GET", Pattern: "/api/admin/tenants/:id/users", Kind: GateSuperAdmin},
	{Method: "POST", Pattern: "/api/admin/tenants/:id/users/:userId/reset-password", Kind: GateSuperAdmin},

	// analytics.go
	{Method: "GET", Pattern: "/api/analytics/overview", Kind: GatePermission, Keys: []string{"analytics:read"}},
	{Method: "GET", Pattern: "/api/analytics/agents", Kind: GatePermission, Keys: []string{"analytics:read"}},

	// auth.go
	{Method: "POST", Pattern: "/api/auth/login", Kind: GatePublic},
	{Method: "POST", Pattern: "/api/auth/logout", Kind: GateSelf},
	{Method: "POST", Pattern: "/api/auth/logout-everywhere", Kind: GateSelf},
	{Method: "GET", Pattern: "/api/auth/me", Kind: GateSelf},
	{Method: "GET", Pattern: "/api/auth/status", Kind: GatePublic},
	{Method: "POST", Pattern: "/api/auth/setup", Kind: GatePublic},
	{Method: "POST", Pattern: "/api/auth/ws-ticket", Kind: GateSelf},
	{Method: "POST", Pattern: "/api/auth/change-password", Kind: GateSelf},
	{Method: "PUT", Pattern: "/api/me/preferences", Kind: GateSelf},

	// blast.go (restricted Blast, migrations 021-023): management is
	// PLATFORM SUPER-ADMIN ONLY under /api/admin/blast/* with an
	// explicit tenant_id per request. The tenant surface /api/blast/*
	// remains mounted only to refuse everyone with 403 (GateTenant
	// denies the super-admin at the gate; the handler denies tenant
	// users) — no tenant role, not even the system admin, has Blast.
	{Method: "GET", Pattern: "/api/admin/blast/status", Kind: GateSuperAdmin},
	{Method: "GET", Pattern: "/api/admin/blast/devices", Kind: GateSuperAdmin},
	{Method: "POST", Pattern: "/api/admin/blast/preview", Kind: GateSuperAdmin},
	{Method: "POST", Pattern: "/api/admin/blast/campaigns", Kind: GateSuperAdmin},
	{Method: "GET", Pattern: "/api/admin/blast/campaigns", Kind: GateSuperAdmin},
	{Method: "GET", Pattern: "/api/admin/blast/campaigns/:id", Kind: GateSuperAdmin},
	{Method: "POST", Pattern: "/api/admin/blast/campaigns/:id/pause", Kind: GateSuperAdmin},
	{Method: "POST", Pattern: "/api/admin/blast/campaigns/:id/resume", Kind: GateSuperAdmin},
	{Method: "POST", Pattern: "/api/admin/blast/campaigns/:id/cancel", Kind: GateSuperAdmin},
	{Method: "GET", Pattern: "/api/admin/blast/opt-outs", Kind: GateSuperAdmin},
	{Method: "POST", Pattern: "/api/admin/blast/opt-outs", Kind: GateSuperAdmin},
	{Method: "DELETE", Pattern: "/api/admin/blast/opt-outs/:phone", Kind: GateSuperAdmin},
	{Method: "GET", Pattern: "/api/admin/blast/opt-ins", Kind: GateSuperAdmin},
	{Method: "GET", Pattern: "/api/blast/status", Kind: GateTenant},
	{Method: "GET", Pattern: "/api/blast/devices", Kind: GateTenant},
	{Method: "POST", Pattern: "/api/blast/preview", Kind: GateTenant},
	{Method: "POST", Pattern: "/api/blast/campaigns", Kind: GateTenant},
	{Method: "GET", Pattern: "/api/blast/campaigns", Kind: GateTenant},
	{Method: "GET", Pattern: "/api/blast/campaigns/:id", Kind: GateTenant},
	{Method: "POST", Pattern: "/api/blast/campaigns/:id/pause", Kind: GateTenant},
	{Method: "POST", Pattern: "/api/blast/campaigns/:id/resume", Kind: GateTenant},
	{Method: "POST", Pattern: "/api/blast/campaigns/:id/cancel", Kind: GateTenant},
	{Method: "GET", Pattern: "/api/blast/opt-outs", Kind: GateTenant},
	{Method: "POST", Pattern: "/api/blast/opt-outs", Kind: GateTenant},
	{Method: "DELETE", Pattern: "/api/blast/opt-outs/:phone", Kind: GateTenant},
	{Method: "GET", Pattern: "/api/blast/opt-ins", Kind: GateTenant},

	// businesshours.go
	{Method: "GET", Pattern: "/api/accounts/:deviceId/business-hours", Kind: GatePermission, Keys: []string{"accounts:read"}},
	{Method: "PUT", Pattern: "/api/accounts/:deviceId/business-hours", Kind: GatePermission, Keys: []string{"accounts:write"}},

	// canned.go
	{Method: "GET", Pattern: "/api/canned-responses", Kind: GateTenant},
	{Method: "POST", Pattern: "/api/canned-responses", Kind: GatePermission, Keys: []string{"settings:write"}},
	{Method: "PUT", Pattern: "/api/canned-responses/:id", Kind: GatePermission, Keys: []string{"settings:write"}},
	{Method: "DELETE", Pattern: "/api/canned-responses/:id", Kind: GatePermission, Keys: []string{"settings:write"}},

	// dailyreset.go
	{Method: "GET", Pattern: "/api/devices/:deviceId/daily-reset", Kind: GatePermission, Keys: []string{"accounts:read"}},
	{Method: "PUT", Pattern: "/api/devices/:deviceId/daily-reset", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/daily-reset/run", Kind: GatePermission, Keys: []string{"accounts:write"}},

	// devices.go
	{Method: "GET", Pattern: "/api/devices", Kind: GatePermission, Keys: []string{"accounts:read"}},
	{Method: "POST", Pattern: "/api/devices", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "GET", Pattern: "/api/devices/unadopted", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "POST", Pattern: "/api/devices/adopt", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "PATCH", Pattern: "/api/devices/:id/alias", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "DELETE", Pattern: "/api/devices/:id", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "GET", Pattern: "/api/devices/:id/login", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "POST", Pattern: "/api/devices/:id/login/code", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "POST", Pattern: "/api/devices/:id/logout", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "POST", Pattern: "/api/devices/:id/reconnect", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "GET", Pattern: "/api/devices/:id/status", Kind: GatePermission, Keys: []string{"accounts:read"}},
	{Method: "GET", Pattern: "/api/devices/:id/qr-image", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "GET", Pattern: "/api/unified/accounts", Kind: GatePermission, Keys: []string{"accounts:read", "accounts:assign", "chats:read", "schedules:read", "groups:read", "misc:status.read", "misc:channels.manage", "misc:calls.reject", "users:read", "users:write"}},
	{Method: "GET", Pattern: "/api/users/assignable-accounts", Kind: GatePermission, Keys: []string{"users:read", "users:write", "accounts:assign"}},

	// gateway.go
	{Method: "GET", Pattern: "/api/settings/gateways", Kind: GatePermission, Keys: []string{"settings:read"}},
	{Method: "POST", Pattern: "/api/settings/gateways", Kind: GatePermission, Keys: []string{"settings:write"}},
	{Method: "POST", Pattern: "/api/settings/gateways/test", Kind: GatePermission, Keys: []string{"settings:write"}},
	{Method: "PATCH", Pattern: "/api/settings/gateways/:id", Kind: GatePermission, Keys: []string{"settings:write"}},
	{Method: "DELETE", Pattern: "/api/settings/gateways/:id", Kind: GatePermission, Keys: []string{"settings:write"}},
	{Method: "POST", Pattern: "/api/settings/gateways/:id/test", Kind: GatePermission, Keys: []string{"settings:write"}},
	{Method: "POST", Pattern: "/api/settings/gateways/:id/enable", Kind: GatePermission, Keys: []string{"settings:write"}},
	{Method: "POST", Pattern: "/api/settings/gateways/:id/disable", Kind: GatePermission, Keys: []string{"settings:write"}},

	// groups.go
	{Method: "GET", Pattern: "/api/unified/groups", Kind: GatePermission, Keys: []string{"groups:read"}},
	{Method: "GET", Pattern: "/api/unified/groups/unread", Kind: GatePermission, Keys: []string{"groups:read"}},
	{Method: "POST", Pattern: "/api/unified/groups/:deviceId/:jid/read", Kind: GatePermission, Keys: []string{"groups:read"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/groups", Kind: GatePermission, Keys: []string{"groups:read"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/groups", Kind: GatePermission, Keys: []string{"groups:write"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/groups/join-with-link", Kind: GatePermission, Keys: []string{"groups:write"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/groups/info-from-link", Kind: GatePermission, Keys: []string{"groups:read"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/groups/info", Kind: GatePermission, Keys: []string{"groups:read"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/groups/leave", Kind: GatePermission, Keys: []string{"groups:manage"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/groups/participants", Kind: GatePermission, Keys: []string{"groups:read"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/groups/participants/export", Kind: GatePermission, Keys: []string{"groups:read"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/groups/participants/:action", Kind: GatePermission, Keys: []string{"groups:manage"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/groups/participant-requests", Kind: GatePermission, Keys: []string{"groups:read"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/groups/participant-requests/:decision", Kind: GatePermission, Keys: []string{"groups:manage"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/groups/name", Kind: GatePermission, Keys: []string{"groups:manage"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/groups/topic", Kind: GatePermission, Keys: []string{"groups:manage"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/groups/locked", Kind: GatePermission, Keys: []string{"groups:manage"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/groups/announce", Kind: GatePermission, Keys: []string{"groups:manage"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/groups/member-add-mode", Kind: GatePermission, Keys: []string{"groups:manage"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/groups/join-approval", Kind: GatePermission, Keys: []string{"groups:manage"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/groups/invite-link", Kind: GatePermission, Keys: []string{"groups:read"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/groups/photo", Kind: GatePermission, Keys: []string{"groups:manage"}},

	// inbox.go
	{Method: "GET", Pattern: "/api/unified/chats", Kind: GatePermission, Keys: []string{"chats:read"}},
	{Method: "GET", Pattern: "/api/unified/chats/:deviceId/:jid/messages", Kind: GatePermission, Keys: []string{"chats:read", "groups:read"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/read", Kind: GatePermission, Keys: []string{"chats:read"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/unread", Kind: GatePermission, Keys: []string{"chats:read"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/favourite", Kind: GatePermission, Keys: []string{"chats:read"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/mute", Kind: GatePermission, Keys: []string{"chats:read"}},
	{Method: "PUT", Pattern: "/api/unified/chats/:deviceId/:jid/lists", Kind: GatePermission, Keys: []string{"chats:read"}},
	{Method: "GET", Pattern: "/api/unified/chat-lists", Kind: GatePermission, Keys: []string{"chats:read"}},
	{Method: "POST", Pattern: "/api/unified/chat-lists", Kind: GatePermission, Keys: []string{"chats:read"}},
	{Method: "DELETE", Pattern: "/api/unified/chat-lists/:id", Kind: GatePermission, Keys: []string{"chats:read"}},
	{Method: "GET", Pattern: "/api/unified/media/download", Kind: GatePermission, Keys: []string{"chats:read", "misc:status.read", "groups:read"}},
	{Method: "GET", Pattern: "/api/unified/media/thumbnail", Kind: GatePermission, Keys: []string{"chats:read", "misc:status.read", "groups:read"}},
	{Method: "GET", Pattern: "/api/unified/media/file", Kind: GatePermission, Keys: []string{"chats:read", "misc:status.read", "misc:channels.manage", "groups:read"}},
	{Method: "GET", Pattern: "/api/unified/avatar", Kind: GatePermission, Keys: []string{"chats:read", "groups:read", "accounts:read", "misc:status.read"}},

	// lifecycle.go
	{Method: "GET", Pattern: "/api/unified/assignable-agents", Kind: GatePermission, Keys: []string{"chats:assign"}},
	{Method: "POST", Pattern: "/api/unified/chats/bulk-lifecycle", Kind: GateTenant},
	{Method: "GET", Pattern: "/api/unified/chats/:deviceId/:jid/lifecycle", Kind: GatePermission, Keys: []string{"chats:read"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/claim", Kind: GatePermission, Keys: []string{"chats:assign"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/assign", Kind: GatePermission, Keys: []string{"chats:assign"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/release", Kind: GatePermission, Keys: []string{"chats:assign"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/close", Kind: GatePermission, Keys: []string{"chats:close"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/reopen", Kind: GatePermission, Keys: []string{"chats:close"}},
	{Method: "GET", Pattern: "/api/unified/chats/:deviceId/:jid/notes", Kind: GatePermission, Keys: []string{"notes:read"}},
	{Method: "GET", Pattern: "/api/unified/chats/:deviceId/:jid/notes/:noteId/history", Kind: GatePermission, Keys: []string{"notes:read"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/notes", Kind: GatePermission, Keys: []string{"notes:write"}},
	{Method: "PATCH", Pattern: "/api/unified/chats/:deviceId/:jid/notes/:noteId", Kind: GatePermission, Keys: []string{"notes:write"}},
	{Method: "DELETE", Pattern: "/api/unified/chats/:deviceId/:jid/notes/:noteId", Kind: GatePermission, Keys: []string{"notes:write", "notes:delete"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/archive", Kind: GatePermission, Keys: []string{"chats:write"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/pin", Kind: GatePermission, Keys: []string{"chats:write"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/block", Kind: GatePermission, Keys: []string{"chats:write"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/clear", Kind: GatePermission, Keys: []string{"chats:revoke"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/delete", Kind: GatePermission, Keys: []string{"chats:revoke"}},
	{Method: "GET", Pattern: "/api/me/ratings", Kind: GateTenant},
	{Method: "GET", Pattern: "/api/users/ratings", Kind: GatePermission, Keys: []string{"users:read"}},
	{Method: "GET", Pattern: "/api/users/:id/ratings", Kind: GatePermission, Keys: []string{"users:read"}},

	// misc.go
	{Method: "GET", Pattern: "/api/misc/statuses", Kind: GatePermission, Keys: []string{"misc:status.read"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/user/privacy", Kind: GatePermission, Keys: []string{"accounts:read"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/user/privacy", Kind: GatePermission, Keys: []string{"accounts:privacy"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/user/lid", Kind: GatePermission, Keys: []string{"accounts:read"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/user/contacts", Kind: GatePermission, Keys: []string{"accounts:read"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/user/pushname", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/user/about", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/user/avatar", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "DELETE", Pattern: "/api/devices/:deviceId/user/avatar", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/user/avatar", Kind: GatePermission, Keys: []string{"accounts:read"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/user/info", Kind: GatePermission, Keys: []string{"accounts:read"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/user/check", Kind: GatePermission, Keys: []string{"accounts:read"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/user/business-profile", Kind: GatePermission, Keys: []string{"accounts:read"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/newsletters", Kind: GatePermission, Keys: []string{"misc:channels.manage"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/newsletters/directory", Kind: GatePermission, Keys: []string{"misc:channels.manage"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/call/reject", Kind: GatePermission, Keys: []string{"misc:calls.reject"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/calls", Kind: GatePermission, Keys: []string{"misc:calls.reject"}},

	// public.go
	{Method: "GET", Pattern: "/api/public/plans", Kind: GatePublic},
	{Method: "GET", Pattern: "/api/public/trial", Kind: GatePublic},
	{Method: "POST", Pattern: "/api/public/signup", Kind: GatePublic},

	// roles.go
	{Method: "GET", Pattern: "/api/permissions", Kind: GatePermission, Keys: []string{"roles:read", "users:read", "users:write"}},
	{Method: "GET", Pattern: "/api/roles", Kind: GatePermission, Keys: []string{"roles:read", "users:read", "users:write"}},
	{Method: "POST", Pattern: "/api/roles", Kind: GatePermission, Keys: []string{"roles:write"}},
	{Method: "PATCH", Pattern: "/api/roles/:id", Kind: GatePermission, Keys: []string{"roles:write"}},
	{Method: "DELETE", Pattern: "/api/roles/:id", Kind: GatePermission, Keys: []string{"roles:delete"}},

	// schedules.go
	{Method: "GET", Pattern: "/api/devices/:deviceId/schedules", Kind: GatePermission, Keys: []string{"schedules:read"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/schedules", Kind: GatePermission, Keys: []string{"schedules:write"}},
	{Method: "PATCH", Pattern: "/api/devices/:deviceId/schedules/:id", Kind: GatePermission, Keys: []string{"schedules:manage"}},
	{Method: "POST", Pattern: "/api/devices/:deviceId/schedules/:id/:action", Kind: GatePermission, Keys: []string{"schedules:manage"}},
	{Method: "GET", Pattern: "/api/unified/chats/:deviceId/:jid/schedules", Kind: GatePermission, Keys: []string{"schedules:read"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/schedules", Kind: GatePermission, Keys: []string{"schedules:write"}},
	{Method: "PATCH", Pattern: "/api/unified/chats/:deviceId/:jid/schedules/:id", Kind: GatePermission, Keys: []string{"schedules:manage"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/schedules/:id/:action", Kind: GatePermission, Keys: []string{"schedules:manage"}},

	// send.go (chats:create, migration 030, is conditional on the
	// chat never having been contacted, so it is enforced in the
	// service — 403 CHATS_CREATE_FORBIDDEN — not as a route gate;
	// chats:write stays the route key for every send surface.)
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/send", Kind: GatePermission, Keys: []string{"chats:write"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/send-link", Kind: GatePermission, Keys: []string{"chats:write"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/send-media", Kind: GatePermission, Keys: []string{"chats:write"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/presence", Kind: GatePermission, Keys: []string{"chats:write"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/messages/:messageId/reaction", Kind: GatePermission, Keys: []string{"chats:write"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/poll", Kind: GatePermission, Keys: []string{"chats:write"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/messages/:messageId/poll-vote", Kind: GatePermission, Keys: []string{"chats:write"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/messages/:messageId/revoke", Kind: GatePermission, Keys: []string{"chats:revoke", "chats:revoke_own"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/messages/:messageId/edit", Kind: GatePermission, Keys: []string{"chats:write"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/messages/:messageId/forward", Kind: GatePermission, Keys: []string{"chats:write"}},
	{Method: "POST", Pattern: "/api/unified/chats/:deviceId/:jid/history", Kind: GatePermission, Keys: []string{"chats:read", "groups:read"}},

	// settings.go
	{Method: "GET", Pattern: "/api/settings/gowa", Kind: GatePermission, Keys: []string{"settings:read"}},
	{Method: "PUT", Pattern: "/api/settings/gowa", Kind: GatePermission, Keys: []string{"settings:write"}},
	{Method: "POST", Pattern: "/api/settings/gowa/test", Kind: GatePermission, Keys: []string{"settings:write"}},
	{Method: "GET", Pattern: "/api/settings/inbox-policy", Kind: GatePermission, Keys: []string{"chats:read", "settings:read", "settings:write"}},
	{Method: "PUT", Pattern: "/api/settings/inbox-policy", Kind: GatePermission, Keys: []string{"settings:write"}},
	{Method: "GET", Pattern: "/api/settings/agent-name", Kind: GatePermission, Keys: []string{"chats:read", "settings:read", "settings:write"}},
	{Method: "PUT", Pattern: "/api/settings/agent-name", Kind: GatePermission, Keys: []string{"settings:write"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/close-ratings", Kind: GatePermission, Keys: []string{"accounts:read"}},
	{Method: "PUT", Pattern: "/api/devices/:deviceId/close-ratings", Kind: GatePermission, Keys: []string{"accounts:write"}},
	{Method: "GET", Pattern: "/api/devices/:deviceId/call/auto-reject", Kind: GatePermission, Keys: []string{"misc:calls.reject"}},
	{Method: "PUT", Pattern: "/api/devices/:deviceId/call/auto-reject", Kind: GatePermission, Keys: []string{"misc:calls.reject"}},

	// tenancy.go
	{Method: "GET", Pattern: "/api/tenancy", Kind: GateSelf},

	// users.go
	{Method: "GET", Pattern: "/api/users", Kind: GatePermission, Keys: []string{"users:read"}},
	{Method: "POST", Pattern: "/api/users", Kind: GatePermission, Keys: []string{"users:write"}},
	{Method: "PATCH", Pattern: "/api/users/:id", Kind: GatePermission, Keys: []string{"users:write"}},
	{Method: "DELETE", Pattern: "/api/users/:id", Kind: GatePermission, Keys: []string{"users:delete"}},

	// webhook.go
	{Method: "POST", Pattern: "/api/webhooks/gowa", Kind: GateWebhook},
	{Method: "POST", Pattern: "/api/webhooks/gowa/:connectionId", Kind: GateWebhook},
}

// RouteGateTable returns the declared gate inventory (copy of the
// slice header; entries are read-only).
func RouteGateTable() []RouteGate { return routeGateTable }

// DeclaredGate returns the gate declared for an exact method+pattern
// registration, or false when the route has no declared gate.
func DeclaredGate(method, pattern string) (RouteGate, bool) {
	for _, g := range routeGateTable {
		if g.Method == method && g.Pattern == pattern {
			return g, true
		}
	}
	return RouteGate{}, false
}

// gateIndex precompiles the table by method + segment count +
// first segment (always a literal in the table), so a request
// only compares against a handful of same-shape patterns instead
// of scanning all 162 with per-pattern splits.
type gateEntry struct {
	gate   RouteGate
	segs   []string
	params int
}

var gateIndex = func() map[string][]gateEntry {
	idx := map[string][]gateEntry{}
	for _, g := range routeGateTable {
		segs := strings.Split(strings.Trim(strings.TrimPrefix(g.Pattern, "/api"), "/"), "/")
		params := 0
		for _, seg := range segs {
			if strings.HasPrefix(seg, ":") {
				params++
			}
		}
		key := g.Method + "/" + segs[0] + "/" + strconv.Itoa(len(segs))
		idx[key] = append(idx[key], gateEntry{gate: g, segs: segs, params: params})
	}
	return idx
}()

// gateForRequest resolves the declared gate for a concrete request
// path. The Lite mount may sit under a base path, so matching
// anchors at the first "/api/" segment (or a trailing "/api");
// the remainder is matched segment-wise against the table. When
// several patterns match (a literal and a :param sibling), the
// pattern with fewer params wins, mirroring Fiber's literal-first
// routing. No match means undeclared: callers fail closed.
func gateForRequest(method, path string) (RouteGate, bool) {
	if method == fiber.MethodHead {
		method = fiber.MethodGet // Fiber serves HEAD from the GET route
	}
	rest, ok := apiRelativePath(path)
	if !ok {
		return RouteGate{}, false
	}
	restSegs := strings.Split(strings.Trim(rest, "/"), "/")
	if len(restSegs) == 0 || restSegs[0] == "" {
		return RouteGate{}, false
	}
	key := method + "/" + restSegs[0] + "/" + strconv.Itoa(len(restSegs))
	var best RouteGate
	bestParams := -1
	for _, e := range gateIndex[key] {
		matched := true
		for i, seg := range e.segs {
			if strings.HasPrefix(seg, ":") {
				if restSegs[i] == "" {
					matched = false
					break
				}
				continue
			}
			if seg != restSegs[i] {
				matched = false
				break
			}
		}
		if matched && (bestParams < 0 || e.params < bestParams) {
			best, bestParams = e.gate, e.params
		}
	}
	return best, bestParams >= 0
}

// apiRelativePath strips everything up to and including the first
// "/api" segment, returning the path relative to the Lite mount
// with a leading slash ("/" for the mount itself).
func apiRelativePath(path string) (string, bool) {
	if i := strings.Index(path, "/api/"); i >= 0 {
		return path[i+len("/api"):], true
	}
	if path == "/api" || strings.HasSuffix(path, "/api") {
		return "/", true
	}
	return "", false
}

// enforceGate is the default-deny check for one declared gate,
// run after RequireAuth has stored the session user (per-route
// gate middleware) or inside RequireAuth/RequireSuperAdmin when
// their group middleware leaks onto a route. It returns true to
// allow; on denial it writes the response itself and returns
// false — callers must stop the chain (return nil without Next),
// because c.JSON's nil error would otherwise let the handler run
// and overwrite the denial. Public/webhook gates allow without a
// session; every other kind fails closed without one.
func enforceGate(c fiber.Ctx, gate RouteGate) bool {
	switch gate.Kind {
	case GatePublic, GateWebhook:
		return true
	case GateSelf, GateTenant, GatePermission, GateSuperAdmin:
		// authenticated kinds, checked below
	default:
		// Undeclared/unknown kind: never an implicit allow.
		_ = c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "FORBIDDEN", "message": "you do not have permission to perform this action",
		})
		return false
	}
	su := SessionUserFromLocals(c)
	if su == nil {
		_ = c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
			"code": "UNAUTHORIZED", "message": "authentication required",
		})
		return false
	}
	switch gate.Kind {
	case GateSelf:
		return true
	case GateSuperAdmin:
		if su.IsSuperAdmin {
			return true
		}
		_ = c.Status(fiber.StatusForbidden).JSON(fiber.Map{
			"code": "FORBIDDEN", "message": "super-admin only",
		})
		return false
	case GateTenant:
		// R20 by default: tenant content is never the platform
		// super-admin's, permission keys or not.
		if su.IsSuperAdmin {
			_ = c.Status(fiber.StatusForbidden).JSON(fiber.Map{
				"code": "FORBIDDEN", "message": "you do not have permission to perform this action",
			})
			return false
		}
		return true
	case GatePermission:
		if su.IsSuperAdmin || !HasAnyPermission(su, gate.Keys...) {
			// Message parity with RequirePermission (single key)
			// and RequireAnyPermission (any-of).
			msg := "you do not have permission to perform this action"
			if len(gate.Keys) != 1 {
				msg = "you do not have permission to access this resource"
			}
			_ = c.Status(fiber.StatusForbidden).JSON(fiber.Map{
				"code": "FORBIDDEN", "message": msg,
			})
			return false
		}
		return true
	}
	return false
}

// GateMiddleware is the per-route enforcement of a declared gate,
// prepended at registration by handler.gated. GateSelf routes are
// not wrapped: their RequireAuth sits in the handler chain itself
// (auth self-service), so no session exists yet when a prepended
// middleware would run; RequireAuth enforces the Self allowlist
// there. Public/webhook routes need no session check either.
func GateMiddleware(gate RouteGate) fiber.Handler {
	return func(c fiber.Ctx) error {
		if !enforceGate(c, gate) {
			return nil // denial already written; stop the chain
		}
		return c.Next()
	}
}
