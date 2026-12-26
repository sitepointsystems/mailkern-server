# JMAP rules: mail rules at delivery over JMAP for Sieve

Work items #835 and #836 (parts 2 to 4 of #794). This is the contract the webmail (and any JMAP client) builds its mail rules screen and its automatic reply screen on. mk-mail offers:

| Capability | What | Methods |
|---|---|---|
| `urn:ietf:params:jmap:sieve` | Mail rules: **JMAP for Sieve Scripts, RFC 9661**, over **Sieve scripts (RFC 5228)**. The delivery runs the account's active script on every message headed for its Inbox, before the message is filed. | `SieveScript/get`, `/changes`, `/query`, `/queryChanges`, `/set`, `/validate` |
| `urn:ietf:params:jmap:vacationresponse` | The automatic reply ("out of office"): **RFC 8621, section 8**. See [The vacation response](#the-vacation-response). | `VacationResponse/get`, `/set` |
| `urn:ietf:params:jmap:submission` | Display name and signatures on identities (#794 part 1), and which identities send for a shared mailbox (#968). See [Identities for a shared mailbox](#identities-for-a-shared-mailbox). | `Identity/get`, `/changes`, `/set` |
| `urn:mailkern:params:jmap:labels` | The label list: names, colours and order of the labels put on mail (#1197), and labelling a sender's mail (#1157). See [Labels](#labels). | `Label/get`, `/set`, `/applyToSender`, `/applyToSenderStatus` |
| `urn:mailkern:params:jmap:domainicons` | The sender domain icons the tenant's lookups at logo.dev stored (#1481). See [Domain icons](#domain-icons). | `DomainIcon/get` |
| `urn:mailkern:params:jmap:ai` | AI assist with the tenant's own OpenRouter key, and the user's own switch (#1467). See [AI-ASSIST.md](AI-ASSIST.md), "JMAP: the contract for the mail clients". | `Ai/translate`, `/rewrite`, `/summarize`, `/draftReply`, `/suggestSubject`, `AiSettings/get`, `/set` |

The code: `mailserver/internal/sieve` (the language), `mailserver/internal/jmapd/sieve.go` (the rules methods), `mailserver/internal/delivery/rules.go` (the rules at delivery), `mailserver/internal/vacation` (the vacation response and its replies), `mailserver/internal/jmapd/vacation.go` (its methods) and `mailserver/internal/delivery/vacation.go` (the replies at delivery).

A script cannot send a vacation reply itself: `vacation` is refused in a script (see below). Use the vacation response.

## The capability

In the session, `capabilities` has `urn:ietf:params:jmap:sieve` with an empty object. The account's `accountCapabilities` has:

| Property | Value |
|---|---|
| `implementation` | `"Mailkern Sieve 1"` |
| `maxSizeScriptName` | 512 (bytes) |
| `maxSizeScript` | 65536 (bytes) |
| `maxNumberScripts` | 16 |
| `maxNumberRedirects` | 4 (per message) |
| `sieveExtensions` | `body`, `comparator-i;ascii-casemap`, `comparator-i;octet`, `comparator-i;unicode-casemap`, `copy`, `envelope`, `fileinto`, `imap4flags`, `mailbox`, `mailboxid`, `mime` |
| `notificationMethods` | `null` |
| `externalLists` | `null` |

`primaryAccounts` names the account for the capability. Put `urn:ietf:params:jmap:sieve` in `using` to call the methods.

## The methods

| Method | What it does here |
|---|---|
| `SieveScript/get` | `id`, `name`, `blobId`, `isActive`. |
| `SieveScript/changes` | From any state the server still knows (it keeps the last 256 destroyed scripts); otherwise `cannotCalculateChanges`. More changes than `maxChanges` is also `cannotCalculateChanges`: get the scripts again. |
| `SieveScript/query` | Filter `name` (contains, case-insensitive) and `isActive`, with `AND`/`OR`/`NOT`. Sort by `name` or `isActive`. `position`, `anchor`, `limit`, `calculateTotal`. |
| `SieveScript/queryChanges` | Always `cannotCalculateChanges`: query again (an account has at most 16 scripts). |
| `SieveScript/set` | Create (`name`, `blobId`), update (`name`, `blobId`), destroy. `onSuccessActivateScript` (an id or `#creationId`) and `onSuccessDeactivateScript: true`. |
| `SieveScript/validate` | `blobId` in; `error` out: `null`, or the SetError the script would get from `/set`. |

The state is a number that counts the account's changes to its scripts. Push: `SieveScript` is a type of the event source.

### Content goes through the blob endpoints

1. Upload the script text: `POST {uploadUrl}` with any content type (`application/sieve` is fine). The answer has a `blobId` starting with `U`.
2. Give that `blobId` to `SieveScript/set` (or `/validate`).
3. A stored script's `blobId` starts with `R`. Download it with `GET {downloadUrl}` to show or edit the text. `/set` and `/validate` also take an `R` blob id, for example to copy a script.

A UTF-8 byte order mark at the start of an upload is dropped.

### Errors a client must handle

| SetError | When |
|---|---|
| `invalidSieve` | The script does not compile. `description` is `line N: what is wrong`, for example `line 3: fileinto needs require "fileinto"`. Also a `redirect` to an address that is not a mailbox of the same organisation (see "Forwarding"). Nothing is stored. |
| `tooLarge` | The script is over 65536 bytes, or the name over 512 bytes. |
| `overQuota` | The account already has 16 scripts. |
| `alreadyExists` | Another script has this name (`existingId` names it). |
| `sieveIsActive` | Destroying the active script. Deactivate it first, in an earlier call or with `onSuccessDeactivateScript` in an earlier `/set`. |
| `invalidProperties` | `isActive` given as `true` (it is set by `onSuccessActivateScript`), an unknown property, a name that is empty or has control characters, a create without `blobId`. |
| `blobNotFound` | The `blobId` is not an upload of this account or one of its scripts. |

`onSuccessActivateScript` and `onSuccessDeactivateScript` are applied only when every create, update and destroy of the call succeeded. The scripts whose `isActive` changed are listed in `updated` with their new `isActive` (a script created in the same call shows it in `created`). A name left out on create gets `Script <n>`.

## What the delivery does with the active script

- It runs on mail headed for the **Inbox**. Mail the spam filter puts in Junk stays in Junk, and quarantined mail is not delivered at all, so no rule sees either.
- It reads the message as stored, including our own `Return-Path`, `Authentication-Results`, `X-Mailkern-Spam` and `Received` fields.
- **A rule never loses a message.** A script that cannot be read or fails while it runs (over a limit, an error) files the message in the Inbox and logs why. The same goes for a `fileinto` folder that does not exist (without `:create`), and for a redirect that cannot be done. `discard` is the only way to drop a message, and every discard is logged.
- Each folder gets one copy. `fileinto` with `:copy` and `keep` gives two copies, which are two `Email` objects.
- Limits per message: at most 4 redirects; one second of run time; a bounded amount of comparison work (64 MiB of compared bytes and pattern steps), so a large script on a large message stops instead of holding up other mailboxes' mail; at most 1 MiB of body text read by `body`.
- Limits per script: 65536 bytes, 2000 commands and tests, blocks nested 24 deep.

### Forwarding (redirect)

`redirect` forwards a copy **only to a mailbox of the same organisation (tenant)**. Forwarding to an outside address is not built: sending to outside is the owner's decision. The address is checked twice. `/set` refuses a script whose redirect address has no mailbox in the organisation (`invalidSieve`). At delivery the address is checked again, because mailboxes can change. If it fails then, the message stays in the Inbox.

A forwarded copy goes through the receiving mailbox's own rules, but their redirects are not followed, so rules cannot loop. A mailbox the message was addressed to anyway gets its own copy only, not a second forwarded one.

### Flags

`imap4flags` sets IMAP flags and keywords on the copy: `\Seen`, `\Answered`, `\Flagged`, `\Deleted`, `\Draft` and keywords such as `$important`. Over JMAP these are the keywords `$seen`, `$answered`, `$flagged`, `$draft` and the keyword in lower case (`\Deleted` has no JMAP keyword). `\Recent` is refused. A keyword must be an IMAP atom of at most 64 bytes.

### What is refused

`vacation` (use the [vacation response](#the-vacation-response)), `reject` and `ereject` (a rule never answers a sender), `include`, `variables`, `relational`, notifications, and any extension not in `sieveExtensions` give `invalidSieve`.

## The script the webmail writes

The webmail owns one script, for example named `Mail rules`, and activates it. Its rules list (an Outlook-style "if these conditions, do these actions, stop or go on") is turned into one Sieve script, one `if` per rule, in order. The server accepts any hand-written script, so a user's own script works too. The webmail should only offer its editor for the script it wrote; other scripts can be shown as text.

Conditions and the Sieve for each (`:contains` is case-insensitive by default; use `:comparator "i;unicode-casemap"` for case-insensitive non-ASCII, such as æ, ø, å):

| Condition | Sieve test |
|---|---|
| From contains *x* | `address :contains "from" "x"` |
| From is *a@b* | `address :is "from" "a@b"` |
| From domain is *b* | `address :domain :is "from" "b"` |
| To or Cc contains *x* | `address :contains ["to","cc"] "x"` |
| Subject contains *x* | `header :contains "subject" "x"` |
| Header *H* contains *x* | `header :contains "H" "x"` |
| Body contains *words* | `body :text :contains "words"` (needs `body`) |
| Has an attachment | `header :mime :anychild :contains "content-disposition" "attachment"` (needs `mime`) |
| Attachment name ends in .pdf | `header :mime :anychild :param "filename" :matches "content-disposition" "*.pdf"` |
| Size over / under *n* KB | `size :over nK` / `size :under nK` |
| All conditions / any condition | `allof (…)` / `anyof (…)` |
| Not | `not …` |

Actions:

| Action | Sieve |
|---|---|
| Move to folder | `fileinto :mailboxid "<Mailbox id>" "<folder full name>";` (needs `fileinto`, `mailboxid`). The id survives a rename. The name is used when the id is gone; add `:create` to make the folder then (needs `mailbox`). |
| Copy to folder | `fileinto :copy :mailboxid "<id>" "<name>";` (needs `copy`) |
| Mark as read | `addflag "\\Seen";` before the `fileinto` or `keep`, or `:flags ["\\Seen"]` on it (needs `imap4flags`) |
| Flag / keyword | `addflag "\\Flagged";` / `addflag "$label";` |
| Add label | `addflag "label/<id>";` with the label's `keyword` from `Label/get` (needs `imap4flags`), before the `fileinto` or `keep` |
| Remove label | `removeflag "label/<id>";` (needs `imap4flags`): takes off a label an earlier rule of the script added, before the `fileinto` or `keep` |
| Delete | `discard;` |
| Forward a copy (same organisation) | `redirect :copy "colleague@example.com";` (needs `copy`) |
| Forward (no copy kept) | `redirect "colleague@example.com";` |
| Stop processing more rules | `stop;` |

The folder name in `fileinto` is the full name with `/` between levels (`Projects/2026`), as IMAP shows it. `INBOX` means the Inbox.

**Labels in rules** (#1157, slice S4 of the labels plan). A label is the keyword `label/<id>` (see [Labels](#labels)), so the rule names the label's id, never its name: a rename changes nothing in the script, and the webmail shows the name from the list. `addflag`, `removeflag` and `setflag` change the script's current flags, which every later `keep` and `fileinto` of the message takes, so the order matters: the label actions go before the filing. Mail arrives without labels, so `removeflag` removes what an earlier rule of the same script added. A `fileinto` or `keep` with `:flags` takes those flags instead of the current ones, so the webmail lists the labels in `:flags` too when it writes one. The server does not check a label id against the list: a rule naming a label that was destroyed still puts its keyword on the mail, so the webmail takes a destroyed label's actions out of its rules when it saves them.

**Archive a sender's mail** (#1306, slice S4 of the manage subscriptions plan). The follow-up "archive this sender's future mail" after an unsubscribe is one rule of the webmail's script, with the address and the Archive id that `Subscription/archive` answers (`sender`, `archiveMailboxId`; docs/MAILSERVER.md, "Manage subscriptions"):

```sieve
# rule: Archive shop@example.com (subscriptions)
if address :is "from" "shop@example.com" { fileinto :mailboxid "<archiveMailboxId>" "Archive"; stop; }
```

It is the same test as `Subscription/archive` uses for the mail already there, so old and new mail get the same answer. The undo is saving the script without the rule. Only when `rulesApply` is true: a linked account's new mail does not go through the rules.

An example the webmail would write for two rules:

```sieve
require ["fileinto", "mailboxid", "imap4flags", "copy", "body", "mime"];

# Mailkern webmail rules v1
# rule: Invoices
if allof (address :domain :is "from" "billing.example.net",
          header :mime :anychild :contains "content-disposition" "attachment") {
  addflag "$invoice";
  fileinto :mailboxid "f0b8e0c3e9a8d4a1b9f0f0e1d2c3b4a59" "Bills";
  stop;
}
# rule: Newsletters
if header :contains "list-id" "news.example.org" {
  fileinto :flags ["\\Seen"] :mailboxid "f6c3a0e1b2d34c5e8f9a0b1c2d3e4f5a6" "Newsletters";
}
```

The webmail can keep its rule structure in comments (as above), or in a structure of its own, and regenerate the script on each save. The server does not read the comments.

## Where it is kept, and the audit

- The scripts are in the mailbox's `settings/sieve.json` in the mail store, next to `identities.json`. `mk-admin backup` and restore carry them with the mailbox. No database change.
- Each change is logged by mk-mail as `jmap sieve script created`, `updated`, `destroyed`, `activated` or `deactivated`, with the account, the tenant and the script's id, never its text.
- At delivery, the log has `mail rules applied` (with the actions taken), `message discarded by a mail rule`, `message forwarded by a mail rule`, and a line for each fallback to the Inbox with its reason.

## The vacation response

Work item #836 (part 3 of #794). mk-mail offers RFC 8621's **VacationResponse**, capability `urn:ietf:params:jmap:vacationresponse`. While it is on, the sender of a message the account receives gets one automatic reply.

### The capability

In the session, `capabilities` and the account's `accountCapabilities` both have `urn:ietf:params:jmap:vacationresponse` with an empty object, and `primaryAccounts` names the account. Put `urn:ietf:params:jmap:vacationresponse` in `using` to call the methods.

### The object

Each account has exactly one VacationResponse, id `singleton`.

| Property | Type | Here |
|---|---|---|
| `id` | `String` | Always `"singleton"`. |
| `isEnabled` | `Boolean` | On or off. Off at first. |
| `fromDate` | `UTCDate\|null` | The first moment it answers (included). `null`: from now. |
| `toDate` | `UTCDate\|null` | The moment it stops (excluded). `null`: until switched off. Must be after `fromDate` when both are set. |
| `subject` | `String\|null` | The reply's subject, one line, at most 998 bytes. `null` or empty: `Auto: ` and the subject of the message answered. |
| `textBody` | `String\|null` | The plain text, at most 64 KiB. `null` with an `htmlBody`: made from the HTML (line breaks for paragraphs, list items and `br`, tags dropped). |
| `htmlBody` | `String\|null` | The HTML, at most 64 KiB. With it the reply is `multipart/alternative` (text and HTML). No active content: the same check as `htmlSignature` (no script, frame, object, embed, applet, form, meta, link or base element, no event handler attribute, no `javascript:`, `vbscript:` or `data:text/html` URL, also when encoded). The server does not rewrite it. The webmail should edit and show it through its own sanitiser, as it does signatures. |

A UTCDate is `YYYY-MM-DDTHH:MM:SSZ` (RFC 3339 in UTC, `Z` required). The dates are compared with the server's clock when each message is delivered. The webmail turns the user's local dates (for example "from Monday 00:00 to Friday 18:00 in the user's time zone") into UTC.

### The methods

| Method | What it does here |
|---|---|
| `VacationResponse/get` | Standard `/get`. `ids: null` or `["singleton"]` give the object; any other id is in `notFound`. `properties` picks properties. |
| `VacationResponse/set` | Standard `/set`, **update only**: `{"update": {"singleton": {...}}}` with any of the properties above (a JMAP patch of top-level properties). `ifInState` is honoured. |

The state is a number that counts the changes (`"0"` before the first). An update that changes nothing keeps the state. There is no `/changes`: RFC 8621 defines none; get the object again when the state moves. Push: `VacationResponse` is a type of the event source and of push subscriptions.

### Errors a client must handle

| SetError | When |
|---|---|
| `singleton` | A `create`, or a `destroy` of `singleton`. Switch it off with `isEnabled: false` instead. |
| `notFound` | An update or destroy of any id other than `singleton`. |
| `tooLarge` | `subject` over 998 bytes, `textBody` or `htmlBody` over 64 KiB (`properties` names it). |
| `invalidProperties` | A wrong type (`isEnabled` not `true`/`false`, a date that is not a UTCDate), a `subject` with a line break, text that is not valid UTF-8 or has a NUL, an `htmlBody` with active content, `toDate` not after `fromDate`, `id` other than `singleton`, an unknown property. One refused property refuses the whole update; nothing is stored. |

An example: switch it on for the Christmas holiday, with a subject and both bodies.

```json
["VacationResponse/set", {
  "accountId": "<account id>",
  "update": {"singleton": {
    "isEnabled": true,
    "fromDate": "2026-12-23T00:00:00Z",
    "toDate": "2027-01-04T07:00:00Z",
    "subject": "Out of the office until 4 January",
    "textBody": "I am away until 4 January and read mail then.\nFor anything urgent, write to office@example.com.",
    "htmlBody": "<p>I am away until 4 January and read mail then.</p><p>For anything urgent, write to <a href=\"mailto:office@example.com\">office@example.com</a>.</p>"
  }}
}, "v1"]
```

And off again: `{"update": {"singleton": {"isEnabled": false}}}`. The texts and dates stay for next time.

### Who gets a reply

The delivery answers a message filed into the account while the response is on (`isEnabled`, and now between `fromDate` and `toDate`), when all of these hold (RFC 3834, and the advice of RFC 5230, section 4):

- The spam filter accepted it. Mail put in Junk or quarantined gets no reply.
- The account's mail rules kept it (filed it anywhere). A message a rule discards gets no reply. A copy another mailbox's rule forwarded into the account gets none either: only mail addressed to the account itself.
- The envelope sender, where the reply goes, is authenticated: a mailbox of this server that logged in to send, or an SPF pass for the envelope sender. A DMARC pass alone does not count: it vouches for the From domain (often through a DKIM signature), not for the envelope sender, so it could point the reply at a stranger. A forged sender never receives a reply (no backscatter).
- The envelope sender is not the null sender, not the account itself, and not a system or no-reply address (`mailer-daemon`, `postmaster`, `listserv`, `majordomo`, `noreply`, `no-reply`, `donotreply`, `do-not-reply`, `bounce(s)`, and `owner-…`, `…-request`, `…-owner`, `…-bounces`, `bounce(s)-…`, `noreply-…`, `no-reply-…`, `…-noreply`).
- It is not automatic or list mail: no `Auto-Submitted` other than `no`, no `Precedence: bulk`, `list` or `junk`, no `List-Id`, `List-Unsubscribe`, `List-Post`, `List-Help`, `List-Owner`, `List-Subscribe` or `List-Archive`, no `X-Auto-Response-Suppress` with `All`, `OOF` or `AutoReply`, and not a delivery or read report (`multipart/report`).
- The address the message came to is named in its `To`, `Cc`, `Bcc` or `Resent-` fields (ignoring a `+tag`). Mail that reached the account through a list or an alias that hides it gets no reply.
- The sender has not had a reply in the last **7 days** under the same response. Any change to the response (a new text, new dates, switching it off and on) starts afresh, so everyone gets the new text once. At most 2000 senders are remembered per period; the oldest are forgotten first.

### The reply

- From and envelope sender: the address the message came to, without a `+tag` (the account's own address or one of its aliases). To and envelope recipient: the message's envelope sender (its `Return-Path`).
- Fields: `Subject` (as above), `In-Reply-To` and `References` to the message, `Auto-Submitted: auto-replied (vacation)` and `X-Auto-Response-Suppress: All`, so other systems do not answer it back. UTF-8, quoted-printable.
- **It goes out through the account's own sending path, as any mail it sends**, from JMAP or by SMTP submission: a reply to a mailbox of this server goes through the spool and its delivery, and a reply to another domain goes to the control plane's sending path, where the mailbox's send limits, its sending pause, the suppressions and the tenant's sending connection apply. Without the control plane (the mailbox file set-up) a reply to another domain is refused and logged. This work switches on no new sending to outside: a vacation reply is exactly as able to leave the server as a message the user sends.
- The envelope sender is the account's address, not the null sender RFC 3834 suggests, because the sending path accepts only the mailbox's own addresses. `Auto-Submitted` carries the loop protection instead.
- A reply is claimed before it is sent: a delivery repeated after a crash sends no second reply (at most one, never two). At most 8 replies are sent at once; one beyond that is dropped and logged rather than holding up the delivery.

### Where it is kept, and the audit

- The response is in the mailbox's `settings/vacation.json`, and the senders answered in `settings/vacation-replies.json` (written only by the delivery), next to `sieve.json`. `mk-admin backup` and restore carry both with the mailbox. No database change.
- Each change is logged by mk-mail as `jmap vacation response updated`, with the account, the tenant, `enabled` and the names of the properties changed, never their text.
- At delivery, the log has `vacation reply handed to the sending path`, then `vacation reply sent` (with the reply's trace id), `vacation reply refused` (with the SMTP reply) or `vacation reply not sent`; or `no vacation reply` with the reason (for example `the sender is not authenticated`, `list mail (List-Id)`, `the sender had a reply in this period`). No line names an address or quotes the text.

## Labels

Work item #1197, slice S0 of the labels plan (#1157). A label is a **keyword on the message**, so a message carries any number of them and stays in its folder; the account keeps the **list** of its labels, with a name, a colour and an order, so every device shows the same labels. Capability `urn:mailkern:params:jmap:labels`. The code: `mailserver/internal/labels` and `mailserver/internal/jmapd/labels.go`.

### The capability

In the session, `capabilities` has `urn:mailkern:params:jmap:labels` with an empty object, and it is a primary account's capability. Each account that has a list (the session's own and each shared mailbox) has in `accountCapabilities`:

| Property | Value |
|---|---|
| `palette` | The colours, in the order to offer them: `gray`, `red`, `orange`, `yellow`, `lime`, `green`, `teal`, `cyan`, `blue`, `indigo`, `purple`, `pink`. The webmail maps each name to its own shade. |
| `maxLabels` | 200: the most labels an account has. |
| `maxNameLength` | 128: the most characters in a name. |
| `keywordPrefix` | `label/`: every label's keyword starts with it. |
| `mayChange` | Whether this session may change the list. |

A linked account's mail has no list of its own and no capability.

### The object

| Property | Type | |
|---|---|---|
| `id` | `Id` | Server-set, immutable: 8 lower-case letters and digits. |
| `keyword` | `String` | Server-set, immutable: `label/` and the id. **This is what the message carries**, set and removed with `Email/set` (`keywords/label~1<id>`) and found with `hasKeyword`. |
| `name` | `String` | Any text of 1 to 128 characters without control characters or line breaks, for example `Customers/Æble Co`. A `/` nests a label under a parent (`Customers/Acme` under `Customers`); no part between `/` is empty or begins or ends with a space. Two labels never have the same name, compared without case. The parent need not be a label of its own. |
| `color` | `String` | One of `palette`; default `gray`. |
| `sortOrder` | `UnsignedInt` | Default 0. `/get` lists the labels by `sortOrder`, then by name without case. |

The message carries the id, not the name, so **renaming a label changes only the list**, never a message or a rule. Another mail program that shows keywords shows `label/<id>`.

### The methods

| Method | |
|---|---|
| `Label/get` | Standard `/get`. `ids: null` gives every label, in order. `properties` picks properties. |
| `Label/set` | Standard `/set`: `create`, `update` (a patch of `name`, `color`, `sortOrder`; `id` and `keyword` only with their current value) and `destroy`. Creation ids (`#c`) work in later calls. `ifInState` is honoured. |

The state is a number that counts the changes (`"0"` before the first); one `/set` that changes anything moves it by one. There is no `/changes`: the list is small, so get it again when the state moves. Push: `Label` is a type of the event source and of push subscriptions, for the own account and each shared one.

**Destroying a label takes it off the list only**: the keyword stays on the mail that has it. To remove it from the mail too, find the mail with `Email/query` and `hasKeyword`, then remove the keyword with `Email/set`.

### Labelling a sender's mail

Work item #1157, slice S5: "Label all mail from this address (or domain)". New mail gets the label from a rule (`addflag`, see [Labels in rules](#the-script-the-webmail-writes)). The mail the account has already is labelled by the server in the background:

| Method | |
|---|---|
| `Label/applyToSender` | Arguments: `accountId`, `labelId` (an id of the list, or `#c` from a `Label/set` earlier in the request), **one** of `from` (an address) or `domain`, and `onlyCount` (default `false`). With `onlyCount: true` it answers `found` (the messages from the sender) and `toLabel` (those of them without the label), for the count and the confirm. Without it, it starts the run and answers `run` (below) at once. |
| `Label/applyToSenderStatus` | Argument: `accountId`. Answers `run`: the account's run while it goes, or the last one, or `null` (none since mk-mail started). |

`run` has `labelId`, `from` or `domain`, `running`, `found` (`null` while the mail is still being looked through), `labelled`, `alreadyLabelled`, `failed`, `started` and `ended` (UTCDates; `ended` is `null` while it runs). Ask `Label/applyToSenderStatus` every second or two for a progress bar; the labelled mail also moves the `Email` state, so the pushed changes show the labels as they come.

Which mail (the owner's answer of 2026-12-16):

- **Every folder but Junk and Trash** (by their roles). In a shared account, only the folders where the session may read and set keywords (`w`).
- **From the sender**: one of the addresses in the message's `From` field is the address, compared without case, or its domain is the domain, exactly (`example.com` does not take `mail.example.com`). This is the same test as the rule's `address :is "from"` and `address :domain :is "from"`, so old mail and new mail get the same answer. A display name that looks like an address does not count.
- **This account only.** A linked account's mail is not labelled (`accountNotFound`), because its new mail does not go through the rules either.

A message that has the label is left as it is, so **running it again changes nothing**. The run adds the label one message at a time and keeps every other keyword and flag, also one changed meanwhile, so the mailbox can be used as normal while it runs. A message moved or removed during the run is skipped. One that cannot take another keyword (32 on a message, 256 in a folder) counts in `failed`. A run is not resumed after mk-mail restarts: start it again to finish it.

| Error | When |
|---|---|
| `invalidArguments` | No `labelId`, or not a label of the account; `from` and `domain` both or neither; a `from` that is not one address, or a `domain` with an `@`, a space or a leading or trailing dot. |
| `forbidden` | A shared account where the session may not change the labels. |
| `runInProgress` | The account has a run going already: wait for it to end. |
| `accountNotFound` | Not an account with a label list (a linked account's mail, an unknown id). |

The log has `jmap labels: labelling a sender's mail` and `jmap labels: a sender's mail labelled`, with the account, the owner, the tenant and the counts. It never has the address, the domain or the label's name.

### Errors a client must handle

| SetError | When |
|---|---|
| `invalidProperties` | A name, colour or sortOrder that is not valid, `null`, an unknown property, a changed `id` or `keyword`, or a create without a name. `properties` names the property. |
| `alreadyExists` | Another label has the name (without case); `existingId` is its id. |
| `overQuota` | The account has 200 labels already. |
| `tooLarge` | The list would be over 64 KiB. |
| `forbidden` | A shared account where the session may not change the list. |
| `notFound` | An update or destroy of an id the list does not have. |

### Shared mailboxes

A shared mailbox has its own list; a label is never shared between mailboxes. Every session that sees the shared account reads its list. Changing it needs the right to set keywords (`w`, RFC 4314) on at least one of its folders, the same right that lets the session put the label on a message there; `mayChange` says whether the session has it.

### Where it is kept, and the audit

- The list is in the mailbox's `settings/labels.json`, next to `vacation.json`. `mk-admin backup` and restore carry it with the mailbox. No database change.
- Each change is logged by mk-mail as `jmap labels updated`, with the account, the owner, the tenant and how many labels were created, updated and destroyed, never a name.

## Domain icons

Work item #1481, slice S3 of the plan "Mailkern: domain icons from logo.dev" (#1425). mk-mail's lookups (S2, #1480) store the icons once per logo.dev account (#1498): in the tenant's own `icons/` directory for a tenant with its own key, in the shared `icons/shared` for the tenants on the platform operator's key. This capability serves them to the webmail. The browser never calls logo.dev. The code: `mailserver/internal/jmapd/domainicons.go`.

- **When it is offered:** while the tenant holds at least one icon (the owner's answer to question 1821, plan decision 5). Turning the setting off or removing the key keeps the stored icons shown. A tenant without any has no capability, and the webmail shows initials without asking. mk-mail reads whether a tenant holds icons at most once a minute.
- **In the session:** `capabilities` and the own account's `accountCapabilities` have `urn:mailkern:params:jmap:domainicons` with an empty object. `primaryAccounts` names the session's own account. A shared mailbox never has it: the icons are the tenant's, not a mailbox's.
- **`DomainIcon/get`** takes `{accountId, domains}`, at most `maxObjectsInGet` domains (`requestTooLarge`). It answers `{accountId, list: [{domain, blobId}]}`, with each domain asked for once, as it was asked. A domain is matched the way the lookups store it: in lower case and cut to its registrable part, so `mail.example.com` gets `example.com`'s icon. `blobId` is `null` for a domain with no icon, and for anything that is not a plain domain name. Only the session's own account works: a shared account gets `accountNotSupportedByMethod`, any other `accountNotFound`.
- **The download:** the blob id (`I` and the icon's store key) goes through the session's `downloadUrl`, with the own account only. The icon is always sent as `image/png`, with `X-Content-Type-Options: nosniff`, the download's sandbox policy and `Cache-Control: private, max-age=86400`, so the browser keeps it for a day. Because it may be stored, it never carries `Set-Cookie`: an app's session cookie is renewed by its other requests. A file that is not a PNG is never served.
- **Tenants stay apart:** the icons are read only from the session's own tenant. Another tenant's icon is `null` in `DomainIcon/get`, and its blob id is 404, even when the key is known.
- **The privacy rule of #1498:** a tenant on the platform operator's logo.dev key keeps its icons in a store it shares with every other tenant on that key (`icons/shared`). So only the domains of the tenant's own references are answered and downloaded: those of its own mail and contacts, as the lookups gathered them, with an icon found (`domainicons.Served`, read from the tenant's own `state.json` only). Any other domain is `null` and its blob id 404, without the store being read, so neither the answer nor its time shows what another tenant gets mail from. The same rule holds for a tenant on its own key. The capability is offered while the tenant is served at least one icon.

## Identities for a shared mailbox

Work item #968, after M8.2d (#943, [MAILSERVER.md](MAILSERVER.md) "M8.2d status"). `Identity/get` lists the account's own address and aliases, a linked account's address, and one Identity per mailbox the user may send as (a shared mailbox the user is a member of, or a mailbox that grants "p" on its Inbox). The list is the same in every account of the session that has the submission capability. Two vendor properties tell the delegated ones apart, so the From picker can group them ("Shared mailboxes") and label them. The code: `mailserver/internal/jmapd/sendas.go`.

| Property | Value |
|---|---|
| `mailkern:sendsFor` | The address of the mailbox this Identity sends for (its `email`, in lower case). `null` for the account's own address, its aliases and a linked account. |
| `mailkern:accountId` | That mailbox's `accountId` while it is an account of the session, so the client can put the draft there. `null` when the mailbox lets the user send but see no folder ("p" without "l"), and for the account's own identities. |

- Both are on every Identity, and both can be asked for in `properties`, like any other property.
- They are read-only. `Identity/set` accepts them only with the value they have; any other value is `invalidProperties`.
- There is no mode property. Sending as and sending on behalf of need the same right, and each message chooses: no `Sender` sends as the mailbox, a `Sender` with one of the user's own addresses sends on behalf of it.
- The Identity id's prefix (`d`) is not part of the contract. Read `mailkern:sendsFor`.
- `mailkern:accountId` follows the session's accounts. A change to it is a change of the session state, and not always of the Identity state, so after a session state change, read the identities again.

## What the webmail can build now

- **Rules** (Outlook's "Rules"): a rules list that writes one Sieve script with `SieveScript/set` and activates it; the Sieve for each condition and action is in [The script the webmail writes](#the-script-the-webmail-writes).
- **Automatic replies** (Outlook's "Automatic replies"): on/off, "only send during this time range" (`fromDate`/`toDate`), a subject, and the message in the HTML editor (`htmlBody`, with `textBody` made by the server or by the webmail).
- **Signatures**: `Identity/set` with `textSignature` and `htmlSignature` per identity, and the display name (`name`).
- **The label list** (#1189, the webmail's slice S1 of the labels plan): `Label/get` and `/set` for names, colours and order; the labels on the mail are keywords, with `Email/set` and `hasKeyword`.
- **Rules that add or remove a label** (S4): `addflag` / `removeflag` of the label's keyword in the rules script; see "Labels in rules".
- **Label an address** (S5): a rule for new mail, and `Label/applyToSender` for the mail there is, with the count first (`onlyCount`) and the progress from `Label/applyToSenderStatus`; see [Labelling a sender's mail](#labelling-a-senders-mail).
- **Archive a sender** (subscriptions S4): `Subscription/archive` for the mail there is (count, move, undo), and the rule in "Archive a sender's mail" for new mail.
- Each has a push type (`SieveScript`, `VacationResponse`, `Identity`, `Label`), so a second open webmail updates without polling.
