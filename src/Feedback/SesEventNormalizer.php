<?php

declare(strict_types=1);

namespace Mailkern\Feedback;

/**
 * Normalizes SES event publishing records (eventType) and classic SES notifications (notificationType) into
 * Mailkern event types. Copied from HeySender (Delivery/Providers/Ses/SesEventNormalizer, commit 8e7b90f):
 * the message tag is mk_msg instead of hs_msg, and open and click are left out (Mailkern never subscribes to
 * them). Unknown types produce no events; the raw payload stays on record.
 */
final class SesEventNormalizer
{
    /**
     * @param array<string, mixed> $payload the SES record inside the SNS message
     * @return list<NormalizedEvent>
     */
    public function normalize(array $payload): array
    {
        $kind = $payload['eventType'] ?? $payload['notificationType'] ?? '';
        $kind = is_string($kind) ? $kind : '';
        $mail = is_array($payload['mail'] ?? null) ? $payload['mail'] : [];
        $providerMessageId = isset($mail['messageId']) && is_scalar($mail['messageId']) ? (string) $mail['messageId'] : null;
        $tags = is_array($mail['tags'] ?? null) ? $mail['tags'] : [];
        $publicId = isset($tags['mk_msg'][0]) && is_scalar($tags['mk_msg'][0]) ? (string) $tags['mk_msg'][0] : null;
        $mailTime = is_scalar($mail['timestamp'] ?? null) ? (string) $mail['timestamp'] : '';
        $make = function (string $type, string $time, array $detail, string $discriminator = '') use ($providerMessageId, $publicId, $mailTime): NormalizedEvent {
            $at = $time !== '' ? $time : $mailTime;
            $key = hash('sha256', 'ses|' . $type . '|' . ($providerMessageId ?? $publicId ?? '') . '|' . $at . '|' . $discriminator);
            return new NormalizedEvent($type, $key, self::time($at), $providerMessageId, $publicId, $detail);
        };
        $text = static fn (mixed $v, int $max = 300): string => is_scalar($v) ? mb_substr((string) $v, 0, $max) : '';
        switch (strtolower(str_replace(' ', '', $kind))) {
            case 'send':
                return [$make('accepted', $mailTime, [])];
            case 'delivery':
                $d = is_array($payload['delivery'] ?? null) ? $payload['delivery'] : [];
                return [$make('delivered', $text($d['timestamp'] ?? ''), ['processing_ms' => is_int($d['processingTimeMillis'] ?? null) ? $d['processingTimeMillis'] : null, 'smtp_response' => $text($d['smtpResponse'] ?? '')])];
            case 'bounce':
                $b = is_array($payload['bounce'] ?? null) ? $payload['bounce'] : [];
                $type = strtolower($text($b['bounceType'] ?? '')) === 'permanent' ? 'hard_bounce' : 'soft_bounce';
                $recipients = array_map(static fn (mixed $r): array => is_array($r) ? ['status' => $text($r['status'] ?? '', 40), 'action' => $text($r['action'] ?? '', 40), 'diagnostic' => $text($r['diagnosticCode'] ?? '')] : [], array_values(is_array($b['bouncedRecipients'] ?? null) ? $b['bouncedRecipients'] : []));
                return [$make($type, $text($b['timestamp'] ?? ''), ['bounce_type' => $text($b['bounceType'] ?? '', 40), 'bounce_subtype' => $text($b['bounceSubType'] ?? '', 60), 'recipients' => $recipients], $text($b['feedbackId'] ?? ''))];
            case 'complaint':
                $c = is_array($payload['complaint'] ?? null) ? $payload['complaint'] : [];
                return [$make('complained', $text($c['timestamp'] ?? ''), ['feedback_type' => $text($c['complaintFeedbackType'] ?? '', 60), 'subtype' => $text($c['complaintSubType'] ?? '', 60)], $text($c['feedbackId'] ?? ''))];
            case 'reject':
                $r = is_array($payload['reject'] ?? null) ? $payload['reject'] : [];
                return [$make('rejected', $mailTime, ['reason' => $text($r['reason'] ?? '')])];
            case 'deliverydelay':
                $d = is_array($payload['deliveryDelay'] ?? null) ? $payload['deliveryDelay'] : [];
                return [$make('delayed', $text($d['timestamp'] ?? ''), ['delay_type' => $text($d['delayType'] ?? '', 60), 'expiration' => $text($d['expirationTime'] ?? '', 40)])];
            case 'renderingfailure':
                $f = is_array($payload['failure'] ?? null) ? $payload['failure'] : [];
                return [$make('rendering_failed', $mailTime, ['error' => $text($f['errorMessage'] ?? '', 500), 'template' => $text($f['templateName'] ?? '', 100)])];
            default:
                return [];
        }
    }

    private static function time(string $value): \DateTimeImmutable
    {
        try {
            return (new \DateTimeImmutable($value !== '' ? $value : 'now'))->setTimezone(new \DateTimeZone('UTC'));
        } catch (\Exception) {
            return new \DateTimeImmutable('now', new \DateTimeZone('UTC'));
        }
    }
}
