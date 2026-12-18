<?php

declare(strict_types=1);

namespace Mailkern\Kernel;

/**
 * Keys derived from the one server secret APP_KEY (64 hex characters, 32 bytes). Each purpose gets its
 * own key through HKDF, so a key leaked from one use cannot forge another: the API key pepper, the
 * confirmation tokens of hard deletes, the session token hashes and the CSRF tokens.
 */
final readonly class Secrets
{
    private function __construct(private string $master)
    {
    }

    public static function fromConfig(Config $config): self
    {
        $hex = $config->string('APP_KEY');
        if (preg_match('/^[0-9a-f]{64}$/', $hex) !== 1) {
            throw new ConfigException('APP_KEY must be 64 lowercase hexadecimal characters (generate with: openssl rand -hex 32).');
        }
        return new self((string) hex2bin($hex));
    }

    public function key(string $purpose): string
    {
        return hash_hkdf('sha256', $this->master, 32, 'mailkern:' . $purpose);
    }

    public function mac(string $purpose, string $data): string
    {
        return hash_hmac('sha256', $data, $this->key($purpose));
    }
}
