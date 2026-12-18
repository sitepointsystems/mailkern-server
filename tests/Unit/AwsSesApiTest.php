<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Aws\CommandInterface;
use Aws\Exception\AwsException;
use Aws\Result;
use GuzzleHttp\Promise\Create;
use GuzzleHttp\Promise\PromiseInterface;
use GuzzleHttp\Psr7\Response;
use Mailkern\Delivery\Providers\ErrorCategory;
use Mailkern\Delivery\Providers\OutboundEmail;
use Mailkern\Delivery\Providers\ProviderException;
use Mailkern\Delivery\Providers\Ses\AwsSesApi;
use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Delivery\Providers\Ses\SesApiFactory;
use Mailkern\Delivery\Providers\Ses\SesCallFailed;
use Mailkern\Delivery\Providers\Ses\SesClientFactory;
use Mailkern\Delivery\Providers\Ses\SesProvider;
use Mailkern\SesConnections\SesConnection;
use Mailkern\Shared\Crypto\Encryptor;
use PHPUnit\Framework\TestCase;
use Psr\Http\Message\RequestInterface;

/**
 * The real AWS adapter on the AWS SDK, with the SDK's last handler answering in-process instead of AWS.
 * Everything before it is the SDK's own: the API models check each argument SesProvider sends (a wrong
 * name or shape fails here, as it would against AWS), the endpoint is chosen and the request is signed.
 * No request leaves the process.
 */
final class AwsSesApiTest extends TestCase
{
    private const string KEY = 'AKIAIOSFODNN7EXAMPLE';
    private const string SECRET = 'the-secret-access-key-0001';
    private const string ID = 'conn_01KBZ6PQRSTVWXYZ0123456789';

    /** @var list<array{service: string, operation: string, params: array<string, mixed>, request: RequestInterface}> */
    private array $sent = [];

    /** @var array<string, \Closure(CommandInterface): (array<string, mixed>|AwsException)> */
    private array $answers = [];

    /** An SDK handler for one service: records the signed request and answers from $this->answers. */
    private function handler(string $service): callable
    {
        return function (CommandInterface $command, RequestInterface $request) use ($service): PromiseInterface {
            $this->sent[] = ['service' => $service, 'operation' => $command->getName(), 'params' => $command->toArray(), 'request' => $request];
            $answer = isset($this->answers[$command->getName()]) ? ($this->answers[$command->getName()])($command) : [];
            if ($answer instanceof AwsException) {
                return Create::rejectionFor($answer);
            }
            return Create::promiseFor(new Result($answer + ['@metadata' => ['statusCode' => 200, 'headers' => []]]));
        };
    }

    private function api(string $region = 'eu-west-1'): AwsSesApi
    {
        return new AwsSesApi(self::KEY, self::SECRET, $region, [
            SesApi::STS => $this->handler(SesApi::STS),
            SesApi::SES => $this->handler(SesApi::SES),
            SesApi::SNS => $this->handler(SesApi::SNS),
        ]);
    }

    public function testTheProvidersCallsAreValidForTheSdkAndSignedWithTheTenantsKeyInItsRegion(): void
    {
        $this->answers = [
            'GetCallerIdentity' => static fn (): array => ['Account' => '444455556666', 'Arn' => 'arn:aws:iam::444455556666:user/mailkern', 'UserId' => 'AIDATEST'],
            'GetAccount' => static fn (): array => ['ProductionAccessEnabled' => false, 'SendingEnabled' => true, 'EnforcementStatus' => 'HEALTHY', 'SendQuota' => ['Max24HourSend' => 200.0, 'MaxSendRate' => 1.0, 'SentLast24Hours' => 3.0]],
            'CreateTopic' => static fn (CommandInterface $c): array => ['TopicArn' => 'arn:aws:sns:eu-west-1:444455556666:' . $c['Name']],
        ];
        $encryptor = new Encryptor(random_bytes(32));
        $api = $this->api();
        $factory = new class ($api) implements SesApiFactory {
            public function __construct(private readonly SesApi $api)
            {
            }

            public function open(string $accessKeyId, #[\SensitiveParameter] string $secretAccessKey, string $region): SesApi
            {
                return $this->api;
            }
        };
        $provider = new SesProvider(new SesClientFactory($encryptor, $factory));
        $connection = $this->connection($encryptor);

        self::assertSame('444455556666', $provider->verify($connection));
        $account = $provider->readAccount($connection);
        self::assertSame([true, true, 200, 1.0, 3], [$account['sandbox'], $account['sending_enabled'], $account['max_24h_send'], $account['max_send_rate'], $account['sent_last_24h']]);
        self::assertSame('arn:aws:sns:eu-west-1:444455556666:mailkern-feedback-yz0123456789', $provider->configureFeedback($connection));

        self::assertSame(['sts:GetCallerIdentity', 'sesv2:GetAccount', 'sesv2:CreateConfigurationSet', 'sns:CreateTopic', 'sesv2:CreateConfigurationSetEventDestination'], array_map(static fn (array $s): string => $s['service'] . ':' . $s['operation'], $this->sent));
        foreach ($this->sent as $s) {
            $request = $s['request'];
            $where = "{$s['service']}:{$s['operation']}";
            self::assertSame('https', $request->getUri()->getScheme(), $where);
            self::assertStringEndsWith('.amazonaws.com', $request->getUri()->getHost(), $where);
            self::assertMatchesRegularExpression('#^AWS4-HMAC-SHA256 Credential=' . self::KEY . '/\d{8}/eu-west-1/#', $request->getHeaderLine('Authorization'), $where);
            $wire = $request->getUri() . "\n" . implode("\n", array_map(static fn (array $v): string => implode(',', $v), $request->getHeaders())) . "\n" . $request->getBody();
            self::assertStringNotContainsString(self::SECRET, $wire, "$where: the secret signs the request and is never in it.");
        }
        self::assertSame('email.eu-west-1.amazonaws.com', $this->sent[1]['request']->getUri()->getHost());
        self::assertSame('sns.eu-west-1.amazonaws.com', $this->sent[3]['request']->getUri()->getHost());
        $destination = $this->sent[4]['params'];
        self::assertSame(['mailkern-yz0123456789', 'mailkern'], [$destination['ConfigurationSetName'], $destination['EventDestinationName']]);
        self::assertSame('arn:aws:sns:eu-west-1:444455556666:mailkern-feedback-yz0123456789', $destination['EventDestination']['SnsDestination']['TopicArn']);
    }

    /** The send: the SDK's model accepts the request, base64-encodes the raw MIME on the wire, and the tags reach SES. */
    public function testSendEmailIsValidForTheSdkAndCarriesTheRawMimeAndTags(): void
    {
        $this->answers = ['SendEmail' => static fn (): array => ['MessageId' => '0102019a-ses-message-id']];
        $encryptor = new Encryptor(random_bytes(32));
        $api = $this->api();
        $provider = new SesProvider(new SesClientFactory($encryptor, new class ($api) implements SesApiFactory {
            public function __construct(private readonly SesApi $api)
            {
            }

            public function open(string $accessKeyId, #[\SensitiveParameter] string $secretAccessKey, string $region): SesApi
            {
                return $this->api;
            }
        }));
        $raw = "From: news@example.com\r\nTo: reader@example.org\r\nSubject: Hej\r\n\r\nRødgrød\r\n";
        $result = $provider->send($this->connection($encryptor), new OutboundEmail('msg_01KBZ6PQRSTVWXYZ0123456789', 'tnt_01KBZ6PQRSTVWXYZ0123456789', 'news@example.com', 'reader@example.org', $raw, ['campaign' => 'welcome']));

        self::assertTrue($result->accepted);
        self::assertSame('0102019a-ses-message-id', $result->providerMessageId);
        self::assertSame(['sesv2:SendEmail'], array_map(static fn (array $s): string => $s['service'] . ':' . $s['operation'], $this->sent));
        $params = $this->sent[0]['params'];
        self::assertSame('news@example.com', $params['FromEmailAddress']);
        self::assertSame(['reader@example.org'], $params['Destination']['ToAddresses']);
        self::assertSame('mailkern-yz0123456789', $params['ConfigurationSetName']);
        self::assertSame([['Name' => 'campaign', 'Value' => 'welcome'], ['Name' => 'mk_msg', 'Value' => 'msg_01KBZ6PQRSTVWXYZ0123456789'], ['Name' => 'mk_tnt', 'Value' => 'tnt_01KBZ6PQRSTVWXYZ0123456789']], $params['EmailTags']);
        $wire = json_decode((string) $this->sent[0]['request']->getBody(), true);
        self::assertSame(base64_encode($raw), $wire['Content']['Raw']['Data'], 'SES v2 takes the raw message base64-encoded; the SDK encodes it.');
        self::assertSame('email.eu-west-1.amazonaws.com', $this->sent[0]['request']->getUri()->getHost());
    }

    public function testAnswersComeBackWithoutTheSdksMetadata(): void
    {
        $this->answers = ['GetCallerIdentity' => static fn (): array => ['Account' => '111122223333', 'Arn' => 'arn', 'UserId' => 'u']];
        self::assertSame(['Account' => '111122223333', 'Arn' => 'arn', 'UserId' => 'u'], $this->api()->call(SesApi::STS, 'GetCallerIdentity'));
    }

    public function testAnAwsRefusalBecomesSesCallFailedWithItsCodeStatusAndRequestId(): void
    {
        $this->answers = ['GetCallerIdentity' => static fn (CommandInterface $c): AwsException => new AwsException('Error executing GetCallerIdentity', $c, [
            'code' => 'InvalidClientTokenId',
            'message' => 'The security token included in the request is invalid.',
            'response' => new Response(403),
            'request_id' => 'req-123',
        ])];
        try {
            $this->api()->call(SesApi::STS, 'GetCallerIdentity');
            self::fail('A refusal must throw.');
        } catch (SesCallFailed $e) {
            self::assertSame(['InvalidClientTokenId', 'The security token included in the request is invalid.', 403, false, 'req-123'], [$e->awsCode, $e->getMessage(), $e->httpStatus, $e->connectionError, $e->requestId]);
        }
    }

    public function testAnUnreachableAwsIsAConnectionErrorAndTheProviderCallsItTransient(): void
    {
        $this->answers = ['GetCallerIdentity' => static fn (CommandInterface $c): AwsException => new AwsException('cURL error 6: Could not resolve host', $c, ['connection_error' => true])];
        try {
            $this->api()->call(SesApi::STS, 'GetCallerIdentity');
            self::fail('An unreachable AWS must throw.');
        } catch (SesCallFailed $e) {
            self::assertTrue($e->connectionError);
            self::assertSame(1, count($this->sent), 'No retry inside the SDK: Mailkern decides when to try again.');
        }

        $encryptor = new Encryptor(random_bytes(32));
        $api = $this->api();
        $provider = new SesProvider(new SesClientFactory($encryptor, new class ($api) implements SesApiFactory {
            public function __construct(private readonly SesApi $api)
            {
            }

            public function open(string $accessKeyId, #[\SensitiveParameter] string $secretAccessKey, string $region): SesApi
            {
                return $this->api;
            }
        }));
        try {
            $provider->verify($this->connection($encryptor));
            self::fail('An unreachable AWS must be reported.');
        } catch (ProviderException $e) {
            self::assertSame(ErrorCategory::Transient, $e->category);
        }
    }

    public function testArgumentsTheApiModelRefusesAreStoppedBeforeAnythingIsSent(): void
    {
        foreach ([
            'a required argument missing' => [SesApi::SES, 'CreateConfigurationSet', [], 'ConfigurationSetName'],
            'a value of the wrong type' => [SesApi::SNS, 'CreateTopic', ['Name' => ['not', 'text']], 'Name'],
        ] as $case => [$service, $operation, $args, $named]) {
            try {
                $this->api()->call($service, $operation, $args);
                self::fail("$case: the SDK validates arguments against the API model.");
            } catch (\InvalidArgumentException $e) {
                self::assertStringContainsString($named, $e->getMessage(), $case);
            }
        }
        self::assertSame([], $this->sent);
    }

    public function testAnUnknownServiceIsRefused(): void
    {
        $this->expectException(\InvalidArgumentException::class);
        $this->api()->call('s3', 'ListBuckets');
    }

    private function connection(Encryptor $encryptor): SesConnection
    {
        return SesConnection::fromRow([
            'id' => 1, 'public_id' => self::ID, 'tenant_id' => 1, 'name' => 'Production', 'region' => 'eu-west-1',
            'access_key_id' => self::KEY,
            'secret_access_key_encrypted' => $encryptor->encrypt(self::SECRET, SesClientFactory::secretContext(self::ID)),
            'aws_account_id' => null, 'paused' => 0, 'state' => 'pending_credentials', 'state_reason' => '',
            'configuration_set' => SesProvider::configurationSetName(self::ID), 'sns_topic_arn' => null, 'feedback_token' => str_repeat('a', 40),
            'feedback_configured_at' => null, 'feedback_error' => null, 'key_verified_at' => null, 'key_error' => null,
            'sandbox' => null, 'sending_enabled' => null, 'max_24h_send' => null, 'max_send_rate' => null, 'sent_last_24h' => null,
            'last_checked_at' => null, 'last_error' => null, 'version' => 1, 'created_at' => '2026-12-03 12:00:00.000', 'created_by_label' => 'test',
            'updated_at' => '2026-12-03 12:00:00.000', 'deleted_at' => null, 'deleted_by_label' => null,
        ]);
    }
}
