<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Providers\Ses;

use Mailkern\Delivery\Providers\ErrorCategory;
use Mailkern\Delivery\Providers\ProviderException;
use Mailkern\SesConnections\SesConnection;
use Mailkern\Shared\Crypto\Encryptor;

/**
 * Opens the AWS client that acts inside a tenant's AWS account, from the access key the tenant created
 * there. Copied from HeySender (Delivery/Providers/Ses/SesClientFactory); Mailkern hands the decrypted key
 * to an SesApiFactory instead of building the SDK clients here, so tests can put a recorded client in its
 * place. The secret is encrypted at rest with the connection's public id as context, so a ciphertext
 * copied onto another connection decrypts to nothing.
 *
 * Mailkern needs no AWS account of its own: every call is signed with the tenant's key.
 */
final class SesClientFactory
{
    public function __construct(private readonly Encryptor $encryptor, private readonly SesApiFactory $apis)
    {
    }

    /** The context the connection's secret key is encrypted under. */
    public static function secretContext(string $publicId): string
    {
        return 'ses-key:' . $publicId;
    }

    public function encryptSecret(string $publicId, #[\SensitiveParameter] string $secretAccessKey): string
    {
        return $this->encryptor->encrypt($secretAccessKey, self::secretContext($publicId));
    }

    /** @return array{key: string, secret: string} */
    public function credentials(SesConnection $connection): array
    {
        if ($connection->accessKeyId === null || $connection->secretAccessKeyEncrypted === null) {
            throw new ProviderException('This connection has no AWS access key yet. Add the key pair from your AWS account.', ErrorCategory::Config);
        }
        try {
            $secret = $this->encryptor->decrypt($connection->secretAccessKeyEncrypted, self::secretContext($connection->publicId));
        } catch (\Throwable $e) {
            throw new ProviderException('The stored AWS secret key could not be read. Enter the key pair again.', ErrorCategory::Config, $e);
        }
        return ['key' => $connection->accessKeyId, 'secret' => $secret];
    }

    public function api(SesConnection $connection): SesApi
    {
        $credentials = $this->credentials($connection);
        return $this->apis->open($credentials['key'], $credentials['secret'], $connection->region);
    }
}
