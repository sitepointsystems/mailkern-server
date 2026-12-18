<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Domains\Domain;
use Mailkern\Domains\DnsRecord;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The life of a sending domain's verification, end to end through the service with a recorded SES and a
 * fake DNS: verified only when SES and DNS agree, failing when either stops agreeing, verified again when
 * both do.
 */
final class DomainVerificationTest extends AppTestCase
{
    private RecordingSesClient $aws;
    private FakeDnsResolver $dns;
    private Tenant $tenant;
    private Actor $owner;
    private Domain $domain;

    protected function setUp(): void
    {
        parent::setUp();
        $this->aws = new RecordingSesClient();
        $this->dns = new FakeDnsResolver();
        $this->services->useSesApis($this->aws);
        $this->services->useDnsResolver($this->dns);
        $this->tenant = $this->tenant();
        $this->owner = $this->actorFor($this->member($this->tenant, 'owner', 'owner@example.com'));
        $this->aws->expectWorkingKey('444455556666');
        $connection = $this->services->sesConnectionService()->create($this->owner, $this->tenant->publicId, ['region' => 'eu-west-1', 'access_key_id' => 'AKIAIOSFODNN7EXAMPLE', 'secret_access_key' => 'a-secret-access-key-value-0001']);
        $this->aws->expectNewIdentity('example.com');
        $this->domain = $this->services->domainService()->create($this->owner, $this->tenant->publicId, ['domain' => 'example.com', 'ses_connection_id' => $connection->publicId]);
    }

    protected function tearDown(): void
    {
        self::assertSame([], $this->aws->pending());
        parent::tearDown();
    }

    private function checkWithSes(string $dkimStatus): Domain
    {
        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', $dkimStatus, null, 'mail.example.com', $dkimStatus));
        return $this->services->domainService()->check($this->owner, $this->tenant->publicId, $this->domain->publicId);
    }

    /** @return array<string, string> record name => status, DKIM only */
    private function dkimStatuses(Domain $domain): array
    {
        $statuses = [];
        foreach ($this->services->domainService()->records($domain) as $record) {
            if ($record->purpose === 'dkim') {
                $statuses[$record->name] = $record->status;
            }
        }
        return $statuses;
    }

    public function testADomainIsVerifiedOnlyWhenSesAndDnsAgree(): void
    {
        self::assertSame('verifying', $this->domain->state);

        $this->dns->publishDomain('example.com');
        $dnsOnly = $this->checkWithSes('PENDING');
        self::assertSame('verifying', $dnsOnly->state, 'Published, but SES has not confirmed yet.');
        self::assertSame(['found'], array_values(array_unique($this->dkimStatuses($dnsOnly))));
        self::assertNull($dnsOnly->verifiedAt);

        $tokens = RecordingSesClient::dkimTokens('example.com');
        $this->dns->remove("{$tokens[2]}._domainkey.example.com", 'CNAME');
        $sesOnly = $this->checkWithSes('SUCCESS');
        self::assertSame('verifying', $sesOnly->state, 'SES says yes, but DNS lacks a record.');
        self::assertSame('missing', $this->dkimStatuses($sesOnly)["{$tokens[2]}._domainkey.example.com"]);

        $this->dns->publish("{$tokens[2]}._domainkey.example.com", 'CNAME', ["{$tokens[2]}.dkim.amazonses.com"]);
        $both = $this->checkWithSes('SUCCESS');
        self::assertSame('verified', $both->state);
        self::assertSame('Verified: SES signs with DKIM and the records are published.', $both->stateReason);
        self::assertNotNull($both->verifiedAt);
        self::assertSame(['success', 'success'], [$both->dkimStatus, $both->mailFromStatus]);
        $statuses = array_map(static fn (DnsRecord $r): string => $r->status, $this->services->domainService()->records($both));
        self::assertSame(['found'], array_values(array_unique($statuses)), 'MAIL FROM and DMARC were published too.');
    }

    public function testARemovedDkimRecordMovesTheDomainToFailing(): void
    {
        $this->dns->publishDomain('example.com');
        $verified = $this->checkWithSes('SUCCESS');
        self::assertSame('verified', $verified->state);

        $tokens = RecordingSesClient::dkimTokens('example.com');
        $this->dns->remove("{$tokens[0]}._domainkey.example.com", 'CNAME');
        $failing = $this->checkWithSes('SUCCESS');
        self::assertSame('failing', $failing->state, 'SES has not noticed yet; DNS has.');
        self::assertSame('1 DKIM record is no longer found in DNS. Publish them again as shown below.', $failing->stateReason);
        self::assertSame($verified->verifiedAt, $failing->verifiedAt, 'It was verified: that stays known.');

        $this->dns->publish("{$tokens[0]}._domainkey.example.com", 'CNAME', ['someone-else.example.net']);
        $mismatch = $this->checkWithSes('SUCCESS');
        self::assertSame('failing', $mismatch->state);
        self::assertSame('mismatch', $this->dkimStatuses($mismatch)["{$tokens[0]}._domainkey.example.com"]);

        $this->dns->publish("{$tokens[0]}._domainkey.example.com", 'CNAME', ["{$tokens[0]}.dkim.amazonses.com"]);
        self::assertSame('verified', $this->checkWithSes('SUCCESS')->state, 'Put back: verified again.');
    }

    public function testSesGivingUpOnDkimIsFailingWithWhatToDo(): void
    {
        $failed = $this->checkWithSes('FAILED');
        self::assertSame('failing', $failed->state);
        self::assertStringContainsString('stopped looking', $failed->stateReason);
    }
}
