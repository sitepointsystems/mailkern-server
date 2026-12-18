<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Kernel\Services;
use Mailkern\Shared\QrCode;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Fakes\OpenSslProfileSigner;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\QrReader;
use Mailkern\Tests\Support\SampleExtension;

/**
 * The set-up page of a mailbox (work item #728): the link to it from the mailbox, the values to copy, the form that
 * makes a one-time profile link and the QR code of that link, which reads back as the link; a viewer sees the values
 * but makes no link; another tenant sees nothing.
 */
final class MailboxSetupPageTest extends AppTestCase
{
    private const array SETTINGS = [
        'MAILSERVER_CLIENT_HOST' => 'mail.mailkern.example', 'MAILSERVER_CLIENT_IMAPS_PORT' => '', 'MAILSERVER_CLIENT_SUBMISSIONS_PORT' => '',
        'MK_MAIL_IMAPS_ADDR' => ':993', 'MK_MAIL_PUBLISH_IMAPS' => '993', 'MK_MAIL_SUBMISSIONS_ADDR' => ':465', 'MK_MAIL_PUBLISH_SUBMISSIONS' => '465',
        'MK_MAIL_SUBMISSION_ADDR' => 'off', 'MK_MAIL_POP3S_ADDR' => 'off',
        'MK_MAIL_CALDAV_ADDR' => ':8444', 'MK_MAIL_CARDDAV_ADDR' => ':8445',
        'PUBLIC_URL' => 'https://app.mailkern.example',
    ];

    /** @return list<string> */
    private function values(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) $n->nodeValue), iterator_to_array($x->query($query) ?: []));
    }

    public function testAnOwnerMakesAProfileLinkAndItsQrCode(): void
    {
        $this->services = new Services($this->configWith(self::SETTINGS), $this->clock);
        $this->services->useProfileSigner(new OpenSslProfileSigner());
        $tenant = $this->tenant('Acme');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'example.com', Actor::system());
        $directory->addMailbox($tenant, 'fred@example.com', 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, ['imap', 'smtp', 'caldav']);
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/mailboxes/$id";

        $show = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(["$at/setup"], $this->values($show, '//*[@data-setup-link]/a/@href'));

        $page = $this->dom($this->browser($owner, 'GET', "$at/setup"));
        self::assertSame(['imap', 'smtp', 'caldav', 'carddav', 'username'], $this->values($page, '//tr[@data-setup-row]/@data-setup-row'));
        self::assertSame(['mail.mailkern.example', 'mail.mailkern.example', 'https://mail.mailkern.example/dav/', 'https://mail.mailkern.example/dav/', 'fred@example.com'], $this->values($page, '//tr[@data-setup-row]//code'));
        self::assertSame(5, $page->query('//tr[@data-setup-row]//button[@data-copy]')->length);
        self::assertSame(1, $page->query('//form[@data-profile-form]')->length);
        self::assertSame(0, $page->query('//*[@data-qr]')->length);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_app_passwords'));

        $empty = $this->browser($owner, 'POST', "$at/setup", ['device' => '']);
        self::assertSame(422, $empty->status, $empty->body);
        self::assertSame(1, $this->dom($empty)->query('//*[@data-error-for="device"]')->length);

        $made = $this->browser($owner, 'POST', "$at/setup", ['device' => 'iPhone']);
        self::assertSame(200, $made->status, $made->body);
        $link = $this->dom($made);
        $url = $this->values($link, '//a[@data-profile-open]/@href')[0] ?? '';
        self::assertMatchesRegularExpression('#^https://app\.mailkern\.example/setup/profile/[A-Za-z0-9_-]{43}$#', $url);
        self::assertSame([$url], $this->values($link, '//code[@id="setup-link"]'));
        self::assertSame(0, $link->query('//form[@data-profile-form]')->length);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_app_passwords'), 'nothing is made until the link is opened');

        // The QR code drawn is the one of the link, and that one reads back as the link with a separate reader.
        $qr = QrCode::encode($url);
        self::assertSame([$qr->path()], $this->values($link, '//*[@data-qr]/*[local-name()="path"]/@d'));
        self::assertSame(["0 0 {$qr->viewSize()} {$qr->viewSize()}"], $this->values($link, '//*[@data-qr]/@viewbox'));
        self::assertSame($url, QrReader::read($qr));

        // Another tenant's owner sees none of it.
        $stranger = $this->signIn($this->member($this->tenant('Other'), 'owner', 'stranger@example.com'));
        self::assertSame(404, $this->browser($stranger, 'GET', "$at/setup")->status);
        self::assertSame(404, $this->browser($stranger, 'POST', "$at/setup", ['device' => 'iPhone'])->status);
    }

    public function testAViewerSeesTheValuesButMakesNoLink(): void
    {
        $this->services = new Services($this->configWith(self::SETTINGS), $this->clock);
        $tenant = $this->tenant('Acme');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'example.com', Actor::system());
        $directory->addMailbox($tenant, 'fred@example.com', 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, ['imap', 'smtp']);
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes');
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $at = "/tenants/{$tenant->publicId}/mailboxes/$id/setup";

        $page = $this->dom($this->browser($viewer, 'GET', $at));
        self::assertSame(['imap', 'smtp', 'username'], $this->values($page, '//tr[@data-setup-row]/@data-setup-row'));
        self::assertSame(0, $page->query('//form[@data-profile-form]')->length);
        self::assertSame(403, $this->browser($viewer, 'POST', $at, ['device' => 'iPhone'])->status);
    }

    /**
     * #783, #1491: an extension protocol's route shows only while it is on for the mailbox, with its statement; it
     * names the user name as the full address (#1426: a phone may fill in the part before the @ alone, which is refused).
     */
    public function testAnExtensionsRouteShowsOnlyWhileItsProtocolIsOn(): void
    {
        $this->services = new Services($this->configWith(self::SETTINGS), $this->clock);
        SampleExtension::use($this->services);
        $tenant = $this->tenant('Acme');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'example.com', Actor::system());
        $directory->addMailbox($tenant, 'fred@example.com', 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, ['imap', 'smtp', 'caldav']);
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/mailboxes/$id/setup";

        $off = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(0, $off->query('//*[@data-extension-setup]')->length, 'off by default: no route of it');
        self::assertSame(0, $off->query('//*[@data-extension-notice]')->length);

        $this->db->execute("UPDATE mailboxes SET protocols = 'imap,smtp,caldav,devsync'");
        $on = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame([SampleExtension::LABEL], $this->values($on, '//*[@data-extension-setup="devsync"]//h2'));
        self::assertSame([SampleExtension::STATEMENT], $this->values($on, '//*[@data-extension-setup]//*[@data-extension-notice]'));
        self::assertSame(['server', 'username'], $this->values($on, '//tr[@data-extension-row]/@data-extension-row'));
        self::assertSame(['mail.mailkern.example', 'fred@example.com'], $this->values($on, '//tr[@data-extension-row]//code'));
        self::assertSame(['User name (the full address)'], $this->values($on, '//tr[@data-extension-row="username"]/th'));
        self::assertStringContainsString('not only the part before the @', $this->values($on, '//*[@data-extension-setup]//p[contains(@class,"text-sm")]')[0] ?? '');

        // the mail server without the extension: no route, though the mailbox keeps the protocol
        SampleExtension::use($this->services, \Mailkern\Tests\Support\FakeExtensionSource::none());
        self::assertSame(0, $this->dom($this->browser($owner, 'GET', $at))->query('//*[@data-extension-setup]')->length);
    }

    /**
     * #1420, #1491: while an extension's protocol is on, the profile card offers its kind beside the separate one with
     * its statement next to them, and each button makes a link of its kind; with the protocol off it is the one button
     * it always was.
     */
    public function testWithAnExtensionsProtocolOnThePageOffersItsProfileToo(): void
    {
        $this->services = new Services($this->configWith(self::SETTINGS), $this->clock);
        $this->services->useProfileSigner(new OpenSslProfileSigner());
        SampleExtension::use($this->services);
        $tenant = $this->tenant('Acme');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'example.com', Actor::system());
        $directory->addMailbox($tenant, 'fred@example.com', 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, ['imap', 'smtp', 'caldav']);
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/mailboxes/$id/setup";

        $off = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(0, $off->query('//*[@data-profile-kinds]')->length);
        self::assertSame(0, $off->query('//button[@data-profile-make]')->length);
        self::assertSame(1, $off->query('//form[@data-profile-form]//button')->length, 'one button, as before');

        $this->db->execute("UPDATE mailboxes SET protocols = 'imap,smtp,caldav,devsync'");
        $on = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame([SampleExtension::KIND, 'separate'], $this->values($on, '//*[@data-apple-profile]//li/@data-profile-kind'));
        self::assertStringContainsString(SampleExtension::SENTENCE, $this->values($on, '//*[@data-apple-profile]//li[@data-profile-kind="onebox"]')[0] ?? '');
        self::assertStringContainsString('A Mac cannot install it', $this->values($on, '//*[@data-apple-profile]//li[@data-profile-kind="onebox"]')[0] ?? '');
        self::assertSame([SampleExtension::STATEMENT], $this->values($on, '//*[@data-apple-profile]//*[@data-extension-notice]'));
        self::assertSame([SampleExtension::KIND, 'separate'], $this->values($on, '//form[@data-profile-form]//button[@name="kind"]/@value'));

        $one = $this->dom($this->browser($owner, 'POST', $at, ['device' => 'iPhone', 'kind' => SampleExtension::KIND]));
        self::assertSame(['This link sets up ' . SampleExtension::SENTENCE . '.'], $this->values($one, '//*[@data-profile-link]//*[@data-profile-link-kind="onebox"]'));
        $separate = $this->dom($this->browser($owner, 'POST', $at, ['device' => 'Mac', 'kind' => 'separate']));
        self::assertSame(1, $separate->query('//*[@data-profile-link]')->length);
        self::assertSame(0, $separate->query('//*[@data-profile-link-kind]')->length);
        self::assertSame([SampleExtension::KIND, 'separate'], array_map('strval', $this->db->column("SELECT JSON_UNQUOTE(JSON_EXTRACT(detail, '$.kind')) FROM audit_events WHERE action = 'mailbox.setup_profile_link_created' ORDER BY id")));
    }
}
