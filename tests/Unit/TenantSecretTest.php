<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Ai\TenantAiService;
use Mailkern\MailServer\DomainIcons\DomainIconService;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Shared\Crypto\TenantSecret;
use PHPUnit\Framework\TestCase;

/**
 * The shared sealed-key helper (#1465, choice 2 of plan #1433's S1 addendum): the context is "<area>:<tenant>:<purpose>",
 * byte for byte what the domain icons sealed their logo.dev keys with before, so every key sealed so far still opens.
 * One character of the context changed and the value does not open.
 */
final class TenantSecretTest extends TestCase
{
    private Encryptor $encryptor;
    private TenantSecret $secrets;

    protected function setUp(): void
    {
        $this->encryptor = new Encryptor(random_bytes(32));
        $this->secrets = new TenantSecret($this->encryptor);
    }

    public function testALogoDevKeySealedTheOldWayOpensThroughTheHelperAndTheOtherWayRound(): void
    {
        $key = 'sk_' . bin2hex(random_bytes(12));
        // as DomainIconService sealed it before #1465: Encryptor with the literal context
        $old = $this->encryptor->encrypt($key, 'domain_icons:tnt_0123456789abcdefghijklmnop:logo_dev_key');
        self::assertSame($key, $this->secrets->open('domain_icons', 'tnt_0123456789abcdefghijklmnop', 'logo_dev_key', $old));
        self::assertSame($key, $this->secrets->open(DomainIconService::AREA, 'tnt_0123456789abcdefghijklmnop', DomainIconService::PURPOSE, $old));
        $new = $this->secrets->seal(DomainIconService::AREA, 'tnt_0123456789abcdefghijklmnop', DomainIconService::PURPOSE, $key);
        self::assertSame($key, $this->encryptor->decrypt($new, 'domain_icons:tnt_0123456789abcdefghijklmnop:logo_dev_key'));
        self::assertSame('domain_icons:tnt_0123456789abcdefghijklmnop:logo_dev_key', DomainIconService::context('tnt_0123456789abcdefghijklmnop'));
    }

    public function testOneCharacterOfTheContextChangedAndTheValueDoesNotOpen(): void
    {
        $sealed = $this->secrets->seal(TenantAiService::AREA, 'tnt_A', TenantAiService::PURPOSE, 'sk-or-v1-' . bin2hex(random_bytes(16)));
        self::assertSame('tenant_ai:tnt_A:openrouter_key', TenantSecret::context(TenantAiService::AREA, 'tnt_A', TenantAiService::PURPOSE));
        foreach ([['tenant_ai', 'tnt_B', 'openrouter_key'], ['tenant_aj', 'tnt_A', 'openrouter_key'], ['tenant_ai', 'tnt_A', 'openrouter_kez'], ['domain_icons', 'tnt_A', 'logo_dev_key']] as [$area, $tenant, $purpose]) {
            try {
                $this->secrets->open($area, $tenant, $purpose, $sealed);
                self::fail("It opened as $area:$tenant:$purpose.");
            } catch (CryptoException) {
                self::addToAssertionCount(1);
            }
        }
        foreach (['tenant_ai:tnt_A:openrouter_ke', 'tenant_ai:tnt_a:openrouter_key', 'tenant_ai;tnt_A:openrouter_key', ''] as $literal) {
            try {
                $this->encryptor->decrypt($sealed, $literal);
                self::fail("It opened with \"$literal\".");
            } catch (CryptoException) {
                self::addToAssertionCount(1);
            }
        }
    }

    public function testAContextNeedsAnAreaATenantAndAPurposeWithoutAColon(): void
    {
        foreach ([['', 'tnt_A', 'p'], ['a', '', 'p'], ['a', 'tnt_A', ''], ['a:b', 'tnt_A', 'p'], ['a', 'tnt:A', 'p'], ['a', 'tnt_A', 'p:q'], ['Area', 'tnt_A', 'p']] as [$area, $tenant, $purpose]) {
            try {
                TenantSecret::context($area, $tenant, $purpose);
                self::fail("$area $tenant $purpose was taken.");
            } catch (\InvalidArgumentException) {
                self::addToAssertionCount(1);
            }
        }
    }

    /**
     * TenantSecret::open has two callers in src: the domain icons' keyForMailServer, and AssistService (#1466), the one
     * place an OpenRouter key is opened, once, in run().
     */
    public function testOpenHasNoCallerButTheDomainIconsAndAssistService(): void
    {
        $root = dirname(__DIR__, 2);
        $callers = [];
        $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator("$root/src", \FilesystemIterator::SKIP_DOTS));
        foreach ($files as $file) {
            $code = (string) file_get_contents($file->getPathname());
            if (preg_match('/(secrets|tenantSecret\(\))->open\(/', $code) === 1 || (str_contains($code, 'TenantSecret') && str_contains($code, '->open('))) {
                $callers[] = str_replace('\\', '/', substr($file->getPathname(), strlen($root) + 1));
            }
        }
        sort($callers);
        self::assertSame(['src/Ai/AssistService.php', 'src/MailServer/DomainIcons/DomainIconService.php'], $callers);
        foreach (glob("$root/src/Ai/*.php") ?: [] as $file) {
            $code = (string) file_get_contents($file);
            self::assertStringNotContainsString('->decrypt(', $code, basename($file));
            self::assertSame(basename($file) === 'AssistService.php' ? 1 : 0, substr_count($code, '->open('), basename($file));
        }
    }
}
