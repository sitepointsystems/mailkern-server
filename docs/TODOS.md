# Todos: the contract

Work item #1079, slice T0 of the todo plan (#1078). This is the contract of the todo module: the data model, the views, the comments, the JMAP capability for the webmail, the `/v1` API and MCP tools, the scopes and the limits. The webmail can build its client and a stub from this page alone.

**The store (T1), the `/v1` API with its MCP tools (T2) and JMAP (T3) are built.** An owner or a key can use the todos, and so can a JMAP client signed in to the mailbox. The webmail has no screens for them yet. The slices that build it:

| Slice | Work item | What | |
|---|---|---|---|
| T1 | #1080 | The store in mk-mail: todos, views, tags, comments, and the [internal calls](#as-built-the-store) | Built |
| T2 | #1081 | The `/v1` API, the MCP tools, the scopes, the audit ([as built](#as-built-the-api-and-mcp)) | Built |
| T3 | #1082 | JMAP: the capability, its methods, the changes and push ([as built](#as-built-jmap)) | Built |
| T4 | #1083 | The screens in the webmail | |

A slice that has to deviate from this page changes this page in the same pull request.

Contents: [One store](#one-store), [The todo](#the-todo), [The views](#the-views), [Subtasks](#subtasks), [Comments](#comments), [JMAP](#jmap), [The API and MCP](#the-api-and-mcp), [Scopes](#scopes), [Limits](#limits), [As built: the store](#as-built-the-store), [As built: the API and MCP](#as-built-the-api-and-mcp), [As built: JMAP](#as-built-jmap), [Not in v1](#not-in-v1).

## One store

A todo is a VTODO object (RFC 5545) in the mailbox's calendar storage, the one CalDAV serves and an extension may read and write (`mailserver/internal/caldav/tasks.go`). There is no second copy. A todo made in the webmail is the to-do a CalDAV program or a phone over an extension shows, and the other way round. What Thunderbird keeps is [checked](#checked-in-thunderbird); an iPhone's Reminders is not checked yet.

- **Which todos are read:** every VTODO of the mailbox's calendars, whichever calendar a program put it in. The scheduling inbox is left out.
- **Where a new todo goes:** into the mailbox's task list, the first calendar that takes to-dos only. When there is none, one named `Tasks` is made on first use. A subtask goes into its parent's calendar.
- **Task lists are not shown.** Grouping is by tag only, so neither the API nor JMAP names the calendar of a todo.
- **A write is a merge.** Only the fields given are changed. Whatever else the VTODO holds stays: alarms, X- properties, other relations, attachments, a recurrence rule.
- **Nothing is sent.** A to-do with attendees is not scheduled from here.

## The todo

The names are JMAP's. The API has the same fields in snake_case (see [The API and MCP](#the-api-and-mcp)).

| Property | Type | Set by | VTODO | Meaning |
|---|---|---|---|---|
| `id` | Id | server | (the store's id) | Opaque. The same across edits by any protocol, and after a restart. It is the id an extension's items carry. |
| `uid` | String | create only | UID | A create may give one; otherwise the server makes a UUID. |
| `title` | String | client | SUMMARY | One line. A create needs one that is not blank. A to-do another program made without one has `""`. |
| `description` | String | client | DESCRIPTION | Plain text with `\n` line breaks; `""` for none. Never HTML: show it as text. |
| `priority` | String | client | PRIORITY | `high`, `medium`, `low` or `none` (the default). |
| `due` | String or null | client | DUE | The deadline: a date, or a moment (below). |
| `tags` | String[] | client | CATEGORIES | The groups. `[]` for none. |
| `parentId` | Id or null | client | RELATED-TO | The todo this one is a subtask of. |
| `done` | Boolean | client | STATUS, COMPLETED | `false` by default. |
| `completed` | UTCDate or null | server | COMPLETED | When it was done; null while open, and for a done to-do whose program gave no time. |
| `created` | UTCDate or null | server | CREATED | Set when the server makes the todo. Null when another program made it without CREATED. |
| `updated` | UTCDate | server | (the store's time) | The last write of the to-do, by any protocol. A comment does not change it. |
| `isRecurring` | Boolean | server | RRULE, RDATE | It repeats. Such a todo is shown and not edited (below). |
| `subtaskCount`, `openSubtaskCount` | UnsignedInt | server | | Its direct subtasks, and those not done. |
| `commentCount` | UnsignedInt | server | | Its comments. |
| `lastCommentAt` | UTCDate or null | server | | When the newest comment was made; null for none. An edit does not change it. With it a client can mark a todo whose comments were not opened since. |
| `reminders` | UTCDate[] | client | VALARM | The moments it rings at, the earliest first. `[]` for none ([below](#reminders)). |

### Deadline

`due` has three forms:

| Form | Example | VTODO | Meaning |
|---|---|---|---|
| A date | `2026-12-14` | `DUE;VALUE=DATE:20261214` | Due on that day, wherever the person is |
| A moment | `2026-12-14T14:00:00Z` | `DUE:20261214T140000Z` | Due at that instant; the client shows it in the person's zone |
| A wall time, read only | `2026-12-14T14:00:00` | `DUE:20261214T140000` | A floating time another program wrote: that time in whatever zone the person is in |

- A DUE with a time zone (TZID) is read as the moment it stands for.
- A client writes a date or a moment, with whole seconds. It turns the person's local time into UTC itself.
- The same value as the one read changes nothing, so the to-do's own form and zone stay as they were.
- `null` removes the deadline.
- RFC 5545 wants the start (DTSTART) and the deadline to be of one type, with the start not after the deadline. The start is not shown here, so the server keeps that rule when a deadline changes: it gives the start the same type, and moves a start that would be later to the deadline. Without a deadline, a start that was equal to it goes too.
- A to-do that has a DURATION in place of a DUE reads as `due: null`, as over a phone protocol. Setting `due` replaces the DURATION.

### Priority

| `priority` | Written as | Read from |
|---|---|---|
| `high` | 1 | 1 to 4 |
| `medium` | 5 | 5 |
| `low` | 9 | 6 to 9 |
| `none` | 0 | 0, or no PRIORITY |

A phone protocol may have three levels, so `medium` and `none` are both "normal" on such a phone. Changing the importance there to normal leaves `none`.

### Done

A todo is done when its STATUS is COMPLETED or it has a COMPLETED time, the rule phone protocols use. A to-do another program marked CANCELLED is not done.

- Setting `done` to true writes `STATUS:COMPLETED`, `COMPLETED` (now) and `PERCENT-COMPLETE:100`.
- Setting it to false writes `STATUS:NEEDS-ACTION` and removes the other two.

### Tags

- Tags are trimmed; empty ones and repeats are dropped; the order is kept.
- They are compared exactly: `Work` and `work` are two tags.
- A tag exists while a todo has it. There is no tag object, so renaming or removing a tag is an update of each todo that has it.
- A subtask has tags of its own. It does not inherit its parent's.

### Reminders

`reminders` (work item #2271) are the moments a phone or a calendar program that syncs the to-do rings at. mk-mail rings for none itself.

- **A deadline alone is silent.** An iPhone rings for a to-do only when it has an alarm, so each reminder is stored as one: a VALARM with `ACTION:DISPLAY` and a `TRIGGER` that is a moment in UTC, the form an iPhone's Reminders writes itself.
- A client writes the whole list: at most `maxReminders` UTCDates with whole seconds. In an update `null` is `[]`.
- **They do not follow the deadline.** A client that moves `due` moves the reminders too, if they should. An alarm another program made relative to the deadline does follow it.
- An alarm relative to the start or the deadline reads as the moment it stands for. One relative to a date or a wall time has no moment: it is not in the list, and a change of the list leaves it.
- An alarm for a place (`X-APPLE-PROXIMITY`) and one with `ACTION:NONE` are neither shown nor changed.
- An alarm at a moment that stays in the list is left as it is, its sound included.
- **Over JMAP and the MCP of one mailbox only.** The `/v1` API and its MCP tools do not have `reminders` yet.

**Whether an iPhone rings for one: seen in others' reports, not tried here.** In [a report on Nextcloud Tasks](https://github.com/nextcloud/tasks/issues/1059) from 2020, the to-do an iPad made over CalDAV had such an alarm and rang, and one with only a DUE did not. The test on a real iPhone with this server is in [TEST-SHEET.md](TEST-SHEET.md).

### Recurring todos

A todo with `isRecurring: true` is shown with the fields of its main component. It can be commented on and deleted. Any other change is refused (`forbidden` over JMAP, 409 `recurring` in the API), completing it included. It is changed in the program that made it.

## The views

A view is a filter that the server computes in **the person's time zone**. The server does not know that zone, so every call that uses a view names it: `timeZone` over JMAP, `time_zone` in the API, an IANA name such as `Europe/Copenhagen`. The webmail sends the browser's zone. There is no default: a missing or unknown zone is an error.

"Today" is the calendar date in that zone at the moment of the call. The day of a deadline is:
- for a date, that date;
- for a moment, its calendar date in that zone;
- for a wall time, its own date.

| View (JMAP, API) | Holds |
|---|---|
| `today` | Open, the deadline's day is today or earlier. The overdue ones are part of it. |
| `overdue` | Open and overdue: a date before today, or a moment or wall time that has passed. A todo due today at 09:00 is overdue at 10:00. |
| `tomorrow` | Open, the deadline's day is tomorrow. |
| `coming` | Open, the deadline's day is after tomorrow. |
| `noDeadline`, `no_deadline` | Open, no deadline, not a subtask. |
| `open` | Open, not a subtask. This is the list under **All**. |
| `done` | Done, not a subtask. |

- **Days are calendar dates, never 24 hours,** so a day with a clock change is one day.
- **Subtasks.** One with a deadline of its own is in `today`, `overdue`, `tomorrow` or `coming` like any todo. One without is found under its parent only.
- **A completed todo** is in `done` only.
- **Order.** Every view but `done` is sorted by deadline, then priority (high first), then creation, then id. A date sorts as the end of its day, after the times of that day. No deadline comes last. This puts the overdue ones at the top of `today`. `done` is sorted by completion, the latest first.

The server gives no overdue flag over JMAP, since it changes with the clock and not with the todo. A client works it out from `due` by the rule above, or asks for the view `overdue`.

## Subtasks

A subtask is a todo of its own whose VTODO names its parent: `RELATED-TO:<the parent's UID>`, with RELTYPE PARENT or none (PARENT is the default).

- **One level is written.** `parentId` must name a todo of the same mailbox that is not a subtask itself, and a todo that has subtasks cannot become one.
- **More levels can be read.** Another program may nest deeper. `parentId` is then still the direct parent, and a client that shows one level lists them all under the topmost todo.
- **A parent that is not there** (deleted by another program, or a loop of parents) reads as `parentId: null`, so no todo is lost from the lists.
- **Completing a parent with open subtasks** is refused until the caller says what becomes of them: `complete` them too, or `leave` them open under it. The webmail asks the person first. `complete` is refused as `recurring`, with nothing changed, when one of the open ones is a recurring todo.
- **Deleting a parent with subtasks** is refused in the same way: `destroy` them too, or `leave` them, which makes each a todo without a parent.
- **`complete` and `destroy` reach every level** below the todo, when another program nested deeper.
- Reopening or completing a subtask never changes its parent.

## Comments

Comments are kept beside the todos in the mail server's store, not in the VTODO, because phone and calendar programs rewrite a VTODO and may drop what they do not know. CalDAV clients and extensions therefore do not see them. They are deleted with their todo, whichever protocol deletes it. A program that moves a to-do to another list deletes it there and makes a new one here, so its comments go too.

**They are not in `mk-admin backup` yet,** because the calendars they belong to are not: calendars, address books and so the todos themselves are left out of it ([OPERATIONS.md](OPERATIONS.md)). The comments are kept in the calendars' directory, so the slice that adds the calendars to the backup takes them along.

| Property | Type | Set by | Meaning |
|---|---|---|---|
| `id` | Id | server | Opaque |
| `todoId` | Id | create only | The todo it is on |
| `author` | `{kind, id, name}` | server | Who wrote it (below) |
| `isMine` | Boolean | server | The caller is the author, so may edit and delete it |
| `created` | UTCDate | server | With milliseconds |
| `edited` | UTCDate or null | server | The last edit; null when never edited |
| `text` | String | client | Plain text with `\n` line breaks, not blank. Show it as text. |

**The author** is taken from the login, never from the request:

| Who writes | `kind` | `id` | `name` |
|---|---|---|---|
| The person, over the mailbox's JMAP session | `person` | the mailbox's JMAP account id | the name of the mailbox's own Identity, or its address |
| A tenant owner signed in to the console or its API | `person` | the user's public id | the user's address |
| An API key, over the API or MCP | `key` | the key's public id | the key's label, such as `Nexus` |

`name` is the one at the time of writing. The same human has two authors when they write from the webmail and from the console.

Two cases follow the rules of the audit log:
- **A platform operator viewing as a user** writes as the operator (`id` is the operator's, `name` is "operator as user"). They cannot change the user's comments.
- **A key or a person of the managing tenant** in a child tenant has its own `id`, and the `name` "API key of the managing tenant" or "Member of the managing tenant".

**Who may change one:** only its author may edit or delete a comment, matched by `kind` and `id`. Nobody else may, the mailbox's person included. Deleting the todo deletes every comment on it.

**Comments since a moment.** A list can be limited to `since`: the comments made or edited at or after that moment, over all todos, the oldest change first (`edited`, or else `created`). To follow a conversation, keep the latest of those times and ask again with it. The moment itself is included so that nothing is missed, and a comment already seen is recognised by its `id` and `edited`. A deleted comment is not reported this way; over JMAP, `TodoComment/changes` tells it.

## JMAP

### Why it is a Mailkern capability

Checked on 2026-12-13: **there is no JMAP standard for tasks.**

- **IANA.** The JMAP registries hold no tasks capability and no Task data type. They do hold `urn:ietf:params:jmap:calendars`, which is why mk-mail serves calendars under the IETF's name.
- **No RFC.** There are two active Internet-Drafts, both named "JMAP for Task Lists":
  - `draft-ietf-jmap-tasks-07` (19 November 2026) is a document of the IETF's JMAP working group that has not been sent to the IESG. It asks for `urn:ietf:params:jmap:tasks`, which is not registered.
  - `draft-signes-jmap-tasklists-00` (18 November 2026) is an individual draft with the same abstract and outline.
- **JSCalendar's Task** (RFC 8984) is a standard, but it is a data format, not a JMAP data type with methods.
- **What the draft does not have.** Revision 07 has no comments (revision 06 had them, with checklists), no tag counts, and no views by the person's day. The module would need an extension of its own even on top of it.

So the rule of the notes ([JMAP-NOTES.md](JMAP-NOTES.md)) applies: a vendor extension is a URL on the vendor's domain (RFC 8620, section 2). The capability is **`https://mailkern.com/jmap/todos`**. Nothing has to be served at that address. If the draft becomes a standard, mk-mail can serve it beside this capability, over the same VTODO objects.

### The capability

In the session's `capabilities` it is `{}`. `primaryAccounts` names the mailbox's own account, and that account's `accountCapabilities` holds:

```json
{
  "maxTitleBytes": 1024,
  "maxDescriptionBytes": 65536,
  "maxTags": 50,
  "maxTagBytes": 255,
  "maxSubtasks": 200,
  "maxCommentBytes": 16384,
  "maxCommentsPerTodo": 1000,
  "maxReminders": 20,
  "views": ["open", "today", "overdue", "tomorrow", "coming", "noDeadline", "done"],
  "todoQuerySortOptions": ["due", "priority", "created", "updated", "completed", "title"]
}
```

- A request lists the capability in `using`, or its methods are `unknownMethod`.
- **Shared mailboxes and linked accounts have no todos.** Their accounts in the session do not have the capability, and a method called on one is `accountNotSupportedByMethod`.
- The capability is there when mk-mail serves calendars (its CalDAV storage is on). A client that does not find it hides its todo screens.

### Todo methods

All methods take `accountId` and are RFC 8620's standard ones (section 5) except `Todo/tags`.

**`Todo/get`.** `ids: null` returns every todo, or `requestTooLarge` when there are more than `maxObjectsInGet`. It is also `requestTooLarge` when the descriptions asked for are together more than 64 MiB, which only to-dos of another program can reach: ask for fewer. With `properties` omitted, all are returned.

**`Todo/changes`.** The todos created, updated and destroyed since a state, by any protocol. A todo is also updated when its subtask or comment counts change. A state from before a restart, or too old, is `cannotCalculateChanges`: get them again.

**`Todo/query`.**
- **Arguments:** the standard ones, and **`timeZone`** (required; `invalidArguments` when it is missing or unknown).
- **Filter conditions:**

  | Condition | Type | Matches |
  |---|---|---|
  | `view` | String | One of the [views](#the-views) |
  | `tag` | String | Has this tag, exactly |
  | `parentId` | Id or null | Is a subtask of it; `null`: is not a subtask |
  | `done` | Boolean | Done, or not |
  | `priority` | String | Has this priority |
  | `text` | String | The title, the description or a tag contains it, ignoring case |

  Several conditions in one object must all match. The operators AND, OR and NOT are supported. Anything else is `unsupportedFilter`.
- **Sort:** on the `todoQuerySortOptions`, without collations. Ascending `priority` is high first; todos without `due`, `completed` or `created` come last in either direction; ties go by id. Without `sort`, the order is the one of the views, and `done`'s when the filter's top level has `view: "done"`.
- **Paging:** `position`, `anchor`, `anchorOffset`, `limit` (at most 1000) and `calculateTotal`.
- `canCalculateChanges` is always `false`.

**`Todo/queryChanges`** always answers `cannotCalculateChanges`, since a view changes with the clock and without any todo changing. A client queries again when the Todo state changes, and when the person's day turns.

**`Todo/set`.**
- **Create:** `title` (required), `description`, `priority`, `due`, `tags`, `parentId`, `done`, `reminders`, `uid`. `parentId` may be a creation reference (`#k1`) to a todo of the same call, so a todo and its subtasks can be made at once.
- **Update:** the same without `uid`. `tags` is given whole. As in any PatchObject, `null` sets the default (`""`, `none`, `[]`, `false`, no deadline, no parent, no reminders; a title has none), and a property set by the server may be given with the value it has, so a client may send the whole object back.
- **Destroy:** the todo and its comments.
- **Two extra arguments** say what becomes of subtasks. They apply to the whole call:
  - `onCompleteSubtasks`: `"complete"` or `"leave"`
  - `onDestroySubtasks`: `"destroy"` or `"leave"`

  The rule looks at the call as a whole: a parent completed or destroyed together with all its (open) subtasks needs neither argument. Subtasks the server changes or destroys because of an argument are not listed in the response; they are in `Todo/changes`.
- **`ifInState`** is checked against the Todo state.
- **SetErrors**, besides RFC 8620's own (`notFound`, `invalidPatch`, `willDestroy`):

  | Type | When |
  |---|---|
  | `invalidProperties` | A value breaks the rules on this page, or the property is unknown or set by the server. `properties` names it. |
  | `alreadyExists`, with `existingId` | The `uid` is taken by another todo. One taken by an event is `invalidProperties`. |
  | `hasOpenSubtasks` | `done: true` on a todo with open subtasks, without `onCompleteSubtasks` |
  | `hasSubtasks` | A destroy of a todo with subtasks, without `onDestroySubtasks` |
  | `forbidden` | A change of a recurring todo, or of one the calendar storage does not take as another program left it |
  | `tooLarge` | The stored object would be larger than the calendar storage takes |
  | `overQuota` | The task list or the mailbox's calendar storage is full, or the parent has `maxSubtasks` |

**`Todo/tags`.** The left column of the screen in one call. It takes `accountId` and `timeZone` (required) and answers:

```json
{
  "accountId": "a1",
  "state": "t7",
  "all":  { "open": 9, "today": 3, "overdue": 1, "tomorrow": 1, "coming": 4, "noDeadline": 2, "done": 41 },
  "tags": [
    { "tag": "Home", "open": 2, "today": 1, "overdue": 0, "tomorrow": 0, "coming": 1, "noDeadline": 0, "done": 6 },
    { "tag": "Work", "open": 5, "today": 2, "overdue": 1, "tomorrow": 1, "coming": 2, "noDeadline": 1, "done": 30 }
  ]
}
```

Each number is the `total` that `Todo/query` gives for that view (and tag). `overdue` is part of `today`. Tags are sorted by name, ignoring case, and a tag that only done todos have is listed too. `state` is the Todo state.

### TodoComment methods

- **`TodoComment/get`.** `ids: null` returns all, or `requestTooLarge`.
- **`TodoComment/changes`.** As `Todo/changes`.
- **`TodoComment/query`.** Filter conditions: `todoId` (Id) and `since` (UTCDate). There are no operators. The order is by creation, the oldest first; with `since` it is by the last change, the oldest first. `sort` is `unsupportedSort`. Paging is as for `Todo/query`, and `canCalculateChanges` is `false`.
- **`TodoComment/queryChanges`** always answers `cannotCalculateChanges`.
- **`TodoComment/set`.** Create takes `todoId` (it may be a creation reference) and `text`; update takes `text`; destroy deletes it. SetErrors: `invalidProperties` (`todoId` that is not a todo, `text` blank), `forbidden` (the caller is not the author), `tooLarge` (longer than `maxCommentBytes`), `overQuota` (`maxCommentsPerTodo` reached).

### Push

`Todo` and `TodoComment` are types of the event source (`/jmap/eventsource?types=Todo,TodoComment`) and of push subscriptions. A change by any protocol gives a new state. A new, edited or deleted comment is a new TodoComment state; a new or deleted one is a new Todo state as well, as the counts change.

### Example

Today's todos with their comments' counts, in one request:

```json
{
  "using": ["urn:ietf:params:jmap:core", "https://mailkern.com/jmap/todos"],
  "methodCalls": [
    ["Todo/query", {
      "accountId": "a1", "timeZone": "Europe/Copenhagen",
      "filter": { "view": "today", "tag": "Work" }, "calculateTotal": true
    }, "0"],
    ["Todo/get", {
      "accountId": "a1",
      "#ids": { "resultOf": "0", "name": "Todo/query", "path": "/ids" }
    }, "1"]
  ]
}
```

A Todo in the answer:

```json
{
  "id": "ev0f3a5c7e9b1d2f4a6c8e0b2d4f6a8c0e",
  "uid": "5b0c6f0e-6a0e-4b7e-9d0b-0f6f2f1c9a11",
  "title": "Send the report",
  "description": "The figures are in the shared folder.",
  "priority": "high",
  "due": "2026-12-14T14:00:00Z",
  "tags": ["Work"],
  "parentId": null,
  "done": false,
  "completed": null,
  "created": "2026-12-13T09:30:00Z",
  "updated": "2026-12-13T10:02:11Z",
  "isRecurring": false,
  "subtaskCount": 2,
  "openSubtaskCount": 1,
  "commentCount": 1,
  "lastCommentAt": "2026-12-13T10:05:42.118Z",
  "reminders": ["2026-12-14T14:00:00Z"]
}
```

A TodoComment:

```json
{
  "id": "tc4d1e8a90b7c24f5e8a1b3c5d7e9f0a2b",
  "todoId": "ev0f3a5c7e9b1d2f4a6c8e0b2d4f6a8c0e",
  "author": { "kind": "key", "id": "key_01EXAMPLE", "name": "Nexus" },
  "isMine": false,
  "created": "2026-12-13T10:05:42.118Z",
  "edited": null,
  "text": "The draft is ready. Shall I send it?"
}
```

The ids are examples. A client never reads a meaning from one.

## The API and MCP

Every route is under `/v1/tenants/{tenant}/mailboxes/{mailbox}`. Every operation is an MCP tool as well, whose arguments are the path, query and body fields side by side.

| Operation | Route | MCP tool | Scope |
|---|---|---|---|
| `todos.list` | `GET /todos` | `todos_list` | `todos:read` |
| `todos.get` | `GET /todos/{todo}` | `todos_get` | `todos:read` |
| `todos.create` | `POST /todos` | `todos_create` | `todos:write` |
| `todos.update` | `PATCH /todos/{todo}` | `todos_update` | `todos:write` |
| `todos.complete` | `POST /todos/{todo}/complete` | `todos_complete` | `todos:write` |
| `todos.reopen` | `POST /todos/{todo}/reopen` | `todos_reopen` | `todos:write` |
| `todos.delete` | `DELETE /todos/{todo}` | `todos_delete` | `todos:write` |
| `todo_tags.list` | `GET /todo-tags` | `todo_tags_list` | `todos:read` |
| `todo_comments.list` | `GET /todo-comments` | `todo_comments_list` | `todos:read` |
| `todo_comments.create` | `POST /todo-comments` | `todo_comments_create` | `todos:write` |
| `todo_comments.update` | `PATCH /todo-comments/{comment}` | `todo_comments_update` | `todos:write` |
| `todo_comments.delete` | `DELETE /todo-comments/{comment}` | `todo_comments_delete` | `todos:write` |

### The objects

- **`todo`:** `object`, `id`, `mailbox_id`, `uid`, `title`, `description`, `priority`, `due`, `tags`, `parent` (the parent's id or null), `done`, `completed_at`, `created_at`, `updated_at`, `recurring`, `subtask_count`, `open_subtask_count`, `comment_count`, `last_comment_at`, `version`. Values are as in [The todo](#the-todo). `version` is an opaque string that changes when the to-do does.
- **`todo_summary`**, in lists: the same without `description`, and with `has_description` and `overdue` (both Boolean).
- **`todo_comment`:** `object`, `id`, `todo`, `author` (`{kind, id, name}`), `mine`, `created_at`, `edited_at`, `text`.

The ids are the JMAP ids.

### The operations

- **`todos.list`.** Query: `time_zone` (required), `view`, `tag`, `parent`, `done`, `q` (as JMAP's `text`), `limit` (1 to 200, 50 by default), `cursor`. All conditions given must match. Without `view`, `parent` or `done` it is the view `open`. The order is the one of the views. It answers `{data, total, next_cursor}`.
- **`todos.create`.** Body: `title` (required), `description`, `priority`, `due`, `tags`, `parent`. 201 with the todo.
- **`todos.update`.** Body: any of `title`, `description`, `priority`, `due`, `tags`, `parent`, and optionally `version`. `due` and `parent` take null. With `version`, the change is refused when the todo changed since it was read (409 `changed`). The todo's version is a string in the body, as for `calendar_events.answer`, and not a numbered `If-Match`, because the object is the calendar storage's. This operation and `todo_comments.update` are therefore exempt from the MCP catalogue's rule that every `_update` tool takes a whole-number `version`.
- **`todos.complete`.** Body, optional: `subtasks` (`complete` or `leave`). Without it, a todo with open subtasks is 409 `open_subtasks`. A todo that is already done is not an error and changes nothing.
- **`todos.reopen`.** No body. An open todo is not an error and changes nothing.
- **`todos.delete`.** Query: `subtasks` (`destroy` or `leave`). Without it, a todo with subtasks is 409 `has_subtasks`. 204. It cannot be undone.
- **`todo_tags.list`.** Query: `time_zone` (required). It answers `{all, data, next_cursor: null}`, with the counts of `Todo/tags` in snake_case.
- **`todo_comments.list`.** Query: `todo` (one todo's comments; otherwise the whole mailbox's), `since` (a date-time), `limit` (1 to 200, 50 by default), `cursor`. The order is as for `TodoComment/query`. It answers `{data, total, next_cursor}`.
- **`todo_comments.create`.** Body: `todo` and `text`, both required. 201 with the comment.
- **`todo_comments.update`.** Body: `text`. 403 `not_the_author` for anyone but the author.
- **`todo_comments.delete`.** 204, or 403 `not_the_author`.

### Errors

| Status, code | When |
|---|---|
| 401 | Not signed in |
| 403 | The caller does not hold the scope, or `not_the_author` |
| 404 | No such tenant, mailbox, todo or comment, or one of another mailbox |
| 409 `shared_mailbox` | A shared mailbox has no todos, for reading either |
| 409 `mailbox_deleted` | A write to a deleted mailbox |
| 409 `recurring`, `changed`, `open_subtasks`, `has_subtasks` | Above |
| 409 `limit_reached` | A limit on the number of todos, subtasks or comments, or a full calendar storage |
| 409 `refused` | The calendar storage does not take the to-do as another program left it |
| 422 | A field breaks the rules; `errors` names each by its pointer, such as `/time_zone` |
| 429 | The mailbox has as many calendar requests at once as it may |
| 503 `todos_unavailable`, `mail_server_unavailable`, `mail_server_error` | mk-mail does not serve calendars here, cannot be reached, or could not read the mailbox now |

### Audit

Every write over the API or MCP is in the audit log, on the mailbox: `mailbox.todo_created`, `_updated` (with the names of the fields changed), `_completed`, `_reopened`, `_deleted`, and `mailbox.todo_comment_created`, `_updated`, `_deleted`. Each records the action and the ids, and for a completion or a deletion the `subtasks` that was given. A change of a todo that left it as it was is not recorded. **Never a title, a description, a tag or a comment's text.** What the person does over their own JMAP session is not in the audit log.

## Scopes

| Scope | Label | Allows |
|---|---|---|
| `todos:read` | Read the mailboxes' todos and their comments | The list, get, tags and comments |
| `todos:write` | Create, change, complete and delete the mailboxes' todos, and comment on them | Every write, deletes included |

They follow the rule of `calendars:read` and `calendars:write`, since todos are personal content:
- **Tenant owners** hold both. Members and viewers hold neither: they get 403 and see no link.
- **An API key** holds one only when it is named. Neither is a default scope.
- `todos:write` does not include `todos:read`. A key that does both needs both.
- **The person** needs no scope over their own JMAP session. It reaches their own mailbox's todos only.

## Limits

| What | Limit |
|---|---|
| Title | 1024 bytes, one line, no control characters |
| Description | 64 KiB, no control characters but the line break and the tab |
| Tags of a todo | 50, each at most 255 bytes without control characters |
| `uid` given by a create | 255 bytes without control characters |
| Subtasks of a todo | 200 |
| Comment | 16 KiB, no control characters but the line break and the tab |
| Comments of a todo | 1000 |
| Todos of a mailbox | the calendar storage's own limits: 10,000 objects a calendar, 1 MiB an object, 256 MiB a mailbox, events and comments included |
| Deadline | years 1 to 9999 |
| Reminders of a todo | 20 |
| `q`, `text` | 200 characters |
| API page | 200, 50 by default |
| JMAP | the session's core limits, and 1000 ids a query |

- All text is UTF-8, and bytes are counted in UTF-8.
- A text over its limit is refused, never cut. A longer one that another program wrote is shown whole over JMAP and in `todos.get`, and stays as it is until that field is changed.
- A client reads the limits from the capability and does not build them in.

## As built: the store

Slice T1, `mailserver/internal/caldav`: `todos.go` (reading, views, tags), `todowrite.go` (changes), `todocomments.go` (comments). Go standard library only.

- **Reading.** A call reads the calendars' indexes and each to-do's file. What a file says is cached in memory (64 MiB for all mailboxes), by the id of a file that is never rewritten, so the cache is never stale.
- **Writing** is the PUT and DELETE a calendar program makes, with the same checks and limits, on the version that was read. When another program wrote in between, the merge is made again on what is there now.
- **Several writes.** Completing or deleting a todo with its subtasks writes the subtasks first. One that is cut short is made whole by doing it again.
- **An HTML description.** Thunderbird keeps the formatted text in a parameter beside the plain one (ALTREP). A new description drops it; otherwise Thunderbird would go on showing the old text.
- **Comments** are in `<calendar storage>/accounts/<tenant>/<mailbox>/comments/`: an index, and a file for each todo that has some. If the server stops between the removal of a to-do and that of its comments, the next read of the todos removes them.
- **The time of a comment** is later than every earlier change's, also when the clock steps back by up to a minute, so asking since the newest time seen misses nothing.
- **iCalendar lines** may be 192 KiB long (64 KiB before), since a description of 64 KiB can double when it is escaped.

### The internal calls

For T2: `POST` on mk-mail's internal port with the service token (`mailserver/internal/pim/todos.go`). One JSON object, at most 512 KiB, with `tenant` and `mailbox` (the store ids). A change of a todo also needs `address`, the mailbox's address. An unknown field is refused.

| Call under `/internal/v1/` | Fields | Answer |
|---|---|---|
| `todos/list` | `time_zone`, `view`, `tag`, `parent` (null: no subtasks), `done`, `q`, `offset`, `limit` (50 by default, at most 1000) | `{todos, total, next}` |
| `todos/get` | `todo` | the todo |
| `todos/create` | `title`, `description`, `priority`, `due`, `tags`, `parent` | the todo |
| `todos/update` | `todo`, any of the fields of a create, `version` | the todo |
| `todos/complete` | `todo`, `subtasks` (`complete`, `leave`) | the todo |
| `todos/reopen` | `todo` | the todo |
| `todos/delete` | `todo`, `subtasks` (`destroy`, `leave`) | `{deleted}` |
| `todos/tags` | `time_zone` | `{all, tags}` |
| `todo-comments/list` | `todo`, `since`, `offset`, `limit`, `author` (the caller, for `mine`) | `{comments, total, next}` |
| `todo-comments/create` | `todo`, `text`, `author` | the comment |
| `todo-comments/update` | `comment`, `text`, `author` | the comment |
| `todo-comments/delete` | `comment`, `author` | the comment as it was |

- A todo, its summary and a comment have [the API's fields](#the-objects) without `object` and `mailbox_id`. `next` is the offset of the next page, -1 for none.
- `due` and `parent` take null to remove them; an empty string is refused.
- `author` is `{kind, id, name}`, which the control plane takes from the login.
- **Errors** are `{error}`: 400 `invalid_request`; 401; 403 `not_the_author`; 404 `not_found`; 409 `changed`, `recurring`, `open_subtasks`, `has_subtasks`, `limit_reached`, or `refused` (the calendar does not take the to-do as another program left it); 422 `invalid_field` with `field` and `too_long`; 429 `busy`; 500 `store_error`; 503 `todos_unavailable`.
- mk-mail does not know which mailboxes are shared or deleted: those refusals are the control plane's.

### Checked in Thunderbird

On 2026-12-14 with Thunderbird 162 on Windows, driven by a script through its own calendar code (not by hand in its window), against the store over CalDAV:

| What | Result |
|---|---|
| Title, description, priority, deadline (a date and a moment), tags (one with a comma), done | Shown right, both ways |
| A subtask | The relation is read, and kept when Thunderbird changes and completes the subtask. Thunderbird has no screen for subtasks. |
| A to-do made in Thunderbird, with a start, a deadline in Copenhagen time and two tags | Right here; its deadline reads as the moment |
| A change made here | Shown in Thunderbird after its next refresh, the new description too |
| Comments | Not seen by Thunderbird; they stay when it rewrites the to-do and go when it deletes it |

**Not checked:** an iPhone's Reminders (its tags and subtasks above all), Tasks.org and DAVx5. That needs the devices.

## As built: the API and MCP

Slice T2: `src/MailServer/TodoService.php` and `src/Api/MailServer/TodoController.php`, on the internal calls above. No schema change, no dependency, no setting; mk-mail is unchanged.

- **Who checks what.** The control plane checks the login, the scope, the mailbox (not shared, and not deleted for a write), the ids, the paging and the lengths. mk-mail checks the values of the fields, and its refusal comes back as a 422 that names the field.
- **What is audited.** A change of a todo reads it first. The version before and after tells whether anything changed, and the values which fields did. When another program writes in the same moment, its change can be counted too; a write made here is never left out.
- **A write cut short.** When mk-mail does not answer in the middle of a write, the caller gets a 503 and nothing is in the audit log, though the write may have been made. The same holds for the answer to an invitation.
- **The body of `todos.complete`** may be left out over HTTP (`required: false` in the OpenAPI, which the API now follows).
- **Required query parameters.** `time_zone` is the first one in the API, and the MCP tools now list such a parameter as required.
- **Long lists.** The control plane reads up to 16 MiB of a list of todos, tags or comments (4 MiB for other calls), since 200 comments at their limit can take more than 4. A longer one is 503 `mail_server_unavailable`: ask for a smaller page.
- **Checked on a real mk-mail** (2026-12-14, the local stack, two API keys): every operation, over HTTP or MCP, the refusals of the store, a conversation followed with `since`, and a page of 200 comments at their limit.

## As built: JMAP

Slice T3: `mailserver/internal/jmapd/todos.go` and `todocomments.go`, and the states in `mailserver/internal/caldav/todostate.go`. Go standard library only. No schema change, no dependency, no setting.

- **The Todo state.** A todo shows more than its own VTODO says: its parent, and the counts of its subtasks and comments. So the state is made by comparing the mailbox's todos with those of the last look, and what differs is logged as created, updated or destroyed. A write by any protocol is seen this way, and so is a subtask that lost its parent. When nothing was written since the last look, nothing is read.
- **The TodoComment state** is a log of the comments added, edited and deleted.
- **Both logs are in memory,** 4,096 changes of each type a mailbox, as the calendars' is. After a restart of mk-mail every state is `cannotCalculateChanges`.
- **`queryState`** is a digest of the ids the query found, so it changes exactly when the answer does, with the clock too.
- **The order within a `Todo/set`.** Parents are made before their subtasks, and subtasks are changed and destroyed before their parents, whatever the order in the call. A subtask *destroyed* in a call does not count as completed for its parent in the same call, as updates come before destroys.
- **What `/set` answers.** For a create, every property the client did not give or that became something else, such as trimmed tags. For an update, what else changed, such as `completed`.
- **Times** are UTCDates, whose fraction is left out when it is zero: a comment's time is `…:42.118Z` or `…:42Z`.
- **A filter** has at most 256 conditions, as in the other queries.
- **Push** needed nothing from the clients: `types=*` and a push subscription without `types` now include `Todo` and `TodoComment`.
- **JMAP for calendars is unchanged:** it shows no to-dos, and a to-do changes none of its states.

**Not checked:** a JMAP client other than the tests. The webmail (T4) is the first.

## Not in v1

Left out by the plan: a reminder made for every deadline ([reminders](#reminders) are set by the client, and the phone rings), editing recurring todos, attachments, sharing a todo, assignees, sections and boards, and an import from another todo service.
