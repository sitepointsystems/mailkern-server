<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Auth\InitialPassword;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;

/**
 * The mail domains and mailboxes the mail server asks about (docs/MAILSERVER.md, section 1): which domains are local,
 * which addresses are mailboxes, and whether a login is right. It is what /internal/v1 answers from. The resources
 * (MailDomainService and MailboxService, M1.15) write the same rows; addDomain and addMailbox stay for the tests.
 *
 * A domain is local while its row and its tenant (and for a child the parent) are not deleted and inbound is on. A
 * suspended tenant's domains stay local and its mailboxes stay known, but accepts_mail is false, so mk-mail asks the
 * sender to try again later (451) instead of refusing for good, and logins are refused.
 *
 * Passwords are Argon2id hashes (PHP's password_hash), as for people. A login for an unknown address costs the same
 * hash check as one for a known address, so the answer's timing does not tell which addresses exist.
 */
final class MailDirectory
{
    public const string DOMAIN_PREFIX = 'mdm';
    public const string MAILBOX_PREFIX = 'mbx';
    public const int MIN_PASSWORD = 12;
    public const int MAX_PASSWORD = 1024;
    /** 1 TiB and ten million messages: the same ceilings as mk-mail's mailbox file. */
    public const int MAX_QUOTA_BYTES = 1 << 40;
    public const int MAX_QUOTA_MESSAGES = 10_000_000;
    /** The most mailboxes a tenant's principals answer lists (M8.2b): the most mk-mail's mailbox file holds. */
    public const int MAX_PRINCIPALS = 10_000;

    private ?string $unknownHash = null;

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        // #1549: the platform's quarantine cap for a tenant without its own (MAILSERVER_QUARANTINE_CAP_BYTES)
        private readonly int $quarantineCapDefault = \Mailkern\Tenants\Tenant::QUARANTINE_CAP_DEFAULT,
    ) {
    }

    /** A lower-case domain name of at least two labels: letters, digits and hyphens, 63 per label, 253 in all. */
    public static function validDomain(string $domain): bool
    {
        return strlen($domain) <= 253
            && preg_match('/^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\z/', $domain) === 1;
    }

    /** A lower-case dot-atom local part of at most 64 characters (RFC 5321), as mk-mail's mailbox file allows. */
    public static function validLocalPart(string $local): bool
    {
        return strlen($local) <= 64 && preg_match('/^[a-z0-9!#$&\'*+\/=?^_`{|}~-]+(?:\.[a-z0-9!#$&\'*+\/=?^_`{|}~-]+)*\z/', $local) === 1;
    }

    /** A random version 4 UUID: the form mk-mail's store takes for a directory name. */
    public static function storeId(): string
    {
        $b = random_bytes(16);
        $b[6] = chr((ord($b[6]) & 0x0f) | 0x40);
        $b[8] = chr((ord($b[8]) & 0x3f) | 0x80);
        $h = bin2hex($b);
        return substr($h, 0, 8) . '-' . substr($h, 8, 4) . '-' . substr($h, 12, 4) . '-' . substr($h, 16, 4) . '-' . substr($h, 20);
    }

    /**
     * Add a domain the tenant receives mail for. It gives the tenant its store id on first use.
     *
     * @return array{id: int, public_id: string, domain: string}
     */
    public function addDomain(Tenant $tenant, string $domain, Actor $actor): array
    {
        $domain = strtolower(trim($domain));
        if (!self::validDomain($domain)) {
            throw Failure::field('/domain', 'invalid', 'A domain name of at least two labels: letters, digits and hyphens.');
        }
        return $this->db->transaction(function () use ($tenant, $domain, $actor): array {
            if ($this->db->value('SELECT id FROM mail_domains WHERE live_domain = ?', [$domain]) !== null) {
                throw Failure::conflict('domain_taken', "$domain already receives mail in Mailkern.");
            }
            $this->db->execute('UPDATE tenants SET mail_store_id = ? WHERE id = ? AND mail_store_id IS NULL', [self::storeId(), $tenant->id]);
            $now = $this->db->now();
            $publicId = Ids::make(self::DOMAIN_PREFIX, $this->clock->now());
            $id = $this->db->insert('mail_domains', [
                'public_id' => $publicId, 'tenant_id' => $tenant->id, 'domain' => $domain, 'inbound_enabled' => 1, 'version' => 1,
                'created_at' => $now, 'created_by_type' => $actor->recordType(), 'created_by_id' => $actor->id, 'created_by_label' => $actor->labelIn($tenant->id),
                'updated_at' => $now,
            ]);
            return ['id' => $id, 'public_id' => $publicId, 'domain' => $domain];
        });
    }

    /**
     * Add a mailbox at an address in one of the tenant's live mail domains.
     *
     * @param list<string>|null $protocols null: all of them
     */
    public function addMailbox(Tenant $tenant, string $address, string $password, Actor $actor, ?int $quotaBytes = null, ?int $quotaMessages = null, ?array $protocols = null): Mailbox
    {
        $address = strtolower(trim($address));
        [$local, $domain] = array_pad(explode('@', $address, 2), 2, '');
        if (!self::validLocalPart($local) || !self::validDomain($domain) || strlen($address) > 254) {
            throw Failure::field('/address', 'invalid', 'An address local@domain with a dot-atom local part of at most 64 characters.');
        }
        if (strlen($password) < self::MIN_PASSWORD || strlen($password) > self::MAX_PASSWORD) {
            throw Failure::field('/password', 'invalid', 'A password of ' . self::MIN_PASSWORD . ' to ' . self::MAX_PASSWORD . ' bytes.');
        }
        if ($quotaBytes !== null && ($quotaBytes < 0 || $quotaBytes > self::MAX_QUOTA_BYTES)) {
            throw Failure::field('/quota/bytes', 'out_of_range', 'At most 1 TiB; 0 or none for no limit.');
        }
        if ($quotaMessages !== null && ($quotaMessages < 0 || $quotaMessages > self::MAX_QUOTA_MESSAGES)) {
            throw Failure::field('/quota/messages', 'out_of_range', 'At most 10,000,000; 0 or none for no limit.');
        }
        $protocols ??= Mailbox::DEFAULT_PROTOCOLS;
        // the core's, or a name an extension's protocol may have (#1491; MailboxService checks what the mail server offers)
        if (array_filter(array_diff($protocols, Mailbox::PROTOCOLS), static fn (mixed $p): bool => !is_string($p) || !Extensions\MailServerExtensions::validName($p)) !== []) {
            throw Failure::field('/protocols', 'invalid', 'Protocols are ' . implode(', ', Mailbox::PROTOCOLS) . ', or those of the mail server\'s extensions.');
        }
        $hash = password_hash($password, PASSWORD_ARGON2ID);
        $id = $this->db->transaction(function () use ($tenant, $address, $local, $domain, $hash, $actor, $quotaBytes, $quotaMessages, $protocols): int {
            $domainId = $this->db->value('SELECT id FROM mail_domains WHERE live_domain = ? AND tenant_id = ?', [$domain, $tenant->id]);
            if ($domainId === null) {
                throw Failure::field('/address', 'not_a_mail_domain', "$domain is not one of this tenant's mail domains.");
            }
            if ($this->db->value('SELECT id FROM mailboxes WHERE live_address = ?', [$address]) !== null
                || $this->db->value('SELECT id FROM mail_aliases WHERE address = ?', [$address]) !== null) {
                throw Failure::conflict('address_taken', "$address is already a mailbox or an alias.");
            }
            $now = $this->db->now();
            return $this->db->insert('mailboxes', [
                'public_id' => Ids::make(self::MAILBOX_PREFIX, $this->clock->now()), 'tenant_id' => $tenant->id, 'mail_domain_id' => (int) $domainId,
                'local_part' => $local, 'address' => $address, 'store_id' => self::storeId(), 'password_hash' => $hash,
                'quota_bytes' => $quotaBytes ?: null, 'quota_messages' => $quotaMessages ?: null,
                'protocols' => implode(',', [...array_intersect(Mailbox::PROTOCOLS, $protocols), ...array_diff(array_unique($protocols), Mailbox::PROTOCOLS)]), 'state' => 'active',
                'password_changed_at' => $now, 'version' => 1,
                'created_at' => $now, 'created_by_type' => $actor->recordType(), 'created_by_id' => $actor->id, 'created_by_label' => $actor->labelIn($tenant->id),
                'updated_at' => $now,
            ]);
        });
        return $this->mailboxWhere('m.id = ?', [$id]) ?? throw new \LogicException('The new mailbox is not found.');
    }

    /**
     * A local domain: live, inbound on, its tenant (and parent) not deleted.
     *
     * @return array{domain: string, mail_domain_id: string, tenant_id: string, tenant_store_id: string, accepts_mail: bool}|null
     */
    public function domain(string $domain): ?array
    {
        $row = $this->db->row(
            'SELECT d.domain, d.public_id, t.public_id AS tenant_public_id, t.mail_store_id, t.status, p.status AS parent_status'
            . ' FROM mail_domains d JOIN tenants t ON t.id = d.tenant_id LEFT JOIN tenants p ON p.id = t.parent_tenant_id'
            . ' WHERE d.live_domain = ? AND d.inbound_enabled = 1 AND t.deleted_at IS NULL AND (p.id IS NULL OR p.deleted_at IS NULL)',
            [strtolower($domain)],
        );
        if ($row === null) {
            return null;
        }
        return [
            'domain' => (string) $row['domain'],
            'mail_domain_id' => (string) $row['public_id'],
            'tenant_id' => (string) $row['tenant_public_id'],
            'tenant_store_id' => (string) $row['mail_store_id'],
            'accepts_mail' => $row['status'] === 'active' && ($row['parent_status'] ?? 'active') === 'active',
        ];
    }

    /**
     * The live mailbox at an address, or null: its domain and tenant not deleted. Whether the domain takes inbound mail
     * is domain()'s question; a mailbox whose domain has inbound off still logs in.
     */
    public function mailbox(string $address): ?Mailbox
    {
        return $this->mailboxWhere('m.live_address = ?', [strtolower($address)]);
    }

    /** The live mailbox with this row id (#687, a browser session's mailbox), as mailbox() finds it by address. */
    public function mailboxById(int $id): ?Mailbox
    {
        return $this->mailboxWhere('m.id = ?', [$id]);
    }

    /**
     * Who mail to an address is for (M5.2): the live mailbox at it, or else the mailbox an alias at it delivers into,
     * answered with the alias's address. Null when neither: no mailbox, or the alias's mailbox or domain is deleted.
     * Logins never take an alias: authenticate() asks mailbox(). An address that is neither goes to its domain's
     * catch-all, when it has one (#1704).
     */
    public function recipient(string $address): ?Mailbox
    {
        $address = strtolower($address);
        $mailbox = $this->mailbox($address);
        if ($mailbox !== null) {
            return $mailbox;
        }
        $alias = $this->db->row(
            'SELECT a.mailbox_id FROM mail_aliases a JOIN mail_domains d ON d.id = a.mail_domain_id'
            . ' WHERE a.address = ? AND d.live_domain IS NOT NULL',
            [$address],
        );
        if ($alias === null) {
            return $this->catchAll($address);
        }
        // an alias of a deleted mailbox is not caught: it stays refused while the mailbox can be restored (#1695, D-3)
        return $this->mailboxWhere('m.id = ?', [(int) $alias['mailbox_id']])?->withAddress($address);
    }

    /**
     * The catch-all of the address's domain (#1704): the live mailbox that takes mail to an address in the domain that
     * is no mailbox and no alias, answered with the asked address. Null when the domain has none, takes no inbound mail,
     * or its catch-all mailbox is deleted; and null for the address of a deleted mailbox of the domain that can still be
     * restored, so its sender learns it is gone and nobody else reads its mail (#1695, D-3).
     */
    private function catchAll(string $address): ?Mailbox
    {
        $at = strrpos($address, '@');
        if ($at === false || $at === 0) {
            return null;
        }
        $domain = $this->db->row(
            'SELECT id, tenant_id, catch_all_mailbox_id FROM mail_domains WHERE live_domain = ? AND inbound_enabled = 1 AND catch_all_mailbox_id IS NOT NULL',
            [substr($address, $at + 1)],
        );
        if ($domain === null) {
            return null;
        }
        if ($this->db->value('SELECT id FROM mailboxes WHERE mail_domain_id = ? AND local_part = ? AND deleted_at IS NOT NULL LIMIT 1', [(int) $domain['id'], substr($address, 0, $at)]) !== null) {
            return null;
        }
        // the tenant is checked here too: mail never crosses tenants, whatever the row says
        return $this->mailboxWhere('m.id = ? AND m.tenant_id = ?', [(int) $domain['catch_all_mailbox_id'], (int) $domain['tenant_id']])
            ?->withAddress($address, Mailbox::VIA_CATCH_ALL);
    }

    /**
     * Check a mail client's login: the mailbox's own password or one of its app passwords (M5.2). Every refusal before
     * the password is known to be right is the same invalid_credentials; only a right password learns that the mailbox
     * may not use the protocol or is not usable now.
     *
     * An app password is found by its first group (the selector, kept in clear), so a login checks one app password's
     * hash and, when that is not it, the mailbox's own: never every app password of the mailbox.
     *
     * Without $appPasswords only the mailbox's own password counts (#687, a browser sign-in): an app password given to
     * one device must not reach the account page, where the password is changed and app passwords are made.
     *
     * Without $ownPassword only an app password counts (#2268, the mailbox over MCP): the mailbox's own password is then
     * a wrong one, with the same answer at the same cost.
     */
    public function authenticate(string $username, string $password, string $protocol, bool $appPasswords = true, bool $ownPassword = true): Mailbox
    {
        $mailbox = strlen($username) <= 254 ? $this->mailbox($username) : null;
        if ($mailbox !== null && $mailbox->shared) {
            $mailbox = null; // a shared mailbox never logs in (M8.2b): it costs and answers what an unknown address does
        }
        $ok = false;
        if ($appPasswords && $mailbox !== null && strlen($password) === 24 && preg_match(InitialPassword::PATTERN, $password) === 1) {
            $app = $this->db->row(
                'SELECT id, password_hash FROM mailbox_app_passwords WHERE mailbox_id = ? AND selector = ?',
                [$mailbox->id, substr($password, 0, 4)],
            );
            if ($app !== null && password_verify($password, (string) $app['password_hash'])) {
                $ok = true;
                // at most one write an hour per app password: a busy client logs in often
                $this->db->execute(
                    'UPDATE mailbox_app_passwords SET last_used_at = ? WHERE id = ? AND (last_used_at IS NULL OR last_used_at < ?)',
                    [$this->db->now(), (int) $app['id'], $this->db->format($this->clock->now()->modify('-1 hour'))],
                );
            }
        }
        if (!$ok) {
            $hash = $mailbox === null || !$ownPassword ? null : $this->db->value('SELECT password_hash FROM mailboxes WHERE id = ?', [$mailbox->id]);
            $this->unknownHash ??= password_hash(bin2hex(random_bytes(16)), PASSWORD_ARGON2ID);
            $ok = password_verify($password, is_string($hash) ? $hash : $this->unknownHash);
            if (!$ok || $mailbox === null || !is_string($hash)) {
                throw Failure::unauthenticated('The address or the password is wrong.');
            }
            if (password_needs_rehash($hash, PASSWORD_ARGON2ID)) {
                $this->db->execute('UPDATE mailboxes SET password_hash = ? WHERE id = ?', [password_hash($password, PASSWORD_ARGON2ID), $mailbox->id]);
            }
        }
        if (!$mailbox->tenantActive) {
            throw Failure::forbidden('tenant_suspended', 'The tenant of this mailbox is suspended.');
        }
        if ($mailbox->state !== 'active') {
            throw Failure::forbidden('mailbox_paused', 'This mailbox is paused.');
        }
        if (!in_array($protocol, $mailbox->protocols, true)) {
            throw Failure::forbidden('protocol_not_allowed', "This mailbox may not use $protocol.");
        }
        return $mailbox;
    }

    /** @param list<mixed> $params */
    private function mailboxWhere(string $where, array $params): ?Mailbox
    {
        $row = $this->db->row(
            'SELECT m.*, t.public_id AS tenant_public_id, t.mail_store_id, t.status AS tenant_status, t.limits AS tenant_limits, p.status AS parent_status,'
            . ' sp.tag_score, sp.quarantine_score, sp.reject_score, sp.virus_scan, sp.virus_action, sp.virus_unscanned, sp.virus_outbound, sp.subject_tag, sp.version AS spam_version'
            . ' FROM mailboxes m JOIN mail_domains d ON d.id = m.mail_domain_id JOIN tenants t ON t.id = m.tenant_id'
            . ' LEFT JOIN tenants p ON p.id = t.parent_tenant_id LEFT JOIN mail_spam_policies sp ON sp.tenant_id = m.tenant_id'
            . " WHERE $where AND m.deleted_at IS NULL AND d.live_domain IS NOT NULL"
            . ' AND t.deleted_at IS NULL AND (p.id IS NULL OR p.deleted_at IS NULL)',
            $params,
        );
        if ($row === null) {
            return null;
        }
        return new Mailbox(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (string) $row['tenant_public_id'],
            (string) $row['mail_store_id'],
            (string) $row['address'],
            (string) $row['store_id'],
            $row['quota_bytes'] === null ? null : (int) $row['quota_bytes'],
            $row['quota_messages'] === null ? null : (int) $row['quota_messages'],
            $row['protocols'] === '' ? [] : explode(',', (string) $row['protocols']),
            (string) $row['state'],
            $row['tenant_status'] === 'active' && ($row['parent_status'] ?? 'active') === 'active',
            SpamPolicy::fromRow($row['spam_version'] === null ? null : ['tag_score' => $row['tag_score'], 'quarantine_score' => $row['quarantine_score'], 'reject_score' => $row['reject_score'], 'version' => $row['spam_version'], 'subject_tag' => $row['subject_tag'], ...array_intersect_key($row, SpamPolicy::VIRUS)]),
            SenderRuleService::forMailbox($this->db, (int) $row['tenant_id'], (int) $row['id']),
            $this->liveAliases((int) $row['id']),
            ($row['kind'] ?? 'user') === 'shared',
            $this->quarantineCap($row['tenant_limits'] ?? null),
            self::storageCap($row['tenant_limits'] ?? null),
            isset($row['send_limit_hour']) ? (int) $row['send_limit_hour'] : SendLimits::DEFAULT_PER_HOUR,
            // #1754: told only while its domain is on the operators' list, asked afresh for every answer
            forwardTo: isset($row['forward_to']) && ForwardDomainService::allows($this->db, (string) $row['forward_to']) ? (string) $row['forward_to'] : null,
        );
    }

    /**
     * The tenant's own mail storage cap from its limits JSON (#1550), as mk-mail reads it: 0 for no cap. A child's
     * cap covers its own mailboxes; it never takes its parent's (decision Q5).
     *
     * @return array{bytes: int, messages: int}
     */
    private static function storageCap(mixed $limits): array
    {
        $decoded = is_string($limits) ? json_decode($limits, true) : null;
        $bytes = is_array($decoded) ? ($decoded['mail_storage_bytes'] ?? null) : null;
        $messages = is_array($decoded) ? ($decoded['mail_storage_messages'] ?? null) : null;
        return TenantQuota::forMailServer(is_int($bytes) && $bytes > 0 ? $bytes : null, is_int($messages) && $messages > 0 ? $messages : null);
    }

    /** The tenant's own quarantine cap from its limits JSON (#1549), else the platform default; never the parent's. */
    private function quarantineCap(mixed $limits): int
    {
        $decoded = is_string($limits) ? json_decode($limits, true) : null;
        $cap = is_array($decoded) ? ($decoded['quarantine_bytes'] ?? null) : null;
        return is_int($cap) && $cap > 0 ? $cap : $this->quarantineCapDefault;
    }

    /**
     * A tenant's directory (#780, an extension's address book): the mailboxes of the tenant with this public id, and of
     * no other, whose address or a live alias holds $query (any case), in live mail domains, not deleted, sorted by
     * address, at most $limit. An unknown or deleted tenant has none.
     *
     * @return list<array{address: string, aliases: list<string>}>
     */
    public function tenantDirectory(string $tenantPublicId, string $query, int $limit): array
    {
        $like = '%' . strtr(strtolower($query), ['\\' => '\\\\', '%' => '\\%', '_' => '\\_']) . '%';
        $rows = $this->db->rows(
            'SELECT m.id, m.address FROM mailboxes m JOIN mail_domains d ON d.id = m.mail_domain_id JOIN tenants t ON t.id = m.tenant_id'
            . ' LEFT JOIN tenants p ON p.id = t.parent_tenant_id'
            . ' WHERE t.public_id = ? AND t.deleted_at IS NULL AND (p.id IS NULL OR p.deleted_at IS NULL)'
            . ' AND m.deleted_at IS NULL AND d.live_domain IS NOT NULL'
            . ' AND (m.address LIKE ? OR EXISTS (SELECT 1 FROM mail_aliases a JOIN mail_domains ad ON ad.id = a.mail_domain_id'
            . ' WHERE a.mailbox_id = m.id AND ad.live_domain IS NOT NULL AND a.address LIKE ?))'
            . ' ORDER BY m.address LIMIT ' . max(1, min(100, $limit)),
            [$tenantPublicId, $like, $like],
        );
        return array_map(fn (array $r): array => ['address' => (string) $r['address'], 'aliases' => $this->liveAliases((int) $r['id'])], $rows);
    }

    /**
     * The retention policy and litigation holds of the tenant whose mail store id this is (M8.3, mk-mail's
     * internal/retention): the days that apply to its mailboxes' mail, its own settings or its parent's or Mailkern's
     * defaults, whether every mailbox is on hold, and the store ids of the mailboxes on hold, deleted ones included (a
     * hold stays on a deleted mailbox until a person lifts it). Null when no live tenant has the store id. Past
     * MAX_PRINCIPALS held mailboxes the whole tenant is answered as on hold: mk-mail keeps more, never less.
     *
     * @return array{tenant_id: string, trash_days: int, junk_days: int, mail_days: int, hold: bool, held_mailboxes: list<string>}|null
     */
    public function retention(string $storeTenant): ?array
    {
        $row = $this->db->row(
            'SELECT t.*, p.public_id AS parent_public_id, p.status AS parent_status, p.deleted_at AS parent_deleted_at, p.retention AS parent_retention, p.soft_bounces AS parent_soft_bounces'
            . ' FROM tenants t LEFT JOIN tenants p ON p.id = t.parent_tenant_id'
            . ' WHERE t.mail_store_id = ? AND t.deleted_at IS NULL AND (p.id IS NULL OR p.deleted_at IS NULL)',
            [strtolower($storeTenant)],
        );
        if ($row === null) {
            return null;
        }
        $tenant = Tenant::fromRow($row);
        $effective = $tenant->effectiveRetention();
        $held = array_map('strval', $this->db->column(
            'SELECT store_id FROM mailboxes WHERE tenant_id = ? AND hold_at IS NOT NULL ORDER BY store_id LIMIT ' . (self::MAX_PRINCIPALS + 1),
            [$tenant->id],
        ));
        $all = $tenant->onHold() || count($held) > self::MAX_PRINCIPALS;
        return [
            'tenant_id' => $tenant->publicId,
            'trash_days' => $effective['mail_trash_days'],
            'junk_days' => $effective['mail_junk_days'],
            'mail_days' => $effective['mail_days'],
            'hold' => $all,
            'held_mailboxes' => $all ? [] : $held,
        ];
    }

    /**
     * The principals of sharing (M8.2b, mk-mail's internal/acl): every live mailbox of the tenant whose mail store id
     * this is, in a live mail domain, sorted by address; a shared one with its live members' addresses, sorted. Null
     * when no live tenant has the store id. At most MAX_PRINCIPALS: a larger tenant is refused whole (null too would
     * read as "gone"), so mk-mail shares nothing rather than share by half a list.
     *
     * @return array{tenant_id: string, principals: list<array{address: string, mailbox: string, shared: bool, members: list<string>}>}|null
     */
    public function principals(string $storeTenant): ?array
    {
        $tenant = $this->db->row(
            'SELECT t.id, t.public_id FROM tenants t LEFT JOIN tenants p ON p.id = t.parent_tenant_id'
            . ' WHERE t.mail_store_id = ? AND t.deleted_at IS NULL AND (p.id IS NULL OR p.deleted_at IS NULL)',
            [strtolower($storeTenant)],
        );
        if ($tenant === null) {
            return null;
        }
        $live = ' FROM mailboxes m JOIN mail_domains d ON d.id = m.mail_domain_id WHERE m.tenant_id = ? AND m.deleted_at IS NULL AND d.live_domain IS NOT NULL';
        $count = (int) $this->db->value('SELECT COUNT(*)' . $live, [(int) $tenant['id']]);
        if ($count > self::MAX_PRINCIPALS) {
            throw Failure::conflict('too_many_principals', 'This tenant has more than ' . self::MAX_PRINCIPALS . ' mailboxes; the mail server does not share between them.');
        }
        $rows = $this->db->rows('SELECT m.id, m.address, m.store_id, m.kind' . $live . ' ORDER BY m.address', [(int) $tenant['id']]);
        $members = [];
        foreach ($this->db->rows(
            'SELECT mm.mailbox_id, u.address FROM mailbox_members mm JOIN mailboxes u ON u.id = mm.member_id JOIN mail_domains ud ON ud.id = u.mail_domain_id'
            . " WHERE mm.tenant_id = ? AND u.tenant_id = mm.tenant_id AND u.kind = 'user' AND u.deleted_at IS NULL AND ud.live_domain IS NOT NULL ORDER BY u.address",
            [(int) $tenant['id']],
        ) as $m) {
            $members[(int) $m['mailbox_id']][] = (string) $m['address'];
        }
        $principals = [];
        foreach ($rows as $r) {
            $shared = $r['kind'] === 'shared';
            $principals[] = ['address' => (string) $r['address'], 'mailbox' => (string) $r['store_id'], 'shared' => $shared, 'members' => $shared ? ($members[(int) $r['id']] ?? []) : []];
        }
        return ['tenant_id' => (string) $tenant['public_id'], 'principals' => $principals];
    }

    /**
     * The mailbox's aliases in a live mail domain (M5.2b), sorted: the addresses recipient() delivers into it, and the
     * other addresses it may send as.
     *
     * @return list<string>
     */
    private function liveAliases(int $mailboxId): array
    {
        return array_map('strval', $this->db->column(
            'SELECT a.address FROM mail_aliases a JOIN mail_domains d ON d.id = a.mail_domain_id'
            . ' WHERE a.mailbox_id = ? AND d.live_domain IS NOT NULL ORDER BY a.address',
            [$mailboxId],
        ));
    }
}
