<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;

/**
 * The retention settings in the UI (slice 13): two number fields on the tenant form (operators) and on a child
 * tenant's form (the parent), and the days that apply in the lists' "Kept" column.
 */
final class RetentionPagesTest extends AppTestCase
{
    public function testAnOperatorSetsATenantsRetentionOnTheTenantsForm(): void
    {
        $tenant = $this->tenant('mailkern-acme');
        $op = $this->operatorSession();
        $form = $this->dom($this->browser($op, 'GET', "/tenants/{$tenant->publicId}/edit"));
        foreach (['message_bodies_days', 'ledger_days'] as $name) {
            self::assertSame('number', $form->query("//input[@name='$name']/@type")->item(0)?->nodeValue, $name);
            self::assertSame('', $form->query("//input[@name='$name']/@value")->item(0)?->nodeValue, "$name: not set yet");
        }
        $list = $this->dom($this->browser($op, 'GET', '/tenants'));
        self::assertSame('Kept', trim((string) $list->query('//th[normalize-space()="Kept"]')->item(0)?->textContent));
        self::assertStringContainsString('Bodies 3 d · ledger 30 d', (string) $list->query("//tr[@data-row='{$tenant->publicId}']//*[@data-retention]")->item(0)?->textContent);

        $fields = ['_version' => '1', 'name' => 'mailkern-acme', 'status' => 'active', 'daily_messages' => ''];
        $refused = $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", $fields + ['message_bodies_days' => '40', 'ledger_days' => '20']);
        self::assertSame(422, $refused->status);
        $error = trim((string) $this->dom($refused)->query('//*[@data-error-for="message_bodies_days"]')->item(0)?->textContent);
        self::assertStringContainsString('cannot be kept longer than the ledger', $error);
        self::assertSame('40', $this->dom($refused)->query("//input[@name='message_bodies_days']/@value")->item(0)?->nodeValue, 'what was typed stays');

        $saved = $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", $fields + ['message_bodies_days' => '7', 'ledger_days' => '90']);
        self::assertSame(303, $saved->status, $saved->body);
        self::assertSame(['message_bodies_days' => 7, 'ledger_days' => 90, 'audit_days' => null, 'usage_days' => null, 'trace_days' => null, 'quarantine_days' => null, 'mail_trash_days' => null, 'mail_junk_days' => null, 'mail_days' => null], json_decode((string) $this->db->value('SELECT retention FROM tenants WHERE id = ?', [$tenant->id]), true));
        $again = $this->dom($this->browser($op, 'GET', "/tenants/{$tenant->publicId}/edit"));
        self::assertSame('7', $again->query("//input[@name='message_bodies_days']/@value")->item(0)?->nodeValue);
        self::assertSame('90', $again->query("//input[@name='ledger_days']/@value")->item(0)?->nodeValue);
        self::assertStringContainsString('Bodies 7 d · ledger 90 d', (string) $this->dom($this->browser($op, 'GET', '/tenants'))->query("//tr[@data-row='{$tenant->publicId}']//*[@data-retention]")->item(0)?->textContent);

        // Emptied: back to the defaults.
        self::assertSame(303, $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", ['_version' => '2', 'message_bodies_days' => '', 'ledger_days' => ''] + $fields)->status);
        self::assertSame(['message_bodies_days' => 3, 'ledger_days' => 30, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $this->services->tenantService()->get($this->operatorActor(), $tenant->publicId)->effectiveRetention());
    }

    public function testAParentSetsAChildsRetentionAndTheChildsOwnPeopleCannot(): void
    {
        $parent = $this->tenant('mailkern-parent');
        $owner = $this->signIn($this->member($parent, 'owner', 'mailkern-owner@example.com'));
        $base = "/tenants/{$parent->publicId}/children";
        $saved = $this->browser($owner, 'POST', $base, ['name' => 'mailkern-child', 'status' => 'active', 'daily_messages' => '', 'message_bodies_days' => '2', 'ledger_days' => '10']);
        self::assertSame(303, $saved->status, $saved->body);
        $childId = (string) $this->db->value("SELECT public_id FROM tenants WHERE name = 'mailkern-child'");
        self::assertSame(['message_bodies_days' => 2, 'ledger_days' => 10, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $this->services->tenantService()->get($this->operatorActor(), $childId)->effectiveRetention());
        self::assertStringContainsString('Bodies 2 d · ledger 10 d', (string) $this->dom($this->browser($owner, 'GET', $base))->query("//tr[@data-row='$childId']//*[@data-retention]")->item(0)?->textContent);
        $edit = $this->dom($this->browser($owner, 'GET', "$base/$childId/edit"));
        self::assertSame('10', $edit->query("//input[@name='ledger_days']/@value")->item(0)?->nodeValue);

        // The child's own owner has no form for its tenant, and no way to post one.
        $child = $this->services->tenantService()->get($this->operatorActor(), $childId);
        $childOwner = $this->signIn($this->member($child, 'owner', 'mailkern-child-owner@example.com'));
        self::assertContains($this->browser($childOwner, 'GET', "/tenants/$childId/edit")->status, [403, 404]);
        self::assertContains($this->browser($childOwner, 'POST', "/tenants/$childId", ['_version' => '1', 'name' => 'mailkern-child', 'status' => 'active', 'ledger_days' => '3650'])->status, [403, 404]);
        self::assertSame(10, $this->services->tenantService()->get($this->operatorActor(), $childId)->effectiveRetention()['ledger_days']);
    }
}
