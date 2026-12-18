<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

/**
 * Contacts over CardDAV through the mk-mail image with the control plane's logins (M7.6b, work item #683): CardDAV
 * logs in with protocol caldav (one principal for both), a mailbox keeps its cards, and nobody else sees them.
 */
final class ContactsTest extends MailserverLiveCase
{
    private const string XML = 'application/xml; charset=utf-8';
    private const string VCARD = 'text/vcard; charset=utf-8';

    /**
     * 27. Discovery through the well-known URL and the principal; an address book made, a vCard 3.0 and a 4.0 card
     * PUT, found by addressbook-query and addressbook-multiget; a colleague, a wrong password and a mailbox with
     * CalDAV and CardDAV off are refused; the cards and the address book are deleted.
     */
    public function testAMailboxKeepsItsCardsAndOnlyItSeesThem(): void
    {
        $t = $this->tenantWithMailboxes('mailkern-contacts.example', 'Contacts tenant', ['owner', 'colleague', 'nodav']);
        [$own, $col, $nodav] = $t['mailboxes'];
        $dav = $this->carddav($own['address'], $own['password']);
        $home = "/dav/addressbooks/{$own['store']}/";

        // discovery: the well-known URL leads to /dav/, whose principal (CalDAV's) names the address book home
        $wellKnown = $dav->request('GET', '/.well-known/carddav');
        self::assertSame(301, $wellKnown['status']);
        self::assertSame('/dav/', $wellKnown['headers']['location'] ?? null);
        $principal = $this->caldav($own['address'], $own['password'])->request('PROPFIND', "/dav/principals/{$own['store']}/",
            '<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><C:addressbook-home-set/></D:prop></D:propfind>', self::XML, ['Depth' => '0']);
        self::assertSame(207, $principal['status'], $principal['body']);
        self::assertStringContainsString("<D:href>$home</D:href>", $principal['body']);

        // a wrong password is 401; a mailbox with CalDAV and CardDAV off is 403 after the right one
        self::assertSame(401, $this->carddav($own['address'], 'mailkern-not-the-password')->request('PROPFIND', $home, '', self::XML, ['Depth' => '0'])['status']);
        $this->db->execute("UPDATE mailboxes SET protocols = 'imap,smtp' WHERE address = ?", [$nodav['address']]);
        self::assertSame(403, $this->carddav($nodav['address'], $nodav['password'])->request('PROPFIND', "/dav/addressbooks/{$nodav['store']}/", '', self::XML, ['Depth' => '0'])['status']);

        // an address book, and a card of each version
        $mk = $dav->request('MKCOL', "{$home}team/", '<D:mkcol xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:set><D:prop>'
            . '<D:resourcetype><D:collection/><C:addressbook/></D:resourcetype><D:displayname>Team</D:displayname></D:prop></D:set></D:mkcol>', self::XML);
        self::assertSame(201, $mk['status'], $mk['body']);
        $v3 = str_replace("\n", "\r\n", "BEGIN:VCARD\nVERSION:3.0\nPRODID:-//Mailkern//e2e//EN\nN:Example;Ann;;;\nFN:Ann Example\nUID:e2e-ann@mailkern-contacts.example\n"
            . "EMAIL;TYPE=INTERNET:ann@example.org\nEND:VCARD\n");
        $v4 = str_replace("\n", "\r\n", "BEGIN:VCARD\nVERSION:4.0\nUID:urn:uuid:9b2f3c4d-5e6f-4a1b-8c2d-3e4f5a6b7c8d\nFN:Bo Sample\nEMAIL:bo@example.net\nEND:VCARD\n");
        foreach (['ann.vcf' => $v3, 'bo.vcf' => $v4] as $name => $card) {
            $put = $dav->request('PUT', "{$home}team/$name", $card, self::VCARD, ['If-None-Match' => '*']);
            self::assertSame(201, $put['status'], $put['body']);
        }

        // addressbook-query with a filter, and multiget of both
        $query = $dav->request('REPORT', "{$home}team/", '<C:addressbook-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><D:getetag/><C:address-data/></D:prop>'
            . '<C:filter><C:prop-filter name="FN"><C:text-match match-type="starts-with">bo</C:text-match></C:prop-filter></C:filter></C:addressbook-query>', self::XML, ['Depth' => '1']);
        self::assertSame(207, $query['status'], $query['body']);
        self::assertSame(["{$home}team/bo.vcf" => $v4], self::cards($query['body']));
        $multiget = '<C:addressbook-multiget xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><D:getetag/><C:address-data/></D:prop>'
            . "<D:href>{$home}team/ann.vcf</D:href><D:href>{$home}team/bo.vcf</D:href></C:addressbook-multiget>";
        $both = $dav->request('REPORT', "{$home}team/", $multiget, self::XML, ['Depth' => '1']);
        self::assertSame(207, $both['status'], $both['body']);
        self::assertSame(["{$home}team/ann.vcf" => $v3, "{$home}team/bo.vcf" => $v4], self::cards($both['body']));

        // a colleague of the same tenant sees none of it
        $other = $this->carddav($col['address'], $col['password']);
        foreach (['PROPFIND' => $home, 'GET' => "{$home}team/ann.vcf", 'REPORT' => "{$home}team/"] as $method => $path) {
            $r = $other->request($method, $path, $method === 'REPORT' ? $multiget : '', self::XML, ['Depth' => '0']);
            self::assertSame(404, $r['status'], "$method $path");
            self::assertStringNotContainsString('Ann', $r['body']);
        }

        // deleted: a card, then the address book
        self::assertSame(204, $dav->request('DELETE', "{$home}team/ann.vcf")['status']);
        self::assertSame(404, $dav->request('GET', "{$home}team/ann.vcf")['status']);
        self::assertSame(204, $dav->request('DELETE', "{$home}team/")['status']);
        self::assertSame(404, $dav->request('PROPFIND', "{$home}team/", '', self::XML, ['Depth' => '0'])['status']);
    }

    /** @return array<string, string> the address data of a multistatus by href, without the responses that have none */
    private static function cards(string $body): array
    {
        $xml = new \DOMDocument();
        self::assertTrue($xml->loadXML($body, LIBXML_NONET));
        $xp = new \DOMXPath($xml);
        $xp->registerNamespace('D', 'DAV:');
        $xp->registerNamespace('C', 'urn:ietf:params:xml:ns:carddav');
        $out = [];
        foreach ($xp->query('//D:response') ?: [] as $resp) {
            $data = (string) $xp->evaluate('string(.//C:address-data)', $resp);
            if ($data !== '') {
                $out[(string) $xp->evaluate('string(D:href)', $resp)] = $data;
            }
        }
        ksort($out);
        return $out;
    }
}
