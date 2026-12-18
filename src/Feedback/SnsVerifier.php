<?php

declare(strict_types=1);

namespace Mailkern\Feedback;

/**
 * Verifies Amazon SNS message signatures (SignatureVersion 1 with SHA1 and 2 with SHA256). Copied from
 * HeySender (Delivery/Feedback/SnsVerifier, commit 8e7b90f); the certificate comes through SnsHttp instead of
 * a callable. The signing certificate must come from an sns.<region>.amazonaws.com HTTPS URL ending in .pem.
 * Anything that does not verify is refused before its content is looked at.
 *
 * Added here: regionOf() reads the region of a topic ARN and of a certificate URL, so the ingest service can
 * require a message's certificate to come from the topic's own region.
 */
final class SnsVerifier
{
    private const string HOST_PATTERN = '/^sns\.([a-z0-9-]+)\.amazonaws\.com(\.cn)?$/';

    public function __construct(private readonly SnsHttp $http)
    {
    }

    /** @param array<string, mixed> $message */
    public function verify(array $message): bool
    {
        $type = (string) ($message['Type'] ?? '');
        $version = (string) ($message['SignatureVersion'] ?? '');
        $signature = base64_decode((string) ($message['Signature'] ?? ''), true);
        $certUrl = self::certUrl($message);
        if ($signature === false || $signature === '' || !self::isAwsUrl($certUrl) || !str_ends_with((string) parse_url($certUrl, PHP_URL_PATH), '.pem')) {
            return false;
        }
        $fields = match ($type) {
            'Notification' => isset($message['Subject']) ? ['Message', 'MessageId', 'Subject', 'Timestamp', 'TopicArn', 'Type'] : ['Message', 'MessageId', 'Timestamp', 'TopicArn', 'Type'],
            'SubscriptionConfirmation', 'UnsubscribeConfirmation' => ['Message', 'MessageId', 'SubscribeURL', 'Timestamp', 'Token', 'TopicArn', 'Type'],
            default => null,
        };
        if ($fields === null) {
            return false;
        }
        $algorithm = match ($version) {
            '1' => OPENSSL_ALGO_SHA1,
            '2' => OPENSSL_ALGO_SHA256,
            default => null,
        };
        if ($algorithm === null) {
            return false;
        }
        $stringToSign = '';
        foreach ($fields as $field) {
            if (!array_key_exists($field, $message) || !is_scalar($message[$field])) {
                return false;
            }
            $stringToSign .= $field . "\n" . $message[$field] . "\n";
        }
        try {
            $pem = $this->http->certificate($certUrl);
        } catch (\Throwable) {
            return false;
        }
        $key = openssl_pkey_get_public($pem);
        if ($key === false) {
            return false;
        }
        return openssl_verify($stringToSign, $signature, $key, $algorithm) === 1;
    }

    /** @param array<string, mixed> $message */
    public static function certUrl(array $message): string
    {
        return (string) ($message['SigningCertURL'] ?? $message['SigningCertUrl'] ?? '');
    }

    public static function isAwsUrl(string $url): bool
    {
        $parts = parse_url($url);
        return is_array($parts)
            && ($parts['scheme'] ?? '') === 'https'
            && !isset($parts['user']) && !isset($parts['pass']) && !isset($parts['port'])
            && preg_match(self::HOST_PATTERN, strtolower((string) ($parts['host'] ?? ''))) === 1;
    }

    /** The region of an SNS URL (https://sns.<region>.amazonaws.com/…), or null. */
    public static function regionOfUrl(string $url): ?string
    {
        return self::isAwsUrl($url) && preg_match(self::HOST_PATTERN, strtolower((string) parse_url($url, PHP_URL_HOST)), $m) === 1 ? $m[1] : null;
    }

    /** The region of a topic ARN (arn:aws:sns:<region>:<account>:<name>), or null. */
    public static function regionOfTopic(string $topicArn): ?string
    {
        return preg_match('/^arn:aws[\w-]*:sns:([a-z0-9-]+):\d{12}:[\w-]+$/', $topicArn, $m) === 1 ? $m[1] : null;
    }
}
