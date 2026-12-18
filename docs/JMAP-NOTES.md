# JMAP notes: Mailkern's notes capability

Work item #730. This is the specification of the `https://mailkern.com/jmap/notes` capability that mk-mail's JMAP server offers. The code is in `mailserver/internal/jmapd/notes.go`, and the note format is in `mailserver/applenote`.

## Why it is a Mailkern capability

On 2026-12-10 there was **no JMAP notes standard**:

- IANA's JMAP capabilities and data types registries had no notes entry. The registered capabilities were core, mail, submission, vacationresponse, mdn, smimeverify, blob, quota, sieve, principals (with owner and availability), contacts, calendars and webpush-vapid.
- None of the 61 JMAP Internet-Drafts listed by the IETF datatracker is about notes. The nearest are tasks (`draft-ietf-jmap-tasks`) and file nodes (`draft-ietf-jmap-filenode`).

RFC 8620, section 2, says the identifier of a vendor extension "MUST be a URL with a domain owned by the vendor". That rules out a URN. The capability is therefore the URL `https://mailkern.com/jmap/notes`. Nothing has to be served at that address. If this page is ever published there, that is the owner's step.

If a standard appears later, mk-mail can serve it beside this capability, over the same notes.

## One store

A note is a message in the folder `Notes`, or in a folder below it (`Notes/Work`), in Apple's IMAP notes format:

```
Date: <last changed>
From: <the account's address>
X-Uniform-Type-Identifier: com.apple.mail-note
Content-Type: text/html; charset=utf-8
Content-Transfer-Encoding: 7bit | quoted-printable
Mime-Version: 1.0
X-Universally-Unique-Identifier: <identifier, the same across edits>
X-Mail-Created-Date: <made>
Subject: <title: the first line>
Keywords: <categories, when the note has any>
Message-Id: <identifier@domain>

<html><head></head><body><div>first line</div><div>…</div></body></html>
```

The same note can be reached three ways:

- **Over IMAP**, the iPhone's and the Mac's Notes app read and write these messages directly. That is the Notes switch of an IMAP account or of the Apple profile.
- **Over JMAP with this capability**, a client sees each note as a `Note`.
- **Over JMAP without this capability**, a client sees the same messages as plain `Email` objects in the Notes mailbox.

- **Over an extension**, a phone sees each note as the extension serves it (work item #781, in the extension's docs).

No protocol keeps a copy of its own.

**Categories** (work item #781). An extension's notes may have categories, and Apple's format has no field for them. They are kept in the standard `Keywords` field of RFC 5322 (section 3.6.5): a comma-separated list, each category that is not plain ASCII written as an RFC 2047 encoded word. At most 50 categories of at most 255 bytes each, without control characters. The Notes app does not know the field, so a note it edits loses its categories.

Two things decide whether a message is a note:

- **The type header.** A message in the Notes folders without `X-Uniform-Type-Identifier: com.apple.mail-note` is plain mail, not a note. A message with the type header in another folder is not a note either.
- **The identifier.** The Notes app never changes a message: an edit appends the new version under the same identifier and expunges the old one. Until the expunge, both versions can be there. The one with the later `Date` counts; when the dates are equal, the later received date, then the higher UID, decides.

These parts are **not verified on a device:**

- **The format** comes from documented captures and open implementations, not from a device of ours.
- **Attachments.** Apple writes notes with attachments as multipart messages, and their exact structure is not documented. JMAP therefore reads attachments but does not write them.
- **Note folders.** It is not checked whether every version of the Notes app shows folders below `Notes` as note folders.

## The capability

In the session, `capabilities` holds `https://mailkern.com/jmap/notes: {}`. The account's `accountCapabilities` holds:

| Property | Value |
|---|---|
| `maxSizeNoteHtml` | 1048576: the largest HTML body Note/set writes, in bytes |
| `maxSizeNoteTitle` | 900: the longest title, in bytes |
| `notesFolder` | `"Notes"` |
| `mayCreateAttachments` | `false` |
| `noteQuerySortOptions` | `["updated", "created", "title"]` |

`primaryAccounts` names the mailbox's account. The methods are available only when a request lists the capability in `using`.

## The Note object

| Property | Type | Set by | Meaning |
|---|---|---|---|
| `id` | Id | server | `n` followed by 24 hex digits, from the identifier. It is the same after every edit, through any protocol, and after a restart. A note message without an identifier gets an id from its message, kept while that message lasts. |
| `uid` | String or null | create only | `X-Universally-Unique-Identifier`. A create may give one (1 to 128 letters, digits, `-`, `_`, `.`); otherwise the server makes an upper-case UUID, as Apple writes them. |
| `mailboxId` | Id | client | The Mailbox the note is in: `Notes` or a folder below it. There is no other folder model. The default is `Notes`, made if it is missing. |
| `title` | String | client | The Subject. If a create gives none, it is the first line of the text. While the title equals the first line, it follows the first line on an edit, as in the Notes app. |
| `html` | String | client | The note's HTML document as stored. A fragment given to Note/set is wrapped in `<html><head></head><body>…</body></html>`. |
| `text` | String | client (write) | A plain-text projection of `html`: one line per block and per `<br>`, no tags, entities decoded. A Note/set may give `text` instead of `html`; each line then becomes a `<div>`. |
| `categories` | String[] | client | The `Keywords` field (above); `[]` for none. Trimmed, empty ones and repeats dropped. Given alone in an update, it writes a new version; the same list again writes nothing. |
| `isTruncated` | Boolean | server | `html` was cut at 4 MiB when it was read. |
| `created` | UTCDate | server | `X-Mail-Created-Date`. |
| `updated` | UTCDate | server | `Date`. |
| `size` | UnsignedInt | server | The size of the message. |
| `emailId`, `blobId` | Id | server | The message that holds the current version. They change with every edit. |
| `attachments` | EmailBodyPart[] | server | The other parts (`partId`, `blobId`, `size`, `name`, `type`, `disposition`, `cid`). They can be downloaded by `blobId`. |

## Methods

The methods are the standard ones of RFC 8620, section 5.

- **`Note/get`**. With `ids` null, it returns every note. `properties` limits what is returned (`id` is always included). The result has `state` and `notFound` as usual.
- **`Note/changes`**. It returns the notes created, updated (new content or a move) and destroyed since a state. With `maxChanges`, it pages, and each page gets a state of its own. A state the server no longer remembers gives `cannotCalculateChanges`. The server keeps the note lists of the last 16 states per account, in memory, so a state from before a restart is also unknown.
- **`Note/query`**.
  - **Filters.** A FilterCondition can use:
    - `inMailbox` (a Mailbox id)
    - `text` (in the title or the text, ignoring case)
    - `title`
    - `after` and `before` (on `updated`)

    The operators AND, OR and NOT are supported. Anything else gives `unsupportedFilter`.
  - **Sorting.** Sorts are on `updated`, `created` and `title`, without collations. The default is `updated`, latest first. Ties go by id.
  - **Paging** works with `position`, `anchor`, `anchorOffset`, `limit` (at most 1000) and `calculateTotal`. `canCalculateChanges` is true.
- **`Note/queryChanges`**. `removed` holds every note destroyed or changed since the query state. `added` holds every note created or changed that the query now holds, with its index. RFC 8620, section 5.6, allows these extra removals. `upToId` is ignored. If the changes exceed `maxChanges`, the answer is `tooManyChanges`; an unknown state gives `cannotCalculateChanges`.
- **`Note/set`**.
  - **Create** takes `title`, `html` or `text` (not both), `categories`, `mailboxId` and `uid`. Errors:
    - `alreadyExists` with `existingId` when the uid is taken.
    - `tooLarge` when the HTML is larger than `maxSizeNoteHtml`.
    - `invalidProperties` for a property the server sets, an unknown property, a title with a line break or longer than the limit, categories past their limits, or a `mailboxId` outside the Notes folders.
  - **Update** takes `title`, `html` or `text`, `categories`, and `mailboxId`. An edit of the text keeps the categories.
    - **A move** (`mailboxId` alone) moves the message and keeps `emailId`.
    - **A content edit** writes a new version under the same identifier, with the creation date and flags kept, and expunges every older version. The id stays the same; `emailId`, `blobId`, `size` and `updated` change and are returned.
    - **What cannot be edited.** A note with attachments, one larger than the read limit, or one without a usable identifier cannot be edited here (`forbidden`). Its attachments would be lost.
  - **Destroy** expunges every version of the note.
  - `ifInState` is checked against the Note state.

## State and push

The Note state is a digest of every note's id, its current message and its folder, so it changes only when a note changes. Mail outside the notes leaves it as it is. `Note` is a type of the event source (`/jmap/eventsource?types=Note`, or `*`), and the client receives a StateChange when the state changes.

## The control plane

The admin screens, the `/v1` API and MCP read the same notes, read only, through mk-mail's internal calls `/internal/v1/notes/list` and `/get` (work item #741; `jmapd/notesread.go`). The ids are the Note ids above. A note is given there as its plain-text projection, never as HTML, and only to the tenant's owners or a key that holds `notes:read`. These calls do not need the JMAP listener.

## Sharing

A note belongs to its mailbox's account, like the mailbox's mail. There is no sharing of mailboxes yet, so there is none for notes.

## Tests

- `applenote/applenote_test.go`: the exact bytes of a note, quoted-printable and RFC 2047 for text that is not ASCII, the refusals (a header injection among them), the text projection, the categories in `Keywords` (`TestCategories`), and the fuzz targets `FuzzBuild`, `FuzzText` and `FuzzCategories`.
- `internal/jmapd/notes_test.go`, `TestNoteCategories`: categories on create and update, kept by an edit, read from a field another client folded and quoted, refused past the limits.
- The extension's own tests take one note through it, IMAP and JMAP in every direction (#781).
- `internal/jmapd/notes_test.go`:
  - The session and the response schema of every method.
  - A note written over IMAP, read as a Note and as an Email.
  - A note written over JMAP, checked byte for byte against the message the Notes app writes.
  - Edit, move, destroy, and the Notes app's own edit with two versions present.
  - Attachments, changes with paging, query and queryChanges, push, and the limits.
- `internal/jmapd/fuzz_notes_test.go`: `FuzzNoteMessage` (any message in Notes) and `FuzzNoteRoundTrip` (any title and HTML, created and read back).
- `internal/imapd/notes_test.go`: `TestNotesWrittenByJMAP`, where notes written by JMAP are found and served byte for byte over IMAP and then edited the Notes app's way.
