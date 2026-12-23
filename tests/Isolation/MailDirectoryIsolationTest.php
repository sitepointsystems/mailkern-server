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

    /** #1704: a tenant's catch-all is one of its own mailboxes; another tenant's, its parent's included, is refused and never named. */
    public function testACatchAllNeverCrossesTenants(): void
    {
        $a = $this->tenant('Tenant A');
        $b = $this->tenant('Tenant B');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $a->publicId, ['name' => 'Child']);
        $directory = $this->services->mailDirectory();
        $domainA = $directory->addDomain($a, 'a.example.com', Actor::system());
        $directory->addDomain($b, 'b.example.net', Actor::system());
        $domainC = $directory->addDomain($child, 'child.example.org', Actor::system());
        $mb = $directory->addMailbox($b, 'secret@b.example.net', self::PASSWORD_B, Actor::system());
        $ma = $directory->addMailbox($a, 'one@a.example.com', self::PASSWORD_A, Actor::system());
        $service = $this->services->mailDomainService();
        $keyA = $this->key($a);

        $foreign = $this->http('PATCH', "/v1/tenants/{$a->publicId}/mail-domains/{$domainA['public_id']}", $keyA['secret'], ['catch_all_mailbox_id' => $mb->publicId], ['If-Match' => '"v1"']);
        self::assertSame([422, '/catch_all_mailbox_id'], [$foreign->status, $foreign->data()['errors'][0]['pointer'] ?? null], $foreign->body);
        self::assertStringNotContainsString('secret@b.example.net', $foreign->body);
        $unknown = $this->http('PATCH', "/v1/tenants/{$a->publicId}/mail-domains/{$domainA['public_id']}", $keyA['secret'], ['catch_all_mailbox_id' => 'mbx_' . str_repeat('0', 26)], ['If-Match' => '"v1"']);
        self::assertSame($unknown->data()['errors'], $foreign->data()['errors'], 'another tenant\'s mailbox is answered as one that does not exist');
        $this->assertRefused(fn () => $service->create($this->operatorActor(), $a->publicId, ['domain' => 'new.example.com', 'catch_all_mailbox_id' => $mb->publicId]), 422, 'validation_failed');
        // a child's domain does not take its parent's mailbox either
        $this->assertRefused(fn () => $service->update($this->operatorActor(), $child->publicId, $domainC['public_id'], 1, ['catch_all_mailbox_id' => $ma->publicId]), 422, 'validation_failed');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_domains WHERE catch_all_mailbox_id IS NOT NULL'));

        // B cannot reach A's domain at all
        self::assertSame(404, $this->http('PATCH', "/v1/tenants/{$a->publicId}/mail-domains/{$domainA['public_id']}", $this->key($b)['secret'], ['catch_all_mailbox_id' => $mb->publicId], ['If-Match' => '"v1"'])->status);

        // even a row that says so delivers nothing across tenants
        $this->db->execute('UPDATE mail_domains SET catch_all_mailbox_id = ? WHERE id = ?', [$mb->id, $domainA['id']]);
        self::assertNull($directory->recipient('anyone@a.example.com'));
    }

    /** #1754: another tenant's mailbox answers 404, and an address on another tenant's domain says nothing about that tenant. */
    public function testAForwardNeverCrossesTenants(): void
    {
        $a = $this->tenant('Tenant A');
        $b = $this->tenant('Tenant B');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($a, 'a.example.com', Actor::system());
        $directory->addDomain($b, 'b.example.net', Actor::system());
        $ma = $directory->addMailbox($a, 'one@a.example.com', self::PASSWORD_A, Actor::system());
        $mb = $directory->addMailbox($b, 'secret@b.example.net', self::PASSWORD_B, Actor::system());
        $team = $this->services->sharedMailboxService()->create($this->operatorActor(), $b->publicId, ['address' => 'team@b.example.net']);
        $this->services->forwardDomainService()->create($this->operatorActor(), ['domain' => 'in.example.com']);
        $keyA = $this->key($a)['secret'];

        // A reaches B's mailboxes neither through B's path nor through its own
        foreach ([$a, $b] as $tenant) {
            foreach (["mailboxes/{$mb->publicId}", "shared-mailboxes/{$team->publicId}"] as $path) {
                $r = $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/$path", $keyA, ['forward_to' => 'a@in.example.com'], ['If-Match' => '"v1"']);
                self::assertSame(404, $r->status, $r->body);
            }
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailboxes WHERE forward_to IS NOT NULL'));

        // B's domain is answered as any domain that is not on the list
        $codes = [];
        foreach (['secret@b.example.net', 'secret@elsewhere.example'] as $address) {
            $r = $this->http('PATCH', "/v1/tenants/{$a->publicId}/mailboxes/{$ma->publicId}", $keyA, ['forward_to' => $address], ['If-Match' => '"v1"']);
            $codes[] = [$r->status, $r->data()['errors'][0]['code'] ?? null];
        }
        self::assertSame(array_fill(0, 2, [422, 'domain_not_allowed']), $codes);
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
