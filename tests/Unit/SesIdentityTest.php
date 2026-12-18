<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Delivery\Providers\ErrorCategory;
use Mailkern\Delivery\Providers\ProviderException;
use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Delivery\Providers\Ses\SesClientFactory;
use Mailkern\Delivery\Providers\Ses\SesProvider;
use Mailkern\SesConnections\SesConnection;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Tests\Fakes\RecordingSesClient;
use PHPUnit\Framework\TestCase;

/**
 * SesProvider's domain identities against recorded AWS answers (HeySender's createIdentity, describe and
 * setMailFrom): what is sent, what is read back, and how refusals are worded. No call leaves the process.
 */
final class SesIdentityTest extends TestCase
{
    private Encryptor $encryptor;
    private RecordingSesClient $aws;
    private SesProvider $provider;

    protected function setUp(): void
    {
        $this->encryptor = new Encryptor(random_bytes(32));
        $this->aws = new RecordingSesClient();
        $this->provider = new SesProvider(new SesClientFactory($this->encryptor, $this->aws));
    }

    protected function tearDown(): void
    {
        self::assertSame([], $this->aws->pending());
    }

    private function connection(): SesConnection
    {
        $publicId = 'conn_01KBZ6PQRSTVWXYZ0123456789';
        return SesConnection::fromRow([
            'id' => 1, 'public_id' => $publicId, 'tenant_id' => 1, 'name' => 'Production', 'region' => 'eu-west-1',
            'access_key_id' => 'AKIAIOSFODNN7EXAMPLE',
            'secret_access_key_encrypted' => $this->encryptor->encrypt('the-secret-access-key', SesClientFactory::secretContext($publicId)),
            'aws_account_id' => null, 'paused' => 0, 'state' => 'ready', 'state_reason' => '',
            'configuration_set' => SesProvider::configurationSetName($publicId), 'sns_topic_arn' => null, 'feedback_token' => str_repeat('a', 40),
            'feedback_configured_at' => null, 'feedback_error' => null, 'key_verified_at' => '2026-12-03 12:00:00.000', 'key_error' => null,
            'sandbox' => null, 'sending_enabled' => null, 'max_24h_send' => null, 'max_send_rate' => null, 'sent_last_24h' => null,
            'last_checked_at' => null, 'last_error' => null, 'version' => 1, 'created_at' => '2026-12-03 12:00:00.000', 'created_by_label' => 'test',
            'updated_at' => '2026-12-03 12:00:00.000', 'deleted_at' => null, 'deleted_by_label' => null,
        ]);
    }

    public function testCreatingAnIdentityThatExistsCountsAsCreated(): void
    {
        $this->aws->expect(SesApi::SES, 'CreateEmailIdentity', []);
        $this->aws->expect(SesApi::SES, 'CreateEmailIdentity', RecordingSesClient::error('AlreadyExistsException', 400, 'Identity example.com already exists.'));
        $this->provider->createIdentity($this->connection(), 'example.com');
        $this->provider->createIdentity($this->connection(), 'example.com');
        self::assertSame(['EmailIdentity' => 'example.com'], $this->aws->calls[0]['args']);
        self::assertSame(['AKIAIOSFODNN7EXAMPLE', 'the-secret-access-key', 'eu-west-1'], [$this->aws->calls[0]['key'], $this->aws->calls[0]['secret'], $this->aws->calls[0]['region']]);
    }

    public function testDescribeReadsTheDkimTokensAndStatuses(): void
    {
        $tokens = RecordingSesClient::dkimTokens('example.com');
        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', 'SUCCESS', null, 'Mail.Example.com', 'TEMPORARY_FAILURE'));
        self::assertSame([
            'verification_status' => 'success',
            'dkim_status' => 'success',
            'dkim_tokens' => $tokens,
            'mail_from_domain' => 'mail.example.com',
            'mail_from_status' => 'temporary_failure',
        ], $this->provider->describeIdentity($this->connection(), 'example.com'));

        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', 'NOT_STARTED', ['ok0123456789abcd', 'Bad Token!']));
        $read = $this->provider->describeIdentity($this->connection(), 'example.com');
        self::assertSame(['not_started', ['ok0123456789abcd'], null, null], [$read['dkim_status'], $read['dkim_tokens'], $read['mail_from_domain'], $read['mail_from_status']], 'A token that could not be a DNS label is dropped.');

        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::error('NotFoundException', 404));
        self::assertNull($this->provider->describeIdentity($this->connection(), 'example.com'), 'Deleted in the SES console.');
    }

    public function testMailFromIsSetWithTheDefaultBehaviourOnMxFailureAndRemovedWithNull(): void
    {
        $this->aws->expect(SesApi::SES, 'PutEmailIdentityMailFromAttributes', []);
        $this->aws->expect(SesApi::SES, 'PutEmailIdentityMailFromAttributes', []);
        $this->provider->setMailFrom($this->connection(), 'example.com', 'mail.example.com');
        $this->provider->setMailFrom($this->connection(), 'example.com', null);
        self::assertSame(['EmailIdentity' => 'example.com', 'BehaviorOnMxFailure' => 'USE_DEFAULT_VALUE', 'MailFromDomain' => 'mail.example.com'], $this->aws->calls[0]['args']);
        self::assertSame(['EmailIdentity' => 'example.com', 'BehaviorOnMxFailure' => 'USE_DEFAULT_VALUE'], $this->aws->calls[1]['args']);
    }

    public function testRefusalsSayWhatToDo(): void
    {
        $cases = [
            ['AccessDeniedException', 403, false, ErrorCategory::Config, 'ses:CreateEmailIdentity'],
            ['LimitExceededException', 400, false, ErrorCategory::Config, 'limit of identities'],
            ['TooManyRequestsException', 429, false, ErrorCategory::Transient, 'throttling'],
            ['', 0, true, ErrorCategory::Transient, 'could not be reached'],
            ['BadRequestException', 400, false, ErrorCategory::Config, 'BadRequestException'],
        ];
        foreach ($cases as [$code, $status, $network, $category, $words]) {
            $this->aws->expect(SesApi::SES, 'CreateEmailIdentity', RecordingSesClient::error($code, $status, 'refused', $network));
            try {
                $this->provider->createIdentity($this->connection(), 'example.com');
                self::fail("$code must be refused.");
            } catch (ProviderException $e) {
                self::assertSame($category, $e->category, $code);
                self::assertStringContainsString($words, $e->getMessage(), $code);
            }
        }
    }

    public function testSesStatusWordsAreStoredInLowerCase(): void
    {
        self::assertSame(['success', 'failed', 'temporary_failure', 'not_started', 'pending', 'pending'], array_map(SesProvider::status(...), ['SUCCESS', 'FAILED', 'TEMPORARY_FAILURE', 'NOT_STARTED', 'PENDING', 'whatever']));
    }

    public function testThePolicyCoversEveryIdentityCall(): void
    {
        $actions = array_merge(...array_column(SesProvider::requiredPolicy()['Statement'], 'Action'));
        foreach (['ses:CreateEmailIdentity', 'ses:GetEmailIdentity', 'ses:PutEmailIdentityMailFromAttributes'] as $action) {
            self::assertContains($action, $actions);
        }
    }
}
