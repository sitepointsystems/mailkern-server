# Test server: a runbook for a fresh machine

Work item #998, for the real life testing of item #665. This is the order of work to put Mailkern's mail server on a **temporary, fresh server** of the owner's, on the **standard ports**, with real DNS and real mail. [TEST-SHEET.md](TEST-SHEET.md) says what to test once it runs; `bin/test-server-check` runs the checks a machine can.

It was walked through on paper against [OPERATIONS.md](OPERATIONS.md) ("Run the mail server where the standard ports are taken", step 1 to 7, and "Serve the web client") and `docker-compose.yml`. Nothing here was run on a server. Every name is a placeholder: `example.com` is the test domain, `mail.example.com` the mail host, `203.0.113.10` the server's address. No secret is written here: each one is generated on the server, kept in the `.env` file there (mode 0600) and nowhere else.

**Who does what.** Everything on the server, and every DNS change, is the owner's. Nothing in this repository applies any of it.

## 0. What the test needs, in one list

| Need | Why |
|---|---|
| A fresh server, **2 vCPU, 4 GB RAM, 40 GB disk** or more | MariaDB, Redis, PHP (web, worker, scheduler), the Go mail server and the web client's nginx. The Go build needs about 2 GB while it runs; 4 GB leaves room for it |
| Debian 12 or Ubuntu 24.04 LTS, root or sudo | The runbook uses their packages |
| A public IPv4 address with **reverse DNS you can set** (PTR) | Gmail and Outlook.com judge mail from an address without a matching PTR harshly |
| **Outbound port 25 open** | Mailkern receives on 25, and the checks below use it. Hetzner Cloud, for one, blocks 25 and 465 by default: ask the provider first, or use another provider for this test |
| A test domain whose DNS you control (here `example.com`) | MX, SPF, DKIM, DMARC, SRV records |
| An **Amazon SES account** of the tenant (a connection with a verified sending domain, and out of the sandbox for tests to Gmail and Outlook.com) | **Mail from a mailbox to another domain goes out only through the tenant's SES** (decision D7); Mailkern does not deliver to other servers itself. Without SES, only mail between mailboxes of the server works. Production access for SES takes a request to AWS: ask for it early |
| Gmail and Outlook.com accounts, a phone each of iOS and Android, Thunderbird and Apple Mail | [TEST-SHEET.md](TEST-SHEET.md) |

### Ports that must be free

Check on the fresh server **before** anything is installed:

```
sudo ss -ltnp | grep -E ':(25|80|110|143|443|465|587|993|995|8080|8443|8444|8445|18080|18443|18444|18445)\s' || echo "all free"
```

| Port | Used by | Reachable from the internet |
|---|---|---|
| 25 | mk-mail, SMTP receive (and its STARTTLS) | **yes** |
| 465, 587 | mk-mail, submission (TLS from the start, STARTTLS) | yes |
| 993 | mk-mail, IMAP over TLS | yes |
| 995, 110 | mk-mail, POP3 over TLS, POP3 with STLS | yes (optional; test sheet 8) |
| 80 | the host's nginx: Let's Encrypt (ACME HTTP-01) and a redirect to https | yes |
| 443 | the host's nginx: the proxy for JMAP, CalDAV, CardDAV, an extension's route, the web client, the account page | yes |
| 143 | nothing: IMAP with STARTTLS is off on purpose (decision D8) | **no** |
| 8080 (web), 8081 (internal API), 8025 (mk-mail internal), 3306, 6379 | inside the compose network only | **no** |
| 18080, 18443, 18444, 18445 | loopback only: the web client and mk-mail's HTTP listeners for the host's nginx | **no**, bound to `127.0.0.1` |

Because the host's nginx owns 80 and 443 here, this runbook does **not** use Coolify. It is plain Docker Compose with nginx on the host, the arrangement of the temporary test server of 2026-12-09 (OPERATIONS.md, step 7). The Coolify arrangement is the production one and is not tested here.

## 1. Prepare the machine

```
sudo apt-get update && sudo apt-get -y upgrade
sudo apt-get -y install ca-certificates curl git nginx certbot ufw dnsutils openssl php-cli
sudo hostnamectl set-hostname mail.example.com
```

Docker Engine with the Compose plugin, from Docker's own repository (follow docs.docker.com, "Install using the apt repository"; it is the owner's choice of source). Then:

```
docker --version && docker compose version
sudo systemctl disable --now postfix exim4 sendmail 2>/dev/null || true
```

The last line stops any mail server the image shipped with, so port 25 is free. `php-cli` is only for `bin/test-server-check`, which uses PHP's core and needs no Composer install.

### The firewall

Docker publishes ports around `ufw`'s own rules. The provider's firewall (a cloud firewall in front of the server) is therefore the authority; `ufw` is a second layer for the host's own services. Allow in both:

```
sudo ufw default deny incoming
sudo ufw default allow outgoing
sudo ufw allow 22/tcp
sudo ufw allow 25/tcp
sudo ufw allow 80/tcp
sudo ufw allow 443/tcp
sudo ufw allow 465/tcp
sudo ufw allow 587/tcp
sudo ufw allow 993/tcp
sudo ufw allow 995/tcp
sudo ufw allow 110/tcp
sudo ufw --force enable
```

Restrict 22 to your own address in the provider's firewall. Allow nothing else: not 143, not 3306, not 6379, not 8025 to 8081. Step 8 proves it from outside.

## 2. DNS, before the first start

Set these at the test domain's DNS host. The mail host name must resolve before Let's Encrypt can issue a certificate (step 4).

| Record | Name | Value | Notes |
|---|---|---|---|
| A | `mail.example.com` | `203.0.113.10` | the mail host: the name in the certificate and in client settings |
| A | `mx.example.com` | `203.0.113.10` | the MX host. It may be the same name as the mail host: then use `mail.example.com` below and in `MAILSERVER_MX_HOST` |
| AAAA | both | only if the server has IPv6 **and** reverse DNS for it; otherwise leave it out | A half-set IPv6 address is a common cause of mail refused by Gmail |
| MX | `example.com` | `10 mx.example.com.` | |
| PTR (reverse DNS) | `203.0.113.10` | `mail.example.com.` | **A request to the hosting provider**, in their panel or by ticket. It must match the name the server says in `EHLO` (`MAILSERVER_CLIENT_HOST`) and resolve back to the same address |
| TXT (SPF) | `example.com` | `v=spf1 include:amazonses.com -all` | mail goes out through SES, so SES is the sender SPF must name. Not the server's address |
| TXT (DMARC) | `_dmarc.example.com` | `v=DMARC1; p=none; rua=mailto:dmarc@example.com` | start with `p=none`; the control plane's page advises the same |
| CNAME or TXT (DKIM) | listed by the control plane | see below | After the domain is added (step 6): the RSA and Ed25519 `mailkern-…` keys, and the SES Easy DKIM CNAMEs of the sending domain |
| SRV | `_submissions._tcp.example.com` | `0 1 465 mail.example.com.` | optional: set-up of mail apps |
| SRV | `_imaps._tcp.example.com` | `0 1 993 mail.example.com.` | optional |
| SRV | `_pop3s._tcp.example.com` | `0 1 995 mail.example.com.` | optional, only where POP3 is on |
| SRV | `_caldavs._tcp.example.com` | `0 1 443 mail.example.com.` | optional, CalDAV |
| TXT | `_caldavs._tcp.example.com` | `path=/dav/` | |
| SRV | `_carddavs._tcp.example.com` | `0 1 443 mail.example.com.` | optional, CardDAV |
| TXT | `_carddavs._tcp.example.com` | `path=/dav/` | |
| CNAME or A | `autoconfig.example.com`, `autodiscover.example.com` | the app's host (`PUBLIC_URL`), with its own certificate | optional: Thunderbird and Outlook set-up from the address alone. The control plane answers them at `/mail/config-v1.1.xml` and `/autodiscover/…`. Only if you put the app on a public name; see "The app's own address" below |

**The exact values come from the control plane**, never from this table: after the domain is added (step 6) the mail domain page, or `GET /v1/tenants/{tenant}/mail-domains/{id}`, lists every record under `dkim[]` and `records[]` with its name and value. The table says what to expect; `bin/test-server-check` (step 8) compares DNS against the list.

Before relying on DNS, wait for it to be visible from outside:

```
dig +short A mail.example.com @1.1.1.1
dig +short MX example.com @1.1.1.1
dig +short -x 203.0.113.10 @1.1.1.1
```

### The app's own address

The admin UI and API need a reachable https address too (`PUBLIC_URL`, here `https://app.example.com`), because the set-up pages and the admin UI run there. A second A record `app.example.com` to the same server and a second nginx `server` block (step 5) do. Keep it separate from the mail host: the mail host's `/` is the web client.

## 3. Get the code and set the variables

```
sudo mkdir -p /opt/mailkern && sudo chown "$USER" /opt/mailkern
git clone https://github.com/sitepointsystems/mailkern-server.git /opt/mailkern
cd /opt/mailkern && git checkout develop
```

Make the secrets once and keep them in `.env` next to `docker-compose.yml` (never in the repository, never in a note, never in a ticket):

```
cd /opt/mailkern
umask 077
{
  echo "APP_KEY=$(openssl rand -hex 32)"
  echo "DB_PASSWORD=$(openssl rand -hex 24)"
  echo "DB_ROOT_PASSWORD=$(openssl rand -hex 24)"
  echo "REDIS_PASSWORD=$(openssl rand -hex 24)"
  echo "MAILSERVER_SERVICE_TOKEN=$(openssl rand -hex 32)"
} > .env
```

Then add the settings below. They are the variables of OPERATIONS.md steps 1 to 3 and 7, set for the standard ports. **`APP_KEY` encrypts the SES key stored in the database: back `.env` up off the server (the owner's password store), or the SES connection must be made again after a rebuild.**

```
cat >> .env <<'EOF'
# The app's address, for set-up links and SES feedback
PUBLIC_URL=https://app.example.com

# The mail server's names. The host mail apps connect to is also the name in the certificate.
MAILSERVER_MX_HOST=mx.example.com
MAILSERVER_CLIENT_HOST=mail.example.com

# The control plane and the mail server find each other on the compose network
MK_MAIL_CONTROL_PLANE_URL=http://web:8081
MAILSERVER_URL=http://mk-mail:8025

# Listeners inside the container: SMTP is required by every other one
MK_MAIL_SMTP_ADDR=:25
MK_MAIL_SUBMISSION_ADDR=:587
MK_MAIL_SUBMISSIONS_ADDR=:465
MK_MAIL_IMAPS_ADDR=:993
MK_MAIL_POP3S_ADDR=:995
MK_MAIL_POP3_ADDR=:110
MK_MAIL_JMAP_ADDR=:8443
MK_MAIL_JMAP_URL=https://mail.example.com
MK_MAIL_CALDAV_ADDR=:8444
MK_MAIL_CARDDAV_ADDR=:8445

# The same ports on the host, on every address (the standard ports)
MK_MAIL_PUBLISH_SMTP=25
MK_MAIL_PUBLISH_SUBMISSION=587
MK_MAIL_PUBLISH_SUBMISSIONS=465
MK_MAIL_PUBLISH_IMAPS=993
MK_MAIL_PUBLISH_POP3S=995
MK_MAIL_PUBLISH_POP3=110

# The HTTP listeners and the web client, on 127.0.0.1 only, for the host's nginx
MK_MAIL_PUBLISH_JMAP=18443
MK_MAIL_PUBLISH_CALDAV=18444
MK_MAIL_PUBLISH_CARDDAV=18445
WEBMAIL_PUBLISH=18080
EOF
```

**A test server that holds a copy of production's data** must leave `PUBLIC_URL` empty: with it set, the copied SES connection would subscribe its feedback topic to the test server. Google sign-in for linked Gmail accounts then needs an address of its own, or it is not offered: set `MAILSERVER_OAUTH_BASE_URL=https://app.example.com` (https, no path, no closing slash; anything else stops the start). It is used for that sign-in only, and the redirect address to register at Google is `https://app.example.com/oauth/google/callback`. With `PUBLIC_URL` set, leave it empty.

`MAILSERVER_CLIENT_*_PORT` stay empty: the apps are on the standard ports, which is the default of the SRV records and of the SMTP page. The compose file's `web` service needs `SERVICE_FQDN_WEB_8080` only under Coolify; without it, the web service answers on 8080 inside the compose network, and the host's nginx reaches it by the container's address (step 5; **no compose change**).

### The certificate: ACME inside mk-mail, and certbot for nginx

mk-mail needs a real certificate for `mail.example.com`, or no TLS listener starts (OPERATIONS.md, step 3). **For this test mk-mail gets its own through ACME**, because port 25 offers STARTTLS only with the ACME certificate (mailserver/README.md, "Certificates"). With the certificate as variables or as files, IMAP, submission and POP3 work, but Gmail and Outlook.com deliver to you in clear text and tests 4 and 5 of the sheet cannot pass. The host's nginx has a certificate of its own for 443, from certbot.

**mk-mail's certificate (HTTP-01).** Add to `.env`:

```
MK_MAIL_ACME_DIRECTORY_URL=https://acme-v02.api.letsencrypt.org/directory
MK_MAIL_ACME_NAMES=mail.example.com
MK_MAIL_ACME_AGREE_TERMS=yes
MK_MAIL_ACME_CONTACT=mailto:postmaster@example.com
```

Importing from Microsoft 365 needs no setting here: each company enters its own app on its "Import sources" page (#1095). Optional, a default app for the companies that have set none: `MK_MAIL_M365_CLIENT_ID` (the Entra application id, a GUID) and `MK_MAIL_M365_TENANT`, the app's Directory (tenant) ID or a domain of its tenant. That is required for a single-tenant app, such as the owner's: Microsoft refuses one asked at `organizations`, which is what empty means and which only a multitenant app can use. A single-tenant app imports only the mailboxes of its own tenant (#1086; `docs/MAILSERVER.md`, "The default app's tenant"). With neither, creating an import gives 503 `source_refused`, which says where to enter one.

`MK_MAIL_ACME_AGREE_TERMS=yes` is the operator's agreement to the CA's terms: the owner's to give. The CA asks `http://mail.example.com/.well-known/acme-challenge/<token>` on port 80, which is the host's nginx. OPERATIONS.md calls this route unproven for Coolify; on a **host nginx** it needs no compose change, because the host reaches a container on the compose network by its address: step 5 sends that one path to mk-mail's internal port 8025, and nothing else of 8025. Let's Encrypt allows five failed validations an hour per name: when the first round fails, fix the cause and wait before restarting mk-mail.

**nginx's certificate (certbot, webroot).** Needs the port 80 block of step 5 first. Certbot and mk-mail validate the same name on the same path: the block serves a file from certbot's webroot when there is one and hands everything else to mk-mail.

```
sudo mkdir -p /var/www/acme
sudo certbot certonly --webroot -w /var/www/acme -d mail.example.com -d app.example.com \
  --agree-tos -m postmaster@example.com --non-interactive
echo '#!/bin/sh' | sudo tee /etc/letsencrypt/renewal-hooks/deploy/nginx.sh
echo 'systemctl reload nginx' | sudo tee -a /etc/letsencrypt/renewal-hooks/deploy/nginx.sh
sudo chmod +x /etc/letsencrypt/renewal-hooks/deploy/nginx.sh
```

**The fall-back**, if ACME does not work: the certificate as variables (`MK_MAIL_TLS_CERT_PEM`, `MK_MAIL_TLS_KEY_PEM`) or as files on the volume (`MK_MAIL_TLS_CERT_FILE`, `MK_MAIL_TLS_KEY_FILE`, readable by uid 10001, replaced after each renewal and mk-mail restarted; certbot's `fullchain.pem` and `privkey.pem` will do). ACME and files exclude each other. Say in the test report that tests 4 and 5 ran without TLS on 25.

## 4. First start

```
cd /opt/mailkern
docker compose config --quiet && echo "compose file reads"
docker compose up -d --build --wait
docker compose ps
```

`--wait` returns when every service with a health check is healthy; the first build takes several minutes (PHP image, Go build, web client). The `.env` file is read automatically.

If `mk-mail` is not healthy, read why before anything else:

```
docker compose logs --tail 80 mk-mail
docker compose exec -T mk-mail /mk-mail healthcheck; echo "exit $?"
```

The `/healthz` of mk-mail's internal port names the listeners and the certificate (`certificates`: `none` until ACME has issued one, then `ok`). Until then the TLS listeners wait: that is not a fault of the compose file. Do step 5, then `docker compose restart mk-mail` to start a round at once.

Check the published ports on the host:

```
sudo ss -ltnp | grep -E ':(25|110|465|587|993|995|18080|18443|18444|18445)\s'
```

Ports 25, 110, 465, 587, 993 and 995 on `0.0.0.0` (or `[::]`), the 18xxx ports on `127.0.0.1`.

## 5. The host's nginx

Two files. The first (port 80) is already enough for certbot. Put both under `/etc/nginx/conf.d/`, replace the names, `sudo nginx -t && sudo systemctl reload nginx`. They are OPERATIONS.md step 7 with the web client's route added. An image built with an extension may add the extension's own route; its docs have the block.

`/etc/nginx/conf.d/mail.example.com.conf`:

```nginx
server {
    listen 80;
    server_name mail.example.com mx.example.com app.example.com;
    # Certbot's challenge files first; every other challenge goes to mk-mail's own ACME, which answers on its
    # internal port 8025 (only this path goes there). The address is the container's on the compose network:
    #   docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' $(docker compose ps -q mk-mail)
    location ^~ /.well-known/acme-challenge/ { root /var/www/acme; try_files $uri @mkmail_acme; }
    location @mkmail_acme { proxy_pass http://172.18.0.6:8025; }
    location / { return 301 https://$host$request_uri; }
}

server {
    listen 443 ssl;
    http2 on;
    server_name mail.example.com;

    ssl_certificate     /etc/letsencrypt/live/mail.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/mail.example.com/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;

    client_max_body_size 30m;
    proxy_request_buffering off;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Proto https;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header Connection "";

    location = /.well-known/jmap { proxy_pass http://127.0.0.1:18443; }
    location /jmap/ {
        proxy_pass http://127.0.0.1:18443;
        proxy_buffering off;
        proxy_read_timeout 1h;
    }
    location = /.well-known/caldav   { proxy_pass http://127.0.0.1:18444; }
    location /dav/                   { proxy_pass http://127.0.0.1:18444; }
    location = /.well-known/carddav  { proxy_pass http://127.0.0.1:18445; }
    location /dav/addressbooks/      { proxy_pass http://127.0.0.1:18445; }

    # Everything else of the mail host is the web client
    location / { proxy_pass http://127.0.0.1:18080; }
}
```

Do **not** route `/healthz` or anything of port 8025 on this name.

The app's host needs the control plane's web service. The compose file publishes none of its ports, and it is not to be changed for this test. Take its address on the compose network instead:

```
docker compose exec -T web sh -c 'hostname -i'
```

and route `app.example.com` to it on 8080 in `/etc/nginx/conf.d/app.example.com.conf`:

```nginx
server {
    listen 443 ssl;
    http2 on;
    server_name app.example.com;
    ssl_certificate     /etc/letsencrypt/live/mail.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/mail.example.com/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;
    client_max_body_size 30m;
    location / {
        proxy_pass http://172.18.0.5:8080;   # the web container's address from the line above
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto https;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }
}
```

That address changes when the container is recreated (a restart keeps it; `up --build` after a change may not): look again and reload nginx. **A stable route needs a loopback publish for `web`, and the compose file has none: ask for it as a separate item** (see "Open points"). For this test, the address is enough. The certificate of `mail.example.com` also names `app.example.com` when certbot was run with both names (step 3).

## 6. The first operator, tenant, domain and mailbox

```
docker compose exec web php bin/mailkern user:create-operator you@example.com "Your name"
```

It prints an initial password **once**: copy it into the password store, not a note. With `--secret-file PATH` (a path that does not exist yet) it writes the password to that new file with mode 0600 instead of printing it, for a run whose transcript is kept; `mail:demo-setup` takes the same option and writes one `ADDRESS PASSWORD` line per new mailbox. Open `https://app.example.com/`, sign in, and choose your own password when asked. Then, in the admin UI (or the API, with a key made there; each step's API call is in `openapi/mailkern.yaml`):

1. **Tenant.** *Tenants* → *Create tenant*, name `Test`. Note its id (`tnt_…`).
2. **Mail domain.** The tenant's *Mail domains* → add `example.com`. The page lists the records to publish: MX, SPF and DMARC, and the optional ones: Mailkern's own DKIM keys (`mailkern-<yyyymm>r` RSA and `…e` Ed25519, for sending without SES) and the SRV and TXT records. Publish MX, SPF and DMARC at least at the DNS host (step 2), then press *Check now* until `dns_status` is `complete`. The mail server takes the new domain within 5 minutes.
3. **SES connection and sending domain** (for mail to other servers). *SES connections* → *Create*, with the AWS region and a key pair of an IAM user made for this (README, "SES connections": which permissions). Then *Sending domains* → add `example.com` through that connection; publish the three SES Easy DKIM CNAMEs it lists, and wait until it is verified. The SPF record from step 2 stays as it is (`include:amazonses.com`).
4. **Mailboxes.** *Mailboxes* → create `alice@example.com` and `bob@example.com`. A mailbox's password is shown once; alternatively, create the mailbox with an initial password you chose. Also create an **app password** for the phone tests under the mailbox's page. The mail server knows a new mailbox within 60 seconds.
5. **An API key** (`mail_domains:read`, `mailboxes:read`, `mail_traces:read` and what else the test needs), for `bin/test-server-check` to read the control plane's list. Store it in the password store; the script reads it from the environment, never from an argument.

Then run the first check, from your own computer or from the server:

```
export MK_CHECK_API_KEY='mk_…'           # the key from step 5, typed here, never saved in a file in the repository
export MK_CHECK_USER='alice@example.com'
export MK_CHECK_PASSWORD='…'             # alice's password
php bin/test-server-check --domain example.com --mail-host mail.example.com \
  --ip 203.0.113.10 --api https://app.example.com --tenant tnt_… 
```

Each line says `PASS`, `FAIL`, `WARN` or `SKIP`; the exit code is 1 when any line failed. `php bin/test-server-check --help` lists every option. Run it **from a machine that is not the server**: from the server itself, a firewall that blocks the world looks open.

## 7. After every deploy

OPERATIONS.md, "After every deploy", applies as it stands (the 502 trap). `bin/test-server-check` covers its steps 2 and 3 and the web client; run it again after each deploy, and:

```
docker compose ps
docker compose exec -T mk-mail /mk-mail healthcheck; echo "exit $?"
php bin/webmail-check https://mail.example.com
php bin/client-discovery alice@example.com
```

`php bin/webmail-check` and `php bin/client-discovery` need the repository's `vendor/` (`composer install`, or run them in the `web` container: `docker compose exec web php bin/client-discovery alice@example.com`).

## 8. Exposure check, from outside

From a computer on another network (a phone hotspot will do), nothing but the listed ports answers. `bin/test-server-check` does this in its "closed ports" lines; by hand:

```
for p in 25 80 110 143 443 465 587 993 995 3306 6379 8025 8080 8081 8443 8444 8445 18080 18443 18444 18445; do
  nc -z -w 3 mail.example.com $p && echo "$p open" || echo "$p closed"
done
```

Open: 25, 80, 110, 443, 465, 587, 993, 995. Everything else closed, **143 included**.

## 9. Backups on this server

The test holds real mail, so take the backup of OPERATIONS.md ("Backups") once before the restore test (test sheet 15), by hand:

```
docker compose exec -T mk-mail /mk-admin backup
docker compose exec -T mk-mail /mk-admin verify-backup -store /var/lib/mailkern-mail -tmp /var/lib/mailkern-mail/backups /var/lib/mailkern-mail/backups/<file>
```

The image has no shell, so `exec` runs `/mk-admin` directly. The database needs its own dump (`docker compose exec -T mariadb sh -c 'mariadb-dump -u root -p"$MARIADB_ROOT_PASSWORD" --single-transaction mailkern' > mailkern.sql`, run on the server, the file kept off the repository). A restore of mail needs the database restored to the same point or later.

## 10. Taking the test server down

After the test: stop and remove the stack with `docker compose down` (**keep the volumes** until the owner decides: `down -v` deletes the mail and the database), remove the DNS records of the test domain (above all the MX, so mail does not go to a dead address), and cancel the server. The certificate and the SES identity of the test domain are removed in their own consoles.

## Open points: what this recipe needs and does not get

Each is for a separate item. None changes the Dockerfile, the compose file or `.github` here.

1. **A loopback publish for the `web` service.** The compose file publishes no port of `web` (it relies on Coolify's network). On a host with nginx, the admin UI's route needs the container's address, which changes when the container is recreated; so does mk-mail's, for the ACME route. A `127.0.0.1:${WEB_PUBLISH:-}:8080` line, like `WEBMAIL_PUBLISH`, would make the first stable; a fixed address on the compose network or a name the host can resolve, the second.
2. **STARTTLS on port 25 needs ACME, and ACME needs the route of step 5.** This route (the host's nginx to the container's port 8025, one path) is unproven: OPERATIONS.md says so for Coolify, and nothing here has run. If it fails, the fall-back is certificate files, and then there is **no STARTTLS on port 25** (OPERATIONS.md, "Before any step"): mail from Gmail and Outlook.com arrives unencrypted and tests 4 and 5 of the sheet cannot pass. Tell the owner before the test starts if that is the case. STARTTLS on 25 from the files is a change in the server, a separate item.
3. **Web push, and the IMAP importer** (`MK_MAIL_PUSH_VAPID_*` are not in the compose file; the import of a mailbox from a real IMAP account has no source yet: see test sheet 14).
4. **`bin/test-server-check`'s loopback test sends one message** from the test mailbox to itself. That counts against the tenant's daily limit and appears in the trace; it is the only mail it sends.
