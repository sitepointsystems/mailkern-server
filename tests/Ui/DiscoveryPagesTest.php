<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailDiscovery;

/**
 * M8.4: a tenant's eDiscovery page. The owner names the case, chooses mailboxes (or none: all), searches, goes on a
 * page at a time and exports the same query as a ZIP; a member gets "not allowed", another tenant "not found".
 */
final class DiscoveryPagesTest extends AppTestCase
{
    public function testAnOwnerSearchesGoesOnAndExports(): void
    {
        $mail = new FakeMailDiscovery();
        $this->services->useMailDiscovery($mail);
        $tenant = $this->tenant('mailkern-discovery');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        $directory->addMailbox($tenant, 'one@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        $one = (array) $this->db->row('SELECT public_id, store_id FROM mailboxes WHERE address = ?', ['one@mail.example.com']);
        $owner = $this->signIn($this->member($tenant, 'owner'));
        $base = "/tenants/{$tenant->publicId}/discovery";

        $page = $this->browser($owner, 'GET', $base);
        self::assertSame(200, $page->status, $page->body);
        $dom = $this->dom($page);
        self::assertSame(1, $dom->query('//form[@data-discovery-form]//input[@name="case"]')->length);
        self::assertSame('one@mail.example.com', trim((string) $dom->query('//select[@name="mailboxes[]"]/option')->item(0)?->textContent));
        self::assertSame(1, $dom->query("//a[@href='$base']")->length, 'the eDiscovery section is in the tenant menu');

        // a search without a case keeps the form with the error, and asks nothing
        $refused = $this->browser($owner, 'POST', $base, ['case' => '', 'text' => 'merger']);
        self::assertSame(422, $refused->status);
        self::assertStringContainsString('merger', $refused->body);
        self::assertSame([], $mail->calls);

        $mail->answerSearch(200, ['hits' => [
            ['mailbox' => (string) $one['store_id'], 'area' => 'held', 'folder' => 'INBOX', 'blob' => '0123456789abcdef0123456789abcdef', 'internal_date' => 1767600000, 'removed' => 1767700000, 'size' => 10, 'from' => 'Ann <ann@example.com>', 'to' => 'x', 'subject' => 'Budget <b>for</b> the merger', 'has_attachment' => false],
        ], 'next' => (string) $one['store_id'] . '.held.0123456789abcdef0123456789abcdef', 'examined' => 12, 'unreadable' => 0]);
        $found = $this->browser($owner, 'POST', $base, ['case' => 'Matter 14', 'text' => 'merger', 'held' => 'include', 'mailboxes' => [(string) $one['public_id']]]);
        self::assertSame(200, $found->status, $found->body);
        $dom = $this->dom($found);
        self::assertSame(1, $dom->query('//tr[@data-area="held"]')->length);
        self::assertStringContainsString('Budget &lt;b&gt;for&lt;/b&gt; the merger', $found->body, 'a subject is text, never markup');
        self::assertSame([(string) $one['store_id']], $mail->calls[0][1]['mailboxes']);
        $cursor = (string) $dom->query('//form[@data-discovery-next]//input[@name="cursor"]/@value')->item(0)?->nodeValue;
        self::assertNotSame('', $cursor);
        self::assertSame((string) $one['public_id'], (string) $dom->query('//form[@data-discovery-next]//input[@name="mailboxes[]"]/@value')->item(0)?->nodeValue);

        // Next carries the query and the cursor
        $mail->answerSearch(200, ['hits' => [], 'next' => '', 'examined' => 1, 'unreadable' => 0]);
        $next = $this->browser($owner, 'POST', $base, ['case' => 'Matter 14', 'text' => 'merger', 'held' => 'include', 'mailboxes' => [(string) $one['public_id']], 'cursor' => $cursor]);
        self::assertSame(200, $next->status);
        self::assertSame((string) $one['store_id'] . '.held.0123456789abcdef0123456789abcdef', $mail->calls[1][1]['cursor']);
        self::assertSame(0, $this->dom($next)->query('//form[@data-discovery-next]')->length);

        // Export: the ZIP as a download
        $mail->answerExport(200, "PK\x03\x04zip bytes");
        $zip = $this->browser($owner, 'POST', "$base/export", ['case' => 'Matter 14', 'text' => 'merger', 'held' => 'include'])->drain();
        self::assertSame([200, 'application/zip', "PK\x03\x04zip bytes"], [$zip->status, $zip->headers['Content-Type'], $zip->body]);
        self::assertSame(['discovery.searched', 'discovery.searched', 'discovery.exported'], array_map('strval', $this->db->column("SELECT action FROM audit_events WHERE tenant_id = ? AND action LIKE 'discovery.%' ORDER BY id", [$tenant->id])));
    }

    public function testOnlyOwners(): void
    {
        $tenant = $this->tenant('mailkern-discovery');
        $member = $this->signIn($this->member($tenant, 'member'));
        $base = "/tenants/{$tenant->publicId}/discovery";
        self::assertSame(403, $this->browser($member, 'GET', $base)->status);
        self::assertSame(403, $this->browser($member, 'POST', $base, ['case' => 'x'])->status);
        self::assertSame(403, $this->browser($member, 'POST', "$base/export", ['case' => 'x'])->drain()->status);
        $stranger = $this->signIn($this->member($this->tenant('mailkern-other'), 'owner'));
        self::assertSame(404, $this->browser($stranger, 'GET', $base)->status);
    }
}
