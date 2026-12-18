<?php

declare(strict_types=1);

namespace Mailkern\Tests\Isolation;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * SMTP intake (slice 11): a client that signs in with a key sends for that key's own tenant only. There is no
 * tenant in the path to try another one, so the edges are the sending domains: another tenant's domain, and the
 * domains of a parent's children, are not the key's own.
 */
final class SmtpIsolationTest extends AppTestCase
{
    use SendingFixtures;

    public function testAKeySubmitsOnlyFromItsOwnTenantsDomains(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $their = $this->readyToSend($theirs, 'theirs-published.example');
        $mineSetup = $this->readyToSend($mine, 'mine-published.example');
        $myKey = $this->key($mine, [Scope::SMTP_SEND], 'mailkern-mine');
        $before = (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE tenant_id = ?', [$theirs->id]);

        $auth = $this->http('POST', '/v1/smtp/auth', $myKey['secret']);
        self::assertSame($mine->publicId, $auth->data()['tenant_id']);

        $refused = $this->http('POST', '/v1/smtp/messages', $myKey['secret'], ['from' => $their['from'], 'to' => ['a@example.org'], 'raw' => "From: {$their['from']}\r\n\r\nx"]);
        self::assertSame(422, $refused->status, $refused->body);
        self::assertStringContainsString('theirs-published.example is not one of this tenant\'s sending domains', $refused->body);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'));
        self::assertSame($before, (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE tenant_id = ?', [$theirs->id]), 'nothing is recorded in their tenant');

        $ok = $this->http('POST', '/v1/smtp/messages', $myKey['secret'], ['from' => $mineSetup['from'], 'to' => ['a@example.org'], 'raw' => "From: {$mineSetup['from']}\r\n\r\nx"]);
        self::assertSame(201, $ok->status, $ok->body);
        self::assertSame([$mine->id], array_map('intval', $this->db->column('SELECT DISTINCT tenant_id FROM messages')));
    }

    public function testAParentsKeyDoesNotSendFromAChildsDomainOverSmtp(): void
    {
        $parent = $this->tenant('Parent');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => 'Child']);
        $childSetup = $this->readyToSend($child, 'child-published.example');
        $parentKey = $this->key($parent, [Scope::SMTP_SEND, Scope::MESSAGES_WRITE], 'mailkern-parent');

        // Over the API a parent's key sends for the child by naming it in the path (slice 12); SMTP names no tenant,
        // so it is always the key's own, and the child's domain is not the parent's.
        $refused = $this->http('POST', '/v1/smtp/messages', $parentKey['secret'], ['from' => $childSetup['from'], 'to' => ['a@example.org'], 'raw' => "From: {$childSetup['from']}\r\n\r\nx"]);
        self::assertSame(422, $refused->status, $refused->body);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'));

        // A child's own key sends from it.
        $childKey = $this->key($child, [Scope::SMTP_SEND], 'mailkern-child');
        $ok = $this->http('POST', '/v1/smtp/messages', $childKey['secret'], ['from' => $childSetup['from'], 'to' => ['a@example.org'], 'raw' => "From: {$childSetup['from']}\r\n\r\nx"]);
        self::assertSame(201, $ok->status, $ok->body);
        self::assertSame($child->publicId, $this->http('POST', '/v1/smtp/auth', $childKey['secret'])->data()['tenant_id']);
    }
}
