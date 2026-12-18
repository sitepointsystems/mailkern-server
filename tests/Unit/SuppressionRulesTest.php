<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\Failure;
use Mailkern\Suppressions\Suppression;
use Mailkern\Suppressions\SuppressionRules;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/** Every field of a suppression: what is accepted, how it is stored, and what is refused with which code. */
final class SuppressionRulesTest extends TestCase
{
    public function testCreateCanonicalisesTheAddressAndDefaultsReasonAndNote(): void
    {
        self::assertSame(['email' => 'pat.person@example.com', 'reason' => 'manual', 'note' => ''], SuppressionRules::forCreate(['email' => '  Pat.Person@EXAMPLE.com ']));
        self::assertSame(['email' => 'a@example.org', 'reason' => 'hard_bounced', 'note' => 'From the old provider'], SuppressionRules::forCreate(['email' => 'a@example.org', 'reason' => 'hard_bounced', 'note' => ' From the old provider ']));
        self::assertSame('name@xn--bcher-kva.example', SuppressionRules::forCreate(['email' => 'name@XN--BCHER-KVA.example'])['email'], 'An international domain is given in its ASCII form, as for sending domains.');
        foreach (Suppression::REASONS as $reason) {
            self::assertSame($reason, SuppressionRules::forCreate(['email' => 'a@example.com', 'reason' => $reason])['reason']);
        }
        self::assertSame(str_repeat('n', 500), SuppressionRules::forCreate(['email' => 'a@example.com', 'note' => str_repeat('n', 500)])['note']);
    }

    /** @return iterable<string, array{array<string, mixed>, string, string}> */
    public static function refusedCreates(): iterable
    {
        yield 'no address' => [[], '/email', 'required'];
        yield 'empty address' => [['email' => ''], '/email', 'required'];
        yield 'not text' => [['email' => 42], '/email', 'type'];
        yield 'no at sign' => [['email' => 'pat.example.com'], '/email', 'format'];
        yield 'no domain dot' => [['email' => 'pat@localhost'], '/email', 'format'];
        yield 'two at signs' => [['email' => 'pat@@example.com'], '/email', 'format'];
        yield 'too long' => [['email' => str_repeat('a', 64) . '@' . str_repeat('b', 63) . '.' . str_repeat('c', 63) . '.' . str_repeat('d', 63) . '.example'], '/email', 'format'];
        yield 'unknown reason' => [['email' => 'a@example.com', 'reason' => 'spam'], '/reason', 'enum'];
        yield 'note too long' => [['email' => 'a@example.com', 'note' => str_repeat('n', 501)], '/note', 'max_length'];
        yield 'control characters in the note' => [['email' => 'a@example.com', 'note' => "one\ntwo"], '/note', 'format'];
        yield 'the source is Mailkern\'s' => [['email' => 'a@example.com', 'source' => 'feedback'], '/source', 'unknown_field'];
    }

    /** @param array<string, mixed> $input */
    #[DataProvider('refusedCreates')]
    public function testCreateRefuses(array $input, string $pointer, string $code): void
    {
        self::assertSame([$pointer, $code], $this->firstError(static fn () => SuppressionRules::forCreate($input)));
    }

    public function testUpdateTakesReasonAndNoteButNeverTheAddress(): void
    {
        self::assertSame(['reason' => 'complained', 'note' => 'Escalated'], SuppressionRules::forUpdate(['reason' => 'complained', 'note' => 'Escalated']));
        self::assertSame(['note' => ''], SuppressionRules::forUpdate(['note' => '']), 'A note can be cleared.');
        self::assertSame([], SuppressionRules::forUpdate([]));
        self::assertSame(['/email', 'read_only'], $this->firstError(static fn () => SuppressionRules::forUpdate(['email' => 'b@example.com'])));
        self::assertSame(['/reason', 'enum'], $this->firstError(static fn () => SuppressionRules::forUpdate(['reason' => 'bounced'])));
        self::assertSame(['/source', 'unknown_field'], $this->firstError(static fn () => SuppressionRules::forUpdate(['source' => 'import'])));
    }

    public function testImportTakesTheTextWithDefaultsAndRefusesWhatCannotBeRead(): void
    {
        self::assertSame(['csv' => "a@example.com\n", 'reason' => 'manual', 'note' => ''], SuppressionRules::forImport(['csv' => "a@example.com\n"]));
        self::assertSame(['csv' => 'x', 'reason' => 'unsubscribed', 'note' => 'Old list'], SuppressionRules::forImport(['csv' => 'x', 'reason' => 'unsubscribed', 'note' => 'Old list']));
        self::assertSame(['/csv', 'required'], $this->firstError(static fn () => SuppressionRules::forImport([])));
        self::assertSame(['/csv', 'required'], $this->firstError(static fn () => SuppressionRules::forImport(['csv' => ''])));
        self::assertSame(['/csv', 'type'], $this->firstError(static fn () => SuppressionRules::forImport(['csv' => ['a@example.com']])));
        self::assertSame(['/csv', 'max_length'], $this->firstError(static fn () => SuppressionRules::forImport(['csv' => str_repeat('a', SuppressionRules::CSV_MAX_BYTES + 1)])));
        self::assertSame(['/csv', 'format'], $this->firstError(static fn () => SuppressionRules::forImport(['csv' => "a@example.com\xff\n"])));
        self::assertSame(['/reason', 'enum'], $this->firstError(static fn () => SuppressionRules::forImport(['csv' => 'x', 'reason' => 'bounce'])));
    }

    public function testReasonsAreOrderedStrongestFirst(): void
    {
        self::assertTrue(Suppression::stronger('complained', 'hard_bounced'));
        self::assertTrue(Suppression::stronger('hard_bounced', 'manual'));
        self::assertFalse(Suppression::stronger('manual', 'unsubscribed'));
        self::assertFalse(Suppression::stronger('hard_bounced', 'hard_bounced'), 'The same reason is not stronger.');
        self::assertSame(Suppression::REASONS, array_keys(Suppression::REASON_LABELS), 'Every reason has a label, in order.');
    }

    /** @return array{0: string, 1: string} */
    private function firstError(callable $fn): array
    {
        try {
            $fn();
        } catch (Failure $f) {
            self::assertSame(422, $f->status);
            $error = $f->extra['errors'][0];
            return [$error['pointer'], $error['code']];
        }
        self::fail('Expected a refusal.');
    }
}
