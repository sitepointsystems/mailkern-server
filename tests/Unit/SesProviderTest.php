<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Delivery\Providers\ErrorCategory;
use Mailkern\Delivery\Providers\ProviderException;
use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Delivery\Providers\Ses\SesClientFactory;
use Mailkern\Delivery\Providers\Ses\SesProvider;
use Mailkern\SesConnections\SesConnection;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Tests\Fakes\RecordingSesClient;
use PHPUnit\Framework\TestCase;

/**
 * SesProvider against recorded AWS answers: the key check, the account read, the feedback set-up and the
 * error mapping kept from HeySender for sends. No call leaves the process.
 */
final class SesProviderTest extends TestCase
{
    private Encryptor $encryptor;
    private RecordingSesClient $aws;
    private SesProvider $provider;
    private SesClientFactory $clients;

    protected function setUp(): void
    {
        $this->encryptor = new Encryptor(random_bytes(32));
        $this->aws = new RecordingSesClient();
        $this->clients = new SesClientFactory($this->encryptor, $this->aws);
        $this->provider = new SesProvider($this->clients);
    }

    private function connection(array $overrides = []): SesConnection
    {
        $publicId = $overrides['public_id'] ?? 'conn_01KBZ6PQRSTVWXYZ0123456789';
        $row = $overrides + [
            'id' => 1, 'public_id' => $publicId, 'tenant_id' => 1, 'name' => 'Production', 'region' => 'eu-west-1',
            'access_key_id' => 'AKIAIOSFODNN7EXAMPLE',
            'secret_access_key_encrypted' => $this->encryptor->encrypt('the-secret-access-key', SesClientFactory::secretContext($publicId)),
            'aws_account_id' => null, 'paused' => 0, 'state' => 'pending_credentials', 'state_reason' => '',
            'configuration_set' => SesProvider::configurationSetName($publicId), 'sns_topic_arn' => null, 'feedback_token' => str_repeat('a', 40),
            'feedback_configured_at' => null, 'feedback_error' => null, 'key_verified_at' => null, 'key_error' => null,
            'sandbox' => null, 'sending_enabled' => null, 'max_24h_send' => null, 'max_send_rate' => null, 'sent_last_24h' => null,
            'last_checked_at' => null, 'last_error' => null, 'version' => 1, 'created_at' => '2026-12-03 12:00:00.000', 'created_by_label' => 'test',
            'updated_at' => '2026-12-03 12:00:00.000', 'deleted_at' => null, 'deleted_by_label' => null,
        ];
        return SesConnection::fromRow($row);
    }

    public function testTheKeyCheckSignsWithTheDecryptedKeyInTheConnectionsRegion(): void
    {
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::callerIdentity('111122223333'));
        self::assertSame('111122223333', $this->provider->verify($this->connection(['region' => 'eu-central-1'])));
        self::assertSame(['AKIAIOSFODNN7EXAMPLE', 'the-secret-access-key', 'eu-central-1'], [$this->aws->calls[0]['key'], $this->aws->calls[0]['secret'], $this->aws->calls[0]['region']]);
    }

    public function testARefusedKeySaysWhyInPlainWords(): void
    {
        $cases = [
            ['InvalidClientTokenId', 403, false, ErrorCategory::Auth, 'does not recognise that access key ID'],
            ['SignatureDoesNotMatch', 403, false, ErrorCategory::Auth, 'does not match the key ID'],
            ['AccessDenied', 403, false, ErrorCategory::Auth, 'may not use SES'],
            ['ExpiredToken', 403, false, ErrorCategory::Auth, 'has expired'],
            ['', 0, true, ErrorCategory::Transient, 'could not be reached'],
            ['SomethingNew', 400, false, ErrorCategory::Auth, 'AWS returned SomethingNew'],
        ];
        foreach ($cases as [$code, $status, $network, $category, $words]) {
            $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::error($code, $status, 'from AWS', $network));
            try {
                $this->provider->verify($this->connection());
                self::fail("$code must be refused");
            } catch (ProviderException $e) {
                self::assertSame($category, $e->category, $code);
                self::assertStringContainsString($words, $e->getMessage(), $code);
            }
        }
    }

    public function testTheAccountReadGivesQuotaRateAndSandbox(): void
    {
        $this->aws->expect(SesApi::SES, 'GetAccount', RecordingSesClient::account(false, true, 50000, 14.0, 10));
        self::assertSame(['sandbox' => false, 'sending_enabled' => true, 'max_24h_send' => 50000, 'sent_last_24h' => 10, 'max_send_rate' => 14.0], $this->provider->readAccount($this->connection()));
        $this->aws->expect(SesApi::SES, 'GetAccount', []);
        self::assertSame(['sandbox' => true, 'sending_enabled' => true, 'max_24h_send' => null, 'sent_last_24h' => null, 'max_send_rate' => null], $this->provider->readAccount($this->connection()), 'An answer without fields is read as sandbox, never as production.');
    }

    public function testTheFeedbackSetUpCreatesTheSetTheTopicAndTheDestinationAndCanRunAgain(): void
    {
        $connection = $this->connection();
        $this->aws->expectFeedbackSetUp();
        $arn = $this->provider->configureFeedback($connection);
        self::assertSame('arn:aws:sns:eu-west-1:444455556666:mailkern-feedback-test', $arn);
        $byName = array_column($this->aws->calls, 'args', 'operation');
        self::assertSame(['ConfigurationSetName' => 'mailkern-yz0123456789'], $byName['CreateConfigurationSet'], 'mailkern- and the last 12 characters of the id');
        self::assertSame(['Name' => 'mailkern-feedback-yz0123456789'], $byName['CreateTopic']);
        self::assertSame('mailkern', $byName['CreateConfigurationSetEventDestination']['EventDestinationName']);
        self::assertSame(['TopicArn' => $arn], $byName['CreateConfigurationSetEventDestination']['EventDestination']['SnsDestination']);
        self::assertSame(SesProvider::EVENT_TYPES, $byName['CreateConfigurationSetEventDestination']['EventDestination']['MatchingEventTypes']);
        self::assertNotContains('OPEN', SesProvider::EVENT_TYPES, 'SES would rewrite links and add its own pixel.');
        self::assertNotContains('CLICK', SesProvider::EVENT_TYPES);

        // Everything exists already and the topic is known: no new topic, the destination is updated.
        $this->aws->calls = [];
        $this->aws->expect(SesApi::SES, 'CreateConfigurationSet', RecordingSesClient::error('AlreadyExistsException'));
        $this->aws->expect(SesApi::SES, 'CreateConfigurationSetEventDestination', RecordingSesClient::error('AlreadyExistsException'));
        $this->aws->expect(SesApi::SES, 'UpdateConfigurationSetEventDestination', []);
        self::assertSame($arn, $this->provider->configureFeedback($this->connection(['sns_topic_arn' => $arn])));
        self::assertSame(['sesv2:CreateConfigurationSet', 'sesv2:CreateConfigurationSetEventDestination', 'sesv2:UpdateConfigurationSetEventDestination'], $this->aws->operations());
    }

    /**
     * From HeySender: open and click events need SES's own tracking (its pixel and rewritten links), which
     * Mailkern never turns on. The destination never asks for them, no call sets tracking options, and an
     * open or click record that arrives anyway produces no event.
     */
    public function testSesEventDestinationNeverEnablesSesOwnTracking(): void
    {
        $this->aws->expectFeedbackSetUp();
        $this->provider->configureFeedback($this->connection());
        foreach ($this->aws->calls as $call) {
            self::assertStringNotContainsStringIgnoringCase('tracking', $call['operation']);
            self::assertArrayNotHasKey('TrackingOptions', $call['args']);
            foreach ((array) ($call['args']['EventDestination']['MatchingEventTypes'] ?? []) as $type) {
                self::assertNotContains($type, ['OPEN', 'CLICK'], $call['operation']);
            }
        }
        $normalizer = new \Mailkern\Feedback\SesEventNormalizer();
        self::assertSame([], $normalizer->normalize(['eventType' => 'Open', 'mail' => ['messageId' => 'mailkern-test'], 'open' => []]));
        self::assertSame([], $normalizer->normalize(['eventType' => 'Click', 'mail' => ['messageId' => 'mailkern-test'], 'click' => ['link' => 'https://example.org']]));
    }

    public function testTheSubscriptionAsksSnsToPostToTheFeedbackEndpointOverHttps(): void
    {
        $topic = 'arn:aws:sns:eu-west-1:444455556666:mailkern-feedback-test';
        $this->aws->expect(SesApi::SNS, 'Subscribe', ['SubscriptionArn' => 'pending confirmation']);
        self::assertSame('pending confirmation', $this->provider->subscribeFeedback($this->connection(), $topic, 'https://mail.example.com/v1/feedback/ses/' . str_repeat('a', 40)));
        self::assertSame(['TopicArn' => $topic, 'Protocol' => 'https', 'Endpoint' => 'https://mail.example.com/v1/feedback/ses/' . str_repeat('a', 40), 'ReturnSubscriptionArn' => true], $this->aws->calls[0]['args']);

        $this->aws->expect(SesApi::SNS, 'Subscribe', RecordingSesClient::error('AuthorizationErrorException', 403, 'not authorized to perform: SNS:Subscribe'));
        try {
            $this->provider->subscribeFeedback($this->connection(), $topic, 'https://mail.example.com/v1/feedback/ses/x');
            self::fail('Expected a ProviderException.');
        } catch (ProviderException $e) {
            self::assertStringContainsString('SNS could not subscribe Mailkern', $e->getMessage());
        }
    }

    public function testAFeedbackStepAwsRefusesNamesTheMissingPermission(): void
    {
        $this->aws->expect(SesApi::SES, 'CreateConfigurationSet', []);
        $this->aws->expect(SesApi::SNS, 'CreateTopic', RecordingSesClient::error('AuthorizationError', 403, 'not authorized to perform SNS:CreateTopic'));
        try {
            $this->provider->configureFeedback($this->connection());
            self::fail('A refused topic must be reported.');
        } catch (ProviderException $e) {
            self::assertSame(ErrorCategory::Config, $e->category);
            self::assertStringContainsString('SNS could not create the feedback topic: AuthorizationError', $e->getMessage());
            self::assertStringContainsString('policy', $e->getMessage());
        }
    }

    /**
     * #664: SES refused the first live send from the mail server, "Duplicate header 'DKIM-Signature'": the message
     * carried an Ed25519 and an RSA signature. #670: Gmail then showed our own signature as dkim=fail, because SES
     * rewrites Message-ID and Date after it; SES's Easy DKIM signature is the aligned one. So no signature by the
     * domain's Mailkern keys (s=mailkern-*) reaches SES, anyone else's stays, at most one DKIM-Signature reaches
     * SES, and the rest of the bytes are unchanged.
     */
    public function testSesNeverGetsAMailkernOrASecondDkimSignature(): void
    {
        $aws = new RecordingSesClient(true);
        $provider = new SesProvider(new SesClientFactory($this->encryptor, $aws));
        $ed = "DKIM-Signature: v=1;\r\n\ta=ed25519-sha256;\r\n\td=mail.example.com;\r\n\ts=mailkern-202612e;\r\n\tbh=AAAA;\r\n\tb=BBBB\r\n";
        $rsa = "DKIM-Signature: v=1;\r\n\ta=rsa-sha256;\r\n\td=mail.example.com;\r\n\ts=mailkern-202612r;\r\n\tbh=AAAA;\r\n\tb=CCCC\r\n";
        $theirs = "DKIM-Signature: v=1; a=rsa-sha256; d=mail.example.com; s=customer1; bh=AAAA; b=DDDD\r\n";
        $rest = "Received: by mail.example.com (Mailkern) with ESMTPSA id tr_X;\r\n\tWed, 09 Dec 2026 04:34:00 +0000\r\n"
            . "From: one@mail.example.com\r\nTo: friend@example.net\r\nSubject: hi\r\n\r\nHello.\r\nDKIM-Signature: in the body stays\r\n";
        $email = fn (string $mime) => new \Mailkern\Delivery\Providers\OutboundEmail('msg_1', 'tnt_1', 'one@mail.example.com', 'friend@example.net', $mime);
        self::assertTrue($provider->send($this->connection(), $email($ed . $rsa . $rest))->accepted);
        self::assertTrue($provider->send($this->connection(), $email($ed . $theirs . $rsa . $rest))->accepted);
        self::assertSame($rest, (string) $aws->calls[0]['args']['Content']['Raw']['Data'], 'no Mailkern signature, everything else as it was');
        $sent = (string) $aws->calls[1]['args']['Content']['Raw']['Data'];
        self::assertSame($theirs . $rest, $sent, 'the customer\'s own signature stays');
        [$head] = explode("\r\n\r\n", $sent, 2);
        self::assertSame(1, preg_match_all('/^DKIM-Signature:/mi', $head));
    }

    public function testEverySendErrorMapsToItsCategory(): void
    {
        // From HeySender's DeliverySesConnectionTest: the mapping slice 7's dispatcher will act on.
        $cases = [
            [RecordingSesClient::error('TooManyRequestsException', 429, 'Maximum sending rate exceeded.'), ErrorCategory::Throttled, 5],
            [RecordingSesClient::error('LimitExceededException', 400, 'Daily message quota exceeded.'), ErrorCategory::Quota, 900],
            [RecordingSesClient::error('SendingPausedException', 400, 'Sending is paused for this account.'), ErrorCategory::Quota, 900],
            [RecordingSesClient::error('MessageRejected', 400, 'Email address is not verified. The following identities failed the check in region EU-WEST-1: r@example.org'), ErrorCategory::Config, null],
            [RecordingSesClient::error('MessageRejected', 400, 'Message contains a virus.'), ErrorCategory::Permanent, null],
            [RecordingSesClient::error('MailFromDomainNotVerifiedException', 400, 'MAIL FROM domain not verified'), ErrorCategory::Config, null],
            [RecordingSesClient::error('AccountSuspendedException', 400, 'suspended'), ErrorCategory::Config, null],
            [RecordingSesClient::error('AccessDeniedException', 403, 'not authorized to perform ses:SendEmail'), ErrorCategory::Auth, null],
            [RecordingSesClient::error('ExpiredTokenException', 403, 'token expired'), ErrorCategory::Auth, null],
            [RecordingSesClient::error('InvalidClientTokenId', 403, 'The security token included in the request is invalid'), ErrorCategory::Auth, null],
            [RecordingSesClient::error('BadRequestException', 400, 'Missing final @domain in address'), ErrorCategory::InvalidRecipient, null],
            [RecordingSesClient::error('BadRequestException', 400, 'Invalid tag'), ErrorCategory::Permanent, null],
            [RecordingSesClient::error('InternalFailure', 500, 'oops'), ErrorCategory::Transient, 60],
            [RecordingSesClient::error('', 0, 'cURL error 28: Operation timed out after 10001 milliseconds', true), ErrorCategory::Timeout, 900],
            [RecordingSesClient::error('', 0, 'cURL error 6: Could not resolve host', true), ErrorCategory::Transient, 30],
        ];
        foreach ($cases as [$error, $category, $retryAfter]) {
            $result = SesProvider::mapSendError($error);
            self::assertFalse($result->accepted);
            self::assertSame($category, $result->errorCategory, $error->awsCode . ' ' . $error->getMessage());
            self::assertSame($retryAfter, $result->retryAfterSeconds, $error->awsCode);
            self::assertSame($category->retryable(), $result->retryable());
        }
        self::assertStringContainsString('refused the credentials', SesProvider::mapSendError(RecordingSesClient::error('InvalidClientTokenId', 403, 'invalid'))->diagnostic);
    }

    public function testThePolicyNamesOnlyWhatMailkernUsesAndItsOwnResources(): void
    {
        $actions = [];
        foreach (SesProvider::requiredPolicy()['Statement'] as $statement) {
            $actions = array_merge($actions, $statement['Action']);
            if (in_array($statement['Sid'], ['Feedback', 'FeedbackTopic'], true)) {
                self::assertStringEndsWith(':mailkern-*', str_replace('configuration-set/', ':', $statement['Resource']), $statement['Sid']);
            }
        }
        self::assertSame([], array_values(array_filter($actions, static fn (string $a): bool => !preg_match('/^(ses|sns|sts):[A-Za-z]+$/', $a))));
        self::assertNotContains('ses:*', $actions);
        self::assertStringStartsWith(SesProvider::NAME_PREFIX, SesProvider::configurationSetName('conn_01KBZ6PQRSTVWXYZ0123456789'));
        self::assertStringStartsWith(SesProvider::NAME_PREFIX, SesProvider::topicName('conn_01KBZ6PQRSTVWXYZ0123456789'));
        self::assertMatchesRegularExpression('/^[a-z0-9-]{1,64}$/', SesProvider::configurationSetName('conn_01KBZ6PQRSTVWXYZ0123456789'), 'SES accepts the name.');
    }

    public function testTheSecretIsBoundToItsConnectionsId(): void
    {
        $sealed = $this->encryptor->encrypt('the-secret-access-key', SesClientFactory::secretContext('conn_A'));
        self::assertSame('the-secret-access-key', $this->encryptor->decrypt($sealed, SesClientFactory::secretContext('conn_A')));
        self::assertStringNotContainsString('the-secret-access-key', $sealed);
        $this->expectException(CryptoException::class);
        $this->encryptor->decrypt($sealed, SesClientFactory::secretContext('conn_B'));
    }

    public function testAnotherMasterKeyCannotReadTheSecret(): void
    {
        $sealed = $this->encryptor->encrypt('the-secret-access-key', 'ses-key:conn_A');
        $this->expectException(CryptoException::class);
        (new Encryptor(random_bytes(32)))->decrypt($sealed, 'ses-key:conn_A');
    }
}
