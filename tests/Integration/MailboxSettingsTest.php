<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\MailServer\Mailbox;
use Mailkern\MailServer\MailboxSettings;
use Mailkern\MailServer\MailboxSettingsRules;
use Mailkern\MailServer\MailboxSettingsService;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Unit\MailboxSettingsRulesTest;

/** The settings document of a mailbox (#2235): one per mailbox, its versions, its limits, and what deletion and a backup do to it. */
final class MailboxSettingsTest extends AppTestCase
{
    private MailboxSettingsService $settings;
    private Tenant $tenant;
    private Mailbox $one;
    private Mailbox $two;

    protected function setUp(): void
    {
        parent::setUp();
        $this->settings = $this->services->mailboxSettingsService();
        $this->tenant = $this->tenant('Settings tenant');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($this->tenant, 'mail.example.com', Actor::system());
        $this->one = $directory->addMailbox($this->tenant, 'one@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        $this->two = $directory->addMailbox($this->tenant, 'two@mail.example.com', 'mailkern-mailbox-password', Actor::system());
    }

    private static function as(Mailbox $m): Actor
    {
        return Actor::mailbox($m->id, $m->publicId, $m->address, $m->tenantId, $m->tenantPublicId);
    }

    /** @return array<string, mixed> */
    private static function plain(MailboxSettings $s): array
    {
        return json_decode(json_encode($s->settings, JSON_THROW_ON_ERROR), true, 64, JSON_THROW_ON_ERROR);
    }

    private function documents(): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM mailbox_settings');
    }

    public function testNothingIsSavedUntilTheMailboxSavesIt(): void
    {
        $none = $this->settings->get(self::as($this->one));
        self::assertSame([0, [], null], [$none->version, self::plain($none), $none->updatedAt]);
        self::assertSame(0, $this->documents(), 'reading makes no document');
    }

    public function testADocumentIsReplacedWholeAndItsVersionGoesUpWithEachChange(): void
    {
        $me = self::as($this->one);
        $first = $this->settings->save($me, 0, MailboxSettingsRulesTest::full());
        self::assertSame([1, MailboxSettingsRulesTest::full()], [$first->version, self::plain($first)]);
        self::assertEquals($first, $this->settings->get($me));

        $this->tick();
        self::assertEquals($first, $this->settings->save($me, 1, array_reverse(MailboxSettingsRulesTest::full(), true)), 'the same settings change nothing');

        $second = $this->settings->save($me, 1, ['theme' => 'light', 'listOrders' => []]);
        self::assertSame(2, $second->version);
        self::assertEquals((object) ['theme' => 'light', 'listOrders' => new \stdClass()], $second->settings, 'what was left out is gone, and an empty object is an object');
        self::assertGreaterThan($first->updatedAt, $second->updatedAt);

        $emptied = $this->settings->save($me, 2, []);
        self::assertSame([3, []], [$emptied->version, self::plain($emptied)], 'emptied is not the same as never saved');
        self::assertSame(1, $this->documents(), 'one document per mailbox');
    }

    public function testAMailboxHasOnlyItsOwnDocument(): void
    {
        $this->settings->save(self::as($this->one), 0, ['theme' => 'dark']);
        self::assertSame(0, $this->settings->get(self::as($this->two))->version);
        $this->settings->save(self::as($this->two), 0, ['theme' => 'light']);
        self::assertSame(['theme' => 'dark'], self::plain($this->settings->get(self::as($this->one))));

        // the mailbox's id with another tenant finds nothing and saves nothing
        $other = $this->tenant('Other tenant');
        $foreign = Actor::mailbox($this->one->id, $this->one->publicId, $this->one->address, $other->id, $other->publicId);
        self::assertSame(0, $this->settings->get($foreign)->version);
        $this->assertRefused(fn () => $this->settings->save($foreign, 0, ['theme' => 'light']), 404, 'not_found');
        self::assertSame(['theme' => 'dark'], self::plain($this->settings->get(self::as($this->one))));
    }

    public function testOnlyAMailboxReachesASettingsDocument(): void
    {
        foreach ([fn () => $this->settings->get($this->operatorActor()), fn () => $this->settings->save($this->operatorActor(), 0, [])] as $call) {
            try {
                $call();
                self::fail('Expected a refusal.');
            } catch (\InvalidArgumentException $e) {
                self::assertSame('Only a mailbox reads and saves its own settings.', $e->getMessage());
            }
        }
    }

    public function testARefusedDocumentLeavesTheSavedOneAsItWas(): void
    {
        $me = self::as($this->one);
        $saved = $this->settings->save($me, 0, ['theme' => 'dark']);
        $this->assertRefused(fn () => $this->settings->save($me, 1, ['theme' => 'light', 'password' => 'x']), 422, 'validation_failed');
        $this->assertRefused(fn () => $this->settings->save($me, 1, ['imageSenders' => array_fill(0, 1_000, str_repeat('a', 100))]), 422, 'validation_failed');
        self::assertEquals($saved, $this->settings->get($me));
    }

    public function testTheLargestDocumentFitsItsColumn(): void
    {
        $senders = array_fill(0, 256, str_repeat('a', 252));
        $senders[] = str_repeat('a', MailboxSettingsRules::MAX_BYTES - strlen(MailboxSettingsRules::clean(['imageSenders' => $senders])) - 3);
        $this->settings->save(self::as($this->one), 0, ['imageSenders' => $senders]);
        self::assertSame(MailboxSettingsRules::MAX_BYTES, (int) $this->db->value('SELECT OCTET_LENGTH(settings) FROM mailbox_settings'));
        self::assertSame(['imageSenders' => $senders], self::plain($this->settings->get(self::as($this->one))));
    }

    public function testASaveIsNotAudited(): void
    {
        $before = (int) $this->db->value('SELECT COUNT(*) FROM audit_events');
        $this->settings->save(self::as($this->one), 0, ['imageSenders' => ['news@example.com']]);
        self::assertSame($before, (int) $this->db->value('SELECT COUNT(*) FROM audit_events'));
    }

    public function testADeletedMailboxKeepsItsDocumentUntilItIsErased(): void
    {
        $saved = $this->settings->save(self::as($this->one), 0, ['theme' => 'dark']);
        $kept = $this->settings->save(self::as($this->two), 0, ['theme' => 'light']);
        $mailboxes = $this->services->mailboxService();
        $operator = $this->operatorActor();
        [$t, $id] = [$this->tenant->publicId, $this->one->publicId];

        $mailboxes->delete($operator, $t, $id);
        $this->assertRefused(fn () => $this->settings->save(self::as($this->one), 1, ['theme' => 'light']), 404, 'not_found');
        $mailboxes->restore($operator, $t, $id);
        self::assertEquals($saved, $this->settings->get(self::as($this->one)), 'a restored mailbox has its settings again');

        $mailboxes->delete($operator, $t, $id);
        $preview = $mailboxes->previewHardDelete($operator, $t, $id);
        self::assertStringContainsString('"type":"mailbox_settings","count":1', json_encode($preview, JSON_THROW_ON_ERROR), 'the person who erases it is told');
        $mailboxes->hardDelete($operator, $t, $id, $preview['confirm_token']);
        self::assertSame([$this->two->id], array_map('intval', $this->db->column('SELECT mailbox_id FROM mailbox_settings')));
        self::assertEquals($kept, $this->settings->get(self::as($this->two)));
    }

    public function testTheDocumentsGoWithTheirTenant(): void
    {
        $this->settings->save(self::as($this->one), 0, ['theme' => 'dark']);
        $this->settings->save(self::as($this->two), 0, ['theme' => 'light']);
        $tenants = $this->services->tenantService();
        $operator = $this->operatorActor();
        $tenants->delete($operator, $this->tenant->publicId);
        self::assertSame(2, $this->documents());
        $preview = $tenants->previewHardDelete($operator, $this->tenant->publicId);
        $tenants->hardDelete($operator, $this->tenant->publicId, $preview['confirm_token']);
        self::assertSame(0, $this->documents());
    }

    /**
     * The documents are in the control plane's database, so its dump has them. The rows are read and written back here
     * as a dump and its restore do: nothing outside the row is needed to read a document again.
     */
    public function testADocumentIsWholeAgainFromItsRowInADump(): void
    {
        $me = self::as($this->one);
        $this->settings->save($me, 0, ['theme' => 'dark']);
        $saved = $this->settings->save($me, 1, MailboxSettingsRulesTest::full());
        $mailbox = $this->db->row('SELECT * FROM mailboxes WHERE id = ?', [$this->one->id]);
        $document = $this->db->row('SELECT * FROM mailbox_settings WHERE mailbox_id = ?', [$this->one->id]);
        self::assertNotNull($mailbox);
        self::assertNotNull($document);
        unset($mailbox['live_address']); // a generated column, which a dump leaves out too

        $this->db->execute('DELETE FROM mailboxes WHERE id = ?', [$this->one->id]);
        self::assertSame(0, $this->documents());
        $this->db->insert('mailboxes', $mailbox);
        $this->db->insert('mailbox_settings', $document);

        self::assertEquals($saved, $this->settings->get($me));
        self::assertSame(3, $this->settings->save($me, 2, ['theme' => 'light'])->version, 'and the versions go on from there');
    }
}
