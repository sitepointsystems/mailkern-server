<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Fakes\FakeMailImportSource;
use Mailkern\Tests\Fakes\FakeMicrosoftDeviceCode;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Ui\ImportSourcePages;

/**
 * "Import sources" of a tenant (#1095): owners only; the Microsoft 365 app saved, refused under its field, tested as
 * typed with the likely cause said, changed by someone else meanwhile, and taken away; and an import started right after
 * saving it, with nothing restarted.
 */
final class ImportSourcePagesTest extends AppTestCase
{
    private const string APP = '11111111-2222-3333-4444-555555555555';
    private const string DIRECTORY = 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee';

    private FakeMicrosoftDeviceCode $microsoft;
    private FakeMailImportSource $source;

    protected function setUp(): void
    {
        parent::setUp();
        $this->microsoft = new FakeMicrosoftDeviceCode();
        $this->microsoft->apps = [self::APP => self::DIRECTORY];
        $this->services->useMicrosoftDeviceCode($this->microsoft);
        $this->source = new FakeMailImportSource($this->clock);
        $this->services->useMailImportSources(FakeMailImportSource::sources($this->source));
    }

    /** @return list<string> */
    private function values(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->nodeValue)), iterator_to_array($x->query($query) ?: []));
    }

    public function testOnlyOwnersReachThePage(): void
    {
        $tenant = $this->tenant('Acme');
        $at = "/tenants/{$tenant->publicId}/import-sources";
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role, "$role@example.com"));
            self::assertSame(403, $this->browser($session, 'GET', $at)->status, $role);
            foreach (['', '/test'] as $action) {
                self::assertSame(403, $this->browser($session, 'POST', "$at/microsoft-365$action", ['client_id' => self::APP, 'tenant' => self::DIRECTORY, '_version' => '0'])->status, "$role $action");
            }
        }
        $stranger = $this->signIn($this->member($this->tenant('Other'), 'owner', 'stranger@example.com'));
        self::assertSame(404, $this->browser($stranger, 'GET', $at)->status);
        self::assertSame(404, $this->browser($stranger, 'POST', "$at/microsoft-365", ['client_id' => self::APP, '_version' => '0'])->status);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_import_settings'));
        self::assertSame([], $this->microsoft->asked);
    }

    public function testAnOwnerTestsSavesAndImportsWithTheApp(): void
    {
        $tenant = $this->tenant('Acme');
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'example.com']);
        $mailbox = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'fred@example.com', 'password' => 'mailkern-first-password'])->publicId;
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/import-sources";

        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['Import sources'], $this->values($page, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame(['installation'], $this->values($page, '//*[@data-m365-from]/@data-m365-from'));
        self::assertStringContainsString("the mail server's app", $this->values($page, '//*[@data-m365-source]')[0]);
        self::assertStringContainsString('single tenant', $this->values($page, '//*[@id="h-tenant"]')[0], 'the page says when the tenant ID is needed');
        self::assertSame(["$at/microsoft-365/test"], $this->values($page, '//button[@data-test]/@formaction'));
        self::assertSame(0, $page->query('//button[@data-clear]')->length, 'nothing to take away yet');

        // tested before it is saved: the cause is named, the form stays as typed, nothing is saved
        $tested = $this->browser($owner, 'POST', "$at/microsoft-365/test", ['client_id' => self::APP, 'tenant' => '', '_version' => '0']);
        self::assertSame(200, $tested->status, $tested->body);
        $page = $this->dom($tested);
        self::assertSame(['tenant_needed'], $this->values($page, '//*[@data-m365-test]/@data-m365-test'));
        self::assertStringContainsString('Fill in the Directory (tenant) ID', $this->values($page, '//*[@data-test-message]')[0]);
        self::assertStringStartsWith('Microsoft says: AADSTS50059: No tenant-identifying information', $this->values($page, '//*[@data-test-microsoft]')[0]);
        self::assertSame([self::APP], $this->values($page, '//input[@name="client_id"]/@value'));
        $page = $this->dom($this->browser($owner, 'POST', "$at/microsoft-365/test", ['client_id' => '99999999-2222-3333-4444-555555555555', 'tenant' => self::DIRECTORY, '_version' => '0']));
        self::assertSame(['app_not_found'], $this->values($page, '//*[@data-m365-test]/@data-m365-test'));
        $page = $this->dom($this->browser($owner, 'POST', "$at/microsoft-365/test", ['client_id' => self::APP, 'tenant' => self::DIRECTORY, '_version' => '0']));
        self::assertSame(['ok'], $this->values($page, '//*[@data-m365-test]/@data-m365-test'));
        self::assertSame(0, $page->query('//*[@data-test-microsoft]')->length);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_import_settings'));

        // a bad ID is refused under its field, at a save and at a test
        foreach (['', '/test'] as $action) {
            $refused = $this->browser($owner, 'POST', "$at/microsoft-365$action", ['client_id' => 'not-an-id', 'tenant' => '<b>x', '_version' => '0']);
            self::assertSame(422, $refused->status);
            $page = $this->dom($refused);
            self::assertStringContainsString('Application (client) ID', $this->values($page, '//*[@data-error-for="client_id"]')[0]);
            self::assertStringContainsString('Directory (tenant) ID', $this->values($page, '//*[@data-error-for="tenant"]')[0]);
            self::assertSame(['not-an-id', '<b>x'], $this->values($page, '//input[@name="client_id"]/@value | //input[@name="tenant"]/@value'));
        }

        self::assertSame(303, $this->browser($owner, 'POST', "$at/microsoft-365", ['client_id' => self::APP, 'tenant' => self::DIRECTORY, '_version' => '0'])->status);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['tenant'], $this->values($page, '//*[@data-m365-from]/@data-m365-from'));
        self::assertStringContainsString('your own app', $this->values($page, '//*[@data-m365-source]')[0]);
        self::assertSame([self::APP, self::DIRECTORY], $this->values($page, '//input[@name="client_id"]/@value | //input[@name="tenant"]/@value'));

        // and an import right after it signs in with that app
        $import = "/tenants/{$tenant->publicId}/mailboxes/$mailbox/import";
        self::assertSame([$at], $this->values($this->dom($this->browser($owner, 'GET', $import)), '//a[@data-import-sources-link]/@href'));
        self::assertSame(303, $this->browser($owner, 'POST', $import, ['source' => 'microsoft_365'])->status);
        self::assertSame([self::APP, self::DIRECTORY], [$this->source->apps['FAKE-0001']?->clientId, $this->source->apps['FAKE-0001']?->tenant]);

        self::assertSame(303, $this->browser($owner, 'POST', "$at/microsoft-365", ['clear' => '1', 'client_id' => self::APP, 'tenant' => self::DIRECTORY, '_version' => '1'])->status);
        self::assertSame(['installation'], $this->values($this->dom($this->browser($owner, 'GET', $at)), '//*[@data-m365-from]/@data-m365-from'));
    }

    public function testAStaleSaveAndMicrosoftNotAnsweringAreSaid(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/import-sources";
        $this->services->importSettingsService()->update($this->operatorActor(), $tenant->publicId, 0, ['microsoft_365' => ['client_id' => self::APP, 'tenant' => self::DIRECTORY]]);

        $stale = $this->browser($owner, 'POST', "$at/microsoft-365", ['client_id' => '99999999-2222-3333-4444-555555555555', 'tenant' => '', '_version' => '0']);
        self::assertSame(412, $stale->status);
        $page = $this->dom($stale);
        self::assertSame([ImportSourcePages::STALE], $this->values($page, '//*[@data-form-error]'));
        self::assertSame([self::APP], $this->values($page, '//input[@name="client_id"]/@value'), 'the app as it is now');
        self::assertSame(['1'], $this->values($page, '//input[@name="_version"]/@value'));

        // a test does not refresh the version: a save after it still notices the change made meanwhile
        $tested = $this->browser($owner, 'POST', "$at/microsoft-365/test", ['client_id' => self::APP, 'tenant' => self::DIRECTORY, '_version' => '0']);
        self::assertSame(['0'], $this->values($this->dom($tested), '//input[@name="_version"]/@value'));

        $this->microsoft->down = true;
        $down = $this->browser($owner, 'POST', "$at/microsoft-365/test", ['client_id' => self::APP, 'tenant' => self::DIRECTORY, '_version' => '1']);
        self::assertSame(503, $down->status);
        self::assertStringContainsString('Microsoft did not answer', $this->values($this->dom($down), '//*[@data-form-error]')[0]);
    }
}
