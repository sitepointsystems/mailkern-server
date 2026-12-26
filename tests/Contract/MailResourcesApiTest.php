<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Kernel\ConfigException;
use Mailkern\Kernel\Services;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Support\AppTestCase;

/**
 * /v1/tenants/{tenant}/mail-domains and /mailboxes (work item #417) over HTTP with a tenant's API key and over MCP:
 * every status the contract names, each body checked against its schema, what mk-mail is told after each change, and
 * that a password never comes back in any answer, audit event or error.
 */
final class MailResourcesApiTest extends AppTestCase
{
    private const string FIRST_PASSWORD = 'mailkern-first-password';
    private const string NEW_PASSWORD = 'mailkern-second-password';

    public function testTheMailDomainLifecycleOverHttp(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->key($tenant, Scope::ALL, 'Mail key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mail-domains";

        $invalid = $this->http('POST', $base, $secret, ['domain' => 'not a domain']);
        self::assertSame([422, '/domain'], [$invalid->status, $invalid->data()['errors'][0]['pointer'] ?? null], $invalid->body);
        $this->assertMatchesResponseSchema('mail_domains.create', 422, $invalid->data());

        $created = $this->http('POST', $base, $secret, ['domain' => 'Mail.Example.COM']);
        self::assertSame(201, $created->status, $created->body);
        self::assertSame(['mail.example.com', true, 0, '"v1"'], [$created->data()['domain'], $created->data()['inbound_enabled'], $created->data()['mailbox_count'], $created->headers['ETag']]);
        $this->assertMatchesResponseSchema('mail_domains.create', 201, $created->data());
        $id = $created->data()['id'];
        $path = "$base/$id";
        self::assertNotNull($this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]), 'The first mail domain gives the tenant its store id.');
        self::assertTrue($this->services->mailDirectory()->domain('mail.example.com')['accepts_mail'] ?? false);

        $taken = $this->http('POST', $base, $secret, ['domain' => 'mail.example.com']);
        self::assertSame([409, 'domain_taken'], [$taken->status, $taken->data()['code']]);
        $this->assertMatchesResponseSchema('mail_domains.create', 409, $taken->data());
        $other = $this->tenant('Other Co');
        $elsewhere = $this->http('POST', "/v1/tenants/{$other->publicId}/mail-domains", $this->key($other, Scope::ALL)['secret'], ['domain' => 'mail.example.com']);
        self::assertSame([409, 'domain_taken'], [$elsewhere->status, $elsewhere->data()['code']], 'A domain receives for one tenant only.');

        $got = $this->http('GET', $path, $secret);
        self::assertSame(200, $got->status);
        $this->assertMatchesResponseSchema('mail_domains.get', 200, $got->data());
        $list = $this->http('GET', $base, $secret, query: ['q' => 'mail.example']);
        self::assertSame([$id], array_column($list->data()['data'], 'id'));
        $this->assertMatchesResponseSchema('mail_domains.list', 200, $list->data());

        $noVersion = $this->http('PATCH', $path, $secret, ['inbound_enabled' => false]);
        self::assertSame([428, 'version_required'], [$noVersion->status, $noVersion->data()['code']]);
        $this->assertMatchesResponseSchema('mail_domains.update', 428, $noVersion->data());
        $stale = $this->http('PATCH', $path, $secret, ['inbound_enabled' => false], ['If-Match' => '"v9"']);
        self::assertSame([412, 'version_mismatch'], [$stale->status, $stale->data()['code']]);
        $this->assertMatchesResponseSchema('mail_domains.update', 412, $stale->data());
        $renamed = $this->http('PATCH', $path, $secret, ['domain' => 'other.example.com'], ['If-Match' => '"v1"']);
        self::assertSame([422, 'unknown_field'], [$renamed->status, $renamed->data()['errors'][0]['code'] ?? null], $renamed->body);
        $off = $this->http('PATCH', $path, $secret, ['inbound_enabled' => false], ['If-Match' => '"v1"']);
        self::assertSame([200, false, '"v2"'], [$off->status, $off->data()['inbound_enabled'], $off->headers['ETag']], $off->body);
        $this->assertMatchesResponseSchema('mail_domains.update', 200, $off->data());
        self::assertNull($this->services->mailDirectory()->domain('mail.example.com'), 'Inbound off: mk-mail takes no mail for it.');

        $early = $this->http('POST', "$path/permanent-delete/preview", $secret);
        self::assertSame([409, 'not_deleted'], [$early->status, $early->data()['code']]);
        $this->assertMatchesResponseSchema('mail_domains.permanent_delete_preview', 409, $early->data());

        $deleted = $this->http('DELETE', $path, $secret);
        self::assertSame(200, $deleted->status);
        self::assertNotNull($deleted->data()['deleted_at']);
        $this->assertMatchesResponseSchema('mail_domains.delete', 200, $deleted->data());
        self::assertSame([], $this->http('GET', $base, $secret)->data()['data']);
        self::assertSame([$id], array_column($this->http('GET', $base, $secret, query: ['state' => 'deleted'])->data()['data'], 'id'));

        // Deleted, the domain is free: another tenant takes it, and the restore is refused while they hold it.
        $theirs = $this->services->mailDomainService()->create($this->operatorActor(), $other->publicId, ['domain' => 'mail.example.com']);
        $conflict = $this->http('POST', "$path/restore", $secret);
        self::assertSame([409, 'restore_conflict'], [$conflict->status, $conflict->data()['code']], $conflict->body);
        $this->assertMatchesResponseSchema('mail_domains.restore', 409, $conflict->data());
        $this->services->mailDomainService()->delete($this->operatorActor(), $other->publicId, $theirs->publicId);
        $restored = $this->http('POST', "$path/restore", $secret);
        self::assertSame(200, $restored->status, $restored->body);
        $this->assertMatchesResponseSchema('mail_domains.restore', 200, $restored->data());
        $again = $this->http('POST', "$path/restore", $secret);
        self::assertSame([409, 'not_deleted'], [$again->status, $again->data()['code']]);

        $this->http('DELETE', $path, $secret);
        $preview = $this->http('POST', "$path/permanent-delete/preview", $secret);
        self::assertSame(200, $preview->status);
        $this->assertMatchesResponseSchema('mail_domains.permanent_delete_preview', 200, $preview->data());
        $unconfirmed = $this->http('DELETE', "$path/permanent", $secret);
        self::assertSame([428, 'confirmation_required'], [$unconfirmed->status, $unconfirmed->data()['code']]);
        $this->assertMatchesResponseSchema('mail_domains.delete_permanently', 428, $unconfirmed->data());
        $erased = $this->http('DELETE', "$path/permanent", $secret, null, ['Mailkern-Confirm' => (string) $preview->data()['confirm_token']]);
        self::assertSame(204, $erased->status, $erased->body);
        $gone = $this->http('GET', $path, $secret);
        self::assertSame(404, $gone->status);
        $this->assertMatchesResponseSchema('mail_domains.get', 404, $gone->data());
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mail_domain.erased'"));
    }

    public function testCheckAndRotateTheDkimKeysOverHttp(): void
    {
        $this->services = new Services($this->configWith(['MAILSERVER_MX_HOST' => 'MX.mailkern.example.']), $this->clock);
        $dns = new FakeDnsResolver();
        $this->services->useDnsResolver($dns);
        $tenant = $this->tenant('Mail Co');
        $secret = $this->key($tenant, Scope::ALL, 'Mail key')['secret'];
        $created = $this->http('POST', "/v1/tenants/{$tenant->publicId}/mail-domains", $secret, ['domain' => 'mail.example.com']);
        $path = "/v1/tenants/{$tenant->publicId}/mail-domains/{$created->data()['id']}";
        self::assertSame(['mailkern-202612e', 'mailkern-202612r'], array_column($created->data()['dkim'], 'selector'));
        self::assertSame(['pending', 'pending'], array_column($created->data()['dkim'], 'status'));
        self::assertSame([false, false], array_column($created->data()['dkim'], 'required'), 'optional (#1863)');
        foreach ($created->data()['dkim'] as $record) {
            self::assertArrayNotHasKey('private_key', $record);
            $dns->publish($record['name'], 'TXT', [$record['value']]);
        }
        // M2.7: the MX, SPF and DMARC records, pending until a check
        self::assertSame([
            ['mx', 'MX', 'mail.example.com', '10 mx.mailkern.example.', 'pending'],
            ['spf', 'TXT', 'mail.example.com', 'v=spf1 include:amazonses.com -all', 'pending'],
            ['dmarc', 'TXT', '_dmarc.mail.example.com', 'v=DMARC1; p=none; rua=mailto:dmarc@mail.example.com', 'pending'],
        ], array_map(static fn (array $r): array => [$r['purpose'], $r['type'], $r['name'], $r['value'], $r['status']], $created->data()['records']));
        $dns->publish('mail.example.com', 'MX', ['10 mx.mailkern.example']);
        $dns->publish('mail.example.com', 'TXT', ['v=spf1 mx -all', 'mailkern-site-verification=1']);

        $checked = $this->http('POST', "$path/check", $secret);
        self::assertSame(200, $checked->status, $checked->body);
        $this->assertMatchesResponseSchema('mail_domains.check', 200, $checked->data());
        self::assertSame([['found', true], ['found', true]], array_map(static fn (array $r): array => [$r['status'], $r['signing']], $checked->data()['dkim']));
        self::assertSame([['mx', 'found'], ['spf', 'mismatch'], ['dmarc', 'missing']], array_map(static fn (array $r): array => [$r['purpose'], $r['status']], $checked->data()['records']));
        self::assertSame(['v=spf1 include:amazonses.com mx -all', 'v=spf1 mx -all'], [$checked->data()['records'][1]['value'], $checked->data()['records'][1]['seen_value']], 'their SPF record with SES added');
        self::assertSame(['mx' => 'found', 'spf' => 'mismatch', 'dmarc' => 'missing'], json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mail_domain.checked'"), true)['records']);
        $listed = $this->http('GET', "/v1/tenants/{$tenant->publicId}/mail-domains", $secret);
        $this->assertMatchesResponseSchema('mail_domains.list', 200, $listed->data());
        self::assertSame('mismatch', $listed->data()['data'][0]['records'][1]['status']);
        self::assertArrayHasKey('check_error', $checked->data());
        self::assertNull($checked->data()['check_error']);
        $dns->fail('mailkern-202612r._domainkey.mail.example.com', 'TXT');
        $failed = $this->http('POST', "$path/check", $secret);
        self::assertSame(200, $failed->status);
        $this->assertMatchesResponseSchema('mail_domains.check', 200, $failed->data());
        self::assertIsString($failed->data()['check_error'] ?? null, $failed->body);

        $rotated = $this->http('POST', "$path/dkim/rotate", $secret);
        self::assertSame(200, $rotated->status, $rotated->body);
        $this->assertMatchesResponseSchema('mail_domains.rotate_dkim', 200, $rotated->data());
        self::assertCount(4, $rotated->data()['dkim']);
        self::assertSame(2, count(array_filter($rotated->data()['dkim'], static fn (array $r): bool => $r['retire_after'] !== null)));
        $again = $this->http('POST', "$path/dkim/rotate", $secret);
        self::assertSame([409, 'rotation_pending'], [$again->status, $again->data()['code']]);
        $this->assertMatchesResponseSchema('mail_domains.rotate_dkim', 409, $again->data());
        $list = $this->http('GET', "/v1/tenants/{$tenant->publicId}/mail-domains", $secret);
        self::assertCount(4, $list->data()['data'][0]['dkim']);
        $this->assertMatchesResponseSchema('mail_domains.list', 200, $list->data());

        // Read-only keys and other tenants: refused, and nothing of the domain shows.
        $reader = $this->key($tenant, [Scope::MAIL_DOMAINS_READ], 'Reader')['secret'];
        self::assertSame([403, 'missing_scope'], [$this->http('POST', "$path/check", $reader)->status, $this->http('POST', "$path/dkim/rotate", $reader)->data()['code']]);
        $other = $this->tenant('Other Co');
        $otherSecret = $this->key($other, Scope::ALL)['secret'];
        $foreign = $this->http('POST', "/v1/tenants/{$other->publicId}/mail-domains/{$created->data()['id']}/dkim/rotate", $otherSecret);
        self::assertSame(404, $foreign->status);
        $this->assertMatchesResponseSchema('mail_domains.rotate_dkim', 404, $foreign->data());
        self::assertSame(404, $this->http('POST', "/v1/tenants/{$tenant->publicId}/mail-domains/{$created->data()['id']}/check", $otherSecret)->status);

        // Deleted: neither runs.
        $this->http('DELETE', $path, $secret);
        $deleted = $this->http('POST', "$path/check", $secret);
        self::assertSame([409, 'deleted'], [$deleted->status, $deleted->data()['code']]);
        $this->assertMatchesResponseSchema('mail_domains.check', 409, $deleted->data());
    }

    public function testAnMxHostThatIsNotAHostNameStopsTheStart(): void
    {
        $this->expectException(ConfigException::class);
        (new Services($this->configWith(['MAILSERVER_MX_HOST' => 'mx host']), $this->clock))->mailDomainService();
    }

    public function testAClientHostThatIsNotAHostNameStopsTheStart(): void
    {
        $this->expectException(ConfigException::class);
        $this->expectExceptionMessage('MAILSERVER_CLIENT_HOST');
        (new Services($this->configWith(['MAILSERVER_CLIENT_HOST' => 'localhost']), $this->clock))->mailDomainService();
    }

    public function testTheClientSetUpSrvRecordsAreCheckedAndOptional(): void
    {
        // M5.7 (#450): with the clients' host configured, three SRV records (RFC 6186, RFC 8314), optional; the POP3 one
        // where POP3 is served and published (#708), as autoconfig offers it
        $this->services = new Services($this->configWith(['MAILSERVER_MX_HOST' => 'mx.mailkern.example', 'MAILSERVER_CLIENT_HOST' => 'Mail.Mailkern.example.', 'MK_MAIL_POP3S_ADDR' => ':995', 'MK_MAIL_PUBLISH_POP3S' => '995']), $this->clock);
        $dns = new FakeDnsResolver();
        $this->services->useDnsResolver($dns);
        $tenant = $this->tenant('Mail Co');
        $secret = $this->key($tenant, Scope::ALL, 'Mail key')['secret'];
        $created = $this->http('POST', "/v1/tenants/{$tenant->publicId}/mail-domains", $secret, ['domain' => 'mail.example.com']);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('mail_domains.create', 201, $created->data());
        self::assertSame([
            ['mx', 'MX', 'mail.example.com', '10 mx.mailkern.example.', true],
            ['spf', 'TXT', 'mail.example.com', 'v=spf1 include:amazonses.com -all', true],
            ['dmarc', 'TXT', '_dmarc.mail.example.com', 'v=DMARC1; p=none; rua=mailto:dmarc@mail.example.com', true],
            ['srv_submissions', 'SRV', '_submissions._tcp.mail.example.com', '0 1 465 mail.mailkern.example.', false],
            ['srv_imaps', 'SRV', '_imaps._tcp.mail.example.com', '0 1 993 mail.mailkern.example.', false],
            ['srv_pop3s', 'SRV', '_pop3s._tcp.mail.example.com', '0 1 995 mail.mailkern.example.', false],
        ], array_map(static fn (array $r): array => [$r['purpose'], $r['type'], $r['name'], $r['value'], $r['required']], $created->data()['records']));

        // Every required record published, the SRV and Mailkern's DKIM records (#1863) not: complete all the same.
        $dns->publish('mail.example.com', 'MX', ['10 mx.mailkern.example']);
        $dns->publish('mail.example.com', 'TXT', ['v=spf1 include:amazonses.com -all']);
        $dns->publish('_dmarc.mail.example.com', 'TXT', ['v=DMARC1; p=quarantine']);
        $dns->publish('_imaps._tcp.mail.example.com', 'SRV', ['10 5 993 mail.mailkern.example']);
        $dns->publish('_pop3s._tcp.mail.example.com', 'SRV', ['0 0 0 .']);
        $path = "/v1/tenants/{$tenant->publicId}/mail-domains/{$created->data()['id']}";
        $checked = $this->http('POST', "$path/check", $secret);
        self::assertSame(200, $checked->status, $checked->body);
        $this->assertMatchesResponseSchema('mail_domains.check', 200, $checked->data());
        self::assertSame(['mx' => 'found', 'spf' => 'found', 'dmarc' => 'found', 'srv_submissions' => 'missing', 'srv_imaps' => 'found', 'srv_pop3s' => 'mismatch'],
            array_column($checked->data()['records'], 'status', 'purpose'));
        self::assertSame('complete', $checked->data()['dns_status'], 'the SRV and the DKIM records are optional');
        self::assertSame(['missing', 'missing'], array_column($checked->data()['dkim'], 'status'));
        self::assertStringContainsString('not offered', (string) $checked->data()['records'][5]['note']);
        self::assertSame('srv_pop3s', $this->db->value("SELECT purpose FROM mail_domain_records WHERE purpose = 'srv_pop3s'"), 'kept like the others');

        // A required record gone: incomplete again.
        $dns->remove('mail.example.com', 'MX');
        self::assertSame('incomplete', $this->http('POST', "$path/check", $secret)->data()['dns_status']);
    }

    public function testTheMailboxLifecycleOverHttp(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->key($tenant, Scope::ALL, 'Mail key')['secret'];
        $domain = $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes";

        $short = $this->http('POST', $base, $secret, ['address' => 'one@mail.example.com', 'password' => 'short']);
        self::assertSame(422, $short->status);
        $this->assertMatchesResponseSchema('mailboxes.create', 422, $short->data());
        $notOurs = $this->http('POST', $base, $secret, ['address' => 'one@elsewhere.example.org', 'password' => self::FIRST_PASSWORD]);
        self::assertSame([422, 'not_a_mail_domain'], [$notOurs->status, $notOurs->data()['errors'][0]['code'] ?? null], $notOurs->body);
        $badQuota = $this->http('POST', $base, $secret, ['address' => 'one@mail.example.com', 'password' => self::FIRST_PASSWORD, 'quota' => ['bytes' => -1]]);
        self::assertSame(422, $badQuota->status);

        $created = $this->http('POST', $base, $secret, [
            'address' => 'One@Mail.Example.com',
            'password' => self::FIRST_PASSWORD,
            'quota' => ['bytes' => 1048576, 'messages' => 0],
            'protocols' => ['smtp', 'imap'],
        ]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('mailboxes.create', 201, $created->data());
        $data = $created->data();
        self::assertSame(['one@mail.example.com', $domain->publicId, ['bytes' => 1048576, 'messages' => null], ['imap', 'smtp'], 'active'], [$data['address'], $data['mail_domain_id'], $data['quota'], $data['protocols'], $data['state']]);
        self::assertArrayNotHasKey('password', $data);
        self::assertArrayNotHasKey('password_hash', $data);
        $id = $data['id'];
        $path = "$base/$id";

        // What mk-mail is told: the mailbox, its quota, and a login with the password.
        $mailbox = $this->services->mailDirectory()->authenticate('one@mail.example.com', self::FIRST_PASSWORD, 'imap');
        self::assertSame([1048576, null], [$mailbox->quotaBytes, $mailbox->quotaMessages]);
        $this->assertRefused(fn () => $this->services->mailDirectory()->authenticate('one@mail.example.com', self::FIRST_PASSWORD, 'pop3'), 403, 'protocol_not_allowed');
        self::assertSame(1, $this->http('GET', "/v1/tenants/{$tenant->publicId}/mail-domains/{$domain->publicId}", $secret)->data()['mailbox_count']);

        $taken = $this->http('POST', $base, $secret, ['address' => 'one@mail.example.com', 'password' => self::FIRST_PASSWORD]);
        self::assertSame([409, 'address_taken'], [$taken->status, $taken->data()['code']]);
        $this->assertMatchesResponseSchema('mailboxes.create', 409, $taken->data());

        $got = $this->http('GET', $path, $secret);
        self::assertSame(200, $got->status);
        $this->assertMatchesResponseSchema('mailboxes.get', 200, $got->data());
        $list = $this->http('GET', $base, $secret, query: ['q' => 'one@']);
        self::assertSame([$id], array_column($list->data()['data'], 'id'));
        $this->assertMatchesResponseSchema('mailboxes.list', 200, $list->data());

        $noVersion = $this->http('PATCH', $path, $secret, ['state' => 'paused']);
        self::assertSame([428, 'version_required'], [$noVersion->status, $noVersion->data()['code']]);
        $this->assertMatchesResponseSchema('mailboxes.update', 428, $noVersion->data());
        $stale = $this->http('PATCH', $path, $secret, ['state' => 'paused'], ['If-Match' => '"v9"']);
        self::assertSame([412, 'version_mismatch'], [$stale->status, $stale->data()['code']]);
        $this->assertMatchesResponseSchema('mailboxes.update', 412, $stale->data());
        $readOnly = $this->http('PATCH', $path, $secret, ['address' => 'two@mail.example.com'], ['If-Match' => '"v1"']);
        self::assertSame([422, 'unknown_field'], [$readOnly->status, $readOnly->data()['errors'][0]['code'] ?? null]);

        $changed = $this->http('PATCH', $path, $secret, ['password' => self::NEW_PASSWORD, 'quota' => ['bytes' => null, 'messages' => 500], 'protocols' => ['imap', 'pop3', 'smtp'], 'state' => 'paused'], ['If-Match' => '"v1"']);
        self::assertSame(200, $changed->status, $changed->body);
        $this->assertMatchesResponseSchema('mailboxes.update', 200, $changed->data());
        self::assertSame([['bytes' => null, 'messages' => 500], ['imap', 'pop3', 'smtp'], 'paused', '"v2"'], [$changed->data()['quota'], $changed->data()['protocols'], $changed->data()['state'], $changed->headers['ETag']]);
        $this->assertRefused(fn () => $this->services->mailDirectory()->authenticate('one@mail.example.com', self::NEW_PASSWORD, 'imap'), 403, 'mailbox_paused');
        $active = $this->http('PATCH', $path, $secret, ['state' => 'active'], ['If-Match' => '"v2"']);
        self::assertSame(200, $active->status);
        $this->assertRefused(fn () => $this->services->mailDirectory()->authenticate('one@mail.example.com', self::FIRST_PASSWORD, 'imap'), 401, 'unauthenticated');
        self::assertSame('one@mail.example.com', $this->services->mailDirectory()->authenticate('one@mail.example.com', self::NEW_PASSWORD, 'pop3')->address);
        $unchanged = $this->http('PATCH', $path, $secret, ['state' => 'active'], ['If-Match' => '"v3"']);
        self::assertSame('"v3"', $unchanged->headers['ETag'], 'Nothing changed: the version stays.');

        // A mail domain with a live mailbox cannot be erased.
        $domainPath = "/v1/tenants/{$tenant->publicId}/mail-domains/{$domain->publicId}";
        $this->http('DELETE', $domainPath, $secret);
        self::assertNull($this->services->mailDirectory()->mailbox('one@mail.example.com'), 'Its domain deleted, the mailbox is not known to mk-mail.');
        $blocked = $this->http('POST', "$domainPath/permanent-delete/preview", $secret);
        self::assertSame([null, 'mailbox', 1], [$blocked->data()['confirm_token'], $blocked->data()['blocked_by'][0]['type'] ?? null, $blocked->data()['blocked_by'][0]['count'] ?? null], $blocked->body);
        $this->http('POST', "$domainPath/restore", $secret);

        $deleted = $this->http('DELETE', $path, $secret);
        self::assertSame(200, $deleted->status);
        $this->assertMatchesResponseSchema('mailboxes.delete', 200, $deleted->data());
        self::assertNull($this->services->mailDirectory()->mailbox('one@mail.example.com'));
        $restored = $this->http('POST', "$path/restore", $secret);
        self::assertSame(200, $restored->status, $restored->body);
        $this->assertMatchesResponseSchema('mailboxes.restore', 200, $restored->data());
        self::assertNotNull($this->services->mailDirectory()->mailbox('one@mail.example.com'));
        $again = $this->http('POST', "$path/restore", $secret);
        self::assertSame([409, 'not_deleted'], [$again->status, $again->data()['code']]);
        $this->assertMatchesResponseSchema('mailboxes.restore', 409, $again->data());

        // Deleted, the address is free again; restoring the old mailbox then conflicts.
        $this->http('DELETE', $path, $secret);
        $second = $this->http('POST', $base, $secret, ['address' => 'one@mail.example.com', 'password' => self::FIRST_PASSWORD]);
        self::assertSame(201, $second->status, $second->body);
        $conflict = $this->http('POST', "$path/restore", $secret);
        self::assertSame([409, 'restore_conflict'], [$conflict->status, $conflict->data()['code']]);

        $preview = $this->http('POST', "$path/permanent-delete/preview", $secret);
        self::assertSame(200, $preview->status, $preview->body);
        $this->assertMatchesResponseSchema('mailboxes.permanent_delete_preview', 200, $preview->data());
        self::assertContains('mail_store', array_column($preview->data()['will_delete'], 'type'));
        $unconfirmed = $this->http('DELETE', "$path/permanent", $secret);
        self::assertSame([428, 'confirmation_required'], [$unconfirmed->status, $unconfirmed->data()['code']]);
        $this->assertMatchesResponseSchema('mailboxes.delete_permanently', 428, $unconfirmed->data());
        $erased = $this->http('DELETE', "$path/permanent", $secret, null, ['Mailkern-Confirm' => (string) $preview->data()['confirm_token']]);
        self::assertSame(204, $erased->status, $erased->body);
        self::assertSame(404, $this->http('GET', $path, $secret)->status);

        // The domain's erase: blocked by the live second mailbox until it is deleted, then it takes the deleted one along.
        $this->http('DELETE', "$base/{$second->data()['id']}", $secret);
        $this->http('DELETE', $domainPath, $secret);
        $domainPreview = $this->http('POST', "$domainPath/permanent-delete/preview", $secret);
        self::assertSame([[], 'mailbox', 1], [$domainPreview->data()['blocked_by'], $domainPreview->data()['will_delete'][0]['type'], $domainPreview->data()['will_delete'][0]['count']], $domainPreview->body);
        self::assertSame(204, $this->http('DELETE', "$domainPath/permanent", $secret, null, ['Mailkern-Confirm' => (string) $domainPreview->data()['confirm_token']])->status);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailboxes'));

        // No password, not even a hash, in any audit event.
        $audit = implode("\n", array_map('strval', $this->db->column('SELECT detail FROM audit_events')));
        foreach ([self::FIRST_PASSWORD, self::NEW_PASSWORD, '$argon2id$'] as $secretText) {
            self::assertStringNotContainsString($secretText, $audit);
        }
    }

    /** M5.2: aliases are a list on the mailbox, the whole list each time, checked against domains, mailboxes and other aliases. */
    public function testAliasesOverHttp(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->key($tenant, Scope::ALL, 'Mail key')['secret'];
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'second.example.org']);
        $other = $this->tenant('Other Co');
        $this->services->mailDomainService()->create($this->operatorActor(), $other->publicId, ['domain' => 'other.example.net']);
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes";

        $created = $this->http('POST', $base, $secret, ['address' => 'one@mail.example.com', 'password' => self::FIRST_PASSWORD, 'aliases' => ['Hello@mail.example.com', 'one@second.example.org', 'hello@mail.example.com']]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('mailboxes.create', 201, $created->data());
        self::assertSame(['hello@mail.example.com', 'one@second.example.org'], $created->data()['aliases'], 'lower case, repeats once, sorted');
        $path = "$base/{$created->data()['id']}";
        $two = $this->http('POST', $base, $secret, ['address' => 'two@mail.example.com', 'password' => self::FIRST_PASSWORD])->data();

        // refused: a format, too many, another tenant's domain, its own address, a mailbox's address, another mailbox's alias
        $refusals = [
            [['not an address'], 422, 'format'],
            [array_map(static fn (int $i): string => "a$i@mail.example.com", range(1, 21)), 422, null],
            [['one@other.example.net'], 422, 'not_a_mail_domain'],
            [['one@mail.example.com'], 422, 'own_address'],
            [['two@mail.example.com'], 409, 'address_taken'],
        ];
        foreach ($refusals as [$aliases, $status, $code]) {
            $r = $this->http('PATCH', $path, $secret, ['aliases' => $aliases], ['If-Match' => '"v1"']);
            self::assertSame($status, $r->status, $r->body);
            if ($code !== null) {
                self::assertSame($code, $status === 409 ? $r->data()['code'] : ($r->data()['errors'][0]['code'] ?? null), $r->body);
            }
            $this->assertMatchesResponseSchema('mailboxes.update', $status, $r->data());
        }
        $theirs = $this->http('PATCH', "$base/{$two['id']}", $secret, ['aliases' => ['hello@mail.example.com']], ['If-Match' => '"v1"']);
        self::assertSame([409, 'address_taken'], [$theirs->status, $theirs->data()['code']]);
        $asMailbox = $this->http('POST', $base, $secret, ['address' => 'hello@mail.example.com', 'password' => self::FIRST_PASSWORD]);
        self::assertSame([409, 'address_taken'], [$asMailbox->status, $asMailbox->data()['code']], 'an alias is not free for a mailbox');

        // only aliases change: the version moves; the audit names what was added and removed
        $changed = $this->http('PATCH', $path, $secret, ['aliases' => ['hello@mail.example.com', 'sales@mail.example.com']], ['If-Match' => '"v1"']);
        self::assertSame([200, '"v2"', ['hello@mail.example.com', 'sales@mail.example.com']], [$changed->status, $changed->headers['ETag'], $changed->data()['aliases']], $changed->body);
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mailbox.updated' ORDER BY id DESC LIMIT 1"), true);
        self::assertSame(['added' => ['sales@mail.example.com'], 'removed' => ['one@second.example.org']], $detail['aliases'] ?? null);
        $same = $this->http('PATCH', $path, $secret, ['aliases' => ['sales@mail.example.com', 'hello@mail.example.com']], ['If-Match' => '"v2"']);
        self::assertSame('"v2"', $same->headers['ETag'], 'the same set: nothing changed');
        self::assertSame(['hello@mail.example.com', 'sales@mail.example.com'], $this->http('GET', $path, $secret)->data()['aliases']);

        // a deleted mailbox keeps its aliases: the address stays taken, and restoring it brings them back
        $this->http('DELETE', $path, $secret);
        self::assertNull($this->services->mailDirectory()->recipient('hello@mail.example.com'));
        self::assertSame(409, $this->http('PATCH', "$base/{$two['id']}", $secret, ['aliases' => ['hello@mail.example.com']], ['If-Match' => '"v1"'])->status);
        $this->http('POST', "$path/restore", $secret);
        self::assertSame($created->data()['id'], $this->services->mailDirectory()->recipient('hello@mail.example.com')?->publicId);

        // erasing it says the aliases go along, and frees their addresses
        $this->http('DELETE', $path, $secret);
        $preview = $this->http('POST', "$path/permanent-delete/preview", $secret)->data();
        self::assertSame(2, array_column($preview['will_delete'], 'count', 'type')['mail_alias'] ?? null, json_encode($preview));
        $this->http('DELETE', "$path/permanent", $secret, null, ['Mailkern-Confirm' => (string) $preview['confirm_token']]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_aliases'));
        self::assertSame(200, $this->http('PATCH', "$base/{$two['id']}", $secret, ['aliases' => ['hello@mail.example.com']], ['If-Match' => '"v1"'])->status);
    }

    /** M5.2: app passwords: made by Mailkern, shown once, at most 10, revoked by deleting; over HTTP and MCP. */
    public function testAppPasswordsOverHttpAndMcp(): void
    {
        $tenant = $this->tenant('Mail Co');
        $key = $this->key($tenant, Scope::ALL, 'Mail key');
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => self::FIRST_PASSWORD]);
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/{$mailbox->publicId}/app-passwords";

        foreach ([[], ['name' => ''], ['name' => str_repeat('x', 101)], ['name' => 'Phone', 'password' => 'mailkern-chosen-one']] as $body) {
            $bad = $this->http('POST', $base, $key['secret'], $body);
            self::assertSame(422, $bad->status, $bad->body);
            $this->assertMatchesResponseSchema('mailbox_app_passwords.create', 422, $bad->data());
        }
        $created = $this->http('POST', $base, $key['secret'], ['name' => 'Phone']);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('mailbox_app_passwords.create', 201, $created->data());
        $password = (string) $created->data()['password'];
        self::assertSame(['Phone', $mailbox->publicId, null], [$created->data()['app_password']['name'], $created->data()['app_password']['mailbox_id'], $created->data()['app_password']['last_used_at']]);
        self::assertSame('one@mail.example.com', $this->services->mailDirectory()->authenticate('one@mail.example.com', $password, 'imap')->address);

        $list = $this->http('GET', $base, $key['secret']);
        self::assertSame(200, $list->status);
        $this->assertMatchesResponseSchema('mailbox_app_passwords.list', 200, $list->data());
        self::assertStringNotContainsString($password, $list->body);
        self::assertStringNotContainsString(substr($password, 0, 4) . '"', $list->body, 'not even the selector');
        self::assertNotNull($list->data()['data'][0]['last_used_at']);

        // at most 10
        for ($i = 2; $i <= 10; $i++) {
            self::assertSame(201, $this->http('POST', $base, $key['secret'], ['name' => "Device $i"])->status);
        }
        $full = $this->http('POST', $base, $key['secret'], ['name' => 'Eleventh']);
        self::assertSame([409, 'limit_reached'], [$full->status, $full->data()['code']]);
        $this->assertMatchesResponseSchema('mailbox_app_passwords.create', 409, $full->data());

        // revoke: 204, then 404; the audit names it and never the password
        $id = $created->data()['app_password']['id'];
        self::assertSame(204, $this->http('DELETE', "$base/$id", $key['secret'])->status);
        $gone = $this->http('DELETE', "$base/$id", $key['secret']);
        self::assertSame(404, $gone->status);
        $this->assertMatchesResponseSchema('mailbox_app_passwords.delete', 404, $gone->data());
        $this->assertRefused(fn () => $this->services->mailDirectory()->authenticate('one@mail.example.com', $password, 'imap'), 401, 'unauthenticated');
        self::assertSame(['mailbox.app_password_created', 'mailbox.app_password_revoked'], array_values(array_unique(array_map('strval', $this->db->column("SELECT action FROM audit_events WHERE action LIKE 'mailbox.app_password%' ORDER BY id")))));
        self::assertStringNotContainsString(substr($password, 5), implode("\n", array_map('strval', $this->db->column('SELECT detail FROM audit_events'))));

        // a deleted mailbox takes no new ones; its erase names them
        $this->services->mailboxService()->delete($this->operatorActor(), $tenant->publicId, $mailbox->publicId);
        self::assertSame([409, 'deleted'], [$this->http('POST', $base, $key['secret'], ['name' => 'Late'])->status, $this->http('POST', $base, $key['secret'], ['name' => 'Late'])->data()['code']]);
        $plan = $this->services->mailboxService()->previewHardDelete($this->operatorActor(), $tenant->publicId, $mailbox->publicId);
        self::assertSame(9, array_column($plan['will_delete'], 'count', 'type')['mailbox_app_password'] ?? null);

        // over MCP: the tools exist, and the password comes back once
        $this->services->mailboxService()->restore($this->operatorActor(), $tenant->publicId, $mailbox->publicId);
        $first = $this->http('GET', $base, $key['secret'])->data()['data'][0]['id'];
        $this->http('DELETE', "$base/$first", $key['secret']);
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'mailbox_app_passwords_create', 'arguments' => ['tenant' => $tenant->publicId, 'mailbox' => $mailbox->publicId, 'name' => 'Agent']]], $key['actor']);
        $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        self::assertFalse($result['isError'] ?? false, json_encode($result));
        self::assertMatchesRegularExpression('/^[A-HJ-NP-Za-km-z2-9]{4}(-[A-HJ-NP-Za-km-z2-9]{4}){4}$/', (string) $result['structuredContent']['password']);
        $tools = json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $key['actor']), JSON_THROW_ON_ERROR), true)['result']['tools'];
        foreach (['list', 'create', 'delete'] as $verb) {
            self::assertContains("mailbox_app_passwords_$verb", array_column($tools, 'name'));
        }
    }

    /** M5.3: a mailbox's sending against its limits, read over HTTP and MCP; counted as the limits count. */
    public function testSendUsageOverHttpAndMcp(): void
    {
        $tenant = $this->tenant('Mail Co');
        $key = $this->key($tenant, Scope::ALL, 'Mail key');
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => self::FIRST_PASSWORD, 'send_limits' => ['per_hour' => 5, 'per_day' => 8]]);
        $path = "/v1/tenants/{$tenant->publicId}/mailboxes/{$mailbox->publicId}/send-usage";

        $this->clock->set(new \DateTimeImmutable('2026-12-04 08:20:00', new \DateTimeZone('UTC')));
        $fresh = $this->http('GET', $path, $key['secret']);
        self::assertSame(200, $fresh->status, $fresh->body);
        $this->assertMatchesResponseSchema('mailboxes.send_usage', 200, $fresh->data());
        self::assertSame([0, 0, [], ['per_hour' => 5, 'per_day' => 8], '2026-12-04T08:00:00.000Z', '2026-12-04T00:00:00.000Z'], [$fresh->data()['this_hour']['recipients'], $fresh->data()['today']['recipients'], $fresh->data()['hours'], $fresh->data()['send_limits'], $fresh->data()['this_hour']['start'], $fresh->data()['today']['start']]);

        $limits = $this->services->sendLimits();
        self::assertNull($limits->take($mailbox->id, $tenant->id, ['a@elsewhere.example.org', 'b@elsewhere.example.org']));
        $this->clock->set(new \DateTimeImmutable('2026-12-04 09:10:00', new \DateTimeZone('UTC')));
        self::assertNull($limits->take($mailbox->id, $tenant->id, ['c@elsewhere.example.org', 'd@elsewhere.example.org', 'e@elsewhere.example.org']));
        self::assertNotNull($limits->take($mailbox->id, $tenant->id, ['f@elsewhere.example.org', 'g@elsewhere.example.org', 'h@elsewhere.example.org']), 'past the hourly limit');

        $usage = $this->http('GET', $path, $key['secret'])->data();
        $this->assertMatchesResponseSchema('mailboxes.send_usage', 200, $usage);
        self::assertSame([3, 3, 5, 200], [$usage['this_hour']['recipients'], $usage['this_hour']['new_recipients'], $usage['today']['recipients'], $usage['this_hour']['new_recipients_limit']]);
        self::assertSame([['2026-12-04T09:00:00.000Z', 3, true], ['2026-12-04T08:00:00.000Z', 2, false]], array_map(static fn (array $h): array => [$h['start'], $h['recipients'], $h['limit_reached']], $usage['hours']));

        // a new day: today starts at 0; yesterday's hours stay in the last 24
        $this->clock->set(new \DateTimeImmutable('2026-12-05 00:30:00', new \DateTimeZone('UTC')));
        $next = $this->http('GET', $path, $key['secret'])->data();
        self::assertSame([0, 0, 2], [$next['this_hour']['recipients'], $next['today']['recipients'], count($next['hours'])]);
        $this->clock->set(new \DateTimeImmutable('2026-12-05 09:30:00', new \DateTimeZone('UTC')));
        self::assertSame([], $this->http('GET', $path, $key['secret'])->data()['hours'], 'older than 24 hours');

        // paused for sending: said with its reason
        $this->services->mailboxService()->update($this->operatorActor(), $tenant->publicId, $mailbox->publicId, 1, ['sending_paused' => true]);
        $paused = $this->http('GET', $path, $key['secret'])->data();
        self::assertTrue($paused['sending_paused']);
        self::assertStringStartsWith('paused by ', (string) $paused['sending_paused_reason']);

        // MCP, and another tenant's key reaches nothing
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'mailboxes_send_usage', 'arguments' => ['tenant' => $tenant->publicId, 'mailbox' => $mailbox->publicId]]], $key['actor']);
        self::assertSame('mailbox_send_usage', json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result']['structuredContent']['object'] ?? null);
        $other = $this->key($this->tenant('Other Co'), Scope::ALL, 'Other key')['secret'];
        self::assertSame(404, $this->http('GET', $path, $other)->status);
    }

    /** M5.3: every app password of a mailbox revoked in one call; the mailbox's own password stays. */
    public function testRevokeAllAppPasswordsOverHttpAndMcp(): void
    {
        $tenant = $this->tenant('Mail Co');
        $key = $this->key($tenant, Scope::ALL, 'Mail key');
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => self::FIRST_PASSWORD]);
        $other = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'two@mail.example.com', 'password' => self::FIRST_PASSWORD]);
        $service = $this->services->mailboxAppPasswordService();
        $passwords = array_map(fn (string $name): string => $service->create($this->operatorActor(), $tenant->publicId, $mailbox->publicId, ['name' => $name])['password'], ['Phone', 'Laptop', 'Tablet']);
        $kept = $service->create($this->operatorActor(), $tenant->publicId, $other->publicId, ['name' => 'Phone'])['password'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/{$mailbox->publicId}/app-passwords";

        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@mail-co.example'));
        self::assertSame(403, $this->httpAs($viewer, 'DELETE', $base)->status);

        $revoked = $this->http('DELETE', $base, $key['secret']);
        self::assertSame(200, $revoked->status, $revoked->body);
        $this->assertMatchesResponseSchema('mailbox_app_passwords.revoke_all', 200, $revoked->data());
        self::assertSame(['mailbox_app_passwords_revoked', $mailbox->publicId, 3], [$revoked->data()['object'], $revoked->data()['mailbox_id'], $revoked->data()['revoked']]);
        foreach ($passwords as $password) {
            $this->assertRefused(fn () => $this->services->mailDirectory()->authenticate('one@mail.example.com', $password, 'imap'), 401, 'unauthenticated');
        }
        self::assertSame('one@mail.example.com', $this->services->mailDirectory()->authenticate('one@mail.example.com', self::FIRST_PASSWORD, 'imap')->address, 'its own password stays');
        self::assertSame('two@mail.example.com', $this->services->mailDirectory()->authenticate('two@mail.example.com', $kept, 'imap')->address, 'another mailbox is untouched');
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mailbox.app_passwords_revoked'"), true);
        self::assertSame(['Phone', 'Laptop', 'Tablet'], array_column($detail['app_passwords'] ?? [], 'name'));

        // again: none left, and that is an answer; no second audit event
        self::assertSame(0, $this->http('DELETE', $base, $key['secret'])->data()['revoked']);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.app_passwords_revoked'"));

        // MCP; another tenant's key gets 404 and revokes nothing
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'mailbox_app_passwords_revoke_all', 'arguments' => ['tenant' => $tenant->publicId, 'mailbox' => $other->publicId]]], $key['actor']);
        self::assertSame(1, json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result']['structuredContent']['revoked'] ?? null);
        $service->create($this->operatorActor(), $tenant->publicId, $mailbox->publicId, ['name' => 'Again']);
        $stranger = $this->key($this->tenant('Other Co'), Scope::ALL, 'Other key')['secret'];
        self::assertSame(404, $this->http('DELETE', $base, $stranger)->status);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_app_passwords'));
    }

    public function testARefusedPasswordIsNeverRepeated(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->key($tenant, Scope::ALL)['secret'];
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $tooLong = str_repeat('mailkern-long-', 80);
        foreach ([['password' => 'mailkern-x'], ['password' => $tooLong], ['password' => 12345678901234]] as $body) {
            $response = $this->http('POST', "/v1/tenants/{$tenant->publicId}/mailboxes", $secret, ['address' => 'one@mail.example.com'] + $body);
            self::assertSame(422, $response->status, $response->body);
            self::assertStringNotContainsString((string) $body['password'], $response->body);
        }
    }

    public function testDeletedTenantsAndDomainsRefuseNewRecords(): void
    {
        $tenant = $this->tenant('Mail Co');
        $actor = $this->operatorActor();
        $domain = $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => self::FIRST_PASSWORD]);
        $this->services->mailboxService()->delete($actor, $tenant->publicId, $mailbox->publicId);
        $this->services->mailDomainService()->delete($actor, $tenant->publicId, $domain->publicId);
        $this->assertRefused(fn () => $this->services->mailboxService()->restore($actor, $tenant->publicId, $mailbox->publicId), 409, 'parent_deleted');
        $this->assertRefused(fn () => $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'two@mail.example.com', 'password' => self::FIRST_PASSWORD]), 422, 'validation_failed');

        $this->services->tenantService()->delete($actor, $tenant->publicId);
        $this->assertRefused(fn () => $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => 'late.example.com']), 409, 'parent_deleted');
        $this->assertRefused(fn () => $this->services->mailDomainService()->restore($actor, $tenant->publicId, $domain->publicId), 409, 'parent_deleted');

        // The tenant's erase names its mail domains and mailboxes.
        $plan = $this->services->tenantService()->plan($this->services->tenantRepository()->find($tenant->publicId) ?? self::fail('tenant'));
        $deletes = array_column($plan->toApi()['will_delete'], 'count', 'type');
        self::assertSame([1, 1], [$deletes['mail_domain'] ?? null, $deletes['mailbox'] ?? null]);
    }

    public function testMembersAndViewersReadButDoNotChangeMail(): void
    {
        $tenant = $this->tenant('Mail Co');
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role, "$role@mail-co.example"));
            self::assertSame(200, $this->httpAs($session, 'GET', "/v1/tenants/{$tenant->publicId}/mail-domains")->status);
            self::assertSame(200, $this->httpAs($session, 'GET', "/v1/tenants/{$tenant->publicId}/mailboxes")->status);
            $refused = $this->httpAs($session, 'POST', "/v1/tenants/{$tenant->publicId}/mailboxes", ['address' => 'one@mail.example.com', 'password' => self::FIRST_PASSWORD]);
            self::assertSame([403, 'missing_scope'], [$refused->status, $refused->data()['code'] ?? null], $role);
        }
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@mail-co.example'));
        self::assertSame(201, $this->httpAs($owner, 'POST', "/v1/tenants/{$tenant->publicId}/mailboxes", ['address' => 'one@mail.example.com', 'password' => self::FIRST_PASSWORD])->status);
    }

    public function testTheToolsOverMcp(): void
    {
        $tenant = $this->tenant('Mail Co');
        $actor = $this->key($tenant, Scope::ALL, 'Mail key')['actor'];
        $call = function (string $name, array $arguments) use ($actor): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $actor);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $tools = json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $actor), JSON_THROW_ON_ERROR), true)['result']['tools'];
        $names = array_column($tools, 'name');
        foreach (['mail_domains', 'mailboxes'] as $resource) {
            foreach (['list', 'create', 'get', 'update', 'delete', 'restore', 'delete_permanently'] as $verb) {
                self::assertContains("{$resource}_$verb", $names);
            }
        }
        self::assertContains('mail_domains_check', $names);
        self::assertContains('mail_domains_rotate_dkim', $names);
        self::assertStringNotContainsString('$ref', json_encode($tools, JSON_THROW_ON_ERROR), 'Every tool schema stands on its own.');

        $domain = $call('mail_domains_create', ['tenant' => $tenant->publicId, 'domain' => 'mail.example.com']);
        self::assertFalse($domain['isError'] ?? false, json_encode($domain));
        $created = $call('mailboxes_create', ['tenant' => $tenant->publicId, 'address' => 'one@mail.example.com', 'password' => self::FIRST_PASSWORD, 'quota' => ['messages' => 100]]);
        self::assertFalse($created['isError'] ?? false, json_encode($created));
        self::assertStringNotContainsString(self::FIRST_PASSWORD, json_encode($created, JSON_THROW_ON_ERROR));
        $id = $created['structuredContent']['id'];
        $updated = $call('mailboxes_update', ['tenant' => $tenant->publicId, 'mailbox' => $id, 'version' => 1, 'password' => self::NEW_PASSWORD]);
        self::assertSame(2, $updated['structuredContent']['version'] ?? null, json_encode($updated));
        self::assertSame('one@mail.example.com', $this->services->mailDirectory()->authenticate('one@mail.example.com', self::NEW_PASSWORD, 'smtp')->address);
        self::assertSame([$id], array_column($call('mailboxes_list', ['tenant' => $tenant->publicId])['structuredContent']['data'], 'id'));
        self::assertNotNull($call('mailboxes_delete', ['tenant' => $tenant->publicId, 'mailbox' => $id])['structuredContent']['deleted_at']);
        $preview = $call('mailboxes_delete_permanently', ['tenant' => $tenant->publicId, 'mailbox' => $id]);
        $token = $preview['structuredContent']['confirm_token'] ?? null;
        self::assertIsString($token, json_encode($preview));
        $call('mailboxes_delete_permanently', ['tenant' => $tenant->publicId, 'mailbox' => $id, 'confirm_token' => $token]);
        self::assertSame(404, $call('mailboxes_get', ['tenant' => $tenant->publicId, 'mailbox' => $id])['structuredContent']['status']);
    }
}
