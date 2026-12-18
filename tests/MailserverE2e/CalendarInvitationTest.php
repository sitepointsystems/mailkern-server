<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\Tests\Support\JmapClient;

/**
 * Calendar invitations through the mk-mail image with the control plane's logins (M7.5c, work item #657): CalDAV
 * logs in with protocol caldav, an invitation reaches a colleague's calendar without a mail being opened, and the
 * answer reaches the organizer's copy.
 */
final class CalendarInvitationTest extends MailserverLiveCase
{
    /**
     * 26. A mailbox with CalDAV off is refused; an invitation to a colleague is in the colleague's calendar at once,
     * waiting for an answer, and the colleague's Accept reaches the organizer's copy.
     */
    public function testAnInvitationLandsInTheCalendarAndTheAnswerComesBack(): void
    {
        $t = $this->tenantWithMailboxes('mailkern-cal.example', 'Calendar tenant', ['organizer', 'invitee', 'nocal']);
        [$org, $inv, $nocal] = $t['mailboxes'];
        // a mailbox with CalDAV turned off is refused after the right password; a wrong password is 401
        $this->db->execute("UPDATE mailboxes SET protocols = 'imap,smtp' WHERE address = ?", [$nocal['address']]);
        self::assertSame(403, $this->caldav($nocal['address'], $nocal['password'])->request('PROPFIND', '/dav/', '', 'application/xml', ['Depth' => '0'])['status']);
        self::assertSame(401, $this->caldav($org['address'], 'mailkern-not-the-password')->request('PROPFIND', '/dav/', '', 'application/xml', ['Depth' => '0'])['status']);

        $orgDav = $this->caldav($org['address'], $org['password']);
        $invDav = $this->caldav($inv['address'], $inv['password']);
        $principal = $orgDav->request('PROPFIND', '/dav/', '<D:propfind xmlns:D="DAV:"><D:prop><D:current-user-principal/></D:prop></D:propfind>', 'application/xml', ['Depth' => '0']);
        self::assertSame(207, $principal['status'], $principal['body']);
        self::assertStringContainsString("/dav/principals/{$org['store']}/", $principal['body']);

        $uid = 'e2e-' . bin2hex(random_bytes(6)) . '@mailkern-cal.example';
        $event = str_replace("\n", "\r\n", "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Mailkern//e2e//EN\nBEGIN:VEVENT\nUID:$uid\n"
            . "DTSTAMP:20261201T090000Z\nDTSTART:20261215T100000Z\nDTEND:20261215T110000Z\nSUMMARY:Planning\n"
            . "ORGANIZER:mailto:{$org['address']}\nATTENDEE;PARTSTAT=ACCEPTED:mailto:{$org['address']}\n"
            . "ATTENDEE;RSVP=TRUE;PARTSTAT=NEEDS-ACTION:mailto:{$inv['address']}\nEND:VEVENT\nEND:VCALENDAR\n");
        $put = $orgDav->request('PUT', "/dav/calendars/{$org['store']}/calendar/planning.ics", $event, 'text/calendar; charset=utf-8');
        self::assertSame(201, $put['status'], $put['body']);

        // the invitee's calendar has it at once, waiting for an answer
        $copy = $this->eventIn($invDav, $inv['store'], $uid);
        self::assertNotNull($copy);
        self::assertStringContainsString('PARTSTAT=NEEDS-ACTION', self::attendee($copy['data'], $inv['address']));

        // the invitee accepts in the calendar, and the organizer's copy shows it
        $line = self::attendee($copy['data'], $inv['address']);
        $answered = str_replace($line, str_replace('PARTSTAT=NEEDS-ACTION', 'PARTSTAT=ACCEPTED', $line), $copy['data']);
        $accept = $invDav->request('PUT', $copy['href'], $answered, 'text/calendar; charset=utf-8');
        self::assertContains($accept['status'], [201, 204], $accept['body']);
        $this->waitFor(function () use ($orgDav, $org, $uid, $inv): bool {
            $own = $this->eventIn($orgDav, $org['store'], $uid);
            return $own !== null && str_contains(self::attendee($own['data'], $inv['address']), 'PARTSTAT=ACCEPTED');
        }, "the answer in the organizer's copy");
    }

    /** @return array{href: string, data: string}|null the event with the UID in the mailbox's default calendar, unfolded */
    private function eventIn(JmapClient $dav, string $store, string $uid): ?array
    {
        $r = $dav->request('REPORT', "/dav/calendars/$store/calendar/", '<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/><C:calendar-data/></D:prop>'
            . '<C:filter><C:comp-filter name="VCALENDAR"><C:comp-filter name="VEVENT"/></C:comp-filter></C:filter></C:calendar-query>', 'application/xml; charset=utf-8', ['Depth' => '1']);
        self::assertSame(207, $r['status'], $r['body']);
        $xml = new \DOMDocument();
        self::assertTrue($xml->loadXML($r['body'], LIBXML_NONET));
        $xp = new \DOMXPath($xml);
        $xp->registerNamespace('D', 'DAV:');
        $xp->registerNamespace('C', 'urn:ietf:params:xml:ns:caldav');
        foreach ($xp->query('//D:response') ?: [] as $resp) {
            $data = str_replace("\r\n ", '', (string) $xp->evaluate('string(.//C:calendar-data)', $resp));
            if (str_contains($data, "UID:$uid\r\n")) {
                return ['href' => (string) $xp->evaluate('string(D:href)', $resp), 'data' => $data];
            }
        }
        return null;
    }

    private static function attendee(string $data, string $address): string
    {
        foreach (explode("\r\n", $data) as $line) {
            if (str_starts_with($line, 'ATTENDEE') && str_ends_with(strtolower($line), ':mailto:' . strtolower($address))) {
                return $line;
            }
        }
        return '';
    }
}
