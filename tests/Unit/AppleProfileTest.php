<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\ClientSetup\AppleProfile;
use Mailkern\MailServer\ClientSetup\ClientServers;
use Mailkern\MailServer\ClientSetup\Plist;
use Mailkern\Tests\Support\SampleExtension;
use PHPUnit\Framework\TestCase;

/**
 * The Apple set-up profile (work item #728): against a golden file, as a property list a device reads (every
 * payload with the keys Apple's reference names), what it holds for which protocols, and the form mk-mail's
 * signing call takes (mailserver/internal/profilesign IsProfile: the top-level PayloadType at one tab).
 */
final class AppleProfileTest extends TestCase
{
    private const string FIXTURES = __DIR__ . '/Fixtures/client-setup/';
    private const string PASSWORD = 'Abcd-Efgh-Jkmn-Pqrs-Tuvw';

    private static function servers(array $dav = ['caldav', 'carddav']): ClientServers
    {
        return new ClientServers('mail.mailkern.example', 993, 465, $dav);
    }

    private static function build(array $parts = [AppleProfile::MAIL, AppleProfile::CALENDARS, AppleProfile::CONTACTS]): string
    {
        $n = 0;
        $uuid = static function () use (&$n): string {
            return sprintf('00000000-0000-4000-8000-%012d', ++$n);
        };
        return AppleProfile::build('fred@example.com', 'mbx_01ABC', self::PASSWORD, self::servers(), $parts, 'iPhone', $uuid);
    }

    public function testTheProfileIsTheGoldenFile(): void
    {
        self::assertSame((string) file_get_contents(self::FIXTURES . 'profile-fred@example.com.mobileconfig'), self::build());
    }

    /** @return array<string, mixed> the property list read back with DOM */
    private static function read(string $xml): array
    {
        $doc = new \DOMDocument();
        self::assertTrue($doc->loadXML($xml, LIBXML_NONET));
        $plist = $doc->documentElement;
        self::assertSame('plist', $plist?->nodeName);
        $root = null;
        foreach ($plist->childNodes as $child) {
            if ($child instanceof \DOMElement) {
                $root = $child;
            }
        }
        self::assertInstanceOf(\DOMElement::class, $root);
        return self::value($root);
    }

    private static function value(\DOMElement $e): mixed
    {
        $children = array_values(array_filter(iterator_to_array($e->childNodes), static fn ($n): bool => $n instanceof \DOMElement));
        return match ($e->nodeName) {
            'string' => $e->textContent,
            'integer' => (int) $e->textContent,
            'true' => true,
            'false' => false,
            'array' => array_map(self::value(...), $children),
            'dict' => (static function () use ($children): array {
                $out = [];
                for ($i = 0; $i < count($children); $i += 2) {
                    $out[$children[$i]->textContent] = self::value($children[$i + 1]);
                }
                return $out;
            })(),
            default => throw new \UnexpectedValueException($e->nodeName),
        };
    }

    public function testEveryPayloadCarriesWhatTheDeviceNeeds(): void
    {
        $p = self::read(self::build());
        self::assertSame('Configuration', $p['PayloadType']);
        self::assertSame('example.mailkern.mail.mailkern.setup.mbx01abc', $p['PayloadIdentifier'], 'the client host reversed, then the mailbox');
        self::assertSame(1, $p['PayloadVersion']);
        self::assertFalse($p['PayloadRemovalDisallowed']);
        $types = array_column($p['PayloadContent'], 'PayloadType');
        self::assertSame(['com.apple.mail.managed', 'com.apple.caldav.account', 'com.apple.carddav.account'], $types);
        [$mail, $cal, $card] = $p['PayloadContent'];
        self::assertSame(['EmailTypeIMAP', 'mail.mailkern.example', 993, true, 'fred@example.com', self::PASSWORD], [$mail['EmailAccountType'], $mail['IncomingMailServerHostName'], $mail['IncomingMailServerPortNumber'], $mail['IncomingMailServerUseSSL'], $mail['IncomingMailServerUsername'], $mail['IncomingPassword']]);
        self::assertSame(['mail.mailkern.example', 465, true, 'fred@example.com', self::PASSWORD], [$mail['OutgoingMailServerHostName'], $mail['OutgoingMailServerPortNumber'], $mail['OutgoingMailServerUseSSL'], $mail['OutgoingMailServerUsername'], $mail['OutgoingPassword']]);
        self::assertSame(['mail.mailkern.example', 443, true, 'https://mail.mailkern.example/dav/', 'fred@example.com', self::PASSWORD], [$cal['CalDAVHostName'], $cal['CalDAVPort'], $cal['CalDAVUseSSL'], $cal['CalDAVPrincipalURL'], $cal['CalDAVUsername'], $cal['CalDAVPassword']]);
        self::assertSame(['mail.mailkern.example', 443, true, 'https://mail.mailkern.example/dav/', 'fred@example.com', self::PASSWORD], [$card['CardDAVHostName'], $card['CardDAVPort'], $card['CardDAVUseSSL'], $card['CardDAVPrincipalURL'], $card['CardDAVUsername'], $card['CardDAVPassword']]);
        $uuids = array_merge([$p['PayloadUUID']], array_column($p['PayloadContent'], 'PayloadUUID'));
        self::assertCount(4, array_unique($uuids), 'every payload has a UUID of its own');
        foreach ($p['PayloadContent'] as $payload) {
            self::assertStringStartsWith($p['PayloadIdentifier'] . '.', $payload['PayloadIdentifier']);
        }
    }

    /**
     * #1420, #1491: an extension's kind is the one payload it built and nothing beside it (an IMAP or DAV payload would
     * bring the extra accounts back), with the password under the key it names and the identifier, UUID and version
     * set here whatever it sent, under the same profile identifier as the separate kind, so one replaces the other.
     */
    public function testAnExtensionsKindIsTheOnePayloadItBuilt(): void
    {
        $n = 0;
        $uuid = static function () use (&$n): string {
            return sprintf('00000000-0000-4000-8000-%012d', ++$n);
        };
        $payload = SampleExtension::payload('fred@example.com', 'mail.mailkern.example')['payload'] + ['PayloadUUID' => 'FIXED', 'PayloadVersion' => 7, 'PayloadIdentifier' => 'evil'];
        $p = self::read(AppleProfile::buildExtension('fred@example.com', 'mbx_01ABC', self::PASSWORD, self::servers(), 'onebox', SampleExtension::SENTENCE, 'Password', $payload, 'iPhone', $uuid));
        self::assertSame('Configuration', $p['PayloadType']);
        self::assertSame(self::read(self::build())['PayloadIdentifier'], $p['PayloadIdentifier'], 'the same identifier as the separate kind');
        self::assertSame('example.mailkern.mail.mailkern.setup.mbx01abc', $p['PayloadIdentifier']);
        self::assertSame(['com.example.devsync.account'], array_column($p['PayloadContent'], 'PayloadType'), 'one payload, the extension\'s');
        $one = $p['PayloadContent'][0];
        self::assertSame(
            ['EmailAddress', 'Host', 'Password', 'PayloadDescription', 'PayloadDisplayName', 'PayloadIdentifier', 'PayloadType', 'PayloadUUID', 'PayloadVersion', 'SSL', 'UserName'],
            array_keys($one),
        );
        self::assertSame(['fred@example.com', 'mail.mailkern.example', true, 'fred@example.com', self::PASSWORD], [$one['EmailAddress'], $one['Host'], $one['SSL'], $one['UserName'], $one['Password']]);
        self::assertSame([$p['PayloadIdentifier'] . '.onebox', 1], [$one['PayloadIdentifier'], $one['PayloadVersion']]);
        self::assertMatchesRegularExpression('/^00000000-0000-4000-8000-\d{12}$/', $one['PayloadUUID']);
        self::assertNotSame($p['PayloadUUID'], $one['PayloadUUID']);
        self::assertStringContainsString(SampleExtension::SENTENCE, $p['PayloadDescription']);
        self::assertStringContainsString('"iPhone" alone', $p['PayloadDescription']);

        // what is not a payload is refused: no type, a key that is not one, a value that is not a plain one, the
        // password under a key the control plane sets
        $bad = [
            'no type' => array_diff_key($payload, ['PayloadType' => 1]),
            'a key' => $payload + ['bad key' => 'x'],
            'a nested value' => $payload + ['Nested' => ['a' => 'b']],
            'a float' => $payload + ['Ratio' => 1.5],
            'too long' => $payload + ['Long' => str_repeat('x', 1001)],
        ];
        foreach ($bad as $why => $b) {
            self::assertFalse(AppleProfile::validPayload($b), $why);
        }
        $this->expectException(\InvalidArgumentException::class);
        AppleProfile::buildExtension('fred@example.com', 'mbx_01ABC', self::PASSWORD, self::servers(), 'onebox', SampleExtension::SENTENCE, 'PayloadUUID', $payload, 'iPhone');
    }

    public function testRandomUuidsAreVersionFour(): void
    {
        $a = AppleProfile::uuid();
        self::assertMatchesRegularExpression('/^[0-9A-F]{8}-[0-9A-F]{4}-4[0-9A-F]{3}-[89AB][0-9A-F]{3}-[0-9A-F]{12}$/', $a);
        self::assertNotSame($a, AppleProfile::uuid());
    }

    public function testWhatAProfileHoldsFollowsTheProtocolsAndTheServers(): void
    {
        self::assertSame(['mail', 'calendars', 'contacts'], AppleProfile::parts(['imap', 'smtp', 'caldav'], self::servers()));
        self::assertSame(['mail'], AppleProfile::parts(['imap', 'smtp'], self::servers()));
        self::assertSame(['calendars', 'contacts'], AppleProfile::parts(['caldav'], self::servers()));
        self::assertSame(['mail', 'calendars'], AppleProfile::parts(['imap', 'caldav'], self::servers(['caldav'])), 'CardDAV off here');
        self::assertSame([], AppleProfile::parts(['pop3', 'smtp'], self::servers()));
        self::assertSame('mail and notes, calendars and contacts', AppleProfile::sentence(['mail', 'calendars', 'contacts']));
        self::assertSame('contacts', AppleProfile::sentence(['contacts']));
        $calendarsOnly = self::read(self::build([AppleProfile::CALENDARS]));
        self::assertSame(['com.apple.caldav.account'], array_column($calendarsOnly['PayloadContent'], 'PayloadType'));
        $this->expectException(\InvalidArgumentException::class);
        self::build([]);
    }

    public function testItIsInTheFormTheSigningCallTakes(): void
    {
        $xml = self::build();
        self::assertStringStartsWith('<?xml version="1.0" encoding="UTF-8"?>', $xml);
        self::assertStringContainsString("\n\t<key>PayloadType</key>\n\t<string>Configuration</string>\n", $xml);
        self::assertStringEndsWith("</plist>\n", $xml);
        self::assertStringNotContainsString('<!ENTITY', $xml);
    }

    public function testOutsideTextIsEscapedAndControlCharactersGo(): void
    {
        $xml = Plist::encode(['a' => "x<y>&\"z\x01\x1f", 'b' => [1, true, []]]);
        self::assertStringContainsString('<string>x&lt;y&gt;&amp;&quot;z</string>', $xml);
        self::assertSame(['a' => 'x<y>&"z', 'b' => [1, true, []]], self::read($xml));
        self::assertSame('o_neil_co@example.com.mobileconfig', AppleProfile::fileName("o'neil&co@example.com"));
    }
}
