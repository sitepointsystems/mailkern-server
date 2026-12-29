<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\JmapClient;
use Mailkern\Tests\Support\SmtpClient;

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

    /**
     * 42. A meeting joined from an invitation to an old address follows its organizer (#2509): a change that arrives at
     * an alias of the mailbox and names neither moves it and keeps the answer, an older one sent again changes nothing,
     * a cancellation from someone who does not prove the organizer neither, and the organizer's own removes it.
     */
    public function testAMeetingInTheCalendarFollowsItsOrganizerWhicheverAddressWasInvited(): void
    {
        $org = $this->tenantWithMailboxes('mailkern-calorg.example', 'Organizer tenant', ['organizer'])['mailboxes'][0];
        $t = $this->tenantWithMailboxes('mailkern-caljoin.example', 'Joined tenant', ['invitee']);
        $inv = $t['mailboxes'][0];
        $alias = 'alias@mailkern-caljoin.example';
        $mailboxes = $this->services->mailboxService();
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', [$inv['address']]);
        $mailboxes->update(Actor::system(), $t['tenant'], $id, $mailboxes->get(Actor::system(), $t['tenant'], $id)->version, ['aliases' => [$alias]]);

        $uid = 'e2e-' . bin2hex(random_bytes(6)) . '@mailkern-calorg.example';
        $object = static fn (int $sequence, string $hour, string $extra): string => str_replace("\n", "\r\n", "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Mailkern//e2e//EN\n"
            . "BEGIN:VEVENT\nUID:$uid\nDTSTAMP:20261201T09000{$sequence}Z\nSEQUENCE:$sequence\nDTSTART:20261215T{$hour}0000Z\nDTEND:20261215T{$hour}3000Z\nSUMMARY:Planning\n"
            . "ORGANIZER:mailto:{$org['address']}\nATTENDEE;PARTSTAT=ACCEPTED:mailto:{$org['address']}\n"
            . "ATTENDEE;RSVP=TRUE;PARTSTAT=NEEDS-ACTION:mailto:old@forwarded.example\n{$extra}END:VEVENT\nEND:VCALENDAR\n");
        $mail = static fn (string $method, string $object): string => "From: <{$org['address']}>\r\nTo: <old@forwarded.example>\r\nDate: " . gmdate('D, j M Y H:i:s') . " +0000\r\n"
            . 'Message-ID: <' . bin2hex(random_bytes(8)) . "@mailkern-calorg.example>\r\nSubject: Planning\r\nMIME-Version: 1.0\r\n"
            . "Content-Type: text/calendar; charset=utf-8; method=$method\r\n\r\n" . str_replace("VERSION:2.0\r\n", "VERSION:2.0\r\nMETHOD:$method\r\n", $object);

        $dav = $this->caldav($inv['address'], $inv['password']);
        $put = $dav->request('PUT', "/dav/calendars/{$inv['store']}/calendar/joined.ics", $object(0, '10', "ATTENDEE;PARTSTAT=ACCEPTED:mailto:{$inv['address']}\n"), 'text/calendar; charset=utf-8');
        self::assertSame(201, $put['status'], $put['body']);

        $this->submit($org, $alias, $mail('REQUEST', $object(2, '14', '')));
        $this->waitFor(fn (): bool => str_contains($this->eventIn($dav, $inv['store'], $uid)['data'] ?? '', 'DTSTART:20261215T140000Z'), 'the new time in the calendar');
        $moved = $this->eventIn($dav, $inv['store'], $uid);
        self::assertStringContainsString('PARTSTAT=ACCEPTED', self::attendee($moved['data'] ?? '', $inv['address']));

        // an older change by the organizer, and a cancellation on port 25 that proves nothing: both are only mail
        $before = count($this->storedMessages($t['store'], $inv['store']));
        $this->submit($org, $alias, $mail('REQUEST', $object(1, '08', '')));
        $this->waitFor(fn (): bool => count($this->storedMessages($t['store'], $inv['store'])) > $before, 'the older mail in the store');
        $this->deliver($org['address'], $inv['address'], $t['store'], $inv['store'], $mail('CANCEL', $object(3, '14', "STATUS:CANCELLED\n")));
        usleep(500_000); // the calendar is written right after the mail
        self::assertSame($moved, $this->eventIn($dav, $inv['store'], $uid));

        $this->submit($org, $alias, $mail('CANCEL', $object(4, '14', "STATUS:CANCELLED\n")));
        $this->waitFor(fn (): bool => $this->eventIn($dav, $inv['store'], $uid) === null, 'the cancelled meeting to go');
    }

    /** Sends a message on 587, signed in as the mailbox. @param array{address: string, password: string, store: string} $from */
    private function submit(array $from, string $to, string $message): void
    {
        $smtp = new SmtpClient($this->host . ':587');
        self::assertSame(250, $smtp->ehlo()['code']);
        self::assertSame(220, $smtp->startTls()['code']);
        $smtp->ehlo();
        $auth = $smtp->authPlain($from['address'], $from['password']);
        self::assertSame(235, $auth['code'], $auth['text']);
        self::assertSame(250, $smtp->send("MAIL FROM:<{$from['address']}>")['code']);
        $rcpt = $smtp->send("RCPT TO:<$to>");
        self::assertSame(250, $rcpt['code'], $rcpt['text']);
        $data = $smtp->data($message);
        self::assertSame(250, $data['code'], $data['text']);
        $smtp->quit();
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
