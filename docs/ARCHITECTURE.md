# How Mailkern is put together

One picture of the whole system, not every detail: which parts there are, what each one does, how they talk to each other, and where to change or add something. The same picture is drawn as an image for the website, in a light and a dark version:

| | Light | Dark |
|---|---|---|
| SVG | [architecture.svg](architecture.svg) | [architecture-dark.svg](architecture-dark.svg) |
| PNG | [architecture.png](architecture.png) | [architecture-dark.png](architecture-dark.png) |

Everything drawn with a solid line is built and in this repository. A grey dashed box is **coming**: planned, not built yet.

## The picture

```mermaid
flowchart LR
    subgraph outside["People and programs"]
        servers["Other mail servers"]
        mailapps["Mail apps<br/>IMAP, POP3, SMTP"]
        davapps["Calendar and contact apps<br/>CalDAV, CardDAV"]
        browser["Browser<br/>webmail and admin UI"]
        agents["Scripts and AI agents<br/>API and MCP, with an API key"]
        apps["Desktop and phone apps<br/>(coming)"]:::coming
    end

    subgraph front["In front"]
        proxy["Web proxy<br/>TLS on port 443"]
        webmail["Webmail<br/>static files, speaks JMAP"]
    end

    subgraph mkmail["mk-mail: the mail server, in Go"]
        smtp["SMTP in on 25<br/>submission on 587 and 465"]
        imap["IMAP on 993<br/>POP3 on 995"]
        jmap["JMAP, CalDAV, CardDAV"]
        checks["Checks and filters<br/>SPF, DKIM, DMARC, rules, spam, virus"]
        store["Mail store<br/>one writer"]
        certs["Spools and certificates<br/>ACME"]
        ext["Extensions<br/>the ext API"]
    end

    subgraph cp["Control plane, in PHP"]
        admin["Admin UI"]
        api["API /v1"]
        mcp["MCP tools<br/>made from the API"]
        model["Tenants, domains, mailboxes, API keys,<br/>SES connections, quarantine, retention, audit log"]
        worker["Worker and scheduler"]
    end

    clamav["Virus scanner<br/>ClamAV, optional"]
    ses["Amazon SES<br/>the tenant's own account,<br/>delivers to other mail servers"]
    volume[("Mail volume<br/>messages, indexes, spools")]
    mariadb[("MariaDB")]
    redis[("Redis<br/>job queue")]

    servers -->|port 25| smtp
    mailapps --> smtp
    mailapps --> imap
    davapps --> proxy
    browser --> proxy
    agents --> proxy
    apps -.-> proxy
    proxy --> webmail
    proxy --> jmap
    proxy --> admin
    proxy --> api
    proxy --> mcp
    smtp --> checks --> store
    checks --> clamav
    store --> volume
    certs --> volume
    mkmail <-->|internal API, service token| cp
    mcp --> api
    admin --> model
    api --> model
    model --> mariadb
    worker --> redis
    cp -->|all outgoing mail| ses

    classDef coming fill:#f4f4f4,stroke:#8c8c8c,stroke-dasharray:5 4,color:#5c5c5c
```

## The parts

- **mk-mail** is the mail server: one Go program that uses the standard library only. It takes mail in on port 25, takes mail from your own users on 587 and 465, and serves it over IMAP, POP3, JMAP, CalDAV and CardDAV. Every incoming message runs through the checks (limits, SPF, DKIM, DMARC, your rules, spam and virus verdicts) before the store keeps it. The store has one writer, so a message is never half written. mk-mail gets its own certificates with ACME. The command `mk-admin` backs the store up, restores it and checks it.
- **The control plane** is the PHP application: the admin UI, the API under `/v1` and the MCP tools. It holds the tenants and their child tenants, members, mail domains, mailboxes, shared mailboxes, app passwords, API keys, SES connections, webhooks, quarantine, retention and the audit log. A worker and a scheduler run its background jobs. mk-mail asks it who may log in and where a message goes, over the internal API with a service token.
- **The MCP tools** are made from the API: an API operation that names an MCP tool is that tool too, with the same checks and the same audit log. An agent uses them with an API key on `POST /mcp`, or on the server itself with `php bin/mcp`.
- **The webmail** is static files served next to the admin UI. It runs in the browser and talks JMAP to mk-mail on the same address. The desktop and phone apps that wrap it are **coming**.
- **Outgoing mail** goes through the tenant's own Amazon SES account, and only there. mk-mail hands a message for another domain to the control plane, which sends it through SES and keeps the suppressions, the record of what was sent and the webhooks.
- **The virus scanner** is optional: a ClamAV container that mk-mail uses when it is configured.
- **The data:** MariaDB holds the control plane's data, Redis holds its job queue, and the mail volume holds the messages, their indexes, the spools and the certificates.
- **The web proxy** in front puts TLS on port 443 for the webmail, JMAP, CalDAV, CardDAV, the admin UI, the API and MCP. The mail ports (25, 465, 587, 993, 995) go straight to mk-mail.

## Where each part lives

| Part | Folder or file |
|---|---|
| mk-mail, the program | `mailserver/cmd/mk-mail` |
| mk-mail, the daemon that starts every part | `mailserver/server` |
| SMTP in and submission | `mailserver/internal/smtpd` |
| IMAP | `mailserver/internal/imapd` |
| POP3 | `mailserver/internal/pop3d` |
| JMAP and the webmail's back end | `mailserver/internal/jmapd` |
| CalDAV and CardDAV | `mailserver/internal/caldav`, `mailserver/internal/carddav` |
| SPF, DKIM and DMARC checks | `mailserver/internal/spf`, `mailserver/internal/dkim`, `mailserver/internal/dmarc` |
| Rules (Sieve), spam and virus verdicts | `mailserver/internal/sieve`, `mailserver/internal/spam`, `mailserver/internal/scan` |
| The mail store and the spools | `mailserver/internal/store`, `mailserver/internal/spool`, `mailserver/internal/delivery` |
| Certificates (ACME) | `mailserver/internal/acme` |
| Outgoing mail, handed to the control plane | `mailserver/internal/relay` |
| mk-mail's client of the internal API | `mailserver/internal/controlplane` |
| Back-up, restore and checks | `mailserver/cmd/mk-admin` |
| The extension API, an example and the contract suite | `mailserver/ext`, `mailserver/ext/example`, `mailserver/ext/exttest` |
| Control plane: the API operations | `openapi/mailkern.yaml`, `src/Api` |
| Control plane: the MCP tools | `src/Mcp`, `bin/mcp` |
| Control plane: the admin UI | `src/Ui`, `templates` |
| Control plane: tenants, mailboxes, API keys, audit log | `src/Tenants`, `src/MailServer`, `src/ApiKeys`, `src/Audit` |
| Control plane: background jobs | `src/Jobs`, `bin/worker`, `bin/scheduler` |
| Control plane: the database tables | `database/migrations` |
| The webmail's container | `webmail` |
| The containers and how they connect | `docker-compose.yml`, `docker` |

A test (`tests/Architecture/ArchitectureDocTest.php`) fails when a folder or file in this table no longer exists, so the table cannot drift away from the code unnoticed.

## How to change or add something

- **A new API operation, with its MCP tool:** describe it in `openapi/mailkern.yaml`, with an `x-mcp-tool` name when agents should have it, and write its handler in `src/Api/<resource>`. The MCP tool comes from the same description, so the API and MCP never disagree. The contract and MCP test suites check both.
- **A new screen in the admin UI:** a page class in `src/Ui` and its template in `templates`. Most pages go through the same API operations, so they get the same checks and the same audit log.
- **A new table or column:** a migration in `database/migrations`, with its rollback in `database/rollbacks`.
- **A new background job:** a handler in `src/Jobs/Handlers`, registered in the job registry.
- **A change in how mail is handled:** the protocol's package in `mailserver/internal` and its wiring in `mailserver/server`. Each package has its tests beside it (`php bin/test --go`).
- **A new protocol or feature in the mail server that not everyone needs:** an extension, below.

## How to add an extension

An extension is a Go package built into the same mk-mail binary. The core never imports it: a distribution chooses which extensions it includes.

1. **Write the package.** It implements `ext.Extension`: a manifest (its name, the version of the ext API it was built for, the protocols and paths it adds), `Start` and `Stop`.
2. **Register it** from an `init` function: `func init() { ext.Register(myExtension{}) }`.
3. **Include it in a build:** a `main` package imports the core's `server` package and your extension, and calls `server.Main()`. `mailserver/cmd/mk-mail` is such a `main`.
4. **Test it** with the contract suite, `exttest.Run`, and build the binary as usual.

What the core lends an extension in `Start` (`ext.Host`): a logger, its own settings (`MK_EXT_<NAME>_*`), HTTP paths on the JMAP listener, calls on the internal API, logins for its protocols, its own settings in each mailbox, the submission path, sending as another mailbox, the tenant's directory, the mail store, the calendars, the address books and their change notifications. An extension built for another major version of the ext API is refused at start, and the daemon goes on without it.

`mailserver/ext/example` is the smallest working extension: it adds one protocol, one HTTP path and one internal call.
