<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Suppressions\SuppressionAdded;
use Mailkern\Suppressions\SuppressionList;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Suppressions\SuppressionList, the interface slice 7's dispatcher and slice 8's feedback use: hashing,
 * the active reasons, adding with the stronger reason winning, per tenant, and inside the caller's
 * transaction.
 */
final class SuppressionListTest extends AppTestCase
{
    private SuppressionList $list;
    private Tenant $tenant;

    protected function setUp(): void
    {
        parent::setUp();
        $this->list = $this->services->suppressionList();
        $this->tenant = $this->tenant();
    }

    private function reasons(string $email, ?Tenant $tenant = null): array
    {
        return $this->list->activeReasons(($tenant ?? $this->tenant)->id, (string) $this->list->hashOf($email));
    }

    public function testHashOfCanonicalisesAndRefusesWhatIsNotAnAddress(): void
    {
        $hash = $this->list->hashOf('Pat@Example.com');
        self::assertMatchesRegularExpression('/^[0-9a-f]{64}$/', (string) $hash);
        self::assertSame($hash, $this->list->hashOf(' pat@example.COM '));
        self::assertNotSame($hash, $this->list->hashOf('pat@example.org'));
        self::assertSame($this->services->lookupHasher()->email('pat@example.com'), $hash, 'The same key slice 7 hashes recipients with.');
        self::assertNull($this->list->hashOf('not an address'));
        self::assertNotSame(hash('sha256', 'email:pat@example.com'), $hash, 'Keyed: nobody without APP_KEY can test an address against the table.');
    }

    public function testAddSuppressesANewAddressAndActiveReasonsSeesIt(): void
    {
        self::assertSame([], $this->reasons('pat@example.com'));
        $added = $this->list->add($this->tenant->id, 'Pat@Example.com', 'hard_bounced', 'feedback', Actor::system(), 'Bounce: 550 5.1.1 user unknown');

        self::assertSame(SuppressionAdded::ADDED, $added->outcome);
        self::assertSame(['pat@example.com', 'hard_bounced', 'feedback', 'Bounce: 550 5.1.1 user unknown'], [$added->suppression->email, $added->suppression->reason, $added->suppression->source, $added->suppression->note]);
        self::assertSame(['hard_bounced'], $this->reasons('pat@example.com'));
        self::assertSame(['system', 'suppression.created', '{"reason":"hard_bounced","source":"feedback"}'], array_values($this->db->row("SELECT actor_type, action, detail FROM audit_events WHERE target_type = 'suppression'") ?? []));
    }

    public function testAStrongerReasonReplacesAWeakerOneAndAWeakerOneNeverReplacesAStronger(): void
    {
        $first = $this->list->add($this->tenant->id, 'pat@example.com', 'hard_bounced', 'feedback', Actor::system());
        $complaint = $this->list->add($this->tenant->id, 'pat@example.com', 'complained', 'feedback', Actor::system());
        self::assertSame([SuppressionAdded::STRENGTHENED, $first->suppression->publicId, 'complained', 2], [$complaint->outcome, $complaint->suppression->publicId, $complaint->suppression->reason, $complaint->suppression->version]);

        $bounce = $this->list->add($this->tenant->id, 'pat@example.com', 'hard_bounced', 'feedback', Actor::system());
        self::assertSame([SuppressionAdded::UNCHANGED, 'complained'], [$bounce->outcome, $bounce->suppression->reason], 'A bounce after a complaint does not weaken it.');
        self::assertSame(['complained'], $this->reasons('pat@example.com'));
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM suppressions'));
        self::assertSame(['suppression.created', 'suppression.updated'], $this->db->column("SELECT action FROM audit_events WHERE target_type = 'suppression' ORDER BY id"));
    }

    public function testOneTenantsSuppressionNeverStopsAnotherTenantsMail(): void
    {
        $other = $this->tenant('Globex');
        $this->list->add($this->tenant->id, 'pat@example.com', 'complained', 'feedback', Actor::system());

        self::assertSame(['complained'], $this->reasons('pat@example.com'));
        self::assertSame([], $this->reasons('pat@example.com', $other));
    }

    public function testAddJoinsTheCallersTransaction(): void
    {
        try {
            $this->db->transaction(function (): void {
                $this->list->add($this->tenant->id, 'pat@example.com', 'complained', 'feedback', Actor::system());
                self::assertSame(['complained'], $this->reasons('pat@example.com'), 'Visible inside the transaction.');
                throw new \RuntimeException('The dispatcher gave up.');
            });
        } catch (\RuntimeException) {
        }
        self::assertSame([], $this->reasons('pat@example.com'), 'Rolled back with the caller.');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE target_type = ?', ['suppression']));
    }

    public function testAReleasedAddressIsSuppressedAnewByALaterAdd(): void
    {
        $first = $this->list->add($this->tenant->id, 'pat@example.com', 'manual', 'manual', Actor::system());
        $owner = $this->actorFor($this->member($this->tenant, 'owner', 'owner@example.com'));
        $this->services->suppressionService()->delete($owner, $this->tenant->publicId, $first->suppression->publicId);
        $this->tick();

        $again = $this->list->add($this->tenant->id, 'pat@example.com', 'hard_bounced', 'feedback', Actor::system());
        self::assertSame(SuppressionAdded::ADDED, $again->outcome);
        self::assertNotSame($first->suppression->publicId, $again->suppression->publicId, 'A new row; the released one stays released as a record.');
        self::assertSame(['hard_bounced'], $this->reasons('pat@example.com'));
    }

    public function testAddRefusesWhatIsNotAnAddressReasonOrSource(): void
    {
        foreach ([['not an address', 'manual', 'manual'], ['pat@example.com', 'bounced_once', 'feedback'], ['pat@example.com', 'manual', 'api']] as [$email, $reason, $source]) {
            try {
                $this->list->add($this->tenant->id, $email, $reason, $source, Actor::system());
                self::fail("Accepted $email $reason $source.");
            } catch (\InvalidArgumentException) {
            }
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM suppressions'));
    }
}
