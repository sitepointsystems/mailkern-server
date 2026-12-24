<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;
use Mailkern\Domains\Dns\DnsLookupFailed;
use Mailkern\Domains\Dns\DnsResolver;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;
use Mailkern\Shared\Crypto\Encryptor;

/**
 * The DKIM keys of the mail domains (M2.2, docs/MAILSERVER.md section 5, "DKIM signing"; work item #428).
 *
 * - **Made in pairs** when a mail domain is added, and again at a rotation: RSA 2048 (rsa-sha256) and Ed25519
 *   (ed25519-sha256, RFC 8463), which mk-mail signs with together, as RFC 8463 recommends. The selectors are
 *   mailkern-YYYYMMr and mailkern-YYYYMMe, with a number added when that month's names are taken.
 * - **The private key** is PKCS #8 DER, encrypted (Encryptor, the domain's public id and the selector sealed in). It
 *   is decrypted only for mk-mail's /internal/v1/dkim-keys, never shown in the API, the screens, a log or the audit.
 * - **The records** are TXT records at <selector>._domainkey.<domain>. A check looks each one up and keeps what DNS
 *   showed: found, missing or a different value. They are optional (#1863): no mail is signed with these keys today,
 *   since it goes out through SES, which signs with its own (#670). They are for sending without SES.
 * - **Signing** uses only keys whose record was found, the newest per algorithm, so a signature always has a
 *   published key. A domain with no record found yet is not signed.
 * - **Rotation** makes a new pair and gives the old one seven days (retire_after), so mail signed with it still
 *   verifies while the new records spread. Then the old pair is removed and its records can go.
 */
final class DkimKeys
{
    public const string RSA = 'rsa-sha256';
    public const string ED25519 = 'ed25519-sha256';
    public const int RSA_BITS = 2048;
    public const string RETIRE_AFTER = '+7 days';
    /** PKCS #8 for an Ed25519 key is this prefix and the 32-byte seed (RFC 8410, section 7). */
    private const string ED25519_PKCS8_PREFIX = '302e020100300506032b657004220420';

    public function __construct(
        private readonly Connection $db,
        private readonly Encryptor $encryptor,
        private readonly Clock $clock,
    ) {
    }

    /** Make the first pair of a domain that has no keys. */
    public function ensure(MailDomain $domain): void
    {
        if ($this->db->value('SELECT id FROM mail_dkim_keys WHERE mail_domain_id = ? LIMIT 1', [$domain->id]) === null) {
            $this->makePair($domain);
        }
    }

    /**
     * Rotate: a new pair, and the current one retires seven days later. Refused while an earlier rotation's old pair
     * is still retiring, so a domain has at most two pairs.
     *
     * @return array{new: list<string>, retiring: list<string>} the selectors
     */
    public function rotate(MailDomain $domain): array
    {
        $this->purge($domain);
        $rows = $this->rows($domain);
        foreach ($rows as $row) {
            if ($row['retire_after'] !== null) {
                throw Failure::conflict('rotation_pending', 'The keys of the last rotation are still retiring until ' . Time::api((string) $row['retire_after']) . '. Rotate again after that.');
            }
        }
        $retire = $this->db->format($this->clock->now()->modify(self::RETIRE_AFTER));
        $this->db->execute('UPDATE mail_dkim_keys SET retire_after = ? WHERE mail_domain_id = ? AND retire_after IS NULL', [$retire, $domain->id]);
        return ['new' => $this->makePair($domain), 'retiring' => array_column($rows, 'selector')];
    }

    /**
     * The DNS records of the domain's keys, as the API and the screens show them, the newest first.
     *
     * @return list<array<string, mixed>>
     */
    public function records(MailDomain $domain): array
    {
        return $this->recordsOf([$domain])[$domain->id] ?? [];
    }

    /**
     * The records of several domains at once (a list page).
     *
     * @param list<MailDomain> $domains
     * @return array<int, list<array<string, mixed>>> mail domain id => records
     */
    public function recordsOf(array $domains): array
    {
        if ($domains === []) {
            return [];
        }
        $byId = [];
        foreach ($domains as $d) {
            $byId[$d->id] = $d;
        }
        $marks = implode(',', array_fill(0, count($byId), '?'));
        $rows = $this->db->rows(
            "SELECT * FROM mail_dkim_keys WHERE mail_domain_id IN ($marks) AND (retire_after IS NULL OR retire_after > ?) ORDER BY id DESC",
            [...array_keys($byId), $this->db->now()],
        );
        $signing = $this->signingIds($rows);
        $out = [];
        foreach ($rows as $row) {
            $domain = $byId[(int) $row['mail_domain_id']];
            $out[$domain->id][] = [
                'purpose' => 'dkim',
                'selector' => (string) $row['selector'],
                'algorithm' => (string) $row['algorithm'],
                'type' => 'TXT',
                'name' => $row['selector'] . '._domainkey.' . $domain->domain,
                'value' => self::recordValue((string) $row['algorithm'], (string) $row['public_key']),
                'required' => false,
                'status' => (string) $row['dns_status'],
                'seen_value' => $row['dns_seen'] === null ? null : (string) $row['dns_seen'],
                'checked_at' => Time::api($row['checked_at'] === null ? null : (string) $row['checked_at']),
                'retire_after' => Time::api($row['retire_after'] === null ? null : (string) $row['retire_after']),
                'signing' => isset($signing[(int) $row['id']]),
            ];
        }
        return $out;
    }

    /**
     * Look up every record of the domain's keys in DNS and keep what it showed. A lookup that gets no answer leaves
     * that record's status as it was.
     *
     * @return ?string why a lookup failed, or null
     */
    public function check(MailDomain $domain, DnsResolver $dns): ?string
    {
        $this->purge($domain);
        $error = null;
        foreach ($this->rows($domain) as $row) {
            $name = $row['selector'] . '._domainkey.' . $domain->domain;
            try {
                $seen = $dns->lookup($name, 'TXT');
            } catch (DnsLookupFailed $e) {
                $error ??= $e->getMessage();
                continue;
            }
            $judged = self::judge((string) $row['public_key'], $seen);
            $this->db->execute(
                'UPDATE mail_dkim_keys SET dns_status = ?, dns_seen = ?, checked_at = ? WHERE id = ?',
                [$judged['status'], $judged['seen'], $this->db->now(), $row['id']],
            );
        }
        return $error;
    }

    /**
     * The keys mk-mail signs a live domain's mail with (/internal/v1/dkim-keys), decrypted: per algorithm the newest
     * whose record was found. Null when the domain is not a live mail domain of a live tenant.
     *
     * @return ?array{domain: string, keys: list<array{selector: string, algorithm: string, private_key: string}>}
     */
    public function signingKeys(string $domain): ?array
    {
        $row = $this->db->row(
            'SELECT d.id, d.public_id, d.domain FROM mail_domains d JOIN tenants t ON t.id = d.tenant_id LEFT JOIN tenants p ON p.id = t.parent_tenant_id'
            . ' WHERE d.live_domain = ? AND t.deleted_at IS NULL AND (p.id IS NULL OR p.deleted_at IS NULL)',
            [strtolower($domain)],
        );
        if ($row === null) {
            return null;
        }
        $rows = $this->db->rows(
            'SELECT * FROM mail_dkim_keys WHERE mail_domain_id = ? AND (retire_after IS NULL OR retire_after > ?) ORDER BY id DESC',
            [$row['id'], $this->db->now()],
        );
        $signing = $this->signingIds($rows);
        $keys = [];
        foreach ($rows as $key) {
            if (isset($signing[(int) $key['id']])) {
                $keys[] = [
                    'selector' => (string) $key['selector'],
                    'algorithm' => (string) $key['algorithm'],
                    'private_key' => $this->encryptor->decrypt((string) $key['private_key_encrypted'], self::context((string) $row['public_id'], (string) $key['selector'])),
                ];
            }
        }
        return ['domain' => (string) $row['domain'], 'keys' => $keys];
    }

    /** How many keys a domain has, retiring ones included (the erase plan). */
    public function count(MailDomain $domain): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM mail_dkim_keys WHERE mail_domain_id = ?', [$domain->id]);
    }

    /**
     * The TXT value that publishes a key (RFC 6376, 3.6.1; RFC 8463, 4.2).
     */
    public static function recordValue(string $algorithm, string $publicKey): string
    {
        return 'v=DKIM1; k=' . ($algorithm === self::ED25519 ? 'ed25519' : 'rsa') . '; p=' . $publicKey;
    }

    /**
     * What DNS showed for a key's name, judged: found when a record there has our p= (white space aside), a
     * different value when there are records but none with it, missing when there are none.
     *
     * @param list<string> $seen
     * @return array{status: string, seen: ?string}
     */
    public static function judge(string $publicKey, array $seen): array
    {
        $shown = $seen === [] ? null : mb_substr(implode(' | ', $seen), 0, 1000);
        foreach ($seen as $value) {
            foreach (explode(';', $value) as $tag) {
                [$name, $v] = array_pad(explode('=', $tag, 2), 2, '');
                if (trim($name) === 'p' && preg_replace('/\s+/', '', $v) === $publicKey) {
                    return ['status' => 'found', 'seen' => $shown];
                }
            }
        }
        return ['status' => $seen === [] ? 'missing' : 'mismatch', 'seen' => $shown];
    }

    /** @return list<string> the new selectors */
    private function makePair(MailDomain $domain): array
    {
        $base = 'mailkern-' . $this->clock->now()->format('Ym');
        $taken = array_flip(array_map('strval', $this->db->column('SELECT selector FROM mail_dkim_keys WHERE mail_domain_id = ?', [$domain->id])));
        $suffix = '';
        for ($n = 2; isset($taken[$base . $suffix . 'r']) || isset($taken[$base . $suffix . 'e']); $n++) {
            $suffix = '-' . $n;
        }
        $made = [];
        foreach ([self::RSA => 'r', self::ED25519 => 'e'] as $algorithm => $letter) {
            $selector = $base . $suffix . $letter;
            [$private, $public] = $algorithm === self::RSA ? self::rsaPair() : self::ed25519Pair();
            $this->db->insert('mail_dkim_keys', [
                'tenant_id' => $domain->tenantId,
                'mail_domain_id' => $domain->id,
                'selector' => $selector,
                'algorithm' => $algorithm,
                'public_key' => $public,
                'private_key_encrypted' => $this->encryptor->encrypt($private, self::context($domain->publicId, $selector)),
                'created_at' => $this->db->now(),
            ]);
            $made[] = $selector;
        }
        return $made;
    }

    /** Remove the keys whose seven days of retirement are over. */
    private function purge(MailDomain $domain): void
    {
        $this->db->execute('DELETE FROM mail_dkim_keys WHERE mail_domain_id = ? AND retire_after IS NOT NULL AND retire_after <= ?', [$domain->id, $this->db->now()]);
    }

    /** @return list<array<string, mixed>> the domain's live keys, the newest first */
    private function rows(MailDomain $domain): array
    {
        return $this->db->rows('SELECT * FROM mail_dkim_keys WHERE mail_domain_id = ? ORDER BY id DESC', [$domain->id]);
    }

    /**
     * Of rows sorted newest first: the ids mk-mail signs with, the newest found key of each algorithm per domain.
     *
     * @param list<array<string, mixed>> $rows
     * @return array<int, true>
     */
    private function signingIds(array $rows): array
    {
        $chosen = [];
        $ids = [];
        foreach ($rows as $row) {
            $slot = $row['mail_domain_id'] . ' ' . $row['algorithm'];
            if ($row['dns_status'] === 'found' && !isset($chosen[$slot])) {
                $chosen[$slot] = true;
                $ids[(int) $row['id']] = true;
            }
        }
        return $ids;
    }

    private static function context(string $domainPublicId, string $selector): string
    {
        return 'mail_dkim_key:' . $domainPublicId . ':' . $selector;
    }

    /** @return array{0: string, 1: string} the private key (PKCS #8 DER, base64) and the p= value (SubjectPublicKeyInfo, base64) */
    private static function rsaPair(): array
    {
        $key = openssl_pkey_new(['private_key_type' => OPENSSL_KEYTYPE_RSA, 'private_key_bits' => self::RSA_BITS]);
        if ($key === false || !openssl_pkey_export($key, $pem)) {
            throw new \RuntimeException('OpenSSL could not make an RSA key.');
        }
        $details = openssl_pkey_get_details($key);
        if ($details === false || !str_contains((string) $pem, 'BEGIN PRIVATE KEY')) {
            throw new \RuntimeException('OpenSSL did not give a PKCS #8 RSA key.');
        }
        return [self::pemBody((string) $pem), self::pemBody((string) $details['key'])];
    }

    /** @return array{0: string, 1: string} the private key (PKCS #8 DER, base64) and the p= value (the 32-byte key, base64) */
    private static function ed25519Pair(): array
    {
        $pair = sodium_crypto_sign_keypair();
        $secret = sodium_crypto_sign_secretkey($pair);
        $public = sodium_crypto_sign_publickey($pair);
        $der = hex2bin(self::ED25519_PKCS8_PREFIX) . substr($secret, 0, SODIUM_CRYPTO_SIGN_SEEDBYTES);
        $out = [base64_encode($der), base64_encode($public)];
        sodium_memzero($secret);
        sodium_memzero($pair);
        sodium_memzero($der);
        return $out;
    }

    private static function pemBody(string $pem): string
    {
        return preg_replace('/-----[A-Z ]+-----|\s+/', '', $pem) ?? '';
    }
}
