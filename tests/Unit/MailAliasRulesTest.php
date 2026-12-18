<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Auth\InitialPassword;
use Mailkern\Kernel\Failure;
use Mailkern\MailServer\MailDirectory;
use Mailkern\MailServer\MailRules;
use PHPUnit\Framework\TestCase;

/** The input rules of mailbox aliases (M5.2), with a fuzz pass, and the shape app passwords and their selectors rely on. */
final class MailAliasRulesTest extends TestCase
{
    /**
     * @param array<string, mixed> $input
     * @return list<array{pointer: string, code: string}>
     */
    private static function errors(array $input): array
    {
        try {
            MailRules::forMailboxUpdate($input);
            return [];
        } catch (Failure $f) {
            return array_map(static fn (array $e): array => ['pointer' => $e['pointer'], 'code' => $e['code']], $f->extra['errors'] ?? []);
        }
    }

    public function testAliasesAreAListOfAddressesTakenOnceInLowerCase(): void
    {
        self::assertSame(['aliases' => ['hello@example.com', 'sales@example.org']], MailRules::forMailboxUpdate(['aliases' => [' Hello@Example.com ', 'sales@example.org', 'hello@example.com']]));
        self::assertSame(['aliases' => []], MailRules::forMailboxUpdate(['aliases' => []]), 'an empty list removes them all');
        self::assertSame(['a@example.com'], MailRules::forMailboxCreate(['address' => 'one@example.com', 'password' => 'mailkern-a-password', 'aliases' => ['A@example.com']])['aliases']);
    }

    public function testWhatIsRefused(): void
    {
        self::assertSame([['pointer' => '/aliases', 'code' => 'type']], self::errors(['aliases' => 'hello@example.com']));
        self::assertSame([['pointer' => '/aliases', 'code' => 'type']], self::errors(['aliases' => ['x' => 'hello@example.com']]));
        self::assertSame([['pointer' => '/aliases', 'code' => 'too_many']], self::errors(['aliases' => array_map(static fn (int $i): string => "a$i@example.com", range(1, MailRules::MAX_ALIASES + 1))]));
        self::assertSame([], self::errors(['aliases' => array_map(static fn (int $i): string => "a$i@example.com", range(1, MailRules::MAX_ALIASES))]));
        $bad = ['', 'hello', '@example.com', 'hello@', 'a b@example.com', 'hello@localhost', '"q"@example.com', 'a..b@example.com', str_repeat('a', 65) . '@example.com', 'hello@example.com,b@example.com', "hello@example.com\r\nBcc: x@example.com", 42, null, ['a@example.com']];
        foreach ($bad as $alias) {
            self::assertSame([['pointer' => '/aliases/1', 'code' => 'format']], self::errors(['aliases' => ['fine@example.com', $alias]]), var_export($alias, true));
        }
    }

    /** A newline at the end of the local part or the domain is refused: "$" alone would let it through (the fuzz found it). */
    public function testANewlineInsideAnAddressIsRefused(): void
    {
        foreach (["0\n@example.com", "hello@example.com\nexample", "hello\n@example.com"] as $address) {
            self::assertNull(MailRules::address($address), var_export($address, true));
        }
        self::assertFalse(MailDirectory::validLocalPart("hello\n"));
        self::assertFalse(MailDirectory::validDomain("example.com\n"));
        self::assertSame('hello@example.com', MailRules::address(" Hello@Example.com\n"), 'whitespace around the whole address is still trimmed');
    }

    /** Whatever comes in, an accepted alias is a lower-case address the mail server's own checks take. */
    public function testFuzzedInputIsEitherRefusedOrAValidAddress(): void
    {
        $pieces = ['a', 'Z', '0', '.', '-', '_', '+', '@', ' ', ',', ';', '"', "\0", "\n", 'é', 'example', 'com', '..', '@@', '[', ']', '%', '\\'];
        for ($n = 0; $n < 3000; $n++) {
            $value = '';
            for ($i = random_int(0, 14); $i > 0; $i--) {
                $value .= $pieces[random_int(0, count($pieces) - 1)];
            }
            $address = MailRules::address($value);
            if ($address === null) {
                $this->addToAssertionCount(1); // refused: the outcome checked
                continue;
            }
            [$local, $domain] = explode('@', $address, 2);
            self::assertSame(strtolower($address), $address, $value);
            self::assertTrue(MailDirectory::validLocalPart($local) && MailDirectory::validDomain($domain), $value);
            self::assertDoesNotMatchRegularExpression('/[\s,;"\x00-\x1f]/', $address, $value);
        }
    }

    /** The selector is the first group: four characters of the alphabet, so the login can tell an app password by its shape. */
    public function testAnAppPasswordHasTheShapeTheLoginLooksFor(): void
    {
        for ($n = 0; $n < 200; $n++) {
            $password = InitialPassword::generate();
            self::assertSame(24, strlen($password));
            self::assertMatchesRegularExpression(InitialPassword::PATTERN, $password);
            self::assertSame(4, strspn(substr($password, 0, 4), InitialPassword::ALPHABET));
        }
    }
}
