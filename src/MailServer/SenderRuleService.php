<?php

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
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * The allow and block lists (M1.11 part 3; docs/MAILSERVER.md section 4, "Allow and block lists"): read with
 * spam:read, changed with spam:write. A rule allows or blocks a sender, an address or a domain (with its subdomains),
 * for the whole tenant or for one mailbox. mk-mail gets a mailbox's rules and its tenant's in the recipients answer
 * (cached there for at most 60 s) and checks them against the envelope sender and the From field's addresses: the
 * mailbox's decide first, and on one level a block wins. An allowed sender is accepted into the Inbox whatever its
 * score, but GTUBE and a DMARC p=reject failure still apply to it. A blocked one is refused (or, when other recipients
 * take the message, held in quarantine for this one).
 *
 * The rules must mirror mailserver/internal/spam (ValidListEntry, MaxListEntries): mk-mail checks them again and
 * treats an answer it refuses as the control plane being away.
 */
final class SenderRuleService
{
    public const string PREFIX = 'srl';
    public const int MAX_PER_TENANT = 200;
    public const int MAX_SENDER = 254;
    public const array ACTIONS = ['allow', 'block'];

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly MailboxRepository $mailboxes,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
    ) {
    }

    /**
     * The tenant's rules, newest first: all of them, or with a mailbox only that mailbox's.
     *
     * @return list<array<string, mixed>>
     */
    public function list(Actor $actor, string $tenantPublicId, ?string $mailboxPublicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SPAM_READ);
        $where = 'r.tenant_id = ?';
        $params = [$tenant->id];
        if ($mailboxPublicId !== null) {
            $mailbox = $this->mailboxes->find($mailboxPublicId, $tenant->id) ?? throw Failure::notFound('mailbox');
            $where .= ' AND r.mailbox_id = ?';
            $params[] = $mailbox->id;
        }
        return array_map(
            static fn (array $r): array => self::toApi($r, $tenant->publicId),
            $this->db->rows(self::SELECT . " WHERE $where ORDER BY r.id DESC", $params),
        );
    }

    /**
     * Adds a rule. A sender already on the same level is a conflict (409 exists), whether allowed or blocked there:
     * delete that rule first to change it.
     *
     * @param array<string, mixed> $input
     * @return array<string, mixed>
     */
    public function create(Actor $actor, string $tenantPublicId, array $input): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SPAM_WRITE);
        $fields = (new Fields($input))->only(['sender', 'action', 'mailbox_id'])->enum('action', 'Action', self::ACTIONS, true);
        $sender = $input['sender'] ?? null;
        if (!array_key_exists('sender', $input)) {
            $fields->error('sender', 'required', 'Sender is required.');
        } elseif (!is_string($sender) || ($sender = self::normalise($sender)) === null) {
            $fields->error('sender', 'format', 'Sender is an address (someone@example.com) or a domain (example.com), at most ' . self::MAX_SENDER . ' characters, without spaces, quotes, brackets, slashes, commas or semicolons.');
        }
        $mailboxId = $input['mailbox_id'] ?? null;
        if ($mailboxId !== null && !is_string($mailboxId)) {
            $fields->error('mailbox_id', 'type', 'mailbox_id is a mailbox id or null.');
        }
        $clean = $fields->done();
        $mailbox = null;
        if (is_string($mailboxId)) {
            $mailbox = $this->mailboxes->find($mailboxId, $tenant->id) ?? throw Failure::field('/mailbox_id', 'not_found', 'There is no such mailbox in this tenant.');
            if ($mailbox->isDeleted()) {
                throw Failure::conflict('deleted', 'This mailbox is deleted. Restore it before adding rules for it.');
            }
        }
        /** @var string $sender */
        return $this->db->transaction(function () use ($actor, $tenant, $mailbox, $sender, $clean): array {
            $this->db->row('SELECT id FROM tenants WHERE id = ? FOR UPDATE', [$tenant->id]); // the count below holds
            if ((int) $this->db->value('SELECT COUNT(*) FROM mail_sender_rules WHERE tenant_id = ?', [$tenant->id]) >= self::MAX_PER_TENANT) {
                throw Failure::conflict('limit_reached', 'A tenant has at most ' . self::MAX_PER_TENANT . ' allow and block rules in all. Delete one first.');
            }
            if ($this->find($tenant->id, $mailbox?->id, $sender) !== null) {
                throw Failure::conflict('exists', 'This sender already has a rule here. Delete it first to change it.');
            }
            $publicId = $this->insert($actor, $tenant->id, $mailbox?->id, (string) $clean['action'], $sender);
            $this->audit->record($actor, $tenant->id, 'sender_rule.created', 'sender_rule', $publicId, [
                'action' => $clean['action'], 'mailbox' => $mailbox?->publicId,
            ]);
            return $this->get($tenant, $publicId) ?? throw new \LogicException('The new rule is not found.');
        });
    }

    public function delete(Actor $actor, string $tenantPublicId, string $publicId): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SPAM_WRITE);
        $this->db->transaction(function () use ($actor, $tenant, $publicId): void {
            $row = $this->db->row(self::SELECT . ' WHERE r.tenant_id = ? AND r.public_id = ? FOR UPDATE', [$tenant->id, $publicId])
                ?? throw Failure::notFound('sender rule');
            $this->db->execute('DELETE FROM mail_sender_rules WHERE id = ?', [(int) $row['id']]);
            $this->audit->record($actor, $tenant->id, 'sender_rule.deleted', 'sender_rule', $publicId, [
                'action' => (string) $row['action'], 'mailbox' => $row['mailbox_public_id'],
            ]);
        });
    }

    /**
     * Allows a sender for one mailbox, as a quarantine release that asks for it does (inside the caller's
     * transaction): a block of that sender on the mailbox's level becomes an allow; one already allowed stays. Over the
     * cap it is not added, and says so. Returns the rule's id, or null when the cap is reached.
     */
    public function allowForMailbox(Actor $actor, int $tenantId, int $mailboxId, string $sender): ?string
    {
        $sender = self::normalise($sender) ?? throw Failure::conflict('sender_unknown', 'The sender of this message is not one an allow rule can name.');
        $existing = $this->find($tenantId, $mailboxId, $sender);
        if ($existing !== null) {
            if ($existing['action'] !== 'allow') {
                $this->db->execute("UPDATE mail_sender_rules SET action = 'allow' WHERE id = ?", [(int) $existing['id']]);
                $this->audit->record($actor, $tenantId, 'sender_rule.changed', 'sender_rule', (string) $existing['public_id'], ['action' => 'allow', 'before' => 'block']);
            }
            return (string) $existing['public_id'];
        }
        if ((int) $this->db->value('SELECT COUNT(*) FROM mail_sender_rules WHERE tenant_id = ?', [$tenantId]) >= self::MAX_PER_TENANT) {
            return null;
        }
        $publicId = $this->insert($actor, $tenantId, $mailboxId, 'allow', $sender);
        $this->audit->record($actor, $tenantId, 'sender_rule.created', 'sender_rule', $publicId, [
            'action' => 'allow', 'mailbox' => $this->db->value('SELECT public_id FROM mailboxes WHERE id = ?', [$mailboxId]), 'via' => 'quarantine.release',
        ]);
        return $publicId;
    }

    /**
     * The rules mk-mail gets with a mailbox (the recipients and auth answers): the mailbox's and its tenant's, each
     * split into allow and block, in a stable order.
     *
     * @return array{mailbox: array{allow: list<string>, block: list<string>}, tenant: array{allow: list<string>, block: list<string>}}
     */
    public static function forMailbox(Connection $db, int $tenantId, int $mailboxId): array
    {
        $out = ['mailbox' => ['allow' => [], 'block' => []], 'tenant' => ['allow' => [], 'block' => []]];
        $rows = $db->rows(
            'SELECT mailbox_id, action, sender FROM mail_sender_rules WHERE tenant_id = ? AND (mailbox_id IS NULL OR mailbox_id = ?) ORDER BY sender',
            [$tenantId, $mailboxId],
        );
        foreach ($rows as $r) {
            $level = $r['mailbox_id'] === null ? 'tenant' : 'mailbox';
            $action = $r['action'] === 'block' ? 'block' : 'allow';
            $out[$level][$action][] = (string) $r['sender'];
        }
        return $out;
    }

    /**
     * A sender as a rule keeps it: trimmed and in lower case, an address or a domain as mailserver/internal/spam's
     * ValidListEntry takes it, or null when it is not one.
     */
    public static function normalise(string $sender): ?string
    {
        $s = strtolower(trim($sender));
        // a subset of what mk-mail takes: letters, digits and the characters an address's local part has
        if ($s === '' || strlen($s) > self::MAX_SENDER || preg_match('~^[a-z0-9.@!#$%&\'*+=?^_`{|}\~-]+$~', $s) !== 1) {
            return null;
        }
        $domain = $s;
        if (str_contains($s, '@')) {
            if (substr_count($s, '@') !== 1 || str_starts_with($s, '@')) {
                return null;
            }
            $domain = substr($s, strpos($s, '@') + 1);
        }
        if (!str_contains($domain, '.') || str_starts_with($domain, '.') || str_ends_with($domain, '.') || str_contains($domain, '..')) {
            return null;
        }
        return $s;
    }

    private const string SELECT = 'SELECT r.id, r.public_id, r.action, r.sender, r.created_at, r.created_by_label, m.public_id AS mailbox_public_id'
        . ' FROM mail_sender_rules r LEFT JOIN mailboxes m ON m.id = r.mailbox_id';

    /** @return array<string, mixed>|null */
    private function find(int $tenantId, ?int $mailboxId, string $sender): ?array
    {
        return $this->db->row(
            'SELECT id, public_id, action FROM mail_sender_rules WHERE tenant_id = ? AND mailbox_key = ? AND sender = ? FOR UPDATE',
            [$tenantId, $mailboxId ?? 0, $sender],
        );
    }

    private function insert(Actor $actor, int $tenantId, ?int $mailboxId, string $action, string $sender): string
    {
        $publicId = Ids::make(self::PREFIX, $this->clock->now());
        $this->db->insert('mail_sender_rules', [
            'public_id' => $publicId, 'tenant_id' => $tenantId, 'mailbox_id' => $mailboxId, 'action' => $action, 'sender' => $sender,
            'created_at' => $this->db->now(), 'created_by_label' => $actor->labelIn($tenantId),
        ]);
        return $publicId;
    }

    /** @return array<string, mixed>|null */
    private function get(Tenant $tenant, string $publicId): ?array
    {
        $row = $this->db->row(self::SELECT . ' WHERE r.tenant_id = ? AND r.public_id = ?', [$tenant->id, $publicId]);
        return $row === null ? null : self::toApi($row, $tenant->publicId);
    }

    /**
     * @param array<string, mixed> $r
     * @return array<string, mixed>
     */
    private static function toApi(array $r, string $tenantPublicId): array
    {
        return [
            'id' => (string) $r['public_id'],
            'object' => 'sender_rule',
            'tenant_id' => $tenantPublicId,
            'mailbox_id' => $r['mailbox_public_id'] === null ? null : (string) $r['mailbox_public_id'],
            'sender' => (string) $r['sender'],
            'action' => (string) $r['action'],
            'created_at' => Time::api((string) $r['created_at']),
            'created_by' => (string) $r['created_by_label'],
        ];
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }
}
