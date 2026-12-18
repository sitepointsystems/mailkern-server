<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Providers\Ses;

use Aws\AwsClient;
use Aws\Exception\AwsException;
use Aws\SesV2\SesV2Client;
use Aws\Sns\SnsClient;
use Aws\Sts\StsClient;

/**
 * SesApi on the AWS SDK for PHP: STS, SES v2 and SNS clients in one region, signed with one access key.
 * The settings are HeySender's (Delivery/Providers/Ses/SesClientFactory): short timeouts and no retries
 * inside the SDK, because Mailkern decides itself when to try again. An AwsException becomes SesCallFailed
 * with the same code, message, status and connection flag.
 */
final class AwsSesApi implements SesApi
{
    /** @var array<string, AwsClient> */
    private array $clients = [];

    /** @param array<string, callable> $handlers test-only SDK handlers by service (Aws\MockHandler) */
    public function __construct(
        private readonly string $accessKeyId,
        #[\SensitiveParameter] private readonly string $secretAccessKey,
        private readonly string $region,
        private readonly array $handlers = [],
    ) {
    }

    public function call(string $service, string $operation, array $args = []): array
    {
        $client = $this->client($service);
        try {
            $result = $client->execute($client->getCommand($operation, $args));
        } catch (AwsException $e) {
            $connection = $e->isConnectionError();
            throw new SesCallFailed(
                (string) $e->getAwsErrorCode(),
                $connection ? $e->getMessage() : (string) ($e->getAwsErrorMessage() ?? $e->getMessage()),
                (int) ($e->getStatusCode() ?? 0),
                $connection,
                $e->getAwsRequestId(),
                $e,
            );
        }
        $data = $result->toArray();
        unset($data['@metadata']);
        return $data;
    }

    private function client(string $service): AwsClient
    {
        if (isset($this->clients[$service])) {
            return $this->clients[$service];
        }
        $config = [
            'version' => 'latest',
            'region' => $this->region !== '' ? $this->region : 'us-east-1',
            'http' => ['connect_timeout' => 5, 'timeout' => 10],
            'retries' => 0,
            'credentials' => ['key' => $this->accessKeyId, 'secret' => $this->secretAccessKey],
        ];
        if (isset($this->handlers[$service])) {
            $config['handler'] = $this->handlers[$service];
        }
        return $this->clients[$service] = match ($service) {
            self::STS => new StsClient($config),
            self::SES => new SesV2Client($config),
            self::SNS => new SnsClient($config),
            default => throw new \InvalidArgumentException("Unknown AWS service '$service'."),
        };
    }
}
