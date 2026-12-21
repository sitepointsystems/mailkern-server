<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\Failure;
use Mailkern\Tenants\TenantRules;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

final class TenantRulesTest extends TestCase
{
    public function testAValidTenantIsTrimmedAndDefaultsAreLeftToTheService(): void
    {
        self::assertSame(['name' => 'Acme'], TenantRules::forCreate(['name' => '  Acme ']));
        self::assertSame(['name' => 'Acme', 'status' => 'suspended'], TenantRules::forCreate(['name' => 'Acme', 'status' => 'suspended']));
    }

    /** @return iterable<string, array{0: array<string, mixed>, 1: string, 2: string}> */
    public static function refusedCreates(): iterable
    {
        yield 'name missing' => [[], '/name', 'required'];
        yield 'name empty' => [['name' => '   '], '/name', 'required'];
        yield 'name too long' => [['name' => str_repeat('a', 121)], '/name', 'max_length'];
        yield 'name not text' => [['name' => 42], '/name', 'type'];
        yield 'name with a control character' => [['name' => "Ac\x07me"], '/name', 'format'];
        yield 'unknown status' => [['name' => 'Acme', 'status' => 'closed'], '/status', 'enum'];
        yield 'unknown field' => [['name' => 'Acme', 'plan' => 'gold'], '/plan', 'unknown_field'];
    }

    #[DataProvider('refusedCreates')]
    public function testEachRuleRefusesWithThePointerAndCode(array $input, string $pointer, string $code): void
    {
        try {
            TenantRules::forCreate($input);
            self::fail('Expected a validation failure.');
        } catch (Failure $f) {
            self::assertSame(422, $f->status);
            self::assertContains(['pointer' => $pointer, 'code' => $code], array_map(static fn (array $e): array => ['pointer' => $e['pointer'], 'code' => $e['code']], $f->extra['errors']));
        }
    }

    public function testLimitsAreAnObjectOfKnownLimitsStoredWhole(): void
    {
        // every known limit is stored (#1549 and #1550 added three); TenantService keeps those three when an update leaves them out
        $rest = ',"quarantine_bytes":null,"mail_storage_bytes":null,"mail_storage_messages":null}';
        self::assertSame(['limits' => '{"daily_messages":5000' . $rest], TenantRules::forUpdate(['limits' => ['daily_messages' => 5000]]));
        self::assertSame(['limits' => '{"daily_messages":null' . $rest], TenantRules::forUpdate(['limits' => ['daily_messages' => null]]), 'null: no limit');
        self::assertSame(['limits' => '{"daily_messages":null' . $rest], TenantRules::forUpdate(['limits' => []]), 'the limits are replaced as a whole');
        self::assertSame(['name' => 'Acme', 'limits' => '{"daily_messages":1' . $rest], TenantRules::forCreate(['name' => 'Acme', 'limits' => ['daily_messages' => 1]]));
        self::assertSame(['limits' => '{"daily_messages":null,"quarantine_bytes":null,"mail_storage_bytes":2097152,"mail_storage_messages":null}'], TenantRules::forUpdate(['limits' => ['mail_storage_bytes' => 2097152]]), 'a new limit is stored in its place');
    }

    /** @return iterable<string, array{0: mixed, 1: string, 2: string}> */
    public static function refusedLimits(): iterable
    {
        yield 'not an object' => [5000, '/limits', 'type'];
        yield 'a list' => [[5000], '/limits', 'type'];
        yield 'unknown limit' => [['monthly_messages' => 5], '/limits/monthly_messages', 'unknown_field'];
        yield 'zero' => [['daily_messages' => 0], '/limits/daily_messages', 'range'];
        yield 'negative' => [['daily_messages' => -1], '/limits/daily_messages', 'range'];
        yield 'too many' => [['daily_messages' => TenantRules::MAX_DAILY_MESSAGES + 1], '/limits/daily_messages', 'range'];
        yield 'text' => [['daily_messages' => '100'], '/limits/daily_messages', 'range'];
        yield 'a fraction' => [['daily_messages' => 10.5], '/limits/daily_messages', 'range'];
    }

    #[DataProvider('refusedLimits')]
    public function testEachLimitRuleRefusesWithThePointerAndCode(mixed $limits, string $pointer, string $code): void
    {
        try {
            TenantRules::forUpdate(['limits' => $limits]);
            self::fail('Expected a validation failure.');
        } catch (Failure $f) {
            self::assertSame([['pointer' => $pointer, 'code' => $code]], array_map(static fn (array $e): array => ['pointer' => $e['pointer'], 'code' => $e['code']], $f->extra['errors']));
        }
    }

    public function testRetentionIsAnObjectOfKnownSettingsStoredWhole(): void
    {
        self::assertSame(['retention' => '{"message_bodies_days":7,"ledger_days":90,"audit_days":null,"usage_days":null,"trace_days":null,"quarantine_days":null,"mail_trash_days":null,"mail_junk_days":null,"mail_days":null}'], TenantRules::forUpdate(['retention' => ['message_bodies_days' => 7, 'ledger_days' => 90]]));
        self::assertSame(['retention' => '{"message_bodies_days":null,"ledger_days":14,"audit_days":null,"usage_days":null,"trace_days":null,"quarantine_days":null,"mail_trash_days":null,"mail_junk_days":null,"mail_days":null}'], TenantRules::forUpdate(['retention' => ['ledger_days' => 14]]), 'a setting left out is not set');
        self::assertSame(['retention' => '{"message_bodies_days":null,"ledger_days":null,"audit_days":null,"usage_days":null,"trace_days":null,"quarantine_days":null,"mail_trash_days":null,"mail_junk_days":null,"mail_days":null}'], TenantRules::forUpdate(['retention' => []]), 'replaced as a whole: back to the defaults');
        self::assertSame(['retention' => '{"message_bodies_days":365,"ledger_days":3650,"audit_days":null,"usage_days":null,"trace_days":null,"quarantine_days":null,"mail_trash_days":null,"mail_junk_days":null,"mail_days":null}'], TenantRules::forUpdate(['retention' => ['message_bodies_days' => 365, 'ledger_days' => 3650]]), 'the longest allowed');
        self::assertSame(['retention' => '{"message_bodies_days":30,"ledger_days":30,"audit_days":null,"usage_days":null,"trace_days":null,"quarantine_days":null,"mail_trash_days":null,"mail_junk_days":null,"mail_days":null}'], TenantRules::forUpdate(['retention' => ['message_bodies_days' => 30, 'ledger_days' => 30]]), 'bodies as long as the ledger');
        self::assertSame(['retention' => '{"message_bodies_days":60,"ledger_days":null,"audit_days":null,"usage_days":null,"trace_days":null,"quarantine_days":null,"mail_trash_days":null,"mail_junk_days":null,"mail_days":null}'], TenantRules::forUpdate(['retention' => ['message_bodies_days' => 60]]), 'checked against the ledger that applies when it is used');
        self::assertSame(['name' => 'Acme', 'retention' => '{"message_bodies_days":1,"ledger_days":1,"audit_days":null,"usage_days":null,"trace_days":null,"quarantine_days":null,"mail_trash_days":null,"mail_junk_days":null,"mail_days":null}'], TenantRules::forCreate(['name' => 'Acme', 'retention' => ['message_bodies_days' => 1, 'ledger_days' => 1]]));
    }

    /** @return iterable<string, array{0: mixed, 1: string, 2: string}> */
    public static function refusedRetention(): iterable
    {
        yield 'not an object' => [30, '/retention', 'type'];
        yield 'a list' => [[3, 30], '/retention', 'type'];
        yield 'unknown setting' => [['attachments_days' => 5], '/retention/attachments_days', 'unknown_field'];
        yield 'zero days' => [['ledger_days' => 0], '/retention/ledger_days', 'range'];
        yield 'negative' => [['message_bodies_days' => -1], '/retention/message_bodies_days', 'range'];
        yield 'bodies too long' => [['message_bodies_days' => 366], '/retention/message_bodies_days', 'range'];
        yield 'ledger too long' => [['ledger_days' => 3651], '/retention/ledger_days', 'range'];
        yield 'text' => [['ledger_days' => '30'], '/retention/ledger_days', 'range'];
        yield 'a fraction' => [['ledger_days' => 1.5], '/retention/ledger_days', 'range'];
        yield 'bodies longer than the ledger' => [['message_bodies_days' => 31, 'ledger_days' => 30], '/retention/message_bodies_days', 'range'];
    }

    #[DataProvider('refusedRetention')]
    public function testEachRetentionRuleRefusesWithThePointerAndCode(mixed $retention, string $pointer, string $code): void
    {
        try {
            TenantRules::forUpdate(['retention' => $retention]);
            self::fail('Expected a validation failure.');
        } catch (Failure $f) {
            self::assertSame([['pointer' => $pointer, 'code' => $code]], array_map(static fn (array $e): array => ['pointer' => $e['pointer'], 'code' => $e['code']], $f->extra['errors']));
        }
    }

    public function testTheSoftBounceRuleIsAnObjectOfKnownSettingsStoredWhole(): void
    {
        self::assertSame(['soft_bounces' => '{"bounce_days":2,"within_days":7}'], TenantRules::forUpdate(['soft_bounces' => ['bounce_days' => 2, 'within_days' => 7]]));
        self::assertSame(['soft_bounces' => '{"bounce_days":null,"within_days":30}'], TenantRules::forUpdate(['soft_bounces' => ['within_days' => 30]]), 'a setting left out is not set');
        self::assertSame(['soft_bounces' => '{"bounce_days":null,"within_days":null}'], TenantRules::forUpdate(['soft_bounces' => []]), 'replaced as a whole: back to the defaults');
        self::assertSame(['soft_bounces' => '{"bounce_days":30,"within_days":90}'], TenantRules::forUpdate(['soft_bounces' => ['bounce_days' => 30, 'within_days' => 90]]), 'the loosest allowed');
        self::assertSame(['soft_bounces' => '{"bounce_days":5,"within_days":5}'], TenantRules::forUpdate(['soft_bounces' => ['bounce_days' => 5, 'within_days' => 5]]), 'every day of the window');
        self::assertSame(['name' => 'Acme', 'soft_bounces' => '{"bounce_days":2,"within_days":2}'], TenantRules::forCreate(['name' => 'Acme', 'soft_bounces' => ['bounce_days' => 2, 'within_days' => 2]]));
    }

    /** @return iterable<string, array{0: mixed, 1: string, 2: string}> */
    public static function refusedSoftBounces(): iterable
    {
        yield 'not an object' => [3, '/soft_bounces', 'type'];
        yield 'a list' => [[3, 14], '/soft_bounces', 'type'];
        yield 'unknown setting' => [['bounces' => 5], '/soft_bounces/bounces', 'unknown_field'];
        yield 'one day is a bad day' => [['bounce_days' => 1], '/soft_bounces/bounce_days', 'range'];
        yield 'too many days' => [['bounce_days' => 31], '/soft_bounces/bounce_days', 'range'];
        yield 'a window of one day' => [['within_days' => 1], '/soft_bounces/within_days', 'range'];
        yield 'a window too long' => [['within_days' => 91], '/soft_bounces/within_days', 'range'];
        yield 'text' => [['bounce_days' => '3'], '/soft_bounces/bounce_days', 'range'];
        yield 'more days than the window' => [['bounce_days' => 8, 'within_days' => 7], '/soft_bounces/bounce_days', 'range'];
    }

    #[DataProvider('refusedSoftBounces')]
    public function testEachSoftBounceRuleRefusesWithThePointerAndCode(mixed $rule, string $pointer, string $code): void
    {
        try {
            TenantRules::forUpdate(['soft_bounces' => $rule]);
            self::fail('Expected a validation failure.');
        } catch (Failure $f) {
            self::assertSame([['pointer' => $pointer, 'code' => $code]], array_map(static fn (array $e): array => ['pointer' => $e['pointer'], 'code' => $e['code']], $f->extra['errors']));
        }
    }

    public function testAnUpdateTakesOnlyTheFieldsItIsGivenAndAllErrorsTogether(): void
    {
        self::assertSame(['status' => 'active'], TenantRules::forUpdate(['status' => 'active']));
        self::assertSame([], TenantRules::forUpdate([]));
        try {
            TenantRules::forUpdate(['name' => '', 'status' => 'gone']);
            self::fail('Expected a validation failure.');
        } catch (Failure $f) {
            self::assertSame(['/name', '/status'], array_column($f->extra['errors'], 'pointer'));
        }
    }
}
