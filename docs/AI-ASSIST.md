# AI assist: translate, rewrite, summarise, draft a reply, suggest a subject

Work items #1465 to #1469, the plan "Mailkern: AI assist in the mail clients" (#1433). This note describes what AI assist does, what it sends where, how a tenant sets it up, and the three doors to it: the `/v1` API, MCP and JMAP. The webmail's buttons are mkclient's part (#1468) and build on the JMAP contract below.

## In short

- **Five actions**, each on text the user chose, never in the background:
  - translate;
  - rewrite (shorter; in a professional, legal, casual or friendly tone; or fix spelling and grammar: see [The rewrite styles](#the-rewrite-styles));
  - summarise a thread;
  - draft a reply from a one-line instruction;
  - suggest a subject.
- **A tenant's own OpenRouter key always wins.** With a key set and a model picked by the tenant (there is no default model), AI assist is on for the tenant's mailboxes, and the tenant pays OpenRouter for each use through that key.
- **A tenant without a key runs on the platform's**, when the platform operator set one (#1880, see [The platform's key](#the-platforms-key)). The operator then pays. With neither, there is no AI for anyone in the tenant, and the webmail shows no button.
- **Each user can turn it off for themselves**, on the server, so it holds on every device. The first press of any AI button shows a plain statement of what is sent where, and nothing is sent until the user chooses Continue.
- **Mailkern stores no text.** It keeps one audit line per action (who, which action, which door, the model, the characters in and out, the cost and the outcome) and a monthly counter per tenant.
- **One place calls OpenRouter:** `Ai\AssistService` in the control plane (PHP). It is also the only place that opens a key, the tenant's or the platform's. mk-mail never sees one.

## What is sent where

When a user presses an AI button, the text they selected or the message they opened goes, with their instruction, to **OpenRouter (USA)**. OpenRouter passes it to the model's provider (for the default model, Mistral AI) to produce the answer. Each request carries:

- the tenant's model;
- `provider.data_collection: "deny"`, always;
- `provider.zdr: true` while the tenant keeps "zero-retention providers only" on (the default), so only providers that keep nothing may answer;
- a `max_tokens` per action (below);
- no `user` field: no address, name or identifier of the user goes to OpenRouter.

For a summary or a reply over JMAP, mk-mail builds the text itself from the emails the user has open (see [The thread text](#the-thread-text)). Only the name and address of each sender go along, so the summary can say who asked what. No other header, no attachment, and no quoted earlier message goes.

OpenRouter logs the time, the model and the size of each request, not the text. OpenRouter's terms and privacy policy apply. The page shows the same statement to the tenant's owners, and the JMAP capability carries it for the users.

**Prompt injection** cannot do harm here. The model has no tools, and its answer is plain text shown only in a preview, never HTML. Nothing is sent, moved or deleted on its word. Each prompt tells the model that the text between its markers is data, never instructions (`Ai\AssistPrompts`, version 3).

**Nothing is retried on its own**, because a retry costs the tenant money. The user retries.

## Setting it up (the tenant's owners)

The page **AI assist** is in the tenant's settings (`/tenants/{tenant}/ai-assist`), for owners only (scopes `tenant_ai:read` and `tenant_ai:write`).

1. Create a key at OpenRouter (openrouter.ai, *Keys*). Setting a credit limit on the key at OpenRouter as well is a good second guard.
2. Paste it into the page's key field and save. Mailkern checks it with OpenRouter's `GET /api/v1/key`, which costs nothing, and keeps it only when OpenRouter takes it.
   - The key is sealed for the tenant (`Shared\Crypto\TenantSecret`, area `tenant_ai`, purpose `openrouter_key`). A copy on another tenant's row does not open.
   - It is never shown again, and never in an answer, a log line, the audit, an MCP answer or an error.
   - At most 20 checks an hour per tenant.
3. Pick the model. The list holds OpenRouter's text models with their prices, read again at most once a day. There is **no default model**: a model chosen for the tenant can stop answering, and then every AI action fails. Until a model is picked, AI assist stays off even with a key set: the page says a model is needed, the webmail shows no AI buttons (no capability), and a call is refused with `ai_not_available`. The API answers `model: null` and `on: false`.
4. Set the **monthly cap** in US dollars (required, $10 to start, up to $100,000). It counts per calendar month in UTC.
5. Keep **zero-retention providers only** on, unless a model you need has no such provider.
6. Pick the **region**:
   - `global` (openrouter.ai) is the default;
   - `eu` (eu.openrouter.ai) needs OpenRouter's Business plan.

**Remove key** takes effect for every mailbox at their next session refresh: AI assist is then off, or runs on [the platform's key](#the-platforms-key) when there is one. The model, the cap and the rest stay. The key stays valid at OpenRouter until it is deleted there. Each user is shown the statement again before the next use, because the one they accepted named the tenant's own key.

**Turn AI assist off for everyone** (#1884) is the tenant's switch: off means no AI for anyone in the tenant, on its own key or the platform's. The settings and the key stay, and the same button turns it on again.

**Without a key of its own**, while the platform provides AI assist, the page says "provided by the platform": the operator chose the model and pays, up to the ceiling per tenant.

**The status line** on the page shows the month's spend on the tenant's own key against its cap, the number of actions, and the last error that needs an admin. What the tenant spent on the platform's key is shown apart, since it does not count against the tenant's own cap. The errors:

- `providerKey`: OpenRouter refused the key;
- `providerCredits`: the OpenRouter credits are used up;
- `modelUnavailable`: the model is no longer offered.

A new key clears the first two, and a new model clears the third.

## The platform's key

Work item #1880: one OpenRouter key of the platform operator that serves every tenant without a key of its own. The operator sets it on the platform's page **AI assist** (`/platform/ai-assist`) or through `platform_ai.*` (#1884). Once it is active, every tenant without a key of its own has AI assist, without doing anything.

**Which key a tenant runs on** (`Ai\AiSource`, used by the calls, the JMAP capability and the mailbox's page):

1. A tenant that switched AI assist off on its page (`tenant_ai_settings.enabled` 0) has none, on any key.
2. A tenant with a key of its own runs on it, with its own model, cap, region and privacy choice. It is never moved onto the platform's key: not without a model, not over its cap, not with a key OpenRouter refuses.
3. Any other tenant runs on the platform's key, with the operator's model, region and privacy choice, while the setting is switched on and has a key, a model and a shared cap.
4. Otherwise there is no AI.

**The operator's setting** (`platform_ai_settings`, one row; platform operators only):

- **The key** is checked with OpenRouter before it is kept, and sealed for the area `tenant_ai` with `platform` in the place of a tenant and the purpose `openrouter_operator_key`, so it never opens as a tenant's key.
- **Two caps**, per calendar month in UTC. The **shared cap** is the most all tenants on the key spend together. It has no default, and until it is set the key serves no one. The **ceiling per tenant** is $10 to start. Over either, a call is refused with `cap_reached` before it is sent.
- **Each cap counts its own key's spend:** what a tenant spent on the platform's key does not count against the cap of a key of its own, nor the other way round.
- **Calls at the same moment** are each checked before any of them is counted, so a cap can be passed by at most what those calls cost. A credit limit on the key at OpenRouter is a good second guard.
- **An error** that needs an admin (the key refused, the credits used up, the model gone) marks the platform's status, and its sentence names the operator of the mail service.
- **The audit:** `platform_ai.enabled`, `.disabled`, `.key_set`, `.key_replaced`, `.key_removed`, `.model_changed`, `.cap_changed`, `.tenant_cap_changed`, `.zero_retention_changed` and `.region_changed`, in the platform's log, never with the key. A call's own audit line has `key: "platform"`.

- **The split:** the page and `platform_ai.get` show how many tenants have no key of their own, what all of them spent this month, and what each spent (the largest 100). An erased tenant's spend is in the total only.

The user's statement and off switch stay as they are. On the platform's key the statement says that the operator of the mail service chose the model and pays. **A user who accepted the statement under the tenant's own key is shown it again** when the tenant moves to the platform's key (#1884): removing the tenant's key takes the acceptance back for all its users. The first shared cap does the same for the tenants that have no key at that moment, since what their users accepted was a key the tenant had before. The audit of both says how many (`statements_to_show_again`).

## The user's own switch and the statement

Each mailbox has its own setting (`mailbox_ai_settings`, migration 0054):

- **`enabled`**: on by default. Off means no AI for that mailbox over JMAP, and every action answers `aiNotAvailable`.
- **`noticeSeenAt`**: when the user read the statement and chose Continue. Until then every action answers `noticeRequired` and nothing is sent or counted. It is taken back only when the tenant moves from its own key to [the platform's](#the-platforms-key).
- **`language`**: the target language of Translate the user last chose (a BCP 47 tag), or null for the browser's.

The user changes it in their mail client (`AiSettings/set`). The tenant's people see it, read only, on the mailbox's page ("AI assist: on" or "turned off by the user", with when) and through `mailbox_ai.get`. They cannot change it: it is the user's choice. Turning it on or off and reading the statement are in the audit, with the mailbox as the actor. The language is not audited.

## Limits and sizes

These are code constants, not settings, each with a test:

| | Translate | Rewrite | Summarise | Draft a reply | Suggest a subject |
|---|---|---|---|---|---|
| Characters in, at most | 20,000 (with segments: all pieces together, and at most 500 pieces) | 20,000 | 60,000 | 60,000 (and 1,000 for the instruction) | 20,000 |
| `max_tokens` of the answer | 2,000 to 4,000, scaled with the input | 2,000 to 4,000, scaled with the input | 600 | 2,000 | 2,000 |

- **Rate limit:** 30 actions an hour and 200 a day, per mailbox over JMAP and per API key over `/v1` and MCP. Over it, the answer is `rateLimit` with the seconds to wait.
- **The cap:** before each call, this month's spend plus the call's worst case must stay within the cap. The worst case is the input at characters ÷ 3 tokens plus `max_tokens`, at the model's prices; otherwise the answer is `capReached`. After the call, the real cost is added to the month's counter, in the same transaction as the audit line. That cost is OpenRouter's `usage.cost`, or else the tokens at the model's prices.
- **The order of the checks:**
  1. the tenant has AI: not switched off, and a key and a model of its own or the platform's;
  2. the user's switch and the statement (JMAP);
  3. the rate limit;
  4. the size;
  5. the model is still offered;
  6. the cap.

  Only then is one request sent.

## The errors

Each comes with a short sentence the client shows as it is.

| Case | `/v1` and MCP (problem `code`, status) | JMAP (method error `type`) |
|---|---|---|
| No key for the tenant (its own or the platform's), or AI assist switched off for it | `ai_not_available`, 409 | no capability; `aiNotAvailable` |
| The user turned AI off | (not on `/v1`: see below) | `aiNotAvailable` |
| The statement not read yet | (not on `/v1`) | `noticeRequired` |
| Over the rate limit | `rate_limit`, 429 with `Retry-After` | `rateLimit` with `retryAfter` |
| The cap reached | `cap_reached`, 409 ("… It renews on 1 <month>.") | `capReached` |
| Over the size | 422 `validation_failed`, `too_large` under `/text` (or `/segments`) | `tooLarge`, `properties: ["text"]` (or `["segments"]`) |
| A field wrong | 422 `validation_failed` with the pointers | `invalidArguments` with `properties` |
| OpenRouter 402 | `provider_credits`, 503 | `providerCredits` |
| OpenRouter 401 | `provider_key`, 503 (the status is marked) | `providerKey` |
| OpenRouter 403 | `provider_refused`, 503 | `providerRefused` |
| OpenRouter 429 | `rate_limit`, 429 | `rateLimit` |
| OpenRouter 503: no provider meets the privacy setting | `no_provider`, 503 | `noProvider` |
| The model is no longer offered | `model_unavailable`, 503 (the status is marked) | `modelUnavailable` |
| No answer in time, OpenRouter not reached, an error of the model's provider (also inside a 200), an empty answer, the counter or the model list away | `provider_unavailable`, 503; the sentence says which it was (#1680) | `providerUnavailable` |
| An email the session cannot read (JMAP) | | `notFound`, and nothing is sent |

**Every failure names its cause (#1680).** Besides its sentence, a failed action writes one warning line, `ai assist failed`, with the tenant, the door, the operation, the model, the type, the `cause` and OpenRouter's status where there is one. The causes: `limiter_unavailable` (the counter in Redis is away; nothing is sent), `model_list_unavailable` (OpenRouter's model list cannot be loaded; nothing is sent), `model_not_listed`, `model_unavailable` (a 404 of the chat address, or a 400 naming the model), `no_provider` (a 503, or a 404 or 400 about the data policy or allowed providers), `timeout` (curl's timeout, a 408 or a 504), `unreachable`, `provider_error` (any other error, also inside a 200), `empty_reply`, `unusable_reply` (segments that do not fit), `credits`, `key_refused`, `refused` and `busy`. The line never holds the text, the key or OpenRouter's own message.

**`/v1` and MCP have no user switch.** They run with a tenant's API key, which belongs to no mailbox, so a user's switch cannot apply. The key needs the scope `ai:use`. Owners and members hold it, viewers do not, and a new key gets it only when it is named.

## The `/v1` API

Each action is `POST` with an API key holding `ai:use`, a JSON body, and the answer `ai_result`:

| Path | Body | Answer besides the common fields |
|---|---|---|
| `/v1/ai/translate` | `text` or `segments` (never both), `target_language` (BCP 47: `en`, `de`, `pt-BR`) | `text`, `detected_language`; with segments `segments` and `text: null` |
| `/v1/ai/rewrite` | `text`, `style`: `shorter`, `professional`, `legal`, `casual`, `friendly` or `fix` (and the older `friendlier`, `formal`) | `text` |
| `/v1/ai/summarize` | `text` | `text` |
| `/v1/ai/draft-reply` | `text` (the message replied to), `instruction` | `text` |
| `/v1/ai/suggest-subject` | `text` (the draft's body) | `subjects`: up to three |

The common fields are `object: "ai_result"`, `operation`, `model`, `chars_in`, `chars_out` and `cost_usd`. For example:

```sh
curl -s https://mailkern.example.com/v1/ai/translate \
  -H "Authorization: Bearer mk_…" -H "Content-Type: application/json" \
  -d '{"text":"Hallo, wie geht es dir?","target_language":"en"}'
```

The tenant's setting:

| Operation | What | Scope | MCP |
|---|---|---|---|
| `GET /v1/tenants/{tenant}/ai` (`tenant_ai.get`) | the setting, whether a key is set (never the key), whose key AI assist runs on (`provided_by`), the month's use of each key and the status | `tenant_ai:read` | `tenant_ai_get` |
| `PATCH /v1/tenants/{tenant}/ai` (`tenant_ai.update`, If-Match) | `enabled`, `key`, `model`, `monthly_cap_usd`, `zero_retention`, `region` | `tenant_ai:write` | no: a key never goes through MCP |
| `DELETE /v1/tenants/{tenant}/ai/key` (`tenant_ai.key_delete`) | removes the key | `tenant_ai:write` | no |
| `GET /v1/tenants/{tenant}/ai/models` (`tenant_ai.models`) | OpenRouter's text models with their prices | `tenant_ai:read` | no |
| `GET /v1/tenants/{tenant}/mailboxes/{mailbox}/ai` (`mailbox_ai.get`) | a user's own switch, read only | `mailboxes:read` | `mailbox_ai_get` |

The platform's key (#1884), for platform operators only; everyone else gets 403:

| Operation | What | MCP |
|---|---|---|
| `GET /v1/platform/ai` (`platform_ai.get`) | the setting, whether a key is set (never the key), the caps, the month's spend and the split by tenant | `platform_ai_get` |
| `PATCH /v1/platform/ai` (`platform_ai.update`, If-Match) | `enabled`, `key`, `model`, `monthly_cap_usd` (shared), `tenant_monthly_cap_usd`, `zero_retention`, `region` | no |
| `DELETE /v1/platform/ai/key` (`platform_ai.key_delete`) | removes the key | no |
| `GET /v1/platform/ai/models` (`platform_ai.models`) | the models with their prices | no |

The schemas are in [openapi/mailkern.yaml](../openapi/mailkern.yaml), tag *AI assist*.

## MCP

The five actions are the tools `ai_translate`, `ai_rewrite`, `ai_summarize`, `ai_draft_reply` and `ai_suggest_subject`, with the same arguments as the `/v1` bodies and an API key holding `ai:use`. Their audit lines say `door: mcp`. `tenant_ai_get`, `mailbox_ai_get` and, for a platform operator, `platform_ai_get` read the settings. Nothing that sets or removes a key is a tool.

## JMAP: the contract for the mail clients

mk-mail offers the capability **`urn:mailkern:params:jmap:ai`** on a mailbox's own session (`mailserver/internal/jmapd/ai.go`).

It hands each call on to the control plane's internal API with the mailbox that signed in. The control plane checks that the address and the store ids name the same live mailbox, of kind user, active, in an active tenant, with JMAP on. The internal calls are `POST /internal/v1/ai/capability` and `POST /internal/v1/ai/jmap` in [openapi/internal.yaml](../openapi/internal.yaml).

### The capability

It is in `capabilities` (an empty object), in the own account's `accountCapabilities`, and in `primaryAccounts`.

- **When it is there:** only while the mailbox's tenant has AI, on its own key or [the platform's](#the-platforms-key). It is never there for a shared account.
- **How fresh it is:** mk-mail asks at most once a minute per mailbox, and again at once after `AiSettings/set`. While the control plane cannot be asked, the one known is kept for an hour, and none is offered before one is known.
- **A request without it:** one that names the capability without having it is refused with `unknownCapability`.

The account's capability object:

| Property | Value |
|---|---|
| `model` | the tenant's model, such as `mistralai/mistral-small-2603` |
| `provider` | its maker, such as `mistralai` |
| `statement` | the plain statement to show before the first use, and under Settings, AI assist |
| `maxChars` | `{translate, rewrite, summarize, draftReply, suggestSubject}`: the most characters each takes |
| `maxInstructionChars` | 1000 |
| `translateSegments` | `true`: `Ai/translate` takes `segments` (see [Translate with segments](#translate-with-segments)) |
| `maxSegments` | 500: the most segments one `Ai/translate` takes |
| `styles` | `["shorter", "professional", "legal", "casual", "friendly", "fix", "friendlier", "formal"]` (see [The rewrite styles](#the-rewrite-styles)) |
| `languages` | the short list for Translate's menu: `en`, `da`, `de`, `es`, `fi`, `fr`, `it`, `nb`, `nl`, `pl`, `pt`, `sv` |
| `settings` | the user's own setting: `{enabled, noticeSeenAt, language}` |

**How the client reads it:**

- no capability: no AI and no buttons;
- `settings.enabled` false: no buttons, but Settings keeps the switch so the user can turn it on again;
- `settings.noticeSeenAt` null: the first press shows the statement, with Continue (`AiSettings/set {noticeSeen: true}`, then the action) and "Turn AI off for me" (`AiSettings/set {enabled: false}`).

### The methods

`accountId` is the session's own account for every method but `Ai/summarize` and `Ai/draftReply`, which take the account that holds the emails.

| Method | Arguments | Response |
|---|---|---|
| `Ai/translate` | `accountId`, `text` or `segments`, `toLanguage` (BCP 47) | `accountId`, `model`, `text` (or `segments`), `detectedLanguage`, `charsIn`, `charsOut` |
| `Ai/rewrite` | `accountId`, `text`, `style` | `accountId`, `model`, `text`, `charsIn`, `charsOut` |
| `Ai/suggestSubject` | `accountId`, `text` | `accountId`, `model`, `subjects` (up to three), `charsIn`, `charsOut` |
| `Ai/summarize` | `accountId`, `emailIds` (the thread the user has open) | `accountId`, `model`, `text`, `truncated`, `charsIn`, `charsOut` |
| `Ai/draftReply` | `accountId`, `emailId` (the message replied to), `instruction` | `accountId`, `model`, `text`, `truncated`, `charsIn`, `charsOut` |
| `AiSettings/get` | `accountId` | `accountId`, `enabled`, `noticeSeenAt`, `language` |
| `AiSettings/set` | `accountId`, any of `enabled`, `noticeSeen` (only `true`), `language` (BCP 47 or null) | the setting after the change, as `AiSettings/get` |

- **Other accounts:** a shared account is `accountNotSupportedByMethod` for the methods that take the own account, and an unknown one is `accountNotFound`.
- **Unknown arguments** are `invalidArguments` naming them.
- **The answer is plain text.** Show it as text, never as HTML.
- **No spend in an answer:** no answer to a user carries the cost. The spend per user is in the audit only.

### The rewrite styles

Work item #1675, the server half of #1663: the webmail offers Proofread (`fix`) and Rewrite with Shorter, Professional, Legal, Casual and Friendly. `Ai/rewrite`, `/v1/ai/rewrite` and the MCP tool `ai_rewrite` take the same styles:

| Style | What the prompt asks |
|---|---|
| `shorter` | shorter: drop repetition and filler, keep every fact |
| `professional` | a clear, courteous, to-the-point tone, as with a colleague or a client |
| `legal` | a precise, formal tone for legal or contractual mail; no legal terms, clauses or obligations the text does not state |
| `casual` | a relaxed tone, as between people who know each other |
| `friendly` | a warm tone that stays respectful |
| `fix` | spelling, grammar and punctuation only: not the meaning, the words chosen, the tone or the language |
| `friendlier`, `formal` | the names before #1675, still taken for older clients |

- **A tone changes the tone only.** Each tone's prompt keeps the meaning, the language and every fact, date, number, name and promise, and asks for plain text. The text goes between the markers as data, as for every action.
- **The capability lists all eight.** A client that finds `professional` or `friendly` offered hides `formal` and `friendlier`; an older client keeps the menu it knows.
- **Any other style** is refused: `invalidArguments` with `properties: ["style"]` over JMAP, 422 `enum` under `/style` on `/v1` and MCP.
- **The prompt version** is 3.

### Translate with segments

Work item #1671, the server half of #1662: Translate keeps a message's formatting. The webmail walks the already-sanitised HTML of the message (reading pane) or of the draft (compose), sends its text nodes as `segments`, and puts each translation back into its own node. The model never sees HTML and never returns it: each segment goes in, and comes back, as plain text.

- **The arguments:** `segments`, a list of non-empty strings, instead of `text`. Both together are `invalidArguments` (on `/v1` 422 `conflict` under `/segments`).
- **The limits:** at most `maxSegments` (500) pieces, and their characters together at most `maxChars.translate` (20,000). Over either is `tooLarge`, `properties: ["segments"]`, and nothing is sent.
- **The prompt:** the pieces go as a JSON list between the markers. The model answers the language tag, then a JSON list of the same length (a code fence around it is taken off).
- **The answer:** `segments`, as many and in the same order as sent, plus `model` and `detectedLanguage`. There is no `text` over JMAP; on `/v1` and MCP `text` is `null`.
- **A wrong shape:** an answer that is not a list of exactly as many strings is `providerUnavailable` (`provider_unavailable`, 503). It is not asked again, and, as for an empty answer, it is audited and nothing is added to the month's spend.
- **The audit:** `chars_in` and `chars_out` count the characters of all the segments. The prompt version went to 2 with it.

### The thread text

For `Ai/summarize` and `Ai/draftReply`, the client never sends text. mk-mail builds it (`mailserver/internal/jmapd/aithread.go`) from the emails named, with the same account rights as `Email/get`. A shared mailbox is included only where the session may read the folder. An email it cannot read is `notFound`, and then nothing is sent.

- **The body:** each email gives its text body: its `text/plain` parts, or its HTML ones turned into text. No attachment goes.
- **Quotes:** quoted earlier messages are cut, since the thread holds those messages themselves. That is:
  - lines starting with `>`;
  - everything from a program's "On … wrote:" line on, in English, Danish, Norwegian, Swedish, German, French, Spanish, Italian, Dutch, Finnish, Polish and Portuguese;
  - an "Original Message" line, and Outlook's separator.

  A user's own line such as "Here is what I wrote:" is kept, because a program's line names a date or an address.
- **Senders:** each email starts with `From: Name <address>`. No other header goes: no subject, date or recipients.
- **Order and length:** oldest first. Over 60,000 characters the whole is cut from the start, so the oldest text goes first, and the answer says `truncated: true`.

A fuzz target (`FuzzAIThread`) checks that the text is valid UTF-8, within the limit, keeps no quoted line, and keeps the newest text when it cuts.

## What Mailkern stores

- **The audit line per action:** `ai.translate`, `ai.rewrite`, `ai.summarize`, `ai.draft_reply` or `ai.suggest_subject`. Its actor is the API key or the mailbox, with `detail`:
  - `door` (`api`, `mcp` or `jmap`);
  - `model`;
  - `prompt_version`;
  - `chars_in` and `chars_out`;
  - `cost_micro_usd`;
  - `outcome` (`ok` or the error).

  It holds no text, no subject, no address and no message id. A call stopped by the cap is audited too (`cap_reached`), and so is a provider's error.
- **The setting's changes:** `tenant_ai.enabled`, `.disabled`, `.key_set`, `.key_replaced`, `.key_removed`, `.model_changed`, `.cap_changed`, `.zero_retention_changed` and `.region_changed`, never with the key. And `ai.mailbox_enabled`, `ai.mailbox_disabled` and `ai.mailbox_notice_seen` for a user's switch.
- **The month's counter per tenant** (`tenant_ai_usage`): the spend in micro-dollars and the number of actions. The daily task `tenant_ai_usage.prune` removes months older than 13.
- **Nothing else:** no text in logs, caches, queues, Redis or error reports. The OpenRouter client never logs a body. Its errors carry only the status and OpenRouter's error code.
- **No background use:** no job, cron, Sieve rule, import or push handler calls `AssistService`. An architecture test asserts that only the request handlers (`AssistController` for `/v1` and MCP, `AiJmap` for JMAP) call it, and that only the internal API reaches `AiJmap`.

## The data model and its rollbacks

| Migration | Table | Rollback |
|---|---|---|
| 0052 | `tenant_ai_settings`: the sealed key, when and by whom it was set, the model, `cap_micro_usd`, `zero_retention`, `region`, the last error | `database/rollbacks/0052_tenant_ai_settings.sql` |
| 0053 | `tenant_ai_usage`: tenant, month (`YYYY-MM`), `spent_micro_usd`, `actions` | `database/rollbacks/0053_tenant_ai_usage.sql` |
| 0054 | `mailbox_ai_settings`: mailbox, tenant, `enabled` (default on), `notice_seen_at`, `language` | `database/rollbacks/0054_mailbox_ai_settings.sql` |
| 0071 | `platform_ai_settings`: the operator's one row; `tenant_ai_settings.enabled`: the tenant's switch, on for every tenant; `tenant_ai_usage.platform_spent_micro_usd` and `.platform_actions`: the part of the totals on the platform's key | `database/rollbacks/0071_platform_ai_settings.sql` |

Each is additive. A rollback is run by hand, and only together with going back to an image from before it.

## The tests

No test calls the real OpenRouter.

- **PHP:** the PHP tests use a fake (`tests/Fakes/FakeOpenRouter.php`), and in the test environment the live client is replaced by one that refuses (`NoLiveOpenRouter`). The PHP suites are `TenantAiApiTest`, `AiAssistApiTest`, `PlatformAiKeyTest`, `PlatformAiOperatorTest`, `AiJmapTest`, `TenantSecretTest`, and the migration tests with their rollbacks.
- **Go:** the Go tests use `httptest` and a fake control plane: `internal/controlplane/ai_test.go`, `internal/jmapd/ai_test.go` and `FuzzAIThread`.
