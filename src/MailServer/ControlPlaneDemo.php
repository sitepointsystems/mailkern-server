<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Domains\Dns\DnsResolver;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\MailServer\Import\MailboxImport;
use Mailkern\MailServer\Import\MailboxImportRepository;
use Mailkern\MailServer\Import\MailboxImportService;
use Mailkern\MailServer\Import\MailImportSources;
use Mailkern\Memberships\MembershipService;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Role;

/**
 * The control-plane demo (#1490, php bin/mailkern demo:control-plane-seed): a fictional company, Brightlane, with the
 * data the marketing screenshots of the control plane show. Everything in it is made up:
 *
 * - three mail domains under .example (RFC 2606, never real): one whose DNS check found every record, one that is
 *   missing its DMARC record, and one not checked yet. The checks run against DemoZone, never the network;
 * - mailboxes on them, made by DemoSetup; their passwords are generated and thrown away, never shown;
 * - four members, one of each role and a second member, with fictional names; no initial password is shown;
 * - a litigation hold on one mailbox, placed by the owner;
 * - a finished Microsoft 365 import that included the Online Archive, and one still running. Their rows are written
 *   directly, as if the import engine had reported them: no sign-in is started and Microsoft is never called;
 * - the audit log of all of it, written by the same services as the API, with the owner as the actor.
 *
 * It only ever touches the tenant named Brightlane and .example domains. Running it again changes nothing that exists.
 */
final class ControlPlaneDemo
{
    public const string TENANT = 'Brightlane';
    public const string DOMAIN = 'brightlane.example';
    public const string STUDIO = 'brightlane-studio.example';
    public const string LABS = 'brightlane-labs.example';
    /** The documentation address range (RFC 5737), so no real address is in the audit log. */
    public const string OWNER_IP = '203.0.113.24';

    /** @var list<string> on brightlane.example; maya and sam are the webmail demo's own mailboxes */
    public const array MAILBOXES = ['maya', 'sam', 'jonas', 'lea', 'hello', 'support', 'billing', 'invoices'];
    /** @var list<string> on brightlane-studio.example */
    public const array STUDIO_MAILBOXES = ['studio', 'press'];
    /** @var list<array{0: string, 1: string, 2: string}> address, name, role */
    public const array MEMBERS = [
        ['maya@brightlane.example', 'Maya Ellis', Role::OWNER],
        ['sam@brightlane.example', 'Sam Reyes', Role::MEMBER],
        ['jonas@brightlane.example', 'Jonas Berg', Role::MEMBER],
        ['lea@brightlane.example', 'Lea Moreau', Role::VIEWER],
    ];
    public const string HELD = 'billing@brightlane.example';
    public const string HOLD_REASON = 'Supplier contract dispute, matter BL-2026-014';

    /**
     * @param \Closure(DnsResolver): MailDomainService $domainsWith the mail domain service, answering DNS from the zone given
     */
    public function __construct(
        private readonly Connection $db,
        private readonly DemoSetup $setup,
        private readonly MailboxService $mailboxes,
        private readonly MailboxRepository $mailboxRows,
        private readonly MailDomainRepository $domainRows,
        private readonly MembershipService $members,
        private readonly MailboxImportRepository $imports,
        private readonly AuditLog $audit,
        private readonly \Closure $domainsWith,
    ) {
    }

    /**
     * @return array{tenant: string, domains: array<string, string>, mailboxes: int, members: list<string>, hold: string, imports: list<string>}
     */
    public function run(): array
    {
        $existing = $this->db->column("SELECT d.domain FROM mail_domains d JOIN tenants t ON t.id = d.tenant_id WHERE t.name = ? AND t.parent_tenant_id IS NULL AND t.deleted_at IS NULL AND d.deleted_at IS NULL", [self::TENANT]);
        foreach ($existing as $domain) {
            if (!str_ends_with((string) $domain, '.example')) {
                throw Failure::conflict('not_a_demo_tenant', 'The tenant ' . self::TENANT . ' has a mail domain outside .example, so it is not the demo tenant. Nothing was changed.');
            }
        }

        // The tenant, the main domain and its mailboxes; new passwords are dropped here and never shown.
        $made = $this->setup->run(self::DOMAIN, self::TENANT, self::MAILBOXES);
        $tenantPublicId = $made['tenant']['id'];
        $tenantId = (int) $this->db->value('SELECT id FROM tenants WHERE public_id = ?', [$tenantPublicId]);

        $memberNames = [];
        $ownerActor = null;
        foreach (self::MEMBERS as [$email, $name, $role]) {
            $row = $this->db->row('SELECT m.public_id, u.id AS user_id, u.public_id AS user_public_id FROM memberships m JOIN users u ON u.id = m.user_id WHERE m.tenant_id = ? AND u.email = ? AND m.deleted_at IS NULL', [$tenantId, $email]);
            if ($row === null) {
                $membership = $this->members->add(Actor::system(), $tenantPublicId, ['email' => $email, 'name' => $name, 'role' => $role])->membership;
                $row = ['public_id' => $membership->publicId, 'user_id' => $membership->userId, 'user_public_id' => $membership->userPublicId];
            }
            $memberNames[] = "$name ($role)";
            if ($role === Role::OWNER && $ownerActor === null) {
                $ownerActor = Actor::user((int) $row['user_id'], (string) $row['user_public_id'], $email, false, self::OWNER_IP, [
                    $tenantId => ['membership_id' => (string) $row['public_id'], 'public_id' => $tenantPublicId, 'name' => self::TENANT, 'role' => Role::OWNER],
                ]);
            }
        }
        $owner = $ownerActor ?? throw new \LogicException('The demo has an owner.');

        // The other two domains, added by the owner; the studio gets two mailboxes of its own.
        $plain = ($this->domainsWith)(new DemoZone());
        foreach ([self::STUDIO, self::LABS] as $name) {
            if ($this->domainRows->liveByName($tenantId, $name) === null) {
                $plain->create($owner, $tenantPublicId, ['domain' => $name]);
            }
        }
        foreach (self::STUDIO_MAILBOXES as $local) {
            if ($this->mailboxRows->liveByAddress($tenantId, $local . '@' . self::STUDIO) === null) {
                $this->mailboxes->create($owner, $tenantPublicId, ['address' => $local . '@' . self::STUDIO, 'password' => bin2hex(random_bytes(16))]);
            }
        }

        // DNS: the main domain publishes everything, the studio forgot its DMARC record, the labs domain is not checked.
        $states = [];
        foreach ([self::DOMAIN => [], self::STUDIO => ['dmarc']] as $name => $leaveOut) {
            $domain = $this->domainRows->liveByName($tenantId, $name) ?? throw new \LogicException("The demo domain $name exists.");
            if ($domain->dnsStatus === 'unchecked') {
                // The first check makes the DKIM keys, so the zone is filled from what the domain asks for after it.
                $plain->check($owner, $tenantPublicId, $domain->publicId);
                $domain = $this->domainRows->liveByName($tenantId, $name) ?? $domain;
                $zone = (new DemoZone())->publish([...$plain->dnsRecords($domain), ...$plain->dkimRecords($domain)], $leaveOut);
                ($this->domainsWith)($zone)->check($owner, $tenantPublicId, $domain->publicId);
            }
            $states[$name] = ($this->domainRows->liveByName($tenantId, $name) ?? $domain)->dnsStatus;
        }
        $states[self::LABS] = ($this->domainRows->liveByName($tenantId, self::LABS) ?? throw new \LogicException('The labs domain exists.'))->dnsStatus;

        // The litigation hold, placed by the owner.
        $held = $this->mailboxRows->liveByAddress($tenantId, self::HELD) ?? throw new \LogicException('The held mailbox exists.');
        if ($held->holdAt === null) {
            $this->mailboxes->update($owner, $tenantPublicId, $held->publicId, $held->version, ['litigation_hold' => ['on' => true, 'reason' => self::HOLD_REASON]]);
        }

        // The Microsoft 365 imports: maya's is finished and included the Online Archive, sam's is running.
        $imports = [];
        foreach ([
            ['maya@' . self::DOMAIN, MailboxImport::FINISHED, true, 14, 14, 18432, 6210, 2_871_000_000],
            ['sam@' . self::DOMAIN, MailboxImport::RUNNING, false, 22, 9, 4120, 0, 512_000_000],
        ] as [$address, $state, $archive, $foldersTotal, $foldersDone, $messages, $archived, $bytes]) {
            $mailbox = $this->mailboxRows->liveByAddress($tenantId, $address) ?? throw new \LogicException("The demo mailbox $address exists.");
            $imports[] = "$address ($state)";
            if ((int) $this->db->value('SELECT COUNT(*) FROM mailbox_imports WHERE mailbox_id = ?', [$mailbox->id]) > 0) {
                continue;
            }
            $publicId = Ids::make(MailboxImportService::PREFIX);
            $now = $this->db->now();
            $this->imports->insert([
                'public_id' => $publicId,
                'tenant_id' => $tenantId,
                'mailbox_id' => $mailbox->id,
                'source' => MailImportSources::MICROSOFT_365,
                'include_archive' => $archive ? 1 : 0,
                'state' => $state,
                'source_account' => $address,
                'folders_total' => $foldersTotal,
                'folders_done' => $foldersDone,
                'messages_imported' => $messages,
                'archive_messages_imported' => $archived,
                'bytes_imported' => $bytes,
                'created_at' => $now,
                'created_by_label' => $owner->labelIn($tenantId),
                'updated_at' => $now,
                'signed_in_at' => $now,
                'ended_at' => $state === MailboxImport::FINISHED ? $now : null,
            ]);
            $this->audit->record($owner, $tenantId, 'mailbox.import_created', 'mailbox', $mailbox->publicId, ['import' => $publicId, 'source' => MailImportSources::MICROSOFT_365] + ($archive ? ['include_archive' => true] : []));
            if ($state === MailboxImport::FINISHED) {
                $this->audit->record(Actor::system(), $tenantId, 'mailbox.import_finished', 'mailbox', $mailbox->publicId, ['import' => $publicId, 'messages' => $messages, 'errors' => 0, 'include_archive' => true, 'archive_messages' => $archived]);
            }
        }

        return [
            'tenant' => $tenantPublicId,
            'domains' => $states,
            'mailboxes' => (int) $this->db->value('SELECT COUNT(*) FROM mailboxes WHERE tenant_id = ? AND deleted_at IS NULL', [$tenantId]),
            'members' => $memberNames,
            'hold' => self::HELD,
            'imports' => $imports,
        ];
    }
}
