# gowa-unified — Progress Ledger

**Goal:** one binary = GOWA (Go + whatsmeow) + Gowa-Lite UI **only** (frontend).
The Lite Node backend is NOT carried over; its features are reimplemented in Go as
new, separate files surgically injected into a GOWA fork. Zero-config: the binary
serves the Lite UI + GOWA API with no extra setup.

**Repos**
- New repo (public): `compnew2006/gowa-unified` — https://github.com/compnew2006/gowa-unified
- Base: upstream GOWA `main @ 586e6ca` (2026-12-11, "chore(deps): update whatsmeow and Go dependencies")
- Remotes: `origin` = gowa-unified, `upstream` = aldinokemal/go-whatsapp-web-multidevice
- Lite source (UI only): `~/workspace/Gowa-Lite` @ `main@0814ff8` (dedup merge)
- Method: expert-factory-pipeline (Expert Council + OpenSpec + Superpowers SDD)
  + `~/workspace/superpowers` (obra/superpowers) + `~/workspace/mattpocock-skills`

**Owner decision record (2026-12-11 03:40 EET)**
- Build the single binary. Spec + plan first, then build in the new repo, one PR per feature.
- Work in silence: no questions to the owner from now on; decide by best practice,
  record every material decision + reason here.
- Hourly short reports to the owner (done / remaining) — via cron `gowa-unified-hourly-report`.
- GATE OVERRIDE (recorded per the factory skill): the owner's explicit order above
  overrides the pipeline's approval gates for this project only — spec/plan/build
  proceed without waiting for approval, and each feature PR merges when its gates
  are green. No deploy to any live server without a separate explicit order.

**Hard constraints (non-negotiable)**
1. From Gowa-Lite take ONLY the UI (frontend). No Lite backend code moves over.
2. Surgical injection: do NOT modify existing GOWA files except minimal wiring
   (main/registration). New features live in new files/packages (e.g. `internal/lite/*`).
   `git merge upstream/main` must stay possible at all times.
3. No feature removed from either project: GOWA's full REST/webhooks/MCP/scheduling
   stay; Lite's UI features stay functional against the new Go backend.
4. Test well after each change: `go build`, `go vet`, `go test ./...`, frontend
   `npm run build` + typecheck, plus a live smoke boot (no pairing needed).
5. Base UI = Lite `main@0814ff8` ONLY. Admin-assign cross-device (unmerged worktree
   `fix/admin-assign-cross-device`) is OUT of scope unless a later decision adds it.
6. No secrets/credentials in the repo, ever. Public repo.

**Status**

| # | Item | State |
|---|------|-------|
| 0 | Repo created, GOWA base pushed | DONE 2026-12-11 |
| 1 | Spec (`docs/superpowers/specs/2026-12-11-single-binary-design.md`) | DONE 2026-12-11 |
| 2 | Plan (`docs/superpowers/plans/2026-12-11-single-binary.md`) | DONE 2026-12-11 |
| 3 | PR0 repo layout + CI gates | DONE 2026-12-11 (PR #1, merge 2a3f39d; CI green) |
| 4 | PR1 embed Lite frontend + serve at `/` | DONE 2026-12-11 (PR #2, merge b3ebab1; CI green — Go 1m46s, frontend 18s) |
| 5 | PR2 tenant/plan model + super-admin | DONE 2026-12-11 (PR #3, merge 1c25e7c; CI green — Go 2m10s, frontend 15s) |
| 6 | PR3 auth (admin login/sessions, passcode bootstrap) | DONE 2026-12-11 (PR #4, merge 3eb38f6; CI green — Go 2m39s, frontend 23s) |
| 7 | PR4 devices/accounts + gateway connections | DONE 2026-12-11 (PR #5, merge 6d536bd; CI green — Go 2m20s, frontend 15s) |
| 8 | PR5 unified inbox (read) | DONE 2026-12-11 (PR #6, merge 3c0a8c4; CI green — Go 1m58s, frontend 18s; branch feat/lite-pr5-inbox-read) |
| 9 | PR6 send/receive + webhooks | DONE 2026-12-11 (PR #7, merge c39bd08; CI green — Go 2m47s, frontend 16s) |
| 10 | PR7 schedules | DONE 2026-12-11 (PR #8, merge f54b19d; CI green — Go 2m8s, frontend 21s) |
| 11 | PR8 canned responses | DONE 2026-12-11 (PR #9, merge fe649cf; CI green — Go 2m1s, frontend 13s) |
| 12 | PR9 roles/permissions | DONE 2026-12-11 (PR #10, merge 55fa3c3; CI green — Go 2m10s, frontend 17s) |
| 13 | PR10 analytics | DONE 2026-12-11 (PR #11, merge d057f9d; CI green — Go 2m22s, frontend 16s) |
| 14 | PR11 groups | DONE 2026-12-11 (PR #12, merge 0e5e835; CI green — Go 2m9s, frontend 12s) |
| 15 | PR12 notes/ratings/chat lifecycle | DONE 2026-12-11 (PR #13, merge e9429b7; CI green — Go 2m53s, frontend 16s) |
| 16 | PR13 business hours | DONE 2026-12-11 (PR #14, merge a4dea54; CI green — Go 2m30s, frontend 11s) |
| 17 | PR14 dedup job | DONE 2026-12-11 (PR #15, merge 935cee9; CI green — Go 2m46s, frontend 23s) |
| 18 | PR15 backups + settings | DONE 2026-12-11 (PR #16, merge 6e0af5d; CI green — Go 2m18s, Frontend 11s) |
| 19 | PR16 embedded/local account from the UI (D1, TOP PRIORITY) | DONE 2026-12-12 (PR #17, merge 2a13335; CI green — Go 2m29s, Frontend 16s; screenshots waived) |
| 20 | PR17 AuthStatus: admin-exists vs passcode-setup (D2) | DONE 2026-12-12 (PR #18, merge 1cf16dc; CI green — Go 2m6s, Frontend 19s) |
| 21 | PR18 Groups unread badge cleanup — prune cached_messages of removed devices (R-E3 fix) | DONE 2026-12-12 (PR #19, merge 8fcd94b; CI green — Go 2m22s, Frontend 14s) |
| 22 | PR19 Setup passcode field (D34 fix) | DONE 2026-12-12 (PR #20, merge 2854839; CI green — Go 1m59s, Frontend 11s) |
| 23 | PR20 GitHub release v0.0.1 prep (D35) | DONE 2026-12-12 (PR #22, merge a4f5ab7; CI green — Go 2m4s, Frontend 21s; tag v0.0.1 pushed, release published with 8 artifacts + 2 checksums) |
| 24 | PR21 Misc Statuses & Channels unavailable state (D33 fix) | DONE 2026-12-12 (PR #25, merge 96fe352; CI green — Go 2m27s, Frontend 13s; Lite 9366c12) |
| 25 | PR22 English-only device/account names on creation | TODO (was PR16 — resequenced 2026-12-11, owner order ~22:35 EET) |
| 26 | PR23 real per-tenant storage limit (disk quota) | TODO (was PR17 — resequenced 2026-12-11, owner order ~22:37 EET) |
| 27 | PR24 super-admin first-run landing | TODO (was PR18 — resequenced 2026-12-11, owner bug report ~22:47 EET) |
| 28 | PR25 navigation labels + settings by task (UI item 4, P1) | TODO (queued after PR24, before Final — owner UI file 2026-12-11 ~22:55 EET) |
| 29 | PR26 inbox empty states + mobile two screens (UI item 5, P1) | TODO (after PR25 — owner UI file 2026-12-11 ~22:55 EET) |
| 30 | PR27 users table + roles screen (UI item 6, P2) | TODO (after PR26 — owner UI file 2026-12-11 ~22:55 EET) |
| 31 | Final verify + converge + archive | TODO |

**Decisions log**
- 2026-12-11: repo name `gowa-unified`, public (GOWA MIT; Gowa-Lite Proprietary — see NOTICE.md; corrected 2026-12-11, was wrongly "both parents public/MIT"). Fresh repo
  (not a GitHub fork) with `upstream` remote added, so upstream updates merge cleanly.
- 2026-12-11: base = upstream main @ 586e6ca (latest), not the Nov 28 local clone.

**Hourly log**
- 2026-12-11 ~03:40 EET: project ordered; repo created; spec+plan coordinator started.
- 2026-12-11 ~03:55 EET: spec written (`docs/superpowers/specs/2026-12-11-single-binary-design.md`).
  Ruling: upstream `.gitignore:42` ignores `docs/superpowers/` — the spec/plan are
  force-added (`git add -f`) as tracked exceptions; the ignore rule itself is
  NOT modified (surgical rule). Commit identity: repo-local
  `noiemany <51255434+compnew2006@users.noreply.github.com>` (same as Gowa-Lite).

**Decisions log (continued)**
- 2026-12-11: SDD ledger = this file (PROGRESS.md). The superpowers
  `.superpowers/sdd/` workspace holds briefs/reports/review packages only.
- 2026-12-11 (PR0): pre-existing `usecase/TestStickerGIFConversionFailureCleansUp`
  fails ONLY in this sandbox (ffmpeg group/world-writable); GitHub-runner CI
  is green (`go test ./...` passed in 2m36s on PR #1). Ruling: sandbox-only,
  out of scope; CI is the arbiter for `go test ./...`. Do NOT weaken lite-ci.yml.
- 2026-12-11 (PR0): merged PR #1 (`feat/lite-pr0-layout-ci`, commit 4284997,
  merge 2a3f39d). Diff surface vs upstream: 6 NEW files only, +50 lines —
  `src/internal/lite/{store,service,handler,ws,jobs}/doc.go` +
  `.github/workflows/lite-ci.yml`. Zero modifications to GOWA-owned files.
  Merged main verified locally (build OK, vet OK). Worktree removed.
- 2026-12-11: spec decisions D1–D12 recorded in the spec appendix (serving,
  layout, API base, Lite DB, vendored dist, auth, device scope, gateways,
  dedup, backups, no-removals, gates).
- 2026-12-11 (PR1): Lite UI embedded + served at `/` (spec D1/D5).
  Committed locally on `feat/lite-pr1-embed-ui` (see task-1-report.md for
  SHA); NOT pushed, no PR created — coordinator handles that after review.
  Diff surface vs upstream: 3 modified files, all minimal wiring —
  `src/cmd/rest.go` (Lite `Use` mount at `/`, gowa-ui `Get` moved `/`→`/gowa`),
  `src/cmd/stored_static_test.go` (gowa-ui fallback now asserted at `/gowa`,
  Lite asserted at `/`), `.github/workflows/lite-ci.yml` (frontend stub job
  REPLACED by a real check: checkout Gowa-Lite@0814ff8 + rebuild via
  `scripts/rebuild-lite-ui.sh --check`, fail on diff). New files:
  `src/internal/lite/ui/{embed.go, embed_test.go, inventory.md,
  dist/ (index.html + 55 assets, 1.7M)}`, `scripts/rebuild-lite-ui.sh`,
  `src/cmd/lite_ui_mount_test.go`. Zero other GOWA-owned files touched.
  Design rulings (see task-1-report.md): reserved-prefix list extended
  beyond the brief with GOWA REST first segments (`/app`, `/chat`, `/ws`,
  …) because the Lite mount sits before the device-scoped group (D11);
  exact `GET /chats` collision (GOWA ListChats API vs Lite landing page)
  disambiguated by Accept (`text/html` → SPA, else API). Inventory:
  151 server endpoints (GET 62, POST 65, PUT 9, PATCH 7, DELETE 8).
  `usecase/TestStickerGIFConversionFailureCleansUp` still fails in this
  sandbox only — reproduced identically on pristine base 00131ae.
- 2026-12-11 (PR1 fix round 1/5): 2 Important findings fixed (see
  task-1-report.md §8). (1) rebuild script guard now also checks
  `git diff --cached --quiet` — a staged-only change previously passed
  the guard (proven: old `git diff --quiet` exits 0 on staged-only).
  (2) Lite mount gated on `AppUIEnabled` (coordinator ruling, spec D11):
  UI-disabled restores the original `/` disabled JSON and skips the Lite
  mount; `/gowa` keeps its disabled JSON. New `TestLiteUIMountDisabled`.
- 2026-12-11 (scope change, owner order ~05:30 EET): multi-tenancy is
  REQUIRED from the start — TRUE multi-tenancy in ONE process (shared
  binary, `tenant_id` scoping on all Lite tables, devices mapped to
  tenants). The silo model (one binary per tenant) is demoted to a
  deployment option, NOT the product model. Owner's knobs per tenant:
  storage quota, number of accounts (WhatsApp devices), subscription end
  date, plans (packages). Rulings R-T1–R-T8 recorded in the spec appendix
  as D13–D20: R-T1 passcode bootstrap creates the platform super-admin
  (tenant_id NULL), who then creates tenants + tenant admins; R-T2
  "number of accounts" = `plans.max_devices`, `max_users` = max Lite
  users, storage quota = bytes; R-T3 `tenant_id` NOT NULL on all Lite
  tenant-owned tables; R-T4 every query tenant-scoped, cross-tenant
  access → 404 (not 403); R-T5 quota enforcement at device creation /
  user creation / media upload-ingest; R-T6 expired tenant login blocked
  with `TENANT_EXPIRED` + renewal notice, data retained, super-admin
  extends expiry to restore access; R-T7 GOWA's `whatsapp.db` NOT
  tenant-scoped, device→tenant mapping in the Lite DB; R-T8 super-admin
  routes under `/api/admin` (platform scope), tenant admins scoped to
  their tenant. Billing/payment collection is OUT of scope — super-admin
  assigns plans/expiry manually. Sequencing: spec + plan updated before
  PR2; PR1 finished unaffected (PR #2, merge b3ebab1). Renumbering: new
  PR2 tenancy inserted first; old PR2–PR14 → new PR3–PR15; Final is now
  Task 16.
- 2026-12-11 (PR2): tenant/plan model + super-admin (spec D13–D20).
  Committed locally on `feat/lite-pr2-tenancy` (SHA in task-2-report.md);
  NOT pushed, no PR created — coordinator handles that after review. Diff surface vs upstream: 2 modified files, both minimal
  wiring — `src/cmd/rest.go` (one mount: `registerLiteAPI(apiGroup)`,
  `apiGroup.Group("/api")`, before the device-scoped group) and
  `src/go.mod` (`golang.org/x/crypto v0.61.0` indirect → direct, same
  version, no new dependency — bcrypt for password hashes). New files:
  `src/internal/lite/store/{store,migrations,tenancy}.go`,
  `src/internal/lite/service/{tenancy,tenant_context}.go`,
  `src/internal/lite/handler/{tenancy,admin}.go`, plus tests
  `store/tenancy_test.go`, `service/tenancy_test.go`,
  `handler/tenancy_test.go`. Zero other GOWA-owned files touched.
  Inventory (Lite@0814ff8 `server/db/schema.ts`): 35 tables, recorded as
  a comment block atop `migrations.go` with the owning PR per table.
  Migration 001 creates tenants/plans/users/tenant_devices/
  tenant_storage_usage (+ schema_migrations); `users.tenant_id` NULLABLE
  only for `super_admin`, enforced by CHECK (coordinator ruling) — PR3
  migration 002 must create sessions/roles/role_permissions ONLY, never
  re-create users. Known gaps for PR3 (see task-2-report.md §7):
  `/api/admin` routes are unauthenticated in PR2 (no session store yet);
  the HTTP setup route and the real login flow land in PR3.
  `usecase/TestStickerGIFConversionFailureCleansUp` still fails in this
  sandbox only — reproduced identically on pristine base b3f106b.

**Stall 2026-12-11 (recorded by parent)**
- PR2 idle 08:02→12:26 EET (~4.5h): implementation + review round 1 done (4522f79, 8e169a5), then the build coordinator went silent — no push, no PR, no blocker recorded. Cause: coordinator stall, not a technical blocker. Owner caught it by asking «ليه» after repeated «مفيش جديد» reports.
- FIX (owner order 12:30 EET): (1) hourly report now has a mandatory stall check — «متوقف» after 60 min without activity, never «مفيش جديد» when stalled; (2) new 30-min stall watchdog cron (gowa-unified-stall-watchdog) reports stalls to the parent; (3) takeover rule: if a stall is confirmed twice, the parent takes over the pending mechanical step itself (gates, push, PR) instead of nudging again.
- Update 12:35 EET (owner): watchdog interval 30m → 15m, stall threshold 60 → 30 min (interval alone wouldn't catch stalls faster).
- 2026-12-11 (PR2 merged): PR #3, merge 1c25e7c. Unblocked by parent order
  12:26 EET. The fix-round-1 implementer's handoff never reached the
  coordinator — commit 8e169a5 (08:02 EET) was found in the branch with its
  fix-report appendix (23/23 lite tests, corrupt-DB smoke OK). Scoped
  re-review skipped per the parent's unblock order; coordinator gates + CI
  green are the verification. Coordinator gates (worktree, 12:26–12:30 EET):
  go build OK, go vet OK, lite+cmd tests OK, full `go test ./...` green
  except the sandbox-only usecase failure, rebuild-lite-ui.sh --check OK,
  smoke boot OK (`/health` 200, `/` Lite HTML, plan + tenant + admin
  created over HTTP 201). Merge conflict vs main@6a45750 (parent's
  stall-record commit) in PROGRESS.md only — resolved in-branch (merge
  cdae8df, kept both blocks: PR2 decisions + stall record). CI green on
  the merge commit (Go 2m10s, Frontend 15s). Merged main verified locally
  (build/vet OK, lite+cmd tests pass). Worktree removed, branch deleted
  (local + remote). Diff surface vs upstream: 2 modified GOWA-owned files
  (`src/cmd/rest.go` +36 wiring, `src/go.mod` x/crypto indirect→direct,
  same version) + 11 new files under
  `src/internal/lite/{store,service,handler}` + tests. Known gap carried
  to PR3: `/api/admin` unauthenticated until PR3 wires RequireAuth +
  super-admin check at the RegisterAdminRoutes seam; no deploy before PR3.
- 2026-12-11 (PR3 merged): PR #4, merge 3eb38f6. Auth (spec D6,
  D13–D20): migration 002 (sessions/roles/role_permissions/
  user_preferences + users.role_id ALTER + backfill; roles seeded with
  Lite's exact sets); AuthService (Login/Logout/LogoutEverywhere/Me/
  ValidateSession/AuthStatus/Setup/UpdatePreferences/IssueWsTicket/
  ConsumeWsTicket) + RequireAuth/RequireSuperAdmin; 8 routes;
  `/api/admin` now guarded (closes the PR2 interim); boot warns on
  stale ADMIN_PASSCODE. Review ❌ → fix round 1/5 (84faa2b: Critical 1
  `allowed_device_ids`/`allowed_device_pairs` as `[]` in the shared
  user-response builder, all five endpoints, + test) → scoped re-review
  GO. CI green (Go 2m39s, Frontend 23s). Merged main verified locally
  (build/vet OK, lite+cmd tests pass). Worktree removed, branch deleted.
  Diff surface vs upstream: 1 modified GOWA-owned file (`src/cmd/
  rest.go`, registerLiteAPI wiring + boot guard) + new files under
  `src/internal/lite/{store,service,handler}` + tests. Rulings: R1
  sessions.tenant_id NULLABLE (platform marker); R2 user_preferences in
  002 — PR15 must not re-create it (recorded in the migrations.go
  inventory comment; the plan's Task 15 text never named the table, so
  no plan edit was needed); R3 no passcode-login path (deliberate —
  Lite's version is the Dec 2 bootstrap trap; UI never calls it); R-A1
  D6 downgraded to warn-only (spec amended above). 8 review minors
  deferred to final triage. PR9 carry-over: Setup counts ALL
  super-admins — PR9 must define super-admin deactivation/recovery
  semantics (a deactivated sole super-admin blocks Setup forever).
- 2026-12-11 (PR4 merged): PR #5, merge 6d536bd. Devices + gateway
  connections (spec D7/D8, D13–D20): migration 003 (gowa_connections +
  user_device_access); GatewayService + remote GOWA client (Basic Auth,
  per-connection webhook secret, AES-256-GCM enc:v1: secrets, probe on
  save); DeviceService over GOWA's IDeviceUsecase (JID identity);
  20 routes behind RequireAuth. Review ❌ → fix round 1/5 (c3876a8:
  C1 DNS hostnames validate, C2 atomic MigrateDeviceMapping, I1 remote
  devices filtered by tenant mapping, I2 remote devices in GET /devices
  + server-side resolution, I3 no-redirect binary client, I4
  super-admin reads via TenantFromSession) → scoped re-review GO
  (all 6 addressed, no scope creep, no new breakage). CI green (Go
  2m20s, Frontend 15s). Merged main verified locally (build/vet OK,
  lite+cmd tests pass). Worktree removed, branch deleted. Diff surface
  vs upstream: 1 modified GOWA-owned file (`src/cmd/rest.go`, mount +
  ordering comment) + new files under `src/internal/lite/{store,
  service,handler}` + tests. Rulings: R5 mount-order fix (admin group
  LAST — standing rule); R6 no permission checks (PR9 owns RBAC); R7
  no adopt/claim flow (deferred gap); R8 no CONNECTION_HAS_DEVICES
  gate (lands with PR5 caches); R9 super-admin owns no devices (read
  visibility only); R10 reconnect 500 pass-through; R11 mount-order
  trap documented. Re-review observations deferred to final triage:
  (1) zero-known comment says DEVICE_CONNECTION_UNKNOWN but code
  returns NOT_FOUND; (2) zero-known path has no direct test; (3)
  connection-less op on a mapped device whose gateway is down yields
  404 rather than unreachable (disappears with PR5 caches).
- 2026-12-11 (PR5 merged): PR #6, merge 3c0a8c4. Unified inbox, read
  (spec §2.2/§2.3, D7, D13–D20): migration 004 (8 Lite tables +
  connection_devices cache); InboxService (unified list, messages,
  lists, read/unread, favourite, mute, media, thumbnails, avatars);
  14 routes on the shared authed group (admin LAST); R8 gate +
  I2 cache-first resolution. Review ❌ → fix round 1/5 (8dab8ac:
  Critical 1 camelCase proxy keys + round-trip test, Important 1
  user-scoped list-membership DELETE + two-user test) → scoped
  re-review GO (both addressed, no scope creep, no new breakage).
  CI green (Go 1m58s, Frontend 18s). Merged main verified locally
  (build/vet OK, lite+cmd tests pass). Worktree removed, branch
  deleted. Diff surface vs upstream: 1 modified GOWA-owned file
  (`src/cmd/rest.go`, inbox mount + two fetcher closures) + new files
  under `src/internal/lite/{store,service,handler}` + tests;
  DeviceService/GatewayService gains (cache-first resolution, R8 gate,
  FetchForDevice). Rulings: R12 route deferrals (archive/pin/block/
  clear/delete → PR12; history/send/etc. → PR6); R13 last-message text
  omitted (PR6 enriches from cached_messages); R14 unread/seq interim
  proxies (PR6 fixes properly); R15 remote mutations skip existence
  check (PR6/12 decision); R16 unsigned media proxy URL; R17
  first-contact fan-out remains by design; R18 thumbnail gaps. 7
  review minors deferred to final triage. PR6 carry-overs: exact
  seq-based unread + last-message enrichment from cached_messages
  population; remote-mutation existence verification decision.
- 2026-12-11 (PR6 merged): PR #7, merge c39bd08. Send/receive + webhooks + live WS
  (spec §2.2/§2.3, D7, D13–D20): SendService (text/media/reaction/revoke/forward/
  history, Lite idempotency), EventIngest (bounded-async whatsmeow sink + GOWA
  webhook receiver, HMAC per-connection stored secret), ws.Hub (ticket auth,
  BRIDGE_STATUS, batching, presence, tenant-scoped broadcast), migration 005
  (sent_message_idempotency, processed_gateway_events, unique seq index).
  PR5 carry-overs DONE: exact seq-based unread + last-message previews from
  cached_messages; R15 decided — VERIFY embedded, remote gateway call is itself
  the verification. Review ❌ → fix round 1/5 (f75fb8d: I1 presence fail-closed
  + wired checker, I2 webhook connection↔device tenant check, M4 legacy route
  stamps first-enabled connection id) → scoped re-review GO (all 3 addressed,
  no scope creep; re-reviewer noted two full-gate flakes under load — handler
  once, cmd TestMcpDocumentUpload i/o-timeout once — both pass standalone,
  consistent with sandbox load contention, not the fix). CI green (Go 2m47s,
  Frontend 16s). Merged main verified locally (build/vet OK, lite+cmd tests
  pass). Worktree removed, branch deleted. Diff surface vs upstream: 2 modified
  GOWA-owned files (`src/cmd/rest.go` wiring + `src/infrastructure/whatsapp/
  client_events.go` hook registry) + new files under `src/internal/lite/
  {store,service,handler,ws}` + tests. Deferred to final triage: D1–D4 + M1–M11
  (incl. M6 super-admin tenant-"" sends, M7 media quota re-checked on replay).
  Live pairing-flow check of presence still open (no pairing performed).
- 2026-12-11 (PR7 merged): PR #8, merge f54b19d. Schedules (spec §2.2/§2.3,
  D7, D13–D20): jobs.Scheduler thin adapter over GOWA's ScheduleService
  (zero worker/lease duplication; worker stays GOWA's, started by
  cmd/root.go); service.ScheduleService (tenant-scoped CRUD +
  pause/resume/cancel, Lite ownership rule, recreate-then-cancel
  reschedule, can_manage); handler.RegisterScheduleRoutes (8 inventory
  routes); migration 006 (schedule_ownership). Review GO (0 Critical,
  0 Important, 5 Minor — M1 reschedule error code, M2 ?limit=0, M3
  DeleteScheduleOwnershipAll dead code, M4 remote backend test gap,
  M5 sID helper; all deferred to final triage). Coordinator gates:
  two full-suite runs each flaked once on a different test (handler
  TestScheduleInboxRoutes once, cmd TestMcpDocumentUpload once) — both
  pass standalone and in the other full run; ruled sandbox load
  contention (same pattern as PR6 re-review), not the fix. CI green
  (Go 2m8s, Frontend 21s). Merged main verified locally (build/vet OK,
  lite+cmd tests pass). Worktree removed, branch deleted. Diff surface
  vs upstream: 1 modified GOWA-owned file (`src/cmd/rest.go`, 11 lines
  wiring) + new files under `src/internal/lite/{store,service,handler,
  jobs}` + tests. Deferred: live fire needs a paired device (lease-level
  exactly-once proven); CHAT_DELETED/redaction → PR12; permissions → PR9.
- 2026-12-11 (PR8 merged): PR #9, merge fe649cf. Canned responses (spec
  §2.2/§2.3, D7, D13–D20): store repo + CannedService (tenant-scoped CRUD,
  title 1–100 / body 1–4000 validation, author stamping) + 4 inventory
  routes; migration 007 (canned_responses). R19 (coordinator ruling):
  canned responses are team-global within the tenant per Lite's verified
  source — GET open to any logged-in user, no owner filter; only writes
  gated (settings:write, PR9); the plan's "not visible without
  permission" line superseded. Review GO (0 Critical, 0 Important,
  6 Minor — M1 report wording on empty-patch PUT (Lite is 400, not 404,
  so Go 400 is exactly right), M2 validate-after-fetch order, M3 unused
  agent var in test, M4 no author-deletion test, M5 super-admin list-empty
  undocumented, M6 shared decodeJSON double-write quirk; all deferred to
  final triage). Reviewer verified the R19 Lite citations directly.
  Coordinator gates: one scoped-run flake on cmd TestMcpDocumentUpload
  (i/o timeout) — passes standalone; sandbox load contention. Full suite
  green except the sandbox-only usecase failure. CI green (Go 2m1s,
  Frontend 13s). Merged main verified locally (build/vet OK, lite+cmd
  tests pass). Worktree removed, branch deleted. Diff surface vs
  upstream: 1 modified GOWA-owned file (`src/cmd/rest.go`, +6 lines
  wiring) + new files under `src/internal/lite/{store,service,handler}`.
  Writes stay open to any authenticated user until PR9 enforces
  settings:write (brief-sanctioned interim, same as PR4–PR7).
- 2026-12-11 (PR9 merged): PR #10, merge 55fa3c3. Roles/permissions
  (spec §2.2/§2.3, D7, D13–D20): RequirePermission/RequireAnyPermission
  middleware, 10-resource/31-key catalog, RoleService, UserService,
  user/role CRUD handlers, gates applied per inventory to every
  implemented lite route; migrations 008 (roles.tenant_id) + 009
  (roles rebuild, per-tenant UNIQUE name/slug). R20: super-admin
  denied at the gate (403) on tenant routes. R21: role permission
  sets are the source of truth (no admin short-circuit). C1: Setup
  counts ACTIVE super-admins only; last-active deactivation refused.
  C2: chats:revoke bypass. Plan correction: admin has 31 permission
  keys, not 32 (verified Lite-exact). Review ❌ (2 Critical, 5
  Important, 3 Minor) → fix round 1/5 (87c47cb: all 10 items fixed
  incl. the FK-safe migration 009 rebuild) → scoped re-review GO (all
  10 addressed, no scope creep; 3 non-blocking observations on the
  FK toggle recorded in the re-review §5). CI green (Go 2m10s,
  Frontend 17s). Merged main verified locally (build/vet OK, lite+cmd
  tests pass on rerun — one merged-main run flaked on cmd
  TestMcpDocumentUpload i/o-timeout + a handler load flake, both pass
  standalone; sandbox load contention). Worktree removed, branch
  deleted. Diff surface vs upstream: 1 modified GOWA-owned file
  (`src/cmd/rest.go`, mount wiring) + inventory.md:140 correction +
  new files under `src/internal/lite/{store,service,handler}`.
  Deferred to final triage: M3 bare device ids (no stamping); the
  re-review's 3 FK-toggle observations.
- 2026-12-11 (PR10 merged): PR #11, merge d057f9d. Analytics (spec
  §2.2/§2.3, D7, D13–D20): AnalyticsService (Riyadh day bounds, fixed
  UTC+3) + 2 routes behind RequireAuth + analytics:read, camelCase
  wire shape (verified against Lite's contract + the vendored
  dashboard bundle); CountCachedMessagesByDay in store/events.go.
  DG-1 (deferred gap, owning PR: PR12): openChats/waitingChats/
  closedToday/assignedNow/per-agent closedToday returned as
  documented 0 placeholders (chat_assignments / chat_lifecycle_events
  do not exist yet) — not invented figures; reviewer confirmed DG-1
  legitimate on all three axes and independently recomputed a
  hand-computed figure (A unrestricted 5 received / 3 sent). No
  migration. Review GO (0 Critical, 0 Important, 1 Minor — agent
  sort is Go byte order, not Arabic localeCompare; deferred to final
  triage). CI green (Go 2m22s, Frontend 16s). Merged main verified
  locally (build/vet OK, lite+cmd tests pass). Worktree removed,
  branch deleted. Diff surface vs upstream: 1 modified GOWA-owned
  file (`src/cmd/rest.go`, +10 lines wiring) + new files under
  `src/internal/lite/{store,service,handler}`.
- 2026-12-11 (PR11 merged): PR #12, merge 0e5e835. Groups (spec
  §2.2/§2.3, D7, D13–D20): GroupService delegating to GOWA's group
  usecase (embedded) / gateway /group/* (remote); all 20 inventory
  routes (`groups.ts`) behind RequireAuth + groups:read/write/manage;
  mount in rest.go only (+11 lines); FetchRawForDevice (remote CSV
  export), ListCachedGroupChatRefs; no migration; 24 new tests.
  Review ❌ (0 Critical, 1 Important, 7 Minor) → fix round 1/5
  (b5c3613: I1 unified merge syncs the embedded record's name/topic
  with the merged values per Lite group-directory.ts:343-368 — M2
  resolved by the same sync; M7 inventory note) → scoped re-review
  GO (RED→GREEN independently reproduced on both new tests; gates
  green; no scope creep). Coordinator gates: build/vet OK, lite+cmd
  tests OK, full suite green except the sandbox-only usecase failure
  + one TestScheduleInboxRoutes load flake (passes standalone),
  rebuild check OK. CI green (Go 2m9s, Frontend 12s). Merged main
  verified locally (build/vet OK, lite+cmd tests pass). Worktree
  removed, branch deleted. Diff surface vs upstream: 1 modified
  GOWA-owned file (`src/cmd/rest.go`, +11 lines wiring) + new files
  under `src/internal/lite/{service,handler,store,ui}`. Deferred to
  final triage: M1 (unconnected list 500 vs Lite 502), M3 (photo
  filename-only 400 vs Lite remove-photo), M4 (no panic recovery in
  unified lister), M5 (account sort byte order vs Arabic
  localeCompare), M6 (export filename computed but discarded by
  handler). Smoke: unconnected device → 500 ErrWaCLI; cross-tenant
  → 404; unified groups → 200 empty. No pairing performed.
- 2026-12-11 (PR12 merged): PR #13, merge e9429b7. Notes/ratings/
  chat lifecycle (spec §2.2/§2.3, D7, D13–D20): LifecycleService +
  21 routes + migration 010 (7 tables, tenant_id NOT NULL,
  cross-tenant → 404); PR5 deferrals (archive/pin/block/clear/
  delete), PR7 CHAT_DELETED (KEEP ruling — no cancel-on-delete, new
  writes 404), PR10 DG-1 (all 5 analytics fields wired to real
  counts), GET /api/me/ratings. Two smoke-found bugs fixed +
  regression-tested: archive on disconnected device → 401 (GOWA
  MustLogin panic; now synced_remote:false, local write applies);
  %40 JID mangling (decodeRouteParam/lifeTarget in all 16 chat
  routes). Ponytail trim applied (dead wrappers removed, duplicate
  chatContentAccess merged, isSupervisor inlined). Review GO
  (0 Critical, 0 Important, 9 Minors deferred to final triage;
  Lite citations spot-checked incl. the supervisor correction —
  hasSupervisorView includes the admin role). CI green (Go 2m53s,
  Frontend 16s). Merged main verified locally (build/vet OK,
  lite+cmd tests pass). Worktree removed, branch deleted. Diff
  surface vs upstream: 1 modified GOWA-owned file (`src/cmd/rest.go`,
  +8 mount lines) + new/changed files under
  `src/internal/lite/*`. Coordinator flags carried forward:
  (1) pre-existing %40 gap in inbox/schedules/groups/send handlers —
  follow-up PR; (2) MarkChatRead redacted reply deferred (TBD);
  (3) supervisor correction verified — other PRs with the old
  permission-only reading should be checked.
- 2026-12-11 (PR13 merged): PR #14, merge a4dea54. Business hours
  (spec §2.2/§2.3, D7, D13–D20): BusinessHoursService + GET/PUT
  /api/accounts/:deviceId/business-hours (accounts:read/write) +
  migration 011 (6 tables, tenant_id NOT NULL, cross-tenant → 404);
  daily-reset + call auto-reject tables schema-only. Rulings
  ([مؤكد] from Lite code): timezone = device utc_offset_min (default
  180, Riyadh); enforcement = inbound-message hook after persistence
  in EventIngest.Ingest (WS + webhook alike, Lite
  upstream-relay.ts:591), no send-path enforcement. Review NEEDS
  FIXES (0 Critical, 2 Important, 7 Minors deferred) → fix round
  1/5 (ad031a2: I-1 claim atomicity via new withImmediateTx helper —
  BEGIN IMMEDIATE + concurrency test with RED reproduced on old
  code; I-2 DeviceOwnJID wired in HandleIngestEvent) → scoped
  re-review GO (both addressed, RED reproduced independently;
  withImmediateTx minimal, no existing helper could serve it).
  CI green (Go 2m30s, Frontend 11s). Merged main verified locally
  (build/vet OK, lite+cmd tests pass). Worktree removed, branch
  deleted. Diff surface vs upstream: 1 modified GOWA-owned file
  (`src/cmd/rest.go`, +29/−1 mount + hook wiring) + new/changed
  files under `src/internal/lite/*`. Deferred: daily-reset routes,
  call auto-reject routes (settings in PR15 KV), inbox-policy +
  close-ratings (PR15), close-rating prompt send (PR15).
- 2026-12-11 (PR14 merged): PR #15, merge 935cee9. Media dedup job
  (spec §2.2/§2.3, D9, D13–D20): DedupJob (Start/Stop/Sweep) +
  tenant-scoped media_dedup repo + migration 012; SHA-256 streaming
  hash, backup-rename-then-link, never delete the last copy, skip
  files < 60s, 15-min sweep, first run 5 min after boot,
  LITE_DEDUP_DRY_RUN, overlap guard. Media dir verified from code:
  statics/media (config.PathMedia), whole tree recursively. Tenant
  ruling: a file's tenant cannot be decided from disk, so the job is
  bound to one (tenantID, dir) pair and wiring starts it only while
  exactly one tenant exists (boot + per-tick re-check; second tenant
  pauses it). Review NEEDS FIXES (0 Critical, 1 Important
  report-only, 1 Minor deferred) → fix round 1/5 (report-only:
  §3 was wrong — scheduled sends live in
  storages/scheduled/<jobID>/ and incoming images are also
  downloaded to storages/ flat files with no cleanup; §3 corrected,
  storages/ coverage gap recorded as a deferred design decision) →
  scoped re-review GO (both claims confirmed independently against
  the code; 4 non-blocking nits recorded for final triage, incl. the
  appendix's wrong worktree location for the report diff). CI green
  (Go 2m46s, Frontend 23s). Merged main verified locally (build/vet
  OK, lite+cmd tests pass on rerun — one merged-main run flaked on
  a handler load flake, passes standalone; sandbox load contention).
  Worktree removed, branch deleted. Diff surface vs upstream:
  1 modified GOWA-owned file (`src/cmd/rest.go`, +49/−0 wiring
  only) + new/changed files under `src/internal/lite/*`. Deferred:
  per-tenant media roots (needs an owner decision on media layout),
  pre-migration backup hook for 012 (PR15), no dedup HTTP API, no
  senditems/qrcode dedup.

**License fix 2026-12-11 (owner order — most important)**
- CONTRADICTION FOUND (owner): GitHub shows the repo as MIT (GOWA LICENCE.txt), but the vendored Gowa-Lite UI (Lite @0814ff8) is Proprietary — evaluation only, no commercial/production/distribution/hosting use without a written commercial license from @compnew2006 (the owner himself). PROGRESS.md wrongly said "both parents public/MIT" — corrected above.
- FIX (parent, docs-only, main): NOTICE.md (license split + no-distribution rule), README "Licensing" section, full UI license text copied verbatim to src/internal/lite/ui/LICENSE-GOWA-LITE (outside dist/, so rebuild-lite-ui.sh --check is unaffected — it diffs dist/ only). Combined binary must NOT be distributed to anyone without a written commercial license for the UI. Verified: no GitHub releases, no tags on origin (local v1.x/v2.x tags are upstream GOWA's, never pushed), no deploy — nothing has been distributed.
- OPEN (owner decision): relicense the Gowa-Lite UI to MIT (he owns it — one word makes the whole binary cleanly MIT) or keep it Proprietary.
- FOLLOW-UP (deferred): rebuild-lite-ui.sh should copy/verify LICENSE-GOWA-LITE on every rebuild so the copy never goes stale.
- DECIDED 20:00 EET (owner): keep the Gowa-Lite UI Proprietary as-is. No relicense to MIT. The no-distribution rule in NOTICE.md stands — the combined binary must not be distributed to anyone without his written commercial license for the UI.

**Ponytail adopted 2026-12-11 (owner order ~20:01 EET)**
- Ponytail (DietrichGebert/ponytail, MIT, 209,141 stars): "lazy senior dev" rules — smallest change that fully solves the task, reuse-first ladder (existing code → stdlib/platform → installed dep → one line → minimum code), deletion beats addition, bug fix at the root cause once. Installed as workspace skill `ponytail` (verbatim SKILL.md). Adoption doc: docs/superpowers/ponytail.md (force-added, like spec/plan).
- Level: full (default). NOT ultra (never question the owner's ordered scope), NOT lite (no questions to the owner). Applies inside the plan's task boundaries from PR12 onward; reviewer in every PR must flag unnecessary new code. Never cut: tenant isolation, auth, validation, error handling, security, tests for non-trivial logic. Benchmark claims (-53% code, -45% tokens) are the author's own, not a promise here — expected gain is smaller diffs + reuse-first reviews.

**PR16 queued 2026-12-11 (owner order ~22:35 EET) — English-only device/account names on creation**
- Queued as PR16, after PR15 merges and before Final verify. Spec §2 criterion 11 + §5 checklist + decision D21 (R-N1–R-N5); plan Task 16 inserted, Final renumbered to Task 17.
- Parent decisions (recorded in the spec, not re-asked): (R-N1) rule `^[A-Za-z][A-Za-z0-9 _-]*$`, reject anything else with 400 naming the rule; (R-N2) scope = creation endpoints for devices and accounts, tenant-scoped, all tenants, no per-tenant override — a rename sharing the same validation helper inherits the rule; (R-N3) existing non-English names grandfathered, never renamed/blocked; (R-N4) server-side enforcement in Go only, do NOT rebuild the vendored Lite UI; (R-N5) Ponytail-full, smallest change, reuse the existing validation helper if one exists, one small test per risky path. One PR, gates green, CI green, merge when green. No live deploy.

**PR17 queued 2026-12-11 (owner order ~22:37 EET) — real per-tenant storage limit (disk quota)**
- Queued as PR17, after PR16 and before Final verify. Spec §2 criterion 12 + §5 checklist + decision D22 (R-S1–R-S5); plan Task 17 inserted, Final renumbered to Task 18.
- The gap, verified in code before briefing (parent): `CheckStorageQuota` (tenancy.go:259, 0 = UNLIMITED) — counter ONLY incremented on send (only check caller send.go:216; only AddStorageUsage caller send.go:261); NOTHING ever decrements it (store helper supports negative deltas, zero callers pass one). So `storage_quota_bytes` counts outbound sent media only; inbound downloads entirely uncounted. `MaxMediaUploadBytes` (20 MiB per-file send cap, send.go:47-48) stays as-is.
- Parent decisions recorded in the spec: (R-S1) separate field `plans.disk_quota_bytes`, `storage_quota_bytes` keeps its meaning (redefining would silently change existing plans); disk quota measures inbound media recorded at download time in a per-tenant inventory; Lite DB share NOT counted (single shared file, dbstat attribution needed — excluded by design). (R-S2) computed usage (SUM over the inventory, reconciled against disk by a periodic job pruning rows for missing files), not a manual counter — every delete path honored automatically; decrement-on-delete rejected (would repeat the current counter's bug class, and the external prune script cannot touch the Lite DB). (R-S3) enforcement: primary at download time via a minimal Lite-registered guard hook in GOWA's media-download path (PR6 client_events.go precedent), skip + log when over quota, message text still delivered; secondary periodic re-measurement + logging, no auto-deletion; one tenant's overage never blocks another. (R-S4) 0 = unlimited preserved, new field defaults to 0. (R-S5) no existing tenant instantly flagged: inventory starts empty at PR17, populated only by later downloads; pre-existing files grandfathered/uncounted (backfill-by-scan impossible per PR14's ruling); quota applies to new downloads only when first set.
- Migration 014 (PR15 is 013, PR16–PR18 have no migration). One PR, gates green, CI green, merge when green. No live deploy.

**PR18 queued 2026-12-11 (owner bug report ~22:47 EET) — super-admin first-run landing**
- Owner found in local testing (main @915de0f): after Setup the UI reports the super-admin created successfully, then opens a dashboard whose numbers 403; the same dashboard loads fine for a trial tenant admin. He is still testing other screens and plan limits; more reports may follow.
- Mechanism verified in code (parent): R20 (PR9 fix round 1, I1) denies the super-admin at the RequirePermission gate by design (rbac.go:125-133; authority is /api/admin only); analytics_test.go:122-127 explicitly asserts 403 on both /api/analytics/overview and /api/analytics/agents. Design gap, not a random failure.
- Coordinator verified the landing side in the Lite UI: Setup navigates unconditionally to /chats (Lite src/pages/setup.tsx:62), Login does the same (login.tsx:45), and the UI has NO super-admin concept — zero files reference /api/admin, no tenants/plans screen exists in src/pages/. The super-admin has no screen built for it.
- Spec §2 criterion 13 + §5 checklist + decision D23 (R-L1–R-L5); plan Task 18 inserted, Final renumbered to Task 19.
- Parent decisions recorded in the spec: (R-L1) landing = platform admin area (tenants/plans), NOT a platform dashboard with cross-tenant numbers (new feature, deferred — needs its own owner decision). (R-L2) fix lives in the Lite UI + re-vendor (new admin screen consuming existing /api/admin endpoints; Setup/Login redirect branches on platform scope — tenant_id null signal already exists; nav gating); Go backend cannot change client-side navigation. (R-L3) HARD RULE: R20 stands unchanged — never let the super-admin through tenant gates, never let it implicitly read tenant data; the fix is the landing/UX, not the gate. (R-L4) regression tests: keep the R20 403 tests AND add Go contract tests (Setup returns platform-scoped user, /api/admin surface reachable by the super-admin session); the UI redirect itself is verified by a Lite frontend test + the re-vendor check. (R-L5) Ponytail-full; reuse existing /api/admin endpoints.
- One PR, gates green, CI green, merge when green. No live deploy.

**RESEQUENCING 2026-12-11 (owner order ~22:48 EET) — D1 first fix; PR16–PR20 renumbered**
- Owner local-test report (main @915de0f, commit 915de0f4f073b9f5d2da3ddc4cc207ef60b64e3a): Go build passed, Go tests passed in 7 packages, but 4 usage defects (D1–D4, parent verified each mechanism in code).
- New order (owner: D1 is the first fix): PR16 = D1 embedded accounts (implement first after PR15), PR17 = D2 passcode setup, PR18 = English-only names (was PR16), PR19 = storage limit (was PR17), PR20 = super-admin landing (was PR18), Final = Task 21.
- Spec §2 criteria renumbered 9–13 (D1=9, D2=10, English=11, storage=12, landing=13). Decision IDs D21/D22/D23 are STABLE content labels — NOT renumbered (already-pushed ledger entries cite them); only their PR refs changed (D21→PR18, D22→PR19, D23→PR20). New decisions D24 (D1, PR16, R-E1–R-E4) and D25 (D2, PR17, R-P1–R-P4). Plan Tasks 16–21; branches renamed feat/lite-pr18-english-names, feat/lite-pr19-disk-quota, feat/lite-pr20-super-admin-landing. Migration 014 stays with storage (now PR19); PR16–PR18 have no migration expected.
- D1 (TOP PRIORITY, PR16): embedded Accounts screen stops at "choose connection", no local account creatable from the UI, although the API can create a local slot without linking a number (CreateDevice empty-connectionID → AddDevice(id, nil), devices.go:979-997; embedded = DEFAULT connection ""/"Embedded", devices.go:33-47,185; UI subscribes to ['devices', connectionId], accounts.tsx:45). Fix per owner: add AND display the local account from the UI. PR16 must also determine what the Groups "1" is (Accounts 0, Groups 1; PR11 smoke with zero devices showed groups_count 0) — expected or a symptom.
- D2 (PR17): ADMIN_PASSCODE + empty DB shows login instead of first-admin setup. AuthStatus reports initialized = n>0 || ADMIN_PASSCODE!="" (auth.go:141); Setup allows passcode bootstrap (auth.go:157-169). Fix: status returns TWO signals — initialized = a super-admin exists, setup_available = no super-admin AND (passcode set OR zero users).
- D3 (now PR20): super-admin setup → 403 dashboard (R20, unchanged).
- D4 — inbox-policy 403 for tenant admin: NOT a new PR. Verify as PR15 acceptance: after PR15 merges, a tenant admin must load inbox policy; if it still fails, queue a fix then. (PR15 review 2026-12-11 ~23:00 EET: NEEDS FIXES — 0 Critical, 2 Important, 13 Minor; fix round 1 dispatched; D4 check folded into the fix round as a verify item.) UI item 3 folds into this same verification (owner file 2026-12-11): platform admin, tenant admin, and agent each see only the sections available to them, and no request returns 403 just for opening an ordinary settings page; understandable Arabic text on expected errors, with server access-denial remaining; do not load the setting or show an edit action to the unauthorized; separate "no permission" from "load failed"; retry button for transient errors only; never expand permissions to hide the error.

**Owner local-test evidence 2026-12-11 ~22:48 EET (main @915de0f) — verified working**
- Go build passed; Go tests passed in 7 packages.
- Login/logout work; main screens open.
- Via local API: tenant + plan create; business hours + away-reply text save; canned add/edit/delete.
- Plan with 1 device + users: 2nd device refused with 409, 3rd user refused with 409; admin counts toward the user limit.
- SCOPE CAVEAT (owner): no real number linked, so send/receive/sync/schedules/away-reply/groups/statuses NOT tested end-to-end; chat lifecycle and media NOT tested manually — opening a screen does not mean its function works.

**UI improvements queued 2026-12-11 (owner verdict + instruction file ~22:55 EET)**
- Owner verdict: keep the current look and dark identity; fix usage paths before any beautification. Instruction file saved VERBATIM at `docs/superpowers/specs/2026-12-11-ui-improvements.md` — implement from it as-is; its acceptance criteria are authoritative (quoted verbatim in spec D23–D28, not paraphrased away). Order: P0 first (items 1–3), then P1 (items 4–5), then P2 (item 6). Baseline: verify each item on the target branch before modifying; the tested version is `915de0f`; newer versions untested.
- Queue mapping — NO duplicate PRs for P0: item 1 (first-run landing) folds its acceptance criteria into PR17 (D2 AuthStatus) + PR20 (D3 landing); item 2 (add WhatsApp in embedded mode) folds into PR16 (D1); item 3 (settings match permissions) folds into the PR15 verification (D4). Item 4 → NEW PR21, item 5 → NEW PR22, item 6 → NEW PR23 — all after the P0 set (after PR20), before Final. Spec §2 criteria 14–16 + §5 checklist rows; decisions D26 (item 4, PR21), D27 (item 5, PR22), D28 (item 6, PR23), D29 (pin/rebuild mechanism + standing UI rules); plan Tasks 21–23, Final renumbered to Task 24.
- PIN/REBUILD MECHANISM VERIFIED FIRST (coordinator, before any UI code): the pin lives in exactly TWO functional places — `scripts/rebuild-lite-ui.sh` (`PINNED_COMMIT`) and `.github/workflows/lite-ci.yml` (frontend job `ref:`), both `0814ff8…` today. The script builds from the LOCAL checkout (`~/workspace/Gowa-Lite`, HEAD `0814ff8`, clean except untracked docs) and REFUSES unless HEAD is exactly the pinned commit with a clean tracked tree (unless `--force`, recorded — never use it to bypass the pin). CI checks out `compnew2006/Gowa-Lite` FROM GITHUB at the pinned ref and runs `--check`. **So YES — a Lite source change MUST be pushed to GitHub Gowa-Lite for CI to fetch the new pin.** Per UI change: edit Lite source → commit there → PUSH to GitHub → update BOTH pin spots → run `rebuild-lite-ui.sh`. Never hand-edit vendored `dist/`. (Note: the PR15 license copy/verify step lives on the PR15 branch, not main yet — it merges with PR15.)
- Standing UI rules (D29): keep current look + dark identity; P0 delivered separately from beautification; Go tests (`go test -p 4 ./internal/lite/... ./cmd`) + UI tests for setup/login paths, both modes, inbox states, roles; test DB + fake numbers, never real messages; before/after screenshots at 390 and 1280px, Arabic RTL + English LTR, dark + light; no horizontal scroll; keyboard/focus checks; per-batch report (done / verified with tests+screenshots / still untested); slot creation/display separated from pairing + send/receive/sync (last three untested end-to-end).

**STANDING RULE restated 2026-12-11 ~23:04 EET (owner) — NO touching the original GOWA project**
- Recorded in spec §3 (out-of-scope) + decision D30; plan Global Constraints updated. Governs PR16 onward + the Instinct review loop fixes. Does NOT rewrite PR0–PR14 history.
- (1) All UI work in the Gowa-Lite SOURCE only — never the vendored dist JS, never GOWA's own UI. (2) All new Go code only in `src/internal/lite/*` as separate files (surgical injection). (3) If any PR needs to touch a GOWA-owned file (e.g. wiring in `src/cmd/rest.go`), do NOT do it silently — flag it in that PR's spec as an exception needing the owner's decision, and record it in the ledger.
- Grandfathered: PR15 (in flight, fix round 1) — its `src/cmd/rest.go` wiring (+65, mount/hook/startup) was approved in the plan before this rule; it completes under its existing approved scope. PR0–PR14 merged history stands (`rest.go` mounts + PR6 `client_events.go` hook registry are existing wiring).
- KNOWN EXCEPTION already flagged: PR19 (storage, D22 R-S3) — the download-time guard hook requires a call site in GOWA's media-download path (GOWA-owned code). Flagged in D22 + plan Task 19 as an exception needing the owner's decision. If declined, the implementer records fallback options (e.g. post-download enforcement at ingest) for a spec decision instead of wiring silently.
- Enforcement from now on: every implementer/reviewer brief from PR16 on carries this rule; the reviewer flags any GOWA-owned touch that is not a recorded exception; the coordinator records each exception in the spec + ledger before the PR starts.

**HANDOFF.md maintenance rule (parent, 2026-12-11 ~23:06 EET)**
- Parent wrote `~/workspace/gowa-unified/HANDOFF.md` (repo root, Arabic, ~26KB): owner orders, places/access, architecture decisions, PR0–PR23 + Final status table, owner local test (D1–D4) + Instinct review, operating rules/lessons, pending decisions, continuation checklist.
- From now on: keep HANDOFF.md current after every merged PR and material decision; commit it with the ledger updates (root file — commits normally, no force-add needed).
- Precedence: if anything in HANDOFF.md contradicts the spec/plan/ledger, the spec/plan/ledger win — fix HANDOFF.md to match and note the correction.
- Corrections applied 2026-12-11 ~23:10 EET (verified against git log + ledger): (1) license follow-up was NOT "deferred" — implemented in PR15 (rebuild script copies/verifies LICENSE-GOWA-LITE; merges with PR15); (2) PR15 status updated — fix round 1 done (e72076d), scoped re-review dispatched, awaiting verdict; (3) PR1 merge time corrected 05:32 → 05:34 EET (git log); all other table merge times verified exact in EET. No other contradictions found (multi-tenancy, license, Ponytail, D30, D1–D4, Instinct loop, stall fix, pending items all match the ledger).

**D31 — Standing upstream-merge workflow (owner-confirmed 2026-12-11 ~23:11 EET)**
- HANDOFF.md is now INSIDE the project — committed + pushed as b914877; the owner explicitly wanted it in the repo, not a file between him and Muse. The 3 corrections from ~23:10 EET are noted in the file.
- Merge upstream (aldinokemal/go-whatsapp-web-multidevice) into gowa-unified REGULARLY — check weekly AND on each upstream release; merge upstream/main, resolve any conflicts (parent/coordinator owns conflict resolution), CI must stay green after each merge; never let upstream drift far. Recorded in spec D31, plan Global Constraints, HANDOFF.md (§1 + §3 + §6 + §7).
- Owner's question, answered and recorded: does merging + resolving conflicts solve the hook-breaking problem? YES for conflicts and build breaks (loud, visible, fixable) — but NOT by itself for a silent bypass (upstream moving the download to a new path that skips the hook: merge clean, CI green, quota silently dead). Therefore PR19 MUST include a regression test proving the download guard is consulted — an over-quota download through the REAL download path is skipped. The test must exercise the hooked call site end-to-end, NOT the Lite guard function in isolation; a guard-only unit test does NOT satisfy this requirement (the plan's Task 19 Step 1 already listed an over-quota test — D22 R-S3 + Task 19 now make the end-to-end tripwire explicit). Recorded in spec D22 R-S3, plan Task 19 Step 1, HANDOFF.md.

**PR15 DONE (PR #16, merge 6e0af5d, 2026-12-11 23:26 EET; CI green Go 2m18s, Frontend 11s)**
- Backups + settings: migration 013 (per-tenant settings KV), BackupJob (VACUUM INTO at boot + every 6h, integrity-checked, mode 0600, retention periodic 7d / pre-migration 30d; pre-migration hook aborts the open on failure), SettingsService + routes (GOWA settings GET/PUT + POST /test, inbox policy, close ratings, call auto-reject), inbox-policy enforcement on user sends, close-rating prompt send with retry backoff + ingest capture of 1–5 replies (Arabic digits normalized). rebuild-lite-ui.sh copies/verifies LICENSE-GOWA-LITE on every rebuild (license follow-up closed).
- Closes PR12 carry-overs (inbox policy + close-ratings routes + prompt send), PR13 call auto-reject settings, PR14 pre-migration hook. Deferred: live call auto-reject behaviour (no Go ingest call-offer path), daily-reset routes, POST /call/reject; review minors M1, M3, M6–M13 → final triage.
- Review NEEDS FIXES (0 Critical, 2 Important, 13 Minor) → fix round 1/5 (e72076d) → scoped re-review GO (task-15-re-review.md, all 5 findings addressed, D4 holds).
- Coordinator gates: build/vet OK; full suite green except the known sandbox-only sticker failure (+ one TestMcpDocumentUpload load flake, passes standalone); rebuild check OK incl. license check; smoke boot OK (port 3141): /health 200, / Lite HTML, pre-migration + periodic backups written, D4 tenant-admin GET /api/settings/inbox-policy → 200, item-3 agent PUT gowa-settings → 403 / agent GET inbox-policy → 200 / unauthenticated → 401. Diff surface vs upstream: 30 files +3515/−48 (1 modified GOWA-owned file: src/cmd/rest.go — grandfathered under the pre-D30 plan; no new GOWA-owned wiring from PR16 on without a flagged exception).
- PR16 IN PROGRESS next (D1 embedded accounts, TOP PRIORITY).

**PR19 hook exception GRANTED (owner 2026-12-11 ~23:13 EET)**
- The D30 exception for the PR19 download-time guard hook is now GRANTED (was flagged pending). Recorded in spec D22 R-S3 + D30, plan Task 19, HANDOFF.md (C6/C8, §10 PR19, §11). Implement per R-S3 (minimal call site in GOWA's media-download path, decision logic in Lite) + the MANDATORY end-to-end regression test through the real download path (D22 R-S3 + D31). Any OTHER new GOWA-owned touch still needs its own flagged exception + the owner's decision.
- Queue order UNCHANGED by this grant: PR19 is implemented in its turn (after PR16–PR18), with the grant already in hand. The grant removes the blocker; it does not reorder the queue (owner's D1-first order stands).

**Pre-Final verification points — CONFIRMED 2026-12-11 ~23:26 EET (code-checked, not assumed)**
- (1) PR3 carry-over SETTLED by PR9 — sole super-admin deactivation/recovery semantics: `SetUserActive` (store/tenancy.go:532) refuses deactivating the last active super-admin via `assertNotLastActiveSuperAdmin` → `ErrLastActiveSuperAdmin` (store/rbac.go:41); test `TestSetUserActiveRefusesLastActiveSuperAdmin` pins it. Recovery path: Setup counts only ACTIVE super-admins (C1a) — a zero-active state re-opens Setup (passcode) as the recovery (`TestSetupReopensWhenNoActiveSuperAdmin`). Tenant-level: deactivating/demoting/deleting the last active tenant admin refused (`ErrLastAdminProtected`, 400). So the sole super-admin cannot be deactivated through the app, and if it ever becomes inactive out-of-band, Setup re-opens. HANDOFF.md §11 item checked.
- (2) DG-1 CLOSED in the ledger — PR12 wired all 5 analytics fields to real counts (PROGRESS.md PR12 entry: "PR10 DG-1 (all 5 analytics fields wired to real counts)"). HANDOFF.md §11 item checked.

**Instinct screenshot answers folded into acceptance (2026-12-11 23:01:34 EET, WhatsApp msg 03FED521F02860F1E3; no PR reordering)**
- PR20 (spec R-L6, plan Task 20 Step 1): after super-admin creation the Setup success message AND the dashboard-numbers load error appear on the SAME screen — the landing must not show both at once; the Lite frontend test must cover Setup success → admin area with no tenant dashboard request/error on that screen.
- PR16 (spec R-E5, plan Task 16 Step 1): the add-account screenshot shows the connection list EMPTY and the form stuck there — the embedded/local account must be creatable AND listed from the UI even with an empty connection list (required test case).
- PR22 (spec D27 + plan Task 22 provenance note): the mobile two-screens suggestion is a PROPOSED improvement, NOT a mobile-tested defect — keep in PR22 as planned, do not treat as a confirmed bug.

**PR16 DONE (PR #17, merge 2a13335, 2026-12-12 00:12 EET; CI green Go 2m29s, Frontend 16s)**
- D1 (TOP PRIORITY) fixed: Lite commit c0eece1 (pushed to Gowa-Lite main) — create-account dialog always offers the embedded server first, sentinel maps to omitted connection_id on submit, pre-select only when it is the only choice, quota 409 → friendly localized message with inputs kept. Pins updated in both spots to c0eece1; dist/ re-vendored (--check OK). Go side: no code change (backend already supported the flow), no migration, no GOWA-owned file touched (D30). Diff surface vs upstream: 40 files +47/−47 (two pin spots + vendored dist/ only).
- Review GO (0 Critical, 0 Important, 3 deferred minors M1–M3): R-E5 verified (test 1 genuine; RED independently reproduced 0/5 on 0814ff8 → 5/5 on c0eece1); single-remote auto-preselect removal faithful to the acceptance; R-E3 verified (the "1" is not a group count and not a D1 symptom — [مرجح] nav unread badge from stale cached_messages rows without a device-existence check; NOT fixed — different gap, needs its own owner decision; recorded in HANDOFF.md §7).
- Coordinator gates: build/vet OK; lite+cmd tests OK; rebuild check OK; implementer + reviewer full suites green except the known sandbox-only sticker failure. Smoke re-run by reviewer: 201 embedded slot, listed, groups_count 0, cross-tenant 404, quota 409.
- Screenshots (D29) WAIVED explicitly by the coordinator for this PR: reviewer judged them NOT a blocker for this dialog-only change (no new component/layout; jsdom renders of the real page + --check byte-match are the proof). Waiver recorded here + HANDOFF.md §10 PR16 — not silently dropped.
- D4 follow-up (parent note 23:38 EET): Instinct's re-test passed; backup-restore + inbox-policy enforcement on a real send still to verify at Final.
- PR17 IN PROGRESS next (D2 passcode setup).

**R-E3 FIX APPROVED + QUEUED AS PR18 (owner decision 2026-12-12 00:24 EET, chose «أصلح الشارة — نظّف الرسايل القديمة»)**
- Spec first: new decision D32 (R-B1–R-B6) + spec §2 criterion 11 + §5 checklist row; plan Task 18 (`feat/lite-pr18-badge-cleanup`); D24 R-E3 annotated with the resolution (stale-cache badge, different gap, NOT a D1 symptom).
- Location verified in code [مؤكد] before writing the spec: `cached_messages` lives in the Lite DB (`gowa-lite.db`, migration 004 `004_inbox_read`, PR5) — NOT in GOWA's `whatsapp.db`. Writes go through Lite's `EventIngest` (`UpsertCachedMessages`, `service/events.go:223`); zero GOWA-owned files reference `cached_messages` (grep). **No D30 exception needed** — the fix is Lite-side only (`src/internal/lite/*`); if the implementer finds a GOWA-owned touch is needed, it stops and flags it.
- Queue: PR18 runs after PR17 merges (one PR at a time — no implementation started while PR17 is in flight). Renumbering: PR18–PR23 → PR19–PR24, Final Task 24 → Task 25 (spec §2 criteria 11–16 → 12–17, §5 rows, plan Tasks 18–24 → 19–25 + branch names + mapping line, ledger table, HANDOFF.md §4/§10/§11). Decision IDs D21/D22/D23/D26/D27/D28/D29 are STABLE content labels — NOT renumbered (same rule as the 2026-12-11 ~22:48 resequencing); only their PR refs changed (D21→PR19, D22→PR20, D23→PR21, D26→PR22, D27→PR23, D28→PR24). Historical ledger entries below are NOT rewritten — they record the numbering as it was at the time.
- Ledger table fix (found while renumbering): the status table was stale — PR15/PR16 DONE entries existed only in the decisions log, the table still showed PR15 IN PROGRESS / PR16 TODO / PR17 TODO. Table now synced to reality (PR15 DONE GitHub #16 `6e0af5d`; PR16 DONE GitHub #17 `2a13335`; PR17 IN PROGRESS).
- Pre-existing spec error corrected in the same pass (noted, not silent): D24 R-E2 cited "same mechanism as PR18" for the Lite re-vendor mechanism — PR18 (English names) is Go-only and has no Lite change; the mechanism is PR1's (`rebuild-lite-ui.sh`). Corrected to PR1.
- HANDOFF.md fix in the same pass: §11 had the PR17 checkbox twice — duplicate removed.
- No live deploy. PR17 (D2) continues unaffected (Task 17 + brief unchanged).

**PR17 DONE (PR #18, merge 1cf16dc, 2026-12-12 ~00:55 EET; CI green Go 2m6s, Frontend 19s)**
- D2 fixed: `AuthStatus` returns TWO signals — `initialized` = an ACTIVE super-admin exists, `setup_available` = no super-admin AND (passcode set OR zero users). `Setup` semantics untouched. Lite commit `758002f` (pushed to Gowa-Lite main): contract gains `setup_available`, `App.tsx` gates setup on it, live session wins over first-run gating. Pins updated in both spots to `758002f`; dist/ re-vendored (--check OK). New pin: Lite `758002f` (was `c0eece1`).
- The `initialized` redefinition adjudicated: spec D25 R-P1 EXPLICITLY redefines it; R-P2's together-with condition satisfied (UI updated in the same PR, two old tests updated, every Go caller + Lite/dist reader checked by the reviewer — exactly one Go caller, updated; vendored entry chunk contains zero `initialized` reads). NOT a finding — recorded as verified.
- Review GO (task-17-review.md): 0 Critical, 0 Important, 3 deferred Minors (no deactivated-super-admin test row, no `App.tsx` unit-test harness, no screenshots — judged not a blocker: no pixel on any screen changed, same class as the PR16 waiver). Implementer gates + reviewer gates + coordinator gates all green; full suite green except the known sandbox-only sticker failure (no load flake in the coordinator runs).
- Coordinator smoke boot (port 3143, temp DB): /health OK, / 200, virgin+passcode → `setup_available:true, initialized:false`; after setup → `initialized:true, setup_available:false`.
- Diff surface vs upstream: 6 non-dist files (2 pin spots + Go auth service/handler + tests) + vendored dist/ hash cascade; no GOWA-owned file touched (D30); no migration; no secrets.
- PR18 IN PROGRESS next (R-E3 badge fix, spec D32, plan Task 18).

**D33 QUEUED AS PR19 — Misc Statuses & Channels unavailable state (Instinct local test 2026-12-12 00:55 EET, parent-verified in code)**
- Defect [مؤكد]: section «الحالات والقنوات» shows English `super-admin only` to the tenant admin; the statuses download path is not implemented in this build. `GET /api/misc/statuses` and `GET /api/devices/:id/newsletters*` have NO Go implementation (no misc handler/service; plan never assigned misc routes; only call auto-reject settings exist, PR15, `handler/settings.go:123,135`). UI calls them anyway (`listMiscStatuses`, Lite `src/api/requests/statuses.ts:4-6`; newsletters in `src/api/requests/misc.ts:31-141`); misc page (`src/pages/misc.tsx`) gates tabs on `misc:status.read` / `misc:channels.manage`, which the tenant admin HAS — tabs show, queries fire, each fails; UI displays the backend message verbatim (`toast.error(toApiError(err).message)`, `misc.tsx:162,183`, inline `:356-358`).
- Mechanism [مؤكد behavior; Fiber explanation مرجح]: `RequireSuperAdmin` (`service/auth.go:424-438`, the ONLY place returning `{"code":"FORBIDDEN","message":"super-admin only"}`) is registered last inside `registerLiteAPI` (`src/cmd/rest.go:579`); registered tenant routes answer first; ANY unregistered `/api/*` path falls through to it — proven live: tenant `GET /api/__missing__` → 403 same message; super-admin same path → 400 `DEVICE_ID_REQUIRED`; no-auth → 401.
- Fix (UI-file rule item 3 + Instinct's suggestion): Lite UI shows «غير متاح في الإصدار ده» for Statuses + Channels tabs (hide branch does NOT apply — the role grants the permissions, so the user has reason to know the feature exists), fires no requests to those routes; Calls tab keeps working. Do NOT expand permissions; do NOT implement the misc backend in this PR (future PR; note GOWA already exposes newsletter routes, `rest.InitRestNewsletter`, `src/cmd/rest.go:189`).
- Known follow-up, NOT this PR: the unregistered-path 403 fall-through itself — fixing it touches `src/cmd/rest.go` (GOWA-owned), needs its own flagged D30 exception + owner decision. The known super-admin-landing-on-tenant-inbox issue is a different queued PR (landing, now PR22), not this fix.
- Spec first: new decision D33 (R-C1–R-C5) + spec §2 criterion 12 + §5 checklist row; plan Task 19 (`feat/lite-pr19-misc-unavailable`); spec §2.12 + §5 row. Lite change + re-vendor, no Go change expected, no migration.
- Queue: PR19 is the first fix after PR18 merges (one PR at a time). Renumbering: PR19–PR24 → PR20–PR25, Final Task 25 → Task 26 (spec §2 criteria 12–17 → 13–18, §5 rows, plan Tasks 19–25 → 20–26 + branch names + mapping line, ledger table, HANDOFF.md §4/§10/§11). Decision IDs D21/D22/D23/D26/D27/D28/D29/D32 are STABLE content labels — NOT renumbered (same rule as the 2026-12-11 ~22:48 resequencing and the PR18 insert); only their PR refs changed (D21→PR20, D22→PR21, D23→PR22, D26→PR23, D27→PR24, D28→PR25). Historical ledger entries are NOT rewritten — they record the numbering as it was at the time.
- No live deploy. PR18 (D32) continues unaffected (Task 18 + brief unchanged).

**PR18 IMPLEMENTED — awaiting review (implementer report 2026-12-12 01:08 EET)**
- Branch `feat/lite-pr18-badge-cleanup`, commit `ca8740e` (committed, NOT pushed, no PR opened): `Store.PruneCachedMessagesForRemovedDevices(ctx, tenantID)` — one tenant-scoped DELETE removing `cached_messages` rows whose `device_id` has no `tenant_devices` row for that tenant — hooked into `DeviceService.DeleteDevice` at all three success paths (explicit-connection, embedded, remote fallback). Fail-silent, logs the pruned count. 5 files, +200/−0, all in `src/internal/lite/*` (no GOWA-owned file touched, no D30 exception used, no migration). Report: `.superpowers/sdd/2026-12-11-single-binary/task-18-report.md` (uncommitted).
- TDD RED→GREEN: 3 new tests (store prune, GroupsUnread 3→2 live-only, DeleteDevice hook) failed to build first (undefined), then passed. Gates: `go vet` clean, `go build` clean, `go test ./...` 21 packages ok except the known sandbox-only sticker failure; no load flakes. Smoke boot (port 3101, temp dir): /health 200, / 200, Lite DB 40 tables, 0 cached rows, 0 devices.
- Open item for the reviewer to adjudicate: prune-on-removal only — pre-existing stale rows in a tenant that never removes another device are NOT cleaned by any hook; a periodic sweep would need a D30 exception to wire a `jobs/` tick in GOWA-owned `cmd/rest.go`, or a one-off manual prune. Reviewer must judge whether this satisfies D32 R-B4/R-B5 (badge correct after cleanup) for that tenant.

**D34 QUEUED AS PR19 — Setup passcode field (Instinct PR17 evaluation, case 1 FAILED 2026-12-12 01:08 EET on merged 1cf16dc)**
- Defect [مؤكد, verified in code before writing the spec]: empty DB + `ADMIN_PASSCODE` set → the Setup screen shows with NO field for the setup passcode, and saving returns 403 INVALID_PASSCODE — first-admin setup is impossible from the browser in exactly the configuration the owner uses. The other 5 of Instinct's 6 cases passed (setup offered without a passcode, login with an existing super-admin, role routing correct).
- Server REQUIRES the passcode: `Setup` (`service/auth.go:173-189`) — env set → request passcode must equal it, else `ErrInvalidPasscode` → handler 403 `{"code":"INVALID_PASSCODE","message":"invalid admin passcode"}` (`handler/auth.go:82-85`); `/auth/setup` already accepts a `passcode` field. UI CANNOT supply it: Lite @758002f `setup.tsx` has no passcode field; `submitInitialSetup` payload has no `passcode`; `AuthStatus` contract + `/auth/status` carry no passcode-required signal; `App.tsx` needs_setup boot state carries no flag; `SetupPage` takes no props. Error shown verbatim in English; no i18n key exists for it.
- Fix (parent order): show a «رمز الإعداد» field WHEN required — `AuthStatus` gains a third signal `passcode_required` (no active super-admin AND ADMIN_PASSCODE set, mirroring Setup's gate exactly); NO change to server verification. Lite carries it through to `SetupPage`, shows the field (password type, required) only when true, sends `passcode`; wrong passcode → clear Arabic message via a new i18n key (ar + en aligned). Screenshots REQUIRED (D29 — pixels change).
- Spec first: new decision D34 (R-SP1–R-SP5) + spec §2 criterion 12 + §5 checklist row; plan Task 19 (`feat/lite-pr19-setup-passcode-field`).
- Queue: PR19 is the first fix after PR18 merges (one PR at a time). Renumbering: PR19–PR25 → PR20–PR26, Final Task 26 → Task 27 (spec §2 criteria 12–18 → 13–19, §5 rows, plan Tasks 19–25 → 20–26 + branch names + mapping line, ledger table, HANDOFF.md §4/§10/§11). Decision IDs D21/D22/D23/D26/D27/D28/D29/D32/D33 are STABLE content labels — NOT renumbered; only their PR refs changed (D21→PR21, D22→PR22, D23→PR23, D26→PR24, D27→PR25, D28→PR26, D33→PR20). Historical ledger entries are NOT rewritten — they record the numbering as it was at the time.
- No live deploy. PR18 (D32) continues unaffected (Task 18 + review GO — see next entry).

**PR18 REVIEW: GO (reviewer report 2026-12-12 01:32 EET, task-18-review.md)**
- Verdict GO — 0 Critical, 0 Important, 2 deferred Minors (prune-error path untested; no `tenant_id`-first index on `cached_messages` — fine at cache-table scale). Spec conformance D32 R-B1–R-B6 all met [مؤكد]: diff exactly 5 files +200/−0, all `src/internal/lite/*`; zero non-Lite references to `cached_messages`; prune is one tenant-scoped DELETE keyed by `device_id`, hooked into all three `DeleteDevice` success paths after `UnmapDevice`, fail-silent with logging. All three new tests pass; tenant B untouched; idempotency covered.
- Reviewer gates (Go 1.26.0, from `src/`): `go build` clean, `go vet` clean, full suite serial: 21 packages ok, only failure the known sandbox-only sticker failure. A parallel run showed 4 extra failures (cmd/TestMcpDocumentUpload + 3 build-failed packages); each passes standalone — recorded as parallel-load flakes with evidence.
- Open-item adjudication — verdict (a) acceptable as-is, deferred follow-up: R-B4's "and/or" explicitly permits the removal-only trigger, and R-B5 is conditional ("after cleanup"), proven by the tests — removal-only satisfies D32 as written. D30 claim verified [مؤكد]: all periodic Lite jobs start from GOWA-owned `cmd/rest.go:429` (backup) and `:495` (dedup); the `jobs/` package only defines jobs — no Lite-side periodic trigger exists without new `rest.go` wiring, which needs a flagged owner-granted exception. A Lite-side read-path trigger exists and is small (one fail-silent call in `GroupsUnread`) — reviewer does NOT mandate it: it turns a hot GET into a DELETE on every badge poll, hides a mutation in a read, and is a trigger type R-B4 doesn't enumerate. Candidate for the follow-up decision, not a fix for this PR.
- STATED PLAINLY (reviewer): the owner's own stale "1" that motivated PR18 is NOT fixed by this PR alone — it is cleaned only on the next device removal in that tenant. Deferred follow-up (recorded for the owner decision): D30 exception for a periodic sweep in a follow-up PR, and/or a one-off manual prune against the production Lite DB with a backup first (no admin endpoint exposes the store method).
- Observations (non-blocking): prune correctly inherits the pre-existing `device_id`-only identity model; removal via GOWA's own non-Lite API bypasses both mapping and prune (pre-existing gap); `MigrateDeviceMapping` can't orphan live rows.

**PR18 DONE (PR #19, merge 8fcd94b, 2026-12-12 ~01:56 EET; CI green Go 2m22s, Frontend 14s)**
- R-E3 fixed (prune-on-removal): `Store.PruneCachedMessagesForRemovedDevices` — one tenant-scoped DELETE, hooked into `DeleteDevice` at all three success paths after `UnmapDevice`, fail-silent with logging. Diff surface vs upstream: 5 files +200/−0, all in `src/internal/lite/*` (service/devices.go + tests, service/groups_test.go, store/events.go + tests); no GOWA-owned file touched (D30), no migration, no secrets.
- Review GO (task-18-review.md): 0 Critical, 0 Important, 2 deferred Minors (prune-error path untested; no `tenant_id`-first index on `cached_messages`). Implementer gates + reviewer gates + coordinator gates all green; full suite green except the known sandbox-only sticker failure (reviewer also recorded 4 parallel-run load flakes, each passing standalone).
- Deferred follow-up (reviewer verdict (a), recorded for the owner decision): the owner's own stale "1" is NOT fixed by this PR alone — cleaned only on the next device removal in that tenant. Options: D30 exception for a periodic sweep in a follow-up PR, and/or a one-off manual prune against the production Lite DB with a backup first (no admin endpoint exposes the store method). A Lite-side read-path trigger (one fail-silent call in `GroupsUnread`) exists and is small but NOT mandated — it would turn a hot GET into a DELETE on every badge poll and hide a mutation in a read.
- PR19 IN PROGRESS next (D34 setup passcode field, spec D34, plan Task 19).

**MANUAL BADGE CLEANUP — NOT EXECUTED (owner decision 2026-12-12 01:56 EET, chose «نظّف الشارة مرة واحدة يدويًا»)**
- Order: one-off manual cleanup of the old Groups "1" instead of a periodic sweep, with a backup first, using PR18's store method (not hand-written SQL).
- Investigation (read-only, verified — NOT guessed): the DB behind the "1" is NOT on this VM. Complete inventory of reachable gowa-unified Lite DBs, all checked read-only (`sqlite3 ...?mode=ro`): `/tmp/smoke-misc/storages/gowa-lite.db` (0 cached rows), `/tmp/TestSettingsGowaTest3179217680/001/gowa-lite.db` (0 cached rows, 2 tenant_devices), `/tmp/backups/review17.db.*.bak.db` (0 cached rows / pre-migration, no table), main repo + PR18 worktree `src/storages/` (no DB files — smoke boots used temp dirs, verified 0 devices / 0 cached rows at the time), `~/workspace/Gowa-Lite/gowa-lite.db` (original Lite Node app DB, different schema, no `tenant_devices`, 0 cached rows). Zero stale rows anywhere reachable.
- Provenance [مؤكد from the record]: the "1" was seen in the owner's local test of main @915de0f (screenshots, D1 report 2026-12-11 ~22:48 EET) and Instinct's local tests — a local test environment with test data, NOT live production. That DB lives on the owner's / Instinct's own machine, unreachable from this VM.
- NOT executed, per the parent's instruction for exactly this outcome: no DB was backed up (nothing to back up), no rows deleted, no store method run. The live Gowa-Lite production DB (`/opt/gowa-lite/gowa-lite.db`) was NOT touched at all — not read, not written (out of scope for this decision, as ordered).
- Alternatives (as the parent ordered them stated): (a) Instinct executes the one-off prune on his own machine using PR18's `Store.PruneCachedMessagesForRemovedDevices` (backup first); (b) the badge cleans itself on the first device removal in that tenant (PR18 hook, already merged). A periodic sweep still needs a D30 exception in a follow-up PR.

**D35 QUEUED AS PR20 — GitHub release v0.0.1 prep (owner decision 2026-12-12 02:15 EET: release DEFERRED until PR18 + PR19 merge)**
- Verified in code [مؤكد] before the decision — do NOT tag now: `.github/workflows/release.yml` builds all 8 required targets (darwin amd64+arm64, windows amd64+386, linux amd64/arm64/armv7/386) BUT both GoReleaser configs publish to `release.github.owner: "aldinokemal"`, `name: "go-whatsapp-web-multidevice"` (lines 146, 220) — the upstream repo, not `compnew2006/gowa-unified` — so tagging now would build and then fail at publish. `AppVersion` is still upstream's `v9.12.0` (`src/config/settings.go:10`). No tags and no releases exist on origin (`git ls-remote --tags` empty, `gh release list` empty). The `release-sdks` job calls upstream's `.github/workflows/release-sdks.yml` with secret `SDK_RELEASE_APP_PRIVATE_KEY`, which we do NOT have (`gh secret list` is empty).
- Prep PR (small, one PR, after PR19 merges): (a) fix the publish target in `release.yml` in BOTH configs → owner `compnew2006`, name `gowa-unified`; (b) `AppVersion` → `v0.0.1`; (c) disable/skip `release-sdks` (upstream-only; do NOT invent a replacement SDK flow). Then (coordinator step, after merge): tag `v0.0.1`, push, verify the GitHub release has all 8 artifacts. If publish fails, fix forward on main — do NOT re-tag the same version.
- D30 EXCEPTION — flagged in D35 (R-R2), authorized by the owner's 02:15 EET release decision: the prep PR touches TWO upstream-owned files (`.github/workflows/release.yml` + `src/config/settings.go`) — repo-level release config for OUR repo, no runtime behavior change. Any OTHER GOWA-owned touch still needs its own flagged exception + owner decision.
- Spec first: new decision D35 (R-R1–R-R5) + spec §2 criterion 13 + §5 checklist row; plan Task 20 (`feat/lite-pr20-release-prep`).
- Queue: PR20 runs after PR19 merges (one PR at a time). Renumbering: PR20–PR26 → PR21–PR27, Final Task 27 → Task 28 (spec §2 criteria 13–19 → 14–20, §5 rows, plan Tasks 20–26 → 21–27 + branch names + mapping line, ledger table, HANDOFF.md §4/§10/§11). Decision IDs D21/D22/D23/D26/D27/D28/D29/D32/D33/D34 are STABLE content labels — NOT renumbered; only their PR refs changed (D21→PR22, D22→PR23, D23→PR24, D26→PR25, D27→PR26, D28→PR27, D33→PR21). Historical ledger entries are NOT rewritten — they record the numbering as it was at the time.
- No live deploy (release artifacts are binaries, not a deployment). PR19 (D34) continues unaffected (Task 19, implementer in flight).

**PR18 EVALUATION BY INSTINCT — PASSED 5/6, ONE POINT ADJUDICATED (WhatsApp msg B811804C9D45240F48, 2026-12-12 02:25:46 EET, on merged 8fcd94b)**
- Passed (live test evidence for merged PR18): deleting a device with 3 cached rows removed all 3 and the Groups counter went 3→1 (the remaining 1 belongs to a still-existing device); the other tenant's cache was untouched and its counter stayed 2; deleting a device with no cache succeeded and cleaned an old orphaned row for the same tenant; the one-off manual cleanup was tried on a dummy DB after a backup (3 of 5 removed, the remaining 2 belong to the existing device, the backup is intact with all 5); Lite tests passed in all 6 packages.
- The one failed point: «حذف نفس الجهاز مرتين من غير خطأ» — the second delete returned `not found` and did not run the cleanup.
- ADJUDICATION (coordinator, code-verified [مؤكد]): `not found` on the second delete is EXPECTED behavior, NOT a defect — no fix PR, no renumbering. Mechanism: after the first delete the mapping is gone (`UnmapDevice` + `DeleteConnectionDevice`), so the second call resolves nothing and `writeError` maps `store.ErrNotFound` → 404 `NOT_FOUND` (`handler/tenancy.go:42-45`); the prune hook sits after successful resolution in all three paths (`service/devices.go:1125,1138,1162`), so it never runs on the second call — but there is nothing left to clean, the first delete already ran the tenant-wide prune. Convention: the project's other deletes return 404 on missing rows too — `CannedService.Delete` (`service/canned.go:167-169`), `RoleService.DeleteRole` (`service/rbac.go:399-401`), `UserService.DeleteUser` (`service/users.go:245+`); making `DeleteDevice` alone return success would make it the inconsistent one, and changing all deletes is a project-wide decision, not a D32 fix. D32 (R-B1–R-B6) never required idempotent delete — the "idempotent" in the PR18 implementer report is the prune, not `DeleteDevice`. Corrected acceptance wording (spec D32 R-B7): the FIRST delete succeeds without error and cleans the cache; a repeat delete of the same (already-deleted) device returns 404 `NOT_FOUND` — expected, not a failure.
- Manual-cleanup thread CLOSED: the old test DB behind the "1" does not exist at Instinct's side at all — no manual cleanup can be run on it. The only remaining path for that stale "1" (a test-env DB, already gone) is the PR18 hook: it self-cleans on the tenant's next device removal. The live Gowa-Lite production DB was never in scope.
- Queue unchanged: PR19 (D34) still in flight; PR20 (D35 release prep) next after it merges.

**PR19 IMPLEMENTER LANDED (report 2026-12-12 ~02:49 EET, task-19-report.md) — REVIEWER DISPATCHED**
- Built (TDD RED→GREEN, Ponytail-full): `AuthStatus` gains `passcode_required` = no active super-admin AND `ADMIN_PASSCODE` set (mirrors `Setup`'s gate exactly); `/auth/status` returns it; `Setup` untouched. Lite (committed there first as `b79c7ee`, 9 files): contract + boot state + `<SetupPage passcodeRequired>`, field shown only when required, `submitInitialSetup` sends `passcode` only then, wrong passcode → new Arabic `setup.invalidPasscode` (ar+en aligned). Pins updated both spots (`758002f` → `b79c7ee`), re-vendored (`--check` OK).
- Commit `447123c` on `feat/lite-pr19-setup-passcode-field` (46 files, +94/−67), not pushed, no PR. Worktree clean. Coordinator pushed the Lite commit `b79c7ee` to Gowa-Lite origin main (758002f..b79c7ee) — required by the pin mechanism (CI checks out from GitHub; the implementer flagged the push for coordinator decision, and the established PR16/PR17 mechanism is direct push to Lite main).
- Gates: `go build` + `go vet` clean; Lite `npm test` 1108/0, `tsc` clean, `vite build` OK; full `go test ./...` fails only on the known sandbox-only sticker failure + two load flakes passing standalone (recorded with evidence). Environment note: full Go runs need `GOTMPDIR=~/.cache/go-tmp` (`/tmp` 512 MB tmpfs fills on the sqlite3 compile).
- Smoke boot (temp DBs, ports 3101/3102): virgin+passcode → `passcode_required:true`; wrong/missing → 403 INVALID_PASSCODE, no admin; correct → 201 super-admin + session; no passcode → `passcode_required:false`, setup as before. Real-UI check shows the Arabic error, never the English backend text.
- Screenshots (D29, 16 + 1 wrong-passcode) in `~/workspace/gowa-unified-pr19-screenshots/` — two samples visually verified by the implementer.
- Open items for the reviewer: GitHub CI is the arbiter (sticker failure + Lite CI at the new pin); no full-App jsdom boot test (same call as PR17); screenshots are headless-Chromium renders, not the owner's live browser.
- Review diff package: `.superpowers/sdd/2026-12-11-single-binary/review-8e24f84..447123c.diff` (721 lines). Reviewer briefed (spec D34 first, D30, Ponytail-full, D29 screenshot spot-check of 3 PNGs, gates with GOTMPDIR note).

**README DRAFT REVIEWED (coordinator, 2026-12-12 ~02:55 EET) — README PR RUNS AFTER PR19 MERGES**
- Source: Instinct WhatsApp msg `3F6639AC3F5EA4CFC6` (02:39:13 EET), attachment `README-70ed4379.txt` (13,779 bytes), fetched from the message via the GOWA gateway (`GET /chat/{jid}/messages`, then `GET /message/{id}/download?phone=...`). No GitHub link from those messages was followed; no account linked (a GitHub-connect link in the same chat was left untouched). Full review: `.superpowers/sdd/2026-12-11-single-binary/task-readme-review.md`.
- Reviewer: coordinator (independent check, not Instinct). Reviewed against main @ `21e95a0` — Instinct's stated basis was the same commit and main had NOT moved since.
- Verdict: accurate against `21e95a0`, with corrections C1–C7 (C1–C6 are post-PR19 updates: status commit, merged PR0–PR19, next PR20, queued PR21–PR27, pin `b79c7ee`, delete the passcode-field limitation + "Until PR19 merges" note; C7 is factual: Lite pairs by QR only — pairing codes live in the GOWA REST/MCP API only, `ui/rest/app.go:128`, `ui/mcp/app.go:81` — the bullet must be qualified).
- Verified correct [مؤكد]: no original-GOWA product description and no download links (upstream links are reference/attribution only); merged-vs-planned and local-test-vs-real-linking splits explicit; license split as decided; plan/storage limits + quota semantics (send-only counting, never decrements, 20 MiB cap); backups (boot + 6h + before migrations); all 8 Lite env vars complete and actually used in code (none in `src/.env.example` — note (b) confirmed); all 17 internal doc links resolve; no tags; CI jobs; Docker setup.
- Sequencing (coordinator decision): PR19 merges FIRST, then the README PR (so its status/pin lines are accurate at merge), then the NOTICE fix, then the `.env.example` fix — one PR at a time. The three docs/config PRs are OUTSIDE the feature-queue numbering (no queue number, no renumbering of PR19–PR27 + Final).
- The two separate notes, both verified from the repo: (a) `NOTICE.md:20` still says `0814ff8` while the pin is `758002f` (→ `b79c7ee` after PR19) — fix PR after the README PR, pin value read from the repo at that time; (b) `src/.env.example` lacks all 8 Lite vars — fix PR after the NOTICE fix, add ONLY those 8 with code-verified defaults, and it MUST also update the README's "(they are not in `src/.env.example`)" parenthetical since it changes that fact.

**PR19 DONE (PR #20, merge 2854839, 2026-12-12 ~03:24 EET; CI green Go 1m59s, Frontend 11s)**
- D34 fixed: `AuthStatus` gains `passcode_required` (no active super-admin AND `ADMIN_PASSCODE` set — mirrors `Setup`'s gate exactly, incl. the deactivated-super-admin recovery case); `/auth/status` returns it; `Setup` byte-identical (no server-verification change). Lite `b79c7ee` (pushed to Gowa-Lite main): Setup page shows the «رمز الإعداد» field only when required, correct passcode creates the first super-admin from the browser, wrong passcode → clear Arabic message. Pins `758002f` → `b79c7ee` both spots, re-vendored (`--check` OK). Diff surface vs upstream: 46 files +94/−67 (6 hand-written + 40 re-vendored `dist/`); no GOWA-owned file touched (D30), no migration, no secrets.
- Review GO (task-19-review.md): 0 Critical, 0 Important, 3 deferred Minors (no direct `TestAuthStatus` row for the deactivated-super-admin recovery case — definition correct, store-level pinned; screenshots are Playwright renders; full-suite scope left to CI). No-full-App-jsdom-boot-test call accepted (same as PR17).
- Gates: implementer (full suite: only the known sandbox-only sticker failure + two load flakes passing standalone; Lite 1108/0) + reviewer (affected packages fresh, live smoke, 3 screenshots inspected) + coordinator (build/vet clean; full suite green except the known sticker failure + one handler load flake — `TestScheduleInboxRoutes` — passing standalone; smoke boot virgin+passcode → `passcode_required:true`, wrong → 403, `/health` + `/` 200). CI green on GitHub (Go 1m59s — the sticker test passes there, confirming sandbox-only; Frontend 11s).
- CI-watch trap noted: the first `gh pr checks --watch` exited early with a false green (only the skipping upstream Docker jobs were registered; the Lite CI checks registered seconds later). Verified the Lite CI run directly (both jobs pending → pass) before merging. Lesson for future PRs: confirm the Lite CI Go + Frontend checks exist and pass before trusting a green watch.
- Sequencing correction (coordinator): README docs PR next, then PR20 (release prep — the owner's prioritized path), then the NOTICE fix, then the `.env.example` fix. This supersedes the previous entry's order, which omitted PR20. The three docs/config PRs stay outside the feature-queue numbering (no renumbering).

**README DOCS PR DONE (PR #21, merge 8206003, 2026-12-12 ~03:33 EET; CI green Go 2m32s, Frontend 16s) — owner order 2026-12-12 02:47 EET**
- Record (as instructed): the draft was Instinct's (WhatsApp msg `3F6639AC3F5EA4CFC6`, attachment `README-70ed4379.txt`); the reviewer was the coordinator (independent check, not Instinct), reviewed against main @ `21e95a0` (Instinct's stated basis; main had not moved); what changed in the draft before merging: exactly corrections C1–C7 (status commit → `2854839`; merged list → PR0–PR19 incl. the passcode field; next → PR20 release prep; queued → PR21–PR27; pin → `b79c7ee`; passcode-field limitation + "Until PR19 merges" note removed; pairing bullet qualified to QR-only for Lite). Full review: `.superpowers/sdd/2026-12-11-single-binary/task-readme-review.md`; implementer report: `task-readme-report.md`; PR review: `task-readme-pr-review.md` (GO, 0/0/0).
- One incident: the first implementer dispatch blocked because the draft copy in `/tmp` had been cleaned up (tmpfs); the implementer correctly made no commit and did not use the gateway credential (brief said no secrets). Coordinator re-fetched the attachment from the WhatsApp message (13,779 bytes / 286 lines, same file) to a durable SDD path and re-dispatched.
- Gates: implementer (only `readme.md` in the diff, 248+/877−; all relative links resolve; present/absent greps clean; tables well-formed) + reviewer GO (draft-vs-final diff = exactly 5 hunks, each mapped to C1–C7; hard rules verified; no original-GOWA description, no download links) + coordinator (worktree clean, one file, absent-text clean) + CI green (Lite CI run watched to completion — no false green).
- Reviewer-noted correction to the review record: the coordinator review file wrote the pairing-code REST path as `/app/login-code`; the actual path is `/app/login-with-code` (`src/ui/rest/app.go:128`). The README never named the path, so it is unaffected; the review file is corrected in this ledger commit.
- Next: PR20 (D35 release prep), then the NOTICE pin fix, then the `.env.example` fix.

**PR20 DONE + RELEASE v0.0.1 PUBLISHED (PR #22, merge a4f5ab7, 2026-12-12 ~03:54 EET; CI green Go 2m4s, Frontend 21s)**
- D35: both GoReleaser configs in `.github/workflows/release.yml` now publish to `compnew2006/gowa-unified` (zero `aldinokemal` refs left in the file); `release-sdks` disabled via `if: false` (job text kept for upstream merges; needs absent `SDK_RELEASE_APP_PRIVATE_KEY`); `AppVersion` `v9.12.0` -> `v0.0.1` (`src/config/settings.go:10`; no test asserted the old literal). Diff: 2 files, 6+/6-. D30 exception scope respected (release config only, no runtime change beyond version string). Reviewer GO (0 critical, 0 important, 1 minor: stale readme AppVersion line — fixed in this ledger commit).
- Tag `v0.0.1` (annotated) pushed on merge `a4f5ab7`. Release workflow run 48915768004 SUCCESS (build-linux-windows 5m43s, build-macos 2m32s, release-sdks skipped). Release verified via `gh release view v0.0.1`: https://github.com/compnew2006/gowa-unified/releases/tag/v0.0.1 — not draft/prerelease, published 2026-12-12T01:56:18Z, 8 artifacts (`whatsapp_0.0.1_{darwin_amd64,darwin_arm64,linux_386,linux_amd64,linux_arm64,linux_armv7,windows_386,windows_amd64}.zip`) + `checksums.txt` + `checksums-macos.txt`.
- Note: the tag push also triggered upstream's Build Docker Image workflow, which FAILED in 15s (separate from Release; registry/1Password access). Not part of D35 acceptance; recorded, not chased.
- Next: NOTICE pin fix PR, then `.env.example` Lite vars PR, then PR21 (D33).

**NOTICE PIN FIX DONE (PR #23, merge 2eb999f, 2026-12-12 ~04:05 EET; CI green Go 2m53s, Frontend 15s)**
- `NOTICE.md:20`: `0814ff8` -> full pin `b79c7eeacb8b5d21c4b0ed5f867f7fcf28b9409b`, byte-identical in all three spots (NOTICE, `scripts/rebuild-lite-ui.sh` PINNED_COMMIT, `lite-ci.yml` ref). One file, 1+/1-. License split unchanged. Reviewer GO 0/0/0. Outside feature-queue numbering.
- Next: `.env.example` Lite vars PR, then PR21 (D33).

**.ENV.EXAMPLE LITE VARS DONE (PR #24, merge 6763737, 2026-12-12 ~04:10 EET; CI green Go 2m36s, Frontend 18s)**
- All 10 Lite vars (8 readme rows) documented in `src/.env.example` with code-verified defaults; none invented, secrets empty. Key finding documented in both files: Lite vars read process env only (`os.Getenv`); Viper-loaded `.env` does not populate process env (direct run: `.env`-only vars have no effect; shipped Compose passes `src/.env` as `env_file`, so under Compose they work). Readme Configuration sentence fixed. Reviewer GO-WITH-MINORS (minor 1 Compose qualification fixed + scoped re-review GO; minors 2-3 deferred to final triage: LITE_DB_PATH absolute-path note, allowlist hostname shorthand). Outside feature-queue numbering.
- Next: PR21 (D33 misc Statuses & Channels unavailable state).

**INSTINCT RELEASE EVALUATION + DOC FINDINGS QUEUED (2026-12-12 ~04:16 EET, parent relay)**
- Instinct evaluated published v0.0.1: PASSED all 4 D35 items — D35 CLOSED. PR19 (D34) already passed earlier.
- Four doc findings (STATE.md open item 12) queued as ONE docs fix PR after PR21 (outside feature numbering, Ponytail-full, no live deploy):
  1. Stale `readme.md` inside the release zip — packaging must carry the current readme (verify GoReleaser files/archive config in release.yml; note release.yml is GOWA-owned — D30 exception already granted for PR20 release config; a packaging-files change there is the same release-config scope, record it in the PR).
  2. Two readme lines falsely claim no releases/tags: line 44 "**Not yet:** no releases or tags are published" and line 229 "release/docker workflows ... present but unused; no tags exist yet" — v0.0.1 is published; correct both (keep the no-live-deploy part of line 44-45, still true).
  3. Quick start missing download/checksum step + binary name (e.g. linux-amd64 artifact `whatsapp_0.0.1_linux_amd64.zip`, checksums.txt) — add.
  4. Licence tension — PENDING OWNER DECISION, do NOT resolve, do NOT change licence text: readme/NOTICE prohibit distribution without a written commercial UI licence while binaries publish on GitHub Releases. Parent flags to owner in 09:00 summary.

**PR21 DONE (PR #25, merge 96fe352, 2026-12-12 ~05:05 EET; CI green Go 2m27s, Frontend 13s)**
- D33 fixed Lite-side only (Lite 9366c12 pushed; pin both spots; re-vendored; zero Go, no migration, D30 clean): Statuses + Channels tabs show «غير متاح في الإصدار ده» / "Not available in this version", queries enabled:false, no path (incl. header refresh on Calls — review round 1 Important, fixed + scoped re-review GO) fires unimplemented routes; Calls tab loads. No permission expansion, no backend. Lite suite 1111/1111; 24 D29 screenshots; smoke tenant 403/no-auth 401 unchanged (super-admin 404-vs-400 state-dependent fall-through pre-existing, R-M3 follow-up unchanged). Deferred minors: header 0 counter on Calls; substring enabled:false assertion.
- Next: docs fix PR (Instinct release findings 1-3; finding 4 licence tension pending owner decision, untouched), then PR22 (D21 English-only names).

**RELEASE-DOCS FIX DONE (PR #26, merge ca2d7d6, 2026-12-12 ~05:10 EET; CI green Go 2m26s, Frontend 11s)**
- Findings 1-3 fixed: both GoReleaser archive configs explicitly list `readme.md`/`NOTICE.md`/`LICENCE.txt` (defaults missed NOTICE + British-spelled LICENCE; takes effect next tag, v0.0.1 zips unchanged); readme no-releases claims corrected + status refreshed (PR0-PR21, pin 9366c12); Quick start download/checksum/binary steps added. Licence text untouched — finding 4 still PENDING OWNER DECISION. Reviewer GO-WITH-MINORS (1 cosmetic line-wrap, deferred).
- Next: PR22 (D21 English-only device/account names).

**PR22 DONE (PR #27, merge 317f6cc, 2026-12-12 ~05:35 EET; CI green Go 2m12s, Frontend 15s)**
- D21: English-only names on creation (`^[A-Za-z][A-Za-z0-9 _-]*$`, both name fields, 400 naming rule, rename inherits, grandfathered reads). 3 files +124/-0 lite-only, reviewer GO. Blank/blank + rename-to-empty 400 accepted per R-N1/R-N2.
- Next: PR23 (D22 real per-tenant disk quota, migration 014, granted D30 download-guard hook + mandatory e2e regression test).

**PR23 DONE (PR #28, merge 075e8f6, 2026-12-12 ~06:00 EET; CI green Go 2m58s, Frontend 11s)**
- D22: disk_quota_bytes + inventory + computed usage + reconciliation + granted hook (ExtractMedia + reupload), mandatory e2e tripwire genuine. Reviewer GO-WITH-MINORS (5 deferred: dedup hardlink overcount, Chatwoot policy, check-record race, relative paths, plan update full-replace resets disk quota if omitted — PR24 UI note).
- Next: PR24 (D23 super-admin landing, R20 unchanged).

**INSTINCT PR22 EVALUATION PASSED (2026-12-12 ~06:01 EET) — D21 CLOSED; side fix queued**
- All 6 checks passed. Side notes (STATE.md open item 15) queued as ONE small fix PR after PR24 (current item; outside feature numbering, Ponytail-full):
  1. Cross-tenant device_id collision returns 500 INTERNAL_ERROR (pre-existing, no data leak) — make it 409 or 404 (implementer picks by existing error conventions, records choice), with cross-tenant test: tenant B cannot see/affect tenant A's device.
  2. Error prefix "lite service:" cosmetic — fold in ONLY if trivial shared-code change, else leave.
- Licence-distribution tension still pending owner decision 09:00; no licence text changes.

**PR24 DONE (PR #29, merge 9f2b2c8, 2026-12-12 ~06:50 EET; CI green Go 2m47s, Frontend 16s)**
- D23: super-admin lands /admin tenants/plans CRUD, role routing/nav gating, R20 untouched, R-L6 covered, Lite 157d44e. Reviewer GO-WITH-MINORS (4 deferred: zero-plans form hint, expiry truncation, DOM test bypasses shell, raw-bytes inputs).
- Next: device_id collision fix (Instinct PR22 side note), then PR25 (D26 nav/settings).

**DEVICE_ID COLLISION FIX DONE (PR #30, merge af44770, 2026-12-12 ~07:00 EET; CI green Go 2m53s, Frontend 21s)**
- 409 DEVICE_ID_TAKEN byte-identical same/cross-tenant, no leak/orphan, isolation test. Reviewer GO-WITH-MINORS. Global lite service: prefix deferred.
- Next: PR25 (D26 navigation + settings by task).

**PR25 DONE (PR #31, merge 486ee4b, 2026-12-12 ~07:50 EET; CI green Go 2m9s, Frontend 20s)**
- D26 nav labels + settings by task, Lite b6c2f1a, reviewer GO-WITH-MINORS (deferred list in review).
- Next: PR26 (D27 inbox empty states + mobile two screens; mobile = proposed improvement, not confirmed bug).

**INSTINCT PR25 EVALUATION PARTIAL 4/6 (2026-12-12 ~08:16 EET) — D26 OPEN, repair queued after PR26**
- Passed: expandable labelled sidebar, Back/Reload retention, touch/keyboard visible focus, settings no 403 + role limits.
- Repair PR (Lite source only D30, Ponytail, D29 screenshots, after PR26, outside numbering):
  1. Team table horizontal scroll at 390px (356px container vs 718px AR / 777px EN) — no horizontal page scrolling.
  2. No visible text add-account button once an account exists (only "+" tooltip 390/1280) — clear labelled button.
- Owner 09:00 flags (no action): licence tension + post-14-Dec Instinct channel.

**OWNER LICENCE DECISION (2026-12-12 09:23 EET, tapped «سطر الترخيص بس دلوقتي») — tension CLOSED by carve-out line**
- Approved: ONE line in NOTICE.md + readme Licensing: downloading/running official GitHub release binaries (e.g. v0.0.1) permitted for evaluation; production/commercial/hosted/redistribution/sublicensing still require Noiemany separate written commercial licence. Proprietary otherwise unchanged, GOWA MIT unchanged, no re-licensing.
- Queue: small docs PR after PR26 + D26 repair (FIFO), review + CI green + merge.
- Instinct post-14-Dec channel NOT decided; parent reminds before 14 Dec.

**EXTERNAL AUDIT ROUTED (owner 2026-12-12 09:33 EET, reviewed main 8555be5; parent code-verified blockers)**
Queue: after PR26 + D26 repair + licence docs PR, Phase 0 jumps ahead of PR27/Final. One PR/fix, Ponytail, D30, Instinct retest/merge. Verify remaining in code before fixing.
- Phase 0: L-01 P0 Lite /ws shadows GOWA WS hub (rest.go:242 vs :258, hub 401 no Next; v0.0.1 shipped) move Lite hub distinct path + UI pin/re-vendor, acceptance GOWA 426/101 + Lite live + route regression test. L-04 P1 settings key silently regenerated, backup DB-only no .key; copy key + fail loudly, restore decrypt test. L-02 P1 bulk-lifecycle no permission gate; gate by action, 403 negative test. L-14 pins disagree NOTICE b79c7ee vs built b6c2f1a vs embed/inventory 0814ff8; unify + CI drift check (early with licence PR). LICENSE-GOWA-LITE missing release archive both configs; add (licence PR/Phase0).
- Phase 1: L-03 claim+persist transaction + wire purges (zero callers), redelivery acceptance. L-05 ingest drop counter+durable+drain stop. L-16 close-rating stuck sending [verify]. L-09 dedup rename/link + Stop wait [verify].
- Phase 2: L-06 login rate limit + dummy bcrypt timing. L-07 writeError generic 500 + log. L-10 backup perms [verify]. L-11 hub session once [verify]. L-12 admin order AST test [verify]. L-13 Logout error ignored. L-17 liteStore never closed [verify]. L-18 CI PR-only no -race [verify]. L-25 cross-tenant schedule test two DBs [verify].
- Record only: L-08 SetMaxOpenConns(1) defer split. Verify+queue later: L-15 audit log, L-19 UI served API failed, L-22 disk declared-size fail-open, L-23 webhook replay, L-24 PKs tenant_id.
- Pending owner product decisions, do NOT implement: L-20 LITE_ENABLED, L-21 base-path, Q3 NOTICE cover Go backend semantics.
- Final verify add: schedule send-dedup guarantee unverified; audit acceptance + backup-restore + real-send policy.

**OWNER RELEASE DECISION (2026-12-12 09:35 EET, «استنى للفحص النهائي»)**
- NO v0.0.2 hotfix. Audit fixes merge to main Phase0→1→2. Next release only after Final verify complete + Instinct latest evaluation no open blockers + owner confirms production-ready. Do not tag/publish before that.

**AUDIT FOLLOW-UP (2026-12-12 09:35 EET)**
- L-01 RUNTIME-PROVEN: GET /ws returns Lite UNAUTHORIZED invalid/expired ticket (hub.go:188), GOWA would 426; no clean config (empty base GOWA WS dead, set base Lite broken). Acceptance must include runtime /ws check.
- L-26 NEW Phase 0: gowa-lite.db 0644 world-readable (bcrypt/session hashes/encrypted secrets), OpenLiteDB MkdirAll 0755 no chmod. Fix dir 0700 DB+wal/shm 0600, tighten existing on boot; stat acceptance fresh+upgrade.
- L-04 corroborated: .key lazy/absent, backups only .bak.db.
- Housekeeping checked coordinator: 127.0.0.1:3000 = PID 2391 ./whatsapp rest cwd ~/workspace/go-whatsapp-web-multidevice/src since 05:56 EET = Instinct loop GOWA gateway, NOT stray unified, left running. No listener on 3001 now; auditor PID 55364 gone.

**PR26 DONE (PR #32, merge b6d26cd, 2026-12-12 ~09:45 EET; CI green Go 2m49s, Frontend 14s)**
- D27 inbox empty states/mobile, Lite a6eb0b1, Go inbox contract+avatar gaps fixed. Reviewer GO-WITH-MINORS.
- Next: D26 repair, licence docs (+L-14 pins/LICENSE archive), Phase 0 audit.

**AUDITOR FIX PLAN ADOPTED (owner-relayed 2026-12-12 09:39 EET) — supersedes L-01 path-move**
- Phase 0 order L-01 first, L-04 2a before 2b, restore drill before any release (release waits Final).
- L-01 fall-through hub.go Lite-owned, no UI rebuild/D30: no ticket -> c.Next() GOWA /ws; invalid ticket -> 401 no fall-through; valid serve. Update hub comment. Acceptance 426 no-ticket, garbage 401 guard not invoked, valid upgrade Lite, upgrade no-ticket GOWA, byte-identical GOWA behavior, ws/cmd tests. Named tests incl router-level TestHostWsReachableBehindLiteHub + AST order guard.
- L-04 2a never overwrite existing key; missing+enc rows loud error no generate; env rotation loud. 2b per-backup same-stamp key copy 0600 atomic, extend backupFileRe prune pairing. 2c restore docs. L-26 same step DB/wal/shm 0600 dir/backups 0700 tighten boot. Acceptance 8 items incl restore drill decrypt + restore without key loud boot. Named tests, prune pairing most important.
- AppBasePath empty, L-21 owner decision. No prod deployment/no .key/no enc rows to break.

**AUDITOR FOLLOW-UP 3 (2026-12-12 09:41 EET)**
- HANDOFF D35 stale pre-release entry corrected to post-release (v0.0.1 published 01:56:18Z, tag a4f5ab7, AppVersion v0.0.1, carve-out stands).
- L-27 [conditional] Phase 2: .env.example APP_TRUSTED_PROXIES=0.0.0.0/0 + X-Forwarded-Host trust can spoof CSRF origin guards behind proxy forwarding client header; running instance safe unset. Fix template empty/commented warning + readme proxy note. Acceptance fresh template trusts none.

**L-21 RECORDING CORRECTION (auditor 2026-12-12 09:43 EET, adopted verbatim in HANDOFF)**
- Empty AppBasePath is deployment constraint from Lite-layer defect, NOT permanent design/D30 decision. L-21 fix touches rest.go:242, pending D30 exception + owner decision. Supersedes earlier framing. Blocker plans approved: fall-through -> 2a -> 2b (L-26 prerequisite) -> restore drill.

**INSTINCT PR26 EVALUATION NO FULL ACCEPTANCE (2026-12-12 09:57 EET, C118BD61A8741A6FE6) — D27 OPEN**
Verify each in code, label PR26 regression vs pre-existing:
1 Favourites second panel stays «اختر محادثة». 2 media-only backend not filtering (35 text). 3 mobile 390 scroll lost back (explicit D27 acceptance). 4 pagination limit/total/offset broken. 5 history 404 %40 vs literal @ 200.
Decision item: agent last-message snippet permission/privacy verify/report owner, do not change permissions.
Queue rationale coordinator: D26 repair already running + licence docs small; D27 repair immediately after licence, before Phase 0 (regression #3 explicit acceptance), split PRs if backend/UI separate. Screenshots UI fixes.

**OWNER PARALLEL WORKFLOW (2026-12-12 10:13 EET)**
- Owner also raises PRs/fixes parallel. Fetch before branch/PR/merge/ledger; rebase/merge main if landed. Unknown branch/PR/commit = owner's; never force/rebase/close/rewrite his. Spot owner PR: review+CI, merge if green/non-conflicting record owner-authored; conflict/red record+flag untouched. Overlap in-flight: owner wins adapt ours.
- Owner fix landed: 8bf8dc4 labelled logout platform admin, merge 9817d84 feat/lite-admin-logout (+96885a6 handoff, d6597bf merge). No open PRs at check.

**D26 REPAIR LANDED VIA OWNER PIN (2026-12-12 ~10:25 EET) — branch closed unmerged**
- Reviewer GO-WITH-MINORS code, NO-GO merge bec2657: owner logout merge 9817d84 pinned Lite 2be6627, direct child of D26 Lite 25f5a5a; main dist already contains team-user-card + logout. Merging branch would downgrade pin/erase logout. Coordinator verified pin/dist on main. D26 repair in main, Instinct retest owed. Next licence docs.

**LICENCE/L-14 DONE (PR #33, merge e745f93, CI Go 2m49s Frontend 14s)**
- Carve-out line, pins 2be6627 unified + drift CI, LICENSE archive both. Next D27 repair.

**INSTINCT D26 RETEST PASSED 4/4 (2026-12-12 10:45 EET, main a193207) — D26 CLOSED**
- Minor docs queued after D27 repair: LICENSE-GOWA-LITE evaluation clause source-inspection only vs NOTICE/readme official-binary exception. Unify exact scope source+vendored, --check.

**D27 REPAIR DONE (PR #34, 2026-12-12 ~11:35 EET, CI Go 2m54s Frontend 15s)**
- 5 failures fixed, pin 3380c82 all spots. Snippet privacy owner decision pending. Next LICENSE text unify, then Phase 0 L-01.

**LICENSE TEXT UNIFY DONE (PR #35, CI Go 2m55s Frontend 20s)**
- Pin 9fea930. Next Phase 0 L-01 fall-through.

**L-01 DONE (PR #36, CI Go 2m56s Frontend 13s)** fall-through. Next L-04 2a/2b/2c+L-26.

**L-01 EMPTY-TICKET FIX DONE (PR #37, merge b69d43e, CI Go 2m9s Frontend 18s)**
- Instinct evaluation 4/5: present-but-empty `?ticket=` fell through to host. Adjudicated confirmed in code; acceptance explicit. Hub now discriminates query-param presence: absent only falls through; `?ticket=`/bare `?ticket`/garbage -> Lite 401, host not invoked. Reviewer GO. Next L-04/L-26 re-review, then L-02.

**L-04/L-26 DONE (PR #38, merge 0961b33, CI Go 2m42s Frontend 14s)**
- 2a fail-loudly + atomic key publish; 2b snapshot-validated per-backup key copy/prune pairing; 2c restore docs; L-26 DB/backups perms 0700/0600. Review NEEDS FIXES -> fix round -> re-review GO. Restore drill + wrong/missing-key loud failure covered; Final drill should include wrong-key restore. Next L-02 bulk-lifecycle permission gate.

**L-02 DONE (PR #39, merge 12b6442, CI Go 2m27s Frontend 13s) — Phase 0 complete**
- Bulk lifecycle gated by action (close/reopen chats:close; assign/release chats:assign), R20 preserved, uniform invalid-action 403. Review oracle fix -> re-review GO. Next Phase 1 L-03 claim+persist transaction + purge wiring.

**L-03 DONE (PR #40, merge 16c19ad, CI Go 2m26s Frontend 24s on rerun)**
- Gateway claim + tombstone check + cached-message persist are now one transaction; persist failure rolls back the claim so redelivery succeeds exactly once. Duplicate/tombstone semantics preserved; broadcast/hooks only after committed persist. Expired gateway fingerprints + idempotency keys purge on ingest Start and hourly. Reviewer GO. First CI run failed unrelated `TestScheduleInboxRoutes` (drawer list empty); standalone `-count=20` passed and CI rerun was green — recorded as flake, not hidden. Next L-04 restore-docs correction, then L-05.

**L-04 RESTORE-DOCS CORRECTION DONE (PR #41, merge 26acb95, CI Go 2m32s Frontend 15s)**
- Instinct PR #38 evaluation 5/6: L-26 closed on Linux, L-04 operational pass, restore-docs partial. Docs now match actual behavior: missing/wrong key leaves GOWA host up, Lite init fails and Lite /api is not mounted until original key/secret is restored + restart; backup-key/env-secret wording qualified for key-file mode, pre-existing keys, encrypted credentials, and secret-free snapshots. Reviewer GO. Next Phase 1 L-05.

**SNIPPET PRIVACY VERIFIED [مؤكد] — OWNER DECISION PENDING, NO BEHAVIOR CHANGE**
- Any tenant user with `chats:read` (default agent role included) and access to a device receives, in `GET /api/unified/chats`, the full server-side `last_message_text` of the latest non-revoked cached text/media message for chats on that device, plus chat name/JID, last-message time/type, and unread count. `ListChats` does not apply lifecycle content-access redaction to previews, so pending/unassigned, assigned-to-other, and closed chats all expose that snippet. By contrast, the messages endpoint redacts content unless supervisor/view-all or the chat is open and assigned to the caller. Device scope and tenant scope still limit exposure. Coordinator changed nothing; owner must decide whether list previews should be redacted/truncated for non-content-access chats.

**LOGOUT FIX VERIFICATION ADDENDUM (2026-12-12 ~14:05 EET — evidence for the 10:13/10:25 entries: Lite 8bf8dc4 → 2be6627, gowa-unified merge 9817d84)**
- Full admin+user workflow simulation on an isolated instance, 28/28 checks: super-admin denied tenant screens (403) and allowed /api/admin/plans (200); plan+tenant+tenant admin created; all 8 read screens 200; device quota 409 QUOTA_EXCEEDED past the plan limit; tenant isolation 403 "super-admin only"; no session 401; logout 200 then 401 SESSION_EXPIRED.
- go build + go vet green on that merge; every package ok except 2 `usecase` failures that are environmental on the build machine (ffmpeg 9.1 has no libwebp encoder) — identical before the change, so not caused by it.
- Change stayed inside the Lite source (src/pages/platform-admin.tsx, +37/-8): no hand-edit of the vendored dist/, no GOWA-owned file touched, no D30 exception needed. Pin 2be6627 has since moved on (3380c82, then 9fea930).
- Open: D29 screenshot matrix still incomplete — verified only at the live panel width; 390px / RTL-LTR / dark-light not produced.

**HANDOFF L-21 DEDUPE (2026-12-12 ~14:05 EET)**
- HANDOFF carried the L-21 AppBasePath constraint twice: the section 1 (D30) entry and two trailing paragraphs from 7a3e328. Kept the section-1 entry (superset text) and removed the trailing duplicate, with a pointer line in its place. The constraint wording and the pending D30 exception for `src/cmd/rest.go:242` are unchanged; no decision altered.

**INSTINCT L-03 + PR #41 EVALUATION PASSED (2026-12-12 14:00 EET) — L-03 CLOSED, L-04 FULLY CLOSED**
- L-03 passed 5/5. PR #41 docs-2c passed; with PR #38 operational pass + L-26 Linux closure, L-04 is fully closed.

**L-28 WEBHOOK SESSION LEAK VERIFIED [مؤكد] — DEFECT, QUEUED AFTER L-05**
- Intended design is public HMAC-only: `handler/webhook.go` says PUBLIC/no RequireAuth and the per-connection HMAC is the authentication. Production mount defeats it: `registerLiteAPI` creates `authed := api.Group("", auth.RequireAuth)` before `RegisterWebhookRoutes(api, ...)`; Fiber group middleware registered at the `/api` prefix runs for later routes on that parent (same leak the admin-group-last comment warns about), so a valid-HMAC external webhook without a Lite session gets 401 UNAUTHORIZED before HMAC verification. Present on baseline `4a17952` (same order), pre-existing, not an L-03 regression. Handler tests missed it because `webhookApp` mounts auth+webhook without creating the shared authed group first. Fix queued after L-05, before L-16/L-09: register webhook routes before the authed group exists (wiring-only reorder inside grandfathered `registerLiteAPI`; no auth weakening), with a production-order regression test: valid HMAC + no Lite session → 200 and cached; invalid HMAC → 401 INVALID_SIGNATURE; authed tenant routes still 401 without session; admin group still last. Note: host-level Basic Auth (`APP_BASIC_AUTH`) is separate GOWA surface protection and is not weakened by this fix; a gateway that must cross it can present Basic credentials (e.g. URL userinfo) — changing that is an owner decision, not part of L-28.

**L-29 WEBHOOK 200-ON-PERSIST-FAILURE VERIFIED [مؤكد] — DEFECT, QUEUED WITH L-28**
- `handleGowaWebhook` logs any `IngestWebhook` error and still returns 200 SUCCESS. Persist/store failures from `Ingest` (claim+persist, upsert, tombstone read, reaction record) therefore acknowledge delivery; the GOWA sender retries only non-2xx (5 attempts, 1/2/4/8s backoff in `submitWebhook`), so it will not redeliver and the event is lost. Exactly-once from L-03 holds only relative to a re-presented event. Fix queued with L-28 (same webhook PR if reviewable, else immediately after): classify permanent vs transient — unknown/cross-tenant device, duplicate, tombstone-drop, unknown event stay 200/204 (never retry forever); malformed/no-id stays 400; transient persist/store failure returns non-2xx (500/503) so the gateway retries, relying on L-03 claim rollback + fingerprint dedup for safe redelivery. Also stop masking transient lookup failures as unknown-device drops where they feed the webhook path (`Ingest` GetDeviceTenant error, `webhookConnectionOwnsDevice` false on DB error) or explicitly scope why not. Tests: injected persist failure → non-2xx, redelivery after fault clears → 200 exactly once; cross-tenant/unknown device → 200 and nothing ingested. Coordinate with L-23 replay (Phase 2): HMAC has no timestamp/nonce and replay protection is fingerprint-only for MESSAGE_RECEIVED; L-29 redelivery is safe for messages via dedup, edited/reaction/revoke are idempotent upserts/marks, device-lifecycle broadcasts may repeat harmlessly.

**L-05 DONE (PR #42, merge 5ac1d33, 2026-12-12 ~15:45 EET; CI green Go + Frontend)**
- Ingest queue-full refusal now appends a durable drop record (migration 015 `ingest_dropped_events`, tenant-scoped reads, NULL-tenant rows invisible) under the same critical section as the refusal; single recorder goroutine persists async (no DB I/O on whatsmeow dispatch path; crash window documented in code). Stop drains queued events; enqueue-after-stop refused-and-recorded; snapshot flush cannot hang under continuous producer; overflow backlog capped and counted unrecorded.
- Independent re-review GO (race tests pass). Non-blocking follow-ups: drop-table retention/purge (fold into L-03 purge loop later), no admin/health consumer for drop reads yet, overflow/DB-failure paths untested.
- Next: L-28/L-29 webhook fixes (one PR if reviewable), then Phase 1 remainder L-16/L-09.

**INSTINCT L-05 EVALUATION PASSED 6/6 (2026-12-12 16:02 EET, PR #42 @ 47b2b93) — L-05 CLOSED, no blockers**
- Phase 1: L-03 + L-05 closed. Remaining Phase 1: L-16, L-09 (after L-28/L-29 webhook PR).

**L-28/L-29 DONE (PR #43, merge 4e0b8bb, 2026-12-12 ~16:25 EET; CI green Go + Frontend)**
- L-28: webhook routes register on parent api before authed group exists (grandfathered registerLiteAPI reorder in rest.go, AST order pin added); valid HMAC without Lite session → 200 cached, invalid → 401 INVALID_SIGNATURE, tenant/admin still 401 without session, admin last. No auth weakening; host Basic Auth untouched.
- L-29: transient persist/store/lookup failure → 503 INGEST_UNAVAILABLE (gateway redelivers; L-03 rollback + fingerprint dedup = exactly-once); unknown/cross-tenant/duplicate/tombstone → 200, unknown event 204, malformed 400. Transient lookup failures no longer masked as unknown-device drops. Review NO-GO B1 (stale reaction redelivery regressed newer emoji) fixed 9552da8: merge persisted reaction state, single-tx reactions_json merge, send.go same helpers; re-review GO. Residual pre-existing same-actor race noted, not introduced.
- Instinct retest owed. Next: Phase 1 remainder L-16 (verify), L-09 (verify).

**L-16 DONE (PR #44, 2026-12-12 ~16:45 EET; CI green on rerun — first run failed known flake TestScheduleInboxRoutes, same as PR #40)**
- Verified [مؤكد]: close-rating claim had no timestamp; post-claim bare returns + crash/restart stuck rows in 'sending' forever (ticker/startup only list 'queued'). Fix: 15m lease stamped at claim into next_retry_at, tenant-scoped ReclaimStaleSendingRatings via existing FailRatingPrompt backoff (terminal 24h), failClaimed() on post-claim errors, no migration, pre-fix stuck rows reclaim first tick. Reviewer GO, test proven failing on base. Instinct retest owed (with PR #43).
- Phase 1 remaining: L-09 (verify). Then Phase 2.

**INSTINCT PR #43 EVALUATION PASSED 5/5 (2026-12-12 ~16:45 EET) — L-28/L-29 CLOSED**
- Note: L-05 stress test times out under single scheduler both before and after merge — not a regression. L-16 test request sent to Instinct; evaluation pending.

**L-09 DONE (PR #45, 2026-12-12 ~17:00 EET; CI green) — Phase 1 complete (L-03, L-05, L-16, L-09; L-28/L-29 closed by Instinct)**
- Dedup link order crash-safe (temp hardlink + atomic rename-over, path never missing, never-delete-last-copy); Stop() waits for running tick (WaitGroup, ingest/rating pattern). Reviewer GO. Non-blocking: crash-leftover .dedup-link-* never cleaned (harmless hardlink); backup/disk-quota jobs share old Stop shape — fold into Phase 2 L-17 area if verified.
- Next: Phase 2 — L-06 login rate limit + dummy bcrypt, L-07, L-10, L-11, L-12, L-13, L-17, L-18, L-25, L-27 (L-08 defer).

**L-06 DONE (PR #46, 2026-12-12 ~17:20 EET; CI green) — Phase 2 started**
- Dummy bcrypt on unknown/inactive (exactly one compare per failure path, no timing oracle); in-memory limiter: login per-username 10/15m, per-IP 30 failed/15m (success refunds), setup passcode 5/15m global+per-IP constant-time; 429 RATE_LIMITED + Retry-After; atomic reservation, success clears counter. Reviewer GO. Minors recorded: prune O(n) under mutex ≥4096 keys (throttle later), lockout-DoS comment overclaims under sustained attack, handler rate-limit test slow under -race.
- Next: L-07 writeError generic 500.

**INSTINCT EVALUATIONS (2026-12-12 17:15 EET): L-16 CLOSED; L-09 REOPENED item 2**
- L-16 (PR #44) PASSED, no blocker — CLOSED. Full-suite red only known TestScheduleInboxRoutes flake.
- L-09 (PR #45) 3/4: item 2 FAILED — inode-reuse concurrent-write case: dedup overwrote new content with old bytes 5/5 on synthetic files. No production data-loss evidence, but L-09 OPEN, Phase 1 verification incomplete until dedup guarantees never to replace concurrently-changed content with stale bytes. (Reviewer had noted in-place mutation TOCTOU as non-blocking; Instinct proved it.) Fix as own PR next (after in-flight L-07, before rest of Phase 2): verify in code, guard re-stat/hash or link-then-verify so concurrently-changed file is never replaced. Retest to Instinct on merge via loop.

**L-07 DONE (PR #47, 2026-12-12 ~17:40 EET; CI green)**
- writeError default 500 generic Arabic + server log (method/path/err, no query); mapped byte-identical; bulk INTERNAL_ERROR genericized; sentinel branches render sentinel.Error() (errors.Join leak closed; idempotency-key echo kept). Review NO-GO fold-ins fixed, re-confirmed.
- Next: L-09 item 2 concurrent-write guard (reopened by Instinct), then Phase 2 remainder.

**INSTINCT L-06 EVALUATION (2026-12-12 17:38 EET): normal paths pass, L-06 OPEN — window-settlement finding**
- Code-review finding (not execution failure): success settlement (username clear / IP refund) keyed only by key, not original reservation/window; window roll mid-attempt (bcrypt straddling rollover) lets settlement clear/refund the NEW window's counter. Requirement: settlement applies only to the original reservation/window. Matches reviewer minor #2. Fix as own PR after L-09 item2, before Phase 2 remainder (L-10 onward). Retest on merge via loop.

**L-09 ITEM 2 FIX DONE (PR #48, 2026-12-12 ~18:05 EET; CI green) — Instinct retest owed**
- Preserve-hardlink pin + final bracketed hash re-verify (duplicate + canonical) + post-rename restore; sweep skips/prunes .dedup-* temps. Review NO-GO blockers (canonical stat-only guard, temp index pollution) fixed. Residual pathname races documented.
- Next: L-06 window-settlement fix, then Phase 2 remainder L-10 onward.

**L-06 SETTLEMENT FIX DONE (PR #49, 2026-12-12 ~18:15 EET; CI green) — Instinct retest owed**
- Reservation carries window epoch; refund/reset no-op across rollover/recreate. Prune throttled. Reviewer GO.
- Next: Phase 2 remainder L-10, L-11, L-12, L-13, L-17, L-18, L-25, L-27.

**L-10 DONE (PR #50, 2026-12-12 ~18:30 EET; CI green) + INSTINCT L-06 CLOSED**
- Backup DB pre-created O_EXCL 0600 before VACUUM INTO (no world-readable window, planted symlink refused); dir/key/temp verified already safe (L-26). Reviewer GO.
- Instinct PR #49 settlement evaluation PASSED on 880fdb4 — L-06 CLOSED in tested scope.
- Next: L-11 hub session revocation, then L-12, L-13, L-17, L-18, L-25, L-27.

**L-11 DONE (PR #51, 2026-12-12 ~18:55 EET; CI green after cmd test signature fix b4323bf)**
- WS SessionCheck revalidation every 30s; logout/deactivate/password/role/device/tenant-expiry close socket (~30s nominal). Reviewer GO. Residual: role permission-set edit/delete doesn't revoke (pre-existing, broadcast tenant-only).
- Next: L-12 admin order AST test, L-13, L-17, L-18, L-25, L-27.

**L-12 DONE (PR #52, 2026-12-12 ~19:00 EET; CI green)**
- TestAdminRoutesRegisteredLast AST pin: admin strictly after all 16 Register*Routes, mutation-verified. Next: L-13 Logout error, L-17, L-18, L-25, L-27.

**L-13 DONE (PR #53, 2026-12-12 ~19:10 EET; CI green)**
- Logout failure → generic 500, cookie kept for retry; idempotent delete/double-logout pinned. Flagged not fixed: devices.go UnmapDevice/DeleteConnectionDevice swallowed after remote delete (stale tenant→device mapping residue) — partial-success semantics, queue as L-30 candidate verify later.
- Next: L-17 liteStore close/jobs stop, L-18, L-25, L-27.

**OWNER DECISION snippet privacy (2026-12-12 19:14 EET): «اخفي المقتطف عن غير المسندة ليه» — strictest option**
- In GET /api/unified/chats, redact last_message_text whenever messages endpoint would redact for that caller: only supervisor/view-all or open+assigned-to-caller sees snippet; unassigned, assigned-to-other, closed → empty/redacted preview. Name/JID/time/type/unread unchanged unless code shows content leak. Queue: after L-17, before PR27. Instinct test on merge via loop.

**L-17 DONE (PR #54, 2026-12-12 ~19:25 EET; CI green)**
- stopLite once-only on signal/listen-error/normal exits; order rating→ingest→BH→dedup→quota→backup→hub→store last; backup/quota Stop waits; rating double-stop fixed. Reviewer GO. Residuals: BH in-flight timer, GOWA scheduleStop on listen-error (exception territory).
- Next: snippet privacy redaction (owner decision 19:14), then L-18, L-25, L-27.

**WS CONTENT BROADCAST LEAK FOUND (2026-12-12, during snippet PR) — L-31 queued**
- MESSAGE_RECEIVED/MESSAGE_EDITED WS frames broadcast full message content (service/events.go messageResult) to all connected tenant clients; hub filters tenant-only, no per-recipient assignment/permission check. Agent can capture new message text live via WS even though list snippet now redacted. Owner snippet decision was scoped to GET chats; full privacy needs per-recipient hub filtering using same contentAccessDecision. Queue L-31 after Phase 2 remainder, before PR27/Final — parent to confirm priority with owner.

**SNIPPET REDACTION DONE (PR #55, 2026-12-12 ~19:45 EET; CI green) — Instinct test owed**
- Owner strictest decision implemented; shared predicate, fail-closed, reviewer GO. Non-lifecycle snippets visible matching messages endpoint. L-31 WS leak still open.
- Next: L-18 CI hardening, L-25, L-27, L-31, PR27.

**L-18 DONE (PR #56, 2026-12-12 ~20:40 EET; CI green incl. new Race + govulncheck jobs)**
- Push-to-main CI, coverage summary (baseline ~64.2%), race scoped jobs/store/ui/ws, govulncheck, Go 1.26.12 in Lite CI. Flags: release.yml still Go 1.26.0 (44 stdlib vulns in shipped binaries) — D30 exception decision pending owner; handler/service race excluded until test bcrypt/app.Test timeout fix (follow-up candidate L-32).
- Next: L-25, L-27, L-31, PR27.

**L-25 DONE (PR #57, 2026-12-12 ~20:55 EET; CI green)**
- Schedule cross-tenant tests now one DB, real schedules, full attack matrix; production scoping holds; other 24 CrossTenant tests single-DB.
- Next: L-27 trusted proxies template, L-31 WS filtering, PR27.

**L-27 DONE (PR #58, 2026-12-12 ~21:05 EET; CI green on rerun — first run flake TestSettingsEncryptionKeyConcurrentGeneration) — Phase 2 audit items complete**
- Template trusts none + warning, readme note, template test. Flagged GOWA-owned: root.go flag help/settings comment wildcard example + startup warn-log (owner exception decision).
- Next: L-31 WS per-recipient filtering, then PR27, Final verify. Open owner decisions: L-20, L-21, backend licence scope, release.yml Go bump, root.go wildcard docs, snippet WS scope (L-31 covers).

**INSTINCT L-18 EVALUATION CAVEATS (2026-12-12 20:52 EET) — disposition: FIX both, small PR after L-31**
- (1) Pending main CI run can be replaced/cancelled by newer push (concurrency group per ref, GitHub keeps one pending). Fix: concurrency group per-SHA for main (PRs per-ref + cancel), so every main commit keeps its run. Wording in workflow comment corrected to match.
- (2) Coverage profile not saved as artifact. Fix: upload-artifact step for coverage.out (retention short).
- L-18 not clean 5/5 until this lands + Instinct retest.

**L-31 DONE (PR #59, 2026-12-12 ~21:35 EET; CI green) — Instinct test owed**
- Per-recipient WS content filtering, fail-closed, reviewer GO. Residuals: L-33 role-permission edit doesn't delete holders' sessions (SupervisorView stale on open socket; fix delete sessions on permission change, before Final); device allow-list not applied on WS (view_all restricted user gets other-device content; group frames to users without chats:read); CloseReason/CachedTitle in redacted lifecycle assignment (consistent with HTTP).
- Next: L-18 caveat fix, L-33, PR27, Final verify.

**L-18 CAVEATS FIXED (PR #60, 2026-12-12 ~21:45 EET; CI green) — Instinct retest owed**
- Per-SHA main concurrency, coverage artifact upload, non-failing summary.
- Next: L-33 role-edit session revocation, PR27, Final verify.

**L-33 DONE (PR #61, 2026-12-12 ~21:55 EET; CI green) — Instinct test owed**
- Role permission-set change revokes holder sessions in same tx; reviewer GO.
- Next: PR27 D28 users table + roles screen, then Final verify.

**PR27 D28 DONE (PR #62, 2026-12-12 ~22:20 EET; CI green; Lite pin b20154e) — Instinct test owed**
- Named user actions, delete-with-username, system-role label + copy-to-custom, unsaved-leave warning; reviewer GO; screenshots 390/1280.
- Core queue complete. Next: Final verify + converge + archive. Release gated on Final + Instinct no blockers + owner confirmation.

**FINAL VERIFY (2026-12-12 ~22:30 EET) — code PASS, docs FAIL, upstream FAIL**
- PASS: build/vet/test (21 pkgs; only sandbox sticker flake; CI green same SHA), smoke 45/45, backup-restore drill incl wrong/missing key loud, audit acceptance L-01/L-02/snippet/L-31/L-27, schedule dedup at-least-once+pinned ID (not exactly-once), inbox policy on text/media send path.
- FAIL docs: HANDOFF/readme stale (PR22-27 TODO, old pin/main, fixed limitations listed), AppBasePath warning missing readme/.env.example, spec not archived. Fix: docs converge PR.
- FAIL upstream: 5 behind, v10 breaking (aa68582), 6 merge conflicts incl rest.go + deleted route-order test. D31 merge = real PR after docs.
- Policy gaps to confirm intent: reaction/forward/schedule/GOWA-direct bypass inbox policy; nil enforcer fail-open.
- Release gate still: Instinct retests (PR27/L-31/L-33/L-18 caveats/snippet) + owner confirmation. No release.

**DOCS CONVERGE DONE (PR #63, 2026-12-12 ~22:45 EET; CI green after flake rerun)**
- HANDOFF/readme current, AppBasePath warning, spec converge note. Final docs FAIL closed.
- Remaining Final item: upstream v10 merge (D31). Then Instinct retests + owner confirmation gate release.

**OWNER OVERNIGHT ORDER (2026-12-12 23:08 EET)** — «كمل انت بناء ومراجعة واختبارات حقيقية لحد ما اصحي اختبر كل السيناريوهات اللي ممكن يستخدمها المستخدم». No questions; synthetic data only; no live deploy/release. Queue: upstream v10 merge → full user-journey scenario testing (setup, super-admin, tenant admin, agent inbox, schedules, canned, business hours, analytics, groups, backups, quotas/expiry, privacy, cross-tenant) → defect PRs → morning summary ~09:00 EET.

**OWNER ADDITION (2026-12-12 23:10 EET)** — exhaustive scenario inventory from spec+UI+routes, test EVERY item: send/receive/react/forward/claim/assign/close/rate, favourites/archive/mute/pin if present, search/filters/pagination, groups, statuses/channels unavailable, calls, schedules, canned, business hours, analytics, notes, backups, quotas, expiry, permissions per role, cross-tenant, WS privacy, webhook HMAC/replay, multi-gateway. Synthetic/fake gateway only. Morning summary: coverage count + untested with reason.

**UPSTREAM v10 MERGED (PR #64, 2026-12-12 ~23:40 EET; CI green)**
- D31 done: upstream 7834bf8 in. Reviewer NO-GO (/devices Page decode) fixed dual-shape. Behavior: group directory topic/roster loss, remote v10 required for groups, webhook device_jid, pagination.
- Final verify upstream FAIL closed. Next: exhaustive scenario inventory + testing (owner overnight order).

**SCENARIO TESTING ROUND 1 (2026-12-13 ~00:10 EET, main 5584695, synthetic/fake gateway)**
- A platform/admin 253/259, B inbox/messaging 146/173, C features 165/170. Total 564/602.
- Reports: ~/workspace/.scenarios-{a,b,c}/REPORT.md
- Defect queue: S1 inbox tabs/filters dead (P1); S2 reaction/forward policy bypass (P1); S3 encoded deviceId 404 groups/schedules + wrong-connection misroute; S4 away-reply never sends (userID 0 policy); S5 payload drops reactions/is_revoked/sender/is_pinned/is_blocked; S6 bare device grant assign; S7 A-batch 409s (dup admin username, delete in-use plan), grant validation, probe envelope; S8 missing routes masked 403 (statuses/newsletters/calls/edit-send) — implement or unavailable-state; S9 presence viewer leak, avatar 204, restore orphan slot, pre-existing gateway devices adopt, dedup job re-arm.

**S1 DONE (PR #65, 2026-12-13 ~00:35 EET; CI green)** — inbox tabs/filters/counts wired; reviewer blocker assignedTo-other fixed. Next S2+S4 send policy.

**S2+S4 DONE (PR #66, 2026-12-13 ~01:00 EET; CI green after flake rerun)** — policy reaction/forward/revoke, away system send, nil enforcer fail-closed. Next S3 encoded deviceId + connection misroute.

**INSTINCT 01:15 EET** — S2 CLOSED. S4 BLOCKER: away reply sent but cache row lost (user 0 read-state FK rollback, logs success). Fix next PR: save system message without user read-state, test asserts saved row. S1 observations: tab=all agent divergence (deliberate, recorded), Me card label «قيد الانتظار» check.

**S3 DONE (PR #67, 2026-12-13 ~01:30 EET; CI green)** — decode + membership + mark-read. Next S4 cache-row fix.

**S4 CACHE DONE (PR #68, 2026-12-13 ~01:40 EET; CI green)** — system cache row saved. Me-card label = lifecycle payload/current-user logic, UI pin PR later. Next S5 payload drops + S6 bare grant.

**S5+S6 DONE (PR #69, 2026-12-13 ~02:00 EET; CI green)** — payload fields, bare grant. Next S7 A-batch.

**S7 DONE (PR #70, 2026-12-13 ~02:25 EET; CI green)** — 409s, grant ownership, probe envelope. Next S8 missing routes + S9 batch.

**S8+S9 DONE (PR #71, 2026-12-13 ~02:55 EET; CI green)** — misc routes, unknown 404, presence/avatar/dedup. Deferred design: restore orphan, gateway adopt (owner intent). Next: scenario retest round 2.

**OVERNIGHT SUMMARY (2026-12-13 ~03:00 EET)**
- Upstream v10 merged PR #64. Scenario round1 564/602 → fixes S1-S9 PRs #65-#71 → round2 593/602.
- Remaining FAILs: orphan restore + gateway adopt (deferred, owner intent), B stub limits (edit/newsletters/calls endpoints in stub), forward-into-pending policy confirmation, C stale expectation.
- Untested: real pairing/QR/send-receive real number (ordered out), embedded whatsmeow live, disk-quota inbound synthetic trigger, UI journeys beyond screenshots, 6h backup prune, rate-limit reset timing.
- Release gate: Instinct final no-blocker + owner production-ready confirmation. No release/deploy done.

**OWNER DECISIONS (2026-12-13 ~06:50 EET, interactive card, all four answered)**
- Release v0.0.2 NOW («اطلع v0.0.2 دلوقتي») = production-ready confirmation; sequence: implement orphan+adopt, Instinct evaluation, then cut v0.0.2 including them (fallback v0.0.3 if blocked). Never re-tag v0.0.1. Verify LICENSE-GOWA-LITE in release archive (both configs).
- Implement BOTH: restore-orphan slot recovery + adopt pre-existing device on external gateway («نفّذ الاتنين»), one PR each.
- Forward into still-pending (unassigned) chat ALLOWED («مسموح») — verify in code, pin with regression test, record decision.
- Real-number test approved with test number — owner provides number; do not link any real number meanwhile.

**RESTORE-ORPHAN DONE (PR #72, 2026-12-13 ~07:05 EET; merge 58e7e7e; CI green all jobs; reviewer GO)**
- Orphan mapping (no embedded slot, no connection_devices cache row) now visible in GET /api/devices (disconnected/cached, Embedded) and deletable via DELETE /devices/:id dropping only the mapping → quota+id freed, recreate/re-pair same id. Known-remote (cache row) never orphan-cleaned. Cross-tenant list-invisible + delete/status 404.
- Instinct test owed: restore Lite DB without whatsapp.db → slot visible disconnected, devices_used counts it, DELETE frees quota, recreate same id 201; cross-tenant cannot see/delete; known-remote mapping not deletable as orphan.
- Next: gateway-adopt PR, then forward-into-pending pin, then Instinct evaluations, then v0.0.2 release prep.

**RELEASE v0.0.2 PUBLISHED (2026-12-13 ~07:23 EET; owner order 07:10 «اصدر ٠.٠.٢ علي جيت هاب» — do not wait for adopt/forward)**
- Release prep PR #73 merged (9a76000, CI green), AppVersion=v0.0.2, tag v0.0.2 on main. LICENSE-GOWA-LITE verified in both archive configs AND inside downloaded linux_amd64 zip.
- Published 2026-12-13T05:23:20Z: https://github.com/compnew2006/gowa-unified/releases/tag/v0.0.2 — 8 zips (darwin amd64/arm64, windows amd64/386, linux amd64/arm64/armv7/386) + checksums.txt + checksums-macos.txt.
- Verified: linux_amd64 checksum OK; smoke boot of downloaded artifact (APP_HOST=127.0.0.1): / 200, /health 200 OK. Default bind refuses unauthenticated non-loopback (by design).
- Includes: upstream v10, S1–S9 fixes, orphan PR #72. NOT included: gateway-adopt (PR #74 open, awaiting review/merge+Instinct) and forward-into-pending pin — ship in next release.
- Instinct test owed: download v0.0.2, verify version/assets/checksums, boot, orphan recovery on release build.

**GATEWAY-ADOPT DONE (PR #74, merge 220ddd4, 2026-12-13 ~08:05 EET; CI green all jobs; independent reviewer GO, no blockers/majors)**
- Backend-only (D30, src/internal/lite/* only): GET /api/devices/unadopted discovery + POST /api/devices/adopt, both accounts:write; device must exist on own connection's live gateway list (else 404); cross-tenant connection 404; mapped-to-other hidden from discovery + generic 409 DEVICE_ID_TAKEN; max_devices quota enforced, re-adopt idempotent 200 no double-count; English-only alias rule; embedded unadoptable. No UI yet (follow-up in Gowa-Lite source).
- Reviewer residuals recorded: (1) JID-absent variant blind spot — device mapped under JID, later listed with JID="" (logout?) could surface in discovery and be claimed under slot id; same variant set as I1 filter, unverified gateway behavior, follow-up hardening candidate (consult connection_devices cache by gateway id). (2) quota check-then-map race parity with CreateDevice. (3) alias-preservation ListDevicesByTenant error swallowed on re-adopt. (4) error-order divergence taken-before-quota (both 409). (5) test gaps: accounts:read-only 403, disabled connection, gateway-down discovery.
- Instinct test owed (exact): 1) fake gateway with pre-existing device not created via Lite → add connection → GET /api/devices/unadopted shows it → adopt → appears in Accounts + assignable; inbox scoping resolves. 2) Re-adopt → 200, one account, quota unchanged. 3) Second tenant own connection same gateway → discovery hides adopted device, adopt → 409 DEVICE_ID_TAKEN, adopt via first tenant's connection id → 404. 4) max_devices full → adopt 409, still unadopted. 5) Made-up device id → 404; Arabic display_name → 400; JID gateway id adopts fine.
- Next: forward-into-pending pin PR, Docker workflow record, landing/signup/trial feature (spec docs/superpowers/specs/2026-12-13-landing-signup-trial-design.md).

**DOCKER WORKFLOW DEFECT — investigated 2026-12-13, OWNER DECISION needed**
- Run 49070960142 (tag v0.0.2, Build Docker Image) failed at "Load Docker Hub credentials from 1Password": OP_SERVICE_ACCOUNT_TOKEN empty. build-docker-image.yaml is upstream GOWA's workflow: expects production-environment secret OP_SERVICE_ACCOUNT_TOKEN + Docker Hub creds in upstream's 1Password vault (op://GOWA-OSS/RegistryGithub/*). Neither configured in this repo; image names still upstream's go-whatsapp-web-multidevice. ZIP release unaffected.
- Options for owner: (a) provide own Docker Hub account + 1Password service-account token as production env secret (workflow edit to own vault/image name = GOWA-owned file, needs D30 exception); (b) GHCR-only publishing under compnew2006 (workflow edit, D30 exception); (c) disable Docker workflow (settings, no code) and ship ZIPs only. No credentials invented; nothing edited.

**LANDING + SIGNUP + TRIAL + PRICING — owner order 2026-12-13 07:53 EET, queued**
- Spec: docs/superpowers/specs/2026-12-13-landing-signup-trial-design.md (GitHub-first research recorded; AR+EN, dark+light, HTML/CSS-drawn inbox mockup, NO images; trial terms owner-configurable, new trials only; plans display fields AR+EN; no payment collection; email verification optional default off).
- PR sequence: 1 plans display fields + trial settings backend; 2 public plans/trial/signup API + rate limit; 3 admin UI; 4 landing+signup UI.

**FORWARD-INTO-PENDING PIN DONE (PR #75, 2026-12-13; CI green; test-only)**
- Owner decision 2026-12-13 «مسموح» verified in code: already allowed (default auto_claim succeeds + auto-claims target; allow_without_claim succeeds pending; tenant-configured require_claim still 409 CLAIM_REQUIRED). Pinned by TestForwardIntoPendingChatAllowed. No production change.
- Instinct test owed: forward into pending chat → succeeds, open assigned to sender (default); allow_without_claim stays pending; require_claim tenant 409.
- Next: landing PR1 (plans display fields + trial settings backend) in progress.

**LANDING PR1 DONE (PR #76, 2026-12-13; CI green after known encryption-key flake rerun; reviewer NO-GO M1 fixed in-branch)**
- Migration 016: plan display fields (name/features AR+EN, price minor units, currency, period, visible_on_landing, sort_order, is_trial) + platform_trial_settings single-row (defaults enabled=false, 14d, 1 device, 3 users, storage/disk 0=unlimited).
- Trial snapshot mechanism: per-signup plan row, settings changes affect new trials only.
- M1 fix: plan PUT + trial-settings PUT pointer-merge — absent fields preserve stored values (old admin UI cannot wipe display fields; partial trial PUT cannot zero quotas to unlimited). Preservation tests added.
- Residuals for PR2/PR3: display length caps/incoherent combos, upper bounds (duration etc.), ErrTrialDisabled writeError mapping in signup, snapshot rows in admin list (filter is_trial), snapshot+tenant+admin atomicity, expiry from snapshot DurationDays.
- Instinct test owed: 8-item list in PR #76 body (fresh defaults, upgrade from schema15, display CRUD+normalization, validation 400s, trial PUT, tenant 403/anon 401, tenancy own-plan only, regression) + old-UI PUT preserves display fields + partial trial PUT preserves quotas.
- Next: missing-JID adopt fix PR, then landing PR2 public API.

**Owner UI pushes + pin bump PR #79 DONE (2026-12-13 ~09:15 EET; CI green; merge b81a369)**
- Owner pushed accf149 (date picker re-vendor) + 1dbb45f (sign-out re-vendor) from his Mac via forced rebuild; pin stayed b20154e → Frontend CI red on main + all PRs.
- Fix PR #79: pin bumped to Lite 3226c39 (all spots: rebuild script, lite-ci ref, NOTICE, inventory, readme, embed.go) + clean re-vendor verified byte-identical to owner's dist. Frontend green again.

**Missing-JID adopt fix PR #77 DONE (2026-12-13 ~09:20 EET; CI green; merge 1e469b5) — Instinct test owed**
- Root cause [مؤكد]: device adopted while paired maps under JID; after logout gateway lists slot JID="" (registryOnly, device_instance.go Identity) → ownership check {canonical,slot,JID} missed JID mapping → other tenant could discover/adopt slot, competing mappings.
- Fix: cache-resolved JID (connection_devices gateway-id→JID) consulted in discovery/adopt ownership; owner ListDevices restores known JID before visibility filter + cache refresh preserves link (reviewer NO-GO P1: replace-all refresh erased claim — fixed + regression test owner-list-after-logout). Alias-preservation error propagated.
- Instinct test owed: (1) A adopts paired, logout (JID=""), A lists devices, B same gateway discovery hides it + adopt 409 generic no leak; (2) owner re-adopt already=true, one mapping, quota unchanged, alias kept; (3) no slot mapping created; (4) paired adopt/discovery regression.
- Queue: groups-in-inbox PR #80 (owner defect), landing PR2 #78 review, README redesign docs PR, landing PR3/PR4.

**Groups-in-inbox PR #80 DONE (2026-12-13; CI green; reviewer GO; merge a86673a) — Instinct test owed**
- Owner defect root cause [مؤكد]: ListChats merged embedded+remote with no chat-type filter; groups pending forever (lifecycle rejects @g.us), inflated tab_counts. Original Lite isExcludedFromUnifiedChats (group/newsletter/status) dropped in port; 2 tests pinned bug.
- Fix read-time filter both sources (owner DB heals, legacy assignment cannot pull back), excluded subtracted from total/tab_counts.all (fetch-window caveat), ingest caches group messages for #/groups, no assignment row.
- Instinct test owed: 9-item list in PR #80 body (no groups in chats/counts drop by group count, groups screen+unread intact, new group msg, DM flow, search, remote gateway, newsletter/status, cross-tenant, pagination total).

**Landing PR2 public API PR #78 DONE (2026-12-13; reviewer GO; merge 9bc4f00, owner-ordered) — Instinct test owed**
- GET /api/public/plans, /api/public/trial, POST /api/public/signup (migration 017), rate-limited, atomic snapshot+tenant+admin, trial expiry. Exact Instinct list in PR #78 body.

**README redesign PR #81 DONE (2026-12-13; merge f4ccd22, owner-ordered)**
- Hero/badges/feature table/quick start/FAQ + synthetic-data inbox screenshot. Note: landing line says in-progress; PR2 now merged — update next docs touch (landing UI still pending).
- Owner merged branches cleanup: only main remains, 0 open PRs at f4ccd22.
- Next: landing PR3 admin UI (plan display + trial settings), PR4 landing+signup UI.

**README product positioning PR #82 DONE (2026-12-13; CI green; merge e928995)**
- Owner correction: independent product solving team-WhatsApp pain, no wrapper/copy framing in hero/intro/features; pain→solution→how→benefits→who→SaaS/trial→one binary→FAQ→CTA. Licence & credits small at bottom (MIT ©2022 Aldino Kemal engine, UI proprietary); NOTICE unchanged.

**Landing PR3 admin UI PR #83 OPEN (2026-12-13)**
- Lite 7dfd4be pushed to Gowa-Lite main (plan display form, snapshot hiding+toggle, trial settings section, AR/EN; tsc clean, Lite suite 1161/1161). Implementer blocked by system risk flag on own push; coordinator finished pin bump+re-vendor+gates, PR #83 open, reviewer+screenshots running.

**Landing PR3 admin UI PR #83 DONE (2026-12-13; CI green; reviewer GO + screenshots 390/1280 AR/EN dark/light)**
- Lite 7dfd4be pin; plan display form, snapshot hiding, trial settings. Instinct list in PR body.

**Product name: Wasla (وصلة) — owner decision 2026-12-13 10:04 EET**
- Repo renamed compnew2006/gowa-unified → compnew2006/wasla (redirects), description+homepage updated by parent. Historical entries keep old name. Binary/release assets: propose wasla-* next release, v0.0.2 assets unchanged. Branding applied in landing PR4 + README/UI title.

**README claims fix PR #84 DONE (2026-12-13; merge 50622ae)** — 8 Instinct claims verified in code, wording aligned.
**Groups pagination cap PR #85 DONE (2026-12-13; CI green; reviewer GO; merge 9bb283d) — Instinct retest owed criterion 9**
- Exclusion before cap both paths (walk to exhaustion), exact total/tab_counts, tie-break, 1001+ mixed regression.
**Name decision PENDING owner** (Wasla collision warning; Waslora/Raddora/Jawably alternatives) — branding name-agnostic until answer.
**Landing PR4 PR #86 OPEN** (Lite 545aabb) — reviewer+screenshots running.

**Landing PR4 PR #86 DONE (2026-12-13; CI green; merge 3a87eb3) — landing feature complete PR1–PR4, Instinct test owed**
- Branding provisional Wasla (name decision pending owner), one constant in Lite.

**README caveats fix3 PR #88 DONE (2026-12-13; CI green; merge 7aee0bb) — Instinct PR #87 caveats**
- chats:assign condition stated (claim/assign/release + auto-claim require it; closed/other-open assign needs supervisor view).
- FAQ snippet truth: chat list tenant-scoped, NOT filtered per-user by account; protection is snippet redaction only.
- Flag: neighboring per-user account-restriction claims may need Instinct follow-up pass.
- Instinct test: recheck the two rewritten passages against code.

**Claim account-grant PR #89 DONE (2026-12-13; CI green; reviewer GO after P2 fix; merge 2c716ce) — Instinct PR #88 residual, code fix REAL**
- Self-claim bypassed per-user account grant on 3 paths (ClaimChat, ReopenChat assign-to-self, send-policy auto-claim/reopen_and_claim); AssignChat already enforced. Now grant-gated via deviceGrantAllows: ClaimChat 403 FORBIDDEN; reopen/auto-claim degrade to pending (send still policy-governed). Empty allow-list unrestricted; no supervisor bypass over explicit restriction.
- README restriction claims (features, FAQ, multi-branch row) now name enforcing ops: assignment eligibility, self/auto/reopen claim, groups, analytics — explicitly not chat-list filtering.
- Tests: claim_grant_test.go (3 paths restricted/granted/unrestricted + cross-tenant 404).
- Instinct test: 8-item list in PR #89 body.

**Landing partials (Instinct PR #86) BLOCKED 2026-12-13** — all 4 verified real in code (pricing disk+duration display, trial disk display, native validation bubble, overpromising copy); implementer stopped by execution-risk flag on Gowa-Lite-landing-ui checkout; awaiting explicit owner approval to build/edit/push there.

**README Wasla name + English-only fix (2026-12-13)**
- Product name Wasla throughout readme.md (title, hero, screenshot alt, solution, multi-tenant, one-binary, architecture diagram, footer); Arabic hero paragraph deleted and setup-passcode label translated — zero Arabic codepoints in readme.md. No claim changes; technical facts kept (gowa-lite.db, Gowa-Lite source/licence, env vars, paths, /gowa). NOTICE.md title updated to Wasla (licence facts unchanged); HANDOFF.md current-name note added at top, historical entries untouched.

**README wording notes PR #91 DONE (2026-12-13; CI green; reviewer GO; merge 4ad37da) — Instinct PR #90 recheck 3 notes, all valid**
- "Setup Passcode" literal UI label; auto-claim qualified (chats:assign + per-user account restriction if any covers account) in both spots; landing/signup "ships with the next release" softened (built/merged, not in v0.0.2, no guaranteed date/contents) in all mentions incl. stale status bullet. Docs only, English-only kept.
- Instinct test: static recheck list in PR #91 body.

**Chats-list audit PR 1/8 (P0-1 lifecycle) PR #92 DONE (2026-12-13; CI green; merge 5f2c382) — Instinct test owed**
- Owner approved full chats-list audit fix list 2026-12-13. UnifiedChat now carries `lifecycle` (ChatAssignmentSummary, omitempty) populated in enrichEmbeddedChat/enrichRemoteChat from already-batched assignments — zero extra queries; no-row chats omit it (UI pending default). Assigned-open/closed rows no longer read pending.
- Tests: inbox_lifecycle_test.go (open/closed + exact JSON shape + no-row omission + cross-tenant no-leak); tabs test pins embedded+remote. Instinct 7-item list in PR #92 body.

**Chats-list audit PR 1/8 (P0-1 lifecycle) PR #92 DONE (2026-12-13; CI green; reviewer GO; merge 5f2c382) — Instinct test owed**
- UnifiedChat gains lifecycle summary from loaded assignments; no-row pending omitted. Cross-tenant test. 7-item Instinct list in PR body.
**Chats-list audit PR 2/8 (P0-2 snippet/unread fallback + total_unread) PR #94 DONE (2026-12-13; CI green; merge 0dba7ab) — Instinct test owed**
- Embedded cache-empty chats fill snippet/type/unread from read-only chatRepo (bounded, collected rows only, same snippetVisible gate, unread boundary last-read else user creation, cache wins, remote cache-only). total_unread = pre-pagination sum. PR92 P2 lifecycle normalization folded.
- Tests inbox_snippet_fallback_test.go; Instinct 9-item list in PR #94 body. Queue: P0-3 PSA exclusion, then P1/P2 audit order.

**Chats-list audit PR 3/8 (P0-3 PSA/broadcast exclusion) PR #95 DONE (2026-12-13; CI green; merge 17f5e7d) — Instinct test owed**
- isExcludedFromUnifiedChats now also 0@s.whatsapp.net, @broadcast, @bot (whatsmeow-verified system chats); list+total+tab_counts both sources, read-time heal. Residual: IsBot phone form + LegacyPSA 0@c.us not excluded (outside audit set). Instinct 7-item list in PR body. Queue: P1 identity/bidi, dates/sort, filters/search, P2 scroll/markers, discoverability/contrast.

**Chats-list audit PR 4/8 (P1-4 identity+bidi) DONE (2026-12-13; Lite PR #6 merge a8d8a69 = new pin; wasla PR #96 merge 887d8ed, CI green) — Instinct test owed**
- LID never shown as phone (phoneFromJid in row/fallback/header/forward/panel), implausible names (0/1/2, short/symbol, LID-equal) fall back to phone or localized unnamed-contact, normalized +grouped phone display, bidi isolation time+numeric names. Screenshots 390/1280 AR/EN dark/light synthetic. Instinct 6-item list in PR #96 body. Queue: P1-5 dates/sort, P1-6 filters/search, P2-7 scroll/markers, P2-8 discoverability/contrast.

**Chats-list audit PR 5/8 (P1-5 relative dates + parsed-time sort) DONE (2026-12-13; Lite PR #7 merge eab3d2a = pin; wasla PR #97 merge d4cf432, CI green) — Instinct test owed**
- formatShortTime: today time / yesterday / weekday / no-year / full; backend sorts by parsed instant (offset-safe), unparseable last, tie-break kept, cross-tenant test. Screenshots synthetic. Instinct 6-item list in PR #97. Queue: P1-6 filters/search, P2-7, P2-8.

**Chats-list audit PR 6/8 (P1-6 honest filters/search/numbers) (2026-12-13; Lite PR #8 merge 444030f = pin; wasla PR #98 merge cfd07da, CI green) — Instinct test owed**
- Showing counter via formatNumber (100 من 1,077); unread/favourites chips server-side (favourite in scan from prefs, unread post-enrichment past the collection cap, total corrected; tab_counts keep search/media scope, chips not applied); phone search in Lite scan (no GOWA SQL/D30, @lid never matched as phone, Arabic-Indic/trunk-0/00 variants); message-text search deferred. Screenshots 390/1280 AR/EN dark/light synthetic (1,077 chats). Instinct 6-item list in wasla PR body. Queue: P2-7 scroll/markers, P2-8 discoverability/contrast.

**PR #96 retest fix (criteria 2+6: @lid header/panel/forward + group sender bidi) DONE (2026-12-13; Lite PR #9 merge dc945df = pin; wasla PR #99 merge e2b78fc, CI green) — Instinct retest owed**
- chatDisplayName/senderDisplayName take the localized unnamed label; row, conversation header, contact panel, forward dialog, assign/confirm dialogs, pane label, quoted/reply sender all pass it — @lid with no plausible name reads عميل بدون اسم / Unnamed contact everywhere, never blank. Panel identifier once, in its labelled Phone/Chat ID row (duplicate unlabelled line under the name removed). Forward recent option: unnamed label + identifier once under Chat ID label; picking fills recipient with label/phone, never the raw @lid JID; submit forwards to the picked JID. Group/quoted sender bidi-isolated (<bdi>, dir=ltr phone-like) + start-aligned.
- Lite lint/build + full suite 1191/1191; pin dc945df all spots, re-vendor + rebuild --check OK. Screenshots 390/1280 AR/EN dark/light synthetic (header/panel/forward/group sender). No deploy/release/real numbers. Instinct retest: criteria 2+6 exact in wasla PR body.

**PR #97 retest fix (UI re-sort + pinned single-page) DONE (2026-12-13; Lite PR #10 merge 52b615e = pin; wasla PR #101 merge c035d67, CI green) — Instinct retest owed**
- Decision (audit §6/§8 + existing design): pinned-first is the order (WhatsApp; Lite server sortChatsDesc already did it), owned by the backend. ListChats sorts pinned first (pinned_at_ms desc), then parsed last-message instant, deterministic tie-break, before pagination; pinned exempt from per-device collection cap (global pinned-first, filters/search still before cap). Lite mergePaginatedChats concatenates pages in backend order, duplicates dropped once, no client re-sort — naive/padded gateway times keep API position after load-more, pinned leads single page.
- Tests: inbox_pinned_order_test.go (single-page + size-2 walk = full order once + cross-tenant + pinned beyond 1000 cap); Lite chat-list-order.test.ts (verbatim page, concatenation, walk, duplicate rules). go build/vet + service package pass; Lite lint/build pass, suite 1187/1190 (fail+cancelled rerun-pass isolated; ws-batching hangs locally under load, untouched imports). Pin 52b615e all 6 spots, check-lite-pin + rebuild --check OK. Screenshots 390/1280 AR/EN dark/light synthetic (pinned pair leads). No deploy/release/real numbers. Instinct retest: criteria 4+5 exact in wasla PR #101 body. Queue: P2-7 scroll/markers, P2-8 discoverability/contrast.

**PR #99 retest fix (stored full-JID name + 390 forward clip) DONE (2026-12-13; Lite PR #11 merge 0b21192 = pin; wasla PR #103 merge 9ace7df, CI green) — Instinct retest owed**
- Instinct PR #99 retest was partial (#96 criteria 2+6 not fully closed): stored name = full JID (`…@lid`) still raw in row/header/panel/forward/group sender, and the closed forward recent-chat `<select>` clipped the identifier at 390px. Fix: `plausibleDisplayName` rejects any JID-shaped stored name (any server, device-suffixed, case/space, even another JID) → normalized phone or عميل بدون اسم/Unnamed contact everywhere chat/sender display name is used; bypass surfaces (reactions, schedule recipient, group participants/join requests, status groups, incoming-alert sender) routed through the same helper. Forward recent chats are now wrapping radio rows (label + identifier once under Chat ID label, break-words/break-all, scrollable, dialog viewport-capped) — no clipping at 390 AR/EN; picking fills recipient with label/phone, submit forwards to picked JID.
- Lite lint/build pass, focused tests pass, full suite 1196/1199 (trial-settings fail + media-thumbnail cancelled pass isolated 9/9, known load flakes); pin 0b21192 all 6 spots, check-lite-pin + rebuild --check OK; go build/vet pass. Screenshots 390/1280 AR/EN dark/light synthetic (32, header/panel/forward/group; radios unclipped, no raw @lid/@s.whatsapp.net on chat surfaces; groups sidebar 1280 group-JID line pre-existing, untouched). No deploy/release/real numbers. Instinct retest: criteria 2+6 exact in wasla PR #103 body. Queue: P2-7 scroll/markers, P2-8 discoverability/contrast.

**Chats-list audit PR 7/8 (P2-7 scroll stability + row markers + Instinct #101 date note) DONE (2026-12-13; Lite PR #12 merge 9413bc2 = pin; wasla PR #105 merge a8adc73, CI green) — Instinct test owed**
- Archived decision: exclude server-side for the plain inbox (archiving keeps inbox clear; total/tab_counts match visible rows). `archived=exclude|only|include`: folder fetches archived-only with exact total/pagination, include/legacy unchanged (nav badge, forward picker), UI uses include under search/favourites/unread/list so archived matches surface with the archive marker; unknown mode errors. `archived_count` counted in the walk drives the folder badge (loaded-count fallback); effective archived honours the Lite override both directions.
- Virtualizer estimate per row from the fixed line design (name/preview/phone/marker/other-account, 44px avatar floor) instead of flat 72px; measured rows 78–79px, load-more append 100→121 moved scrollHeight +11px, scrollTop stable. Favourite heart + archived icon row markers (AR/EN), no extra height. `parseChatTimestamp` trims + truncates fractional seconds past 3 digits — padded/nanosecond row date shows beside the name (Instinct #101 note).
- Lite lint/build + full suite 1209/1209; pin 9413bc2 all 6 spots, check-lite-pin + rebuild --check OK; go build/vet + service/handler tests pass (new TestListChatsArchivedScope). Screenshots 390/1280 AR/EN dark/light synthetic (16, inbox + archived folder; API probes exclude 121/only 4/include+legacy 125). No deploy/release/real numbers. Instinct 7-item list in wasla PR #105 body. Queue: P2-8 discoverability/contrast.

**PR #103 final-retest fix (panel duplicate + reply-bar bidi) + #101 header note DONE (2026-12-13; Lite PR #13 merge 5154867 + PR #14 merge eb03d48 = pin; wasla PR #107 merge 227b035, CI green) — Instinct retest owed**
- Instinct PR #103 final retest was 4/6: (1) phone-JID normalized number twice in the contact panel (title + «رقم الهاتف» row, AR/EN light/dark); (2) NEW Arabic reply bar («الرد على») digit groups visually reversed for a phone-number group sender (number embedded bare, unlike sender/quote). Plus PR #101 display note: EN header «Live Stream…» ellipsis at 390px.
- Fix: panel identifier once — title when the title is the number, labelled row otherwise (named/@lid unchanged), panel title phone-like dir=ltr; reply sender bidi-isolated (`<bdi dir=ltr>` phone-like, replyingTo i18n now prefix-only AR/EN); compact mobile header short WS label (Live/Connecting/Offline, متصل/جاري الاتصال/غير متصل; full wording title/aria, never colour alone), split-view header buttons icon-only below sm. Screenshot check then found «Unified…» still truncating at 1280 with a 280px sidebar (min width, persisted after a 390px visit clamping it) — Lite PR #14: inbox header container-query root, title 15px + icon buttons size-8 below 340px container, px-3.
- Lite lint/build pass, full suite 1212/1213 (inbox-empty-states load flake, 13/13 isolated; RED-first tests panel/reply/compact-WS); pin eb03d48 all 6 spots, check-lite-pin + rebuild --check OK; go build/vet pass. Screenshots 390/1280 AR/EN dark/light synthetic (24, inbox/panel/reply-bar; probes: panel number count 1, zero header ellipsis, reply digit groups in order, no h-scroll). No deploy/release/real numbers. Instinct retest: exact defects + header note in wasla PR #107 body. Queue: P2-8 discoverability/contrast.

**P2-8 discoverability + contrast DONE (2026-12-13; Lite PR #15 merge 157017c + PR #16 merge ed789e7 = pin; wasla PR #109 merge 983cabf, CI green) — Instinct retest owed; chats-list audit queue (8/8) complete**
- Instinct retests recorded: #105 (P2-7) 7/7 pass, #107 (panel/reply/header) 4/4 pass.
- Row options chevron visible at fixed 24px on coarse pointers (`pointer-coarse:`), hover/focus-only on fine pointers unchanged. Contrast vs WCAG AA small text (4.5:1): only light secondary was below — `#667781`→`#5a6a73` (sidebar 4.65→5.61, selected row 4.23→5.10, muted 4.01→4.84); dark secondary (5.89/4.99/4.68) and amber pending (light 5.03/4.58, dark 10.43/8.83) already passed, unchanged; Lite test computes ratios from the CSS tokens.
- Composer placeholder clipping at 390px (PR #107 note) folded in: icon buttons size-8 below sm, placeholder 13px below sm, offline placeholder short form («الحساب غير متصل» / "Account offline"; EN was still clipping before it). Reply placeholder keeps the account name.
- Lite lint/build pass, full suites 1217/1217 + 1218/1218 (RED-first); pin ed789e7 all spots, check-lite-pin + rebuild --check OK; go build/vet pass. Screenshots 390/1280 AR/EN dark/light synthetic (16, inbox+chat; probes: coarse chevrons 24×24 opacity 1, fine 0/0, placeholder fits 390 AR 91px/EN 88px in 130px, no h-scroll). Flaky Lite outgoing/is_from_me test (62/63, unattributed) not reproduced in either run — investigate only if it reproduces. No deploy/release/real numbers. Instinct 4-item list in wasla PR #109 body.

**390px row/composer clip fix DONE (2026-12-13; Lite PR #17 merge 284d54e, pin 2da528e; wasla PR #111 merge 8a3d6f9, CI green, reviewer GO) — Instinct retest owed**
- Both Instinct defects from the PR #109 evaluation, one combined PR (same 390px surface): crowded chat row meta line wraps (`flex-wrap`, account/status labels `shrink-0`, other-account line wraps) so «Pending»/«قيد الانتظار» and account names no longer clip behind the permanent touch chevron; composer reply placeholder is the short «Write your reply...» / «اكتب ردك...» below `sm` (full text with account name in input `title`, account still in chat header; desktop + offline placeholders unchanged).
- Lite lint/build pass, full suite 1220/1220 (2 new regression tests); pin 2da528e all 6 spots, check-lite-pin + rebuild --check OK; go build/vet pass (4 handler i/o-timeout load flakes pass rerun alone; sticker ffmpeg failure pre-existing on this VM). Screenshots 390/1280 AR/EN dark/light synthetic (24, crowded row + composer short/long; probes: labels unclipped, chevron 24×24 touch / hover-only desktop, placeholder fits, no h-scroll). No deploy/release/real numbers. Instinct 7-item retest list in wasla PR #111 body.

**Landing four fixes DONE (2026-12-14; Lite PR #18 merge 977022f, pin bb2d646; wasla PR #113 merge 90ce125, CI green, reviewer GO) — Instinct retest owed**
- Four Instinct PR #86 landing partials (owner-approved 2026-12-13 23:18 EET), one combined PR, UI-only: `GET /api/public/plans` + `GET /api/public/trial` already returned `disk_quota_bytes` + `duration_days`, so no Go and no GOWA-owned files touched (snapshot rows still excluded from public plans). Pricing cards show a separate disk line (0 = Unlimited) and plan duration (line omitted when `duration_days=0`, no invented claim); trial limits (hero list + signup pill) include the disk line; signup short-password is localized custom validation (`noValidate`, AR «كلمة المرور قصيرة: لازم ٨ أحرف على الأقل.» / EN "Password is too short: at least 8 characters.", focus back to the field, no native browser bubble); landing copy softened to code truth (no guaranteed assignment or timely reply — chats wait in a pending queue, claimed or manager-assigned; auto-claim only with `chats:assign` and any per-user account restriction covering the account).
- Lite lint/build pass, landing tests 9/9 (3 new: disk+duration lines AR/EN, no-overpromise copy, localized validation), full suite 1219/1223 (load flakes in untouched areas pass rerun alone); pin bb2d646 all 6 spots, check-lite-pin + rebuild --check OK; go build/vet clean. Screenshots 390/1280 AR/EN dark/light (32, pricing/hero-trial/copy/signup; probes: disk+duration present, no overpromise text, localized alert, no h-scroll). No deploy/release/real numbers. Instinct 8-item retest list in wasla PR #113 body.

**Landing copy criterion-4 fix DONE (2026-12-14; Lite PR #19 merge 5c46853, pin 5c46853; wasla PR #115 merge 8867c95, CI green) — Instinct retest owed**
- Instinct PR #113 criterion 4 partial fix, UI-only via pin bump bb2d646 → 5c46853: neutral step title «استلم وعيّن الشاتات» / "Claim and assign chats" (old «عيّن كل شات» gone) + conditional away-reply copy AR/EN. Pin 5c46853 all 6 spots, check-lite-pin + rebuild --check OK; go build/vet clean; smoke boot (temp dir/port) `/` + `/health` 200, served landing asset carries new AR/EN strings, old absent. Screenshots 390/1280 AR/EN dark/light (8 PNGs, `~/workspace/wasla-landing-copy-screenshots/`, from Lite PR #19). No deploy/release/real numbers/pairing. Instinct 5-item criterion-4 retest list in wasla PR #115 body.

**Accounts privacy route fix DONE (2026-12-14; Lite PR #20 merge 17bab3c, pin 17bab3c; wasla PR #117 merge 222c949, CI green) — Instinct retest owed**
- Root cause: `GET /api/devices/:deviceId/user/privacy` never implemented in Go — fell through to the admin group (`RequireSuperAdmin`) and the privacy card rendered the raw `404 {"message":"not found"}`. Fix is Lite-owned only: `MiscService.AccountPrivacy` + route in the existing misc handler (MiscService already receives `svc.User` from rest.go, so zero GOWA-owned file changes; the user-usecase interface widened `LiteNewsletterLister` → `LiteUserUsecase` adding `MyPrivacySetting`). Gate `accounts:read`; `ResolveDevice` tenancy (cross-tenant 404 NOT_FOUND both embedded and remote, never 403); super-admin 403 at the RequirePermission gate (R20, like every tenant route — not a special-case 404); missing permission 403; unknown `/api/*` still 404. Embedded → `MyPrivacySetting(embeddedCtx(SlotID))`, remote → `FetchForDevice(GET /user/my/privacy, GatewayID)` with `X-Device-Id`; unwired → 501 NOT_AVAILABLE.
- UI: Lite PR #20 (merged first) — privacy card error is the localized `privacyLoadError` copy AR/EN + refresh retry (daily-reset pattern), never the raw server message. Pin 5c46853 → 17bab3c all spots, check-lite-pin + rebuild `--check` OK; `tsc --noEmit` OK in Lite.
- Gates: go build/vet clean; service+handler tests (embedded omitted/explicit `connection_id=""` 200, remote fake gateway, cross-tenant, permission, super-admin); local handler package hit a sandbox i/o-timeout flake under load (passes standalone) — CI green is the arbiter (Go/Race/Frontend/govulncheck). Smoke boot (temp dir/port, synthetic tenant + unlinked embedded slot, no real number/pairing): `/` + `/health` 200, privacy route answers an honest Arabic 500 for the unlinked slot (not raw 404), unknown route 404 NOT_FOUND. Screenshots 390/1280 AR/EN dark/light (8 PNGs, `~/workspace/wasla-privacy-screenshots/`, honest unlinked error state). No deploy/release. Instinct 6-item retest list in wasla PR #117 body. Daily-reset route remains a separate later PR.

**Accounts daily-reset routes fix DONE (2026-12-14; wasla PR #119 merge 6b2be1d, CI green) — Instinct retest owed**
- Root cause [مؤكد]: `GET/PUT /api/devices/:id/daily-reset` + `POST …/run` never implemented in Go (UI Lite `accounts.ts` + `account-daily-reset-panel.tsx`); `device_daily_reset_settings` schema-only since PR13 (migration 011 deferred note). Unmatched route → 404, panel showed its localized load error.
- Fix Lite-owned only (zero GOWA-owned files, rest.go untouched — PR #117 pattern): `store/dailyreset.go` (settings + transactional reset mirroring Lite `daily-reset-repo.ts`/`daily-reset-time.ts`: defaults `enabled:false, reset_hour:2, timezone:""`, schedule-change `last_run_date` adjustment, open assigned 1:1 → pending excluding groups/newsletters/`status@broadcast`, `released` lifecycle events, `last_run_*`, scheduled guard re-checked in tx); `service/dailyreset.go` on `LifecycleService` (device-pair resolve embedded `""` + remote, cross-tenant 404 NOT_FOUND, Arabic validation 400s with Lite's exact messages, tenant-scoped `CHAT_DAILY_RESET` broadcast); `handler/dailyreset.go` registered from `RegisterLifecycleRoutes` (GET `accounts:read`, PUT/run `accounts:write`, super-admin 403 R20, missing permission 403); `jobs/dailyreset.go` scheduler (Lite `chat-daily-reset.ts`: 5s startup catch-up + 60s poll, enabled-only, local hour reached, once-per-local-day `last_run_date` guard, timezone respected) started/stopped with the existing lite-owned `StartRatingRetry` lifecycle.
- Gates: go build/vet clean, full `go test ./internal/lite/...` green locally, CI green (Go/Race/Frontend/govulncheck/check). Tests: handler GET defaults→PUT→GET round-trip embedded+remote, Arabic validation 400s, run-now scope/events/second-run-0, cross-tenant 404, super-admin/permission 403; store schedule adjustment + guard; job fake-clock due/once/timezone/disabled. Smoke boot (synthetic tenant + embedded slot, no real numbers): API GET/PUT/run 200; Playwright 390/1280 AR/EN dark/light (9 PNGs, `~/workspace/wasla-daily-reset-screenshots/`) — panel fields render, UI save persisted. No deploy/release. Instinct 7-item retest list in wasla PR #119 body.
- **Known limit:** sibling `user/*` routes (pushname/avatar/info/check/contacts/business-profile) still unimplemented in Go — recorded here, separate follow-up, not implemented in PR #119.

**Accounts privacy device-not-ready fix DONE (2026-12-14; Lite PR #21 merge 26067a0, pin 26067a0; wasla PR #121 merge c1beeaf, CI green) — Instinct retest owed**
- Root cause [مؤكد]: Instinct #117 evaluation — uninitialized embedded device on `GET /api/devices/:deviceId/user/privacy` answered live 500 `INTERNAL_ERROR`. GOWA `MyPrivacySetting` (usecase/user.go) returns `pkgError.ErrWaCLI` when the slot has no client and panics `ErrNotConnected`/`ErrNotLoggedIn` via `utils.MustLogin` when it has a client that is not logged in; the Lite service/handler mapped neither, so `writeError` fell through to the generic 500 (confirmed in the #117 smoke log: `internal error on GET /api/devices/SmokeLine/user/privacy: WhatsApp client is not initialized`).
- Fix Lite-owned only (zero GOWA-owned files): `MiscService.AccountPrivacy` maps every GOWA `DeviceStateError` (returned via `deviceNotReadyOr`, panicked via recover in `callEmbeddedPrivacy` — inbox Avatar / lifecycle chat-state pattern, other panics re-panic) and a remote gateway 409 `DEVICE_NOT_READY` to `ErrDeviceNotReady`; `writeError` answers 409 `DEVICE_NOT_READY` + «الحساب لسه مش مربوط بواتساب» (GOWA's own code/status for this state), no raw upstream text. Cross-tenant 404, missing `accounts:read` 403, genuine failures 500 `INTERNAL_ERROR` generic — unchanged.
- UI: Lite PR #21 (merged first) — privacy card maps `DEVICE_NOT_READY` to the localized not-ready state (AR «الحساب لسه مش مربوط بواتساب، اربطه الأول عشان تظهر إعدادات الخصوصية.» / EN "This account isn't linked to WhatsApp yet. Link it first to see its privacy settings."), muted + refresh retry; other errors keep the PR #20 load-error state. Pin 17bab3c → 26067a0 all spots, rebuild `--check` OK; Lite `tsc --noEmit` + build pass (no CI on the Lite repo).
- Gates: go build + `go vet ./...` clean, full `go test ./internal/lite/...` green locally, CI green (Go/Race/Frontend/govulncheck/check). Tests: service returned `ErrWaCLI` + panicked `ErrNotConnected`/`ErrNotLoggedIn` → `ErrDeviceNotReady`, genuine error passthrough, cross-tenant 404, remote gateway 409 mapping, linked stub 200 (existing); handler both shapes → 409 + Arabic message, genuine → 500 generic. Live synthetic smoke (unlinked slot, no real numbers): privacy route → 409 `DEVICE_NOT_READY` (also `?connection_id=`). Screenshots 390/1280 AR/EN dark/light (8 PNGs, `~/workspace/wasla-privacy-notready-screenshots/`, not-ready card state). No deploy/release. Instinct 7-item retest list in wasla PR #121 body.

**Daily-reset + privacy device-grant fix DONE (2026-12-14; wasla PR #123 merge eebf79d, CI green) — Instinct retest owed**
- Defect [مؤكد, reviewer P2 on PR #119]: daily-reset `GET/PUT /api/devices/:deviceId/daily-reset` + `POST …/run` checked permission + tenancy only. Lite oracle (`server/routes/account.ts` + `server/middleware/auth.ts assertDeviceAccess`): all three routes assert the caller's device allow-list — a restricted user holding `accounts:read`/`accounts:write` could read/change settings and run-now on devices outside their grant. Privacy checked in the same pass: Lite asserts on `GET /api/devices/:deviceId/user/privacy` too, Wasla (PR #117/#121) had the identical gap — fixed together.
- Fix Lite-owned only (zero GOWA-owned files): new `service.ErrDeviceForbidden` + `assertDeviceGrant(actor, connID, storageID)` beside `deviceGrantAllows` (`service/lifecycle.go`) — empty allow-list unrestricted, bare grant matches any connection, scoped grant exact resolved pair (claim semantics), nil actor fails closed (HTTP always passes the session user). Actor threaded into `Get/UpdateDailyResetSettings` (run already carried it) and `MiscService.AccountPrivacy`; asserted in `resolveDailyResetDevice` and `AccountPrivacy` on the resolved (connection, storage) pair. `writeError` maps to 403 `DEVICE_FORBIDDEN` + Lite's exact «غير مصرح لك بالوصول إلى حساب واتساب هذا».
- Order: tenancy before grant — cross-tenant → 404 `NOT_FOUND` (existing claim pattern, D16/R-T4), in-tenant outside grant → 403 `DEVICE_FORBIDDEN`. Lite asserts the grant before resolving ownership; Wasla's order is documented in code (`assertDeviceGrant`) so a restricted user cannot probe another tenant's device existence via the 403/404 split.
- Gates: `go build ./...` + `go vet ./internal/lite/...` clean; targeted handler tests green; full local `go test ./internal/lite/...` — service/store/jobs/ui/ws green, handler had 2 unrelated i/o-timeout flakes under parallel load (`TestAdminRoutesRequireSuperAdmin`, `TestCannedRoutesCRUD`, both pass isolated); CI green (Go/Race/Frontend/govulncheck/check). Tests: `TestDailyResetDeviceGrant` (restricted → 403 all three + exact Arabic, nothing saved, seeded open chat not reset; granted → 200s, run resets 1; empty allow-list → 200s; cross-tenant restricted → 404s), `TestAccountPrivacyDeviceGrant` (same matrix), writeError mapping case. No screenshots (API-only, message is Lite's existing string). No deploy/release. Instinct 8-item retest list in wasla PR #123 body.

**Sidebar improvement + workspace tab-bar overflow fix DONE (2026-12-14; Lite PR #22 merge 4b00fa8 + PR #23 merge 647ae30, pin 647ae30; wasla PR #125 merge a51fb76, CI green) — Instinct retest owed**
- Owner order 2026-12-14 01:27 EET (شريط الجنب: better organization, easy access, responsive any screen) + Instinct #117 follow-up (workspace tab-bar horizontal overflow at 390 AND 1280) folded into the same PR — same navigation surface. Impeccable Operate/layout/adapt/polish, refinement only: incumbent identity/dark look, AR RTL + EN LTR, dark/light, badges, permission hiding preserved; nothing removed. UI in Gowa-Lite source only, pin bump after.
- Before findings [مؤكد, measured on the real binary, synthetic tenant]: flat ungrouped nav (accounts below profile/misc, settings alone at bottom, no desktop brand); expanded 240px rail at 768px (31% of window); expanded bottom utilities bare icons hugging the start edge, 40px targets; collapsed tooltip clipped by the `overflow-y-auto` nav column (never visible); avatar menu `end-full` off-screen both directions (AR x=1276..1516, EN x=-235..5 @1280); drawer fixed 256px, ungrouped, theme/language unreachable while open, no focus management/dialog semantics; workspace tab strip 727px AR / 838px EN vs 390/528/650 available — tabs off-screen at 390/768/1280, no tab semantics/focus ring (lookup-mode strip same defect).
- Fix: task groups العمل اليومي / الحسابات والأدوات (accounts → profile → misc) / الإدارة with labels (expanded+drawer) and dividers (icon rail), empty groups render no label; brand header + collapse toggle; labelled rail only lg+, icon rail below (stored preference untouched), drawer below md `min(20rem,85vw)` role=dialog aria-modal, focus to close, Tab trap, Escape returns focus, theme/language inside; utilities aligned (settings row, notifications/language/theme toolbar, named account row, sign-out), 44px targets; tooltip `position:fixed` anchored on hover/focus; avatar menu toward workspace; tabs wrap+grow (never scroll), tablist/tab + aria-selected + roving tabindex + RTL-aware arrows/Home/End + focus ring. PR #23: brand mark only when no toggle beside it (62px clip caught in after-shots).
- Gates: Lite lint/build clean, impeccable detector no findings, full suite 1,483 checks passed (landing-pr3 fail + ws-batching stall under parallel load, both pass alone; new `tests/sidebar-responsive.test.ts` 4/4). Pin 26067a0 → 647ae30 all spots, check-lite-pin + rebuild `--check` OK, go build/vet clean, CI green (Go/Race/Frontend/govulncheck/check). Before/after screenshots 390/768/1280 AR/EN dark/light + collapsed/avatar/agent (`~/workspace/wasla-sidebar-screenshots/`, results JSON + harness): after = zero tab overflow/off-screen/active-visible incl. last tab, rail 62px @768, drawer 320px @390, avatar menu in viewport, agent nav unchanged. No deploy/release. Instinct 6-item retest list in wasla PR #125 body.

**Sidebar P3 residuals DONE (2026-12-14; Lite PR #24 merge 8237214, pin 21bffb8; wasla PR #127 merge 84670e5, CI green) — Instinct retest owed**
- Four P3 residuals from the sidebar improvement (#125), each verified in code at Lite 647ae30 before fixing [مؤكد]; all small, all fixed, refinement only (identity/dark look, AR RTL + EN LTR, badges, permission hiding preserved, nothing removed; UI in Gowa-Lite source only). Independent reviewer GO, no P1/P2; wasla `check` first run hit the known ws-batching timing flake (TestWsBroadcastSingleAndBatch, no Go code in PR), rerun green.
- (1) Rail grouping: empty-group/leading-divider/order asymmetry verified not-a-bug (groups filtered, divider only between groups, single groupNav order work → accounts → admin); real defects were no group semantics in any mode and divider spacing 8px above / 12px below — group containers in rail + drawer now role=group + aria-label, divider mt-2 mb-1 centred. (2) Workspace tabs: tablist/tab/aria-selected/roving tabindex existed but no panel association — tabs carry ids + aria-controls, rendered body is role=tabpanel labelled by the selected tab (shared panel id, only active panel mounts; no hash routing). Lookup-mode tablist has the same gap, left for a separate pass. (3) Drawer trap edges: wrap both ends already worked; escaped focus (focused node unmounting on theme/language change) now recaptured, body scroll locked/restored, growing past md closes the drawer and lands focus on <main> instead of a hidden modal trapping Tab, unmounted-trigger fallback to <main>, trap selector covers inputs/selects/textareas/tabindex. (4) Collapsed-rail tooltip re-anchors on nav scroll/resize (was fixed at hover-time anchor), hides when anchor leaves viewport/unmounts, clears on leave/blur.
- Gates: RED-first tests in tests/sidebar-responsive.test.ts (6 cases failed before, 9/9 after; reviewer reran sidebar+navigation-settings 17/17); Lite lint/build clean, full suite 1226/1232 with only known load flakes failing (media-thumbnail/ws-relay/phase5, each rerun isolated green) plus one self-introduced tooltip-class regression caught by navigation-settings.test.ts and fixed pre-push. Pin 647ae30 → 21bffb8 all spots, check-lite-pin + rebuild --check OK, go build/vet clean. Screenshots 390/768/1280 AR/EN dark/light + drawer-resize/tooltip-scroll/agent probes (`~/workspace/wasla-sidebar-p3-screenshots/`, synthetic only): drawer closes on md crossing with focus on MAIN, tooltip centre delta 0 after nav scroll, tabpanel linkage true everywhere, zero horizontal scroll. No deploy/release. Instinct 6-item retest list in wasla PR #127 body.
- Reviewer P3 notes (not merge-blocking): tooltip hover/focus overlap edge (mouseleave hides while focused), group aria-label duplicates visible label in expanded/drawer (aria-labelledby would be cleaner), a few trap/tooltip paths probe-verified without unit tests.

**Accounts user/* routes DONE (2026-12-14; Lite PR #25 merge 60f809a, pin b98662b; wasla PR #129 merge 29ea01a, CI green) — Instinct retest owed**
- The known limit from PR #119 closed: contacts, pushname, avatar upload/lookup, info, check, business-profile implemented in Go under `src/internal/lite/*` only (D30 clean, zero GOWA-owned files, zero `cmd/rest.go` changes — widened `LiteUserUsecase`, `svc.User` satisfies it), mirroring Lite `server/routes/account.ts` exactly: validation order + exact Arabic copy (via PolicyError verbatim rendering), accounts:read/write per route, tenancy ResolveDevice (cross-tenant 404 NOT_FOUND) before assertDeviceGrant (403 DEVICE_FORBIDDEN), super-admin 403 at the gate (R20), connection_id query/body as the UI sends it (info/check/business-profile send none, resolved server-side), embedded usecase + remote FetchForDevice with X-Device-Id (avatar multipart field `avatar`), device-not-ready generalized (returned + panicked DeviceStateError + remote 409 → 409 DEVICE_NOT_READY, privacy unbroken), unwired → 501, business-profile only-missing (`missing jid in business profile`, case-insensitive, embedded+remote) → 404 BUSINESS_PROFILE_NOT_FOUND with Lite's exact Arabic, other failures passthrough. decodeImageUpload semantics (5 mimes, basename sanitize, 5MiB) + cached-avatar clear scoped tenant+connection+device after success; normalizeSearchQuery incl. Arabic-Indic digits.
- UI: Lite PR #25 — profile/lookup/contacts errors localized AR/EN (8 new i18n keys, were raw Arabic server text); pin 21bffb8 → b98662b all spots (sidebar P3 + localization together), check-lite-pin + rebuild --check OK. **Push Name input starts empty by design** — Lite has no GET pushname route and the UI never reads the current name; showing it needs a new Lite feature first (not invented here). Info response shape ({data:[...]} vs UI flat fields) is pre-existing Lite pass-through, mirrored exactly.
- Gates: go build/vet clean; handler+service matrix (success/validation exact copy/permissions/cross-tenant 404 all 7/super-admin/grant in+out/embedded+remote fake gateway X-Device-Id+multipart/not-ready 3 shapes/business mapping ±/cache scope); local handler i/o-timeout flakes rerun isolated pass, CI green (Go/Race/Frontend/govulncheck/check). Lite lint/build clean, suite 1,224/0. Synthetic smoke (unlinked slot): honest 409s, exact 400s, unknown /api/* 404. Screenshots 390/1280 AR/EN dark/light (`~/workspace/wasla-user-routes-screenshots/`), localized not-ready toast both languages, zero overflow. Independent reviewer GO, no P1/P2 (P3 notes: base64 url-safe edge, malformed-JSON prefix, cache-clear error swallowed). No deploy/release. Instinct 8-item retest list in wasla PR #129 body.

**Validation i18n DONE (2026-12-14; Lite PR #26 merge 74517de + #27 merge 85dee61, pin b98662b -> 85dee61; wasla PR #131 merge fc47213, CI green) — Instinct retest owed**
- Instinct PR #129 evaluation criterion 5 closed. Root cause [مؤكد in code]: push-name submit disabled on empty/whitespace with silent return; lookup submit disabled on empty + runLookup silent return, and clearing the lookup target unmounted the whole panel (`hasDetail = Boolean(lookupTarget.trim())`) — the silent reset; server `accountValidation` Arabic-only, nothing read Accept-Language, Lite API client never sent it.
- Fix: UI (Lite #26+#27) AR/EN i18n keys pushNameRequired/lookupTargetRequired, both submits stay enabled, empty/whitespace shows localized inline message (pushname role=alert + aria-invalid/describedby), cleared on typing, lookup panel stays mounted while its error shows; http.ts sends Accept-Language en|ar per UI language. Server (`src/internal/lite/*` only, D30 clean): handler passes Accept-Language via service.WithAcceptLanguage — English first tag (en/en-US/EN/en;q=..) -> English, ar/absent/other -> exact existing Arabic copy byte-identical; covers pushname, avatar/info, check/business-profile empties + avatar format/size. Envelope/VALIDATION_ERROR/400/cross-tenant 404/validation order unchanged.
- Gates: go build/vet clean, go test ./internal/lite/... all packages ok incl. new EN/AR Accept-Language table in TestAccountUserRoutes (exact EN + exact AR messages); Lite lint/build clean, suite 1240/1240 on #27 (new tests/account-validation-i18n.test.ts 5 tests), pin bumped all spots, rebuild --check + check-lite-pin OK, CI green (Go/Race/Frontend/govulncheck/check). Synthetic smoke: / + /health 200, curl empty pushname/check/info Accept-Language en -> English 400, ar/absent -> Arabic 400. Screenshots 390 AR/EN pushname+lookup messages (`~/workspace/wasla-validation-i18n-screenshots/`), zero overflow. Independent reviewer GO, no blockers/majors (low follow-ups: lookup error box role=alert/aria, en;q=0 first-tag semantics, stale-language lookup string — pre-existing pattern). No deploy/release/real numbers. Instinct 7-item retest list in wasla PR #131 body.

**F-3 gateway SSRF guard DONE (2026-12-14; wasla PR #133 merge 108b7c7, CI green) — Instinct retest owed**
- Expert-review F-3 closed: a tenant admin (trial included) could point a gateway at host loopback (built-in exception), at a hostname resolving to private space (textual check only), or through a redirect into internal space (no `CheckRedirect`/dial guard). Fix in `src/internal/lite/*` only (D30 clean, zero GOWA-owned files) + readme env-table rows.
- Operator allowlist, default deny: loopback built-in exception gone. Private/loopback targets (127.0.0.0/8, ::1, localhost/*.localhost, RFC1918, CGNAT, ULA) rejected unless the operator allowlisted the literal IP in `GOWA_URL_ALLOWLIST` (normalized, hostname entries admit nothing) or opted out with `BLOCK_PRIVATE_GOWA_URL=false`. Metadata/link-local/unspecified/multicast stay blocked even when allowlisted or opted out.
- Dial guard on both gateway HTTP clients (JSON + binary-asset): resolve, reject if any answer is blocked (mixed public+private = rebinding), dial a validated IP directly (TLS ServerName/Host from URL); proxy disabled, keep-alives disabled (pooled connection would outlive allowlist removal / DNS turning private). JSON client re-validates every redirect target (cap 10); binary client still refuses redirects. Public external gateways and operator-allowlisted same-host gateway preserved; cross-tenant 404s unchanged.
- Reviewer static GO-WITH-FIXES, no P1; P2 docs fixes applied pre-merge (commit 71ca8e2): readme states the allowlist is per-IP, not per-port or per-tenant — admitting `127.0.0.1` lets any tenant reach any loopback port, directly or via redirect — and the migration note: existing stored private/loopback gateways fail validation after upgrading until the operator sets `GOWA_URL_ALLOWLIST=<IP>` or `BLOCK_PRIVATE_GOWA_URL=false`. Public gateway URLs unaffected.
- Gates: CI green (Go/Race/Frontend/govulncheck/check; CodeRabbit skipping). New `service/gateway_ssrf_test.go` (IP policy table, hostname→private/loopback + mixed-answer dial rejection, allowlisted loopback end-to-end, allowlist-removal revocation at dial time, redirect→internal never fetched, same-origin redirect control). No deploy/release/real numbers. Instinct 7-item retest list in wasla PR #133 body.

**Owner decisions 2026-12-14 (expert-review follow-ups)**
- Open-core MIT backend is intentional (not a defect to close); the hosted multi-tenant offering is the product direction.
- F-6: full filtering. F-9: full stop. F-8: soft limits. F-7: deferred.
- Deleted-messages feature queued.

**Session-cookie Secure flag DONE (2026-12-14; wasla PR #135 merge c5eb3a2, CI green) — Instinct retest owed**
- Defect [مؤكد in pinned Fiber v3.7.0 source]: `SetSessionCookie` (`src/internal/lite/service/auth.go`) tested `c.Protocol() == "https"`; Fiber v3 `Protocol()` returns the HTTP version (`HTTP/1.1`/`HTTP/2`, req.go `DefaultReq.Protocol`), never `https` — dead branch, so `gowa_session` was always `SameSite=Lax`, never `Secure`/`SameSite=None`/`Partitioned`, even over direct TLS or a TLS-terminating proxy.
- Fix `src/internal/lite/*` only (D30 clean, 3 files): scheme test is `c.Scheme()` — `https` on a direct TLS connection (`IsTLS()`); behind a proxy the forwarded-proto headers count only when `IsProxyTrusted()` (production `restFiberConfig`: `TrustProxy: true` + `TrustProxyConfig.Proxies = APP_TRUSTED_PROXIES`; empty default trusts nobody — `DefaultTrustProxyConfig` has Loopback/Private/LinkLocal all false — so an untrusted client cannot spoof https). No config change needed. `ClearSessionCookie` exported, mirrors the same split, and the logout handler uses it instead of its inline Lax cookie (expired-session 401 already shared the helper): only a `Secure; SameSite=None; Partitioned; Max-Age=0` clear deletes the partitioned https cookie; the old plain Lax clear would have left it holding a revoked token until its 7-day expiry.
- Tests: new `service/session_cookie_secure_test.go` `TestSetSessionCookieSecureFlag` (app config mirrors `restFiberConfig`, trusted `192.0.2.0/24`): direct https via real TLS listener + throwaway self-signed cert → Secure/None/Partitioned/HttpOnly; plain http → Lax, no Secure; trusted proxy `X-Forwarded-Proto: https` → Secure variant, `http` → Lax; untrusted peer spoofing the header → ignored; clear over trusted-proxy https mirrors with `Max-Age=0`, clear over http (incl. spoofed header) stays Lax. Reviewer reran the test + `go build ./...` + `go vet ./internal/lite/...` + full `go test ./internal/lite/...` locally, all green.
- Gates: CI green (Go/Race/Frontend/govulncheck/check; CodeRabbit skipping) — first Go run hit the known `TestWsBroadcastSingleAndBatch` ws-batching timing flake (ws untouched by this PR), rerun green. Independent reviewer GO, no P1/P2. P3 notes (not merge-blocking): the moved comment "Fiber's Cookie has no Partitioned field in v3.7" is stale — v3.7.0's `Cookie` struct does have `Partitioned`; the raw `Set-Cookie` header is still correct and guarantees `Max-Age=0` on the https clear, which struct `MaxAge: 0` would not emit. The http clear keeps pre-existing `MaxAge: 0` via `c.Cookie`, which fasthttp renders without a max-age attribute (empty-value session cookie; token value is wiped, so no credential remains — `MaxAge: -1` would delete it outright if ever revisited). No deploy/release/real numbers. Instinct 7-item retest list in wasla PR #135 body.

**Bootstrap passcode race P0 DONE (2026-12-14; Lite PR #28 merge fdbfdd4, pin 096046b; wasla PR #137 merge 718fd12, CI green) — Instinct retest owed**
- Defect [مؤكد in code, base cbf8dde]: `ADMIN_PASSCODE` empty + virgin DB -> first visitor `POST /api/auth/setup` became super-admin with no secret at all (hosted first-visitor race). Inverse: trial/tenant signup first (`CountUsers>0`) + no passcode -> setup refused `ErrAlreadyBootstrapped` forever, operator locked out. With a passcode set, trial-first already worked — now locked in by tests.
- Fix `src/internal/lite/*` + Lite UI only (D30 clean; outside it only pin-state files: lite-ci ref, NOTICE, readme pin line, rebuild script): `Setup` always requires the passcode — no `ADMIN_PASSCODE` configured -> new `ErrSetupDisabled` -> HTTP 403 `SETUP_DISABLED` ("set it and restart, then complete setup"), nothing created, on virgin DB and after tenant users alike. Availability counted by active super-admins only (`CountSuperAdmins`), tenant/trial users never lock setup; dead `store.CountUsers` removed (only callers were the two race gates). Constant-time compare kept; existing global/per-IP setup rate limit now covers every attempt (previously the no-passcode path was unlimited); correct passcode still refunds its reservation. `BootstrapSuperAdmin` empty-env error unified to `ErrSetupDisabled`. `AuthStatus` gains `setup_disabled` (no super-admin, no passcode); `setup_available`/`passcode_required` = no super-admin AND passcode set. Lite: boot gate `setup_disabled` -> explanatory Setup screen (ar/en, no form, language toggle kept), `SETUP_DISABLED` submit error localized; authenticated session still wins over the gate, so a logged-in tenant user is never bounced. Pin 85dee61 -> 096046b (rebuild script, lite-ci, NOTICE, readme, embed.go, inventory); `scripts/check-lite-pin.sh` OK.
- Tests both directions: service + HTTP — no passcode + no users -> refused `ErrSetupDisabled`/403, zero super-admins created; no passcode + tenant users -> refused; passcode + tenant users first -> wrong passcode refused, correct creates super-admin once, second refused `ErrAlreadyBootstrapped`/409; status truth table incl. `setup_disabled` (virgin/passcode/super-admin/tenant-only rows). Reviewer reran targeted setup/status tests + `go vet ./internal/lite/...` + Lite `npm run lint` (tsc) + `npm run build`, all green; fresh Lite `dist/` byte-identical to vendored `src/internal/lite/ui/dist/` (disabled-screen ar string present in bundle). One full local `go test ./internal/lite/...` run failed in service under parallel load (tail cut the failing test); service package rerun alone passed (94s) and CI on the same commit was green — treated as flake, not a defect in this PR.
- Gates: CI green on PR #137 (Go build/vet/test, Race, Frontend vendored-dist-vs-pin, govulncheck, check; CodeRabbit skipping). Lite PR #28 merged first (fdbfdd4), pin commit 096046b verified ancestor of Lite main, then PR #137 merged (718fd12). Independent reviewer GO, no P1/P2. P3 notes (not merge-blocking): (1) unauthenticated tenant users cannot reach login/landing in the UI while `setup_disabled` (no super-admin + no passcode) — fail-closed operator-misconfiguration state, same takeover pattern as pre-existing `needs_setup`; API login still works and authenticated sessions stay in. (2) readme setup/env rows still describe `ADMIN_PASSCODE` as optional/"when set" (lines ~336/401/449/534) and no boot warning when no passcode + no super-admin — flagged in PR #137 body as outside D30 (rest.go/.env.example), docs follow-up owed. No deploy/release/real numbers. Instinct 5-item retest list in wasla PR #137 body.

**Grant parity PR-A DONE (2026-12-14; wasla PR #139 merge 9ee542f, CI green) — Instinct retest owed**
- Scope (owner chose full filtering): the device grant now binds chat list + messages read + WS broadcast; send/media/groups/analytics etc. are later PRs. Semantics are the existing claim rule unchanged (`deviceGrantAllows`/`assertDeviceGrant`, lifecycle.go): empty grant = unrestricted, scoped grant = exact (connection, device), bare grant = device on any connection, nil actor fails closed, no supervisor bypass over an explicit restriction, tenancy resolves first (cross-tenant 404) before the grant check (in-tenant ungranted 403 `DEVICE_FORBIDDEN`, Lite Arabic message). Reviewer verified all three surfaces call that same predicate on the resolved (ConnectionID, StorageID) pair — no second grant rule introduced.
- Chat list (`ListChats`): scoped devices filtered by grant before the walk, so rows, `total`, `tab_counts`, search (name + phone), `archived_count`, `total_unread` and `accounts[]` are scoped by construction (all counted/built inside the per-device walk over the filtered set; reviewer traced counters/search/accounts to the walk). `muted_keys` filtered to granted (connection, device) so a pre-restriction mute cannot leak an ungranted chat JID; down-gateway `connection_errors` kept only when the caller holds a grant on that connection (scoped pair naming it, or bare pair whose device the connection cache last saw there); walk-appended errors already come from granted devices only. Nil user = no devices, no conn errors.
- Messages read (`ListMessagesForUser`): grant asserted on the resolved target after tenancy, before content redaction — ungranted in-tenant = 403 (never the redacted page), cross-tenant stays 404, nil actor 403.
- WS broadcast: `ContentFilter` signature now `(replacements, drops)` and the hub runs it for every frame, not only content frames. Layer 1 grant: ungranted-device event dropped per recipient (metadata `CHAT_UPDATED`/`MESSAGE_REVOKED`/`DEVICE_*`/`SCHEDULE_UPDATED` included, never merely redacted); device-less frame drops for restricted recipients (fail closed). Layer 2 L-31 redaction unchanged for survivors. Reviewer audited every broadcast site (ingest, lifecycle, note, chat-updated, daily-reset, schedules, send reaction/revoke/edit, away-reply): all carry top-level (ConnectionID, DeviceID) in storage identity, so granted recipients are not dropped by missing identity. `WsUser.AllowedDevicePairs` resolved at connect via `NewWsUserResolver`; L-11 session revalidation bounds staleness (device-access change deletes sessions). Hub with no filter wired drops every frame for grant-restricted recipients and redacts content for everyone (fail closed). Presence (`CHAT_VIEWING`) denies ungranted devices after tenancy resolution, before existence/content checks — restricted agent cannot join or learn viewers of an ungranted chat room.
- Tests: new `service/grant_parity_read_test.go` (list rows/total/tab-counts/accounts/muted/search-by-name+phone/archived incl. open-assignment-on-ungranted not inflating me/open, messages 403/granted/empty/nil/cross-tenant-404, bare-remote list+messages pass, scoped wrong-connection filtered+403, scoped exact passes, WS drop vs redaction incl. metadata drop, bare-on-remote, scoped-wrong drop), handler `TestInboxGrantParityHTTP` (list/search scoping, 403 + `DEVICE_FORBIDDEN` + exact Arabic, granted 200, empty-grant unrestricted, cross-tenant 404 `NOT_FOUND`), ws hub drop-not-delivered + nil-filter-drops-restricted, presence grant deny/allow. Existing L-31 filter tests updated to the new signature, assertions unchanged. Reviewer reran the targeted service/ws/handler tests locally, all green.
- Gates: CI green on PR #139 (Go build/vet/test, Race, Frontend vendored-dist, govulncheck, check; CodeRabbit skipping), mergeable/CLEAN at head 777e846, merged 9ee542f. 9 files, all `src/internal/lite/*` (D30 clean; `cmd/rest.go` compiles unchanged — filter field/constructor names kept). Independent reviewer GO, no P1/P2. P3 notes (not merge-blocking): (1) **BRIDGE_STATUS flag, recorded only:** the frame still lists devices per connection for restricted users; its provider (`liteBridgeStatusProvider`) lives in GOWA-owned `src/cmd/rest.go`, so filtering it needs its own owner decision/D30 exception — not fixed here. (2) `grantScopedConnErrs` has no direct test (down-gateway + restricted caller); logic reviewed, fail-closed direction (error dropped unless grant on that connection). (3) Nil-filter hub drops restricted recipients even for their granted devices — deliberate fail-closed, production wiring always sets the filter. No deploy/release/real numbers. Instinct 10-item retest list in wasla PR #139 body.

**Grant parity PR-B DONE (2026-12-14; wasla PR #141 merge 53be38b, CI green incl. Race) — Instinct retest owed**
- Scope: the device grant binds the send family, schedules (create/list/cancel/fire), and lifecycle close/rating, with the PR-A `assertDeviceGrant` semantics unchanged (empty unrestricted, scoped exact, bare any connection, nil fail-closed, no supervisor bypass, tenancy 404 before grant 403 `DEVICE_FORBIDDEN` + Lite Arabic). Send gate is `EnforceInboxPolicyBeforeSend` (tenancy -> grant -> group policy exemption; groups policy-exempt, not grant-exempt); forward asserts source and target; revoke/edit assert before the caller check (nil caller = 403). A restricted send is refused outright before any idempotency claim — no idempotency row created (proven: same keys dispatch fresh after granting; `claim_grant_test` expectation updated). Schedules: both route families assert after tenancy, chat-list before content redaction (403, never the redacted list), all-devices scan skips ungranted devices. Close asserts before the already-closed no-op and before rating queue/prompt; bulk close reports per-item `DEVICE_FORBIDDEN` + Arabic; rating capture/own-ratings reads unchanged.
- Schedule fire guard: GOWA's durable worker offers no lite fire-time hook (D30), so a 15s sweep started in the `ScheduleService` constructor (`cmd/rest.go` GOWA-owned, no lite start hook; constructor signatures kept) cancels any schedule whose creator's CURRENT grant no longer covers its device (also creator deactivated/deleted), drops the ownership row, broadcasts `SCHEDULE_UPDATED`. Unowned schedules (no creator row) and schedules whose device no longer resolves in its tenant are left alone. Bound: a revoked schedule due inside one sweep interval after revocation can still fire. **Merge blocker found in review and fixed (98b2f0c):** on Cancel failure the sweep deleted the ownership row whenever the confirming Get errored (any error) or returned nil — a transient backend/gateway outage silently disarmed the guard while the schedule could still be active. Now the row drops only on definitive evidence: Get succeeds with a terminal status (cancelled/completed/failed), or Get definitively reports not-found (embedded `ErrScheduledSendNotFound`, remote gateway 404 as `GatewayError` Status 404, via `scheduleDefinitivelyNotFound`); any other Get outcome keeps the row and the next sweep retries.
- Unconfirmed send outcome (verified real in code before fixing): remote transport/5xx + internal gateway timeout (parent-ctx read made `TimedOut` false), ambiguous embedded errors, stale pending claims, and expired/purged unknown rows all re-armed keys for blind auto-resend; the close-rating prompt re-queued with a fresh key per attempt; away reply broadcast a synthetic id. Fix: definitive rejection = `failed` (retryable: validation/invalid-JID/device-not-ready/upload-failure/timelock/gateway 4xx/pre-dispatch), unconfirmed = `unknown` (terminal: timeout/cancel, gateway >=500/transport, other embedded errors); stale pending becomes `unknown`; `unknown` never expires or purges. Reconciliation documented in `store.ResolveUnknownIdempotencyKey`: check chat history — went out = resolve sent with its id (key replays it), provably never arrived = resolve not-sent (key retryable). **No HTTP route/UI for reconciliation yet — deliberately not client-callable, flagged.** Rating prompt unknown -> pending, no prompt id, capture still works, never re-queued; away reply unknown -> dropped, no synthetic broadcast (`ErrSendOutcomeUnknown`). Media idempotency claim precedes the storage-quota check: replay returns the stored message id over quota (not 409); fresh over-quota send completes `failed`, key stays retryable.
- Tests: new `service/grant_parity_send_test.go` (send family acct-A vs B + no-idempotency-row + group + empty/nil/cross-tenant, bare/scoped remote, schedules all surfaces + scan, fire-guard revoke, **fire-guard transient Cancel+Get failure keeps the row and the recovered sweep cancels, definitive not-found embedded + remote 404 drops it**, close/rating + bulk, ambiguous-unknown + reconcile, media replay-before-quota, rating/away unknown), `handler/grant_parity_send_test.go` (HTTP 403 + Arabic + code, granted/empty 200, cross-tenant 404), store stale-pending->unknown/expired-unknown/purge/resolve; `claim_grant_test` + `TestSendTextFailedMayRetry` updated to the new contract. Local: `go vet ./internal/lite/service/` clean, fire-guard/schedule tests green, `-race` on schedule tests green.
- Gates: CI green on PR #141 at head 98b2f0c (Go build/vet/test, **Race (Lite packages) pass** — the earlier head's Race failure did not recur, Frontend vendored-dist, govulncheck, check; CodeRabbit skipping), merged 53be38b. 13 files, all `src/internal/lite/*` (D30 clean, `cmd/rest.go` compiles unchanged). Known limits flagged, not fixed: fire guard is a 15s sweep not a fire-time hook (unowned/unresolvable-device schedules not cancelled); `ResolveUnknownIdempotencyKey` has no operator UI/route; forward into an ungranted account may auto-claim the granted source chat before the target refusal (assignment side effect only, no leak). No deploy/release/real numbers. Instinct 12-item retest list in wasla PR #141 body.

**Grant parity PR-C DONE (2026-12-14; wasla PR #143 merge ef8cb35, CI green incl. Race) — Instinct retest owed**
- Scope: the device grant binds the remaining surfaces after PR-A read + PR-B send — device manage, newsletters, statuses/calls, notes/media/lists/business-hours — with the PR-A semantics unchanged (empty unrestricted, scoped exact (connection, device), bare any connection, nil fail-closed, no supervisor bypass, tenancy 404 before grant 403 `DEVICE_FORBIDDEN` + Lite Arabic). Every handler passes the real `SessionUserFromLocals` actor; no internal caller passes an unrestricted stand-in (reviewer grepped all call sites; the schedules all-devices scan keeps the private unfiltered `listDevices` and asserts per device, PR-B).
- Device manage: `ListDevices`/`ListUnifiedAccounts`/`ListAssignableAccounts`/`ListUnadoptedDevices` filter rows to the grant (any id form: canonical/gateway/JID for devices, canonical/JID for accounts — fail-closed direction) and scope down-gateway `connection_errors` to connections the caller holds a grant on (shared `grantScopedConnectionErrors`, PR-A logic lifted out of inbox). `Status`/`SetAlias`/`LoginQR`/`QRImage`/`LoginCode`/`Logout`/`Reconnect`/`DeleteDevice` (incl. orphan-mapping delete) assert via `assertDeviceGrantAny` on the resolved target after tenancy, over canonical + slot/gateway id + JID (matching `TenantOwnsDeviceGrant`). `CreateDevice`/`AdoptDevice`: a stored grant can never name a not-yet-existing/unadopted device (S7), so a restricted caller is refused `DEVICE_FORBIDDEN` instead of minting access outside the grant; adopt keeps cross-tenant-connection 404 and other-tenant-device 409 `DEVICE_ID_TAKEN` order, then asserts.
- Newsletters list+directory and call reject+logs assert via the account-route resolver (tenancy 404 -> grant 403, now `assertDeviceGrantAny` incl. gateway id) before any gateway call; a refused reject never reaches the gateway. Statuses: items/accounts already filtered; nil actor now fails closed (was unrestricted via `userDevicePairs`), explicitly selected ungranted device is `DEVICE_FORBIDDEN` (was generic `FORBIDDEN`), `device_errors` grant-scoped, bare grant selected by scoped key matches (`pairMatchesFilter` bare fix; per-device `pairAllowed` remains the exact check, also benefits groups selection).
- Notes list/history/create/update/delete assert after tenancy, before redaction/tombstone/note lookup — 403, never the redacted page, no note-id probing, nothing written. Media download/file/thumbnail assert after tenancy, before message lookup and before the thumbnail cache; the proxy URL re-asserts per fetch. **Avatar deliberate exception, accepted fail-closed:** ungranted/nil answers the same 204 `found=false` as cross-tenant (D27 never-an-error contract), no data, no existence signal — not the 403 every other surface returns. Chat lists: set-membership asserts after tenancy; `ListChatLists` `chat_count` counts only memberships on granted pairs in SQL (bare = any connection, scoped = exact, parameterized), so a pre-restriction membership leaks not even a count; nil actor fails closed. Business-hours get/update assert in the device resolver; inbound away-reply enforcement untouched. Notes/media/lists/business-hours assert the resolved storage id only (PR-A-consistent, fail-closed); device-manage surfaces assert any id form.
- Tests: new `service/grant_parity_rest_test.go` (per surface restricted/granted/empty/nil/cross-tenant, scoped-exact vs scoped-wrong vs bare-remote, gateway-id grant form, nothing-mutated assertions) and `handler/grant_parity_rest_test.go` (HTTP 403 code + Arabic per route family, list filtering, cross-tenant 404); existing call sites updated to pass an unrestricted actor. Author local: `go test ./internal/lite/... -count=1`, vet, build, `-race` on new service tests green (handler `-race` Fiber `app.Test` 1s bcrypt timeout pre-existing, L-18).
- Gates: CI green on PR #143 at head 4fd03e7 (Go build/vet/test, Race, Frontend vendored-dist, govulncheck, check; CodeRabbit skipping), merged ef8cb35. First Go run failed only `TestScheduleFireGuardCancelsAfterGrantRevoked` (PR-B test, expected 1 actual 0) — the constructor's background 15s sweep cancelled the schedule before the test's manual sweep counted it (log line present); rerun of the failed job green, treated as a pre-existing race/flake in that test, not a PR-C defect (PR-C touches schedules only by the `listDevices` rename). 26 files, all `src/internal/lite/*` (D30 clean, `cmd/rest.go` wiring unchanged). Independent reviewer GO, no P1/P2. Flags recorded, not fixed: avatar 204-vs-403 (accepted above); logged-out re-pair — no slot->JID link retained after logout, so a JID-naming grant stops matching on every surface and a restricted user cannot re-pair their own granted device until an unrestricted admin does or the grant is re-issued naming the slot (own alias<->JID retention fix if wanted); still open for a later PR: groups directory + analytics grant parity (groups items still read nil-actor as unrestricted), chat-state (archive/pin/block/clear/delete), lifecycle claim/assign/release/reopen actor grant, read/favourite/mute, assignable-agents list, `BRIDGE_STATUS` (GOWA-owned provider, D30 exception needed). No deploy/release/real numbers. Instinct 12-item retest list in wasla PR #143 body.

**F-5 fail-closed grants + atomic user create/edit DONE (2026-12-14; wasla PR #145 merge 44f8e86, CI green incl. Race)**
- Finding: (1) `store/auth.go` `SessionUserForUser` degraded a `GetUserDeviceAccess` error to empty `AllowedDeviceIDs/Pairs`, and empty grant = unrestricted — a broken grant read silently un-restricted the user on every surface loading the session user. (2) `service/users.go` create/edit was non-atomic (user row, grant replacement, session revocation as separate writes): a mid-sequence failure could leave a created user holding the empty unrestricted grant, or a password change landed while old sessions stayed live.
- Fix: grant-load error propagates from `SessionUserForUser` (single hydration point; session validation/RequireAuth 401, WS resolver, user listing, assignment-target, send-policy all refuse — reviewer verified every caller propagates, no empty-on-error path remains). Schedule fire-guard: grant-load failure = not granted → sweep cancels; device resolution also down → ownership row kept and retried. Atomic create `CreateUserWithDeviceAccess` (user+grant one tx), atomic edit `UpdateUserAtomic` (user+grant+revoke one tx); tx helpers extracted, standalone store methods keep signatures/semantics. Deliberate tightening: `insertUserTx` legacy-role resolution failure now propagates (was swallowed, `role_id` left unset). Post-commit response hydration outside the tx (read-only).
- Tests: `service/users_f5_atomic_test.go` + fire-guard test in `grant_parity_send_test.go`, fault injection via SQLite `RAISE(ABORT)` triggers per step (grant table renamed → session/list refuse + restore; create fault user-insert/grant-insert → no partial user; edit fault user-update/grant-delete/grant-insert/session-delete → full rollback, then clean edit lands + revokes; sweep cancels on broken grant table). Reviewer local: vet clean, F5+fire-guard tests green.
- Gates: first CI Go run failed only `TestScheduleFireGuardCancelsOnGrantLoadFailure` exact count (expected 1, actual 0) — background 15s sweep cancelled first, log line present; same pre-existing race that flaked PR #143. Reviewer fix 3020f24: count {0,1}, proof = cancelled status + ownership row dropped, both fire-guard tests. CI green on PR #145 at head 3020f24 (Go build/vet/test, Race, Frontend vendored-dist, govulncheck, check; CodeRabbit skipping), merged 44f8e86. 7 files, all `src/internal/lite/*` (D30 clean). Independent reviewer GO, no P1/P2. Open questions for Instinct (PR body): sweep cancel vs keep-and-retry on transient DB errors; RequireAuth mapping grant/store errors to 401+cookie-clear vs 500. No deploy/release/real numbers.

**F-4 claim CAS DONE (2026-12-14; wasla PR #147 merge efc9379, CI green incl. Race)**
- Finding: lifecycle state checks ran in memory and `store.SaveAssignmentEvent` upserted unconditionally — two agents claiming one chat both succeeded, last write silently won (reproduced pre-fix: 3 winners of 50 concurrent claims; 5 transitions/events of 20 concurrent closes).
- Fix: `store.SaveAssignmentEventCAS(expected AssignmentState, …)` — expected-absent = `INSERT … ON CONFLICT DO NOTHING`, expected-present = `UPDATE … WHERE status = ? AND assigned_user_id IS ?`; 0 rows = `ErrAssignmentConflict`, no event written (same tx); deleted-chat tombstone re-checked in the same tx (`ErrChatDeleted` → 404 `CHAT_DELETED`, no resurrection). All transitions CAS on the state just read (claim, assign/transfer, release, close, reopen, send-policy reopen/auto-claim): a lost race re-reads and re-evaluates (bounded 4 attempts), so losers answer exactly what a sequential call would (`ALREADY_CLAIMED`/`CHAT_CLOSED`/`FORBIDDEN`/`CHAT_ASSIGNED_TO_OTHER`/idempotent no-op); exhaustion → 409 `ALREADY_CLAIMED`. Exactly one close event + one close-rating queue. Daily reset: per-chat CAS on exact (open, assignee), moved chats skipped (no event, excluded from count/`ChatJIDs`). Expectation is (exists, status, assignee); ABA documented harmless, no version column. Behavior note: send-policy auto-claim/reopen on a deleted chat now fails `CHAT_DELETED` instead of resurrecting a row. Reviewer verified: no unconditional assignment writer remains (grep: CAS insert/update, daily-reset CAS update, delete purge only), all files `src/internal/lite/*` (D30 clean).
- Tests: `TestClaimChatConcurrentExactlyOneWinner` (50 goroutines → 1 winner, 49 `ErrAlreadyClaimed`, 1 event), `TestCloseChatConcurrentExactlyOneTransition` (20 → 1), store `TestSaveAssignmentEventCASConcurrentOneWinner` + `TestSaveAssignmentEventCAS` (conflicts write no event, deleted chat no resurrection). Reviewer local `-race`: store CAS + service claim/close concurrent green.
- Gates: first CI + rerun failed only `TestScheduleFireGuardKeepsRowOnTransientCancelGetFailure` exact count (expected 1, actual 0) — constructor's background 15s sweep cancelled after backend recovery before the manual sweep counted it; same flake fixed for sibling tests in 3020f24 (PR #145), missed here. Reviewer fix 22871e5: count {0,1} + status {active,cancelled}, proof = cancelled + ownership row dropped. CI green on PR #147 at head 22871e5 (Go build/vet/test, Race, Frontend vendored-dist, govulncheck, check; CodeRabbit skipping), merged efc9379. Independent reviewer GO, no P1/P2. Instinct review list (6 items) in wasla PR #147 body. No deploy/release/real numbers.

**P2 reliability batch DONE (2026-12-14; wasla PRs #170 a10370f, #171 86eb1a7, #172 fe656f9, #173 7f651d6 — all CI green incl. Race, govulncheck, Frontend, check)**
- Jobs recover (#170): no background tick recovered from a panic [مؤكد] — a timer/ticker panic killed the process and the self-rescheduling chain never re-armed. `jobs.runJobTick` (backup/daily-reset/media-dedup/disk-quota, re-arm outside recover) + `service.runBackgroundTick` (close-rating, schedule grant sweep, event ingest per event + purge, away-reply). Tests `TestRunJobTickRecoversPanic`, `TestRunBackgroundTickRecoversPanic`, `TestDiskQuotaJobSurvivesPanickingTick`.
- Send (#171): #141 remainder verified in code (claim-before-quota, unknown terminal, no auto-resend) and left untouched. Gap [مؤكد]: not-ready sends (embedded DeviceStateError returned/panicked, remote 409 DEVICE_NOT_READY) were raw/500 and a dispatch panic could strand the claim pending. `executeSend` recover+map → ErrDeviceNotReady 409 (PR #121 parity), claim `failed`/retryable; other panic → `unknown` terminal. `completeIdempotency` on all branches logs completion failures. Tests: not-ready returned/panic/remote may-retry, panic-is-unknown-not-resent.
- Backup (#172): snapshot VACUUMed under its final name [مؤكد], VerifyBackup never called, prune only after success. Now `.backup-tmp-*` temp (0600, L-10) → integrity + VerifyBackup restore-verify → fsync → atomic link publish (no overwrite/symlink follow, rename fallback); verify failure publishes nothing. Prune decoupled (runs on backup failure, never fails a good backup); temp leftovers age out. Tests: verify-failure-publishes-nothing, atomic-publish-no-temp, prune-on-failure, temp-leftover aging; perms test strengthened (final name absent before publish).
- RBAC (#173): is_default lookup already tenant-filtered (evidence: store.GetDefaultRole + TestRoleServiceDefaultRoleIsPerTenant; foreign role update/delete already 404). Gap [مؤكد]: unknown/foreign role_id on user create/update → 400 INVALID_ROLE; now both store.ErrNotFound → 404 identical, legacy enum invalid stays 400. Test TestAssignForeignRoleIsNotFoundLikeUnknown (cross-tenant).
- L-13 GOWA /devices empty JID: RESOLVED by owner decision 2026-12-14 — Lite-side only, no D30 exception, GOWA untouched; documented in readme for GOWA API consumers; verified Lite identity falls back to slot/gateway id and jid renders absent/null (docs-only PR, see ledger batch below).
- All code src/internal/lite/* only (D30 clean). No deploy/release/real numbers. Instinct retest lists in each PR body.

**F-16/F-17/F-19 remainder + L-13 DONE (2026-12-14; wasla PRs #175 7ffc586, #176 f80e496, #177 b5ee272, #179 15e6186 — all CI green incl. Race, govulncheck, Frontend, check) — Instinct retest owed**
- F-16 (#175): per-route body caps via gated router (JSON 1 MiB, webhook 4, image/avatar 8, send-media/chat-schedule 22; 413 PAYLOAD_TOO_LARGE; app-wide 100MB rest.go untouched D30), WS read limit 64 KiB + caps 32/user & 4096/process (503), WS tickets 16/session & 8192 global (429), limiter hard cap 65536 entries (new-key spray refused, existing keys keep counting), ingest per-event 30s timeout (recover was #170), pagination offset clamp 10000. Measured (temp test, not committed): ListChats 50k chats offset0 ≈0.5s, offset9900 ≈2.4s, offset49000 ≈9s (why cap=10k); ingest burst 5000 ≈260 accepted/4740 dropped-recorded, enqueue 6ms, drain ~150ms. SQLite single-conn + ListChats O(chats) unchanged per report (measure first; bound published in PR).
- F-17 (#176): Lite init failure now marks availability in store open → UI serves explicit 503 degraded page (EN+AR) + `lite: UNAVAILABLE` log instead of app shell over dead /api. /health differentiating Lite needs rest.go — D30 exception awaiting owner (recorded, not done). AppBasePath (L-21) NOT implemented, rest.go untouched: loud startup WARNING from ui.Handler(prefix); refusing startup would kill GOWA-only base-path deployments — owner call. Dedup: per-tick skip log already existed; added PAUSED/RESUMED transition logs + PausedReason(). Media-guard fail-open counted (MediaGuardFailOpenCount, log `(fail-open #N)`).
- F-19 (#177): deduped already-done (sweep keep-row/retry, is_default per-tenant, foreign role 404 #173, backup verify/prune #172). Fixed: RequireAuth store failure → 503 SERVICE_UNAVAILABLE + cookie kept (authoritative refusal stays 401+clear, ErrSessionInvalid sentinel); stronger custom role protected from delegated edit/delete (current perms ⊆ caller; cross-tenant 404); env GOWA_* fallback sole-tenant only (multi-tenant: withheld from all, incl. test-endpoint probing); schedule ownership = success condition (create rollback on record failure, reschedule re-pause rollback, transfer/cancel-delete explicit 502s, sweep deletes logged); at-least-once documented (schedules.go + readme); readme backup scope explicit (gowa-lite.db only, not whatsapp.db/media; full restore = whole storages/).
- L-13 (#179, owner decision 2026-12-14 19:45 EET): Lite-side only, no D30 exception, GOWA untouched; empty-jid limit documented in readme for GOWA API consumers; verified Lite identity falls back to slot/gateway id, jid absent/null, UI `jid || phone || id` — docs-only, no guard needed.
- All code src/internal/lite/* + readme (D30 clean). No deploy/release/real numbers. Instinct retest lists in each PR body.

**Upstream merge v10.1–v10.3 DONE (2026-12-14; wasla PR #180 merge b4923fd — CI green incl. Go, Race, Frontend, govulncheck, check) — Instinct retest owed**
- D31 check on owner order 2026-12-14 19:45 EET: upstream `aldinokemal/go-whatsapp-web-multidevice` had 22 commits since last merged upstream commit `7834bf8` (PR #64; `5584695` was our ledger commit, not upstream) to HEAD `b19cf40`; releases v10.1.0, v10.2.0, v10.3.0 (latest). Merged `upstream/main` on branch, never blind into main.
- Upstream adds: device-scoped CSV Blast, PostgreSQL for GOWA data/queues/MCP OAuth (fresh installs; existing SQLite kept), opt-in voice calls (default off), optional statics Basic Auth, webhook `group_mentions`, joined-group participants opt-in, chatstorage authorship guard. No whatsmeow bump (pin unchanged), no licence change.
- Go: upstream `src/go.mod` 1.26.0 → 1.27.5; upstream `release.yml`/`go-checks.yml` now `go-version-file: src/go.mod` (taken as-is, recorded; old release.yml mismatch flag resolved by upstream). lite-ci pin 1.26.12 → 1.27.5 (only non-merge adaptation).
- Conflicts: settings.go (AppVersion stays `v0.0.2`), client_events.go (Lite seam + upstream VoIP handlers), rest.go (upstream `svc.shutdown` drain, `stopLite()` after it; F-1 statics/OAuth gating preserved; Blast/call-audio inside gated routes), readme.md (Wasla + v10.1–v10.3 notes). `src/internal/lite/*` 0 files changed.
- Gates: build/vet green; test 26 pkgs ok (known sandbox sticker flake only); race subset, govulncheck, pin + rebuild --check green; smoke `/health`/`/` 200, GOWA surface 404 default, SIGTERM exit 0. No deploy/release/real numbers/pairing.

**F-18 + F-21 + /health/AppBasePath owner decisions DONE (2026-12-14; wasla PRs #182 25e8933, #183 41e3ee7, #184 452898e — all CI green incl. Race, govulncheck, Frontend, check) — Instinct retest owed**
- F-18 (#182): lite-ci actions SHA-pinned (current tags' commits, no upgrades); handler+service in race job via `service.BcryptCost` (prod DefaultCost, tests MinCost) — CI handler 12.5s / service 53s race, job ~2m20s; `TestScheduleInboxRoutes` race flake root-caused to Fiber buffer aliasing corrupting stored JID/phone — fixed #186 (5ff465e, strings.Clone in decodeRouteParam). go.mod mismatch already gone via upstream 1.27.5 (#180). Docker workflow + compose upstream-owned, untouched — **Docker publishing = owner decision pending** (Hub/GHCR/disable), compose still `3000:3000`.
- F-21 (#183): UI↔route contract test (dist literals vs gate table, allowlist with reasons + rot check, negative-checked); newsletter subroutes confirmed unimplemented/honest-404 (allowlisted, feature-sized); `BootstrapSuperAdmin` deleted (dead), `ExecForTest` kept with rationale; `lifecycle_pr15` → `lifecycle_policy`. Big refactors (ListChats, >50-line functions, layering imports, `any`) recorded at-touch-time.
- Owner 20:25 EET (#184): D30 exception for /health — seam in rest.go, logic `liteui.HealthResponse`; degraded Lite = 503 `(lite degraded)`, healthy/GOWA-only unchanged byte-identical. AppBasePath empty = owner-confirmed L-21 constraint in readme, WARNING stays, no subpath support. Smoke boot `/health`+`/` 200, no pairing.

**F-20 daily UX DONE (2026-12-14; Lite #36-#40, wasla #187-#191, pin fd76d0b -> d5029ce, CI green) — Instinct retest owed**
- Per-chat composer draft + multiline textarea; local 0-prefixed number rejected UI + backend schedules guard (D30, lite/* only); desktop WS indicator + honest disconnected; dialog focus trap + dirty discard confirm; GB quotas + end-of-day expiry + confirm lowering/plan-assign. Empty-limit already F-8. Screenshots ~/workspace/wasla-f20-screenshots/. Details in HANDOFF.md. No deploy/release/real numbers.

**F-15 architecture debt, incremental steps DONE (2026-12-14; wasla PRs #193 38954cf, #194 d2df164, CI green incl. Go/Race/Frontend/govulncheck/check) — Instinct retest owed**
- Evidence: no TenantID type, 64/216 exported store methods without tenantID, embedded branching inbox 46/devices 35/misc 25/groups 20/send 18/lifecycle 6, registerLiteAPI 223 lines + 9 globals + 7 post-build setters in rest.go.
- #193: store.TenantID at canned boundary (compile-error on string swaps) + AST tenant-scope guard test (new unscoped store method fails CI; 64 existing allowlisted with reasons, rot-checked; negative-checked).
- #194: service.DevicePort; lifecycle chat-state migrated, zero if-embedded in lifecycle.go, semantics verbatim, no test changes.
- Deferred by design (plan in HANDOFF §48): TenantID remainder file-by-file at touch (typed session context last), DevicePort misc→groups→send→inbox→devices one PR each, service/store package split only if forced. Composition root lite.New/App.Stop = D30 exception awaiting owner (plan recorded). No deploy/release/real numbers.

**Grant parity PR-E history DONE (2026-12-15; wasla PR #196 merge 98f43ea, CI green incl. Go/Race/Frontend/govulncheck/check) — Instinct retest owed, reviews PAUSED by owner**
- Chat-history request was last send-family surface without device grant (no inbox policy on route). RequestHistory now asserts grant after tenancy (404 then 403 DEVICE_FORBIDDEN), gateway never called when refused; granted/empty unrestricted/cross-tenant 404 tested service+HTTP. Lite-owned only, D30 clean.
- Owner decisions 2026-12-15 02:33-02:36 EET: Instinct reviews stay paused, real-number test deferred, evaluation release now, final name chosen Raddora, Docker GHCR only (workflow D30 exception approved).
- **Raddora market check [مؤكد]: exact-name collision** — raddora.io is a live software product (intelligent forms + workflow automation, plans/enterprise sign-in). Different category from WhatsApp team inbox, same exact name in software. Rename/release/Docker image naming HELD pending owner decision despite collision or alternative name. No rename, no release, no deploy, no real numbers.

**Unified account menu DONE (2026-12-15; Lite PR #41 merge 7ac76e3, wasla PR #198, CI green incl. Go/Race/Frontend/govulncheck/check) — Instinct retest owed, reviews PAUSED by owner**
- Owner order 02:45 EET: sidebar standalone logout duplicated logout inside username menu. Unified: username/avatar row is the single account entry point (desktop rail + mobile drawer); its menu holds theme, change password, and the one logout. Removed standalone logout/theme from rail, drawer, mobile header, and platform-admin header (inside shell); language one place per viewport (rail desktop, drawer mobile). Expired-tenant screen keeps its logout (no shell).
- Lite tests: app-shell-logout rewritten to unified contract, password-f12 updated; lint+build green, full suite 1284/1285 (1 pre-existing failure on main: expired.tsx ar-EG locale vs format-numbers test, untouched by this change).
- Pin d5029ce -> 7ac76e3, vendored dist rebuilt, all pin spots updated. Screenshots 390/1280 AR/EN dark/light: ~/workspace/wasla-unify-account-screenshots/ (mock API, synthetic user; exactly one menu/one logout each). No rename (name research pending), no release, no deploy, no real numbers.

**Instinct batches1-4 fix 1 BRIDGE_STATUS (2026-12-15):** grant-filtered per recipient in Lite service, connection omitted when no granted device; rest.go seam shrunk. Instinct retest owed.

**Instinct fix 2 schedule execution guard (2026-12-15):** held-paused + release-time grant/expiry re-check, denial cancels; reschedule duplicate-fire closed (old paused on partial failure); migration 018. Residual <=2s race needs GOWA hook (D30 owner decision). Instinct retest owed.

**Instinct fix 3 expiry disconnect (2026-12-15):** embedded device disconnected on expiry (boot pass + 30s sweep, not logout), reconnect/login/create blocked while expired, remote untouched. Instinct retest owed.

**Instinct fix 4 README passcode (2026-12-15):** always-required wording + quick-start env. Instinct retest owed.

**Instinct fix 5 media content policy (2026-12-15):** media download/file/thumbnail enforce chat-content redaction. Instinct retest owed.

**Instinct fix 6 draft persistence (2026-12-15):** Lite #42 + pin 9763209. Instinct retest owed.

**Instinct fix 7 rating atomicity (2026-12-15):** same-tx rating queue/expire. Instinct retest owed.

**Instinct fix 8 selector tenancy (2026-12-15):** 404 cross-tenant / 403 ungranted; adopt 409 + avatar 204 documented intentional. Instinct retest owed.

**Instinct fix 9 plan limits (2026-12-15):** absent limit = 400, explicit 0 unlimited. Instinct retest owed.

**CI flake root cause (2026-12-15):** settings-key concurrent publish misclassified dangling symlink; fixed. Instinct retest owed.

**Instinct #201 legacy schedule guard (2026-12-15):** legacy active adopted, recurring cycle tested. Instinct retest owed.

**Instinct #201 reschedule pause verify (2026-12-15).** Instinct retest owed.

**Instinct #207 mixed selector precedence (2026-12-15).** Instinct retest owed.

**Media revoked/closed/group/status (2026-12-15).** Instinct retest owed.

**Expiry renewal reconnect + ingest gate (2026-12-15).** Instinct retest owed.

**Caveats #210/#211/#208 (2026-12-15).** Instinct retest owed.

**Rating tx gate + concurrency/retry tests (2026-12-15).** Instinct retest owed.

**Frontend CI gate + pin f2a0f93 + revoked cross-tenant (2026-12-15).** Instinct retest owed.

**Upstream v10.4–v10.5 merge + Lite feature analysis (2026-12-16, owner order):** 11 upstream commits b19cf40→23b6267; conflicts settings/go.mod/whatsapp.go storage seam/README rename resolved preserving Lite seams (HANDOFF §50). Lite gaps queued as separate PRs: poll create+vote, chat-delete sync, profile About, group member-add/join-approval, send preview/status-style fields, is_business surfacing. S3/Chatwoot/webhook-jitter document-only with reasons. No deploy/release/rename/real numbers.

**Group membership controls (2026-12-16):** member-add-mode + join-approval Lite routes (groups:manage, gate+grant+cross-tenant tests). UI pending Gowa-Lite PR. Instinct retest owed.
**Profile About (2026-12-16):** Lite about route accounts:write + validation + cross-tenant/grant tests. UI pending Gowa-Lite PR. Instinct retest owed.
**Poll create+vote (2026-12-16):** Lite poll routes chats:write, idempotent create, vote/retract, validation+tenancy+grant tests. UI pending Gowa-Lite PR. Instinct retest owed.
**Chat-delete sync (2026-12-16):** Lite delete syncs to WhatsApp (v10.5), transient=local applies, hard=abort. Instinct retest owed.

**Send-link preview (2026-12-16):** Lite send-link route with custom preview fields; status styles documented-only (no status posting surface). Instinct retest owed.
**S3 Lite media fix (2026-12-16):** mediastore reads + quota reconcile never prunes with remote storage; README retry-delay list fixed. Instinct retest owed.
- fix(json): decodeJSON halt + group JID/engine-error unification (Instinct #219 partial); #220 merge-CI ws flake evidence in HANDOFF.
**Poll close-rating (2026-12-16):** opt-in poll mode + cooldown/24h guardrails + text fallback + vote capture both paths; policy section HANDOFF §51. Instinct retest owed, live vote needs paired device.
- fix(delete): declared local/whatsapp per-side state, unconfirmed + partial codes, retry marker no blind re-delete (Instinct #222).
- fix(poll): explicit-empty retract, content-bound idempotency (migration 020), vote idempotency, replay side-effect free (Instinct #221).
- fix(link): content-bound idempotency, replay side-effect free, preview-unverified docs (Instinct #223); #225 S3 close noted.
- chore(lite): pin Gowa-Lite 0b90975 (PR #48 UI: About, group controls, poll rating mode), vendored dist rebuilt.
- fix(parity): schedule decode 400, group member/photo engine-error parity (Instinct #226 caveats).
- fix(rating): deterministic idempotency key per closed event, save-failure retry replays (Instinct #224).
- fix(delete): marker bound to operation + 15m expiry, stale never confirms, unconfirmed retry no resend (Instinct #229).
- fix(send): text/media/forward content-bound idempotency, revoked-poll bound documented (Instinct #228 residuals).
- docs: route-inventory rescan at pin 1173498, no drift inside static scan scope (literal paths only, allowlist exceptions); live UI check owed (About/group/delete notice).
- fix: chat-delete atomic claim + opID binding + marker-save fail-closed (Instinct #233).
- test: rating send+save-fail+retry full cycle, 24h bound documented (Instinct #232).
- docs: contract-scan precise scope + allowlist breakdown (Instinct #235).
- fix: media fingerprint bytes+type, forward policy after claim, replay grant re-check (Instinct #234).
- fix: rating mode-switch duplicate guard (Instinct #237 residual).
- chore: pin Lite ee56edb (delete Idempotency-Key UI).
- fix: chat-delete marker retained 24h + expiry reconciliation (Instinct #236); UI key Gowa-Lite #51.
- fix: forward policy check split, final MIME binding, alias replay compat (Instinct #238).
- fix: rating atomic reservation both modes + 24h crossing (Instinct #241).
- chore: pin Lite f02ef74; marker-retention assertion (Instinct #242).
- fix: chat-delete local replay + crash-before-save reconcile (Instinct #240).
- fix: forward TOCTOU re-check, remote MIME part header, alias tests, rating crash test; #244 merge CI flake evidence.
- fix: chat-delete same-key replay after new message returns stored result, new message survives (Instinct 71016).
- fix: forward both-ends inbox policy atomic (plan both, one tx) (Instinct #248 note).
- **Upstream v10.6.0–v10.6.1 + labels/mute merge DONE (2026-12-19, owner order; wasla PR #251 merge 90edf40c, CI all green, smoke / + /health 200, /devices 404)** — 15 upstream commits 23b6267→7116605a; conflicts settings/go.mod/README resolved preserving AppVersion v0.0.2, F-1, licence, AppBasePath; Lite 0 files from merge; analysis + owner decisions HANDOFF §52. Breaking: --account-validation removed. Instinct 71588: merge accepted, F-1 partial (/labels SPA swallow), raw-webhook privacy blocker (docs not a technical barrier).
- fix(lite): /labels reserved prefix (PR #252, 528c767c) + GET/HEAD status+content-type pin (PR #254, 23876fb2) — F-1 404 off / 401 operator, never SPA HTML.
- feat(lite): remove account avatar DELETE /api/devices/:id/user/avatar (PR #253, 03b08dbf) — accounts:write, tenant 404, grant parity, idempotent.
- fix(lite): raw webhook blocked at source with Lite on (F-1 seam force-off + warn, operator does not lift; GOWA-only unchanged) + receiver payload.raw strip (PR #255, dfa5f9af) — Instinct 71588 blocker addressed, retest owed.
- gowa-ui v1.16.0→v1.20.0 analysis DONE (analysis only, D30; no licence file upstream = all rights reserved, ideas only): Blast UI v1.17 (backend already ours behind F-1; exposing to tenants = owner decision, ban risk), v1.18 v10.5 UI (About/group/poll-vote/link-preview — Lite backend+UI already have About/group; poll dashboard/send-link composer incomplete), v1.19 v10.6 UI (video/remove-avatar/channel create-mute), v1.20 Chatwoot token-over-HTTP fix (no Lite Chatwoot screen — principle only). Unreleased gowa-ui HEAD: labels/chat-mute/Chatwoot auto-create UI. No deploy/release/rename/real numbers; live effects needs-live-test.
- feat(lite): restricted Blast backend DONE (2026-12-19; owner pick 03:49 EET, paused for explanation 03:50, confirmed 04:13 «كمّل التنفيذ المقيد»; wasla PR #257, merge c70eb671) — Lite-only engine (upstream /send/blasts never exposed: no tenant isolation/plan/opt-in there), plan-gated off-by-default, zero cap = forbidden, hard caps 500/device/day + 2000/tenant/day + 500/campaign, pacing 30–3600s default 60 + 0–15s jitter, documented opt-in (source+date), opt-out + stop-words, blast:* RBAC system-admin only, audit; SendBlastText may start a new chat on embedded devices, R15 unchanged elsewhere. HANDOFF §53.
- chore: pin Lite 7497574 (Gowa-Lite PR #53 Blast UI) — pin updated in rebuild script/lite-ci/NOTICE/README/embed.go/inventory.md, check-lite-pin + rebuild --check green, blast handler tests pass, smoke / + /health 200 with new index chunk. No deploy/release/real numbers; needs-live-test (real embedded/remote send, real stop-word incl. LID, cap across midnight); not production-ready, no WhatsApp-policy-compliance claim.
- chore: pin Lite df6f0da (Gowa-Lite PR #54 Blast UI fix) — compatible with #260 list contract {results:{data,total,limit,offset}}, contract test binds server lists to vendored UI results.data/total reads; Blast still gate-locked, awaiting Instinct re-review after round-2 fixes. No activation/deploy/release.
- chore: pin Lite 7873354 (Gowa-Lite PR #55 Blast UI round 3: preview token + sender device pair) — matches wasla #263 server preview proof; contract test binds vendored dist /admin/blast/preview + preview_token/connection_id sends to server preview_token/draft_hash response (plus #260 list contract); Instinct rounds #259 gate+lease+STOP, #260 list contract, #261 compatible pin, #262 super-admin only, #263 preview proof+device pair+STOP outbox all merged. Blast still LOCKED behind LITE_BLAST_FEATURE_GATE awaiting Instinct re-review — no activation before acceptance, no deploy/release. HANDOFF §53.
- fix(lite): Blast round 4 merged (#264 pin, #265 server, merge 2e70aa62) — exact device pair, STOP file merged-read + fail-closed unresolved apply, partial-line quarantine, STOP timing, LID parity, return re-authorization, mid-call watcher. Instinct refused activation on #265 (outbox read errors read as empty, non-atomic re-authorization, first-instant/LID file identity gaps).
- fix(lite): Blast round 5 (Instinct on #265) — unreadable/corrupt/partial STOP outbox = explicit ErrBlastStopOutboxUnreadable fail-closed on preview/create/engine decision+recheck+watcher/away schedule+fire/opt-out removal (missing file stays normal; replay distinguishes, rewrite failures pause); super-admin role checked inside BEGIN IMMEDIATE write tx for campaign create/preview proof/transitions and atomic replay+conflict return re-authorization with read-only device resolve (demotion during request writes nothing); first STOP instant wins across file+DB incl. phone/LID key forms; shared BlastIdentityKeys expansion for file STOPs on every path (file-only linked-LID STOP blocks watcher/away/removal). Server-only, gate stays locked, no deploy/release/real sends; Instinct re-review owed. HANDOFF §53.
- fix(lite): Blast round 6 (Instinct on #266, four partial blockers) — STOP outbox never size/mtime-cached (every check opens+reads in full; same-size+mtime unreadable/replaced detected by watcher+away), quarantine sidecar dir-sync failure propagates fail-closed; actor requests zero-write on authorization refusal (no STOP maintenance/device-cache before the atomic write, undrained outbox refuses read-only, drain = engine tick/start only, cache refresh after authorized insert, opt-out add/remove role-checked in write tx; demotion after authorized commit returns success — documented linearization, engine creator check pauses sends); identity-stable STOP fingerprint (canonical identity-key set + message-id suffix match across LID/phone forms, first instant kept) and file->DB->file consistent reads (watcher/away/analysis/removal); DB-read-failure mid-call cancels to outcome_unknown, real SIGKILL child-process test reopens from disk with zero resends. Server-only, gate stays locked, no deploy/release/real sends; Instinct re-review owed, needs-live-test + needs-browser unchanged. HANDOFF §53.
- fix(lite): Blast round 7 part 1 merged (#268, merge b396aa5a, head CI all green) — non-canonical STOP identity fail-closed on every read path + store refuses to record one; outbox open/read failure during gateway call cancels to outcome_unknown, no resend; gateway-handed request cannot be recalled (documented). Blast still LOCKED, Instinct re-review owed after round 7 completes.
- fix(lite): Blast round 7 part 2 merged (#269, merge 79c7ce4d, head CI all green) — remote-path zero-write incl. local key file: gateway-secret decrypt strictly read-only (no chmod/generate), remote preview+create authorization refusals proven zero-write. Blast still LOCKED.
- fix(lite): Blast round 7/8 part 3 merged (#270, merge 40d8023c, head CI all green) — STOP generation snapshot guard (transfer inside one check never lost), identity bound before event comparison (redelivery revealing LID link first time keeps first instant), same-event scoped to (connection, device), complete-JSON invalid record without trailing newline keeps fail-closed block (no quarantine lift), unevidenced phone+LID pair corrupt/no link on assertion, read-failure-after-open mid-call outcome_unknown, daily cap across midnight. Blast still LOCKED; needs-browser (preview/create UI walk) + needs-live-test (real send/STOP/LID) owed; Instinct re-review requested.
- CI honesty (Instinct on #269): #269 head CI was all green, but its MERGE CI run 50469062930 was 4/5 — Go job failed at Test (with coverage profile): TestWsBroadcastSingleAndBatch (hub_test.go:245, expected WS_BATCH got MESSAGE_RECEIVED; Race/Frontend/govulncheck passed). Cause identified from the failed log: test batch-window race (20ms flush interval, scheduler delay between burst broadcasts under CI load); same ws code passes 20/20 locally; test made deterministic with a 500ms window in #271. The #269 merge itself was therefore NOT green. Zero-write claim narrowed to the Blast authorization-refusal path only (not every HTTP request).
- fix(lite): Blast round 9 (Instinct on #270/#271; #271 merge CI success) — link-evidence validation covers every identity field incl. primary key (key=lid+phone field / key=phone+lid field unevidenced = corrupt, matching never links on assertion); STOP snapshot generation+in-flight as one mutex-guarded composite state read/updated atomically (engine final recheck same state), stale decision never accepted after state change. Blast still LOCKED.
- fix(lite): Blast round 10 (Instinct on #272) — evidenced identity pair naming one form only in the primary key (key=lid+phone field / key=phone+lid field) now restores its link from the validated identity set at STOP outbox replay (and same-event adoption), so suppression binds BOTH phone and LID forms after the file drains with no prior link/cache (preview/create/send decision/watcher proven); identity-link cache (blast_lid_links + cached_messages addressing pairs) mutations register under the same generation/in-flight snapshot state at the store funnel (pair upsert/claim/sent/revoked-stub, prune/clear/delete, link row, STOP/opt-in/opt-out writes), and the watcher + engine decision/recheck read recipient suppression + unresolved-LID as one consistent decision (single file pass per side inside the snapshot guard, retry-or-refuse on any registered change mid-decision). Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser + needs-live-test owed; Instinct re-review requested.
- fix(lite): Blast round 11 (Instinct on #273) — cached_messages addressing-pair REMOVAL/REPLACEMENT on update of an existing row now registers under the suppression snapshot guard (registration compares stored vs merged canonical pair inside the upsert transaction, generation bump after commit; incoming-row-only registration missed removals whose incoming row carries no pair); engine INITIAL decision (skip/pause/send) is snapshot-guarded like the pre-send recheck (file-STOP read bound to one generation, DecideBlastSend rolls back with ErrBlastSnapshotChanged and no disposition if suppression/identity state moved, bounded retry, exhaustion unclaims fail-closed). Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser + needs-live-test owed; Instinct re-review requested. HANDOFF §53.
- fix(lite): Blast round 12 (Instinct on #274; #274 merge CI 5/5 incl. Race — CI item closed, #273 cache-addressing blocker closed) — initial-decision guard now re-verifies INSIDE the decision transaction before commit (STOP-file fingerprint taken before the decision inputs are read, re-read file-only before commit; generation/in-flight re-checked at the same point; a STOP landing during the transaction rolls back skip/pause/send-intent and retries bounded); explicit ErrBlastSnapshotChanged refusal+retry proven (attempt counter); unclaim on exhaustion retries with lease-reclaim durable backstop, no send follows; address-form canonicalization in storage (cached chat/sender JIDs + blast_lid_links stored canonical), lookup (identity expansion + BlastPhoneForLID canonical-filter any stored spelling), and snapshot guard (variant-form removal registers). Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser + needs-live-test owed; Instinct re-review requested. HANDOFF §53.
- fix(lite): Blast round 13 part 1 (Instinct on #275, blocker 1) — final STOP check atomic with the SQLite commit: DecideBlastSend takes a CommitGuard (STOP-outbox mutex) acquired BEFORE the decision transaction begins (waiting never holds the single pool connection, so a replay holding the mutex while applying to the DB cannot deadlock) and held across disposition + in-transaction verify + Commit; a STOP append/rewrite arriving in the verify->commit window registers in-flight (verify refuses ErrBlastSnapshotChanged, whole tx rolls back) or waits until after commit (linearizes after the decision, pre-send recheck sees it). Proven independently of the final outcome: production append launched at the verify point, first attempt refused, durable state read before retry shows recipient still claimed with no send-intent, zero quota reservation, pacing schedule unchanged; retry on fresh state terminalizes skipped_optout. Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser + needs-live-test owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 13 part 2 (Instinct on #275, blocker 2) — phone/LID canonicalization unified on every write/lookup path: cached-message funnel canonicalizes chat/sender for batch + gateway-event claim/persist + outgoing RecordSentMessage (+ revoked stub, reaction change, read-state), chat-device-state/blocked/deleted-chat writes and lookups canonical, suppression writes (opt-out add, campaign recipients/opt-ins) canonical at the store funnel; link/blocked/unresolved-LID/latest-STOP/opt-in lookups canonical-match stored rows (no literal stored-value match, incl. linked-LID blocked in the send blocker and stored-key deletion on opt-out removal); migration 025 backfills legacy variant rows (blast_lid_links, opt-outs/opt-ins/pending/stop-history, cached_messages, chat_device_states, deleted_chats, reaction changes, chat_sync_state, read states) inside the migration transaction, collisions merged (latest STOP / blocked OR / tombstone max), unparseable left as stored, idempotent, missing tables skipped. Proven by outgoing+gateway canonical-write tests and seeded legacy variant rows (+966…:3@…, <lid>:4@lid, 00…, lid:…, bare +/00) binding identity/link/blocked/unresolved/opt-out before backfill and stored canonical after migration 025 re-run (twice). Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser + needs-live-test owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 14 part 1 (Instinct on #277, main blocker) — STOP scope union preserved everywhere STOP records merge: migration 025 keyed merge now unions device/connection scopes (latest STOP wins by timing, an older tenant-wide or other-device STOP is never narrowed by a newer narrower one; differing device scopes union to the fail-closed tenant-wide '' scope, the single scope column's superset), new migration 026 re-runs the canonical backfill and repairs scopes already narrowed by the pre-fix 025 from the STOP tombstone history (fail-closed widening only, never creates/narrows a STOP), and runtime repeat-STOP upserts (AddBlastOptOut, pending record, finalize) union scope the same way, including an older STOP arriving late (scope widens, timing does not move back). Literal LID pre-filters removed: identity expansion is one evidenced expander (links + cached pairs, canonical on every side, no LIKE) shared by identity keys / BlastPhoneForLID / latest-STOP / unresolved-LID; unresolved-LID canonicalizes stored keys before filtering ('lid:<lid>', '<lid>@lid', '<lid>:4@lid' all bind, scope applied after canonicalization). Proven by migration collision tests (older tenant-wide + newer dev-1 stays tenant-wide on dev-1/dev-2/dev-3 with latest timing; pending dev-2+dev-1 union; same-device scope unchanged; history repair), literal-form tests (variant STOP/pending keys pause, bare/'+' cached pairs expand), and runtime union tests. Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser + needs-live-test owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 14 part 2 (Instinct on #277, partial items) — preview/create blocked parity + read-state/last-message-preview canonical identity matching: preview/create analysis now uses BlastBlockedPhones (evidenced identity expansion, canonical on every side) so a block on the linked LID only excludes the candidate with reason blocked / skipped_blocked exactly like the final send decision (unlinked LID block excludes nobody; tenant/device isolation); GetUnreadCounts, GetLastMessagePreviews, GetChatReadState, ListChatReadStates match canonical + evidenced phone/LID identity across variant forms (read state stored under variant LID form applies to the phone chat, newest LID-form message is the phone preview, same message under both forms counts once, manual-unread ORs across forms), and MarkChatRead/MarkChatUnread write the canonical form. Proven by store tests (linked-LID block parity + isolation; legacy variant read-state/preview rows, unlinked/other-device/other-tenant exclusion) and a service test (preview excludes linked-LID-blocked number, create persists skipped_blocked, nothing sent). Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser + needs-live-test owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 14 follow-up (Instinct on #278: scope-union + literal-filter accepted, Blast closed) — LID link evidence quality: cached addressing pairs are link evidence ONLY on incoming 1:1 rows (chat+sender name the same remote party in two forms); outgoing chat (recipient) + sender (device owner) never links different parties, and the snapshot guard's pair definition matches (incoming-only, incl. incoming->outgoing replacement registering). Inbound STOP addressing (chat/sender/SenderAlt) evidences a pair only when all forms agree (≤1 distinct phone, ≤1 distinct LID); conflicting forms learn no link and key by the chat form alone, unresolved/fail-closed. Ambiguous identity (one LID, multiple candidate phones) stays unresolved: BlastPhoneForLID never returns a first candidate, unresolved-LID device pause stays up, while suppression expansion is transitive fail-closed (STOP/block on the LID or one candidate binds both candidates in preview/create/send; latest-STOP preview parity). Read-state/preview matching follows unambiguous pairs only. Valid single evidenced links unchanged. Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser + needs-live-test owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 14 follow-up 2 (Instinct on #279: linked-LID block parity accepted conditional on link validity, Blast closed) — read-state determinism: MarkChatRead clears the manual-unread flag (and advances seq) on EVERY linked form's stored row (phone/LID/variant) for the tenant/user/connection/device in one transaction, so clearing from any form zeroes the unread counter for all forms; duplicate copies of one message under linked forms count unread only when EVERY copy is past the read cursor (min copy seq > cursor; same all-copies rule for the user-creation threshold) — a pure function of the copy set, never row scan order, documented in code. Last-message preview stable across forms. Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser + needs-live-test owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 14 follow-up 3 (Instinct on #280: outgoing-pair + multi-candidate closed, Blast closed) — one link-evidence rule ingest->cache + legacy provenance policy (migration 027): cache write stores the ingest evidence verdict (pair_evidence 1 proven consistent incoming pair / -1 rejected conflicting chat/sender/sender-alt forms / 0 unknown, sender_alt_jid persisted) computed with the STOP parser's consistency rule, and the identity expander reads only proven rows — a rejected event never becomes a link source after caching in preview/create/send/lift paths. Legacy policy: pre-027 cached pairs (pair_evidence=0) and blast_lid_links rows without evidence='evidenced' are unproven candidates — they bind suppression fail-closed but never resolve identity (BlastPhoneForLID), lift the unresolved-LID pause, or merge read-state until re-proven by an evidenced pair (LinkBlastLID upgrade or proven incoming copy); no STOP is dropped. Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser + needs-live-test owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 15 (Instinct on #282: not accepted for activation, merge CI 5/5, link-evidence provenance not fully closed) — one classification rule for unproven identity: (1) legacy unknown-provenance cached pairs (pair_evidence=0) now enter suppression expansion fail-closed (LID block/STOP binds the candidate phone in preview/create/send decision) while never resolving identity or lifting the unresolved-LID pause; a cached-row update is judged from the current event's own addressing only — transition into proven requires that event's full consistent evidence (same rule as the STOP parser), inherited stored sender/sender-alt addresses never classify a row proven, rejected verdicts stay sticky against alt-less copies. (2) Consent transfers only across a proven, unambiguous identity: identity key sets split full (suppression expansion, candidates included) vs resolved (proven unambiguous hops); a STOP reachable only via an unproven/ambiguous link is unliftable by newer opt-in in preview/create, engine decision/recheck, watcher/away, pending-STOP supersede, and opt-out removal — across a proven link the same newer consent lifts as before. (3) Pre-027 STOP file records (link_evidence without the current link_evidence_version stamp) restore with STOP/scope/instant preserved but the pair stays an unproven candidate (replay learns it via LinkBlastLIDUnproven, never evidenced; no identity resolution, no pause lift, no consent transfer) until re-proven by a new evidenced event; current writers stamp the version. Proven by blast_round15 tests in store + service (legacy-candidate LID block in preview/create, incomplete-evidence update stays unknown then full-evidence re-proves, unproven-link newer consent does not lift in preview/create/send while proven does, pre-027 file restore before/after drain + re-proof; fake sender/gate, test data only). Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser (preview/create UI walk with token/device pair — no live browser in this context, isolated API/service alternative executed instead) + needs-live-test (real send/STOP/LID) owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 16 (Instinct on #283: partially accepted, merge CI 5/5, Blast stays closed) — (1) one identity-resolution rule on every path: proven AND unambiguous in BOTH directions (LID with two phones, or phone with two LIDs, resolves for nobody — device-pause lift, BlastPhoneForLID, consent/STOP-lift and read-state merging all agree, fail-closed); the STOP parser accepts exactly the identity forms the cache pair-evidence verdict accepts (CanonicalBlastIdentity on chat/sender/sender-alt). An incomplete-evidence cache update leaving a stale sender-alt address in the merged row never classifies the row proven nor resolves identity. (2) Mixed STOP removal: deleting the liftable record while a STOP on an unproven identity link still blocks answers 409 BLAST_OPT_OUT_STILL_SUPPRESSED with {removed:true, still_suppressed:true, warning} — never bare success (additive body fields, pinned UI contract unchanged, no dist change); the block stays real in preview/create/send decision. (3) Pre-027 STOP file keyed by PHONE for a LID-origin STOP: before drain the device check finds the unresolved LID and consent on the phone form does not lift; replay restores BOTH forms (phone row + lid: row, same device scope and original instant, consent supersedes neither) so pause/unliftable survive the drain; only real re-proof resolves, lifts the pause, and lets newer consent lift. Proven by blast_round16 tests in store + service + handler (ambiguous agreement across pause/consent/read-state/preview/create/send with fake sender, stale-alt incomplete update, mixed removal service+API+preview, phone-keyed pre-027 restore before/after drain + re-proof, STOP-parser/cache form agreement; test data only). Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser (preview/create UI walk with token/device pair — no live browser in this context, isolated API/service alternative executed instead, browser walk NOT claimed) + needs-live-test (real send/STOP/LID) owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 17 (Instinct on #284: partially accepted, merge CI 5/5, Blast stays closed) — (1) file STOP resolution applies the DB rule (proven + unique in both directions) against current DB state: the outbox device check no longer skips a current-version evidenced pair unconditionally (BlastPairUnambiguousInDB; a competing link learned after the file was written — another phone for the LID or another LID for the phone — keeps the device pause and demotes the file STOP to unliftable, exactly as the drained DB record judges; file/DB resolution never disagree). (2) Removal warning honest: file-side refusal removed:false now says NOT removed / nothing deleted (was claiming deletion); HTTP tests for normal 200 JSON, mixed DB 409, and file-refusal 409 + record still listed. (3) Pinned-UI compat verified (Gowa-Lite 7873354: body ignored + axios 2xx, so 204->200 JSON compatible; but 409 still-suppressed was a generic toast with stale list) — fixed in Gowa-Lite PR #56 (merge 8a167cd, outcome-typed delete, honest AR/EN toasts, always refetch, F-11 code added; lint/build/npm test 1344/1344) and pin rebuilt to Lite@8a167cd via rebuild script. (4) Isolated tests for previously unverified: crash between phone/LID restore rows (trigger abort, entry kept, reopen loses nothing, recovery completes both rows) and real 025-stamped DB upgrade through 026 (scope union repaired, pending union + phone STOP preserved, stamps applied). Preview->create API alternative already covered; browser walk needs-browser NOT claimed. Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-live-test owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 17 follow-up (Instinct on #285/#286: removal-API item closed, #286 accepted for its two tests only, Blast stays closed) — phone-keyed STOP restore agreement: replay restores BOTH phone+lid: forms (scope/instant, consent supersedes neither) when the trusted pair is ambiguous against current DB links at replay, and the DB unresolved-LID check finds phone-form STOPs under ambiguous/unproven candidate identity, so the device pause never vanishes after drain whenever the competing link was learned (before or after drain); unambiguous/no-candidate stays recipient-scoped. Proven by phone-keyed trusted-pair test (both timings) + full internal/lite suite green. Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser + needs-live-test owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 18 (Instinct on #288: #287 accepted, round 17 partially accepted, Blast stays closed) — history-only STOP re-evaluated when the link state changes: a trusted STOP restored while a strictly newer consent stands is superseded into blast_stop_history only (no active/pending row, file drained); if identity ambiguity appears after the drain (competing phone, second LID, or unproven candidate), the history tombstone — with its original tenant/device/connection scope — pauses its scoped device again and the newer consent no longer lifts the recipient in preview/create, engine decision/recheck, watcher/away, or removal (history-only removal answers explicit still_suppressed removed:false, never bare not-found), until the ambiguity clears and the same retained STOP is liftable again. One ambiguity test (phoneIdentityAmbiguous) shared by device pause, recipient lift, preview classification, and removal. Proven by TestBlastRound18HistoryOnlyStopReevaluatedWhenAmbiguityAppears (phone- and LID-keyed restore x three ambiguity kinds, fake sender: drain to history-only, pause returns scoped/tenant/connection-exact, preview excludes opted_out, campaign pauses with zero fake sends, ambiguity clears -> resume sends once, STOP retained throughout). Blast still LOCKED behind LITE_BLAST_FEATURE_GATE; needs-browser + needs-live-test owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 19 (Instinct 18:34 Cairo 2026-12-19 + owner decision 18:46 Cairo «إيقاف الجهاز يغطي كل away replies») — the Blast device pause now covers ALL away replies from the paused device: away schedule and fire use the watcher's combined recipient+device-pause predicate (blastWatcherSuppressedConsistent: recipient suppression OR unresolved/ambiguous-STOP device pause scoped to that device, history-only STOPs included per round 18, file+DB consistent sandwich, fail-closed on unreadable outbox), so a customer outside the STOP identity gets no away reply while the device is paused; a mid-call away watcher (200ms poll, same predicate) requests cancellation when a STOP/pause lands during the gateway call — cancellation is requested from a context-honoring sender, a request already dispatched to the gateway cannot be guaranteed recalled, pending row dropped and never retried. Blast mid-call watcher ambiguity coverage added: history-only STOP + ambiguity appearing DURING the fake gateway call cancels to outcome_unknown, never resent, zero additional gateway calls on later ticks (same recall limit documented). Proven by blast_round19 tests (away schedule/fire/mid-call under history-only STOP + ambiguity for a recipient outside the STOP identity, zero fake sends; Blast watcher mid-call ambiguity; fake senders only, test data only). Blast still LOCKED behind LITE_BLAST_FEATURE_GATE (default off); needs-browser (preview/create UI walk with token/device pair — no live browser in this context, isolated API/handler alternative executed, walk NOT claimed) + needs-live-test (real send/STOP/LID/away) owed; no activation claim. HANDOFF §53.
- fix(lite): Blast round 20 (Instinct on #290, 19:06 Cairo 2026-12-19: schedule/fire/cancel on the same pair + CI 5/5 accepted, Blast watcher accepted in fake test only, Blast stays closed) — (1) away sender bound end-to-end to the pending row's stored (connection_id, device_id) pair: SendAwayReplyText uses exact-pair resolution (ResolveDeviceExactPair, like Blast execution) with the R15 existing-chat verification KEPT (allowNewChat stays Blast-only), so a disappeared embedded device never falls back to a remote gateway/another connection holding the same storage id — the pair the device-pause watcher checked is the pair that sends, or nothing sends. (2) Pending-row delete failure no longer swallowed: migration 028 adds pending_away_replies.claimed_at; a fire claims its row atomically before any decision/send (exactly one fire wins, claim failure sends nothing), claimed rows are excluded from re-arm and refused by a second fire, boot cleanup removes claimed rows, and every delete failure surfaces as AwayReplyFailed + error — a surviving row can never reschedule or resend. (3) Previously unverified, now tested: migration 026 repair from history alone for a SINGLE narrowed pending row (025-stamped upgrade widens to the history union, finalize keeps tenant-wide + latest timing) and remote unmerged-connection STOP restore (legacy pre-027 record on a remote pair restores exact scope in both forms, pauses that remote pair after drain, embedded device unpaused). Proven by blast_round20 tests (pair substitution refused with zero embedded+remote sends, existing-chat condition kept, delete-failure surfaces + claimed row never re-armed/re-fired + boot cleanup, claim failure zero sends, remote restore; store upgrade test; fake gateways/senders, test data only). Blast still LOCKED behind LITE_BLAST_FEATURE_GATE (default off); needs-browser (preview/create UI walk with token/device pair — no live browser in this context, isolated API/handler alternative executed, walk NOT claimed) + needs-live-test (real send/STOP/LID/away) owed; no activation claim. HANDOFF §53.

- feat(lite): agent name with the message DONE (2026-12-21, owner order «كالعادة بدون لمس gowa»; backend wasla PR #292 merge 171b0389 head CI 5/5 + merge CI success, UI Gowa-Lite PR #57 merge d3960e5, pin PR #293 merge 2605c40a CI 5/5; Instinct blockers on #292 fixed in PR #294 — system poll no identity + skip keeps signature slot) — tenant policy three modes (off / internal default / customer), identity always recorded (migration 029, display-name snapshot), customer signature prefix/suffix with dedup (customer reply / agent change / 30-min silence), policy-gated one-message skip, replay/self-sign never double, snippet strip, scheduled signed at creation (D30: no Lite fire-time hook in GOWA worker), forward/poll attribution without signature, away/rating/Blast/system excluded, Blast gate untouched. D30 clean (all backend files under src/internal/lite). UI: settings card + composer preview/skip + bubble label, AR/EN, screenshots 390/1280 light/dark no overflow, npm test 1351/1351, smoke / + /health 200. No deploy/release/real numbers; live WhatsApp signature/dedup needs-live-test; Instinct review package prepared (WakilMesh), acceptance not claimed. HANDOFF §54.
- fix(lite): agent-name Instinct retest defects (2026-12-21, retest on d79b1545 03:58 Cairo: original two blockers closed, accepted scope held) — (1) duplicate-signature blocker from #294 fixed in PR #296 (merge 1be1ed93, head CI 5/5 + merge CI success): 30-min silence gap now runs from last eligible manual team activity (signed/skipped/dedup-unsigned), separate from the signature slot (owed = none signed / customer reply since last signed / agent change; skip resets silence, never consumes slot); deterministic fake-clock table (exact 0/29/31 both variants, skip-first, reply-then-skip, switch, real gap, boundary) + integration 0/29/31 backdated rows + 25 concurrent sign-once + replay; local build/vet/full internal/lite/race green. (2) stale label after saving Off fixed in Gowa-Lite PR #58 (merge ef62f3c, lint/build ok, npm test 1353/1353, no-reload regression test; behaviour-only, no new pixels) + pin rebuild PR #297 (merge aadb4a2c, CI 5/5, rebuild --check OK, smoke / + /health 200 no pairing). D30 clean, Blast locked, no deploy/release/real numbers; live WhatsApp needs-live-test; Instinct re-test package prepared (WakilMesh), acceptance not claimed. HANDOFF §54.
- feat(ui): image album grouping (2026-12-22, owner order, shape A 2×2 like CRM chosen after prototype; CRM "+45" count wrong there per owner — live evidence 108 images/3 revoked/105 live in ~28s, correct counter +102) — UI-only in Gowa-Lite PR #59 (merge 2cabd0c, lint clean, build entry 88.91kB/24.92kB gzip unchanged, npm test 1376/1376 incl. 23 grouping tests, screenshots AR/EN 390/1280 light/dark + gallery), pinned by official rebuild; inferred grouping (no album id): consecutive images, same sender/direction, ≤60s gaps, caption breaks, revoked absorbed uncounted with notices after the album, reactions/quote/edit stand alone except last, select mode un-groups, jump-to-message resolves into album, hidden images not requested before gallery opens. D30 clean (no Go/API/GOWA change), Blast locked, no live deploy (owner decision after screenshots). HANDOFF §55.
- fix(ui): album captions (2026-12-22, owner follow-up «اعمل حساب الكابشن المرسل مع الصور اثناء التجميع») — UI-only in Gowa-Lite PR #60 (merge 00bdde9, lint clean, build entry 88.91kB/24.92kB gzip unchanged, npm test 1379/1379 incl. caption first/middle/last/hidden-behind-counter, multiple captions in order, whitespace not a caption, single captioned image standalone; screenshots AR 390/1280 album-caption-*), pinned by official rebuild; captioned image joins the album wherever it sits, every caption renders under the grid in message order and album copy copies all captions; reactions/quote/edit cutting, revoked handling and select-mode un-grouping unchanged. D30 clean (no Go/API/GOWA change), Blast locked, no live deploy (coordinator deploys after report). HANDOFF §55.
- feat(ui): open-ui-inspired visual polish (2026-12-23, owner order «استخدم https://github.com/21ar/open-ui لتلميع الواجهة»; broader polish chosen with before/after screenshots before merge, merge + pin approved 2026-12-23 after screenshots, explicitly no live deploy) — UI-only in Gowa-Lite PR #61 (merge 1c2804c, 27 files, lint clean, build entry 89.02kB/24.98kB gzip vs cap 120/40, npm test 1382 pass + 1 agent-name timing flake under parallel load, 9/9 alone; 16 before/after mock-API screenshot pairs 390/1280 AR/EN light/dark in ~/workspace/wasla-open-ui-polish-screenshots/), pinned by official rebuild from clean clone (rebuild --check + check-lite-pin.sh OK). open-ui patterns only (Telegram 0291, Apple Messages 0316), no code/assets copied (no licence file in its root); unified motion/elevation tokens, press/focus feedback, anchored pop/rise + bounded stagger on floating surfaces, nav/selected-row indicators, composer lift, skeleton shimmer, reduced-motion respected; no virtualized-row/bubble entrance animation, no behaviour/API/i18n change, identity/density preserved. D30 clean (vendored dist + pin spots + docs + embed.go pin comment), Blast locked, mock data only — motion timing still needs owner eye on a running build, no live deploy. HANDOFF §56.
- release: evaluation v0.0.3 (2026-12-23, owner order «create new release», provisional name, not production-ready) — AppVersion bump PR #302 (CI 5/5, merge 86cc81c8 on c9f1c813), tag v0.0.3, Release workflow published Linux amd64/arm64/armv7/386 + Windows amd64/386 zips + checksums.txt; smoke pre-tag (/ + /health 200, bundle index-BnaAG5UY.js = pin 1c2804c, version 0.0.3, clean stop, no pairing); downloaded linux_amd64 zip checksum OK, licence files inside, binary prints 0.0.3. macOS zips missing: build-macos cancelled 3x after ~15m queued, no runner assigned (infra, not code) — re-run failed job when runner available; release notes state this. Docker workflow failed known cause (OP_SERVICE_ACCOUNT_TOKEN empty, upstream GOWA-OSS vault), no Docker image, zip assets unaffected, GHCR decision still held for final name. Blast locked/default-off, agent-name not live-tested, no live deploy. HANDOFF §57.
- feat(lite): double-click launcher + v0.0.4 (2026-12-23, owner order «الملفات اللي في release zip ليس ذاتي العمل انا اريده يعمل بالضغط مرتين») — v0.0.3 zip binary with no args printed help and exited (needs `rest` + ADMIN_PASSCODE, cwd-relative storages, no browser). New Lite-only launcher main (src/internal/lite/launcher) wraps cmd.Execute: no-arg start chdirs beside the executable, rest on 127.0.0.1:3000, generated setup passcode printed, AR/EN banner, browser auto-open on /health (--no-browser/WASLA_NO_BROWSER=1 disables), busy-port message waits for Enter; explicit subcommands pass through untouched. Release packaging renamed wasla_*/Wasla(.exe) + START-HERE.txt AR/EN. Unit tests + clean-folder Linux trial (different cwd, no .env: health/root 200, setup with printed passcode, data beside exe, restart initialized) green; real Windows double-click needs owner confirmation; evaluation, provisional name, Docker still unavailable. HANDOFF §58.
- docs: README + START-HERE double-click guide (2026-12-23, owner order after his real macOS v0.0.4 trial: Gatekeeper block + setup passcode not findable) — bilingual per-OS steps (Windows SmartScreen, macOS Done/Open Anyway or xattr+chmod once, Linux chmod), window/127.0.0.1:3000/Ctrl+C/storages, setup passcode where/why/restart-for-new/never share, unsigned evaluation limits. Docs-only D30-clean; v0.0.4 assets unchanged, START-HERE ships in next release. HANDOFF §59.
- feat(lite): chats:create permission (2026-12-24, owner order; backend only, no UI pin/deploy/release; wasla PR #306) — new catalog key after chats:write (32 total), migration 030 grants it once to every chats:write role (admin/manager/agent 32/25/12 + custom; removal never re-granted), server enforcement on first send to a never-contacted chat (text/media/link/poll/forward-target/schedule-create; 403 CHATS_CREATE_FORBIDDEN before idempotency claim), existing = cached_messages/chat_assignments/chat_sync_state row for exact (tenant,connection,device,jid) + embedded chat-storage row; Blast/away/system/reaction-edit-revoke-vote/existing-schedules exempt with reasons; embedded R15 unchanged (create still 404s on new embedded chat, write-only now 403s first). HANDOFF §60.
- chore: upstream GOWA merge v10.7.0–v10.8.0+ (2026-12-24, owner order; D31) — 15 commits 7116605a→5e18ece6 (chat reads compat, status mark-read fix, opt-in send pacing default-off, Chatwoot fixes, app-state recovery, whatsmeow/deps, WS webhook-event streaming operator surface, group private invitations, location name/address, CLI setup/doctor). Conflicts settings.go/go.mod/README resolved per §50/§52 pattern; Lite tree 0 files changed by merge; no breaking removal found; pacing paces Lite sends too if operator enables it. No deploy/release/real numbers. HANDOFF §63.
- analysis: gowa-ui v1.21.0 (2026-12-24, owner order «learn what inside and build it here» + «don't mearg it») — 5 commits since v1.20.0: WhatsApp labels manage/filter (#49), Chatwoot inbox auto-create dialog (#46), mute/unmute app-state (#50), label-IDs fix (#51), release chore. All already covered locally (per-user mute with same durations, per-user/tenant chat-lists) or explicitly deferred owner decisions from HANDOFF §50/§52 (labels sync breaks user isolation, mute sync lets one agent silence the account phone, Chatwoot UI is operator-surface F-1). Nothing built, no code/UI/text copied (no licence file), three items returned to owner with recommendations. HANDOFF §61.
- chore: pin Lite UI to be30de3 (2026-12-24, owner approval 01:43 Cairo: implement in both repos + merge after green CI, no live deploy/release) — Gowa-Lite PR #63 chats:create dialog/roles UI half of §60, backend Wasla PR #306 (708d9b79); official rebuild from clean clone at Lite@be30de3, rebuild --check + check-lite-pin.sh OK, bundle index-BkEvIUZT.js carries chats:create in vendored dist. D30 clean (vendored dist + pin spots + HANDOFF/PROGRESS only), Blast locked, no live deploy/release/pairing. HANDOFF §63.
- chore: upstream GOWA merge v10.9.0+ (2026-12-24, daily check; owner order) — 5 commits 5e18ece6→e53f3a04 (VALIDATION_ERROR unification #1096 breaking for direct GOWA API consumers only, OpenAPI error fixes #1097, presence 409 DEVICE_NOT_READY fix, v10.9.0 release, README Labs block not adopted). Conflicts settings.go/README resolved per §63 pattern; Lite tree 0 files changed by merge; Lite already uses VALIDATION_ERROR, unaffected. gowa-ui: nothing new since §61 (main 2bee8122, 2026-12-19). No deploy/release/real numbers. HANDOFF §64.
- feat(ui): landing pricing clarity (2026-12-24, owner order «استخدم https://github.com/adaptyteam/paywall-expert للتسعير وضيفة في صفحة الهبوط»; principles only — five-second clarity, billed amount prominent, trial timeline, localization, honest copy; no copied prices/benchmarks/tactics, no invented pricing/discounts/guarantees/recommended plan) — UI-only in Gowa-Lite PR #64 (merge ef0eee5, lint/build clean, entry 89.02kB/24.99kB gzip, npm test 1401/1401 incl. 7 new pricing tests, before/after mock-fixture screenshots AR 390/1280 + EN 1280 + light in ~/workspace/wasla-paywall-pricing-screenshots/), pinned by official rebuild from clean clone (rebuild --check + check-lite-pin.sh OK, bundle index-C9OOKjPc.js / landing-BhbrZ3wD.js, go build/vet/test ./internal/lite/... green). Equal-height cards + bottom CTA, centered 1–2 plan grids, Intl-formatted amount with raw currency/period, duration subline separate from limits, limits/features headings, trial strip only when loaded+enabled, selected-plan signup banner (page state only, no plan_id, trial-not-purchase), numeric comparison table ≥2 plans (390px scroll, sticky labels, RTL/LTR), 4-question code-true FAQ, a11y/reduced-motion. D30 clean (vendored dist + pin spots + docs), Blast locked, no live deploy/release; owner walkthrough owed. HANDOFF §65.
- test/fix(lite): STOP/opt-in fuzz pilot + atomic quota boundaries (2026-12-25, owner order; Dafny explicitly rejected) — PR #312 merge 17c6300f adds pure `blaststop` decision core wired into store/service, native fuzz 120s/1,984,017 exec/0 failures, 4,000 sequence + 3,000 identity property cases, SQLite conformance; no STOP-rule bug found. PR #313 merge e9dc282d fixes reproduced check-then-act races for user quota (bcrypt outside tx), last-admin/super-admin/bootstrap, device create/adopt, storage reservation, and disk declared-bytes reservation; quota property tests 20,000 cases each + local fuzz 138,726 exec total. Semantics unchanged (ordinary zero=unlimited, Blast zero=forbidden, no plan=deny). CI green both PRs. Blast locked/default-off; no deploy/release/real WhatsApp; live STOP/LID/send, owner walkthrough, Instinct retest owed. HANDOFF §66.
- test/perf(lite): isolated load/permissions test (2026-12-25, owner order; synthetic only, fake loopback gateway, Blast locked, no deploy/release) — env-gated harness (32-key permission matrix 29/29 allowed+denied + 3 conditional, 199-route gate sweep 0 violations, cross-tenant/device-grant/Blast/escalation/revocation/WS probes, signed-webhook load with 2% fuzz + 1% duplicates, exact stored-delta accounting, canary leak checks, quota/last-admin concurrency). Results: 10t/100u/10k msg 335.3/s exact; 50t/1,000u/100k msg 105.2/s 98,000/98,000 zero loss (external SIGTERM in mixed, integrity ok); 100t/10,000u seeded 34.5s, users 20,000 req 757.7/s zero unexpected/leaks, messages 528,608/1,000,000 before second external cell-restart SIGTERM (integrity ok, 518,090 cached distinct) — million stage NOT completed, both stops environmental. Bottleneck is cell disk commit latency on the single Lite SQLite connection (178/s disk vs ~1,993/s tmpfs same load; NORMAL/cache experiments no change, not adopted). Fix: webhook-secret/super-admin gateway lookups by id instead of scanning all tenants' connections every delivery (O(tenants) removed; rate unchanged on this disk). HANDOFF §67.
- perf(lite): message-ingest group commit (2026-12-25, owner order «حسّن سرعة إدخال الرسائل الأول وبعدين أعد المليون») — profiled baseline 50t/1,000u/20k on cell disk 126.8 msg/s p95 560ms; ordinary MESSAGE_RECEIVED (ID, non-STOP) now shares one SQLite transaction (savepoint per message, bounds 32/256KB, waiter cap 1024/8MB explicit 503 backpressure, ack after commit+effects, STOP barrier, execution-time tenant/expiry recheck), seq range + chat_sync touch deduped, identity/expiry lookups combined, away hook gates on business-hours enabled before suppression checks. Same-conditions rerun 227.4 msg/s (1.79x) p50 38.7/p95 516.8/p99 646.2ms, 19,600/19,600 zero loss, integrity ok. No durability weakening. HANDOFF §68.
- chore: upstream GOWA merge post-v10.9.0 (2026-12-25, daily check; owner order) — 8 commits e53f3a04→5398a663 (business-hours minutes fix #1101, privacy settings POST + MCP whatsapp:privacy opt-in scope #1102, LID/phone lookup #1103, device.qr webhook explicit-opt-in only — empty event list never receives QR codes, Lite receiver unaffected; device_jid omitted pre-pairing #1104, recording presence #1105, round video notes as_note #1106, README updates). No breaking flag/env/API removal; all GOWA operator-surface, no Lite UI added (Lite privacy read gains fields additively). Conflict README only, resolved per §63/§64 pattern; Lite tree 0 files changed by merge. gowa-ui: nothing new since §61 (main 2bee8122, 2026-12-19). Local build/vet/rebuild --check/check-lite-pin/smoke OK; local go test ./... under parallel million-rerun disk contention: 30 pkgs ok, 3 package timeouts no assertion failures, known sticker env failure only; CI fully green on merge head. No deploy/release/real numbers. HANDOFF §69.
- feat(lite): account privacy change + LID lookup backend (2026-12-25, owner order build all new GOWA in Lite) — POST privacy returns all settings, explicit accounts:privacy permission (33-key catalog, migration 031 admin-only; manager/agent/custom accounts:write gain nothing implicitly), GET LID returns lid+pn; embedded + remote gateway paths, tenancy 404 before device-grant 403, localized validation, load-permissions matrix covers the new key. D30 clean, Blast locked, no deploy/release/real numbers; UI/pin and live paired-device checks follow. HANDOFF §70.
- feat(lite): recording presence + round video notes backend (2026-12-25, owner order build all new GOWA in Lite) — POST presence start/recording/stop behind chats:write with grant + chats:create + embedded/policy checks to start and grant-only stop; send-media as_note=true video-only/no-caption, idempotency-bound, embedded AsNote + remote multipart as_note without caption. D30 clean, Blast locked, no deploy/release/real numbers; UI/pin and live paired-device checks follow. HANDOFF §71.
- feat(ui): new GOWA features UI pinned (2026-12-25, owner order) — Gowa-Lite PR #65 merge c5eeb50 (privacy editing behind accounts:privacy, LID/PN lookup mode with copy, recording-presence mic with presence-only banner + auto-stop, round video-note toggle with caption lock; AR/EN, lint clean, npm test 1414/1414), official rebuild pin, rebuild --check + check-lite-pin OK, loopback smoke /health OK + / 200 bundle index-CXcCby_R.js no pairing. D30 clean, Blast locked, no deploy/release/real numbers; live paired-device + owner walkthrough owed. HANDOFF §72.
- test(lite): million-message rerun completed (2026-12-25) — 100 tenants/10,000 users/1,000,000 attempted in 10 checkpointed chunks on one DB, 980,000/980,000 valid stored zero loss every chunk, aggregate 101.1 msg/s; cell restart mid-chunk-3 resumed exact via dedup accounting. Mixed phase first failed on harness resume defect (dead fake-gateway port), fixed PR #318/#322, rerun exact (reads 29,930 ok, sends 4,417 cached, leaks 0). Final integrity ok/FK clean/canary 0, DB ~1.30GB. HANDOFF §68.
- merge(upstream): GOWA post-v10.9.0 ad0514f6 daily check (2026-12-26, owner order) — 23 commits: scoped Device API keys (#1128, kept behind F-1 operator gate so Lite bearers never hit Basic Auth), call reliability/end-reasons (#1107), storage/send/webhook performance + v70 index drops, Docker cross-compile. Conflicts README/cli_test/rest.go resolved per §63/§64/§69 pattern; Lite tree 0 files; /gowa classified in deviceapi routes for upstream coverage test. gowa-ui 52770afc round-video-notes already in Lite (§71/§72), nothing built/copied. Local build/vet OK, tests 33 pkgs ok + known sticker env fail, rebuild/pin OK, smoke 200/200 no pairing. No deploy/release/real numbers. HANDOFF §73.
