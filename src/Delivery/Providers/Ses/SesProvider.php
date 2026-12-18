<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Providers\Ses;

use Mailkern\Delivery\Providers\ErrorCategory;
use Mailkern\Delivery\Providers\OutboundEmail;
use Mailkern\Delivery\Providers\ProviderException;
use Mailkern\Delivery\Providers\SendResult;
use Mailkern\Messages\RawMime;
use Mailkern\SesConnections\SesConnection;

/**
 * Amazon SES v2 in the tenant's own account, reached with the access key they created there. Adapted from
 * HeySender (Delivery/Providers/Ses/SesProvider) for slice 4: checking the key (STS), reading the account's
 * quota and sandbox state, and creating the feedback plumbing (configuration set, SNS topic, event
 * destination). Slice 5 adds the domain identities (create, describe, MAIL FROM). Slice 7 adds the send
 * itself (SendEmail with raw MIME, tagged with the message and tenant for the feedback of slice 8). Slice 8
 * adds the SNS subscription of the feedback topic to Mailkern's feedback endpoint.
 */
final class SesProvider
{
    /**
     * OPEN and CLICK are deliberately absent: subscribing to them makes SES inject its own pixel and
     * rewrite every link (unsubscribe links included).
     */
    public const array EVENT_TYPES = ['SEND', 'REJECT', 'BOUNCE', 'COMPLAINT', 'DELIVERY', 'DELIVERY_DELAY', 'RENDERING_FAILURE'];

    /** Every name Mailkern creates in a tenant's AWS account starts with this, so the IAM policy can be narrow. */
    public const string NAME_PREFIX = 'mailkern-';

    public const array REGIONS = ['us-east-1', 'us-east-2', 'us-west-1', 'us-west-2', 'ca-central-1', 'eu-west-1', 'eu-west-2', 'eu-west-3', 'eu-central-1', 'eu-central-2', 'eu-north-1', 'eu-south-1', 'ap-south-1', 'ap-southeast-1', 'ap-southeast-2', 'ap-northeast-1', 'ap-northeast-2', 'ap-northeast-3', 'sa-east-1', 'me-south-1', 'af-south-1', 'il-central-1'];

    public function __construct(private readonly SesClientFactory $clients)
    {
    }

    /** The configuration set of a connection: mailkern- and the last 12 characters of its id. */
    public static function configurationSetName(string $publicId): string
    {
        return self::NAME_PREFIX . self::suffix($publicId);
    }

    public static function topicName(string $publicId): string
    {
        return self::NAME_PREFIX . 'feedback-' . self::suffix($publicId);
    }

    /**
     * Proves the access key works and returns the AWS account it belongs to.
     *
     * @throws ProviderException Auth when AWS refused the key, Transient when AWS could not be reached
     */
    public function verify(SesConnection $connection): ?string
    {
        try {
            $identity = $this->clients->api($connection)->call(SesApi::STS, 'GetCallerIdentity');
        } catch (SesCallFailed $e) {
            throw new ProviderException(self::credentialsMessage($e), $e->connectionError ? ErrorCategory::Transient : ErrorCategory::Auth, $e);
        }
        $account = (string) ($identity['Account'] ?? '');
        return $account !== '' ? $account : null;
    }

    private static function credentialsMessage(SesCallFailed $e): string
    {
        return match (true) {
            $e->connectionError => 'AWS could not be reached. Try again in a minute.',
            $e->awsCode === 'InvalidClientTokenId' => 'AWS does not recognise that access key ID. Copy it again from the AWS console.',
            $e->awsCode === 'SignatureDoesNotMatch' => 'That secret access key does not match the key ID. AWS shows the secret only once, so create a new key if you no longer have it.',
            $e->awsCode === 'AccessDenied' => 'The key works, but the user it belongs to may not use SES. Attach the policy shown on the connection page and check again.',
            $e->awsCode === 'RegionDisabledException' => 'That AWS region is not enabled for the account. Enable it or pick another region.',
            $e->awsCode === 'ExpiredToken', $e->awsCode === 'ExpiredTokenException' => 'The key has expired. Create a new access key in the AWS console.',
            default => 'AWS returned ' . ($e->awsCode !== '' ? $e->awsCode : 'an error') . ' when checking the key.',
        };
    }

    /**
     * Quota, rate and sandbox state of the SES account in the connection's region.
     *
     * @return array{sandbox: bool, sending_enabled: bool, max_24h_send: ?int, sent_last_24h: ?int, max_send_rate: ?float}
     */
    public function readAccount(SesConnection $connection): array
    {
        try {
            $account = $this->clients->api($connection)->call(SesApi::SES, 'GetAccount');
        } catch (SesCallFailed $e) {
            $category = $e->connectionError ? ErrorCategory::Transient : ErrorCategory::Auth;
            $message = $e->connectionError
                ? 'AWS could not be reached. Try again in a minute.'
                : 'Could not read the SES account: ' . ($e->awsCode !== '' ? $e->awsCode : $e->getMessage()) . '. The key needs ses:GetAccount.';
            throw new ProviderException($message, $category, $e);
        }
        $quota = is_array($account['SendQuota'] ?? null) ? $account['SendQuota'] : [];
        return [
            'sandbox' => !(bool) ($account['ProductionAccessEnabled'] ?? false),
            'sending_enabled' => (bool) ($account['SendingEnabled'] ?? true),
            'max_24h_send' => isset($quota['Max24HourSend']) ? (int) $quota['Max24HourSend'] : null,
            'sent_last_24h' => isset($quota['SentLast24Hours']) ? (int) $quota['SentLast24Hours'] : null,
            'max_send_rate' => isset($quota['MaxSendRate']) ? (float) $quota['MaxSendRate'] : null,
        ];
    }

    /**
     * Creates what feedback needs in the tenant's account and returns the SNS topic's ARN: the
     * configuration set, the topic (unless the connection has one already) and the configuration set's
     * event destination to that topic. Each step accepts what already exists, so it can run again. The
     * HTTPS subscription of the topic to Mailkern is subscribeFeedback().
     *
     * @throws ProviderException Config when AWS refused a step, Transient when AWS could not be reached
     */
    public function configureFeedback(SesConnection $connection): string
    {
        $api = $this->clients->api($connection);
        $set = $connection->configurationSet;
        try {
            $api->call(SesApi::SES, 'CreateConfigurationSet', ['ConfigurationSetName' => $set]);
        } catch (SesCallFailed $e) {
            if ($e->awsCode !== 'AlreadyExistsException') {
                throw self::setupFailed('SES could not create the configuration set', $e);
            }
        }
        $topicArn = $connection->snsTopicArn;
        if ($topicArn === null || $topicArn === '') {
            try {
                // CreateTopic returns the existing topic's ARN when the name is taken by the same account.
                $topicArn = (string) ($api->call(SesApi::SNS, 'CreateTopic', ['Name' => self::topicName($connection->publicId)])['TopicArn'] ?? '');
            } catch (SesCallFailed $e) {
                throw self::setupFailed('SNS could not create the feedback topic', $e);
            }
            if ($topicArn === '') {
                throw new ProviderException('SNS created the feedback topic but returned no ARN. Check again in a minute.', ErrorCategory::Transient);
            }
        }
        $destination = [
            'ConfigurationSetName' => $set,
            'EventDestinationName' => 'mailkern',
            'EventDestination' => ['Enabled' => true, 'MatchingEventTypes' => self::EVENT_TYPES, 'SnsDestination' => ['TopicArn' => $topicArn]],
        ];
        try {
            $api->call(SesApi::SES, 'CreateConfigurationSetEventDestination', $destination);
        } catch (SesCallFailed $e) {
            if ($e->awsCode !== 'AlreadyExistsException') {
                throw self::setupFailed('SES could not attach the event destination', $e);
            }
            try {
                $api->call(SesApi::SES, 'UpdateConfigurationSetEventDestination', $destination);
            } catch (SesCallFailed $e) {
                throw self::setupFailed('SES could not update the event destination', $e);
            }
        }
        return $topicArn;
    }

    /**
     * Subscribes the connection's feedback topic to Mailkern's HTTPS endpoint for this connection (slice 8)
     * and returns the subscription's ARN. SNS then posts a SubscriptionConfirmation there, which the endpoint
     * verifies and confirms. Asking again for a subscription that waits for confirmation makes SNS send the
     * confirmation again.
     *
     * @throws ProviderException Config when AWS refused, Transient when AWS could not be reached
     */
    public function subscribeFeedback(SesConnection $connection, string $topicArn, string $endpoint): string
    {
        try {
            $answer = $this->clients->api($connection)->call(SesApi::SNS, 'Subscribe', [
                'TopicArn' => $topicArn,
                'Protocol' => 'https',
                'Endpoint' => $endpoint,
                'ReturnSubscriptionArn' => true,
            ]);
        } catch (SesCallFailed $e) {
            throw self::setupFailed('SNS could not subscribe Mailkern to the feedback topic', $e);
        }
        return mb_substr((string) ($answer['SubscriptionArn'] ?? 'pending confirmation'), 0, 256);
    }

    /**
     * Creates the domain as an SES identity with Easy DKIM (SES mints three 2048-bit keys and hands out
     * their tokens). An identity that already exists in the account counts as created: HeySender's
     * createIdentity does the same, so a domain added again, or checked after a lost answer, carries on.
     *
     * @throws ProviderException Config when SES refused, Transient when AWS could not be reached
     */
    public function createIdentity(SesConnection $connection, string $domain): void
    {
        try {
            $this->clients->api($connection)->call(SesApi::SES, 'CreateEmailIdentity', ['EmailIdentity' => $domain]);
        } catch (SesCallFailed $e) {
            if ($e->awsCode !== 'AlreadyExistsException') {
                throw self::identityFailed("SES could not create the identity for $domain", $e);
            }
        }
    }

    /**
     * What SES knows of a domain identity: its verification, the DKIM status and tokens, and the MAIL FROM
     * domain and its status. Statuses are lower-cased (self::status). Null when the identity does not exist
     * in the account (someone deleted it in the SES console): the next check creates it again.
     *
     * @return array{verification_status: string, dkim_status: string, dkim_tokens: list<string>, mail_from_domain: ?string, mail_from_status: ?string}|null
     */
    public function describeIdentity(SesConnection $connection, string $domain): ?array
    {
        try {
            $identity = $this->clients->api($connection)->call(SesApi::SES, 'GetEmailIdentity', ['EmailIdentity' => $domain]);
        } catch (SesCallFailed $e) {
            if ($e->awsCode === 'NotFoundException') {
                return null;
            }
            throw self::identityFailed("SES could not read the identity for $domain", $e);
        }
        $dkim = is_array($identity['DkimAttributes'] ?? null) ? $identity['DkimAttributes'] : [];
        $mailFrom = is_array($identity['MailFromAttributes'] ?? null) ? $identity['MailFromAttributes'] : [];
        $tokens = is_array($dkim['Tokens'] ?? null) ? array_values(array_filter(array_map('strval', $dkim['Tokens']), static fn (string $t): bool => preg_match('/^[a-z0-9]{8,64}$/', $t) === 1)) : [];
        $mailFromDomain = (string) ($mailFrom['MailFromDomain'] ?? '');
        return [
            'verification_status' => self::status((string) ($identity['VerificationStatus'] ?? '')),
            'dkim_status' => self::status((string) ($dkim['Status'] ?? '')),
            'dkim_tokens' => $tokens,
            'mail_from_domain' => $mailFromDomain !== '' ? strtolower($mailFromDomain) : null,
            'mail_from_status' => $mailFromDomain !== '' ? self::status((string) ($mailFrom['MailFromDomainStatus'] ?? '')) : null,
        ];
    }

    /**
     * Sets (or, with null, removes) the identity's custom MAIL FROM domain. Until SES finds its MX record it
     * keeps using its own MAIL FROM rather than refusing to send (BehaviorOnMxFailure USE_DEFAULT_VALUE), as
     * in HeySender.
     *
     * @throws ProviderException Config when SES refused, Transient when AWS could not be reached
     */
    public function setMailFrom(SesConnection $connection, string $domain, ?string $mailFromDomain): void
    {
        $args = ['EmailIdentity' => $domain, 'BehaviorOnMxFailure' => 'USE_DEFAULT_VALUE'];
        if ($mailFromDomain !== null) {
            $args['MailFromDomain'] = $mailFromDomain;
        }
        try {
            $this->clients->api($connection)->call(SesApi::SES, 'PutEmailIdentityMailFromAttributes', $args);
        } catch (SesCallFailed $e) {
            throw self::identityFailed("SES could not set the MAIL FROM domain of $domain", $e);
        }
    }

    /** SES's status words as Mailkern stores them (HeySender's SesProvider::status). */
    public static function status(string $status): string
    {
        return match (strtoupper($status)) {
            'SUCCESS' => 'success',
            'FAILED' => 'failed',
            'TEMPORARY_FAILURE' => 'temporary_failure',
            'NOT_STARTED' => 'not_started',
            default => 'pending',
        };
    }

    private static function identityFailed(string $what, SesCallFailed $e): ProviderException
    {
        if ($e->connectionError) {
            return new ProviderException('AWS could not be reached. Try again in a minute.', ErrorCategory::Transient, $e);
        }
        if (in_array($e->awsCode, ['TooManyRequestsException', 'ThrottlingException', 'Throttling'], true)) {
            return new ProviderException('SES is throttling requests. Mailkern tries again at the next check.', ErrorCategory::Transient, $e);
        }
        $detail = $e->awsCode !== '' ? $e->awsCode : 'an error';
        $hint = match (true) {
            in_array($e->awsCode, ['AccessDenied', 'AccessDeniedException'], true) => ' The key needs ses:CreateEmailIdentity, ses:GetEmailIdentity and ses:PutEmailIdentityMailFromAttributes (the policy shown on the connection page).',
            $e->awsCode === 'LimitExceededException' => ' The SES account has reached its limit of identities in this region.',
            default => '',
        };
        return new ProviderException("$what: $detail.$hint", ErrorCategory::Config, $e);
    }

    private static function setupFailed(string $what, SesCallFailed $e): ProviderException
    {
        if ($e->connectionError) {
            return new ProviderException('AWS could not be reached. Try again in a minute.', ErrorCategory::Transient, $e);
        }
        $detail = $e->awsCode !== '' ? $e->awsCode : 'an error';
        $hint = in_array($e->awsCode, ['AccessDenied', 'AccessDeniedException', 'AuthorizationError'], true)
            ? ' The key needs the SES and SNS permissions of the policy shown on the connection page.'
            : '';
        return new ProviderException("$what: $detail.$hint", ErrorCategory::Config, $e);
    }

    /**
     * Hands one recipient's message to SES (sesv2:SendEmail with the raw MIME), in the connection's configuration
     * set so its events reach the feedback topic. Tagged mk_msg and mk_tnt, plus the caller's own tags, so the
     * events can be matched to the message. Never throws: every outcome is a SendResult.
     */
    public function send(SesConnection $connection, OutboundEmail $email): SendResult
    {
        try {
            $api = $this->clients->api($connection);
        } catch (ProviderException $e) {
            return SendResult::failed($e->category, $e->getMessage(), $e->category->retryable() ? 60 : null);
        }
        $tags = [];
        foreach ($email->tags + ['mk_msg' => $email->messagePublicId, 'mk_tnt' => $email->tenantPublicId] as $name => $value) {
            $tags[] = ['Name' => self::tagValue((string) $name), 'Value' => self::tagValue((string) $value)];
        }
        $request = [
            'FromEmailAddress' => $email->fromEmail,
            'Destination' => ['ToAddresses' => [$email->toEmail]],
            // No signature by the domain's Mailkern keys (s=mailkern-*) reaches SES: SES rewrites Message-ID and
            // Date, which breaks it, and signs with Easy DKIM itself (#670). SES refuses two DKIM-Signature fields
            // (#664): of the rest, at most one, the RSA one, reaches it from any path.
            'Content' => ['Raw' => ['Data' => RawMime::oneDkimSignature($email->rawMime)]],
            'EmailTags' => $tags,
        ];
        if ($connection->configurationSet !== '') {
            $request['ConfigurationSetName'] = $connection->configurationSet;
        }
        try {
            $result = $api->call(SesApi::SES, 'SendEmail', $request);
        } catch (SesCallFailed $e) {
            return self::mapSendError($e);
        }
        $messageId = (string) ($result['MessageId'] ?? '');
        if ($messageId === '') {
            return SendResult::failed(ErrorCategory::Transient, 'SES accepted the call but returned no message id.', 30);
        }
        return SendResult::accepted($messageId);
    }

    /** SES allows letters, digits, _ - . @ in tag names and values, at most 255 characters. */
    public static function tagValue(string $value): string
    {
        return substr((string) preg_replace('/[^A-Za-z0-9_\-.@]/', '_', $value), 0, 255);
    }

    /** How a failed SendEmail call is treated: its category, how long to wait before a retry, and what to tell the tenant. */
    public static function mapSendError(SesCallFailed $e): SendResult
    {
        $code = $e->awsCode;
        $message = $e->getMessage();
        $requestId = $e->requestId;
        if ($e->connectionError) {
            $timedOut = $e->timedOut();
            return SendResult::failed($timedOut ? ErrorCategory::Timeout : ErrorCategory::Transient, $timedOut ? 'SES did not answer within the timeout.' : 'SES could not be reached.', $timedOut ? 900 : 30, $requestId);
        }
        return match ($code) {
            'TooManyRequestsException', 'ThrottlingException', 'Throttling' => SendResult::failed(ErrorCategory::Throttled, 'SES throttled the send rate: ' . $message, 5, $requestId),
            'LimitExceededException', 'SendingPausedException' => SendResult::failed(ErrorCategory::Quota, 'SES sending quota or pause: ' . $message, 900, $requestId),
            'MailFromDomainNotVerifiedException', 'AccountSuspendedException', 'NotFoundException' => SendResult::failed(ErrorCategory::Config, 'SES configuration problem: ' . $message, null, $requestId),
            'AccessDeniedException', 'AccessDenied', 'UnrecognizedClientException', 'InvalidClientTokenId', 'ExpiredTokenException' => SendResult::failed(ErrorCategory::Auth, 'SES refused the credentials: ' . $message, null, $requestId),
            'MessageRejected' => stripos($message, 'not verified') !== false
                ? SendResult::failed(ErrorCategory::Config, 'SES rejected the message because an address is not verified (sandbox or unverified sender): ' . $message, null, $requestId)
                : SendResult::failed(ErrorCategory::Permanent, 'SES rejected the message: ' . $message, null, $requestId),
            'BadRequestException' => stripos($message, 'address') !== false
                ? SendResult::failed(ErrorCategory::InvalidRecipient, 'SES rejected the address: ' . $message, null, $requestId)
                : SendResult::failed(ErrorCategory::Permanent, 'SES rejected the request: ' . $message, null, $requestId),
            default => $e->httpStatus >= 500
                ? SendResult::failed(ErrorCategory::Transient, 'SES returned a server error: ' . ($code !== '' ? $code : (string) $e->httpStatus), 60, $requestId)
                : SendResult::failed(ErrorCategory::Permanent, 'SES returned ' . ($code !== '' ? $code : 'an error') . ': ' . $message, null, $requestId),
        };
    }

    /**
     * The IAM policy the access key's user needs, shown on the connection page so it can be pasted into
     * the AWS console. Narrow on purpose: sending, reading the account and its identities, and only the
     * configuration sets and topics Mailkern names itself (mailkern-…).
     *
     * @return array<string, mixed>
     */
    public static function requiredPolicy(): array
    {
        return [
            'Version' => '2012-10-17',
            'Statement' => [
                ['Sid' => 'CheckTheKey', 'Effect' => 'Allow', 'Action' => ['sts:GetCallerIdentity'], 'Resource' => '*'],
                ['Sid' => 'Send', 'Effect' => 'Allow', 'Action' => ['ses:SendEmail', 'ses:SendRawEmail'], 'Resource' => '*'],
                ['Sid' => 'ReadAccountAndIdentities', 'Effect' => 'Allow', 'Action' => ['ses:GetAccount', 'ses:GetEmailIdentity', 'ses:ListEmailIdentities'], 'Resource' => '*'],
                ['Sid' => 'ManageIdentities', 'Effect' => 'Allow', 'Action' => ['ses:CreateEmailIdentity', 'ses:PutEmailIdentityMailFromAttributes'], 'Resource' => '*'],
                ['Sid' => 'Feedback', 'Effect' => 'Allow', 'Action' => ['ses:CreateConfigurationSet', 'ses:GetConfigurationSet', 'ses:CreateConfigurationSetEventDestination', 'ses:UpdateConfigurationSetEventDestination', 'ses:GetConfigurationSetEventDestinations'], 'Resource' => 'arn:aws:ses:*:*:configuration-set/mailkern-*'],
                ['Sid' => 'FeedbackTopic', 'Effect' => 'Allow', 'Action' => ['sns:CreateTopic', 'sns:Subscribe', 'sns:GetTopicAttributes'], 'Resource' => 'arn:aws:sns:*:*:mailkern-*'],
            ],
        ];
    }

    private static function suffix(string $publicId): string
    {
        return strtolower(substr((string) preg_replace('/[^A-Za-z0-9]/', '', $publicId), -12));
    }
}
