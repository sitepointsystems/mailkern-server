<?php

declare(strict_types=1);

namespace Mailkern\Shared\Crypto;

/**
 * Envelope encryption over libsodium. Copied from HeySender (Shared/Crypto/Encryptor). Each value gets its
 * own random data key, wrapped by the master key; the master key ID is stored with the ciphertext so
 * rotation can re-wrap without re-encrypting the payload. Format: "v1.<keyId>.<base64 wrapped data
 * key>.<base64 nonce+ciphertext>". The context (for a connection's secret: its public id) is sealed with
 * the plaintext, so a ciphertext copied onto another row does not decrypt there.
 *
 * Mailkern's master key is derived from APP_KEY (Kernel\Secrets, purpose "encryption"), so it is never
 * stored in the database.
 */
final class Encryptor
{
    /** @var array<string, string> keyId => 32-byte key */
    private array $keys;

    /** @param array<string, string> $retiredKeys */
    public function __construct(string $masterKey, private readonly string $currentKeyId = 'k1', array $retiredKeys = [])
    {
        if (strlen($masterKey) !== SODIUM_CRYPTO_SECRETBOX_KEYBYTES) {
            throw new \InvalidArgumentException('Master key must be 32 bytes.');
        }
        $this->keys = [$currentKeyId => $masterKey] + $retiredKeys;
    }

    public function encrypt(string $plaintext, string $context = ''): string
    {
        $dataKey = sodium_crypto_secretbox_keygen();
        $nonce = random_bytes(SODIUM_CRYPTO_SECRETBOX_NONCEBYTES);
        $cipher = sodium_crypto_secretbox($context . "\0" . $plaintext, $nonce, $dataKey);
        $wrapNonce = random_bytes(SODIUM_CRYPTO_SECRETBOX_NONCEBYTES);
        $wrapped = sodium_crypto_secretbox($dataKey, $wrapNonce, $this->keys[$this->currentKeyId]);
        sodium_memzero($dataKey);
        return implode('.', [
            'v1',
            $this->currentKeyId,
            base64_encode($wrapNonce . $wrapped),
            base64_encode($nonce . $cipher),
        ]);
    }

    public function decrypt(string $envelope, string $context = ''): string
    {
        $parts = explode('.', $envelope);
        if (count($parts) !== 4 || $parts[0] !== 'v1') {
            throw new CryptoException('Unrecognised envelope format.');
        }
        [, $keyId, $wrappedB64, $payloadB64] = $parts;
        $master = $this->keys[$keyId] ?? throw new CryptoException("Unknown master key id: $keyId");
        $wrappedRaw = base64_decode($wrappedB64, true);
        $payloadRaw = base64_decode($payloadB64, true);
        if ($wrappedRaw === false || $payloadRaw === false) {
            throw new CryptoException('Envelope is not valid base64.');
        }
        $n = SODIUM_CRYPTO_SECRETBOX_NONCEBYTES;
        if (strlen($wrappedRaw) <= $n || strlen($payloadRaw) <= $n) {
            throw new CryptoException('Envelope is too short.');
        }
        $dataKey = sodium_crypto_secretbox_open(substr($wrappedRaw, $n), substr($wrappedRaw, 0, $n), $master);
        if ($dataKey === false) {
            throw new CryptoException('Data key could not be unwrapped.');
        }
        $plain = sodium_crypto_secretbox_open(substr($payloadRaw, $n), substr($payloadRaw, 0, $n), $dataKey);
        sodium_memzero($dataKey);
        if ($plain === false) {
            throw new CryptoException('Ciphertext failed authentication.');
        }
        $sep = strpos($plain, "\0");
        if ($sep === false || substr($plain, 0, $sep) !== $context) {
            throw new CryptoException('Ciphertext was encrypted for a different context.');
        }
        return substr($plain, $sep + 1);
    }

    /** Re-wrap an envelope under the current master key without touching the payload. */
    public function rewrap(string $envelope): string
    {
        $parts = explode('.', $envelope);
        if (count($parts) !== 4 || $parts[0] !== 'v1') {
            throw new CryptoException('Unrecognised envelope format.');
        }
        [, $keyId, $wrappedB64, $payloadB64] = $parts;
        if ($keyId === $this->currentKeyId) {
            return $envelope;
        }
        $master = $this->keys[$keyId] ?? throw new CryptoException("Unknown master key id: $keyId");
        $wrappedRaw = (string) base64_decode($wrappedB64, true);
        $n = SODIUM_CRYPTO_SECRETBOX_NONCEBYTES;
        $dataKey = sodium_crypto_secretbox_open(substr($wrappedRaw, $n), substr($wrappedRaw, 0, $n), $master);
        if ($dataKey === false) {
            throw new CryptoException('Data key could not be unwrapped.');
        }
        $wrapNonce = random_bytes($n);
        $wrapped = sodium_crypto_secretbox($dataKey, $wrapNonce, $this->keys[$this->currentKeyId]);
        sodium_memzero($dataKey);
        return implode('.', ['v1', $this->currentKeyId, base64_encode($wrapNonce . $wrapped), $payloadB64]);
    }

    public function currentKeyId(): string
    {
        return $this->currentKeyId;
    }
}
