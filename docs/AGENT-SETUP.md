# Set up Mailkern with an agent

> **Unproven until the recorded run.** This prompt is built from [TEST-SERVER.md](TEST-SERVER.md), [OPERATIONS.md](OPERATIONS.md) and the API ([openapi/mailkern.yaml](../openapi/mailkern.yaml)). No agent has run it on a server yet. The recorded run on a fresh server (work item #1434, slice C) will prove it or correct it, and this banner stays until then. Each part that the run did not prove keeps a "not proven" note after that.

This page holds one prompt. Paste it into a coding or operations agent that has a shell on a fresh server, or that can reach one over ssh (Claude Code, Codex and the like). The agent installs Mailkern, creates the first tenant and the mailboxes, connects Amazon SES for outbound mail, sets up the mail apps, can import mail from the old provider, runs the health checks, and reports.

How to use it:

1. Fill in the block "My values" at the top of the prompt. A value you do not know yet can stay empty: the agent asks for it when it needs it.
2. Paste everything between the two lines `--- PROMPT START ---` and `--- PROMPT END ---` into the agent.
3. Stay with it. The agent asks before every DNS change, every port or firewall change and every import, and it stops at anything unexpected.

Every name below is a placeholder: `example.com` is your mail domain, `mail.example.com` the host mail apps connect to, `mx.example.com` the MX host, `app.example.com` the admin UI, and `203.0.113.10` the server's address.

--- PROMPT START ---

# Install and set up Mailkern on my server

You are setting up Mailkern, a self-hosted mail server: SMTP, IMAP, POP3, JMAP, CalDAV and CardDAV in one Go process (`mk-mail`), with a PHP control plane (tenants, mailboxes, API keys, audit log, admin UI, an HTTP API and MCP tools), a webmail, MariaDB and Redis, all run with Docker Compose. The source is https://github.com/sitepointsystems/mailkern-server. Its `docs/TEST-SERVER.md` is the runbook these steps come from; read it when a step here is not enough.

## My values

```
Server address (IPv4):            203.0.113.10
How you reach it:                 ssh root@203.0.113.10   (or: you are on it)
Mail domain:                      example.com
Mail host (apps connect here):    mail.example.com
MX host (may be the mail host):   mx.example.com
Admin UI host:                    app.example.com
Operator e-mail (first admin):    admin@example.com
Operator name:                    Admin
Tenant name:                      Example
Mailboxes to create:              alice@example.com, bob@example.com
POP3 wanted (port 995)?           no
Amazon SES region:                eu-west-1
An outside address for tests:     someone@example.net
Import from the old provider:     none | Microsoft 365 | Gmail | IMAP (host)
A machine that is not the server, for the outside checks: my laptop
```

## The rules you follow, in every step

1. **Never print, log or store a secret outside a file of mode 0600.** A secret is any password, API key, access key, token, private key or the `.env` file. Your transcript is a log. So:
   - generate each secret on the server, straight into a file, under `umask 077`;
   - pass it to a command from that file or on stdin, never as a command-line argument, never with `echo` to the screen;
   - never `cat`, `grep` or `less` a secret file, `.env` included. To check that a file holds something, use `test -s FILE` or `wc -c < FILE`;
   - never run `docker compose config` without `--quiet`, `env`, `printenv`, or a bare `docker inspect`: each one prints secrets. `docker inspect` is used here only with the `-f` format given;
   - when an answer contains a secret (a new API key), write it to a 0600 file and show only the fields without it;
   - ask me to type a secret I hold (the SES key, an old provider's password) into a file on the server myself. Never ask me to paste one into this chat.
2. **Ask before every DNS change, port opening or firewall change.** Show me the exact records or rules first, then wait for my yes. You do not change DNS yourself: you give me the records and I publish them, unless I tell you otherwise.
3. **Ask before anything that sends mail to an outside address, costs money, or reaches the old provider.**
4. **Back up before a migration, and dry-run first.** Before an import, record the old account's state (its folders and their message counts). Run the dry run of step 14 and show me its result. The full import starts only after my yes.
5. **One step at a time, with a check after each.** Each step below ends with its check. Do not start the next step until the check passed. Tell me in one line what passed.
6. **Stop and report on anything unexpected:** a failed check, an error, a question these steps do not answer, a server that differs from what they assume. Say what you saw, what you think it means, and what you propose. Do not improvise around it, and do not retry more than once.
7. **Claim nothing you did not check.** The final report says, for each step, what you checked and what the check showed. "Should work" is not a result.
8. **Change nothing outside this set-up.** Do not touch other services on the server, do not delete anything you did not create, and do not run `docker compose down -v` (it deletes the mail and the database).

Before step 1, give me your plan in a few lines (the steps, and what you need from me in each), and wait for my go.

## Step 1. Look at the server (read only)

```
cat /etc/os-release | head -3
nproc; free -g; df -h /
ip -4 addr show scope global
sudo ss -ltnp | grep -E ':(25|80|110|143|443|465|587|993|995)\s' || echo "all free"
```

It needs Debian 12 or Ubuntu 24.04, at least 2 CPUs, 4 GB of memory (8 GB is better: the virus scanner alone takes up to 3 GB) and 40 GB of disk, a public IPv4 address, and the mail ports free.

Outbound port 25 must be open (some providers block it by default):

```
sudo apt-get update && sudo apt-get -y install netcat-openbsd dnsutils
nc -z -w 5 "$(dig +short MX gmail.com | sort -n | head -1 | awk '{print $2}')" 25 && echo "outbound 25 open" || echo "outbound 25 BLOCKED"
```

**Check:** the OS, memory and disk are enough, the ports are free, outbound 25 is open. If 25 is blocked or a port is taken, stop and tell me: I must ask the provider, or choose another server.

## Step 2. Install the tools and Docker

```
sudo apt-get -y upgrade
sudo apt-get -y install ca-certificates curl git nginx certbot ufw openssl php-cli jq
sudo hostnamectl set-hostname mail.example.com
sudo systemctl disable --now postfix exim4 sendmail 2>/dev/null || true
```

Install Docker Engine with the Compose plugin from Docker's own apt repository, as docs.docker.com describes under "Install using the apt repository".

**Check:** `docker --version && docker compose version` both answer, and `sudo ss -ltnp | grep ':25\s'` shows nothing.

## Step 3. The firewall (ask me first)

These are the ports Mailkern needs. Show me this list and wait for my yes:

| Port | What | Open to the internet |
|---|---|---|
| 22 | ssh | only from my address, in the provider's firewall |
| 25 | mail from other servers | yes |
| 80 | certificates (Let's Encrypt) and the redirect to https | yes |
| 443 | admin UI, webmail, JMAP, CalDAV, CardDAV | yes |
| 465, 587 | mail apps sending | yes |
| 993 | IMAP over TLS | yes |
| 995 | POP3 over TLS | only if I said yes to POP3 |
| 110, 143 | POP3 and IMAP without TLS from the start | **no**: Mailkern keeps IMAP on 143 off on purpose, and POP3 on 110 stays off unless I ask |
| 3306, 6379, 8025, 8080, 8081 | inside the stack only | **no** |

Docker publishes ports around `ufw`, so the provider's firewall is the one that counts; `ufw` is a second layer. After my yes, set both (the provider's firewall in its panel, by me or by you if I gave you access), then:

```
sudo ufw default deny incoming
sudo ufw default allow outgoing
for p in 22 25 80 443 465 587 993; do sudo ufw allow "$p/tcp"; done
# only if POP3 is wanted:  sudo ufw allow 995/tcp
sudo ufw --force enable
sudo ufw status numbered
```

**Check:** `ufw status` lists exactly those ports. The outside check is in step 15.

## Step 4. The code and the settings file

```
sudo mkdir -p /opt/mailkern && sudo chown "$USER" /opt/mailkern
git clone https://github.com/sitepointsystems/mailkern-server.git /opt/mailkern
cd /opt/mailkern && git log --oneline -1
```

The secrets are made here, once, straight into `.env`. You never show them:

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
cat >> .env <<'EOF'
PUBLIC_URL=https://app.example.com
MAILSERVER_MX_HOST=mx.example.com
MAILSERVER_CLIENT_HOST=mail.example.com
MK_MAIL_CONTROL_PLANE_URL=http://web:8081
MAILSERVER_URL=http://mk-mail:8025
MK_MAIL_SMTP_ADDR=:25
MK_MAIL_SUBMISSION_ADDR=:587
MK_MAIL_SUBMISSIONS_ADDR=:465
MK_MAIL_IMAPS_ADDR=:993
MK_MAIL_JMAP_ADDR=:8443
MK_MAIL_JMAP_URL=https://mail.example.com
MK_MAIL_CALDAV_ADDR=:8444
MK_MAIL_CARDDAV_ADDR=:8445
MK_MAIL_PUBLISH_SMTP=25
MK_MAIL_PUBLISH_SUBMISSION=587
MK_MAIL_PUBLISH_SUBMISSIONS=465
MK_MAIL_PUBLISH_IMAPS=993
MK_MAIL_PUBLISH_JMAP=18443
MK_MAIL_PUBLISH_CALDAV=18444
MK_MAIL_PUBLISH_CARDDAV=18445
WEBMAIL_PUBLISH=18080
MK_MAIL_ACME_DIRECTORY_URL=https://acme-v02.api.letsencrypt.org/directory
MK_MAIL_ACME_NAMES=mail.example.com
MK_MAIL_ACME_CONTACT=mailto:postmaster@example.com
EOF
```

If I want POP3, also add `MK_MAIL_POP3S_ADDR=:995` and `MK_MAIL_PUBLISH_POP3S=995`.

`MK_MAIL_ACME_AGREE_TERMS=yes` is my agreement to Let's Encrypt's terms. Ask me, and add the line only after my yes.

**Tell me:** `APP_KEY` encrypts the SES key stored in the database. I must keep a copy of `.env` off the server, in my password manager; you do not copy it anywhere.

**Check:** `stat -c '%a' .env` says `600`, `grep -c '=' .env` counts the lines, and `docker compose config --quiet && echo "compose file reads"` passes.

## Step 5. DNS, first part: the host names (ask me first)

Give me these records to publish, with my values filled in, and wait until I say they are done:

| Type | Name | Value |
|---|---|---|
| A | `mail.example.com` | `203.0.113.10` |
| A | `mx.example.com` | `203.0.113.10` (leave out when the MX host is the mail host) |
| A | `app.example.com` | `203.0.113.10` |
| PTR (reverse DNS) | `203.0.113.10` | `mail.example.com.`: this one is set at the hosting provider, in its panel or by a ticket |

No AAAA record unless the server has IPv6 **and** reverse DNS for it.

**Check**, from the server:

```
dig +short A mail.example.com @1.1.1.1
dig +short A app.example.com @1.1.1.1
dig +short -x 203.0.113.10 @1.1.1.1
```

Each answers with the expected value. DNS takes time: check again every few minutes, and tell me when it is still missing after 30 minutes.

## Step 6. The web server and its certificate

Write `/etc/nginx/conf.d/mailkern-80.conf`. Certbot's challenge files are served from a folder; every other challenge goes to `mk-mail`'s own certificate client. The `proxy_pass` address is filled in at step 7, so start with the redirect only:

```nginx
server {
    listen 80;
    server_name mail.example.com mx.example.com app.example.com;
    location ^~ /.well-known/acme-challenge/ { root /var/www/acme; try_files $uri =404; }
    location / { return 301 https://$host$request_uri; }
}
```

```
sudo mkdir -p /var/www/acme
sudo nginx -t && sudo systemctl reload nginx
sudo certbot certonly --webroot -w /var/www/acme -d mail.example.com -d app.example.com \
  --agree-tos -m postmaster@example.com --non-interactive
echo '#!/bin/sh' | sudo tee /etc/letsencrypt/renewal-hooks/deploy/nginx.sh
echo 'systemctl reload nginx' | sudo tee -a /etc/letsencrypt/renewal-hooks/deploy/nginx.sh
sudo chmod +x /etc/letsencrypt/renewal-hooks/deploy/nginx.sh
```

Certbot's `--agree-tos` is my agreement too: ask before you run it.

**Check:** `sudo ls /etc/letsencrypt/live/mail.example.com/` lists `fullchain.pem` and `privkey.pem`.

## Step 7. The first start, and the routes for 443

```
cd /opt/mailkern
docker compose up -d --build --wait
docker compose ps
```

The first build takes several minutes. Then find the two container addresses nginx needs (they change when a container is recreated: look again after every `up --build`):

```
docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$(docker compose ps -q mk-mail)"
docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$(docker compose ps -q web)"
```

Change the port 80 block so the challenges certbot has no file for go to mk-mail's port 8025 (that path only), and add the 443 blocks. Use the addresses you just found for `MKMAIL_CONTAINER_IP` and `WEB_CONTAINER_IP`:

```nginx
# /etc/nginx/conf.d/mailkern-80.conf
server {
    listen 80;
    server_name mail.example.com mx.example.com app.example.com;
    location ^~ /.well-known/acme-challenge/ { root /var/www/acme; try_files $uri @mkmail_acme; }
    location @mkmail_acme { proxy_pass http://MKMAIL_CONTAINER_IP:8025; }
    location / { return 301 https://$host$request_uri; }
}
```

```nginx
# /etc/nginx/conf.d/mailkern-443.conf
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
    location /jmap/ { proxy_pass http://127.0.0.1:18443; proxy_buffering off; proxy_read_timeout 1h; }
    location /push/apns/ { proxy_pass http://127.0.0.1:18443; }
    location /push/fcm/  { proxy_pass http://127.0.0.1:18443; }
    location = /.well-known/caldav  { proxy_pass http://127.0.0.1:18444; }
    location /dav/                  { proxy_pass http://127.0.0.1:18444; }
    location = /.well-known/carddav { proxy_pass http://127.0.0.1:18445; }
    location /dav/addressbooks/     { proxy_pass http://127.0.0.1:18445; }
    location / { proxy_pass http://127.0.0.1:18080; }
}

server {
    listen 443 ssl;
    http2 on;
    server_name app.example.com;
    ssl_certificate     /etc/letsencrypt/live/mail.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/mail.example.com/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;
    client_max_body_size 30m;
    location / {
        proxy_pass http://WEB_CONTAINER_IP:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto https;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }
}
```

The two `/push/` routes are where the phone apps register for notifications. They answer 404 until push is set up, which is optional and needs a push key from the app's publisher: `docs/OPERATIONS.md`, "Push to the iPhone app". Unless I give you a key, leave `MK_MAIL_PUSH_APNS_KEY_SOURCE`, `MK_MAIL_PUSH_APNS_KEY_FILE`, `MK_MAIL_PUSH_APNS_KEY_ID`, `MK_MAIL_PUSH_APNS_TEAM_ID` and `MK_MAIL_PUSH_APNS_TOPIC` out of `.env`: with only some of them set, `mk-mail` does not start.

Never route `/healthz` or anything else of port 8025 on these names.

```
sudo nginx -t && sudo systemctl reload nginx
docker compose restart mk-mail
docker compose exec -T mk-mail /mk-mail healthcheck; echo "exit $?"
```

`mk-mail` gets its own certificate for port 25 (STARTTLS) through Let's Encrypt; until then its TLS listeners wait. Let's Encrypt allows five failed tries an hour: when a round fails, read `docker compose logs --tail 80 mk-mail`, fix the cause and wait before the next restart.

**Check:** every service in `docker compose ps` is `healthy`; the healthcheck exits 0; `curl -s https://app.example.com/healthz` answers `{"status":"ok"}`; `curl -s -o /dev/null -w '%{http_code}\n' https://mail.example.com/.well-known/jmap` answers `401`; `sudo ss -ltnp` shows 25, 465, 587 and 993 on every address and 18080, 18443, 18444 and 18445 on `127.0.0.1` only.

## Step 8. The first operator, the tenant and an API key

Keep every secret of this set-up in one folder on the server:

```
umask 077
mkdir -p /root/mailkern-secrets && chmod 700 /root/mailkern-secrets
S=/root/mailkern-secrets
cd /opt/mailkern
```

**The operator.** The command writes the first password to a new file inside the container, never to the screen; copy it out, then remove it there:

```
docker compose exec -T web php bin/mailkern user:create-operator admin@example.com "Admin" --secret-file /tmp/operator-password
docker compose cp web:/tmp/operator-password "$S/operator-password" && chmod 600 "$S/operator-password"
docker compose exec -T web rm /tmp/operator-password
test -s "$S/operator-password" && echo "operator password saved"
```

**Tell me:** the operator's first password is in `$S/operator-password` on the server. I copy it into my password manager, sign in at https://app.example.com/ and choose my own password. Then I delete the file, or you do on my word.

**The MCP tools on the server.** `php bin/mcp --as=OPERATOR` serves the control plane's MCP tools on stdin and stdout, acting as that operator. This helper reads a tool's arguments as JSON on stdin and prints the tool's answer:

```
mk() {
  jq -c --arg name "$1" '{jsonrpc:"2.0",id:1,method:"tools/call",params:{name:$name,arguments:.}}' \
  | docker compose -f /opt/mailkern/docker-compose.yml exec -T web php bin/mcp --as=admin@example.com \
  | jq 'if .error then {rpc_error: .error} elif .result.isError then {tool_error: .result.structuredContent} else .result.structuredContent end'
}
```

A tool's arguments are its path parameters and its body fields side by side (`{"tenant": "tnt_…", "address": "…"}`); `php bin/mcp` also answers `tools/list` with every tool and its input schema.

**The tenant**, with tool `tenants_create`:

```
echo '{"name":"Example"}' | mk tenants_create | jq '{id, name, status}'
```

Write down its id (`tnt_…`) as `T`.

**An API key** for everything after this step, with tool `api_keys_create`. Its secret is in the answer only, so the answer goes to a file and only the key's id is shown:

```
jq -n --arg t "$T" '{tenant:$t, name:"agent set-up", scopes:["mail_domains:read","mail_domains:write","mailboxes:read","mailboxes:write","mail_traces:read","ses_connections:read","ses_connections:write","domains:read","domains:write","spam:read","spam:write","mailbox_imports:read","mailbox_imports:write","linked_accounts:read","linked_accounts:write","audit:read"]}' \
  | mk api_keys_create > "$S/api-key.json"
jq '{id: .api_key.id, name: .api_key.name, scopes: .api_key.scopes}' "$S/api-key.json"
jq -r '"Authorization: Bearer " + .secret' "$S/api-key.json" > "$S/api-key.header"
rm "$S/api-key.json"
```

From here on the API is called with the key from that file, never on the command line:

```
MK_API=https://app.example.com
api() {  # api METHOD PATH, with a JSON body on stdin for POST and PATCH
  if [ "$1" = GET ]; then
    curl -sS -H @"$S/api-key.header" "$MK_API$2"
  else
    curl -sS -X "$1" -H @"$S/api-key.header" -H 'Content-Type: application/json' --data-binary @- "$MK_API$2"
  fi
}
```

**Check:** `api GET /v1/tenants/$T/mail-domains | jq '.data | length'` answers `0`.

## Step 9. The mail domain, and DNS second part (ask me first)

```
jq -n '{domain:"example.com"}' | api POST /v1/tenants/$T/mail-domains | jq '{id, domain, dns_status}'
```

Write down its id (`mdm_…`) as `D`. Then list the records to publish:

```
api GET /v1/tenants/$T/mail-domains/$D | jq '{records: [.records[] | {type, name, value, required}], dkim: [.dkim[] | {name, value, required}]}'
```

**The exact values come from this answer**, not from memory. Expect: the MX of `example.com` pointing at the MX host, SPF `v=spf1 include:amazonses.com -all` (outbound mail leaves through SES, so SES is what SPF names), DMARC on `_dmarc.example.com` starting with `p=none`, two optional DKIM keys (`mailkern-…r` and `mailkern-…e`: for sending without SES, so leave them out; the DKIM that counts is SES's, set up with the sending domain), and the optional SRV records for mail apps (`_submissions._tcp`, `_imaps._tcp`, `_pop3s._tcp` when POP3 is on, `_caldavs._tcp`, `_carddavs._tcp`) with their `path=/dav/` TXT records. For mail-app set-up from the address alone, also `autoconfig.example.com` and `autodiscover.example.com` as CNAMEs to `app.example.com`; they need their own names on the certificate (`certbot certonly … -d autoconfig.example.com -d autodiscover.example.com`, and the names added to the app's `server_name`).

Show me the list as a table, and wait until I say it is published. Then:

```
api POST /v1/tenants/$T/mail-domains/$D/check < /dev/null | jq '{dns_status, dkim: [.dkim[] | {name, status}], records: [.records[] | {type, name, status}]}'
```

**Check:** `dns_status` is `complete`. Check again every few minutes while DNS spreads; tell me which record is still missing after 30 minutes. The mail server takes the new domain within 5 minutes.

## Step 10. The mailboxes

For each mailbox I named, make its password on the server into a file, and create the mailbox with it:

```
for a in alice@example.com bob@example.com; do
  openssl rand -base64 24 | tr -d '\n' > "$S/$a.password"
  jq -n --arg a "$a" --rawfile pw "$S/$a.password" '{address:$a, password:$pw}' \
    | api POST /v1/tenants/$T/mailboxes | jq '{id, address, state, protocols}'
done
```

Write down each id (`mbx_…`). The mail server knows a new mailbox within 60 seconds.

**Tell me:** each mailbox's password is in `$S/<address>.password`. I hand it to its person through my password manager. A phone or a mail program can have its own app password instead: tool `mailbox_app_passwords_create` (`POST /v1/tenants/{tenant}/mailboxes/{mailbox}/app-passwords`) shows one once, so its answer goes to a 0600 file as with the API key.

**Check:** `api GET /v1/tenants/$T/mailboxes | jq '[.data[] | {address, state}]'` lists them, all `active`. Then send one mail from the first mailbox to the second over submission and find it over IMAP:

```
for a in alice@example.com bob@example.com; do
  printf 'machine mail.example.com login %s password %s\n' "$a" "$(cat "$S/$a.password")" > "$S/$a.netrc"
done
printf 'From: alice@example.com\r\nTo: bob@example.com\r\nSubject: mk-setup-test-1\r\n\r\nFirst test.\r\n' > /tmp/mk-test-1.eml
curl -sS --ssl-reqd --netrc-file "$S/alice@example.com.netrc" smtp://mail.example.com:587 \
  --mail-from alice@example.com --mail-rcpt bob@example.com --upload-file /tmp/mk-test-1.eml && echo "sent"
sleep 10
curl -sS --netrc-file "$S/bob@example.com.netrc" imaps://mail.example.com/INBOX -X 'SEARCH SUBJECT "mk-setup-test-1"'
```

The search answers `* SEARCH` followed by a number. Mail between mailboxes of this server needs no SES.

## Step 11. Outbound mail: Amazon SES

Mailkern sends mail to other domains **only through the tenant's own Amazon SES account**; it does not deliver to other servers itself. A generic SMTP relay is **not available yet**. Without SES, only mail between this server's mailboxes works: tell me so if I do not want SES now, and skip this step.

What I do, in the AWS console (tell me these steps):

1. Make an IAM user for Mailkern with the policy in the repository's `README.md`, section "SES connections", and an access key for it.
2. Ask AWS for SES production access in the region, if the account is still in the sandbox. This can take a day.
3. Type the key into a file on the server myself, never into this chat:
   ```
   umask 077; nano /root/mailkern-secrets/ses.json
   {"access_key_id": "…", "secret_access_key": "…"}
   ```

Then, with tool `ses_connections_create` and tool `domains_create`:

```
test -s "$S/ses.json" && echo "ses key file present"
jq '{region:"eu-west-1", access_key_id, secret_access_key}' "$S/ses.json" \
  | api POST /v1/tenants/$T/ses-connections | jq '{id, region, state, state_reason, has_secret}'
```

Write down its id (`conn_…`) as `C`. Then the sending domain:

```
jq -n --arg c "$C" '{domain:"example.com", ses_connection_id:$c}' \
  | api POST /v1/tenants/$T/domains | jq '{id, state, records: [.records[] | {type, name, value}]}'
```

Write down its id (`dom_…`) as `SD`. The answer lists three Easy DKIM CNAMEs and the MAIL FROM records. Show them to me, wait until I say they are published, then check with tool `domains_check`:

```
api POST /v1/tenants/$T/domains/$SD/check < /dev/null | jq '{state, state_reason, records: [.records[] | {type, name, status}]}'
```

**Tell me:** I may delete `$S/ses.json` now: Mailkern keeps the key encrypted with `APP_KEY`.

**Check:** the connection's `state` says the key works and whether the account is out of the sandbox; the sending domain is `verified`. Mailkern checks a pending domain again every 10 minutes. Then, **after my yes**, send one mail from the first mailbox to my outside address as in step 10, and ask me to reply to it; find the reply in the first mailbox's INBOX over IMAP.

## Step 12. Mail apps, phones and the webmail

For each mailbox, tool `mailbox_setup_get` says what to type into a mail, calendar or contacts program, and whether an Apple profile can be made:

```
api GET /v1/tenants/$T/mailboxes/MAILBOX_ID/setup | jq .
docker compose exec -T web php bin/client-discovery alice@example.com
```

`bin/client-discovery` checks what a mail program finds from the address alone: the SRV records, autoconfig and Autodiscover.

The webmail is at https://mail.example.com/. The admin UI is at https://app.example.com/.

**Check:** `bin/client-discovery` reports the servers of step 7 on the standard ports (993, 465, and 995 when POP3 is on), and `docker compose exec -T web php bin/webmail-check https://mail.example.com` exits 0. Give me the settings for the mail apps as a short table, without any password.

## Step 13. Sensible defaults (show me, change only on my yes)

Mailkern's defaults are sensible to start with. Read them, show me, and change only what I ask:

- **Spam and viruses**, tool `spam_policy_get` (`GET /v1/tenants/{tenant}/spam-policy`): the score thresholds to tag, quarantine and refuse (5, 10 and 15), the virus scan on, a message with a virus refused, a message that could not be scanned deferred. A weekly digest of held messages is a good addition: `quarantine_digest` `weekly`, with tool `spam_policy_update` (`PATCH /v1/tenants/{tenant}/spam-policy`, the `version` you read as `If-Match`).
- **Retention**, tool `tenants_get` on the server: `retention_effective` says how long message bodies, the ledger, the audit log, the mail trace and the quarantine are kept, and how long mail stays in Trash and Junk (30 days each). Mail outside Trash and Junk is kept for good. A change is tool `tenants_update` with `retention` and the tenant's `version`.
- **Virus scanning** needs the `clamav` service, which takes up to 3 GB of memory. With 8 GB or more, and after my yes, add `MK_MAIL_SCAN_ADDR=tcp://clamav:3310` to `.env`, run `docker compose up -d mk-mail`, and check tool `virus_scanner_get` (`GET /v1/virus-scanner`). From then on mail waits while the scanner is away.
- **Backups**, after my yes, a root cron line on the server, every six hours:
  ```
  45 5,11,17,23 * * * cd /opt/mailkern && docker compose exec -T mk-mail /mk-admin backup >> /var/log/mailkern-mail-backup.log 2>&1
  ```
  It writes one file per tenant into the mail volume's `backups/` folder and keeps the newest two. They are on the same server: tell me that a copy off the server is mine to arrange (`docs/OPERATIONS.md`, "Backups" and "Backup sets"). The database needs its own dump.

**Check:** run the backup once by hand, `docker compose exec -T mk-mail /mk-admin backup`, and show me its one line per tenant.

## Step 14. Import mail from the old provider (only if I asked)

Nothing is ever deleted at the source or in the mailbox, and a second import of the same account into the same mailbox brings only what is new. Still, for each account:

1. **Back up its state first:** record the old account's folder list and the message count of each folder, and show me. For an IMAP account: `curl -sS --netrc-file FILE imaps://HOST/` lists the folders and `curl -sS --netrc-file FILE imaps://HOST/ -X 'STATUS "INBOX" (MESSAGES)'` counts one, with a 0600 netrc file I typed the old password into.
2. **The dry run: the whole account into a scratch mailbox first.** An import always reads every folder, so the dry run is a full import into a temporary mailbox that nobody uses:
   - Create the scratch mailbox as in step 10, with its own generated password: `import-test-1@example.com`.
   - Import the old account into it, as below for its provider, with the scratch mailbox's id. Follow it with tool `mailbox_imports_get` (`GET /v1/tenants/{tenant}/mailboxes/{mailbox}/imports/{import}`) until its state is finished.
   - Count what arrived, folder by folder, over IMAP with the scratch mailbox's netrc file (`curl … imaps://mail.example.com/ -X 'STATUS "INBOX" (MESSAGES)'` for each folder), and compare with the counts of part 1. Show me the two lists side by side, and every folder that differs.
   - Then, **after my yes**, delete the scratch mailbox on the server with tool `mailboxes_delete` and tool `mailboxes_delete_permanently` (`echo '{"tenant":"…","mailbox":"…"}' | mk …`). Called without `confirm_token`, the second shows what it would delete and gives a token, and changes nothing: show me the preview, and call it again with the token only after my yes. Remove its password and netrc files.
3. **The full import, after my yes**, into the real mailbox, with tool `mailbox_imports_create` (`POST /v1/tenants/{tenant}/mailboxes/{mailbox}/imports`). Follow it with tool `mailbox_imports_get` until it has finished, then compare the counts with part 1 and show me. A Microsoft 365 import asks the owner of the old mailbox to sign in again for this second import.

Per provider:

- **Any IMAP provider:** `source` `imap`, with `imap.host`, `imap.username` and `imap.password`, read from a 0600 file I typed:
  ```
  jq -n --rawfile pw "$S/old-imap.password" '{source:"imap", imap:{host:"imap.example.net", username:"alice@example.net", password:($pw|rtrimstr("\n"))}}' \
    | api POST /v1/tenants/$T/mailboxes/MAILBOX_ID/imports | jq '{id, state, state_reason}'
  ```
  The mail server logs in first, over TLS; a refusal comes back at once with the field and the reason.
- **Microsoft 365:** the company registers its own app in Microsoft Entra (a public client with the delegated permission Mail.Read, and Contacts.Read, Calendars.Read and ShortNotes.Read to bring the contacts, the calendars and the notes too) and sets it once with tool `import_settings_update`. The import (`source` `microsoft_365`, with `brings` `["mail","contacts","calendar","notes"]` for all four) answers with a code that the owner of the old mailbox enters at the address in `sign_in`. A **shared mailbox** is named in `source_mailbox`, without `brings`: a person with full access to it enters the code, and the app needs Mail.Read.Shared too. *Described here, not yet proven by a recorded run.*
- **Gmail:** the mailbox keeps the Gmail account as a **linked account**, tool `linked_accounts_create` (`preset` `gmail`, with a Google app password the person makes), or with Google sign-in through the person's **own** Google app (`docs/LINKED-ACCOUNTS-GOOGLE.md`). Mailkern ships no Google app: the person must make it themselves. *Described here, not yet proven by a recorded run.*

**Check:** the scratch mailbox is gone, the real import's state is finished and the counts match part 1, or you tell me which folder differs.

## Step 15. The health checks, from outside

Run these from a machine that is **not** the server (from the server itself, a firewall that blocks the world looks open). It needs PHP and a copy of the repository; `bin/test-server-check` uses PHP's core only. It reads its API key and the test mailbox's password from the environment, never from arguments: on that machine, I put the API key and the password into two 0600 files there myself, and you load them without echoing: `export MK_CHECK_API_KEY="$(cat KEY_FILE)"` (the key alone, without the `Authorization: Bearer` of the header file) and `export MK_CHECK_PASSWORD="$(cat PASSWORD_FILE)"`.

```
export MK_CHECK_USER='alice@example.com'
php bin/test-server-check --domain example.com --mail-host mail.example.com --mx-host mx.example.com \
  --ip 203.0.113.10 --api https://app.example.com --tenant "$T"
```

Each line says `PASS`, `FAIL`, `WARN` or `SKIP`, and it exits 1 when any line failed. It checks the ports, TLS, that the server is no open relay, the DNS against the control plane's list, the ports that must be closed (143 among them), and it sends one message from the test mailbox to itself.

On the server, also:

```
docker compose ps
docker compose exec -T mk-mail /mk-mail healthcheck; echo "exit $?"
curl -s https://app.example.com/healthz
```

**Check:** no `FAIL` line. A `WARN` or `SKIP` goes into the report with its reason.

## Step 16. The final report

End with one report, in this order:

1. What runs where: the hosts, the ports that are open, the services and their health.
2. Each step, one line: done or not, the check you ran, and what it showed.
3. What I still must do: the DNS records not yet visible, SES production access, the copy of `.env` and of the backups off the server, the secret files in `/root/mailkern-secrets` to move into my password manager and delete.
4. What you did not do, and why.
5. Anything unexpected you saw, even if it resolved.

No secret in the report.

--- PROMPT END ---

## Notes for maintainers

- **One source.** This file is the prompt's only text; the website copies it word for word when it is published (work item #1434, decision D8).
- **What is not offered yet, and so not in the prompt:** a generic SMTP relay for outbound mail (only the tenant's SES), IMAP on port 143 (off by decision D8), POP3 on port 110 (off unless asked).
- **Not proven:** the whole prompt, until the recorded run of slice C. After it, the imports from Microsoft 365 and Gmail stay "described, not proven"; the run proves one IMAP import.
- **The dry run of an import (step 14, part 2)** is a full import into a scratch mailbox, compared and then deleted, because the import has no way to take only one folder (the owner's decision of 2026-12-20, question 2351).
- `tests/Architecture/AgentSetupDocTest.php` checks that every tool, API path, setting, command and `mk-admin` command this page names exists, and that it holds no secret.
