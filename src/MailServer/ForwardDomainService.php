<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Fields;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Time;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;

/**
 * The domains a mailbox may forward its mail to (work item #1754, slice S2 of the plan #1718): one list for the whole
 * platform, kept by its operators and empty at first, so nothing is forwarded until one of them adds a domain.
 *
 * A mailbox's or shared mailbox's forward_to is one address in a listed domain. The match is exact: in.example.com on
 * the list allows neither example.com nor x.in.example.com. The list is asked when an address is saved (refuse) and
 * again for every answer to mk-mail (allows), so removing a domain takes the address out of the answer at once; the
 * address stays saved, and adding the domain back brings it back. A change of the list reaches mk-mail through the
 * change feed: one row for each mailbox that forwards there (MailChangeRecorder).
 */
final class ForwardDomainService
{
    public const string PREFIX = 'fwd';

    private const string SELECT = 'SELECT f.id, f.public_id, f.domain, f.created_at, f.created_by_label,'
        . " (SELECT COUNT(*) FROM mailboxes m WHERE m.deleted_at IS NULL AND m.forward_to LIKE CONCAT('%@', f.domain)) AS mailbox_count"
        . ' FROM mail_forward_domains f';

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly AuditLog $audit,
    ) {
    }

    /**
     * A domain mail can be forwarded to, in lower case, or null: a full domain name whose last label is not a number, so
     * never an IP address. The same names as mk-mail's internal/forward takes.
     */
    public static function domain(string $domain): ?string
    {
        $domain = strtolower($domain);
        return MailDirectory::validDomain($domain) && !ctype_digit(substr($domain, (int) strrpos($domain, '.') + 1)) ? $domain : null;
    }

    /**
     * An outside address as it is saved, or null when it is none: a plain local part without the old relay notations
     * (user%other@, other!user@), quotes or source routes, and a domain as domain() takes it. The local part keeps its
     * case. The same addresses as mk-mail's internal/forward sends to.
     */
    public static function address(mixed $value): ?string
    {
        $value = is_string($value) ? trim($value) : '';
        if (strlen($value) > 254 || substr_count($value, '@') !== 1) {
            return null;
        }
        [$local, $domain] = explode('@', $value);
        $domain = self::domain($domain);
        return $domain !== null && MailDirectory::validLocalPart(strtolower($local)) && !str_contains($local, '!') ? $local . '@' . $domain : null;
    }

    /** Whether the address's domain is on the list now. */
    public static function allows(Connection $db, string $address): bool
    {
        return $db->value('SELECT id FROM mail_forward_domains WHERE domain = ?', [self::domainOf($address)]) !== null;
    }

    /**
     * Refuses an address that the tenant's mailbox may not forward to: one on this Mailkern, or one whose domain is not
     * on the list. Inside the transaction of the save, which holds the list's row, so the domain is not removed between.
     *
     * Another tenant's mail domain is named as such only when it is on the list too; otherwise the answer is that of any
     * domain not on it.
     */
    public static function refuse(Connection $db, int $tenantId, string $address): void
    {
        $domain = self::domainOf($address);
        $allowed = $db->value('SELECT id FROM mail_forward_domains WHERE domain = ? LOCK IN SHARE MODE', [$domain]) !== null;
        $owner = $db->value('SELECT tenant_id FROM mail_domains WHERE live_domain = ?', [$domain]);
        if ($owner !== null && ($allowed || (int) $owner === $tenantId)) {
            throw Failure::field('/forward_to', 'on_this_server', "$domain receives its mail on this Mailkern, and only an outside address can be forwarded to. Use an alias or a shared mailbox instead.");
        }
        if (!$allowed) {
            throw Failure::field('/forward_to', 'domain_not_allowed', "Mail cannot be forwarded to $domain: it is not on the list of domains that the platform's operators allow.");
        }
    }

    /** @return list<array<string, mixed>> every allowed domain, by name */
    public function list(Actor $actor): array
    {
        Access::requireOperator($actor);
        return array_map(self::toApi(...), $this->db->rows(self::SELECT . ' ORDER BY f.domain'));
    }

    /**
     * @param array<string, mixed> $input
     * @return array<string, mixed>
     */
    public function create(Actor $actor, array $input): array
    {
        Access::requireOperator($actor);
        $f = (new Fields($input))->only(['domain']);
        $domain = is_string($input['domain'] ?? null) ? self::domain(trim($input['domain'])) : null;
        if (!$f->has('domain')) {
            $f->error('domain', 'required', 'Domain is required.');
        } elseif ($domain === null) {
            $f->error('domain', 'format', 'Domain must be a full domain name like in.example.com: letters, digits and hyphens, no IP address and no wildcard.');
        }
        $f->done();
        return $this->db->transaction(function () use ($actor, $domain): array {
            $publicId = Ids::make(self::PREFIX, $this->clock->now());
            // IGNORE: the unique key decides when two operators add the same domain at once
            $added = $this->db->execute(
                'INSERT IGNORE INTO mail_forward_domains (public_id, domain, created_at, created_by_label) VALUES (?, ?, ?, ?)',
                [$publicId, $domain, $this->db->now(), $actor->labelIn(null)],
            );
            if ($added !== 1) {
                throw Failure::conflict('exists', "$domain is on the list already.");
            }
            $created = self::toApi($this->db->row(self::SELECT . ' WHERE f.public_id = ?', [$publicId]) ?? throw new \LogicException('The new domain is not found.'));
            $this->audit->record($actor, null, 'forward_domain.created', 'forward_domain', $publicId, ['domain' => $domain, 'mailboxes' => $created['mailbox_count']]);
            return $created;
        });
    }

    /** Takes a domain off the list. The mailboxes that forward there keep the address, which does nothing until it is back. */
    public function delete(Actor $actor, string $publicId): void
    {
        Access::requireOperator($actor);
        $this->db->transaction(function () use ($actor, $publicId): void {
            // the row first, on its own: a save that holds it ends before the mailboxes are read
            $id = $this->db->value('SELECT id FROM mail_forward_domains WHERE public_id = ? FOR UPDATE', [$publicId]) ?? throw Failure::notFound('allowed domain');
            $row = $this->db->row(self::SELECT . ' WHERE f.id = ?', [(int) $id]) ?? throw Failure::notFound('allowed domain');
            $this->db->execute('DELETE FROM mail_forward_domains WHERE id = ?', [(int) $id]);
            $this->audit->record($actor, null, 'forward_domain.deleted', 'forward_domain', $publicId, ['domain' => (string) $row['domain'], 'mailboxes' => (int) $row['mailbox_count']]);
        });
    }

    private static function domainOf(string $address): string
    {
        return strtolower(substr($address, (int) strrpos($address, '@') + 1));
    }

    /**
     * @param array<string, mixed> $row
     * @return array<string, mixed>
     */
    private static function toApi(array $row): array
    {
        return [
            'id' => (string) $row['public_id'],
            'object' => 'forward_domain',
            'domain' => (string) $row['domain'],
            'mailbox_count' => (int) $row['mailbox_count'],
            'created_at' => Time::api((string) $row['created_at']),
            'created_by' => (string) $row['created_by_label'],
        ];
    }
}
