<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\ClientSetup\ClientPorts;
use PHPUnit\Framework\TestCase;

/**
 * What the SMTP page tells a mail program (work item #707, QA report 4) comes from the deployment's settings only:
 * a way in is listed with its port when its listener runs and its port is published, says "not published" when it
 * runs on loopback only, and "not offered" when its listener is off.
 */
final class ClientPortsTest extends TestCase
{
    /** @param array<string, string> $settings */
    private static function ports(?string $host, array $settings): ClientPorts
    {
        return ClientPorts::fromSettings($host, static fn (string $name): string => $settings[$name] ?? '');
    }

    /** @return array<string, array{state: string, port: ?int}> */
    private static function states(ClientPorts $ports): array
    {
        $out = [];
        foreach ($ports->ports as $p) {
            $out[$p['key']] = ['state' => $p['state'], 'port' => $p['port']];
        }
        foreach ($ports->dav as $d) {
            $out[$d['key']] = ['state' => $d['state'], 'port' => null];
        }
        return $out;
    }

    public function testAnInstallationOnAlternativePorts(): void
    {
        $ports = self::ports('mail.example.com', [
            'MK_MAIL_SUBMISSION_ADDR' => ':587', 'MK_MAIL_PUBLISH_SUBMISSION' => '1587',
            'MK_MAIL_SUBMISSIONS_ADDR' => ':465', 'MK_MAIL_PUBLISH_SUBMISSIONS' => '0.0.0.0:1465',
            'MK_MAIL_IMAPS_ADDR' => ':993', 'MK_MAIL_PUBLISH_IMAPS' => '127.0.0.1:1993',
            'MK_MAIL_CALDAV_ADDR' => ':8444', 'MK_MAIL_CARDDAV_ADDR' => 'off',
        ]);
        self::assertSame('mail.example.com', $ports->host);
        self::assertSame([
            'submissions' => ['state' => 'on', 'port' => 1465],
            'submission' => ['state' => 'on', 'port' => 1587],
            'imaps' => ['state' => 'unpublished', 'port' => null],
            'pop3s' => ['state' => 'off', 'port' => null],
            'caldav' => ['state' => 'on', 'port' => null],
            'carddav' => ['state' => 'off', 'port' => null],
        ], self::states($ports));
        self::assertSame('https://mail.example.com/.well-known/caldav', $ports->dav[0]['url']);
        self::assertSame(['SSL/TLS', 'STARTTLS'], [$ports->ports[0]['security'], $ports->ports[1]['security']]);
    }

    public function testAClientPortSettingWinsOverThePublishedOne(): void
    {
        $ports = self::ports('mail.example.com', ['MK_MAIL_IMAPS_ADDR' => ':993', 'MAILSERVER_CLIENT_IMAPS_PORT' => '993', 'MK_MAIL_PUBLISH_IMAPS' => '1993']);
        self::assertSame(['state' => 'on', 'port' => 993], self::states($ports)['imaps']);
    }

    public function testNothingIsOfferedWithoutSettings(): void
    {
        $ports = self::ports(null, []);
        self::assertNull($ports->host);
        foreach (self::states($ports) as $key => $state) {
            self::assertSame('off', $state['state'], $key);
        }
    }
}
