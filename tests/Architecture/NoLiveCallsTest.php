<?php

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use Mailkern\Delivery\Providers\Ses\NoLiveCallsSesApiFactory;
use Mailkern\Delivery\Providers\Ses\SesCallFailed;
use Mailkern\Domains\Dns\DnsLookupFailed;
use Mailkern\Domains\Dns\NoLiveDnsResolver;
use Mailkern\Kernel\Config;
use Mailkern\Kernel\FrozenClock;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\DomainConnect\NoLiveDomainConnectHttp;
use Mailkern\MailServer\Import\Microsoft365App;
use Mailkern\MailServer\Import\NoLiveMicrosoftDeviceCode;
use Mailkern\Webhooks\LocalOnlyWebhookHttp;
use Mailkern\Webhooks\SsrfException;
use PHPUnit\Framework\TestCase;

/**
 * No test reaches a live account or service. Slice 4: AWS. The test environment's SES client refuses every
 * call, and only the AWS adapter may touch the AWS SDK, so nothing else can build a client of its own.
 * Slice 5: DNS, the same way: the test environment's resolver refuses every lookup, and only the DNS
 * adapter calls PHP's resolver functions. Slice 9: webhooks. The test environment's webhook HTTP client posts
 * only to this machine (where a test runs its own receiver) and refuses every other host before connecting,
 * and only the curl adapter calls curl. M1.11 part 3: so does the mail server's quarantine adapter, and the test
 * environment has none. #1036: Google's token endpoint too, which the test environment's client refuses outright.
 */
final class NoLiveCallsTest extends TestCase
{
    public function testTheTestEnvironmentRefusesNonLocalHosts(): void
    {
        $services = new Services(Config::fromEnvironment(), new FrozenClock(new \DateTimeImmutable('2026-12-03 12:00:00')));
        self::assertInstanceOf(LocalOnlyWebhookHttp::class, $services->webhookHttp());
        $refused = [
            ['https://example.com/hook', 'example.com', 443, '198.51.100.7'],
            ['https://203.0.113.10/hook', '203.0.113.10', 443, '203.0.113.10'],
            ['https://[2001:db8::1]/hook', '[2001:db8::1]', 443, '2001:db8::1'],
            ['http://10.0.0.1/hook', '10.0.0.1', 80, '10.0.0.1'],
            // A public name pinned to this machine is refused too: only this machine's own address goes through.
            ['https://example.com/hook', 'example.com', 443, '127.0.0.1'],
        ];
        foreach ($refused as [$url, $host, $port, $ip]) {
            $started = microtime(true);
            try {
                $services->webhookHttp()->post($url, $host, $port, $ip, [], '{}', 1.0, 1.0);
                self::fail("The test environment posted to $url ($ip).");
            } catch (SsrfException $e) {
                self::assertSame(LocalOnlyWebhookHttp::MESSAGE, $e->getMessage(), $url);
                self::assertLessThan(0.5, microtime(true) - $started, 'Refused before any connection is tried.');
            }
        }
        // Through the guard as the service uses it: a name never resolves, so it never gets as far as a post.
        try {
            $services->ssrfGuard()->post('https://hooks.example.com/mailkern', [], '{}');
            self::fail('The test environment resolved a name.');
        } catch (SsrfException $e) {
            self::assertStringContainsString('does not resolve', $e->getMessage());
        }
        self::assertTrue(LocalOnlyWebhookHttp::isLocal('127.0.0.1'));
        self::assertTrue(LocalOnlyWebhookHttp::isLocal('::1'));
        self::assertFalse(LocalOnlyWebhookHttp::isLocal('128.0.0.1'));
    }

    public function testOnlyTheWebhookAdapterCallsCurl(): void
    {
        $root = dirname(__DIR__, 2);
        $offenders = [];
        $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator($root . '/src', \FilesystemIterator::SKIP_DOTS));
        foreach ($files as $file) {
            $relative = str_replace('\\', '/', substr($file->getPathname(), strlen($root) + 1));
            if ($file->isFile() && preg_match('/\bcurl_(init|exec|multi_init|multi_exec|setopt_array)\s*\(/', (string) file_get_contents($file->getPathname()), $m) === 1) {
                $offenders[] = "$relative: $m[0]";
            }
        }
        // M1.11 part 3: the quarantine's release and delete call mk-mail's internal port; tests never reach it
        // (the test environment sets no MAILSERVER_URL, so there is no client, and tests use a fake).
        // Work item #602: Domain Connect discovery's GET, refused in the test environment (next test).
        // M7.7: a mailbox's calendars and contacts from mk-mail's internal port, the same way as the quarantine.
        // Work item #728: signing a set-up profile on mk-mail's internal port, the same way; tests use a fake signer.
        // Work item #1095: the test of a Microsoft 365 app, refused in the test environment (testTheTestEnvironmentNeverAsksMicrosoft).
        sort($offenders);
        // V5 of virus scanning: mk-mail's /healthz for the scanner's state, the same way as the quarantine.
        // Work item #1425: the check of a logo.dev key, refused in the test environment (testTheTestEnvironmentNeverAsksLogoDev).
        // #1427 S4: mk-mail's extension list from its internal port, the same way as the quarantine (no source here).
        // Work item #1465: OpenRouter's key check and model list, refused in the test environment (testTheTestEnvironmentNeverAsksOpenRouter).
        self::assertSame(['src/Ai/CurlOpenRouter.php: curl_init(', 'src/MailServer/ClientSetup/CurlProfileSigner.php: curl_init(', 'src/MailServer/CurlHeldMail.php: curl_init(', 'src/MailServer/CurlMailServerHealth.php: curl_init(', 'src/MailServer/CurlMailboxData.php: curl_init(', 'src/MailServer/Discovery/CurlMailDiscovery.php: curl_init(', 'src/MailServer/DomainConnect/CurlDomainConnectHttp.php: curl_init(', 'src/MailServer/DomainIcons/CurlLogoDevAccount.php: curl_init(', 'src/MailServer/Extensions/CurlExtensionSource.php: curl_init(', 'src/MailServer/Import/CurlMicrosoftDeviceCode.php: curl_init(', 'src/MailServer/Linked/CurlGoogleOAuthHttp.php: curl_init(', 'src/Webhooks/CurlWebhookHttp.php: curl_init('], $offenders);
        $services = new Services(Config::fromEnvironment(), new FrozenClock(new \DateTimeImmutable('2026-12-03 12:00:00')));
        self::assertNull($services->heldMail());
        self::assertNull($services->mailServerHealth());
        self::assertNull($services->mailboxData());
        self::assertSame([], $services->mailServerExtensions()->all(), 'no mk-mail to ask: no extension');
    }

    public function testTheTestEnvironmentNeverAsksGoogle(): void
    {
        $services = new Services(Config::fromEnvironment(), new FrozenClock(new \DateTimeImmutable('2026-12-03 12:00:00')));
        self::assertInstanceOf(\Mailkern\MailServer\Linked\NoLiveGoogleOAuthHttp::class, $services->googleOAuthHttp());
        $this->expectExceptionMessage(\Mailkern\MailServer\Linked\NoLiveGoogleOAuthHttp::MESSAGE);
        $services->googleOAuthHttp()->post(\Mailkern\MailServer\Linked\GoogleOAuth::TOKEN_URL, ['grant_type' => 'refresh_token']);
    }

    public function testTheTestEnvironmentNeverAsksMicrosoft(): void
    {
        $services = new Services(Config::fromEnvironment(), new FrozenClock(new \DateTimeImmutable('2026-12-03 12:00:00')));
        self::assertInstanceOf(NoLiveMicrosoftDeviceCode::class, $services->microsoftDeviceCode());
        $this->expectExceptionMessage(NoLiveMicrosoftDeviceCode::MESSAGE);
        $services->microsoftDeviceCode()->ask(new Microsoft365App('11111111-2222-3333-4444-555555555555', null));
    }

    public function testTheTestEnvironmentNeverAsksLogoDev(): void
    {
        $services = new Services(Config::fromEnvironment(), new FrozenClock(new \DateTimeImmutable('2026-12-03 12:00:00')));
        self::assertInstanceOf(\Mailkern\MailServer\DomainIcons\NoLiveLogoDevAccount::class, $services->logoDevAccount());
        $this->expectExceptionMessage(\Mailkern\MailServer\DomainIcons\NoLiveLogoDevAccount::MESSAGE);
        $services->logoDevAccount()->get('sk_not_a_real_key_0000');
    }

    public function testTheTestEnvironmentNeverAsksOpenRouter(): void
    {
        $services = new Services(Config::fromEnvironment(), new FrozenClock(new \DateTimeImmutable('2026-12-03 12:00:00')));
        self::assertInstanceOf(\Mailkern\Ai\NoLiveOpenRouter::class, $services->openRouter());
        foreach ([fn (): array => $services->openRouter()->key('sk-or-v1-not-a-real-key-0000'), fn (): array => $services->openRouter()->models(), fn (): array => $services->openRouter()->chat('sk-or-v1-not-a-real-key-0000', 'global', ['model' => 'x/y'])] as $call) {
            try {
                $call();
                self::fail('OpenRouter was asked in the test environment.');
            } catch (\RuntimeException $e) {
                self::assertSame(\Mailkern\Ai\NoLiveOpenRouter::MESSAGE, $e->getMessage());
            }
        }
    }

    public function testTheTestEnvironmentNeverAsksADnsProvider(): void
    {
        $services = new Services(Config::fromEnvironment(), new FrozenClock(new \DateTimeImmutable('2026-12-03 12:00:00')));
        self::assertInstanceOf(NoLiveDomainConnectHttp::class, $services->domainConnectHttp());
        $started = microtime(true);
        try {
            $services->domainConnectHttp()->get('https://api.cloudflare.com/client/v4/dns/domainconnect/v2/example.com/settings', 'api.cloudflare.com', 443, '198.51.100.7', 1.0);
            self::fail('The test environment asked a DNS provider.');
        } catch (SsrfException $e) {
            self::assertSame(NoLiveDomainConnectHttp::MESSAGE, $e->getMessage());
            self::assertLessThan(0.5, microtime(true) - $started);
        }
    }

    /** The only files that may name the AWS SDK. */
    private const array SDK_FILES = [
        'src/Delivery/Providers/Ses/AwsSesApi.php',
        'src/Delivery/Providers/Ses/AwsSesApiFactory.php',
    ];

    public function testTheTestEnvironmentNeverCallsAws(): void
    {
        $services = new Services(Config::fromEnvironment(), new FrozenClock(new \DateTimeImmutable('2026-12-03 12:00:00')));
        self::assertSame('test', Config::fromEnvironment()->string('APP_ENV', ''));
        self::assertInstanceOf(NoLiveCallsSesApiFactory::class, $services->sesApis());
        try {
            $services->sesApis()->open('AKIAIOSFODNN7EXAMPLE', 'not-a-real-secret-key-0001', 'eu-west-1')->call('sts', 'GetCallerIdentity');
            self::fail('The test environment must refuse every AWS call.');
        } catch (SesCallFailed $e) {
            self::assertTrue($e->connectionError, 'Refused as unreachable, so the code under test takes its no-AWS path.');
            self::assertSame(NoLiveCallsSesApiFactory::MESSAGE, $e->getMessage());
        }
    }

    public function testTheTestEnvironmentNeverResolvesDns(): void
    {
        $services = new Services(Config::fromEnvironment(), new FrozenClock(new \DateTimeImmutable('2026-12-03 12:00:00')));
        self::assertInstanceOf(NoLiveDnsResolver::class, $services->dnsResolver());
        try {
            $services->dnsResolver()->lookup('example.com', 'TXT');
            self::fail('The test environment must refuse every DNS lookup.');
        } catch (DnsLookupFailed $e) {
            self::assertSame(NoLiveDnsResolver::MESSAGE, $e->getMessage(), 'Refused as unanswered, so the code under test keeps what it knew.');
        }
    }

    public function testOnlyTheDnsAdapterResolvesNames(): void
    {
        $root = dirname(__DIR__, 2);
        $offenders = [];
        $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator($root . '/src', \FilesystemIterator::SKIP_DOTS));
        foreach ($files as $file) {
            $relative = str_replace('\\', '/', substr($file->getPathname(), strlen($root) + 1));
            if (!$file->isFile()) {
                continue;
            }
            if (preg_match('/\b(dns_get_record|dns_check_record|checkdnsrr|getmxrr|gethostbyname|gethostbynamel)\s*\(|\bnew DnsGetRecordResolver\b/', (string) file_get_contents($file->getPathname()), $m) === 1) {
                $offenders[] = "$relative: $m[0]";
            }
        }
        sort($offenders);
        // The adapter resolves; Services picks it. Nothing else looks up a name.
        self::assertSame(['src/Domains/Dns/DnsGetRecordResolver.php: dns_get_record(', 'src/Kernel/Services.php: new DnsGetRecordResolver'], $offenders);
    }

    public function testOnlyTheAwsAdapterTouchesTheSdk(): void
    {
        $root = dirname(__DIR__, 2);
        $offenders = [];
        $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator($root . '/src', \FilesystemIterator::SKIP_DOTS));
        foreach ($files as $file) {
            $relative = str_replace('\\', '/', substr($file->getPathname(), strlen($root) + 1));
            if (!$file->isFile() || in_array($relative, self::SDK_FILES, true)) {
                continue;
            }
            if (preg_match('/\\\\?\bAws\\\\[A-Z]|\bnew AwsSesApi(Factory)?\b/', (string) file_get_contents($file->getPathname()), $m) === 1) {
                $offenders[] = "$relative: $m[0]";
            }
        }
        // Services picks the factory: the one place outside the adapter allowed to name it.
        self::assertSame(['src/Kernel/Services.php: new AwsSesApiFactory'], $offenders);
    }
}
