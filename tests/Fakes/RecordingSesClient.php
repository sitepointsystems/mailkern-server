<?php

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Delivery\Providers\Ses\SesApiFactory;
use Mailkern\Delivery\Providers\Ses\SesCallFailed;

/**
 * AWS as tests see it: answers from recorded AWS responses (the shapes AWS documents for STS
 * GetCallerIdentity, SES v2 GetAccount, CreateConfigurationSet and CreateConfigurationSetEventDestination,
 * CreateEmailIdentity, GetEmailIdentity and PutEmailIdentityMailFromAttributes, SNS CreateTopic) and
 * records every call with the key and region it was signed with. No call leaves the process.
 *
 * Strict (the default): each call must be the next expected one, or the test fails. Scripted: calls
 * nobody expected get a plausible answer chosen by the key ID, for the browser proof and for tests that
 * only need a working account:
 *   a key ID starting AKIAREFUSED is refused (InvalidClientTokenId),
 *   one starting AKIANOSNS works but may not create SNS topics (AuthorizationError),
 *   one containing PROD has production access, any other is in the sandbox;
 *   a domain identity whose name contains "published" has DKIM SUCCESS and its MAIL FROM found, any
 *   other is PENDING (the DNS fake's scripted mode publishes the records of the same names);
 *   SendEmail to an address containing "rejected" is refused as an illegal address, any other is accepted.
 */
final class RecordingSesClient implements SesApi, SesApiFactory
{
    /** @var list<array{service: string, operation: string, outcome: array<string, mixed>|SesCallFailed|\Closure}> */
    private array $expected = [];
    /** @var list<array{service: string, operation: string, args: array<string, mixed>, key: string, secret: string, region: string}> */
    public array $calls = [];
    private string $key = '';
    private string $secret = '';
    private string $region = '';

    public function __construct(private readonly bool $scripted = false)
    {
    }

    public static function scripted(): self
    {
        return new self(true);
    }

    public function open(string $accessKeyId, #[\SensitiveParameter] string $secretAccessKey, string $region): SesApi
    {
        $this->key = $accessKeyId;
        $this->secret = $secretAccessKey;
        $this->region = $region;
        return $this;
    }

    /**
     * @param array<string, mixed>|SesCallFailed|\Closure(array<string, mixed>): (array<string, mixed>|SesCallFailed) $outcome
     *        a closure runs while AWS "answers", for tests of what happens meanwhile
     */
    public function expect(string $service, string $operation, array|SesCallFailed|\Closure $outcome): self
    {
        $this->expected[] = ['service' => $service, 'operation' => $operation, 'outcome' => $outcome];
        return $this;
    }

    /** The answers of a key that works: who it is, the account, and the feedback set-up. */
    public function expectWorkingKey(string $account = '444455556666', bool $sandbox = true, bool $feedback = true): self
    {
        $this->expect(SesApi::STS, 'GetCallerIdentity', self::callerIdentity($account));
        $this->expect(SesApi::SES, 'GetAccount', self::account($sandbox));
        if ($feedback) {
            $this->expectFeedbackSetUp($account);
        }
        return $this;
    }

    public function expectFeedbackSetUp(string $account = '444455556666', string $region = 'eu-west-1'): self
    {
        $this->expect(SesApi::SES, 'CreateConfigurationSet', []);
        $this->expect(SesApi::SNS, 'CreateTopic', ['TopicArn' => "arn:aws:sns:$region:$account:mailkern-feedback-test"]);
        $this->expect(SesApi::SES, 'CreateConfigurationSetEventDestination', []);
        return $this;
    }

    public function call(string $service, string $operation, array $args = []): array
    {
        $this->calls[] = ['service' => $service, 'operation' => $operation, 'args' => $args, 'key' => $this->key, 'secret' => $this->secret, 'region' => $this->region];
        $next = $this->expected === [] ? null : array_shift($this->expected);
        if ($next === null) {
            if (!$this->scripted) {
                throw new \LogicException("Unexpected AWS call $service:$operation.");
            }
            $outcome = $this->scriptedAnswer($service, $operation, $args);
        } else {
            if ($next['service'] !== $service || $next['operation'] !== $operation) {
                throw new \LogicException("Expected AWS call {$next['service']}:{$next['operation']}, got $service:$operation.");
            }
            $outcome = $next['outcome'] instanceof \Closure ? ($next['outcome'])($args) : $next['outcome'];
        }
        if ($outcome instanceof SesCallFailed) {
            throw $outcome;
        }
        return $outcome;
    }

    /** Expected calls that never came. @return list<string> */
    public function pending(): array
    {
        return array_map(static fn (array $e): string => $e['service'] . ':' . $e['operation'], $this->expected);
    }

    /** @return list<string> service:operation of every call so far */
    public function operations(): array
    {
        return array_map(static fn (array $c): string => $c['service'] . ':' . $c['operation'], $this->calls);
    }

    /** @return array<string, mixed> */
    public static function callerIdentity(string $account = '444455556666'): array
    {
        return ['Account' => $account, 'Arn' => "arn:aws:iam::$account:user/mailkern", 'UserId' => 'AIDATESTUSER'];
    }

    /** @return array<string, mixed> SES v2 GetAccount */
    public static function account(bool $sandbox = true, bool $sendingEnabled = true, int $max = 200, float $rate = 1.0, int $sent = 3): array
    {
        return [
            'ProductionAccessEnabled' => !$sandbox,
            'SendingEnabled' => $sendingEnabled,
            'EnforcementStatus' => 'HEALTHY',
            'SendQuota' => ['Max24HourSend' => $max, 'MaxSendRate' => $rate, 'SentLast24Hours' => $sent],
        ];
    }

    /** An SES message id of the shape SES returns, numbered. */
    public static function messageId(int $n): string
    {
        return sprintf('0102019a%08x-fake-ses-%06d-000000', $n, $n);
    }

    /** SES v2 SendEmail's answer. @return array<string, mixed> */
    public static function sent(int $n = 1): array
    {
        return ['MessageId' => self::messageId($n)];
    }

    public static function error(string $code, int $status = 400, string $message = 'error', bool $connection = false): SesCallFailed
    {
        return new SesCallFailed($code, $message, $status, $connection, 'req-' . ($code !== '' ? $code : 'net'));
    }

    /**
     * The three DKIM tokens SES would mint for a domain: deterministic here, 32 lower-case characters each,
     * so a test and the DNS fake agree on the records.
     *
     * @return list<string>
     */
    public static function dkimTokens(string $domain): array
    {
        return array_map(static fn (int $i): string => substr(hash('sha256', "$domain/$i"), 0, 32), [1, 2, 3]);
    }

    /**
     * SES v2 GetEmailIdentity of a domain identity.
     *
     * @param list<string>|null $tokens null for dkimTokens($domain)
     * @return array<string, mixed>
     */
    public static function identity(string $domain, string $dkimStatus = 'PENDING', ?array $tokens = null, ?string $mailFrom = null, string $mailFromStatus = 'PENDING'): array
    {
        $identity = [
            'IdentityType' => 'DOMAIN',
            'VerifiedForSendingStatus' => $dkimStatus === 'SUCCESS',
            'VerificationStatus' => $dkimStatus,
            'DkimAttributes' => ['SigningEnabled' => true, 'Status' => $dkimStatus, 'Tokens' => $tokens ?? self::dkimTokens($domain), 'SigningAttributesOrigin' => 'AWS_SES'],
            'MailFromAttributes' => ['MailFromDomain' => '', 'MailFromDomainStatus' => 'PENDING', 'BehaviorOnMxFailure' => 'USE_DEFAULT_VALUE'],
        ];
        if ($mailFrom !== null) {
            $identity['MailFromAttributes'] = ['MailFromDomain' => $mailFrom, 'MailFromDomainStatus' => $mailFromStatus, 'BehaviorOnMxFailure' => 'USE_DEFAULT_VALUE'];
        }
        return $identity;
    }

    /** The answers of a first check of a new domain: create, read, set its MAIL FROM. */
    public function expectNewIdentity(string $domain, string $dkimStatus = 'PENDING'): self
    {
        $this->expect(SesApi::SES, 'CreateEmailIdentity', ['IdentityType' => 'DOMAIN', 'VerifiedForSendingStatus' => false, 'DkimAttributes' => ['Status' => 'PENDING', 'Tokens' => self::dkimTokens($domain)]]);
        $this->expect(SesApi::SES, 'GetEmailIdentity', self::identity($domain, $dkimStatus));
        $this->expect(SesApi::SES, 'PutEmailIdentityMailFromAttributes', []);
        return $this;
    }

    /** @var array<string, string> MAIL FROM domains set through the scripted fake, by identity */
    private array $mailFrom = [];

    /**
     * @param array<string, mixed> $args
     * @return array<string, mixed>|SesCallFailed
     */
    private function scriptedAnswer(string $service, string $operation, array $args): array|SesCallFailed
    {
        $account = '444455556666';
        if (str_starts_with($this->key, 'AKIAREFUSED')) {
            return self::error('InvalidClientTokenId', 403, 'The security token included in the request is invalid.');
        }
        $identity = (string) ($args['EmailIdentity'] ?? '');
        // Domains with "published" in their name have their records in DNS (FakeDnsResolver::scripted) and
        // SES sees them: DKIM success and the MAIL FROM domain set and found.
        $published = str_contains($identity, 'published');
        return match ("$service:$operation") {
            'sesv2:CreateEmailIdentity' => ['IdentityType' => 'DOMAIN', 'VerifiedForSendingStatus' => $published, 'DkimAttributes' => ['Status' => 'PENDING', 'Tokens' => self::dkimTokens($identity)]],
            'sesv2:GetEmailIdentity' => $published
                ? self::identity($identity, 'SUCCESS', null, 'mail.' . $identity, 'SUCCESS')
                : self::identity($identity, 'PENDING', null, $this->mailFrom[$identity] ?? null),
            'sesv2:PutEmailIdentityMailFromAttributes' => $this->rememberMailFrom($identity, (string) ($args['MailFromDomain'] ?? '')),
            'sts:GetCallerIdentity' => self::callerIdentity($account),
            'sesv2:GetAccount' => str_contains($this->key, 'PROD') ? self::account(false, true, 50000, 14.0, 1234) : self::account(true, true, 200, 1.0, 3),
            'sns:CreateTopic' => str_starts_with($this->key, 'AKIANOSNS')
                ? self::error('AuthorizationError', 403, 'User is not authorized to perform: SNS:CreateTopic')
                : ['TopicArn' => "arn:aws:sns:{$this->region}:$account:" . (string) ($args['Name'] ?? 'mailkern-feedback')],
            'sesv2:CreateConfigurationSet', 'sesv2:CreateConfigurationSetEventDestination', 'sesv2:UpdateConfigurationSetEventDestination' => [],
            'sns:Subscribe' => ['SubscriptionArn' => (string) ($args['TopicArn'] ?? 'arn:aws:sns:eu-west-1:444455556666:mailkern-feedback') . ':mailkern-test-subscription'],
            'sesv2:SendEmail' => str_contains((string) ($args['Destination']['ToAddresses'][0] ?? ''), 'rejected')
                ? self::error('BadRequestException', 400, 'Illegal address')
                : ['MessageId' => self::messageId(count($this->calls))],
            default => self::error('UnknownOperationException', 400, "The fake does not know $service:$operation."),
        };
    }

    /** @return array<string, mixed> */
    private function rememberMailFrom(string $identity, string $mailFrom): array
    {
        if ($mailFrom === '') {
            unset($this->mailFrom[$identity]);
        } else {
            $this->mailFrom[$identity] = $mailFrom;
        }
        return [];
    }
}
