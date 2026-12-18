<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;

/**
 * The shared mailboxes page (M8.2b, work item #941): the tenant's section, adding one with its members, editing the
 * members one a line, a refused member, deleting and restoring, what a viewer sees, and another tenant's page.
 */
final class SharedMailboxPagesTest extends AppTestCase
{
    private const string MAILBOX_PASSWORD = 'mailkern-page-password';

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    public function testAnOwnerAddsASharedMailboxAndItsMembers(): void
    {
        $tenant = $this->tenant('Acme');
        $actor = $this->operatorActor();
        $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        foreach (['one', 'two'] as $local) {
            $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => "$local@mail.example.com", 'password' => self::MAILBOX_PASSWORD]);
        }
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/shared-mailboxes";

        $empty = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame('Shared mailboxes', trim((string) $empty->query('//h1')->item(0)?->textContent));
        self::assertSame(['Shared mailboxes'], $this->texts($empty, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));

        $form = $this->dom($this->browser($owner, 'GET', "$at/new"));
        self::assertSame(1, $form->query('//textarea[@name="members"]')->length);
        self::assertSame(0, $form->query('//input[@name="password"]')->length, 'A shared mailbox has no password.');

        $bad = $this->browser($owner, 'POST', $at, ['address' => 'team@mail.example.com', 'members' => "one@mail.example.com\nnobody@mail.example.com", 'bytes' => '', 'messages' => '']);
        self::assertSame(422, $bad->status, $bad->body);
        self::assertStringContainsString('is not a mailbox of this tenant', (string) $this->dom($bad)->query('//*[@data-error-for="members"]')->item(0)?->textContent);
        $made = $this->browser($owner, 'POST', $at, ['address' => 'team@mail.example.com', 'members' => "two@mail.example.com\none@mail.example.com", 'bytes' => '', 'messages' => '']);
        self::assertSame([303, $at], [$made->status, $made->headers['Location'] ?? null], $made->body);
        $id = (string) $this->db->value("SELECT public_id FROM mailboxes WHERE kind = 'shared'");
        $rows = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['team@mail.example.com'], array_slice($this->texts($rows, "//tr[@data-row='$id']/td"), 0, 1));
        self::assertSame(['one@mail.example.com', 'two@mail.example.com'], $this->texts($rows, "//tr[@data-row='$id']/td[2]/span"));
        self::assertSame(0, $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/mailboxes"))->query("//tr[@data-row='$id']")->length, 'Not among the mailboxes that log in.');

        $edit = $this->dom($this->browser($owner, 'GET', "$at/$id/edit"));
        self::assertSame(0, $edit->query('//input[@name="address"]')->length, 'The address cannot be edited.');
        self::assertSame("one@mail.example.com\ntwo@mail.example.com", $edit->query('//textarea[@name="members"]')->item(0)?->textContent);
        $saved = $this->browser($owner, 'POST', "$at/$id", ['_version' => '1', 'members' => 'two@mail.example.com', 'bytes' => '', 'messages' => '500']);
        self::assertSame(303, $saved->status, $saved->body);
        $shared = $this->services->sharedMailboxService()->get($actor, $tenant->publicId, $id);
        self::assertSame([['two@mail.example.com'], 500], [$shared->members, $shared->quotaMessages]);

        $deleted = $this->browser($owner, 'POST', "$at/$id/delete");
        self::assertSame(303, $deleted->status, $deleted->body);
        self::assertNull($this->services->mailDirectory()->recipient('team@mail.example.com'));
        $restored = $this->browser($owner, 'POST', "$at/$id/restore");
        self::assertSame(303, $restored->status, $restored->body);
        self::assertNotNull($this->services->mailDirectory()->recipient('team@mail.example.com'));

        // A viewer reads it and changes nothing; another tenant's owner sees none of it.
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $read = $this->dom($this->browser($viewer, 'GET', $at));
        self::assertSame(1, $read->query("//tr[@data-row='$id']")->length);
        self::assertSame([], $this->texts($read, '//*[@data-header-actions]/a'), 'No create button.');
        self::assertSame(403, $this->browser($viewer, 'POST', "$at/$id", ['_version' => '3', 'members' => '', 'bytes' => '', 'messages' => ''])->status);
        $stranger = $this->signIn($this->member($this->tenant('Other'), 'owner', 'stranger@example.com'));
        self::assertSame(404, $this->browser($stranger, 'GET', $at)->status);
    }
}
