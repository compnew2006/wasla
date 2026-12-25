# Lite endpoint inventory (contract oracle for PR2–PR14)

Vendored UI source: Gowa-Lite @ `c5eeb50` (`c5eeb50666fcd85c3bb712ce7f54903672f2eb1d`),
read-only checkout `~/workspace/Gowa-Lite`. Endpoint scan generated 2026-12-11 by
scanning `server/routes/*.ts` (Express `router.<method>('<path>', …)`
registrations + `app.get` health routes) and `src/api/requests/*.ts`
(`http.<method>('<path>')`, baseURL `/api` per `src/lib/http.ts:30`).

Auth model (`server/middleware/auth.ts`, `server/rbac.ts`): session
token via `Authorization: Bearer` or session cookie; `requireAuth` =
any logged-in user; `requirePermission('<resource>', '<action>')` =
RBAC permission; `requireAnyPermission` = any of the listed
permissions. `requireDeviceParamAccess` = the user must have access
to the `:deviceId` path param; `requireInboxChatAccess` = access to
the chat. `PUBLIC` = no auth guard on the route (health, webhook
signature, login/setup/status).

## Totals

- **Server endpoints: 151**
  - GET: 62
  - POST: 65
  - PUT: 9
  - PATCH: 7
  - DELETE: 8
- Frontend calls in `src/api/requests/*.ts`: 136 (135 unique method+path)
- Frontend calls with NO matching server route: 0
- Server routes with NO frontend caller in `src/api/requests/*.ts`: 16
- Duplicate server registrations: 0

How to regenerate: re-run the scan against the pinned Lite checkout
(see the report `task-1-report.md` for the generator); any count
change vs the totals above means the Lite contract moved and the
affected PR must re-check parity.

## WebSocket

- `GET /ws` — WebSocket upgrade (`server/ws-bridge/client-hub.ts`).
  Ticket via `POST /api/auth/ws-ticket` (auth: session, see below).
  Batch frames per `src/lib/events.ts:313`, catch-up per
  `src/lib/ws-catchup.ts`. No separate HTTP endpoint besides the ticket.
- `GET /health` — public, `{"status": "ok", "uptime_sec": n}`.
- `GET /ready` — public, DB + gateway reachability, 200/503.

## Server routes by file

### `account.ts` (13)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/devices/:deviceId/close-ratings` | auth: session; permission accounts:read |
| PUT | `/api/devices/:deviceId/close-ratings` | auth: session; permission accounts:write |
| GET | `/api/devices/:deviceId/daily-reset` | auth: session; permission accounts:read |
| PUT | `/api/devices/:deviceId/daily-reset` | auth: session; permission accounts:write |
| POST | `/api/devices/:deviceId/daily-reset/run` | auth: session; permission accounts:write |
| GET | `/api/devices/:deviceId/user/avatar` | auth: session; permission accounts:read |
| POST | `/api/devices/:deviceId/user/avatar` | auth: session; permission accounts:write |
| GET | `/api/devices/:deviceId/user/business-profile` | auth: session; permission accounts:read |
| GET | `/api/devices/:deviceId/user/check` | auth: session; permission accounts:read |
| GET | `/api/devices/:deviceId/user/contacts` | auth: session; permission accounts:read |
| GET | `/api/devices/:deviceId/user/info` | auth: session; permission accounts:read |
| GET | `/api/devices/:deviceId/user/privacy` | auth: session; permission accounts:read |
| POST | `/api/devices/:deviceId/user/pushname` | auth: session; permission accounts:write |

### `analytics.ts` (2)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/analytics/agents` | auth: session; permission analytics:read |
| GET | `/api/analytics/overview` | auth: session; permission analytics:read |

### `auth.ts` (18)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| POST | `/api/auth/login` | PUBLIC (no auth guard) |
| POST | `/api/auth/logout` | auth: session |
| POST | `/api/auth/logout-everywhere` | auth: session |
| GET | `/api/auth/me` | auth: session |
| POST | `/api/auth/setup` | PUBLIC (no auth guard) |
| GET | `/api/auth/status` | PUBLIC (no auth guard) |
| POST | `/api/auth/ws-ticket` | auth: session |
| PUT | `/api/me/preferences` | auth: session |
| GET | `/api/me/ratings` | auth: session |
| GET | `/api/settings/gowa` | auth: session; permission settings:read |
| PUT | `/api/settings/gowa` | auth: session; permission settings:write |
| POST | `/api/settings/gowa/test` | auth: session; permission settings:write |
| GET | `/api/users` | auth: session; permission users:read |
| POST | `/api/users` | auth: session; permission users:write |
| DELETE | `/api/users/:id` | auth: session; permission users:delete |
| PATCH | `/api/users/:id` | auth: session; permission users:write |
| GET | `/api/users/:id/ratings` | auth: session; permission users:read |
| GET | `/api/users/ratings` | auth: session; permission users:read |

### `business-hours.ts` (2)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/accounts/:deviceId/business-hours` | auth: session; permission accounts:read |
| PUT | `/api/accounts/:deviceId/business-hours` | auth: session; permission accounts:write |

### `canned-responses.ts` (4)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/canned-responses` | auth: session |
| POST | `/api/canned-responses` | auth: session; permission settings:write |
| DELETE | `/api/canned-responses/:id` | auth: session; permission settings:write |
| PUT | `/api/canned-responses/:id` | auth: session; permission settings:write |

### `chat-lifecycle.ts` (10)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/settings/inbox-policy` | auth: session; any-permission chats:read | settings:read | settings:write |
| PUT | `/api/settings/inbox-policy` | auth: session; permission settings:write |
| GET | `/api/unified/assignable-agents` | auth: session; permission chats:assign |
| POST | `/api/unified/chats/:deviceId/:jid/assign` | auth: session; permission chats:assign; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/claim` | auth: session; permission chats:assign; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/close` | auth: session; permission chats:close; device-param access |
| GET | `/api/unified/chats/:deviceId/:jid/lifecycle` | auth: session; permission chats:read; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/release` | auth: session; permission chats:assign; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/reopen` | auth: session; permission chats:close; device-param access |
| POST | `/api/unified/chats/bulk-lifecycle` | auth: session; permission chats:close (close/reopen) \| chats:assign (assign/release) — L-02 gate by action (Lite: no gate) |

### `devices.ts` (12)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/devices` | auth: session; permission accounts:read |
| POST | `/api/devices` | auth: session; permission accounts:write |
| DELETE | `/api/devices/:id` | auth: session; permission accounts:write |
| PATCH | `/api/devices/:id/alias` | auth: session; permission accounts:write |
| GET | `/api/devices/:id/login` | auth: session; permission accounts:write |
| POST | `/api/devices/:id/login/code` | auth: session; permission accounts:write |
| POST | `/api/devices/:id/logout` | auth: session; permission accounts:write |
| GET | `/api/devices/:id/qr-image` | auth: session; permission accounts:write |
| POST | `/api/devices/:id/reconnect` | auth: session; permission accounts:write |
| GET | `/api/devices/:id/status` | auth: session; permission accounts:read |
| GET | `/api/unified/accounts` | auth: session; any-permission accounts:read \| accounts:assign \| chats:read \| schedules:read \| groups:read \| misc:status.read \| misc:channels.manage \| misc:calls.reject \| users:read \| users:write |
| GET | `/api/users/assignable-accounts` | auth: session; any-permission users:read | users:write | accounts:assign |

### `gateway-connections.ts` (8)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/settings/gateways` | auth: session; permission settings:read |
| POST | `/api/settings/gateways` | auth: session; permission settings:write |
| DELETE | `/api/settings/gateways/:id` | auth: session; permission settings:write |
| PATCH | `/api/settings/gateways/:id` | auth: session; permission settings:write |
| POST | `/api/settings/gateways/:id/disable` | auth: session; permission settings:write |
| POST | `/api/settings/gateways/:id/enable` | auth: session; permission settings:write |
| POST | `/api/settings/gateways/:id/test` | auth: session; permission settings:write |
| POST | `/api/settings/gateways/test` | auth: session; permission settings:write |

### `gowa-webhook.ts` (2)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| POST | `/api/webhooks/gowa` | raw JSON body (webhook) |
| POST | `/api/webhooks/gowa/:connectionId` | raw JSON body (webhook) |

### `groups.ts` (20)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/devices/:deviceId/groups` | auth: session; permission groups:read |
| POST | `/api/devices/:deviceId/groups` | auth: session; permission groups:write |
| POST | `/api/devices/:deviceId/groups/announce` | auth: session; permission groups:manage |
| GET | `/api/devices/:deviceId/groups/info` | auth: session; permission groups:read |
| GET | `/api/devices/:deviceId/groups/info-from-link` | auth: session; permission groups:read |
| GET | `/api/devices/:deviceId/groups/invite-link` | auth: session; permission groups:read — `reset=true` additionally requires groups:manage |
| POST | `/api/devices/:deviceId/groups/join-with-link` | auth: session; permission groups:write |
| POST | `/api/devices/:deviceId/groups/leave` | auth: session; permission groups:manage |
| POST | `/api/devices/:deviceId/groups/locked` | auth: session; permission groups:manage |
| POST | `/api/devices/:deviceId/groups/name` | auth: session; permission groups:manage |
| GET | `/api/devices/:deviceId/groups/participant-requests` | auth: session; permission groups:read |
| POST | `/api/devices/:deviceId/groups/participant-requests/:decision` | auth: session; permission groups:manage |
| GET | `/api/devices/:deviceId/groups/participants` | auth: session; permission groups:read |
| POST | `/api/devices/:deviceId/groups/participants/:action` | auth: session; permission groups:manage |
| GET | `/api/devices/:deviceId/groups/participants/export` | auth: session; permission groups:read |
| POST | `/api/devices/:deviceId/groups/photo` | auth: session; permission groups:manage |
| POST | `/api/devices/:deviceId/groups/topic` | auth: session; permission groups:manage |
| GET | `/api/unified/groups` | auth: session; permission groups:read |
| POST | `/api/unified/groups/:deviceId/:jid/read` | auth: session; permission groups:read |
| GET | `/api/unified/groups/unread` | auth: session; permission groups:read |

### `health.ts` (2)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/health` | PUBLIC (no auth guard) |
| GET | `/ready` | PUBLIC (no auth guard) |

### `inbox-chats.ts` (10)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/unified/chats` | auth: session; permission chats:read |
| POST | `/api/unified/chats/:deviceId/:jid/archive` | auth: session; permission chats:write; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/block` | auth: session; permission chats:write; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/clear` | auth: session; permission chats:revoke; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/delete` | auth: session; permission chats:revoke; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/favourite` | auth: session; permission chats:read; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/mute` | auth: session; permission chats:read; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/pin` | auth: session; permission chats:write; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/read` | auth: session; permission chats:read; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/unread` | auth: session; permission chats:read; device-param access |

### `inbox-lists.ts` (4)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/unified/chat-lists` | auth: session; permission chats:read |
| POST | `/api/unified/chat-lists` | auth: session; permission chats:read |
| DELETE | `/api/unified/chat-lists/:listId` | auth: session; permission chats:read |
| PUT | `/api/unified/chats/:deviceId/:jid/lists` | auth: session; permission chats:read; device-param access |

### `inbox-media.ts` (4)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/unified/avatar` | auth: session; any-permission chats:read | groups:read | accounts:read | misc:status.read |
| GET | `/api/unified/media/download` | auth: session; any-permission chats:read | misc:status.read | groups:read |
| GET | `/api/unified/media/file` | path via const GOWA_MEDIA_ROUTE; auth: session; any-permission chats:read | misc:status.read | misc:channels.manage | groups:read |
| GET | `/api/unified/media/thumbnail` | auth: session; any-permission chats:read | misc:status.read | groups:read |

### `inbox-messages.ts` (7)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| POST | `/api/unified/chats/:deviceId/:jid/history` | auth: session; any-permission chats:read | groups:read; device-param access |
| GET | `/api/unified/chats/:deviceId/:jid/messages` | auth: session; any-permission chats:read | groups:read; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/messages/:messageId/forward` | auth: session; permission chats:write; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/messages/:messageId/reaction` | auth: session; permission chats:write; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/messages/:messageId/revoke` | auth: session; any-permission chats:revoke | chats:revoke_own; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/send` | auth: session; permission chats:write; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/send-media` | auth: session; permission chats:write; device-param access; multipart upload |

### `inbox-notes.ts` (5)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/unified/chats/:deviceId/:jid/notes` | auth: session; permission notes:read; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/notes` | auth: session; permission notes:write; inbox-chat access |
| DELETE | `/api/unified/chats/:deviceId/:jid/notes/:noteId` | auth: session; any-permission notes:write | notes:delete; inbox-chat access |
| PATCH | `/api/unified/chats/:deviceId/:jid/notes/:noteId` | auth: session; permission notes:write; inbox-chat access |
| GET | `/api/unified/chats/:deviceId/:jid/notes/:noteId/history` | auth: session; permission notes:read; device-param access |

### `inbox-schedules.ts` (4)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/unified/chats/:deviceId/:jid/schedules` | auth: session; permission schedules:read; device-param access |
| POST | `/api/unified/chats/:deviceId/:jid/schedules` | auth: session; permission schedules:write; inbox-chat access |
| PATCH | `/api/unified/chats/:deviceId/:jid/schedules/:id` | auth: session; permission schedules:manage; inbox-chat access |
| POST | `/api/unified/chats/:deviceId/:jid/schedules/:id/:action` | auth: session; permission schedules:manage; inbox-chat access |

### `misc.ts` (15)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/devices/:deviceId/call/auto-reject` | auth: session; permission misc:calls.reject |
| PUT | `/api/devices/:deviceId/call/auto-reject` | auth: session; permission misc:calls.reject |
| POST | `/api/devices/:deviceId/call/reject` | auth: session; permission misc:calls.reject |
| GET | `/api/devices/:deviceId/newsletters` | auth: session; permission misc:channels.manage |
| GET | `/api/devices/:deviceId/newsletters/directory` | auth: session; permission misc:channels.manage |
| POST | `/api/devices/:deviceId/newsletters/follow` | auth: session; permission misc:channels.manage |
| GET | `/api/devices/:deviceId/newsletters/info` | auth: session; permission misc:channels.manage |
| DELETE | `/api/devices/:deviceId/newsletters/live-updates` | auth: session; permission misc:channels.manage |
| GET | `/api/devices/:deviceId/newsletters/live-updates` | auth: session; permission misc:channels.manage |
| POST | `/api/devices/:deviceId/newsletters/live-updates` | auth: session; permission misc:channels.manage |
| GET | `/api/devices/:deviceId/newsletters/message-updates` | auth: session; permission misc:channels.manage |
| GET | `/api/devices/:deviceId/newsletters/messages` | auth: session; permission misc:channels.manage |
| GET | `/api/devices/:deviceId/newsletters/messages/:serverId/download` | auth: session; permission misc:channels.manage |
| POST | `/api/devices/:deviceId/newsletters/unfollow` | auth: session; permission misc:channels.manage |
| GET | `/api/misc/statuses` | auth: session; permission misc:status.read |

### `roles.ts` (5)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/permissions` | auth: session; any-permission roles:read | users:read | users:write |
| GET | `/api/roles` | auth: session; any-permission roles:read | users:read | users:write |
| POST | `/api/roles` | auth: session; permission roles:write |
| DELETE | `/api/roles/:id` | auth: session; permission roles:delete |
| PATCH | `/api/roles/:id` | auth: session; permission roles:write |

### `schedules.ts` (4)

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/devices/:deviceId/schedules` | auth: session; permission schedules:read |
| POST | `/api/devices/:deviceId/schedules` | auth: session; permission schedules:write |
| PATCH | `/api/devices/:deviceId/schedules/:id` | auth: session; permission schedules:manage |
| POST | `/api/devices/:deviceId/schedules/:id/:action` | auth: session; permission schedules:manage |

## Frontend calls with no matching server route (0)

None — every frontend call matches a server route.

## Server routes with no caller in `src/api/requests/*.ts` (16)

These are served but not called by the vendored frontend's request
layer — they may be called from elsewhere in `src/` (pages, lib), by
webhooks, or be genuinely unused. Two spot-checked examples: `POST
/api/auth/ws-ticket` is called from `src/lib/ws.ts:81`, and `GET
/api/unified/media/thumbnail` is loaded as an image URL in
`src/features/chat/message-media.tsx:185` — neither goes through
`src/api/requests/*.ts`. PRs implementing each area must still
implement them (D11: every Lite UI feature stays functional).

| Method | Path |
| ------ | ---- |
| GET | `/api/auth/me` |
| GET | `/api/devices/:deviceId/groups/participants/export` |
| GET | `/api/devices/:id/qr-image` |
| GET | `/api/me/ratings` |
| GET | `/api/settings/gowa` |
| GET | `/api/unified/accounts` |
| GET | `/api/unified/avatar` |
| GET | `/api/unified/media/file` |
| GET | `/api/unified/media/thumbnail` |
| GET | `/health` |
| GET | `/ready` |
| POST | `/api/auth/logout-everywhere` |
| POST | `/api/auth/ws-ticket` |
| POST | `/api/webhooks/gowa` |
| POST | `/api/webhooks/gowa/:connectionId` |
| PUT | `/api/settings/gowa` |


## Unified-only routes with UI callers (PR24, D23)

Not part of the Lite server scan above (these exist only in
gowa-unified): the platform admin area (`src/pages/platform-admin.tsx`,
caller layer `src/api/requests/platform-admin.ts`) consumes the
super-admin `/api/admin` surface. Responses are raw JSON, no
`{code, results}` envelope: lists wrap as `{plans: [...]}` /
`{tenants: [...]}`, single objects are bare, tenant-create with
admin credentials answers `{tenant, admin}`. Plan update is
full-replace — the UI sends every field, including the current
`disk_quota_bytes`, or omitted fields reset to 0 (unlimited).

| Method | Path | Auth / permission |
| ------ | ---- | ----------------- |
| GET | `/api/admin/plans` | auth: session; super-admin only |
| POST | `/api/admin/plans` | auth: session; super-admin only |
| PUT | `/api/admin/plans/:id` | auth: session; super-admin only |
| DELETE | `/api/admin/plans/:id` | auth: session; super-admin only |
| GET | `/api/admin/tenants` | auth: session; super-admin only |
| POST | `/api/admin/tenants` | auth: session; super-admin only |
| PUT | `/api/admin/tenants/:id/plan` | auth: session; super-admin only |
| PUT | `/api/admin/tenants/:id/expiry` | auth: session; super-admin only |
| DELETE | `/api/admin/tenants/:id` | auth: session; super-admin only |

## Settings sections by task (PR25, D26)

No API route/call changes. Frontend routes only: the stacked
`/settings` page split into routed sections — `/settings`
(server connections), `/settings/canned` (canned replies),
`/settings/business-hours` (per-account business hours, reusing the
account-workspace panel + the existing
`GET|PUT /api/accounts/:deviceId/business-hours` above; tab/route
gated `accounts:write` as in the workspace), `/settings/inbox`
(inbox policy) — beside the existing `/settings/users` (team) and
`/settings/roles`. Section visibility reuses the existing
permission gates; nothing widened.

## Inbox empty states (PR26, D27)

Backend gap proven by the after-screenshots and fixed in Go:
`GET /api/unified/chats` now also returns `accounts[]` (tenant-
filtered, present even when a search matches nothing),
`pagination`, `device_errors`, `no_enabled_connections`,
`partial_results`, and per-chat `device_display_name` /
`device_state` — the Lite contract fields the empty states and
multi-number account name derive from (previously absent, so
`accounts` always read empty in the single binary). No new route.
Second proven gap, same pass: `GET /api/unified/avatar` for a
disconnected device panicked inside GOWA's MustLogin
(ErrNotConnected), Fiber's recover answered 401
AUTHENTICATION_ERROR, and the Lite http interceptor logged the
operator out of the inbox. Avatar resolve/fetch failures (incl.
that panic, recovered like lifecycle.go) now answer 204 no-avatar;
cross-tenant devices answer the same 204, leaking nothing.
Frontend: distinct inbox empty
states (no linked account / no chats yet / no search-or-filter
results / loading / error) derived from the existing unified-chats
response (`accounts[].state`, `data`, `no_enabled_connections`);
«ربط واتساب» links to the existing `/accounts` page and is shown
only with `accounts:write`. Status/display filter grouping, mobile
list↔conversation flow and account-name labelling are display-only;
nothing widened.
