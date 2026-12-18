<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Db\ListQuery;
use Mailkern\Suppressions\Suppression;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Suppressions through their service, against the real database: how the address is stored, one live
 * suppression per tenant and address, release and restore, update with its version check, the permanent
 * erase, roles, the deleted tenant, search, and the CSV import and export.
 */
final class SuppressionServiceTest extends AppTestCase
{
    private Tenant $tenant;
    private Actor $owner;

    protected function setUp(): void
    {
        parent::setUp();
        $this->tenant = $this->tenant();
        $this->owner = $this->actorFor($this->member($this->tenant, 'owner', 'owner@example.com'));
    }

    /** @param array<string, mixed> $input */
    private function create(string $email = 'pat@example.com', array $input = [], ?Actor $as = null, ?Tenant $tenant = null): Suppression
    {
        $this->tick();
        return $this->services->suppressionService()->create($as ?? $this->owner, ($tenant ?? $this->tenant)->publicId, $input + ['email' => $email]);
    }

    /** @return list<string> */
    private function reasons(string $email, ?Tenant $tenant = null): array
    {
        $list = $this->services->suppressionList();
        return $list->activeReasons(($tenant ?? $this->tenant)->id, (string) $list->hashOf($email));
    }

    private function release(Suppression $s): Suppression
    {
        $this->tick();
        return $this->services->suppressionService()->delete($this->owner, $this->tenant->publicId, $s->publicId);
    }

    /** Everything stored about suppressions and in the audit trail, as one string, to look for an address in. */
    private function everythingStored(): string
    {
        return json_encode([$this->db->rows('SELECT * FROM suppressions'), $this->db->rows('SELECT * FROM audit_events')], JSON_THROW_ON_ERROR);
    }

    public function testCreateStoresTheAddressHashedAndEncryptedNeverInClear(): void
    {
        $s = $this->create(' Pat@Example.COM ', ['reason' => 'unsubscribed', 'note' => 'Asked by phone']);

        self::assertMatchesRegularExpression('/^sup_[0-9A-HJKMNP-TV-Z]{26}$/', $s->publicId);
        self::assertSame(['pat@example.com', 'unsubscribed', 'manual', 'Asked by phone', true], [$s->email, $s->reason, $s->source, $s->note, $s->toApi($this->tenant->publicId)['active']]);
        $row = $this->db->row('SELECT * FROM suppressions WHERE id = ?', [$s->id]);
        self::assertSame($this->services->lookupHasher()->email('pat@example.com'), $row['email_hash']);
        self::assertStringStartsWith('v1.', (string) $row['email_encrypted']);
        self::assertStringNotContainsStringIgnoringCase('pat@example.com', $this->everythingStored(), 'The address is nowhere in clear: not in the row, not in the audit trail.');
        self::assertSame(['reason' => 'unsubscribed', 'source' => 'manual'], json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'suppression.created'"), true));
        self::assertSame(['unsubscribed'], $this->reasons('PAT@example.com'));
    }

    public function testTheCiphertextIsBoundToItsOwnRow(): void
    {
        $a = $this->create('a@example.com');
        $b = $this->create('b@example.com');
        $this->db->execute('UPDATE suppressions SET email_encrypted = (SELECT e FROM (SELECT email_encrypted AS e FROM suppressions WHERE id = ?) x) WHERE id = ?', [$a->id, $b->id]);

        $copied = $this->services->suppressionService()->get($this->owner, $this->tenant->publicId, $b->publicId);
        self::assertNull($copied->email, 'A ciphertext moved onto another row does not decrypt there.');
        self::assertSame(['manual'], $this->reasons('b@example.com'), 'The suppression still holds through its hash.');
    }

    public function testAnAddressIsSuppressedOncePerTenantButAnotherTenantMayHaveIt(): void
    {
        $first = $this->create('pat@example.com');
        $f = $this->assertRefused(fn () => $this->create('PAT@example.com'), 422, 'validation_failed');
        self::assertSame(['pointer' => '/email', 'code' => 'taken'], array_intersect_key($f->extra['errors'][0], ['pointer' => 1, 'code' => 1]));
        self::assertStringContainsString($first->publicId, $f->extra['errors'][0]['message']);

        $other = $this->tenant('Globex');
        $otherOwner = $this->actorFor($this->member($other, 'owner', 'globex@example.com'));
        $this->create('pat@example.com', [], $otherOwner, $other);
        self::assertSame(['manual'], $this->reasons('pat@example.com', $other));
        self::assertSame(2, (int) $this->db->value('SELECT COUNT(*) FROM suppressions'));
    }

    public function testAReleasedAddressIsNoLongerSuppressedAndRestoreSuppressesItAgain(): void
    {
        $s = $this->create('pat@example.com', ['reason' => 'hard_bounced']);
        $released = $this->release($s);

        self::assertNotNull($released->deletedAt);
        self::assertSame([], $this->reasons('pat@example.com'), 'Released: mail may reach the address again.');
        self::assertSame($released->deletedAt, $this->release($released)->deletedAt, 'Releasing again changes nothing.');
        self::assertSame('pat@example.com', $released->email, 'The released record still shows the address.');

        $restored = $this->services->suppressionService()->restore($this->owner, $this->tenant->publicId, $s->publicId);
        self::assertNull($restored->deletedAt);
        self::assertSame(['hard_bounced'], $this->reasons('pat@example.com'), 'Restored as it was, with its reason.');
        $this->assertRefused(fn () => $this->services->suppressionService()->restore($this->owner, $this->tenant->publicId, $s->publicId), 409, 'not_deleted');
        self::assertSame(['suppression.created', 'suppression.deleted', 'suppression.restored'], $this->db->column("SELECT action FROM audit_events WHERE target_type = 'suppression' ORDER BY id"));
    }

    public function testRestoreIsRefusedWhileTheAddressIsSuppressedAgain(): void
    {
        $old = $this->create('pat@example.com', ['reason' => 'manual']);
        $this->release($old);
        $new = $this->create('pat@example.com', ['reason' => 'complained']);

        $f = $this->assertRefused(fn () => $this->services->suppressionService()->restore($this->owner, $this->tenant->publicId, $old->publicId), 409, 'restore_conflict');
        self::assertStringContainsString('already suppressed', $f->detail);
        self::assertSame(['complained'], $this->reasons('pat@example.com'));
        self::assertNotSame($old->publicId, $new->publicId);
    }

    public function testUpdateChangesReasonAndNoteWithAVersionCheck(): void
    {
        $s = $this->create('pat@example.com');
        $service = $this->services->suppressionService();

        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $s->publicId, null, ['note' => 'x']), 428, 'version_required');
        $updated = $service->update($this->owner, $this->tenant->publicId, $s->publicId, 1, ['reason' => 'invalid', 'note' => 'Typo in the domain']);
        self::assertSame(['invalid', 'Typo in the domain', 2], [$updated->reason, $updated->note, $updated->version]);
        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $s->publicId, 1, ['note' => 'stale']), 412, 'version_mismatch');
        self::assertSame(2, $service->update($this->owner, $this->tenant->publicId, $s->publicId, 2, ['reason' => 'invalid'])->version, 'Nothing changed, nothing saved.');
        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $s->publicId, 2, ['email' => 'other@example.com']), 422, 'validation_failed');
        self::assertSame(['reason' => ['from' => 'manual', 'to' => 'invalid'], 'note_changed' => true], json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'suppression.updated'"), true), 'The audit says what changed, not the note itself.');

        $this->release($updated);
        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $s->publicId, 3, ['note' => 'x']), 409, 'deleted');
    }

    public function testHardDeleteErasesTheAddressFromTheDatabase(): void
    {
        $s = $this->create('erase.me@example.com', ['reason' => 'complained', 'note' => 'Complained twice']);
        $hash = $this->services->lookupHasher()->email('erase.me@example.com');
        $service = $this->services->suppressionService();
        $this->assertRefused(fn () => $service->previewHardDelete($this->owner, $this->tenant->publicId, $s->publicId), 409, 'not_deleted');
        $this->release($s);

        $preview = $service->previewHardDelete($this->owner, $this->tenant->publicId, $s->publicId);
        self::assertSame(['type' => 'suppression', 'id' => $s->publicId, 'name' => 'erase.me@example.com'], $preview['resource']);
        self::assertSame([['type' => 'email_address', 'count' => 1]], array_map(static fn (array $d): array => ['type' => $d['type'], 'count' => $d['count']], $preview['will_delete']));
        self::assertSame([[], []], [$preview['will_detach'], $preview['blocked_by']]);
        $this->assertRefused(fn () => $service->hardDelete($this->owner, $this->tenant->publicId, $s->publicId, null), 428, 'confirmation_required');

        $service->hardDelete($this->owner, $this->tenant->publicId, $s->publicId, $preview['confirm_token']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM suppressions'));
        $stored = $this->everythingStored();
        self::assertStringNotContainsStringIgnoringCase('erase.me', $stored, 'No copy of the address is left, in clear.');
        self::assertStringNotContainsString($hash, $stored, 'Nor its lookup hash.');
        self::assertSame(['reason' => 'complained', 'source' => 'manual'], json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'suppression.erased'"), true));
        self::assertSame([], $this->reasons('erase.me@example.com'));
        $this->assertRefused(fn () => $service->get($this->owner, $this->tenant->publicId, $s->publicId), 404, 'not_found');
    }

    public function testRolesOwnersReleaseMembersSuppressViewersRead(): void
    {
        $member = $this->actorFor($this->member($this->tenant, 'member'));
        $viewer = $this->actorFor($this->member($this->tenant, 'viewer'));
        $service = $this->services->suppressionService();

        $s = $this->create('by.member@example.com', [], $member);
        $service->update($member, $this->tenant->publicId, $s->publicId, 1, ['note' => 'Members edit']);
        $this->services->suppressionService()->import($member, $this->tenant->publicId, ['csv' => "by.import@example.com\n"]);
        $this->assertRefused(fn () => $service->delete($member, $this->tenant->publicId, $s->publicId), 403, 'missing_scope');

        self::assertCount(2, $service->list($viewer, $this->tenant->publicId, new ListQuery())->items);
        self::assertSame(2, $service->export($viewer, $this->tenant->publicId)['count']);
        $this->assertRefused(fn () => $this->create('by.viewer@example.com', [], $viewer), 403, 'missing_scope');
        $this->assertRefused(fn () => $service->import($viewer, $this->tenant->publicId, ['csv' => "x@example.com\n"]), 403, 'missing_scope');

        $readKey = $this->key($this->tenant, ['suppressions:read'])['actor'];
        $this->assertRefused(fn () => $this->create('by.key@example.com', [], $readKey), 403, 'missing_scope');
        self::assertSame('by.member@example.com', $service->get($readKey, $this->tenant->publicId, $s->publicId)->email);

        $stranger = $this->actorFor($this->member($this->tenant('Globex'), 'owner'));
        $this->assertRefused(fn () => $service->get($stranger, $this->tenant->publicId, $s->publicId), 404, 'not_found');
    }

    public function testADeletedTenantTakesNoNewSuppressionsAndHoldsBackRestore(): void
    {
        $s = $this->create('pat@example.com');
        $this->release($s);
        $operator = $this->operatorActor();
        $this->services->tenantService()->delete($operator, $this->tenant->publicId);

        $this->assertRefused(fn () => $this->create('new@example.com', [], $operator), 409, 'parent_deleted');
        $this->assertRefused(fn () => $this->services->suppressionService()->import($operator, $this->tenant->publicId, ['csv' => "a@example.com\n"]), 409, 'parent_deleted');
        $this->assertRefused(fn () => $this->services->suppressionService()->restore($operator, $this->tenant->publicId, $s->publicId), 409, 'parent_deleted');
    }

    public function testErasingTheTenantErasesItsSuppressions(): void
    {
        $this->create('a@example.com');
        $this->release($this->create('b@example.com'));
        $other = $this->tenant('Globex');
        $this->create('a@example.com', [], $this->actorFor($this->member($other, 'owner', 'globex@example.com')), $other);
        $operator = $this->operatorActor();
        $tenants = $this->services->tenantService();
        $tenants->delete($operator, $this->tenant->publicId);

        $preview = $tenants->previewHardDelete($operator, $this->tenant->publicId);
        $entry = array_values(array_filter($preview['will_delete'], static fn (array $d): bool => $d['type'] === 'suppression'))[0];
        self::assertSame(2, $entry['count'], 'Released ones included.');
        $tenants->hardDelete($operator, $this->tenant->publicId, $preview['confirm_token']);

        self::assertSame([(int) $other->id], array_map('intval', $this->db->column('SELECT tenant_id FROM suppressions')), "The other tenant's suppression stays.");
    }

    public function testSearchFindsAnAddressExactlyAndNotesByPartAndFiltersByReason(): void
    {
        $this->create('pat@example.com', ['note' => 'From the spring campaign']);
        $this->create('sam@example.com', ['reason' => 'hard_bounced', 'note' => 'Mailbox gone']);
        $this->release($this->create('kim@example.com', ['note' => 'Spring list']));
        $list = fn (string $q, string $state = 'active', ?string $reason = null): array => array_map(static fn (Suppression $s): string => (string) $s->email, $this->services->suppressionService()->list($this->owner, $this->tenant->publicId, new ListQuery($state, 25, null, $q), $reason)->items);

        self::assertSame(['sam@example.com', 'pat@example.com'], $list(''), 'Newest first, active only.');
        self::assertSame(['pat@example.com'], $list(' PAT@example.com '), 'An address is found exactly, however it is typed.');
        self::assertSame([], $list('pat@example'), 'Not a part of an address: they are stored encrypted.');
        self::assertSame(['pat@example.com'], $list('spring'));
        self::assertSame(['kim@example.com', 'pat@example.com'], $list('spring', 'all'));
        self::assertSame(['kim@example.com'], $list('kim@example.com', 'deleted'));
        self::assertSame(['sam@example.com'], $list('', 'active', 'hard_bounced'));
        $this->assertRefused(fn () => $list('', 'active', 'bounced'), 422, 'validation_failed');

        $page = $this->services->suppressionService()->list($this->owner, $this->tenant->publicId, new ListQuery('all', 2));
        self::assertNotNull($page->nextCursor);
        $rest = $this->services->suppressionService()->list($this->owner, $this->tenant->publicId, new ListQuery('all', 2, $page->nextCursor));
        self::assertSame(['pat@example.com'], array_map(static fn (Suppression $s): string => (string) $s->email, $rest->items));
    }

    public function testImportSkipsInvalidAddressesAndReportsThem(): void
    {
        $this->create('known@example.com', ['reason' => 'complained']);
        $csv = "email,reason,note\nnew.one@example.com,hard bounce,Old provider\nnot an address,manual,\nknown@example.com,manual,\nnew.two@example.com,,\nnew.one@example.com,manual,\nthree@example.com,deferred,\n";

        $this->tick();
        $report = $this->services->suppressionService()->import($this->owner, $this->tenant->publicId, ['csv' => $csv, 'reason' => 'unsubscribed', 'note' => 'Imported 4 Dec']);

        self::assertSame(['added' => 2, 'already_suppressed' => 1, 'rows' => 6], array_diff_key($report, ['skipped' => 1]));
        self::assertSame([[3, 'invalid_email'], [6, 'duplicate'], [7, 'invalid_reason']], array_map(static fn (array $s): array => [$s['line'], $s['code']], $report['skipped']));
        self::assertSame(['hard_bounced'], $this->reasons('new.one@example.com'));
        self::assertSame(['unsubscribed'], $this->reasons('new.two@example.com'), 'A row without a reason takes the request\'s.');
        self::assertSame(['complained'], $this->reasons('known@example.com'), 'An address already suppressed is left as it was.');
        $two = $this->services->suppressionService()->list($this->owner, $this->tenant->publicId, new ListQuery('active', 25, null, 'new.two@example.com'))->items[0];
        self::assertSame(['import', 'Imported 4 Dec'], [$two->source, $two->note]);
        self::assertSame(['added' => 2, 'already_suppressed' => 1, 'skipped' => 3, 'rows' => 6], json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'suppressions.imported'"), true));
        self::assertStringNotContainsStringIgnoringCase('new.one', (string) json_encode($this->db->rows('SELECT * FROM audit_events')), 'One audit event with counts; no addresses.');

        $again = $this->services->suppressionService()->import($this->owner, $this->tenant->publicId, ['csv' => $csv]);
        self::assertSame([0, 3], [$again['added'], $again['already_suppressed']], 'Importing the same file again adds nothing.');
    }

    public function testExportWritesTheTenantsListAndIsAudited(): void
    {
        $this->create('pat@example.com', ['reason' => 'hard_bounced', 'note' => 'Gone']);
        $this->release($this->create('kim@example.com'));
        $other = $this->tenant('Globex');
        $this->create('globex.only@example.com', [], $this->actorFor($this->member($other, 'owner', 'globex@example.com')), $other);
        $service = $this->services->suppressionService();

        $active = $service->export($this->owner, $this->tenant->publicId);
        self::assertSame([1, false, 'text/csv; charset=utf-8'], [$active['count'], $active['truncated'], $active['content_type']]);
        self::assertMatchesRegularExpression('/^suppressions-tnt_[0-9A-Z]{26}-active-\d{8}\.csv$/', $active['filename']);
        $lines = explode("\n", trim($active['csv']));
        self::assertSame(['email,reason,source,note,created_at,deleted_at'], [$lines[0]]);
        self::assertStringStartsWith('pat@example.com,hard_bounced,manual,Gone,', $lines[1]);
        self::assertStringNotContainsString('globex.only', $active['csv']);

        self::assertStringContainsString('kim@example.com', $service->export($this->owner, $this->tenant->publicId, 'deleted')['csv']);
        self::assertSame(2, $service->export($this->owner, $this->tenant->publicId, 'all')['count']);
        $this->assertRefused(fn () => $service->export($this->owner, $this->tenant->publicId, 'gone'), 422, 'validation_failed');
        self::assertSame([['state' => 'active', 'count' => 1], ['state' => 'deleted', 'count' => 1], ['state' => 'all', 'count' => 2]], array_map(static fn ($d): array => json_decode((string) $d, true), $this->db->column("SELECT detail FROM audit_events WHERE action = 'suppressions.exported' ORDER BY id")));
    }
}
