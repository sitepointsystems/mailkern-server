<?php

declare(strict_types=1);

namespace Mailkern\Messages;

use Mailkern\Shared\Email;

/**
 * Reads a raw message a caller hands over (POST …/messages/mime, and SMTP intake in slice 11) just enough to
 * send it safely. It does not rewrite the body.
 *
 * - Line endings become CRLF.
 * - The header block must end with an empty line.
 * - There must be exactly one From header with one address.
 * - Bcc headers are removed, so a blind copy never shows its recipients.
 * - A missing Message-ID or Date is added by withHeader(): the service knows the submission's id.
 *
 * Pure: no database and no clock.
 */
final class RawMime
{
    /**
     * @return array{mime: string, from: ?string, subject: string, message_id: ?string, has_date: bool, error: ?array{code: string, message: string}}
     */
    public static function read(string $raw): array
    {
        $fail = static fn (string $code, string $message): array => ['mime' => '', 'from' => null, 'subject' => '', 'message_id' => null, 'has_date' => false, 'error' => ['code' => $code, 'message' => $message]];
        if (!mb_check_encoding($raw, 'UTF-8')) {
            return $fail('encoding', 'The raw message must be 7-bit or UTF-8 text; encode 8-bit parts as quoted-printable or base64.');
        }
        $mime = str_replace("\n", "\r\n", str_replace(["\r\n", "\r"], "\n", $raw));
        $split = strpos($mime, "\r\n\r\n");
        if ($split === false || $split === 0) {
            return $fail('format', 'The raw message needs its headers, an empty line, then the body.');
        }
        $headerBlock = substr($mime, 0, $split);
        $body = substr($mime, $split + 4);
        $lines = explode("\r\n", $headerBlock);
        /** @var list<array{name: string, raw: string}> $headers each header with its continuation lines */
        $headers = [];
        foreach ($lines as $line) {
            if ($line !== '' && ($line[0] === ' ' || $line[0] === "\t")) {
                if ($headers === []) {
                    return $fail('format', 'The raw message starts with a continuation line instead of a header.');
                }
                $headers[count($headers) - 1]['raw'] .= "\r\n" . $line;
                continue;
            }
            $colon = strpos($line, ':');
            if ($colon === false || $colon === 0 || preg_match('/^[\x21-\x39\x3B-\x7E]+$/', substr($line, 0, $colon)) !== 1) {
                return $fail('format', 'A header line of the raw message is not "Name: value".');
            }
            $headers[] = ['name' => strtolower(substr($line, 0, $colon)), 'raw' => $line];
        }
        $value = static fn (array $h): string => trim((string) preg_replace('/\r\n[ \t]+/', ' ', substr($h['raw'], (int) strpos($h['raw'], ':') + 1)));
        $froms = array_values(array_filter($headers, static fn (array $h): bool => $h['name'] === 'from'));
        if (count($froms) !== 1) {
            return $fail('from_missing', 'The raw message must have exactly one From header.');
        }
        $from = self::address($value($froms[0]));
        if ($from === null) {
            return $fail('from_invalid', 'The From header of the raw message must hold one valid address.');
        }
        $subject = '';
        $messageId = null;
        $hasDate = false;
        $kept = [];
        foreach ($headers as $h) {
            if ($h['name'] === 'bcc') {
                continue;
            }
            if ($h['name'] === 'subject') {
                $decoded = mb_decode_mimeheader($value($h));
                $subject = mb_substr(mb_check_encoding($decoded, 'UTF-8') ? $decoded : $value($h), 0, 998);
            } elseif ($h['name'] === 'message-id') {
                $messageId = $value($h);
            } elseif ($h['name'] === 'date') {
                $hasDate = true;
            }
            $kept[] = $h['raw'];
        }
        return [
            'mime' => implode("\r\n", $kept) . "\r\n\r\n" . $body,
            'from' => $from,
            'subject' => $subject,
            'message_id' => $messageId,
            'has_date' => $hasDate,
            'error' => null,
        ];
    }

    /** The message with one more header in front. The value must be one clean line. */
    public static function withHeader(string $mime, string $name, string $value): string
    {
        return $name . ': ' . str_replace(["\r", "\n", "\0"], '', $value) . "\r\n" . $mime;
    }

    /**
     * The message as it may go to SES, with no Mailkern signature and at most one DKIM-Signature header field.
     * First (#670), every DKIM-Signature by one of the domain's own Mailkern keys (selector mailkern-*) goes: SES
     * rewrites Message-ID and Date, so such a signature fails at the receiver, and SES signs with the domain's
     * Easy DKIM key itself. Then (#664), SES's SendEmail with raw MIME refuses a message with two fields
     * ("Duplicate header 'DKIM-Signature'"): with two or more left, the first one with a=rsa-sha256 stays, or the
     * first of them when none is RSA; the others go. Nothing else in the message changes, and a message with
     * nothing to take out comes back as it was.
     */
    public static function oneDkimSignature(string $mime): string
    {
        $end = strpos($mime, "\r\n\r\n");
        $sep = "\r\n";
        if ($end === false || (($lf = strpos($mime, "\n\n")) !== false && $lf < $end)) {
            $end = strpos($mime, "\n\n");
            $sep = "\n";
            if ($end === false) {
                return $mime;
            }
        }
        $head = substr($mime, 0, $end + strlen($sep));
        // Each field with its folded continuation lines, line endings kept.
        preg_match_all('/[^ \t\r\n][^\n]*\n(?:[ \t][^\n]*\n)*/', $head, $m);
        $fields = $m[0];
        if (implode('', $fields) !== $head) {
            return $mime; // not a header section this can take apart safely: leave it as it was
        }
        $dkim = [];
        $own = false;
        foreach ($fields as $i => $field) {
            if (preg_match('/^DKIM-Signature[ \t]*:/i', $field) !== 1) {
                continue;
            }
            // #670: a signature by one of the domain's own Mailkern keys breaks once SES rewrites Message-ID and
            // Date, and SES signs with Easy DKIM anyway: it never reaches SES. Anyone else's signature stays.
            if (preg_match('/(?:^|;)\s*s\s*=\s*mailkern-[^;]*(?:;|$)/i', self::dkimValue($field)) === 1) {
                unset($fields[$i]);
                $own = true;
                continue;
            }
            $dkim[] = $i;
        }
        if (count($dkim) < 2) {
            return $own ? implode('', $fields) . substr($mime, $end + strlen($sep)) : $mime;
        }
        $keep = $dkim[0];
        foreach ($dkim as $i) {
            if (preg_match('/(?:^|;)\s*a\s*=\s*rsa-sha256\s*(?:;|$)/i', self::dkimValue($fields[$i])) === 1) {
                $keep = $i;
                break;
            }
        }
        foreach ($dkim as $i) {
            if ($i !== $keep) {
                unset($fields[$i]);
            }
        }
        return implode('', $fields) . substr($mime, $end + strlen($sep));
    }

    /** A DKIM-Signature field's value, unfolded onto one line and trimmed. */
    private static function dkimValue(string $field): string
    {
        return trim((string) preg_replace('/\r?\n[ \t]+/', ' ', substr($field, (int) strpos($field, ':') + 1)));
    }

    /** The one address of a From value: "Name <a@b>" or "a@b"; null when there is not exactly one. */
    private static function address(string $value): ?string
    {
        if (preg_match_all('/<([^<>\s]+)>/', $value, $m) > 0) {
            return count($m[1]) === 1 ? Email::canonical($m[1][0]) : null;
        }
        return str_contains($value, ',') ? null : Email::canonical($value);
    }
}
