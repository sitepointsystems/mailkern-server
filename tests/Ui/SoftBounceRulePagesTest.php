<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;

/**
 * The soft bounce rule in the UI (#291): two number fields on the tenant form (operators) and the child tenant
 * form (the parent), and the reason "Repeated soft bounces" on the suppressions pages.
 */
final class SoftBounceRulePagesTest extends AppTestCase
{
    public function testAnOperatorSetsTheRuleOnTheTenantsForm(): void
    {
        $tenant = $this->tenant('mailkern-acme');
        $op = $this->operatorSession();
        $form = $this->dom($this->browser($op, 'GET', "/tenants/{$tenant->publicId}/edit"));
        foreach (['bounce_days', 'within_days'] as $name) {
            self::assertSame('number', $form->query("//input[@name='$name']/@type")->item(0)?->nodeValue, $name);
            self::assertSame('', $form->query("//input[@name='$name']/@value")->item(0)?->nodeValue, "$name: not set");
        }
        $text = preg_replace('/\s+/', ' ', (string) $form->query('//main')->item(0)?->textContent);
        self::assertStringContainsString('is suppressed as "Repeated soft bounces". 2 to 30. Leave empty for Mailkern\'s default (3 days).', (string) $text);
        self::assertStringContainsString('(14 days). A single soft bounce never suppresses', (string) $text);

        $fields = ['_version' => '1', 'name' => 'mailkern-acme', 'status' => 'active', 'daily_messages' => '', 'message_bodies_days' => '', 'ledger_days' => ''];
        $refused = $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", $fields + ['bounce_days' => '9', 'within_days' => '5']);
        self::assertSame(422, $refused->status);
        self::assertStringContainsString('more days with a soft bounce than days in the window', trim((string) $this->dom($refused)->query('//*[@data-error-for="bounce_days"]')->item(0)?->textContent));

        $saved = $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", $fields + ['bounce_days' => '4', 'within_days' => '21']);
        self::assertSame(303, $saved->status, $saved->body);
        self::assertSame(['bounce_days' => 4, 'within_days' => 21], json_decode((string) $this->db->value('SELECT soft_bounces FROM tenants WHERE id = ?', [$tenant->id]), true));
        $again = $this->dom($this->browser($op, 'GET', "/tenants/{$tenant->publicId}/edit"));
        self::assertSame('4', $again->query("//input[@name='bounce_days']/@value")->item(0)?->nodeValue);
        self::assertSame('21', $again->query("//input[@name='within_days']/@value")->item(0)?->nodeValue);
    }

    public function testAParentSetsAChildsRuleAndTheReasonShowsOnTheSuppressionsPage(): void
    {
        $parent = $this->tenant('mailkern-parent');
        $owner = $this->signIn($this->member($parent, 'owner', 'mailkern-owner@example.com'));
        $saved = $this->browser($owner, 'POST', "/tenants/{$parent->publicId}/children", ['name' => 'mailkern-child', 'status' => 'active', 'daily_messages' => '', 'bounce_days' => '2', 'within_days' => '7']);
        self::assertSame(303, $saved->status, $saved->body);
        $childId = (string) $this->db->value("SELECT public_id FROM tenants WHERE name = 'mailkern-child'");
        self::assertSame(['bounce_days' => 2, 'within_days' => 7], $this->services->tenantService()->get($this->operatorActor(), $childId)->effectiveSoftBounces());

        $this->services->suppressionList()->add($parent->id, 'mailkern-full@example.org', 'soft_bounced', 'feedback', \Mailkern\Tenancy\Actor::system(), 'Soft bounces on 3 different days within 14 days.');
        $list = $this->browser($owner, 'GET', "/tenants/{$parent->publicId}/suppressions");
        self::assertStringContainsString('Repeated soft bounces', $list->body);
        $filter = $this->dom($this->browser($owner, 'GET', "/tenants/{$parent->publicId}/suppressions", query: ['reason' => 'soft_bounced']));
        self::assertSame(1, $filter->query('//tr[@data-row]')->length);
    }
}
