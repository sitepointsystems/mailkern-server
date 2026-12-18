<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Http\Request;
use Mailkern\MailServer\ClientSetup\ClientServers;
use Mailkern\MailServer\ClientSetup\ClientSetup;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/**
 * Mail client set-up (work item #515): the autoconfig and Autodiscover answers against golden files, how the domain
 * of a request is found, and how an Autodiscover request is read (never with an XML parser).
 */
final class ClientSetupTest extends TestCase
{
    private const string FIXTURES = __DIR__ . '/Fixtures/client-setup/';

    private static function servers(): ClientServers
    {
        return new ClientServers('mail.mailkern.example');
    }

    public function testTheAutoconfigAnswerIsTheGoldenFile(): void
    {
        self::assertSame((string) file_get_contents(self::FIXTURES . 'autoconfig-example.com.xml'), ClientSetup::autoconfig('example.com', self::servers()));
    }

    /** #728: with CalDAV and CardDAV on, their entries at the root of clientConfig (draft-ietf-mailmaint-autoconfig-07 3.3). */
    public function testTheAutoconfigAnswerWithCalendarsAndContactsIsTheGoldenFile(): void
    {
        $servers = new ClientServers('mail.mailkern.example', 993, 465, ['caldav', 'carddav']);
        $xml = ClientSetup::autoconfig('example.com', $servers);
        self::assertSame((string) file_get_contents(self::FIXTURES . 'autoconfig-dav-example.com.xml'), $xml);
        self::assertTrue((new \DOMDocument())->loadXML($xml, LIBXML_NONET));
        $only = simplexml_load_string(ClientSetup::autoconfig('example.com', new ClientServers('mail.mailkern.example', 993, 465, ['caldav'])));
        self::assertNotFalse($only);
        self::assertSame(['caldav', false], [(string) $only->calendar['type'], isset($only->addressbook)]);
    }

    /** #708: POP3 is offered only where it is served, so autoconfig and the _pop3s._tcp SRV record agree. */
    public function testAutoconfigOffersPop3OnlyWhereItIsServed(): void
    {
        $without = simplexml_load_string(ClientSetup::autoconfig('example.com', self::servers()));
        self::assertNotFalse($without);
        self::assertSame(['imap'], array_map(static fn (\SimpleXMLElement $s): string => (string) $s['type'], iterator_to_array($without->emailProvider->incomingServer, false)));
        $with = simplexml_load_string(ClientSetup::autoconfig('example.com', new ClientServers('mail.mailkern.example', 993, 465, [], 995)));
        self::assertNotFalse($with);
        $incoming = iterator_to_array($with->emailProvider->incomingServer, false);
        self::assertSame(['imap', 'pop3'], array_map(static fn (\SimpleXMLElement $s): string => (string) $s['type'], $incoming));
        self::assertSame(['mail.mailkern.example', '995', 'SSL'], [(string) $incoming[1]->hostname, (string) $incoming[1]->port, (string) $incoming[1]->socketType]);
    }

    public function testTheAutodiscoverAnswerIsTheGoldenFile(): void
    {
        self::assertSame((string) file_get_contents(self::FIXTURES . 'autodiscover-fred@example.com.xml'), ClientSetup::autodiscover('fred@example.com', self::servers()));
    }

    public function testEveryAnswerIsWellFormedXml(): void
    {
        foreach ([
            ClientSetup::autoconfig('example.com', self::servers()),
            ClientSetup::autodiscover('fred@example.com', self::servers()),
            ClientSetup::autodiscoverError('600', 'Invalid Request'),
            ClientSetup::autoconfigNotFound(),
        ] as $xml) {
            $doc = new \DOMDocument();
            self::assertTrue($doc->loadXML($xml, LIBXML_NONET), $xml);
        }
    }

    public function testThePortsAreTheConfiguredOnes(): void
    {
        $servers = new ClientServers('127.0.0.1', 1993, 1465);
        $config = simplexml_load_string(ClientSetup::autoconfig('example.com', $servers));
        self::assertNotFalse($config);
        self::assertSame(['127.0.0.1', '1993', 'SSL'], [(string) $config->emailProvider->incomingServer->hostname, (string) $config->emailProvider->incomingServer->port, (string) $config->emailProvider->incomingServer->socketType]);
        self::assertSame(['127.0.0.1', '1465', 'SSL'], [(string) $config->emailProvider->outgoingServer->hostname, (string) $config->emailProvider->outgoingServer->port, (string) $config->emailProvider->outgoingServer->socketType]);
        $discover = ClientSetup::autodiscover('fred@example.com', $servers);
        self::assertStringContainsString('<Port>1993</Port>', $discover);
        self::assertStringContainsString('<Port>1465</Port>', $discover);
    }

    public function testAnAddressIsEscapedInTheAutodiscoverAnswer(): void
    {
        // Email::canonical lets an apostrophe and an ampersand through in the local part; the XML must stay XML.
        $xml = ClientSetup::autodiscover("o'neil&co@example.com", self::servers());
        self::assertStringContainsString('<LoginName>o&apos;neil&amp;co@example.com</LoginName>', $xml);
        self::assertTrue((new \DOMDocument())->loadXML($xml, LIBXML_NONET));
    }

    public function testAnAutodiscoverRequestIsRead(): void
    {
        self::assertSame(
            ['address' => 'fred@example.com', 'schema' => ClientSetup::AUTODISCOVER_OUTLOOK],
            ClientSetup::parseAutodiscover((string) file_get_contents(self::FIXTURES . 'autodiscover-request.xml')),
        );
        self::assertSame(
            ['address' => 'fred@example.com', 'schema' => null],
            ClientSetup::parseAutodiscover('<a:Autodiscover xmlns:a="x"><a:Request><a:EMailAddress> fred@example.com </a:EMailAddress></a:Request></a:Autodiscover>'),
        );
    }

    /** @return iterable<string, array{0: string}> */
    public static function notRequests(): iterable
    {
        yield 'empty' => [''];
        yield 'no address' => ['<Autodiscover><Request></Request></Autodiscover>'];
        yield 'not an address' => ['<EMailAddress>not an address</EMailAddress>'];
        yield 'too large' => ['<EMailAddress>fred@example.com</EMailAddress>' . str_repeat(' ', ClientSetup::MAX_AUTODISCOVER_BODY)];
        yield 'an entity is not resolved' => ['<!DOCTYPE a [<!ENTITY x SYSTEM "file:///etc/passwd">]><EMailAddress>&x;</EMailAddress>'];
    }

    #[DataProvider('notRequests')]
    public function testWhatIsNotAnAutodiscoverRequest(string $body): void
    {
        self::assertNull(ClientSetup::parseAutodiscover($body));
    }

    /** @return iterable<string, array{0: array<string, string>, 1: array<string, string>, 2: ?string}> */
    public static function requestedDomains(): iterable
    {
        yield 'the address wins' => [['emailaddress' => 'Fred@Example.COM'], ['host' => 'autoconfig.mx.mailkern.example'], 'example.com'];
        yield 'autoconfig host' => [[], ['host' => 'autoconfig.example.com'], 'example.com'];
        yield 'autoconfig host with port' => [[], ['host' => 'Autoconfig.Example.com:443'], 'example.com'];
        yield 'the domain itself (well-known)' => [[], ['host' => 'example.com'], 'example.com'];
        yield 'a bad address is no domain' => [['emailaddress' => 'nobody'], ['host' => 'autoconfig.example.com'], null];
        yield 'no host' => [[], [], null];
    }

    /**
     * @param array<string, string> $query
     * @param array<string, string> $headers
     */
    #[DataProvider('requestedDomains')]
    public function testTheDomainOfAnAutoconfigRequest(array $query, array $headers, ?string $domain): void
    {
        self::assertSame($domain, ClientSetup::requestedDomain(new Request('GET', '/mail/config-v1.1.xml', 'test-request', $headers, $query)));
    }

    public function testServersNeedAHostAndRealPorts(): void
    {
        foreach ([['', 993, 465], ['mail.mailkern.example', 0, 465], ['mail.mailkern.example', 993, 65536]] as [$host, $imaps, $submissions]) {
            try {
                new ClientServers($host, $imaps, $submissions);
                self::fail("accepted $host $imaps $submissions");
            } catch (\InvalidArgumentException) {
                self::addToAssertionCount(1);
            }
        }
    }
}
