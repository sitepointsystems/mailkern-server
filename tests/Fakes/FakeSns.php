<?php

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\Feedback\SnsHttp;

/**
 * Amazon SNS as the feedback endpoint sees it, without the network: a signing key pair and self-signed
 * certificate made at test time (nothing secret sits in the repository), messages signed exactly as SNS
 * signs them (SignatureVersion 1, SHA1withRSA, or 2, SHA256withRSA), and the certificate served for SNS's
 * certificate URL of any region. Subscription confirmations are recorded instead of sent.
 *
 * The verifier under test is the real one: a message only verifies if the string to sign, the signature
 * and the certificate all agree.
 */
final class FakeSns implements SnsHttp
{
    private static ?\OpenSSLAsymmetricKey $key = null;
    private static string $certificate = '';

    /** @var list<string> */
    public array $certificateRequests = [];
    /** @var list<string> */
    public array $confirmed = [];
    public bool $failConfirmations = false;
    private int $sequence = 0;

    public function __construct()
    {
        if (self::$key === null) {
            $key = openssl_pkey_new(['private_key_bits' => 2048, 'private_key_type' => OPENSSL_KEYTYPE_RSA]);
            $csr = openssl_csr_new(['commonName' => 'sns.mailkern-test.example'], $key, ['digest_alg' => 'sha256']);
            $cert = openssl_csr_sign($csr, null, $key, 1, ['digest_alg' => 'sha256']);
            openssl_x509_export($cert, $pem);
            self::$key = $key;
            self::$certificate = $pem;
        }
    }

    public function certificate(string $url): string
    {
        $this->certificateRequests[] = $url;
        if (preg_match('#^https://sns\.[a-z0-9-]+\.amazonaws\.com/SimpleNotificationService-mailkern-test\.pem$#', $url) !== 1) {
            throw new \RuntimeException("The fake SNS serves no certificate at $url.");
        }
        return self::$certificate;
    }

    public function confirmSubscription(string $url): void
    {
        if ($this->failConfirmations) {
            throw new \RuntimeException('SNS answered 500 to the subscription confirmation.');
        }
        $this->confirmed[] = $url;
    }

    public static function certUrl(string $region = 'eu-west-1'): string
    {
        return "https://sns.$region.amazonaws.com/SimpleNotificationService-mailkern-test.pem";
    }

    public static function regionOf(string $topicArn): string
    {
        return explode(':', $topicArn)[3] ?? 'eu-west-1';
    }

    /**
     * A signed notification carrying an SES record.
     *
     * @param array<string, mixed> $sesRecord
     * @return array<string, mixed>
     */
    public function notification(string $topicArn, array $sesRecord, ?string $messageId = null, string $version = '1'): array
    {
        return $this->sign([
            'Type' => 'Notification',
            'MessageId' => $messageId ?? $this->nextId(),
            'TopicArn' => $topicArn,
            'Message' => json_encode($sesRecord, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES),
            'Timestamp' => '2026-12-03T12:00:00.000Z',
            'SignatureVersion' => $version,
            'SigningCertURL' => self::certUrl(self::regionOf($topicArn)),
            'UnsubscribeURL' => 'https://sns.' . self::regionOf($topicArn) . '.amazonaws.com/?Action=Unsubscribe&SubscriptionArn=' . $topicArn . ':sub',
        ]);
    }

    /** @return array<string, mixed> a signed SubscriptionConfirmation (or UnsubscribeConfirmation) */
    public function subscriptionConfirmation(string $topicArn, string $type = 'SubscriptionConfirmation', ?string $subscribeUrl = null): array
    {
        $region = self::regionOf($topicArn);
        return $this->sign([
            'Type' => $type,
            'MessageId' => $this->nextId(),
            'Token' => 'mailkern-test-confirmation-token-' . $this->sequence,
            'TopicArn' => $topicArn,
            'Message' => "You have chosen to subscribe to the topic $topicArn.",
            'SubscribeURL' => $subscribeUrl ?? "https://sns.$region.amazonaws.com/?Action=ConfirmSubscription&TopicArn=$topicArn&Token=mailkern-test-confirmation-token-" . $this->sequence,
            'Timestamp' => '2026-12-03T12:00:00.000Z',
            'SignatureVersion' => '1',
            'SigningCertURL' => self::certUrl($region),
        ]);
    }

    /**
     * Signs the message's fields as SNS does and sets Signature. Change a field afterwards to break it.
     *
     * @param array<string, mixed> $message
     * @return array<string, mixed>
     */
    public function sign(array $message): array
    {
        $fields = match ($message['Type']) {
            'Notification' => isset($message['Subject']) ? ['Message', 'MessageId', 'Subject', 'Timestamp', 'TopicArn', 'Type'] : ['Message', 'MessageId', 'Timestamp', 'TopicArn', 'Type'],
            default => ['Message', 'MessageId', 'SubscribeURL', 'Timestamp', 'Token', 'TopicArn', 'Type'],
        };
        $string = '';
        foreach ($fields as $field) {
            $string .= $field . "\n" . $message[$field] . "\n";
        }
        openssl_sign($string, $signature, self::$key, ($message['SignatureVersion'] ?? '1') === '2' ? OPENSSL_ALGO_SHA256 : OPENSSL_ALGO_SHA1);
        $message['Signature'] = base64_encode($signature);
        return $message;
    }

    /** @param array<string, mixed> $message */
    public static function body(array $message): string
    {
        return json_encode($message, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES);
    }

    /**
     * An SES event publishing record, as SES puts it inside the SNS message.
     *
     * @param string $type Send, Delivery, Bounce, Complaint, DeliveryDelay, Reject, RenderingFailure
     * @param array<string, mixed> $extra merged over the record
     * @return array<string, mixed>
     */
    public static function sesEvent(string $type, string $sesMessageId, ?string $mkMsg, string $to = 'reader@example.org', array $extra = []): array
    {
        $record = [
            'eventType' => $type,
            'mail' => [
                'timestamp' => '2026-12-03T12:00:00.000Z',
                'source' => 'news@news-published.example',
                'messageId' => $sesMessageId,
                'destination' => [$to],
                'tags' => $mkMsg === null ? [] : ['mk_msg' => [$mkMsg]],
            ],
        ];
        $record += match ($type) {
            'Delivery' => ['delivery' => ['timestamp' => '2026-12-03T12:00:02.000Z', 'processingTimeMillis' => 1200, 'recipients' => [$to], 'smtpResponse' => '250 2.6.0 Message received']],
            'Bounce' => ['bounce' => ['bounceType' => 'Permanent', 'bounceSubType' => 'General', 'bouncedRecipients' => [['emailAddress' => $to, 'action' => 'failed', 'status' => '5.1.1', 'diagnosticCode' => 'smtp; 550 5.1.1 user unknown']], 'timestamp' => '2026-12-03T12:00:03.000Z', 'feedbackId' => 'mailkern-test-bounce-' . $sesMessageId]],
            'Complaint' => ['complaint' => ['complainedRecipients' => [['emailAddress' => $to]], 'timestamp' => '2026-12-03T12:00:04.000Z', 'feedbackId' => 'mailkern-test-complaint-' . $sesMessageId, 'complaintFeedbackType' => 'abuse']],
            'DeliveryDelay' => ['deliveryDelay' => ['timestamp' => '2026-12-03T12:00:05.000Z', 'delayType' => 'MailboxFull', 'expirationTime' => '2026-12-04T12:00:00.000Z', 'delayedRecipients' => [['emailAddress' => $to]]]],
            'Reject' => ['reject' => ['reason' => 'Bad content']],
            'RenderingFailure' => ['failure' => ['errorMessage' => 'Attribute missing', 'templateName' => 'none']],
            default => [],
        };
        return array_replace_recursive($record, $extra);
    }

    /** A soft bounce record. @return array<string, mixed> */
    public static function softBounce(string $sesMessageId, ?string $mkMsg, string $to = 'reader@example.org'): array
    {
        return self::sesEvent('Bounce', $sesMessageId, $mkMsg, $to, ['bounce' => ['bounceType' => 'Transient', 'bounceSubType' => 'MailboxFull', 'bouncedRecipients' => [['emailAddress' => $to, 'action' => 'delayed', 'status' => '4.2.2', 'diagnosticCode' => 'smtp; 452 4.2.2 mailbox full']], 'feedbackId' => 'mailkern-test-soft-' . $sesMessageId]]);
    }

    private function nextId(): string
    {
        $this->sequence++;
        return sprintf('mailkern-test-%08d-0000-4000-8000-%012d', $this->sequence, random_int(0, 999999999999));
    }
}
