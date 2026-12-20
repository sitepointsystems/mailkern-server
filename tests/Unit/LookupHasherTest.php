<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Shared\Crypto\LookupHasher;
use Mailkern\Shared\Email;
use PHPUnit\Framework\TestCase;

/**
 * The recipient domain hash (#872): keyed like the address hash, the same for every address at one domain, never equal
 * to an address hash, and of no use without the key.
 */
final class LookupHasherTest extends TestCase
{
    public function testEveryAddressAtOneDomainHasTheSameDomainHash(): void
    {
        $hasher = new LookupHasher(str_repeat('k', 32));
        $a = $hasher->domain(Email::domain((string) Email::canonical('Ann@Example.ORG')));
        $b = $hasher->domain(Email::domain((string) Email::canonical('bob@example.org')));
        self::assertSame($a, $b);
        self::assertNotSame($a, $hasher->domain('example.net'));
        self::assertMatchesRegularExpression('/^[0-9a-f]{64}$/', $a);
    }

    public function testTheDomainHashIsKeyedAndApartFromTheAddressHash(): void
    {
        $hasher = new LookupHasher(str_repeat('k', 32));
        self::assertSame(hash_hmac('sha256', 'domain:example.org', str_repeat('k', 32)), $hasher->domain('example.org'));
        self::assertNotSame($hasher->domain('example.org'), (new LookupHasher(str_repeat('x', 32)))->domain('example.org'));
        self::assertNotSame($hasher->domain('example.org'), $hasher->email('example.org'));
        self::assertNotSame(hash('sha256', 'example.org'), $hasher->domain('example.org'));
    }

    public function testAnInternationalDomainHashesInItsAsciiForm(): void
    {
        if (!function_exists('idn_to_ascii')) {
            self::markTestSkipped('intl is not loaded');
        }
        $hasher = new LookupHasher(str_repeat('k', 32));
        self::assertSame($hasher->domain('xn--bcher-kva.example'), $hasher->domain(Email::domain((string) Email::canonical('ann@Bücher.example'))));
    }
}
