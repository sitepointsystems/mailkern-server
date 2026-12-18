<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

/**
 * The quarantine digest's message (M6.4, work item #454; docs/MAILSERVER.md section 4): plain text, in the form
 * mk-mail's quarantine.CheckDigest takes (CRLF lines of at most 998 bytes, an ASCII header with From, To, Subject,
 * Date, Message-ID and Auto-Submitted once each, a UTF-8 body, at most 64 KiB).
 *
 * What a spammer wrote is shown as text and made harmless first: the subject and the addresses lose control and
 * invisible characters (bidirectional overrides, zero-width marks), are cut short, and lose what a mail program would
 * turn into a link (a scheme's "://", "www." and the dots of a bare domain in the subject). No display name is shown:
 * the From address alone, beside the envelope sender. The only link is to the Quarantine screen.
 */
final class QuarantineDigest
{
    /** The most messages one digest lists; the rest are counted. */
    public const int MAX_LISTED = 50;
    public const int MAX_SUBJECT = 150;
    public const int MAX_ADDRESS = 254;
    /** mk-mail's quarantine.MaxDigest. */
    public const int MAX_BYTES = 65536;
    public const string FROM_LOCAL = 'no-reply';
    public const string FROM_NAME = 'Quarantine digest';

    /**
     * @param array{address: string, digest_id: string, frequency: 'daily'|'weekly', period_start: \DateTimeImmutable,
     *     period_end: \DateTimeImmutable, now: \DateTimeImmutable, held: int, link: ?string,
     *     items: list<array{held_at: \DateTimeImmutable, expires_at: ?\DateTimeImmutable, sender: ?string, from: ?string, subject: ?string, virus?: bool}>} $d
     */
    public static function message(array $d): string
    {
        $address = $d['address'];
        if (preg_match('/^[\x21-\x7e]{1,254}$/', $address) !== 1 || !str_contains($address, '@')) {
            throw new \InvalidArgumentException('A digest goes to an ASCII address.');
        }
        $domain = substr($address, strrpos($address, '@') + 1);
        $utc = new \DateTimeZone('UTC');
        $items = array_slice($d['items'], 0, self::MAX_LISTED);
        $held = max($d['held'], count($items));
        $period = self::period($d['frequency'], $d['period_start'], $d['period_end']);
        $n = $held === 1 ? '1 message' : "$held messages";
        $viruses = count(array_filter($items, static fn (array $i): bool => ($i['virus'] ?? false) === true));
        $why = match (true) {
            $viruses === 0 => 'because it looked like spam',
            $viruses === count($items) => 'because it contained a virus',
            default => 'because it looked like spam or contained a virus',
        };

        $header = [
            'From: ' . self::FROM_NAME . ' <' . self::FROM_LOCAL . '@' . $domain . '>',
            'To: <' . $address . '>',
            'Subject: ' . "$n held in quarantine for $address $period",
            'Date: ' . $d['now']->setTimezone($utc)->format('D, d M Y H:i:s O'),
            'Message-ID: <qd.' . $d['digest_id'] . '@' . $domain . '>',
            'Auto-Submitted: auto-generated',
            'X-Auto-Response-Suppress: All',
            'MIME-Version: 1.0',
            'Content-Type: text/plain; charset=utf-8',
            'Content-Transfer-Encoding: 8bit',
        ];
        $body = [
            "Mail for $address was held in quarantine $period, $why. Held mail is kept outside the mailbox: it is not in the Inbox or in Junk.",
            '',
            $held === count($items)
                ? ($held === 1 ? 'It is still held:' : "All $held are still held:")
                : "$held are still held; these are the first " . count($items) . ':',
            '',
        ];
        foreach ($items as $i => $item) {
            $body[] = ($i + 1) . '. Held ' . $item['held_at']->setTimezone($utc)->format('Y-m-d H:i') . ' UTC'
                . ($item['expires_at'] === null ? '' : ', deleted on ' . $item['expires_at']->setTimezone($utc)->format('Y-m-d') . ' unless released');
            $from = self::address($item['from']);
            $sender = self::address($item['sender']);
            $body[] = '   From: ' . ($from ?? '(none)') . ($sender !== null && $sender !== $from ? " (sent by $sender)" : '');
            $body[] = '   Subject: ' . (self::subject($item['subject']) ?? '(none)');
            if (($item['virus'] ?? false) === true) {
                $body[] = '   Held: virus';
            }
        }
        if ($held > count($items)) {
            $body[] = '';
            $body[] = 'And ' . ($held - count($items)) . ' more.';
        }
        $body[] = '';
        $body[] = 'The sender and the subject are what the sender wrote, and spam often lies in them. If one is mail you expected, ask whoever manages this mailbox to release it' . ($d['link'] === null ? '.' : ', or release it in the Quarantine screen:');
        if ($d['link'] !== null) {
            $body[] = $d['link'];
        }
        $body[] = '';
        $body[] = 'This digest was written automatically; replies are not read.';

        $lines = [...$header, ''];
        foreach ($body as $line) {
            array_push($lines, ...self::wrap($line));
        }
        $msg = implode("\r\n", $lines) . "\r\n";
        if (strlen($msg) > self::MAX_BYTES) {
            throw new \LengthException('The digest is larger than the mail server takes.');
        }
        return $msg;
    }

    /** "on 2026-12-07 (UTC)" or "in the week of 2026-11-30 to 2026-12-06 (UTC)". */
    public static function period(string $frequency, \DateTimeImmutable $start, \DateTimeImmutable $end): string
    {
        return $frequency === 'weekly'
            ? 'in the week of ' . $start->format('Y-m-d') . ' to ' . $end->modify('-1 day')->format('Y-m-d') . ' (UTC)'
            : 'on ' . $start->format('Y-m-d') . ' (UTC)';
    }

    /** A subject as harmless text: one line, no control or invisible characters, no link a mail program would make. */
    public static function subject(?string $s): ?string
    {
        $s = self::clean($s, self::MAX_SUBJECT);
        if ($s === null) {
            return null;
        }
        $s = preg_replace('~([a-z][a-z0-9+.-]{0,20}):/+~i', '$1[:]//', $s) ?? '';
        $s = preg_replace('~\bwww\.~i', 'www[.]', $s) ?? '';
        // a bare domain (a dot between letters or digits, then two letters or more): its dots in brackets
        $s = preg_replace_callback('~\b(?:[\p{L}\p{N}-]+\.)+\p{L}{2,}\b~u', static fn (array $m): string => str_replace('.', '[.]', $m[0]), $s) ?? '';
        return $s;
    }

    /** An address as text: printable ASCII only, else null (it is then not shown). */
    public static function address(?string $s): ?string
    {
        $s = self::clean($s, self::MAX_ADDRESS);
        return $s !== null && preg_match('/^[\x21-\x7e]+$/', $s) === 1 ? $s : null;
    }

    private static function clean(?string $s, int $max): ?string
    {
        if ($s === null || !mb_check_encoding($s, 'UTF-8')) {
            return null;
        }
        // control characters and line separators become spaces; bidirectional controls, zero-width and other
        // invisible format characters, private-use and unassigned code points go
        $s = preg_replace('/[\p{Cc}\x{2028}\x{2029}]+/u', ' ', $s) ?? '';
        $s = preg_replace('/[\p{Cf}\p{Co}\p{Cn}]+/u', '', $s) ?? '';
        $s = trim(preg_replace('/\s+/u', ' ', $s) ?? '');
        if ($s === '') {
            return null;
        }
        return mb_strlen($s) > $max ? mb_substr($s, 0, $max - 1) . '…' : $s;
    }

    /**
     * A body line in lines of at most 76 characters where it has spaces, and never more than 998 bytes; an indented
     * line keeps its indent. Header lines are short by construction (an address of at most 254 bytes) and are not
     * wrapped.
     *
     * @return list<string>
     */
    private static function wrap(string $line): array
    {
        if (strlen($line) <= 76) {
            return [$line];
        }
        $indent = str_starts_with($line, '   ') ? '   ' : '';
        $out = [];
        $current = '';
        foreach (explode(' ', $indent === '' ? $line : substr($line, 3)) as $word) {
            while (strlen($word) > 900) {
                $cut = mb_strcut($word, 0, 900, 'UTF-8');
                if ($current !== '') {
                    $out[] = $current;
                    $current = '';
                }
                $out[] = $indent . $cut;
                $word = substr($word, strlen($cut));
            }
            if ($current === '') {
                $current = $indent . $word;
            } elseif (mb_strlen($current . ' ' . $word) <= 76) {
                $current .= ' ' . $word;
            } else {
                $out[] = $current;
                $current = $indent . $word;
            }
        }
        if ($current !== '') {
            $out[] = $current;
        }
        return $out;
    }
}
