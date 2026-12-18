<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * SMTP submission in the UI (slice 11): the tenant's SMTP tab shows how to sign in and the keys that may, and the
 * API keys form it opens has "Send by SMTP" ticked. A key made there is listed as one that can sign in.
 */
final class SmtpPagesTest extends AppTestCase
{
    public function testTheTabShowsTheSettingsAndOnlyTheKeysThatMaySignIn(): void
    {
        $tenant = $this->tenant('mailkern-acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'mailkern-owner@example.com'));
        $smtp = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');
        $this->key($tenant, [Scope::MESSAGES_WRITE], 'mailkern-api-only');
        $deleted = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-deleted');
        $this->services->apiKeyService()->delete($this->operatorActor(), $tenant->publicId, $deleted['id']);

        $response = $this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/smtp");
        self::assertSame(200, $response->status, $response->body);
        $page = $this->dom($response);
        self::assertStringContainsString('Send by SMTP', (string) $page->query('//*[@data-smtp-password]')->item(0)?->textContent);
        self::assertStringNotContainsString('platform operator publishes', $response->body);
        self::assertSame([$smtp['id']], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//*[@data-resource="smtp_keys"]//tr/@data-row'))));
        self::assertSame("/tenants/{$tenant->publicId}/api-keys/new?for=smtp", $page->query('//a[@data-create]/@href')->item(0)?->nodeValue);
        self::assertSame('SMTP', trim((string) $page->query('//*[@data-tenant-tabs]//a[contains(@href, "/smtp")]')->item(0)?->textContent));
        self::assertSame('0', $page->query('//*[@data-smtp-messages]/@data-smtp-messages')->item(0)?->nodeValue);
    }

    /**
     * Work item #707 (QA report 4): the server name, each way in with its port and a copy button, all from the
     * deployment's settings; a way in that is not published or not offered says so in a sentence.
     */
    public function testTheSettingsCardShowsWhatThisInstallationServes(): void
    {
        $this->services = new \Mailkern\Kernel\Services($this->configWith([
            'MAILSERVER_CLIENT_HOST' => 'mail.example.com',
            'MAILSERVER_CLIENT_IMAPS_PORT' => '', 'MAILSERVER_CLIENT_SUBMISSIONS_PORT' => '', 'MAILSERVER_CLIENT_SUBMISSION_PORT' => '',
            'MK_MAIL_SUBMISSIONS_ADDR' => ':465', 'MK_MAIL_PUBLISH_SUBMISSIONS' => '465',
            'MK_MAIL_SUBMISSION_ADDR' => ':587', 'MK_MAIL_PUBLISH_SUBMISSION' => '587',
            'MK_MAIL_IMAPS_ADDR' => ':993', 'MK_MAIL_PUBLISH_IMAPS' => '',
            'MK_MAIL_POP3S_ADDR' => '', 'MK_MAIL_CALDAV_ADDR' => ':8444', 'MK_MAIL_CARDDAV_ADDR' => '',
        ]), $this->clock);
        $tenant = $this->tenant('mailkern-acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'mailkern-owner@example.com'));
        $page = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/smtp"));

        self::assertSame('mail.example.com', trim((string) $page->query('//*[@data-smtp-host]')->item(0)?->textContent));
        self::assertSame('#smtp-host', $page->query('//button[@data-copy="#smtp-host"]/@data-copy')->item(0)?->nodeValue);
        $rows = [];
        foreach ($page->query('//*[@data-smtp-ports]//tr[@data-port]') ?: [] as $row) {
            \assert($row instanceof \DOMElement);
            $rows[$row->getAttribute('data-port')] = [$row->getAttribute('data-state'), trim((string) $page->query('.//*[@data-port-number]', $row)->item(0)?->textContent)];
        }
        self::assertSame([
            'submissions' => ['on', '465'], 'submission' => ['on', '587'], 'imaps' => ['unpublished', ''], 'pop3s' => ['off', ''],
            'caldav' => ['on', ''], 'carddav' => ['off', ''],
        ], $rows);
        self::assertSame(1, $page->query('//tr[@data-port="submission"]//button[@data-copy="#smtp-port-submission"]')->length);
        self::assertStringContainsString('does not publish its port (993', (string) $page->query('//tr[@data-port="imaps"]//*[@data-port-note]')->item(0)?->textContent);
        self::assertStringContainsString('Not offered', (string) $page->query('//tr[@data-port="pop3s"]//*[@data-port-note]')->item(0)?->textContent);
        self::assertSame('https://mail.example.com/.well-known/caldav', trim((string) $page->query('//*[@data-dav-url]')->item(0)?->textContent));
        self::assertStringContainsString('full address as the user name', (string) $page->query('//*[@data-smtp-user]')->item(0)?->textContent);
    }

    public function testWithoutAMailHostThePageSaysSo(): void
    {
        $this->services = new \Mailkern\Kernel\Services($this->configWith(['MAILSERVER_CLIENT_HOST' => '']), $this->clock);
        $tenant = $this->tenant('mailkern-acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'mailkern-owner@example.com'));
        $page = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/smtp"));
        self::assertSame(1, $page->query('//*[@data-smtp-no-host]')->length);
        self::assertSame(0, $page->query('//*[@data-smtp-ports]')->length);
    }

    public function testAViewerReadsTheTabButIsNotOfferedToCreateAKey(): void
    {
        $tenant = $this->tenant('mailkern-acme');
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'mailkern-viewer@example.com'));
        $page = $this->dom($this->browser($viewer, 'GET', "/tenants/{$tenant->publicId}/smtp"));
        self::assertSame(0, $page->query('//a[@data-create]')->length);
        self::assertSame(1, $page->query('//*[@data-smtp-keys]//*[@data-empty]')->length);

        // Another tenant's tab is not there for this person.
        $other = $this->tenant('mailkern-other');
        self::assertSame(404, $this->browser($viewer, 'GET', "/tenants/{$other->publicId}/smtp")->status);
    }

    public function testTheFormFromTheTabMakesAKeyThatSignsIn(): void
    {
        $tenant = $this->tenant('mailkern-acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'mailkern-owner@example.com'));

        $form = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/api-keys/new", [], ['for' => 'smtp']));
        self::assertSame('SMTP', $form->query('//input[@name="name"]/@value')->item(0)?->nodeValue);
        $ticked = array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($form->query('//input[@name="scopes[]"][@checked]/@value')));
        self::assertSame([Scope::SMTP_SEND], $ticked);

        $created = $this->browser($owner, 'POST', "/tenants/{$tenant->publicId}/api-keys", ['name' => 'mailkern-smtp-from-ui', 'scopes' => [Scope::SMTP_SEND]]);
        self::assertContains($created->status, [200, 201, 303], $created->body);
        $exists = (string) $this->db->value("SELECT 1 FROM api_keys WHERE name = 'mailkern-smtp-from-ui'");
        self::assertSame('1', $exists);
        $row = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/smtp"));
        self::assertSame(1, $row->query('//*[@data-resource="smtp_keys"]//a[text()="mailkern-smtp-from-ui"]')->length);
    }
}
