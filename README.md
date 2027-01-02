# Mailkern

Mailkern is a mail platform by SitePoint Systems ApS: a self-hosted mail server with SMTP, IMAP, POP3, JMAP, CalDAV and CardDAV, a webmail, and a control plane with an admin UI, an HTTP API and MCP tools. Outgoing mail goes through your own Amazon SES, with domains, DKIM and DNS set up automatically. You run it on your own server.

Status: in development; [docs/PROGRESS.md](docs/PROGRESS.md) says what is done. Mailkern is open source under the AGPL-3.0; companies can get an enterprise licence on request, through [mailkern.com/contact](https://mailkern.com/contact) ([LICENSING.md](LICENSING.md)).

![How Mailkern is put together](docs/architecture.png)

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): how the source is put together, in one picture: the parts, where each lives, how to change or add something, and how to add an extension.
- [docs/PLAN.md](docs/PLAN.md): the feature outline, the file structure, the slices and how each is built, the test plan, the owner's decisions and the risks.
- [docs/PROGRESS.md](docs/PROGRESS.md): what is done, what is next, test status, open questions.
- [docs/REUSE.md](docs/REUSE.md): which files come from HeySender, and from which commit.
- [docs/DOMAIN-CONNECT.md](docs/DOMAIN-CONNECT.md): *Connect your DNS*, which adds a mail domain's records at its DNS provider through Domain Connect, with no API key; the signing key, and what the owner does before it works.

## ActiveSync and Microsoft's patents

The mail server can also serve phones over Exchange ActiveSync, as an "Exchange" account with push. It is built in and **off by default for every mailbox**. **Using ActiveSync is at your own risk: Microsoft holds patents on the ActiveSync protocol, and you should obtain a licence from Microsoft before you use it.** Mailkern holds no licence from Microsoft for ActiveSync, and the AGPL gives you none ([LICENSING.md](LICENSING.md)). How to turn it on: [mailserver/extensions/activesync/docs/OPERATIONS.md](mailserver/extensions/activesync/docs/OPERATIONS.md).

## Requirements

- **Docker** with Compose v2. Everything runs in containers: the application, its tests, and Composer.
- Use the Docker images for PHP and Composer, not the PHP and Composer installed on your machine. The image has PHP 8.5 with exactly the extensions Mailkern needs (`pdo_mysql`, `redis`, `pcntl`, `sodium`, `mbstring`, `openssl`). Composer older than 2.2 cannot build PHPUnit 13's autoloader (it does not see PHP enums) and has no `audit` command. To run Composer:

  ```sh
  docker run --rm -v "$PWD:/app" -w /app composer:2 install --ignore-platform-reqs
  docker run --rm -v "$PWD:/app" -w /app composer:2 audit
  ```

  On Windows in Git Bash, put `MSYS_NO_PATHCONV=1` in front of `docker` commands that contain container paths.

## Pinned images and actions

Every base image, service image and workflow action is pinned by digest or commit, with its tag beside it, and a test fails on one without. `php bin/image-pins` shows which pins are behind their tag; `--write` moves them, all or the ones named. It needs Docker, git and the network, and it does not look for a newer tag than the one written. `docker-compose.yml` and `compose.local.yml` keep the same MariaDB and Redis pin. A moved pin of either restarts that container at the next deploy, so take a fresh database backup first.

## Running the tests

```sh
php bin/test                       # every suite, in the Linux test container
php bin/test --testsuite unit      # one suite: unit, integration, isolation, contract, mcp, ui, architecture
php bin/test --filter HealthzTest  # any other PHPUnit argument is passed through
php bin/test --testsuite mailserver-e2e  # the mail server's specification against a real mk-mail; unbuilt tests skip (docs/MAILSERVER.md)
php bin/test --go                  # the mail server's Go tests (mailserver/), in the tests-go service
php bin/test --go -run TestHealthz ./internal/health   # any other arguments go to `go test -json`
php bin/test --go-image            # builds mk-mail's image, starts it, checks the container
php bin/test --clamav-image        # builds the virus scanner's image, starts it, checks it (about 1 GiB of memory)
php bin/test --go-fuzz-targets     # lists the Go fuzz targets
php bin/test --go-fuzz ./internal/depspolicy FuzzParseGoMod 30   # fuzzes one target for 30 s
```

**Fuzzing:** `--go-fuzz` works on a copy of the module inside `tests-go`. When the target fails, the failing input Go wrote is copied to `var/fuzz-corpus/<target>/`, or to the folder given as a fifth argument. Add it to the package's `testdata/fuzz/<target>/` so it stays a seed.

**The pre-push hook:** turn it on once per clone with `git config core.hooksPath .githooks`.

- It runs `bin/pre-push`: `gofmt -l` and `go vet` on the Go packages changed since `origin/develop`, fast checks only.
- A failure blocks the push, unless the same file or package already failed on `origin/develop`.
- Without Go it prints `Go checks skipped: go not installed`, and without PHP `Pre-push checks skipped: php not installed`; either way the push goes.
- A check that crashes never blocks.

**CI:**

- `.github/workflows/ci.yml` runs every PHP suite, by hand.
- `.github/workflows/go.yml` runs `php bin/test --go` on every pull request that changes more than documentation, and by hand.
- `.github/workflows/go-fuzz.yml` fuzzes every target for 30 s, weekly (Sunday 02:17 UTC) and by hand. It keeps a failing input as a workflow artifact.
- `.github/workflows/audit.yml` runs `php bin/dependency-audit` on every pull request, and by hand.

**The dependency audit:** `php bin/dependency-audit` runs `composer audit --locked` and `npm audit` on the lock files.

- It fails on a fault rated high or critical that has a fix. A lower or unrated one, or one without a fix, is shown and does not fail.
- An exception is a line in `dependency-audit-exceptions.txt`: the advisory's number, an end date and the reason. After that date the audit fails again.
- When an advisory service cannot be reached, the audit fails and says so (exit code 2).
- It needs the network and npm, and Composer 2.4 or newer; without one it runs the Composer image of the `Dockerfile` with Docker.

`php bin/test --go` runs `go test -json ./...` in the `tests-go` service of `compose.local.yml`, profile `mailserver`. That service is the `toolchain` stage of `mailserver/Dockerfile`: the official Go image, pinned by tag and digest in that file and nowhere else. The run:

- has no network, so nothing can be downloaded: the module uses the standard library only;
- sees `mailserver/` mounted read-only;
- uses a compose project of its own, `mailkern-test-…`, removed when it ends like every other run's.

`GoTestRun` reads the event stream and prints each package's result and the output of every failed test. It applies the same guard as PHPUnit's. The run fails when:

- `go test` printed no package result, or a package started and never got one (a killed run);
- a package failed to build;
- a test failed, panicked or ended the test binary;
- no test ran although test files exist;
- `go test` exited non-zero.

Tests are counted at the top level, not their subtests. Go counts no assertions, so its verdict says `assertions=0`.

`php bin/test --go-image` builds `mk-mail` from `mailserver/Dockerfile` (a static binary on `scratch`) in a project of its own. It starts the `mk-mail` service with `up --wait` and checks the running container:

- Docker reports it healthy;
- the health check is the binary itself (`/mk-mail healthcheck`), not a shell;
- it runs as uid 10001, both as configured and in `docker top`;
- the root filesystem is read-only, every capability is dropped, and `no-new-privileges` is set;
- no port is published;
- neither `/bin/sh` nor `sh` can be started;
- `mk-admin` runs.

Then it removes the project. Each check is one "test" in the verdict line.

`php bin/test --clamav-image` does the same for the virus scanner (`docker/clamav`, [docs/VIRUS-SCANNING.md](docs/VIRUS-SCANNING.md)). Run it after a change there or to the `clamav` services. It starts the `clamav` service of `docker-compose.yml` without a network, then `clamav-e2e`, and checks:

- the capabilities, the read-only root, the memory limit, and that no port is published;
- that clamd and freshclam run, as the user `clamav`;
- that clamd answers `PING` and `VERSION`, passes a clean stream and finds the EICAR test string;
- for the `clamav` service, that killing clamd, and then freshclam, ends the container, and Docker starts it again, healthy, with both (#1183).

The SMTP intake's end-to-end tests (`tests/MailserverE2e/SmtpIntakeTest.php`, since M2.8) are part of the mail server's suite: a scripted SMTP client signs in to `mk-mail-e2e` on 587 with an API key, sends, and checks that a message is answered `250` only once it is stored, and with a temporary failure while the API is down. Before M2.8 they ran against Haraka in a suite of their own.

On your machine, `php bin/test` only needs a PHP that can start a script: it builds the `tests` service of `compose.local.yml` (the production runtime plus dev dependencies), starts MariaDB and Redis for it, and runs PHPUnit inside. Without PHP on the host, run the same thing directly:

```sh
docker compose -f compose.local.yml --project-name mailkern-test run --rm --build tests
```

The integration tests use their own database (`mailkern_test`, dropped and recreated on every run) and Redis database 15. Every `php bin/test` run uses a compose project of its own, `mailkern-test-` followed by 8 random hex characters, and prints the name first. When the run ends it tears down only that project: its containers, network, volumes and the image built for it. The build cache keeps the next build fast. So runs that overlap never share a database or remove each other's MariaDB, Redis or network: yours, the merge gate's and another checkout's.

Each run needs a Docker network of its own, and Docker's default address pools hold about 31 networks on a machine, counting every other project's. When none is free, the run prints that it waits, tries again every 15 seconds for up to 10 minutes, and only then fails.

At its start a run also removes what crashed runs left behind (`src/Testing/TestProject.php`), within these limits:

- only projects whose name starts with `mailkern-test-`;
- only when all their containers are more than 30 minutes old;
- never while their `tests` container still runs;
- volumes of such projects that have no containers left, also only after 30 minutes;
- networks of such projects in the same way, and only when no other container uses them, running or stopped.

No other project is touched: not `mailkern-test` itself, not `mailkern-local`, not anything else.

Run directly as above, stop it yourself with `docker compose -f compose.local.yml --project-name mailkern-test down`.

`bin/test` guards the result:

- The run passes only when PHPUnit exits with 0 **and** prints a summary line it can read. A run that prints no summary (a fatal error, a killed process, a bootstrap that exits) counts as a failure, whatever its exit code.
- When test files exist, at least one test must run, so a filter or suite that matches nothing fails.
- The last line of every run is one machine-readable verdict:

  ```
  MAILKERN-TESTS: status=<passed|failed|none> tests=<n> assertions=<n> skipped=<n> reason=<text>
  ```

  `skipped` counts the tests that ran but were skipped. A suite can pass with every test skipped, as the mail server's specification does until it is built (`tests=18 … skipped=18`), and the line says so.

CI (`.github/workflows/ci.yml`) runs the same container on manual dispatch only: GitHub → Actions → CI → Run workflow. The Go workflows are described above.

**Real-browser proofs:** `php bin/proof <script> <rows> <out folder>`, for example `php bin/proof ses-connections-proof.mjs 3 /tmp/mk-proof`, runs one of the scripts in `tests/Browser` in headless Chrome against the app on throw-away data. Like `bin/test`, each run is a compose project of its own (`mailkern-proof-…`) that removes everything it started when it ends, also on a failure or Ctrl+C, and clears what crashed proofs left after 30 minutes. [tests/Browser/README.md](tests/Browser/README.md) says what each proof checks.

## Running the stack locally

```sh
docker compose -f compose.local.yml up -d --build
curl -i http://localhost:8080/healthz
docker compose -f compose.local.yml ps          # every service shows (healthy)
docker compose -f compose.local.yml logs -f web worker scheduler
docker compose -f compose.local.yml down        # stop; add -v to drop the database and Redis volumes
```

To sign in to the admin UI, create the first operator; the command prints an initial password:

```sh
docker compose -f compose.local.yml exec web php bin/mailkern user:create-operator you@example.com "Your name"
```

Then open http://localhost:8080 and sign in; Mailkern asks you to choose your own password first.

Local passwords and the local `APP_KEY` are fixed values in `compose.local.yml` and only reach containers bound to `127.0.0.1`. Mailpit captures mail for local work: web UI on http://localhost:8025, SMTP on `localhost:1025`. Mailkern's own SMTP submission is the mail server's: the local demo (`docs/DEMO.md`) publishes it on `localhost:1587` (STARTTLS) and `localhost:1465`. When one of those ports is taken on your machine, choose others: `MAILKERN_HTTP_PORT=18080 MAILPIT_UI_PORT=18025 MAILPIT_SMTP_PORT=11025 docker compose -f compose.local.yml up -d`. Nothing in the local stack needs a credential or reaches AWS.

## Deploy with Coolify

Coolify builds `docker-compose.yml` from the `main` branch and redeploys on every push to `main`. `develop` never deploys, which is why pull requests into it may merge on their own. **Never point Coolify at `develop`** without first switching off that rule (`nx gate auto-merge off mailkern`).

### What runs

| Service | What it does | Health check |
|---|---|---|
| `web` | nginx and PHP-FPM in one container under supervisord, port 8080, behind Coolify's proxy. Runs pending migrations at start | nginx (8080) and PHP-FPM (9000) both accept a TCP connection |
| `worker` | Runs queued jobs | its heartbeat file is at most 300 s old |
| `scheduler` | Runs periodic tasks (recover expired job leases every minute, prune old jobs every hour); one instance is active at a time | its heartbeat file is at most 120 s old |
| `mariadb` | MariaDB 12.3, the current long-term-support release; data in the `mariadb-data` volume | `healthcheck.sh --connect --innodb_initialized` |
| `redis` | Redis 8.10 with append-only persistence, password required; data in the `redis-data` volume | `redis-cli ping` |

One image serves `web`, `worker` and `scheduler`. The SMTP intake of slice 11 (Haraka, the `smtp` service) was removed at M2.8; the mail server `mk-mail` takes its logins and joins this stack with its go-live (see [SMTP submission](#smtp-submission)). nginx and PHP-FPM share a container because nginx then needs no copy of the code and Coolify routes one service; supervisord restarts either process if it dies. Everything in the image runs as the non-root user `mailkern` (uid 10001). No service publishes a host port.

### Steps

1. **Connect GitHub** (once per Coolify server). In Coolify, open *Sources* → *+ Add* → *GitHub App*, create it for the `sitepointsystems` organisation and install it with access to the `mailkern` repository. Skip this if a GitHub App with access to the organisation already exists.
2. **Create the application.** *Projects* → choose or create the project (for example `Mailkern`) → environment `production` → *+ New* → *Private Repository (with GitHub App)* → pick the GitHub App → repository `sitepointsystems/mailkern-server` → branch **`main`** → build pack **Docker Compose** → Docker Compose location **`/docker-compose.yml`** → *Continue*.
3. **Set the domain.** On the application's configuration page Coolify lists the services. Enter the domain on **`web`**, for example `https://app.mailkern.com` (the port is already known from `SERVICE_FQDN_WEB_8080` in the compose file; if Coolify asks for it, enter `https://app.mailkern.com:8080`). Leave the other services without a domain. The web client's `webmail` service (#688) is reached only once the mail host is routed to it, together with mk-mail's JMAP paths: [`docs/OPERATIONS.md`](docs/OPERATIONS.md), "Serve the web client".
4. **Point DNS at the server.** In the Cloudflare zone for mailkern.com, add an `A` record for that host name with the Coolify server's IP address. Keep it *DNS only* (grey cloud) until Coolify has issued the Let's Encrypt certificate; it can be proxied afterwards with SSL mode *Full (strict)*.
5. **Fill in the environment variables.** *Environment Variables* tab, as described in `.env.example`. Generate each password with `openssl rand -hex 24`:
   - `DB_PASSWORD` (required)
   - `DB_ROOT_PASSWORD` (required)
   - `REDIS_PASSWORD` (required)
   - `APP_KEY` (required): generate it with `openssl rand -hex 32` (64 hexadecimal characters). Mailkern derives from it the keys for API key fingerprints, sessions, form tokens and delete confirmations. **Keep it for good:** a new `APP_KEY` makes every API key and every session invalid at once, so tenants would need new keys.
   - `PUBLIC_URL` (recommended): the same domain as in step 3, for example `https://app.mailkern.com`, without a path or a port. Amazon SNS posts SES feedback (bounces, complaints, deliveries) to it. The `web` container knows the domain anyway from `SERVICE_FQDN_WEB_8080`, which Coolify sets to the bare domain. The `worker` and `scheduler` only know it from `PUBLIC_URL`. Without it, the scheduled check of an SES connection cannot subscribe the connection's feedback topic, and only *Check now* on the connection's page does.
   - optional: `DB_NAME` (default `mailkern`), `DB_USER` (default `mailkern`), `LOG_LEVEL` (default `info`), `WORKER_LEASE_SECONDS` (default `120`), `JOBS_RETENTION_DAYS` (default `14`)

   A deploy without the four required values stops with a message naming the missing one. Set `DB_NAME`, `DB_USER` and the passwords before the first deploy: MariaDB creates its user from them only when the volume is new.
6. **Persistent storage.** Nothing to add: Coolify creates the named volumes `mariadb-data` and `redis-data` from the compose file and lists them under *Storages*. They survive redeploys and restarts.
7. **Auto deploy.** *Configuration* → *Advanced*: make sure *Auto Deploy* is on. With the GitHub App, Coolify receives the push webhook itself; every push to `main` builds and deploys.
8. **Deploy.** Press *Deploy* and follow the build log. When it finishes, every service shows *healthy*, and `https://<your domain>/healthz` answers `200` with `{"status":"ok"}`. `503` with `{"status":"unavailable"}` means the database, a pending migration or Redis is not right. The checks themselves (which one failed, the `schema_version`) are shown only to an operator signed in to the admin UI in the same browser, and on the internal port (`docs/OPERATIONS.md`, "Health and alarms").
9. **Create the first operator.** In Coolify, open the `web` service's *Terminal* and run `php bin/mailkern user:create-operator you@example.com "Your name"`. It prints an initial password once. Sign in at `https://<your domain>/`; Mailkern asks you to choose your own password first. Further users are created in the UI under *Users* (see "Users and view as" below).

### First steps after a deploy

**Why `/` and `/v1/…` answer 404 on an old version.** The first release (`9e7c13c`, slice 0b) holds only the platform base: `GET /healthz` is its one route. Every other address answers a 404 problem such as `{"code":"not_found","detail":"There is nothing at /."}`, and `/v1/me` and `/sign-in` answer 404 as well, not 401: the address does not exist in that version, so no key would change the answer. The admin UI, users, tenants, API keys (slice 1a) and members (slice 2) arrive with the first release that contains them. Check which version runs: `/healthz`, opened while signed in as an operator, names the database `schema_version`; `0004_memberships` or later means the admin UI and the API are there.

**From a fresh deploy to a first API call:**

1. **Set `APP_KEY` in Coolify first** (*Environment Variables*, step 5 above): `openssl rand -hex 32`, 64 hexadecimal characters, stored in Coolify and nowhere else, and kept for good. A deploy without it stops with a message naming it.
2. **Deploy** and wait for `https://<your domain>/healthz` to answer `200`. The migrations run on their own when the `web` container starts.
3. **Create the first operator.** In Coolify, open the `web` service → *Terminal* and run:

   ```sh
   php bin/mailkern user:create-operator you@example.com "Your name"
   ```

   It prints an initial password once. To keep it out of the terminal's log, add `--secret-file /tmp/operator.secret`: the password goes to that new file (mode 0600) instead; read it, then delete the file.
4. **Sign in** at `https://<your domain>/sign-in` (opening `https://<your domain>/` leads there too) with that e-mail address and password, then choose your own password, which Mailkern asks for first.
5. **Create a tenant:** *Tenants* → *Create tenant*. A tenant is one customer account; its keys, members and audit log belong to it.
6. **Create an API key:** in the tenant's row menu (⋮) → *API keys* → *Create API key*. Tick the scopes it needs. The secret (`mk_` and 48 hexadecimal characters) is shown once, in a modal: store it where the program that uses it keeps its secrets. Mailkern keeps only a fingerprint and can never show it again; a lost secret means a new key.
7. **Optionally add members:** under the tenant's *Members* → *Add member*, enter the person's e-mail address, a role (owner, member or viewer) and, if they have no account yet, their name. An existing account is just added. For a new one, Mailkern creates the account with a generated initial password and shows it once, in a modal: the e-mail address and the password, each with *Copy*, and *Copy invitation text* with the sign-in address. Give it to the person yourself, through a channel you trust: Mailkern sends no e-mail yet. At their first sign-in they choose their own password, and the initial one stops working. They see only their tenants.

**Which API key for what.** An API key acts for one tenant only, within its scopes. Send it in the `Authorization` header:

```sh
curl -s https://<your domain>/v1/me -H "Authorization: Bearer mk_your_secret_here"
```

`GET /v1/me` answers with the key, its tenant and its scopes; `401` means the key is wrong, deleted or expired.

| Scope | Lets the key |
|---|---|
| `api_keys:read` | list and read the tenant's API keys (given by default) |
| `api_keys:write` | create and edit API keys, never with scopes it does not hold itself |
| `api_keys:delete` | delete, restore and permanently delete API keys |
| `audit:read` | read the tenant's audit log (given by default) |
| `members:read` | list and read the tenant's members |
| `members:write` | add members and change roles, up to the roles whose scopes the key holds |
| `members:delete` | remove, restore and permanently delete members |

A key never needs more than the scopes of the work it does; delete scopes are given only when ticked.

**What needs an operator's signed-in session, not a key:** everything across tenants. Creating, editing and deleting tenants (`/v1/tenants`), users (`/v1/users`) and their sessions, and the platform-wide audit log (`/v1/audit-events` without `?tenant=`) are for platform operators, in the admin UI or over the API with the session cookie and the `X-CSRF-Token` header. A key gets `403 operator_required` there, whatever its scopes. A tenant's first key is therefore made by an operator in the UI; later keys can be made by a key holding `api_keys:write`.

### Operating

```sh
php bin/migrate --status                                    # in the web container: applied and pending migrations
php bin/migrate                                             # apply pending ones by hand (also done at every start)
supervisorctl -c /etc/supervisor/web.conf status            # in the web container: nginx and php-fpm
php bin/worker --drain                                      # in the worker container: run what is due, then exit
php bin/worker --lane=delivery --drain                      # only the sending lane
```

The worker serves two lanes: `delivery` (sending messages) first, then `default` (checks and housekeeping).

Logs are JSON lines on stderr (application) and stdout (nginx access log). The worker and the scheduler stop cleanly on `docker stop`: they finish the current job and exit within seconds. They also end themselves after an hour, or the worker after 1,000 jobs, and the restart policy starts a fresh process.

### Backups

Production database backups go to the Hetzner Storage Box, like the owner's other products on the same Coolify server. That server's host backup script runs every six hours and finds containers by image name. It dumps every MariaDB container with the root password from the container's own environment (`MARIADB_ROOT_PASSWORD`, which is why `DB_ROOT_PASSWORD` is required). It also mirrors the Docker volumes and syncs everything to the Storage Box, where the box keeps daily snapshots. Mailkern needs no backup service of its own and stores no backup credential.

At the first deploy:

1. **Check that Mailkern's database is in the backup.** After the next six-hourly run, the backup log lists a dump line for the Mailkern `mariadb` container (Coolify project `Mailkern`, service `mariadb`), and the Storage Box holds the matching `.sql.gz`. If the line is missing, add the container to the host script's discovery before going further.
2. **Test a restore.** Take that dump from the Storage Box and load it into a throw-away MariaDB 12.3 container with no network. Then check that `schema_migrations` lists every migration up to the one `/healthz` reports as `schema_version` to a signed-in operator, and that the row counts of `tenants`, `users`, `memberships`, `api_keys`, `audit_events` and `jobs` match live. Remove the container afterwards. Write the date and the result in the project note.
3. **The Redis data is not backed up on purpose.** Today it holds only queue wake-up signals, and workers poll the database anyway, so nothing is lost without it (the queue itself is in MariaDB). It also holds the sending rate-limit counters, which are short-lived by nature. The `redis-data` volume is mirrored with the other volumes anyway.

The raw `mariadb-data` volume mirror is not a restorable backup of a running database; the dump is.

## The API and MCP

Every operation is described in [openapi/mailkern.yaml](openapi/mailkern.yaml); the admin UI and the MCP tools call the same operations.

- **API keys** belong to a tenant. An operator creates the first key of a tenant in the UI (*Tenants* → the tenant → *API keys* → *Create API key*); the secret (`mk_` and 48 hexadecimal characters) is shown once. Send it as `Authorization: Bearer mk_…`. `GET /v1/me` tells a caller who it is, its tenant and its scopes.
- **Scopes:** `api_keys:read`, `api_keys:write`, `api_keys:delete`, `audit:read`, `members:read`, `members:write`, `members:delete`, `ses_connections:read`, `ses_connections:write`, `ses_connections:delete`, `domains:read`, `domains:write`, `domains:delete`, `suppressions:read`, `suppressions:write`, `suppressions:delete`, `messages:read`, `messages:write`, `messages:delete`, `webhooks:read`, `webhooks:write`, `webhooks:delete`, `usage:read`, `tenants:read`, `tenants:write`, `tenants:delete` (child tenants, see "Parent tenants" below), `tenant_ai:read`, `tenant_ai:write` and `ai:use` (AI assist, see below). A new key gets the two read scopes `api_keys:read` and `audit:read` unless others are named; a delete scope is never given unless asked for, and a key cannot give another key a scope it does not hold itself.
- **Members:** people who are not platform operators reach a tenant through a membership, added under *Tenants* → the tenant → *Members* (or `POST /v1/tenants/{tenant}/members` with `email`, `role` and, for an address without an account, `name`).
  - **Existing account:** it is attached as it is, with no detail about it.
  - **Unknown address:** Mailkern creates the account (never an operator) and the membership together, and answers once with `initial_password`. That is 20 generated characters in five groups (no look-alike characters such as `0`/`O` or `1`/`l`). Mailkern keeps only its Argon2id hash and sends no e-mail: pass it on yourself. In the UI it is shown once, in a modal, with copy buttons and a ready invitation text.
  - **The first sign-in:** the person signs in at `/sign-in` with the address and the initial password, under the usual sign-in limits. Until they choose their own password they reach nothing else: the UI shows only *Choose your password*, and the API answers `403 password_change_required` to everything except `GET /v1/me` and `POST /v1/me/password` (`{"password": "…"}`; not the initial password). After that the initial password no longer works and their other sessions end.
  - **Lost or not yet passed on:** *New initial password* in the member's row menu (or `POST …/members/{member}/initial-password`) replaces it and shows the new one once. This only works for an account made for this tenant whose person has not chosen a password yet, never for an operator, so nobody takes over an account in use.
  - **Who sees what:** only an owner, an operator or a key with `members:write` can add members. The person adding never sets or sees the password the member chooses. An existing account is only attached; its name and password stay as they are.
  - **What the answer tells:** an initial password in the answer means the account is new. Anyone who may add members can therefore learn whether an address has an account. That is less than before, not nothing.
  - **The risk of a password passed on by hand:** whoever sees the message the initial password travels in can sign in as the new member until the member chooses their own password. The initial password does not expire. What limits the risk: the account reaches only that tenant with the role given, the first sign-in can only choose a password, the member notices when the given password stops working, and *New initial password* replaces it at any time before that.
  - **Set-password links** from before this change are gone (#1552): the page `/set-password/{token}`, its code and the `password_tokens` table (migration 0064, rollback in `database/rollbacks/`). None had worked since 2026-12-07. An account made before initial passwords that never set its password gets one through *New initial password*.
  - **Removing a membership leaves the account:** an operator deletes it on the *Users* page.

  The role decides the scopes there: `owner` holds every scope, `member` manages API keys without deleting them and reads the audit log, the member list, the SES connections and the domains, suppresses addresses without releasing them, and sends, edits and cancels messages without deleting them, and reads the webhook endpoints and their deliveries, the tenant's usage and its child tenants, `viewer` only reads. Only an owner or an operator manages owners, and the last owner of a tenant stays until someone else is made owner. A member signs in to the same admin UI and sees their tenants in the sidebar.
- **Users and view as** (platform operators; work item #334):
  - **Create user** (*Users* → *Create user*, or `POST /v1/users` with `email` and `name`): Mailkern makes an initial password and shows it once, in the modal *User created: give them this*, with the e-mail address, a copy button for each and *Copy invitation text*. Over the API and MCP (`users_create`) it is `initial_password` in that one answer. Mailkern keeps only its hash and sends no e-mail and no link: pass it on yourself, through a channel you trust. The person must choose their own password at the first sign-in. A password sent in through the API is accepted but not echoed, and must be replaced the same way.
  - **New initial password** in a user's row menu (or `POST /v1/users/{user}/initial-password`, MCP `users_initial_password`) replaces the password, signs the user out everywhere and shows the new one once. Not for your own account: change that under *Your profile*.
  - **Check sign-in** (in that modal) and **View as** (in the row menu of a user who is not an operator) sign your browser in as the user, to see and do what they see and do, for 30 minutes at most. It starts where they start: *Choose your password* (with the form off) for a new account. A banner on every page names the user and you and has **Return to my account**; signing out returns too. Everything you do meanwhile is recorded as "you as them", and start and end are in the audit log with your address. While viewing as, nobody can change the user's password, e-mail address, profile, sessions or API keys or send a message (`403 not_while_viewing_as`).
  - **Only in the admin UI:** `POST /v1/users/{user}/view-as` answers with a one-time `start_url` that works for two minutes, once, and only in the session that asked for it. Never as another operator, yourself or a deleted user. An API key, MCP and the command line cannot start one. `GET /v1/me` shows `view_as` while it lasts, and `DELETE /v1/me/view-as` ends it.
- **SES connections:** see "SES connections" below.
- **Sending domains:** see "Sending domains" below.
- **Suppressions:** see "Suppressions" below.
- **Messages:** see "Sending messages" below.
- **AI assist** (translate, rewrite, summarise, draft a reply, suggest a subject, with the tenant's own OpenRouter key): see [docs/AI-ASSIST.md](docs/AI-ASSIST.md).
  - **The API:** `POST /v1/ai/translate`, `/rewrite`, `/summarize`, `/draft-reply` and `/suggest-subject`, with an API key holding `ai:use`. Owners and members hold it; a new key gets it only when it is named.
  - **MCP:** the same five as the tools `ai_translate`, `ai_rewrite`, `ai_summarize`, `ai_draft_reply` and `ai_suggest_subject`.
  - **The tenant's setting:** `GET`/`PATCH /v1/tenants/{tenant}/ai` and `DELETE …/ai/key` (`tenant_ai:read` and `tenant_ai:write`, owners only; MCP `tenant_ai_get`, and never a key through MCP).
  - **A user's own switch:** `GET …/mailboxes/{mailbox}/ai` (`mailboxes:read`, MCP `mailbox_ai_get`), read only.
- **Deleting:** `DELETE` is a soft delete, undone with `POST …/restore`. A permanent delete takes two steps: `POST …/permanent-delete/preview` lists what will be lost and returns a `confirm_token`; `DELETE …/permanent` with the header `Mailkern-Confirm: <token>` deletes. The token is valid for ten minutes, once, for the caller who asked for the preview.
- **MCP over HTTP:** `POST /mcp` with the same `Authorization` header, one JSON-RPC 2.0 message per request (`initialize`, `tools/list`, `tools/call`). Each operation is a tool (`tenants_list`, `api_keys_create`, …); a `*_delete_permanently` tool called without `confirm_token` returns the preview and deletes only when called again with the token.
- **MCP on the server:** `php bin/mcp --as=you@example.com` in the `web` container speaks the same protocol on stdin and stdout and acts as that platform operator, for an AI client running on the server itself.

## SES connections

Each tenant sends through its own Amazon SES account. Mailkern has no AWS account of its own: every call to AWS is signed with the tenant's key.

1. **In the tenant's AWS account,** create an IAM user for Mailkern, attach the policy Mailkern shows (beside the *Create SES connection* form and on every connection's page, with a *Copy policy* button), and create an access key for that user. The policy allows:
   - `sts:GetCallerIdentity`, to check whose key it is;
   - sending (`ses:SendEmail`, `ses:SendRawEmail`);
   - reading the SES account and its identities, and creating identities;
   - only for configuration sets and SNS topics whose names start with `mailkern-`: creating and reading them, which Mailkern does for bounce and complaint feedback.
2. **In Mailkern,** *Tenants* → the tenant → *SES connections* → *Create SES connection*, with the region and the key pair (or `POST /v1/tenants/{tenant}/ses-connections` with `region`, `access_key_id`, `secret_access_key`, and an optional `name`). The secret access key is stored encrypted with a key derived from `APP_KEY`, bound to that one connection. It is never shown, returned, logged or audited again: answers only say `has_secret`.
3. **The check** runs at once when a key comes with the connection, again on *Check now* (`POST …/ses-connections/{connection}/check`, or the row menu), and every hour on its own. It asks AWS whose key it is, reads the SES account's sandbox state, quota and send rate, and, the first time the key works, creates in the tenant's account the configuration set `mailkern-…`, the SNS topic `mailkern-feedback-…` and the event destination between them. Nothing is sent.

The **state** says what to do next:

| State | Meaning |
|---|---|
| *Needs a key* (`pending_credentials`) | no key yet, or not checked yet |
| *Key refused* (`credentials_invalid`) | AWS refused the key or could not read the account; the reason says which |
| *Feedback pending* (`feedback_pending`) | the key works, but the feedback set-up was refused; the reason names the missing permission, and the next check tries again |
| *Sandbox* (`sandbox`) | the SES account is in the SES sandbox: only verified addresses, 200 a day. Request production access in the SES console |
| *Ready* (`ready`) | production access |
| *Degraded* (`degraded`) | AWS switched sending off for the account |
| *Paused* (`paused`) | someone paused the connection; checks go on |

When AWS cannot be reached, the state stays as it was and *Last check* shows the error.

A new key pair or a new region forgets what the old one proved and is checked at once. Deleting a connection can be undone. A permanent delete removes the stored key and the quota readings. **What Mailkern created in AWS stays there:** the configuration set, the SNS topic and the IAM user's access key. Delete them in the AWS console if they are no longer wanted. A connection cannot be deleted permanently while any sending domain uses it, deleted domains included: delete those first.

## Sending domains

A sending domain is a domain a tenant sends from. Mailkern creates it as an identity in the tenant's own SES account, through one of the tenant's SES connections, and tells the tenant which DNS records to publish. Mailkern never changes DNS itself.

1. **In Mailkern,** *Tenants* → the tenant → *Domains* → *Create sending domain*, with the domain and the SES connection (or `POST /v1/tenants/{tenant}/domains` with `domain`, `ses_connection_id` and an optional `mail_from_domain`). The MAIL FROM domain defaults to `mail.<domain>`; leave it empty (`null`) for SES's own.
2. **At the DNS host,** publish the records shown on the domain's page (each with a *Copy* button; the API returns them as `records`):
   - three DKIM CNAMEs, `<token>._domainkey.<domain>` → `<token>.dkim.amazonses.com`: these decide whether the domain is verified;
   - for the MAIL FROM domain, an MX `10 feedback-smtp.<region>.amazonses.com` and a TXT `v=spf1 include:amazonses.com ~all`;
   - a DMARC TXT at `_dmarc.<domain>`, `v=DMARC1; p=none; …` to start with (any DMARC record you already have counts).

   No SPF record on the domain itself is needed: SES sends with the MAIL FROM domain.
3. **The check** runs when the domain is added or changed, on *Check now* (`POST …/domains/{domain}/check`, or the row menu), and on its own: every 10 minutes until the domain is verified, then hourly. It creates the SES identity if it is missing, asks SES about DKIM and MAIL FROM, and looks up every record in public DNS.

| State | Meaning |
|---|---|
| *Pending* (`pending`) | the identity is not created yet: the connection has no working key, or SES refused (the reason says why) |
| *Verifying* (`verifying`) | waiting for the DKIM records to be found, or for SES to see them |
| *Verified* (`verified`) | SES signs with DKIM and every DKIM record is published |
| *Failing* (`failing`) | it was verified and a DKIM record is gone, or SES gave up; the reason says what to do |

Each record also shows *Found*, *Missing* or *Different value*, with what DNS answered. When AWS or DNS cannot be reached, the domain keeps what was known and *Last check* shows the error.

A new key or region on the SES connection starts its domains again: the identity belongs to one AWS account and region. **API keys** can be limited to some domains (`domains` on the key, or *Only the sending domains ticked below* in the key form); such a key can send only from those domains. Deleting a domain can be undone; a permanent delete removes its records and takes it off every key's list. **The identity in SES stays there:** delete it in the SES console if it is no longer wanted.

## Suppressions

A suppression is an address a tenant must not send to. Each one has a reason (*Complained*, *Hard bounce*, *Repeated soft bounces*, *Invalid address*, *Unsubscribed* or *Manual*), a source (added by hand, imported, or from SES feedback) and a note. Mail to a suppressed address is not sent: the message is recorded as *Suppressed* with the reason.

- **Add one:** *Tenants* → the tenant → *Suppressions* → *Create suppression* (or `POST /v1/tenants/{tenant}/suppressions` with `email`, an optional `reason`, default `manual`, and `note`). An address is suppressed once per tenant; the address cannot be changed afterwards.
- **Import:** *Import CSV* (or `POST …/suppressions/import` with the CSV text as `csv`, plus a default `reason` and `note`), up to 2 MB and 10,000 rows. A file without a header has the address in its first column; with a header, the columns `email`, `reason` and `note` are found by name, in any order, with `,` or `;`. Rows that cannot be read are skipped and listed with their line and why; addresses already suppressed are counted and left alone.
- **Export:** *Export CSV* downloads the list of the tab in view (or `GET …/suppressions/export?state=active|deleted|all`, which returns the CSV inside JSON). Cells that a spreadsheet would run as a formula start with `'`.
- **Addresses** are stored as a keyed hash, to look them up, and encrypted, to show them, never in clear. International domains are entered in their `xn--` form. Audit events record the suppression's id and reason, never the address.
- **Who may do what:** owners do everything; members suppress, edit and import but cannot release; viewers read and export.
- **Release, restore and erase:** *Delete* releases the address, so mail can reach it again. *Restore* suppresses it again with its reason. *Delete permanently*, on a released address, erases it from the database for good, after a preview and a confirmation.

## Sending messages

A tenant sends through its own SES connection, from one of its verified sending domains.

- **Send:** *Tenants* → the tenant → *Messages* → *Send message*, or `POST /v1/tenants/{tenant}/messages` with `from`, an optional `from_name`, `to` (1 to 50 addresses), `subject`, `text` and/or `html`, and optionally `reply_to`, `headers`, `tags` (up to 10 `name: value` pairs, passed to SES as message tags) and `scheduled_at` (up to 30 days ahead).
  - Raw MIME you built yourself goes to `POST …/messages/mime` with `from`, `to` and `raw` (the message as a JSON string). Mailkern adds a `Message-ID` and a `Date` when missing and removes `Bcc` headers. Use this for copies and attachments.
  - The whole message may be up to 10 MB once encoded.
  - **One body for all recipients:** a submission stores its MIME once and makes one message per recipient, so the `To` header lists every recipient of the submission. Send separately when recipients must not see each other.
  - **Idempotency:** send an `Idempotency-Key` header (MCP: `idempotency_key`). Repeating the same request with the same key returns the same submission (`200`) and sends nothing again; the same key with a different request is refused (`409 idempotency_conflict`).
  - The answer is a submission (`sub_…`) with each recipient's message (`msg_…`). A suppressed recipient's message is *Suppressed* at once and never sent.
- **What happens next:** the worker hands each message to SES, within the platform's, the tenant's and the connection's rate (70 % of what SES allows). The message page shows the state and a timeline of every call to SES and what followed.

| State | Meaning |
|---|---|
| *Queued* (`queued`) | waiting to be sent, or scheduled |
| *Preparing* (`preparing`) | a worker has picked it up |
| *Sending* (`sending`) | handed to SES; the answer is not in yet |
| *Accepted* (`accepted`) | SES accepted it; what happened next arrives as SES feedback (below) |
| *Delayed* (`delayed`) | SES could not deliver yet and keeps trying |
| *Delivered* (`delivered`) | the recipient's mail server took it |
| *Soft bounce* (`soft_bounced`) | a temporary bounce (a full mailbox, say); the address stays usable unless it keeps bouncing (below) |
| *Hard bounce* (`hard_bounced`) | a permanent bounce; the address is now suppressed |
| *Complaint* (`complained`) | the recipient marked it as spam; the address is now suppressed |
| *Suppressed* (`suppressed`) | the address is on the tenant's suppression list |
| *Rejected* (`rejected`) | SES refused the address, at the call or afterwards |
| *Failed* (`failed`) | it could not be sent; the reason and the error say why |
| *Cancelled* (`cancelled`) | cancelled before it was sent |

- **Waiting and retrying:** while the tenant may not send, the connection is paused or failing, the domain is not verified or the daily quota is used up, the message waits with the reason shown and is tried again later. Temporary SES errors are retried with growing pauses; permanent ones stop. When SES does not answer in time, the message may still have been accepted: Mailkern waits 15 minutes and then retries once with the same `Message-ID`, so a duplicate is possible only if SES accepted the first call.
- **Edit and cancel:** while a message is queued, its tags and schedule can be changed (`PATCH …/messages/{message}` with `If-Match`) and it can be cancelled (`POST …/cancel`, or *Cancel sending* in the menu).
- **Delete:** *Delete* hides a message; it is refused while the message may still go out, so cancel it first. *Restore* shows it again. *Delete permanently* erases it with its timeline, and the stored body when no other recipient of the submission uses it.
- **Who may do what:** owners do everything; members send, edit and cancel; viewers read. A key limited to some sending domains sends only from those.
- **Privacy:** the body and the recipient's address are stored encrypted. Audit events record ids and counts, never addresses.

## SMTP submission

Apps, devices and mail clients that speak SMTP send through Mailkern like the API does (slice 11). A tenant's *SMTP* tab shows the settings and the keys that can sign in. Since M2.8 the SMTP server is the mail server `mk-mail` (submission on 587 and 465, `docs/MAILSERVER.md` section 5); Haraka, which took these logins before, is gone.

- **Signing in:** port 587 with STARTTLS, or 465 with TLS. The user name can be anything (`apikey`, say); the password is an API key of the tenant with the scope `smtp:send` (*Send by SMTP*). *Create an SMTP key* on the tab opens the API keys form with only that scope ticked. A deleted or expired key stops signing in at once: `mk-mail` asks the control plane at every key login and never caches one. `POST /v1/smtp/auth` (MCP `smtp_auth`) answers which tenant a key sends for. Mailboxes sign in on the same ports with their own password or an app password.
- **What is taken:**
  - The envelope sender (MAIL FROM) must be on a verified sending domain of the key's tenant (and one the key may use), and the From header on the same domain. A key limited to some domains is refused at MAIL FROM (`553`) for any other; for an unlimited key the domain is checked after DATA.
  - At most 50 recipients and 10 MB per message, 7-bit or UTF-8.
  - Each recipient becomes one message sharing one stored body, as with `POST …/messages/mime`. Bcc recipients get the message and the Bcc header is removed.
  - Suppressions and the daily limit apply as for the API.
  - Each message counts as an *SMTP message* in usage. Recipients on this server's own mail domains are delivered locally by `mk-mail`.
- **The answers:**
  - `250` only after Mailkern stored the message, with the message's trace id (`Ok: queued as tr_…`).
  - `550` with the reason when Mailkern refuses it: an unverified domain, a From on another domain, a key without the scope, and also a tenant that may not send right now (Haraka answered that one with `450`).
  - `451`, try again later, when Mailkern cannot store it now: an outage. Your client keeps the message and retries; a retry of the same message is stored once.
- **Not published yet:** production has no SMTP server until the mail server's go-live (work item #369), which needs a host name (DNS), firewall rules, a certificate and the owner's decision. Locally the demo publishes `mk-mail`'s submission on `localhost:1587` and `localhost:1465`.

## SES feedback

SES tells Mailkern what happened to each message through Amazon SNS: the SNS topic `mailkern-feedback-…` that the connection's check created posts every send, delivery, delay, bounce, complaint and reject to `POST /v1/feedback/ses/<token>`, where the token is the connection's own.

- **The subscription:** a check of the connection asks SNS to subscribe that address, and SNS confirms it by posting to it. The connection's page shows *Feedback subscription*: *Not subscribed yet*, *waiting for Amazon SNS to confirm*, or *Confirmed*. If SNS has not confirmed 10 minutes later, the next check asks again.
- **The public address:** SNS must reach Mailkern over HTTPS. In the `web` container Mailkern takes it from the domain Coolify gives the service (`SERVICE_FQDN_WEB_8080`, or `SERVICE_URL_WEB`); the `PUBLIC_URL` variable (for example `https://app.mailkern.com`) wins when it is set. Both compose files pass `PUBLIC_URL` to `web`, `worker` and `scheduler` (work item #290), so with it set in Coolify the scheduled checks subscribe a connection too. Without any address, no subscription is asked for, and only *Check now* (which runs in `web`) subscribes a connection.
- **Verified, or refused without a word:** every message must carry a valid SNS signature from a certificate at `https://sns.<region>.amazonaws.com/` in the topic's region, and come from the connection's own topic. Anything else (an unknown token, a deleted connection or tenant, a bad signature, another topic) gets the same `403 not_accepted` and is not stored.
- **What it does:** a hard bounce or a complaint suppresses the address in the tenant at once (reason *Hard bounce* or *Complained*, source *SES feedback*), so nothing more is sent to it. Delays are shown on the message and counted, and never suppress. The message moves forward only and each event counts once, however often SNS delivers it.
- **Repeated soft bounces:** one soft bounce never suppresses: SES reports one only after it gave up retrying, and the mailbox may take the next message. An address that soft-bounced on 3 different UTC days within 14 days, with no delivery to it in between, is suppressed in the tenant (reason *Repeated soft bounces*, source *SES feedback*, a note with the count and the last message). Days are counted, not bounces, so a burst on one busy day does not suppress. Releasing the suppression starts the count again. An operator changes the rule per tenant (*Tenants* → *Edit* → *Suppress after soft bounces on (days)* and *Within (days)*, or `PATCH /v1/tenants/{tenant}` with `{"soft_bounces": {"bounce_days": 4, "within_days": 21}}`; 2 to 30 days within 2 to 90; empty or `null` for the default). A parent sets its children's on the *Child tenants* tab or with `child_tenants.update`; a child without its own keeps its parent's. Every tenant answer shows `soft_bounces` and `soft_bounces_effective`.
- **The safety pause:** when more than 0.1 % of a connection's messages over the last day drew complaints, or more than 5 % bounced hard (judged from 50 messages on), Mailkern pauses the connection and says why on its page. Its messages wait. Clean the list, then edit the connection and untick *Paused* to send again.
- **Feedback events (operators):** *Feedback events* in the sidebar lists every SNS message as it arrived, with its state: *Processed*, *Unmatched* (no message of this connection has that SES id, for example mail sent outside Mailkern with the same configuration set), *Ignored*, *Failed* or *Received*. An event's page shows the SES record and the body exactly as SNS sent it. *Replay* applies a received, unmatched or failed one again. Feedback events are never edited or deleted (`GET /v1/raw-events`, `GET /v1/raw-events/{event}`, `POST /v1/raw-events/{event}/replay`, and the MCP tools `raw_events_*`). The bodies hold recipient addresses and are stored encrypted. Erasing a connection keeps its events; erasing a tenant removes them.

## Webhooks

A tenant's own systems hear what happens to its mail: add an endpoint on the tenant's *Webhooks* tab (or `POST /v1/tenants/{tenant}/webhooks`, or the MCP tool `webhooks_create`) with an https URL and the events it wants: `message.accepted`, `delivered`, `delayed`, `soft_bounced`, `hard_bounced`, `complained`, `rejected`, `rendering_failed`, `failed`, `suppressed`, `cancelled`, `message.*` or `*`. Mailkern posts each event as JSON: `{"id": "evt_…", "type": "message.delivered", "version": "2026-12-04", "created_at": …, "tenant_id": "tnt_…", "data": {"message": {…}, …}}`.

- **The signing secret** (`whsec_…`) is shown once, when the endpoint is created or its secret rotated; store it with the receiving system. After a rotation the old secret keeps signing for 24 hours too, so the receiver can switch without missing a delivery.
- **Verify every delivery** before you trust it. Take the raw body, exactly as received, and the headers `Mailkern-Timestamp` (Unix seconds) and `Mailkern-Signature` (one or two `v1=<hex>` entries, comma-separated). Compute HMAC-SHA256 of `<timestamp>.<raw body>` with the secret, as lowercase hex, and accept the delivery when it equals one of the `v1` entries (compare in constant time) and the timestamp is within five minutes of now. In PHP:

  ```php
  $expected = hash_hmac('sha256', $timestamp . '.' . $rawBody, $secret);
  $valid = abs(time() - (int) $timestamp) <= 300 && array_filter(explode(',', $signature), fn ($e) => hash_equals('v1=' . $expected, trim($e))) !== [];
  ```

- **Answer 2xx quickly.** Anything else, no answer within 15 seconds or a redirect (never followed) is a failure: Mailkern tries again after 1, 5, 15, 60, 240 and 720 minutes and gives up after 8 attempts (*Exhausted*). An event can arrive more than once (a retry after a lost answer, or a *Redeliver*): `Mailkern-Event-Id` is the same each time, so dedupe on it.
- **Failing endpoints:** 50 failures in a row, or three days of failing, disable the endpoint; its page says why. *Resume* sends what waited. *Pause* holds deliveries the same way; so does deleting the endpoint, until it is restored.
- **The owners are told** (work item #304): a disabled endpoint opens a notice, shown to the tenant's owners as a banner on every page of the tenant until someone dismisses it or the endpoint is resumed or deleted, and listed by `GET /v1/tenants/{tenant}/notices` (MCP `notices_list`; scopes `notices:read` and `notices:write`). When the tenant's own sending is set up (a verified sending domain on a working SES connection), Mailkern also e-mails its owners from `notices@` that domain, through the tenant's own SES, counted like any of its messages. The notice and the e-mail name the endpoint by its description or host, never its URL, and the e-mail has no link: sign in as usual. Without sending of its own, a tenant is told in the app only; `email.note` on the notice says why.
- **What can be reached:** only https URLs whose host resolves to public addresses; private, loopback, link-local and cloud metadata addresses are refused, when the endpoint is saved and on every attempt.
- **Every delivery is kept** with each attempt, the endpoint's answer and the body sent (stored encrypted), on the endpoint's page and through `GET /v1/tenants/{tenant}/webhooks/{webhook}/deliveries`. *Send test event* posts a `webhook.test` event at once; *Redeliver* sends a finished delivery's event again as a new delivery.

## Usage and the daily limit

What a tenant used, by UTC day: the tenant's *Usage* tab, *Usage* in the sidebar for operators (every tenant), `GET /v1/usage` (scope `usage:read`) or the MCP tool `usage_list`. Counted from the message ledger, each message once, and never edited.

- **Metrics:** `messages_accepted` (accepted by SES), `messages_delivered`, `messages_bounced` (hard bounces), `messages_complained`, `api_requests` (calls made with an API key, over HTTP or MCP, refused ones too; the admin UI's are not counted) and `smtp_messages` (messages taken over SMTP, one per recipient, when they are stored). Feedback counts on the day SES says it happened.
- **The report:** `from` and `to` (the last 30 days by default, at most 366), `metric`, `limit` and `cursor`. It holds the totals of the range, one row per day and metric used (days without use have none and read zero), and for one tenant `today`: sent, the limit, what is left and how many messages wait for it. A key reads its own tenant's, a member names one of their tenants (`?tenant=tnt_…`), an operator reads every tenant's or one's.
- **The daily message limit:** an operator sets it on the tenant (*Tenants* → *Edit* → *Daily message limit*, or `PATCH /v1/tenants/{tenant}` with `{"limits": {"daily_messages": 1000}}` and `If-Match`; `null` or an empty field for no limit). Messages SES accepted today plus those being handed to it count against it. Over it, a message is held, not refused or dropped: it stays queued with the reason on it and in its timeline (*Waiting for the daily limit* on the Messages list), and goes out from 00:00 UTC, or within 15 minutes of the limit being raised. The sidebar box on a tenant's pages shows today's messages against the limit.

## Parent tenants

A top-level tenant can run child tenants, one level deep: one child per customer, each with its own API keys, members, SES connections, sending domains, suppressions, messages, webhooks and limits. This is how a product such as HeySender sends for its customers through one Mailkern account.

- **Managing children:** the parent's *Child tenants* tab, or `/v1/tenants/{parent}/children` (list, create, get, `PATCH` with `If-Match`, delete, restore, and the two-step permanent delete), or the MCP tools `child_tenants_*`. Scopes: `tenants:read`, `tenants:write` (create, rename, set the daily limit, suspend) and `tenants:delete`. Owners of the parent hold all three, members and viewers read.
- **Working inside a child:** a parent's API key calls every `/v1/tenants/{child}/…` operation with the scopes it holds, so one key can create a child, give it an SES connection, a domain and its own API key, and read its usage (`GET /v1/usage?tenant=<child>`) and audit log (`GET /v1/audit-events?tenant=<child>`). The parent's members open a child from the tab with the role they hold in the parent.
- **What a child sees:** only itself. Its keys and members get `404` for the parent and for its siblings, `parent_tenant_id` is `null` in what it is told, it cannot create children (`403 cannot_have_children`), and its records (audit log, who created or deleted what) name a parent's key as "API key of the managing tenant" and a parent's person as "Member of the managing tenant".
- **Limits:** a child's own daily limit covers the child; the parent's limit covers the parent and all its children together (`messages_counted` in the usage report).
- **Suspending or deleting the parent:** while the parent is suspended, no child sends (their mail waits, as `tenant_suspended`, and goes out when the parent is active again); while it is deleted, its children are deleted with it (keys `401`, members locked out, mail held) and come back when it is restored. A parent cannot be erased while it has children, deleted ones included. The children's own status and rows are never changed by what happens to the parent.

## Retention

Mailkern keeps the full text of sent mail (message bodies) for 3 days, and the ledger (messages, their delivery history, webhook deliveries, SES feedback), the audit log and the daily usage counts for 30 days each, unless a tenant's setting says otherwise (audit and usage never less than 30 days). Every hour the worker purges what is older, tenant by tenant.

- **Setting it:** an operator on *Tenants* → *Edit* (*Keep message bodies (days)*, 1 to 365, and *Keep the ledger (days)*, 1 to 3,650), or `PATCH /v1/tenants/{tenant}` with `{"retention": {"message_bodies_days": 7, "ledger_days": 90}}` and `If-Match`; an empty field or `null` is the default. A parent sets its children's on the *Child tenants* tab or with `PATCH /v1/tenants/{parent}/children/{child}` (scope `tenants:write`). A child without a setting of its own keeps its parent's. A tenant's own keys and people cannot change their tenant's retention. Bodies cannot be kept longer than the ledger. Every tenant answer shows `retention` (its own settings) and `retention_effective` (the days that apply); the lists show them as *Kept*.
- **What goes:** after the bodies' days, the MIME of a message is erased; the message, its timeline and its webhook deliveries stay. After the ledger's days, the message goes with its delivery attempts, events, outbox events and webhook deliveries, as do raw SES feedback events. Audit events and daily usage counts go after their own periods, 30 days by default (work item #345, the owner's decision): `audit_days` and `usage_days`, 30 to 3,650 days, set like the others. Only the retention job deletes them; its own record of each purge, counts only, is kept a year. The usage page and `GET /v1/usage` show only the kept days, from `retained_since`.
- **Erasing a tenant** (*Delete permanently*) erases its own audit trail with everything else. The platform's log keeps two records of the tenant for good, and nothing more (work item #709, decided under the owner's delegation): `platform.tenant_created` when it was made and `tenant.erased` when it was erased. Each holds the tenant's id and its name at the time, plus who did it and when (the erasure also holds when the tenant was made, and the counts of what was erased). They hold no other personal data and no content. Operators find them on *Audit log* with the action filter `platform` or `tenant.erased`.
- **Erasing a mailbox or a tenant erases its mail on the mail server too** (work items #1546 and #1569 to #1574). *Delete permanently* of a mailbox, a shared mailbox, a mail domain's deleted mailboxes or a tenant writes, in the same transaction, the erasure of their store ids; within minutes mk-mail erases their messages, held mail, settings, word index, calendars and contacts, and the audit records `mailbox.store_erased` or `tenant.store_erased` with counts only. A litigation hold blocks it. Backups keep the data until they rotate (14 days by default); a restore never brings erased mail back. A daily sweep in mk-mail erases what is left of mailboxes and tenants the control plane no longer knows, after 24 hours.
- **What never goes:** mail that is queued (scheduled, or held by a limit or a suspension), being prepared or being sent; a message whose webhook delivery or outbox event is still pending; feedback not yet processed.
- **Proof:** each purge that removed anything writes `tenant.retention_purged` to the tenant's audit log, with the counts and the days, never content. A run deletes in batches of 500 rows and at most 20 batches per kind and tenant; the next hour goes on.

## Live SES check

`bin/ses-live-check` is the controlled live test against a real Amazon SES account (docs/PLAN.md, decision 3; work item #21). It runs from a person's own machine against a deployed Mailkern, through the public API only, as a customer would call it. It needs PHP 8.4 or later with `openssl` and nothing else: no Composer install, no database and no AWS credential. Mailkern itself talks to SES with the tenant's own connection.

**Before a run:**
- The tenant has an SES connection in state `sandbox` or `ready`, and a verified sending domain.
- Your own address is verified in SES, which the sandbox requires for every recipient except the mailbox simulator.
- An API key of that tenant with the scopes `ses_connections:read`, `messages:write`, `messages:read`, `suppressions:read` and `usage:read`. Add `webhooks:read` and `audit:read` for those two checks; without them they are skipped.
- The key is stored in a file of its own, one line, readable only by you: `~/.config/mailkern/api-key` by default, with `chmod 600` on Linux and macOS, where a file every user can read is refused. Windows has no such mode bits to check, so keep the file inside your own profile there. The key is never a flag, never read from the environment and never printed.

```
php bin/ses-live-check --from=checks@your-domain.example --to=you@example.net --dry-run
php bin/ses-live-check --from=checks@your-domain.example --to=you@example.net --report=ses-live-check.md
```

The flags:
- `--base-url`: default `https://app.mailkern.com`; https only, except for localhost.
- `--key-file`: the file with the key.
- `--report`: a new markdown file for the report.
- `--wait`: how long to wait for the messages, default 600 seconds.
- `--interval`: how often to look, default 5 seconds.
- `--dry-run`: prints every request it would make, with the four message bodies, and makes none.
- `--help`: the flags.

**What a run does**, in order:
1. It reads the key's tenant and scopes.
2. It reads the SES connection's state and says it plainly. Only `sandbox` or `ready` (not paused, sending enabled) goes on; anything else stops with the connection's own reason.
3. It stops if SES's 24-hour quota or the tenant's daily limit leaves fewer than four messages, or if one of the recipients is already suppressed in the tenant. The report then shows how to release that suppression.
4. It sends exactly four messages, one per recipient, each with an `Idempotency-Key`: `success@`, `bounce@` and `complaint@simulator.amazonses.com`, and `--to`. Subject and body say *Mailkern live check* with the run id, and each message is tagged `live_check=<run id>`.
5. It polls each message until it ends, or until `--wait` runs out.
6. It checks:
   - the success message and yours end `delivered`;
   - the bounce ends `hard_bounced`, and the address is suppressed with reason `hard_bounced` and source `feedback`;
   - the complaint ends `complained`, and the address is suppressed with reason `complained` and source `feedback`;
   - each message holds its SES message id, and its timeline shows it;
   - each message has a webhook delivery, when the tenant has an active endpoint for message events (skipped with the reason otherwise);
   - `messages.submitted` is in the audit trail for each submission;
   - `messages_accepted` in the usage counts moved by at least four.

   Mailkern cannot see your inbox, so it prints *check your inbox for run \<id\>*.

**The report** is printed, and written as markdown with `--report`:
- one line per check: pass, fail, or skipped with the reason;
- the message ids, SES message ids, final states and timings;
- for every failure, the exact API answer;
- the suppressions the run caused, with how to release each (the tenant's *Suppressions* tab, the row's ⋮ menu, *Delete*, or the `curl` command shown).

The key never appears. Every address except the three simulator addresses is masked (`y***@example.net`).

**Exit codes:**
- `0`: every check that ran passed.
- `1`: a check failed.
- `2`: a flag or the key file is wrong, and nothing was sent.

**Its limits:**
- It deletes nothing, edits nothing and asks nothing: starting the run is the go.
- It sends only to the three simulator addresses and `--to`, never more than four messages in a run, one recipient per request.
- A retry after a lost answer reuses the same `Idempotency-Key`, so a message cannot go out twice.

## Layout

| Path | What goes there |
|---|---|
| `bin/` | Entry points: `test`, `proof` (the real-browser proofs), `migrate`, `worker`, `scheduler`, `healthcheck`, `mailkern` (operator commands), `mcp` (MCP on stdio), `ses-live-check` (the live SES test, run from a person's machine) |
| `src/` | Application code, namespace `Mailkern\`; see docs/PLAN.md, "File structure" |
| `tests/` | `Unit`, `Integration`, `Isolation`, `Contract`, `Mcp`, `Ui`, `Architecture`, `Support`, `Fakes` |
| `database/migrations/` | Plain SQL migrations for MariaDB, numbered, applied in order and never edited once applied |
| `docker/` | The entrypoint, nginx, PHP-FPM, PHP and supervisord configuration baked into the image |
| `openapi/` | The OpenAPI description: the source of the API docs and the MCP tools |
| `templates/`, `resources/` | Twig templates, Tailwind styles and the one script of the admin UI; built into `public/assets/` by the image |
| `public/` | The web root: `index.php`, the only PHP file nginx hands to PHP-FPM |
| `mailserver/` | The mail server in Go (`docs/MAILSERVER.md`): the `mk-mail` daemon and the `mk-admin` tool, standard library only. Its own README says how to run its tests |
| `var/` | Runtime files, not committed |
| `Dockerfile`, `docker-compose.yml`, `compose.local.yml`, `.env.example` | The image, the Coolify stack, the local stack with Mailpit and the test service, every variable |
