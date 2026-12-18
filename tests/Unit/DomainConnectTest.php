<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\ConfigException;
use Mailkern\MailServer\DomainConnect\DomainConnect;
use Mailkern\MailServer\DomainConnect\DomainConnectDiscovery;
use Mailkern\MailServer\DomainConnect\DomainConnectSigner;
use Mailkern\MailServer\DomainConnect\DomainConnectTemplate;
use PHPUnit\Framework\TestCase;

/**
 * Domain Connect (work item #602) without a database: the template file and its rules, the apply URL and its
 * signature, the public key records, the signing key setting and discovery's reading of the _domainconnect record.
 * Every key here is made by the test and thrown away; no real key is ever in a test.
 */
final class DomainConnectTest extends TestCase
{
    private static ?string $pem = null;

    private static function signer(string $keyId = DomainConnectSigner::DEFAULT_KEY_ID): DomainConnectSigner
    {
        self::$pem ??= DomainConnectSigner::generate();
        return DomainConnectSigner::fromSetting(self::$pem, $keyId);
    }

    public function testTheTemplateFollowsTheRepositoryRules(): void
    {
        $template = DomainConnectTemplate::load();
        self::assertSame([], $template->problems());
        self::assertSame('mailkern.com.mail.json', basename(DomainConnectTemplate::path()), 'providerId.serviceId.json, lower case');
        self::assertSame(['mx', 'spf', 'dkim', 'dkim', 'dmarc', 'srv', 'srv', 'srv'], array_column($template->template['records'], 'groupId'));
        self::assertSame('SPFM', $template->template['records'][1]['type'], 'SPF is merged, never a second TXT record');
        self::assertArrayNotHasKey('warnPhishing', $template->template);
        self::assertNotSame('', $template->template['syncPubKeyDomain']);
    }

    public function testTheChecksCatchWhatTheRepositoryRefuses(): void
    {
        $file = tempnam(sys_get_temp_dir(), 'mk-dc-');
        try {
            $bad = DomainConnectTemplate::load()->template;
            $bad['warnPhishing'] = true;
            $bad['records'][] = ['groupId' => 'spf', 'type' => 'TXT', 'host' => '@', 'data' => 'v=spf1 include:example.com ~all', 'ttl' => 3600];
            $bad['records'][] = ['groupId' => 'dmarc', 'type' => 'TXT', 'host' => 'x.%host%', 'data' => '%other%', 'ttl' => 0];
            file_put_contents($file, json_encode($bad));
            $problems = implode("\n", DomainConnectTemplate::load($file)->problems());
            foreach (['warnPhishing', 'use SPFM', 'ttl', '%host%', '%other%'] as $expected) {
                self::assertStringContainsString($expected, $problems);
            }
        } finally {
            @unlink($file);
        }
    }

    public function testRenderingAppliesHostsVariablesAndSpfmAsAProviderDoes(): void
    {
        $template = DomainConnectTemplate::load();
        $records = $template->render('example.com', 'mail', ['mx', 'spf', 'dmarc', 'srv'], ['mxhost' => 'mx.mailkern.example', 'clienthost' => 'mail.mailkern.example']);
        self::assertSame([
            ['group' => 'mx', 'type' => 'MX', 'name' => 'mail.example.com', 'value' => '10 mx.mailkern.example.'],
            ['group' => 'spf', 'type' => 'TXT', 'name' => 'mail.example.com', 'value' => 'v=spf1 include:amazonses.com ~all'],
            ['group' => 'dmarc', 'type' => 'TXT', 'name' => '_dmarc.mail.example.com', 'value' => 'v=DMARC1; p=none; rua=mailto:dmarc@mail.example.com'],
            ['group' => 'srv', 'type' => 'SRV', 'name' => '_submissions._tcp.mail.example.com', 'value' => '0 1 465 mail.mailkern.example.'],
            ['group' => 'srv', 'type' => 'SRV', 'name' => '_imaps._tcp.mail.example.com', 'value' => '0 1 993 mail.mailkern.example.'],
            ['group' => 'srv', 'type' => 'SRV', 'name' => '_pop3s._tcp.mail.example.com', 'value' => '0 1 995 mail.mailkern.example.'],
        ], $records);
        $this->expectExceptionMessage('%dkimrsa%');
        $template->render('example.com', '', ['dkim'], []);
    }

    public function testTheApplyUrlIsSortedEscapedAndSignedOverTheExactQueryWithTheSignatureLast(): void
    {
        $signer = self::signer();
        $url = DomainConnect::signedUrl($signer, 'https://dash.dns-provider.example/dc/', 'example.com', 'mail', ['dkim', 'dmarc'], [
            'dkimrsa' => 'mailkern-202612r', 'dkimrsakey' => 'MIIB+a/b=', 'dkimed' => 'mailkern-202612e', 'dkimedkey' => 'q8/+=',
        ], 'https://app.mailkern.example/tenants/tnt_1/mail-domains/mdm_1/dns-connect/done');

        self::assertStringStartsWith('https://dash.dns-provider.example/dc/v2/domainTemplates/providers/mailkern.com/services/mail/apply?', $url);
        $query = (string) parse_url($url, PHP_URL_QUERY);
        $pairs = array_map(static fn (string $p): array => explode('=', $p, 2), explode('&', $query));
        $names = array_column($pairs, 0);
        self::assertSame(['key', 'sig'], array_slice($names, -2), 'Cloudflare requires the signature last');
        $signed = array_slice($names, 0, -2);
        $sorted = $signed;
        sort($sorted, SORT_STRING);
        self::assertSame($sorted, $signed);
        self::assertSame(['dkimed', 'dkimedkey', 'dkimrsa', 'dkimrsakey', 'domain', 'groupId', 'host', 'redirect_uri'], $signed);
        self::assertStringContainsString('dkimrsakey=MIIB%2Ba%2Fb%3D', $query, '+, / and = are escaped');
        self::assertStringContainsString('groupId=dkim%2Cdmarc', $query);
        self::assertStringContainsString('redirect_uri=https%3A%2F%2Fapp.mailkern.example%2Ftenants%2F', $query);
        self::assertStringContainsString('key=_dcpubkeyv1', $query);

        $signedPart = substr($query, 0, (int) strpos($query, '&key='));
        $sig = rawurldecode((string) end($pairs)[1]);
        $records = $signer->publicKeyRecords();
        self::assertTrue(DomainConnectSigner::verify($signedPart, $sig, $records), 'A provider verifies the query as sent, without key and sig');
        self::assertFalse(DomainConnectSigner::verify(str_replace('mailkern-202612r', 'attacker-1', $signedPart), $sig, $records), 'A changed parameter fails');
        $other = DomainConnectSigner::fromSetting(DomainConnectSigner::generate(), 'other');
        self::assertFalse(DomainConnectSigner::verify($signedPart, $sig, $other->publicKeyRecords()), 'Another key fails');
        self::assertStringNotContainsString('PRIVATE', $url);
    }

    public function testThePublicKeyRecordsFitInOneTxtStringAndRebuildTheKey(): void
    {
        $records = self::signer()->publicKeyRecords();
        self::assertGreaterThanOrEqual(2, count($records), 'A 2048-bit key does not fit in one 255-character string');
        foreach ($records as $i => $record) {
            self::assertLessThanOrEqual(255, strlen($record));
            self::assertMatchesRegularExpression('/^p=' . ($i + 1) . ',a=RS256,d=[A-Za-z0-9+\/=]+$/', $record);
        }
        $joined = implode('', array_map(static fn (string $r): string => substr($r, (int) strpos($r, ',d=') + 3), $records));
        self::assertSame((string) preg_replace('/-----[A-Z ]+-----|\s+/', '', self::signer()->publicKeyPem()), $joined);
        self::assertSame($records, DomainConnectSigner::recordsFor(self::signer()->publicKeyPem()));
    }

    public function testTheKeySettingTakesEveryWayToPasteItAndNeverShowsAValue(): void
    {
        self::signer();
        $pem = (string) self::$pem;
        $body = (string) preg_replace('/-----[A-Z ]+-----|\s+/', '', $pem);
        $expected = self::signer()->publicKeyRecords();
        foreach ([str_replace("\n", '\n', $pem), str_replace("\n", '', $pem), $body, "  $pem  "] as $pasted) {
            self::assertSame($expected, DomainConnectSigner::fromSetting($pasted, '_dcpubkeyv1')->publicKeyRecords());
        }
        $secretLooking = 'not-a-key-but-a-secret-value-0001';
        foreach ([$secretLooking, substr($body, 0, 300)] as $bad) {
            try {
                DomainConnectSigner::fromSetting($bad, '_dcpubkeyv1');
                self::fail('A bad key was taken.');
            } catch (ConfigException $e) {
                self::assertStringContainsString('DOMAIN_CONNECT_PRIVATE_KEY', $e->getMessage());
                self::assertStringNotContainsString(substr($bad, 0, 20), $e->getMessage());
            }
        }
        $small = openssl_pkey_new(['private_key_type' => OPENSSL_KEYTYPE_RSA, 'private_key_bits' => 1024]);
        self::assertNotFalse($small);
        openssl_pkey_export($small, $smallPem);
        try {
            DomainConnectSigner::fromSetting((string) $smallPem, '_dcpubkeyv1');
            self::fail('A 1024-bit key was taken.');
        } catch (ConfigException $e) {
            self::assertStringContainsString('2048', $e->getMessage());
        }
        $this->expectException(ConfigException::class);
        DomainConnectSigner::fromSetting($pem, 'two.labels');
    }

    public function testTheKeyScriptWritesTheKeyOutsideTheRepositoryAndPrintsOnlyPublicRecords(): void
    {
        $root = dirname(__DIR__, 2);
        $dir = sys_get_temp_dir() . '/mk-dc-' . bin2hex(random_bytes(4));
        mkdir($dir);
        $file = "$dir/signing.pem";
        try {
            [$out, $err, $code] = self::script(['keygen', $file, '--key-id=_dck2']);
            self::assertSame(0, $code, $err);
            $pem = (string) file_get_contents($file);
            self::assertStringContainsString('BEGIN PRIVATE KEY', $pem);
            self::assertSame(0600, fileperms($file) & 0777);
            $body = (string) preg_replace('/-----[A-Z ]+-----|\s+/', '', $pem);
            self::assertStringNotContainsString(substr($body, 100, 40), $out . $err, 'the private key is never printed');
            $records = DomainConnectSigner::fromSetting($pem, '_dck2')->publicKeyRecords();
            foreach ($records as $record) {
                self::assertStringContainsString("_dck2.mailkern.com. 3600 IN TXT \"$record\"", $out);
            }
            self::assertStringContainsString('DOMAIN_CONNECT_PRIVATE_KEY', $out);

            self::assertSame(1, self::script(['keygen', $file])[2], 'never over an existing key');
            self::assertSame($pem, file_get_contents($file));
            [, $err, $code] = self::script(['keygen', "$root/var/signing.pem"]);
            self::assertSame([1, false], [$code, file_exists("$root/var/signing.pem")]);
            self::assertStringContainsString('outside this repository', $err);

            [$again, , $code] = self::script(['records', $file, '--key-id=_dck2']);
            self::assertSame(0, $code);
            self::assertStringContainsString($records[0], $again);
            self::assertSame(0, self::script(['check'])[2]);
            self::assertSame(2, self::script(['nothing'])[2]);
        } finally {
            @unlink($file);
            @rmdir($dir);
        }
    }

    /**
     * @param list<string> $args
     * @return array{0: string, 1: string, 2: int}
     */
    private static function script(array $args): array
    {
        $process = proc_open([PHP_BINARY, dirname(__DIR__, 2) . '/bin/domain-connect', ...$args], [1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes);
        self::assertIsResource($process);
        $out = (string) stream_get_contents($pipes[1]);
        $err = (string) stream_get_contents($pipes[2]);
        return [$out, $err, proc_close($process)];
    }

    public function testDiscoveryReadsOnlyAHostAndPathFromTheDomainconnectRecord(): void
    {
        self::assertSame('api.cloudflare.com/client/v4/dns/domainconnect', DomainConnectDiscovery::apiHost(['api.cloudflare.com/client/v4/dns/domainconnect']));
        self::assertSame('domainconnect.provider.example', DomainConnectDiscovery::apiHost(['"domainconnect.provider.example"']));
        self::assertSame('domainconnect.provider.example', DomainConnectDiscovery::apiHost(['https://domainconnect.provider.example/']));
        self::assertSame('second.example', DomainConnectDiscovery::apiHost(['v=spf1 -all', 'second.example']));
        foreach (['127.0.0.1', 'localhost', 'provider.example:8443', 'provider.example/a?b=c', 'provider.example/a b', 'user@provider.example', 'http://provider.example', ''] as $bad) {
            self::assertNull(DomainConnectDiscovery::apiHost([$bad]), $bad);
        }
    }
}
