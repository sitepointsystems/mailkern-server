<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Domains\DomainRules;
use Mailkern\Kernel\Failure;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/** Every validation rule of sending domain input. */
final class DomainRulesTest extends TestCase
{
    private const string CONN = 'conn_01KBZ6PQRSTVWXYZ0123456789';

    public function testCreateNormalizesTheDomainAndDefaultsTheMailFrom(): void
    {
        self::assertSame(
            ['domain' => 'news.example.com', 'ses_connection_id' => self::CONN, 'mail_from_domain' => 'mail.news.example.com'],
            DomainRules::forCreate(['domain' => ' News.Example.COM. ', 'ses_connection_id' => self::CONN]),
        );
        self::assertSame('bounce.example.com', DomainRules::forCreate(['domain' => 'example.com', 'ses_connection_id' => self::CONN, 'mail_from_domain' => 'Bounce.Example.com'])['mail_from_domain']);
        self::assertNull(DomainRules::forCreate(['domain' => 'example.com', 'ses_connection_id' => self::CONN, 'mail_from_domain' => null])['mail_from_domain'], "null: SES's own MAIL FROM.");
        self::assertSame('xn--bcher-kva.example', DomainRules::forCreate(['domain' => 'xn--bcher-kva.example', 'ses_connection_id' => self::CONN])['domain']);
    }

    /** @return iterable<string, array{array<string, mixed>, string, string}> */
    public static function refusedCreates(): iterable
    {
        $c = self::CONN;
        yield 'no domain' => [['ses_connection_id' => $c], '/domain', 'required'];
        yield 'no connection' => [['domain' => 'example.com'], '/ses_connection_id', 'required'];
        yield 'connection not an id' => [['domain' => 'example.com', 'ses_connection_id' => 'Production'], '/ses_connection_id', 'format'];
        yield 'an e-mail address' => [['domain' => 'news@example.com', 'ses_connection_id' => $c], '/domain', 'format'];
        yield 'a url' => [['domain' => 'https://example.com/', 'ses_connection_id' => $c], '/domain', 'format'];
        yield 'one label' => [['domain' => 'localhost', 'ses_connection_id' => $c], '/domain', 'format'];
        yield 'numeric tld' => [['domain' => '10.0.0.1', 'ses_connection_id' => $c], '/domain', 'format'];
        yield 'underscore' => [['domain' => 'my_domain.com', 'ses_connection_id' => $c], '/domain', 'format'];
        yield 'leading hyphen' => [['domain' => '-bad.example.com', 'ses_connection_id' => $c], '/domain', 'format'];
        yield 'label too long' => [['domain' => str_repeat('a', 64) . '.com', 'ses_connection_id' => $c], '/domain', 'format'];
        yield 'name too long' => [['domain' => str_repeat(str_repeat('a', 60) . '.', 5) . 'com', 'ses_connection_id' => $c], '/domain', 'format'];
        yield 'not ascii' => [['domain' => 'bücher.example', 'ses_connection_id' => $c], '/domain', 'format'];
        yield 'not text' => [['domain' => 42, 'ses_connection_id' => $c], '/domain', 'type'];
        yield 'mail from outside the domain' => [['domain' => 'example.com', 'ses_connection_id' => $c, 'mail_from_domain' => 'mail.example.net'], '/mail_from_domain', 'not_subdomain'];
        yield 'mail from is the domain itself' => [['domain' => 'example.com', 'ses_connection_id' => $c, 'mail_from_domain' => 'example.com'], '/mail_from_domain', 'not_subdomain'];
        yield 'mail from malformed' => [['domain' => 'example.com', 'ses_connection_id' => $c, 'mail_from_domain' => 'mail..example.com'], '/mail_from_domain', 'format'];
        yield 'unknown field' => [['domain' => 'example.com', 'ses_connection_id' => $c, 'state' => 'verified'], '/state', 'unknown_field'];
    }

    /** @param array<string, mixed> $input */
    #[DataProvider('refusedCreates')]
    public function testCreateRefuses(array $input, string $pointer, string $code): void
    {
        $errors = $this->errors(static fn () => DomainRules::forCreate($input));
        self::assertContains([$pointer, $code], $errors, json_encode($errors) ?: '');
    }

    public function testUpdateTakesTheConnectionAndMailFromButNeverTheDomain(): void
    {
        self::assertSame([], DomainRules::forUpdate([], 'example.com'));
        self::assertSame(['ses_connection_id' => self::CONN], DomainRules::forUpdate(['ses_connection_id' => self::CONN], 'example.com'));
        self::assertSame(['mail_from_domain' => 'bounce.example.com'], DomainRules::forUpdate(['mail_from_domain' => 'bounce.example.com'], 'example.com'));
        self::assertSame(['mail_from_domain' => null], DomainRules::forUpdate(['mail_from_domain' => ''], 'example.com'), 'An emptied field on the edit form means SES\'s own MAIL FROM.');
        self::assertContains(['/domain', 'read_only'], $this->errors(static fn () => DomainRules::forUpdate(['domain' => 'example.org'], 'example.com')));
        self::assertContains(['/mail_from_domain', 'not_subdomain'], $this->errors(static fn () => DomainRules::forUpdate(['mail_from_domain' => 'mail.example.org'], 'example.com')));
    }

    /** @return list<array{string, string}> */
    private function errors(\Closure $fn): array
    {
        try {
            $fn();
        } catch (Failure $f) {
            self::assertSame(422, $f->status);
            return array_map(static fn (array $e): array => [$e['pointer'], $e['code']], $f->extra['errors']);
        }
        self::fail('Expected a validation failure.');
    }
}
