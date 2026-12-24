<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Jobs\Tasks\MailDomainRefreshTask;
use Mailkern\Kernel\Logger;
use Mailkern\MailServer\MailDomain;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The mail domains' DNS status and the scheduled check (M5.1, work item #444): unchecked, incomplete and complete as
 * the records stand, the task that checks live domains when they are due (10 minutes while incomplete, hourly once
 * complete), only a change in the audit log, and what it never touches: deleted domains, deleted tenants, the version.
 */
final class MailDomainRefreshTest extends AppTestCase
{
    private FakeDnsResolver $dns;

    protected function setUp(): void
    {
        parent::setUp();
        $this->dns = new FakeDnsResolver();
        $this->services->useDnsResolver($this->dns);
    }

    private function task(): MailDomainRefreshTask
    {
        return new MailDomainRefreshTask($this->services->mailDomainRepository(), $this->services->mailDomainService(), new Logger('error'));
    }

    private function reload(MailDomain $domain): MailDomain
    {
        return $this->services->mailDomainRepository()->byId($domain->id) ?? self::fail('gone');
    }

    /** Publish every record the domain should have: its DKIM keys, SPF and DMARC. */
    private function publishAll(MailDomain $domain): void
    {
        foreach ($this->services->mailDomainService()->dkimRecords($domain) as $record) {
            $this->dns->publish((string) $record['name'], 'TXT', [(string) $record['value']]);
        }
        $this->dns->publish($domain->domain, 'TXT', ['v=spf1 include:amazonses.com -all']);
        $this->dns->publish('_dmarc.' . $domain->domain, 'TXT', ['v=DMARC1; p=quarantine']);
    }

    private function auditCount(string $action): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE action = ?', [$action]);
    }

    public function testTheTaskChecksDueDomainsAndAuditsOnlyAChange(): void
    {
        $tenant = $this->tenant('Mail Co');
        $domain = $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        self::assertSame(['unchecked', null], [$domain->dnsStatus, $domain->checkedAt]);
        $api = $this->call($this->key($tenant)['actor'], 'mail_domains.get', ['tenant' => $tenant->publicId, 'mail_domain' => $domain->publicId]);
        self::assertSame(['unchecked', null], [$api->body['dns_status'], $api->body['checked_at']]);
        $this->assertMatchesResponseSchema('mail_domains.get', 200, $api->body);

        $task = $this->task();
        self::assertSame(['mail_domains.refresh', 600], [$task->name(), $task->intervalSeconds()]);
        self::assertSame('checked 1 of 1', $task->run($this->clock->now()), 'Never checked: due at once.');
        $checked = $this->reload($domain);
        self::assertSame('incomplete', $checked->dnsStatus, 'Nothing published: missing records.');
        self::assertNotNull($checked->checkedAt);
        self::assertSame($domain->version, $checked->version, 'A check is not an edit.');
        self::assertSame(1, $this->auditCount('mail_domain.dns_status_changed'));
        self::assertSame(0, $this->auditCount('mail_domain.checked'), 'The scheduled check is not a person\'s check.');

        self::assertSame('checked 0 of 0', $task->run($this->clock->now()), 'Just checked: not due.');
        $this->clock->advance('PT9M');
        self::assertSame('checked 0 of 0', $task->run($this->clock->now()));
        $this->clock->advance('PT1M');
        self::assertSame('checked 1 of 1', $task->run($this->clock->now()), 'Incomplete: due again after 10 minutes.');
        self::assertSame(1, $this->auditCount('mail_domain.dns_status_changed'), 'Still incomplete: nothing new in the audit log.');

        $this->publishAll($domain);
        $this->clock->advance('PT10M');
        self::assertSame('checked 1 of 1', $task->run($this->clock->now()));
        self::assertSame('complete', $this->reload($domain)->dnsStatus);
        self::assertSame(2, $this->auditCount('mail_domain.dns_status_changed'));
        $change = $this->db->row("SELECT * FROM audit_events WHERE action = 'mail_domain.dns_status_changed' ORDER BY id DESC LIMIT 1") ?? [];
        self::assertSame('system', $change['actor_type']);
        self::assertSame(['from' => 'incomplete', 'to' => 'complete'], array_intersect_key(json_decode((string) $change['detail'], true), ['from' => 1, 'to' => 1]));

        // Complete: hourly.
        $this->clock->advance('PT30M');
        self::assertSame('checked 0 of 0', $task->run($this->clock->now()));
        $this->clock->advance('PT30M');
        $this->dns->remove('_dmarc.mail.example.com', 'TXT');
        self::assertSame('checked 1 of 1', $task->run($this->clock->now()), 'Complete: due again after an hour.');
        self::assertSame('incomplete', $this->reload($domain)->dnsStatus, 'A removed record shows within the hour.');
    }

    public function testDeletedDomainsAndTenantsAreLeftAloneAndTheLongestUncheckedGoFirst(): void
    {
        $service = $this->services->mailDomainService();
        $actor = $this->operatorActor();
        $tenant = $this->tenant('Mail Co');
        $kept = $service->create($actor, $tenant->publicId, ['domain' => 'kept.example.com']);
        $deleted = $service->create($actor, $tenant->publicId, ['domain' => 'deleted.example.com']);
        $service->delete($actor, $tenant->publicId, $deleted->publicId);
        $gone = $this->tenant('Gone Co');
        $orphan = $service->create($actor, $gone->publicId, ['domain' => 'orphan.example.com']);
        $this->services->tenantService()->delete($actor, $gone->publicId);

        $due = $this->services->mailDomainRepository()->dueForCheck($this->clock->now()->format('Y-m-d H:i:s.v'), $this->clock->now()->format('Y-m-d H:i:s.v'), 25);
        self::assertSame([$kept->id], $due, 'Neither a deleted domain nor a deleted tenant\'s is ever due.');
        self::assertSame('checked 1 of 1', $this->task()->run($this->clock->now()));
        self::assertSame(['incomplete', 'unchecked', 'unchecked'], [$this->reload($kept)->dnsStatus, $this->reload($deleted)->dnsStatus, $this->reload($orphan)->dnsStatus]);
        self::assertNull($this->services->mailDomainService()->refresh($orphan->id), 'Asked directly, it is still left alone.');
        self::assertNull($this->services->mailDomainService()->refresh($deleted->id));

        // Never checked first, then the oldest check.
        $later = $service->create($actor, $tenant->publicId, ['domain' => 'later.example.com']);
        $this->clock->advance('PT2H');
        $now = $this->clock->now()->format('Y-m-d H:i:s.v');
        self::assertSame([$later->id, $kept->id], $this->services->mailDomainRepository()->dueForCheck($now, $now, 25));
        self::assertSame([$later->id], $this->services->mailDomainRepository()->dueForCheck($now, $now, 1));
    }

    /** #1863: no mail is signed with Mailkern's own keys, so their records never decide, whatever DNS shows for them. */
    public function testMailkernsOwnDkimRecordsDoNotDecideTheStatus(): void
    {
        $tenant = $this->tenant('Mail Co');
        $service = $this->services->mailDomainService();
        $domain = $service->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);

        // The keys' records alone: incomplete, since SPF and DMARC are missing.
        foreach ($service->dkimRecords($domain) as $record) {
            $this->dns->publish((string) $record['name'], 'TXT', [(string) $record['value']]);
        }
        self::assertSame('incomplete', $service->refresh($domain->id)?->dnsStatus);
        self::assertSame(['found', 'found'], array_column($service->dkimRecords($domain), 'status'));

        // SPF and DMARC found, one key's record missing and the other's different: complete.
        [$first, $second] = $service->dkimRecords($domain);
        $this->dns->remove((string) $first['name'], 'TXT');
        $this->dns->publish((string) $second['name'], 'TXT', ['v=DKIM1; k=rsa; p=MIIBmailkernOther']);
        $this->dns->publish('mail.example.com', 'TXT', ['v=spf1 include:amazonses.com -all']);
        $this->dns->publish('_dmarc.mail.example.com', 'TXT', ['v=DMARC1; p=quarantine']);
        self::assertSame('complete', $service->refresh($domain->id)?->dnsStatus);
        self::assertSame(['missing', 'mismatch'], array_column($service->dkimRecords($domain), 'status'));
        self::assertSame([false, false], array_column($service->dkimRecords($domain), 'required'));

        // Both missing, and the domain still incomplete from the rule before: the next automatic check puts it right,
        // and from then on it is checked hourly.
        $this->dns->remove((string) $second['name'], 'TXT');
        $this->db->execute("UPDATE mail_domains SET dns_status = 'incomplete' WHERE id = ?", [$domain->id]);
        $task = $this->task();
        $this->clock->advance('PT10M');
        self::assertSame('checked 1 of 1', $task->run($this->clock->now()));
        self::assertSame('complete', $this->reload($domain)->dnsStatus);
        self::assertSame(['missing', 'missing'], array_column($service->dkimRecords($domain), 'status'));
        $this->clock->advance('PT30M');
        self::assertSame('checked 0 of 0', $task->run($this->clock->now()));
        $this->clock->advance('PT30M');
        self::assertSame('checked 1 of 1', $task->run($this->clock->now()));
    }

    public function testAPersonsCheckSetsTheStatusAndARotationDoesNotChangeIt(): void
    {
        $tenant = $this->tenant('Mail Co');
        $service = $this->services->mailDomainService();
        $actor = $this->operatorActor();
        $domain = $service->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        $this->publishAll($domain);
        [$checked] = $service->check($actor, $tenant->publicId, $domain->publicId);
        self::assertSame('complete', $checked->dnsStatus);
        $audit = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mail_domain.checked'"), true);
        self::assertSame(['from' => 'unchecked', 'to' => 'complete'], $audit['dns_status']);

        // A rotation: the new keys are not published, and the domain stays complete (#1863).
        $service->rotateDkim($actor, $tenant->publicId, $domain->publicId);
        [$rotated] = $service->check($actor, $tenant->publicId, $domain->publicId);
        self::assertSame('complete', $rotated->dnsStatus);
        self::assertSame(['missing', 'missing', 'found', 'found'], array_column($service->dkimRecords($rotated), 'status'));

        // A lookup without an answer: the records keep what they were, and so does the status.
        $this->dns->fail('_dmarc.mail.example.com', 'TXT');
        [$failed, $error] = $service->check($actor, $tenant->publicId, $domain->publicId);
        self::assertNotNull($error);
        self::assertSame('complete', $failed->dnsStatus);
    }
}
