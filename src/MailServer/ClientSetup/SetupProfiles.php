<?php

declare(strict_types=1);

namespace Mailkern\MailServer\ClientSetup;

use Mailkern\Audit\AuditLog;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Fields;
use Mailkern\Kernel\RedisProvider;
use Mailkern\Kernel\Time;
use Mailkern\MailServer\MailboxAppPasswordService;
use Mailkern\MailServer\MailboxRecord;
use Mailkern\MailServer\MailboxRepository;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * A mailbox's set-up on a phone or computer (work item #728, slice 2): the values to type into any program, and the
 * Apple profile that needs none of them.
 *
 * **The one-time link.** A signed-in person (or an API key) who may change the mailbox (mailboxes:write) asks for a
 * profile for one device by name ("iPhone"). That makes a link, nothing else: /setup/profile/<token>, 32 random
 * bytes, kept in Redis for 10 minutes under the token's SHA-256 only, with who made it (their kind and public id, no
 * credential), the mailbox and the device. The link is shown to them as a button and a QR code, so the phone that
 * scans it needs no session of its own; it works once. Opening it:
 *
 * 1. takes the link out of Redis (a second opening, or one after 10 minutes, finds nothing: 410);
 * 2. finds who made it **as they are now** ($actorNow: a live user with their memberships of today, a live key with
 *    its scopes of today), and makes the app password "<device>, set up <date>" as them through
 *    MailboxAppPasswordService::create, so their access and scope are checked again, the mailbox's limit of 10 holds
 *    and the audit trail names them. A person who left the tenant meanwhile gets nothing;
 * 3. builds the profile with that password inside (AppleProfile), has mk-mail sign it (ProfileSigner) and answers it.
 *
 * **Kinds** (work item #1420; #1491): a link is for the separate accounts (the default) or for a kind one of the mail
 * server's extensions declares (setup.profiles), while the mailbox has that kind's protocol. The kind is kept with the
 * link and checked again when it is opened, so a link made before the protocol was turned off (or the extension went)
 * makes no profile of it. The extension builds its account payload (its internal call "profile"); the password goes
 * in here and never to the mail server.
 *
 * Only people and API keys make links, and not while an operator views as a user (the app password would then be
 * recorded as the user's own doing).
 *
 * The password is in that one answer and nowhere else: not in Redis, not in a log, not on any page. A link never
 * opened makes no app password. Revoking the app password (the list on the mailbox page) cuts the device off.
 */
final class SetupProfiles
{
    public const int TTL = 600;
    public const string PATH = '/setup/profile/';
    private const string KEY = 'mk:setup-profile:';

    public function __construct(
        private readonly RedisProvider $redis,
        private readonly Clock $clock,
        private readonly TenantRepository $tenants,
        private readonly MailboxRepository $mailboxes,
        private readonly MailboxAppPasswordService $appPasswords,
        private readonly AuditLog $audit,
        private readonly ?ClientServers $servers,
        private readonly ?ProfileSigner $signer,
        private readonly ?string $baseUrl,
        /**
         * Who made a link, as they are now, or null when they are gone: given the kind (Actor::USER or API_KEY), the
         * public id, the internal id and the address they made it from.
         *
         * @var \Closure(string, string, ?int, ?string): ?Actor
         */
        private readonly \Closure $actorNow,
        /** The mail server's extensions (#1427 S4, #1491): their protocols' set-up cards and their profile kinds. */
        private readonly ?\Mailkern\MailServer\Extensions\MailServerExtensions $extensions = null,
        /** Their set-up calls: the payload of an extension's profile kind. */
        private readonly ?\Mailkern\MailServer\Extensions\ExtensionCalls $calls = null,
    ) {
    }

    /**
     * The mailbox's protocols that the mail server offers now: an extension's protocol only while the mail server has
     * the extension, so nothing here offers what it is gone with.
     *
     * @return list<string>
     */
    private function protocolsOf(MailboxRecord $mailbox): array
    {
        return $this->extensions === null ? $mailbox->protocols : array_values(array_intersect($mailbox->protocols, $this->extensions->mailboxProtocols()));
    }

    /**
     * What a person types into a mail, calendar or contacts program for this mailbox, and what a profile would hold.
     *
     * @return array<string, mixed>
     */
    public function setup(Actor $actor, string $tenantPublicId, string $mailboxPublicId, ClientPorts $ports): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_READ);
        $mailbox = $this->mailboxes->find($mailboxPublicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        $host = $this->servers?->host;
        $protocols = $this->protocolsOf($mailbox);
        $server = static function (string $key, string $protocol) use ($ports, $host, $protocols): ?array {
            $p = $ports->service($key);
            if ($host === null || $p === null || $p['state'] !== ClientPorts::ON || !in_array($protocol, $protocols, true)) {
                return null;
            }
            return ['host' => $host, 'port' => (int) $p['port'], 'security' => $p['security']];
        };
        $dav = fn (string $service): ?array => $this->servers !== null && $this->servers->serves($service) && in_array('caldav', $protocols, true)
            ? ['url' => $this->servers->davUrl(), 'host' => $this->servers->host, 'port' => ClientServers::DAV_PORT, 'path' => ClientServers::DAV_PATH]
            : null;
        $parts = $this->servers === null ? [] : AppleProfile::parts($protocols, $this->servers);
        // #783, #1491: a card for each extension protocol the mailbox has (off by default everywhere, the owner's
        // decision on question 845), always with the extension's statement beside it
        $extensions = [];
        foreach ($host === null || $this->extensions === null ? [] : $this->extensions->protocols() as $name => $p) {
            if (in_array($name, $protocols, true)) {
                $extensions[] = ['protocol' => $name, 'label' => $p['label'], 'extension' => $p['extension'], 'server' => $host, 'statement' => $p['statement'] === '' ? null : $p['statement']];
            }
        }
        $kinds = [];
        foreach ($this->extensionKinds() as $kind => $k) {
            $kinds[] = ['kind' => $kind, 'label' => $k['label'], 'sentence' => $k['sentence'], 'platforms' => $k['platforms'], 'available' => $this->profileRefusal($mailbox, $parts, $kind) === null];
        }
        return [
            'object' => 'mailbox_setup',
            'mailbox_id' => $mailbox->publicId,
            'address' => $mailbox->address,
            'username' => $mailbox->address,
            'imap' => $server('imaps', 'imap'),
            'smtp' => $server('submissions', 'smtp') ?? $server('submission', 'smtp'),
            'pop3' => $server('pop3s', 'pop3'),
            'caldav' => $dav('caldav'),
            'carddav' => $dav('carddav'),
            'extensions' => $extensions,
            'profile' => [
                'available' => $this->profileRefusal($mailbox, $parts) === null,
                'holds' => $parts,
                'reason' => $this->profileRefusal($mailbox, $parts),
                'signed' => $this->signer !== null,
                // #1420, #1491: the extensions' kinds, each with whether it can be made for this mailbox now
                'kinds' => $kinds,
            ],
        ];
    }

    /**
     * Make a one-time link to a profile for one device.
     *
     * @param array<string, mixed> $input device: its name, 1 to 60 characters; kind (#1420): separate (the default,
     *                                    the IMAP, CalDAV and CardDAV accounts) or one of the extensions' kinds
     *                                    (only while the mailbox has its protocol)
     * @return array<string, mixed>
     */
    public function createLink(Actor $actor, string $tenantPublicId, string $mailboxPublicId, array $input): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_WRITE);
        $mailbox = $this->mailboxes->find($mailboxPublicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        if ((!$actor->isUser() && !$actor->isApiKey()) || $actor->isViewAs()) {
            throw Failure::forbidden('not_for_this_actor', $actor->isViewAs()
                ? 'Not while viewing as the user: the app password would be recorded as theirs. Make the link as yourself.'
                : 'Set-up links are made by a signed-in person or an API key.');
        }
        $clean = (new Fields($input))->only(['device', 'kind'])->text('device', 'Device', 1, 60, true)
            ->enum('kind', 'Kind', [AppleProfile::SEPARATE, ...array_keys($this->extensionKinds())], false)->done();
        $kind = (string) ($clean['kind'] ?? AppleProfile::SEPARATE);
        $parts = $this->servers === null ? [] : AppleProfile::parts($mailbox->protocols, $this->servers);
        $refusal = $this->profileRefusal($mailbox, $parts, $kind);
        if ($refusal !== null) {
            throw Failure::conflict('profile_unavailable', $refusal);
        }
        if (count($this->appPasswords->of($mailbox)) >= MailboxAppPasswordService::MAX_PER_MAILBOX) {
            throw Failure::conflict('limit_reached', 'A mailbox has at most ' . MailboxAppPasswordService::MAX_PER_MAILBOX . ' app passwords, and a profile makes one. Revoke one first.');
        }
        $token = rtrim(strtr(base64_encode(random_bytes(32)), '+/', '-_'), '=');
        $now = $this->clock->now();
        $expires = $now->modify('+' . self::TTL . ' seconds');
        $name = self::appPasswordName((string) $clean['device'], $now);
        $this->redis->get()->set(self::KEY . hash('sha256', $token), json_encode([
            'actor_type' => $actor->type,
            'actor' => $actor->publicId,
            'actor_id' => $actor->id,
            'ip' => $actor->ip,
            'tenant' => $tenant->publicId,
            'mailbox' => $mailbox->publicId,
            'device' => (string) $clean['device'],
            'name' => $name,
            'kind' => $kind,
        ], JSON_THROW_ON_ERROR), ['ex' => self::TTL]);
        $this->audit->record($actor, $tenant->id, 'mailbox.setup_profile_link_created', 'mailbox', $mailbox->publicId, ['device' => $clean['device'], 'kind' => $kind]);
        $path = self::PATH . $token;
        return [
            'object' => 'mailbox_setup_profile_link',
            'mailbox_id' => $mailbox->publicId,
            'device' => (string) $clean['device'],
            'app_password_name' => $name,
            'kind' => $kind,
            'holds' => self::holds($kind, $parts),
            'sentence' => $this->sentenceOf($kind, $parts),
            'path' => $path,
            'url' => $this->baseUrl === null ? null : $this->baseUrl . $path,
            'expires_at' => Time::api($expires->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d H:i:s.v')),
        ];
    }

    /**
     * What a link is for, without using it: the page a phone shows first, so a link preview (a messenger fetching the
     * URL to show a card) does not spend it. Null when it is unknown, used or expired.
     *
     * @return array{device: string, address: string, kind: string, holds: list<string>, sentence: string}|null
     */
    public function peek(string $token): ?array
    {
        if ($this->servers === null || preg_match('/^[A-Za-z0-9_-]{43}$/', $token) !== 1) {
            return null;
        }
        $link = $this->decode($this->redis->get()->get(self::KEY . hash('sha256', $token)));
        if ($link === null) {
            return null;
        }
        $tenant = $this->tenants->find((string) $link['tenant']);
        $mailbox = $tenant === null ? null : $this->mailboxes->find((string) $link['mailbox'], $tenant->id);
        if ($mailbox === null) {
            return null;
        }
        $kind = self::kindOf($link);
        $parts = AppleProfile::parts($mailbox->protocols, $this->servers);
        return ['device' => (string) $link['device'], 'address' => $mailbox->address, 'kind' => $kind, 'holds' => self::holds($kind, $parts), 'sentence' => $this->sentenceOf($kind, $parts)];
    }

    /**
     * The extensions' profile kinds here, by kind (never the core's own).
     *
     * @return array<string, array{kind: string, label: string, sentence: string, protocol: string, password_key: string, platforms: list<string>, extension: string}>
     */
    private function extensionKinds(): array
    {
        $kinds = $this->extensions?->profileKinds() ?? [];
        unset($kinds[AppleProfile::SEPARATE]);
        return $kinds;
    }

    /** @param array<string, mixed> $link a stored link: one made before #1420 has no kind and is the separate one */
    private static function kindOf(array $link): string
    {
        return is_string($link['kind'] ?? null) && $link['kind'] !== '' ? $link['kind'] : AppleProfile::SEPARATE;
    }

    /**
     * What a profile of this kind holds, as parts: an extension's kind says it in its sentence instead.
     *
     * @param list<string> $parts
     * @return list<string>
     */
    private static function holds(string $kind, array $parts): array
    {
        return $kind === AppleProfile::SEPARATE ? $parts : [];
    }

    /** @param list<string> $parts */
    private function sentenceOf(string $kind, array $parts): string
    {
        return $kind === AppleProfile::SEPARATE ? AppleProfile::sentence($parts) : ($this->extensionKinds()[$kind]['sentence'] ?? '');
    }

    /** @return array<string, mixed>|null a stored link, or null */
    private function decode(mixed $raw): ?array
    {
        if (!is_string($raw) || $raw === '') {
            return null;
        }
        $link = json_decode($raw, true, 4);
        foreach (['actor_type', 'actor', 'tenant', 'mailbox', 'device', 'name'] as $field) {
            if (!is_array($link) || !is_string($link[$field] ?? null)) {
                return null;
            }
        }
        return $link;
    }

    /**
     * Open a link: the profile with a new app password inside, once. Null when the link is unknown, used or expired.
     *
     * @return array{body: string, signed: bool, file_name: string}|null
     * @throws Failure when the person who made the link may no longer make the app password, or the mailbox changed
     */
    public function open(string $token): ?array
    {
        if ($this->servers === null || preg_match('/^[A-Za-z0-9_-]{43}$/', $token) !== 1) {
            return null;
        }
        $key = self::KEY . hash('sha256', $token);
        // GET and DEL in one transaction: of two requests at once, one gets the link and the other nothing.
        $result = $this->redis->get()->multi()->get($key)->del($key)->exec();
        $link = $this->decode(is_array($result) ? ($result[0] ?? null) : null);
        if ($link === null) {
            return null;
        }
        $tenant = $this->tenants->find((string) $link['tenant']) ?? throw Failure::notFound('tenant');
        $mailbox = $this->mailboxes->find((string) $link['mailbox'], $tenant->id) ?? throw Failure::notFound('mailbox');
        $parts = AppleProfile::parts($mailbox->protocols, $this->servers);
        $kind = self::kindOf($link);
        // checked again: the kind's protocol may have been turned off, or its extension gone, since the link was made
        $refusal = $this->profileRefusal($mailbox, $parts, $kind);
        if ($refusal !== null) {
            throw Failure::conflict('profile_unavailable', $refusal);
        }
        $actor =($this->actorNow)((string) $link['actor_type'], (string) $link['actor'], is_int($link['actor_id'] ?? null) ? $link['actor_id'] : null, is_string($link['ip'] ?? null) ? $link['ip'] : null)
            ?? throw Failure::forbidden('link_maker_gone', 'The person or key that made this link can no longer change this mailbox. Make a new link.');
        $device = (string) $link['device'];
        $servers = $this->servers;
        // an extension's payload is asked for first, so a mail server that cannot build it costs no app password
        $build = $kind === AppleProfile::SEPARATE
            ? static fn (string $password): string => AppleProfile::build($mailbox->address, $mailbox->publicId, $password, $servers, $parts, $device)
            : $this->extensionBuilder($mailbox, $kind, $device);
        $made = $this->appPasswords->create($actor, $tenant->publicId, $mailbox->publicId, ['name' => (string) $link['name']]);
        $profile = $build($made['password']);
        $signed = $this->signer?->sign($profile);
        return ['body' => $signed ?? $profile, 'signed' => $signed !== null, 'file_name' => AppleProfile::fileName($mailbox->address)];
    }

    /**
     * An extension's kind of profile: its payload (its "profile" call), with the password put in by the closure.
     *
     * @return \Closure(string): string
     */
    private function extensionBuilder(MailboxRecord $mailbox, string $kind, string $device): \Closure
    {
        $k = $this->extensionKinds()[$kind] ?? throw Failure::conflict('profile_unavailable', 'This kind of profile is not offered here. Use the profile with separate accounts.');
        $servers = $this->servers ?? throw Failure::conflict('profile_unavailable', 'This installation has no mail host for programs to connect to (MAILSERVER_CLIENT_HOST is not set).');
        $store = $this->calls?->storeOf($mailbox->id);
        $answer = $store === null ? null : $this->calls?->ask($k['extension'], \Mailkern\MailServer\Extensions\MailServerExtensions::CALL_PROFILE, $store, [
            'kind' => $kind, 'address' => $mailbox->address, 'username' => $mailbox->address, 'host' => $servers->host,
        ]);
        $payload = $answer['payload'] ?? null;
        if (!is_array($payload) || !AppleProfile::validPayload($payload)) {
            throw Failure::unavailable('mail_server_error', 'The mail server could not build this profile now. Try again later.');
        }
        return static fn (string $password): string => AppleProfile::buildExtension($mailbox->address, $mailbox->publicId, $password, $servers, $kind, $k['sentence'], $k['password_key'], $payload, $device);
    }

    /** "iPhone, set up 2026-12-09": the app password's name, so the list says which device it is and since when. */
    public static function appPasswordName(string $device, \DateTimeImmutable $now): string
    {
        return mb_substr(trim($device), 0, 80) . ', set up ' . $now->format('Y-m-d');
    }

    /** @param list<string> $parts */
    private function profileRefusal(MailboxRecord $mailbox, array $parts, string $kind = AppleProfile::SEPARATE): ?string
    {
        return match (true) {
            $this->servers === null => 'This installation has no mail host for programs to connect to (MAILSERVER_CLIENT_HOST is not set).',
            $mailbox->isDeleted() => 'This mailbox is deleted. Restore it first.',
            // without the extension its kind is not offered, and the answer names nothing of it
            $kind !== AppleProfile::SEPARATE && !isset($this->extensionKinds()[$kind]) => 'This kind of profile is not offered here. Use the profile with separate accounts.',
            $kind !== AppleProfile::SEPARATE => in_array($this->extensionKinds()[$kind]['protocol'], $this->protocolsOf($mailbox), true) ? null
                : ($this->extensions?->protocols()[$this->extensionKinds()[$kind]['protocol']]['label'] ?? 'Its protocol') . ' is off for this mailbox, so there is no profile of this kind. Use the profile with separate accounts, or turn it on first.',
            $parts === [] =>'This mailbox may use none of IMAP, CalDAV or CardDAV, so a profile would set up nothing. Turn IMAP or "CalDAV and CardDAV" on first.',
            default => null,
        };
    }

    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }
}
