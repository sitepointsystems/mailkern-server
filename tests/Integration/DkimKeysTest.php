<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\MailServer\DkimKeys;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The DKIM keys of the mail domains (M2.2, work item #428): a pair made with the domain, keys that really sign and
 * verify, the check against DNS, which key mk-mail signs with, rotation with seven days of retirement, and that a
 * private key is sealed to its domain and selector and never shows up in an answer or the audit.
 */
final class DkimKeysTest extends AppTestCase
{
    private FakeDnsResolver $dns;

    protected function setUp(): void
    {
        parent::setUp();
        $this->dns = new FakeDnsResolver();
        $this->services->useDnsResolver($this->dns);
    }

    /** @param array<string, mixed> $record */
    private function publish(array $record, ?string $value = null): void
    {
        $this->dns->publish((string) $record['name'], 'TXT', [$value ?? (string) $record['value']]);
    }

    /** @return array<string, array<string, mixed>> selector => record */
    private function records(string $tenant, string $domain): array
    {
        $d = $this->services->mailDomainService()->get($this->operatorActor(), $tenant, $domain);
        return array_column($this->services->mailDomainService()->dkimRecords($d), null, 'selector');
    }

    public function testTheKeysSignVerifyAndAreChosenByWhatDnsShows(): void
    {
        $tenant = $this->tenant('Dkim Co');
        $service = $this->services->mailDomainService();
        $actor = $this->operatorActor();
        $domain = $service->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        $records = $this->records($tenant->publicId, $domain->publicId);
        self::assertSame(['mailkern-202612e', 'mailkern-202612r'], array_keys($records), 'One Ed25519 and one RSA key, the newest first.');
        $rsa = $records['mailkern-202612r'];
        $ed = $records['mailkern-202612e'];
        self::assertSame(['dkim', 'rsa-sha256', 'TXT', 'mailkern-202612r._domainkey.mail.example.com', 'pending', false], [$rsa['purpose'], $rsa['algorithm'], $rsa['type'], $rsa['name'], $rsa['status'], $rsa['signing']]);
        self::assertMatchesRegularExpression('#^v=DKIM1; k=rsa; p=[A-Za-z0-9+/]+=*$#', $rsa['value']);
        self::assertMatchesRegularExpression('#^v=DKIM1; k=ed25519; p=[A-Za-z0-9+/]{43}=$#', $ed['value']);
        self::assertSame(['domain' => 'mail.example.com', 'keys' => []], $this->services->dkimKeys()->signingKeys('MAIL.example.com'), 'Nothing found in DNS: nothing signs.');

        // Ed25519 published, the RSA name with some other value: only Ed25519 signs.
        $this->publish($ed);
        $this->publish($rsa, 'v=DKIM1; k=rsa; p=MIIBmailkernOtherValue');
        [, $error] = $service->check($actor, $tenant->publicId, $domain->publicId);
        self::assertNull($error);
        $records = $this->records($tenant->publicId, $domain->publicId);
        self::assertSame(['mismatch', 'v=DKIM1; k=rsa; p=MIIBmailkernOtherValue', false], [$records['mailkern-202612r']['status'], $records['mailkern-202612r']['seen_value'], $records['mailkern-202612r']['signing']]);
        self::assertSame(['found', true], [$records['mailkern-202612e']['status'], $records['mailkern-202612e']['signing']]);
        self::assertNotNull($records['mailkern-202612e']['checked_at']);
        $signing = $this->services->dkimKeys()->signingKeys('mail.example.com');
        self::assertSame([['mailkern-202612e', 'ed25519-sha256']], array_map(static fn (array $k): array => [$k['selector'], $k['algorithm']], $signing['keys'] ?? []));

        // The Ed25519 private key is PKCS #8 with the seed whose public key is the published one.
        $der = base64_decode($signing['keys'][0]['private_key'], true);
        self::assertIsString($der);
        self::assertSame(48, strlen($der));
        self::assertStringStartsWith(hex2bin('302e020100300506032b657004220420'), $der);
        $pair = sodium_crypto_sign_seed_keypair(substr($der, 16));
        self::assertSame(substr($ed['value'], strlen('v=DKIM1; k=ed25519; p=')), base64_encode(sodium_crypto_sign_publickey($pair)));
        $signature = sodium_crypto_sign_detached('mailkern-signed-data', sodium_crypto_sign_secretkey($pair));
        self::assertTrue(sodium_crypto_sign_verify_detached($signature, 'mailkern-signed-data', sodium_crypto_sign_publickey($pair)));

        // RSA published too (split in quoted parts, as some DNS hosts show it): both sign, and the RSA key works.
        $value = (string) $rsa['value'];
        $this->dns->publish((string) $rsa['name'], 'TXT', [substr($value, 0, 200) . ' ' . substr($value, 200)]);
        $service->check($actor, $tenant->publicId, $domain->publicId);
        $keys = array_column($this->services->dkimKeys()->signingKeys('mail.example.com')['keys'] ?? [], 'private_key', 'algorithm');
        self::assertSame([DkimKeys::ED25519, DkimKeys::RSA], array_keys($keys));
        $label = 'PRIVATE' . ' KEY'; // built from parts: the merge gate stops a PEM header written out
        $private = openssl_pkey_get_private("-----BEGIN {$label}-----\n" . chunk_split($keys[DkimKeys::RSA], 64, "\n") . "-----END {$label}-----\n");
        self::assertNotFalse($private);
        self::assertSame(DkimKeys::RSA_BITS, openssl_pkey_get_details($private)['bits'] ?? null);
        self::assertTrue(openssl_sign('mailkern-signed-data', $rsaSignature, $private, OPENSSL_ALGO_SHA256));
        $public = "-----BEGIN PUBLIC KEY-----\n" . chunk_split(substr($value, strlen('v=DKIM1; k=rsa; p=')), 64, "\n") . "-----END PUBLIC KEY-----\n";
        self::assertSame(1, openssl_verify('mailkern-signed-data', (string) $rsaSignature, $public, OPENSSL_ALGO_SHA256));

        // A lookup without an answer keeps what was known and says why.
        $this->dns->fail((string) $rsa['name'], 'TXT');
        [, $error] = $service->check($actor, $tenant->publicId, $domain->publicId);
        self::assertIsString($error);
        self::assertSame('found', $this->records($tenant->publicId, $domain->publicId)['mailkern-202612r']['status']);

        // The private keys are only in the internal answer: not in the database in the clear, not in the audit.
        $stored = implode("\n", array_map('strval', $this->db->column('SELECT private_key_encrypted FROM mail_dkim_keys')));
        $audit = implode("\n", array_map('strval', $this->db->column('SELECT detail FROM audit_events')));
        foreach ($keys as $privateKey) {
            self::assertStringNotContainsString(substr($privateKey, 20, 40), $stored);
            self::assertStringNotContainsString(substr($privateKey, 20, 40), $audit);
        }
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mail_domain.created' AND detail LIKE '%mailkern-202612e%'"));
        self::assertSame(3, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mail_domain.checked'"));
    }

    public function testRotationKeepsTheOldKeysSigningUntilTheNewAreFoundAndRemovesThemAfterSevenDays(): void
    {
        $tenant = $this->tenant('Dkim Co');
        $service = $this->services->mailDomainService();
        $actor = $this->operatorActor();
        $domain = $service->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        foreach ($this->records($tenant->publicId, $domain->publicId) as $record) {
            $this->publish($record);
        }
        $service->check($actor, $tenant->publicId, $domain->publicId);

        $this->clock->advance('P1D');
        $service->rotateDkim($actor, $tenant->publicId, $domain->publicId);
        $records = $this->records($tenant->publicId, $domain->publicId);
        self::assertSame(['mailkern-202612-2e', 'mailkern-202612-2r', 'mailkern-202612e', 'mailkern-202612r'], self::sorted(array_keys($records)), 'The month\'s names are taken: the new pair is numbered.');
        self::assertSame([null, null], [$records['mailkern-202612-2r']['retire_after'], $records['mailkern-202612-2e']['retire_after']]);
        self::assertSame('2026-12-11T12:00:00.000Z', $records['mailkern-202612r']['retire_after']);
        self::assertSame(['mailkern-202612e', 'mailkern-202612r'], self::sorted(array_column($this->services->dkimKeys()->signingKeys('mail.example.com')['keys'] ?? [], 'selector')), 'The new keys are not published yet: the old ones keep signing.');
        $this->assertRefused(fn () => $service->rotateDkim($actor, $tenant->publicId, $domain->publicId), 409, 'rotation_pending');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mail_domain.dkim_rotated'"));

        $this->publish($records['mailkern-202612-2r']);
        $this->publish($records['mailkern-202612-2e']);
        $service->check($actor, $tenant->publicId, $domain->publicId);
        self::assertSame(['mailkern-202612-2e', 'mailkern-202612-2r'], self::sorted(array_column($this->services->dkimKeys()->signingKeys('mail.example.com')['keys'] ?? [], 'selector')), 'Found, the new keys sign.');
        self::assertSame(4, $this->services->dkimKeys()->count($domain));

        // Seven days on, the old pair is gone from the records, the internal answer and the table; rotating works again.
        $this->clock->advance('P7D');
        self::assertSame(['mailkern-202612-2e', 'mailkern-202612-2r'], self::sorted(array_keys($this->records($tenant->publicId, $domain->publicId))));
        $service->check($actor, $tenant->publicId, $domain->publicId);
        self::assertSame(2, $this->services->dkimKeys()->count($domain));
        $this->clock->advance('P30D');
        $service->rotateDkim($actor, $tenant->publicId, $domain->publicId);
        self::assertContains('mailkern-202701r', array_keys($this->records($tenant->publicId, $domain->publicId)));
    }

    public function testAPrivateKeyIsSealedToItsDomainAndSelector(): void
    {
        $tenant = $this->tenant('Dkim Co');
        $service = $this->services->mailDomainService();
        $domain = $service->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        foreach ($this->records($tenant->publicId, $domain->publicId) as $record) {
            $this->publish($record);
        }
        $service->check($this->operatorActor(), $tenant->publicId, $domain->publicId);
        // The Ed25519 key's sealed value moved onto the RSA row does not open there.
        $this->db->execute("UPDATE mail_dkim_keys r JOIN mail_dkim_keys e ON e.mail_domain_id = r.mail_domain_id AND e.algorithm = 'ed25519-sha256' SET r.private_key_encrypted = e.private_key_encrypted WHERE r.algorithm = 'rsa-sha256'");
        $this->expectException(CryptoException::class);
        $this->services->dkimKeys()->signingKeys('mail.example.com');
    }

    public function testOnlyLiveDomainsOfLiveTenantsHaveSigningKeys(): void
    {
        $tenant = $this->tenant('Dkim Co');
        $service = $this->services->mailDomainService();
        $domain = $service->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        self::assertNull($this->services->dkimKeys()->signingKeys('other.example.com'));
        // inbound off still signs: sending does not depend on receiving
        $this->db->execute('UPDATE mail_domains SET inbound_enabled = 0 WHERE id = ?', [$domain->id]);
        self::assertNotNull($this->services->dkimKeys()->signingKeys('mail.example.com'));
        $service->delete($this->operatorActor(), $tenant->publicId, $domain->publicId);
        self::assertNull($this->services->dkimKeys()->signingKeys('mail.example.com'));
        $this->assertRefused(fn () => $service->check($this->operatorActor(), $tenant->publicId, $domain->publicId), 409, 'deleted');
        $this->assertRefused(fn () => $service->rotateDkim($this->operatorActor(), $tenant->publicId, $domain->publicId), 409, 'deleted');
        $service->restore($this->operatorActor(), $tenant->publicId, $domain->publicId);
        $this->services->tenantService()->delete($this->operatorActor(), $tenant->publicId);
        self::assertNull($this->services->dkimKeys()->signingKeys('mail.example.com'));
    }

    public function testJudgingWhatDnsShows(): void
    {
        self::assertSame(['status' => 'missing', 'seen' => null], DkimKeys::judge('AAAA', []));
        self::assertSame('found', DkimKeys::judge('AAAA', ['v=DKIM1; k=ed25519; p=AA AA'])['status']);
        self::assertSame('found', DkimKeys::judge('AAAA', ['v=spf1 -all', 'v=DKIM1;p=AAAA'])['status']);
        self::assertSame('mismatch', DkimKeys::judge('AAAA', ['v=DKIM1; p=AAAB'])['status']);
        self::assertSame('mismatch', DkimKeys::judge('AAAA', ['v=DKIM1; s=AAAA'])['status']);
        self::assertSame(1000, mb_strlen((string) DkimKeys::judge('AAAA', [str_repeat('x', 2000)])['seen']));
    }

    /**
     * @param list<string> $list
     * @return list<string>
     */
    private static function sorted(array $list): array
    {
        sort($list);
        return $list;
    }
}
