<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;

/**
 * M8.3: the litigation hold on the edit forms of a mailbox, a shared mailbox and a tenant: a checkbox and its reason,
 * saved as the API's litigation_hold, shown ticked again, and lifted by unticking. A form saved for something else
 * leaves the hold as it is.
 */
final class LitigationHoldPagesTest extends AppTestCase
{
    /**
     * What the form at $path would send as it stands: its inputs' values, ticked boxes, chosen options, text areas.
     *
     * @return array<string, mixed>
     */
    private function formValues(array $session, string $path): array
    {
        $form = $this->dom($this->browser($session, 'GET', $path));
        $values = [];
        foreach ($form->query('//form[@method="post" or @method="POST"]//input[@name]') as $input) {
            \assert($input instanceof \DOMElement);
            $name = $input->getAttribute('name');
            $type = $input->getAttribute('type');
            if (in_array($type, ['checkbox', 'radio'], true)) {
                if ($input->hasAttribute('checked')) {
                    str_ends_with($name, '[]') ? $values[substr($name, 0, -2)][] = $input->getAttribute('value') : $values[$name] = $input->getAttribute('value') ?: '1';
                }
                continue;
            }
            if ($type !== 'submit' && $name !== '_csrf') {
                $values[$name] = $input->getAttribute('value');
            }
        }
        foreach ($form->query('//form//textarea[@name]') as $area) {
            \assert($area instanceof \DOMElement);
            $values[$area->getAttribute('name')] = $area->textContent;
        }
        foreach ($form->query('//form//select[@name]') as $select) {
            \assert($select instanceof \DOMElement);
            $chosen = $form->query('.//option[@selected]', $select)->item(0);
            $values[$select->getAttribute('name')] = $chosen instanceof \DOMElement ? $chosen->getAttribute('value') : '';
        }
        return $values;
    }

    public function testAMailboxIsPutOnHoldAndLiftedOnItsForm(): void
    {
        $tenant = $this->tenant('mailkern-hold');
        $actor = $this->operatorActor();
        $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => 'mailkern-first-password', 'aliases' => ['info@mail.example.com']]);
        $op = $this->operatorSession();
        $base = "/tenants/{$tenant->publicId}/mailboxes/{$mailbox->publicId}";

        $values = $this->formValues($op, "$base/edit");
        self::assertArrayNotHasKey('on', $values, 'not ticked without a hold');
        self::assertSame('', $values['reason'] ?? null);

        $missing = $this->browser($op, 'POST', $base, ['on' => '1'] + $values);
        self::assertSame(422, $missing->status);
        self::assertStringContainsString('reason', strtolower(trim((string) $this->dom($missing)->query('//*[@data-error-for="reason"]')->item(0)?->textContent)));

        $saved = $this->browser($op, 'POST', $base, ['on' => '1', 'reason' => 'Matter 2026-21'] + $values);
        self::assertSame(303, $saved->status, $saved->body);
        $now = $this->services->mailboxService()->get($actor, $tenant->publicId, $mailbox->publicId);
        self::assertSame('Matter 2026-21', $now->holdReason);
        self::assertSame(['info@mail.example.com'], $now->aliases, 'the rest of the mailbox is as it was');

        $values = $this->formValues($op, "$base/edit");
        self::assertSame(['1', 'Matter 2026-21'], [$values['on'] ?? null, $values['reason'] ?? null], 'shown ticked, with its reason');
        // saved for something else, the hold stays
        self::assertSame(303, $this->browser($op, 'POST', $base, ['messages' => '500'] + $values)->status);
        self::assertNotNull($this->services->mailboxService()->get($actor, $tenant->publicId, $mailbox->publicId)->holdAt);

        $values = $this->formValues($op, "$base/edit");
        unset($values['on']);
        self::assertSame('', $values['confirm'] ?? null, 'the confirmation box is on the form, empty');
        // #969: unticked without the address typed in, the hold stays and the box says what to type
        $unconfirmed = $this->browser($op, 'POST', $base, $values);
        self::assertSame(422, $unconfirmed->status);
        self::assertStringContainsString('one@mail.example.com', (string) $this->dom($unconfirmed)->query('//*[@data-error-for="confirm"]')->item(0)?->textContent);
        self::assertNotNull($this->services->mailboxService()->get($actor, $tenant->publicId, $mailbox->publicId)->holdAt);
        self::assertSame(303, $this->browser($op, 'POST', $base, ['confirm' => 'one@mail.example.com'] + $values)->status, 'unticked, the old reason still in its box');
        self::assertNull($this->services->mailboxService()->get($actor, $tenant->publicId, $mailbox->publicId)->holdAt);
    }

    public function testATenantIsPutOnHoldOnItsForm(): void
    {
        $tenant = $this->tenant('mailkern-whole');
        $op = $this->operatorSession();
        $values = $this->formValues($op, "/tenants/{$tenant->publicId}/edit");
        // #969: the page says a tenant's hold does not cover its child tenants, and who may lift a hold
        $page = $this->browser($op, 'GET', "/tenants/{$tenant->publicId}/edit")->body;
        self::assertStringContainsString('not those of its child tenants', $page);
        self::assertStringContainsString('Only someone above whoever placed the hold may lift it', $page);
        $saved = $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", ['on' => '1', 'reason' => 'Regulator 8'] + $values);
        self::assertSame(303, $saved->status, $saved->body);
        $now = $this->services->tenantService()->get($this->operatorActor(), $tenant->publicId);
        self::assertSame([true, 'Regulator 8'], [$now->onHold(), $now->mailHoldReason]);
        self::assertSame('1', $this->formValues($op, "/tenants/{$tenant->publicId}/edit")['on'] ?? null);
    }
}
