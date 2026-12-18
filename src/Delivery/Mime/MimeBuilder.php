<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Mime;

/**
 * Builds RFC 5322 multipart/alternative messages with quoted-printable parts, RFC 2047 encoded
 * headers and CRLF line endings. Header values are sanitised against injection. Attachments wrap the
 * alternative part in multipart/mixed with base64 parts.
 *
 * Copied from HeySender (Delivery/Mime/MimeBuilder, commit 8e7b90f). Changed: the namespace, the boundary
 * prefix (mk-), the fallback domain (mailkern.invalid), the extra headers a caller may set (HeySender's
 * campaign headers dropped), and To takes a list: one submission is one body for all its recipients.
 */
final class MimeBuilder
{
    /** Headers a caller may add. Everything else is set by the pipeline. */
    public const array ALLOWED_EXTRA_HEADERS = ['X-Entity-Ref-ID', 'X-Priority', 'In-Reply-To', 'References'];
    /** The unsubscribe headers a sender may pass for its own unsubscribe link. */
    public const array CALLER_UNSUBSCRIBE_HEADERS = ['List-Unsubscribe', 'List-Unsubscribe-Post'];

    /**
     * @param list<string> $toEmails the visible To recipients
     * @param array<string, string> $extraHeaders
     * @param list<array{filename: string, content_type: string, bytes: string}> $attachments
     */
    public function build(
        string $fromEmail,
        string $fromName,
        array $toEmails,
        string $subject,
        string $html,
        string $text,
        string $messageIdLocal,
        \DateTimeImmutable $date,
        ?string $replyTo = null,
        ?string $unsubscribeUrl = null,
        ?string $unsubscribeMailto = null,
        bool $oneClick = false,
        ?string $feedbackId = null,
        array $extraHeaders = [],
        array $attachments = [],
    ): string {
        $domain = self::domainOf($fromEmail);
        $boundary = 'mk-' . bin2hex(random_bytes(12));
        $headers = [];
        $headers[] = 'From: ' . self::address($fromEmail, $fromName);
        $headers[] = 'To: ' . implode(",\r\n ", array_map(static fn (string $to): string => self::address($to, ''), $toEmails));
        if ($replyTo !== null && $replyTo !== '') {
            $headers[] = 'Reply-To: ' . self::address($replyTo, '');
        }
        $headers[] = 'Subject: ' . self::encodeHeader(self::clean($subject), 9);
        $headers[] = 'Date: ' . $date->format(DATE_RFC2822);
        $headers[] = 'Message-ID: <' . self::clean($messageIdLocal) . '@' . $domain . '>';
        $headers[] = 'MIME-Version: 1.0';
        $unsub = [];
        if ($unsubscribeUrl !== null && $unsubscribeUrl !== '') {
            $unsub[] = '<' . self::clean($unsubscribeUrl) . '>';
        }
        if ($unsubscribeMailto !== null && $unsubscribeMailto !== '') {
            $unsub[] = '<mailto:' . self::clean($unsubscribeMailto) . '?subject=unsubscribe>';
        }
        if ($unsub !== []) {
            $headers[] = 'List-Unsubscribe: ' . implode(', ', $unsub);
            if ($oneClick && $unsubscribeUrl !== null) {
                $headers[] = 'List-Unsubscribe-Post: List-Unsubscribe=One-Click';
            }
        }
        if ($feedbackId !== null) {
            $headers[] = 'Feedback-ID: ' . self::clean($feedbackId);
        }
        foreach ($extraHeaders as $name => $value) {
            if (in_array($name, self::ALLOWED_EXTRA_HEADERS, true)) {
                $headers[] = $name . ': ' . self::encodeHeader(self::clean($value), strlen($name) + 2);
            } elseif (in_array($name, self::CALLER_UNSUBSCRIBE_HEADERS, true) && $unsub === []) {
                // A caller's own unsubscribe link (validated by the API). Never alongside ours, and written
                // as given: an encoded or folded URI is one a mailbox cannot follow.
                $headers[] = $name . ': ' . self::clean($value);
            }
        }
        $body = [];
        $mixed = null;
        if ($attachments !== []) {
            $mixed = 'mk-mixed-' . bin2hex(random_bytes(12));
            $headers[] = 'Content-Type: multipart/mixed; boundary="' . $mixed . '"';
            $body[] = '--' . $mixed;
            $body[] = 'Content-Type: multipart/alternative; boundary="' . $boundary . '"';
            $body[] = '';
        } else {
            $headers[] = 'Content-Type: multipart/alternative; boundary="' . $boundary . '"';
        }
        $body[] = '--' . $boundary;
        $body[] = 'Content-Type: text/plain; charset=utf-8';
        $body[] = 'Content-Transfer-Encoding: quoted-printable';
        $body[] = '';
        $body[] = self::qp($text);
        $body[] = '--' . $boundary;
        $body[] = 'Content-Type: text/html; charset=utf-8';
        $body[] = 'Content-Transfer-Encoding: quoted-printable';
        $body[] = '';
        $body[] = self::qp($html);
        $body[] = '--' . $boundary . '--';
        if ($mixed !== null) {
            foreach ($attachments as $attachment) {
                $type = preg_match('#^[a-z0-9.+-]+/[a-z0-9.+-]+$#i', $attachment['content_type']) ? strtolower($attachment['content_type']) : 'application/octet-stream';
                $body[] = '--' . $mixed;
                $body[] = 'Content-Type: ' . $type . '; ' . self::parameter('name', $attachment['filename']);
                $body[] = 'Content-Transfer-Encoding: base64';
                $body[] = 'Content-Disposition: attachment; ' . self::parameter('filename', $attachment['filename']);
                $body[] = '';
                $body[] = rtrim(chunk_split(base64_encode($attachment['bytes']), 76, "\r\n"));
            }
            $body[] = '--' . $mixed . '--';
        }
        $body[] = '';

        return implode("\r\n", $headers) . "\r\n\r\n" . implode("\r\n", $body);
    }

    /** A MIME parameter: quoted ASCII, or RFC 2231 percent-encoding for anything else. */
    public static function parameter(string $key, string $value): string
    {
        $value = self::clean($value);
        if (mb_check_encoding($value, 'ASCII') && !preg_match('/[\x00-\x1f\x7f]/', $value) && strlen($value) <= 200) {
            return $key . '="' . addcslashes($value, "\"\\") . '"';
        }
        return $key . "*=UTF-8''" . rawurlencode(mb_substr($value, 0, 200));
    }

    public static function address(string $email, string $name): string
    {
        $email = self::clean($email);
        $name = trim(self::clean($name));
        if ($name === '') {
            return $email;
        }
        if (preg_match('/^[A-Za-z0-9 !#$%&\'*+\-\/=?^_`{|}~.]+$/', $name) && !str_contains($name, '.')) {
            return $name . ' <' . $email . '>';
        }
        if (mb_check_encoding($name, 'ASCII')) {
            return '"' . addcslashes($name, '"\\') . '" <' . $email . '>';
        }
        return self::encodeHeader($name, 6) . ' <' . $email . '>';
    }

    /** RFC 2047 B-encoding in chunks that keep encoded words under 76 characters. ASCII passes through. */
    public static function encodeHeader(string $value, int $prefixLength = 0): string
    {
        if (mb_check_encoding($value, 'ASCII') && strlen($value) + $prefixLength <= 998) {
            return $value;
        }
        $words = [];
        $chunk = '';
        foreach (mb_str_split($value, 1, 'UTF-8') as $char) {
            if (strlen(base64_encode($chunk . $char)) > 45) {
                $words[] = '=?UTF-8?B?' . base64_encode($chunk) . '?=';
                $chunk = '';
            }
            $chunk .= $char;
        }
        if ($chunk !== '') {
            $words[] = '=?UTF-8?B?' . base64_encode($chunk) . '?=';
        }
        return implode("\r\n ", $words);
    }

    public static function qp(string $value): string
    {
        // quoted_printable_encode keeps CRLF line breaks and emits CRLF soft breaks, so normalise first.
        return quoted_printable_encode(str_replace("\n", "\r\n", str_replace(["\r\n", "\r"], "\n", $value)));
    }

    /** Strip CR, LF and NUL so a value can never start a new header. */
    public static function clean(string $value): string
    {
        return str_replace(["\r", "\n", "\0"], '', $value);
    }

    public static function domainOf(string $email): string
    {
        $at = strrpos($email, '@');
        return $at === false ? 'mailkern.invalid' : strtolower(substr($email, $at + 1));
    }
}
