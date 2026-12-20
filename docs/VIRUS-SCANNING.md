# Virus scanning: design

Work item #938, slice 0 of item #685. This note designs virus scanning for mk-mail: a scanner interface, ClamAV's clamd as the first scanner behind it, where a scan sits in the receive and submission paths, what each verdict does, and the container that runs clamd. It also lists which outside scanners work today with no code. It changes no code. The implementation slices are in section 10 and the owner's decisions in section 12. Each decision has a default.

The owner asked for this on 2026-12-09 and 2026-12-11: virus scanners that integrate with Mailkern easily. Today mk-mail checks SPF, DKIM and DMARC, scores spam (rules, GTUBE, the learning filter), applies each tenant's spam policy and allow and block lists, and keeps the quarantine. Nothing looks inside attachments. The spam rule for executable attachments (section 4 of `MAILSERVER.md`) judges a file by its name and type, not by what it contains.

## 1 What was measured

The design rests on a run of the official image on this PC on 2026-12-12: `clamav/clamav:stable`, which was ClamAV **1.5.5**, digest `sha256:cc5dfc094ba3afcec914ce00a860e9263d24ac6625131fc69c943cdd2bae5f56`, 405 MB. It ran in throwaway containers that were stopped afterwards. A probe script outside the repository talked clamd's protocol over TCP, as mk-mail's client will. The host was Docker Desktop on Windows 11 with other jobs running, so the times are an upper bound.

| What | Result |
|---|---|
| The image | Entrypoint `/init` starts clamd, freshclam and clamav-milter. clamd listens on TCP 3310 and `/tmp/clamd.sock`, and runs as `clamav` (uid 100, gid 101). Its health check is `clamdcheck.sh`, which sends `PING` to 3310 and expects `PONG`, with a start period of 6 minutes. |
| Signatures in the image | `main.cvd`, `daily.cvd` and `bytecode.cvd`, about 110 MB, as old as the image's build. clamd warns when they are more than 7 days old. An empty named volume on `/var/lib/clamav` is filled from the image on first start, so the first start needs no download. |
| Start-up with the full signatures | clamd answered about 30 s after the container started. It then used **about 950 MiB of memory** at rest. |
| `VERSION` | `ClamAV 1.5.5/28196/Sun Nov 29 06:25:42 2026`: the engine, the daily signature version and its date. With no official database it is `ClamAV 1.5.5` alone. |
| EICAR as a plain stream | `stream: Eicar-Test-Signature FOUND`, 23 ms |
| EICAR as a base64 attachment in a MIME message | `stream: Eicar-Test-Signature FOUND`, 86 ms. clamd parses the mail itself and decodes the parts. |
| EICAR inside a zip inside an attachment | `stream: Eicar-Test-Signature FOUND`, 24 ms |
| A clean message, 1 MiB random attachment | `stream: OK`, **1.9 s** |
| A clean message of about 25 MiB (an 18 MiB random attachment, base64) | `stream: OK`, **15 to 26 s** |
| A clean message of about 25 MiB, text attachment | `stream: OK`, 3.3 s |
| 18 MiB random bytes, not mail | `stream: OK`, 4.9 s |
| A 99 MiB stream | `stream: OK`, 12 s |
| A 101 MiB stream | `INSTREAM size limit exceeded. ERROR` (the image's `StreamMaxLength` is 100 MiB) |
| A 120 MiB stream | clamd closed the connection and gave **no reply** |
| The image with no database in `/var/lib/clamav` | `/init` ran freshclam once ("Updating initial database") and downloaded all three databases, even with `CLAMAV_NO_FRESHCLAMD=true`. |
| clamd started directly (`clamd --foreground`), with one test signature only | Answered in under a second, used **10 MiB**, and found EICAR plain, in a base64 attachment and in a zip, as `Mailkern.Test.EICAR.UNOFFICIAL`. A clean 1 MiB message took 0.1 s. |

What follows from this:

- **A scan costs real time.** A large clean message can take 15 to 30 s on a busy host, because clamd decodes the parts and matches them against millions of signatures. So the scan has its own timeout (60 s), and mk-mail limits how many scans run at once. A sending server waits up to 10 minutes for the reply to the final dot (RFC 5321, section 4.5.3.2.6), so 60 s is safe.
- **clamd's stream limit must be above Mailkern's message ceiling** (50 MiB). The image's 100 MiB is enough. Our `clamd.conf` sets it explicitly anyway, so a change of the image's default cannot shrink it.
- **A connection closed without a reply** is a possible answer, and the client must treat it as "not scanned".
- **The tests need no download and no real virus.** A clamd started directly with one signature line (an MD5 hash of the EICAR file, not the file itself) starts in a second and finds EICAR however it is packed. The official signatures are for production only (section 11).

## 2 Where a scan fits

mk-mail takes mail in three ways: on port 25 from other servers, on submission from the tenant's own users (SMTP 587 and 465, and JMAP's `EmailSubmission` through `smtpd.Submit`), and into a mailbox without SMTP (IMAP `APPEND`, JMAP `Email/import` and `Email/set`, and the mailbox import of M8.5). A fourth case is a message that is already stored.

### 2.1 Port 25, at the end of DATA, before the reply

This is the main place and the one item #685 asks for. The message is complete in the spool, and nothing has been answered yet.

- **Where in the code:** inside `verdictGate.judge` (`mailserver/internal/smtpd/verdict.go`). It is a new stage between DMARC (stage 8) and the rules (stage 9) of section 4 of `MAILSERVER.md`: after the strict parse (stage 6), so a message beyond our parse limits is refused before it costs a scan, and before the spam score, so a virus is decided whatever the score. The gate reads the spooled message through `Contents`, exactly the bytes that will be stored.
- **Only when someone wants it:** the scan runs when at least one recipient's tenant has scanning on (section 3). When nobody has it on, nothing changes, not even the time.
- **Allow lists do not skip it.** An allow-listed sender is still scanned, as GTUBE and DMARC `p=reject` still apply to it. An allow-list entry is how a forged sender would try to get through.

What each outcome does there:

| Outcome | SMTP answer | Trace | Quarantine list | Spam policy |
|---|---|---|---|---|
| **Reject** (infected, and every recipient's policy rejects) | `550 5.7.1 Message refused: it contains a virus (<name>) (trace tr_…)`. Nothing is stored and we send no bounce, so there is no backscatter. The sending server tells its user. | `virus_verdict` (result `infected`, the names, the engine and signature version, the time) and then `rejected` with the code. The tenants' traces get it as for a spam reject. | nothing | not consulted: the spam score is not computed, as the message is refused before stage 9 |
| **Quarantine** (infected, and a recipient's policy says quarantine; or some recipients reject and others take it) | `250 2.0.0 Ok: queued as tr_…`. One SMTP answer covers every recipient, as with spam. | `virus_verdict`, then per copy `quarantined` with `reason: "virus"` and the names | one row per copy, as a spam hold, marked as held for a virus (section 8) | the spam score is still computed and recorded, but a copy held for a virus stays held whatever the score |
| **Tag** (infected, delivered to Junk with a header) | `250` | `virus_verdict`, `stored` in Junk | nothing | the copy goes to Junk |
| **Not scanned, fail closed** (scanner down, timeout, scanner error) | `451 4.3.0 The message could not be checked for viruses; try again later (trace tr_…)`. Sending servers retry for days, so an outage delays mail and loses none. | `virus_verdict` (result `unscanned` and the reason), `rejected` with 451 | nothing | not consulted |
| **Not scanned, fail open** | `250` | `virus_verdict` (`unscanned`, the reason), then the usual events | as the spam verdict decides | applies as today, and the stored copy carries `X-Mailkern-Virus: unscanned (<reason>)` |
| **Clean** | as today | `virus_verdict` (`clean`, engine, time) | as today | applies as today |

**Tag is not offered for an infected message.** The point of scanning is that the user never has the file. Junk is a folder every client shows and opens attachments from. The only place a "deliver with a mark" outcome makes sense is a message that could not be scanned, and that is the fail-open setting.

**Several recipients with different policies.** SMTP gives one answer to DATA, as for spam (section 4 of `MAILSERVER.md`). The same rule applies:

- The scan runs when any recipient's tenant has scanning on. A recipient whose tenant has it off gets the message as today, even an infected one: that is what turning it off means.
- Infected: rejected only when every recipient's policy rejects. Otherwise the message is taken, and each recipient whose policy rejects or quarantines gets the copy in quarantine.
- Not scanned: if any recipient's tenant fails closed, the whole message gets `451` and the sender retries for all of them. A fail-open tenant then waits on another tenant's choice. This is the only way to keep one answer honest, and it lasts only while the scanner is away.
- Each copy's outcome is the stricter of the virus outcome and the spam outcome: reject, then quarantine, then tag, then accept.
- The shared `virus_verdict` event says `mixed_policies` when the recipients' tenants differ, and names no tenant's settings, as `spam_verdict` does.

**A full quarantine (#1549).** Each tenant's quarantine has a cap (section 4 of `MAILSERVER.md`). When a copy would be held for a virus while its tenant's held total is past the backstop (1.5 times the cap, mk-mail's own count), the whole message is refused at the end of DATA with the reject answer above, `550 5.7.1 Message refused: it contains a virus (<name>) (trace tr_…)`. A virus copy is never filed into Junk instead, as a spam copy past the backstop is. The trace has `virus_verdict` and then `rejected` with `why: "quarantine_full"`; the counter `virus_quarantine_full` counts it. Below the backstop, the cap is kept by evicting the oldest held copies, a virus copy like any other.

### 2.2 Submission (outbound), before the hand-over

A mailbox that sends a virus is usually a compromised mailbox or an infected PC. Scanning outbound mail protects the recipients and the tenant's sending reputation at SES.

- **Where in the code:** a `scanGate` Delivery in `session.data` (`mailserver/internal/smtpd/session.go`), directly around `outboundDelivery`. It sits inside the sender check and the header fixer, so it reads the message as it will be sent. `outboundDelivery` gains a `Contents` method: from the local spool copy when there is one, otherwise from the buffer it already keeps for the relay (at most 10 MiB). The scan runs in `Commit`, before `Relay`, so an infected message is never handed to the sending path and never stored locally either: all or nothing, as today.
- **JMAP sending is covered by the same gate.** `EmailSubmission` goes through `smtpd.Submit`, which builds the same Delivery chain as a submission's DATA. Any later sending path that uses `Submit` gets the scan too.
- **API key logins** (an application sending over SMTP with an API key) are scanned the same way. The HTTP sending API (`POST /v1/messages`) does not pass through mk-mail, so it is not covered. SES refuses some attachment types itself, but it does not scan for viruses.

| Outcome | Answer to the client | Trace | Quarantine list | Spam policy |
|---|---|---|---|---|
| **Reject** (infected) | `554 5.7.1 Message not sent: it contains a virus (<name>) (trace tr_…)`. The mail program shows it to the user. Nothing went out. JMAP gives the `SetError` `forbiddenToSend` with the same text. | `submitted`, `virus_verdict` (`infected`), `rejected`, in the sender's tenant's trace | nothing (there is no outbound quarantine) | not used: submission has no spam verdict |
| **Not scanned, fail closed** | `451 4.3.0 The message could not be checked for viruses; try again later (trace tr_…)`. The mail program keeps it in the outbox and tries again. JMAP gives `serverUnavailable`. | `virus_verdict` (`unscanned`), `rejected` | nothing | not used |
| **Not scanned, fail open** | `250`, sent as today | `virus_verdict` (`unscanned`) | nothing | not used |
| **Clean** | as today | `virus_verdict` (`clean`) | nothing | not used |

Quarantine and tag have no meaning outbound: a message is either sent or not. **Each outbound detection is also counted on the mailbox** (`virus_outbound` in the mailbox page's sending section), because it is a sign that the mailbox or the PC behind it is compromised. Whether a few detections should pause the mailbox's sending automatically is decision D19.

### 2.3 Mail that enters a mailbox without SMTP

- **IMAP `APPEND`, JMAP `Email/import` and `Email/set`.** These are the user's own messages: drafts, sent copies, messages a mail program moves from a local folder. They are not scanned. A user who appends a file has it already, and refusing an `APPEND` breaks mail programs' sync in ways they handle badly. Any copy a user then sends is scanned on submission (2.2).
- **The mailbox import (M8.5, slices I2, I3 and I5).** Mail moved in from Microsoft 365 or an IMAP server is old mail that has never passed our scanner. The engine (`mailserver/internal/migrate`, slice I2) calls the same `Scanner` before each append. An infected message goes to the tenant's quarantine with `reason: "virus_import"` instead of into the folder, so nothing is lost and the owner can release it. A message that cannot be scanned is imported and counted. An import must not stop because the scanner is busy. The import's summary counts both. There is no SMTP answer, and the trace has a `virus_verdict` event under the import's own trace id. This is decision D21, and it waits until slice I2 exists.

### 2.4 Messages already stored: a rescan

A message clean today can match a signature published tomorrow. That is how most real outbreaks are caught after the fact.

- **What a rescan is:** an owner's action on a mailbox or a tenant (`mailboxes.virus_scan`, scope `mailboxes:write`, an MCP tool, and a button on the mailbox page), or a scheduled task after each signature update for mail received in the last N hours. mk-mail scans the stored files with the same `Scanner`, at most two at a time so it never competes with live mail, and reports.
- **What a hit does:** a report first. The message is listed with its folder and UID, and a `virus_verdict` event with `rescan: true` is written into the message's own trace, with a seq in a range of its own above `FlagSeqBase`. Optionally the owner moves it into quarantine (`reason: "virus_rescan"`). For mail programs that is an expunge from the folder they see, so it is never done without the owner's choice.
- There is no SMTP answer. The spam policy is not involved.
- **Cost:** with the full signatures, about 2 s of one core per MiB of attachments, as measured (section 1). A mailbox of 10 GB is hours of CPU. The rescan therefore runs in the background, is resumable, and the scheduled form is limited to recent mail.
- This is the last slice (section 10) and decision D22.

## 3 The tenant's policy

Virus scanning is a setting of the tenant, next to its spam policy, and is read the same way. It travels in the recipients answer and the auth answer of the control plane, cached as they are.

| Field | Values | Default |
|---|---|---|
| `virus_scan` | `on`, `off` | `on` once the platform has a scanner (D15) |
| `virus_action` | `reject`, `quarantine` | `reject` (D16) |
| `virus_unscanned` | `defer` (fail closed, `451`), `accept` (fail open, delivered with `X-Mailkern-Virus: unscanned`) | `defer` (D17) |
| `virus_outbound` | `on`, `off` | `on` (D18) |

- **Storage.** Four columns on `mail_spam_policies` (a migration, so a schema change for the owner's yes), with `SpamPolicy::parse` and `toInternal` extended. They are returned by `spam_policy.get` and set by `spam_policy.update` (scope `spam:write`, audited with before and after). Each is an MCP field of the existing tools.
- **The wire.** The recipients answer gains `virus_policy: {scan, action, unscanned}`, and the auth answer gains `virus_outbound` and `virus_unscanned` for the account's tenant. A control plane that sends neither is read as scanning off, so an mk-mail that is newer than its control plane changes nothing. `controlplane.decodeVirusPolicy` refuses any other value, and an answer it refuses counts as the control plane being away, as with `spam_policy`.
- **The control plane away.** mk-mail then uses the platform defaults of D15 to D18, as it uses `spam.DefaultThresholds` today.
- **The platform switch.** Without a scanner address (section 5) nothing is scanned, whatever the tenants say. The *Spam* tab then says "Virus scanning is not available on this server", and the settings are kept but greyed out.

## 4 The scanner interface

A new package `mailserver/internal/scan` holds the interface, the limits and the decision, and `mailserver/internal/scan/clamd` holds the first scanner. Both use the standard library only (`net`, `encoding/binary`, `bufio`), so `DEPENDENCIES.md` does not change and no Go module is added.

```go
package scan

// Result is what a scanner found.
type Result string

const (
	Clean     Result = "clean"
	Infected  Result = "infected"
	Unscanned Result = "unscanned" // the scanner could not say; Reason says why
)

// Verdict is one scan's answer. A scanner never returns an error: every failure is Unscanned with a Reason, so
// the caller has one value to decide on and the policy alone decides what a failure means.
type Verdict struct {
	Result     Result
	Names      []string      // what was found: at most 8, each at most 128 printable ASCII bytes
	Reason     string        // Unscanned: "unavailable", "timeout", "busy", "too_large", "error"
	Engine     string        // "clamav 1.5.5"
	Signatures string        // "28196"; "" when the scanner does not say
	Bytes      int64         // what was sent to the scanner
	Took       time.Duration // from the call to the answer, the wait for a free slot included
}

// Message is what a scanner reads: the message as it will be stored or sent, and its parse when there is one, so
// a scanner that takes one file at a time (ICAP) can walk the parts without parsing again.
type Message struct {
	R      io.ReaderAt
	Size   int64
	Parsed *mimeparse.Message // nil when the path did not parse it (submission)
}

// Scanner is a virus scanner behind a socket.
type Scanner interface {
	Name() string // "clamav", "icap": for the trace and the logs
	Scan(ctx context.Context, m Message) Verdict
	Status(ctx context.Context) Status // reachable or not, engine, signatures and their date
}

// Status is what the health page and the admin UI show.
type Status struct {
	Reachable      bool
	Engine         string
	Signatures     string
	SignaturesDate time.Time // zero when unknown
	CheckedAt      time.Time
}
```

- **`scan.Limit(s Scanner, l Limits) Scanner`** applies the limits of section 5 around any scanner, so each scanner stays small. It handles the size check (`too_large` without connecting), the semaphore (`busy` when no slot frees before the deadline), the timeout through the context (`timeout`), and the cutting of names to the bounds above.
- **`scan.Decide(v Verdict, policies []Policy) Outcome`** is the decision of section 2.1 for several recipients, next to `DecideLearned`. It is a pure function with a table test.
- **`scan.Header(v Verdict) string`** is the `X-Mailkern-Virus` value, below.
- **A fake for tests:** `scan.Fixed(Verdict)` returns a set verdict, so `smtpd` tests run without a socket.

### The clamd client

`clamd.New(addr string) scan.Scanner`, where `addr` is `tcp://host:port` or `unix:///path`.

- **Scan:** dial, with the context's deadline on the connection; write `zINSTREAM\0`; write the message in chunks of 64 KiB, each a 4-byte big-endian length followed by the bytes; write the zero-length chunk; read the reply up to the NUL, at most 1 KiB.
- **Reading the reply** (`parseReply`, fuzzed as `FuzzParseReply`):
  - `stream: OK` is `Clean`.
  - `stream: <name> FOUND` is `Infected` with that name.
  - `INSTREAM size limit exceeded. ERROR` is `Unscanned`, `too_large`.
  - any other `… ERROR` is `Unscanned`, `error`.
  - a closed connection with no reply (measured at 120 MiB), anything unreadable, or a reply over 1 KiB is `Unscanned`, `error`.
- **A write that fails mid-stream** still reads the reply, because clamd answers the size limit and then closes.
- **One connection per scan.** clamd's connections are cheap and on the same host. There is no pool to go stale, and the semaphore bounds the number of connections.
- **Status:** `zVERSION\0`, parsed from `ClamAV 1.5.5/28196/Sun Nov 29 06:25:42 2026` into the engine, the signatures and their date. It is asked every 5 minutes and at start, and kept for the health answer.
- **Not used:** `SCAN` and `CONTSCAN` with a path (they need a shared file system), `IDSESSION` (a pool by another name), and clamav-milter. mk-mail is not a milter host, and the milter is switched off in the container.

### Other scanners behind the same interface

- **ICAP (RFC 3507), the likely second.** Most commercial engines offer an ICAP server: Sophos, Kaspersky, ESET, Trend Micro, Trellix, Broadcom, and c-icap with ClamAV for a free one. The client sends `RESPMOD` with the message, or each part from `Message.Parsed`, as an encapsulated HTTP body, using `Preview` and `Allow: 204`.
  - `204` is clean.
  - An infection is reported in a vendor header, `X-Infection-Found` (`Threat=<name>`), `X-Violations-Found` or `X-Virus-ID`. The client reads all three, and a test for each comes from that vendor's documentation.
  - It is a slice of its own, once the owner names a scanner to support. It can be tested against c-icap in a throwaway container (D20).
- **Not recommended: cloud scanning APIs** that take a file over HTTPS. They would send the tenants' mail to a third party, which needs a data processing agreement and the tenants' consent. Hash-only lookups miss anything new.
- **The interface does not fit a scanner that wants to change the message** (strip an attachment and deliver the rest). That is deliberate: Mailkern refuses or holds a message, it never alters one, so a signature (DKIM) and what the user sees stay the sender's.

## 5 Limits and failure

The platform's settings are environment variables on mk-mail. They are an environment change in `docker-compose.yml`, so they need the owner's yes.

| Setting | Meaning | Default | Bounds |
|---|---|---|---|
| `MK_MAIL_SCAN_ADDR` | the scanner, `tcp://clamav:3310` or `unix:///…`; empty is no scanning | empty in `docker-compose.yml` until the owner turns it on; `tcp://clamav:3310` in the clamav slice's e2e stack | |
| `MK_MAIL_SCAN_TIMEOUT` | one scan, the wait for a slot included | `60s` | 5 s to 300 s |
| `MK_MAIL_SCAN_MAX_BYTES` | the largest message sent to the scanner | the message size limit (25 MiB) | at most the 50 MiB ceiling, and below clamd's `StreamMaxLength` |
| `MK_MAIL_SCAN_CONCURRENCY` | scans at once, across port 25 and submission | `4` | 1 to 32, and at most clamd's `MaxThreads` |

- **Size.** By default every message mk-mail accepts can be scanned, so `too_large` does not happen. If the owner lowers the limit, a larger message is `Unscanned`, `too_large`. Fail closed then answers `552 5.3.4 Message too large to be checked for viruses`, a permanent answer, because a retry cannot help. Fail open delivers it marked.
- **Time.** Measured at up to 26 s for a 25 MiB message on a busy host (section 1), so the 60 s default has twice that in hand. A timeout is `Unscanned`, `timeout`.
- **Concurrency.** A scan takes about one core. Four at once leaves the rest of the host for mail. When all four slots are taken, a fifth waits within its own timeout, and then gets `busy`, which follows the policy. Under a flood this is natural back-pressure: fail closed answers `451` and the senders retry later.
- **The scanner is down or starting.** The connection is refused or the dial times out, so `Unscanned`, `unavailable`, and the policy decides. Fail closed (the default) defers all scanned mail with `451` until clamd is back. That includes the 30 s to a minute while clamd loads its signatures after a restart. mk-mail does **not** wait for clamd to start (no `depends_on` on it), so mail that needs no scan is never held up by it.
- **The health answer** says the scanner's state, its engine and the age of its signatures. Signatures more than 2 days old are a warning (`scan_signatures_stale`), which the platform dashboard shows. Unreachable for more than 5 minutes is a warning too. Neither makes mk-mail unhealthy: mk-mail itself is fine, and taking it out of service would stop all mail.
- **Counts** (mk-mail's counters, as the `spam_*` ones): `virus_clean`, `virus_infected`, `virus_unscanned_<reason>`, `virus_deferred`, `virus_outbound_infected`, and `scan_ms` as a running total for the average.

## 6 The container

### What changes in which file

These are compose and Dockerfile changes, so each needs the owner's yes before its pull request merges. The files below are the design; where the built ones differ, and why, is in section 10, "V2 as built".

**New: `docker/clamav/Dockerfile`**, so the image is pinned and our settings are part of it, reviewed like code:

```dockerfile
# ClamAV for mk-mail's virus scanning (docs/VIRUS-SCANNING.md). Pinned like the Go image: tag and digest here only.
FROM clamav/clamav:1.5.5@sha256:<digest of the tag, taken when the slice is built>
COPY clamd.conf freshclam.conf /etc/clamav/
```

**New: `docker/clamav/clamd.conf`**. These are the settings that differ from the image's or matter enough to write down:

```
TCPSocket 3310
LocalSocket /tmp/clamd.sock
User clamav
Foreground yes
LogTime yes
LogClean no
LogFile /dev/stdout
StreamMaxLength 60M          # above Mailkern's 50 MiB ceiling plus our header fields
MaxThreads 8                 # at least MK_MAIL_SCAN_CONCURRENCY
MaxQueue 32
ReadTimeout 120
ScanMail yes
ScanArchive yes
ScanPDF yes
ScanOLE2 yes
ScanHTML yes
PhishingSignatures yes
HeuristicAlerts yes
AlertEncrypted no            # decision D23
AlertExceedsMax no           # decision D23
ConcurrentDatabaseReload yes # decision D24
SelfCheck 600
```

**New: `docker/clamav/freshclam.conf`:** `DatabaseMirror database.clamav.net`, `Checks 12` (every 2 hours), `NotifyClamd /etc/clamav/clamd.conf`, `DatabaseOwner clamav`, `UpdateLogFile /dev/stdout`.

**`docker-compose.yml`**, a new service and a volume:

```yaml
  # Virus scanning (docs/VIRUS-SCANNING.md): clamd for mk-mail on clamav:3310 inside this stack only. No port is
  # published: clamd's protocol has no login. freshclam in the same container keeps the signatures current.
  clamav:
    build:
      context: ./docker/clamav
    environment:
      CLAMAV_NO_MILTERD: "true"
    volumes:
      - clamav-db:/var/lib/clamav
    read_only: true
    tmpfs:
      - /tmp:size=64m
      - /run:size=8m
      - /var/log/clamav:size=16m
    cap_drop: ["ALL"]
    cap_add: ["CHOWN", "SETUID", "SETGID", "DAC_OVERRIDE"]
    security_opt: ["no-new-privileges:true"]
    mem_limit: 3g
    healthcheck:
      test: ["CMD-SHELL", "clamdcheck.sh"]
      interval: 30s
      timeout: 10s
      retries: 3
      start_period: 360s
    stop_grace_period: 30s
    restart: unless-stopped
```

The `volumes:` list at the end of the file gets `clamav-db:`. The `mk-mail` service gets `MK_MAIL_SCAN_ADDR: ${MK_MAIL_SCAN_ADDR:-}` and the three limits, each `${…:-}`, so nothing changes until the owner sets the address in Coolify. **No `depends_on`** between mk-mail and clamav, for the reason in section 5.

The capability set is the one the image's `/init` needs to drop from root to `clamav` and own its directories. It is verified in the slice by starting the container with exactly this set. Anything it does not need is taken out, and if `read_only` cannot work with the image's init, the slice says so and asks before leaving it out.

**`compose.local.yml`**, under the profile `mailserver`:

- a service `clamav-e2e` built from the same Dockerfile, but with `entrypoint: ["/bin/sh", "-c"]` and a command that writes the one test signature (section 11) into a `tmpfs` on `/var/lib/clamav` and runs `clamd --foreground`. So no freshclam, no download, a start in about a second, and 10 MiB of memory.
- `mk-mail-e2e` gets `MK_MAIL_SCAN_ADDR: tcp://clamav-e2e:3310`.
- A second service, `clamav-full`, under its own profile `clamav-full`, runs the real image with the full signatures, for a person to try by hand. The tests never start it.

**`.env.example`**: the four `MK_MAIL_SCAN_*` variables, each commented.

**Not changed:** `mailserver/Dockerfile` (the client is Go in mk-mail, and the image stays scratch), the CI workflows (the e2e suite already runs `compose.local.yml`'s `mailserver` profile), and the licence files. ClamAV is GPL-2.0 and runs as a separate program that mk-mail talks to over a socket, so no ClamAV code is in Mailkern. Whether `THIRD-PARTY-LICENSES.md` should list the image is for the licence track, not this design.

### Resources

- **Memory:** about 950 MiB at rest with the full signatures (measured). With `ConcurrentDatabaseReload yes` (ClamAV's default) clamd loads the new signatures beside the old ones and then swaps them, so it briefly needs about twice that, a little under 2 GiB. `mem_limit: 3g` leaves room for scans. Whether the production host has this to spare is the owner's to say (D24). I have not looked at production for this design.
- **Disk:** about 110 MB of signatures in `clamav-db`, and as much again while freshclam tests a download.
- **CPU:** about one core for each running scan (section 5).

## 7 Signature updates

- **freshclam runs in the same container** (the image's `/init` starts it as a daemon) and checks 12 times a day. A check that finds a new `daily` downloads a small diff (CDIFF). clamd is told (`NotifyClamd`) and reloads. `SelfCheck 600` reloads within 10 minutes in any case.
- **The first start needs no download:** the image carries signatures as old as its build, and the empty volume is filled from them. freshclam brings them up to date within minutes.
- **The ClamAV mirror's rules.** The mirror (`database.clamav.net`, a CDN) limits how often one address may download. It refuses freshclam versions that are past their end of life, and answers too many requests with a cool-down (HTTP 429). Twelve checks a day from one host is well inside that.
  - It also means **the image must be kept current**: a ClamAV release left a year behind stops getting signatures.
  - The image's digest goes into the security-update track, as the Go image's does (#970 was such an update). The stale-signatures warning of section 5 is the alarm if that is missed.
- **Tests never download** (section 11): the test container has its one signature and no freshclam.
- **Signatures from third parties** (for example the commonly used unofficial sets for phishing and malware links) are not added by default. They have their own terms and more false positives. They would be one more `freshclam.conf` line each, if the owner wants them later.
- **What a detection records:** the engine and the signature version are in every `virus_verdict` event. A detection can then be traced to the signatures that made it, and a false positive can be reported to ClamAV with that version.

## 8 Trace, headers, admin UI, API

### The trace

A new event, `virus_verdict`, is added to `trace.known` (`mailserver/internal/trace/trace.go`) and to `MailTrace::EVENTS` (`src/MailServer/MailTrace.php`). Its data, with no message body ever:

| Field | |
|---|---|
| `scanner` | `clamav` |
| `engine`, `signatures` | `clamav 1.5.5`, `28196` |
| `result` | `clean`, `infected`, `unscanned` |
| `names` | at most 8, each at most 128 bytes (only with `infected`) |
| `reason` | only with `unscanned` |
| `bytes`, `took_ms` | |
| `outcome` | what was done: `accept`, `quarantine`, `reject`, `defer` |
| `direction` | `inbound`, `outbound`, `import`, `rescan` |
| `mixed_policies` | when the recipients' tenants differ, as `spam_verdict` |

- The `quarantined` event gains `reason` (`spam`, `virus`, `virus_import`, `virus_rescan`) and, with a virus, `names`.
- A message refused at the end of DATA has reached its tenants, as a spam reject has, so the event goes into each recipient tenant's trace.
- The trace search's `outcome` filter gains `virus`.

### Headers

- **`X-Mailkern-Virus`** is written at delivery, next to `X-Mailkern-Spam`, from the verdict kept in the spool's envelope:
  - `clean (clamav 1.5.5/28196)`;
  - `unscanned (scanner unavailable)`, on fail open;
  - `infected (Eicar-Test-Signature)`, only on a copy that is held and later released.
- **A sender cannot forge it.** `ourResults` (`mailserver/internal/smtpd/submission.go`) already removes a sender's `X-Mailkern-Spam`. It is extended to `X-Mailkern-Virus`, and the results filter is installed whenever scanning is on.
- **The spool's envelope** gains the verdict (result, names, engine). That is a format change of the spool file: the envelope's version goes up by one, and a spool file written before it reads as "not scanned", which means "decided before scanning existed", so it is delivered as today.

### The admin UI

- **The *Spam* tab** gets a *Virus scanning* card:
  - the four settings of section 3 (`spam:write` to change them, with a modal that says what each choice does to mail when the scanner is away);
  - the scanner's state: engine, signature version and age, reachable or not, from mk-mail's health through the control plane;
  - the counts for the last 7 days.
  - Without a scanner on the platform, the card says so and greys out the settings.
- **The *Quarantine* tab** shows the reason held: a score, or **Virus: `<name>`** with a red badge. The *Virus* state tab filters to those.
  - A held virus's page shows the names, the engine and the signature version in place of the rules and scores.
  - *Release and allow sender* is not offered for a virus hold, because an allow does not skip the scan, so it would only mislead.
  - *Release* asks twice, names the virus in the modal, and is audited with the names (D25).
- **The *Mail traces* tab** shows `virus_verdict` as a row of the timeline: "Virus scan: infected, Eicar-Test-Signature (ClamAV 1.5.5, signatures 28196), 23 ms". A search row gets a virus badge.
- **The mailbox page**, in its sending section, shows `virus_outbound`: messages from this mailbox refused for a virus in the last 30 days, each linking to its trace.
- **The usage page** gets three metrics per tenant and day: `virus_scanned`, `virus_infected` (inbound and outbound) and `virus_unscanned`. They are added to `UsageRecorder::METRICS` and counted by the control plane when it ingests the `virus_verdict` events, so a count is never higher than the trace says.
- **The quarantine digest** lists a virus hold as "held: virus" without the name (D25).
- **The platform dashboard** (operators) shows the scanner's state and the stale-signatures warning.

### API and MCP

- `spam_policy.get` and `.update` carry the four fields.
- `quarantine.list` gains `reason` in each item and as a filter.
- `mail_traces` carries the new event as it carries every event.
- Slice 7 adds `mailboxes.virus_scan` (the rescan of 2.4) and `virus_scans.list` and `.get` for its reports, each an MCP tool.
- No new scope: the policy is `spam:*`, the holds are `quarantine:*`, a rescan is `mailboxes:write`.

## 9 Outside scanners that work today with no code

### A gateway that is the MX and relays to Mailkern

A filtering service is the domain's MX, scans, and relays clean mail to mk-mail on port 25. It can be a cloud mail-security gateway or a box of one's own: Postfix with amavis and ClamAV, rspamd with ClamAV, or a ready-made mail gateway distribution. This works today for **receiving**: mk-mail takes mail on 25 from any server, and refuses unknown recipients at RCPT with `550 5.1.1`, which the gateways' recipient checks (callouts) rely on.

What it costs the owner:

- **Set-up per domain:** the MX record points at the gateway instead of Mailkern. Mailkern's DNS check on the mail domain page will then call the MX wrong, because it expects its own host. That is a known limit until there is a setting for "MX via a gateway".
- **Running cost:** a cloud gateway is a per-mailbox subscription. A box of one's own is a server to run, patch and watch, with its own TLS certificate, and its own port 25, which Hetzner may need to open (D3).
- **What gets worse in Mailkern without code:**
  - SPF is checked against the gateway's address, so it fails or softfails for most senders. DMARC then rests on DKIM alone, which survives a gateway that does not alter messages.
  - The per-IP connection limit (10) and the rate limits see one address, the gateway's, which can then be throttled.
  - The trace shows the gateway as the sender's server.
  - Fixing this means "trusted relays": take the client address from the gateway's `Received` field when the connection comes from a configured gateway address. That is code, a small slice of its own, if the owner wants this route.
- **Sending** is not covered: mail from Mailkern's users goes out through SES and never passes the gateway.
- **Best for:** a tenant that already pays for a gateway, or a policy that needs a specific commercial engine.

### A scanner that reads the mailboxes over IMAP or JMAP

A program logs in to each mailbox, watches for new mail (IMAP `IDLE`, or JMAP push), scans each new message and moves an infected one into a folder. This works today: mk-mail offers IMAP with `IDLE` and JMAP, and a mailbox can have app passwords for the program.

What it costs the owner:

- **Set-up per mailbox:** an app password for each mailbox, kept by the program. Or one service mailbox that every mailbox grants read and write rights to (the ACLs of M8.2), which is per-mailbox set-up too.
- **Off-the-shelf products** that do this well are few. In practice it is a script around clamd, to write, run and keep running.
- **It scans after delivery:** a user can open the message before the scan, and mail programs see the move.
- **It cannot refuse at SMTP,** so the sender is never told. It sees no outbound mail.
- **Best for:** a one-off check of existing mailboxes, or a tenant that wants its own scanner and accepts the delay.

### What the users' own computers already do

- Endpoint antivirus (Microsoft Defender on Windows, or any other) scans an attachment when a mail program saves or opens it. This works today with no set-up beyond the PCs, and it is the last line in any design.
- It does not protect phones, it does not tell the sender, and it does nothing about a virus that sits in a mailbox.

Built-in scanning (sections 2 to 8) is the one that refuses at SMTP, covers outbound mail, shows up in the trace and quarantine, and needs no set-up per domain or mailbox. That is why it is the recommendation.

## 10 Slices

Each slice is delivered whole, with its tests, as one pull request.

| # | Slice | Contents | Needs the owner's yes for |
|---|---|---|---|
| V1 | **The interface and the clamd client** | `internal/scan` (`Scanner`, `Verdict`, `Limit`, `Decide`, `Header`, `Fixed`), `internal/scan/clamd` (INSTREAM, VERSION, `parseReply`). Tests against a fake clamd in Go (a `net.Listener` that speaks the protocol): clean, found, size limit, `ERROR`, a closed connection with no reply, a slow answer past the timeout, a reply over 1 KiB, a refused connection, the semaphore. Fuzz `FuzzParseReply`. Not wired into mk-mail yet. | nothing (Go only, standard library) |
| V2 | **The clamav container** | `docker/clamav/` (Dockerfile, `clamd.conf`, `freshclam.conf`), the `clamav` service and volume in `docker-compose.yml`, `clamav-e2e` and `clamav-full` in `compose.local.yml`, `.env.example`. A `php bin/test --go-image`-style check that the built image starts with the capability set and answers `PING` and `VERSION`. | compose and Dockerfile changes, the new image (D15, D24) |
| V3 | **Port 25** | The scan stage in `verdictGate`, the multi-recipient decision, the spool envelope's verdict, `X-Mailkern-Virus` and its removal from senders, the `virus_verdict` event, `quarantined.reason`, the counters, the health answer, `MK_MAIL_SCAN_*`. The control plane: the migration for the four policy columns, `SpamPolicy`, the recipients answer, `MailTrace::EVENTS`. The e2e test of section 11, inbound. | the migration; the environment variables in `docker-compose.yml` |
| V4 | **Submission** | `scanGate` around `outboundDelivery`, `Contents` on it, the auth answer's fields, `554` and `451`, JMAP's set errors, the mailbox's `virus_outbound` count. The e2e test outbound. | nothing new |
| V5 | **The admin UI and usage** | The *Virus scanning* card, the quarantine's reason and badge and the release modal, the trace row, the mailbox page count, the usage metrics, the platform dashboard warning, the digest's line. Browser proofs as for the other tabs. | nothing new |
| V6 | **ICAP** (after D20) | `internal/scan/icap`, tested against c-icap with ClamAV in a throwaway container and against recorded answers of each vendor header. | possibly a test image |
| V7 | **Rescan and import** (after D21 and D22) | `mailboxes.virus_scan`, the reports, the scheduled rescan of recent mail, and the import engine's call (with slice I2 of M8.5). | depends on D21 and D22 |

V1 can start at once. V2 and V3 wait for the owner's yes to D15 and D24, because they add a container and use memory on the production host. (The owner accepted the defaults of D15 to D25 on 2026-12-13.)

**V2 as built** (#1097). The container is in `docker-compose.yml` and starts with the stack, but mk-mail does not use it until V3: the four `MK_MAIL_SCAN_*` settings are described in `.env.example`, and V3 passes them to mk-mail. What section 6 leaves open, or says otherwise:

- **The image** is `clamav/clamav:1.5.5` with the digest of 2026-12-14, whose signatures were one day old.
- **No `LogFile` and no `UpdateLogFile`.** With `/dev/stdout` as the log file, neither clamd nor freshclam starts: they refuse a symbolic link ("Failed to open log file /dev/stdout: Symbolic link loop"). Both log to the container's output without it. The tmpfs on `/var/log/clamav` is gone too, as nothing writes there.
- **`FRESHCLAM_CHECKS=12` in the Dockerfile.** `/init` starts freshclam with `--checks` from this variable, 1 when it is unset, and that wins over `Checks` in `freshclam.conf`. Without it there would be one check a day.
- **The capability set is section 6's, and `read_only` works,** with one more tmpfs: `/run/clamav`, owned by `clamav`. Without it `/init` makes that folder itself and stops, because that takes `FOWNER` as well.
- **`DAC_OVERRIDE` is needed by freshclam alone.** Without it freshclam ends at its start while clamd stays healthy, so the signatures would go stale with nobody told. The image check therefore looks for both processes.
- **The check is `php bin/test --clamav-image`,** apart from `--go-image`, because the full signatures take about 1 GiB and half a minute. It starts the `clamav` service of `docker-compose.yml` itself, without a network (`docker/clamav/compose.check.yml`), so nothing is downloaded, and then `clamav-e2e`. In both it checks what the container may do, the processes and their user, `PING`, `VERSION`, a clean stream, and the EICAR string, built in memory. 25 checks.
- **Measured by hand** with this service's settings: 950 MiB at rest; 1.95 GiB at the peak of a concurrent reload, which took 23 s; freshclam brought signatures of 2026-11-29 up to date from the mirror.
- **A first start can serve old signatures for up to 10 minutes.** freshclam is done before clamd listens, so its notice is lost ("Clamd was NOT notified"), and clamd finds the new files at its next `SelfCheck`.
- **Open, for the owner before scanning is turned on: a dead clamd is not restarted.** `/init` keeps running when clamd ends (tried with a kill; running out of memory would do the same). Docker then says `unhealthy`, but `restart: unless-stopped` acts only on a container that stops. Under fail closed (D17) all scanned mail would wait with `451` until someone restarts the container. A small start script of our own that ends when clamd or freshclam ends would let Docker restart it. Done in #1183: see "The start, as built" below.

**V3 as built** (#1098). Mail received on port 25 is scanned once `MK_MAIL_SCAN_ADDR` is set, for every tenant whose policy has scanning on, which is the default. What the sections above leave open, or say otherwise:

- **One `virus_policy` for every answer.** The control plane's recipients, auth and web-session answers share one mailbox view, so all three carry `virus_policy: {scan, action, unscanned}`. The auth answer's fields for sent mail come with V4. `virus_outbound` is stored, read and set already, and has no effect yet.
- **An address the control plane cannot answer for** gets the platform's default policy, so it is scanned. A control plane that sends no `virus_policy` means scanning off.
- **The spool's envelope is version 2.** It also keeps what the scan means for each recipient's copy. Version 1 is still read, as not scanned. An older mk-mail cannot read version 2, so let the spool drain before going back to an older image.
- **A copy whose tenant has scanning off has no `X-Mailkern-Virus`,** even when another recipient's tenant had the message scanned. The `virus_verdict` event is the message's, so that tenant does see it in its trace, with `mixed_policies`.
- **A copy a mail rule forwards** within the tenant carries the scan's field too.
- **A copy that both the scan and the spam score hold** says `reason: virus`. `X-Mailkern-Spam` keeps the spam verdict alone.
- **The scanner's state** is asked every 5 minutes, and every 30 seconds while it is away. A scan that contradicts the known state asks at once, so the engine is named in the first verdict after a restart. `/healthz` has it under `virus_scanning`, with `ok`, `unreachable` or `unknown`.
- **A setting that is not valid stops mk-mail at its start,** as its other settings do. A scanner that is away does not.
- **The audit** has `spam_policy.virus_changed` when only virus settings changed. With other changes it is `spam_policy.updated`, with `virus` in the detail.
- **The test scanner comes back by itself.** The e2e suite's container cannot reach Docker, so it stops clamd with clamd's own `SHUTDOWN` command, and `clamav-e2e` starts it again after 20 seconds.
- **One case more than section 11:** clamd recognises a mail by its first bytes, so a message that begins with an unknown header field is sent as well. Its attachment is found too.
- **Left for later slices:** the quarantine list's `reason` and the trace search's `virus` outcome, with the admin UI, the usage metrics and the digest's wording (V5); submission (V4).

**The start, as built** (#1183, the item V2 left open). `docker/clamav/start.sh` is the image's entrypoint, `/usr/local/bin/mailkern-start`, in place of `/init`:

- **It does what `/init` does for our settings.** It owns `/var/lib/clamav` and makes `/run/clamav` when it is missing. It downloads the signatures once if the volume has none, and starts freshclam (`--checks` from `FRESHCLAM_CHECKS`) and clamd, as `clamav`. Left out: the milter, which we never run, and `/init`'s `CLAMD_CONF_*` and `FRESHCLAM_CONF_*` variables, which would write to a read-only `/etc`.
- **It ends when either daemon ends.** Each daemon runs in a subshell that signals the start when its daemon ends. Busybox's `wait` cannot wait for the first of two. The start then stops the other daemon and exits 1, and `restart: unless-stopped` starts the container again. Docker's own stop is an exit 0, which stays stopped, and it took 0.7 s.
- **tini is still process 1**, as with `/init`, through the script's first line.
- **Measured** with this service's settings and the image's signatures, on this PC: clamd killed with `SIGKILL`, as running out of memory would, gave restart count 1 and healthy again after 22 s; freshclam killed, the same after 22 s. While it starts again, scanned mail gets the tenant's choice for an absent scanner, `451` by default.
- **A daemon that keeps ending** restarts the container each time. Docker waits a little longer after each quick end, and the log says which daemon ended. A freshclam that cannot reach the mirror does not end; it keeps running without a network, as in the image check.
- **`php bin/test --clamav-image`** now kills clamd, then freshclam, in the production service, and checks that the container restarted and is healthy with both daemons. That makes 27 checks.
- `clamav-e2e` does not use the start: it runs clamd alone, as before.

**V4 as built** (#1099). Mail the mailboxes send is scanned once `MK_MAIL_SCAN_ADDR` is set, for every tenant whose `virus_outbound` is on, which is the default (D18). What section 2.2 leaves open, or says otherwise:

- **The gate** is `scanGate` (`mailserver/internal/smtpd/virus.go`), inside the sender check and the header fixer, around `outboundDelivery` or, when every recipient is here, around the spool alone. So a message to a local address is scanned too. It reads the spool's copy when there is one, otherwise the copy kept for the sending path (`outboundDelivery.Contents`). A message the sender check refuses, and one over the sending path's 10 MiB, is refused as before without a scan.
- **Every sender through `Submit`** has the gate: JMAP, extensions, calendar invitations and vacation replies, besides 587 and 465. All share mk-mail's one scanner, so `MK_MAIL_SCAN_CONCURRENCY` bounds them together with port 25. A vacation reply that cannot be scanned under `defer` is not sent; it is logged, as any refused reply is.
- **The policy on the wire.** `virus_policy` gains `outbound` (`on`, `off`) in every mailbox answer, and an API key's login answer gains the whole `virus_policy` of its tenant. `virus_outbound` alone decides whether sent mail is scanned; `virus_scan` is for received mail. A message that could not be scanned gets `virus_unscanned`'s choice, the same setting as for received mail. A control plane without `outbound` means sent mail is not scanned. **Deploy mk-mail before the control plane**: an older mk-mail refuses the unknown field, as with `spam_policy`.
- **Whose policy.** 587 and 465 use the login answer's. The other senders use the cached mailbox answer for the account's address. An account the control plane cannot answer for gets the platform's default: scanned, `defer`.
- **The answers.** `554 5.7.1 Message not sent: it contains a virus (<name>) (trace tr_…)`; `451 4.3.0 …` for `defer`; `552 5.3.4 Message too large to be checked for viruses` when the scanner's size limit is lower than the message. `Submit` gives the same text with the trace id, so JMAP's `forbiddenToSend`, `serverUnavailable` or `tooLarge` carries it. An infected message is refused under `accept` too.
- **No `X-Mailkern-Virus`** on the local copies of sent mail: only port 25 writes it. A sender's own field is removed by the header fixer, as since V3.
- **Counts:** `virus_outbound_infected`, besides `virus_infected`, and the refusals as `refused_by_virus_scan`, not as the sending path's.
- **The trace.** `virus_verdict` names the sender's tenant and mailbox (no mailbox for an API key), so it is in the sender's tenant's trace. The control plane stores `outcome: virus` on an infected `virus_verdict` row, received or sent. The trace search does not offer it as a filter yet (V5).
- **The mailbox's count.** The send usage (`GET /v1/tenants/{tenant}/mailboxes/{mailbox}/send-usage`, MCP `mailboxes_send_usage`) has `virus_outbound`: `days` (30), `count`, and the 20 newest `messages`, each with `trace_id`, `at` and `names`. Read from the tenant's trace, so it lasts as long as the trace (`trace_days`, at least 30). Nothing pauses the mailbox (D19). The mailbox page shows it in V5.

**V5 as built** (#1100). The admin UI, the quarantine's reason and release, the trace, usage, the platform dashboard and the digest. What section 8 leaves open, or says otherwise:

- **The scanner's state** comes from mk-mail's `/healthz` (`virus_scanning`), which the control plane reads at `MAILSERVER_URL` when a page asks (1 s to connect, 3 s in all, 16 KiB at most; no token, as anyone on the container network may read it). It is a new read, `virus_scanner.get` (`GET /v1/virus-scanner`, scope `spam:read` in the tenant named, MCP `virus_scanner_get`); operators may leave the tenant out, and the platform dashboard does. `available` false is mk-mail without a scanner (`state` off); null is a control plane that could not ask. Every field is checked before it is passed on: printable ASCII and bounded, RFC 3339 times, the two known warnings only.
- **Why a message is held** is kept in the quarantine row's existing `verdict` column: `quarantine` as before for the spam policy or a block rule, `virus` when the `quarantined` event says `reason: virus`. So no migration. The names come from that event in the tenant's trace, so they are gone with the trace (`virus_names` is then empty, and the page says the engine is no longer known). Holds taken in before V5 read as spam; none reached production.
- **The release of a virus hold (D25)** asks twice in the UI: *Release* opens a modal that names the virus, with a box to tick. The API asks too, so an API key or an MCP agent cannot skip it: `confirm_virus: true`, else `409 virus_confirmation_required`, and never `allow_sender` (`409 virus_allow_sender`). mk-mail is not asked until both hold. The audit's `quarantine.released` has `reason`, `virus_names` and `confirmed`.
- **The usage metrics** count each message once (`usage_subjects`, by its trace id) for each tenant whose trace gets its `virus_verdict` event: `virus_scanned` for clean or infected, `virus_infected` besides for infected (received or sent), `virus_unscanned` for one the scanner could not answer for.
- **The trace search** has `virus` as an outcome (the `virus_verdict` row's `outcome`, since V4) and `virus` true on each row where a virus was found; the row's `outcome` stays what was done.
- **The Spam tab's counts** are the usage metrics of the last 7 days, shown to those with `usage:read`.
- **The digest** says "Held: virus" under such a message, and its first line says why mail was held (spam, a virus, or either).
- **The platform dashboard's warnings** are mk-mail's own: `scan_signatures_stale` (signatures over 2 days old) and `scan_unreachable` (away for over 5 minutes), each a bad item under *Worth a look*.

## 11 Tests

- **No real virus, ever, and no EICAR file in the repository.**
  - EICAR is the industry's test string, harmless by design. But endpoint antivirus on a developer's PC (Defender on this one) quarantines any file that contains it, which would break a checkout.
  - So the tests build it in memory from a reversed constant, as the probe of section 1 did, and the e2e stack's clamd carries only its MD5 hash as a signature: `44d88612fea8a8f36de82e1278abb02f:68:Mailkern.Test.EICAR`.
  - The test's signature name proves the test clamd answered, not a stray full one.
- **Unit (V1, V3, V4):**
  - the fake clamd's cases above;
  - `Decide` for every mix of policies and results, as `DecideLearned` is tested;
  - the header and its removal from a sender's message;
  - the spool envelope with and without a verdict.
  - `smtpd` session tests with `scan.Fixed` for each SMTP answer of the tables in section 2.
- **e2e, against a real mk-mail and the `clamav-e2e` container** (section 8 of `MAILSERVER.md`):
  1. A message with the EICAR string as a base64 attachment, to a tenant with `reject`: `550 5.7.1` naming `Mailkern.Test.EICAR.UNOFFICIAL`, nothing stored, and the trace has `virus_verdict` `infected` and `rejected`.
  2. The same with `quarantine`: `250`, a quarantine row with reason `virus`, the trace's `quarantined` event, and *Release* putting it into the Inbox with `X-Mailkern-Virus: infected (…)`.
  3. EICAR inside a zip inside the attachment: the same as 1.
  4. A clean message: `250`, in the Inbox, `X-Mailkern-Virus: clean (clamav 1.5.5)`.
  5. Two recipients in two tenants, one `reject` and one `quarantine`: `250`, both copies held.
  6. A forged `X-Mailkern-Virus: clean` from the sender is gone from the stored copy.
  7. The scanner stopped (the test stops `clamav-e2e`, never removes it): `451 4.3.0` with `defer`, and `250` with `X-Mailkern-Virus: unscanned (scanner unavailable)` with `accept`. Started again: `250`.
  8. Submission: EICAR from a mailbox to an outside address gives `554 5.7.1` and nothing handed to the outbound path; to a local address the same; JMAP `EmailSubmission` gives `forbiddenToSend`.
  9. A tenant with scanning off: the EICAR message is delivered, and the trace has no `virus_verdict`.
- **By hand, once, with the full signatures** (`clamav-full`): the same EICAR message is found as `Eicar-Test-Signature`. A large clean message is timed on the production host before the owner turns scanning on, so the 60 s timeout and the concurrency of 4 rest on that host's numbers, not this PC's.

## 12 Decisions for the owner

| # | Decision | Default (recommendation) |
|---|---|---|
| D15 | Run ClamAV as one more container beside mk-mail in production (about 1 GiB of memory, about 2 GiB at a signature reload, 110 MB of disk), and turn scanning on for every tenant by default once it runs | yes to both: scanning is on unless a tenant turns it off |
| D16 | What an infected inbound message gets by default: refused at SMTP (`550`, the sender is told, nothing stored) or held in quarantine (the owner can release it) | refused; a tenant can choose quarantine |
| D17 | When the scanner is away: defer (`451`, mail waits at the sender until the scanner is back) or accept unscanned with a header | defer; a tenant can choose to accept |
| D18 | Scan outbound mail from submission and JMAP by default | yes |
| D19 | Pause a mailbox's sending automatically after a number of outbound detections (for example 3 in an hour) | no automatic pause at first: count it on the mailbox page and decide with real numbers |
| D20 | A second scanner over ICAP, and which commercial engine to test it against | not now; build it when a tenant or the owner names an engine |
| D21 | Scan mail brought in by the mailbox import, holding infected messages in quarantine | yes, when slice I2 of M8.5 is built |
| D22 | Rescan stored mail: on the owner's request only, or also on a schedule for the last 24 hours after each signature update | on request only at first, report only, with "move to quarantine" as the owner's explicit choice |
| D23 | Count encrypted archives (`AlertEncrypted`) and archives beyond ClamAV's limits (`AlertExceedsMax`) as infected | no to both: they refuse many legitimate password-protected files; the spam rule for executables still scores what it sees |
| D24 | Memory: keep ClamAV's concurrent signature reload (no pause, about 2 GiB at a reload), or turn it off (about 1 GiB, but scans wait 30 to 60 s at each reload, a few times a day, which defers mail under fail closed) | keep it, with `mem_limit: 3g`, if the production host has the memory; the owner knows the host's headroom |
| D25 | Releasing a message held for a virus: allowed to the tenant's owners after a second confirmation and audited, or not allowed at all; and whether the digest lists virus holds | allowed with the second confirmation; the digest lists them as "held: virus" without the name |
