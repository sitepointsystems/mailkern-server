<?php

declare(strict_types=1);

namespace Mailkern\SesConnections;

use Mailkern\Kernel\Time;

/**
 * A tenant's Amazon SES account, reached with an access key from that account. The secret access key is
 * held here only as its ciphertext, and toApi() never shows it: only whether one is stored.
 */
final readonly class SesConnection
{
    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public string $name,
        public string $region,
        public ?string $accessKeyId,
        public ?string $secretAccessKeyEncrypted,
        public ?string $awsAccountId,
        public bool $paused,
        public string $state,
        public string $stateReason,
        public string $configurationSet,
        public ?string $snsTopicArn,
        public string $feedbackToken,
        public ?string $feedbackConfiguredAt,
        public ?string $feedbackError,
        public ?string $keyVerifiedAt,
        public ?string $keyError,
        public ?bool $sandbox,
        public ?bool $sendingEnabled,
        public ?int $max24hSend,
        public ?float $maxSendRate,
        public ?int $sentLast24h,
        public ?string $lastCheckedAt,
        public ?string $lastError,
        public int $version,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
        public ?string $deletedAt,
        public ?string $deletedByLabel,
        public ?string $pausedReason = null,
        public ?string $feedbackSubscriptionArn = null,
        public ?string $feedbackSubscribedAt = null,
        public ?string $feedbackConfirmedAt = null,
        public ?string $feedbackEndpoint = null,
    ) {
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
    {
        $string = static fn (string $k): ?string => ($row[$k] ?? null) === null ? null : (string) $row[$k];
        $int = static fn (string $k): ?int => $row[$k] === null ? null : (int) $row[$k];
        $bool = static fn (string $k): ?bool => $row[$k] === null ? null : (bool) $row[$k];
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (string) $row['name'],
            (string) $row['region'],
            $string('access_key_id'),
            $string('secret_access_key_encrypted'),
            $string('aws_account_id'),
            (bool) $row['paused'],
            (string) $row['state'],
            (string) $row['state_reason'],
            (string) $row['configuration_set'],
            $string('sns_topic_arn'),
            (string) $row['feedback_token'],
            $string('feedback_configured_at'),
            $string('feedback_error'),
            $string('key_verified_at'),
            $string('key_error'),
            $bool('sandbox'),
            $bool('sending_enabled'),
            $int('max_24h_send'),
            $row['max_send_rate'] === null ? null : (float) $row['max_send_rate'],
            $int('sent_last_24h'),
            $string('last_checked_at'),
            $string('last_error'),
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            $string('deleted_at'),
            $string('deleted_by_label'),
            $string('paused_reason'),
            $string('feedback_subscription_arn'),
            $string('feedback_subscribed_at'),
            $string('feedback_confirmed_at'),
            $string('feedback_endpoint'),
        );
    }

    /**
     * Where SNS delivery of the connection's feedback stands: not subscribed yet, waiting for SNS's
     * confirmation, or confirmed (Mailkern receives bounces and complaints).
     */
    public function feedbackSubscription(): string
    {
        return match (true) {
            $this->feedbackConfirmedAt !== null => 'confirmed',
            $this->feedbackSubscribedAt !== null => 'pending_confirmation',
            default => 'not_subscribed',
        };
    }

    public function isDeleted(): bool
    {
        return $this->deletedAt !== null;
    }

    public function hasKey(): bool
    {
        return $this->accessKeyId !== null && $this->secretAccessKeyEncrypted !== null;
    }

    /**
     * The state these stored facts lead to (ConnectionState::derive).
     *
     * @return array{state: string, reason: string}
     */
    public function derivedState(): array
    {
        return ConnectionState::derive(
            $this->paused,
            $this->hasKey(),
            $this->keyVerifiedAt !== null,
            $this->keyError,
            $this->sendingEnabled,
            $this->feedbackConfiguredAt !== null,
            $this->feedbackError,
            $this->sandbox,
            $this->region,
            $this->pausedReason,
        );
    }

    /**
     * Whether the feedback is subscribed to this installation (#785): true or false when both origins are known,
     * null otherwise. $here is this installation's origin (PUBLIC_URL), or null when it is not known.
     */
    public function feedbackEndpointHere(?string $here): ?bool
    {
        return $this->feedbackEndpoint === null || $here === null ? null : $this->feedbackEndpoint === self::origin($here);
    }

    /** The origin of a base URL as it is kept: scheme and host (and port), lowercased, without a path or a slash. */
    public static function origin(string $url): string
    {
        $parts = parse_url(trim($url));
        if (!is_array($parts) || !isset($parts['scheme'], $parts['host'])) {
            return mb_substr(rtrim(strtolower(trim($url)), '/'), 0, 255);
        }
        $origin = strtolower($parts['scheme']) . '://' . strtolower($parts['host']) . (isset($parts['port']) ? ':' . $parts['port'] : '');
        return mb_substr($origin, 0, 255);
    }

    /** @return array<string, mixed> */
    public function toApi(string $tenantPublicId, ?string $here = null): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'ses_connection',
            'tenant_id' => $tenantPublicId,
            'name' => $this->name,
            'region' => $this->region,
            'state' => $this->state,
            'state_reason' => $this->stateReason,
            'paused' => $this->paused,
            'paused_reason' => $this->pausedReason,
            'access_key_id' => $this->accessKeyId,
            'has_secret' => $this->secretAccessKeyEncrypted !== null,
            'aws_account_id' => $this->awsAccountId,
            'sandbox' => $this->sandbox,
            'sending_enabled' => $this->sendingEnabled,
            'quota' => ['max_24h_send' => $this->max24hSend, 'max_send_rate' => $this->maxSendRate, 'sent_last_24h' => $this->sentLast24h],
            'configuration_set' => $this->configurationSet,
            'sns_topic_arn' => $this->snsTopicArn,
            'feedback_configured_at' => Time::api($this->feedbackConfiguredAt),
            'feedback_subscription' => $this->feedbackSubscription(),
            'feedback_subscribed_at' => Time::api($this->feedbackSubscribedAt),
            'feedback_endpoint' => $this->feedbackEndpoint,
            'feedback_endpoint_here' => $this->feedbackEndpointHere($here),
            'feedback_confirmed_at' => Time::api($this->feedbackConfirmedAt),
            'key_verified_at' => Time::api($this->keyVerifiedAt),
            'last_checked_at' => Time::api($this->lastCheckedAt),
            'last_error' => $this->lastError,
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
            'deleted_at' => Time::api($this->deletedAt),
            'deleted_by' => $this->deletedByLabel,
        ];
    }
}
