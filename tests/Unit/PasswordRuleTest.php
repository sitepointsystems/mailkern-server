<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\MailRules;
use Mailkern\Kernel\Failure;
use Mailkern\Users\PasswordRule;
use Mailkern\Users\UserRules;
use PHPUnit\Framework\TestCase;

/** The one password rule (work item #707, QA report 3), for people and mailboxes alike. */
final class PasswordRuleTest extends TestCase
{
    private const array CONTEXT = ['address' => 'box3@qa-test.example.net', 'name' => 'Pat Person', 'tenant' => 'Acme Mail'];

    /** @return iterable<string, array{string, string}> */
    public static function refused(): iterable
    {
        yield 'one letter repeated' => ['aaaaaaaaaaaa', 'one character or a short pattern repeated'];
        yield 'a short pattern repeated' => ['abcabcabcabc', 'one character or a short pattern repeated'];
        yield 'two characters repeated' => ['12121212121212', 'one character or a short pattern repeated'];
        yield 'the alphabet' => ['abcdefghijklmn', 'plain sequence'];
        yield 'digits wrapping round' => ['123456789012', 'plain sequence'];
        yield 'digits backwards' => ['987654321098', 'plain sequence'];
        yield 'a keyboard row' => ['qwertyuiopas', 'plain sequence'];
        yield 'the address' => ['box3@qa-test.example.net', 'e-mail address'];
        yield 'the address in capitals' => ['BOX3@QA-TEST.EXAMPLE.NET', 'e-mail address'];
        yield 'the local part twice' => ['box3box3box3', 'e-mail address'];
        yield 'the name' => ['Pat Person!!', 'the name'];
        yield 'the name typed twice' => ['patpersonpatperson', 'the name'];
        yield 'the tenant' => ['Acme Mail Acme Mail', 'tenant'];
    }

    #[\PHPUnit\Framework\Attributes\DataProvider('refused')]
    public function testRefuses(string $password, string $because): void
    {
        $problem = PasswordRule::problem($password, self::CONTEXT);
        self::assertNotNull($problem, $password);
        self::assertStringContainsString($because, $problem);
        self::assertStringEndsWith('.', $problem);
    }

    public function testAcceptsAPasswordThatIsNotEasyToGuess(): void
    {
        foreach (['correct horse battery', 'mailkern-a-password', 'Pat Person 2026 blue kettle', 'box3-and-a-long-tail'] as $password) {
            self::assertNull(PasswordRule::problem($password, self::CONTEXT), $password);
        }
    }

    public function testTheSameRuleGuardsPeopleAndMailboxes(): void
    {
        self::assertSame(PasswordRule::MIN, UserRules::PASSWORD_MIN);
        try {
            UserRules::forCreate(['email' => 'pat@example.com', 'name' => 'Pat', 'password' => 'abcdefghijklm']);
            self::fail('A sequence was accepted for a person.');
        } catch (Failure $f) {
            self::assertStringContainsString('plain sequence', json_encode($f->extra, JSON_THROW_ON_ERROR));
        }
        foreach (['qa-box3@qa-test.example.net', 'zzzzzzzzzzzz'] as $weak) {
            try {
                MailRules::forMailboxCreate(['address' => 'qa-box3@qa-test.example.net', 'password' => $weak], 'QA');
                self::fail("$weak was accepted for a mailbox.");
            } catch (Failure $f) {
                self::assertSame(422, $f->status);
                self::assertStringContainsString('"weak"', json_encode($f->extra, JSON_THROW_ON_ERROR));
            }
        }
        try {
            MailRules::forMailboxUpdate(['password' => 'Acme Mail Acme Mail'], 'box@example.com', 'Acme Mail');
            self::fail('The tenant name was accepted for a mailbox.');
        } catch (Failure $f) {
            self::assertStringContainsString('tenant', json_encode($f->extra, JSON_THROW_ON_ERROR));
        }
    }
}
