<?php

declare(strict_types=1);

namespace Mailkern\MailServer\DomainConnect;

use Mailkern\Kernel\ConfigException;

/**
 * Signs Domain Connect apply URLs (work item #602; Domain Connect 2.3, "Digitally Sign Requests"; Cloudflare requires
 * it). The signature is RSA PKCS #1 v1.5 with SHA-256 over the query string exactly as sent, without the sig and key
 * parameters, base64 encoded. The DNS provider checks it against the public key published as TXT records at
 * `<key id>.<syncPubKeyDomain>`, each `p=<n>,a=RS256,d=<part of the base64 SubjectPublicKeyInfo>` and short enough to
 * fit one TXT string (255 characters), which the public key debug tool Cloudflare names checks.
 *
 * The private key is a secret the owner sets (DOMAIN_CONNECT_PRIVATE_KEY), never in the repository, a test, a log or
 * an error message: the messages here name the setting, never its value. `bin/domain-connect keygen` makes one.
 */
final class DomainConnectSigner
{
    public const int MIN_BITS = 2048;
    /** Characters of base64 key per TXT record, so `p=N,a=RS256,d=` and the part stay under 255. */
    public const int CHUNK = 200;
    public const string DEFAULT_KEY_ID = '_dcpubkeyv1';

    private function __construct(private readonly \OpenSSLAsymmetricKey $key, public readonly string $keyId)
    {
    }

    /**
     * The key from the setting: a PKCS #8 PEM as `keygen` writes it, with its line breaks kept, dropped or written as
     * \n, or only the base64 between the PEM lines.
     */
    public static function fromSetting(string $value, string $keyId): self
    {
        if (preg_match('/^_?[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/i', $keyId) !== 1) {
            throw new ConfigException('DOMAIN_CONNECT_KEY_ID must be one DNS label, like ' . self::DEFAULT_KEY_ID . '.');
        }
        $body = str_replace(['\\n', '\\r'], '', $value);
        $body = (string) preg_replace('/-----(BEGIN|END) [A-Z ]+-----/', '', $body);
        $body = (string) preg_replace('/\s+/', '', $body);
        $der = base64_decode($body, true);
        $key = $der === false || $der === '' ? false : openssl_pkey_get_private("-----BEGIN PRIVATE KEY-----\n" . chunk_split($body, 64, "\n") . "-----END PRIVATE KEY-----\n");
        if ($key === false) {
            throw new ConfigException('DOMAIN_CONNECT_PRIVATE_KEY is not a PKCS #8 private key (make one with: php bin/domain-connect keygen FILE).');
        }
        $details = openssl_pkey_get_details($key);
        if (($details['type'] ?? null) !== OPENSSL_KEYTYPE_RSA || ($details['bits'] ?? 0) < self::MIN_BITS) {
            throw new ConfigException('DOMAIN_CONNECT_PRIVATE_KEY must be an RSA key of at least ' . self::MIN_BITS . ' bits: Domain Connect signs with RS256.');
        }
        return new self($key, $keyId);
    }

    /** A new private key, PKCS #8 PEM. */
    public static function generate(): string
    {
        $key = openssl_pkey_new(['private_key_type' => OPENSSL_KEYTYPE_RSA, 'private_key_bits' => self::MIN_BITS]);
        if ($key === false || !openssl_pkey_export($key, $pem)) {
            throw new \RuntimeException('OpenSSL could not make an RSA key.');
        }
        return (string) $pem;
    }

    /** The base64 signature of exactly these bytes. */
    public function sign(string $query): string
    {
        if (!openssl_sign($query, $signature, $this->key, OPENSSL_ALGO_SHA256)) {
            throw new \RuntimeException('OpenSSL could not sign the Domain Connect request.');
        }
        return base64_encode((string) $signature);
    }

    /** The public key as PEM (SubjectPublicKeyInfo), safe to show. */
    public function publicKeyPem(): string
    {
        return (string) (openssl_pkey_get_details($this->key)['key'] ?? '');
    }

    /**
     * The TXT records that publish the public key, in order.
     *
     * @return list<string>
     */
    public function publicKeyRecords(): array
    {
        return self::recordsFor($this->publicKeyPem());
    }

    /** @return list<string> */
    public static function recordsFor(string $publicKeyPem): array
    {
        $base64 = (string) preg_replace('/-----(BEGIN|END) PUBLIC KEY-----|\s+/', '', $publicKeyPem);
        $records = [];
        foreach (str_split($base64, self::CHUNK) as $i => $part) {
            $records[] = 'p=' . ($i + 1) . ',a=RS256,d=' . $part;
        }
        return $records;
    }

    /**
     * Check a signature against TXT records as a DNS provider does: join the d= parts in p= order and verify.
     *
     * @param list<string> $records
     */
    public static function verify(string $query, string $signature, array $records): bool
    {
        $parts = [];
        foreach ($records as $record) {
            $fields = [];
            foreach (explode(',', $record) as $field) {
                [$k, $v] = array_pad(explode('=', $field, 2), 2, '');
                $fields[$k] = $v;
            }
            $parts[(int) ($fields['p'] ?? 0)] = $fields['d'] ?? '';
        }
        ksort($parts);
        $pem = "-----BEGIN PUBLIC KEY-----\n" . chunk_split(implode('', $parts), 64, "\n") . "-----END PUBLIC KEY-----\n";
        $key = openssl_pkey_get_public($pem);
        $raw = base64_decode($signature, true);
        return $key !== false && $raw !== false && openssl_verify($query, $raw, $key, OPENSSL_ALGO_SHA256) === 1;
    }
}
