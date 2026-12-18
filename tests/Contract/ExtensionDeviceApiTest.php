<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeExtensionSource;
use Mailkern\Tests\Support\FakeMailboxData;
use Mailkern\Tests\Support\SampleExtension;

/**
 * A mailbox's devices of one of the mail server's extensions (#782, #1491): read from and removed through the
 * extension's internal calls (a fake mail server here, with the sample extension), with mailboxes:read and
 * mailboxes:write, only the fields the extension declares given, the removal audited, and both operations MCP tools.
 * An extension the mail server does not have, or one without a device list, is 404 and the mail server is not asked.
 */
final class ExtensionDeviceApiTest extends AppTestCase
{
    private FakeMailboxData $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeMailboxData();
        $this->services->useMailboxData($this->mail);
        SampleExtension::use($this->services);
    }

    /** @return array<string, mixed> */
    private static function device(string $id = 'abcdef0123456789'): array
    {
        return ['id' => $id, 'model' => 'Phone 16', 'friendly_name' => 'Work phone', 'last_sync' => 1796003600, 'set_up' => true, 'imei' => '000000000000000'];
    }

    public function testListAndRemove(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $store = $this->db->row('SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.public_id = ?', [$mailbox]);
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/extensions/devsync/devices";
        $reader = $this->key($tenant, [Scope::MAILBOXES_READ], 'Reader')['secret'];
        $writer = $this->key($tenant, [Scope::MAILBOXES_READ, Scope::MAILBOXES_WRITE], 'Writer')['secret'];

        $this->mail->answer('ext/devsync/devices', 200, ['devices' => [self::device(), ['id' => '../bad', 'model' => 'x'], array_merge(self::device('ffff'), ['set_up' => false, 'last_sync' => 0, 'model' => ''])]]);
        $list = $this->http('GET', $base, $reader);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('extension_devices.list', 200, $list->data());
        $d = $list->data()['data'];
        self::assertCount(2, $d);
        self::assertSame(['extension_device', 'abcdef0123456789', $mailbox, 'devsync'], [$d[0]['object'], $d[0]['id'], $d[0]['mailbox_id'], $d[0]['extension']]);
        self::assertSame(['friendly_name' => 'Work phone', 'model' => 'Phone 16', 'last_sync' => '2026-11-30T01:53:20.000Z', 'set_up' => true], $d[0]['fields']);
        self::assertSame(['friendly_name' => 'Work phone', 'model' => null, 'last_sync' => null, 'set_up' => false], $d[1]['fields']);
        // what the extension did not declare is never given
        self::assertStringNotContainsString('000000000000000', $list->body);
        self::assertSame(['ext/devsync/devices', ['tenant' => $store['mail_store_id'], 'mailbox' => $store['store_id']]], end($this->mail->calls));

        // removing needs mailboxes:write; an id that is not one is not asked for; one the extension does not have is 404
        self::assertSame(403, $this->http('DELETE', "$base/abcdef0123456789", $reader)->status);
        $calls = count($this->mail->calls);
        self::assertSame(404, $this->http('DELETE', "$base/not-a-device", $writer)->status);
        self::assertSame($calls, count($this->mail->calls));
        $this->mail->answer('ext/devsync/remove', 404, ['error' => 'not_found']);
        self::assertSame(404, $this->http('DELETE', "$base/0000", $writer)->status);
        $this->mail->answer('ext/devsync/remove', 200, ['removed' => 'abcdef0123456789']);
        $gone = $this->http('DELETE', "$base/ABCDEF0123456789", $writer);
        self::assertSame(204, $gone->status, $gone->body);
        self::assertSame(['ext/devsync/remove', ['tenant' => $store['mail_store_id'], 'mailbox' => $store['store_id'], 'device' => 'abcdef0123456789']], end($this->mail->calls));
        self::assertSame(['extension' => 'devsync', 'device' => 'abcdef0123456789'], json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mailbox.extension_device_removed'"), true));

        // a key of another tenant does not reach it; the mail server failing or down is 503
        $other = $this->key($this->tenant('Other'), [Scope::MAILBOXES_READ], 'Theirs')['secret'];
        self::assertSame(404, $this->http('GET', $base, $other)->status);
        $this->mail->answer('ext/devsync/devices', 503, ['error' => 'store_unavailable']);
        self::assertSame([503, 'mail_server_error'], [($r = $this->http('GET', $base, $reader))->status, $r->data()['code'] ?? null]);
        $this->mail->fail = true;
        self::assertSame([503, 'mail_server_unavailable'], [($r = $this->http('GET', $base, $reader))->status, $r->data()['code'] ?? null]);
    }

    public function testAnExtensionWithoutADeviceListIsNotAsked(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $writer = $this->key($tenant, [Scope::MAILBOXES_READ, Scope::MAILBOXES_WRITE], 'Writer')['secret'];
        $plain = SampleExtension::manifest();
        $plain['name'] = 'plain';
        $plain['protocols'] = [];
        $plain['setup'] = null;
        SampleExtension::use($this->services, FakeExtensionSource::with([SampleExtension::manifest(), $plain]));
        foreach (['plain', 'absent', 'Bad-Name'] as $name) {
            $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/extensions/$name/devices";
            self::assertSame(404, $this->http('GET', $base, $writer)->status, $name);
            self::assertSame(404, $this->http('DELETE', "$base/abcdef", $writer)->status, $name);
        }
        self::assertSame([], $this->mail->calls);
        // the mail server without the extension: its devices are not there either
        SampleExtension::use($this->services, FakeExtensionSource::none());
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/extensions/devsync/devices", $writer)->status);
        self::assertSame([], $this->mail->calls);
    }

    public function testOverMcp(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $key = $this->key($tenant, [Scope::MAILBOXES_READ, Scope::MAILBOXES_WRITE], 'Agent key');
        $names = array_column($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $key['actor'])['result']['tools'] ?? [], 'name');
        self::assertContains('extension_devices_list', $names);
        self::assertContains('extension_devices_delete', $names);
        $this->mail->answer('ext/devsync/devices', 200, ['devices' => [self::device()]]);
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'extension_devices_list', 'arguments' => ['tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'extension' => 'devsync']]], $key['actor']);
        $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        self::assertFalse($result['isError'] ?? false, json_encode($result) ?: '');
        self::assertSame('abcdef0123456789', $result['structuredContent']['data'][0]['id']);
    }

    private function mailbox(Tenant $tenant): string
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'lists.example', Actor::system());
        $directory->addMailbox($tenant, 'inbox@lists.example', 'mailkern-mailbox-password', Actor::system());
        return (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['inbox@lists.example']);
    }
}
