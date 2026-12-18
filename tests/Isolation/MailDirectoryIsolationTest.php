<?php

declare(strict_types=1);

namespace Mailkern\Tests\Isolation;

use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Mail domains and mailboxes (work item #416): a domain receives for one tenant only, a tenant makes mailboxes only
 * in its own domains, each tenant's mail lives under its own store ids, and a child follows its parent's state.
 */
final class MailDirectoryIsolationTest extends AppTestCase
{
    private const string PASSWORD_A = 'mailkern-password-tenant-a';
    private const string PASSWORD_B = 'mailkern-password-tenant-b';

    public function testTwoTenantsStayApart(): void
    {
        $a = $this->tenant('Tenant A');
        $b = $this->tenant('Tenant B');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($a, 'a.example.com', Actor::system());
        $directory->addDomain($b, 'b.example.net', Actor::system());

        // one domain, one tenant: B cannot take A's domain, in any case
        $this->assertRefused(fn () => $directory->addDomain($b, 'A.example.com', Actor::system()), 409, 'domain_taken');
        // B cannot make a mailbox in A's domain
        $this->assertRefused(fn () => $directory->addMailbox($b, 'intruder@a.example.com', self::PASSWORD_B, Actor::system()), 422, 'validation_failed');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailboxes'));

        $ma = $directory->addMailbox($a, 'same@a.example.com', self::PASSWORD_A, Actor::system());
        $mb = $directory->addMailbox($b, 'same@b.example.net', self::PASSWORD_B, Actor::system());
        self::assertSame($a->id, $ma->tenantId);
        self::assertSame($b->id, $mb->tenantId);
        self::assertNotSame($ma->tenantStoreId, $mb->tenantStoreId);
        self::assertNotSame($ma->storeId, $mb->storeId);

        // a password opens its own mailbox only
        self::assertSame($ma->storeId, $directory->authenticate('same@a.example.com', self::PASSWORD_A, 'imap')->storeId);
        $this->assertRefused(fn () => $directory->authenticate('same@a.example.com', self::PASSWORD_B, 'imap'), 401, 'unauthenticated');
        $this->assertRefused(fn () => $directory->authenticate('same@b.example.net', self::PASSWORD_A, 'imap'), 401, 'unauthenticated');

        // when A is deleted, its domain and mailbox are gone for the mail server; B's are untouched
        $this->db->execute('UPDATE tenants SET deleted_at = NOW(3) WHERE id = ?', [$a->id]);
        self::assertNull($directory->domain('a.example.com'));
        self::assertNull($directory->mailbox('same@a.example.com'));
        $this->assertRefused(fn () => $directory->authenticate('same@a.example.com', self::PASSWORD_A, 'imap'), 401, 'unauthenticated');
        self::assertSame($mb->storeId, $directory->mailbox('same@b.example.net')?->storeId);
    }

    public function testAChildFollowsItsParent(): void
    {
        $parent = $this->tenant('Parent');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => 'Child']);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($child, 'child.example.org', Actor::system());
        $directory->addMailbox($child, 'one@child.example.org', self::PASSWORD_A, Actor::system());
        self::assertTrue($directory->domain('child.example.org')['accepts_mail'] ?? null);

        // the parent suspended: the child takes no mail now and its mailboxes do not log in
        $this->db->execute("UPDATE tenants SET status = 'suspended' WHERE id = ?", [$parent->id]);
        self::assertFalse($directory->domain('child.example.org')['accepts_mail'] ?? null);
        self::assertFalse($directory->mailbox('one@child.example.org')?->tenantActive);
        $this->assertRefused(fn () => $directory->authenticate('one@child.example.org', self::PASSWORD_A, 'imap'), 403, 'tenant_suspended');

        // the parent deleted: the child's domain is not local any more
        $this->db->execute("UPDATE tenants SET status = 'active', deleted_at = NOW(3) WHERE id = ?", [$parent->id]);
        self::assertNull($directory->domain('child.example.org'));
        self::assertNull($directory->mailbox('one@child.example.org'));
    }
}
