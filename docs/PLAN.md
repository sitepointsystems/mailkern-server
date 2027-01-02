# Mailkern plan

The working plan: what Mailkern is made of, how every part is built, in which order, and how each part is proven. Rewritten 2026-12-03 to the owner's quality bar. `docs/PROGRESS.md` says where we are.

**The quality bar** (the owner, 2026-12-03): "No Stubs, no (i'll do that later) - Everything implemented and tested - Full CRUD. UI with Create, Edit, Delete (Soft) and Hard delete. All destructive in a kebab menu." In practice:

- A slice is delivered whole or not at all. No empty methods, placeholder returns, TODO or FIXME, fake data standing in for a real path, or tests that assert nothing. A slice that is too big is cut smaller; what comes later is a later slice with its own tests, never a hole in this one. An architecture test refuses TODO, FIXME and "not implemented" in the code.
- Every resource gets create, read, list, update, soft delete, restore and hard delete, as API operations, as MCP tools and in the UI, each tested.
- Tested means run: every pull request states which suites ran in the Linux container and with what result.

Contents: [1 Scope](#1-scope) · [2 Architecture](#2-architecture) · [3 Feature outline](#3-feature-outline) · [4 The resource contract](#4-the-resource-contract) · [5 Delete rules for every relation](#5-delete-rules-for-every-relation) · [6 Data model](#6-data-model) · [7 File structure](#7-file-structure) · [8 Reusing HeySender's code](#8-reusing-heysenders-code) · [9 Slices](#9-slices) · [10 Test plan](#10-test-plan) · [11 Decisions only the owner can make](#11-decisions-only-the-owner-can-make) · [12 Decisions taken here](#12-decisions-taken-here) · [13 Risks](#13-risks)

## 1 Scope

**Phase 1 (decided): a multi-tenant sending server.** An HTTP API and SMTP submission in front of each customer's own Amazon SES account (bring your own credentials), for developers, DIY setups and SaaS products: a Mailgun alternative. Every capability is an API operation first, described in OpenAPI; every operation is also an MCP tool; the admin UI is a client of the same operations.

**Phase 2 (planned, not decided):** inbound mail to a signed webhook, automatic domain registration through the Cloudflare API, mail security checks, mail testing tools. Each is its own slice, built only after the owner says go (section 11, decision 5).

**Later (not decided):** IMAP, JMAP and shared mailboxes. They wait for the build-route outline, which does not exist yet. Phase 1 keeps tenants and domains generic so that route stays open. **Superseded on 2026-12-05 by the owner's direction for Mailkern's own mail server: section 14 and `docs/MAILSERVER.md`.**

**Out of scope everywhere:** an SMTP server written in PHP, Stalwart source (protocols and public documentation only), live AWS or Cloudflare calls from development or tests.

## 2 Architecture

```
                 HTTPS (API key)                              SMTP submission 587/465 (API key)
  customer app ───────────────────┐                ┌──────────────── customer app / device
                                  ▼                ▼
                        ┌──────────────────┐   ┌───────────────────────┐
  MCP client ─── MCP ──▶│ web: nginx +      │◀──│ mk-mail (Go; M2.8     │  login  → POST /internal/v1/auth
  admin UI ── HTTPS ───▶│ PHP-FPM           │   │ replaced Haraka)      │  submit → POST /internal/v1/outbound
                        │ public/index.php  │   └───────────────────────┘  250 only after the API stored it
                        └────────┬─────────┘
                                 │ one transaction: message row + dispatch job
                                 ▼
                        ┌──────────────────┐        ┌──────────────┐
                        │ mariadb 12.3 LTS  │        │ redis 8       │  rate limits, confirm-token use,
                        │ tenants … jobs    │        └──────▲───────┘  queue wake-up signal
                        └────────┬─────────┘               │
                                 │ leased claim             │
                                 ▼                          │
                        ┌──────────────────┐───────────────┘
                        │ worker, scheduler │  dispatcher, reconcile, connection refresh,
                        │ (PHP CLI)         │  DNS checks, webhook delivery, prune
                        └────────┬─────────┘
                                 │ SES v2 SendEmail (raw), tenant's own key, decrypted per call
                                 ▼
                        tenant's AWS account: SES ── configuration set ── SNS topic
                                                                             │ HTTPS POST
                                 ┌───────────────────────────────────────────┘
                                 ▼
                        /v1/feedback/ses/{token}: verify SNS signature → raw event → normalise
                        → ledger + projection → suppression → outbox → webhooks out (signed)
```

| Component | Pick | Why |
|---|---|---|
| Control plane, API, MCP | PHP 8.5, no framework: a front controller, a router, plain classes wired in `Kernel\Services` | The decided stack; HeySender is shaped the same way |
| Web server | nginx in front of PHP-FPM, **in one container** under supervisord, port 8080 | nginx needs no copy of the code, Coolify routes one service, and the health check sees both processes. As HeySender runs |
| Database | MariaDB 12.3, the current long-term-support release (support to 2029-06) | Decided stack; the owner chose LTS over latest for production |
| Queue | The `jobs` table in MariaDB with leases; Redis only wakes workers | The message row and its job commit in one transaction. **Push-back:** Redis as the queue would lose that |
| Workers | `bin/worker` and `bin/scheduler`, recycled after an hour (the worker also after 1,000 jobs) | Long-running PHP grows; recycling is cheaper than hunting leaks. Both stop cleanly on SIGTERM and on SIGQUIT (the php-fpm base image's stop signal) |
| SMTP intake | **Haraka**, submission only (slice 11); **replaced at M2.8 by `mk-mail`'s submission listener** (docs/MAILSERVER.md section 5, decision D12), which keeps the same promises and removed Node.js from the runtime again | Its hooks map onto the API: authenticate a key, post the raw message, answer `250` only after the API stored it, a temporary failure (`450`, Haraka's code for it; slice 11) when the API is down. No second queue on disk. **Push-back** on Postfix for submission: it queues first and hands over later, so a suppressed or over-quota message could not be refused in the SMTP dialogue. Node.js joined the runtime in its own container until M2.8 |
| SES | `aws/aws-sdk-php`, SES v2 raw send, one client per tenant connection | Brought over from HeySender |
| Admin UI | Twig and Tailwind, server-rendered, HeySender's shell and tokens copied; a small vanilla JS file for kebab menus, modals and inline validation | Decided; no React needed for these pages |
| API description | `openapi/mailkern.yaml`, OpenAPI 3.1, hand-written per resource | API first: the operation exists in the spec before its controller |
| MCP | Tools generated from the OpenAPI operations; stdio (`bin/mcp`) and HTTP (`/mcp`) transports | One description, two surfaces |
| Deploy | Coolify, Docker Compose build pack, branch `main`, auto-deploy on push | The owner's set-up. `develop` never deploys |

Rules the architecture keeps:

- **Tenant scope is not optional.** Every tenant-owned row carries `tenant_id`; services resolve the tenant from the path, check that the `Tenancy\Actor` reaches it (`Access::requireTenant`, 404 otherwise) and holds the scope there (`Access::requireScope`), and tenant-scoped repositories filter every query on that tenant's id. The isolation suite proves each operation of each resource.
- **The UI has no private path.** UI controllers call API operations through `Ui\ApiClient`, in process, with the signed-in person's identity. An architecture test refuses database access from `src/Ui`.
- **Errors** are `application/problem+json` with a stable `code`; validation errors carry `errors[]` with a JSON pointer per field.
- **Exactly once is not possible over the network.** A provider call that times out waits up to 15 minutes for SES feedback before one retry with the same Message-ID (HeySender's contract); a duplicate is possible only when SES accepted the first call and its feedback never arrived. The API documentation says so.

## 3 Feature outline

Every resource of phase 1. "Full CRUD" means the seven operations of section 4. Records that are evidence (attempts, events, deliveries, usage, audit) are append-only by design: they can be read, listed and, where it makes sense, acted on, but not edited or restored, because an editable ledger proves nothing. The owner confirmed that exception on 2026-12-04 (section 11, decision 11).

| # | Resource | What it is | Operations | Who |
|---|---|---|---|---|
| R1 | **Users** | People who sign in to the admin UI: e-mail, name, password (Argon2id), platform operator flag, theme. An account made by an operator or by *Add member* starts with a generated initial password, shown once, and `must_change_password`: the person chooses their own at the first sign-in. An operator can *view as* a user who is not an operator (section 3, "Access") | full CRUD | platform operators; a user edits their own name, password and theme; *Add member* creates a plain account (never an operator) for an unknown address |
| R1a | **Sessions** | A user's signed-in browsers | list own, revoke (hard delete); no update, no soft delete: a revoked session must never come back | the user; operators for anyone |
| R2 | **Tenants** | A customer account: name, status (active, suspended), limits, optional parent tenant (one level) | full CRUD | platform operators; parent tenants for their children, through `/v1/tenants/{tenant}/children` (slice 12) |
| R2a | **Memberships** | A user's role in a tenant (owner, member, viewer); shows whether the person is *invited, has not chosen a password* | full CRUD (soft delete suspends access); create attaches a live account or creates one with an initial password shown once; *new initial password* for an account made here whose person has not chosen a password yet | tenant owners, operators, keys with the members scopes |
| R3 | **API keys** | Secret, scopes, optional domain restriction, expiry; also the SMTP credential | full CRUD (update: name, scopes, domains, expiry; the secret is shown once, never edited) | tenant owners and admins |
| R4 | **SES connections** | The tenant's AWS access key (stored encrypted), region, configuration set, SNS topic, state, quota | full CRUD, plus *check now* | tenant owners and operators change; members and viewers read |
| R5 | **Sending domains** | A domain on a connection: SES identity, DKIM, MAIL FROM, verification state | full CRUD, plus *check now* | tenant owners and admins |
| R5a | **DNS records** | The records a domain needs (DKIM, MAIL FROM MX and SPF, SPF, DMARC) with expected and last-seen values | read and list per domain; generated by the system, never edited by hand | as R5 |
| R6 | **Suppressions** | An address that must not receive mail: reason, source, note | full CRUD (soft delete releases, restore re-suppresses, hard delete erases the address) | tenant admins; feedback adds them automatically |
| R7 | **Messages** | One recipient's message: sender, recipient (encrypted), subject, tags, state, attempts, events; created by the API or SMTP | create (send), read, list, update (tags and schedule while queued), cancel, soft delete (hide), restore, hard delete (erase) | keys with `messages:*`, tenant members |
| R7a | **Delivery attempts and events** | Each provider call, each SES event | read and list per message; append-only | as R7 |
| R8 | **Webhook endpoints** | URL, event types, signing secret (rotatable), state | full CRUD, plus *rotate secret* and *send test event* | tenant admins |
| R8a | **Webhook deliveries** | Each attempt to deliver an event | read and list per endpoint, *redeliver*; append-only | as R8 |
| R9 | **Usage** | Counters per tenant and day (accepted, delivered, bounced, complained, API requests, SMTP messages) | read and list; derived; kept 30 days by default (#345) | tenant members, operators |
| R10 | **Raw provider events** | Every SNS body as received, for replay | read, list and *replay*, operators only; append-only | platform operators |
| R11 | **Audit events** | Who did what, when, from where | read and list; append-only; kept 30 days by default, deleted only by the retention job (#345) | tenant owners (their tenant), operators (all) |

Processes without their own table: **feedback ingestion** (SNS to ledger, suppression and webhooks; slice 8), **SMTP intake** (Haraka to the API in slice 11; `mk-mail` to the internal API since M2.8), **dispatch** (queue to SES; slice 7).

### Flows

**Adding a member** (`members.create`, the MCP tool `members_create`, the *Add member* modal; the owner's request of 2026-12-03, changed from a link to an initial password on 2026-12-04, work item #33):

1. The caller needs `members:write` in the tenant and must hold the role they grant (`role_escalation` otherwise), as for every membership change. So only an owner (or an operator, or a key with that scope) adds members.
2. **A live account has the address:** it is attached as it is. The caller gets the membership and nothing else: no password, no change to the account's name or password, and no detail about it.
3. **No live account has the address:** `name` is required. In **one transaction** Mailkern creates the account (never an operator: `is_operator` is not accepted on this path) with a generated initial password and `must_change_password = 1`, and the membership. It audits `user.created` (with `initial_password_issued: true`, never the value) and `membership.created` with the caller as actor. If any step fails, none of it is kept.
4. **The initial password** (`Auth\InitialPassword`): 20 characters from `random_int` (a CSPRNG) in five groups of four, from an alphabet without look-alike characters (no `0 O 1 l I`), so about 117 bits. Only its Argon2id hash is stored. It is returned once as `initial_password` in that answer (API and MCP) and can never be read again. **No e-mail is sent**: Mailkern has no system mail yet, so the caller passes it on. The UI shows it in an in-app modal, *Member added: give them this*: the e-mail address and the password in two boxes with a copy button each, and *Copy invitation text* with "Sign in at https://<this address>/sign-in with <e-mail> and <password>. You will choose your own password the first time." The sign-in address is the page's own origin. The close button reads *I have copied it*.
5. **No page jump:** *Add member* opens its form in the in-app modal (`ResourceDefinition::createInModal`), sends it with `fetch` (header `X-Mailkern-Modal: 1`) and shows the answer in the same modal. A field error comes back into the modal's form. On close only the list region and the row menus are swapped for fresh ones, so the window keeps its scroll position. Without scripting, the form page and a full page answer still work. The browser proof measures this.
6. **The first sign-in:** the usual sign-in, with the usual limits (10 failed attempts per 15 minutes per address and per IP). While `must_change_password` is set, the session reaches only *Choose your password* (`/choose-password`, the set-password form under the session) and *Sign out* in the UI. In the API it reaches only `GET /v1/me` and `POST /v1/me/password` (`me.choose_password`, not an MCP tool); everything else, MCP included, is `403 password_change_required`. Choosing a password (the usual rules, and not the initial password: `422 same`) clears the flag, ends the person's other sessions and audits `user.password_set` with `via: initial_password`. From then on the initial password is dead. Changing the password under *Your profile* also clears the flag.
7. **A new initial password** (`members.initial_password`, the tool `members_initial_password`, the kebab action *New initial password*): replaces the earlier initial password, and any unused set-password link, and shows the new one once, in the same modal after a confirmation. It is refused (`409 account_in_use`) unless the account is live, is not an operator, has `must_change_password` set (or is a legacy account from a link that was never used) and belongs to no other tenant, removed memberships included. So an owner can never get a password for an account that someone uses or that another tenant invited. It audits `membership.initial_password_issued` without the value.
8. **The members list** shows *Invited, has not chosen a password* as a badge under the address (`invited` in the API), with no extra column. The badge goes once the person has chosen their password.
9. **Removing such a membership leaves the account.** An operator deletes it on the Users page.
10. **What a caller can learn:** a returned initial password means the account is new, and so does a `422 /name required`. That is narrower than before, when an unknown address was refused outright, but it is not closed. Only people with `members:write` in a tenant see either.
11. **The risk of a password passed on by hand:** whoever sees the message the initial password travels in can sign in as the new person until they choose their own. The initial password does not expire. The exposure is limited: the account reaches only the tenant it was added to, with the role given; the first sign-in can do nothing but choose a password; the person notices when the password they were given no longer works; and the owner can replace it with *New initial password* at any time before the person has chosen one. Pass it through a channel you trust.
12. **Set-password links (the earlier flow) are no longer issued.** Links issued before this change keep working on the public page `/set-password/{token}` until they are used or expire (72 hours); the page, `Auth\SetPasswordLinks` and the `password_tokens` table go once none can be left (docs/PROGRESS.md says when). Done in #1552 (2026-12-20): all three are gone, the table through migration 0064 with a rollback.

### Access: platform operators create users and view as them

The owner's request of 2026-12-04 (work item #334): a platform operator creates a user, gets the password as text once, and can sign in as that user to check the account before passing the password on. The owner chose **full impersonation** (question 282: "I would prefer full impersonation"), within the hard limits below.

**Every way an account is made, and how its first password reaches the person:**

| Path | First password |
|---|---|
| *Users → Create user*, `POST /v1/users` (`users.create`), the tool `users_create` | Leave `password` out (the UI has no field): Mailkern makes an initial password (`Auth\InitialPassword`) and returns it once in `initial_password`. A password typed in through the API is not echoed. Either way `must_change_password = 1` |
| *Users → New initial password*, `POST /v1/users/{user}/initial-password` (`users.initial_password`), the tool `users_initial_password` | A new initial password, once. Ends the user's sessions and any view-as of them. Not for your own account (`409 own_account`) or a deleted one (`409 deleted`) |
| *Users → Edit*, a new password (`users.update`) | For someone else: `must_change_password = 1` and their sessions end. Not echoed |
| `php bin/mailkern user:create-operator` | Prints an initial password once; changed at the first sign-in |
| *Add member* for an unknown address (also how a child tenant gets its first owner) | The initial password of section 3, "Flows" |
| Set-password links | Not issued any more; old links work until used or expired |

No path sends an e-mail or a link. Only the server itself (`Actor::system`: the browser seed and the tests) sets a password that need not be changed.

**The password as text, once.** The UI shows the modal of *Add member*, with the heading *User created: give them this*: the e-mail address and the password with a copy button each, *Copy invitation text* (sign-in address, e-mail and password ready to send), and **Check sign-in**. Only the Argon2id hash is stored. The value is never written to a log, an audit event (`user.created` carries `initial_password_issued: true`; `user.initial_password_issued` carries the address), a webhook payload, an error message or the ledger, and no later answer contains it.

**View as** (`Auth\ViewAs`, table `view_as`, `users.view_as`, `DELETE /v1/me/view-as`):

1. **Operators only, in their own admin UI session.** `POST /v1/users/{user}/view-as` returns a one-time `start_url` (`/view-as/<ticket>`). The ticket is 32 random bytes, stored only as an HMAC, good for two minutes, once, and only in the operator session that asked for it. An API key, the command line or MCP gets `409 session_required`; the operation is not an MCP tool. A tenant member, owner or plain user gets `403 operator_required`, and so does any API key, a parent tenant's included.
2. **Never as an operator** (`403 target_is_operator`, checked again when the URL is opened), never as yourself (`409 own_account`), never as a deleted user (`409 deleted`).
3. **Opening the URL** signs the browser in as the user with a session of its own (`sessions.view_as_id`), for **30 minutes at most** (`ViewAs::MINUTES`). The operator's own session waits in a second HttpOnly cookie (`mk_return`). The first page is the one the user sees first: *Choose your password*, with the form switched off and *Continue as them*, for an account on an initial password.
4. **A banner on every page**: "You are signed in as <user>, by <operator> · ends HH:MM UTC" with a one-click **Return to my account**. It names only the two people, nothing of any tenant. Signing out while viewing as is the same as returning.
5. **Full impersonation:** the operator reaches exactly what the user reaches (their tenants and roles, no operator rights) and can act there. Every action is recorded as "<operator> as <user>" (`Actor::user` with `viewAs`), in the audit trail and in `created_by`/`deleted_by`.
6. **Hard limits** (`Api::NOT_WHILE_VIEWING_AS`, `403 not_while_viewing_as`): no change to the user's password, e-mail address, profile or two-factor settings (`me.update`, `me.choose_password`), none of their sessions ended (`me.sessions.revoke`), no API key made, changed or deleted, no message sent (`messages.send`, `messages.send_mime`), no view-as from inside a view-as.
7. **The end:** *Return to my account* (reason `returned`), the time limit (`expired`: the next request or the hourly prune job ends it), or a new password or deletion of the user (`ended`). The view-as session goes, the operator's session comes back.
8. **Audit:** `user.view_as_started` and `user.view_as_ended` (operator as actor, the user as target, time, source address, the reason) are ordinary append-only audit events. The `view_as` row keeps the same facts and cascades with either user.

## 4 The resource contract

Every resource in the "full CRUD" rows of section 3 is built to this contract, at every layer. Nothing in a resource slice deviates from it without saying so in that slice.

### Rows

- Columns every resource table has: `id` (never leaves the server), `public_id` (prefix plus 26 characters, `Kernel\Ids`), `tenant_id` (except users), `version` (optimistic concurrency), `created_at`, `created_by_type`, `created_by_id`, `updated_at`, `deleted_at`, `deleted_by_type`, `deleted_by_id`.
- Unique keys that must hold only among live rows (a domain per tenant, an e-mail per user) use a generated column, for example `live_domain VARCHAR(253) AS (IF(deleted_at IS NULL, domain, NULL)) PERSISTENT` with a unique index on `(tenant_id, live_domain)`, because MariaDB has no partial indexes. Restoring a row whose key is taken by a live row is refused with `409 restore_conflict`.

### API

For a resource at `/v1/{resources}` (plural, kebab case):

| Operation | Request | Success | Refusals |
|---|---|---|---|
| Create | `POST /v1/{resources}` | `201`, the resource, `ETag` | `422` validation (`errors[]`), `409` conflict |
| Read | `GET /v1/{resources}/{id}` | `200`; a soft-deleted row is readable and shows `deleted_at` | `404` (also for another tenant's id) |
| List | `GET /v1/{resources}?state=active\|deleted\|all&limit=&cursor=&…filters` | `200 {data, next_cursor}`, default `state=active`, newest first | `422` bad filter |
| Update | `PATCH /v1/{resources}/{id}` with `If-Match` | `200`, new `ETag` | `412` stale version, `428` missing `If-Match`, `422`, `409` when soft-deleted |
| Soft delete | `DELETE /v1/{resources}/{id}` | `200`, the resource with `deleted_at`; repeating it is harmless | `409` when a rule blocks it (section 5) |
| Restore | `POST /v1/{resources}/{id}/restore` | `200` | `409 restore_conflict`, `409 parent_deleted` |
| Preview hard delete | `POST /v1/{resources}/{id}/permanent-delete/preview` | `200 {resource, will_delete, will_detach, blocked_by, confirm_token, expires_at}` | `409 not_deleted` unless soft-deleted first |
| Hard delete | `DELETE /v1/{resources}/{id}/permanent` with `Mailkern-Confirm: <token>` | `204` | `428` no token, `409 preview_stale` when what would be lost changed since the preview, `409 blocked` |

- **Hard delete is reachable only on purpose:** only from the soft-deleted state, only with a token from a preview made by the same actor for the same row in the last 10 minutes. The token is an HMAC (key derived from `APP_KEY`) over the actor, the resource type, the row's public id, a digest of the preview and the expiry; Redis records its use, so it works once.
- **Scopes:** each operation names its scope in `x-mailkern-scope` (`{resource}:read`, `{resource}:write`, `{resource}:delete`). Hard delete needs `{resource}:delete`, which no key gets by default.
- **Audit:** every create, update, soft delete, restore and hard delete writes an audit event in the same transaction.

### MCP

Tools are generated from the operations: `{resource}_create`, `_get`, `_list`, `_update`, `_delete`, `_restore`, `_delete_permanently`, plus a resource's actions (`messages_send`, `ses_connections_check`, …). `_delete_permanently` and every sending tool preview first: called without `confirm_token` they return the preview and a token and change nothing; called again with the token they act. **Push-back:** sending through the HTTP API and SMTP does not need a preview, because a send call that needs two round trips is not a Mailgun replacement; the idempotency key protects against doubles there. An agent sending through MCP still previews.

### UI

For every full-CRUD resource:

- **List page** with tabs *Active* and *Deleted*, a search field, the table, and an empty state with the create button.
- **Create button** at the top right of the page header ("Create domain", sentence case).
- **Kebab menu** (⋮) at the end of every row, the only place destructive actions live. Active row: *Edit*, *Delete*. Deleted row: *Restore*, *Delete permanently*. Resource actions (*Check now*, *Rotate secret*) sit in the same menu above a divider.
- **Edit form** (a page for large resources, a slide-over for small ones) with inline validation: HTML constraints in the browser, then the API's `422 errors[]` mapped by JSON pointer to the message under each field, the form keeping what was typed.
- **Modals, never browser dialogs.** *Delete* opens an in-app modal that says what stops working and that it can be undone. *Delete permanently* opens a modal that loads the preview, lists what will be lost, what will be detached and what blocks it, and enables its button only when nothing blocks and the row's name is typed. Results show as toasts. `alert`, `confirm` and `prompt` are refused by an architecture test.
- Sentence case for every title, heading, button and menu item; HeySender's layout, tokens and components.

### Tests for every resource

Each resource slice adds these classes, `{R}` being the resource (for example `Domain`):

| Class | What it proves |
|---|---|
| `Unit\{R}RulesTest` | every validation rule: each field's accepted and refused values |
| `Integration\{R}RepositoryTest` | create, read, list with each filter and both states, cursor paging, update with version check, soft delete, restore, hard delete, the live-row unique key |
| `Integration\{R}ServiceTest` | the resource's own rules, the audit event of each operation, and one test per relation of section 5 (`testHardDeleteCascades{Child}`, `testHardDeleteIsBlockedBy{Child}`, `testHardDeleteDetaches{Child}`, `testSoftDelete{Effect}`, `testRestoreBrings{Child}Back`) |
| `Contract\{R}ApiTest` | every operation: success against the response schema, `422`, `401` without a key, `403` without the scope, `404` for another tenant's id, `412` stale version, `428` missing confirmation, `409 not_deleted`, `409 preview_stale`, `409 blocked` |
| `Contract\{R}McpTest` | every tool is listed with its schema; each succeeds; `_delete_permanently` without a token changes nothing and returns the preview |
| `Isolation\{R}IsolationTest` | tenant B cannot read, list, update, delete, restore, preview or hard-delete tenant A's row, through the API, MCP or the UI |
| `Ui\{R}UiTest` | the list renders both tabs; the create button; each row's kebab holds exactly the actions for its state; no destructive control outside a kebab; create and edit post through the API and show inline errors; the delete modal; the permanent-delete modal shows the preview and stays disabled while blocked |

## 5 Delete rules for every relation

**Soft delete never changes child rows.** Children of a soft-deleted parent are inactive by inheritance: queries join the parent and treat a deleted parent as deleted. Restore brings the parent back and the children with it, exactly as they were. **Hard delete** applies one rule per relation: **cascade** (the children go in the same transaction), **block** (refused, the blockers named in the preview) or **detach** (the reference becomes NULL; a text snapshot such as the address or key label stays on the child). Hard delete works only on a soft-deleted row (section 4).

| Parent → child | While the parent is soft-deleted | Hard delete of the parent |
|---|---|---|
| Tenant → child tenants (slice 12) | deleted by inheritance: the children's own rows are unchanged, yet their keys do not authenticate (`401`), their members cannot open them, nothing of theirs is checked, refreshed or delivered (DNS, connections, SNS feedback gets the neutral `403`, webhooks), and their queued messages are held as `tenant_deleted`, not failed. Restoring the parent brings them back as they were. A child cannot be restored while its parent is deleted (`409 parent_deleted`) | **block** while any child exists, soft-deleted ones included (the preview names them; the foreign key is `ON DELETE RESTRICT` as well) |
| Tenant (parent) **suspended** → child tenants | (not a delete) every child stops sending at once: its mail is held as `tenant_suspended` and goes out when the parent is active again. The children's own status does not change, and their keys and people keep reading and managing. Stated in the API (`sending.reason` of each child), on the child tenants' page and here, so no child keeps sending under a suspended parent | — |
| Tenant → memberships | members cannot open the tenant | **cascade** |
| Tenant → API keys | keys do not authenticate (`401`) | **cascade** |
| Tenant → SES connections, sending domains, DNS records | nothing sends | **cascade** |
| Tenant → suppressions | (nothing sends) | **cascade** |
| Tenant → raw provider events | kept; new feedback for its connections gets the neutral `403` and is not stored | **cascade** (their bodies carry addresses) |
| Tenant → messages, bodies, attempts, events | queued messages are held, not failed | **cascade**; **block** while any message is `sending` |
| Tenant → webhook endpoints and deliveries | no deliveries are attempted | **cascade** |
| Tenant → notices (#304) | kept; no notice e-mail is sent | **cascade** |
| Webhook endpoint → its notices (#304) | an open notice stays open | resolved when the endpoint is deleted (soft delete); the notice stays, its subject a public id only |
| Tenant → usage, audit events | kept (retention still deletes those past their periods, #345) | **cascade**; one platform audit event "tenant erased" records the public id, who and when |
| Tenant → jobs | its jobs are not claimed | **cascade** queued jobs; **block** while one is running |
| User → sessions | every session is revoked at once (not restored by restore) | **cascade** |
| User → memberships | the user cannot sign in | **cascade** |
| User → set-password link | the link does not work | **cascade** |
| User → view-as records (as the operator or the one viewed; work item #334) | a running view-as ends at once (its session goes, `user.view_as_ended` with reason `ended`) | **cascade**; the audit events of the view-as stay (detached like every audit event) |
| Membership → its user (an account made by *Add member* included) | the account stays | the account stays; an operator deletes it on the Users page |
| User → audit events (as actor), API keys (`created_by`) | kept | **detach**, the actor's name kept as a label |
| User (the last active platform operator) | soft delete **blocked** | hard delete **blocked** |
| Membership (the last owner of a tenant) | soft delete **blocked** | hard delete **blocked** |
| API key → messages (`api_key_id`), audit events | kept; the key does not authenticate | **detach**, the key's label kept |
| SES connection → sending domains | its domains do not send; their queued messages are held | **block** while any domain uses it, soft-deleted ones included |
| SES connection → quota samples | kept | **cascade** |
| SES connection → messages, raw provider events | kept | **detach** |
| Sending domain → DNS records | not checked | **cascade** |
| Sending domain → messages | new sends from it are refused (`422 domain_deleted`); queued ones are held | **block** while any is `queued` or `sending`; **detach** the rest (the from address stays on the message) |
| Sending domain → API keys' domain restriction | keys cannot send from it | **detach**: removed from every key's list in the same transaction; the preview names keys left with an empty list (they can then send from no domain) |
| Message → attempts, events | hidden with the message | **cascade** |
| Message → body | hidden | **cascade** when no other message uses the body, otherwise kept |
| Message → webhook deliveries about it | kept | **cascade** (their bodies carry the address) |
| Message in `queued` or `sending` | soft delete **blocked**: cancel it first | (only soft-deleted messages can be hard-deleted) |
| Webhook endpoint → deliveries | pending deliveries pause; restore resumes them | **cascade** |
| Retention (slice 13), not a delete of a parent | a message past the ledger goes with its attempts, events, outbox events and webhook deliveries (**cascade**); a body past its days loses its MIME, the row and the ledger stay; nothing in flight, pending or unprocessed is touched | the tenant's `usage_daily` counts and audit events go after their own periods (30 days by default, #345; decisions 10 and 11), never with the ledger; erasing the tenant takes them all at once |
| Suppression | no children: soft delete releases the address, restore suppresses it again | erases the address for good |

## 6 Data model

Every table below carries the columns of section 4 ("Rows") unless marked append-only. All `utf8mb4`, InnoDB, `DATETIME(3)` in UTC. Addresses are stored encrypted (libsodium, master key from the environment, the row identity as associated data) with a keyed lookup hash beside them.

| Table | Slice | Key columns beyond the common ones |
|---|---|---|
| `schema_migrations` | 0b | `name`, `checksum`, `applied_at` (the migrator's record) |
| `jobs`, `job_attempts`, `dead_letters`, `scheduler_runs` | 0b | HeySender's queue with `tenant_id` (NULL for system jobs); append-only |
| `users` | 1a | `email`, `live_email` (unique), `name`, `password_hash`, `is_operator`, `theme`, `last_sign_in_at` |
| `sessions` | 1a | `user_id`, `token_hash`, `ip`, `user_agent`, `last_seen_at`, `expires_at`; hard delete only; `view_as_id` (#334, `0015_view_as.sql`) marks the session of an operator viewing as the user |
| `view_as` | #334 | `operator_user_id`, `operator_session_id`, `target_user_id`, `ticket_hash` (HMAC, unique, cleared once used), `ticket_expires_at`, `session_id`, `ip`, `started_at`, `expires_at`, `ended_at`, `end_reason`; both users `ON DELETE CASCADE` |
| `audit_events` | 1a | `tenant_id` NULL for platform events, `actor_type`, `actor_id`, `actor_label`, `action`, `target_type`, `target_public_id`, `ip`, `detail`; append-only |
| `tenants` | 1a | `name`, `status`; `limits` JSON (`{"daily_messages": n}`, slice 10, `0013_usage.sql`); `parent_tenant_id` (slice 12, `0014_parent_tenants.sql`): NULL for a top-level tenant, else the parent's id, one level, foreign key `ON DELETE RESTRICT`, index `(parent_tenant_id, deleted_at, public_id)`; `retention` JSON (`{"message_bodies_days": n, "ledger_days": n}`, slice 13, `0016_retention.sql`; `audit_days` and `usage_days` added by #345, with the index `(tenant_id, created_at)` on `audit_events` in `0019_audit_usage_retention.sql`); `soft_bounces` JSON (`{"bounce_days": n, "within_days": n}`, #291, `0017_soft_bounces.sql`, which also adds the suppression reason `soft_bounced`) |
| `memberships` | 2 | `tenant_id`, `user_id`, `role`; unique live `(tenant_id, user_id)` |
| `password_tokens` | add member | `user_id` (unique: one link per person), `token_hash` (HMAC under a key derived from `APP_KEY`), `created_at`, `expires_at`; hard delete only: a used link is deleted at once, the hourly prune job deletes expired ones, erasing the user cascades |
| `api_keys` | 1a | `name`, `prefix`, `secret_hash` (HMAC-SHA-256 under a key derived from `APP_KEY`), `scopes`, `expires_at`, `last_used_at`; `domain_restricted` and the join table `api_key_domains` (`api_key_id`, `sending_domain_id`) arrived with slice 5 |
| `ses_connections`, `ses_quota_samples` | 4 | `region`, `access_key_id`, `secret_access_key_encrypted`, `state`, `configuration_set`, `sns_topic_arn`, `feedback_token`, `sandbox`, `max_24h_send`, `max_send_rate`, `sent_last_24h`, `last_checked_at`, `last_error` (HeySender's `provider_connections`, SES only) |
| `sending_domains`, `dns_records` | 5 | `ses_connection_id`, `domain`, `live_domain`, `state`, `dkim_status`, `dkim_tokens`, `mail_from_domain`, `mail_from_status`, `verified_at`; records: `purpose`, `type`, `name`, `expected_value`, `seen_value`, `status`, `checked_at` |
| `suppressions` | 6 | `email_hash`, `live_email_hash`, `email_encrypted`, `reason`, `source`, `note`; unique live `(tenant_id, live_email_hash)` |
| `message_bodies`, `messages`, `delivery_attempts`, `delivery_events` | 7 | HeySender's ledger without the newsletter columns: one message row per recipient, one body per submission (`sub_`: `idempotency_key` unique per tenant, `request_hash`, `mime_encrypted`, `size_bytes`, `message_id_header`); messages: `body_id`, `sending_domain_id`, `ses_connection_id`, `from_email`, `to_email_encrypted`, `to_email_hash`, `subject`, `tags`, `state`, `reason`, `last_error`, `attempts`, `provider_message_id`, `scheduled_at`, `lease_owner`, `lease_until`, `accepted_at`; attempts and events append-only. Slice 13 added `message_bodies.purged_at` (the MIME emptied by retention) and the retention indexes `(tenant_id, created_at)` on messages, webhook deliveries and usage marks, `(tenant_id, received_at)` on raw events and `(tenant_id, purged_at, created_at)` on bodies |
| `provider_raw_events` | 8 | `ses_connection_id` (NULL once the connection is erased), `provider`, `checksum` (unique: the connection and the SNS `MessageId`), `sns_message_id`, `sns_type`, `topic_arn`, `event_type`, `provider_message_id`, `payload_encrypted`, `size_bytes`, `state`, `note`, `received_at`, `processed_at`, `replays`, `last_replayed_at`; append-only. Slice 8 also added to `messages` the feedback states and `delivered_at`, to `delivery_events` a unique `dedupe_key`, and to `ses_connections` `paused_reason` and the subscription columns |
| `outbox_events`, `webhook_endpoints`, `webhook_deliveries` | 9 | HeySender's migration 0003 with `tenant_id` (`0012_webhooks.sql`); endpoints with the common resource columns, both secrets encrypted; deliveries append-only, the body encrypted, one original per endpoint and event (`redelivery_of` for the others) |
| `notices` | #304 | `kind`, `subject_type`, `subject_public_id`, `title`, `body`, `state` (`open`, `dismissed`, `resolved`), `email_state` (`pending`, `sent`, `skipped`), `email_note`, `closed_at`, `closed_by_label` (`0018_notices.sql`); hard delete only (retention, tenant erasure) |
| `usage_daily`, `usage_subjects` | 7 | `tenant_id`, `day`, `metric`, `count`; `usage_subjects` holds which message was counted, so a message counts once however often its job runs; read by `GET /v1/usage` (slice 10), which adds the metrics of feedback and API requests |

The architecture test `CodeRulesTest::testEveryTableCarriesTenantIdOrIsAListedSystemTable` holds the line: a table without `tenant_id` must be on its short list with a reason (today: `schema_migrations`, `job_attempts`, `dead_letters`, `scheduler_runs`; slice 1a added `users` and `sessions`, which belong to people, not tenants, and `tenants` itself; *Add member* added `password_tokens`, which belongs to a person too; work item #334 added `view_as`, which belongs to two people).

## 7 File structure

As it will be at the end of phase 1. Names: classes are singular nouns (`Domain`, `DomainRepository`), tables plural snake case, API paths plural kebab case (`/v1/ses-connections`), MCP tools snake case (`ses_connections_list`), template folders snake case.

```
bin/                  test, migrate, worker, scheduler, healthcheck (0b)
                      mailkern  operator commands: user:create-operator (1a)
                      mcp       the MCP server on stdio, --as=<operator e-mail> (1a)
database/migrations/  NNNN_<what>.sql, one change per file, never edited once applied
docker/               entrypoint.sh, nginx/, php/, supervisor/ (0b)
docs/                 PLAN.md, PROGRESS.md, REUSE.md (the HeySender commit behind every copied file)
openapi/              mailkern.yaml: every operation and schema in one file (1a; split into paths/ only if it
                      grows past what one file reads well)
public/               index.php; assets/ built into the image (app.css, app.js)
resources/            css/app.css (HeySender's tokens), js/app.js (kebab, modal loader, type-to-confirm,
                      inline validation, toasts, copy)
src/
  Kernel/             Config, Services (the wiring), Clock, Ids, Json, Logger, Secrets (keys derived from
                      APP_KEY), Failure (refusals with status and code), Fields (validation), Time, RedisProvider
  Db/                 Connection, Migrator, ResourceRepository (the shared SQL of section 4), ListQuery, Page
  Http/               Request, Response, Router (path parameters), Problem, HttpKernel
  Api/                OpenApi (loader), Operation, SchemaValidator, Api (access, scope, body checks, dispatch),
                      ApiRequest, ApiResult; <Resource>/<Resource>Controller.php, one handler per operation
  Mcp/                Server (JSON-RPC 2.0), ToolCatalog (from OpenAPI); transports in bin/mcp and HttpKernel
  Ui/                 View (Twig), UiContext (in-process API calls as the signed-in person), Pages, Flash,
                      ResourceDefinition + ResourcePages (one generic set of pages per resource), Definitions,
                      FormInput, AccountPages, UiRoutes
  Auth/               ApiKeyAuthenticator, SessionAuth (sign-in, sessions, CSRF, failed sign-in limit), SetPasswordLinks
  Audit/              AuditEvent, AuditLog
  Tenancy/            Actor (who acts, the tenants they reach, their scopes there), Scope, Role, Access,
                      SendingPolicy + SendingDecision (2)
  Memberships/        Membership, MembershipRepository, MembershipService, MembershipRules (2), MemberAdded
  Deletion/           DeletionPlan (the preview), ConfirmTokens, ActorReferences (the detach rule), NotDeleted
  Health/             HealthCheck, Heartbeat, TcpProbe
  Jobs/               JobQueue, Worker, Scheduler, Tasks/, Handlers/
  Testing/            TestRunVerdict
  LiveCheck/          bin/ses-live-check (work item #21): SesLiveCheck, ConnectionVerdict, SendGuard, Recipients,
                      KeyFile, ApiKeySecret, Masker, Report, Plan, ApiClient, StreamHttp; no other Mailkern code
  Users/ Tenants/ ApiKeys/ SesConnections/ Domains/ Suppressions/ Messages/ Feedback/ Webhooks/ Usage/
                      each: <Name>.php (readonly record), <Name>Repository.php (tenant-scoped SQL),
                      <Name>Service.php (rules, audit, transactions), <Name>Rules.php (validation)
  Delivery/           HeySender's provider layer: Providers/, Providers/Ses/, Mime/
templates/            layout.twig (with #kebab-layer for row menus); components/macros.twig (page_header, kebab_button,
                      kebab_menu, field, badge); auth/; account/;
                      modals/ (confirm, delete_permanently, revoke_session); resource/index.twig and
                      resource/form.twig, shared by every resource and driven by its ResourceDefinition
tests/                Unit/ Integration/ Isolation/ Contract/ Mcp/ Ui/ Architecture/ Browser/ E2e/ Support/ Fakes/
                      Fakes: RecordingSesClient, FakeDnsResolver, RecordingHttpClient
Dockerfile, docker-compose.yml (Coolify), compose.local.yml (local + Mailpit + tests), .env.example
```

## 8 Reusing HeySender's code

Source: `C:\Projects\heysender.io`, read-only. Bring it over, do not write it again. Each file is copied with its tests, namespace renamed, then adapted in a separate commit inside the same pull request so the diff against the original stays readable; `docs/REUSE.md` (started by slice 1) records the HeySender commit of every copied file. Fixtures are checked on the way in: example domains only.

**Copied in slice 0b:** `Db/Connection`, `Db/Migrator` (the version table is now the first migration), `Kernel/Clock`, `SystemClock`, `FrozenClock`, `Json`, `Jobs/*` (JobQueue, Worker, Scheduler without cron expressions, Job, JobContext, JobHandler, JobRegistry, NonRetryableJobException), the one-image nginx + PHP-FPM + supervisord layout. `Kernel/Ids` keeps HeySender's ID shape on `random_bytes` instead of `symfony/uid`.

**Copied as is in later slices (namespace and the noted renames only):** `Delivery/Providers/*` interfaces and value objects (no ties at all), `Providers/Ses/SesProvider`, `SesClientFactory`, `SesEventNormalizer` (tags `mk_msg`, `mk_tnt`), `Feedback/NormalizedEvent`, `SnsVerifier`, `HttpCertFetcher`, `Mime/MimeBuilder`, `Messages/StreamPolicy`, `Shared/Crypto/Encryptor`, `LookupHasher`, `Shared/RateLimit/RateLimiter`, `Shared/Outbox/*`, `Integrations/Webhooks/WebhookService`, `WebhookSigner`, `SsrfGuard`, `WebhookDeliveryJob`, `WebhookRetryTask`, `WebhookOutboxSubscriber`.

**Adapted, with these interfaces replacing HeySender's ties:**

| HeySender tie | Mailkern replacement |
|---|---|
| `Billing\Entitlements` (sending allowed or blocked) | `Tenancy\SendingPolicy::for(Tenant $tenant): SendingDecision` (slice 2: deleted or suspended tenants do not send); slice 10 adds `SendingPolicy::forDispatch(Tenant $tenant, int $usedToday)` for `tenants.limits` (the daily message limit: held, never dropped) |
| `Billing\UsageService` (meter deliveries) | `Usage\UsageRecorder::record(int $tenantId, string $metric, int $quantity, string $subjectType, string $subjectId, ?string $at)`, idempotent per subject, on the day it happened (`$at`), and `increment` for API requests; writes `usage_daily`. Read by `Usage\UsageService` (slice 10) |
| `Audience\SuppressionService` and raw suppression queries | `Suppressions\SuppressionList::activeReasons(int $tenantId, string $emailHash)` (usable inside the dispatcher's transaction) and `add(...)` |
| `Audience\ContactService`, `EventService`, contacts, topics | removed: Mailkern has no contacts. A customer that keeps contacts (HeySender) learns of bounces and complaints from Mailkern's webhooks |
| `Tenancy\TenantContext` (account + workspace), `Permissions` | `Tenancy\Actor` (the tenants a person reaches and their role in each, or a key's tenant and scopes) and `Tenancy\Access::requireTenant()`, `requireScope()` (slice 2) |
| `Identity\ApiKeyService`, `Http\ApiProblem`, `Http\Cursor` | Mailkern's `ApiKeys\…`, `Http\Problem`, `Http\Cursor` |

Adapted files: `Messages/Dispatcher` (keeps the lease, the race-safe suppression recheck, the three rate buckets as platform, tenant and connection, the timeout wait and the reconcile; drops composing, footer, tracking and web version, because the body is final MIME when queued), `Messages/MessageService`, `QueuedMessage`, `DispatchJob`, `Feedback/FeedbackProcessor` (no contact branch), `AnomalyGuard` (pauses a sending domain; thresholds 0.1 % complaints, 5 % hard bounces, minimum sample 50, window 1,000), `SnsIngestService`, `Connections/ConnectionService`, `ConnectionWizard` (SES only), `Tasks/DeliveryReconcileTask`, `ConnectionRefreshTask`.

**Left behind:** `Tracking/*`, `Preferences/*`, `WebVersion/*`, the composers (`ComposerRegistry`, `MessageComposer`, `HtmlText`, `ComposedEmail`, `WebVersionPlaceholder`), `TestSend`, `DeliverabilityStats`, `SenderProfileService`, `AdminNotifier`, `ConnectionMailTransport`. `Replies/*` is reread for the phase 2 inbound slice, `Dns/CloudflareDns` and `DnsSetupService` for the phase 2 Cloudflare slice, `Providers/Smtp/SmtpProvider` only if the owner wants an SMTP relay (decision 8).

**Tests that come with the code:** `DeliveryMimeBuilderTest`, `DeliverySesNormalizerTest`, `DeliverySnsVerifierTest`, the rate and DKIM parts of `DeliveryHeuristicsAndWizardTest`, `DeliveryPipelineTest`, `DeliveryFeedbackTest`, `DeliverySesConnectionTest`, the reconcile and refresh parts of `DeliveryLinksAndTasksTest`, `WebhookTest`, `Fakes/RecordingProvider`; section 9 names where each lands.

## 9 Slices

One pull request each, in this order. Each leaves the product working and tested and delivers its resource whole per section 4. A slice that needs a new runtime dependency asks the owner first (`nx ask`, decision 7); the dependencies are named per slice below. A slice that changes Docker, compose or `.github` waits for the owner's approval.

### Done

- **Slice 0, plan and skeleton** (PR #1, merged as `87291d4`).
- **Slice 0b, the Docker environment for Coolify and the platform base** (PR #2, merged as `9e7c13c`): the image (PHP 8.5 FPM on Alpine, nginx, supervisord, non-root), `docker-compose.yml` for Coolify (web, worker, scheduler, MariaDB 12.3, Redis 8.10; named volumes, health checks on every service, no host ports, required secrets as `${VAR:?}`), `compose.local.yml` with Mailpit and the `tests` service, `.env.example`, `.github/workflows/ci.yml` (manual dispatch only), `GET /healthz`, the migration runner and the first two migrations, the job queue with worker and scheduler doing real work (lease recovery, pruning), `bin/test` running in the Linux container. 54 tests.

### Slice 1a: the kernel, users, tenants and API keys, with the API, MCP and UI frame (PR #4, merged as `89e4077`)

The owner asked for "slice 1a" as the kernel, tenants, API keys with their scopes, `GET /v1/me` and key management. That is what planned slices 1 and 3 hold, plus the tenant itself from slice 2: a key needs a tenant to belong to, and the UI needs people who sign in. So slice 1a is planned slices 1 and 3 and the tenant part of slice 2. Memberships stay in slice 2: until then UI users are platform operators, and other users see only their own profile and sessions.

- **Kernel and frame:** `APP_KEY` (64 hexadecimal characters, required; separate keys derived from it for the API key HMAC, sessions, CSRF and confirmation tokens); the router with path parameters; the OpenAPI loader, the schema validator (request bodies checked against the operation's schema, errors worded like the Rules) and `Api\Api` (who may call: `x-mailkern-access`; which scope: `x-mailkern-scope`); the shared resource SQL (`Db\ResourceRepository`) with the list contract (`state`, `limit`, `cursor`, `q`); the confirmation token and deletion preview (`Deletion\ConfirmTokens`, `DeletionPlan`, `ActorReferences` for the detach rule); the audit trail; the MCP server (JSON-RPC 2.0: `initialize`, `ping`, `tools/list`, `tools/call`) on stdio (`bin/mcp --as=<operator e-mail>`) and HTTP (`POST /mcp` with an API key, or the session cookie plus `X-CSRF-Token`); the UI shell from HeySender, its tokens, the kebab menu, in-app modals, toasts, and generic resource pages driven by one definition per resource; Tailwind built in a Node stage of the image; sign-in with CSRF and a failed sign-in limit (10 per 15 minutes per address and per IP); `bin/mailkern user:create-operator` (prints an initial password).
- **Resources:** `users`, `sessions`, `tenants`, `api_keys`, `audit_events` (migration `0003_tenants_users_api_keys.sql`, which also adds the foreign key from `jobs.tenant_id`, `ON DELETE RESTRICT`). Operations, each with its MCP tool: `me.get`, `me.update`, `me.sessions.list`, `me.sessions.revoke`; `users.*` and `tenants.*` (list, create, get, update, delete, restore, permanent delete preview, permanent delete) plus `users.sessions.list` and `revoke`; `api_keys.*` nested under `/v1/tenants/{tenant}/api-keys`; `audit_events.list` and `get`. UI pages: *Tenants*, *API keys* (per tenant, with the secret shown once in a modal), *Users*, a user's *Sessions*, *Audit log* (operators); *Your profile* and *Sessions* (everyone).
- **Rules:** e-mail unique among live users; a password of 12 to 200 characters that is not one repeated character and not the e-mail address or the name (the 10,000-common-passwords list is left out: it would be a data file to maintain, and the failed sign-in limit covers guessing); the last active operator can be neither deleted nor demoted; a password change signs the user out everywhere (from the profile: everywhere but the current session); scopes `api_keys:read`, `api_keys:write`, `api_keys:delete`, `audit:read`, default the two read scopes, and a key can never grant a scope it does not hold; the delete rules of section 5 for tenants (keys, audit events, jobs), users (sessions, detach) and API keys (detach).
- **Left for the slice that brings what they act on:** the soft-deleted tenant's jobs not being claimed (slice 7, the first tenant jobs); the block by child tenants (slice 12); domain restriction of keys (slice 5).
- **Dependencies (decision 7, question 222, answered "Yes, add all four"):** `twig/twig`, `symfony/yaml`, `opis/json-schema`, and `@tailwindcss/cli` in the image's Node build stage. `nikic/fast-route` and `vlucas/phpdotenv` are not needed: the router is Mailkern's own, and settings come from the container environment.
- **Tests (200, every suite in the Linux container):** the classes of section 4 for each resource, under the names `Unit\{Tenant,User,ApiKey}RulesTest`, `Integration\{Tenant,User,ApiKey}ServiceTest` (the repositories are exercised through them), `Integration\SessionAuthTest`, `Contract\{Tenants,Users,ApiKeys,Me,Audit}ApiTest`, `Contract\OpenApiContractTest` (every route described and routed, the conventions, every scoped operation refusing a key without its scope), `Mcp\McpTest`, `Isolation\TenantIsolationTest` (driven by the OpenAPI file, over HTTP and MCP), `Ui\{SignIn,ResourcePages,AccountPages}Test`, `Architecture\UiRulesTest`.

### Slice 2: memberships (PR #5, merged as `a51a001`)

People who are not platform operators now reach tenants: through a live membership of a live tenant, with the scopes of their role there.

- **Resource:** `memberships` (migration `0004_memberships.sql`): `tenant_id`, `user_id`, `role` (`owner`, `member`, `viewer`), unique among live rows per tenant and person through the generated column `live_user_id`; foreign keys to tenants and users with `ON DELETE CASCADE`. Operations, each with its MCP tool except the preview: `members.list`, `create`, `get`, `update`, `delete`, `restore`, `permanent_delete_preview`, `delete_permanently` under `/v1/tenants/{tenant}/members`. A member is added by the e-mail address of an existing active user (people who are not operators cannot list users); the membership shows the person's e-mail, name and whether their account is live.
- **Roles and scopes:** new scopes `members:read`, `members:write`, `members:delete` (keys can hold them too). `owner` holds every scope; `member` holds `api_keys:read`, `api_keys:write`, `audit:read`, `members:read`; `viewer` holds the three read scopes. The roles are checked exactly like a key's scopes: an API key's in `Api\Api` before the handler, a member's in the service once the tenant is known (`Access::requireScope($actor, $scope, $tenantId)`), because a person's scopes differ per tenant. A person without any live membership gets `403 member_required` on every tenant operation; another tenant's records are 404, as for keys.
- **Rules:** nobody grants, changes, removes or restores a role whose scopes they do not hold in the tenant (`403 role_escalation`), so only an owner (or an operator) manages owners and a key with the members scopes manages viewers only; the last live owner whose account is live can be neither removed nor demoted (`409 last_owner`); adding someone already a member is `422 /email taken`, an unknown or deleted address `422 /email not_found`; restore is refused while another membership of the same person is live (`restore_conflict`) and while the tenant or the person is deleted (`parent_deleted`). The actor is rebuilt from the database on every request, so a removed membership or a deleted tenant takes effect on the next request; a suspended tenant keeps its members.
- **Delete rules (section 5):** tenant hard delete cascades its memberships and its preview counts them; user hard delete cascades theirs and its preview counts them; a soft-deleted tenant is out of reach for its members and restoring it lets them back in; a membership has no children.
- **Sending:** `Tenancy\SendingPolicy::for(Tenant): SendingDecision`, one pure rule for every later sending path: a deleted or suspended tenant does not send (one exception since #1779: a suspended tenant sends the mail server's expiry notice). Shown now as `sending: {allowed, reason}` on every tenant in the API.
- **Members elsewhere:** `GET /v1/me` lists the person's tenants with role and scopes (`memberships`); the audit log is open to members with `audit:read`, one tenant at a time (`?tenant=` is required for them, `422 /tenant` otherwise), and platform events stay with operators.
- **UI:** *Members* per tenant (list, add by e-mail, change role, remove, restore, delete permanently, all from the kebab menu and in-app modals); a tenant's pages share a header with the breadcrumb, the person's role and the tabs *API keys*, *Members*, *Audit log* (the tenant's own audit page is new); members find their tenants in the sidebar and on their profile, land in their first tenant after sign-in, and see only the buttons their role allows (the API refuses the rest anyway); the tenant's kebab menu links to all three pages.
- **Departures from the plan:** no `Tenancy\TenantContext` class: the `Actor` already carries the tenants a person reaches and their role in each, and `Access` does the checks, so a second object would only repeat them (section 2 and the table in section 8 now say so). `SendingPolicy` takes the `Tenant` rather than its id, so it stays a pure function; tenant limits join it in slice 10. Soft-deleting a person who is a tenant's last owner is not blocked: operators delete people, and an operator can still manage that tenant.
- **Tests (every suite in the Linux container):** `Unit\MembershipRulesTest`, `Unit\RoleAndActorTest`, `Unit\SendingPolicyTest`; `Integration\MembershipServiceTest` (adding by e-mail, roles deciding what members may do, escalation, last owner, version checks, removal ending access at once, restore conflicts and deleted parents, a deleted or suspended tenant and its members, permanent delete, cascades from user and tenant hard delete, search), the membership counts in `Integration\TenantServiceTest` and `UserServiceTest`; `Contract\MembersApiTest` and, in `Contract\OpenApiContractTest`, members in the full-set check and every scoped operation refusing a member whose role lacks the scope; `Mcp\McpTest::testAnOwnerManagesMembersThroughTheToolsWithTheSameRules`; `Isolation\TenantIsolationTest` (every tenant operation over HTTP for a key and for an owner of another tenant, every tool over MCP for both, a member reading only their tenant's audit log and members, a person without a membership refused every tenant operation, owners refused every operator operation); `Ui\MemberPagesTest`.

### Add member creates the account (PR #10, merged as `2f9ab72`)

The owner, after trying to add a member: a tenant owner could only add people who already had an account, and creating accounts was an operator's job, so adding a colleague took two people and a password chosen by someone else. Now *Add member* creates the account when the address has none. The flow, the rules and what a caller can learn are in section 3, "Flows". The model is unchanged (users, tenants, memberships, the operator flag); only the add-member operation changes, plus the new link operation.

- **Replaces** slice 2's rule that an unknown or deleted address is `422 /email not_found`: such an address now needs `name` and gets a new account. A deleted account stays deleted and untouched.
- **New:** migration `0005_password_tokens.sql`; `Auth\SetPasswordLinks`, `Users\PasswordTokenRepository`, `Memberships\MemberAdded`; the operation `members.set_password_link` with its MCP tool; `invited` and the once-only `set_password` on the membership; `name` on `MembershipCreate`; the public page `/set-password/{token}`; the kebab action and the link modal; MCP tool descriptions now carry the operation's description.
- **Unchanged:** one live membership per tenant and person, the last-owner rule, soft and hard delete and restore, the cascades, role escalation.
- **Tests:** `Unit\MembershipRulesTest` and `Unit\NewAccountRulesTest`. `Integration\AddMemberAccountTest` covers:
  - the account and membership in one transaction, and the rollback when the membership insert fails;
  - a known account only attached;
  - no operator created this way;
  - the link working once, expiring after 72 hours, unusable after a replay, after a newer link, or with a wrong token, and the rate limit;
  - no link for an account in use or one belonging to another tenant;
  - removal leaving the account, and erasure cascading the link.

  Also `Integration\JobsTest` (the prune), `Contract\AddMemberAccountApiTest` (401, 403, 404 for another tenant, 409 and 422), the tightened `Isolation\TenantIsolationTest` (an invited account in the other tenant, no account or link created there), `Mcp\McpTest`, and `Ui\AddMemberPagesTest` (no browser dialog). The real-browser proof is `tests/Browser/add-member-proof.mjs`, with screenshots in `docs/screenshots/2026-12-03-add-member/`.

### Add member shows an initial password (work item #33, PR #16, merged as `8722e6e`)

The owner's fix to the flow above: a set-password link was one more thing to explain, and Mailkern sends no e-mail yet, so the owner had to copy a long link and the person had to open it within 72 hours. Now the person adding the member copies an e-mail address and a password, or one ready invitation text, and the person signs in as usual. The flow, the rules, what a caller can learn and the risk are in section 3, "Flows"; the decision is in section 12.

- **Replaces** the set-password link on `members.create` (`set_password` becomes `initial_password`) and `members.set_password_link` (now `members.initial_password`, `POST …/members/{member}/initial-password`, the tool `members_initial_password`, the kebab action *New initial password*).
- **New:** migration `0010_must_change_password.sql` (`users.must_change_password`); `Auth\InitialPassword`; `must_change_password` on the user in the API; `POST /v1/me/password` (`me.choose_password`) and the page `/choose-password`; the hold in `HttpKernel::authenticate` and the UI's signed-in gate; *Add member* in an in-app modal with a `fetch` submit and a list refresh on close (`createInModal`, `X-Mailkern-Modal`); the modals `create_form`, `initial_password`, `initial_password_confirm` and `member_added`.
- **Kept for now:** the public page `/set-password/{token}` with `Auth\SetPasswordLinks` and `password_tokens`, for links issued before this change. (Removed in #1552, migration 0064.)
- **Tests:**
  - `Unit\InitialPasswordTest` (length, alphabet, pattern, uniqueness, Argon2id) and `Unit\NewAccountRulesTest` (`awaitingOwnPassword`, `forChosenPassword`).
  - `Integration\AddMemberAccountTest`: the transaction and its rollback; the initial password neither in the audit trail nor in the log; the forced change and its refusals; the dead initial password; *New initial password* only while the person has not chosen one, never for an account in use, in another tenant or an operator; a known account only attached; the sign-in limit; legacy links still working.
  - `Contract\AddMemberAccountApiTest`: the once-only `initial_password`, the held session (403 `password_change_required`, MCP too), `me.choose_password` (200, 409, 422), and 401, 403, 404 for another tenant, 409 and 422 against the schemas.
  - `Isolation\TenantIsolationTest`, `Mcp\McpTest` (the tools add and renew, the password returned once), `Ui\AddMemberPagesTest` (the modal fragments, no browser dialog, the modal text, both copy buttons and the invitation, the no-script fallback, the held session).
  - The real-browser proof is `tests/Browser/add-member-proof.mjs` (60 checks, with a second and a third browser context), which measures that the list does not move. Screenshots are in `docs/screenshots/2026-12-04-initial-password/`.

### Slice 3: merged into slice 1a

API keys and scopes were built in slice 1a. The domain restriction of keys moves to slice 5, where domains exist.

### Slice 4: SES connections (PR #11, merged as `487d609`)

A tenant connects its own Amazon SES account with an access key from its own AWS account. Mailkern checks the key, reads the account, sets up bounce and complaint feedback there, and says in one state what the tenant has to do next. Nothing is sent yet: sending comes in slice 7, the feedback subscription in slice 8.

- **Resource:** `ses_connections` and `ses_quota_samples` (migration `0006_ses_connections.sql`).
  - Names are unique among a tenant's live connections, through the generated column `live_name`.
  - `ses_quota_samples` keeps one row per successful check: sandbox, sending enabled and the quota.
  - Both tables have foreign keys to the tenant, and the samples to the connection, with `ON DELETE CASCADE`.
- **Operations**, each with its MCP tool except the preview, under `/v1/tenants/{tenant}/ses-connections`: `ses_connections.list`, `create`, `get`, `update`, `delete`, `restore`, `check`, `permanent_delete_preview`, `delete_permanently`. The id prefix is `conn_`.
- **Scopes:** `ses_connections:read`, `write` and `delete`. *Check now* needs `write`, because it can create things in the tenant's AWS account. `owner` holds all three; `member` and `viewer` read.
- **The key:**
  - The secret access key is encrypted with `Shared\Crypto\Encryptor` (envelope encryption, from HeySender) under a master key derived from `APP_KEY` (`Secrets::key('encryption')`).
  - The encryption context is the connection's public id, so a ciphertext copied onto another connection does not decrypt.
  - The secret is write-only: answers say `has_secret`, and audit events record only the key ID.
  - A new key pair forgets the account, the key check and the feedback set-up. A new region also forgets the account's facts. Both are checked at once.
- **AWS behind an interface:**
  - `Delivery\Providers\Ses\SesApi` (`call(service, operation, args)`) with `SesApiFactory::open(key, secret, region)`.
  - The real one is `AwsSesApi` on the SDK: STS, SES v2 and SNS clients, 5 s to connect, 10 s per call, no retries inside the SDK.
  - The test environment's is `NoLiveCallsSesApiFactory`, which refuses every call as unreachable. Tests use `Fakes\RecordingSesClient`, strict or scripted by key ID; the browser proof uses the scripted one.
  - `SesProvider` does the work: `verify` (`sts:GetCallerIdentity`), `readAccount` (`sesv2:GetAccount`) and `configureFeedback`. The last creates the configuration set `mailkern-<last 12 of the id>`, the SNS topic `mailkern-feedback-<same>` and the event destination `mailkern` for sends, rejects, bounces, complaints, deliveries, delivery delays and rendering failures, and updates the destination when it already exists. It also keeps HeySender's mapping of send errors to categories (`mapSendError`) for slice 7.
  - `SesProvider::requiredPolicy()` is the narrow IAM policy shown in the UI.
- **The check** (`SesConnectionService::check`, the scheduled `ConnectionRefreshTask` every 10 minutes for connections not checked for an hour, 25 at a time):
  - It asks AWS outside any transaction, then stores what it found only if nobody changed the connection meanwhile. Results do not bump `version`; a change made during the check wins.
  - An unreachable AWS keeps the state and records `last_error`.
  - A person's check is audited as `ses_connection.checked`; a scheduled one that changes the state as `ses_connection.state_changed` by the system.
  - One connection failing does not stop the batch.
- **States** (`SesConnections\ConnectionState::derive`, one pure function, in this order): `paused`; `pending_credentials` (no key, or not checked yet); `credentials_invalid`; `degraded` (AWS switched sending off); `feedback_pending`; `sandbox` (also when unknown); `ready`. Only `sandbox` and `ready` will send (`ConnectionState::SENDING`). Each state comes with a sentence saying what to do next.
- **Delete rules (section 5):**
  - Hard delete cascades the quota samples and the stored key; its preview names both.
  - What Mailkern created in AWS stays there, and the README and the API description say so.
  - Restore is refused while another live connection has the name (`restore_conflict`) or the tenant is deleted (`parent_deleted`).
  - A tenant's hard delete cascades its connections and their samples, and its preview counts them.
- **UI:**
  - *SES connections* is a tenant tab, with the state as a badge and the quota in the list.
  - The create and edit forms show the IAM policy beside them, with *Copy policy*. The edit form's key fields start empty and replace the key only when both are filled; it has a *Paused* box.
  - Each connection has its own page: the state with what to do next, what the last check found, the policy, *Edit* and *Check now*.
  - *Check now* is also in the row menu, through an in-app modal. Creating a connection lands on its page with what the check found.
- **Dependency (decision 7, question 249, answered "Yes: aws/aws-sdk-php ^3.411 with the unused services trimmed"):** `aws/aws-sdk-php` 3.411.1.
  - The SDK's own Composer hook (`removeUnusedServices`, run by `composer dump-autoload` in the image) keeps only `SesV2`, `Sns` and `Sts`, and removes 446 services. That is 5.8 MB instead of about 40.
  - `Sts` is kept beside the two the question named: `sts:GetCallerIdentity` is how a key is checked.
  - Composer resolved Guzzle 8.6.2, which the SDK allows (`^7.8.2 || ^8.0`); the question had said Guzzle 7.
  - `composer audit`: no advisories. No Dockerfile or compose change.
- **Departures from the plan:**
  - The path is nested under the tenant, like API keys and members.
  - `LookupHasher` is not copied: nothing looks a connection up by its key.
  - `ConnectionService` and `ConnectionWizard` are not adapted: one service and the generic resource pages do the work, and the state's sentence replaces the wizard's steps.
  - No SNS subscription yet: it needs the feedback endpoint of slice 8, so the policy already allows `sns:Subscribe`.
  - Hard delete blocked by domains comes with domains in slice 5 (`testHardDeleteIsBlockedByItsDomains` moves there).
  - Members and viewers can read connections; R4 had said owners only.
  - `Architecture\NoLiveCallsTest` covers AWS now; the HTTP client for webhooks gets its guard in slice 9.
- **Tests:**
  - Unit: `Unit\SesConnectionRulesTest`, `ConnectionStateTest` (`testConnectionStateMachineFromPendingCredentialsToReady`) and `SesProviderTest` (`testEverySendErrorMapsToItsCategory`).
  - `Unit\AwsSesApiTest`: the real adapter on the SDK with an in-process handler. The provider's calls pass the SDK's API models, are signed with the tenant's key in its region, and never carry the secret. It also covers error and connection-error mapping, and no retries.
  - `Integration\SesConnectionServiceTest` covers:
    - the check at once on create;
    - the state machine to *Ready* and back;
    - an unreachable AWS and a refused feedback set-up;
    - `testTheStoredSecretIsBoundToItsOwnConnection` and `testAConnectionWithNoKeyOrAnUnreadableSecretIsReportedNotThrown`;
    - a change during the check, and a new region;
    - names, versions, soft delete and restore, and a deleted tenant;
    - the hard delete cascade and the tenant's cascade;
    - roles and scopes;
    - `testRefreshTaskChecksDueSesConnectionsAndSurvivesFailures`;
    - that the test environment never calls AWS.
  - `Contract\SesConnectionsApiTest`: every operation against its schema; 401, 403, 404, 409, 412, 422, 428 and `preview_stale`; and `testTheSecretNeverAppearsInAnyResponseLogOrAuditEvent`, which includes a failure logged while the key is in use.
  - Changed existing tests: `Contract\OpenApiContractTest` (the full set, and role scopes); `Mcp\McpTest::testAnOwnerConnectsAndChecksSesThroughTheToolsAndTheSecretStaysOut`; `Isolation\TenantIsolationTest` (every new operation and tool against another tenant's connection, with a strict fake that expects no AWS call); `Ui\SesConnectionPagesTest`; and `Architecture\NoLiveCallsTest`.
  - The real-browser proof is `tests/Browser/ses-connections-proof.mjs`, run with the new `bin/proof`. Screenshots are in `docs/screenshots/2026-12-03-ses-connections/`.
- **`bin/proof`,** the owner's request after the add-member proof: the browser proofs run in a compose project of their own, `mailkern-proof-<8 hex>`, with named containers. They remove everything they started when they end, also on a failure or Ctrl+C, and clear what crashed proofs left after 30 minutes. The rules are in `src/Testing/TestProject.php` with `bin/test`'s.

### Slice 5: sending domains and DNS records (PR #12, merged as `32b8c11`)

A tenant adds the domains it sends from. Mailkern creates each one as an SES identity in the tenant's own account, through one of its SES connections. It then lists the DNS records the tenant has to publish, looks them up, and says in one state whether the domain is ready. Nothing is sent yet: sending, and the check of a key's domain restriction, come in slice 7.

- **Resource:** `sending_domains`, `dns_records` and `api_key_domains` (migration `0007_sending_domains.sql`).
  - A domain name is unique among a tenant's live domains, through the generated column `live_domain`; another tenant may have the same name.
  - Each domain belongs to one SES connection (`ON DELETE RESTRICT`). The records belong to their domain and go with it (`ON DELETE CASCADE`).
  - The records are generated by the system and never edited by hand. A new check keeps a record's id and its last lookup while its expected value is unchanged.
- **Operations**, each with its MCP tool except the preview, under `/v1/tenants/{tenant}/domains`: `domains.list`, `create`, `get`, `update`, `delete`, `restore`, `check`, `permanent_delete_preview`, `delete_permanently`. The id prefixes are `dom_` and `dns_`. A domain's answer carries its records, so there is no separate records operation.
- **Fields:** `domain` (lower case, no trailing dot, at least two labels; it cannot be changed afterwards: `422 /domain read_only`), `ses_connection_id` (a live connection of the same tenant), `mail_from_domain` (a subdomain of the domain; `mail.<domain>` when left out, `null` for none).
- **Scopes:** `domains:read`, `write` and `delete`. *Check now* needs `write`, because it can create the identity in the tenant's AWS account. `owner` holds all three; `member` and `viewer` read.
- **SES behind the slice 4 interface:** `SesProvider` gains `createIdentity` (`sesv2:CreateEmailIdentity`; an identity that already exists counts as created), `describeIdentity` (`sesv2:GetEmailIdentity`; `null` when it is gone; DKIM tokens that are not plain lower-case letters and digits are dropped) and `setMailFrom` (`sesv2:PutEmailIdentityMailFromAttributes`, with `USE_DEFAULT_VALUE` on MX failure). `requiredPolicy()` allows those three calls. Refusals say what to do (access denied: the policy; limit exceeded: the SES quota of identities); an outage or throttling is transient.
- **DNS behind an interface:** `Domains\Dns\DnsResolver`. The real one, `DnsGetRecordResolver`, uses PHP's own `dns_get_record` (no new dependency). The test environment's `NoLiveDnsResolver` refuses every lookup. Tests use `Fakes\FakeDnsResolver`; the browser proof uses its scripted mode.
- **The records** (`Domains\DnsRecords::expected`, from HeySender's `dnsRecords`):
  - three DKIM CNAMEs, `<token>._domainkey.<domain>` to `<token>.dkim.amazonses.com` (required);
  - for the MAIL FROM domain, an MX `10 feedback-smtp.<region>.amazonses.com` and an SPF TXT `v=spf1 include:amazonses.com ~all`;
  - a DMARC TXT `v=DMARC1; p=none; rua=mailto:dmarc@<domain>` at `_dmarc.<domain>`.

  Only the DKIM records decide the state; the others are advice and show their own status. Each record is judged `found`, `missing` or `mismatch`, with what DNS answered.
- **States** (`Domains\DomainState::derive`, one pure function): `pending` (no usable connection, or the identity is not created yet, with the reason); `verifying` (records not found yet, or SES not done); `verified` (SES signs with DKIM **and** every DKIM record is found); `failing` (it was verified and a DKIM record went missing, or SES gave up on DKIM). Each state comes with a sentence saying what to do next. `verified_at` keeps the first time.
- **The check** (`DomainService::check`, and the scheduled `DomainRefreshTask` `domains.refresh` every 10 minutes: pending and verifying domains not checked for 10 minutes, verified and failing ones not checked for an hour, 25 at a time):
  - It creates the identity when it is missing (also when someone deleted it in the SES console), reads it, sets the MAIL FROM when it differs, looks up every record, and derives the state.
  - As in slice 4, it runs outside any transaction and stores its result only if nobody changed the domain meanwhile; results do not bump `version`.
  - An unreachable AWS keeps what is known and records `last_error`. A DNS lookup without an answer keeps that record's last status.
  - A person's check is audited as `domain.checked`; a scheduled one that changes the state as `domain.state_changed` by the system. Creating a domain, and changing its connection or MAIL FROM, check at once.
- **The connection's side:**
  - A new key or region on the connection starts its domains again (`pending`, records with tokens dropped): the identity lives in one account and region. The connection's audit event names them (`domains_reset`).
  - Hard delete of a connection is blocked while any domain uses it, soft-deleted ones included; the preview names them.
- **API keys' domain restriction:** a key has `domains`: `null` (it may send from every domain of its tenant) or a list of up to 100 live `dom_` ids of its tenant (`422 /domains/<i> not_found`). Stored in `api_keys.domain_restricted` and `api_key_domains`; enforced when sending arrives in slice 7.
- **Delete rules (section 5):**
  - Hard delete cascades the records and detaches the domain from every key's restriction; the preview names keys left with an empty list ("they can then send from no domain").
  - The identity Mailkern created in SES stays there; the README and the API description say so.
  - Restore is refused while another live domain has the name (`restore_conflict`), or the tenant or the connection is deleted (`parent_deleted`). *Check now* is refused on a deleted domain or one whose connection is deleted.
  - A tenant's hard delete cascades its domains and records, and its preview counts them.
- **UI:**
  - *Domains* is a tenant tab between *SES connections* and *Audit log*: the state as a badge, the connection, and "X of 3 found" for DKIM.
  - The create form picks the connection from the tenant's live ones (with the region; a note and a link when there are none) and lands on the domain's page.
  - Each domain has its own page: the state with what to do next, the records table with *Copy* buttons for name and value and each record's status, what the last check found, *Edit* and *Check now*.
  - *Check now* is also in the row menu, through an in-app modal.
  - The API key form has *Only the sending domains ticked below* with a box per domain.
- **Departures from the plan:**
  - The restriction is a join table plus `domain_restricted`, not a `domain_ids` column: the hard-delete detach is a foreign key, and "restricted to nothing" stays apart from "not restricted".
  - No root SPF record: SES sends with its own MAIL FROM (or the custom one), so SPF alignment comes from the MAIL FROM domain. A root SPF would have to be merged with whatever the tenant already publishes, and that is the tenant's call.
  - The path is nested under the tenant, like the other tenant resources.
  - Members and viewers read domains, as with connections.
  - A connection's key or region change resetting its domains, and the block on its hard delete counting soft-deleted domains, are new rules (above).
- **Tests:**
  - Unit: `Unit\DnsRecordsTest` (`testDnsRecordsForDkim`, from HeySender, plus the MAIL FROM and the judging), `DomainStateTest`, `DomainRulesTest`, `SesIdentityTest` (the three SES calls on the real adapter's models, refusals, the policy).
  - `Integration\DomainVerificationTest`: `testADomainIsVerifiedOnlyWhenSesAndDnsAgree`, `testARemovedDkimRecordMovesTheDomainToFailing`, `testSesGivingUpOnDkimIsFailingWithWhatToDo`.
  - `Integration\DomainServiceTest` covers create and the records; a connection without a working key; SES refusing; an AWS outage; a DNS lookup without answer; an identity deleted in the console; a change during the check; foreign and deleted connections; names per tenant; roles; MAIL FROM changes; moving connection; a connection's new key or region; soft delete and restore; `testHardDeleteCascadesItsDnsRecords`; `testHardDeleteDetachesTheDomainFromApiKeysAndNamesKeysLeftEmpty`; the key restriction; the tenant's erase; the scheduled check.
  - `Integration\SesConnectionServiceTest::testHardDeleteIsBlockedByItsDomains` (moved here from slice 4).
  - `Contract\DomainsApiTest`: the whole lifecycle against the schemas, the refusals, and a key's `domains`.
  - Changed existing tests: `Contract\OpenApiContractTest`; `Mcp\McpTest::testAnOwnerAddsChecksAndErasesASendingDomainThroughTheTools`; `Isolation\TenantIsolationTest` (every new operation and tool against another tenant's live and deleted domain, no DNS lookup and no AWS call made); `Architecture\NoLiveCallsTest` (DNS: only the adapter resolves names); `Ui\DomainPagesTest`; the counts of scopes, roles, plans and tabs.
  - The real-browser proof is `tests/Browser/domains-proof.mjs`, run with `bin/proof` (58 checks). Screenshots are in `docs/screenshots/2026-12-03-domains/`. Its first run showed the records table on a phone with only its *Type* column in view, so each record is now a block of its own on narrow screens, and the proof checks that every name, value and *Copy* button is inside the window.

### Slice 6: suppressions (PR #13, merged as `31cb3b0`)

A tenant keeps a list of addresses that must not receive mail from it. Each suppression records why, how it was added, and a note. Releasing an address (soft delete) lets mail reach it again. Restoring it suppresses it again. Erasing it (hard delete) removes the address from the database. Nothing is sent yet: slice 7's dispatcher and slice 8's feedback use `Suppressions\SuppressionList`, which this slice builds.

- **Resource:** `suppressions` (migration `0008_suppressions.sql`).
  - The address is stored twice and never in clear:
    - `email_hash`, a keyed HMAC-SHA256 of the canonical address from `Shared\Crypto\LookupHasher` (key `Secrets::key('lookup')`), for lookup;
    - `email_encrypted`, from `Shared\Crypto\Encryptor` with the suppression's public id as context, for display. A ciphertext copied onto another row does not decrypt.
  - The canonical form (`Shared\Email::canonical`) is trimmed and lower case, at most 254 characters, with a dot in the domain. One address always gives one hash.
  - An address is suppressed at most once among a tenant's live rows, through the generated column `live_email_hash` (a `VARCHAR`: MariaDB builds no persistent generated column over a `CHAR`). Another tenant may suppress the same address. Foreign key to the tenant with `ON DELETE CASCADE`.
  - `reason`, strongest first: `complained`, `hard_bounced`, `soft_bounced` (#291), `invalid`, `unsubscribed`, `manual` (the default). `source`: `manual`, `import` or `feedback`. The system sets the source; the caller cannot (`422 /source unknown_field`). `note`: up to 500 characters.
- **Operations**, each with its MCP tool except the preview, under `/v1/tenants/{tenant}/suppressions`:
  - `suppressions.list` (plus `reason=`), `create`, `get`, `update`, `delete`, `restore`, `permanent_delete_preview`, `delete_permanently`; the id prefix is `sup_`;
  - `suppressions.import`: CSV text in JSON, up to 2 MB and 10,000 rows;
  - `suppressions.export`: the CSV of the active, released or all suppressions in JSON, up to 100,000 rows.
- **Fields:**
  - The address cannot be changed after create (`422 /email read_only`): release the address and suppress the new one.
  - Suppressing an address that is already suppressed gives `422 /email taken`, naming the existing suppression and its reason.
  - Search: a `q` that is an address finds that address exactly (its hash). Any other `q` searches the note, the reason, the source and the id.
- **Scopes:** `suppressions:read` (list, read, export), `write` (suppress, edit, import) and `delete` (release and erase).
  - `owner` holds all three.
  - `member` reads and writes: a colleague can suppress an address, but only an owner can let mail reach it again.
  - `viewer` reads.
- **`Suppressions\SuppressionList`** (implemented by `DatabaseSuppressionList`), for slices 7 and 8:
  - `hashOf(email)`: the lookup hash, or `null` for something that is not an address.
  - `activeReasons(tenantId, emailHash)`: the live reasons. It is a plain read, so it can run inside the dispatcher's transaction.
  - `add(tenantId, email, reason, source, actor, note)` returns `added`, `strengthened` or `unchanged` with the suppression.
    - A stronger reason replaces a weaker one. A weaker or equal one leaves the row as it is.
    - A released address is suppressed anew as a new row.
    - It joins the caller's transaction, and survives a concurrent insert of the same address (the unique key, retried once).
- **Import** (`Suppressions\SuppressionCsv`):
  - Without a header, the first column is the address. With a header, columns are found by name: `email` (or `e-mail`, `email_address`, `address`), `reason` and `note`.
  - It reads a byte order mark, `,` or `;`, and quoted cells over several lines; line numbers are the file's own.
  - Other providers' reason words are mapped (`complaint`, `spam`, `hard bounce`, `bounce`, `unsubscribe` and so on). An empty reason or note takes the request's default.
  - Rows without an address, with an invalid address or reason, or repeated in the file are skipped and reported with their line, the value and why.
  - Addresses already suppressed are counted and left alone.
  - One transaction for the whole import.
- **Export:** the columns are `email,reason,source,note,created_at,deleted_at`. Cells that start with `=`, `+`, `-` or `@` get a leading `'`, so a spreadsheet does not run them as formulas; import strips the `'` again and reads its own export back.
- **Audit:** `suppression.created`, `updated`, `deleted`, `restored` and `erased` hold the suppression's id, reason and source, never the address or its hash. `suppressions.imported` (the counts) and `suppressions.exported` (state and count) are recorded on the tenant.
- **Delete rules (section 5):**
  - Soft delete releases the address. Restore suppresses it again with its reason. Restore is refused while the address is suppressed again by another row (`restore_conflict`), or while the tenant is deleted (`parent_deleted`). A deleted tenant takes no new suppressions.
  - Hard delete erases the row, which holds the address, its hash and its ciphertext; the preview says so (`email_address`, 1).
  - A tenant's hard delete cascades its suppressions, released ones included; its preview counts them.
- **UI:**
  - *Suppressions* is a tenant tab after *Domains*. The address, the reason as a coloured badge, the source, the note and when.
  - The generic create and edit forms. The edit form has no address field.
  - *Import CSV* and *Export CSV* sit beside *Create suppression* (a new `headerLinks` on the resource definition).
    - The import page takes pasted text or a chosen file (read into the text box in the browser), a default reason and note, and shows a report: rows, added, already suppressed, and every skipped row with its line and why.
    - *Export CSV* downloads `suppressions-<tenant>-<state>-<date>.csv` (`/tenants/{t}/suppressions/export.csv`) for the tab in view.
- **Departures from the plan:**
  - Import writes one audit event with the counts, not one per address, so a 10,000-row import does not write 10,000 events.
  - Export is JSON over the API and MCP (the API is JSON only, and an MCP tool answers JSON); the UI serves the same CSV as a download.
  - The reason and source sets are named here; R6 had named neither. HeySender's lock on releasing complaints is left out: releasing is an owner's decision, behind `suppressions:delete` and a confirmation.
  - Members may suppress but not release (above).
  - International domains are taken in their `xn--` form, as for sending domains: the image has no `intl` extension, and adding it would be a new dependency. `Shared\Email` converts a Unicode domain when the extension is there.
  - `preview_stale` cannot arise: a suppression has no children, so nothing can change between the preview and the erase.
- **Tests:**
  - Unit: `Unit\SuppressionRulesTest`, `Unit\SuppressionCsvTest` (headers, separators, quoted lines, skipped rows, limits, formula guard and round trip).
  - `Integration\SuppressionServiceTest`: `testAReleasedAddressIsNoLongerSuppressedAndRestoreSuppressesItAgain`, `testHardDeleteErasesTheAddressFromTheDatabase`, `testImportSkipsInvalidAddressesAndReportsThem`. It also covers storage without the clear address, a ciphertext bound to its row, once per tenant, the restore conflict, versions, roles, a deleted tenant, the tenant's erase, search and filter, and export.
  - `Integration\SuppressionListTest`: `add` and `activeReasons`, stronger and weaker reasons, one tenant never stopping another's mail, the caller's transaction, a released address added anew, refusals.
  - `Contract\SuppressionsApiTest`: the whole lifecycle against the schemas, and the refusals.
  - Changed existing tests: `Contract\OpenApiContractTest`; `Mcp\McpTest::testAnOwnerSuppressesImportsExportsAndErasesAddressesThroughTheTools`; `Isolation\TenantIsolationTest` (every new operation and tool against another tenant's live and released suppression; a shared address, search, export and `activeReasons` per tenant); `Ui\SuppressionPagesTest`; the counts of scopes, roles, plans and tabs.
  - The real-browser proof is `tests/Browser/suppressions-proof.mjs`, run with `bin/proof` (60 checks). Screenshots are in `docs/screenshots/2026-12-04-suppressions/`. Its first run showed that six tenant tabs no longer fit a phone screen: the tab row made every tenant page wider than the window, and a click in a row menu scrolled the page and closed the menu. The tabs now wrap onto a second line.

### Slice 7: messages and the ledger (PR #15, merged as `06e065e`)

A tenant sends mail through its own SES. One call stores the final MIME once and one message per recipient. The worker's `delivery` lane hands each message to SES and records every attempt and event. Webhooks (slice 9) and SES feedback (slice 8) come later.

- **Resource:** `messages` with `message_bodies`, `delivery_attempts`, `delivery_events`, `usage_daily` and `usage_subjects` (migration `0009_messages.sql`).
  - The body (`mime_encrypted`) and the recipient (`to_email_encrypted`) are encrypted with their row's public id as context. `to_email_hash` (the lookup hash from slice 6) finds a recipient and checks suppression.
  - `to_domain_hash` (work item #872, migration 0055) is the keyed hash of the recipient's domain, with the same key and a purpose of its own (`LookupHasher::domain`). It is filled on send. For messages sent before 0055, the scheduled task `messages.domain_backfill` (`Messages\MessageDomainBackfillTask`, slice S2) fills it from the decrypted recipient: every minute, 10 batches of 500 rows in id order, without changing `updated_at`. It resumes after a restart, because the work left is the rows without a hash. A row it cannot fill (an erased recipient, one that does not decrypt) stays empty and is not found by a domain search; only the count is logged, never an address.
  - States: `queued`, `preparing` (claimed by a worker), `sending` (handed to SES, outcome not yet known), `accepted`, `suppressed`, `rejected`, `failed`, `cancelled`.
  - `reason` is a code: `suppressed:<reasons>`, `invalid_recipient`, `domain_missing`, `sender_unavailable`, `provider_timeout`, `provider_<category>`, `internal_error`. `last_error` says the same in words.
- **Operations**, each with its MCP tool except the preview, under `/v1/tenants/{tenant}/messages`:
  - `messages.send` (JSON: `from`, `from_name`, `to` (1 to 50), `subject`, `text` and/or `html`, `reply_to`, `headers`, `tags` (up to 10), `scheduled_at` (up to 30 days ahead)). `MimeBuilder` builds the MIME.
  - `messages.send_mime` (`/mime`: `from`, `to`, `raw` as a JSON string, `tags`, `scheduled_at`). The MIME goes out as it is, with a `Message-ID` and a `Date` added when missing and `Bcc` headers removed.
  - Both take an optional `Idempotency-Key` header (an MCP argument `idempotency_key`). The answer is a submission (`sub_`) listing its messages: `201` when new, `200` with the same submission when the key and the request repeat, `409 idempotency_conflict` when the key repeats with a different request.
  - `messages.list` (filters `message_state`, `to`, `submission_id`, `sending_domain_id`; search), `get`, `update` (tags and `scheduled_at`, while queued, with `If-Match`), `timeline` (attempts and events in order), `cancel` (queued only), `delete`, `restore`, `permanent_delete_preview`, `delete_permanently`. The id prefix is `msg_`.
- **Rules at submit:**
  - The `from` domain must be one of the tenant's sending domains (`422 /from not_found`), not deleted (`domain_deleted`) and verified (`domain_unverified`). A domain-restricted key sends only from its domains (`403 domain_not_allowed`). A deleted tenant cannot send (`409 parent_deleted`), nor can a tenant whose sending policy forbids it (`409 sending_blocked`).
  - A message over 10 MB once encoded is refused (`422 too_large`) and nothing is stored.
  - A suppressed recipient gets a message in state `suppressed` with the reason, and is never queued. Its usage is not counted.
  - Each queued message and its dispatch job commit in one transaction: neither exists without the other.
- **Delivery** (`Messages\Dispatcher` on the `delivery` lane, `Messages\DispatchJob`):
  - Claim with a lease (a second worker gets nothing), hold while the tenant is suspended, the domain or connection is not usable or the quota is used up (one `held` event however often it repeats), recheck suppression in the flip to `sending`, take rate permits (platform 500/s, tenant 100/s, connection 70 % of SES's rate), call SES, record the attempt.
  - Retryable errors back off exponentially (30 s doubling to an hour, at most 8 attempts); permanent ones stop. A throttle requeues without counting an attempt.
  - A timeout may have been accepted: the message waits 15 minutes for feedback, then retries once with the same Message-ID, then fails.
  - A connection without a working key (`pending_credentials`, `credentials_invalid`) or an erased domain fails the message (`sender_unavailable`, `domain_missing`). A paused or failing connection, an unverified domain, or a deleted (restorable) domain or connection holds it.
  - `DeliveryReconcileTask` recovers messages whose lease expired: one still `preparing` (the worker died) is requeued; one `sending` is a timeout without feedback, retried once with the same Message-ID and failed (`provider_timeout`) after a second.
  - `Usage\UsageRecorder` counts `messages_accepted` per tenant and day, once per message (`usage_subjects`).
- **Scopes:** `messages:read`, `write` (send, edit, cancel) and `delete` (hide, restore, erase). `owner` holds all three, `member` reads and writes, `viewer` reads.
- **Audit:** `messages.submitted` (per submission, with counts), `message.updated`, `cancelled`, `deleted`, `restored`, `erased`. Never the recipient's address.
- **Delete rules (section 5):**
  - Soft delete is refused while the message may still go out (`queued`, `preparing`, `sending`): cancel it first.
  - Hard delete erases the message with its attempts and events, and the body when no other recipient uses it. The preview counts them.
  - A tenant's hard delete cascades its messages and usage. Erasing a domain or a connection keeps the messages (detach); erasing a domain is blocked while it has messages in flight.
- **UI:**
  - *Messages* is a tenant tab between *Domains* and *Suppressions*: to, subject, from, state badge, when. A state filter; *All recipients of this submission* filters by `submission_id`.
  - *Send message* is the generic form (recipients one per line, tags as `name=value` lines). After sending, the page goes to the message or, for several recipients, to the submission's list, with a toast that says how many were queued or suppressed.
  - The message page shows the state, the reason and the error, the facts, and the timeline. Its kebab holds *Edit* and *Cancel sending* (queued), *Delete*, *Restore* and *Delete permanently*. Cancel asks in a modal.
- **Departures from the plan:**
  - Paths are nested under the tenant (`/v1/tenants/{tenant}/messages`), as every other resource is.
  - The idempotency key lives on the submission (the body), which also gets a public id `sub_`, so a repeat returns every recipient's message.
  - The JSON send has no `cc`, `bcc` or attachments: send those as raw MIME. Raw MIME is a JSON string of at most 10 MB, since the API speaks JSON only.
  - A shared body means the `To` header lists every recipient of the submission. The API, MCP and form descriptions say so.
  - The worker serves several lanes in order, `delivery` before `default` unless `--lane=` says otherwise, so the `delivery` lane needed no new container and no compose change.
  - The state `preparing`, the `usage_subjects` table and the `timeline` endpoint are new. The events are written by Mailkern (`queued`, `held`, `deferred`, `suppressed`, `accepted`, `timeout`, `requeued`, `rejected`, `failed`, `rescheduled`, `cancelled`). SES's own events arrive with slice 8.
  - HeySender's `testPausedDomainWaitsAndRevokedConnectionFails` is adapted as `testPausedConnectionOrUnverifiedDomainWaitsAndRevokedConnectionFails`: Mailkern domains have no paused state, connections do.
  - HeySender's late-feedback correction of a timed-out message waits for slice 8, which brings the feedback. It is not built here as an endpoint without a caller.
  - `RateLimiter::reset()` deleted keys that did not exist in HeySender's copy; Mailkern's deletes the token bucket and the windows (see docs/REUSE.md).
  - The rate limiter connects to Redis on first use, so the API still answers while Redis is down.
  - The browser proof's router drains the `delivery` lane at the start of each request, standing in for the worker.
- **Tests:**
  - Unit: `Unit\MimeBuilderTest` (HeySender's `DeliveryMimeBuilderTest`, plus a shared folded `To`), `Unit\RawMimeTest`, `Unit\MessageRulesTest`, and `Unit\AwsSesApiTest::testSendEmailIsValidForTheSdkAndCarriesTheRawMimeAndTags`.
  - `Integration\DeliveryPipelineTest`: the eight planned tests (the paused one renamed, above), plus the whole pipeline once, a hold that repeats being one event, a suppression added while queued, and the rates and backoff.
  - `Integration\MessageServiceTest`: the nine new tests as planned, plus the tenant's cascade and block, roles and scopes, list filters and search.
  - `Integration\JobsTest::testAWorkerServesSeveralLanesInOrder`.
  - `Contract\MessagesApiTest`: the whole lifecycle against the schemas, and the refusals.
  - Changed existing tests: `Contract\OpenApiContractTest`; `Mcp\McpTest::testAnOwnerSendsAndManagesMessagesThroughTheTools`; `Isolation\TenantIsolationTest` (every new operation and tool against another tenant's message, the same recipient in two tenants, and the snapshot of the new tables); `Ui\MessagePagesTest`; the counts of scopes, roles, plans and tabs.
  - The real-browser proof is `tests/Browser/messages-proof.mjs`, run with `bin/proof` (70 checks). Screenshots are in `docs/screenshots/2026-12-04-messages/`.

#### As planned

- `message_bodies`, `messages`, `delivery_attempts`, `delivery_events` (`0009_messages.sql`); `POST /v1/messages` (JSON in, MIME built by `MimeBuilder`) and `POST /v1/messages/mime` (raw MIME); idempotency keys; per-recipient rows; the copied and adapted `MessageService`, `Dispatcher`, `DispatchJob`, `DeliveryReconcileTask`; rate limits (`RateLimiter` copied); `UsageRecorder` writing `usage_daily` (the table arrives here, its read API in slice 10); the worker lane `delivery`; UI *Messages* with filters and a timeline per message, cancel in the kebab of queued rows.
- Tests: the seven classes for `Message`; from HeySender `DeliveryPipelineTest`: `testTwoWorkersRaceOneAttempt`, `testTimeoutAfterPossibleAcceptanceDoesNotImmediatelyDuplicate`, `testTimeoutWithoutFeedbackRetriesOnceWithTheSameMessageIdThenFails`, `testRetryableErrorsBackOffAndPermanentOnesStop`, `testConnectionRateLimitRequeuesWithoutAnAttempt`, `testQuotaDropBacksOffWithVisibleReason`, `testPausedDomainWaitsAndRevokedConnectionFails`, `testReconcileRecoversDeadWorkers`; MIME tests from `DeliveryMimeBuilderTest`; new: `testTheSameIdempotencyKeyReturnsTheSameMessage`, `testTheMessageRowAndItsJobCommitTogether`, `testASuppressedAddressIsNotSentAndTheReasonIsRecorded`, `testSendingFromAnUnverifiedOrDeletedDomainIsRefused`, `testAMessageOverTheSizeLimitIsRefusedAtSubmit`, `testADomainRestrictedKeyCannotSendFromAnotherDomain`, `testUsageIsRecordedOncePerMessage`, `testAQueuedMessageCannotBeSoftDeletedUntilCancelled`, `testHardDeleteCascadesAttemptsEventsAndAnUnsharedBody`.
- **Milestone after this slice:** a release pull request `develop → main`, "the sending path works end to end against the fake SES". The owner approves it; Coolify then deploys it.

### Slice 8: feedback ingestion (PR #18, merged as `06ff1cd`)

SES tells Mailkern what happened to each message: Amazon SNS posts every event of a connection's configuration set (sends, deliveries, delays, bounces, complaints, rejects) to Mailkern. Each verified message is kept exactly as received, applied to slice 7's ledger once, and turned into suppressions through slice 6's `Suppressions\SuppressionList`. Operators read and replay what arrived. Webhooks about these events come with slice 9.

- **The endpoint** `POST /v1/feedback/ses/{token}` (`feedback.ses`, the first operation with `x-mailkern-access: public`: no key, no session, no MCP tool). The token is the connection's own 40-character `feedback_token`.
  - The body is the SNS message (`text/plain`, JSON inside), at most 1 MB (`413 too_large`, checked first).
  - `Feedback\SnsVerifier` (copied from HeySender) checks the signature (SignatureVersion 1, SHA1withRSA, and 2, SHA256withRSA) with the certificate at `SigningCertURL`. That URL must be `https://sns.<region>.amazonaws.com/…pem` in the topic's own region, and the topic must be the connection's own `sns_topic_arn`, exactly.
  - An unknown token, a deleted connection or tenant, a body that is not an SNS message, a bad signature, a foreign topic and a certificate from another region all get the same `403 not_accepted`. None of them is stored; each is logged as a warning without the body.
  - The certificate is fetched by `Feedback\SnsHttp`: `StreamSnsHttp` uses PHP's own HTTPS streams (peer verified, no redirects, 5 s, 64 KiB) and caches certificates in Redis for a day. No new dependency. The test environment gets `NoLiveCallsSnsHttp`, which refuses every call; the tests and the browser proof use `tests/Fakes/FakeSns.php`, which signs with a key made at test time.
- **The subscription.** A check of a connection (slice 4) whose topic exists asks SNS to subscribe Mailkern (`sns:Subscribe`, protocol `https`, the endpoint above), when Mailkern's public address is known and the subscription is not confirmed. It asks again when SNS has not confirmed 10 minutes after the last request.
  - SNS then posts a `SubscriptionConfirmation`. Mailkern verifies it like any message and opens its `SubscribeURL` (through `SnsHttp`); the connection records `feedback_subscription_arn`, `feedback_subscribed_at` and `feedback_confirmed_at`. `UnsubscribeConfirmation` clears them.
  - The API and the connection's page show `feedback_subscription`: `not_subscribed`, `pending_confirmation` or `confirmed`. A new key or region resets it.
  - **Where it goes (work item #785, migration 0056).** The connection keeps `feedback_endpoint`, the origin it was subscribed to (such as `https://app.example.com`, never the path with its token). The API also answers `feedback_endpoint_here`: whether that is this installation's own address. A copy of a database (a test server from a production import) inherits the other installation's confirmed subscription and never subscribes itself, so its sends stay *Accepted*.
    - When the origin is another installation's, the connection's page warns. When it is not known and the subscription is confirmed (subscribed before 0056), the page says so.
    - Both offer **Subscribe this installation too** (`ses_connections.subscribe_feedback`, scope `ses_connections:write`, audited as `ses_connection.feedback_subscribed` with the origin before and after). It subscribes the topic to this installation as well. SNS adds a subscription and never removes another, so the other installation keeps its feedback.
  - The public address is `PUBLIC_URL` when the container has it, or else the address Coolify gives the `web` service (`SERVICE_URL_WEB`, `SERVICE_FQDN_WEB_8080`, `SERVICE_FQDN_WEB`), HTTPS only (`Services::httpsBase`). Since work item #290 both compose files pass `PUBLIC_URL` (empty by default) to `web`, `worker` and `scheduler`; set in Coolify, it gives every container the address. Without one, no subscription is asked for, and the page shows *Not subscribed yet* with what it waits for.
- **Raw provider events (R10)**, table `provider_raw_events`, prefix `raw_`:
  - One row per verified SNS message, deduplicated per connection on the SNS `MessageId` (`checksum`, unique). A redelivery of an applied, unmatched or ignored message answers `200 duplicate` and changes nothing; a received or failed one is applied again.
  - The body is stored encrypted, exactly as received (it holds recipient addresses), with the row's public id as context.
  - States: `received`, `processed`, `unmatched` (no message of this connection has that id yet), `ignored` (SES's own test messages and event types Mailkern does not use), `failed` (applying threw: the answer is `500`, so SNS delivers again). `note` says what applying did.
  - **Append-only (decision 11):** `raw_events.list` (filters `state`, `tenant`, `ses_connection_id`; search by raw id, SNS `MessageId` or SES message id), `raw_events.get` (with the payload) and `raw_events.replay`, operators only, each with its MCP tool (`raw_events_list`, `raw_events_get`, `raw_events_replay`). No create, edit or delete. Replay applies a received, unmatched or failed notification again from the stored body (`409 not_replayable` otherwise), and is audited as `raw_event.replayed`.
- **Applying an event** (`Feedback\SesEventNormalizer` copied, `Feedback\FeedbackProcessor` adapted):
  - The message is found by the id SES gave it, else by its `mk_msg` tag (a send that timed out has no SES id yet), and only among the messages of the connection's tenant sent through that connection. Another tenant's message is never matched, even with its id in hand.
  - Each event is appended to `delivery_events` once: its dedupe key is the normalized event's key bound to the message's id, unique. So a redelivered or replayed event changes nothing twice, and the same record on another tenant's connection still applies to that tenant's own message.
  - The message moves forward only. Ranks: `queued` 0, `sending` and `failed` 1, `accepted` 3, `delayed` 4, `soft_bounced` 5, `delivered` 6, `rejected` and `hard_bounced` 7, `complained` 8. `preparing`, `suppressed` and `cancelled` never move. New message states: `delivered`, `delayed`, `soft_bounced`, `hard_bounced`, `complained`; new column `delivered_at`; `reason` and `last_error` carry SES's diagnostic.
  - A hard bounce suppresses the address in the tenant with reason `hard_bounced`, a complaint with `complained`, source `feedback`, actor the system, in the same transaction as the event, so no later send slips through. A queued message to that address is then suppressed by slice 7's recheck before it goes.
  - Soft bounces and delays are recorded and counted, and never suppress at once (an address that keeps soft-bouncing is suppressed by #291, below).
  - Late feedback for a send that timed out (slice 7's `sending` or a retry) marks the uncertain attempts accepted and counts the message's usage once.
- **The AnomalyGuard** (`Feedback\AnomalyGuard`, adapted): after a hard bounce or a complaint, it looks at the connection's last day (at most 1000 messages, at least 50). Complaints above 0.1 % or hard bounces above 5 % pause the connection: `paused`, `paused_reason` in words, state `paused`, audit `ses_connection.auto_paused` with the figures. Its messages wait (slice 7's hold). A person resumes it by unticking *Paused* on the connection, which clears the reason.
- **UI:**
  - *Feedback events* in the operators' navigation (`/raw-events`): received, type, state badge, SES message id and tenant, a state filter and a search, newest first; a row's kebab holds *Open* and, for a replayable event, *Replay*, which asks in an in-app modal.
  - An event's page shows its facts, what applying it did, the SES record decoded, and the body as SNS sent it.
  - The message's page shows the new states and their reasons; its timeline names each SES event and writes out a bounce's recipients, status and diagnostic.
  - The connection's page shows the feedback subscription, the paused reason, and for operators a link to the connection's feedback events.
- **Delete rules (section 5):** erasing a connection detaches its raw events (`ses_connection_id` becomes NULL, the tenant stays); erasing a tenant cascades them. The previews count them.
- **Departures from the plan:**
  - The AnomalyGuard pauses the **connection**, not the domain: Mailkern's sending domains have no paused state (slice 5), and the connection is what the domain sends through. `AnomalyGuardTest::testTheGuardPausesTheDomainAndDegradesTheConnection` is `testTheGuardPausesTheConnectionAndItsMessagesWait`.
  - HeySender's `HttpCertFetcher` is `SnsHttp`, which also opens the `SubscribeURL`; HeySender confirmed subscriptions by hand.
  - The raw payload is stored encrypted, which the plan did not say: it carries recipient addresses, like the messages.
  - The subscription does not block sending: a connection whose subscription is pending still sends, and its page shows the subscription as waiting for SNS.
  - There is no rule that suppresses after repeated soft bounces; the plan says only that they count. Proposed as backlog item #291, built after slice 13 (section 9).
  - The worker container has no public address unless `PUBLIC_URL` is set for it: a scheduled check cannot subscribe there; *Check now* (in `web`) does. Resolved by work item #290: the compose files pass `PUBLIC_URL` to every app container, so with it set the scheduled check subscribes too.
  - Migration numbers: `0010` went to work item #33, so feedback is `0011_feedback.sql` and slice 9 becomes `0012_webhooks.sql`.
  - The browser proof's router plays SNS at `/_proof/sns`: it signs with the test key and posts through the real endpoint. It exists only in `tests/Browser/router.php`.
- **Tests:**
  - Unit: `Unit\SnsVerifierTest` (HeySender's `testAnyChangedFieldBreaksTheSignature`, `testCertificateHostMustBeAmazonSnsOverHttps`, plus SignatureVersion 2, the region rule and missing fields), `Unit\SesEventNormalizerTest` (`testEveryEventTypeMapsToOneNormalizedEvent`, `testRedeliveredNotificationKeepsItsDedupeKey`, `testComplaintRateUsesStricterLimitAndSmallSamplesNeverPause`, the ranks), `Unit\SesProviderTest::testSesEventDestinationNeverEnablesSesOwnTracking` and `::testTheSubscriptionAsksSnsToPostToTheFeedbackEndpointOverHttps`, `Unit\KernelTest::testTheFeedbackAddressIsAnHttpsBaseOrNothing`.
  - `Integration\FeedbackTest`: `testAHardBounceSuppressesTheAddress`, `testAComplaintSuppressesTheAddressAndWinsOverABounce`, HeySender's `testProjectionMovesForwardOnlyAndDuplicatesAreIgnored`, `testFailedProcessingIsRetriedOnRedeliveryAndReplayable`, `testComplaintDuringProcessingSuppressesBeforeUnsentMessageDispatches`, plus soft bounces and delays, a reject after acceptance, late feedback of a timed-out send, the subscription (only the own topic; unsubscribe; a failed confirmation), the neutral refusals stored nowhere, the body stored encrypted as received, unmatched events and replay, the check subscribing and asking again, and the delete rules.
  - `Integration\AnomalyGuardTest`: the pause and the resume, hard bounces over 5 % and small samples, the one-day window.
  - `Isolation\FeedbackIsolationTest::testFeedbackOnOneTenantsConnectionNeverMatchesAnotherTenantsMessage` and `::testTheSameRecordOnTwoTenantsConnectionsAppliesToEachOnce`.
  - `Contract\RawEventApiTest::testOnlyOperatorsCanReadAndReplayRawEvents` and `::testSnsGetsAnOutcomeOrTheNeutralRefusalOverHttp`.
  - `Mcp\McpTest::testOperatorsReadAndReplayRawEventsThroughTheToolsAndNothingEditsThem`; `Ui\FeedbackPagesTest`.
  - Changed existing tests: `Contract\OpenApiContractTest` (the one public operation), `Mcp\McpTest` (`feedback.ses` has no tool), `Integration\TenantServiceTest` (the preview counts raw events), `Ui\MessagePagesTest` (the state filter).
  - The real-browser proof is `tests/Browser/feedback-proof.mjs`, run with `bin/proof`. Screenshots are in `docs/screenshots/2026-12-04-feedback/`.

#### As planned

- `provider_raw_events` (`0011_feedback.sql`; `0010` went to work item #33); `/v1/feedback/ses/{token}`; `SnsVerifier`, `HttpCertFetcher`, `SesEventNormalizer` copied; `FeedbackProcessor`, `AnomalyGuard`, `SnsIngestService` adapted; bounces and complaints into `SuppressionList`; raw events for operators: read, list, replay.
- Tests: from HeySender: `testAnyChangedFieldBreaksTheSignature`, `testCertificateHostMustBeAmazonSnsOverHttps`, `testEveryEventTypeMapsToOneNormalizedEvent`, `testRedeliveredNotificationKeepsItsDedupeKey`, `testProjectionMovesForwardOnlyAndDuplicatesAreIgnored`, `testFailedProcessingIsRetriedOnRedeliveryAndReplayable`, `testComplaintRateUsesStricterLimitAndSmallSamplesNeverPause`, `testSesEventDestinationNeverEnablesSesOwnTracking`, `testComplaintDuringProcessingSuppressesBeforeUnsentMessageDispatches`; new: `Integration\FeedbackTest::testAHardBounceSuppressesTheAddress`, `::testAComplaintSuppressesTheAddressAndWinsOverABounce`, `Integration\AnomalyGuardTest::testTheGuardPausesTheDomainAndDegradesTheConnection`, `Isolation\FeedbackIsolationTest::testFeedbackOnOneTenantsConnectionNeverMatchesAnotherTenantsMessage`, `Contract\RawEventApiTest::testOnlyOperatorsCanReadAndReplayRawEvents`.

### Slice 9: webhook endpoints and deliveries (work item #23, PR #19)

A tenant's own systems hear what happens to its mail: each event of slices 7 and 8 goes through an outbox to every endpoint of the tenant that subscribes to it, as signed JSON over HTTPS, retried until it lands or is exhausted. An endpoint only ever receives its own tenant's events.

- **The outbox** (`Shared\Outbox\*`, copied): `outbox_events` (prefix `evt`, with `tenant_id` and the message it is about). `Messages\MessageRepository::addEvent` publishes the dispatcher's steps (`accepted`, `rejected`, `failed`, `suppressed`, `cancelled`) in the same transaction as the ledger row, and `Feedback\FeedbackProcessor` publishes what SES reported (`delivered`, `delayed`, soft and hard bounces, complaints, rejects, rendering failures) once applied. SES's own *Send* report is not published again: the dispatcher already reported the acceptance. The scheduler's `outbox.dispatch` task (every 15 s) hands pending events to the subscribers, retries a failing handoff, and prunes dispatched events after seven days.
- **Webhook endpoints (R8)**, table `webhook_endpoints`, prefix `whk`:
  - `url` (https, at most 2000 characters, no credentials or fragment), `description`, `event_types` (`*`, a family such as `message.*`, or types of the catalog in `Webhooks\WebhookEvents`: `message.accepted`, `delivered`, `delayed`, `soft_bounced`, `hard_bounced`, `complained`, `rejected`, `rendering_failed`, `failed`, `suppressed`, `cancelled`, and `webhook.test`), state `active`, `paused` or `disabled`, the failure streak and the last success and failure. The API adds `name` (the description, or the URL's host) and the delivery counts. At most 50 live endpoints per tenant (`409 limit_reached`).
  - Full lifecycle: create (the signing secret, `whsec_` and 48 hexadecimal characters, is in that answer only), get, list (`state`, `delivery_state`, search by URL or description), update with `If-Match` (`paused: true` pauses; `false` resumes a paused or disabled endpoint with a fresh streak and sends what waited), soft delete, restore, preview and delete permanently with `Mailkern-Confirm`.
  - *Rotate secret* returns a new secret once; for 24 hours both secrets sign every delivery (two `v1=` entries). *Send test event* posts a `webhook.test` event at once, whatever the state, and returns the delivery.
  - Secrets are encrypted bound to the endpoint (`webhook:<id>`) and never leave except in those two answers; the audit trail records each operation without them.
- **Webhook deliveries (R8a)**, table `webhook_deliveries`, prefix `whd`: one per endpoint and event (unique), with the body sent (encrypted, bound to the delivery: it carries recipient addresses), every attempt (time, status, latency, error), the last answer's first 1000 characters and the next attempt. **Append-only:** list (filters `state`, `event_type`; search by delivery, event or message id), get and *redeliver*, nothing else. *Redeliver* (a delivery that succeeded or was exhausted; `409 not_redeliverable` while it is pending) makes a new delivery of the same event id and body that names the original in `redelivery_of`.
- **Sending** (`WebhookService::send`, run by the `webhook.deliver` job on the `default` lane, and by the `webhooks.retry` task every 30 s for what is due):
  - Headers `Mailkern-Event-Id`, `Mailkern-Event-Type`, `Mailkern-Timestamp` and `Mailkern-Signature: v1=<HMAC-SHA256 of "<timestamp>.<body>">`; `User-Agent: Mailkern-Webhooks/1.0`. The body is `{id, type, version, created_at, tenant_id, data}`, version `2026-12-04`; `data` holds the message (id, submission, from, to, subject, tags) and the event's detail.
  - A 2xx answer succeeds. Anything else, a timeout (10 s to connect, 15 s in all) or a redirect (never followed) fails; the delivery is tried again after 1, 5, 15, 60, 240 and 720 minutes (plus a random delay of up to a tenth of the wait, a minute at most) and is exhausted after 8 attempts.
  - 50 failed attempts in a row, or three days of failing, disable the endpoint (`disabled_reason` in words, audited as `webhook_endpoint.disabled`). A success resets the streak.
  - **The SSRF guard** (`Webhooks\SsrfGuard`, copied): https only; the host is resolved through slice 5's `DnsResolver` (now with `A` and `AAAA`) and refused when any address is private, loopback, link-local, carrier-grade NAT, multicast or reserved; the post is pinned to the checked address, so DNS cannot change between the check and the connection. The URL is checked on create and update and again on every attempt.
  - **The HTTP client** is PHP's curl extension behind `Webhooks\WebhookHttp` (`CurlWebhookHttp`: pinned with `CURLOPT_RESOLVE`, TLS verified, no redirects, answers read up to 64 KiB). No new dependency (decision of 2026-12-04, question #269). The test environment gets `LocalOnlyWebhookHttp`, which posts only to this machine, where the integration tests run their own receiver (`tests/Support/WebhookReceiver.php`, PHP's built-in server), and refuses every other host before connecting.
- **Delete rules (section 5):** soft-deleting an endpoint holds its pending deliveries (nothing is sent, and new events skip it); restoring sends them at once. A paused or disabled endpoint holds them the same way. A soft-deleted tenant's deliveries wait too. Erasing an endpoint cascades its deliveries; erasing a message cascades the deliveries about it; erasing a tenant cascades its endpoints, deliveries and outbox events. The previews count them.
- **Scopes:** `webhooks:read`, `write` (create, edit, pause, rotate, test, redeliver) and `delete`. `owner` holds all three; `member` and `viewer` read.
- **MCP:** `webhooks_list`, `_create`, `_get`, `_update`, `_delete`, `_restore`, `_rotate_secret`, `_test`, `_delete_permanently`, and `webhook_deliveries_list`, `_get`, `_redeliver`.
- **UI:** a *Webhooks* tab per tenant: the list (name, URL, events, state, last success; a state filter), *Add endpoint* with the events as checkboxes, the secret shown once in a modal; the row menu holds *Edit*, *Send test event*, *Rotate secret*, *Pause* or *Resume*, and *Delete*. The endpoint's page shows where it stands, the failure streak and its deliveries (state filter, search); a delivery's page shows every attempt, the last answer and the body sent, with *Redeliver* in its menu. Every action asks in an in-app modal.
- **Departures from the plan:**
  - curl instead of Guzzle, as the owner chose (question #269). HeySender's `SsrfGuard` posted through Guzzle; here it posts through `WebhookHttp`.
  - *Redeliver* makes a new delivery instead of resetting the old one (HeySender's *replay*), so deliveries stay append-only and the original's attempts are kept.
  - Delivery bodies are stored encrypted; HeySender stored them as they were.
  - A disabled endpoint is audited and shown in words on its page, but nobody is notified as HeySender notified its admins: Mailkern sends no e-mail and has no notifications yet. Proposed as backlog item #304.
  - The outbox is dispatched by a scheduler task every 15 s (`outbox.dispatch`); HeySender queued a job for it (`OutboxDispatchJob`).
- **Tests:**
  - Unit: `Unit\WebhookEndpointRulesTest`, `Unit\WebhookSignerTest` (HeySender's signature, canonical body, rotation overlap and catalog tests, and which timeline events a tenant hears about), `Unit\SsrfGuardTest` (public and refused addresses, the pinned post, redirects, the test environment's guard).
  - `Integration\WebhookTest` (from HeySender, over real HTTP to the local receiver): `testEventFlowsThroughOutboxToSignedDelivery`, `testFailureRetriesThenExhaustsAndDisablesTheEndpoint`, `testStreakOfFiftyDisablesEndpoint`, `testRedirectAndPauseAndRotation`, `testValidationRefusesBadUrlsAndUnknownEvents`.
  - `Integration\WebhookServiceTest`: `testSoftDeletePausesPendingDeliveriesAndRestoreResumesThem`, `testHardDeleteCascadesDeliveries`, the audit trail without the secret, versions, the 50-endpoint limit, redeliver, a tenant's soft delete and erasure, and feedback reaching an endpoint and erasing a message cascading its deliveries. `Integration\WebhookEndpointRepositoryTest`.
  - `Contract\WebhookEndpointApiTest`, `Contract\WebhookEndpointMcpTest`, `Isolation\WebhookIsolationTest::testAnEndpointOnlyReceivesItsOwnTenantsEvents` and `::testTenantBCannotReachTenantAsEndpointsOrDeliveries` (API, MCP and UI), `Ui\WebhookPagesTest`.
  - `Architecture\NoLiveCallsTest::testTheTestEnvironmentRefusesNonLocalHosts` and `::testOnlyTheWebhookAdapterCallsCurl`.
  - Changed existing tests: `Contract\OpenApiContractTest` (bodies and path parameters of the new operations), `Contract\MembersApiTest` (the viewer's scopes), `Contract\MessagesApiTest` and `Integration\MessageServiceTest` (the message's preview counts deliveries), `Integration\TenantServiceTest` (the tenant's preview counts endpoints, deliveries and outbox events), `Integration\MembershipServiceTest` and `AddMemberAccountTest` (a key needs `webhooks:read` to grant the viewer role), `Isolation\TenantIsolationTest` (the other tenant's live and deleted endpoint and their deliveries in every sweep), `Ui\MemberPagesTest` and `Ui\ResourcePagesTest` (the tab).
  - The real-browser proof is `tests/Browser/webhooks-proof.mjs`, run with `bin/proof`. Screenshots are in `docs/screenshots/2026-12-04-webhooks/`.

#### As planned

- `outbox_events`, `webhook_endpoints`, `webhook_deliveries` (`0012_webhooks.sql`; `0011` went to slice 8); the outbox and HeySender's webhook code copied; signed deliveries, retries with backoff, failure streaks, SSRF guard, secret rotation, test event, redeliver; deliveries pause while their endpoint is soft-deleted.
- Tests: the seven classes for `WebhookEndpoint`; from HeySender `WebhookTest`: `testEventFlowsThroughOutboxToSignedDelivery`, `testFailureRetriesThenExhaustsAndDisablesTheEndpoint`, `testRedirectAndPauseAndRotation`, `testValidationRefusesBadUrlsAndUnknownEvents`; new: `Integration\WebhookServiceTest::testSoftDeletePausesPendingDeliveriesAndRestoreResumesThem`, `::testHardDeleteCascadesDeliveries`, `Isolation\WebhookIsolationTest::testAnEndpointOnlyReceivesItsOwnTenantsEvents`.
- Dependency to ask for: `guzzlehttp/guzzle` (as HeySender's webhook sender), unless the curl extension is preferred; I will propose curl and ask. (Asked as question #269; the owner chose curl.)

### Slice 10: usage (work item #24, PR #20, merged as `85d9dfa`)

What a tenant used, by UTC day and metric, counted from the ledger of slices 7 and 8 and never edited; and a daily message limit per tenant that holds mail over it, visibly, until the next day, never dropping it.

- **Usage (R9)**, read from `usage_daily` (slice 7), written only by `Usage\UsageRecorder`. Metrics, in this order:
  - `messages_accepted`: messages SES accepted, on the day of `accepted_at` (late feedback for a send that timed out counts on that day too);
  - `messages_delivered`, `messages_bounced` (hard bounces only) and `messages_complained`: messages SES reported delivered, hard-bounced or complained about, each message once per metric, on the day SES says it happened (the event's `occurred_at`). Soft bounces and delays are not metrics;
  - `api_requests`: every call to an operation made with an API key, over HTTP or MCP, answered or refused, on the day it was made (no subject, so counted by `increment`). Calls made by the admin UI (a person's session) are not counted, nor requests that never reach an operation (no key, a wrong path);
  - `smtp_messages`: messages taken over SMTP, one per recipient, counted when the API stores them (slice 11).
  
  A message counts once however often its job runs or its feedback arrives: `usage_subjects` (slice 7) holds which message was counted for which metric.
- **`GET /v1/usage`** (`usage.list`, scope `usage:read`), read-only: parameters `tenant`, `from` and `to` (UTC days; the last 30 days by default, at most 366), `metric`, `limit` (1 to 1000, default 200) and `cursor`. The answer holds the range, the metrics, the totals of the range per metric (zero where nothing was used), the rows `{tenant_id, day, metric, count}` newest day first (then tenant, then the metrics' order), and for one tenant `today`: messages accepted and in flight today, the daily limit, what is left, and how many messages wait for the limit. Days and metrics without use have no row. Who reads what, as for the audit log: an operator every tenant's or one's, an API key its own tenant's (another tenant is `404`), a member one of their tenants, named (`422` without `tenant`). No operation writes usage.
- **Tenant limits** (`tenants.limits`, a JSON column, migration `0013`): `{"daily_messages": n}`, a whole number from 1 to 10,000,000, or `null` for no limit (the default). Set by operators on the tenant (`tenants.create` and slice 2's `tenants.update`, with `If-Match`; the limits are replaced as a whole) and audited with the tenant's change. Every tenant answer carries `limits`.
- **Enforcement** (`Tenancy\SendingPolicy::forDispatch`): the dispatcher asks just before it hands a message to SES, in the transaction that marks it *sending*, with the tenant's row locked so two workers cannot both take the last message of the day. Used today is the messages SES accepted for the tenant this UTC day plus those handed to SES whose answer is not known yet. At the limit the message is **held**: it stays *queued*, its `last_error` says why (`Held: the tenant's daily limit is reached (1,000 of 1,000 messages today, UTC). It is sent from 00:00 UTC, or sooner if the limit is raised.`), a `held` event joins its timeline once, and it is checked again every 15 minutes (slice 7's hold). Sending is never refused for the limit, and nothing is dropped.
- **Scopes:** `usage:read`, held by `owner`, `member` and `viewer`.
- **MCP:** `usage_list`.
- **UI:**
  - a *Usage* tab per tenant: today against the limit (sent, limit, left, waiting, with a link to the queued messages, and for operators *Change the limit*), a range of days, the totals per metric, and one row per day of the range with every metric (days without use read zero);
  - *Usage* for operators: every tenant's, by day and tenant;
  - the sidebar usage box on a tenant's pages: messages sent today against the daily limit, with a bar, and how many wait;
  - the tenant's form has *Daily message limit*; a message held by it says *Waiting for the daily limit* on the Messages list, and the full reason on its page.
- **Delete rules (section 5):** usage rows belong to the tenant and are erased with it (the foreign keys of slice 7 cascade). Erasing a message does not change what was counted: usage is what happened. A soft-deleted tenant's usage stays readable to operators.
- **Departures from the plan:**
  - *Bounced* counts hard bounces only: a soft bounce is a delay, and the message may still be delivered.
  - Messages held by the limit wait for the 15-minute recheck when the limit is raised, rather than being released at once.
  - The operators' usage page names tenants by id (the API rows carry ids only); each links to the tenant's tab.
- **Found and fixed:** on a phone the *Menu* button did not open the sidebar (where the usage box is): the rule that shows it was in Tailwind's components layer, which the `hidden` utility always beats. It now sits outside the layers.
- **Tests:**
  - `Integration\UsageTest::testCountsMatchTheLedgerForEveryMetric` (every metric against the ledger, day by day, with a redelivered job, duplicate and repeated feedback, a delivery after midnight and API requests over HTTP and MCP), `::testTheReportPagesAndFiltersByMetricAndRange`, `::testBadQueriesAreRefusedWithTheField`.
  - `Integration\SendingPolicyTest::testATenantOverItsDailyLimitIsDeferredWithAVisibleReason` (held, the reason on the message, in its timeline, the API and the report; sent when the limit is raised and the next day; nothing dropped), `::testMessagesInFlightCountAgainstTheLimit`, `::testAnotherTenantsUseDoesNotCount`.
  - `Isolation\UsageIsolationTest::testATenantSeesOnlyItsOwnUsage` (keys over HTTP and MCP, members of every role, the UI pages and the sidebar box; operators see all).
  - `Contract\UsageApiTest` (schemas, 401, 403, 404, 422, the limits on the tenant, the MCP tool), `Ui\UsagePagesTest`, and unit tests in `Unit\TenantRulesTest` and `Unit\SendingPolicyTest`.
  - Changed existing tests: the role and key scope lists (`Contract\MembersApiTest`, `Integration\MembershipServiceTest`, `AddMemberAccountTest`) for `usage:read`; `Ui\MemberPagesTest` and `Ui\ResourcePagesTest` (the tab).
  - The real-browser proof is `tests/Browser/usage-proof.mjs`, run with `bin/proof`. Screenshots are in `docs/screenshots/2026-12-04-usage/`.

#### As planned

- `GET /v1/usage` by day and metric, the matching MCP tool, the UI usage page and the sidebar usage box (HeySender's layout shows contacts there; Mailkern shows messages sent against the tenant's limit); tenant limits edited on the tenant (slice 2's update) and enforced by `SendingPolicy` (daily message limit).
- Tests: `Integration\UsageTest::testCountsMatchTheLedgerForEveryMetric`, `Integration\SendingPolicyTest::testATenantOverItsDailyLimitIsDeferredWithAVisibleReason`, `Isolation\UsageIsolationTest::testATenantSeesOnlyItsOwnUsage`.

### Slice 11: SMTP intake (Haraka) (work item #25, PR #30, merged as `986ba23`, released in PR #31)

*Superseded at M2.8 (work item #434): `mk-mail`'s submission listener takes these logins and keeps the same promises, and Haraka, `smtp/` and the e2e suite below are removed. This section is kept as the record of what slice 11 built.*

The owner approved the compose changes on 2026-12-04 ("yes to compose file changes"). Nexus set the terms on 2026-12-05 under the owner's overnight delegation: production must not change, so the production compose file publishes no port, and the release waits for the owner's word because it adds a public SMTP listener.

#### As built

- **Haraka 3.4.2** in its own image (`smtp/Dockerfile`, `node:24.23.0-alpine3.25` pinned by exact tag and digest), installed with `npm ci --omit=dev --omit=optional --ignore-scripts` from `smtp/package-lock.json`. The only override is `tar` 8.0.2, the first fixed release (Nexus chose it over the day-old 8.1.2): Haraka pulls it through `node-gyp`, which never runs here, and the override makes `npm audit` clean (0 vulnerabilities in 94 packages). Nexus approved the package, the version (3.4.2 rather than the day-old 3.5.0), the override and the base image (question 330).
- **Plugins** (`smtp/plugins/`), plain JavaScript on Node's own `fetch`, sharing `smtp/lib/mailkern-api.js`:
  - `mailkern-auth`: AUTH PLAIN and LOGIN. The password is an API key, the user name anything. It asks `POST /v1/smtp/auth` with the key as the Bearer token: 200 lets the client in (235), 401 and 403 answer 535, and no answer 454 (try again). AUTH is offered only after STARTTLS. Without a certificate in `smtp/config/tls/` there is no STARTTLS, so there is no AUTH: an unconfigured server takes no mail. Only the local stack sets `SMTP_ALLOW_AUTH_WITHOUT_TLS=1`.
  - `mailkern-queue`: MAIL needs a signed-in client (Haraka's own rule on 587) and a sender. It takes at most 50 recipients and posts each message with its envelope to `POST /v1/smtp/messages`. 201 answers 250 with the submission id. 401, 403 and 422 answer 550 with the API's reason. 409, 429, 5xx and no answer give 450 (try again later). Haraka chooses the 450 itself for a queue hook's temporary refusal, not the 451 of section 2. It runs on `queue_outbound`, which Haraka uses for a signed-in client, and on `queue`, and always answers, so Haraka's own outbound delivery never gets a message. There is no queue on disk.
- **API**:
  - `smtp.auth` (`POST /v1/smtp/auth`, MCP tool `smtp_auth`) says which tenant a key sends for and, for a restricted key, from which domains.
  - `smtp.submit` (`POST /v1/smtp/messages`, no MCP tool: an agent sends raw MIME with `messages_send_mime`) stores the message through `MessageService::sendSmtp`. That is the same path as `messages.send_mime`, for the key's own tenant, with the new scope `smtp:send` instead of `messages:write`. It makes one body and one message per recipient, and the audit records the submission as `kind: smtp`. Each message counts as one `smtp_messages` in the same transaction.
  - Both are `x-mailkern-access: key`, a new access kind: an API key only. A person's session gets 403 `api_key_required`.
  - `smtp:send` is in the owner's and the member's roles. A parent's key sends over SMTP only for its own tenant, because SMTP names no tenant.
- **Compose**:
  - `docker-compose.yml` gains the `smtp` service, built from `smtp/`, with `MAILKERN_API_URL: http://web:8080` and a TCP health check on 587 (`node /app/smtp/healthcheck.js`). It has `expose: ["587"]` and **no `ports:` mapping**, so nothing outside the stack's network reaches it. Publishing 587 needs DNS, a firewall rule, a TLS certificate and the owner's word.
  - `compose.local.yml` gains the same service, published on `127.0.0.1:${MAILKERN_SMTP_PORT:-15870}`, with `SMTP_ALLOW_AUTH_WITHOUT_TLS=1`. Under the profile `e2e` it also gains the `e2e` test container and an `smtp-e2e` intake in front of the API the suite runs itself.
- **UI**: a tenant's *SMTP* tab shows the client settings (port 587, STARTTLS, any user name, a key with *Send by SMTP*) and the live keys that may sign in, with *Create an SMTP key*. That button opens the API keys form named SMTP with only `smtp:send` ticked. The tab also shows the SMTP messages of the last 30 days.
- **Tests**:
  - `E2e\SmtpIntakeTest` (`php bin/test --testsuite e2e`): the real Haraka image, the real API (PHP's server in the e2e container on the test database), a scripted SMTP client and the worker against fake SES.
  - Also `Integration\MimeIntakeTest`, `Contract\SmtpApiTest`, `Isolation\SmtpIsolationTest`, `Ui\SmtpPagesTest`, the MCP test of `smtp_auth`, and the contract tests for the `key` access kind.
  - The browser proof is `tests/Browser/smtp-proof.mjs` (25 checks), with screenshots in `docs/screenshots/2026-12-05-smtp/`.
- **Not in this slice**: port 465 (implicit TLS), the public host name and certificate, and Haraka's `Received` header, which names the container's host name until a `config/me` is set at publication. They belong to publishing SMTP, which is the owner's decision.

#### As planned

- `smtp/` (Haraka configuration, the auth and queue plugins in JavaScript), `POST /v1/smtp/auth`, an `smtp` service in both compose files with its own health check (TCP on 587). Touches compose, so it waits for the owner.
- Tests: `E2e\SmtpIntakeTest::testSmtpAuthAcceptsOnlyAKeyWithTheSmtpScope`, `::testTheServerAnswers250OnlyAfterTheApiStoredTheMessage`, `::testAnApiOutageGivesATemporaryFailureNotALostMessage`; `Integration\MimeIntakeTest::testEachRecipientBecomesOneMessageSharingOneBody`. The e2e suite runs in the local stack with a scripted SMTP client.

### Slice 12: parent tenants (work item #26, PR #21, merged as `d60e651`)

A top-level tenant may have child tenants, one level deep, and runs them with its own API keys and people: HeySender becomes one parent tenant, each of its customers a child with its own keys, SES connections, domains, suppressions, messages, webhooks and limits. Slice 11 (SMTP) was skipped on purpose: it touches the compose files and waits for the owner.

- **Data:** `tenants.parent_tenant_id` (`0014_parent_tenants.sql`), section 6. A child has no children (one level, section 12).
- **API (`child_tenants.*`)**, a resource of its own under the parent, so `tenants.*` stays for operators:
  - `GET|POST /v1/tenants/{tenant}/children`, `GET|PATCH|DELETE /v1/tenants/{tenant}/children/{child}`, `POST …/{child}/restore`, `POST …/{child}/permanent-delete/preview`, `DELETE …/{child}/permanent`: the full lifecycle of section 4, the same bodies as `tenants.*` (name, status, limits).
  - Scopes: `tenants:read` (list, get), `tenants:write` (create, update: name, limits, suspend), `tenants:delete` (delete, restore, erase). Owners hold all three; members and viewers hold `tenants:read`. A key gets them only when they are ticked.
  - Refusals: `403 cannot_have_children` for a child creating one ("This tenant cannot create tenants.", without naming a parent); `409 deleted` under a deleted parent; `409 parent_deleted` restoring a child whose parent is deleted.
  - Every tenant answer carries `parent_tenant_id`: the parent for operators and in the parent's own answers, `null` in everything a child is told about itself.
- **Reach** (`Tenancy\Actor`):
  - A parent's API key reaches every `/v1/tenants/{child}/…` operation of its live children with the scopes it holds (`Actor::childTenantIds`, read when the key authenticates), so it creates the child's keys, connections, domains, members, suppressions, messages and webhooks. It reads a child's usage with `GET /v1/usage?tenant=<child>` and its audit trail with `GET /v1/audit-events?tenant=<child>`.
  - A parent's members reach its live children with the role they hold in the parent; a membership in the child itself wins.
  - A child's keys and members reach the child only. The parent, its siblings and their records are `404`, as any other tenant's.
  - Changes made through the parent land in the child's audit trail (`tenant.*`) and in the parent's (`child_tenant.*`). On every record of a child (its audit trail, `created_by` and `deleted_by`, a message's timeline, a test webhook) a parent's key is named "API key of the managing tenant" and a parent's person "Member of the managing tenant" (`Tenancy\Actor::labelIn`); the parent's own trail names them. Found by the browser proof, whose first run saw the parent's owner named in the child's audit log.
- **Limits and usage (slice 10):** a child's own daily limit covers the child; a top-level tenant's limit covers itself and its live children together, so a parent cannot be outrun through its children. The dispatcher locks the top tenant's row for either. A child held by its parent's limit gets the reason without numbers, which would be the parent's. `today` in the usage report gains `messages_counted`, what the limit counts (for a parent: the family), and `remaining` is the limit minus that.
- **Deleting and suspending a parent** (section 5): its children are deleted by inheritance while it is deleted, and stop sending while it is suspended, their own rows unchanged; erasing a parent is blocked while any child exists. Erasing a child records `tenant.erased` (platform) and `child_tenant.erased` on the parent.
- **MCP:** `child_tenants_list`, `_create`, `_get`, `_update`, `_delete`, `_restore`, `_delete_permanently` (which answers with the preview and its token when called without one).
- **UI:**
  - A *Child tenants* tab on a top-level tenant's pages (operators and the parent's people): the list with the Active and Deleted tabs, create, edit (status and daily limit), delete, restore and erase, each name opening the child.
  - A child's pages show the parent in the breadcrumb, linked to its Child tenants tab, to operators and the parent's people. The sidebar lists the tenants a person is a member of; a child reached through its parent is under the parent. The operators' tenant list marks children *Child tenant*.
  - A child's own people see their tenant only: no Child tenants tab, no breadcrumb above it, nothing of the parent or the siblings.
  - The sidebar usage box counts what the limit counts (`messages_counted`).
- **Departures from the plan:**
  - The plan named a parent's key with `tenants:write`; the slice uses three scopes (`tenants:read`, `:write`, `:delete`) as every other resource does, and the parent's members reach the children too.
  - Usage and audit of a child are read by a parent's key through `?tenant=`, not through new operations.
- **Tests:**
  - `Isolation\ParentTenantTest::testAParentReachesItsChildrenAndNoOtherTenant` and `::testAChildNeverSeesItsParentOrSiblings`: keys over HTTP and MCP, members, the admin UI.
  - `Isolation\TenantIsolationTest` (the OpenAPI-driven sweep) now covers `child_tenants.*` and another tenant's live and deleted children, by their own path and named as a child.
  - `Integration\ChildTenantServiceTest` (the lifecycle by a parent's key, one level and scopes, a parent deleted and restored, a parent suspended); `Integration\SendingPolicyTest::testAParentsLimitCoversItsChildrenAndAChildsLimitCoversItself`, `::testAChildOfASuspendedParentHoldsItsMail`.
  - `Contract\ChildTenantsApiTest` (every status with its schema, the refusals, the MCP tools), `Ui\ChildTenantPagesTest`, and unit tests in `Unit\SendingPolicyTest` and `Unit\RoleAndActorTest`.
  - Changed existing tests: the role and key scope lists (`Contract\MembersApiTest`, `Integration\MembershipServiceTest`, `AddMemberAccountTest`) for `tenants:read`; `Integration\SendingPolicyTest` (`messages_counted`).
  - The real-browser proof is `tests/Browser/child-tenants-proof.mjs`, run with `bin/proof`. Screenshots are in `docs/screenshots/2026-12-04-child-tenants/`.

#### As planned

- A parent tenant's key with `tenants:write` creates and manages child tenants, their keys, connections and domains: the shape HeySender needs to become the first customer.
- Tests: `Isolation\ParentTenantTest::testAParentReachesItsChildrenAndNoOtherTenant`, `::testAChildNeverSeesItsParentOrSiblings`; the seven classes extended for child tenants through a parent key.

### Operators create users with the password as text, and view as them (work item #334, PR #23, merged as `4782b5a`)

The owner's request of 2026-12-04, with full impersonation (question 282). The rules are in section 3, "Access".

- **API:** `users.create` takes no password (Mailkern makes one, returned once in `initial_password`); a typed one is not echoed, and either way `must_change_password` is set. New: `users.initial_password` (`POST /v1/users/{user}/initial-password`), `users.view_as` (`POST /v1/users/{user}/view-as`, a one-time `start_url`), `me.view_as_end` (`DELETE /v1/me/view-as`). `GET /v1/me` gains `view_as`. `users.update` with a password for someone else sets `must_change_password`.
- **MCP:** `users_create` without a password returns `initial_password` once; new `users_initial_password`. View as is not a tool: it needs the operator's browser session.
- **UI:** *Create user* has no password field and answers with the one-time password modal (*User created: give them this*, copy buttons, invitation text, **Check sign-in**); the row menu has *New initial password* and, for people who are not operators, *View as*, each confirmed in a modal; the view-as banner with *Return to my account* on every page; *Choose your password* shown to the operator with the form off.
- **Data:** `view_as` and `sessions.view_as_id` (`0015_view_as.sql`); the prune job ends expired view-as rows.
- **Command line:** `bin/mailkern user:create-operator` prints an initial password that must be changed at the first sign-in.
- **Tests:**
  - `Isolation\ViewAsTest`: only an operator in their own session (a member, an owner, a plain user, a tenant's key and a parent tenant's key are refused; the command line gets `session_required`); never an operator, oneself or a deleted user; the start URL once, in the same session, within two minutes; full impersonation with the hard limits and the "operator as user" label; the banner with only the two people and nothing of another tenant; return, sign-out, the time limit, the prune job, a new initial password.
  - `Integration\UserInitialPasswordTest`: the password once over the API and MCP, never in the log, the audit trail or a later answer; the forced change; *New initial password*.
  - `Ui\UserPagesTest`; changed: `Ui\ResourcePagesTest` (no password field on create), `Integration\UserServiceTest` (the `view_as` cascade count), `Architecture\CodeRulesTest` (`view_as` on the system table list).
  - The real-browser proof is `tests/Browser/view-as-proof.mjs`, run with `bin/proof`. Screenshots are in `docs/screenshots/2026-12-04-view-as/`.

### Slice 13: retention (work item #27, with #303, PR #24, merged as `342badf`)

What a tenant's settings say is old enough goes, every hour, tenant by tenant, in small batches. The defaults are decision 10's proposal, used as proposed: message bodies 3 days, the ledger 30 days.

- **Settings** on the tenant (`tenants.retention`, `0016_retention.sql`): `message_bodies_days` (1 to 365) and `ledger_days` (1 to 3,650), each `null` for "not set". Each setting is the tenant's own, else for a child its parent's, else the default; bodies are never kept longer than the ledger that applies. Sent together, bodies longer than the ledger are refused (`422`, `/retention/message_bodies_days`). The object is replaced as a whole, like `limits`.
- **Who sets them** (chosen within slice 12's rules): operators on any tenant (`tenants.create`, `tenants.update`); a parent's keys with `tenants:write` and its owners on their children (`child_tenants.create`, `child_tenants.update`). A child's own keys and people cannot change it, as they cannot change their limits. A parent's setting covers each child that has none of its own, setting by setting, and only its own children.
- **API:** every tenant answer carries `retention` (the tenant's own settings) and `retention_effective` (the days that apply). A child is told the numbers, never where they came from.
- **MCP:** `tenants_create`, `tenants_update` (operators), `child_tenants_create` and `child_tenants_update` take `retention`; their input schemas come from the OpenAPI document.
- **UI:** the tenant form and the child tenant form have *Keep message bodies (days)* and *Keep the ledger (days)*, empty for the default (or for a child, its parent's setting); the Tenants and Child tenants lists have a *Kept* column with the days that apply.
- **The purge** (`Retention\RetentionPurge`, the job `retention.purge`, enqueued hourly by the scheduler with a unique key):
  - **Bodies** past `message_bodies_days` lose their MIME (`mime_encrypted` emptied, `message_bodies.purged_at` set); the body row, its messages and their ledger stay (`Integration\RetentionTest::testBodiesArePurgedAndTheLedgerStays`).
  - **The ledger** past `ledger_days` goes: a message (created and last changed before the cutoff) with its attempts, events, outbox events and webhook deliveries; then bodies no message uses; then webhook deliveries (#303), outbox events and raw provider events of their own; and the per-message usage marks (`usage_subjects`). The daily usage counts (`usage_daily`) stay with the ledger (`::testLedgerRowsOlderThanTheTenantsSettingArePurged`); since work item #345 they, and audit events, go after periods of their own (below).
  - **Never in flight:** no message that is queued (held and scheduled mail included), preparing or sending, nor one whose outbox event or webhook delivery is pending, nor a body any such message uses, nor a raw event not yet processed. The check sits in the statement that deletes or empties, so nothing in between can slip through.
  - **Bounded and idempotent:** each statement touches at most 500 rows by key and commits on its own; a run stops after 20 batches per kind and tenant and the next run goes on (`::testAPurgeIsBoundedAndGoesOnInTheNextRun`). A second run removes nothing.
  - **Audited:** each tenant purge that removed anything writes one append-only event `tenant.retention_purged` in that tenant's trail, by the system, with the counts and the days, never content.
- **#303** (from slice 9) is folded in: webhook deliveries keep the body sent and every attempt until the ledger they belong to goes.
- **Tests:**
  - `Integration\RetentionTest`: the two named tests above, the bound, and `::testTheWorkerRunsThePurgeEveryHour` (the scheduler enqueues once, the worker runs it).
  - `Isolation\RetentionIsolationTest::testAPurgeFollowsEachTenantsOwnSettingAndAParentsReachesOnlyItsChildren` (another tenant, a child with and without its own setting, another parent's child, each audit event in its own trail) and `::testWhoMayChangeARetentionSetting`.
  - `Contract\RetentionApiTest` (the schemas, the refusals, a parent's key, a child's `GET /v1/me`, the MCP tools), `Ui\RetentionPagesTest`, `Unit\TenantRetentionTest` and the retention cases of `Unit\TenantRulesTest`.
  - The real-browser proof is `tests/Browser/retention-proof.mjs`, run with `bin/proof`. Screenshots are in `docs/screenshots/2026-12-04-retention/`.

#### As planned

- Scheduled purge of message bodies after the retention period and of ledger rows after theirs (defaults in decision 10), per-tenant settings on the tenant.
- Added by slice 9 (backlog item #303): webhook deliveries keep the body sent and every attempt until something is erased; they should be purged with the ledger.
- Tests: `Integration\RetentionTest::testBodiesArePurgedAndTheLedgerStays`, `::testLedgerRowsOlderThanTheTenantsSettingArePurged`.

### Suppress an address after repeated soft bounces (work item #291, PR #25, merged as `7664565`)

Found in slice 8: soft bounces counted but nothing ever suppressed an address that kept soft-bouncing, so a dead mailbox that answers with temporary errors was mailed for ever.

- **The rule** (proposed here; the owner may change the default): an address that soft-bounced on **3 different UTC days within 14 days**, with **no delivery to it in between**, is suppressed in the tenant with reason `soft_bounced` (*Repeated soft bounces*) and source `feedback`, through `Suppressions\SuppressionList` like a hard bounce, in the same transaction as the event (`Feedback\SoftBounceRule`, called by `FeedbackProcessor`).
  - Why days, not bounces: SES reports a soft bounce only after it gave up retrying the message, so one is already a bad day; several on one day are usually one full mailbox during a busy send and say nothing about tomorrow. Three separate days inside two weeks, with nothing delivered in between, is a mailbox that does not take mail.
  - Counted per tenant only, from the ledger's `soft_bounce` events, by the time SES gives; only events after the address's last delivery and after the last release of a suppression of it. Releasing starts the count again, so a person who releases an address is not overruled by the next bounce.
  - The suppression's note says how many days within how many, and the last message. A stronger existing reason (complained, hard_bounced) stays; `soft_bounced` ranks after `hard_bounced` and before `invalid`.
  - Retention (slice 13) erases old events with the ledger; a window longer than the tenant's ledger counts what is left.
- **Settings** on the tenant (`tenants.soft_bounces`, `0017_soft_bounces.sql`): `bounce_days` (2 to 30) and `within_days` (2 to 90), `null` for not set; the tenant's own, else a child's parent's, else the default; `bounce_days` never more than `within_days` (refused when both are sent). Set as retention is: operators through `tenants.*`, a parent's keys with `tenants:write` and its owners through `child_tenants.*`; a child's own keys and people cannot. Every tenant answer carries `soft_bounces` and `soft_bounces_effective`. The rule cannot be switched off: 30 days within 30 is the loosest.
- **API, MCP, UI:** the reason `soft_bounced` in `SuppressionReason` (create, list filter, import as `soft_bounced` or `soft_bounce`); `tenants_*` and `child_tenants_*` tools take `soft_bounces`; the tenant and child tenant forms have *Suppress after soft bounces on (days)* and *Within (days)*; the suppressions pages show *Repeated soft bounces*.
- **Tests:** `Integration\SoftBounceRuleTest` (three days suppress, a one-day burst does not, a delivery or a release starts the count again, the window, the tenant's own rule); `Isolation\SoftBounceIsolationTest` (the same address in two tenants never adds up, a parent's rule reaches only its children and its bounces are not theirs, who may change a rule); `Contract\SoftBounceRuleApiTest` (schemas, refusals, the reason, MCP); `Ui\SoftBounceRulePagesTest`; unit cases in `Unit\TenantRulesTest` and `Unit\TenantRetentionTest`. Changed for the new reason: `Integration\SuppressionListTest`, `Ui\SuppressionPagesTest`, `Mcp\McpTest`.

### Tell the owners when a webhook endpoint is disabled (work item #304, PR #26, merged as `27e366b`)

Found in slice 9: Mailkern disables an endpoint after 50 failed deliveries in a row or three days of failing, and nobody was told; events waited unseen until someone opened Webhooks.

- **Notices** (`notices`, `0018_notices.sql`, `ntc_` ids): what Mailkern has to tell a tenant's owners. When `WebhookService` disables an endpoint by its failure streak, `Notices\NoticeService::endpointDisabled` opens one notice for it (`kind` `webhook_endpoint_disabled`, the endpoint as `subject`), in the same step that records `webhook_endpoint.disabled`, and records `notice.created`. One open notice per endpoint: more failures while it stays disabled open none; disabled again after a resume opens a new one.
  - The title and text name the endpoint by its description, or the URL's host, and its id, never the URL (a URL may hold a token); they say why it was disabled and what to do (fix the receiving side, open Webhooks, resume it).
  - States: `open`, `dismissed` (by a person, `notice.dismissed`, idempotent) and `resolved` (by Mailkern, when the endpoint is resumed or deleted; `notice.resolved` with who did it). A dismissed notice stays dismissed.
  - Retention (slice 13): a closed notice goes with the ledger; an open one stays until it is closed. Erasing the tenant cascades (section 5).
- **The e-mail**, only when the tenant's own sending is set up: the job `notice.email` (`Notices\NoticeEmailHandler`, queued with the notice, unique per notice, three attempts) sends through the tenant's own SES connection, from `notices@` its oldest verified sending domain, as *Mailkern*, to the tenant's own live owners (at most 50), with `MessageService` like any message (idempotency key `notice-<id>`, so it counts in the tenant's ledger and usage and a second run sends nothing twice). Plain text, no link and no URL: the owners sign in as they always do. Not sent, with the reason in `email.note`, when the tenant has no verified domain, its sending is refused (suspended, deleted, over its limit), it has no owners, or the notice is closed by then. Recorded as `notice.emailed` with the count and the submission, never addresses. There is no Mailkern-wide mail: a tenant without sending is told in the app only.
- **Access:** new scopes `notices:read` and `notices:write`. Owners hold every scope; members and viewers neither, so they see no banner. A parent's owners and keys reach their children's notices as the rest of a child (slice 12); a child never reaches its parent's.
- **API, MCP:** `GET /v1/tenants/{tenant}/notices` (newest first, `state` filter, cursor pages), `GET …/notices/{notice}`, `POST …/notices/{notice}/dismiss`; tools `notices_list`, `notices_get`, `notices_dismiss`.
- **UI:** an open notice shows as a banner above the tabs on every page of the tenant for its owners, at most five, with *Open endpoint* (the endpoint's page, where it is resumed) and *Dismiss* (back to the same tab; the return address must stay inside the tenant).
- **Tests:** `Integration\WebhookDisabledNoticeTest` (one notice per disable, no URL, no e-mail without sending, resume and delete resolve, disabled again opens a new one; e-mail to the two owners and not the member from the tenant's domain, no link, nothing sent twice; dismiss once); `Isolation\NoticeIsolationTest` (another tenant's notices are 404, members, viewers and keys without the scopes are refused, a parent reaches its child's and not the other way round); `Contract\NoticesApiTest` (schemas, filter, pages, MCP tools); `Ui\NoticePagesTest` (banner for owners only, dismiss and its return address); browser proof `tests/Browser/notices-proof.mjs`.

### Audit events and daily usage counts kept 30 days (work item #345, PR #27, merged as `1e1f95f`)

The owner's decision of 2026-12-04 (decisions 10 and 11): audit events and daily usage counts are no longer kept until the tenant is erased. An extension of slice 13's retention.

- **Settings:** `audit_days` and `usage_days` in the tenant's `retention`, beside `message_bodies_days` and `ledger_days`: 30 to 3,650 days, `null` for not set. The tenant's own, else a child's parent's, else 30 (`Tenant::RETENTION_DEFAULTS`). Existing tenants store none, so they get the 30 days. Set like the other periods: operators through `tenants.*`, a parent through `child_tenants.*`. A stored value below 30 (it cannot be saved) is read as 30.
- **The purge** (the same hourly `retention.purge` job, `Retention\RetentionPurge`): per tenant, audit events created before `audit_days` ago and usage days before `usage_days` ago, 500 rows per statement and 20 batches per kind and run, then the next run goes on. Running it twice deletes nothing the second time. The platform's own audit events (no tenant) go after the default 30 days (`purgePlatform`).
- **The trail of purges:** each tenant purge that removed anything writes `tenant.retention_purged` with counts and settings, never content (the platform's, `platform.retention_purged`). These records are kept 365 days, or `audit_days` if longer, so the trail outlives what it purged. They count as `purge_records` when they go.
- **The one deleting path:** `Retention\AppendOnlyPurge` holds the only statements that delete from `audit_events` and `usage_daily`. Only `RetentionPurge` calls it, and it refuses any cutoff inside 30 days of now. There is no repository over either table, so the generic hard delete cannot reach them. No API operation or MCP tool writes to them, and the API answers a delete with 404 or 405. `Architecture\CodeRulesTest::testOnlyTheRetentionPathDeletesAuditEventsUsageCountsAndMailTraces` fails on any other deleting statement in `src`, `bin`, `public` or `database`. A database trigger was considered: the migrator splits statements at semicolons, and the trigger would need privileges the deploy may not grant, so the rule is held in code and tested. Erasing a tenant takes its rows at once through the foreign keys, as before.
- **Usage shows only the retained window:** `GET /v1/usage` (and MCP `usage_list`) reads days from `retained_since` (today minus `usage_days`; for every tenant at once, the default, which no tenant goes below) and says `partial: true` when the range asked for starts earlier: no error, no rows and no zeros for the days that are gone, and the totals cover only the kept days. The *Usage* pages say from when counts are kept, and the tenant's day table stops at that day instead of filling zeros.
- **UI:** *Keep audit events (days)* and *Keep daily usage counts (days)* on the tenant and child tenant forms. A schema refusal of a number now names the bound ("must be at least 30") instead of "is out of range".
- **Tests:** `Integration\AuditUsageRetentionTest` (both kinds purged only past the period, idempotent; the purge records' year; a longer setting keeps its rows and a child keeps its parent's, setting by setting; the platform's events; the dedicated path refuses inside 30 days; erasure still erases everything); `Contract\RetentionAuditUsageApiTest` (the settings and their bounds, `retained_since` and `partial`, no operation or tool deletes); `Ui\AuditUsageRetentionPagesTest`; `Unit\TenantRetentionTest`; the architecture test above. Changed for the new keys: `Unit\TenantRulesTest`, `Contract\RetentionApiTest`, `Isolation\RetentionIsolationTest`, `Ui\RetentionPagesTest`.

### Pass PUBLIC_URL to the worker (work item #290, PR #28, merged as `431134e`)

Found in slice 8: only the `web` container knew Mailkern's public address (Coolify's `SERVICE_FQDN_WEB_8080`), so the scheduled check of an SES connection could not subscribe its feedback topic. The owner approved this compose change on 2026-12-04.

- **Compose:** `PUBLIC_URL: ${PUBLIC_URL:-}` in `x-app-environment` (`docker-compose.yml`) and `x-local-environment` (`compose.local.yml`), which `web`, `worker` and `scheduler` share. It is empty unless set, so nothing changes until it is. Nothing else in a compose, Dockerfile or CI file changes.
- **Coolify:** set `PUBLIC_URL` to the web service's domain, for example `https://app.mailkern.com` (`.env.example`, README "Deploy with Coolify"). `SERVICE_FQDN_<SERVICE>` holds the bare domain without scheme, and the numeric suffix only names the container port the proxy routes to (Coolify's documentation, "Docker Compose"). So `SERVICE_FQDN_WEB_8080` gives `https://<domain>` through `Services::httpsBase`, which would keep a port only if one were given.
- **No code change:** `Services::feedbackBaseUrl` already reads `PUBLIC_URL` first.
- **Tests:** `Integration\PublicUrlSubscriptionTest` builds Services from environment values, as a container does, without Coolify's variables, and runs the scheduler. With `PUBLIC_URL` set (a URL, or a bare host) the check subscribes the topic at `https://<host>/v1/feedback/ses/<token>`. With it empty, the connection is checked and not subscribed. Both compose files pass `PUBLIC_URL` to all three app containers (parsed as YAML).

### The live SES check script (work item #21, decision 3, this pull request)

The owner set up the SES side on 2026-12-05 ("ses is done. run the test."): an AWS sandbox account, a connection in Mailkern production and a sending identity. The test is a script that Nexus runs from the owner's machine with a Mailkern API key he keeps in a local file. This repository and its agent never hold a credential or call AWS. Mailkern calls SES with the tenant's own connection, as for any customer.

- **`bin/ses-live-check`:**
  - Flags `--from`, `--to`, `--base-url` (default `https://app.mailkern.com`), `--key-file` (default `~/.config/mailkern/api-key`), `--report`, `--wait` (600 s), `--interval` (5 s), `--dry-run` and `--help`.
  - It uses only the public API, against the key's own tenant. The steps, the checks and the report are in the README, "Live SES check".
  - Exit 0 only when every check that ran passed; 1 on a failure; 2 when a flag or the key file is wrong, before any request.
- **Safety:**
  - The key comes only from the file. A file every user can read is refused where there are POSIX permissions.
  - The key is masked in every output, error and report, and so is every address except SES's three simulator addresses.
  - The recipients are a hard-coded allowlist (`success@`, `bounce@`, `complaint@simulator.amazonses.com`) plus `--to`, one per request, at most four per run (`SendGuard`). A retry reuses the `Idempotency-Key`.
  - Nothing is deleted or edited; the report lists the suppressions the run caused and how to release them. It asks nothing interactively.
- **Code:** `src/LiveCheck/`, independent of the rest of `src/` and of Composer, so the script runs on any PHP 8.4+ with openssl. HTTP is PHP's stream wrapper (TLS verified, redirects not followed), so curl stays the webhook adapter's alone.
- **Tests (no live call):** `Unit\SesLiveCheckTest` (recorded API answers), `Unit\SesLiveCheckSafetyTest`, `Unit\SesLiveCheckScriptTest` (the script as a process) and `Integration\SesLiveCheckApiTest`. The last runs the whole check against the real HTTP kernel, with the recorded SES and SNS feedback answering as the mailbox simulator does.
- **Not in this pull request:** the live run itself, which Nexus does after the merge.

### Slices that wait for an owner's decision

Each becomes a numbered slice, built to the same contract, when the decision is made: **live SES check** (decision 3, answered 2026-12-05: the script above), **SMTP relay provider** (decision 8), **open and click tracking** (decision 9), and the phase 2 items (decision 5): inbound webhook, Cloudflare domain registration, security checks, mail testing.

## 10 Test plan

### Suites and where they run

All suites run in the Linux test container (`php bin/test`, which builds and runs the `tests` service of `compose.local.yml`; CI runs the same on manual dispatch).

| Suite | What | Needs |
|---|---|---|
| `unit` | pure classes, the health check command, the test runner's verdict | PHP |
| `integration` | services against MariaDB and Redis; AWS and DNS replaced by recorded fakes; the real `bin/worker` and `bin/scheduler` processes | MariaDB, Redis |
| `isolation` | tenant boundaries, every operation of every resource, two tenants | MariaDB, Redis |
| `contract` | the API over HTTP against `openapi/mailkern.yaml`, every response checked against its schema | MariaDB, Redis |
| `mcp` | the MCP protocol, the tools, both transports (added in slice 1a) | MariaDB, Redis |
| `ui` | rendered pages and form round trips through the real kernel with a signed-in session (added in slice 1a) | MariaDB, Redis |
| `architecture` | rules over code, templates and migrations | PHP |
| e2e (`tests/E2e`, `php bin/test --testsuite e2e`, slice 11 until M2.8) | Haraka + API + worker + fake SES in the local stack. Since M2.8 these tests are `MailserverE2e\SmtpIntakeTest`, against `mk-mail` | the mail server suite's `mailserver-e2e` and `mk-mail-e2e` services of `compose.local.yml` |
| `mailserver-e2e` (`tests/MailserverE2e`, `php bin/test --testsuite mailserver-e2e`, work item #377) | the mail server's end-to-end specification, every test skipped and naming its milestone until it is built (`docs/MAILSERVER.md`, section 8) | nothing yet; from M0 the `mailserver` profile |
| Go (`mailserver/`, `php bin/test --go`, work item #400) | the mail server's Go packages and their fuzz seeds, judged by `Testing\GoTestRun` | Docker: the `tests-go` service of `compose.local.yml`, profile `mailserver` |
| mk-mail image (`php bin/test --go-image`, work item #401) | the built image and the running `mk-mail` container: healthy, uid 10001, read-only, no capabilities, no shell, no published port | Docker: the `mk-mail` service, profile `mailserver` |

**No live accounts:** the SES client is built from recorded responses, the DNS resolver is a fake, the SES client of the test environment refuses every call (`Architecture\NoLiveCallsTest::testTheTestEnvironmentNeverCallsAws`, slice 4), the certificate fetches of slice 8 refuse every call there, and the webhook HTTP client posts only to this machine and refuses every other host before connecting (`::testTheTestEnvironmentRefusesNonLocalHosts`, slice 9; only the curl adapter calls curl, `::testOnlyTheWebhookAdapterCallsCurl`). The webhook integration tests post over real HTTP to a receiver they start on this machine.

### Promises proven now (slice 0b)

| Promise | Test |
|---|---|
| `/healthz` answers 200 when the database (migrated) and Redis answer | `Integration\HealthzTest::testHealthzAnswers200WhenTheDatabaseAndRedisAreUp` |
| … and 503 naming the failing check otherwise | `::testHealthzAnswers503WhenTheDatabaseIsDown`, `::testHealthzAnswers503WhenRedisIsDown`, `::testHealthzAnswers503WhileAMigrationIsPending` |
| The health body never carries credentials or hosts | `::testTheHealthBodyNeverCarriesCredentialsOrHosts` |
| Migrations run twice without harm, a new one is applied once, a changed one is refused | `Integration\MigratorTest::testRunningTheMigrationsTwiceAppliesNothingAndKeepsTheData`, `::testANewMigrationIsAppliedOnTheNextRunOnly`, `::testAMigrationChangedAfterItWasAppliedIsRefused` |
| The first migration creates the schema version table | `::testTheFirstMigrationCreatesTheSchemaVersionTableAndIsRecordedInIt`, `::testAMigrationSetThatNeverCreatesTheVersionTableIsRefused` |
| The container check fails when a process stops listening; it needs no sockets extension | `Unit\HealthcheckCommandTest::testTheTcpCheckFailsWhenTheProcessStoppedListening`, `::testEveryTargetMustAcceptForTheWebCheckToPass`, `::testTheProbeNeedsNoSocketsExtension` |
| A job is claimed once; failures retry then dead-letter; expired leases come back | `Integration\JobsTest::testTwoWorkersClaimOneJobOnce`, `::testAFailingJobRetriesWithBackoffThenGoesToTheDeadLetters`, `::testAnExpiredLeaseGoesBackOnTheQueue` |
| One scheduler is active; tasks run on their interval and are recorded | `::testOnlyOneSchedulerHoldsTheLock`, `::testTheSchedulerRunsDueTasksOnTheirIntervalAndRecordsEachRun` |
| Pruning deletes only old finished jobs | `::testThePruneJobDeletesOnlyOldFinishedJobsAndKeepsDeadOnes` |
| Worker and scheduler stop cleanly on SIGTERM, SIGQUIT and SIGINT | `Integration\ProcessSignalsTest::testTheProcessStopsCleanlyOnTheSignal` (six cases) |
| A test run without a summary fails; zero tests with test files fails | `Unit\TestRunVerdictTest::testARunWithoutASummaryFailsEvenWithExitCodeZero`, `::testZeroTestsFailWhenTestFilesExist` |
| Every table carries `tenant_id` or is a listed system table; no TODO; no licence | `Architecture\CodeRulesTest` |

The promises of later slices are named in their slice in section 9.

## 11 Decisions only the owner can make

1. **The licence. Answered 2026-12-09** by the owner: AGPL-3.0-only, copyright SitePoint Systems ApS, plus a commercial licence (`LICENSING.md`). This covers the delivery code reused from HeySender, which is the company's own. The repository stays private until he says publish.
2. **Pull requests that touch Docker, compose or `.github`** wait for his approval (slice 0b did; slice 1a changes the `Dockerfile` and both compose files). Setting up Coolify is his (README, "Deploy with Coolify"); from slice 1a on it needs the `APP_KEY` variable.
3. **A controlled live test** against a real SES sandbox before the first release that claims "works with SES": an AWS account of his choosing, a test domain, credentials stored where he says. Needs a credential and may cost a little. **Answered 2026-12-05** ("ses is done. run the test."): the owner set up an SES sandbox account and a connection in production. The test is `bin/ses-live-check` (section 9), run by Nexus from his machine with a Mailkern API key in a local file; the AWS credential stays in the tenant's connection.
4. **Hosting and releases.** Coolify deploys from `main` on push; `develop` never deploys. **The first deploy does not end the auto-merge rule for `develop`**: the rule only has to be switched off (`nx gate auto-merge off mailkern`) if Coolify is ever pointed at `develop`. His to decide: the server, the host name (for example `app.mailkern.com`), and each release pull request `develop → main`, which he approves himself.
5. **Phase 2, item by item:** inbound webhook, Cloudflare domain registration (registration costs money), security checks, mail testing.
6. **Pricing and metering for a hosted service. Answered 2027-01-02** by the owner: there is no hosted service. Mailkern is open source and self-hosted only; companies can get an enterprise licence on request. `SendingPolicy` and `UsageRecorder` stay as they are, for an installation with several customers of its own.
7. **Runtime dependencies**, asked at the start of the slice that needs them (named in section 9). Slice 0b adds none: only the PHP extensions `redis` and `pcntl` in the image. **Slice 1a, answered 2026-12-03 (question 222):** `twig/twig`, `symfony/yaml`, `opis/json-schema`, and `@tailwindcss/cli` in a Node build stage. `nikic/fast-route` and `vlucas/phpdotenv` are not added.
8. **An SMTP relay** as a product feature (send through any SMTP server instead of SES) or not.
9. **Open and click tracking**: Mailgun has it, HeySender has the code; not in the phase 1 list, so not built unless he says so.
10. **Retention defaults:** message bodies (proposed 3 days) and the ledger (proposed 30 days), configurable per tenant. Slice 13 uses the proposal as the defaults (`Tenant::RETENTION_DEFAULTS`); changing them is one constant and needs no migration, since a tenant without a setting stores none. **Audit events and daily usage counts: 30 days, the owner's decision of 2026-12-04 (work item #345).** They were kept until the tenant was erased; no longer. The reason: audit events carry the caller's IP address and, for `user.created`, `user.initial_password_issued` and `user.erased`, the account holder's e-mail address, which should not be kept for ever; the daily counts hold no content, and the same period keeps the usage history and the audit trail alike. Both are per-tenant settings like the others (`audit_days`, `usage_days`, inherited from a parent), 30 to 3,650 days: never less than 30. The platform's own audit events (no tenant) are kept for the default 30 days. The purge's own records, `tenant.retention_purged` and `platform.retention_purged` with counts only, are kept 365 days (or `audit_days`, if longer), so the trail of purges survives what they purged.
11. **Append-only records** (attempts, events, deliveries, raw events, usage, audit) are read-only rather than full CRUD, because an editable ledger proves nothing (section 3). **Answered yes** by the owner on 2026-12-04 (work item #19): slice 7's attempts and events are read through the message's timeline and go only with their message. **Audit events and usage counts are no longer kept until the tenant is erased** (the owner's decision of 2026-12-04, work item #345; reason in decision 10): they stay append-only for everything the app does, and only the retention job deletes them, after 30 days or the tenant's longer setting. Enforced by one dedicated path, `Retention\AppendOnlyPurge`, which only `RetentionPurge` calls and which refuses a cutoff inside 30 days; no API operation, MCP tool or page deletes them (`Contract\RetentionAuditUsageApiTest`), and an architecture test (`CodeRulesTest::testOnlyTheRetentionPathDeletesAuditEventsUsageCountsAndMailTraces`) fails on any other statement that deletes from either table. Erasing a tenant still takes all of its rows at once, through the foreign keys.
12. **Database backups in production. Answered 2026-12-03:** they go to the Hetzner Storage Box, like his other products. The Coolify server's six-hourly host backup dumps every MariaDB container with its own root password and syncs to the box. So the Mailkern database joins it without a backup service or a credential in this repository. At the first deploy: check that the backup log has a dump line for Mailkern's `mariadb` container, then test a restore of that dump into a throw-away MariaDB 12.3 container and record the result. The steps are in the README under "Deploy with Coolify", "Backups".

## 12 Decisions taken here

- Haraka for SMTP submission (section 2; replaced by `mk-mail` at M2.8); the queue in MariaDB; Redis only for rate limits, token use and wake-ups.
- One image for web, worker and scheduler; nginx and PHP-FPM in one container under supervisord; every process runs as uid 10001.
- Health checks: web = TCP connect to nginx and PHP-FPM with core PHP; worker and scheduler = a heartbeat file (no network, a stuck loop goes stale); MariaDB = its own `healthcheck.sh`; Redis = `ping`.
- Migrations run at the start of every app container under a database lock; `/healthz` answers 503 while one is pending.
- `stop_signal: SIGTERM` for worker and scheduler, and both handle SIGQUIT too: the php-fpm base image's `STOPSIGNAL SIGQUIT` made Docker kill the worker after the grace period until this was found in the proof.
- **Parent tenants, one level** (slice 12): a parent's keys and people reach its children with their own scopes and roles; a child is told nothing of its parent or siblings; a parent's daily limit covers the family; a deleted parent's children are deleted by inheritance and a suspended parent's children do not send (section 5).
- One tenant level with an optional parent; one message row per recipient, one body per submission; suppressions per tenant, address stored encrypted.
- Soft delete never touches children; children are inactive by inheritance (section 5).
- `php bin/test` on a host delegates to the Linux test container, so the merge gate, CI and a person run the same thing.
- **An initial password instead of a set-password link** for an account made by *Add member* (2026-12-04, work item #33): Mailkern sends no e-mail yet, and the person adding the member should only have to copy. The initial password is generated, shown once, stored only as an Argon2id hash, and good for one thing: choosing your own password at the first sign-in. The risk of passing it on by hand is stated in section 3, "Flows", step 11, and in section 13.
- **Operators create users with the password as text, and view as them, with full impersonation** (2026-12-04, work item #334; the owner's answer to question 282): an operator acts as the user, not only looks, within hard limits (operators only and never as another operator, a banner on every page with one-click return, 30 minutes at most, the user's password, e-mail address, profile, sessions and API keys untouchable, no message sent in their name) and with every action recorded as "operator as user". The view-as is a session of the user marked with its `view_as` row, so every existing tenant and scope check applies unchanged; it starts from a one-time URL bound to the operator's own session so no API key, MCP client or other browser can start one. Section 3, "Access".
- **Feedback without a new dependency** (slice 8): SNS certificates and subscription confirmations go over PHP's own HTTPS streams behind the `Feedback\SnsHttp` interface; the AWS SDK's SNS client (already in for SES) asks for the subscription. Raw provider events keep the body encrypted, and the AnomalyGuard pauses the connection, since domains have no paused state.
- **Webhooks over PHP's curl extension** (slice 9, the owner's answer to question #269): no Guzzle; `Webhooks\WebhookHttp` with `CurlWebhookHttp`, pinned to the address the SSRF guard checked. Redeliver makes a new delivery so deliveries stay append-only, and delivery bodies are stored encrypted.
- Local stack on its own compose project (`mailkern-local`) and host ports overridable (`MAILKERN_HTTP_PORT`, `MAILPIT_UI_PORT`, `MAILPIT_SMTP_PORT`), because 8080 and 8025 are often taken.

## 13 Risks

| Risk | Effect | What we do |
|---|---|---|
| The copied code drifts from HeySender | a fix lands in one only | `docs/REUSE.md` records the source commit per file; long term HeySender sends through Mailkern |
| Rights of others in the code | the commercial licence cannot be offered | no outside contribution without the agreement (`CONTRIBUTING.md`); dependency licences listed and checked |
| Duplicates after lost SES feedback | a rare second copy | HeySender's timeout wait; documented |
| Tenant SES secrets in our database | a leak exposes customers' AWS keys | encryption bound to the row, master key outside the database, a test that the secret never leaves; recommend keys limited to the SES calls we make |
| A webhook URL aimed inside the network (SSRF) | Mailkern posts to an internal service or a cloud metadata address | https only; every address the host resolves to must be public; the post is pinned to the checked address; no redirects; checked on save and on every attempt; answers read up to 64 KiB (slice 9) |
| A webhook endpoint that fails for days | events pile up and are retried | 8 attempts with backoff per delivery; 50 failures in a row or three days disable the endpoint, in words on its page; resume sends what waited; redeliver for what was exhausted (slice 9) |
| Forged feedback | real addresses suppressed | SNS signature and certificate checks (host `sns.<region>.amazonaws.com` over HTTPS, in the topic's own region), the connection's own topic only, a secret token per connection, one neutral `403` for every refusal so nothing can be probed, and the body kept as received for review and replay (slice 8) |
| Feedback that never arrives (no public address, a subscription never confirmed) | bounces and complaints are not suppressed; the AnomalyGuard sees nothing | the connection's page shows the subscription state; a check asks SNS again after 10 minutes; `PUBLIC_URL` reaches the worker and scheduler (work item #290) once it is set in Coolify |
| An AnomalyGuard pause stops a tenant's sending | mail waits until someone resumes | the reason is in words on the connection; only the tenant's own figures (complaints above 0.1 %, hard bounces above 5 %, at least 50 messages) pause; audited as `ses_connection.auto_paused` |
| SMTP intake abused as a relay | spam under the tenant's SES | authenticated submission only, `smtp:send` scope, rate limits, verified domains only |
| Raw MIME in MariaDB | large tables, slow backups | retention purge (slice 13); bodies behind a `BodyStore` interface from slice 7 |
| Long-running PHP | memory growth, stale connections | recycling, reconnect on "gone away" (seen working in the proof), the scheduler recovering expired leases |
| An initial password passed on by hand is seen by someone else | that person can sign in as the new member until they choose their own password | the account reaches one tenant with the role given; the first sign-in can only choose a password; the person notices when the given password stops working; *New initial password* replaces it; the README says to use a channel you trust |
| An operator viewing as a user acts wrongly in their name (work item #334) | a change in the user's tenants that the user did not make | operators only, at most 30 minutes, the banner on every page; every action recorded as "operator as user" and start and end in the audit log; the user's password, e-mail address, profile, sessions and API keys cannot be changed and no message can be sent |
| An operator's initial password for a new user is seen by someone else | that person can sign in as the user until they choose their own password | the first sign-in can only choose a password; *New initial password* replaces it and signs the user out; the README says to use a channel you trust |
| A backup that was never restored | data loss on a disk failure despite "OK" lines | decision 12: the host backup to the Storage Box, with the dump line checked and a restore tested at the first deploy |
| Coolify's variable naming changes (`SERVICE_FQDN_*` and the newer `SERVICE_URL_*`) | the domain is not routed | the README says to set the domain on `web` by hand if the field is empty |
| MariaDB's user and password are set only when its volume is new | changing them later breaks the connection | the README says to set them before the first deploy |
| The IMAP and JMAP route is undecided | phase 1 tables might not fit later | keep tenants and domains generic; no mailbox concepts before the outline |

## 14 Phase 3: Mailkern's own mail server (work item #377, design only)

The owner's direction of 2026-12-05: Mailkern becomes a complete mail server, "where only sending is relying on outside services", and eventually replaces Microsoft Exchange. **Go for the protocol servers (SMTP, IMAP, POP3, JMAP), PHP without a framework for the control plane.** Nothing from Stalwart is used or run (the earlier Stalwart brief was stopped by the owner the same day).

**The design and the specification are in [`docs/MAILSERVER.md`](MAILSERVER.md)**: the principles every later pull request is held to (section 0), the architecture and the control-plane contract, the mail store, the mail trace, the spam and authentication pipeline, outbound through the existing sending path, operations, the milestones M0 to M8 with their tests and sizes, the end-to-end suite, the risks, and twelve decisions for the owner (D1 to D12). **Nothing in it is built.** The end-to-end suite exists as skipped tests (`tests/MailserverE2e`, `php bin/test --testsuite mailserver-e2e`, not in the default run); `Architecture\MailserverSpecTest` keeps it and the document in step. M0 starts only after Nexus has brought the document to the owner.

### Where this contradicts the plan above

| Plan as it stood | Now |
|---|---|
| Section 1: phase 1 is **a sending platform**, a Mailgun alternative; inbound mail is a phase 2 item; IMAP, JMAP and shared mailboxes are "later, not decided" and wait for a build-route outline | Receiving, storing, filtering and serving mailboxes become the core of the product, and `docs/MAILSERVER.md` is that outline. The sending platform stays and becomes the outbound path of the mail server |
| Section 11, decision 5: **inbound mail to a signed webhook** as a phase 2 item | Inbound mail goes to mailboxes on our own server. A webhook on receipt can follow as a feature of the trace, but it is no longer the inbound design |
| Section 2 and section 12: **Haraka** for SMTP submission, Node.js in its own container | Replaced by `mk-mail`'s submission listener at M2 and then removed, in one pull request with the owner's approval (MAILSERVER.md section 5, decision D12). Haraka is outside software, which the owner no longer wants. **Done in M2.8 (#434)** |
| Section 1: **out of scope everywhere: an SMTP server written in PHP** | Still true: the SMTP server is written in Go |
| Section 2: **one language (PHP)** in the runtime, plus Node.js for Haraka (gone since M2.8; Node stays a build tool for Tailwind) | Two: PHP for the control plane, Go for the daemons. Go modules are dependencies like Composer packages, asked first, default no (MAILSERVER.md section 0) |
| The house stack (Stack.md): **MariaDB always** | Relational data stays in MariaDB. The mail store's index is our own file format, because a Go SQL driver would be a dependency and serving mail must not depend on the control plane (decision D1) |
| Section 2: everything behind the Coolify proxy on HTTPS; the production compose file publishes no port | `mk-mail` publishes host ports 25, 465, 587, 993 and 995 (143 and 110 by decision D8), and needs port 25 open at Hetzner (decision D3). Compose and Dockerfile changes wait for the owner as always |
| Section 11, decision 8: an **SMTP relay** to other providers as a product feature | Not needed by the mail server, which sends only through SES (principle 2). The decision stays open as it was |
| Section 10: CI on manual dispatch only | The Go project follows the New project test and CI requirements: CI on pull requests with concurrency and cancel-in-progress, `paths-ignore` for docs. A `.github` change, so it waits for the owner (M0) |
| Section 13, the last risk: "no mailbox concepts before the outline" | The outline exists. Mailbox, alias and mail-domain rows arrive with M1 |

What does not change: tenant scope everywhere, the API-first contract (every operation in OpenAPI and as an MCP tool, the UI with no private path), append-only records (the trace joins them), retention through one purge path, and **the clean-room rule: protocols and public documentation only, no Stalwart source**, which now covers every other mail server too.

### Built

The owner approved the design on 2026-12-05 ("mailkern: I want it all"). The program is on the backlog: milestones #378 to #386, decisions #387 to #398, slices #399 to #473.

- **M5, slice 7 (work item #450, this pull request): SRV records on the domain page; autoconfig with M8.**
  - **Migration `0031_mail_domain_srv_records`** (approved in question 596): `mail_domain_records.purpose` gains `srv_submissions`, `srv_imaps`, `srv_pop3s`. No row changes.
  - **Setting `MAILSERVER_CLIENT_HOST`** (approved in question 596; in `.env.example`): the host clients connect to; empty, no SRV records. Checked at start like `MAILSERVER_MX_HOST` (`Services::mailHost`).
  - **`src/MailServer/MailDomainRecords`:** the three SRV records (`0 1 <port> <client host>.` on 465, 993, 995), `judgeSrv` (found, missing, or a mismatch for a `.` target, another port or another host; what DNS showed is cleaned and cut to 1000 characters), `OPTIONAL` and `required` on each record. `MailDomainService::dnsStatus` skips records that are not required. `DnsResolver` gained `SRV`.
  - **API:** `MailDomainDnsRecord` gains `required` and the SRV purposes and type. No new operation, no new scope.
  - **UI:** the records table on the domain page shows the SRV rows marked *Optional*, with a paragraph on what they do, how DNS hosts take them, and that autoconfig and Autodiscover come later from the platform's own host.
  - **Tests:** `Unit\MailDomainRecordsTest` (SRV cases and a fuzz pass over random answers), `Contract\MailResourcesApiTest` (the records with and without the setting, a check that stays complete without SRV, a bad setting), `Ui\MailPagesTest::testTheDomainPageShowsTheClientSetUpSrvRecordsAsOptional`.
  - **Left out:** autoconfig and Autodiscover (M8, the owner's choice in question 596); SRV records for 587, 143 and 110.

- **M5, slice 6 (work item #449, PR #87, merged into `develop` as `6525525`): DMARC aggregate reports out; MTA-STS and TLS-RPT left out.**
  - **Migration `0030_mail_dmarc_reports`** (question 591, answered by Nexus under the overnight delegation): `mail_spam_policies.dmarc_reports` (0 by default) and `mail_dmarc_reports` (one row per tenant, policy domain and UTC day: sent, skipped or failed, with counts and a note; domains and counts only).
  - **`src/MailServer`:** `DmarcReportService` (the run over the tenants that report, the list), `DmarcAggregate` (counting trace events into report rows, every value checked again; RFC 9990 XML), `DmarcRua` (the rua tag, external destination verification). `SpamPolicy` and `SpamPolicyService` take `dmarc_reports`.
  - **`src/Jobs/Tasks/DmarcReportTask`:** `mail_dmarc_reports.send`, every 6 hours, the last two whole UTC days.
  - **API:** `dmarc_reports` on `SpamPolicy` and `SpamPolicyUpdate`; `dmarc_reports.list` at `/v1/tenants/{tenant}/dmarc-reports` (`spam:read`), an MCP tool. No new scope.
  - **UI:** the *DMARC reports* card on the *Spam* tab: what it does, on or off, *Turn reports on/off* for owners (with the version it saw), the latest 10 reports.
  - **Go:** `dmarc.Outcome.Published`; the `dmarc` trace event carries `published` (policy tags, never rua).
  - **Tests:** `Unit\DmarcRuaTest` and `Unit\DmarcAggregateTest` (each with a fuzz pass), `Integration\DmarcReportServiceTest` (trace to a gzipped report through the tenant's SES, once; every reason not to send; DNS that does not answer), `Contract\DmarcReportApiTest`, `Ui\SpamPagesTest::testDmarcReportsAreTurnedOnAndListed`, the isolation snapshot; Go `TestTheDMARCEventCarriesThePublishedPolicy` and `Published` in `TestAlignmentAndPolicy`.
  - **Left out:** MTA-STS (decision D10, 2026-12-07) and TLS-RPT with it (see docs/MAILSERVER.md section 0); forensic reports (`ruf`), as section 0 always said.
  - **Not yet:** no report has gone to a real receiver; the browser proof of the new card was not run (the PHP UI test covers it).

- **M5, slice 5 (work item #448, PR #86, merged into `develop` as `868fdbe`): spam policy and allow and block list screens.**
  - **UI:** `SpamPages` and `templates/spam/index.twig`, the tenant's *Spam* tab (between *Mail traces* and *Quarantine*), through `spam_policy.get` and `.update` and `sender_rules.list`, `.create` and `.delete` only. The policy shows as score bands (`SpamPages::bands`: Inbox, Junk, quarantine, refused, skipping an outcome that is off). The form sends the three scores with the version it showed as If-Match (a decimal comma is taken; `Off` sends null; *Use the defaults* sends 5, 10 and 15); a 422 comes back on its fields with what was typed, a 412 is said and the page reloads. The rules list names each rule's mailbox (from `mailboxes.list`, at most 10 pages of 100, then `mailboxes.get` for one a rule names beyond them; deleted ones marked), filters by the tenant's own rules or one mailbox (`?mailbox=`), adds a rule in one line (409 and 422 on the form) and deletes one from its row menu through `modals/sender_rule_delete.twig`. The forms and row menus need `spam:write`; members and viewers read. The mailbox page links to its rules (`?mailbox=<id>`) for anyone with `spam:read`.
  - **Tests:** `Ui\SpamPagesTest` (bands, policy, rules, filters, refusals, roles, another tenant), the tab lists in `Ui\MemberPagesTest` and `Ui\ResourcePagesTest`; the browser proof `tests/Browser/spam-proof.mjs` with its seed.
  - No migration and no API change.

- **M5.2b (work item #537, PR #85, merged into `develop` as `1914df1`): send as an alias, over SMTP and JMAP, and the outbound check.**
  - **`src/MailServer`:** `MailDirectory` loads a mailbox's aliases in a live mail domain, sorted (`Mailbox::$aliases`); `Mailbox::toInternal` carries them as `aliases`, also when an alias is answered as a recipient. `Mailbox::maySendAs`: its own address or one of those. `InternalApi::outbound` takes such an alias as `Mailkern-Mail-From` (else 403 `sender_not_owned`) and sends from it as the mailbox: the alias's domain must be a verified sending domain, the header From on it, and the recipients count in the mailbox's own send limits.
  - **Contract:** the internal `Mailbox` answer requires `aliases` (at most 20, distinct); the outbound call's descriptions say an alias may be the sender. No migration, no new operation.
  - **Go:** `controlplane` decodes `aliases` strictly (lower case, local@domain, distinct, at most `MaxAliases`; absent or null from an older control plane: none). `smtpd.Account.Aliases`: MAIL FROM takes the mailbox's address or an alias, in any case; the spool's `auth` and the outbound call's `Mailkern-Account` stay the mailbox. `smtpd.Submission.From` lets `Submit` send from an alias (checked the same way; never for a key). `jmapd`: an Identity per alias beside `i1`, its id from its address (`a` and 16 hex characters, stable while the alias exists), the Identity state from the alias list (`1` without aliases); `EmailSubmission` sends as the chosen identity: From and Sender any of the account's addresses, MAIL FROM the identity's; `identityId` is kept on the submission and filters `/query`. `Submitter.Submit` takes the sender.
  - **Tests:** `Contract\InternalApiTest::testOutboundAsAnAlias` and the fixtures `mailbox.json` and `auth-ok.json`; Go `controlplane` `TestTheAliasesDecode` and the aliases in `FuzzDecodeMailbox`, `smtpd` `TestSubmissionSendsAsAlias` and `TestSubmitFromAlias`, `jmapd` `TestIdentityPerAlias`, `cmd/mk-mail` `TestSubmissionRelaysThroughTheControlPlane` (an alias from the control plane's answer at MAIL FROM).
  - **Not yet:** a cached login keeps the alias list it had for up to the login cache's time (five minutes) after an alias changes; the change feed will shorten that. **Built since (#1548, bundle #1654):** the feed drops the cached login within one poll (5 s) of an alias change.

- **M1.11 part 3 (work item #529, PR #84, merged into `develop` as `cbc5b13`): allow and block lists, the quarantine list and release.**
  - **Migration `0029_mail_sender_rules_quarantine`:**
    - `mail_sender_rules`: tenant, mailbox (NULL for the whole tenant), `allow` or `block`, and the sender in lower case. It is unique per level through the generated `mailbox_key`.
    - `mail_quarantine`: one row per held copy (mailbox, trace and seq, blob id, size), with `state` held, released or deleted, and who decided.
  - **`src/MailServer`:**
    - `SenderRuleService`: the rules mirror Go's `spam.ValidListEntry`, with at most 200 a tenant. Create and delete are audited without the sender. `allowForMailbox` is used by a release. `forMailbox` feeds `Mailbox::toInternal`'s `sender_rules`.
    - `QuarantineService`: list, get, release and delete. A release or delete goes through `HeldMail`, implemented by `CurlHeldMail` at `MAILSERVER_URL` with the service token. A refusal is `503` when mk-mail cannot be reached, and `409` for `not_held`, `gone`, `over_quota`, `mailbox_deleted` and `released`.
    - `MailTrace`: ingest writes a quarantine row for each `quarantined` event. `senders` gives the list its sender, Message-ID and score. `recordReleased` writes the `released` event.
    - `Failure::unavailable` (503) is new.
  - **API:**
    - `sender_rules.list`, `.create` and `.delete`, with `spam:read` and `spam:write`.
    - `quarantine.list`, `.get`, `.release` (body `{allow_sender}`) and `.delete`. New scopes: `quarantine:read`, `quarantine:write` and `quarantine:delete`, for owners only.
    - Every operation is an MCP tool. `released` is in the public trace's event list.
    - The internal `Mailbox` answer requires `sender_rules`.
  - **Go:**
    - `spam` (`lists.go`): `Lists`, `Verdict`, `CheckLists`, `DecideListed` and `HasGTUBE`.
    - `smtpd`: `SenderLists`, `listsFor` and `messageSenders` (the envelope sender plus From's addresses). `DecideListed` treats a block as a reject and an allow as an accept unless GTUBE fired. `SpamOutcome.Listed` makes the trace mixed. A block of every recipient gets its own `550` and the counter `sender_blocked`.
    - `controlplane`: `decodeLists`. `delivery.Recipients` passes the lists on.
    - `store` (`release.go`): `Release` and `DeleteHeld`, each repeatable.
    - New package `quarantine`: the internal HTTP API on 8025, mounted through `health.Info.Internal` only with the control plane.
  - **UI:** `QuarantinePages` and `templates/quarantine/index.twig`, under the *Quarantine* tab after *Mail traces*. The trace timeline names `released`.
  - **Tests:**
    - PHP: `Contract\SenderRuleQuarantineApiTest`, `Ui\QuarantinePagesTest`, and the isolation and contract tests with the new operations.
    - Go: `spam` `lists_test.go` (`FuzzListVerdict`), `smtpd` `lists_test.go`, `controlplane` `TestTheSenderRulesDecode` with the lists in `FuzzDecodeMailbox`, `store` `release_test.go`, and `quarantine` (`FuzzDecode`).
    - Live: `MailserverE2e\SenderRulesLiveTest` (section 8, test 23).
  - **Not yet:**
    - `MAILSERVER_URL` in a compose file. It belongs to the go-live (#369), and compose changes wait for the owner.
    - ~~Expiry after `quarantine_days`~~ (built in M6.3, #453), and the quarantine's cap.
    - ~~The lists' screen (#448).~~ Built in M5 slice 5.
    - ~~Removing an erased mailbox's held files.~~ Built in #1546 and #1569 to #1574.

- **M2.8 (work item #434, PR #83, merged into `develop` as `accb03f`; decision D12, the owner's answer A to question 550): API keys on `mk-mail`'s submission, and Haraka removed.**
  - **The control plane:** `POST /internal/v1/auth` takes an API key as the password for `smtp` (any username) and answers a `KeyLogin` (`api_key_id`, `tenant_id`, `domains`, null for all of the tenant's); a live key without `smtp:send` is 403 `missing_scope`; anything else goes on to the mailbox check. `POST /internal/v1/outbound` takes `Mailkern-Api-Key` instead of `Mailkern-Account`: the key must still be live (`ApiKeyAuthenticator::submitter`, the same checks as `authenticate`), then `MessageService::sendSmtp`, idempotent on the trace id.
  - **Go:** `controlplane.Client.SubmissionAuth` (a key's login is never cached, right or refused, and has no stale fallback), `DecodeKeyLogin` (fuzzed); `smtpd.Account` holds a key (`APIKey`, `AnyDomain`, `Domains`), MAIL FROM checks the key's domains (553), the spool's `auth` is the sender a key used; `OutboundRequest.APIKey`, sent as `Mailkern-Api-Key`; `535 … needs the scope smtp:send` for a key without the scope.
  - **Removed:** `smtp/` (Haraka, its plugins, image and lockfile), the `smtp` service of both compose files, the `e2e` and `smtp-e2e` services, the `e2e` suite and `tests/E2e`. `smtp.auth` and `smtp.submit` stay in the public API. No Node.js runtime is left (Tailwind's build stage stays).
  - **Tests:** `MailserverE2e\SmtpIntakeTest` (section 8, tests 20 to 22: Haraka's three tests against `mk-mail` on 587 with STARTTLS), `Contract\InternalApiTest::testAnApiKeyLogsInOnSubmissionOnly` and `::testOutboundForAnApiKey`; Go `smtpd` `apikey_test.go`, `controlplane` `TestSubmissionAuthWithAnApiKey`, `TestDecodeKeyLogin`, `FuzzDecodeKeyLogin`, `TestOutboundForAnApiKey`.
  - **Not yet:** `mk-mail` in `docker-compose.yml` (the go-live, #369), so production has no SMTP server until then; an outbound refusal 409 (the tenant may not send now) is `550`, where Haraka answered `450`.

- **M1.11 part 2 (work item #528, PR #82, merged into `develop` as `2124ed9`): the tenant's spam policy (thresholds, outcomes off, mixed recipients).**
  - **Migration `0028_mail_spam_policies`:** one row per tenant that set a policy: `tag_score`, `quarantine_score`, `reject_score` in tenths (NULL is off), `version`. No row means 5, 10 and 15.
  - **`src/MailServer`:** `SpamPolicy` (the rules: 0.1 to 999.9 points, one decimal, rising where on; a field left out keeps its value) and `SpamPolicyService` (If-Match version, audit `spam_policy.updated` with before and after; since #708 a change of only the DMARC reports switch is `spam_policy.dmarc_reports_on` or `spam_policy.dmarc_reports_off` and of only the quarantine digest `spam_policy.digest_changed`, as a webhook's lone pause or resume is `webhook_endpoint.paused` or `webhook_endpoint.resumed`). `Mailbox::toInternal` carries `spam_policy` in tenths. `MailTrace` takes a copy's own `verdict` as its outcome, and a shared verdict with `mixed_policies` as none.
  - **API:** `spam_policy.get` and `spam_policy.update` (PATCH `/v1/tenants/{tenant}/spam-policy`), scopes `spam:read` (owner, member, viewer) and `spam:write` (owner), each an MCP tool. The internal `Mailbox` answer requires `spam_policy`.
  - **Go:** `controlplane` decodes and checks the policy (absent: the defaults; -1 refused, as it would read as off). `smtpd.SpamPolicies` (the Recipients may give each recipient's thresholds; `delivery.Recipients` passes the directory's on). `smtpd.Decide` applies the mixed-recipient rule. `SpamOutcome.Recipients`, spool `Envelope.Verdicts`/`VerdictOf`, and delivery puts each copy where its own verdict says, with `verdict` on its `stored` or `quarantined` event. The `spam_verdict` event drops the thresholds when the recipients' policies differ (`mixed_policies`). Counter `spam_reject_as_quarantine`.
  - **Tests:** `Contract\SpamPolicyApiTest` (with a fuzz of `SpamPolicy::parse`), `Contract\MailTraceApiTest::testWithMixedPoliciesEachTenantSeesItsOwnOutcome`, the isolation and contract tests (the new operations); Go `smtpd` `policy_test.go` (`TestDecide`, `FuzzDecide`, the server with policies), `controlplane` `TestTheSpamPolicyDecodes` and the policy in `FuzzDecodeMailbox` and `TestDirectory`, `spool` `TestReadEnvelopeWithVerdictsPerRecipient`, `delivery` `TestEachRecipientGetsItsOwnVerdict`; the live `MailserverE2e\SpamPolicyLiveTest` against a real mk-mail.
  - **Not yet:** ~~the screen (#448)~~ (built in M5 slice 5); allow and block lists and the quarantine list and release (#529); ~~tagging the subject on request (section 4)~~ (built, #1555, the spam policy's `subject_tag`).

- **M5, slice 4 (work item #447, PR #81, merged into `develop` as `c18bdac`): trace search and timeline screens.**
  - **`src/MailServer`:** `MailTrace::search` rows gain `sender`, `recipients` (at most `SUMMARY_RECIPIENTS`, 10, accepted ones only), `recipient_count`, `message_id` and `score`, read in one query from the tenant's own rows (`summaries`).
  - **API:** `MailTraceSummary` requires the five new fields; no new operation.
  - **UI:** `MailTracePages` (`/tenants/{tenant}/mail-traces` and `/{trace}`), `templates/mail_traces/index.twig` and `show.twig`, and the *Mail traces* tab after *Mailboxes*. The search form sends each filter to `mail_traces.search` and shows its 422 errors on the fields; the id box redirects to the trace. The trace page reads each event's data with type checks (`MailTracePages::view` and `describe`), so a field the server did not write shows as nothing. Outsiders get 404, members and viewers 403.
  - **Tests:** `Contract\MailTraceApiTest::testSearchRowsNameTheSenderTheTenantsOwnRecipientsAndTheScore`, `Ui\MailTracePagesTest` (search, filters, errors, the id box, the trace page, access, paging, a fuzz pass); the browser proof `tests/Browser/mail-traces-proof.mjs` with its seed `mail-traces-proof.seed.php` (58 checks, screenshots in `docs/screenshots/2026-12-07-mail-traces/`).
  - **Not yet:** releasing a quarantined message from its trace (with the quarantine API). (The platform operators' view of `mail_connection_events`, traffic that reached no tenant, came with #1551: `platform_mail_traces.search` and `.get`, operators only, and the *Platform mail trace* page.)

- **M5, slice 3 (work item #446, PR #80, merged into `develop` as `e49f0a2`): mailbox send limits, pause and per-mailbox settings screens.**
  - **`src/MailServer`:** `SendLimits::usage` (this UTC hour and day, the last 24 clock hours, read as `take` counts); `MailboxService::sendUsage`; `MailboxAppPasswordService::deleteAll` (audited once as `mailbox.app_passwords_revoked`, with the names; none is an answer too).
  - **API:** `mailboxes.send_usage` (GET `/v1/tenants/{tenant}/mailboxes/{mailbox}/send-usage`, mailboxes:read) and `mailbox_app_passwords.revoke_all` (DELETE on the app passwords collection, mailboxes:write), each an MCP tool.
  - **UI:** the mailbox's page (`MailboxPages::show`, `templates/mailboxes/show.twig`), linked from the address in the list: logins, app passwords, what it receives, the quota, three native meters and the last 24 hours. The switches (pause or resume the mailbox, with "also revoke its app passwords"; pause or resume sending; revoke all app passwords) are in the page's menu and the row menu, through `modals/mailbox_action.twig`, carrying the version they saw and going back to where they were opened (`?from=list`; a `_back` anywhere else is ignored).
  - **Tests:** `Contract\MailResourcesApiTest::testSendUsageOverHttpAndMcp` and `testRevokeAllAppPasswordsOverHttpAndMcp`, `Ui\MailPagesTest::testTheMailboxPageAndItsSwitches`, the isolation tests (the two new operations); the browser proof `tests/Browser/mailbox-page-proof.mjs` (42 checks, screenshots in `docs/screenshots/2026-12-07-mailbox-page/`).
  - **Not yet:** cutting a logged-in session at once (built since: the change feed, #1548 S5, ends it within one poll); the tenant's default quota and total cap (section 2, with the usage report).

- **M5, slice 2 (work item #445, PR #79, merged into `develop` as `25596b1`): mailbox screens: quotas, aliases, protocols and app passwords.**
  - **Migration `0027_mail_aliases_app_passwords`:** `mail_aliases` (an address unique across tenants, its mailbox and its mail domain; it goes with either when erased) and `mailbox_app_passwords` (name, a four-character selector in clear and unique per mailbox, the Argon2id hash, `last_used_at`).
  - **`src/MailServer`:** `MailRules` takes `aliases` (a list, at most 20, valid addresses, repeats once); `MailboxService` checks each alias (a live mail domain of the tenant, not its own address, no mailbox, no other mailbox's alias; 409 `address_taken`), replaces the set, moves the version and audits what was added and removed, refuses a mailbox or a restore at an alias's address, and names aliases and app passwords in the erase plan (the mail domain's plan names its aliases). `MailboxRecord` shows `aliases`. `MailDirectory::recipient` answers for a mailbox or an alias (the alias's address, the mailbox's store: mk-mail checks the address); logins never take an alias. `MailDirectory::authenticate` tries the app password whose selector the password's first group names, then the mailbox's own hash; `last_used_at` at most once an hour. `MailboxAppPasswordService`: list, create (made with `InitialPassword`, shown once, at most 10, not for a deleted mailbox), delete; audited as `mailbox.app_password_created` and `_revoked`.
  - **API:** `aliases` on `Mailbox`, `MailboxCreate` and `MailboxUpdate`; `mailbox_app_passwords.list`, `.create` and `.delete` under `/v1/tenants/{tenant}/mailboxes/{mailbox}/app-passwords` (mailboxes:read and mailboxes:write), each an MCP tool.
  - **UI:** the *Aliases* field and column; *App passwords* in the mailbox row menu opens the mailbox's page (`MailboxPages`): the list, *Create app password* with the password shown once, *Revoke* through a modal.
  - **Tests:** `Unit\MailAliasRulesTest` (with a fuzz pass), `Contract\InternalApiTest` (an alias's delivery, app password logins), `Contract\MailResourcesApiTest` (aliases, app passwords over HTTP and MCP), `Ui\MailPagesTest::testAliasesAndAppPasswords`, the isolation tests (another tenant's mailbox has an alias and an app password); the browser proof `tests/Browser/mailboxes-proof.mjs` (36 checks, screenshots in `docs/screenshots/2026-12-07-mailboxes/`).
  - **Not yet:** sending as an alias (mk-mail's SMTP and JMAP sender checks and `/internal/v1/outbound` take the mailbox's own address only). Built in M5.2b (#537).

- **M5, slice 1 (work item #444, PR #78, merged into `develop` as `8cdb0bd`): mail domain screens: records, checks, inbound on or off.**
  - **Migration `0026_mail_domain_checks`:** `mail_domains.dns_status` (`unchecked`, `complete`, `incomplete`) and `checked_at`, written by every check; a check does not change the version.
  - **`src/MailServer`:** `MailDomainService::dnsStatus` (every record found, a retiring DKIM key apart) and `refresh` (the scheduled check as the system, auditing only a change of status as `mail_domain.dns_status_changed`); `MailDomainRepository::dueForCheck` (live domains of live tenants: never checked, 10 minutes while incomplete, hourly once complete, longest unchecked first).
  - **`src/Jobs/Tasks/MailDomainRefreshTask`:** `mail_domains.refresh`, every 10 minutes, 25 domains a run.
  - **API:** `dns_status` and `checked_at` on `MailDomain` (openapi/mailkern.yaml); no new operation, so the MCP tools are the same.
  - **UI:** the list's *DNS records* column; on the domain's page an *Inbound mail* and a *DNS records* card; *Turn inbound mail off/on* on the page and in the row menu through a modal that carries the state and version it saw (`mail_domains.update`).
  - **Tests:** `Unit\MailDomainDnsStatusTest`, `Integration\MailDomainRefreshTest`, `Ui\MailPagesTest::testInboundMailTurnsOffAndOnAndTheDnsStatusShows`; the browser proof `tests/Browser/mail-domains-proof.mjs` (46 checks, screenshots in `docs/screenshots/2026-12-07-mail-domains/`).
  - **Not yet:** MTA-STS and TLS-RPT (M5.6), the SRV records (M5.7).
  - **Next:** #445, M5.2.
- **M4, slice 7 (work item #443, PR #77, merged into `develop` as `d17f664`): the e2e suite against a real mk-mail; tests 13, 14 and 15 green.**
  - **`compose.local.yml`** (approved by the owner): `mailserver-e2e`, the tests container with mk-mail's store read-only, and `mk-mail-e2e`, the hardened mk-mail image on an internal network with no route out, dev-cert's certificate and a tmpfs store volume of the run. Nothing is published.
  - **`bin/test`:** `--testsuite mailserver-e2e` goes to `mailserver-e2e` with `--use-aliases` (`TestProject::service`).
  - **`tests/MailserverE2e`:** `MailserverLiveCase` (the internal API on 8081 in the suite's container, mailboxes through `DemoSetup`, delivery on port 25, the store read-only), test 13 (IMAP's bytes are the stored bytes), test 15 (IMAP, POP3 and the JMAP download give the same bytes and headers) and test 14 (two tenants: credentials, UIDs, JMAP ids, blobs, traces and files). `tests/Support` has the IMAP, POP3 and JMAP clients.
  - **`mailserver/cmd/mk-mail`:** `TestIMAPPOP3AndJMAPReadTheSameBytes` and `TestJMAPKeepsTenantsApart` on the daemon.
  - **Not yet:** the other e2e tests wait for their milestones; the DNS test zone comes with tests 6 and 7.
  - **Next:** M4 is complete with this slice; the next item in backlog order.
- **M4, slice 6 (work item #442, PR #76, merged into `develop` as `5c31a81`): JMAP upload, download, `Blob/copy` and the event source for push.**
  - **`mailserver/internal/store`:** `uploads.go` (`PutUpload`, `OpenUpload`: an uploads area per mailbox outside the mailbox and its backups, kept 2 hours, at most 100 uploads and 200 MiB a mailbox) and `Store.OnChange`, told of every change of a mailbox's state.
  - **`mailserver/internal/jmapd`:** `blob.go` (upload with `maxSizeUpload` and `maxConcurrentUpload`; download of uploads, messages and decoded parts as attachments with `nosniff` and a sandbox policy, ranges; uploads usable by `Email/set` and `Email/import`; `Blob/copy`) and `eventsource.go` (state events per account on every change, `closeafter`, `ping`, 8 streams per account and 10,000 in all). `FuzzBlobNames`.
  - **`mailserver/cmd/mk-mail`:** `TestTheDaemonPushesAndServesBlobs` uploads, imports, hears the push and downloads on the real daemon.
  - **Not yet:** no real JMAP client has tried them; WebSocket push (RFC 8887) stays out until a client needs it, as section 0 says.
  - **Next:** #443, M4.7.
- **M4, slice 5 (work item #441, PR #75, merged into `develop` as `1caeaf1`): JMAP threads, `Email/changes` and `Thread/changes`.**
  - **`mailserver/internal/store`:** `threads.go` gives each message its thread when it comes in (a shared Message-ID, either way round, and the same base subject) and keeps it in the `append` record with short hashes of the ids and the subject. The thread index is built in memory from the folder indexes. `objchanges.go` logs each change of a message or thread under its own counter of the mailbox-wide state: `EmailChanges` and `ThreadChanges`. `Summaries` counts threads. `FuzzThreadInfo`.
  - **`mailserver/internal/jmapd`:** `thread.go` (`Thread/get`, `Email/changes`, `Thread/changes`); the real `threadId` everywhere, `totalThreads` and `unreadThreads`, the thread keyword conditions and sorts, and `collapseThreads` in `Email/query`. `FuzzEmailCalls` covers the new methods.
  - **Not yet:** `Email/queryChanges` stays `cannotCalculateChanges`; the change log lives in memory, so after a restart clients fetch again; messages stored before this slice stay their own threads.
  - **Next:** #442, M4.6.
- **M4, slice 4 (work item #440, PR #74, merged into `develop` as `c38547d`): JMAP `Email/set`, `Email/import`, `Email/copy`, Identity and EmailSubmission into the outbound path.**
  - **`mailserver/internal/jmapd`:**
    - `emailbuild.go` makes a message from an Email object (every header form, the body lists or `bodyStructure`, 7bit, quoted-printable or base64 as fits, the line limits).
    - `emailset.go` has `Email/set` (create, update of keywords and `mailboxIds`, destroy), `Email/import` and `Email/copy` (always `fromAccountNotFound`: a session has one account).
    - `submission.go` has the submission capability, the one Identity, and `EmailSubmission/get`, `/changes`, `/query`, `/queryChanges` and `/set`, with the implicit `Email/set` of `onSuccessUpdateEmail` and `onSuccessDestroyEmail`. Submissions are kept in memory.
    - `FuzzEmailBuild` and `FuzzEmailWrites`.
  - **`mailserver/internal/smtpd`:** `Server.Submit`, the path after DATA for a message that did not come over SMTP; `FuzzSubmit`.
  - **`mailserver/internal/store`:** `Handle.Move` keeps a message's file, so its Email id stays. `Expunge` and `DeleteFolder` remove a file only when no folder names it.
  - **`mailserver/cmd/mk-mail`:** JMAP sends through an SMTP submission server that never listens: SMTP's recipients and spool, and the outbound path when the control plane is there. `TestTheDaemonSendsJMAPSubmissions` shows a message sent over JMAP reaching another mailbox through the real spool.
  - **Not yet:** uploads, so blobs are only the mailbox's own messages and parts (M4.6), delayed sending, more than one Identity (one per alias since M5.2b), and `Email/changes` (M4.5).
  - **Next:** #441, M4.5.
- **M4, slice 3 (work item #439, PR #73, merged into `develop` as `01fa447`): JMAP `Email/get`, `Email/query`, its filters and sorts.**
  - **`mailserver/internal/jmapd`:** `email.go` (ids, keywords, `Email/get`), `emailheaders.go` (the raw fields and every parsed header form, through `mimeparse`), `emailparts.go` (the body structure, the text, HTML and attachment lists of RFC 8621 section 4.1.4, body values within server limits, the preview) and `emailquery.go` (every filter condition, the sorts, paging with the 1000 clamp, a bounded cache of header summaries; `Email/queryChanges` is `cannotCalculateChanges`). `emailQuerySortOptions` lists the sorts.
  - **Fuzz:** `FuzzEmailCalls`, `FuzzEmailMessage` and `FuzzHeaderForms`.
  - **Not yet:** threads (each message is its own until M4.5), a text index (text and body conditions read the messages), `Email/set`, `/copy`, `/import` (M4.4), `/changes` (M4.5) and downloads of the blob ids (M4.6).
  - **Next:** #440, M4.4.
- **M1, slice 22 (work item #424, PR #72, merged into `develop` as `f876835`): backups, a tried restore and the operations runbook (decision D6, answered: `mk-admin backup` tars that the host's six-hourly backup picks up).**
  - **`mailserver/internal/store`:** `backup.go`. `OpenForBackup` (it never touches `tmp/`), `Tenants`, `BackupTenant` (a tar per tenant, consistent while `mk-mail` runs: a snapshot between the reads of a folder's snapshot and log is seen and the folder read again), `RestoreTenant` (strict reading, staging under `tmp/`, a check of every mailbox and folder, one rename into place), `BackupDirAllowed`; `FuzzRestore`.
  - **`mailserver/cmd/mk-admin`:** `backup`, `restore` and `verify-backup`.
  - **The tried restore:** `TestBackupDrillWhileTheDaemonDelivers`, the real daemon taking mail over SMTP during the backups. The drill on the production volume belongs to the first deploy.
  - **`docs/OPERATIONS.md`:** the runbook. The owner's steps are a cron line and the choice of what the host backup mirrors.
  - **Next:** the next item of the backlog.
- **M4, slice 2 (work item #438, PR #71, merged into `develop` as `c62b135`): the JMAP Mailbox methods.**
  - **`mailserver/internal/store`:** the mailbox-wide state (`changes.go`), a change log in memory with a random epoch per process; `FolderChanges`, `Summaries`, `DeleteEmptyFolder`, `ErrTooManyFolders`.
  - **`mailserver/internal/jmapd`:** the mail capability in the session; `Mailbox/get`, `/changes`, `/query`, `/queryChanges` (always `cannotCalculateChanges`) and `/set`; creation ids across calls (`FuzzMailboxCalls`).
  - **Not in it:** setting roles or `sortOrder`, threads (each message is its own until M4.3), a state that survives a restart.
  - **Next:** the next M4 item of the backlog (Thread and Email).
- **M4, slice 1 (work item #437, PR #70, merged into `develop` as `3cf8c86`): the JMAP session resource and authentication.**
  - **`mailserver/internal/jmapd`:** the session at `/.well-known/jmap` and `/jmap/session`; HTTP Basic over TLS only (the proxy's `X-Forwarded-Proto`), failed logins per source and per account, a short cache of right logins; the API endpoint with the Request checks and limits, calls in order, result references and method errors; `Core/echo` (`FuzzParseRequest`, `FuzzEvalPointer`, `FuzzCheckDepth`).
  - **`cmd/mk-mail`:** `MK_MAIL_JMAP_ADDR` (its own listener, off by default) and `MK_MAIL_JMAP_URL`; logins from the mailbox file or the control plane with protocol `jmap`.
  - **A difference from the design, for the owner:** JMAP has a listener of its own rather than the internal HTTP port, so the public route never reaches `/healthz`.
  - **Not in it:** the mail capability and methods (M4.2 onwards), upload, download, the event source.
  - **Next:** #438, the JMAP Mailbox methods.
- **M3, slice 2 of 2 (work item #436, PR #69, merged into `develop` as `3702834`): POP3 over 995 and STLS, limits, read-back against IMAP.**
  - **`mailserver/internal/pop3d`:** implicit TLS and `STLS` (RFC 2595; `USER` refused before it, pipelining after it ends the session), `TOP`, `\Seen` on `RETR`, IMAP's limits per source, per account and on the command rate, shared by 110 and 995 (`FuzzCopyTop`).
  - **`store`:** `Handle.AddFlags`, so `RETR` adds `\Seen` without undoing a concurrent IMAP flag change.
  - **`cmd/mk-mail`:** `MK_MAIL_POP3_ADDR` and `MK_MAIL_POP3S_ADDR`, off by default; logins from the mailbox file or the control plane with protocol `pop3`; the read-back test (SMTP in, the same bytes over IMAP and POP3).
  - **Not in it:** the PHP end-to-end read-back (with JMAP, M4); a real POP3 client.
  - **Next:** the next ready item in backlog order.
- **M3, slice 1 of 2 (work item #435, PR #68, merged into `develop` as `30605b9`): POP3 core.**
  - **`mailserver/internal/pop3d`:** the RFC 1939 session over the INBOX: `USER`/`PASS` only over TLS, `STAT`, `LIST`, `UIDL` (blob ids), `RETR` (byte-stuffed), `DELE`, `RSET`, `NOOP`, `QUIT` (expunges what `DELE` marked), `CAPA`; one POP3 session per mailbox; line, error, login and timeout limits (`FuzzParseCommand`, `FuzzDotWriter`).
  - **Not in it:** the listeners on 995 and 110 with `STLS`, `TOP`, limits per source and account, the wiring into `mk-mail`, the read-back against IMAP (M3.2, #436).
  - **Next:** #436, POP3 part 2.
- **M1, slice 21, part 2 of 2 (work item #423, PR #67, merged into `develop` as `5472ae7`): the ACME client's storage and renewal, wired into `mk-mail`.**
  - **`mailserver/internal/acme` (`store.go`, `manager.go`):** the store (account key made once, the certificate's key and chain in one file, atomic writes, 0700/0600 checked, links and oversize files refused; `FuzzParseBundle`); the manager (`GetCertificate`, renewal 30 days before expiry with a new key, stored before served, backoff 15 minutes doubling to 12 hours, the alarm 14 days before expiry).
  - **`smtpd`:** `Config.TLSReady`; port 25 offers `STARTTLS` only once there is a certificate.
  - **`cmd/mk-mail`:** `MK_MAIL_ACME_DIRECTORY_URL` (off by default), `MK_MAIL_ACME_NAMES`, `MK_MAIL_ACME_AGREE_TERMS=yes`, `MK_MAIL_ACME_CONTACT`, `MK_MAIL_ACME_DIR`; the certificate on SMTP, submission and IMAPS; the challenge path and `certificates` in `/healthz`.
  - **Not in it:** the proxy route and the store's volume (compose and Coolify, the owner's approval); turning it on (the CA's terms and the public internet, the owner's decision); no call to a real CA.
  - **Next:** the next ready item in backlog order.
- **M1, slice 20, part 1 of 2 (work item #422, PR #66, merged into `develop` as `ab399e2`): the ACME client for the mail ports (decision D2).**
  - **`mailserver/internal/acme`:** RFC 8555 over the standard library: our own ES256 JWS, nonces, account, order, HTTP-01 through a `Responder`, finalize with a CSR, the chain checked; limits on everything the CA sends (`FuzzDecodeOrder`, `FuzzDecodeAuthorization`, `FuzzParseChain`).
  - **`health`:** `Info.Challenges` mounts the responder at `/.well-known/acme-challenge/` on the internal port.
  - **Not in it:** storage, renewal, the hot reload into the listeners, settings and wiring into `mk-mail` (M1.21); no call to a real CA yet.
  - **Next:** M1.21, part 2 of the certificates.
- **M1, slice 13 (work item #415, PR #65, merged into `develop` as `b01bf9b`): the mail trace in PHP (2 of 2): ingestion, the API and the MCP tools.**
  - **`mailserver/internal/traceship`, `controlplane.TraceEvents`, `cmd/mk-mail`:** with the control plane, the journal's closed segments are posted in batches and removed once in; backoff while it is away; `trace.shipping` in `/healthz` (`FuzzDecodeTraceResult`).
  - **`POST /internal/v1/trace-events`, `MailServer\MailTrace`, migration 0025:** each event kept once; addresses as keyed hash and encrypted; a message copied to each tenant it reached with its connection's events (`mail_trace_events`, append-only); what reached no tenant in `mail_connection_events` (a system table) for 30 days.
  - **`mail_traces.search` and `mail_traces.get`, MCP `mail_traces_search` and `mail_traces_get`:** scope `mail_traces:read`, owners only; retention `trace_days` (30 by default, never less), purged only through `AppendOnlyPurge`.
  - **Not in it:** the screen (M5); an operators' view of the platform's trace (came with #1551); DNSBL, reverse DNS and the quarantine API and IMAP events (still not recorded).
  - **Next:** the next ready item in backlog order; #528 and #529 (M1.11 parts 2 and 3) wait for the owner's order.
- **M1, slice 12 (work item #414, PR #64, merged into `develop` as `829a3a0`): the mail trace in Go (1 of 2).**
  - **`mailserver/internal/trace`:** the events, their numbering, the journal in `spool/trace/` (200 ms batches, segments, the cap, the queue) and the reader for the shipper (`FuzzReadSegment`).
  - **`smtpd`, `delivery`, `health`, `cmd/mk-mail`:** `SetTrace`; the events of section 3 from SMTP, submission and the delivery; `MK_MAIL_TRACE_DIR`; `trace` in `/healthz`.
  - **Not in it:** the shipper, ingestion, the API and MCP (#415); DNSBL, reverse DNS and the events of the quarantine API and IMAP.
  - **Next:** #415, the trace in PHP. #413's parts 2 and 3 are proposed as #528 and #529.
- **M1, slice 11, part 1 of 3 (work item #413, PR #63, merged into `develop` as `96fd995`): the spam verdict with the default thresholds.**
  - **`mailserver/internal/spam`:** GTUBE and the M1 rules, the score in tenths, `Thresholds` with `Decide` (`FuzzEvaluate`).
  - **`smtpd`, `spool`, `store`, `delivery`, `cmd/mk-mail`:** `SetSpam`; the strict parse of the spooled message (`554 5.6.0`), the score, reject with `550 5.7.1`; the verdict in the envelope; tag into Junk, quarantine into the tenant's quarantine; `X-Mailkern-Spam`.
  - **Not in it:** the tenant's policy (part 2), allow and block lists and the quarantine API (part 3), the trace event (#414, #415).
  - **Next:** #413 part 2, the tenant's spam policy in the control plane.
- **M1, slice 10 (work item #412, PR #62, merged into `develop` as `5179cfd`): DMARC evaluation and policy (3 of 3 receiving checks).**
  - **`mailserver/internal/dmarc`:** RFC 9989 record parsing, the DNS tree walk for the policy and the Organizational Domain (decision D5, answered 2026-12-06: no Public Suffix List), alignment, `p`/`sp`/`np` and `t=y`; budgets of 8 names a walk, 40 a message, 10 s (`FuzzParseRecord`, `FuzzCheck`).
  - **`smtpd`, `spool`, `delivery`, `cmd/mk-mail`:** `SetDMARC`; the From field read from the header section kept as the message arrives (`mimeparse.ParseHeaders`); a reject-policy fail refused with `550 5.7.1`, a From field that cannot be checked with `554 5.6.0`; the outcome in the envelope and as `dmarc=` in our `Authentication-Results`.
  - **Not in it:** the tenant's own policy and quarantine into Junk (M1.11, #413); aggregate reports (M5); the trace event (#414, #415).
  - **Next:** M1.11 (#413), spam rules, GTUBE, the verdict and the tenant policy.
- **M1, slice 9 (work item #411, PR #61, merged into `develop` as `ec94141`): DKIM verify on receipt (2 of 3 receiving checks).**
  - **`mailserver/internal/smtpd`:** `SetDKIM` and `DKIMWithDNS`; on port 25 the message is passed to `dkim.Verify` as it arrives, the keys looked up through `dnsq` at most 15 s after DATA, the results put into the envelope before the commit.
  - **`spool`, `delivery`, `cmd/mk-mail`:** the `dkim` block of the envelope; `dkim=` results in our `Authentication-Results`, one per signature, or `dkim=none`.
  - **Not in it:** any refusal on DKIM (DMARC and the verdict); `header.b`; the trace event (#414, #415).
  - **Next:** M1.10 (#412), DMARC.
- **M1, slice 8 (work item #410, PR #60, merged into `develop` as `e9bea32`): the SPF check with the DNS code (1 of 3 receiving checks).**
  - **`mailserver/internal/dnsq`:** the DNS questions the checks ask (TXT, A/AAAA, MX, PTR) through the Go resolver, 5 s each, void answers told apart from failures, answers capped; `Zone`, a fake for tests.
  - **`mailserver/internal/spf`:** RFC 7208 `check_host` with its limits (`FuzzCheck`).
  - **`smtpd`, `spool`, `delivery`, `cmd/mk-mail`:** checked at MAIL FROM on port 25, carried in the spool envelope, written as `Authentication-Results` and `Received-SPF`; our own forged results removed.
  - **Not in it:** any refusal on SPF (the verdict slice's tenant policy); `exp=`; `%{p}` beyond `unknown`; the trace event (#414, #415); a resolver of our own (decision D4).
  - **Next:** M1.9 (#411), DKIM verify on receipt.
- **M2, slice 7 (work item #433, PR #59, merged into `develop` as `8fc9a0e`): the SPF, DKIM and DMARC records on the mail domain page.**
  - **The control plane:** migration 0024 (`mail_domain_records`); `MailDomainRecords` (MX only with `MAILSERVER_MX_HOST`, SPF merged with the tenant's own record, DMARC with any policy counting), checked with the DKIM records by `mail_domains.check` and audited; `records[]` on the mail domain in the API and MCP; a card on the domain page.
  - **Not in it:** following nested SPF includes for the lookup count; an MX record without the setting; MTA-STS, TLS-RPT and the SRV records (M5).
  - **Next:** M2.8 (#434), Haraka's removal in one compose pull request (decision D12). It also waits on decision #398 and on the owner's approval of the compose change.
- **M2, slice 6 (work item #432, PR #58, merged into `develop` as `20f80b1`): per-mailbox send limits and the pause for sending.**
  - **The control plane:** migration 0023 (`mailboxes.send_limit_hour`, `send_limit_day`, `sending_paused_at`, `sending_paused_reason`; `mailbox_send_hours`); `SendLimits`, called by `internalOutbound` in the transaction of the send: `429 send_limit` over the hourly or daily limit, `403 sending_paused` while paused, and the pause after three clock hours at the hourly limit or more than 200 new recipients in an hour (audited). `send_limits` and `sending_paused` on the mailbox resource (API, MCP, screen).
  - **`mailserver/internal/controlplane` and `relay`:** a 429 is a refusal, answered `452 4.5.3` with the reason.
  - **Not in it:** refusing per recipient at RCPT (the limits are known after DATA); limits on local delivery; the one-action revoke of sessions and app passwords (waits for app passwords and the change feed; since #1548 the feed ends the paused mailbox's open sessions within 5 s).
  - **Next:** M2.7 (#433), the SPF, DKIM and DMARC records on the domain page.
- **M2, slice 5 (work item #431, PR #57, merged into `develop` as `a3dfdd5`): delivery reports for mailbox senders.**
  - **The control plane:** `mailbox_reports` (migration 0022), filled by the outbox subscriber `MailboxReports` for a mailbox's messages: `failed` on a hard bounce, an SES rejection or a failed send, `delayed` on a delay 24 hours after sending, once per message and kind. `GET /internal/v1/reports` and `POST /internal/v1/reports/{id}/done` in `openapi/internal.yaml`.
  - **`mailserver/internal/controlplane`:** `Reports` and `ReportDone`, every field checked (`FuzzDecodeReports`); `send` takes a 204 without a body.
  - **`mailserver/internal/dsn`:** the RFC 3464 notification, with the original header section as `text/rfc822-headers` or `message/global-headers` (`FuzzBuild`).
  - **`mailserver/internal/reports`:** the 30 s poll that spools each report from `<>` to its mailbox and confirms it; `cmd/mk-mail` runs it with the control plane.
  - **Not in it:** exactly-once delivery of a report (a lost confirmation sends it again); reports for soft bounces and complaints (by design).
  - **Next:** M2.6 (#432), per-mailbox send limits and the pause.
- **M2, slice 3 (work item #429, PR #56, merged into `develop` as `ef64c53`, decision D7): the outbound path into the existing sending path.**
  - **`mailserver/internal/smtpd`:** with an `Outbound` set (`SetOutbound`), submission accepts recipients on other domains (at most 50 a message) and hands the message, as the header fixer left it, to `Outbound.Relay` before the local copy is committed; a refusal is the client's answer and nothing is delivered locally. `refused_outbound_too_large` over 10 MiB less 64 KiB.
  - **`mailserver/internal/relay`:** signs with the domain's published DKIM keys, adds `Received: by <host> (Mailkern) with ESMTPSA id <trace>`, posts to the control plane and maps its answers to SMTP replies (`550 5.7.1` with the reason, `552 5.3.4`, `451 4.3.0`; all outside recipients suppressed is `550`).
  - **`mailserver/internal/controlplane`:** `Outbound` over `POST /internal/v1/outbound`, its own 60 s budget, the body `message/rfc822`, the envelope in `Mailkern-*` headers; `DecodeOutbound` checks each recipient is answered once (`FuzzDecodeOutbound`).
  - **The control plane:** the operation `internalOutbound` in `openapi/internal.yaml`; `Actor::mailbox` (scope `smtp:send` in its own tenant only); `MessageService::sendFromMailbox`, the `smtp.submit` path with the trace id as idempotency key; the mailbox's and the mail domain's erase detach the mailbox from what it recorded.
  - **Not in it:** ~~the outbound spool (a control plane that does not answer gives `451`)~~ (built in #1553: a mailbox's submission waits in mk-mail's outbound spool, MAILSERVER.md section 1; an API key's still gets `451`); refusing partly suppressed messages in the session; a live check that SES keeps our signature intact (needs the owner); delivery reports to the sender (M2.5); per-mailbox send limits (M2.6).
  - **Next:** M2.5 (#431), delivery reports to mailbox senders.
- **M2, slice 2 (work item #428, PR #55, merged into `develop` as `14c9799`): DKIM signing and the key screens.**
  - **`mailserver/internal/dkim`:** DKIM signing and verifying from the standard library (RFC 6376, RFC 8463): relaxed and simple canonicalization with a streaming body hash and `l=`, `rsa-sha256` (2048 to 4096 bits to sign, 1024 at least to verify; `rsa-sha1` fails) and `ed25519-sha256`, From signed twice, key records with revocation, `t=s`, `h=` and `s=`, limits on header size, fields, signatures and tags. The RFC 8463 example message verifies with both of its signatures. Fuzz targets `FuzzVerify`, `FuzzBodyCanonicalization` (against a plain reference), `FuzzParseKeyRecord`.
  - **`mailserver/internal/controlplane`:** `DKIMKeys(domain)` over `GET /internal/v1/dkim-keys/{domain}`, cached 15 minutes in memory, stale answers up to 60 minutes, a miss 30 s; the keys checked before use (`FuzzDecodeDKIMKeys`).
  - **The control plane:** the table `mail_dkim_keys` (migration 0021), private keys encrypted and sealed to their domain and selector; a pair (RSA 2048 and Ed25519, selectors `mailkern-YYYYMMr` and `mailkern-YYYYMMe`) made with each mail domain; the records in `MailDomain.dkim`; `mail_domains.check` and `mail_domains.rotate_dkim` in the API and MCP; only keys whose record was found sign; a rotation keeps the old pair seven days. The domain page with the records and copy buttons, "Check now" and "Rotate keys".
  - **Not in it:** a send path that signs (that is M2.3, the outbound path: the signer is built and tested, nothing calls it yet); a scheduled check of the records (a check is on demand; retired keys stop showing and signing on time, their rows go at the next check or rotation); DKIM verification of received mail (M1.9 onwards).
  - **Next:** M2.3, the outbound path through the tenant's SES connection, which signs with these keys.
- **The demo (work item #483, PR #54, merged into `develop` as `bea1dea`): the local stack, the dev certificate, the setup command and the client guide.**
  - **`cmd/mk-admin`:** `dev-cert`, a self-signed P-256 leaf for localhost, 127.0.0.1 and ::1 from the standard library, kept while valid, with its fingerprint printed and its key never.
  - **`compose.local.yml`:** the one-shot services `dev-cert` and `demo-seed` (tenant MailKern, domain `MAILKERN_DEMO_DOMAIN`, demo1 and demo2, passwords to `var/demo/mailboxes.txt`), which `mk-mail-live` waits for; one `up` starts the whole demo on 127.0.0.1.
  - **`docs/DEMO.md`:** client settings, Thunderbird, Outlook and Apple Mail, the step list and the agent's scripted run of it.
  - **Not in it:** a run with a desktop client (the owner's), persistent mail storage.
  - **Next:** the demo path is complete; the backlog's order follows (M1.9 onwards, M2).
- **M2, slice 4 (work item #430, PR #53, merged into `develop` as `b326d4a`): local delivery for local recipients.**
  - **`mailserver/internal/delivery`:** a submitted message is delivered with `Authentication-Results: <host>; auth=pass smtp.auth=…; spf=pass (authenticated submission) smtp.mailfrom=…` (RFC 8601), as section 5 ("Relay") says.
  - **`mailserver/internal/smtpd`:** the submission listener removes `Authentication-Results` fields that name our host as authserv-id, so nobody can forge our verdict; `FuzzHeaderFixer` checks it.
  - **Not in it:** forged fields in a header section over 1 MiB (passed on unchanged, below ours) and in mail received on 25 (with the verdict stages, M1.9 onwards); trace events.
  - **Next:** the Demo item (#483).
- **M2, slice 1 (work item #427, PR #52, merged into `develop` as `5c86b9f`): submission on 587 and 465 with AUTH.**
  - **`mailserver/internal/smtpd`:**
    - The SMTP server in submission mode (`NewSubmission`, `submission.go`): 587 with STARTTLS and 465 with implicit TLS.
    - AUTH PLAIN and LOGIN only inside TLS and required before MAIL, with failed-login limits per session, per source and per account.
    - The envelope sender must be the account's address (`553 5.7.1`). Local recipients go through the inbound spool and delivery; others get `550 5.7.1` until M2.3.
    - Date and Message-ID are added when missing; `Received … with ESMTPSA`.
    - The new fuzz target `FuzzHeaderFixer`.
  - **`cmd/mk-mail`:** `MK_MAIL_SUBMISSION_ADDR` and `MK_MAIL_SUBMISSIONS_ADDR`, logins from the mailbox file or `/internal/v1/auth` (protocol `smtp`), the two listeners sharing their limits.
  - **`compose.local.yml`:** `mk-mail-live` publishes 1587 and 1465 on 127.0.0.1.
  - **Not in it:** aliases and `smtp:send` API keys as senders, DKIM signing (M2.2, built in slice 2), the outbound path (M2.3), trace events.
  - **Next:** the Demo item (#483). #430 (local delivery) is mostly covered by this slice; see `docs/PROGRESS.md`.
- **M1, slice 19 (work item #421, PR #51, merged into `develop` as `d6ab139`): IMAP part 4 of 4, limits, rate limits and the client-quirks regression set.**
  - **`mailserver/internal/imapd`:**
    - At most 20 sessions per mailbox, shared by 143 and 993 (`NO [LIMIT]`).
    - After 10 failed logins for one user name from anywhere, each attempt waits 5 s first. It never locks the name, and names are kept only as HMACs.
    - A command bucket of 500, refilled at 50 a second; faster sessions wait rather than being refused.
    - The IDLE keep-alive every 2 minutes.
    - `1:*` on an empty folder is OK, plain UTF-8 folder names are accepted, and a sequence set holds at most 1,000 items.
    - The regression set `quirks_test.go`, written from known client behaviour, not captures.
  - **`cmd/mk-mail`:** the two IMAP listeners share the login and per-mailbox limits (`ShareLimits`).
  - **Not in it:** a run with real clients (#483); per-source connection caps stay per listener.
  - **Next:** #427 (submission), #430 (local delivery), #483 (the demo).
- **M1, slice 18 (work item #420, PR #50, merged into `develop` as `d337d30`): IMAP part 3 of 4, APPEND, COPY, MOVE, EXPUNGE and IDLE.**
  - **`mailserver/internal/imapd`:**
    - APPEND streamed into the store, capped by `MaxAppendBytes` (25 MiB, offered as `APPENDLIMIT`), with APPENDUID, TRYCREATE, TOOBIG and OVERQUOTA.
    - COPY, MOVE and their UID forms, all or nothing, with COPYUID (UIDPLUS, RFC 6851).
    - EXPUNGE and UID EXPUNGE of `\Deleted` messages.
    - IDLE (RFC 2177), polling every 2 seconds; other sessions' flag changes are now reported at NOOP, CHECK and in IDLE.
    - `FuzzParseCommand` now covers APPEND's literal and date.
  - **Not in it:** limits, rate limits and the client-quirks regression set (#421); MULTIAPPEND, CONDSTORE and QRESYNC.
  - **Next:** #421, IMAP part 4 (built in slice 19).
- **M1, slice 17 (work item #419, PR #49, merged into `develop` as `fcde482`): IMAP part 2 of 4, FETCH, SEARCH, flags and STORE.**
  - **`mailserver/internal/imapd`:**
    - FETCH and UID FETCH with every RFC 3501 item, including ENVELOPE, BODYSTRUCTURE and `BODY[section]<partial>`, streamed from the file; `\Seen` set as the RFC says.
    - STORE and UID STORE for flags and keywords, with the keyword limits.
    - SEARCH and UID SEARCH with every RFC 3501 key, decoded headers and text, and `CHARSET UTF-8`.
    - The new fuzz target `FuzzFetchMessage`; `FuzzParseCommand` now covers the new parsers.
  - **`compose.local.yml`:** the service `mk-mail-live` for live runs. It publishes on 127.0.0.1 only and uses a self-signed certificate in `var/dev-tls/`.
  - **Not in it:** COPY, MOVE, EXPUNGE, APPEND and IDLE (#420).
  - **Next:** #420, IMAP part 3 (built in slice 18).
- **M1, slice 16 (work item #418, PR #48, merged into `develop` as `286c156`): IMAP part 1 of 4, the connection, the login, the folder list and SELECT.**
  - **`mailserver/internal/imapd`:** the IMAP4rev1 server over the store. It has STARTTLS (143) and implicit TLS (993), and LOGIN and AUTHENTICATE PLAIN only over TLS.
    - Commands: CAPABILITY, NOOP, CHECK, LOGOUT, ID, ENABLE, NAMESPACE, LIST, LSUB, STATUS, SELECT, EXAMINE, CREATE, DELETE, RENAME, SUBSCRIBE, UNSUBSCRIBE, CLOSE and UNSELECT, with LITERAL-, SASL-IR, CHILDREN and SPECIAL-USE.
    - Limits on commands, literals, connections, errors, login failures (per session and per address) and time.
    - A fuzz target for the command parser and one for modified UTF-7.
  - **`mk-mail`:** `MK_MAIL_IMAP_ADDR`, `MK_MAIL_IMAPS_ADDR`, `MK_MAIL_TLS_CERT_FILE` and `MK_MAIL_TLS_KEY_FILE`. Logins come from the mailbox file or the control plane, and IMAP serves the delivery's store.
  - **Not in it:** the message commands, which answer `NO [CANNOT]` until #419 to #421. No port is published.
  - **Next:** #419, IMAP part 2 (built in slice 17).
- **M1, slice 15 (work item #417, PR #47, merged into `develop` as `6b7b3f9`): mail domains and mailboxes as resources (API, MCP, minimal UI), part 2 of 2, and the demo setup.**
  - **API and MCP** (`openapi/mailkern.yaml`):
    - `mail_domains.*` under `/v1/tenants/{tenant}/mail-domains` and `mailboxes.*` under `/v1/tenants/{tenant}/mailboxes`, each with the full set of operations of section 4;
    - 14 MCP tools;
    - the scopes `mail_domains:read|write|delete` and `mailboxes:read|write|delete` (owners all, members and viewers read).
  - **`src/MailServer/`:**
    - `MailRules` (validation, limits of section 1, a refused password is never repeated);
    - `MailDomainRepository`, `MailboxRepository` (reads never select the hash or the store id), `MailDomainService` and `MailboxService` (audit, If-Match, the delete rules);
    - `DemoSetup`.
  - **Delete rules:**
    - soft delete stops mail and logins and keeps everything;
    - restore is refused while another tenant holds the domain or address;
    - erasing a domain is blocked by live mailboxes and takes the deleted ones;
    - erasing a mailbox leaves its stored messages until the mail server's erasure call, and the preview says so;
    - the tenant's erase counts both.
  - **UI:** the "Mail domains" and "Mailboxes" tenant tabs (`Definitions::mailDomains()`, `mailboxes()`).
  - **`php bin/mailkern mail:demo-setup DOMAIN ["TENANT NAME"] [MAILBOX ...]`:** it makes the tenant, the domain and the mailboxes once. New passwords are printed once and stored as hashes.
  - **Tests:**
    - `Contract\MailResourcesApiTest`;
    - the tenant isolation sweeps extended to both resources;
    - `Ui\MailPagesTest`;
    - `Integration\DemoSetupTest`.
  - **Not in it:**
    - the change feed (mk-mail sees changes within its cache times; built in #1548: within one 5 s poll);
    - the mail server's erasure of an erased mailbox's messages (built later, #1546 and #1569 to #1574);
    - aliases and app passwords;
    - nginx on 8081 in production.
- **M1, slice 14 (work item #416, PR #46, merged as `f2322a0`): the internal API `/internal/v1`, part 1 of 2 (the PHP side and the Go client).**
  - **Data:** migration `0020_mail_domains_mailboxes.sql`.
    - `mail_domains` and `mailboxes`, each live domain and address unique across tenants.
    - `tenants.mail_store_id`, the tenant's directory in mk-mail's store; each mailbox has its own `store_id`.
    - Mailbox passwords are Argon2id hashes, with a quota and the protocols allowed.
  - **`src/MailServer/`:**
    - `MailDirectory`: the lookups, the login check (the same `401` and cost for an unknown address), and adding domains and mailboxes for #417 to build on.
    - `InternalApi`: `POST /internal/v1/auth`, `GET /internal/v1/recipients/{address}` and `GET /internal/v1/domains/{domain}`, described in `openapi/internal.yaml`.
    - It answers only on `MAILSERVER_INTERNAL_PORT` (8081) with `MAILSERVER_SERVICE_TOKEN`, and on every other port as if it did not exist.
  - **`mailserver/internal/controlplane`:**
    - the Go client with the caches of `docs/MAILSERVER.md` section 1;
    - the recipient check and quota source for `mk-mail` (`MK_MAIL_CONTROL_PLANE_URL`).
  - **Tests:**
    - `Contract\InternalApiTest`: the port, the token, every call and refusal, and the shared example answers against the contract;
    - `Isolation\MailDirectoryIsolationTest`;
    - the Go client against a fake control plane, and the daemon delivering from it;
    - the fuzz targets `FuzzDecodeMailbox` and `FuzzDecodeDomain`.
  - **Not in it:**
    - nginx serving 8081 in production (a Dockerfile and nginx change, the owner's approval);
    - the public resources, MCP tools and screens, and the demo setup (#417);
    - the change feed, usage, trace events, outbound and erasure calls;
    - aliases and app passwords.
- **M1, slice 7 (work item #409, PR #45, merged as `c6c76bc`): the mail store, part 3 of 3 (quotas, tenant isolation on disk, the crash test).**
  - **Quotas** (`mailserver/internal/store`, `quota.go`): bytes and messages per mailbox, zero for no limit; usage summed from the indexes when a mailbox opens and kept current by append, expunge and folder delete; `store.ErrOverQuota` for an append, with no file left.
  - **`mailserver/internal/directory`:** `quota` per mailbox and `default_quota` in the mailbox file, with ceilings of 1 TiB and 10,000,000 messages.
  - **`mailserver/internal/delivery`:** `Recipients` wraps the directory with the quota check, so a full mailbox gets `452 4.2.2` at RCPT (`smtpd.RecipientOverQuota`) and an unreadable store `451 4.3.0`; a copy over quota waits in the spool.
  - **Isolation:** no link along a mailbox's path, its index files real files; tests with links between two tenants.
  - **Tests:** quota accounting through restarts, expunge and folder delete; isolation; and `TestCrashDuringDelivery`, which kills the delivery process a hundred times inside its work and then counts every message exactly once.
  - **Not in it:** the tenant's total cap (with the control plane, #416), the bounce after three days (outbound slices).
- **M1, slice 6 (work item #408, PR #44, merged as `ab9845a`): the mail store, part 2 of 3 (the journaled index, UIDs, UIDVALIDITY and modseq).** Decision D1 answered: our own files (#487).
  - **`mailserver/internal/store`:**
    - `folders.json` with the six default folders and their roles; create, rename, delete, subscribe;
    - a journal per folder (`header`, `append`, `flags`, `expunge`, each framed with a length and CRC-32C), snapshots, a torn last record dropped and other damage stopping the folder alone;
    - UIDVALIDITY never repeated, UIDNEXT only growing, modseq per folder, expunged UIDs as ranges;
    - `Handle`, one per mailbox: `Append`, `AddBlob`, `SetFlags`, `Expunge`, `Messages`, `Status` for the IMAP slices.
  - **`mailserver/internal/delivery`:** each copy recorded in INBOX with the spool reference; a file without its record gets one.
  - **Tests:** restarts, torn and damaged logs, snapshots with a crash before the log is cut, failed writes, folder operations and names, and the fuzz targets `FuzzReplay`, `FuzzApplyRecords` and `FuzzFolderList`.
  - **Not in it:** quotas and the cross-process crash test (M1.7), copy between folders, the search maps, `mk-admin check`.
- **M1, slice 5 (work item #407, PR #43, merged as `8ffeadf`): the mail store, part 1 of 3 (message files and atomic delivery).**
  - **`mailserver/internal/store`:**
    - one file per message under `tenants/<id>/mailboxes/<id>/blobs/`, every path from `store.Path`, which takes ids only;
    - delivery to `tmp/`, fsync, directories made and fsynced, rename, fsync, so a copy is whole or absent;
    - the copy's blob id is derived from the spool id and the mailbox, so a delivery repeated after a crash is skipped.
  - **`mailserver/internal/delivery`:** the worker from the spool into mailboxes, with `Return-Path` and `Received` (trace id), the size and SHA-256 checked, the spool entry removed after every copy, and growing pauses for what cannot be delivered now.
  - **`mailserver/internal/directory`:** the mailbox file (addresses, store ids, password hashes), the SMTP recipient check with `550 5.1.1` for unknown addresses, and the login check for the IMAP slices; until the control-plane lookup (#417).
  - **`mailserver/internal/passhash`:** PBKDF2-HMAC-SHA-256 from the standard library behind a small interface, until the owner decides on Argon2id (a module).
  - **`mk-admin`:** `hash-password`, `new-id`, `check-mailboxes`.
  - **Tests:** a failure at every step of a delivery, retries and a restart without duplicates, a damaged spool file, the daemon from SMTP to the mailbox, and the fuzz targets `FuzzParse` (mailbox file) and `FuzzVerify` (hashes).
  - **Not in it:** the folder index (M1.6, decision D1), quotas and the cross-process crash test (M1.7).
- **M1, slice 4 (work item #406, PR #42, merged as `74259a0`): the MIME parser, part 2 of 2 (encodings, nested parts, fuzzing).**
  - **`mailserver/internal/mimeparse`:**
    - base64 and quoted-printable decoded streaming, our own, with the standard library's encoders as test oracles; defects for broken encodings, 8-bit bytes in 7bit parts and bytes invalid in a declared charset; nothing decoded is kept by the parse;
    - `DecodeBody` and `DecodeText` decode one part on demand into a buffer bounded by the caller, at most 50 MiB;
    - attached `message/rfc822` and `message/global` parsed as a child one level deeper, within the depth and part limits, their headers read on demand (`ParseHeaders`);
    - the data for IMAP `ENVELOPE` and `BODYSTRUCTURE`: line counts, Content-ID, -Description, -MD5, -Language, -Location, Bcc and In-Reply-To;
    - at most 1,000 addresses kept per field and 5,000 per message.
  - **Tests:** a forwarded message with an attached multipart, the decoders against the standard library, chunking invariance, the memory budget with body checks, and the fuzz target `FuzzDecodeBody`; the structure and header targets now also build `BODYSTRUCTURE`, every `ENVELOPE` and bounded decodes.
  - **Not called by the SMTP server yet** (M1.9); writing the IMAP data as IMAP syntax belongs to the IMAP slices.
- **M1, slice 3 (work item #405, PR #41, merged as `cabcc0a`): the MIME parser, part 1 of 2 (headers, structure, limits).**
  - **`mailserver/internal/mimeparse`:**
    - reads a message file line by line, never whole, and returns a description with byte ranges;
    - the header section with the limits of section 4 (1 MiB, 1,000 fields, 64 KiB per field) and a refusal for `554 5.6.0` beyond them or on a NUL;
    - Date, Message-ID, From, Sender, Reply-To, To, Cc, Subject, MIME-Version, Content-Type and Content-Disposition (RFC 2231), Content-Transfer-Encoding; RFC 2047 words decoded into a bounded buffer with the raw text kept;
    - the part tree with exact boundary matching, depth 10 and 500 parts, attached messages recorded for M1.4;
    - named defects with positions for the rules of M1.9.
  - **`mk-admin parse FILE`** prints the description as JSON.
  - **Tests:** real-world shaped messages, a test per limit and per defect, a memory budget, and four fuzz targets with seeds.
  - **Not called by the SMTP server yet**: the pipeline is M1.9.
- **M1, slice 2 (work item #404, PR #40, merged as `7316905`): the inbound spool, the SMTP server's real `Deliverer`.**
  - **`mailserver/internal/spool`:**
    - DATA streams into `tmp/<id>.eml`;
    - message and envelope are fsynced and renamed, and the directory fsynced, before the `250`;
    - unguessable ids, modes 0600 and 0700;
    - a cap in bytes and files, answering `452 4.3.1` before DATA, with the 80 % alarm;
    - write errors answer `451 4.3.0` and leave nothing behind;
    - replay on start;
    - the settings have ceilings.
  - **`/healthz`** reports the spool's depth.
  - **Tests:** the write order, failure injection at every step, the crash matrix, the cap, concurrent sessions, the bytes received, and the fuzz target `FuzzReadEnvelope`.
  - Messages stay in the spool until M1.5 delivers to mailboxes.
- **M1, slice 1 (work item #403, PR #39, merged as `c202c6e`): SMTP receive in `mk-mail`.**
  - **`mailserver/internal/smtpd`:**
    - the commands, `PIPELINING`, `SIZE`, `8BITMIME`, `ENHANCEDSTATUSCODES`, and `STARTTLS` when a TLS config is set;
    - strict parsing, and a bare CR or LF ends the session with `521`;
    - no open relay;
    - every limit of `docs/MAILSERVER.md` section 4 as a setting with a ceiling, a tarpit, and counted refusals;
    - the hand-off to a `Deliverer`, whose daemon stub answers `451 4.3.0`.
  - **`mailserver/internal/traceid`** makes the trace id when a connection is accepted.
  - **`mk-mail`** listens for SMTP on `:25` inside the container; no port is published.
  - **Tests:** Go tests over `net.Pipe` and a loopback listener, and the fuzz targets `FuzzParseCommand` and `FuzzParseAddress` with seeds in `testdata/fuzz/`.
  - `docs/MAILSERVER.md` section 7 has the M1 status.
- **M0, slice 4 (work item #402, PR #38, merged as `a470f33`):**
  - **`.github/workflows/go.yml`** runs `php bin/test --go` on every pull request that changes more than documentation, and by hand. Its concurrency group is the workflow and the ref, and a newer run cancels the older.
  - **`.github/workflows/go-fuzz.yml`** runs weekly (Sunday 02:17 UTC) and by hand, never on pull requests. It finds the targets with `go test -list` (`php bin/test --go-fuzz-targets`), runs one matrix job per target for 30 s (`php bin/test --go-fuzz`), and keeps a failing input as an artifact through `actions/upload-artifact` v7.0.2 by commit (question 355).
  - **The repository's first pre-push hook,** `.githooks/pre-push`, runs `bin/pre-push` (`Testing\PrePushGoCheck`): `gofmt -l` and `go vet` on the changed Go packages. It never blocks on what it could not check, or on a failure already red on `origin/develop`.
  - **M0 is complete with this slice;** `docs/MAILSERVER.md` section 7 has its status.
- **M0, slice 3 (work item #401, PR #37, merged as `3965452`):**
  - **`mailserver/Dockerfile`:** a `toolchain` stage (the approved Go image, by tag and digest, named only here), a static `build` stage, and a `scratch` runtime as uid 10001 with its own health check.
  - **`compose.local.yml`, profile `mailserver`:**
    - `tests-go`, with no network and the module read-only, which `php bin/test --go` now uses;
    - `mk-mail`, read-only, with every capability dropped, `no-new-privileges` and no published port.
  - **`php bin/test --go-image`** builds and starts `mk-mail` and checks the running container.
  - **`Architecture\MailserverContainerRulesTest`** holds the same rules over the files, and checks that `docker-compose.yml` has no mail server.
- **M0, slice 2 (work item #400, PR #36, merged as `4e44eac`):**
  - `php bin/test --go` runs `go test -json` in the pinned official Go image with `docker run`, with no network and the module mounted read-only. The image was a constant, `Testing\GoTestRun::IMAGE`, until slice 3 moved it into `mailserver/Dockerfile`.
  - `GoTestRun` judges the event stream with the same guard as PHPUnit's. A run fails when it printed no package result or left a package without one, when a package failed to build, when a test failed, panicked or ended the binary, when no test ran although test files exist, or when `go test` exited non-zero.
  - The `MAILKERN-TESTS` line gains `skipped=<n>`, for PHP runs and Go runs alike. Go runs say `assertions=0`.
  - The guard's tests use real `go test -json` streams recorded from Go 1.27.4 (`tests/Unit/Fixtures/go-test-json`).
- **M0, slice 1 (work item #399, PR #35, merged as `a7a79c4`):**
  - What it adds:
    - `mailserver/`, a Go module (`github.com/sitepointsystems/mailkern-server/mailserver`, Go 1.27.4), standard library only;
    - `mk-mail`, which serves only `/healthz` on its internal port, with `healthcheck` and `version`;
    - `mk-admin`, with `version` and `help`;
    - the dependency guard: `mailserver/DEPENDENCIES.md`, empty, and `internal/depspolicy` with two fuzz targets;
    - `.gitattributes` for Go files.
  - The tests ran in the official `golang:1.27.4-alpine3.24` image, pinned by digest and approved in question 350, with no network. Slice 2 put the image into `bin/test --go`; the Dockerfile and the `tests-go` service are slice 3.
