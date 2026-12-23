<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\Linked\LinkedServersLookup;
use PHPUnit\Framework\TestCase;

/** Reading another domain's autoconfig answer (#1840): only servers over TLS, on a host name, with the address as login. */
final class LinkedServersLookupTest extends TestCase
{
    private static function config(string $socket = 'SSL', string $host = 'mail.example.net', string $port = '993', string $login = '%EMAILADDRESS%', string $before = ''): string
    {
        return "$before<clientConfig version=\"1.1\"><emailProvider id=\"example.net\">"
            . '<incomingServer type="pop3"><hostname>pop.example.net</hostname><port>995</port><socketType>SSL</socketType></incomingServer>'
            . "<incomingServer type=\"imap\"><hostname>$host</hostname><port>$port</port><socketType>$socket</socketType><username>$login</username></incomingServer>"
            . '<outgoingServer type="smtp"><hostname>smtp.example.net</hostname><port>587</port><socketType>STARTTLS</socketType></outgoingServer>'
            . '</emailProvider></clientConfig>';
    }

    public function testTheFirstUsableServersAreTaken(): void
    {
        $found = LinkedServersLookup::parse(self::config());
        self::assertNotNull($found);
        self::assertSame(['host' => 'mail.example.net', 'port' => 993], $found->imap);
        self::assertSame(['host' => 'smtp.example.net', 'port' => 587, 'security' => 'starttls'], $found->smtp);
    }

    public function testAnythingElseIsNoAnswer(): void
    {
        foreach ([
            'clear text' => self::config('plain'),
            'IMAP with STARTTLS' => self::config('STARTTLS'),
            'an address for a host' => self::config(host: '203.0.113.7'),
            'a host of one label' => self::config(host: 'localhost'),
            'no port' => self::config(port: '0'),
            'a port too high' => self::config(port: '65536'),
            'another login' => self::config(login: '%EMAILLOCALPART%'),
            'a document type' => self::config(before: '<!DOCTYPE x [<!ENTITY e "mail">]>'),
            'another document' => '<html><body>Not found</body></html>',
            'not XML' => 'nothing here',
            'empty' => '',
        ] as $name => $body) {
            self::assertNull(LinkedServersLookup::parse($body), $name);
        }
    }
}
