<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\MailServer\ControlPlaneDemo;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The control-plane demo (#1490, php bin/mailkern demo:control-plane-seed): Brightlane's fictional data for the
 * marketing screenshots. Every domain is under .example, the DNS checks never leave the process, no password is
 * shown or written to the audit log, and running it again changes nothing.
 */
final class ControlPlaneDemoTest extends AppTestCase
{
    public function testItMakesTheFictionalTenantOnceWithEveryScreensData(): void
    {
        $first = $this->services->controlPlaneDemo()->run();

        self::assertSame([ControlPlaneDemo::DOMAIN => 'complete', ControlPlaneDemo::STUDIO => 'incomplete', ControlPlaneDemo::LABS => 'unchecked'], $first['domains']);
        self::assertSame(count(ControlPlaneDemo::MAILBOXES) + count(ControlPlaneDemo::STUDIO_MAILBOXES), $first['mailboxes']);
        self::assertSame(['Maya Ellis (owner)', 'Sam Reyes (member)', 'Jonas Berg (member)', 'Lea Moreau (viewer)'], $first['members']);
        self::assertSame(['maya@brightlane.example (finished)', 'sam@brightlane.example (running)'], $first['imports']);

        $tenantId = (int) $this->db->value('SELECT id FROM tenants WHERE public_id = ?', [$first['tenant']]);
        foreach ($this->db->column('SELECT domain FROM mail_domains WHERE tenant_id = ?', [$tenantId]) as $domain) {
            self::assertStringEndsWith('.example', (string) $domain);
        }
        foreach ($this->db->column('SELECT address FROM mailboxes WHERE tenant_id = ?', [$tenantId]) as $address) {
            self::assertStringEndsWith('.example', (string) $address);
        }

        // The studio's check found everything but its DMARC record; the DKIM keys exist and were found.
        $studio = (int) $this->db->value('SELECT id FROM mail_domains WHERE domain = ?', [ControlPlaneDemo::STUDIO]);
        $statuses = array_column($this->db->rows('SELECT purpose, status FROM mail_domain_records WHERE mail_domain_id = ?', [$studio]), 'status', 'purpose');
        self::assertSame('missing', $statuses['dmarc'] ?? null);
        self::assertSame('found', $statuses['spf'] ?? null);
        self::assertSame(['found'], array_values(array_unique(array_map('strval', $this->db->column('SELECT dns_status FROM mail_dkim_keys WHERE mail_domain_id = ? AND retire_after IS NULL', [$studio])))));

        // The hold, placed by the owner, and the import that included the Online Archive.
        self::assertSame(ControlPlaneDemo::HOLD_REASON, $this->db->value('SELECT hold_reason FROM mailboxes WHERE address = ?', [ControlPlaneDemo::HELD]));
        self::assertSame(['1', '6210'], array_map('strval', array_values((array) $this->db->row("SELECT i.include_archive, i.archive_messages_imported FROM mailbox_imports i JOIN mailboxes m ON m.id = i.mailbox_id WHERE m.address = 'maya@brightlane.example'"))));

        // The audit log names the owner for what a person would do, from a documentation address.
        $byOwner = array_map('strval', $this->db->column("SELECT action FROM audit_events WHERE tenant_id = ? AND actor_label = 'maya@brightlane.example'", [$tenantId]));
        foreach (['mail_domain.created', 'mail_domain.checked', 'mailbox.created', 'mailbox.hold_placed', 'mailbox.import_created'] as $action) {
            self::assertContains($action, $byOwner);
        }
        self::assertSame([ControlPlaneDemo::OWNER_IP], array_values(array_unique(array_map('strval', $this->db->column("SELECT ip FROM audit_events WHERE tenant_id = ? AND actor_label = 'maya@brightlane.example'", [$tenantId])))));

        // Again: nothing new.
        $counts = fn (): array => array_map(fn (string $table): int => (int) $this->db->value("SELECT COUNT(*) FROM $table"), ['tenants', 'mail_domains', 'mailboxes', 'memberships', 'mailbox_imports', 'audit_events']);
        $before = $counts();
        $again = $this->services->controlPlaneDemo()->run();
        self::assertSame($first['tenant'], $again['tenant']);
        self::assertSame($first['domains'], $again['domains']);
        self::assertSame($before, $counts());
    }

    /** On an installation with a mail host, client SRV records and calendars, the demo zone answers them all as found. */
    public function testTheDemoZoneAnswersEveryRecordAnInstallationAsksFor(): void
    {
        $this->services->controlPlaneDemo()->run();
        $labs = (int) $this->db->value('SELECT id FROM mail_domains WHERE domain = ?', [ControlPlaneDemo::LABS]);
        $domain = (new \Mailkern\MailServer\MailDomainRepository($this->db, $this->services->clock()))->byId($labs) ?? self::fail('the labs domain');
        $records = new \Mailkern\MailServer\MailDomainRecords($this->db, 'mx.mailkern.example', 'mail.mailkern.example', ['srv_imaps' => 993, 'srv_submissions' => 465, 'srv_pop3s' => 995], ['caldav', 'carddav']);
        self::assertNull($records->check($domain, (new \Mailkern\MailServer\DemoZone())->publish($records->records($domain))));
        $statuses = array_column($records->records($domain), 'status', 'purpose');
        self::assertCount(10, $statuses);
        self::assertSame(['found'], array_values(array_unique($statuses)), json_encode($statuses));
    }

    public function testATenantOfThatNameWithARealDomainIsLeftAlone(): void
    {
        $this->services->demoSetup()->run('example.com', ControlPlaneDemo::TENANT, ['office']);
        $this->assertRefused(fn () => $this->services->controlPlaneDemo()->run(), 409, 'not_a_demo_tenant');
        self::assertSame([1, 1, 0], [(int) $this->db->value('SELECT COUNT(*) FROM mail_domains'), (int) $this->db->value('SELECT COUNT(*) FROM mailboxes'), (int) $this->db->value('SELECT COUNT(*) FROM memberships')]);
    }

    public function testTheCommandIsInTheUsage(): void
    {
        $output = [];
        exec(escapeshellarg(PHP_BINARY) . ' ' . escapeshellarg(dirname(__DIR__, 2) . '/bin/mailkern') . ' demo:control-plane-seed extra 2>&1', $output, $status);
        self::assertSame(2, $status);
        self::assertStringContainsString('demo:control-plane-seed', implode("\n", $output));
    }
}
