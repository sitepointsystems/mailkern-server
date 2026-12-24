<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Kernel\Services;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The mail domain and mailbox pages (work item #417): the tabs, adding a domain and a mailbox with its password,
 * quota and protocols, editing without retyping the password, pausing, what a viewer sees, and another tenant's pages.
 */
final class MailPagesTest extends AppTestCase
{
    private const string MAILBOX_PASSWORD = 'mailkern-page-password';

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    public function testAnOwnerAddsADomainAndAMailboxAndEditsIt(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $domains = "/tenants/{$tenant->publicId}/mail-domains";
        $mailboxes = "/tenants/{$tenant->publicId}/mailboxes";

        $empty = $this->dom($this->browser($owner, 'GET', $domains));
        self::assertSame('Mail domains', trim((string) $empty->query('//h1')->item(0)?->textContent));
        self::assertSame(['Mail domains'], $this->texts($empty, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame(1, $empty->query('//*[@data-tenant-tabs]/a[normalize-space()="Mailboxes"]')->length);

        $bad = $this->browser($owner, 'POST', $domains, ['domain' => 'not a domain']);
        self::assertSame(422, $bad->status);
        self::assertStringContainsString('domain name', (string) $this->dom($bad)->query('//*[@data-error-for="domain"]')->item(0)?->textContent);
        $created = $this->browser($owner, 'POST', $domains, ['domain' => 'mail.example.com']);
        self::assertSame([303, $domains], [$created->status, $created->headers['Location'] ?? null], $created->body);
        $domainId = (string) $this->db->value('SELECT public_id FROM mail_domains');
        $list = $this->dom($this->browser($owner, 'GET', $domains));
        self::assertSame(['mail.example.com', 'On', '0'], array_slice($this->texts($list, "//tr[@data-row='$domainId']/td"), 0, 3));

        $form = $this->dom($this->browser($owner, 'GET', "$mailboxes/new"));
        self::assertSame(['imap', 'pop3', 'smtp', 'jmap', 'caldav'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($form->query('//input[@name="protocols[]"][@checked]/@value') ?: [])));
        // #778, #1491: no mail server here, so no extension's protocol is offered (ExtensionAbsentTest has one)
        self::assertSame(5, $form->query('//input[@name="protocols[]"]')->length);
        $short = $this->browser($owner, 'POST', $mailboxes, ['address' => 'one@mail.example.com', 'password' => 'short', 'bytes' => '', 'messages' => '', 'protocols' => ['imap'], 'state' => 'active']);
        self::assertSame(422, $short->status);
        self::assertStringNotContainsString('value="short"', $short->body, 'A refused password is not put back into the form.');
        $made = $this->browser($owner, 'POST', $mailboxes, ['address' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD, 'bytes' => '1048576', 'messages' => '', 'protocols' => ['imap', 'smtp'], 'state' => 'active']);
        self::assertSame(303, $made->status, $made->body);
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes');
        $rows = $this->dom($this->browser($owner, 'GET', $mailboxes));
        self::assertSame(['one@mail.example.com', 'None', 'Active', '1 MiB'], array_slice($this->texts($rows, "//tr[@data-row='$id']/td"), 0, 4));
        self::assertSame(['500 an hour · 2,000 a day'], $this->texts($rows, "//tr[@data-row='$id']/td[5]/span"), 'The default send limits.');
        self::assertSame(['imap', 'smtp'], $this->texts($rows, "//tr[@data-row='$id']/td[6]/span"));
        self::assertSame('one@mail.example.com', $this->services->mailDirectory()->authenticate('one@mail.example.com', self::MAILBOX_PASSWORD, 'imap')->address);

        $edit = $this->dom($this->browser($owner, 'GET', "$mailboxes/$id/edit"));
        self::assertSame(0, $edit->query('//input[@name="address"]')->length, 'The address cannot be edited.');
        self::assertSame('', (string) $edit->query('//input[@name="password"]/@value')->item(0)?->nodeValue, 'The password is never shown.');
        self::assertSame('1048576', $edit->query('//input[@name="bytes"]/@value')->item(0)?->nodeValue);
        self::assertSame('', $edit->query('//input[@name="per_hour"]/@value')->item(0)?->nodeValue, 'The default is a placeholder, not a stored value (#708).');
        self::assertSame('500 (the default)', $edit->query('//input[@name="per_hour"]/@placeholder')->item(0)?->nodeValue);
        self::assertSame(0, $edit->query('//input[@name="sending_paused"][@checked]')->length);
        $saved = $this->browser($owner, 'POST', "$mailboxes/$id", ['_version' => '1', 'password' => '', 'bytes' => '', 'messages' => '200', 'protocols' => ['imap', 'smtp'], 'state' => 'paused', 'per_hour' => '40', 'per_day' => '', 'sending_paused' => '1']);
        self::assertSame(303, $saved->status, $saved->body);
        self::assertSame([40, 2000], [(int) $this->db->value('SELECT send_limit_hour FROM mailboxes'), (int) $this->db->value('SELECT send_limit_day FROM mailboxes')], 'An empty limit is the default.');
        $paused = $this->dom($this->browser($owner, 'GET', $mailboxes));
        self::assertSame(['Paused for sending', 'paused by owner@example.com'], $this->texts($paused, "//tr[@data-row='$id']/td[5]/span"));
        self::assertSame([null, 200, 'paused'], [$this->db->value('SELECT quota_bytes FROM mailboxes'), (int) $this->db->value('SELECT quota_messages FROM mailboxes'), $this->db->value('SELECT state FROM mailboxes')]);
        $this->assertRefused(fn () => $this->services->mailDirectory()->authenticate('one@mail.example.com', self::MAILBOX_PASSWORD, 'imap'), 403, 'mailbox_paused');

        $domainEdit = $this->browser($owner, 'POST', "$domains/$domainId", ['_version' => '1']);
        self::assertSame(303, $domainEdit->status, $domainEdit->body);
        self::assertSame(0, (int) $this->db->value('SELECT inbound_enabled FROM mail_domains'), 'An unticked box turns inbound mail off.');

        // Another tenant's owner sees none of it.
        $other = $this->tenant('Other');
        $stranger = $this->signIn($this->member($other, 'owner', 'stranger@example.com'));
        self::assertSame(404, $this->browser($stranger, 'GET', $mailboxes)->status);
        self::assertSame(404, $this->browser($stranger, 'GET', "$mailboxes/$id/edit")->status);
    }

    public function testTheDomainPageShowsTheClientSetUpSrvRecordsAsOptional(): void
    {
        // M5.7 (#450): with the clients' host configured, the SRV records join the table, marked optional
        // POP3 served and published, so its record shows too (#708: as autoconfig offers it)
        $this->services = new Services($this->configWith(['MAILSERVER_CLIENT_HOST' => 'mail.mailkern.example', 'MK_MAIL_POP3S_ADDR' => ':995', 'MK_MAIL_PUBLISH_POP3S' => '995']), $this->clock);
        $dns = new FakeDnsResolver();
        $this->services->useDnsResolver($dns);
        $tenant = $this->tenant('Acme');
        $domain = $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/mail-domains/{$domain->publicId}";

        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['spf', 'dmarc', 'srv_submissions', 'srv_imaps', 'srv_pop3s'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//tr[@data-dns-record]/@data-dns-record') ?: [])));
        self::assertSame(['srv_submissions', 'srv_imaps', 'srv_pop3s'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//tr[@data-dns-record][.//*[@data-optional]]/@data-dns-record') ?: [])));
        self::assertSame(['_imaps._tcp.mail.example.com', '0 1 993 mail.mailkern.example.'], $this->texts($page, "//tr[@data-dns-record='srv_imaps']//code[starts-with(@id, 'd')]"));
        self::assertSame(1, $page->query('//*[@data-srv-help]')->length);
        self::assertStringContainsString('so autoconfig needs no record here', $this->texts($page, '//*[@data-srv-help]')[0] ?? '');
        self::assertStringContainsString('client set-up records', $this->texts($page, '//h2[contains(., "records to publish")]')[0] ?? '');

        foreach ($this->services->mailDomainService()->dkimRecords($domain) as $record) {
            $dns->publish((string) $record['name'], 'TXT', [(string) $record['value']]);
        }
        $dns->publish('mail.example.com', 'TXT', ['v=spf1 include:amazonses.com -all']);
        $dns->publish('_dmarc.mail.example.com', 'TXT', ['v=DMARC1; p=reject']);
        $dns->publish('_submissions._tcp.mail.example.com', 'SRV', ['0 1 465 smtp.example.net']);
        self::assertSame(303, $this->browser($owner, 'POST', "$at/check")->status);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame('complete', $page->query('//*[@data-dns-status]/@data-dns-status')->item(0)?->nodeValue, 'the SRV records are optional');
        self::assertSame(['found', 'found', 'mismatch', 'missing', 'missing'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//tr[@data-dns-record]/@data-record-status') ?: [])));
        self::assertStringContainsString('0 1 465 smtp.example.net', $this->texts($page, "//tr[@data-dns-record='srv_submissions']//*[@data-seen]")[0] ?? '');
        self::assertStringContainsString('points elsewhere', $this->texts($page, "//tr[@data-dns-record='srv_submissions']//*[@data-note]")[0] ?? '');
    }

    public function testTheDomainPageShowsTheDkimRecordsChecksAndRotates(): void
    {
        $dns = new FakeDnsResolver();
        $this->services->useDnsResolver($dns);
        $tenant = $this->tenant('Acme');
        $domain = $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $domains = "/tenants/{$tenant->publicId}/mail-domains";
        $at = "$domains/{$domain->publicId}";

        $list = $this->dom($this->browser($owner, 'GET', $domains));
        self::assertSame($at, $list->query("//tr[@data-row='{$domain->publicId}']//a[normalize-space()='mail.example.com']/@href")->item(0)?->nodeValue);
        self::assertSame(['Check now', 'Rotate DKIM keys'], array_values(array_filter($this->texts($list, "//*[@data-kebab-for='{$domain->publicId}']//*[@role='menuitem']"), static fn (string $t): bool => in_array($t, ['Check now', 'Rotate DKIM keys'], true))));

        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame('mail.example.com', trim((string) $page->query('//h1')->item(0)?->textContent));
        self::assertSame('not-found', $page->query('//*[@data-dkim-state]/@data-dkim-state')->item(0)?->nodeValue);
        // #670: SES signs with Easy DKIM; the page does not claim Mailkern's keys sign the mail.
        self::assertStringContainsString('SES signs it with the domain\'s Easy DKIM key', (string) $page->query('//*[@data-dkim-ses]')->item(0)?->textContent);
        self::assertStringNotContainsString('signs mail from this domain', html_entity_decode($this->browser($owner, 'GET', $at)->body));
        self::assertSame(['mailkern-202612e', 'mailkern-202612r'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//tr[@data-record]/@data-record') ?: [])));
        self::assertSame(['pending', 'pending'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//tr[@data-record]/@data-record-status') ?: [])));
        self::assertSame(4, $page->query('//tr[@data-record]//button[@data-copy]')->length);
        // #1863: both are marked optional, with why
        self::assertSame(2, $page->query('//tr[@data-record]//*[@data-optional]')->length);
        self::assertSame(['These records are for sending without SES, and mail works without them.'], $this->texts($page, '//*[@data-dkim-optional]'));
        // M2.7: SPF and DMARC (no MX without MAILSERVER_MX_HOST), pending until a check
        self::assertSame(['spf', 'dmarc'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//tr[@data-dns-record]/@data-dns-record') ?: [])));
        self::assertSame(['pending', 'pending'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//tr[@data-dns-record]/@data-record-status') ?: [])));
        self::assertSame(4, $page->query('//tr[@data-dns-record]//button[@data-copy]')->length);
        self::assertSame(0, $page->query('//*[@data-srv-help]')->length, 'no SRV records without MAILSERVER_CLIENT_HOST');
        self::assertSame("$at/dkim/rotate", $page->query("//*[@data-kebab-for='{$domain->publicId}']//*[@data-action='rotate']/@data-modal-url")->item(0)?->nodeValue);
        $this->assertRowMenusOutsideOverflow($this->browser($owner, 'GET', $at), 'the domain page');

        $records = $this->services->mailDomainService()->dkimRecords($domain);
        foreach ($records as $record) {
            $dns->publish((string) $record['name'], 'TXT', $record['algorithm'] === 'rsa-sha256' ? ['v=DKIM1; k=rsa; p=MIIBmailkernOther'] : [(string) $record['value']]);
        }
        $dns->publish('mail.example.com', 'TXT', ['v=spf1 include:amazonses.com -all']);
        $dns->publish('_dmarc.mail.example.com', 'TXT', ['v=DMARC1; p=none']);
        $modal = $this->browser($owner, 'GET', "$at/check");
        self::assertSame(200, $modal->status);
        self::assertStringContainsString('Check "mail.example.com" now?', html_entity_decode($modal->body));
        $checked = $this->browser($owner, 'POST', "$at/check");
        self::assertSame([303, $at], [$checked->status, $checked->headers['Location'] ?? null]);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame('ready', $page->query('//*[@data-dkim-state]/@data-dkim-state')->item(0)?->nodeValue);
        self::assertSame('complete', $page->query('//*[@data-dns-status]/@data-dns-status')->item(0)?->nodeValue, 'a DKIM record that differs does not count (#1863)');
        self::assertStringContainsString('Every required record is in place: SPF and DMARC.', (string) $page->query('//*[@data-toast="ok"]')->item(0)?->textContent);
        self::assertStringNotContainsString('Signs now', html_entity_decode($this->browser($owner, 'GET', $at)->body));
        self::assertSame(['found', 'mismatch'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//tr[@data-record]/@data-record-status') ?: [])));
        self::assertStringContainsString('MIIBmailkernOther', (string) $page->query("//tr[@data-record='mailkern-202612r']//*[@data-seen]")->item(0)?->textContent);
        self::assertSame(['found', 'found'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//tr[@data-dns-record]/@data-record-status') ?: [])));
        self::assertStringContainsString('v=DMARC1; p=none', (string) $page->query("//tr[@data-dns-record='dmarc']//*[@data-seen]")->item(0)?->textContent, 'their own record is shown');
        self::assertStringContainsString('Move to quarantine', (string) $page->query("//tr[@data-dns-record='dmarc']//*[@data-note]")->item(0)?->textContent);
        self::assertSame(0, $page->query("//tr[@data-dns-record='spf']//*[@data-seen]")->length, 'the same value is not shown twice');

        self::assertStringContainsString('Rotate the DKIM keys of "mail.example.com"?', html_entity_decode($this->browser($owner, 'GET', "$at/dkim/rotate")->body));
        self::assertSame(303, $this->browser($owner, 'POST', "$at/dkim/rotate")->status);
        self::assertSame(4, $this->dom($this->browser($owner, 'GET', $at))->query('//tr[@data-record]')->length);
        self::assertSame(303, $this->browser($owner, 'POST', "$at/dkim/rotate")->status, 'Refused, it is told on the page, not as an error page.');
        self::assertSame(4, (int) $this->db->value('SELECT COUNT(*) FROM mail_dkim_keys'));

        // A viewer sees the records but no buttons; another tenant sees nothing.
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $seen = $this->dom($this->browser($viewer, 'GET', $at));
        self::assertSame(4, $seen->query('//tr[@data-record]')->length);
        self::assertSame(0, $seen->query("//form[@data-check-form] | //*[@data-kebab-for='{$domain->publicId}']")->length);
        $this->browser($viewer, 'POST', "$at/check");
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mail_domain.checked'"), 'A viewer\'s check is refused.');
        $stranger = $this->signIn($this->member($this->tenant('Other'), 'owner', 'stranger@example.com'));
        self::assertSame(404, $this->browser($stranger, 'GET', $at)->status);
    }

    /** M5.1: inbound mail on and off from the domain's page and its row menu, and the DNS status in the list and on the page. */
    public function testInboundMailTurnsOffAndOnAndTheDnsStatusShows(): void
    {
        $dns = new FakeDnsResolver();
        $this->services->useDnsResolver($dns);
        $tenant = $this->tenant('Acme');
        $domain = $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $domains = "/tenants/{$tenant->publicId}/mail-domains";
        $at = "$domains/{$domain->publicId}";

        $list = $this->dom($this->browser($owner, 'GET', $domains));
        self::assertSame(['DNS records'], array_values(array_filter($this->texts($list, '//thead//th'), static fn (string $t): bool => $t === 'DNS records')));
        self::assertSame('unchecked', $list->query("//tr[@data-row='{$domain->publicId}']//*[@data-badge='unchecked']/@data-badge")->item(0)?->nodeValue);
        self::assertSame("$at/inbound", $list->query("//*[@data-kebab-for='{$domain->publicId}']//*[@data-action='inbound']/@data-modal-url")->item(0)?->nodeValue);
        self::assertSame(['Turn inbound mail off'], $this->texts($list, "//*[@data-kebab-for='{$domain->publicId}']//*[@data-action='inbound']"));

        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame('on', $page->query('//*[@data-inbound]/@data-inbound')->item(0)?->nodeValue);
        self::assertSame('unchecked', $page->query('//*[@data-dns-status]/@data-dns-status')->item(0)?->nodeValue);
        self::assertSame("$at/inbound", $page->query("//*[@data-kebab-for='{$domain->publicId}']//*[@data-action='inbound']/@data-modal-url")->item(0)?->nodeValue, 'The page\'s own menu has the switch.');

        // Off: the modal says what happens, and carries the state and the version.
        $modal = $this->dom($this->browser($owner, 'GET', "$at/inbound"));
        self::assertStringContainsString('Turn inbound mail off for "mail.example.com"?', (string) $modal->query('//h2')->item(0)?->textContent);
        self::assertSame(['off', '1'], [$modal->query('//input[@name="inbound"]/@value')->item(0)?->nodeValue, $modal->query('//input[@name="_version"]/@value')->item(0)?->nodeValue]);
        $off = $this->browser($owner, 'POST', "$at/inbound", ['inbound' => 'off', '_version' => '1']);
        self::assertSame([303, $at], [$off->status, $off->headers['Location'] ?? null]);
        self::assertSame(0, (int) $this->db->value('SELECT inbound_enabled FROM mail_domains'));
        self::assertNull($this->services->mailDirectory()->domain('mail.example.com'), 'The mail server is told no.');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mail_domain.updated'"));
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame('off', $page->query('//*[@data-inbound]/@data-inbound')->item(0)?->nodeValue);
        self::assertStringContainsString('Inbound mail is off', (string) $page->query('//*[@data-toast="ok"]')->item(0)?->textContent);

        // A stale page (the version it saw is gone) changes nothing; a bad value neither.
        $stale = $this->browser($owner, 'POST', "$at/inbound", ['inbound' => 'on', '_version' => '1']);
        self::assertSame(303, $stale->status);
        self::assertSame(0, (int) $this->db->value('SELECT inbound_enabled FROM mail_domains'));
        $this->browser($owner, 'POST', "$at/inbound", ['inbound' => 'maybe', '_version' => '2']);
        self::assertSame(0, (int) $this->db->value('SELECT inbound_enabled FROM mail_domains'));

        // On again, from the modal's own form.
        $modal = $this->dom($this->browser($owner, 'GET', "$at/inbound"));
        self::assertStringContainsString('Turn inbound mail on for "mail.example.com"?', (string) $modal->query('//h2')->item(0)?->textContent);
        self::assertSame(['on', '2'], [$modal->query('//input[@name="inbound"]/@value')->item(0)?->nodeValue, $modal->query('//input[@name="_version"]/@value')->item(0)?->nodeValue]);
        self::assertSame(303, $this->browser($owner, 'POST', "$at/inbound", ['inbound' => 'on', '_version' => '2'])->status);
        self::assertSame(1, (int) $this->db->value('SELECT inbound_enabled FROM mail_domains'));
        self::assertNotNull($this->services->mailDirectory()->domain('mail.example.com'));

        // A check with everything published: the status is complete, in the list and on the page.
        foreach ($this->services->mailDomainService()->dkimRecords($domain) as $record) {
            $dns->publish((string) $record['name'], 'TXT', [(string) $record['value']]);
        }
        $dns->publish('mail.example.com', 'TXT', ['v=spf1 include:amazonses.com -all']);
        $dns->publish('_dmarc.mail.example.com', 'TXT', ['v=DMARC1; p=quarantine']);
        self::assertSame(303, $this->browser($owner, 'POST', "$at/check")->status);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame('complete', $page->query('//*[@data-dns-status]/@data-dns-status')->item(0)?->nodeValue);
        self::assertStringContainsString('Last checked', (string) $page->query('//*[@data-dns-status]')->item(0)?->textContent);
        self::assertSame('complete', $this->dom($this->browser($owner, 'GET', $domains))->query("//tr[@data-row='{$domain->publicId}']//*[@data-badge='complete']/@data-badge")->item(0)?->nodeValue);

        // A viewer sees the state but has no switch and cannot use it; another tenant gets nothing.
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $seen = $this->dom($this->browser($viewer, 'GET', $at));
        self::assertSame('on', $seen->query('//*[@data-inbound]/@data-inbound')->item(0)?->nodeValue);
        self::assertSame(0, $seen->query("//*[@data-inbound-hint] | //*[@data-kebab-for='{$domain->publicId}']")->length);
        $this->browser($viewer, 'POST', "$at/inbound", ['inbound' => 'off', '_version' => '3']);
        self::assertSame(1, (int) $this->db->value('SELECT inbound_enabled FROM mail_domains'));
        $stranger = $this->signIn($this->member($this->tenant('Other'), 'owner', 'stranger@example.com'));
        $this->browser($stranger, 'POST', "$at/inbound", ['inbound' => 'off', '_version' => '3']);
        self::assertSame(1, (int) $this->db->value('SELECT inbound_enabled FROM mail_domains'));
        self::assertStringNotContainsString('mail.example.com', $this->browser($stranger, 'GET', "$at/inbound")->body, 'Another tenant\'s modal names nothing.');
    }

    public function testAViewerSeesMailboxesButCannotChangeThem(): void
    {
        $tenant = $this->tenant('Acme');
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD]);
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $page = $this->dom($this->browser($viewer, 'GET', "/tenants/{$tenant->publicId}/mailboxes"));
        self::assertSame(1, $page->query("//tr[@data-row='{$mailbox->publicId}']")->length);
        self::assertSame(['Mail defaults'], $this->texts($page, '//*[@data-header-actions]/a'), 'No create button; the Mail defaults page (#1550) is read only for a viewer.');
        self::assertSame(['App passwords'], $this->texts($page, "//*[@data-kebab-for='{$mailbox->publicId}']//*[@role='menuitem']"), 'Only the page to read.');
        // the app passwords page: read, but no form and no revoke
        $this->services->mailboxAppPasswordService()->create($this->operatorActor(), $tenant->publicId, $mailbox->publicId, ['name' => 'Phone']);
        $at = "/tenants/{$tenant->publicId}/mailboxes/{$mailbox->publicId}/app-passwords";
        $list = $this->dom($this->browser($viewer, 'GET', $at));
        self::assertSame(1, $list->query('//tr[@data-row]')->length);
        self::assertSame(0, $list->query('//*[@data-app-password-form]')->length);
        self::assertSame(0, $list->query('//*[@data-kebab-menu]')->length);
        $refused = $this->browser($viewer, 'POST', $at, ['name' => 'Sneaky']);
        self::assertSame(403, $refused->status);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_app_passwords'));
    }

    /** M5.2: aliases on the mailbox form, and a mailbox's app passwords: made and shown once, listed, revoked through a modal. */
    public function testAliasesAndAppPasswords(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailboxes = "/tenants/{$tenant->publicId}/mailboxes";

        $made = $this->browser($owner, 'POST', $mailboxes, ['address' => 'one@mail.example.com', 'aliases' => "hello@mail.example.com\nSales@mail.example.com", 'password' => self::MAILBOX_PASSWORD, 'bytes' => '', 'messages' => '', 'protocols' => ['imap', 'smtp'], 'state' => 'active']);
        self::assertSame(303, $made->status, $made->body);
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes');
        $rows = $this->dom($this->browser($owner, 'GET', $mailboxes));
        self::assertSame(['hello@mail.example.com', 'sales@mail.example.com'], $this->texts($rows, "//tr[@data-row='$id']/td[2]/span"));
        self::assertSame(['Edit', 'App passwords', 'Pause mailbox', 'Pause sending', 'Revoke all app passwords', 'Delete'], $this->texts($rows, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));

        // the edit form holds the list, one a line; a refused alias says why, and nothing changes
        $edit = $this->dom($this->browser($owner, 'GET', "$mailboxes/$id/edit"));
        self::assertSame("hello@mail.example.com\nsales@mail.example.com", $edit->query('//textarea[@name="aliases"]')->item(0)?->textContent);
        $bad = $this->browser($owner, 'POST', "$mailboxes/$id", ['_version' => '1', 'aliases' => "hello@mail.example.com\nhello@elsewhere.example.org", 'password' => '', 'bytes' => '', 'messages' => '', 'protocols' => ['imap', 'smtp'], 'state' => 'active', 'per_hour' => '', 'per_day' => '']);
        self::assertSame(422, $bad->status);
        self::assertStringContainsString("not one of this tenant's mail domains", (string) $this->dom($bad)->query('//*[@data-error-for="aliases"]')->item(0)?->textContent);
        $saved = $this->browser($owner, 'POST', "$mailboxes/$id", ['_version' => '1', 'aliases' => 'hello@mail.example.com', 'password' => '', 'bytes' => '', 'messages' => '', 'protocols' => ['imap', 'smtp'], 'state' => 'active', 'per_hour' => '', 'per_day' => '']);
        self::assertSame(303, $saved->status, $saved->body);
        self::assertSame(['hello@mail.example.com'], array_map('strval', $this->db->column('SELECT address FROM mail_aliases')));

        // app passwords: empty, then one made and shown once in the page's modal
        $at = "$mailboxes/$id/app-passwords";
        $empty = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['App passwords'], $this->texts($empty, '//h1'));
        self::assertSame(1, $this->dom($this->browser($owner, 'GET', $at))->query('//*[@data-empty]')->length);
        $noName = $this->browser($owner, 'POST', $at, ['name' => '']);
        self::assertSame(422, $noName->status);
        self::assertSame(1, $this->dom($noName)->query('//*[@data-error-for="name"]')->length);
        $created = $this->browser($owner, 'POST', $at, ['name' => 'Phone']);
        self::assertSame(200, $created->status, $created->body);
        $shown = $this->dom($created);
        $password = trim((string) $shown->query('//*[@data-secret-modal]//pre')->item(0)?->textContent);
        self::assertMatchesRegularExpression('/^[A-HJ-NP-Za-km-z2-9]{4}(-[A-HJ-NP-Za-km-z2-9]{4}){4}$/', $password);
        self::assertSame(['Copy the app password'], $this->texts($shown, '//*[@data-secret-modal]//h2'));
        self::assertSame('one@mail.example.com', $this->services->mailDirectory()->authenticate('one@mail.example.com', $password, 'imap')->address);
        $list = $this->browser($owner, 'GET', $at);
        self::assertStringNotContainsString($password, $list->body, 'shown once');
        $apId = (string) $this->db->value('SELECT public_id FROM mailbox_app_passwords');
        $listed = $this->dom($list);
        self::assertSame('Phone', $this->texts($listed, "//tr[@data-row='$apId']/td")[0] ?? null);
        self::assertNotSame('Never', $this->texts($listed, "//tr[@data-row='$apId']/td")[1] ?? null, 'it logged in');
        self::assertSame(['Revoke'], $this->texts($listed, "//*[@data-kebab-for='$apId']//*[@role='menuitem']"));
        $this->assertRowMenusOutsideOverflow($list, 'app passwords');

        // revoke: the modal says what happens, the post revokes it
        $modal = $this->dom($this->browser($owner, 'GET', "$at/$apId/revoke"));
        self::assertStringContainsString('Revoke the app password "Phone"?', (string) $modal->query('//h2')->item(0)?->textContent);
        $revoked = $this->browser($owner, 'POST', "$at/$apId/revoke");
        self::assertSame([303, $at], [$revoked->status, $revoked->headers['Location'] ?? null]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_app_passwords'));
        $this->assertRefused(fn () => $this->services->mailDirectory()->authenticate('one@mail.example.com', $password, 'imap'), 401, 'unauthenticated');
        $gone = $this->dom($this->browser($owner, 'GET', "$at/$apId/revoke"));
        self::assertSame(1, $gone->query('//*[contains(@class, "alert-error")]')->length);

        // another tenant's owner reaches none of it
        $stranger = $this->signIn($this->member($this->tenant('Other'), 'owner', 'stranger@example.com'));
        self::assertSame(404, $this->browser($stranger, 'GET', $at)->status);
        self::assertSame(404, $this->browser($stranger, 'POST', $at, ['name' => 'Sneaky'])->status);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_app_passwords'));
        self::assertSame(\Mailkern\MailServer\MailboxAppPasswordService::MAX_PER_MAILBOX, \Mailkern\Ui\MailboxPages::MAX_APP_PASSWORDS, 'The page hides the form where the API stops.');
    }

    /** M5.3: the mailbox's page (settings and sending) and its switches: logins, sending, all app passwords. */
    public function testTheMailboxPageAndItsSwitches(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'one@mail.example.com', 'aliases' => ['hello@mail.example.com'], 'password' => self::MAILBOX_PASSWORD, 'protocols' => ['imap', 'smtp'], 'quota' => ['bytes' => 1048576], 'send_limits' => ['per_hour' => 10, 'per_day' => 50]]);
        $apps = $this->services->mailboxAppPasswordService();
        $phone = $apps->create($this->operatorActor(), $tenant->publicId, $mailbox->publicId, ['name' => 'Phone'])['password'];
        $apps->create($this->operatorActor(), $tenant->publicId, $mailbox->publicId, ['name' => 'Laptop']);
        $this->clock->set(new \DateTimeImmutable('2026-12-04 08:20:00', new \DateTimeZone('UTC')));
        $this->services->sendLimits()->take($mailbox->id, $tenant->id, ['a@elsewhere.example.org', 'b@elsewhere.example.org', 'c@elsewhere.example.org']);
        $list = "/tenants/{$tenant->publicId}/mailboxes";
        $at = "$list/{$mailbox->publicId}";

        // the list links the address to the page
        $rows = $this->dom($this->browser($owner, 'GET', $list));
        self::assertSame($at, $rows->query("//tr[@data-row='{$mailbox->publicId}']//a")->item(0)?->attributes?->getNamedItem('href')?->nodeValue);

        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['one@mail.example.com'], $this->texts($page, '//h1'));
        self::assertStringContainsString('With IMAP, SMTP.', $this->texts($page, '//*[@data-logins]')[0] ?? '');
        self::assertSame(['2 app passwords'], $this->texts($page, '//*[@data-app-password-count]'));
        self::assertSame(['hello@mail.example.com alias'], $this->texts($page, '//*[@data-alias]'));
        self::assertSame(['Quota: 1 MiB.'], $this->texts($page, '//*[@data-quota]'));
        self::assertSame('3', $page->query('//*[@data-meter="hour"]//meter/@value')->item(0)?->nodeValue);
        self::assertSame('10', $page->query('//*[@data-meter="hour"]//meter/@max')->item(0)?->nodeValue);
        self::assertSame('50', $page->query('//*[@data-meter="day"]//meter/@max')->item(0)?->nodeValue);
        self::assertSame(1, $page->query('//*[@data-send-hours]//tr[@data-hour="2026-12-04T08:00:00.000Z"]')->length);
        self::assertSame(0, $page->query('//*[@data-paused-banner]')->length);
        self::assertSame(['Edit', 'App passwords', 'Pause mailbox', 'Pause sending', 'Revoke all app passwords'], $this->texts($page, "//*[@data-kebab-for='{$mailbox->publicId}']//*[@role='menuitem']"));
        $this->assertRowMenusOutsideOverflow($this->browser($owner, 'GET', $at), 'mailbox page');

        // pause the mailbox from the row menu, revoking its app passwords too; back to the list
        $modal = $this->dom($this->browser($owner, 'GET', "$at/state", query: ['from' => 'list']));
        self::assertStringContainsString('Pause the mailbox "one@mail.example.com"?', $this->texts($modal, '//h2')[0] ?? '');
        self::assertSame(['Also revoke its 2 app passwords (they do not come back on resume)'], $this->texts($modal, '//*[@data-revoke-too]'));
        self::assertSame($list, $modal->query('//input[@name="_back"]/@value')->item(0)?->nodeValue);
        $paused = $this->browser($owner, 'POST', "$at/state", ['state' => 'paused', '_version' => '1', '_back' => $list, 'revoke_app_passwords' => '1']);
        self::assertSame([303, $list], [$paused->status, $paused->headers['Location'] ?? null]);
        self::assertSame(['paused', 0], [$this->db->value('SELECT state FROM mailboxes'), (int) $this->db->value('SELECT COUNT(*) FROM mailbox_app_passwords')]);
        $this->assertRefused(fn () => $this->services->mailDirectory()->authenticate('one@mail.example.com', $phone, 'imap'), 401, 'unauthenticated');

        // a stale modal changes nothing; a _back elsewhere is not followed
        $stale = $this->browser($owner, 'POST', "$at/state", ['state' => 'active', '_version' => '1', '_back' => 'https://elsewhere.example.org/']);
        self::assertSame([303, $at], [$stale->status, $stale->headers['Location'] ?? null]);
        self::assertSame('paused', $this->db->value('SELECT state FROM mailboxes'));

        // the page says it is paused; resume it, then pause and resume its sending
        $pausedPage = $this->dom($this->browser($owner, 'GET', $at));
        self::assertStringContainsString('it cannot log in', $this->texts($pausedPage, '//*[@data-paused-banner]')[0] ?? '');
        self::assertContains('Resume mailbox', $this->texts($pausedPage, "//*[@data-kebab-for='{$mailbox->publicId}']//*[@role='menuitem']"));
        $version = (int) $this->db->value('SELECT version FROM mailboxes');
        self::assertSame(303, $this->browser($owner, 'POST', "$at/state", ['state' => 'active', '_version' => (string) $version])->status);
        self::assertSame('active', $this->db->value('SELECT state FROM mailboxes'));

        $sendingModal = $this->dom($this->browser($owner, 'GET', "$at/sending"));
        self::assertStringContainsString('Pause sending for "one@mail.example.com"?', $this->texts($sendingModal, '//h2')[0] ?? '');
        self::assertSame($at, $sendingModal->query('//input[@name="_back"]/@value')->item(0)?->nodeValue);
        self::assertSame(303, $this->browser($owner, 'POST', "$at/sending", ['sending' => 'pause', '_version' => (string) ($version + 1), '_back' => $at])->status);
        $sendingPaused = $this->dom($this->browser($owner, 'GET', $at));
        self::assertStringContainsString('Paused for sending since', $this->texts($sendingPaused, '//*[@data-paused-banner]')[0] ?? '');
        self::assertSame(1, $sendingPaused->query('//*[@data-sending="paused"]')->length);
        $resumeModal = $this->dom($this->browser($owner, 'GET', "$at/sending"));
        self::assertStringContainsString('It was paused by owner@example.com.', $this->texts($resumeModal, '//p')[0] ?? '');
        self::assertSame(303, $this->browser($owner, 'POST', "$at/sending", ['sending' => 'resume', '_version' => (string) ($version + 2)])->status);
        self::assertNull($this->db->value('SELECT sending_paused_at FROM mailboxes'));

        // revoke all: with none left the modal only says so; with one, it revokes it
        self::assertSame(0, $this->dom($this->browser($owner, 'GET', "$at/app-passwords/revoke-all"))->query('//form')->length);
        $apps->create($this->operatorActor(), $tenant->publicId, $mailbox->publicId, ['name' => 'Tablet']);
        $revokeModal = $this->dom($this->browser($owner, 'GET', "$at/app-passwords/revoke-all"));
        self::assertStringContainsString('Revoke all 1 app password of "one@mail.example.com"?', $this->texts($revokeModal, '//h2')[0] ?? '');
        $revoked = $this->browser($owner, 'POST', "$at/app-passwords/revoke-all", ['_back' => $at]);
        self::assertSame([303, $at], [$revoked->status, $revoked->headers['Location'] ?? null]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_app_passwords'));

        // a viewer sees the page without the switches; a stranger sees nothing
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $viewed = $this->dom($this->browser($viewer, 'GET', $at));
        self::assertSame(['one@mail.example.com'], $this->texts($viewed, '//h1'));
        self::assertSame(0, $viewed->query('//*[@data-kebab-menu]')->length);
        self::assertSame(303, $this->browser($viewer, 'POST', "$at/state", ['state' => 'paused', '_version' => (string) ($version + 3)])->status);
        self::assertSame('active', $this->db->value('SELECT state FROM mailboxes'), 'refused by the API');
        $stranger = $this->signIn($this->member($this->tenant('Other'), 'owner', 'stranger@example.com'));
        self::assertSame(404, $this->browser($stranger, 'GET', $at)->status);
        self::assertSame(303, $this->browser($stranger, 'POST', "$at/app-passwords/revoke-all")->status);
        $apps->create($this->operatorActor(), $tenant->publicId, $mailbox->publicId, ['name' => 'Kept']);
        self::assertSame(303, $this->browser($stranger, 'POST', "$at/app-passwords/revoke-all")->status);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_app_passwords'), 'a stranger revokes nothing');
    }
}
