<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;

/** The catch-all on a mail domain's page (work item #1704): shown to every reader, set, changed and removed in the modal. */
final class MailDomainCatchAllPagesTest extends AppTestCase
{
    private const string MAILBOX_PASSWORD = 'mailkern-page-password';

    private static function text(\DOMXPath $x, string $query): string
    {
        return trim((string) preg_replace('/\s+/', ' ', (string) $x->query($query)->item(0)?->textContent));
    }

    /** @return array<string, string> value => label */
    private static function options(\DOMXPath $x): array
    {
        $out = [];
        foreach ($x->query('//select[@name="catch_all"]/option') ?: [] as $option) {
            $out[$option instanceof \DOMElement ? $option->getAttribute('value') : ''] = trim((string) $option->textContent);
        }
        return $out;
    }

    public function testTheCatchAllIsSetChangedAndRemovedInTheModal(): void
    {
        $tenant = $this->tenant('Acme');
        $operator = $this->operatorActor();
        $domain = $this->services->mailDomainService()->create($operator, $tenant->publicId, ['domain' => 'post.example.com']);
        $one = $this->services->mailboxService()->create($operator, $tenant->publicId, ['address' => 'one@post.example.com', 'password' => self::MAILBOX_PASSWORD]);
        $team = $this->services->sharedMailboxService()->create($operator, $tenant->publicId, ['address' => 'team@post.example.com']);
        $old = $this->services->mailboxService()->create($operator, $tenant->publicId, ['address' => 'old@post.example.com', 'password' => self::MAILBOX_PASSWORD]);
        $this->services->mailboxService()->delete($operator, $tenant->publicId, $old->publicId);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $at = "/tenants/{$tenant->publicId}/mail-domains/{$domain->publicId}";
        $item = "//*[@data-kebab-for='{$domain->publicId}']//*[@data-action='catch-all']";
        $stored = fn (): mixed => $this->db->value('SELECT m.public_id FROM mail_domains d JOIN mailboxes m ON m.id = d.catch_all_mailbox_id WHERE d.public_id = ?', [$domain->publicId]);

        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame('off', $page->query('//*[@data-catch-all]/@data-catch-all')->item(0)?->nodeValue);
        self::assertSame('Set a catch-all', self::text($page, $item));
        self::assertSame("$at/catch-all", $page->query("$item/@data-modal-url")->item(0)?->nodeValue);

        // Set: the live mailboxes and shared mailboxes to choose from, not the deleted one.
        $modal = $this->dom($this->browser($owner, 'GET', "$at/catch-all"));
        self::assertSame('Catch-all of "post.example.com"', self::text($modal, '//h2'));
        self::assertSame(['none' => 'No catch-all: refuse it', $one->publicId => 'one@post.example.com', $team->publicId => 'team@post.example.com (shared)'], self::options($modal));
        self::assertSame('none', $modal->query('//option[@selected]/@value')->item(0)?->nodeValue);
        $set = $this->browser($owner, 'POST', "$at/catch-all", ['catch_all' => $one->publicId, '_version' => '1']);
        self::assertSame([303, $at], [$set->status, $set->headers['Location'] ?? null], $set->body);
        self::assertSame($one->publicId, $stored());
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame('on', $page->query('//*[@data-catch-all]/@data-catch-all')->item(0)?->nodeValue);
        self::assertStringContainsString('goes to one@post.example.com', self::text($page, '//*[@data-catch-all]'));
        self::assertStringContainsString('The catch-all is set', self::text($page, '//*[@data-toast="ok"]'));
        self::assertSame('Change the catch-all', self::text($page, $item));

        // A stale page, a missing choice and a deleted mailbox change nothing.
        foreach ([['catch_all' => 'none', '_version' => '1'], ['_version' => '2'], ['catch_all' => $old->publicId, '_version' => '2']] as $form) {
            self::assertSame(303, $this->browser($owner, 'POST', "$at/catch-all", $form)->status);
            self::assertSame($one->publicId, $stored());
        }

        // Change it to the shared mailbox.
        $modal = $this->dom($this->browser($owner, 'GET', "$at/catch-all"));
        self::assertSame([$one->publicId, '2'], [$modal->query('//option[@selected]/@value')->item(0)?->nodeValue, $modal->query('//input[@name="_version"]/@value')->item(0)?->nodeValue]);
        $this->browser($owner, 'POST', "$at/catch-all", ['catch_all' => $team->publicId, '_version' => '2']);
        self::assertSame($team->publicId, $stored());

        // A viewer sees it, without the menu item, and cannot change it; another tenant's owner sees nothing.
        $seen = $this->dom($this->browser($viewer, 'GET', $at));
        self::assertStringContainsString('goes to team@post.example.com', self::text($seen, '//*[@data-catch-all]'));
        self::assertSame(0, $seen->query("$item | //*[@data-catch-all-hint]")->length);
        $this->browser($viewer, 'POST', "$at/catch-all", ['catch_all' => 'none', '_version' => '3']);
        $stranger = $this->signIn($this->member($this->tenant('Other'), 'owner', 'stranger@example.com'));
        $this->browser($stranger, 'POST', "$at/catch-all", ['catch_all' => 'none', '_version' => '3']);
        self::assertStringNotContainsString('post.example.com', $this->browser($stranger, 'GET', "$at/catch-all")->body);
        self::assertSame($team->publicId, $stored());

        // Its mailbox deleted: the page and the modal say it does not work now.
        $this->services->sharedMailboxService()->delete($operator, $tenant->publicId, $team->publicId);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame('deleted', $page->query('//*[@data-catch-all]/@data-catch-all')->item(0)?->nodeValue);
        self::assertSame(1, $this->dom($this->browser($owner, 'GET', "$at/catch-all"))->query('//*[@data-catch-all-deleted]')->length);

        // Remove it.
        $this->browser($owner, 'POST', "$at/catch-all", ['catch_all' => 'none', '_version' => '3']);
        self::assertNull($stored());
        self::assertSame('off', $this->dom($this->browser($owner, 'GET', $at))->query('//*[@data-catch-all]/@data-catch-all')->item(0)?->nodeValue);
    }
}
