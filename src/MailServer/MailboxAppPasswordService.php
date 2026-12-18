<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Auth\InitialPassword;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Fields;
use Mailkern\Kernel\Ids;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * The app passwords of a mailbox (M5.2, docs/MAILSERVER.md sections 1 and 5): list, create and revoke.
 *
 * An app password is made here, never chosen: 20 characters from the CSPRNG in five groups of four (InitialPassword's
 * form, about 117 bits). It is shown once, in the answer that created it, and kept only as an Argon2id hash; its
 * first group, the selector, is kept in clear and is unique within the mailbox, so a login checks one hash
 * (MailDirectory::authenticate). It logs in wherever the mailbox's own password does: the same protocols, the same
 * pause, the same suspended tenant. Changing the mailbox's password does not revoke app passwords; revoking one
 * deletes it, and mk-mail forgets a cached login within 5 minutes.
 *
 * At most 10 a mailbox, each with a name of 1 to 100 characters that says which device or app has it.
 */
final class MailboxAppPasswordService
{
    public const string PREFIX = 'map';
    public const int MAX_PER_MAILBOX = 10;

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly MailboxRepository $mailboxes,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
    ) {
    }

    /** @return list<MailboxAppPassword> newest first */
    public function list(Actor $actor, string $tenantPublicId, string $mailboxPublicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_READ);
        $mailbox = $this->mailboxes->find($mailboxPublicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        return $this->of($mailbox);
    }

    /** @return list<MailboxAppPassword> newest first */
    public function of(MailboxRecord $mailbox): array
    {
        $rows = $this->db->rows(
            'SELECT a.id, a.public_id, a.name, a.last_used_at, a.created_at, a.created_by_label, m.public_id AS mailbox_public_id'
            . ' FROM mailbox_app_passwords a JOIN mailboxes m ON m.id = a.mailbox_id WHERE a.mailbox_id = ? ORDER BY a.id DESC',
            [$mailbox->id],
        );
        return array_map(static fn (array $row): MailboxAppPassword => MailboxAppPassword::fromRow($row), $rows);
    }

    /**
     * Make an app password. The answer is the only place the password ever is.
     *
     * @param array<string, mixed> $input
     * @return array{app_password: MailboxAppPassword, password: string}
     */
    public function create(Actor $actor, string $tenantPublicId, string $mailboxPublicId, array $input): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_WRITE);
        $found = $this->mailboxes->find($mailboxPublicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        return $this->make($actor, $tenant->id, $found, $input);
    }

    /**
     * The mailbox's own app passwords for its owner, signed in through a browser (#687): $owner is Actor::mailbox. The
     * owner reaches only this mailbox, so no tenant scope is asked.
     *
     * @return list<MailboxAppPassword> newest first
     */
    public function listAsOwner(int $mailboxId): array
    {
        $mailbox = $this->mailboxes->lock($mailboxId) ?? throw Failure::notFound('mailbox');
        return $this->of($mailbox);
    }

    /**
     * Make an app password for the mailbox's owner (#687). The answer is the only place the password ever is.
     *
     * @param array<string, mixed> $input
     * @return array{app_password: MailboxAppPassword, password: string}
     */
    public function createAsOwner(Actor $owner, int $mailboxId, array $input): array
    {
        $found = $this->mailboxes->lock($mailboxId) ?? throw Failure::notFound('mailbox');
        return $this->make($owner, $found->tenantId, $found, $input);
    }

    /** Revoke one of the mailbox's app passwords for its owner (#687). */
    public function deleteAsOwner(Actor $owner, int $mailboxId, string $publicId): void
    {
        $mailbox = $this->mailboxes->lock($mailboxId) ?? throw Failure::notFound('mailbox');
        $this->revoke($owner, $mailbox->tenantId, $mailbox, $publicId);
    }

    /**
     * @param array<string, mixed> $input
     * @return array{app_password: MailboxAppPassword, password: string}
     */
    private function make(Actor $actor, int $tenantId, MailboxRecord $found, array $input): array
    {
        $clean = (new Fields($input))->only(['name'])->text('name', 'Name', 1, 100, true)->done();
        $password = InitialPassword::generate();
        $hash = InitialPassword::hash($password);
        $created = $this->db->transaction(function () use ($actor, $tenantId, $found, $clean, $password, $hash): MailboxAppPassword {
            $mailbox = $this->mailboxes->lock($found->id) ?? throw Failure::notFound('mailbox');
            if ($mailbox->isDeleted()) {
                throw Failure::conflict('deleted', 'This mailbox is deleted. Restore it before adding app passwords.');
            }
            $selectors = array_map('strval', $this->db->column('SELECT selector FROM mailbox_app_passwords WHERE mailbox_id = ?', [$mailbox->id]));
            if (count($selectors) >= self::MAX_PER_MAILBOX) {
                throw Failure::conflict('limit_reached', 'A mailbox has at most ' . self::MAX_PER_MAILBOX . ' app passwords. Revoke one first.');
            }
            // One selector in about ten million: a clash with the mailbox's others is rare, and the password is then made again.
            while (in_array(substr($password, 0, 4), $selectors, true)) {
                $password = InitialPassword::generate();
                $hash = InitialPassword::hash($password);
            }
            $publicId = Ids::make(self::PREFIX, $this->clock->now());
            $id = $this->db->insert('mailbox_app_passwords', [
                'public_id' => $publicId, 'tenant_id' => $tenantId, 'mailbox_id' => $mailbox->id, 'name' => $clean['name'],
                'selector' => substr($password, 0, 4), 'password_hash' => $hash, 'created_at' => $this->db->now(),
                'created_by_label' => $actor->labelIn($tenantId),
            ]);
            $this->audit->record($actor, $tenantId, 'mailbox.app_password_created', 'mailbox', $mailbox->publicId, ['app_password' => $publicId, 'name' => $clean['name']]);
            return $this->find($mailbox->id, $id) ?? throw new \LogicException('The new app password is not found.');
        });
        return ['app_password' => $created, 'password' => $password];
    }

    /** Revoke an app password: the row goes; a login with it fails from then on (mk-mail's cache: within 5 minutes). */
    public function delete(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $publicId): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_WRITE);
        $mailbox = $this->mailboxes->find($mailboxPublicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        $this->revoke($actor, $tenant->id, $mailbox, $publicId);
    }

    private function revoke(Actor $actor, int $tenantId, MailboxRecord $mailbox, string $publicId): void
    {
        $this->db->transaction(function () use ($actor, $tenantId, $mailbox, $publicId): void {
            $row = $this->db->row('SELECT id, name FROM mailbox_app_passwords WHERE public_id = ? AND mailbox_id = ? FOR UPDATE', [$publicId, $mailbox->id])
                ?? throw Failure::notFound('app_password');
            $this->db->execute('DELETE FROM mailbox_app_passwords WHERE id = ?', [(int) $row['id']]);
            $this->audit->record($actor, $tenantId, 'mailbox.app_password_revoked', 'mailbox', $mailbox->publicId, ['app_password' => $publicId, 'name' => (string) $row['name']]);
        });
    }

    /**
     * Revoke every app password of the mailbox at once (M5.3; docs/MAILSERVER.md section 6: a mailbox thought misused
     * is cut off in one action). Allowed on a deleted mailbox too. Returns how many went; none is an answer too. The
     * mailbox's own password stays: change it with mailboxes.update.
     */
    public function deleteAll(Actor $actor, string $tenantPublicId, string $mailboxPublicId): int
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_WRITE);
        $mailbox = $this->mailboxes->find($mailboxPublicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        return $this->db->transaction(function () use ($actor, $tenant, $mailbox): int {
            $rows = $this->db->rows('SELECT id, public_id, name FROM mailbox_app_passwords WHERE mailbox_id = ? ORDER BY id FOR UPDATE', [$mailbox->id]);
            if ($rows === []) {
                return 0;
            }
            $this->db->execute('DELETE FROM mailbox_app_passwords WHERE mailbox_id = ?', [$mailbox->id]);
            $this->audit->record($actor, $tenant->id, 'mailbox.app_passwords_revoked', 'mailbox', $mailbox->publicId, [
                'app_passwords' => array_map(static fn (array $r): array => ['id' => (string) $r['public_id'], 'name' => (string) $r['name']], $rows),
            ]);
            return count($rows);
        });
    }

    private function find(int $mailboxId, int $id): ?MailboxAppPassword
    {
        $row = $this->db->row(
            'SELECT a.id, a.public_id, a.name, a.last_used_at, a.created_at, a.created_by_label, m.public_id AS mailbox_public_id'
            . ' FROM mailbox_app_passwords a JOIN mailboxes m ON m.id = a.mailbox_id WHERE a.mailbox_id = ? AND a.id = ?',
            [$mailboxId, $id],
        );
        return $row === null ? null : MailboxAppPassword::fromRow($row);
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
