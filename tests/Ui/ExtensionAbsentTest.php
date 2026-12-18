<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Fakes\OpenSslProfileSigner;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeExtensionSource;
use Mailkern\Tests\Support\FakeMailboxData;
use Mailkern\Tests\Support\SampleExtension;

/**
 * #1427 S4, #1491: the control plane is generic. With a mail server that does not have an extension, its protocol is
 * refused in protocols and no page, answer or Autodiscover reply offers it, its device list or its profile kind; a
 * mailbox that had it keeps it in its row, so it is on again once the extension is back. With the extension, its
 * calls go to its own path and the form offers its protocol with its statement.
 */
final class ExtensionAbsentTest extends AppTestCase
{
    private const array SETTINGS = [
        'MAILSERVER_CLIENT_HOST' => 'mail.mailkern.example', 'MAILSERVER_CLIENT_IMAPS_PORT' => '', 'MAILSERVER_CLIENT_SUBMISSIONS_PORT' => '',
        'MK_MAIL_IMAPS_ADDR' => ':993', 'MK_MAIL_PUBLISH_IMAPS' => '993', 'MK_MAIL_SUBMISSIONS_ADDR' => ':465', 'MK_MAIL_PUBLISH_SUBMISSIONS' => '465',
        'MK_MAIL_SUBMISSION_ADDR' => 'off', 'MK_MAIL_POP3S_ADDR' => 'off',
        'MK_MAIL_CALDAV_ADDR' => ':8444', 'MK_MAIL_CARDDAV_ADDR' => ':8445',
        'PUBLIC_URL' => 'https://app.mailkern.example',
    ];
    private const string EXT_MAILBOX_PASSWORD = 'mailkern-extension-password';

    private FakeMailboxData $mail;

    /** A fresh kernel whose mail server has these extensions. */
    private function mailServerWith(FakeExtensionSource $source): void
    {
        $this->services = new Services($this->configWith(self::SETTINGS), $this->clock);
        $this->services->useProfileSigner(new OpenSslProfileSigner());
        $this->services->useMailboxData($this->mail = new FakeMailboxData());
        SampleExtension::use($this->services, $source);
    }

    private function send(string $method, string $path, array $query = [], string $body = ''): Response
    {
        return $this->services->httpKernel()->handle(new Request($method, $path, 'ex-' . bin2hex(random_bytes(4)), ['host' => 'autodiscover.example.net'], $query, $body, [], [], '198.51.100.8'));
    }

    private static function autodiscoverBody(string $address): string
    {
        return '<?xml version="1.0" encoding="utf-8"?><Autodiscover xmlns="http://schemas.microsoft.com/exchange/autodiscover/outlook/requestschema/2006"><Request>'
            . "<EMailAddress>$address</EMailAddress>"
            . '<AcceptableResponseSchema>' . SampleExtension::SCHEMA . '</AcceptableResponseSchema></Request></Autodiscover>';
    }

    private static function assertNamesNothingOfIt(string $body, string $where): void
    {
        foreach (['devsync', 'DevSync', SampleExtension::LABEL, SampleExtension::TITLE, SampleExtension::SENTENCE, 'onebox'] as $word) {
            self::assertStringNotContainsString($word, $body, "$where names $word");
        }
    }

    public function testWithoutTheExtensionNothingOffersIt(): void
    {
        $this->mailServerWith(FakeExtensionSource::none());
        $tenant = $this->tenant('Phones');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'example.net', Actor::system());
        $directory->addMailbox($tenant, 'phone@example.net', self::EXT_MAILBOX_PASSWORD, Actor::system(), null, null, ['imap', 'smtp', 'caldav', 'devsync']);
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['phone@example.net']);
        $ids = ['tenant' => $tenant->publicId, 'mailbox' => $id];
        $key = $this->key($tenant, [Scope::MAILBOXES_READ, Scope::MAILBOXES_WRITE], 'Phones key');

        // the API: not in the answer, refused in a create and an update, and kept in the row by an update
        $got = $this->call($key['actor'], 'mailboxes.get', $ids);
        self::assertSame(['imap', 'smtp', 'caldav'], $got->body['protocols']);
        $listed = $this->call($key['actor'], 'mailboxes.list', ['tenant' => $tenant->publicId]);
        self::assertSame(['imap', 'smtp', 'caldav'], $listed->body['data'][0]['protocols']);
        $refused = $this->call($key['actor'], 'mailboxes.create', ['tenant' => $tenant->publicId], [], ['address' => 'new@example.net', 'password' => self::EXT_MAILBOX_PASSWORD, 'protocols' => ['imap', 'devsync']]);
        self::assertSame(422, $refused->status);
        self::assertSame('/protocols/1', $refused->body['errors'][0]['pointer'] ?? null);
        $edit = $this->call($key['actor'], 'mailboxes.update', $ids, [], ['protocols' => ['imap', 'devsync']], ['If-Match' => '"v1"']);
        self::assertSame(422, $edit->status);
        $kept = $this->call($key['actor'], 'mailboxes.update', $ids, [], ['protocols' => ['imap']], ['If-Match' => '"v1"']);
        self::assertSame(200, $kept->status, (string) json_encode($kept->body));
        self::assertSame(['imap'], $kept->body['protocols']);
        self::assertSame('imap,devsync', $this->db->value('SELECT protocols FROM mailboxes WHERE public_id = ?', [$id]), 'kept for when the extension is back');

        // the set-up: no route of it, no kind of it
        $setup = $this->call($key['actor'], 'mailbox_setup.get', $ids);
        self::assertSame([], $setup->body['extensions']);
        self::assertSame([], $setup->body['profile']['kinds']);
        self::assertNamesNothingOfIt((string) json_encode($setup->body), 'mailbox_setup.get');
        $link = $this->call($key['actor'], 'mailbox_setup.profile_link', $ids, [], ['device' => 'iPhone', 'kind' => 'onebox']);
        self::assertSame(422, $link->status);

        // the devices: 404, and the mail server is not asked
        $devices = $this->call($key['actor'], 'extension_devices.list', $ids + ['extension' => 'devsync']);
        self::assertSame(404, $devices->status);

        // Autodiscover: the answers every mailbox without it gets
        $pox = $this->send('POST', '/autodiscover/autodiscover.xml', [], self::autodiscoverBody('phone@example.net'));
        self::assertStringContainsString('<ErrorCode>601</ErrorCode>', $pox->body);
        $json = $this->send('GET', '/autodiscover/autodiscover.json/v1.0/phone@example.net', ['Protocol' => 'DevSync']);
        self::assertSame(400, $json->status);
        self::assertNamesNothingOfIt($json->body, 'the JSON refusal');

        // the pages: the form, the mailbox, its edit form and its set-up name nothing of it
        $this->db->execute("UPDATE mailboxes SET protocols = 'imap,smtp,caldav,devsync' WHERE public_id = ?", [$id]);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.net'));
        $base = "/tenants/{$tenant->publicId}/mailboxes";
        foreach (["$base/new", "$base/$id", "$base/$id/edit", "$base/$id/setup"] as $path) {
            $page = $this->browser($owner, 'GET', $path);
            self::assertSame(200, $page->status, $path);
            self::assertNamesNothingOfIt($page->body, $path);
        }
        self::assertSame([], array_filter($this->mail->calls, static fn (array $c): bool => str_starts_with($c[0], 'ext/')), 'the mail server is never asked for it');
    }

    public function testWithTheExtensionItsCallsGoToItsPath(): void
    {
        $this->mailServerWith(SampleExtension::source());
        $tenant = $this->tenant('Phones');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'example.net', Actor::system());
        $directory->addMailbox($tenant, 'phone@example.net', self::EXT_MAILBOX_PASSWORD, Actor::system(), null, null, ['imap', 'devsync']);
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['phone@example.net']);
        $key = $this->key($tenant, [Scope::MAILBOXES_READ], 'Phones key');
        self::assertSame(['imap', 'devsync'], $this->call($key['actor'], 'mailboxes.get', ['tenant' => $tenant->publicId, 'mailbox' => $id])->body['protocols']);
        $this->mail->answer('ext/devsync/devices', 200, ['devices' => []]);
        self::assertSame(200, $this->call($key['actor'], 'extension_devices.list', ['tenant' => $tenant->publicId, 'mailbox' => $id, 'extension' => 'devsync'])->status);
        self::assertSame('ext/devsync/devices', $this->mail->calls[0][0] ?? null, '/internal/v1/ext/devsync/devices');

        // the form offers it with the statement the extension declares
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.net'));
        $form = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/mailboxes/new"));
        self::assertSame(1, $form->query('//input[@name="protocols[]"][@value="devsync"][not(@checked)]')->length);
        self::assertSame(SampleExtension::STATEMENT, trim((string) $form->query('//*[@data-notice-for="devsync"]')->item(0)?->textContent));
    }
}
