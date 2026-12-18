# Search index: measurements and design

Work item #937, slice 0 of item #859. This note measures how mk-mail searches a large mailbox today and designs a word index per mailbox to replace the scan. It changes no code. The implementation slices at the end are filed from it.

Risk 7 of `docs/MAILSERVER.md` (section 9) said the text index would come "when the numbers say so". The webmail's measurement on a mailbox of 100,000 messages (item #849: about 13 seconds to the first result of a text search) is that moment. This note gives the numbers.

## 1 What a search costs today

### How it was measured

- **Two generated mailboxes** in one mk-mail store, written through `store.Handle.Append`: 10,000 messages (226 MiB) and 100,000 messages (2,296 MiB, 23 KiB a message on average). 30% are plain text, 55% `multipart/alternative` with an HTML part, and 15% also carry a base64 attachment of 20 to 150 KB. Each has 150 to 800 words drawn from a vocabulary of 40,000 words on a Zipf curve, 0 to 2 Cc addresses, and a Date over 2022 to 2026. 80% are in the Inbox and 20% in Archive. Planted words give known selectivities: one in 1,000 messages holds `kvartalsrapport`, one in 20 holds `projektplan`, and one in 50 has `budget` in its subject.
- **The query** is the webmail's: `Email/query` with the filter, `limit` 50 and `calculateTotal`, posted over HTTP to `jmapd`'s own handler on loopback, one request at a time. *Cold* means the page cache was emptied for the mailbox's files (`posix_fadvise(DONTNEED)`) and the summary cache was new, as after a restart. *Warm, 1st* has the files cached and a new summary cache. *Warm, 2nd* repeats the query at once.
- **The machine**: Docker Desktop on Windows 11 (WSL 2), 20 virtual CPUs, 16 GiB, Go 1.27.4 in the toolchain image, a named volume for the store. Other jobs were running on the same host, so the absolute times are higher than on a quiet server. The webmail's 13 seconds on its own machine (item #849) has the same shape, about half the time.
- The harness was a throwaway test outside the repository. Slice 5.7 keeps it as a test behind a switch (`TestSearchMeasurement`), and its numbers on the built index are in "5.7 as built" in section 5.

### Results

| Email/query filter | matches at 10,000 | cold | warm, 1st | warm, 2nd | matches at 100,000 | cold | warm, 1st | warm, 2nd |
|---|---|---|---|---|---|---|---|---|
| `inMailbox` Inbox, newest 50 (no file read) | (0, see below) | | 9 ms | 9 ms | 80,000 | | 160 ms | 139 ms |
| `text`, a word in 0.1% | 10 | 6.4 s | 2.8 s | 3.2 s | 100 | 61.3 s | 29.0 s | 30.0 s |
| `text`, a word in 5% | 500 | 6.7 s | 3.4 s | 2.9 s | 4,997 | | 27.4 s | 28.6 s |
| `text`, no match | 0 | 6.1 s | 3.1 s | 2.9 s | 0 | | 27.3 s | 27.3 s |
| `from`, part of a name | 2 | 5.9 s | 3.0 s | **14 ms** | 0 | | 27.1 s | **27.5 s** |
| `subject`, a word in 2% | 200 | 5.9 s | 3.0 s | **14 ms** | 1,999 | | 27.8 s | **27.2 s** |
| `after` and `before`, one month | 173 | 13 ms | 11 ms | 10 ms | 1,727 | | 115 ms | 124 ms |
| `text` and one month | 9 | 6.0 s | 3.1 s | **3.1 s** | 86 | | 27.8 s | **27.5 s** |
| `hasAttachment` | 1,450 | 5.9 s | 2.9 s | 12 ms | 15,024 | | 27.2 s | 27.1 s |
| Inbox sorted by `from` | | | | | 80,000 | | 23.5 s | 22.7 s |

(The Inbox rows at 10,000 were run with a wrong mailbox id, so they matched nothing, but they still walked every message's index entry. At 100,000 the `from` word matched no sender; the cost is the same as for one that does. At 100,000 only one query was run cold, because one cold pass reads 2.3 GB.)

### Where the time goes

Each phase timed alone over every message of the mailbox, warm unless said, with one goroutine:

| Phase | 10,000 | 100,000 |
|---|---|---|
| list the folder indexes (in memory) | 2 ms | 50 ms |
| open and read every file, cold | 3.1 s | 31.6 s |
| open and read every file, warm | 0.29 s | 3.3 s |
| open and MIME-parse every file | 1.8 s | 18.7 s |
| open, parse, summary fields, text decoded, HTML to text, lower case (what a text query does) | 2.7 s | 23.9 s (570 MiB of text) |

The CPU profile of two warm `text` queries at 100,000 (56 s of wall time, 115 s of CPU) says the same:

- **Parsing is half of it.** `mimeparse.Parse` takes 31.6 s of the query's 56 s. Of that, 18.3 s is `checkBodies`: it decodes every body part to check it, **base64 attachments included** (14.1 s in the base64 decoder), although a text search never looks at an attachment.
- **Opening the files** (`Store.OpenBlob`, the path checks and `open`) takes 7.0 s, and reading them takes 6.7 s of system calls.
- **The summary and the text** (`summarize`, `searchText`, `htmlToText`, `strings.ToLower`) take most of the rest.
- **Garbage collection** costs another 53 s of CPU on other cores (46% of all samples), from the parser's buffers and the decoded text, which are thrown away at once.
- **Cold**, the disk adds as much again: 31.6 s to read 2.3 GB here.

### What the numbers say

1. **Every condition that needs the message reads every message.** `text`, `body`, `from`, `to`, `cc`, `bcc`, `subject`, `hasAttachment`, and the sorts by `from`, `to`, `subject` and `sentAt` all cost the same, about 0.28 ms per message warm and 0.6 ms cold on this host, whatever they match. The time grows linearly: 3 s at 10,000, 28 s at 100,000. Folder, keyword and date conditions are answered from memory in milliseconds.
2. **The summary cache cannot help at 100,000.** It holds 50,000 summaries. At 10,000 the second `from` or `subject` query takes 14 ms. At 100,000 the scan evicts what it needs next, so the second query is as slow as the first.
3. **The filter is evaluated in the order it is written.** The webmail sends `text` before the dates, so `text` and one month costs as much as `text` alone (27.5 s), although only 1,727 messages are in that month.
4. **There is a floor that no text index removes.** Listing the Inbox of 80,000 messages takes 140 to 160 ms, because every query copies the account's messages into a fresh list and sorts them. With the index, this becomes most of a search's time.

A word index removes item 1 and item 2. Item 3 is worth doing first, because it is a small change that helps every filtered search at once: evaluate the conditions answered from memory before those that read a file (slice 5.0). Item 4 is left as it is: 150 ms is within the webmail's budget.

## 2 What the index must do

- **Answer the conditions that read files today.** For Email/query these are `text`, `body`, `from`, `to`, `cc`, `bcc` and `subject` (the webmail's search box and its filter panel, `searchFilter` in the client), and also `hasAttachment` and the sorts by `from`, `to`, `subject` and `sentAt`, which need the parsed header. The conditions on folder, keyword, date and size already come from the folder indexes in memory, and stay there.
- **Live with the store.** Updated when a message arrives or is removed, rebuilt from the message files when it is missing or damaged, and never the reason a mailbox cannot be read.
- **Never give a wrong answer.** A message the index does not hold yet is searched the old way, so a search is slow at worst and never incomplete.
- **Stay small**: a few percent of the mail it indexes.
- **Standard library only.** No module is needed for this design, so nothing is asked.

One fact of the store makes this much simpler than a general text index: **a message file never changes** (section 2 of `docs/MAILSERVER.md`), and a move keeps the file and its blob id (`store.Handle.Move`). Everything the index holds about a message comes from its file, so a flag change, a keyword or a move never touches the index. The index sees only two events: a blob comes into the mailbox, and a blob leaves it.

## 3 Two designs

Both designs index the same thing, described in section 4: per mailbox, for each word of each field, the list of messages that hold it. They differ in how that list lives on disk.

**A. Immutable sorted segments (recommended).** The index is a few files, each written once and never changed: a *segment* holds a sorted dictionary of words and, for each word, the numbers of the messages holding it, delta-coded. New messages go first into a small segment in memory, backed by an append-only journal like a folder's `index.log`; at 2,000 messages it is written out as a segment. Segments of about the same size are merged into one, in the background. A removed message is not cut out of a segment at once: it is no longer a live message, so every answer skips it, and the next merge or purge (section 4.7) leaves it out of the file.

**B. A paged inverted index updated in place.** One file of 4 KiB pages: a B-tree of words, and for each word a chain of pages of message numbers. A delivery adds its message's number to the page of each of its words (about 330 distinct keys a message, 4.3), and an expunge takes it out again. To survive a crash in the middle of a page write it needs a write-ahead log, a free list and page checksums: a small database engine.

| | A: sorted segments | B: paged, in place |
|---|---|---|
| Code to write | a segment writer and reader, a merge (a k-way merge of sorted lists), a manifest | a B-tree, page allocation, a free list, a write-ahead log and its recovery |
| A delivery costs | one journal record (appended, no fsync of its own, section 4.6) | about 300 random page writes, logged first |
| A crash leaves | the old manifest or the new one; a segment file is complete or ignored | whatever the log replay makes of half-written pages: the bug class D1 kept out of the store |
| Prefix search | free: the dictionary is sorted, a prefix is a range | needs the B-tree's order; a hash variant cannot do it at all |
| Size | dense: delta-varint postings, front-coded words (section 4.3) | pages half full on average after updates, so about twice the postings |
| Removing a message | skipped at once, gone from disk at the next merge or purge | gone at once, page by page |
| Damage | a bad segment is dropped and its messages indexed again; the rest answers | a bad page can lose any word's list; the whole file is rebuilt |
| Backup and copying | files never change once written | one file that changes all the time |

The standard library gives what both need (`os`, `bufio`, `encoding/binary` for varints, `hash/crc32` for CRC-32C, `sort`, `slices`), so neither needs a module. Two other options were set aside: rewriting one whole index file per change, as `bayes.db` is (the degenerate case of A with one segment: at 100,000 messages every delivery would rewrite megabytes); and an index of three-letter fragments (trigrams), which would keep today's match-anywhere semantics but is several times larger than a word index and still needs a final check of each hit. MariaDB's full-text index is out for the reasons of decision D1 (mail serving must not depend on the control plane), and SQLite's FTS5 or a Go search library would be dependencies, which this design does not need.

**Recommended: A.** It is the one that fits the store: the store already trusts only files written whole and renamed into place, and journals with checksums whose torn tail is dropped (`store/journal.go`). Messages never change, so segments never need to either. B would be a better fit if messages changed often; they never do. The one thing B does better, removing a message's words from disk at once, A answers with a bounded purge (section 4.7).

## 4 The design

### 4.1 Where it lives

One index per mailbox, beside its folders, built only by `store.Path` like every other path in the store:

```
tenants/<tenant>/mailboxes/<mailbox>/
  search/
    manifest.json        the live segments, written to tmp, fsynced and renamed
    seg-<16 hex>.six     one segment, written once, never changed
    fresh.log            the messages indexed since the last segment, CRC-framed records
```

- **Per mailbox, not per folder.** A message's words belong to its file, and a move keeps the file. Folder, keyword and date conditions stay with the folder indexes in memory, which answer them in milliseconds (section 1).
- **Derived data.** Everything in `search/` can be rebuilt from the message files. So a backup leaves it out (`store/backup.go` copies only what it lists, and `search/` is not added), a restore rebuilds it in the background, and erasing a mailbox's directory erases its index with it.
- **The store owns the files**, through new `Kind`s (`KindSearch`, `KindSearchManifest`, `KindSearchSegment`, `KindSearchLog`), the same `realDirs` check against links and the same `fileSystem` interface, so the store's tests that inject faults can inject them here too.

### 4.2 What is indexed

For each message, once, from its file:

- the **text**: the text parts as plain text, HTML as text, within 4 MiB, exactly what `searchText` reads today;
- the **fields** `subject`, `from`, `to`, `cc` and `bcc`, decoded (RFC 2047) as the summaries are today;
- a **summary row** per message: `hasAttachment`, `sentAt`, and the sort keys of `from`, `to` and `subject` (at most 64 bytes each). This row replaces the bounded cache of 50,000 summaries, which a mailbox of 100,000 messages defeats (section 1, item 2). Since #1156 (index version 2) it also says whether the message has a `List-Unsubscribe` with a `mailto:` or http(s) URI, with the first `From` address (lower case, at most 254 bytes) and name (at most 64 bytes) of such a message only, and whether the topmost `Authentication-Results` says the sender failed (`docs/MAILSERVER.md`, "Manage subscriptions"). An index of version 1 is made anew when it is opened, as a version change, not as damage.

The extraction moves out of `jmapd` into one package (`internal/mailtext`) that the index, JMAP, IMAP and extensions all use, so a word found by the index is found in the same text the final check reads.

**Words.** A word is a run of Unicode letters and digits, lower-cased with `unicode.ToLower`, so `Kvartalsrapport,` gives `kvartalsrapport`. An address gives its parts (`ada.lovelace@example.com` gives `ada`, `lovelace`, `example`, `com`). Han, Hiragana and Katakana have no spaces between words, so each such character is a word of its own and a search for a run of them is a phrase (4.4). No stemming, no stop words and no folding of accents (`æ` stays `æ`): language analysis is outside this item. Limits, each counted: words over 64 bytes are not indexed (base64 runs, long tokens), at most 20,000 distinct words per message, and the 4 MiB of text per message as today.

Each word is indexed once per field it is in: `b` (body), `s` (subject), `f` (from), `t` (to), `c` (cc), `x` (bcc). A key in the dictionary is the field letter and the word: `s budget`, `b budget`.

### 4.3 The segment file

A segment is one file, read with `ReadAt`:

```
"MKSIX" version 1
docs:      count, then per message: blob id (16 bytes), the summary row
postings:  per key, the message numbers in order, delta-coded as unsigned varints
dict:      the keys in order, in blocks of 64: front-coded (shared prefix, rest), document count, postings offset
blocks:    the first key and offset of each dict block
footer:    the offsets and lengths of the sections, a CRC-32C of each, the counts, "MKSIX" again
```

- Message numbers are the segment's own (0 to n-1, its docs table in order), so a segment stands alone and a merge renumbers.
- On open, the footer and its checksums are read, then the block table and the docs table are kept in memory. The block table also holds a checksum of each block and of its postings (section 5, "5.2 as built"). A key is found by a binary search of the block table and one read of a block; its postings by one more read.
- **Sizes**, measured with a throwaway prototype of this format on the generated mailboxes of section 1, with the tokenizer and fields of 4.2:

| | 10,000 messages | 100,000 messages |
|---|---|---|
| mail on disk | 226 MiB | 2,296 MiB |
| words read (tokens) | 8.6 million | 85.8 million |
| distinct keys, all fields | 84,000 | 1,048,000 |
| postings (a message number under a key) | 3.27 million | 32.6 million |
| dictionary, front-coded | 1.0 MiB | 12.7 MiB |
| postings, delta-varint | 3.8 MiB | 45.0 MiB |
| docs table (blob id and summary row, about 80 bytes a message, estimated; since #1156 a message with a `List-Unsubscribe` adds its sender's address and name, some 40 bytes typically and at most 321) | 0.8 MiB | 7.6 MiB |
| **segment in all** | **5.6 MiB (2.5% of the mail)** | **65 MiB (2.8% of the mail)** |
| the same with word positions, for phrases | + 12 MiB | + 122 MiB |
| design B, pages half full | about 25 MiB | about 250 MiB |

  So **about 65 MiB per 100,000 messages**, or 11% of the text it indexes: the size follows the text, not the attachments, so on real mail with larger attachments the share of the mail is lower still. The dictionary at 100,000 is on the high side, because the generator used a different vocabulary for each of its writers (1 million distinct keys); real mail has many names, numbers and addresses too, so this is not far off. Positions would make the index three times larger, which is why phrases are checked against the text instead (4.4). The prototype wrote the words and postings of the 100,000-message segment (49 MiB) with an fsync in 1.1 s, and read it back cold in 76 ms.

### 4.4 How a search answers

**The query string.** It is read as RFC 8621 (section 4.4.1) asks: text in double or single quotes is a phrase (a backslash escapes a quote or a backslash inside it), and outside quotes, white space separates words that must all be present. Each word outside a phrase is read with the tokenizer of 4.2, and each of its pieces matches **as the start of a word**: `kvart` finds `kvartalsrapport`, and `ada@example` finds the messages with a word starting with `ada` and one starting with `example`. A piece of one character matches only the whole word, so `a` does not expand to every word that starts with a.

**One condition** (`subject: "budget 2027"`, `text: kvart`):

1. For each word, the keys of its fields (`text` is all six, `from` is `f`, and so on). An exact word is one key, a prefix is a range of the sorted dictionary.
2. Their message numbers in each segment, as a union over the keys and an intersection over the words, giving a set of blob ids.
3. A phrase is found the same way, as its words, and then checked: the candidates' text is read and must hold the words in order. Positions are not stored, because they would make the index three times larger (4.3); the check reads only the candidates, after every other condition has narrowed them (step 4).

**The whole filter.** `Email/query` keeps its loop over the account's messages and its filter tree, AND, OR and NOT as today. What changes is the leaf: a text condition is a set lookup instead of a file read.

4. Before the loop, each text condition of the filter is looked up once, giving its set.
5. In the loop, for a message the index holds, the condition is `blob in set`; for one it does not hold yet (4.5), it is answered as today, by reading the file. Folder, keyword, date and size are checked first, from memory, as today. A phrase check happens last, only for the messages that passed everything else.
6. `hasAttachment` and the sorts by `from`, `to`, `subject` and `sentAt` read the summary row, so no file is opened for them either.
7. The result is sorted, collapsed into threads and paged as today. The index never decides which messages exist: the loop runs over the live messages of the folders, so a removed message the index still holds is never shown, and the session's rights on shared folders apply as they do now.

**What a search then costs.** In the prototype at 100,000 messages, the intersection of a word in 5% of the messages with a word in 0.1% took 9.5 µs, and a prefix range with its union took 0.25 ms. The index lookups thus disappear next to the query's floor of about 150 ms (section 1, item 4). A text search over 100,000 messages should take **about 150 to 300 ms warm instead of 28 s**, and well under a second cold: opening the segments reads their footers, block tables and docs tables (about 8 MiB) and then a few postings. Slice 5.5 holds the code to those two numbers.

**Matching changes, and that is allowed.** Today a condition matches anywhere inside a word (`ample` finds `example`), and the words of a query must stand together. With the index, words match from their start and may stand anywhere, and quotes ask for the words together. Both are within RFC 8621, which leaves the matching to the server and asks for this treatment of quotes and white space. The webmail sends what the person typed, so nothing changes there. The `header` condition keeps reading the file; the webmail does not use it.

### 4.5 While the index is being built

- **When.** A mailbox's index is built the first time it is needed (the first search, or mk-mail's start for mailboxes with no `search/`), after a restore, and again when a segment is found damaged.
- **How.** One indexing goroutine per mk-mail, working through a queue of mailboxes, newest messages first, reading each message once. The prototype indexed the 100,000 messages in 86 s with one goroutine (33 s reading and decoding, 53 s splitting into words and adding them to Go maps, which the real writer can do with less garbage), so under a millisecond a message, and a new delivery costs the indexer that much once. It yields to the protocols: it pauses while a request waits on the same mailbox and keeps at most one message file open. `/healthz` reports it (`search_indexing`, the mailboxes waiting).
- **Searches meanwhile are complete.** Messages the index holds are answered from it, the others by reading them as today. Newest first means the messages a person most often searches are the first to be fast.

### 4.6 Updates at delivery and on change

The index follows the store; nothing in the delivery path waits for it.

- **The store already says what changed.** Each change of a message is an event in the mailbox's change log (`store/objchanges.go`, the same events behind `Email/changes`): created, updated (a flag, a move) or destroyed. The indexer is woken through `Store.OnChange` (which must not block, so it only signals) and reads the events since its last state: a created blob is indexed, a destroyed one is counted as dead (4.7), and an update is ignored, because nothing the index holds can change.
- **When the log cannot say** (after a restart, or more than 20,000 events behind), the indexer **reconciles**: the live blob ids of the folder indexes, already in memory, against the blob ids of the segments and the journal. Live and not indexed: indexed. Indexed and not live: dead. For 100,000 messages this is a comparison of two sets in memory: 89 ms in the prototype, listing the folders included.
- **Writing.** A new message's keys go into the in-memory segment and, as one CRC-framed record, into `fresh.log`. The record is not fsynced on its own: the index is derived data, and a lost tail is found again by the next reconcile. At 2,000 messages, 4 MiB of journal or 10 minutes without a change, the in-memory segment is written out as a segment (4.8) and the journal is cut.
- **Merging.** When there are 8 segments of about the same size, they are merged into one by a k-way merge of their dictionaries, leaving out the dead messages. A mailbox thus has at most about log₈(n) + 8 segments.

### 4.7 Removing a message and erasure

An expunged message is unsearchable at once (4.4, step 7), but its words stay in a segment file until that segment is rewritten. The store promises that an expunged message is gone at once (section 2 of `docs/MAILSERVER.md`), and a list of the words a message held is part of that message. So:

- **A purge** rewrites every segment that holds a dead message, without it, once the mailbox has had no change for 5 minutes, and at the latest **1 hour** after the expunge. The journal of the in-memory segment is rewritten without the dead messages at the same time. The cost is small: the segment of a mailbox of 100,000 messages is about 65 MiB, read cold in under 0.1 s and written with its fsync in about 1 s (4.3). A mailbox of a million messages would rewrite about 650 MiB, some 10 to 15 s of background work, at most once an hour.
- **A litigation hold** keeps a removed message's file outside the mailbox (`store/hold.go`); the index does not keep its words, since the hold area is not searchable. A message released from hold comes back as a new message and is indexed again.
- **A mailbox or tenant erased** loses `search/` with its directory.

That bound of an hour is a change to the store's promise; the owner accepted it on 2026-12-12 (**decision D13**, below).

### 4.8 What a crash leaves

| Crash during | What is on disk | On the next start |
|---|---|---|
| a delivery, before the index heard of it | the message in its folder, not in the index | the reconcile indexes it; until then searches read it |
| a journal append | a torn last record | dropped by its checksum, as in `store/journal.go`; the reconcile indexes the message again |
| writing a segment | `tmp/` holds a part, the manifest names the old segments | the part is removed with `tmp/`; the journal is still there, so nothing is lost |
| after the segment's rename, before the manifest | a segment file no manifest names | removed as an orphan; the journal still holds its messages |
| after the manifest, before the journal is cut | the messages in a segment and in the journal | a journal record for a blob a segment already holds is skipped |
| a merge or purge | the old manifest and old segments, or the new ones | either is a whole index; old segments are removed only after the new manifest is durable |

**Order of writes:** segment to `tmp/`, fsync, rename into `search/`, fsync the directory, then the new manifest the same way, then the journal cut, then the old files removed. **Damage:** a segment whose footer or checksums are wrong, or a manifest that cannot be read, is set aside (as built: removed, section 5) with a log line and an alarm, and its messages count as not indexed, so they are searched by reading and indexed again. Damage in the index never stops a folder and never refuses a search.

### 4.9 Memory and limits

- **Per open mailbox**: the block table of each segment (one key in 64) and the docs tables (blob ids and summary rows): about 8 MiB at 100,000 messages (16,000 blocks and 7.6 MiB of docs). Indexes are kept in memory for the mailboxes searched lately, within a budget for all of mk-mail (`MK_MAIL_SEARCH_MEMORY`, 256 MiB by default), and opened again from disk when needed.
- **Per query**: at most 16 words (as a phone protocol's limit), at most 4,096 dictionary keys from one prefix (a wider prefix is read as an exact word), and the phrase check stops at 2,000 candidates and reads the rest as not matching, logging that it did. Reading a candidate to check a phrase took 0.33 ms in the prototype (100 candidates in 33 ms), so the worst phrase check costs under a second.

### 4.10 IMAP and extensions

- **An extension's search** already looks for every word of the free text in any order. It moves to the index in the same slice as JMAP, and loses its limit of the 5,000 newest messages and 20 seconds.
- **IMAP** `SEARCH BODY`, `TEXT`, `FROM` and the like are substring searches in RFC 3501 and RFC 9051: `ample` must find `example`, which a word index cannot promise. Many servers answer IMAP from a word index anyway, matching from the start of words. Whether mk-mail does is **decision D14**; until it is answered, IMAP keeps scanning as today.

## 5 Slices and tests

Each slice is one pull request, green on `php bin/test`, `--go` and `--go-image`, and leaves mk-mail working: until 5.5, nothing a client sees changes.

| # | Slice | Tests |
|---|---|---|
| 5.0 | **Cheap conditions first** (section 1, item 3), before any index: inside an AND, `Email/query` evaluates the conditions answered from memory (folder, keyword, date, size, thread keywords) before those that read a file, and the same in an extension's search. No change in what matches | a test that counts file opens: `text` and one month opens only the messages of that month; the existing filter tests unchanged and green |
| 5.1 | **Text and words.** `internal/mailtext`: the text of a message (moved from `jmapd`'s `searchText`, `htmlToText` and the summary fields), the tokenizer of 4.2 and the query parser of 4.4 (phrases, quotes, escapes, prefixes). JMAP, IMAP and extensions call it; their answers do not change. For reading text, `mimeparse` gets a mode that finds the structure without decoding the parts that are not text, since base64 attachments were 14 of the 32 s of parsing at 100,000 (section 1) | the existing `Email/query`, `SEARCH` and extension search tests unchanged and green; table tests of the tokenizer (case, digits, addresses, Han, 64-byte limit, 20,000 words); `FuzzTokenize`, `FuzzQuery` (never panics, round-trips a phrase) |
| 5.2 | **The segment file.** `internal/searchindex`: writer, reader, front-coded dictionary, delta-varint postings, block table, CRC-32C per section, union, intersection and prefix range, the k-way merge with dead messages left out. No store change | round trip of generated segments; a merge equals a segment built from the same messages at once; every byte of a segment flipped and every length cut is refused and never panics (`FuzzSegment`); size at 100,000 generated messages within 10% of section 1, as a test that runs when `MK_SEARCH_SCALE=1` |
| 5.3 | **The mailbox index in the store.** The `Kind`s and paths of 4.1, the manifest, `fresh.log`, the in-memory segment, flush, merge, purge, reconcile, the crash order of 4.8. Backup leaves `search/` out. `mk-admin search-check` and `search-rebuild` | crash matrix: the store's fault-injecting `fileSystem` fails each write, fsync and rename of a flush, a merge and a purge in turn, and after each the index reopens, reconciles and answers like a fresh build; a torn `fresh.log` tail; a damaged segment is set aside and rebuilt; a backup has no `search/` and a restore rebuilds it; `store.Path` refuses a segment name outside its form |
| 5.4 | **The indexer.** The goroutine of 4.5 and 4.6: following the change log, reconcile on start and on overflow, newest first, yielding to requests, the purge timer of 4.7, the memory budget of 4.9, `/healthz`'s `search_indexing` | **differential test**: random sequences of appends, moves, flag changes, expunges, folder deletions and restarts (crashes included) on a mailbox, then random queries, and the index's set must equal a scan's for each; expunged words are gone from every file after the purge; the delivery path makes no extra fsync (counted through the fake file system) |
| 5.5 | **Email/query on the index.** Steps 4 to 7 of 4.4, the summary rows for `hasAttachment` and the sorts, the fallback for messages not indexed yet, the new matching documented in `docs/JMAP-NOTES.md` or `MAILSERVER.md` | the `Email/query` filter tests, with the cases whose meaning changes (a match inside a word, words apart) changed on purpose and named; phrase, prefix, one-letter word, Han run; a search while the index is half built equals the scan; a shared account sees only its folders; **a latency test at 100,000 generated messages** (`MK_SEARCH_SCALE=1`): a text search under 300 ms warm and under 1 s with a cold cache |
| 5.6 | **Extensions and IMAP.** An extension's search on the index, without the 5,000-message limit; IMAP after decision D14 | extension search tests against a mailbox larger than 5,000; IMAP per D14 |
| 5.7 | **The measurement again.** This note's section 1 re-run on the built index, the numbers written here, risk 7 of `MAILSERVER.md` closed | the harness of section 1 kept as a test behind `MK_SEARCH_SCALE=1`, so the numbers can be checked again |

**5.0 as built** (#981). Two differences from the row above. `Email/query` does not sort the conditions of an AND: it evaluates the whole filter from memory, then from the summary, then from the file, and stops at the first step that settles it. A sort would still read a file too many when one condition holds both kinds (`from` and `after` in one, `text` and `before` in the next), and the steps serve OR and NOT as well. An extension's search needed no change: it has always chosen its candidates by folder, date and flag before it opens a file, so there the slice is only the test. The file opens are counted by the store (`Store.BlobOpens`), for the tests of the later slices too.

**5.1 as built** (#982). `internal/mailtext` holds the text, the header fields, the summary and the words; nothing uses the words or the query parser until 5.3 and 5.5. What the sections above leave open, or say otherwise:

- **The parser's mode** (`mimeparse.ParseStructure`) decodes no body at all, text parts included: the check of a body only serves the list of defects, which no reader of a stored mailbox uses, and the text is decoded anyway when it is read. So every open of a message in JMAP, IMAP and extensions uses it, not only a search. A message with a 100 KB attachment parses in 0.22 ms instead of 1.41 ms (`BenchmarkParse`). Mail coming in is still parsed with `Parse`.
- **IMAP and extensions keep their own reading of a message**, because their answers may not change: IMAP looks in every `text/*` part with the HTML as written (`SourceText`), an extension may read one body part with line breaks for paragraphs (`HTMLToLines`). The index holds the words of `Text`, JMAP's reading.
- **Words.** The two prolonged sound marks of Katakana (`ー` and its half-width form) count as Katakana, which Unicode does not say, so `タワー` stays one phrase. Of a message with more than 20,000 distinct words, those of the subject and addresses are taken first. A word in two fields counts once.
- **The query.** A single quote with a letter or digit on its outer side is an apostrophe (`don't panic, it's fine` has no phrase), and a quote that is never closed is punctuation. A phrase of one word (`"budget"`) matches that word and not `budgets`. More than 16 words, those of phrases included and each Han or Kana character one, give `ErrTooManyWords`; 5.5 decides what the client then gets. A query without a letter or digit has no terms, also for 5.5 to decide.
- **Two crashes found in the moved code and fixed.** HTML with characters whose lower case has fewer bytes (the Kelvin sign) before a tag, and a `multipart/alternative` inside the text or HTML branch of another one, each made `jmapd` panic, so one such message failed every text search of its mailbox. The second is a gap in RFC 8621's algorithm (section 4.1.4), which appends to a null list; such a part is now listed as an attachment.

**5.2 as built** (#983). `internal/searchindex` writes a segment (`Builder`), reads it (`Open`, `Exact`, `Prefix`, `Check`) and merges several (`Merge`, which with one segment is the purge of 4.7). Nothing uses it until 5.3. The package's own comment has the exact bytes of the file. What section 4.3 leaves open, or says otherwise:

- **Every block has its own checksums.** The footer holds a CRC-32C per section, as written. But opening reads only the docs and the block table, so damage in the dictionary or the postings, more than 80% of the file, would have gone into an answer unseen until someone checked the whole file. So the block table also holds, for each block of 64 keys, the CRC-32C of the block and of its keys' postings, and nothing is used before its checksum is. A lookup reads the postings of the whole block for that, about 3 KiB on average, and the checksums take 8 bytes a block. A damaged segment is thus found at the first search that meets the damage, which 5.3 and 5.5 must expect: `Exact`, `Prefix` and `Merge` can return `ErrCorrupt` on a segment that opened. A disk that fails gives its own error, never `ErrCorrupt`, so a segment is not set aside for it.
- **Lengths instead of offsets.** The sections, the blocks and the postings follow each other without a gap, so the file holds their lengths, which are smaller.
- **An answer is a set of bits**, one for each message of the segment, so a union or an intersection is one pass over 12.5 KB at 100,000 messages, however many messages match.
- **A prefix over its limit** (4,096 keys, 4.9) is reported to the caller and adds nothing. The limit is counted per segment, so 5.5 has to apply the rule "read as an exact word" to all segments of a mailbox or to none, or the same search would change its answer with a merge.
- **A merge takes a message that is in two segments once**, and its file is byte for byte the one written from the same messages at once.
- **Sizes** (`TestScale`, run with `MK_SEARCH_SCALE=1 php bin/test --go -run TestScale ./internal/searchindex`, about a minute). The generator of section 1 was not kept, so the test has one of its own, set to give the same numbers of keys and postings, which it checks as well:

  | 100,000 messages | design | built |
  |---|---|---|
  | distinct keys | 1.05 million | 1.10 million |
  | postings | 32.6 million | 33.8 million |
  | dictionary and block table | 12.7 MiB | 9.5 MiB |
  | postings | 45.0 MiB | 46.2 MiB |
  | docs table | 7.6 MiB | 9.9 MiB |
  | **segment** | **65 MiB** | **65.6 MiB** |

  On the machine of section 1: merging 50 segments of 2,000 messages, 8 at a time, took 3.3 s, purging one message from the whole segment 0.8 s with its fsync, checking every byte 0.4 s, two words and their intersection 67 µs, and a prefix matching 42,000 messages 0.5 ms.

**5.3 as built** (#984). `internal/store` has the index of a mailbox (`search.go`), its files (`searchfiles.go`), and what `mk-admin search-check` and `search-rebuild` do (`searchadmin.go`). mk-mail does not open an index until 5.4, so nothing a client sees changes, and no mailbox has a `search/` unless `search-rebuild` made one. What section 4 leaves open, or says otherwise:

- **The manifest** is `{"version":2,"id":"<16 hex>","segments":["<16 hex>", …]}` (version 1 until #1156). The id, which came with 5.4, is a new random one each time the file is written; a manifest without one is read too. Its version also stands for what `internal/mailtext` gives for a message: when the words or rows change, the version is raised and every index is made anew. A journal without a readable manifest is not used either, as its words may be of another version.
- **A rollback** to a program of an earlier version is safe: that program takes a manifest of a later version for damage, so it removes the index, makes it anew in its own version and counts it only in the damaged counter (`search_indexing.damaged` of `/healthz`, with an error in the log for each mailbox). Going forward again makes each index anew once more, as an earlier version.
- **The journal's records** are JSON in the frame of a folder's `index.log`. With about 330 keys a message (4.3) a record is some 4 to 5 KB (calculated, not measured), so in ordinary mail the 4 MiB limit comes before the 2,000 messages, at about 900. Everything after the first bad record is dropped with a warning and is no damage: the journal is not fsynced, so a crash can garble more than its last record.
- **Damaged files are removed, not set aside** as 4.8 has it: they hold words of messages, and a file kept aside would be outside every purge. The log line is an error; `/healthz` and the alarm come with the indexer (5.4).
- **After any failed change the index drops what it has in memory** and reads the disk again before the next one, so there is one way back for a crash and for a full disk. Until then searches find nothing held and read the messages. The caller's rule is: after an error, `Reconcile`.
- **The messages in memory answer as a segment**, which is written into memory when a search asks and kept until the next change. A search never waits for a flush, a merge or a purge to write; it waits only while the new segments take the place of the old.
- **A search sees one state.** `Search` gives the segments and which messages they hold together, so a message indexed between the two is never taken for one that does not match. 5.5 has to ask both inside it.
- **Memory** is more than 4.9 counts: the index also keeps the set of blob ids it holds, some 16 bytes and the map's overhead for each message. 5.4 has to count it in the budget.
- **Merging** is part of a flush: 8 segments of one size become one, where the sizes are up to 2,000 messages, up to 16,000, and so on.
- **A folder that cannot be read** makes nothing dead: its messages are not known. The words of a message expunged there before a restart can then stay until the folder is repaired.
- **The purge** (`Purge`) is built and tested. Its timer came with 5.4, after decision D13.
- **`mk-admin` reads the folders from their files**, as a backup does, because opening a mailbox would cut the end off a journal mk-mail is writing. `search-check` changes nothing and can always run next to mk-mail. How `search-rebuild` and a running indexer keep out of each other's way is in "5.4 as built".

The crash matrix (`TestSearchCrashMatrix`) fails every step of a flush, a flush with a merge, a purge and a reset, once and from that step on, and afterwards compares every key's answer and every row with the messages themselves.

**5.4 as built** (#986). `internal/store/indexer.go` has the indexer, and mk-mail runs it: every mailbox gets an index after the first start, and keeps it up to date. A search does not use it until 5.5, so nothing a client sees changes. What section 4 leaves open, or says otherwise:

- **Pieces of work.** The one goroutine works in pieces of at most a second (a merge or a purge of a large mailbox takes longer), and before each takes the most urgent of all mailboxes: a purge whose time has come, then a change log to read, then a flush, then messages to index, then the older messages of a large mailbox. So a removal is noticed, and a delivery indexed, while a mailbox of a million messages is being built.
- **Newest first, over all mailboxes.** After a start each mailbox first gets its 500 newest missing messages indexed, the mailboxes taking turns. Then the older ones follow, one mailbox at a time, so only one long list of missing messages is in memory.
- **The first build does not wait for a search** (4.5 has "the first time it is needed"). At the start every mailbox in the store is reconciled, and each message removed while mk-mail was down is found then.
- **A mailbox that nobody has opened is not opened for this**, because an open mailbox stays in memory. Its folders are read from their files, as `mk-admin` does. Such a reading gives no place in the change log, so the mailbox's first change reconciles it once more.
- **The purge timer.** 5 minutes without a change of the mailbox, and at the latest 50 minutes after the removal, which leaves 10 for the work and for a try that fails. The time runs from the first change the indexer had not looked at, not from when it looked. Dead messages found at the start are purged at once, as nobody knows how long they have been dead. While mk-mail is down nothing is purged: the hour is then exceeded, and the first thing done at the start. A purge that fails is tried again after 10 seconds, then 20, up to 5 minutes, and holds up no other work; `purge_overdue` in `/healthz` counts the mailboxes past the hour.
- **Yielding.** The store notes when a request last took a mailbox's lock or opened one of its messages. Before each message the indexer waits until that is 20 ms ago, but no longer than 100 ms, so that a mailbox in constant use is indexed too.
- **The memory budget** counts the open segments, the messages in memory, the answer made of them and the set of blob ids, all estimated from their sizes. Over it, the index used longest ago goes from memory; the one in use stays, even when it is larger than the budget by itself. There is a second limit, 512 open segment files over all mailboxes, as many small mailboxes would reach the process's limit of files long before 256 MiB. A search in an index that went from memory reads it again first. `MK_MAIL_SEARCH_MEMORY` takes bytes, from 16 MiB to 64 GiB. The memory a merge needs while it runs is not in the budget.
- **`mk-admin search-rebuild` next to mk-mail.** A change of an index is made under a lock (`flock`) on the mailbox's directory, and a rebuild holds it from start to end. Meanwhile the indexer leaves that mailbox alone and tries again every 10 seconds, and searches go on in the index that was open. Before each change mk-mail compares the content of `manifest.json` with what it last wrote or read; when it is another, it reads the index anew and reconciles. Until the mailbox's next change mk-mail answers from what it had in memory.
- **A message that cannot be read** is passed over until the next reconcile, and a search reads it. A panic of the parser counts as that: the indexer reads every message of every mailbox, so one such message would otherwise stop mk-mail at each start.
- **Damage a search meets** wakes the indexer, which removes the damaged part and indexes its messages again.
- **Two bugs the differential test found.** When the file of a removed message could not be deleted, the message was still indexed if it was waiting for that, and nothing would have purged it. A removal now takes it off the list. And a manifest written by a rebuild was first told from mk-mail's own by its inode and time, which a fast rebuild can repeat (without fsyncs, 1,037 of 2,000 rebuilds did). mk-mail then went on with its old segments and left the rebuild's behind. That is why the manifest has an id.

The differential test (`TestIndexerDifferential`) does 120 random sequences of 80 steps: appends, moves, flags, expunges, folders made and deleted, pieces of the indexer's work, time passing, restarts, crashes, single failed writes, rebuilds by another process, and indexes dropped from memory, with a change log of 12 events so that it often cannot tell. After every step random queries must give, for the messages the index holds, what a scan gives; at the end it holds all of them, and an hour later no file has a word of a removed message.

Longer runs (#1143): `MK_INDEX_DIFF_RUNS` sets the number of sequences and `MK_INDEX_DIFF_SEED` the first seed. On 2026-12-15, 1,500 sequences passed in 171 s. A run of 2,500 failed at seed 1958: after the purge bound, four removed messages were still in the index (`Dead:4`). That is work item #1231 (docs/MAILSERVER.md section 0, "The race detector").

**Cause and fix (#1231):** the four were not removed messages. A folder delete had failed at the sync of the directory, after the new folder list was already in place on disk. The open mailbox kept the old list, so the deleted folder stayed open in memory and took mail that the saved list no longer named: a restart would have lost it. The index followed the open mailbox, and the check compared it with the saved folders. Now a list in place but not synced is the list in memory too, and a delete then removes the folder's files (docs/MAILSERVER.md section 2, "Delivery and atomicity"). Seed 1958 runs in every test run (`TestIndexerDifferentialSeed1958`). After the fix, 5,000 sequences passed on 2026-12-15 in 708 s, run as the test binary itself; the race detector finds no race in the store (122 tests). The purge, its timer and the index were right: a removed message never shows in a search, because a search only answers for the messages the open mailbox lists.

Measured once with a throwaway test on 20,000 generated plain messages (150 to 800 words, files in the page cache, fsyncs left out, other jobs on the host): 0.39 ms a message, the longest piece of work 0.27 s, a reconcile 16 ms. The memory counted for the budget was 3.8 MiB, the heap 3.9 MiB. Slice 5.7 measures at 100,000.

`/healthz` has `search_indexing`: `waiting` (mailboxes with messages not indexed or changes not looked at), `indexed`, `unreadable`, `damaged`, `failing` with `last_error`, `purge_waiting`, `purge_overdue`, `memory_bytes` and `memory_max_bytes`.

**5.5 as built** (#987). `Email/query` answers from the index: `jmapd/emailsearch.go` evaluates the filter, `store.Handle.Find` (`store/searchfind.go`) looks up its text conditions in one state of the index, and `mailtext.Reader` (`mailtext/search.go`) answers the same conditions from a message the index does not hold. IMAP and extensions still scan, until 5.6. What section 4.4 leaves open, or says otherwise:

- **Two passes.** The filter is first evaluated for every message from memory: the folder indexes, the index's sets and the summary rows. Only a message whose answer is still open is read: one the index does not hold yet, one that has the words of a phrase, and one a `header` condition leaves. So `NOT` and `OR` are settled from the index as well, not only `AND`.
- **Matching, as accepted in D15.** `text` looks in all six fields, the others in their own; each word of a condition may be in another field, the words of a phrase in one. More than 16 words in a condition (`mailtext.MaxQueryWords`) is `unsupportedFilter`, which RFC 8621, 4.4.1 gives for a filter the server will not carry out. A condition without a letter or digit (`"--"`) matches no message.
- **The limit of a prefix** is not "read as an exact word" (4.9): that would make `kv` find nothing in a mailbox where it starts 5,000 words, which a person cannot tell from a real answer, and "5.2 as built" found the rule would change with a merge. Instead one query may look at 4 Mi dictionary keys in all its words and segments (`maxFindKeys`), and past that it is `unsupportedFilter` with a request for longer words. Two letters cost about 20,000 keys at 100,000 messages, so this is reached only by a filter of hundreds of very short words.
- **The phrase check** reads the newest 2,000 messages that have the words, as 4.9 says; a message after them is in no result, also not in that of a `NOT` around the phrase, and the log says how many were left out.
- **The summary cache is gone.** The rows of the index replace it (4.2). A message the index does not hold yet is read for a sort or `hasAttachment` at each query until it is indexed, as the indexer does within seconds of a delivery. Its row is made the same way as the index's (`store.SearchRow`, the sort keys cut to 64 bytes), so a sort gives the same order before and after.
- **A search does not wait for the indexer** after a start: it opens the index from disk itself, which at 100,000 messages takes part of the cold time below.
- **Damage.** A segment that a search finds damaged counts as not held for that search, so its messages are read; the indexer is told and makes it again (as in "5.4 as built").
- **A shared account** sees only the folders it may read: the loop is over the messages of those folders (step 7), and the index of the owner's mailbox is only asked about them. `TestSharedAccountSearchFromTheIndex` checks text, an address, a subject, `hasAttachment` and a sort.
- **`header` with a whole Message-ID** (the webmail's lookup of the message a reply answers, mkclient #1110) reads no message but those that have it: the store keeps a key of each message's Message-ID for threading (`Message.MayHaveID`), and a message without one is read. Any other `header` condition still reads the file of each message the rest leaves. The match is now of the whole id, as the webmail checks it anyway.
- **`Segment.Prefix`** gives the number of keys instead of a boolean, for the query's budget.

**Tests whose expectation changed on purpose.** None of the existing filter tests' answers changed: their words are whole words or starts of words, and they pass as they were. What changed:

- `TestEmailQueryOpensOnlyWhatMemoryLeavesOpen` runs its cases a second time with every message indexed, and then only a `header` condition opens files. Its last case, "with the summaries in the cache, a condition on the header settles an AND", is gone with the cache, and so is `TestSummaryCache`.
- `TestEmailQueryCombinesConditions` has a phrase and two word starts among its conditions and runs its 400 filters without an index, with half the messages indexed and with all of them.
- `FuzzEmailMessage` evaluates its filter, now with a phrase, through the `Reader`.
- The differential test of 5.4 (`TestIndexerDifferential`) asks `Handle.Find` instead of a lookup of its own, checks the rows, and checks that reading each message gives the same answer as the index.

New: `TestEmailQueryMatching` (a match inside a word and words apart, now not and now so; phrase, prefix, one letter, apostrophe, accents, Han and Katakana runs, `NOT` and `OR`, all three with no index, half of one and a whole one, counting the files read), `TestEmailQueryTooManyWords`, `TestEmailQuerySortsFromTheIndex`, `TestEmailQueryPhraseLimit`, `TestEmailQueryByMessageID`, `TestEmailQueryFollowsTheMailbox`, `TestSharedAccountSearchFromTheIndex`, `TestReaderMeets`, `TestReaderLimits`, `TestFind`, `TestFindTooBroad`, `TestFindInADamagedIndex` and `TestMessageIDKey`.

**The latency test** (`TestSearchLatency` in `internal/store`, `MK_SEARCH_SCALE=1 php bin/test --go -count=1 -v -timeout 40m -run TestSearchLatency ./internal/store`, about two minutes and 2 GB of temporary disk; Linux only, for `posix_fadvise`; without `-count=1`, `go test` spends many minutes after a pass on its cache, checking every file the test opened). It writes 100,000 messages as section 1 describes (1,963 MiB: 30% plain, 55% with HTML, 15% with an attachment of 20 to 150 KB; 80% in the Inbox), indexes them with the indexer (54 s; 17 MiB of index in memory), and posts the webmail's query (`limit` 50 and `calculateTotal`) to `jmapd`'s handler over HTTP. *Cold* is a new process whose folders were listed once, as the webmail lists the Inbox first, and then the page cache emptied for every file of the store; the first search then also opens the index. Measured on the machine of section 1 with other jobs running, the best of five warm:

| `Email/query` at 100,000 | matches | files read | cold | warm |
|---|---|---|---|---|
| `text`, a word in 0.1% | 100 | 0 | 227 ms | 76 ms |
| `text`, a word in 5% | 5,000 | 0 | 211 ms | 80 ms |
| `text`, the start of a word (`kvarta`) | 100 | 0 | | 84 ms |
| `text`, two letters (`kv`) | 31,038 | 0 | | 88 ms |
| `text`, two words | 100 | 0 | | 100 ms |
| `text`, no match | 0 | 0 | | 81 ms |
| `subject`, a word in 2% | 2,000 | 0 | | 83 ms |
| `text` and the last two months | 164 | 0 | | 82 ms |
| `text`, a phrase | 100 | 100 | | 108 ms |
| `hasAttachment` | 14,994 | 0 | | 113 ms |
| every message sorted by `from` | 100,000 | 0 | | 281 ms |
| `header` Message-ID | 1 | 1 | | 57 ms |
| no filter (the floor) | 100,000 | 0 | 152 to 269 ms, the folders read | 86 ms |

The test holds a text search to 300 ms warm and 1 s cold, which every row meets; the sort of all 100,000 messages by sender is held to 500 ms, as it is no search. Before, the same searches took 27 to 30 s warm and 61 s cold (section 1). Slice 5.7 measures section 1 again on the built index.

**5.6 as built** (#988). An extension's search and IMAP's `SEARCH` (`imapd/searchmatch.go`) answer from the index through `Handle.Find`, with the query parser and the matching of 5.5. Messages the index does not hold are read by the same `mailtext.Reader`, so nothing of the old scans is left for text. What section 4.10 leaves open, or says otherwise:

- **An extension's search looks in all six fields**, Bcc as well, which it did not before: as `text` in `Email/query`, so a phone finds what the webmail finds. The candidates are still chosen by folder, date and flag from memory first. There is no limit of messages or time any more, as in JMAP: in a mailbox whose index is not built yet, a search reads every message the index lacks. Over the limits of a query (16 words, `maxFindKeys`) the answer is the one a text that is too long already got.
- **IMAP's text keys** are `BODY`, `TEXT`, `SUBJECT`, `FROM`, `TO`, `CC` and `BCC`. `TEXT` is the six fields, not every header field as in RFC 3501. The string is read as a query of 4.4: `SUBJECT "annual report"` has IMAP's quotes, so it is two words in any order, and `SUBJECT "\"annual report\""` is the phrase. Over the limits of a query the answer is `NO [LIMIT]`.
- **Two passes in IMAP too**, as in "5.5 as built": the keys are evaluated from memory for every message of the folder, and only those still open are read, the newest first. So `NOT` and `OR` are settled from the index, and a flag or date narrows what a `HEADER` key reads, wherever it stands.
- **What IMAP still reads:** `HEADER`, which matches anywhere in the field as before, and the `SENT` dates, because the index's row has the moment a message was sent and not the date in the sender's own time zone, which RFC 3501 compares. `HEADER` with a whole Message-ID does not use the store's key as JMAP does.
- **An empty string** asks whether the field is there (`TO ""`), and every message has a `BODY ""`, as before.
- **The text is the index's**: of an HTML part what a person reads, no longer its tags, and only plain text and HTML parts, so not an attached `.csv`. IMAP found those before. `mailtext.SourceText`, IMAP's own reading, is gone. A message beyond the parser's limits has no words; IMAP searched its raw bytes.
- **The phrase check** reads the newest 2,000 messages that have the words, as in JMAP, and the log says how many were left out.

**Tests whose expectation changed on purpose:** none. The existing tests of `SEARCH`, `Search` and `Find` look for whole words or starts of words and pass as they were. `TestMessage` in `mailtext` no longer checks `SourceText`.

New: in `imapd`, `TestSearchMatching` (no index, half of one and a whole one, counting the files read), `TestSearchLimits`, `TestSearchPhraseLimit`, `TestSearchStaysInTheFolder` and `TestSearchIsTheSameWhileTheIndexIsBuilt` (200 random combinations of keys give the same in all three states); in `eas`, `TestSearchMatching`, `TestSearchPhraseLimit` and `TestSearchMoreThan5000Messages` (5,120 messages: the oldest is found, the total counts all, the last Range is given). A search that is too broad is tested in the store only (`TestFindTooBroad`). Neither protocol was timed at 100,000 messages; slice 5.7 measures.

**5.7 as built** (#989). Section 1 measured again, on the built index, with IMAP and an extension besides JMAP. The harness is `TestSearchMeasurement` in `internal/store` (`searchmeasure_test.go`, sharing the generator of the latency test): `MK_SEARCH_SCALE=1 php bin/test --go -count=1 -v -timeout 60m -run TestSearchMeasurement ./internal/store`, about 12 minutes here (80 s at 10,000, 9.5 minutes at 100,000) and 2.3 GB of temporary disk, Linux only. It checks the number of matches and of files read and prints the tables below; the times are the machine's, and the two limits of the design stay with `TestSearchLatency`.

How it was measured, and where it differs from section 1:

- **The mail** is generated as in section 1 by the generator of 5.5 (1,963 MiB at 100,000 messages instead of 2,296; 80% in the Inbox). Each size is a store of its own, not two mailboxes in one store. Nothing was measured on a real mailbox.
- **The searches:** JMAP is the webmail's `Email/query` (`limit` 50, `calculateTotal`) over HTTP to `jmapd`'s handler on loopback; IMAP is `SEARCH` in the selected Inbox over a pipe to `imapd`; the extension's search is in the whole mailbox for the first 50 results, over HTTP to the extension, which also opens those 50 to show them. One request at a time, the indexer not running.
- **The columns.** *No index*: today's code on the same mailbox before it is indexed, a new process with the folders read and the files in the page cache, one run; it reads every message the index does not hold, so this is what a search costs until the indexer has come to a mailbox. *Cold, first request*: a new process, the page cache emptied for every file of the store (`posix_fadvise(DONTNEED)`), and the search is its first request, so it also reads the folders and opens the index. IMAP has no such column, as a client selects the folder first. *Cold, folders read*: the same after the folders were read once, as in 5.5's latency test. Both cold columns are the median of three, with the longest in brackets. *Warm, 1st*: a new process with every file in the page cache; the search opens the index. *Warm, again*: the median of the next five.
- **The machine** is that of section 1: Docker Desktop on Windows 11 (WSL 2, kernel 6.6.87), 20 virtual CPUs, 15.6 GiB, Go 1.27.5 in the toolchain image, fsyncs left out while filling. Other projects' containers and this job's PHP test suite ran at the same time (and the Go suite during the 10,000 run), so the times are higher than on a quiet server. The two sizes are two runs of the same harness, 30 minutes apart (the run at 10,000 still had IMAP's `SENTSINCE`, below). The warm text searches of 5.5's latency test took 76 to 108 ms there, against the 298 ms at most here.

| search | 10,000: matches | no index | cold, folders read | warm, again | 100,000: matches | files read | no index | cold, first request | cold, folders read | warm, 1st | warm, again |
|---|---|---|---|---|---|---|---|---|---|---|---|
| JMAP `inMailbox` Inbox, newest 50 | 8,000 | 12 ms | 15 ms (16 ms) | 9 ms | 80,000 | 0 | 181 ms | 605 ms (730 ms) | 196 ms (207 ms) | 118 ms | 129 ms |
| JMAP `text`, a word in 0.1% | 10 | 3.30 s | 108 ms (115 ms) | 10 ms | 100 | 0 | 33.6 s | 668 ms (1.08 s) | 267 ms (346 ms) | 259 ms | 139 ms |
| JMAP `text`, a word in 5% | 500 | 3.35 s | 111 ms (116 ms) | 11 ms | 5,000 | 0 | 34.0 s | 805 ms (883 ms) | 336 ms (381 ms) | 216 ms | 101 ms |
| JMAP `text`, no match | 0 | 3.15 s | 108 ms (108 ms) | 9 ms | 0 | 0 | 33.9 s | 691 ms (817 ms) | 285 ms (361 ms) | 209 ms | 102 ms |
| JMAP `from`, the start of a name | 10 | 1.35 s | 99 ms (101 ms) | 10 ms | 99 | 0 | 12.8 s | 712 ms (956 ms) | 244 ms (291 ms) | 260 ms | 150 ms |
| JMAP `subject`, a word in 2% | 200 | 1.50 s | 103 ms (115 ms) | 9 ms | 2,000 | 0 | 13.6 s | 772 ms (842 ms) | 306 ms (329 ms) | 348 ms | 132 ms |
| JMAP `after` and `before`, one month | 170 | 12 ms | 14 ms (17 ms) | 8 ms | 1,699 | 0 | 180 ms | 558 ms (579 ms) | 126 ms (181 ms) | 130 ms | 88 ms |
| JMAP `text` and one month | 8 | 72 ms | 133 ms (164 ms) | 9 ms | 85 | 0 | 720 ms | 808 ms (830 ms) | 370 ms (539 ms) | 262 ms | 122 ms |
| JMAP `hasAttachment` | 1,507 | 1.32 s | 112 ms (935 ms) | 12 ms | 14,994 | 0 | 12.5 s | 766 ms (876 ms) | 397 ms (541 ms) | 285 ms | 153 ms |
| JMAP Inbox sorted by `from` | 8,000 | 1.04 s | 130 ms (133 ms) | 16 ms | 80,000 | 0 | 10.9 s | 1.04 s (1.29 s) | 511 ms (535 ms) | 417 ms | 280 ms |
| IMAP `TEXT`, a word in 0.1% | 10 | 2.47 s | 132 ms (170 ms) | 12 ms | 100 | 0 | 26.3 s | (after SELECT) | 362 ms (363 ms) | 151 ms | 71 ms |
| IMAP `TEXT`, no match | 0 | 2.44 s | 138 ms (182 ms) | 6 ms | 0 | 0 | 26.0 s | (after SELECT) | 354 ms (379 ms) | 188 ms | 78 ms |
| IMAP `SUBJECT`, a word in 2% | 200 | 1.05 s | 125 ms (178 ms) | 6 ms | 2,000 | 0 | 11.5 s | (after SELECT) | 280 ms (316 ms) | 284 ms | 157 ms |
| IMAP `TEXT` and one month | 8 | 58 ms | 109 ms (113 ms) | 7 ms | 85 | 0 | 557 ms | (after SELECT) | 353 ms (398 ms) | 203 ms | 79 ms |
| Extension search, a word in 0.1% | 10 | 3.22 s | 147 ms (252 ms) | 18 ms | 100 | 50 | 32.7 s | 1.03 s (1.08 s) | 595 ms (664 ms) | 393 ms | 298 ms |
| Extension search, no match | 0 | 3.00 s | 132 ms (165 ms) | 20 ms | 0 | 0 | 32.0 s | 990 ms (1.04 s) | 550 ms (577 ms) | 316 ms | 219 ms |

The rows of IMAP's `SENTSINCE` are left out: it is one of the keys IMAP still answers by reading every message (5.6 as built). At 10,000 it gave 131 matches, read all 8,000 files of the Inbox and took 0.8 s warm and 2.9 s cold; at 100,000 the session ended without an answer during the cold run, which is not explained yet and is item #1221.

*Later (#1221):* that session was ended by IMAP's write deadline, not by the search. The deadline was the reply before's. The answer at 100,000, about 8 KB, is longer than the 4 KiB buffer, so part of it was written before the flush that would have reset the deadline. After a cold search of minutes, that deadline had run out. Every reply line now has its own `WriteTimeout`, and the row is back in the harness. Run again on 2026-12-16 at 100,000, it gave 1,314 matches and read all 80,000 files of the Inbox, in 6.2 s warm and cold. That is not a cold time, though: since #1327 the Go tests' temporary folder is in memory (tmpfs), so emptying the page cache no longer makes the harness's cold columns cold.

**Indexing.** At 100,000 the indexer took 64 s (0.64 ms a message, files in the page cache, no fsyncs), at 10,000 5.9 s (0.59 ms). The index of 100,000 messages takes 53.8 MiB on disk in 13 files (section 4.3 designed 65 MiB) and 17.7 MiB counted for the memory budget; the heap grew by 16.8 MiB when it was opened.

Each phase alone, with one goroutine:

| phase | 10,000 | 100,000 |
|---|---|---|
| read the folders from disk, cold | 49.97 ms | 446.75 ms |
| open the index and look up a word, cold | 103.60 ms | 253.14 ms |
| read the folders from disk, warm | 34.09 ms | 406.44 ms |
| open the index and look up a word, warm | 120.74 ms | 95.61 ms |
| look up a word in the open index | 3.83 ms | 25.12 ms |
| list the folder indexes (in memory) | 9.40 ms | 101.95 ms |
| reconcile the index with the folders, as at a start | 9.42 ms | 257.53 ms |

What the numbers say:

1. **A text search over 100,000 messages takes at most 298 ms warm** in every protocol, where it took 27 to 30 s in section 1 and 26 to 34 s here without the index (a word or an address alone; with a month, which narrows what is read, 0.6 to 0.7 s). The first search after a start opens the index and took at most 393 ms with the files in the page cache.
2. **The limits of the design hold** for every text search: under 300 ms warm and under 1 s cold, the latter at most 595 ms here. A search that is the very first request of a process with nothing in the page cache took at most 1.03 s (the longest of three runs is in brackets), as it also reads the folders of 100,000 messages: the 1 s of the design was set for the search, with the folders read, as 5.5 measures it.
3. **What is left is the floor** of section 1, item 4: listing the Inbox of 80,000 messages, which every query pays, now with the index's rows for the sort by sender.
4. **Without the index nothing became faster.** A mailbox whose index is not built yet is searched by reading what the index lacks, as before, so the search time of today depends on the indexer having come to the mailbox; it indexes 100,000 messages in about a minute after a start, the newest first (5.4 as built).
5. **IMAP searches as fast as JMAP; the extension's search is the slowest**, because it also reads the files of the 50 results it shows, which JMAP and IMAP leave to a later request: its warm search is just under the 300 ms, and its first request after a cold start is just over 1 s.

Risk 7 of `MAILSERVER.md` is closed for search with these numbers.

### Decisions for the owner

The owner accepted both recommendations on 2026-12-12, and the new matching of 4.4 (slice 5.5). D13 is in section 2 of `MAILSERVER.md` since 5.4, D14 since 5.6.

| # | Decision | Recommendation |
|---|---|---|
| D13 | The words of an expunged message stay in a segment file, unreadable through every protocol, until the purge rewrites it: after 5 minutes of quiet and at most 1 hour after the expunge (4.7). The alternative is to rewrite the segments at every expunge, about 1 s of disk work at 100,000 messages, each time a client deletes a message | accept the bound of an hour and write it into section 2 of `MAILSERVER.md` |
| D14 | IMAP `SEARCH` from the word index (matching from the start of words) or by scanning (a match anywhere inside a word, as the RFCs write it) | the word index, as JMAP and extensions, so a phone and the webmail find the same mail; a mailbox of 100,000 messages cannot be scanned in an IMAP client's timeout |
