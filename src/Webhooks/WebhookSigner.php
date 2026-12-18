<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

use Mailkern\Kernel\Json;

/**
 * Canonical webhook body and HMAC signature. The signature covers "<timestamp>.<raw body>" so a replayed body
 * with a new timestamp fails, and receivers reject timestamps outside a tolerance. During secret rotation the
 * header carries one v1 entry per live secret.
 *
 * Copied from HeySender (Integrations/Webhooks/WebhookSigner, commit 8e7b90f). Renames: tenant_id for
 * workspace_id in the body; the headers are Mailkern-Event-Id, Mailkern-Event-Type, Mailkern-Timestamp and
 * Mailkern-Signature, and the User-Agent is Mailkern-Webhooks/1.0.
 */
final class WebhookSigner
{
    public const string SIGNATURE_HEADER = 'Mailkern-Signature';
    public const string TIMESTAMP_HEADER = 'Mailkern-Timestamp';

    /**
     * @param array<string, mixed> $data
     * @return string raw JSON body, byte-for-byte what is sent
     */
    public static function body(string $eventId, string $eventType, string $createdAtAtom, string $tenantPublicId, array $data): string
    {
        return Json::encode([
            'id' => $eventId,
            'type' => $eventType,
            'version' => WebhookEvents::VERSION,
            'created_at' => $createdAtAtom,
            'tenant_id' => $tenantPublicId,
            'data' => $data,
        ]);
    }

    public static function sign(string $secret, int $timestamp, string $rawBody): string
    {
        return hash_hmac('sha256', $timestamp . '.' . $rawBody, $secret);
    }

    /**
     * Build the outgoing headers.
     *
     * @param list<string> $secrets current first, previous second during rotation overlap
     * @return array<string, string>
     */
    public static function headers(string $eventId, string $eventType, int $timestamp, string $rawBody, array $secrets): array
    {
        $entries = [];
        foreach ($secrets as $secret) {
            if ($secret !== '') {
                $entries[] = 'v1=' . self::sign($secret, $timestamp, $rawBody);
            }
        }
        return [
            'Content-Type' => 'application/json; charset=utf-8',
            'User-Agent' => 'Mailkern-Webhooks/1.0',
            'Mailkern-Event-Id' => $eventId,
            'Mailkern-Event-Type' => $eventType,
            self::TIMESTAMP_HEADER => (string) $timestamp,
            self::SIGNATURE_HEADER => implode(',', $entries),
        ];
    }

    /**
     * Receiver-side verification, as documented for customers. $header is the raw Mailkern-Signature value;
     * $timestamp the Mailkern-Timestamp value.
     */
    public static function verify(string $secret, string $timestamp, string $rawBody, string $header, int $toleranceSeconds = 300, ?int $now = null): bool
    {
        if (!ctype_digit($timestamp)) {
            return false;
        }
        $ts = (int) $timestamp;
        $now ??= time();
        if (abs($now - $ts) > $toleranceSeconds) {
            return false;
        }
        $expected = self::sign($secret, $ts, $rawBody);
        foreach (explode(',', $header) as $entry) {
            $entry = trim($entry);
            if (str_starts_with($entry, 'v1=') && hash_equals($expected, substr($entry, 3))) {
                return true;
            }
        }
        return false;
    }
}
