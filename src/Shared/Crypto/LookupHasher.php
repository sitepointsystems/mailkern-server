<?php

declare(strict_types=1);

namespace Mailkern\Shared\Crypto;

/**
 * Deterministic keyed lookup hashes (HMAC-SHA256) for exact search and uniqueness over encrypted
 * columns. The key is separate from the encryption master key and never leaves the process.
 *
 * Copied from HeySender (Shared/Crypto/LookupHasher, commit 7250b5e); namespace only. Mailkern's key is
 * derived from APP_KEY (Kernel\Secrets, purpose "lookup"). Suppressions use it now; the messages of
 * slice 7 hash their recipients with the same key, so a recipient can be checked against the list.
 */
final readonly class LookupHasher
{
    public function __construct(private string $key)
    {
        if (strlen($key) < 32) {
            throw new \InvalidArgumentException('Lookup key must be at least 32 bytes.');
        }
    }

    /** Hash of a canonical email: lowercased, trimmed. Callers canonicalise; this only hashes. */
    public function email(string $canonicalEmail): string
    {
        return hash_hmac('sha256', 'email:' . $canonicalEmail, $this->key);
    }

    /**
     * Hash of a canonical domain (ASCII, lowercased: Shared\Email::domain of a canonical address), with the same key
     * as email() and a purpose of its own, so a domain hash never equals an address hash (#872).
     */
    public function domain(string $canonicalDomain): string
    {
        return hash_hmac('sha256', 'domain:' . $canonicalDomain, $this->key);
    }

    public function value(string $purpose, string $value): string
    {
        return hash_hmac('sha256', $purpose . ':' . $value, $this->key);
    }
}
