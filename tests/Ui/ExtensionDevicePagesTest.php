<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;
use Mailkern\Tests\Support\SampleExtension;

/**
 * An extension's devices on the mailbox page (#782, #1491): listed only while a protocol of the extension is on for
 * the mailbox, in the extension's words and fields, with its statement next to them, "Remove device" behind a
 * modal, and a mail server that cannot be reached costing the list, not the page.
 */
final class ExtensionDevicePagesTest extends AppTestCase
{
    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    public function testTheMailboxPageListsAndRemovesDevices(): void
    {
        $mail = new FakeMailboxData();
        $this->services->useMailboxData($mail);
        SampleExtension::use($this->services);
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $off = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'off@mail.example.com', 'password' => 'mailkern-page-password', 'protocols' => ['imap']]);
        $on = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'on@mail.example.com', 'password' => 'mailkern-page-password', 'protocols' => ['imap', SampleExtension::PROTOCOL]]);
        $list = "/tenants/{$tenant->publicId}/mailboxes";

        // the protocol off: no list, and the mail server is not asked
        $page = $this->dom($this->browser($owner, 'GET', "$list/{$off->publicId}"));
        self::assertSame(0, $page->query('//*[@data-extension-devices]')->length);
        self::assertSame([], $mail->calls);

        // on: the devices, under the extension's title, with its statement next to them
        $mail->answer('ext/devsync/devices', 200, ['devices' => [
            ['id' => 'abcdef0123456789', 'model' => 'Phone 16', 'friendly_name' => 'Work phone', 'last_sync' => 1796003600, 'set_up' => true],
            ['id' => 'ffff', 'model' => 'Tablet', 'friendly_name' => '', 'last_sync' => 0, 'set_up' => false],
        ]]);
        $at = "$list/{$on->publicId}";
        $response = $this->browser($owner, 'GET', $at);
        $page = $this->dom($response);
        self::assertSame([SampleExtension::TITLE], $this->texts($page, "//*[@data-extension-devices='devsync']//h2"));
        self::assertSame([SampleExtension::STATEMENT], $this->texts($page, '//*[@data-extension-devices]//*[@data-extension-notice]'));
        self::assertSame(['Device', 'Last sync', 'Actions'], $this->texts($page, '//table[@data-resource="extension_devices"]/thead//th'));
        self::assertSame(['Work phone', 'Model: Phone 16'], $this->texts($page, "//tr[@data-row='abcdef0123456789']/td[1]/span"));
        // the name is the first text field with a value; a flag that is false is shown
        self::assertSame(['Tablet', 'Set up: no'], $this->texts($page, "//tr[@data-row='ffff']/td[1]/span"));
        self::assertSame(['Never'], $this->texts($page, "//tr[@data-row='ffff']/td[@data-device-field='last_sync']/span[not(contains(@class,'sm:hidden'))]"));
        self::assertSame(['Remove device'], $this->texts($page, "//*[@data-kebab-for='dev-devsync-abcdef0123456789']//*[@role='menuitem']"));
        $this->assertRowMenusOutsideOverflow($response, 'mailbox page with devices');

        // the modal says what happens; removing it asks the extension and comes back to the page with its words
        $mail->answer('ext/devsync/devices', 200, ['devices' => [['id' => 'abcdef0123456789', 'friendly_name' => 'Work phone', 'set_up' => true]]]);
        $modal = $this->dom($this->browser($owner, 'GET', "$at/extensions/devsync/devices/abcdef0123456789/remove"));
        self::assertSame(['Remove "Work phone"?'], $this->texts($modal, '//h2'));
        $mail->answer('ext/devsync/remove', 200, ['removed' => 'abcdef0123456789']);
        $removed = $this->browser($owner, 'POST', "$at/extensions/devsync/devices/abcdef0123456789/remove", []);
        self::assertSame([303, $at], [$removed->status, $removed->headers['Location'] ?? null]);
        self::assertSame('ext/devsync/remove', end($mail->calls)[0]);
        self::assertSame('abcdef0123456789', end($mail->calls)[1]['device'] ?? null);
        $mail->answer('ext/devsync/devices', 200, ['devices' => []]);
        $back = $this->dom($this->browser($owner, 'GET', $at));
        self::assertStringContainsString(SampleExtension::REMOVED, implode(' ', $this->texts($back, '//*[@data-toast]')));

        // none yet, then the mail server down: the page still opens
        self::assertSame(1, $back->query('//*[@data-no-devices]')->length);
        $mail->fail = true;
        $down = $this->browser($owner, 'GET', $at);
        self::assertSame(200, $down->status);
        self::assertSame(1, $this->dom($down)->query('//*[@data-devices-error]')->length);
    }

    public function testAViewerSeesDevicesButCannotRemoveThem(): void
    {
        $mail = new FakeMailboxData();
        $this->services->useMailboxData($mail);
        SampleExtension::use($this->services);
        $tenant = $this->tenant('Acme');
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $on = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'on@mail.example.com', 'password' => 'mailkern-page-password', 'protocols' => [SampleExtension::PROTOCOL]]);
        $mail->answer('ext/devsync/devices', 200, ['devices' => [['id' => 'abcdef0123456789', 'model' => 'Phone', 'set_up' => true]]]);
        $at = "/tenants/{$tenant->publicId}/mailboxes/{$on->publicId}";
        $page = $this->dom($this->browser($viewer, 'GET', $at));
        self::assertSame(1, $page->query("//tr[@data-row='abcdef0123456789']")->length);
        self::assertSame(0, $page->query("//*[@data-kebab-for='dev-devsync-abcdef0123456789']")->length);
        $refused = $this->browser($viewer, 'POST', "$at/extensions/devsync/devices/abcdef0123456789/remove", []);
        self::assertSame(303, $refused->status);
        self::assertNotSame('ext/devsync/remove', end($mail->calls)[0] ?? null);
    }
}
