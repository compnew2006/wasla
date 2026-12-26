<div align="center">

# Wasla

### One WhatsApp team inbox.

#### One WhatsApp number. Your whole team answering — without the chaos.

**Wasla is one team inbox for WhatsApp: one-to-one customer
chats can be claimed or assigned to a teammate and tracked until
they're closed — from your own server, in Arabic or English.
Assignment is manual by default policy — no inbound auto-routing;
replying to a pending chat can auto-claim it for the sender
(`unassigned_reply_policy=auto_claim`, the default) — and the queue
helps your team answer; it cannot guarantee that every customer
gets a reply, or gets one on time.**

[![Release](https://img.shields.io/github/v/release/compnew2006/wasla?label=release&color=25D366)](https://github.com/compnew2006/wasla/releases/tag/v0.0.2)
[![Go](https://img.shields.io/badge/Go-1.27.5-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![Platforms](https://img.shields.io/badge/platforms-Windows%20%7C%20macOS%20%7C%20Linux-blue)](#download)
[![Arabic RTL](https://img.shields.io/badge/interface-Arabic%20RTL%20%2B%20English-25D366)](#features)
[![Stars](https://img.shields.io/github/stars/compnew2006/wasla?style=social)](https://github.com/compnew2006/wasla/stargazers)

**[⬇ Download & evaluate](#download) · [✨ Features](#features) ·
[👥 Who it's for](#who-its-for) · [🚀 Quick start](#quick-start) ·
[❓ FAQ](#faq)**

⭐ **If your team shares one WhatsApp number, give it a star — it genuinely helps.**

<img src="./docs/assets/inbox-dark-ar.png" alt="Wasla team inbox — Arabic RTL, dark theme, synthetic demo data" width="100%">

<sub>The team inbox (Arabic RTL, dark). Screenshot uses synthetic demo data only —
invented names and numbers, no real chats.</sub>

</div>

---

## The problem: one number, everybody's phone, nobody's responsibility

Your customers message one WhatsApp number. Then what?

- 📱 The number lives on **one person's phone** — or worse, on everyone's
  personal phones — so chats walk out the door with whoever holds it.
- 🕳️ **Chats get lost.** A message arrives, nobody picks it up, and the
  customer waits… then buys from someone else.
- 👥 **Two people reply to the same customer** with two different answers,
  because nobody can see who is already handling the chat.
- ❓ There's **no assignment and no visibility**: who answered? Who is
  supposed to answer? Is this conversation done or still open?
- 🗂️ There's **no history and no ratings** — no notes on the customer, no
  record of how the conversation went, no way to know if they left happy.

WhatsApp itself was built for one person. Your business isn't one person.

## The solution: one team inbox for WhatsApp

**Wasla turns your WhatsApp number into a shared team inbox.**
One-to-one customer chats land in one place, where a teammate can claim
them or a manager can assign them, and they stay tracked — pending, in
progress, or closed. Group chats are handled separately and are kept
out of the customer queue (they cannot be assigned); channels and
statuses likewise sit outside the inbox. Managers see the whole queue;
agents see their work; customers just keep messaging the number they
already know.

No new app for your customers. No phone passed around the office — and
a pending queue that shows, instead of hides, the chats still waiting
for someone to pick them up. Picking them up is still up to your team:
there is no inbound auto-routing and no reply-time guarantee
(replying to a pending chat auto-claims it by default policy only
when the sender has `chats:assign` and their per-user account
restriction, if any, covers that account).

## How it works

1. **Link your number** — scan a QR code once with the WhatsApp account
   your customers already message. Add more numbers or branches the same
   way; they all land in the same inbox.
2. **Assign chats** — new one-to-one conversations wait in a pending
   queue. Claiming, assigning, or releasing a chat requires the
   `chats:assign` permission (the seeded agent, manager, and
   tenant-admin roles all hold it; a custom role without it cannot),
   and replying to a pending chat auto-claims it for the sender only
   when the sender holds that permission and their per-user account
   restriction, if any, covers that account (default `auto_claim`
   policy; configurable). Assigning a chat that is closed or already
   open under someone else additionally requires supervisor view
   (`chats:view_all`, an all-permissions role, or the tenant-admin
   role — the seeded manager and admin). There is no inbound
   auto-routing. Everyone can see who owns what, which makes
   duplicate or forgotten replies far less likely — not impossible.
3. **Answer, track, close** — reply from the inbox (always from the right
   number), leave internal notes, close the chat when it's resolved, and
   optionally ask the customer to rate the conversation 1–5.

## Features

### Stop losing customers in the queue

- 📥 **One inbox for every number** — all your linked WhatsApp accounts in
  a single inbox with a per-account filter and live updates. Each
  conversation is tied to its account, so replies always leave from the
  right number.
- 🙋 **Assignment & lifecycle** — Pending / Mine / Open / Closed tabs,
  claim, assign, close, reopen. An open one-to-one chat either has an
  owner or is visibly waiting in the pending queue for one; a closed
  chat can be unowned until reopened (reopen can claim it).
- 🕘 **Business hours & away replies** — set working-hour windows per
  number, with a delayed away reply outside them, so customers who write
  at midnight can get an automatic away message.

### Answer faster, with less typing

- ⚡ **Canned responses** — saved replies for the questions you answer
  every day, dropped into any chat in a click.
- ⏰ **Scheduled messages** — write it now, send it at the right time
  (at-least-once: a failure mid-reschedule can duplicate, never
  silently lose, a schedule — the API says so explicitly when it
  happens),
  with ownership tracked per team.
- 👥 **Groups, handled** — group management with a per-group unread badge,
  kept out of your customer queue.
- 📣 **Restricted broadcast (Blast)** — plan-gated and off by default,
  with hard daily caps, paced sending, documented opt-in per recipient
  and opt-out/stop-word enforcement. It is a controlled tool for
  messaging people who agreed to hear from you — not a bulk-spam
  sender, and not a claim of WhatsApp policy compliance: bulk
  messaging over a linked-device connection always carries ban risk.

### See what's happening — and prove it

- 📝 **Notes, history & ratings** — internal notes on chats (with edit
  history), per-user read tracking, and a post-close rating request on
  WhatsApp: the customer's first 1–5 reply within 48 hours is recorded.
- 📊 **Analytics** — a dashboard of daily counts: open and waiting
  chats, closed today, messages received/sent today, and per-agent
  assigned/closed. It does **not** measure first-response time or SLA
  compliance, so "are we answering on time?" is not a number it gives
  you today.
- 🔐 **Roles & permissions** — super-admin, tenant admin, manager, and
  agent roles, plus custom roles with a permission matrix and per-user
  restriction to specific accounts. That restriction is enforced for
  assignment eligibility (who a chat can be assigned to, and the
  assignable-agents list), self-claim/auto-claim/reopen-claim, the
  groups list, and analytics scoping — it does **not** filter the
  chat list itself (see the FAQ below). Agents **without** `chats:view_all`
  (supervisor view) don't even see message snippets for chats that
  aren't assigned to them; supervisors and tenant admins do.

### Connect it to the rest of your work

- 🔌 **REST API, webhooks & MCP** — automate sends, receive events in your
  own systems, and let AI tools work with your inbox through the built-in
  MCP server. A Chatwoot integration is included too.
- 🌍 **Arabic-first, English included** — full RTL Arabic interface with an
  English LTR mode, dark and light themes.
- 💾 **Automatic backups** — integrity-checked backups at boot, every
  6 hours, and before migrations, with pruning.

## Who it's for

| You are… | What changes |
| --- | --- |
| 🎧 **A support or sales team** sharing one number | Chats can have a named owner; the pending queue is visible; duplicate and forgotten replies get much rarer. |
| 🏥 **A clinic or practice** | Reception answers from one inbox instead of a personal phone; chats are assigned, noted, and rated after closing. |
| 🛍️ **A shop or online seller** | Orders and questions stop getting buried; canned replies and scheduled messages handle the repetitive parts. |
| 🏢 **A multi-branch business** | One number per branch, one inbox for all of them — with per-user assignment and claiming restricted to the branches they serve. |
| 🤝 **An agency** running WhatsApp for clients | Each client is an isolated tenant with its own users, numbers, plan, and quota — see below. |

## Built to run as a service — or just for your own team

Wasla is **multi-tenant from day one**, so the same installation
that serves your team today can serve your customers tomorrow:

- 🏢 **Isolated tenants** — each tenant has its own users, numbers, chats,
  and data. Cross-tenant access returns 404, never a peek at someone
  else's inbox.
- 🎛️ **Plans, quotas & expiry** — per-tenant limits on devices, users, and
  media storage, with plan expiry that locks a tenant out while keeping
  its data. The platform owner assigns plans manually; there is no
  built-in billing. Plan limits are **soft/advisory guardrails, not
  billing-grade hard caps**: they are checked when a device, user, or
  upload is created, so simultaneous creates can overshoot a limit,
  and `0` means unlimited. Treat them as plan shaping for trusted
  tenants, not as a meter you can invoice against.
- 🗑️ **Deleted-message media** — a deleted-for-everyone message stays
  visible (marked) to viewers who could already see it, and its media
  remains downloadable by those authorized viewers on the embedded
  device. On a **remote gateway** device this retention is
  gateway-bound: if the gateway drops the message row, its media can
  no longer be fetched through Wasla (known residual, not hidden).
- 🚧 **Trial signup: built, not yet released** — plan display fields, trial
  settings, and the public plans/trial/signup API are merged
  (PR #76, PR #78, PR #83), and the public **landing + signup page**
  (Arabic/English, dark/light, pricing from the plans you configure)
  is built and merged, but is **not in v0.0.2**, with no guaranteed
  date or contents for a future release until that release is
  actually cut. Until then, you evaluate by downloading
  the release below — no hosted trial is live yet.

## Self-hosted. One binary. Your data stays yours.

No stack to stitch together, no cloud account, no per-seat SaaS bill
decided by someone else. Wasla ships as **a single executable** for
Windows, macOS, and Linux: download, unzip, run it bound to loopback
(`rest --host 127.0.0.1`, see [Quick start](#quick-start)), open
`http://localhost:3000`. Your chats, users, and backups live in SQLite
files **on your disk**, and there is no vendor cloud or telemetry
endpoint in the software. That is not "nothing leaves the machine":
messages travel through WhatsApp's own servers (that is how WhatsApp
works), webhooks and the optional Chatwoot integration send data to
the URLs **you** configure, an external gateway you connect receives
what you route through it, and the `/gowa` dashboard asset is
downloaded from GitHub by default (`APP_UI_AUTO_UPDATE`).

> [!NOTE]
> **Honest status:** v0.0.2 is published and downloadable for evaluation.
> This is young software, verified by CI and synthetic-data QA; pairing a
> real number end-to-end through the full inbox flow is still part of
> final verification, and the project has not deployed it live. Evaluate
> first, back up your data, and pin the version you tested. Details in
> [Project status](#project-status).

## FAQ

**Do my customers need a new app or a new number?**
No. They keep messaging your existing WhatsApp number exactly as before.
Only your team's side changes: instead of one phone, everyone works from
the shared inbox.

**Can we use more than one number or branch?**
Yes. Link several accounts and they share one inbox with a per-account
filter; each reply automatically leaves from the number the customer
wrote to. You can also restrict each teammate to specific accounts:
the restriction governs who chats can be assigned to (and the
assignable-agents list), self-claim/auto-claim/reopen-claim, the
groups list, and analytics scoping. It does not filter the chat
list itself — see the next question.

**Can everyone see every chat?**
The chat list itself is tenant-scoped, not filtered per teammate by
account: anyone with `chats:read` can list the rows (name, time,
unread count) for the tenant's accounts. What protects the content
is snippet redaction, not account filtering — message snippets are
hidden from agents **without** supervisor view (`chats:view_all`, an
all-permissions role, or the tenant-admin role) for chats that
aren't assigned to them. Supervisors see all snippets in that list;
an ordinary agent sees the full snippet only for their own open
assigned chats.

**How do we know a customer was actually answered — and happy?**
Chats move through Pending → Open → Closed and can carry a named owner,
internal notes keep the context, analytics show daily team activity
counts (not first-response time), and after closing
you can ask the customer for a 1–5 rating on WhatsApp.

**Where does our data live?**
On your machine: SQLite databases and media under `storages/`, backups in
`<db dir>/backups/`. Messages travel through WhatsApp itself, and
webhooks go only to URLs you configure.

**Do I need Docker, Node, or a database server?**
No. The release binary is self-contained. Docker Compose is offered as an
alternative for servers.

**Is there a free trial?**
You can download the official release and evaluate it today. The trial
signup (plans/trial/signup API plus the public landing page) is built
and merged, but is not in v0.0.2, with no guaranteed date or contents
for a future release until that release is actually cut; no hosted
trial is live yet.
Production or commercial use needs a written
licence — see [Licence & credits](#licence--credits) at the bottom.

**Will my WhatsApp number get banned?**
Honest answer: it's possible. This project is **unofficial and not
affiliated with WhatsApp**; it uses the WhatsApp Web multi-device
protocol, which WhatsApp does not support for third-party automation.
Bulk, unsolicited, or spam-like messaging puts a number at real risk of
restriction or ban, and no tool can promise otherwise. Use a dedicated
number, message people who expect to hear from you, keep volumes human,
and use the official WhatsApp Business Platform when you need a
supported, production-grade integration.

---

<div align="center">

### Stop passing the phone around.

**[⬇ Download v0.0.2 and evaluate it](#download)** ·
**[🚀 Quick start](#quick-start)** ·
⭐ **[Star the repo](https://github.com/compnew2006/wasla)**

Trial signup is built and merged — API and landing page — but is not
in v0.0.2, with no guaranteed date or contents for a future release
until that release is actually cut. Star or watch the repo to catch
it when it lands.

</div>

---

# Technical reference

Everything below is the install, configuration, and operations detail
behind the product above.

## Download

Latest release: **[v0.0.4](https://github.com/compnew2006/wasla/releases/tag/v0.0.4)**
— platform zips (Windows, macOS, Linux × amd64/arm64 and more) plus
checksum files. Downloading and running the official release binaries is
permitted **for evaluation** (see [Licence & credits](#licence--credits)).

## Quick start

**1. Download and unzip** the zip for your OS from the
[v0.0.4 release](https://github.com/compnew2006/wasla/releases/tag/v0.0.4)
into its own folder (Linux amd64 shown):

```bash
curl -LO https://github.com/compnew2006/wasla/releases/download/v0.0.4/wasla_0.0.4_linux_amd64.zip
curl -LO https://github.com/compnew2006/wasla/releases/download/v0.0.4/checksums.txt
sha256sum --check --ignore-missing checksums.txt
unzip wasla_0.0.4_linux_amd64.zip
```

macOS artifacts are verified against `checksums-macos.txt` instead of
`checksums.txt`.

**2. Double-click `Wasla`** (`Wasla.exe` on Windows). It starts on
`127.0.0.1:3000`, stores data next to the executable, prints a first-run
setup passcode in its window, and opens your browser at
[http://127.0.0.1:3000](http://127.0.0.1:3000). Keep that window open;
stop with Ctrl+C or by closing it. See `START-HERE.txt` in the zip.

#### Double-click start, per OS

This is an **evaluation build under the provisional name "Wasla"**, and
it is **not code-signed or notarized yet** — Windows and macOS will warn
about an unknown publisher/developer the first time. That warning is
expected for now; code signing (Windows) and signing + notarization
(macOS) are planned for later. The steps below are the one-time way past
each warning.

- **Windows:** unzip into its own folder, then double-click
  `Wasla.exe`. If SmartScreen says Windows protected your PC / unknown
  publisher, choose **More info**, then **Run anyway**.
- **macOS (Apple Silicon `darwin_arm64`, Intel `darwin_amd64`):** unzip
  into its own folder, then double-click `Wasla`. Because the build is
  unsigned and not notarized, macOS will block it the first time
  ("Apple could not verify Wasla is free of malware"). Click **Done** —
  **not** "Move to Trash" — then open **System Settings → Privacy &
  Security**, scroll down, and click **Open Anyway** next to the Wasla
  message (enter your Mac password if asked), then double-click `Wasla`
  again. Terminal alternative, once, from inside the folder:
  `xattr -d com.apple.quarantine Wasla` and `chmod +x Wasla`, then
  double-click `Wasla` or run `./Wasla`.
- **Linux:** unzip into its own folder, then `chmod +x Wasla` once and
  run `./Wasla` (double-clicking also works in most file managers once
  the file is executable).

Whichever OS: keep the black window open while Wasla runs, the browser
opens at [http://127.0.0.1:3000](http://127.0.0.1:3000), stop with
**Ctrl+C** in that window or by closing it, and your data lives in the
`storages/` folder next to the executable — keep the folder together,
moving it moves your data with it.

#### The setup passcode — where it is and what it is for

On first run, the black window prints a **setup passcode** in the banner
at the very top of the window, before the startup log lines. Type it
into the **Setup Passcode** field on the setup screen to create the
super-admin account.

- Can't see it? It scrolled past: scroll to the top of the black
  window, or search it (`Cmd+F` on macOS) for `رمز` / `Setup`.
- Lost it? Stop Wasla (Ctrl+C), start it again, and a **new** passcode
  is printed — use the new one.
- Why it exists: on first run, whoever opens the setup page first could
  create the super-admin account. The passcode proves the person doing
  the setup is the same person who started Wasla on that computer, not
  just anyone who reached the address. Never share it or send it to
  anyone.

#### التشغيل بالضغط مرتين — شرح بالعربي

دي **نسخة تقييم واسم «Wasla» مؤقت**، والملف **مش موقّع رقميًا ولا
موثّق من Apple لسه**، فويندوز وماك هيحذّروا أول مرة من ناشر/مطوّر غير
معروف. التحذير ده متوقع دلوقتي، والتوقيع والتوثيق مخططين بعدين. الخطوات
دي هي طريقة تجاوز التحذير مرة واحدة:

- **ويندوز:** فك الـzip في مجلد لوحده، واضغط مرتين على `Wasla.exe`.
  لو SmartScreen حذّرك، اختار **More info** وبعدين **Run anyway**.
- **ماك (Apple Silicon ‏`darwin_arm64`، وIntel ‏`darwin_amd64`):** فك
  الـzip في مجلد لوحده، واضغط مرتين على `Wasla`. لأن البناء غير موقّع
  وغير موثّق، ماك هيمنعه أول مرة. اضغط **Done** — **مش** Move to
  Trash — وبعدين افتح **System Settings ← Privacy & Security** وانزل
  لتحت واضغط **Open Anyway** جنب رسالة Wasla (واكتب كلمة مرور الماك لو
  طلبها)، وارجع اضغط مرتين على `Wasla`. أو من Terminal مرة واحدة من
  جوه المجلد: `xattr -d com.apple.quarantine Wasla` وبعدين
  `chmod +x Wasla`، وبعدها ضغطتين أو `./Wasla`.
- **لينكس:** فك الـzip في مجلد لوحده، واعمل `chmod +x Wasla` مرة
  واحدة وشغّل `./Wasla`.

في كل الأنظمة: سيب النافذة السودا مفتوحة طول ما البرنامج شغال،
المتصفح بيفتح على http://127.0.0.1:3000، والإيقاف بـ**Ctrl+C** في
النافذة أو قفلها، وبياناتك في مجلد `storages` جنب الملف — خلي المجلد
كله مع بعضه، نقل المجلد بينقل بياناتك معاه.

**رمز الإعداد:** أول تشغيل، النافذة السودا بتطبع **رمز إعداد** في
البانر اللي في أول النافذة، قبل سطور التشغيل. اكتبه في خانة
**Setup Passcode** في شاشة الإعداد عشان تعمل حساب المسؤول العام. لو
مش شايفه، اطلع لفوق في النافذة أو ابحث فيها (`Cmd+F` في ماك) عن
«رمز» أو `Setup`. ولو ضاع، وقّف البرنامج بـCtrl+C وشغّله تاني
هيظهر **رمز جديد** واستخدمه. فايدته: أول مرة، أي حد يفتح صفحة الإعداد
يقدر يعمل حساب المسؤول، فالرمز بيثبت إن اللي بيظبط البرنامج هو نفس
الشخص اللي شغّله على الجهاز، مش أي حد وصل للرابط. ما تشاركش الرمز
ولا تبعته لحد.

Server/headless use is unchanged — explicit arguments pass through
untouched, and `--no-browser` (or `WASLA_NO_BROWSER=1`) only disables
the browser opening in double-click mode:

```bash
ADMIN_PASSCODE=choose-a-setup-passcode ./Wasla rest --host 127.0.0.1
```

With an explicit `rest` command, `ADMIN_PASSCODE` is **required** for
first-run setup: without it setup is disabled (`SETUP_DISABLED`) and no
super-admin can be created. Double-click mode generates and prints one
when the variable is unset.

The default bind is `0.0.0.0:3000`. By default only the Lite surface
is served (inbox, `/api`, ticket `/ws`), gated by Lite session auth —
no `APP_BASIC_AUTH` needed. The parallel GOWA surface (device REST,
MCP at `/mcp`, the original dashboard at `/gowa`, host `/ws`,
`/statics`) is **not mounted** unless you opt in with
`LITE_GOWA_SURFACE=operator`: it is guarded only by the single shared
`APP_BASIC_AUTH` credential with no tenant isolation, so on a hosted
multi-tenant deployment it would bypass Lite tenancy. With the opt-in
(single-tenant / trusted network only), a boot guard again refuses a
non-loopback bind with no `APP_BASIC_AUTH` (unless
`APP_ALLOW_UNAUTHENTICATED=true` behind an authenticating reverse
proxy). See [Before you expose it](#before-you-expose-it).

> **Migration:** deployments that relied on the GOWA REST API, MCP,
> gowa-ui at `/gowa`, or `/statics` next to Lite must now set
> `LITE_GOWA_SURFACE=operator` (and keep `APP_BASIC_AUTH` set) —
> otherwise those routes answer 404 and the shared Basic Auth prompt
> in front of the Lite UI disappears. Lite itself is unaffected.

**3. Open [http://localhost:3000](http://localhost:3000)** and do the
first-run setup:

1. Enter the setup passcode (in double-click mode, the one printed in
   the banner at the top of the black window — see
   [The setup passcode](#the-setup-passcode--where-it-is-and-what-it-is-for)
   above; with an explicit `rest` command, the `ADMIN_PASSCODE` you
   started with — setup is disabled without one).
2. Create the first **super-admin** (platform owner — it manages plans and
   tenants, and by design cannot open tenant inboxes).
3. As super-admin, create a **plan**, then a **tenant** with its first
   tenant admin.
4. Log in as the tenant admin, add an account, and **scan the QR code**
   with WhatsApp on the phone you want to link.

That's it — the inbox at `/`, the Lite API under `/api`, and the live
WebSocket at `/ws` are served by that one process (plus the GOWA
surface above, only with the operator opt-in).

### From source — authorized users only

> [!IMPORTANT]
> Building from source or with Docker produces the combined binary,
> which embeds the proprietary Lite UI. Those paths are for users
> authorized under the UI licence (a written commercial licence, or
> the project owner/contributors acting for the owner) — they are
> **not** an open alternative to the release download. Everyone else:
> evaluate with the official release binaries above. See
> [Licence & credits](#licence--credits).

Requires Go 1.27.5+ (upstream `src/go.mod`). FFmpeg and libwebp tools are used for media processing
(Debian/Ubuntu: `sudo apt install ffmpeg webp`). Node.js/npm are only
needed when rebuilding the vendored Lite UI from its source.

```bash
git clone https://github.com/compnew2006/wasla.git
cd wasla/src
go build -o whatsapp .
./whatsapp rest --host 127.0.0.1
```

### With Docker — authorized users only

Same licence note as above: the image embeds the proprietary UI.

```bash
git clone https://github.com/compnew2006/wasla.git
cd wasla
cp src/.env.example src/.env   # MUST edit: replace the example APP_BASIC_AUTH values
docker compose up -d --build
```

The image builds the same unified binary from `src/` (the vendored Lite UI
is compiled in) and persists `storages/` and `statics/` as volumes.
Compose publishes port 3000 on all interfaces. The Lite surface is
gated by Lite session auth; if you opt in to the GOWA surface
(`LITE_GOWA_SURFACE=operator`), set real `APP_BASIC_AUTH` credentials
in `src/.env` first — the example values in `.env.example` are public.

### Before you expose it

- The server binds `0.0.0.0:3000` by default (`APP_PORT`, `APP_HOST`, or
  `--host`/`--port`). The GOWA surface is off by default (see Quick
  start); with `LITE_GOWA_SURFACE=operator`, a non-loopback bind
  requires `APP_BASIC_AUTH` (`user:pass`, comma-separated) or
  `APP_ALLOW_UNAUTHENTICATED=true` behind an authenticating reverse
  proxy, and every holder of that shared credential can reach every
  device — never enable it on a tenant-reachable deployment.
- Behind a reverse proxy, leave `APP_TRUSTED_PROXIES` empty (the safe
  default: no forwarded header is trusted) unless the proxy must pass the
  public host and client IP: then set only the proxy's own range
  (e.g. `172.16.0.0/12`). From a trusted range, `X-Forwarded-For` becomes
  the client IP (the login/setup identity) and `X-Forwarded-Host` becomes
  the request host the CSRF origin guards check, so the proxy **must**
  overwrite any client-supplied copies of both headers. Never `0.0.0.0/0`
  or `::/0` unless the proxy strips the client headers.
- `ADMIN_PASSCODE` is required for the first-run bootstrap: the setup
  screen always asks for the "Setup Passcode", and with no passcode
  configured setup is disabled (`SETUP_DISABLED`). Clear it once a
  super-admin exists (it is inert after that).
- `./whatsapp --help` lists all flags.

## Architecture

```text
┌──────────────────────────────────────────────────────────────┐
│                          Wasla (one Go binary)               │
│                                                              │
│  /            Gowa-Lite inbox UI (embedded, go:embed)        │
│  /api         Lite JSON API   (/api/admin = super-admin)     │
│  /ws          Lite live WebSocket                            │
│  /gowa        Original GOWA dashboard                        │
│  /mcp         MCP server (optional OAuth 2.1)                │
│  REST routes  GOWA WhatsApp API (devices, chats, sends, …)   │
│  /health      Public health check                            │
│                                                              │
│  Lite layer   src/internal/lite/{store,service,handler,ws,   │
│               jobs,ui} — all new code lives here             │
│  Gateway      upstream GOWA on whatsmeow (multi-device)      │
└───────────────┬──────────────────────────┬───────────────────┘
                │                          │
     storages/gowa-lite.db        storages/whatsapp.db
     (tenants, users, chats       (GOWA sessions + chat
      metadata, plans, …)          storage; Postgres via
                                   DB_URI also supported)
```

- One Go module (upstream module path
  `github.com/aldinokemal/go-whatsapp-web-multidevice`). Upstream GOWA
  files are not modified (rule D30; the one approved exception is the
  small media-download quota hook for `disk_quota_bytes`), which keeps
  upstream merges possible.
- Two databases: GOWA's `whatsapp.db` (`DB_URI`, SQLite by default,
  Postgres supported) and the Lite `gowa-lite.db` (SQLite, default
  `storages/gowa-lite.db`, override with `LITE_DB_PATH`). Lite never
  writes to `whatsapp.db`.
- Tenancy: tenant-owned Lite tables carry `tenant_id` and tenant
  queries are tenant-scoped; cross-tenant access returns 404 (not
  403). Platform-level tables are the exception by design — `plans`,
  `tenants` themselves, the singleton `platform_trial_settings`, and
  `roles.tenant_id` is nullable: NULL only for the seeded shared
  roles; custom roles are tenant-owned and managed by that tenant's
  users (not the platform super-admin exclusively), and
  `role_permissions` follow their role.
- Authentication: session login; first-run bootstrap creates the
  super-admin, always gated by `ADMIN_PASSCODE` (setup is disabled
  when none is configured).
  `GET /api/auth/status` reports `initialized` and `setup_available`
  separately. The super-admin is limited to `/api/admin`; tenant routes
  reject it by design.
- The Lite UI is vendored into `src/internal/lite/ui/dist/` with
  `go:embed`, built from the Gowa-Lite commit pinned in
  `scripts/rebuild-lite-ui.sh` (currently `c5eeb50`). Edit the Gowa-Lite
  source and re-vendor with the script; never patch the built assets.
- `AppVersion` is `v0.0.2`.

## Project status

Verified against the repository and GitHub on 2026-12-13:

- ✅ **[v0.0.2](https://github.com/compnew2006/wasla/releases/tag/v0.0.2)
  is published** (8 platform zips + 2 checksum files; the UI licence file
  is inside the release archives).
- ✅ **Upstream GOWA v10 is merged** (PR #64) — see the
  [v10 notes](#upstream-gowa-v10-notes) below before upgrading API
  consumers.
- ✅ Core build queue (PR0–PR27) and external-audit fixes through L-33 are
  merged. An internal scenario-testing round scored **593/602**; the
  remaining cases are documented limits, not hidden surprises.
- ✅ Restore-orphan device recovery (PR #72), adopting a pre-existing
  device on an external gateway (PR #74, backend/API — no UI yet), and
  the forward-into-pending policy pin (PR #75) are merged. Adoption is
  **not in v0.0.2**; it is planned for the next release, with no
  guaranteed date or contents until that release is actually cut.
- 🚧 **Landing page + trial signup: built, awaiting release** (plan display
  fields and trial settings merged in PR #76; the public
  plans/trial/signup API merged in PR #78; admin UI in PR #83; the
  public landing + signup page is built and merged, but is not in
  v0.0.2, with no guaranteed date or contents for a future release
  until that release is actually cut). The public
  API routes need no Lite session and are anonymously reachable by
  design (the GOWA surface and its shared Basic Auth gate are off by
  default; see Quick start).
- ⚠️ Honest limits: verification so far is GitHub CI plus local QA with
  synthetic data. Real WhatsApp protocol behavior (pairing, sync,
  send/receive) runs on the upstream GOWA/whatsmeow engine; end-to-end
  pairing of a real number through the unified Lite flow is still part of
  final verification. The unified binary has not been deployed live by
  the project (project rule: no live deploy without a separate explicit
  owner decision).

**Known limitations at this revision**

- Statuses and Channels **are** implemented in the Go backend:
  `GET /api/misc/statuses` (status list, `misc:status.read`) and the
  channel list + directory (`GET /api/devices/:deviceId/newsletters`
  and `.../newsletters/directory`, `misc:channels.manage`). The
  remaining gap is narrower: channel follow/unfollow, channel
  info/messages, and live-updates subroutes are not registered in the
  Lite API and answer 404 to authenticated callers (unauthenticated
  requests get 401 first).
- Group, channel, and status rows are excluded from the inbox
  entirely, and the exclusion is applied while paging each source to
  exhaustion (embedded pages of 1,000, remote gateway pages of 100),
  so excluded rows cannot crowd older one-to-one chats out of a page;
  totals and tab counts are computed from the one-to-one chats
  actually seen, never from a gateway-reported total.
- `APP_BASE_PATH` must stay empty in any deployment that includes the Lite
  UI (see [Configuration](#configuration); L-21). This is a Lite-layer
  defect, not a design choice: the embedded UI is built for the absolute
  root, so any non-empty base path breaks Lite completely. Owner-confirmed
  constraint (2026-12-14, L-21): no subpath support for now; startup logs a
  loud WARNING when it is set. Not a permanent design decision — the
  constraint lifts once the UI becomes base-path aware.
- `storage_quota_bytes` counts only media successfully sent from Lite and
  never decrements; inbound media is capped separately by
  `disk_quota_bytes`. A separate 20 MiB per-file cap applies to media sent
  from Lite (`MaxMediaUploadBytes`).
- Plan limits are soft/advisory by design (owner decision): the
  device/user checks are check-then-create without a lock, so
  concurrent creates can exceed a plan limit, and a limit of `0`
  means unlimited — in the admin UI an empty limit field is rejected
  rather than silently saved as `0`/unlimited. Do not sell these
  limits as hard, billing-grade caps.

The live ledger is [HANDOFF.md](./HANDOFF.md) (Arabic) and the full build
history is [PROGRESS.md](./PROGRESS.md).

## Configuration

Lite-specific environment variables (documented in
[src/.env.example](./src/.env.example), but read from the process
environment only — the `.env` file is loaded through Viper and does not
populate the process environment, so set these in the shell or the
container environment, e.g. Docker `env_file`):

| Variable | Default | Purpose |
| --- | --- | --- |
| `ADMIN_PASSCODE` | (empty) | Setup passcode, always required by first-run bootstrap; setup is disabled while empty. |
| `LITE_DB_PATH` | `storages/gowa-lite.db` | Path of the Lite SQLite database. |
| `LITE_DEDUP_DIR` | media storage dir | Directory the media dedup job scans. |
| `LITE_DEDUP_DRY_RUN` | `false` | `true` makes the dedup job report instead of change. |
| `GOWA_URL` / `GOWA_USERNAME` / `GOWA_PASSWORD` | (empty) | Default external GOWA gateway connection (the embedded connection needs none). |
| `GOWA_SETTINGS_SECRET` | (auto-generated key file) | Secret for encrypting stored gateway credentials. When set it is never copied into backups — restoring encrypted credentials needs the same secret. Changing it does not re-encrypt stored credentials: Lite still starts, but decrypting credentials stored under the old secret fails with an explicit error until the original secret is restored. |
| `BLOCK_PRIVATE_GOWA_URL` | `true` | Blocks private-network and loopback gateway URLs (including hostnames that resolve to them, and redirects into them); set `false` to allow any private target. Metadata/link-local targets stay blocked either way. |
| `GOWA_URL_ALLOWLIST` | (empty) | Operator allowlist: comma-separated literal IPs admitted as private/loopback gateway targets (e.g. `127.0.0.1` for a gateway on the same host). Hostnames are not accepted. **Per-IP, not per-port or per-tenant:** admitting an IP admits every port on it for every tenant — e.g. allowlisting `127.0.0.1` lets any tenant reach any loopback service on the host, directly or via a redirect to that IP. Only allowlist IPs whose every reachable port you are willing to expose to all tenants. |

> [!WARNING]
> **Migration (SSRF guard):** existing stored gateway connections that
> point at private-network or loopback addresses will fail validation
> after upgrading, until the operator either allowlists the gateway's
> literal IP (`GOWA_URL_ALLOWLIST=<IP>`, e.g. `GOWA_URL_ALLOWLIST=127.0.0.1`)
> or disables the guard entirely (`BLOCK_PRIVATE_GOWA_URL=false`).
> Public gateway URLs are unaffected.

> [!WARNING]
> **`APP_BASE_PATH` must stay empty** in any deployment that includes the
> Lite UI (L-21): the embedded Lite UI is built for the absolute root
> (`/assets/*`, `/api`, `/ws`), so a non-empty base path breaks Lite
> completely (every API call 404s). This is a defect in the Lite layer,
> not a permanent design decision; the constraint lifts once the UI
> becomes base-path aware.

Everything else uses the upstream GOWA variables in
[src/.env.example](./src/.env.example): `APP_PORT`, `APP_HOST`,
`APP_DEBUG`, `APP_BASIC_AUTH`, `LITE_GOWA_SURFACE`, `APP_BASE_PATH` (must stay empty, see
above), `APP_TRUSTED_ORIGINS`, `APP_TRUSTED_PROXIES`, `DB_URI`,
`WHATSAPP_WEBHOOK`, `WHATSAPP_WEBHOOK_SECRET`,
`WHATSAPP_AUTO_DOWNLOAD_MEDIA`, `MCP_ENABLED`, `CHATWOOT_*`, and the
`APP_UI_*` dashboard settings (these now control the dashboard at
`/gowa`). The full documented list is in the
[upstream README](https://github.com/aldinokemal/go-whatsapp-web-multidevice#configuration).

### Upstream GOWA v10 notes

The embedded gateway tracks upstream GOWA v10 (see the
[v10 migration guide](./docs/migrasi-v10.md) and the upstream
[documentation](https://docs.gowaoss.dev/)). For direct GOWA API consumers
this changes behavior; the Lite dashboard and `/api` are unaffected except
where noted:

- Device lifecycle lives only under `/devices/:device_id/...`. The old
  `/app/login`, `/app/login-with-code`, `/app/logout`, `/app/reconnect`,
  `/app/status`, and `/app/devices` routes are removed (`/app` keeps
  `/app/info` and `/app/metrics`); passkey pairing moved to
  `/devices/:device_id/passkey`. If you pin the gowa-ui dashboard served
  at `/gowa`, use gowa-ui v1.14.0 or later.
- List endpoints return `{data, pagination: {limit, offset, total}}`.
  Chats, chat messages, schedules, and call logs return 25 items by
  default and reject `limit=0` or `limit>100`; lists v9 returned whole
  (groups, participants, contacts, blocklist, followed channels, devices,
  Chatwoot configs) still return every item unless `limit` is set.
  Malformed `limit`/`offset` values are rejected instead of ignored.
- Webhook `device_id` is now the device ID REST uses (`X-Device-Id`,
  `/devices/:device_id`); the account JID moved to `device_jid` and
  `session_id` is removed. Consumers that read `device_id` as a JID must
  switch to `device_jid` — nothing fails loudly. Every webhook carries a
  top-level `timestamp`. New `device.paired`, `device.connected`,
  `device.disconnected`, `call.accept`, `call.reject`, and
  `call.terminate` events reach webhooks whose event list is empty (all
  events), and `group.info` reports every group setting change in
  `changes`. Delivery is per-URL parallel with configurable retries
  (`WHATSAPP_WEBHOOK_MAX_ATTEMPTS`, `_TIMEOUT`,
  `_HEADERS`); a device `webhook_url` may list several comma-separated
  `http(s)` URLs, its credentials are write-only, and `PATCH` preserves
  omitted fields. `WHATSAPP_WEBHOOK_INCLUDE_OUTGOING=true` also sends
  API-sent messages as `message` events with `source: "api"` (default
  off; leave it off on any gateway connected to Lite — Lite already
  records its own sends, so the echo would double-report them).
- `WHATSAPP_CHAT_STORAGE` is removed: chat storage is always on. The
  variable is no longer read; delete it from existing `.env` files.
- A remote gateway connected to Lite should run v10: group operations
  require it, and a v9 remote gateway's groups are unsupported. Devices,
  chats, and webhooks still decode both the v9 and v10 shapes, so a v9
  gateway connects and chats normally — only its groups do not work.
- MCP OAuth tokens carry explicit permissions (`whatsapp:read`,
  `whatsapp:send`, `whatsapp:manage`, `whatsapp:delete`,
  `whatsapp:session`) and an optional device allow-list, chosen on a
  consent page after sign-in. Pre-v10 grants are revoked, so OAuth
  clients authorize again. Basic Auth keeps full access.
- `GET /group/info` returns a snake_case summary (`participant_count`,
  `admin_count`, `is_locked`, …) without the member roster; use
  `/group/participants` for members. `GET /user/info` device entries use
  lowercase keys.
- `GET /devices` may omit `jid` (empty) for a registry/unpaired
  slot that has no WhatsApp identity yet — use the device `id` as
  the identity until the slot pairs and reports a JID. This is a
  known GOWA-surface limit (L-13, owner decision 2026-12-14:
  Lite-side only, no GOWA change); the Lite dashboard and `/api`
  never use an empty JID as identity — they fall back to the slot/
  gateway id and render `jid` as absent/`null`.
- New in v10: per-device proxy (`PUT/GET /devices/:device_id/proxy`,
  `POST /devices/:device_id/proxy/check`, `proxy_url` on device create),
  Prometheus metrics at `GET /metrics` (Basic Auth), and idempotent sends
  via the `Idempotency-Key` header. An unavailable device returns
  `409 DEVICE_NOT_READY`, and a duplicate device ID returns `409`.
- Upstream v10.1–v10.3 (merged 2026-12-14, upstream `b19cf40`) adds, on
  the GOWA surface only (still off by default with Lite — see
  `LITE_GOWA_SURFACE`): optional Basic Auth for stored files
  (`APP_STATICS_REQUIRE_AUTH`, requires `APP_BASIC_AUTH`), opt-in
  experimental voice calls (`WHATSAPP_VOIP_ENABLED`, off by default),
  device-scoped CSV Blast sends (`/send/blasts`), PostgreSQL storage
  for GOWA data/queues/MCP OAuth via `DB_URI` (fresh installs; existing
  SQLite data is kept, switching does not copy it), community group
  mentions on webhooks (`group_mentions`), and optional participants
  in joined-group lists. The Lite dashboard and `/api` do not use these
  routes; Lite data stays in its own SQLite store.
- Upstream v10.4–v10.5 (merged 2026-12-16, upstream `23b6267`):
  - **Breaking:** `--webhook-retry-delay` is removed and
    `WHATSAPP_WEBHOOK_RETRY_DELAY` is ignored — webhook retries now use
    equal jitter (0.5–1s, doubling to 30–60s). Delete the variable from
    existing `.env` files; `WHATSAPP_WEBHOOK_MAX_ATTEMPTS` and
    `WHATSAPP_WEBHOOK_TIMEOUT` still apply. Lite's own webhook receiver
    never read the removed variable.
  - Optional S3-compatible storage for **downloaded** media
    (`MEDIA_STORAGE=s3` plus `S3_BUCKET`, `S3_REGION`, `S3_ENDPOINT`,
    `S3_FORCE_PATH_STYLE`, `S3_PREFIX`, `S3_ACCESS_KEY_ID`,
    `S3_SECRET_ACCESS_KEY`, `S3_SESSION_TOKEN`; see
    [docs/media-storage.md](./docs/media-storage.md)). Default stays
    `local`. With Lite, the per-tenant storage-quota guard still runs
    before the download and stored bytes are recorded in the tenant
    media inventory whether they land on local disk or in the bucket,
    so S3 does not bypass tenant storage limits; it only moves where
    the bytes live. Media is still served through Lite's
    session-gated `/api/unified/media/*` in the dashboard.
  - Chatwoot per-device inbox auto-create (`auto_create` without
    `inbox_id`, needs `CHATWOOT_WEBHOOK_URL` + an administrator token)
    is an operator/GOWA-surface feature: with Lite on, the GOWA surface
    (including Chatwoot config routes) is off by default, so this is
    reachable only under `LITE_GOWA_SURFACE=operator`. No Lite
    dashboard surface is added for it.
  - New GOWA messaging/account controls — poll votes
    (`POST /message/:id/poll-vote`), chat deletion
    (`POST /chat/:jid/delete`), profile About (`POST /user/about`),
    group member-add mode and join approval
    (`POST /group/member-add-mode`, `POST /group/join-approval`),
    custom link previews and status styles on sends, and Business
    account detection (`is_business` on device status) — are exposed
    in the Lite dashboard/API under Lite tenancy, RBAC and
    device-grant rules (see HANDOFF §50 for the per-feature map).
    Custom link-preview title/description/thumbnail are sender-supplied
    and are NOT verified against the linked site; the real URL remains
    visible in the message and the preview must not be treated as
    verified content.
    Photos sent as documents now recover in one download, and
    document filenames from URLs keep spaces and accents.
- Upstream v10.6.0–v10.6.1 plus labels/mute (merged 2026-12-19,
  upstream `7116605a`):
  - **Breaking:** `--account-validation` is removed (the server
    rejects the flag) and `WHATSAPP_ACCOUNT_VALIDATION` is ignored —
    delete both from existing setups. A send now looks a number up
    only when no WhatsApp account is recorded for it, sends to the
    spelling WhatsApp registered (e.g. Brazil's ninth digit,
    Mexico's 521/52), and rejects an unregistered number with
    `400 INVALID_JID`. Lite never set the removed flag/variable.
  - Experimental 1:1 **video calls** (`WHATSAPP_VOIP_ENABLED`, off by
    default, signed worker + gowa-ui v1.19.0+ for the operator
    dashboard) and **channel management** arrive on the GOWA surface
    only — still off by default with Lite (`LITE_GOWA_SURFACE`).
    No Lite call/channel UI is added; that is an owner product
    decision, not part of this merge.
  - **Labels / chat labels** and **chat mute/unmute** are new GOWA
    REST/MCP controls on the operator surface. Lite already has its
    own per-tenant tags and local mute; syncing them with WhatsApp
    labels/mute is a separate Lite adaptation decision (see
    HANDOFF §52), not silently enabled by this merge.
  - **Raw webhook payload** (`WHATSAPP_WEBHOOK_INCLUDE_RAW`, default
    off) adds whatsmeow message info/protojson — including media
    keys and message secrets — to message webhook events for **all**
    devices. With Lite enabled Wasla forces it off at the source
    (env/flag cannot turn it on; a warning is logged) and the Lite
    webhook receiver also strips `payload.raw` defensively on
    arrival, so Lite tenants never receive raw payloads. A shared
    remote gateway is outside Wasla's control — never enable raw
    there either, or it hands secrets to every configured webhook
    receiver.
  - LID-based chat presence, Chatwoot inbox auto-create advertising
    in `/app/info`, channel-post edit media/stanza fixes, and CI
    token hardening arrive with the engine; Chatwoot stays
    operator-only under `LITE_GOWA_SURFACE=operator`.
- Upstream v10.7.0–v10.8.0 plus post-release commits (merged
  2026-12-24, upstream `5e18ece6`): no breaking flag/env/API
  removal found in this wave.
  - **Send pacing** is opt-in per paired account
    (`WHATSAPP_SEND_PACING_ENABLED`, default off; daily and
    new-conversation limits, over-limit sends get
    `429 SEND_PACING_LIMITED`). It is an operator setting with no
    Lite UI; if enabled it also paces Lite sends on that account,
    so enable it only with limits chosen for the number.
  - Backward-compatible chat reads with optional label inclusion,
    auto-mark-read no longer touching contact statuses, app-state
    hash-mismatch recovery, Chatwoot ordering/duplicate fixes,
    private group invitations after failed adds, and optional
    location name/address on location sends arrive with the
    engine. Group/location extras are GOWA-surface features; no
    Lite UI is added by this merge.
  - **WebSocket webhook-event streaming** by device
    (`ws_events`) is a GOWA operator-surface capability, still
    off by default with Lite (`LITE_GOWA_SURFACE`).
  - New operator CLI commands (`setup`, `doctor`, `docker`,
    `test webhook`) pass through explicit invocation only; the
    double-click launcher path is unchanged.
- Upstream v10.9.0 plus post-release commits (merged 2026-12-24,
  upstream `e53f3a04`):
  - **Breaking for direct GOWA API consumers:** generic bad-request
    responses now return code `VALIDATION_ERROR` instead of
    `BAD_REQUEST` / `INVALID_REQUEST` / `INVALID_GROUP_ID` (HTTP
    status and messages unchanged). The Lite dashboard and `/api`
    already use `VALIDATION_ERROR` and are unaffected.
  - `POST /send/presence` on a disconnected/unpaired device now
    returns the documented `409 DEVICE_NOT_READY` instead of 500.
  - OpenAPI error examples/descriptions corrected; no flag/env
    removal in this wave.
- Upstream post-v10.9.0 commits (merged 2026-12-25, upstream
  `5398a663`): no breaking flag/env/API removal found in this wave.
  - **Privacy settings:** `POST /user/my/privacy` changes one
    WhatsApp privacy setting and returns all of them read back;
    `GET /user/my/privacy` also returns `online`, `call_add`,
    `messages`, `defense`, and `stickers`. MCP clients need the new
    opt-in `whatsapp:privacy` scope — existing `whatsapp:manage`
    grants do not gain privacy changes. GOWA operator surface; no
    Lite UI added by this merge.
  - **LID lookup:** `GET /user/lid` returns a contact's LID and
    phone JID given either one (a LID resolves only from stored
    pairs). GOWA operator surface; no Lite UI added.
  - **`device.qr` webhook event:** login QR codes and the state
    ending/interrupting login are reported over webhooks and `/ws`
    only when an event list explicitly names `device.qr` — an empty
    list keeps sending every other event and never the QR code, so
    Lite's webhook receiver does not receive login codes. Device
    events omit `device_jid` while a slot waits for a new pairing
    (it named the previous account).
  - **Recording presence:** `POST /send/chat-presence` accepts
    `action=recording` (composing with audio media; `stop` clears
    either indicator).
  - **Round video notes:** video sends accept `as_note` (REST and
    MCP), rejecting incompatible options, channels, and statuses.
    No Lite UI added by this merge.
  - Business-hours reads fixed to minutes after midnight;
    `/app/info` additively reports `privacy_update` and
    `video_note`.
- Upstream post-v10.9.0 commits (merged 2026-12-26, upstream
  `ad0514f6`): no breaking flag/env/API removal found in this wave.
  - **Scoped Device API keys** (`gowa_dev_…`, REST/WebSocket/MCP):
    a global admin can issue/rotate/revoke one key per device slot
    with action scopes; once a key is active on a slot, Basic Auth
    and existing OAuth grants no longer bypass it, and QR/media
    download links are signed per device. Issuing keys requires
    complete `APP_BASIC_AUTH` credentials plus
    `APP_STATICS_REQUIRE_AUTH=true`. GOWA operator surface only —
    with Lite on and the surface off (the default) keys stay
    unmounted and Lite sessions are unaffected.
  - **Calls:** direct-call reliability fixes; `GET
    /call/status?details=true` additively reports end reason/code
    and media counters (default response unchanged); call webhook
    events additively carry the reject reason and acting device.
    Lite still has no call UI.
  - **Performance:** prepared chat/message writes, five unused
    storage indexes dropped (migration runs on upgrade — back up
    `storages/` first as usual), message-by-ID and chat-page
    lookups, thumbnail/media sizing, webhook connection reuse,
    Chatwoot attachment staging on disk, Docker cross-compile.

## Data and backups

- GOWA data lives in `storages/` (`whatsapp.db`, chat storage, downloaded
  media); Lite data in `storages/gowa-lite.db`. Under Docker both are on
  the `./storages` volume.
- **Backup scope:** the Lite backup covers `gowa-lite.db` only
  (tenants, users, ownership, settings) — it does **not** include
  GOWA's `whatsapp.db` (WhatsApp sessions/chat storage) or
  downloaded media. Restoring only the Lite backup onto a fresh
  machine brings back accounts and configuration, not linked
  WhatsApp sessions or chat history. For a full-system restore,
  back up the whole `storages/` directory (both databases + media)
  with the server stopped, in addition to the Lite backups.
- The Lite backup job writes integrity-checked backups to
  `<db dir>/backups/` at boot, then every 6 hours, and before migrations,
  and prunes old files. SQLite runs in WAL mode; use the backup files,
  not a raw copy of a live database. The DB directory and `backups/` are
  mode 0700 and the DB, its `-wal`/`-shm` sidecars and backup files are
  0600. The tightening applies to whatever directory holds the DB — by
  default the shared `storages/` (which also holds GOWA's
  `whatsapp.db`) — so do not point `LITE_DB_PATH` into a directory other
  users or services need to traverse (the home directory, filesystem root
  and shared temp dir are never tightened). On Windows these modes are
  not enforced (Go's chmod does not set ACLs); restrict the directory with
  NTFS ACLs instead.
- Stored gateway credentials are encrypted with `<db path>.key` (when
  `GOWA_SETTINGS_SECRET` is unset) or with `GOWA_SETTINGS_SECRET`. In
  key-file mode a backup carries a copy of the key beside it as
  `<backup>.bak.db.key` (pruned together with its database) when a key
  already existed or the snapshot holds encrypted credentials; a
  secret-free snapshot with no pre-existing key has no `.key` sibling.
  Backups taken with `GOWA_SETTINGS_SECRET` set carry no key — restoring
  encrypted credentials from one needs the same secret. To restore: stop
  the server, replace `gowa-lite.db` with the `.bak.db` file (delete any
  stale `-wal`/`-shm`), restore the sibling `.bak.db.key` as
  `gowa-lite.db.key` (0600) if one is present — or, for a backup holding
  encrypted credentials, set the original `GOWA_SETTINGS_SECRET` — then
  start. A missing key while encrypted credentials exist (or a corrupt
  key file) fails Lite initialization rather than generating a
  replacement key that would orphan the stored credentials: the host GOWA
  server stays up and logs `Lite API disabled: failed to initialize Lite
  store: …`, but the Lite `/api` group is not mounted until the original
  key is restored and the server restarted. A wrong but well-formed key
  (or a changed `GOWA_SETTINGS_SECRET`) lets Lite start; decrypting the
  stored credentials then fails explicitly.

## Documentation

- [HANDOFF.md](./HANDOFF.md) — owner decisions and the live PR ledger (Arabic).
- [PROGRESS.md](./PROGRESS.md) — full build ledger.
- [docs/openapi.yaml](./docs/openapi.yaml) — REST contract; also
  [docs/webhook-payload.md](./docs/webhook-payload.md),
  [docs/chatwoot.md](./docs/chatwoot.md),
  [docs/mcp-oauth.md](./docs/mcp-oauth.md),
  [docs/media-storage.md](./docs/media-storage.md),
  [docs/interactive-messages.md](./docs/interactive-messages.md),
  [docs/migrasi-v10.md](./docs/migrasi-v10.md).
- [Design spec](./docs/superpowers/specs/2026-12-11-single-binary-design.md)
  (decisions D1–D35) ·
  [per-PR plan](./docs/superpowers/plans/2026-12-11-single-binary.md) ·
  [UI improvements spec](./docs/superpowers/specs/2026-12-11-ui-improvements.md)
- [AGENTS.md](./AGENTS.md) — repository working rules.
- Upstream engine:
  [aldinokemal/go-whatsapp-web-multidevice](https://github.com/aldinokemal/go-whatsapp-web-multidevice)
  ([GOWA documentation](https://docs.gowaoss.dev/)) · UI source:
  [compnew2006/Gowa-Lite](https://github.com/compnew2006/Gowa-Lite)

## Development and CI

Gates for every change (run from `src/`):

```bash
go build ./...
go vet ./...
go test ./...
```

When the UI changes, also rebuild from the Gowa-Lite source and verify
the pin:

```bash
scripts/rebuild-lite-ui.sh --check
```

CI (`.github/workflows/lite-ci.yml`) runs on every pull request: a Go job
(build, vet, test with Go 1.27.5, matching `src/go.mod`) and a frontend job that checks out
Gowa-Lite at the pinned commit, rebuilds the UI, and fails if `dist/`
differs. One known sandbox-only failure,
`usecase/TestStickerGIFConversionFailureCleansUp` (ffmpeg permissions),
passes on GitHub; CI is the arbiter. The release workflow runs on version
tags and published v0.0.1 and v0.0.2.

Upstream sync policy: merge `upstream/main`
(`aldinokemal/go-whatsapp-web-multidevice`) weekly and on every upstream
release, keeping CI green.

### Repository layout

| Path | Contents |
| --- | --- |
| `src/` | Go module: GOWA (`cmd`, `config`, `domains`, `infrastructure`, `ui`, `usecase`, `pkg`) plus the Lite layer under `src/internal/lite/` |
| `src/internal/lite/ui/dist/` | Vendored Gowa-Lite UI build (generated, not source) |
| `scripts/rebuild-lite-ui.sh` | Rebuilds and re-vendors the Lite UI from the pinned commit |
| `docker/`, `docker-compose.yml` | Container build and compose service |
| `docs/` | API, integration, and spec documents |
| `docs/assets/` | README images (synthetic demo data only) |
| `.github/workflows/lite-ci.yml` | PR gates |
| `HANDOFF.md`, `PROGRESS.md` | Live ledger and build history |
| `NOTICE.md`, `LICENCE.txt`, `src/internal/lite/ui/LICENSE-GOWA-LITE` | Licence texts |

## Licence & credits

Full text and boundary: [NOTICE.md](./NOTICE.md). In short:

- **Backend — MIT, open-core on purpose.** The WhatsApp gateway engine is
  [GOWA](https://github.com/aldinokemal/go-whatsapp-web-multidevice)
  (© 2022 Aldino Kemal, [LICENCE.txt](./LICENCE.txt)), built on
  [whatsmeow](https://github.com/tulir/whatsmeow). We did not write the
  gateway engine or whatsmeow; credit for them belongs to their authors.
  The new multi-tenant Lite backend (`src/internal/lite/` outside
  `ui/`) is also MIT, intentionally: anyone may build commercially on
  the backend; the moat is operations, the UI, and support.
- **Inbox user interface — proprietary, evaluation only**
  (© 2026 Noiemany Mostafa Mohamed, all rights reserved;
  [full text](./src/internal/lite/ui/LICENSE-GOWA-LITE)). Production,
  commercial, hosted use, redistribution, and sublicensing require a
  written commercial licence from the copyright holder — contact
  [@compnew2006](https://github.com/compnew2006). Downloading and running
  the official GitHub release binaries is permitted for evaluation.
  Cloning, building from source, or building the Docker image all
  embed this proprietary UI, so those paths are for authorized users
  only (written licence holders, or the owner/contributors acting for
  the owner); the open clone/build instructions elsewhere in this
  README grant no rights over the UI. GitHub's "MIT" label covers the
  backend (gateway + Lite backend) and does not cover the UI.

This project is unofficial and not affiliated with WhatsApp. Use the
official WhatsApp Business Platform when you need a supported,
production-grade integration.

---

<div align="center">

**Wasla** — one WhatsApp team inbox: one number, your whole team answering.

⭐ [Star the repo](https://github.com/compnew2006/wasla) ·
[Download v0.0.2](https://github.com/compnew2006/wasla/releases/tag/v0.0.2) ·
[HANDOFF](./HANDOFF.md)

</div>
