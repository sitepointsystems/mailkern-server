<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\FakeWebhookHttp;
use Mailkern\Webhooks\SsrfException;
use Mailkern\Webhooks\SsrfGuard;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/**
 * The SSRF guard as production runs it (https only, no loopback): which URLs it refuses and why, that names
 * resolve through the DnsResolver (A and AAAA), that every resolved address must be public, and that the post
 * is pinned to the checked address and refuses redirects. No request leaves the process: FakeWebhookHttp.
 */
final class SsrfGuardTest extends TestCase
{
    private FakeDnsResolver $dns;
    private FakeWebhookHttp $http;
    private SsrfGuard $guard;

    protected function setUp(): void
    {
        $this->dns = (new FakeDnsResolver())
            ->publish('hooks.example.com', 'A', ['203.0.113.10'])
            ->publish('hooks.example.com', 'AAAA', ['2001:db8::10'])
            ->publish('rebind.example.com', 'A', ['203.0.113.11', '10.1.2.3'])
            ->publish('metadata.example.com', 'A', ['169.254.169.254'])
            ->publish('six.example.com', 'AAAA', ['fe80::1'])
            ->fail('broken.example.com', 'A')
            ->fail('broken.example.com', 'AAAA');
        $this->http = new FakeWebhookHttp();
        $this->guard = new SsrfGuard($this->dns, $this->http);
    }

    public function testAPublicHttpsUrlPassesWithEveryAddress(): void
    {
        self::assertSame(
            ['url' => 'https://hooks.example.com/mailkern', 'host' => 'hooks.example.com', 'port' => 443, 'ips' => ['203.0.113.10', '2001:db8::10']],
            $this->guard->validateUrl(' https://hooks.example.com/mailkern '),
        );
        self::assertSame(8443, $this->guard->validateUrl('https://hooks.example.com:8443/x')['port']);
        self::assertSame(['203.0.113.7'], $this->guard->validateUrl('https://203.0.113.7/x')['ips'], 'An address is taken as it is, without a lookup.');
        self::assertSame(['A hooks.example.com', 'AAAA hooks.example.com', 'A hooks.example.com', 'AAAA hooks.example.com'], $this->dns->lookups);
    }

    /** @return iterable<string, array{string, string}> */
    public static function refused(): iterable
    {
        yield 'http' => ['http://hooks.example.com/x', 'must use https'];
        yield 'no scheme' => ['hooks.example.com/x', 'full URL'];
        yield 'credentials' => ['https://user:pw@hooks.example.com/x', 'credentials'];
        yield 'fragment' => ['https://hooks.example.com/x#frag', 'fragment'];
        yield 'too long' => ['https://hooks.example.com/' . str_repeat('a', 2000), 'too long'];
        yield 'loopback' => ['https://127.0.0.1/x', 'private or reserved address (127.0.0.1)'];
        yield 'loopback v6' => ['https://[::1]/x', 'private or reserved'];
        yield 'private 10/8' => ['https://10.0.0.1/x', 'private or reserved'];
        yield 'private 172.16/12' => ['https://172.20.1.1/x', 'private or reserved'];
        yield 'private 192.168/16' => ['https://192.168.1.1/x', 'private or reserved'];
        yield 'link local and metadata' => ['https://169.254.169.254/x', 'private or reserved'];
        yield 'carrier-grade NAT' => ['https://100.64.0.1/x', 'private or reserved'];
        yield 'multicast' => ['https://224.0.0.1/x', 'private or reserved'];
        yield 'this network' => ['https://0.0.0.0/x', 'private or reserved'];
        yield 'unique local v6' => ['https://[fd12::1]/x', 'private or reserved'];
        yield 'mapped private v4' => ['https://[::ffff:10.0.0.1]/x', 'private or reserved'];
        yield 'a name with one private address' => ['https://rebind.example.com/x', 'private or reserved address (10.1.2.3)'];
        yield 'a name that points at the metadata service' => ['https://metadata.example.com/x', 'private or reserved'];
        yield 'a name with a link-local v6 address' => ['https://six.example.com/x', 'private or reserved'];
        yield 'a name without addresses' => ['https://nothing.example.com/x', 'does not resolve'];
        yield 'a name whose lookup failed' => ['https://broken.example.com/x', 'does not resolve'];
        yield 'an invalid name' => ['https://bad_host!.example/x', 'not valid'];
        yield 'localhost by name' => ['https://localhost/x', 'not valid'];
    }

    #[DataProvider('refused')]
    public function testRefuses(string $url, string $why): void
    {
        try {
            $this->guard->validateUrl($url);
            self::fail("Accepted $url");
        } catch (SsrfException $e) {
            self::assertStringContainsString($why, $e->getMessage());
        }
    }

    public function testThePostIsPinnedToTheCheckedAddressAndRefusesRedirects(): void
    {
        $result = $this->guard->post('https://hooks.example.com/ok', ['X-Test' => '1'], '{}');
        self::assertSame(200, $result['status']);
        self::assertSame('203.0.113.10', $this->http->requests[0]['ip'], 'The client connects to the address that was checked.');
        try {
            $this->guard->post('https://hooks.example.com/redirect', [], '{}');
            self::fail('A redirect was accepted.');
        } catch (SsrfException $e) {
            self::assertSame(302, $e->status);
            self::assertStringContainsString('do not follow redirects', $e->getMessage());
        }
        try {
            $this->guard->post('https://10.0.0.1/ok', [], '{}');
            self::fail('A private address was posted to.');
        } catch (SsrfException) {
            self::assertCount(2, $this->http->requests, 'Refused before any request.');
        }
    }

    public function testTheTestEnvironmentsGuardLetsThisMachineInOverHttp(): void
    {
        $local = new SsrfGuard($this->dns, $this->http, allowLoopback: true, allowHttp: true);
        self::assertSame(['127.0.0.1'], $local->validateUrl('http://127.0.0.1:8080/x')['ips']);
        self::assertSame(['::1'], $local->validateUrl('http://[::1]:8080/x')['ips']);
        $this->expectException(SsrfException::class);
        $local->validateUrl('http://10.0.0.1/x');
    }
}
