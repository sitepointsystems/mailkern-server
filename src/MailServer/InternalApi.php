<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Ai\AiJmap;
use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Auth\ApiKeyAuthenticator;
use Mailkern\Db\Connection;
use Mailkern\Http\Problem;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Http\Router;
use Mailkern\Kernel\ConfigException;
use Mailkern\Kernel\Failure;
use Mailkern\MailServer\DomainIcons\DomainIconService;
use Mailkern\MailServer\Import\MailboxImportService;
use Mailkern\MailServer\Linked\LinkedAccountJmap;
use Mailkern\MailServer\Linked\LinkedAccountPull;
use Mailkern\Messages\Message;
use Mailkern\Messages\MessageRules;
use Mailkern\Messages\MessageService;
use Mailkern\Smtp\SmtpService;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;

/**
 * The control-plane API the mail server calls, /internal/v1 (docs/MAILSERVER.md, section 1; openapi/internal.yaml).
 *
 * - It answers only requests that came in on its own port (MAILSERVER_INTERNAL_PORT, 8081), which only the container
 *   network reaches; HttpKernel gives every /internal/ path on another port the same 404 as an unknown path.
 * - Every call carries the service token (MAILSERVER_SERVICE_TOKEN), compared in constant time. Without a token the
 *   internal API does not exist.
 * - Bodies are JSON of at most 16 KiB, checked against the schema before anything else happens; the one exception is
 *   the outbound call (M2.3), whose body is the message itself, at most 10 MiB, and an AI assist call (#1467), at most
 *   512 KiB because its text may be a whole thread, and a mailbox's settings (#2236), at most 512 KiB. A refusal never repeats a password;
 *   nothing here logs an address, a password or a message.
 */
final class InternalApi
{
    public const int DEFAULT_PORT = 8081;
    public const int MIN_TOKEN = 32;
    public const int MAX_BODY = 16384;
    /**
     * An AI assist call (#1467): its text is up to 60,000 characters (a thread to summarise), up to four bytes each in
     * UTF-8 and six where JSON escapes it, with the instruction and the envelope beside it.
     */
    public const int MAX_AI_BODY = 524288;
    /** A mailbox's settings (#2236): at most 64 KiB as stored, and up to six times that where JSON escapes it. */
    public const int MAX_SETTINGS_BODY = 524288;
    /** How deep a settings body may nest: past what a document needs, so its rules say what is wrong with one. */
    private const int SETTINGS_DEPTH = 64;

    private Router $router;

    public function __construct(
        private readonly OpenApi $spec,
        private readonly MailDirectory $directory,
        private readonly DkimKeys $dkim,
        private readonly MessageService $messages,
        private readonly MailboxReports $reports,
        private readonly SendLimits $limits,
        private readonly MailTrace $trace,
        private readonly ApiKeyAuthenticator $keys,
        private readonly SmtpService $smtp,
        private readonly Connection $db,
        private readonly InboundReportService $inboundReports,
        private readonly MailboxWebSessions $webSessions,
        private readonly MailboxImportService $imports,
        /** The linked accounts over a mailbox's JMAP session (#1060); null without a mail server to test them with. */
        private readonly ?LinkedAccountJmap $linkedAccounts,
        #[\SensitiveParameter] private readonly string $token,
        private readonly int $port = self::DEFAULT_PORT,
        /** The linked accounts' pull (#1032): what mk-mail pulls, the password for its sign-in, its pauses. */
        private readonly ?LinkedAccountPull $linkedPull = null,
        /** The domain icons from logo.dev (#1425): a tenant's key for mk-mail's lookups. */
        private readonly ?DomainIconService $domainIcons = null,
        /** AI assist over a mailbox's JMAP session (#1467); null where it is not wired. */
        private readonly ?AiJmap $ai = null,
        /** The change feed (#1548): what changed, for mk-mail to drop its cached answers. */
        private readonly ?MailChanges $changes = null,
        /** The copy rules between a mailbox's calendars over its JMAP session (#1144 S2); null where it is not wired. */
        private readonly ?CalendarCopyRuleJmap $copyRules = null,
        /** A mailbox's settings document over its JMAP session (#2236); null where it is not wired. */
        private readonly ?MailboxSettingsJmap $settings = null,
    ) {
        if (strlen($token) < self::MIN_TOKEN || preg_match('/^[\x21-\x7e]+$/', $token) !== 1) {
            throw new ConfigException('MAILSERVER_SERVICE_TOKEN must be at least ' . self::MIN_TOKEN . ' printable characters without spaces (generate with: openssl rand -hex 32).');
        }
        if ($port < 1 || $port > 65535) {
            throw new ConfigException('MAILSERVER_INTERNAL_PORT must be a port number.');
        }
        $this->router = new Router();
        $handlers = [
            'internalAuth' => fn (Request $r, array $p): Response => $this->auth($r),
            'internalRecipient' => fn (Request $r, array $p): Response => $this->recipient((string) $p['address']),
            'internalDomain' => fn (Request $r, array $p): Response => $this->domain((string) $p['domain']),
            'internalDirectory' => fn (Request $r, array $p): Response => $this->tenantDirectory((string) $p['tenant'], $r),
            'internalPrincipals' => fn (Request $r, array $p): Response => $this->principals((string) $p['store_tenant']),
            'internalRetention' => fn (Request $r, array $p): Response => $this->retention((string) $p['store_tenant']),
            // whether a store id is still known, before mk-mail erases anything under it (#1570)
            'internalStoreTenantKnown' => fn (Request $r, array $p): Response => $this->storeIdState((string) $p['store_tenant'], null),
            'internalStoreMailboxKnown' => fn (Request $r, array $p): Response => $this->storeIdState((string) $p['store_tenant'], (string) $p['store_mailbox']),
            // which open sessions a credentials change ends (#1548 S5)
            'internalMailboxCredentials' => fn (Request $r, array $p): Response => $this->credentials((string) $p['store_tenant'], (string) $p['store_mailbox']),
            'internalDkimKeys' =>fn (Request $r, array $p): Response => $this->dkimKeys((string) $p['domain']),
            'internalOutbound' => fn (Request $r, array $p): Response => $this->outbound($r),
            'internalReports' => fn (Request $r, array $p): Response => $this->reports($r),
            'internalReportDone' => fn (Request $r, array $p): Response => $this->reportDone((string) $p['id']),
            'internalTraceEvents' => fn (Request $r, array $p): Response => $this->traceEvents($r),
            'internalInboundReports' => fn (Request $r, array $p): Response => $this->inboundReport($r),
            'internalWebSignIn' => fn (Request $r, array $p): Response => $this->web($r, 'internalWebSignIn', function (\stdClass $b): Response {
                $in = $this->webSessions->signIn((string) $b->username, (string) $b->password, isset($b->platform) ? (string) $b->platform : null, isset($b->device_name) ? (string) $b->device_name : null);
                return Response::json(201, ['token' => $in['token'], 'session' => $in['session'], 'mailbox' => $in['mailbox']->toInternal()]);
            }),
            'internalWebSessionCheck' => fn (Request $r, array $p): Response => $this->web($r, 'internalWebSessionCheck', function (\stdClass $b): Response {
                // an mk-mail from before #1774 still sends a platform: accepted and ignored
                $s = $this->webSessions->check((string) $b->token);
                return Response::json(200, ['session' => $s['session'], 'mailbox' => $s['mailbox']->toInternal()]);
            }),
            // the webmail's "Signed-in devices" (#1648)
            'internalWebSessions' => fn (Request $r, array $p): Response => $this->web($r, 'internalWebSessions', fn (\stdClass $b): Response => Response::json(200, [
                'sessions' => $this->webSessions->sessions((string) $b->token),
            ])),
            'internalWebSessionEnd' => fn (Request $r, array $p): Response => $this->web($r, 'internalWebSessionEnd', function (\stdClass $b): Response {
                $this->webSessions->endSession((string) $b->token, (string) $b->id);
                return Response::empty();
            }),
            'internalWebSignOut' => fn (Request $r, array $p): Response => $this->web($r, 'internalWebSignOut', function (\stdClass $b): Response {
                $this->webSessions->signOut((string) $b->token);
                return Response::empty();
            }),
            'internalWebPassword' => fn (Request $r, array $p): Response => $this->web($r, 'internalWebPassword', fn (\stdClass $b): Response => Response::json(200, [
                'web_sessions_ended' => $this->webSessions->changePassword((string) $b->token, (string) $b->current_password, (string) $b->new_password),
            ])),
            'internalWebAppPasswords' => fn (Request $r, array $p): Response => $this->web($r, 'internalWebAppPasswords', fn (\stdClass $b): Response => Response::json(200, [
                'app_passwords' => array_map(self::webAppPassword(...), $this->webSessions->appPasswords((string) $b->token)),
            ])),
            'internalWebAppPasswordCreate' => fn (Request $r, array $p): Response => $this->web($r, 'internalWebAppPasswordCreate', function (\stdClass $b): Response {
                $made = $this->webSessions->createAppPassword((string) $b->token, (string) $b->current_password, ['name' => (string) $b->name]);
                return Response::json(201, ['app_password' => self::webAppPassword($made['app_password']), 'password' => $made['password']]);
            }),
            'internalImportProgress' => fn (Request $r, array $p): Response => $this->web($r, 'internalImportProgress', fn (\stdClass $b): Response => Response::json(200, $this->imports->reportProgress((string) $p['id'], [
                'state' => (string) $b->state,
                'reason' => isset($b->reason) ? (string) $b->reason : null,
                'folders_total' => (int) $b->folders_total,
                'folders_done' => (int) $b->folders_done,
                'messages' => (int) $b->messages,
                'bytes' => (int) $b->bytes,
                'errors' => (int) $b->errors,
                'last_error' => isset($b->last_error) ? (string) $b->last_error : null,
            ] + (isset($b->archive_messages) ? ['archive_messages' => (int) $b->archive_messages] : [])
              + (isset($b->contacts) && $b->contacts instanceof \stdClass ? ['contacts' => ['imported' => (int) $b->contacts->imported, 'left_out' => (int) $b->contacts->left_out]] : [])
              + (isset($b->calendar) && $b->calendar instanceof \stdClass ? ['calendar' => array_map(static fn (mixed $v): mixed => $v instanceof \stdClass ? (array) $v : $v, (array) $b->calendar)] : [])
              + (isset($b->notes) && $b->notes instanceof \stdClass ? ['notes' => array_map(static fn (mixed $v): mixed => $v instanceof \stdClass ? (array) $v : $v, (array) $b->notes)] : [])))),
            'internalImportQueue' => fn (Request $r, array $p): Response => Response::json(200, ['imports' => $this->imports->runnable()]),
            'internalImportToken' => fn (Request $r, array $p): Response => $this->importToken((string) $p['id']),
            'internalWebAppPasswordRevoke' => fn (Request $r, array $p): Response => $this->web($r, 'internalWebAppPasswordRevoke', function (\stdClass $b): Response {
                $this->webSessions->revokeAppPassword((string) $b->token, (string) $b->id);
                return Response::empty();
            }),
            'internalLinkedAccountsCapability' => fn (Request $r, array $p): Response => $this->linkedAccounts === null
                ? Problem::response(404, 'unavailable', 'Not available', 'This installation has no mail server to test linked accounts with.')
                : Response::json(200, $this->linkedAccounts->offer()),
            'internalLinkedAccountsCall' => fn (Request $r, array $p): Response => $this->web($r, 'internalLinkedAccountsCall', fn (\stdClass $b): Response => $this->linkedAccountsCall($b)),
            'internalAiCapability' => fn (Request $r, array $p): Response => $this->web($r, 'internalAiCapability', fn (\stdClass $b): Response => Response::json(200, [
                'capability' => $this->ai?->capability($this->jmapMailbox($b->mailbox, 'may_not_use_ai', 'This mailbox may not use AI assist.')),
            ])->withHeader('Cache-Control', 'no-store')),
            'internalAiCall' => fn (Request $r, array $p): Response => $this->web($r, 'internalAiCall', fn (\stdClass $b): Response => $this->aiCall($b), self::MAX_AI_BODY),
            'internalCalendarCopyRulesCall' => fn (Request $r, array $p): Response => $this->web($r, 'internalCalendarCopyRulesCall', fn (\stdClass $b): Response => $this->copyRulesCall($b)),
            'internalMailboxSettingsCall' => fn (Request $r, array $p): Response => $this->web($r, 'internalMailboxSettingsCall', fn (\stdClass $b): Response => $this->settingsCall($b), self::MAX_SETTINGS_BODY, self::SETTINGS_DEPTH),
            'internalLinkedAccountsPull' => fn (Request $r, array $p): Response => Response::json(200, ['linked_accounts' => $this->linkedPull?->listed() ?? []]),
            'internalLinkedAccountSecret' => fn (Request $r, array $p): Response => $this->linkedSecret((string) $p['id']),
            'internalDomainIconKey' => fn (Request $r, array $p): Response => $this->domainIconKey((string) $p['tenant']),
            'internalDomainIconTenants' => fn (Request $r, array $p): Response => Response::json(200, ['tenants' => $this->domainIcons?->tenantsForMailServer() ?? []])->withHeader('Cache-Control', 'no-store'),
            'internalDomainIconStatus' => fn (Request $r, array $p): Response => $this->web($r, 'internalDomainIconStatus', fn (\stdClass $b): Response => $this->domainIconStatus((string) $p['tenant'], $b)),
            'internalDomainIconOperatorKey' => fn (Request $r, array $p): Response => $this->domainIconKey(null),
            'internalDomainIconOperatorStatus' => fn (Request $r, array $p): Response => $this->web($r, 'internalDomainIconOperatorStatus', fn (\stdClass $b): Response => $this->domainIconStatus(null, $b)),
            'internalChanges' => fn (Request $r, array $p): Response => $this->changes($r),
            'internalLinkedAccountPause' => fn (Request $r, array $p): Response => $this->web($r, 'internalLinkedAccountPause', fn (\stdClass $b): Response => $this->linkedPull === null
                ? Problem::response(404, 'not_found', 'Not found', 'There is no such linked account.')
                : Response::json(200, $this->linkedPull->pause((string) $p['id'], (string) $b->reason))),
        ];
        foreach ($spec->operations() as $op) {
            $handler = $handlers[$op->id] ?? throw new \LogicException("openapi/internal.yaml names $op->id, which has no handler.");
            $this->router->add($op->method, $op->path, fn (Request $r, array $p): Response => $this->guarded($r, $p, $handler));
        }
    }

    public function port(): int
    {
        return $this->port;
    }

    /** Whether the request came in on the internal port. */
    public function serves(Request $request): bool
    {
        return $request->port === $this->port;
    }

    public function router(): Router
    {
        return $this->router;
    }

    public function handle(Request $request): Response
    {
        return $this->router->dispatch($request);
    }

    /**
     * @param array<string, string> $params
     * @param \Closure(Request, array<string, string>): Response $handler
     */
    private function guarded(Request $r, array $params, \Closure $handler): Response
    {
        $given = preg_match('/^Bearer ([\x21-\x7e]+)$/', (string) $r->header('authorization'), $m) === 1 ? $m[1] : '';
        if (!hash_equals($this->token, $given)) {
            return Problem::response(401, 'unauthenticated', 'Authentication required', 'Send the service token as "Authorization: Bearer <token>".')
                ->withHeader('WWW-Authenticate', 'Bearer');
        }
        try {
            return $handler($r, $params);
        } catch (Failure $f) {
            return Response::json($f->status, $f->problem(), 'application/problem+json');
        }
    }

    private function auth(Request $r): Response
    {
        if (strlen($r->body) > self::MAX_BODY) {
            return Problem::response(413, 'too_large', 'Too large', 'The body is larger than 16 KiB.');
        }
        if (!$r->isJson()) {
            return Problem::response(415, 'unsupported_media_type', 'Unsupported media type', 'Send the body as application/json.');
        }
        $body = json_decode($r->body, false, 8);
        if (json_last_error() !== JSON_ERROR_NONE) {
            return Problem::response(400, 'invalid_json', 'Invalid JSON', 'The request body is not valid JSON.');
        }
        $schema = $this->spec->operation('internalAuth')->requestSchema ?? throw new \LogicException('internalAuth has no request schema.');
        $errors = (new SchemaValidator())->errors($body, $schema);
        if ($errors !== []) {
            // the pointers and codes only: a message could quote what was sent, and that may be a password
            throw Failure::validation(array_map(static fn (array $e): array => ['pointer' => $e['pointer'], 'code' => $e['code'], 'message' => 'Not valid here.'], $errors));
        }
        \assert($body instanceof \stdClass);
        $appOnly = ($body->app_password_only ?? false) === true; // the mailbox over MCP (#2268)
        if (!$appOnly && $body->protocol === 'smtp' && ($key = $this->keyLogin((string) $body->password, isset($body->remote_ip) ? (string) $body->remote_ip : null)) !== null) {
            return $key;
        }
        $mailbox = $this->directory->authenticate((string) $body->username, (string) $body->password, (string) $body->protocol, ownPassword: !$appOnly);
        return Response::json(200, $mailbox->toInternal());
    }

    /**
     * A browser-session call (#687), or the import engine's progress report (#896): a JSON body of at most 16 KiB checked against the operation's schema, then $do.
     * A refusal names only the pointers and codes, never what was sent: the body holds a token or a password.
     *
     * @param \Closure(\stdClass): Response $do
     */
    private function web(Request $r, string $operation, \Closure $do, int $max = self::MAX_BODY, int $depth = 8): Response
    {
        if (strlen($r->body) > $max) {
            return Problem::response(413, 'too_large', 'Too large', 'The body is larger than ' . intdiv($max, 1024) . ' KiB.');
        }
        if (!$r->isJson()) {
            return Problem::response(415, 'unsupported_media_type', 'Unsupported media type', 'Send the body as application/json.');
        }
        $body = json_decode($r->body, false, $depth);
        if (json_last_error() !== JSON_ERROR_NONE) {
            return Problem::response(400, 'invalid_json', 'Invalid JSON', 'The request body is not valid JSON.');
        }
        $schema = $this->spec->operation($operation)->requestSchema ?? throw new \LogicException("$operation has no request schema.");
        $errors = (new SchemaValidator())->errors($body, $schema);
        if ($errors !== []) {
            throw Failure::validation(array_map(static fn (array $e): array => ['pointer' => $e['pointer'], 'code' => $e['code'], 'message' => 'Not valid here.'], $errors));
        }
        \assert($body instanceof \stdClass);
        return $do($body);
    }

    /**
     * A linked accounts method of a mailbox's own JMAP session (#1060). mk-mail checked the login and names the mailbox
     * by its address and store ids; they must name the same live mailbox, of kind user (a shared one never signs in),
     * active, in an active tenant, with JMAP on. The mailbox is then the actor, and it reaches its own linked accounts
     * only.
     */
    private function linkedAccountsCall(\stdClass $b): Response
    {
        if ($this->linkedAccounts === null) {
            return Problem::response(404, 'unavailable', 'Not available', 'This installation has no mail server to test linked accounts with.');
        }
        $owner = $this->jmapMailbox($b->mailbox, 'may_not_link', 'This mailbox may not link accounts.');
        $args = json_decode((string) json_encode($b->arguments), true);
        return Response::json(200, $this->linkedAccounts->call($owner, (string) $b->method, is_array($args) ? $args : []));
    }

    /**
     * An AI assist method of a mailbox's own JMAP session (#1467): the mailbox is checked as for linked accounts, then
     * it is the actor, and AiJmap runs the method with its own tenant's key only. The answer is the method's response or
     * its method error; the text sent is in no answer but the method's own, no log line and no audit entry, and a refusal
     * of the body names only pointers and codes.
     */
    private function aiCall(\stdClass $b): Response
    {
        if ($this->ai === null) {
            return Problem::response(404, 'unavailable', 'Not available', 'This installation has no AI assist.');
        }
        $owner = $this->jmapMailbox($b->mailbox, 'may_not_use_ai', 'This mailbox may not use AI assist.');
        $args = json_decode((string) json_encode($b->arguments), true);
        return Response::json(200, $this->ai->call($owner, (string) $b->method, is_array($args) ? $args : []));
    }

    /**
     * A copy rules method of a mailbox's own JMAP session (#1144 S2): the mailbox is checked as for linked accounts, then
     * it is the actor and reaches its own rules only.
     */
    private function copyRulesCall(\stdClass $b): Response
    {
        if ($this->copyRules === null) {
            return Problem::response(404, 'unavailable', 'Not available', 'This installation has no calendar copy rules.');
        }
        $owner = $this->jmapMailbox($b->mailbox, 'may_not_use_calendars', 'This mailbox may not keep calendar copy rules.');
        $args = json_decode((string) json_encode($b->arguments), true);
        return Response::json(200, $this->copyRules->call($owner, (string) $b->method, is_array($args) ? $args : []));
    }

    /**
     * A settings method of a mailbox's own JMAP session (#2236): the mailbox is checked as for linked accounts, then it
     * is the actor and reaches its own document only.
     */
    private function settingsCall(\stdClass $b): Response
    {
        if ($this->settings === null) {
            return Problem::response(404, 'unavailable', 'Not available', 'This installation keeps no mailbox settings.');
        }
        $owner = $this->jmapMailbox($b->mailbox, 'may_not_keep_settings', 'This mailbox may not keep settings.');
        \assert($b->arguments instanceof \stdClass);
        return Response::json(200, $this->settings->call($owner, (string) $b->method, $b->arguments));
    }

    /**
     * The mailbox that signed in to JMAP, as mk-mail names it by its address and store ids (#1060, #1467): they must name
     * the same live mailbox, of kind user (a shared one never signs in), active, in an active tenant, with JMAP on.
     * Anything else is 403 with $code.
     */
    private function jmapMailbox(\stdClass $m, string $code, string $detail): Actor
    {
        $mailbox = $this->directory->mailbox((string) $m->address);
        if ($mailbox === null || $mailbox->shared || $mailbox->storeId !== (string) $m->store->mailbox || $mailbox->tenantStoreId !== (string) $m->store->tenant
            || !$mailbox->tenantActive || $mailbox->state !== 'active' || !in_array('jmap', $mailbox->protocols, true)) {
            throw Failure::forbidden($code, $detail);
        }
        return Actor::mailbox($mailbox->id, $mailbox->publicId, $mailbox->address, $mailbox->tenantId, $mailbox->tenantPublicId);
    }

    /** @return array{id: string, name: string, last_used_at: ?string, created_at: string} an app password as mk-mail shows it */
    private static function webAppPassword(MailboxAppPassword $a): array
    {
        $api = $a->toApi();
        return ['id' => $a->publicId, 'name' => $a->name, 'last_used_at' => $api['last_used_at'], 'created_at' => (string) $api['created_at']];
    }

    /**
     * An API key as the password on submission (M2.8, docs/MAILSERVER.md section 5): the logins Haraka took, with any
     * user name. A live key with smtp:send is answered with its id, its tenant, the domains it may send from (null
     * for all of the tenant's) and its tenant's virus policy (V4: whether what it sends is scanned); a live key without the scope is 403 `missing_scope`. A password that is not a live
     * key goes on to the mailbox check, so a wrong one costs what any wrong password costs and is the same 401.
     */
    private function keyLogin(string $password, ?string $ip): ?Response
    {
        if (preg_match('/^mk_[0-9a-f]{48}$/', $password) !== 1) {
            return null;
        }
        try {
            $actor = $this->keys->authenticate($password, $ip);
        } catch (Failure) {
            return null;
        }
        if (!$actor->hasScope(Scope::SMTP_SEND, $actor->tenantId)) {
            throw Failure::forbidden('missing_scope', 'The API key needs the scope smtp:send to send by SMTP.');
        }
        $auth = $this->smtp->auth($actor);
        // the tenant's virus policy (docs/VIRUS-SCANNING.md, V4): what the key sends is scanned as a mailbox's is
        $policy = SpamPolicy::fromRow($this->db->row('SELECT * FROM mail_spam_policies WHERE tenant_id = ?', [$actor->tenantId]));
        return Response::json(200, ['api_key_id' => $auth['api_key_id'], 'tenant_id' => $auth['tenant_id'], 'domains' => $auth['domains'], 'virus_policy' => $policy->virusToInternal()]);
    }

    private function recipient(string $address): Response
    {
        $address = strtolower($address);
        $at = strrpos($address, '@');
        $domain = $at === false ? '' : substr($address, $at + 1);
        if ($at === false || strlen($address) > 254 || !MailDirectory::validDomain($domain) || $this->directory->domain($domain) === null) {
            return Problem::response(404, 'not_local', 'Not local', 'This domain does not receive mail here.');
        }
        $mailbox = $this->directory->recipient($address);
        if ($mailbox === null) {
            return Problem::response(404, 'unknown_recipient', 'Unknown recipient', 'There is no such mailbox or alias in this domain, and no catch-all takes it.');
        }
        return Response::json(200, $mailbox->toInternal());
    }

    /** A tenant's directory for an extension's address book (#780): only that tenant's mailboxes. Nothing is logged. */
    private function tenantDirectory(string $tenant, Request $r): Response
    {
        $q = $r->query['q'] ?? null;
        if (!is_string($q) || trim($q) === '' || strlen($q) > 256 || preg_match('/[\x00-\x1f\x7f]/', $q) === 1) {
            throw Failure::field('/q', 'invalid', 'q is the text to look for, 1 to 256 characters.');
        }
        $limit = $r->query['limit'] ?? '20';
        if (!is_string($limit) || preg_match('/^[1-9][0-9]{0,2}$/', $limit) !== 1 || (int) $limit > 100) {
            throw Failure::field('/limit', 'out_of_range', 'limit is a whole number from 1 to 100.');
        }
        return Response::json(200, ['entries' => $this->directory->tenantDirectory($tenant, trim($q), (int) $limit)]);
    }

    /**
     * The change feed (#1548): the changes after the cursor `after` (or `latest`: none, and the head to start from),
     * at most `limit` (1 to 500, default 500). Nothing here is logged; the answer is never cached.
     */
    private function changes(Request $r): Response
    {
        if ($this->changes === null) {
            return Problem::response(404, 'not_found', 'Not found', 'This installation has no change feed.');
        }
        $after = $r->query['after'] ?? null;
        if (!is_string($after) || ($after !== 'latest' && preg_match('/^(?:0|[1-9][0-9]{0,17})$/', $after) !== 1)) {
            throw Failure::field('/after', 'invalid', 'after is a cursor from an earlier answer (next_cursor), or latest.');
        }
        $limit = $r->query['limit'] ?? (string) MailChanges::MAX_LIMIT;
        if (!is_string($limit) || preg_match('/^[1-9][0-9]{0,2}$/', $limit) !== 1 || (int) $limit > MailChanges::MAX_LIMIT) {
            throw Failure::field('/limit', 'out_of_range', 'limit is a whole number from 1 to ' . MailChanges::MAX_LIMIT . '.');
        }
        return Response::json(200, $this->changes->feed($after === 'latest' ? null : (int) $after, (int) $limit))->withHeader('Cache-Control', 'no-store');
    }

    /**
     * The principals of sharing (M8.2b): the mailboxes of the tenant whose mail store this is, which are shared and
     * who their members are. Only that tenant's; nothing is logged. 404 unknown_store for a store no live tenant has.
     */
    private function principals(string $storeTenant): Response
    {
        $found = preg_match('/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/', $storeTenant) === 1 ? $this->directory->principals($storeTenant) : null;
        if ($found === null) {
            return Problem::response(404, 'unknown_store', 'Unknown store', 'No tenant has this mail store.');
        }
        return Response::json(200, $found);
    }

    /**
     * The retention policy and litigation holds of the tenant whose mail store this is (M8.3). Only that tenant's;
     * nothing is logged. 404 unknown_store for a store no live tenant has (mk-mail then keeps everything, as on hold).
     */
    private function retention(string $storeTenant): Response
    {
        $found = preg_match('/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/', $storeTenant) === 1 ? $this->directory->retention($storeTenant) : null;
        if ($found === null) {
            return Problem::response(404, 'unknown_store', 'Unknown store', 'No tenant has this mail store.');
        }
        return Response::json(200, $found);
    }

    /**
     * What a mailbox's logins are now (#1548 S5): when its password last changed, and the selectors (the first group,
     * kept in clear) of its app passwords. After a mailbox.credentials change mk-mail ends an open session that logged
     * in before the password changed, or with an app password whose selector is gone. Never a hash; nothing is
     * logged. 404 unknown_mailbox for a mailbox that is not live in a live tenant.
     */
    private function credentials(string $tenant, string $mailbox): Response
    {
        $id = '/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/';
        $row = preg_match($id, $tenant) === 1 && preg_match($id, $mailbox) === 1 ? $this->db->row(
            'SELECT m.id, m.password_changed_at FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id'
            . " WHERE t.mail_store_id = ? AND m.store_id = ? AND m.kind = 'user' AND m.deleted_at IS NULL AND t.deleted_at IS NULL",
            [$tenant, $mailbox],
        ) : null;
        if ($row === null) {
            return Problem::response(404, 'unknown_mailbox', 'Unknown mailbox', 'No live mailbox has this store id.');
        }
        $selectors = array_map('strval', $this->db->column('SELECT selector FROM mailbox_app_passwords WHERE mailbox_id = ? ORDER BY selector', [(int) $row['id']]));
        $changed = new \DateTimeImmutable((string) $row['password_changed_at'], new \DateTimeZone('UTC'));
        return Response::json(200, ['password_changed_at' => $changed->format('Y-m-d\TH:i:s.v\Z'), 'app_passwords' => $selectors])->withHeader('Cache-Control', 'no-store');
    }

    /** known or unknown (MailStoreErasures::storeIdKnown): an id any row still has is known. */
    private function storeIdState(string $tenant, ?string $mailbox): Response
    {
        $known = MailStoreErasures::storeIdKnownIn($this->db, $tenant, $mailbox);
        return Response::json(200, ['state' => $known ? 'known' : 'unknown']);
    }

    private function domain(string $domain): Response
    {
        $domain = strtolower($domain);
        $found = MailDirectory::validDomain($domain) ? $this->directory->domain($domain) : null;
        if ($found === null) {
            return Problem::response(404, 'not_local', 'Not local', 'This domain does not receive mail here.');
        }
        return Response::json(200, $found);
    }

    /**
     * The private keys mk-mail signs the domain's mail with (M2.2): only keys whose DNS record was found, the newest
     * per algorithm; none is an answer too. Any live mail domain, inbound on or off: sending does not depend on it.
     * The answer is never logged.
     */
    private function dkimKeys(string $domain): Response
    {
        $domain = strtolower($domain);
        $keys = MailDirectory::validDomain($domain) ? $this->dkim->signingKeys($domain) : null;
        if ($keys === null) {
            return Problem::response(404, 'not_local', 'Not local', 'This domain is not a mail domain here.');
        }
        return Response::json(200, $keys);
    }

    /**
     * A message a mailbox submitted, for its recipients on other domains (M2.3): the mailbox must still be live and
     * active, may use SMTP, and the envelope sender must be its address or one of its live aliases (M5.2b), or with
     * Mailkern-Sent-As another mailbox of its tenant it sends as (M8.2d, maySendAsOther); then it
     * goes into the sending path as the mailbox
     * (MessageService::sendFromMailbox), idempotent on the trace id.
     */
    private function outbound(Request $r): Response
    {
        if (strlen($r->body) > MessageRules::MAX_BYTES) {
            return Problem::response(413, 'too_large', 'Too large', 'The message is larger than 10 MiB.');
        }
        $type = strtolower(trim(explode(';', (string) $r->header('content-type'))[0]));
        if ($type !== 'message/rfc822') {
            return Problem::response(415, 'unsupported_media_type', 'Unsupported media type', 'Send the message as message/rfc822.');
        }
        $account = strtolower(trim((string) $r->header('mailkern-account')));
        $apiKey = trim((string) $r->header('mailkern-api-key'));
        $from = trim((string) $r->header('mailkern-mail-from'));
        $rcpt = (string) $r->header('mailkern-rcpt-to');
        $trace = (string) $r->header('mailkern-trace-id');
        if (preg_match('/^tr_[A-Z2-7]{26}\.[1-9][0-9]{0,6}$/', $trace) !== 1) {
            return Problem::response(400, 'bad_envelope', 'Bad envelope', 'Mailkern-Trace-Id must be a message trace id.');
        }
        $bounce = trim((string) $r->header('mailkern-bounce'));
        if ($bounce !== '' && $bounce !== '1') {
            return Problem::response(400, 'bad_envelope', 'Bad envelope', 'Mailkern-Bounce is 1 or absent.');
        }
        // A bounce (#1547) comes from the null sender, so its Mail-From may be empty, and only then.
        $fromOk = $bounce === '1' ? $from === '' && $account !== '' : $from !== '';
        if (($account === '') === ($apiKey === '') || strlen($account) > 254 || strlen($apiKey) > 64 || !$fromOk || strlen($from) > 254 || $rcpt === '' || strlen($rcpt) > 13000) {
            return Problem::response(400, 'bad_envelope', 'Bad envelope', 'One of Mailkern-Account and Mailkern-Api-Key, and Mailkern-Mail-From and Mailkern-Rcpt-To, are required.');
        }
        $to = array_values(array_filter(array_map('trim', explode(',', $rcpt)), static fn (string $a): bool => $a !== ''));
        $spooledAt = $this->spooledAt((string) $r->header('mailkern-spooled-at'));
        if ($spooledAt === false) {
            return Problem::response(422, 'invalid_spooled_at', 'Invalid spooled time', 'Mailkern-Spooled-At must be an RFC 3339 time within the last 7 days.');
        }
        if ($bounce === '1') {
            return $this->outboundBounce($account, $to, $r->body, Message::TRACE_KEY_PREFIX . $trace);
        }
        if ($apiKey !== '') {
            return $this->outboundForKey($apiKey, $from, $to, $r->body, Message::TRACE_KEY_PREFIX . $trace);
        }
        $mailbox = $this->directory->mailbox($account);
        $why = match (true) {
            $mailbox === null => 'There is no such mailbox.',
            !$mailbox->tenantActive => 'The tenant of this mailbox is suspended.',
            $mailbox->state !== 'active' => 'This mailbox is paused.',
            !in_array('smtp', $mailbox->protocols, true) => 'This mailbox may not use SMTP.',
            default => null,
        };
        if ($why !== null || $mailbox === null) {
            throw Failure::forbidden('sender_not_allowed', (string) $why);
        }
        $sentAs = strtolower(trim((string) $r->header('mailkern-sent-as')));
        if ($sentAs !== '' && !$this->maySendAsOther($mailbox, $from, $sentAs)) {
            throw Failure::forbidden('sender_not_owned', 'The envelope sender must be the mailbox\'s own address or one of its aliases.');
        }
        if ($sentAs === '' && !$mailbox->maySendAs($from)) {
            throw Failure::forbidden('sender_not_owned', 'The envelope sender must be the mailbox\'s own address or one of its aliases.');
        }
        $from = strtolower($from);
        $actor = Actor::mailbox($mailbox->id, $mailbox->publicId, $mailbox->address, $mailbox->tenantId, $mailbox->tenantPublicId);
        $key = Message::TRACE_KEY_PREFIX . $trace;
        // The mailbox's send limits and pause (M2.6) are checked and counted in the same transaction as the send, so a
        // send that fails takes its count back; a refusal commits the pause or the hour's flag it wrote. A repeated
        // call (the same trace id) was counted the first time. A message sent as an alias counts as the mailbox's.
        $sent = $this->db->transaction(function () use ($actor, $mailbox, $from, $to, $r, $key, $spooledAt): array|SendRefusal {
            $repeat = $this->db->value('SELECT id FROM message_bodies WHERE tenant_id = ? AND idempotency_key = ?', [$mailbox->tenantId, $key]) !== null;
            $refusal = $repeat ? null : $this->limits->take($mailbox->id, $mailbox->tenantId, $to);
            return $refusal ?? $this->messages->sendFromMailbox($actor, ['from' => $from, 'to' => $to, 'raw' => $r->body] + ($spooledAt === null ? [] : ['spooled_at' => $spooledAt]), $key);
        });
        if ($sent instanceof SendRefusal) {
            return Problem::response($sent->status(), $sent->code, $sent->code === SendRefusal::PAUSED ? 'Paused for sending' : 'Send limit reached', $sent->detail);
        }
        return self::outboundAnswer($sent);
    }

    /**
     * Mailkern-Spooled-At (#1553): when a message that waited in mk-mail's outbound spool was submitted, as UTC
     * Y-m-d\TH:i:s\Z; null when the header is absent, false when it is not an RFC 3339 time, more than 7 days old (the
     * spool's longest wait) or more than 5 minutes ahead.
     */
    private function spooledAt(string $header): string|false|null
    {
        $header = trim($header);
        if ($header === '') {
            return null;
        }
        if (strlen($header) > 32 || preg_match('/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$/', $header) !== 1) {
            return false;
        }
        try {
            $at = (new \DateTimeImmutable($header))->setTimezone(new \DateTimeZone('UTC'));
            $now = new \DateTimeImmutable($this->db->now(), new \DateTimeZone('UTC'));
        } catch (\Exception) {
            return false;
        }
        if ($at < $now->modify('-7 days') || $at > $now->modify('+5 minutes')) {
            return false;
        }
        return $at->format('Y-m-d\TH:i:s\Z');
    }

    /**
     * A message sent as or on behalf of another mailbox (M8.2d): mk-mail checked the right (a shared mailbox's member,
     * or "p" on the mailbox's Inbox, which only the mail store knows) and names that mailbox in Mailkern-Sent-As, equal
     * to the envelope sender. Here it must be a live mailbox of the sender's own tenant that is not the sender, taking
     * mail; then the message goes out from its address, counted against the sender's limits and recorded as the
     * sender's. Anything else is the refusal an address the mailbox does not own gets.
     */
    private function maySendAsOther(Mailbox $sender, string $from, string $sentAs): bool
    {
        if ($sentAs !== strtolower($from) || $sender->maySendAs($from)) {
            return false;
        }
        $owner = $this->directory->mailbox($sentAs);
        return $owner !== null && $owner->tenantId === $sender->tenantId && $owner->id !== $sender->id
            && $owner->tenantActive && $owner->state === 'active';
    }

    /**
     * A message an API key submitted (M2.8): the key must still be live and hold smtp:send, as Haraka's
     * POST /v1/smtp/messages found it; then smtp.submit's path (MessageService::sendSmtp), which checks the sender's
     * domain against the tenant's and the key's, idempotent on the trace id. A mailbox's send limits are not a key's.
     *
     * @param list<string> $to
     */
    private function outboundForKey(string $keyId, string $from, array $to, string $raw, string $idempotencyKey): Response
    {
        $actor = $this->keys->submitter($keyId);
        if ($actor === null || !$actor->hasScope(Scope::SMTP_SEND, $actor->tenantId)) {
            throw Failure::forbidden('sender_not_allowed', 'This API key is deleted or expired, or may not send by SMTP.');
        }
        return self::outboundAnswer($this->smtp->submit($actor, ['from' => $from, 'to' => $to, 'raw' => $raw], $idempotencyKey));
    }

    /**
     * A delivery status notification for mail that waited past its deadline in mk-mail's inbound spool (#1547): the
     * account is the mailbox that stayed full, or whose tenant stayed suspended (#1776); its tenant sends it. The
     * mailbox may be paused and need not use SMTP (the mail is not its own), and its send limits are neither asked nor
     * counted. The tenant may be suspended, or under a suspended parent (#1779): this is the one message it still
     * sends. A deleted tenant's mailbox is not found. It goes out from MAILER-DAEMON at the mailbox's mail domain, as
     * the system (MessageService::sendBounce).
     *
     * @param list<string> $to
     */
    private function outboundBounce(string $account, array $to, string $raw, string $idempotencyKey): Response
    {
        $mailbox = $this->directory->mailbox($account);
        if ($mailbox === null) {
            throw Failure::forbidden('sender_not_allowed', 'There is no such mailbox.');
        }
        $from = 'mailer-daemon@' . strtolower(substr($mailbox->address, (int) strrpos($mailbox->address, '@') + 1));
        return self::outboundAnswer($this->messages->sendBounce($mailbox->tenantPublicId, ['from' => $from, 'to' => $to, 'raw' => $raw], $idempotencyKey));
    }

    /** @param array{submission_id: string, created: bool, messages: list<\Mailkern\Messages\Message>} $sent */
    private static function outboundAnswer(array $sent): Response
    {
        return Response::json(201, [
            'submission_id' => $sent['submission_id'],
            'created' => $sent['created'],
            'recipients' => array_map(static fn ($m): array => ['to' => (string) $m->toEmail, 'state' => $m->state === 'suppressed' ? 'suppressed' : 'queued'], $sent['messages']),
        ]);
    }

    /** The delivery reports waiting for mailbox senders (M2.5, MailboxReports). */
    private function reports(Request $r): Response
    {
        $limit = $r->query['limit'] ?? '20';
        if (!is_string($limit) || preg_match('/^[1-9][0-9]?$/', $limit) !== 1 || (int) $limit > MailboxReports::MAX_LIMIT) {
            throw Failure::field('/limit', 'out_of_range', 'limit is a whole number from 1 to ' . MailboxReports::MAX_LIMIT . '.');
        }
        return Response::json(200, ['reports' => $this->reports->pending((int) $limit)]);
    }

    /**
     * A batch of mail trace events from mk-mail's journal (M1.13, MailTrace): at most 1 MiB and 500 events. Each
     * event is kept once by its trace id and seq, so a batch posted again adds nothing; an event that is not valid is
     * skipped and counted, so one bad line never holds the rest back.
     */
    private function traceEvents(Request $r): Response
    {
        if (strlen($r->body) > MailTrace::MAX_BODY) {
            return Problem::response(413, 'too_large', 'Too large', 'The body is larger than 1 MiB.');
        }
        if (!$r->isJson()) {
            return Problem::response(415, 'unsupported_media_type', 'Unsupported media type', 'Send the body as application/json.');
        }
        $body = json_decode($r->body, false, 32);
        if (json_last_error() !== JSON_ERROR_NONE) {
            return Problem::response(400, 'invalid_json', 'Invalid JSON', 'The request body is not valid JSON.');
        }
        $schema = $this->spec->operation('internalTraceEvents')->requestSchema ?? throw new \LogicException('internalTraceEvents has no request schema.');
        $errors = (new SchemaValidator())->errors($body, $schema);
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        \assert($body instanceof \stdClass && is_array($body->events));
        return Response::json(200, $this->trace->ingest(array_values($body->events)));
    }

    /**
     * A DMARC or TLS report mk-mail read from delivered mail (M6.5, InboundReportService): at most 512 KiB, checked
     * against the schema and then value by value; kept or not, the answer is 200 so mk-mail's queue lets it go.
     */
    private function inboundReport(Request $r): Response
    {
        if (strlen($r->body) > InboundReportService::MAX_BODY) {
            return Problem::response(413, 'too_large', 'Too large', 'The body is larger than 512 KiB.');
        }
        if (!$r->isJson()) {
            return Problem::response(415, 'unsupported_media_type', 'Unsupported media type', 'Send the body as application/json.');
        }
        $body = json_decode($r->body, false, 8);
        if (json_last_error() !== JSON_ERROR_NONE) {
            return Problem::response(400, 'invalid_json', 'Invalid JSON', 'The request body is not valid JSON.');
        }
        $schema = $this->spec->operation('internalInboundReports')->requestSchema ?? throw new \LogicException('internalInboundReports has no request schema.');
        $errors = (new SchemaValidator())->errors($body, $schema);
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        \assert($body instanceof \stdClass);
        return Response::json(200, $this->inboundReports->ingest($body));
    }

    /** An import's refresh token for the engine's run (#897); never cached by anything between. */
    private function importToken(string $id): Response
    {
        $token = $this->imports->tokenForEngine($id);
        if ($token === null) {
            return Problem::response(404, 'no_token', 'No token', 'This import is not to run now, or holds no token.');
        }
        return Response::json(200, ['refresh_token' => $token])->withHeader('Cache-Control', 'no-store');
    }

    /** A linked account's password, or Google access token (#1036), for the pull's sign-in (#1032); never cached by anything between. */
    private function linkedSecret(string $id): Response
    {
        if ($this->linkedPull === null) {
            return Problem::response(404, 'not_found', 'Not found', 'There is no such linked account.');
        }
        $secret = $this->linkedPull->secret($id);
        if ($secret === null) {
            return Problem::response(404, 'no_secret', 'No password', 'This linked account is not to be pulled now, or keeps no password.');
        }
        return Response::json(200, $secret)->withHeader('Cache-Control', 'no-store');
    }

    /**
     * A tenant's logo.dev key for the domain icon lookups (#1425), or with null the platform operator's (#1498); never
     * cached by anything between.
     */
    private function domainIconKey(?string $tenant): Response
    {
        $key = $tenant === null ? $this->domainIcons?->operatorKeyForMailServer() : $this->domainIcons?->keyForMailServer($tenant);
        if ($key === null) {
            return Problem::response(404, 'no_key', 'No key', $tenant === null
                ? 'There is no operator key to run with now: none is set, it is off, or logo.dev refused it.'
                : 'This tenant has no domain icon lookups to run now, or keeps no logo.dev key.');
        }
        return Response::json(200, ['key' => $key])->withHeader('Cache-Control', 'no-store');
    }

    /**
     * What a run of the domain icon lookups found (#1480), for a tenant, or with null for the operator key (#1498):
     * the body is checked against the schema already.
     */
    private function domainIconStatus(?string $tenant, \stdClass $b): Response
    {
        $account = isset($b->account) && $b->account instanceof \stdClass ? [
            'credits_remaining' => $b->account->credits_remaining,
            'monthly_allowance' => $b->account->monthly_allowance,
            'renews_at' => $b->account->renews_at,
        ] : null;
        $report = [
            'icons_found' => (int) $b->icons_found,
            'domains_without_logo' => (int) $b->domains_without_logo,
            'spent' => (int) $b->spent,
            'key_refused' => (bool) $b->key_refused,
            'paused_until' => $b->paused_until,
            'paused_reason' => $b->paused_reason,
            'account' => $account,
        ];
        $kept = ($tenant === null ? $this->domainIcons?->reportOperatorFromMailServer($report) : $this->domainIcons?->reportFromMailServer($tenant, $report)) ?? false;
        if (!$kept) {
            return Problem::response(404, 'not_found', 'Not found', $tenant === null ? 'There is no operator domain icon setting.' : 'This tenant has no domain icon setting.');
        }
        return Response::empty();
    }

    private function reportDone(string $id): Response
    {
        if (!$this->reports->done($id)) {
            return Problem::response(404, 'not_found', 'Not found', 'There is no such report.');
        }
        return Response::empty();
    }
}
