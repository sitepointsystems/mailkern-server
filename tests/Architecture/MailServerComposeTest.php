<?php

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;
use Symfony\Component\Yaml\Yaml;

/**
 * The mail server in the production compose file (#646, docs/OPERATIONS.md "Run the mail server where the standard
 * ports are taken"): it is there, it publishes nothing to the network by default, and with only today's settings it
 * stays idle.
 * - Only mk-mail (and the web client's webmail, #688, WebmailComposeTest) has `ports:`, exactly its mail ports (#663, POP3 #684) and its HTTP listeners for the proxy, JMAP
 *   (#684), CalDAV and CardDAV (#683), each driven by a MK_MAIL_PUBLISH_* setting whose default is a random port on
 *   127.0.0.1; the HTTP listeners are on 127.0.0.1 whatever is set. Never 0.0.0.0 or a fixed host port by default, never the internal 8025,
 *   and the web's 8081 (and every other service) is never published.
 * - mk-mail runs hardened (read-only root, no capabilities, no new privileges) with its store on a named volume.
 * - Every new setting has an empty default (SMTP defaults to off); none is required, so a deploy with only today's
 *   variables works as before. The only required settings are still the four secrets.
 * - The web container's nginx serves the internal API on 8081 and nothing else there; 8080 stays the default server.
 */
final class MailServerComposeTest extends TestCase
{
    private const string FILE = '/docker-compose.yml';

    /** @return array<string, mixed> */
    private static function compose(): array
    {
        return (array) Yaml::parseFile(dirname(__DIR__, 2) . self::FILE, Yaml::PARSE_CUSTOM_TAGS);
    }

    public function testOnlyTheMailPortsArePublishedAndByDefaultOnlyOnLoopback(): void
    {
        $text = (string) file_get_contents(dirname(__DIR__, 2) . self::FILE);
        // mk-mail's and the web client's (#688, WebmailComposeTest holds its rules); no other service publishes.
        self::assertSame(2, preg_match_all('/^\s*ports\s*:/m', $text), 'two ports: entries in the whole file, mk-mail\'s and webmail\'s');
        foreach ((array) self::compose()['services'] as $name => $service) {
            self::assertArrayNotHasKey('network_mode', (array) $service, "$name uses the host's network");
            self::assertArrayNotHasKey('expose', (array) $service, "$name: nothing beyond the image's own ports");
            if (!in_array($name, ['mk-mail', 'webmail'], true)) {
                self::assertArrayNotHasKey('ports', (array) $service, "$name publishes a port");
            }
        }
        self::assertSame([
            '${MK_MAIL_PUBLISH_SMTP:-127.0.0.1:}:25',
            '${MK_MAIL_PUBLISH_SUBMISSION:-127.0.0.1:}:587',
            '${MK_MAIL_PUBLISH_SUBMISSIONS:-127.0.0.1:}:465',
            '${MK_MAIL_PUBLISH_IMAPS:-127.0.0.1:}:993',
            '${MK_MAIL_PUBLISH_POP3S:-127.0.0.1:}:995',
            '${MK_MAIL_PUBLISH_POP3:-127.0.0.1:}:110',
            '127.0.0.1:${MK_MAIL_PUBLISH_JMAP:-}:8443',
            '127.0.0.1:${MK_MAIL_PUBLISH_CALDAV:-}:8444',
            '127.0.0.1:${MK_MAIL_PUBLISH_CARDDAV:-}:8445',
        ], self::compose()['services']['mk-mail']['ports'], 'each mail port from its setting, by default a random port on 127.0.0.1');
        foreach (self::compose()['services']['mk-mail']['ports'] as $entry) {
            // With the setting unset, the entry is 127.0.0.1::<port>: no fixed host port, no other address.
            self::assertMatchesRegularExpression('/^127\.0\.0\.1::\d+$/', self::interpolate((string) $entry, []), "$entry by default");
            self::assertDoesNotMatchRegularExpression('/(8025|8081)$/', (string) $entry, 'the internal ports are never published');
        }
        self::assertStringNotContainsString('0.0.0.0', $text);
    }

    /**
     * Nothing is published when the new settings are unset (#684), and the HTTP listeners for the proxy (JMAP,
     * CalDAV, CardDAV: plain HTTP) stay on 127.0.0.1 even when their host port is set, while POP3 follows the mail
     * ports' pattern (a port alone publishes on every address).
     */
    public function testPop3PublishesLikeTheMailPortsAndTheHttpListenersOnlyOnLoopback(): void
    {
        $ports = (array) self::compose()['services']['mk-mail']['ports'];
        $byTarget = [];
        foreach ($ports as $entry) {
            $byTarget[(int) substr((string) $entry, (int) strrpos((string) $entry, ':') + 1)] = (string) $entry;
        }
        foreach ([995, 110, 8443, 8444, 8445] as $target) {
            self::assertArrayHasKey($target, $byTarget, "container port $target has an entry");
            self::assertSame("127.0.0.1::$target", self::interpolate($byTarget[$target], []), "$target unset: a random port on loopback");
        }
        $set = ['MK_MAIL_PUBLISH_POP3S' => '995', 'MK_MAIL_PUBLISH_POP3' => '127.0.0.1:1110', 'MK_MAIL_PUBLISH_JMAP' => '18443', 'MK_MAIL_PUBLISH_CALDAV' => '18444', 'MK_MAIL_PUBLISH_CARDDAV' => '18445'];
        self::assertSame('995:995', self::interpolate($byTarget[995], $set));
        self::assertSame('127.0.0.1:1110:110', self::interpolate($byTarget[110], $set));
        self::assertSame('127.0.0.1:18443:8443', self::interpolate($byTarget[8443], $set), 'JMAP: the host port, on loopback only');
        self::assertSame('127.0.0.1:18444:8444', self::interpolate($byTarget[8444], $set), 'CalDAV: the host port, on loopback only');
        self::assertSame('127.0.0.1:18445:8445', self::interpolate($byTarget[8445], $set), 'CardDAV: the host port, on loopback only');
        foreach ([8443, 8444, 8445] as $target) {
            self::assertStringStartsWith('127.0.0.1:${', $byTarget[$target], "$target: the address is fixed, the setting is the port alone");
        }
    }

    /** The new listeners are passed through to mk-mail, each off (empty) unless set (#684). */
    public function testPop3AndJmapArePassedThroughOffByDefault(): void
    {
        $env = (array) self::compose()['services']['mk-mail']['environment'];
        foreach (['MK_MAIL_POP3S_ADDR', 'MK_MAIL_POP3_ADDR', 'MK_MAIL_JMAP_ADDR', 'MK_MAIL_JMAP_URL', 'MK_MAIL_CALDAV_ADDR', 'MK_MAIL_CARDDAV_ADDR', 'MK_MAIL_M365_CLIENT_ID', 'MK_MAIL_M365_TENANT', 'MK_MAIL_LINKED_MAX_SYNCED'] as $name) {
            self::assertSame('${' . $name . ':-}', $env[$name] ?? null, "mk-mail: $name passed through, empty unless set");
        }
        // The SMTP page (#707) reads POP3's listener and published port in the app containers.
        foreach (['web', 'worker', 'scheduler'] as $service) {
            $app = (array) self::compose()['services'][$service]['environment'];
            foreach (['MK_MAIL_POP3S_ADDR', 'MK_MAIL_PUBLISH_POP3S', 'MAILSERVER_CLIENT_POP3S_PORT'] as $name) {
                self::assertSame('${' . $name . ':-}', $app[$name] ?? null, "$service: $name, empty unless set");
            }
        }
    }

    /**
     * Push to the iPhone app (#1870) is off unless set. Its key is mounted read only from a host path that is never
     * created, /dev/null when unset, and stays off the store's volume, which backups copy.
     */
    public function testThePushKeyIsMountedReadOnlyAndPushIsOffByDefault(): void
    {
        $mk = (array) self::compose()['services']['mk-mail'];
        foreach (['KEY_FILE', 'KEY_ID', 'TEAM_ID', 'TOPIC'] as $name) {
            self::assertSame('${MK_MAIL_PUSH_APNS_' . $name . ':-}', $mk['environment']['MK_MAIL_PUSH_APNS_' . $name] ?? null, "$name, empty unless set");
        }
        self::assertArrayNotHasKey('MK_MAIL_PUSH_APNS_SANDBOX', $mk['environment'], 'production only');
        self::assertSame([
            'type' => 'bind',
            'source' => '${MK_MAIL_PUSH_APNS_KEY_SOURCE:-/dev/null}',
            'target' => '/run/mailkern-push/apns.p8',
            'read_only' => true,
            'bind' => ['create_host_path' => false],
        ], $mk['volumes'][1]);
        self::assertSame('/dev/null', self::interpolate((string) $mk['volumes'][1]['source'], []));
        self::assertStringContainsString('/run/mailkern-push/apns.p8', (string) file_get_contents(dirname(__DIR__, 2) . '/docs/OPERATIONS.md'), 'the guide names the path in the container');
    }

    /**
     * The value Compose makes of an entry, for the ${NAME:-default} form this file uses.
     *
     * @param array<string, string> $settings
     */
    private static function interpolate(string $entry, array $settings): string
    {
        return (string) preg_replace_callback('/\$\{([A-Z0-9_]+):-([^}]*)\}/', static fn (array $m): string => ($settings[$m[1]] ?? '') !== '' ? $settings[$m[1]] : $m[2], $entry);
    }

    public function testTheMailServerIsHardenedAndKeepsItsStoreOnAVolume(): void
    {
        $compose = self::compose();
        $mk = (array) $compose['services']['mk-mail'];
        self::assertSame('runtime', $mk['build']['target']);
        self::assertTrue($mk['read_only']);
        self::assertSame(['ALL'], $mk['cap_drop']);
        self::assertSame(['no-new-privileges:true'], $mk['security_opt']);
        self::assertCount(2, $mk['volumes'], 'the store and the push key, nothing else');
        self::assertSame('mk-mail-data:/var/lib/mailkern-mail', $mk['volumes'][0]);
        self::assertArrayHasKey('mk-mail-data', (array) $compose['volumes']);
        self::assertSame(['web' => ['condition' => 'service_healthy']], $mk['depends_on']);
        self::assertSame('unless-stopped', $mk['restart']);
        self::assertArrayNotHasKey('labels', $mk, 'no proxy route to mk-mail from this file');
    }

    /**
     * mk-mail is built from this repository unless a setting names another one, which then gets this checkout's core
     * (#1815). The token that reads a private one is a build secret: no build argument, no container has it.
     */
    public function testTheMailServerIsBuiltFromTheCoreUnlessASettingNamesARepository(): void
    {
        $compose = self::compose();
        $build = (array) $compose['services']['mk-mail']['build'];
        self::assertSame([
            'context' => '${MK_MAIL_BUILD_CONTEXT:-./mailserver}',
            'additional_contexts' => ['core' => './mailserver'],
            'secrets' => ['GIT_AUTH_TOKEN'],
            'target' => 'runtime',
        ], $build);
        self::assertSame('./mailserver', self::interpolate((string) $build['context'], []), 'unset: the core');
        self::assertSame(['GIT_AUTH_TOKEN' => ['environment' => 'MK_MAIL_BUILD_TOKEN']], $compose['secrets'], 'the only secret, from its setting');
        $text = (string) preg_replace('/^\s*#.*$/m', '', (string) file_get_contents(dirname(__DIR__, 2) . self::FILE));
        self::assertSame(1, substr_count($text, 'MK_MAIL_BUILD_TOKEN'), 'the token is named once, as the secret\'s source');
        foreach ((array) $compose['services'] as $name => $service) {
            self::assertArrayNotHasKey('secrets', (array) $service, "$name: no running container has the token");
        }
    }

    public function testWithTodaysSettingsOnlyItStaysIdle(): void
    {
        $text = (string) preg_replace('/^\s*#.*$/m', '', (string) file_get_contents(dirname(__DIR__, 2) . self::FILE));
        preg_match_all('/\$\{([A-Z0-9_]+):\?/', $text, $required);
        self::assertSame(['APP_KEY', 'DB_PASSWORD', 'DB_ROOT_PASSWORD', 'REDIS_PASSWORD'], array_values(array_unique(self::sorted($required[1]))), 'no new required setting');

        $env = (array) self::compose()['services']['mk-mail']['environment'];
        foreach ($env as $name => $value) {
            self::assertMatchesRegularExpression('/^\$\{[A-Z0-9_]+:-(off)?\}$/', (string) $value, "mk-mail: $name has a default and is not required");
        }
        self::assertSame('${MK_MAIL_SMTP_ADDR:-off}', $env['MK_MAIL_SMTP_ADDR'], 'SMTP is off unless set');
        foreach (['MK_MAIL_SUBMISSION_ADDR', 'MK_MAIL_SUBMISSIONS_ADDR', 'MK_MAIL_IMAPS_ADDR', 'MK_MAIL_CALDAV_ADDR', 'MK_MAIL_CARDDAV_ADDR', 'MK_MAIL_CONTROL_PLANE_URL', 'MK_MAIL_ACME_DIRECTORY_URL', 'MK_MAIL_TLS_CERT_FILE', 'MK_MAIL_TLS_CERT_PEM', 'MK_MAIL_TLS_KEY_PEM', 'MAILSERVER_SERVICE_TOKEN'] as $name) {
            self::assertSame('${' . $name . ':-}', $env[$name], "$name is empty unless set");
        }
        self::assertArrayNotHasKey('MK_MAIL_IMAP_ADDR', $env, 'IMAP on 143 stays off (decision D8)');
        foreach (['web', 'worker', 'scheduler'] as $service) {
            $app = (array) self::compose()['services'][$service]['environment'];
            self::assertSame('${MAILSERVER_SERVICE_TOKEN:-}', $app['MAILSERVER_SERVICE_TOKEN'] ?? null, "$service: the token, empty by default");
            self::assertSame('${MAILSERVER_URL:-}', $app['MAILSERVER_URL'] ?? null, "$service: the mail server's address, empty by default");
        }
    }

    /** Without it the operators' Backups page says that no mail server is set up, beside a running one (#1724). */
    public function testTheLocalWebReadsTheHealthOfTheLocalMailServer(): void
    {
        $services = (array) Yaml::parseFile(dirname(__DIR__, 2) . '/compose.local.yml')['services'];
        $web = (array) $services['web']['environment'];
        $url = parse_url((string) ($web['MAILSERVER_URL'] ?? ''));
        self::assertSame(['scheme' => 'http', 'host' => 'mk-mail-live', 'port' => 8025], $url, 'mk-mail\'s internal port');
        self::assertArrayHasKey((string) $url['host'], $services);
        self::assertArrayNotHasKey('MAILSERVER_SERVICE_TOKEN', $web, 'the health needs no token');
    }

    public function testTheWebServesTheInternalApiOn8081AndNothingElseThere(): void
    {
        $conf = (string) file_get_contents(dirname(__DIR__, 2) . '/docker/nginx/nginx.conf');
        self::assertSame(1, preg_match_all('/listen 8080 default_server;/', $conf));
        self::assertSame(1, preg_match('/server \{\s*listen 8081;(.*?)\n    \}/s', $conf, $internal));
        $block = $internal[1];
        preg_match_all('/location ([^{]+)\{/', $block, $locations);
        self::assertSame(['^~ /internal/', '= /healthz', '/'], array_map('trim', $locations[1]));
        self::assertMatchesRegularExpression('#location / \{ return 404; \}#', $block, 'anything else on 8081 is 404 before PHP');
        self::assertSame(2, substr_count($block, 'fastcgi_pass 127.0.0.1:9000;'));
        self::assertStringNotContainsString('HTTPS', $block, 'no proxy sits in front of 8081');
    }

    /**
     * @param list<string> $names
     * @return list<string>
     */
    private static function sorted(array $names): array
    {
        sort($names);
        return $names;
    }
}
