<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Tests\Support\AppTestCase;

/**
 * The demo's mail setup (work item #417, php bin/mailkern mail:demo-setup): the tenant, the domain given as a parameter
 * and two mailboxes that log in with the passwords handed out once; running it again changes nothing.
 */
final class DemoSetupTest extends AppTestCase
{
    public function testItMakesTheTenantTheDomainAndTwoMailboxesOnce(): void
    {
        $first = $this->services->demoSetup()->run('Demo.Example.COM');
        self::assertSame(['MailKern', true], [$first['tenant']['name'], $first['tenant']['created']]);
        self::assertSame(['demo.example.com', true], [$first['domain']['domain'], $first['domain']['created']]);
        self::assertSame(['demo1@demo.example.com', 'demo2@demo.example.com'], array_column($first['mailboxes'], 'address'));
        $directory = $this->services->mailDirectory();
        foreach ($first['mailboxes'] as $mailbox) {
            self::assertIsString($mailbox['password']);
            self::assertGreaterThanOrEqual(12, strlen($mailbox['password']));
            foreach (['imap', 'smtp'] as $protocol) {
                self::assertSame($mailbox['address'], $directory->authenticate($mailbox['address'], $mailbox['password'], $protocol)->address);
            }
        }
        self::assertNotSame($first['mailboxes'][0]['password'], $first['mailboxes'][1]['password']);
        self::assertTrue($directory->domain('demo.example.com')['accepts_mail'] ?? false);

        // Again: the same tenant, domain and mailboxes; no password is made or shown, the old ones still work.
        $again = $this->services->demoSetup()->run('demo.example.com');
        self::assertSame([$first['tenant']['id'], false], [$again['tenant']['id'], $again['tenant']['created']]);
        self::assertSame([$first['domain']['id'], false], [$again['domain']['id'], $again['domain']['created']]);
        self::assertSame(array_column($first['mailboxes'], 'id'), array_column($again['mailboxes'], 'id'));
        self::assertSame([null, null], array_column($again['mailboxes'], 'password'));
        self::assertSame($first['mailboxes'][0]['address'], $directory->authenticate($first['mailboxes'][0]['address'], (string) $first['mailboxes'][0]['password'], 'imap')->address);
        self::assertSame([1, 1, 2], [(int) $this->db->value('SELECT COUNT(*) FROM tenants'), (int) $this->db->value('SELECT COUNT(*) FROM mail_domains'), (int) $this->db->value('SELECT COUNT(*) FROM mailboxes')]);

        // No password in the audit log; the system is the actor.
        $audit = implode("\n", array_map('strval', $this->db->column('SELECT detail FROM audit_events')));
        foreach ($first['mailboxes'] as $mailbox) {
            self::assertStringNotContainsString((string) $mailbox['password'], $audit);
        }
        self::assertSame(['system'], array_values(array_unique(array_map('strval', $this->db->column("SELECT actor_type FROM audit_events WHERE action LIKE 'mail%'")))));
    }

    public function testATenantNameMailboxesAndADomainOfAnotherTenant(): void
    {
        $result = $this->services->demoSetup()->run('demo.example.org', 'Mail demo', ['sales', 'support', 'office']);
        self::assertSame('Mail demo', $result['tenant']['name']);
        self::assertSame(['sales@demo.example.org', 'support@demo.example.org', 'office@demo.example.org'], array_column($result['mailboxes'], 'address'));

        // The domain belongs to that tenant: another tenant's setup with it is refused, and nothing is added.
        $this->assertRefused(fn () => $this->services->demoSetup()->run('demo.example.org', 'Someone else'), 409, 'domain_taken');
        self::assertSame([1, 3], [(int) $this->db->value('SELECT COUNT(*) FROM tenants'), (int) $this->db->value('SELECT COUNT(*) FROM mailboxes')]);
        $this->assertRefused(fn () => $this->services->demoSetup()->run('not a domain'), 422, 'validation_failed');
    }

    public function testTheCommandPrintsItsUsage(): void
    {
        $output = [];
        exec(escapeshellarg(PHP_BINARY) . ' ' . escapeshellarg(dirname(__DIR__, 2) . '/bin/mailkern') . ' mail:demo-setup 2>&1', $output, $status);
        self::assertSame(2, $status);
        self::assertStringContainsString('mail:demo-setup DOMAIN', implode("\n", $output));
    }
}
