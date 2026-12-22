<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\MailServer\MailChangeRecorder;
use Mailkern\MailServer\MailChanges;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Every change mk-mail caches an answer about writes its row of the change feed (work item #1548, slice S2), in the
 * transaction of the change: each operation once, with exactly its rows; a rolled-back one leaves none; and a guard
 * that every audit action of the mail services is either mapped to a kind or said to be "not cached".
 */
final class MailChangesRecordedTest extends AppTestCase
{
    private const string MAILBOX_PASSWORD = 'mailkern-first-password';

    private Actor $actor;
    private string $tenant;
    private int $tenantId;
    private string $tenantStore;
    private string $mailbox;
    private string $mailboxStore;
    private string $domain;

    protected function setUp(): void
    {
        parent::setUp();
        $this->actor = $this->operatorActor();
        $tenant = $this->tenant('Feed Co');
        $this->tenant = $tenant->publicId;
        $this->tenantId = $tenant->id;
        $this->domain = $this->services->mailDomainService()->create($this->actor, $this->tenant, ['domain' => 'mail.example.com'])->publicId;
        $this->mailbox = $this->services->mailboxService()->create($this->actor, $this->tenant, ['address' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD])->publicId;
        $this->tenantStore = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]);
        $this->mailboxStore = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$this->mailbox]);
        $this->db->execute('DELETE FROM mail_changes WHERE id > ?', [0]);
    }

    /**
     * The rows written since the last call, without their ids: [kind, tenant, mailbox, domain, address], where the
     * test's own tenant and mailbox read T and M.
     *
     * @return list<list<?string>>
     */
    private function rows(): array
    {
        $rows = [];
        foreach ($this->db->rows('SELECT kind, tenant_store_id, mailbox_store_id, domain, address FROM mail_changes ORDER BY id') as $r) {
            $rows[] = [
                (string) $r['kind'],
                $r['tenant_store_id'] === $this->tenantStore ? 'T' : (string) $r['tenant_store_id'],
                $r['mailbox_store_id'] === null ? null : ($r['mailbox_store_id'] === $this->mailboxStore ? 'M' : 'other'),
                $r['domain'] === null ? null : (string) $r['domain'],
                $r['address'] === null ? null : (string) $r['address'],
            ];
        }
        $this->db->execute('DELETE FROM mail_changes WHERE id > ?', [0]);
        return $rows;
    }

    private function version(): int
    {
        return $this->services->mailboxService()->get($this->actor, $this->tenant, $this->mailbox)->version;
    }

    public function testAMailboxCreatedNamesItsAddressAndAliases(): void
    {
        $this->services->mailboxService()->create($this->actor, $this->tenant, ['address' => 'two@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'aliases' => ['Sales@mail.example.com']]);
        self::assertSame([
            ['mailbox.created', 'T', 'other', null, 'two@mail.example.com'],
            ['alias.added', 'T', 'other', null, 'sales@mail.example.com'],
        ], $this->rows());
    }

    public function testEachMailboxChangeRecordsItsKind(): void
    {
        $mailboxes = $this->services->mailboxService();
        foreach ([
            [['password' => 'a-new-password-for-the-feed'], [['mailbox.credentials', 'T', 'M', null, null]]],
            [['state' => 'paused'], [['mailbox.access', 'T', 'M', null, null]]],
            [['protocols' => ['imap']], [['mailbox.access', 'T', 'M', null, null]]],
            [['quota' => ['bytes' => 1048576]], [['mailbox.changed', 'T', 'M', null, null]]],
            [['send_limits' => ['per_hour' => 10, 'per_day' => 20]], [['mailbox.changed', 'T', 'M', null, null]]],
            [['aliases' => ['team@mail.example.com']], [['mailbox.changed', 'T', 'M', null, null], ['alias.added', 'T', 'M', null, 'team@mail.example.com']]],
            [['aliases' => []], [['mailbox.changed', 'T', 'M', null, null]]],
            // nothing changed: no row
            [['state' => 'paused'], []],
            // a litigation hold is not cached
            [['litigation_hold' => ['on' => true, 'reason' => 'Matter 1']], []],
            // the sending pause is the control plane's at each outbound call
            [['sending_paused' => true], []],
        ] as [$input, $want]) {
            $mailboxes->update($this->actor, $this->tenant, $this->mailbox, $this->version(), $input);
            self::assertSame($want, $this->rows(), json_encode($input));
        }
        $mailboxes->delete($this->actor, $this->tenant, $this->mailbox);
        self::assertSame([['mailbox.deleted', 'T', 'M', null, null]], $this->rows());
        $mailboxes->restore($this->actor, $this->tenant, $this->mailbox);
        self::assertSame([['mailbox.restored', 'T', 'M', null, null]], $this->rows());
    }

    public function testRevokingAppPasswordsIsACredentialsChange(): void
    {
        $apps = $this->services->mailboxAppPasswordService();
        $one = $apps->create($this->actor, $this->tenant, $this->mailbox, ['name' => 'Phone'])['app_password'];
        $apps->create($this->actor, $this->tenant, $this->mailbox, ['name' => 'Laptop']);
        self::assertSame([], $this->rows(), 'a new app password changes nothing mk-mail caches');
        $apps->delete($this->actor, $this->tenant, $this->mailbox, $one->publicId);
        self::assertSame([['mailbox.credentials', 'T', 'M', null, null]], $this->rows());
        $apps->deleteAll($this->actor, $this->tenant, $this->mailbox);
        self::assertSame([['mailbox.credentials', 'T', 'M', null, null]], $this->rows());
    }

    public function testDomainAndDkimChanges(): void
    {
        $domains = $this->services->mailDomainService();
        $version = $domains->get($this->actor, $this->tenant, $this->domain)->version;
        $domains->update($this->actor, $this->tenant, $this->domain, $version, ['inbound_enabled' => false]);
        self::assertSame([['domain.changed', 'T', null, 'mail.example.com', null]], $this->rows());
        $domains->rotateDkim($this->actor, $this->tenant, $this->domain);
        self::assertSame([['dkim.changed', 'T', null, 'mail.example.com', null]], $this->rows());
        $other = $domains->create($this->actor, $this->tenant, ['domain' => 'other.example.com'])->publicId;
        self::assertSame([['domain.changed', 'T', null, 'other.example.com', null]], $this->rows());
        $domains->delete($this->actor, $this->tenant, $other);
        self::assertSame([['domain.changed', 'T', null, 'other.example.com', null]], $this->rows());
        $domains->restore($this->actor, $this->tenant, $other);
        self::assertSame([['domain.changed', 'T', null, 'other.example.com', null]], $this->rows());
    }

    public function testTenantChangesReachItsChildren(): void
    {
        $tenants = $this->services->tenantService();
        $child = $tenants->createChild($this->actor, $this->tenant, ['name' => 'Child One']);
        self::assertSame([], $this->rows(), 'a new tenant has nothing cached');
        $this->services->mailDomainService()->create($this->actor, $child->publicId, ['domain' => 'child.example.com']);
        $childStore = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$child->id]);
        $this->rows();
        $tenants->update($this->actor, $this->tenant, $tenants->get($this->actor, $this->tenant)->version, ['status' => 'suspended']);
        self::assertSame([['tenant.changed', 'T', null, null, null], ['tenant.changed', $childStore, null, null, null]], $this->rows());
        $tenants->updateChild($this->actor, $this->tenant, $child->publicId, $tenants->getChild($this->actor, $this->tenant, $child->publicId)->version, ['name' => 'Child Two']);
        self::assertSame([['tenant.changed', $childStore, null, null, null]], $this->rows(), 'a child\'s change is its own');
        $tenants->delete($this->actor, $this->tenant);
        self::assertSame([['tenant.changed', 'T', null, null, null], ['tenant.changed', $childStore, null, null, null]], $this->rows());
    }

    public function testSpamPolicyAndSenderRules(): void
    {
        $spam = $this->services->spamPolicyService();
        $spam->update($this->actor, $this->tenant, 0, ['tag' => 4.0]);
        self::assertSame([['tenant.changed', 'T', null, null, null]], $this->rows());
        $rules = $this->services->senderRuleService();
        $tenantRule = $rules->create($this->actor, $this->tenant, ['sender' => 'bulk.example', 'action' => 'block']);
        self::assertSame([['tenant.changed', 'T', null, null, null]], $this->rows());
        $mailboxRule = $rules->create($this->actor, $this->tenant, ['sender' => 'news.example', 'action' => 'block', 'mailbox_id' => $this->mailbox]);
        self::assertSame([['mailbox.changed', 'T', 'M', null, null]], $this->rows());
        $rules->delete($this->actor, $this->tenant, (string) $mailboxRule['id']);
        self::assertSame([['mailbox.changed', 'T', 'M', null, null]], $this->rows());
        $rules->delete($this->actor, $this->tenant, (string) $tenantRule['id']);
        self::assertSame([['tenant.changed', 'T', null, null, null]], $this->rows());
        // a release that allows the sender turns a block on the mailbox into an allow: sender_rule.changed
        $rules->create($this->actor, $this->tenant, ['sender' => 'list.example', 'action' => 'block', 'mailbox_id' => $this->mailbox]);
        $this->rows();
        $mailboxId = (int) $this->db->value('SELECT id FROM mailboxes WHERE public_id = ?', [$this->mailbox]);
        $this->db->transaction(fn () => $rules->allowForMailbox($this->actor, $this->tenantId, $mailboxId, 'list.example'));
        self::assertSame([['mailbox.changed', 'T', 'M', null, null]], $this->rows());
    }

    public function testSharedMailboxesChangeTheSharing(): void
    {
        $shared = $this->services->sharedMailboxService();
        $team = $shared->create($this->actor, $this->tenant, ['address' => 'team@mail.example.com']);
        self::assertSame([['mailbox.created', 'T', 'other', null, 'team@mail.example.com'], ['sharing.changed', 'T', null, null, null]], $this->rows());
        $shared->addMember($this->actor, $this->tenant, $team->publicId, 'one@mail.example.com');
        self::assertSame([['sharing.changed', 'T', null, null, null]], $this->rows());
        $shared->removeMember($this->actor, $this->tenant, $team->publicId, 'one@mail.example.com');
        self::assertSame([['sharing.changed', 'T', null, null, null]], $this->rows());
        $shared->delete($this->actor, $this->tenant, $team->publicId);
        self::assertSame([['mailbox.deleted', 'T', 'other', null, null], ['sharing.changed', 'T', null, null, null]], $this->rows());
    }

    /** #1754: a change of the address is its mailbox's; a change of the operators' list is every mailbox's that forwards there. */
    public function testForwardAddressesAndTheListOfDomains(): void
    {
        $list = $this->services->forwardDomainService();
        $id = (string) $list->create($this->actor, ['domain' => 'in.example.com'])['id'];
        self::assertSame([], $this->rows(), 'nothing forwards there yet');
        $this->services->mailboxService()->update($this->actor, $this->tenant, $this->mailbox, $this->version(), ['forward_to' => 'a@in.example.com']);
        self::assertSame([['mailbox.changed', 'T', 'M', null, null]], $this->rows());

        $shared = $this->services->sharedMailboxService();
        $team = $shared->create($this->actor, $this->tenant, ['address' => 'team@mail.example.com']);
        $this->rows();
        $shared->update($this->actor, $this->tenant, $team->publicId, 1, ['forward_to' => 'b@in.example.com']);
        self::assertSame([['mailbox.changed', 'T', 'other', null, null]], $this->rows());

        $list->delete($this->actor, $id);
        self::assertSame([['mailbox.changed', 'T', 'M', null, null], ['mailbox.changed', 'T', 'other', null, null]], $this->rows());
        $list->create($this->actor, ['domain' => 'in.example.com']);
        self::assertSame([['mailbox.changed', 'T', 'M', null, null], ['mailbox.changed', 'T', 'other', null, null]], $this->rows());
        $list->create($this->actor, ['domain' => 'example.com']);
        self::assertSame([], $this->rows(), 'the parent domain is another one');
    }

    public function testARolledBackChangeLeavesNoRow(): void
    {
        try {
            $this->db->transaction(function (): void {
                $this->services->mailboxService()->update($this->actor, $this->tenant, $this->mailbox, $this->version(), ['state' => 'paused']);
                throw new \RuntimeException('rolled back');
            });
        } catch (\RuntimeException) {
        }
        self::assertSame('active', $this->services->mailboxService()->get($this->actor, $this->tenant, $this->mailbox)->state);
        self::assertSame([], $this->rows());
    }

    /**
     * The guard: every audit action the mail services write is mapped to a kind or said to be "not cached", so a new
     * action cannot be forgotten. The actions are read from the code; those built at run time are named here.
     */
    public function testEveryMailAuditActionIsMappedOrSaidNotCached(): void
    {
        $found = [];
        $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator(dirname(__DIR__, 2) . '/src', \FilesystemIterator::SKIP_DOTS));
        foreach ($files as $file) {
            if ($file->getExtension() !== 'php') {
                continue;
            }
            preg_match_all("/->record\\([^;]*?'((?:mailbox|shared_mailbox|mail_domain|tenant|spam_policy|sender_rule|quarantine|forward_domain)\\.[a-z_]+)'/s", (string) file_get_contents($file->getPathname()), $m);
            foreach (array_filter($m[1], static fn (string $a): bool => !str_ends_with($a, '_')) as $action) {
                $found[$action] = true;
            }
        }
        foreach (['mailbox.hold_placed', 'mailbox.hold_updated', 'mailbox.hold_removed', 'shared_mailbox.hold_placed', 'shared_mailbox.hold_updated', 'shared_mailbox.hold_removed',
            'tenant.mail_hold_placed', 'tenant.mail_hold_updated', 'tenant.mail_hold_removed', 'tenant.updated', 'tenant.deleted', 'tenant.restored',
            'spam_policy.updated', 'spam_policy.dmarc_reports_on', 'spam_policy.dmarc_reports_off', 'spam_policy.digest_changed', 'spam_policy.virus_changed',
            'mailbox.todo_created', 'mailbox.todo_updated', 'mailbox.todo_completed', 'mailbox.todo_reopened', 'mailbox.todo_deleted',
            'mailbox.todo_comment_created', 'mailbox.todo_comment_updated', 'mailbox.todo_comment_deleted'] as $built) {
            $found[$built] = true;
        }
        self::assertGreaterThan(40, count($found), 'the scan finds the actions');
        $unmapped = array_keys(array_diff_key($found, MailChangeRecorder::ACTIONS, MailChangeRecorder::NOT_CACHED));
        sort($unmapped);
        self::assertSame([], $unmapped, 'each of these is mapped to a kind in MailChangeRecorder::ACTIONS or said not cached in NOT_CACHED');
        self::assertSame([], array_keys(array_intersect_key(MailChangeRecorder::ACTIONS, MailChangeRecorder::NOT_CACHED)), 'an action is one or the other');
        foreach (MailChangeRecorder::ACTIONS as $action => $rule) {
            self::assertArrayHasKey($action, $found, "$action is mapped but no code writes it");
        }
        self::assertContains(MailChanges::MAILBOX_CREDENTIALS, array_keys(MailChanges::KINDS));
    }
}
