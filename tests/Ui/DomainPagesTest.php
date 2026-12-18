<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The sending domains pages: the tab, the list with state and DKIM count, the create form with its
 * connection picker, the domain's page with the records to publish and their copy buttons, "Check now"
 * from the row menu and from the page, edit, delete and delete permanently; and the API key form's domain
 * restriction. AWS and DNS are the scripted fakes: a name with "published" in it has its records.
 */
final class DomainPagesTest extends AppTestCase
{
    protected function setUp(): void
    {
        parent::setUp();
        $this->services->useSesApis(RecordingSesClient::scripted());
        $this->services->useDnsResolver(FakeDnsResolver::scripted());
    }

    private function connection(string $tenantId, string $name = 'Production'): string
    {
        return $this->services->sesConnectionService()->create($this->operatorActor(), $tenantId, ['name' => $name, 'region' => 'eu-west-1', 'access_key_id' => 'AKIAIOSFODNN7EXAMPLE', 'secret_access_key' => 'wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY'])->publicId;
    }

    public function testAnOwnerAddsADomainPublishesItsRecordsChecksItAndErasesIt(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/domains";

        $empty = $this->dom($this->browser($owner, 'GET', "$base/new"));
        self::assertStringContainsString('no SES connection yet', (string) $empty->query('//*[@data-field="ses_connection_id"]//*[@data-none]')->item(0)?->textContent);

        $connection = $this->connection($tenant->publicId);
        $list = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame('Sending domains', trim((string) $list->query('//h1')->item(0)?->textContent));
        self::assertSame('page', $list->query('//*[@data-tenant-tabs]/a[5]/@aria-current')->item(0)?->nodeValue);
        self::assertSame('Domains', trim((string) $list->query('//*[@data-tenant-tabs]/a[5]')->item(0)?->textContent));

        $form = $this->dom($this->browser($owner, 'GET', "$base/new"));
        self::assertSame(['Production (eu-west-1)'], $this->texts($form, '//select[@name="ses_connection_id"]/option'));
        self::assertSame($connection, $form->query('//select[@name="ses_connection_id"]/option/@value')->item(0)?->nodeValue);
        self::assertSame(0, $form->query('//*[@data-none]')->length);

        $bad = $this->browser($owner, 'POST', $base, ['domain' => 'news@acme.example', 'ses_connection_id' => $connection, 'mail_from_domain' => '']);
        self::assertSame(422, $bad->status);
        self::assertStringContainsString('without the part before the @', (string) $this->dom($bad)->query('//*[@data-error-for="domain"]')->item(0)?->textContent);

        // Not published yet: verifying, with every record to publish and a copy button for each name and value.
        $created = $this->browser($owner, 'POST', $base, ['domain' => 'acme.example', 'ses_connection_id' => $connection, 'mail_from_domain' => '']);
        self::assertSame(303, $created->status, $created->body);
        $id = (string) $this->db->value('SELECT public_id FROM sending_domains WHERE domain = ?', ['acme.example']);
        self::assertSame("$base/$id", $created->headers['Location']);
        self::assertSame('mail.acme.example', $this->db->value('SELECT mail_from_domain FROM sending_domains WHERE public_id = ?', [$id]), 'Left empty: the default.');
        $show = $this->dom($this->browser($owner, 'GET', "$base/$id"));
        self::assertStringContainsString('Publish the DNS records below', implode(' ', $this->texts($show, '//*[@data-toast="ok"]/span')));
        self::assertSame('verifying', $show->query('//*[@data-state]/@data-state')->item(0)?->nodeValue);
        self::assertSame(['dkim', 'dkim', 'dkim', 'mail_from_mx', 'mail_from_spf', 'dmarc'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($show->query('//*[@data-records]//tr/@data-record'))));
        self::assertSame(['missing'], array_values(array_unique(array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($show->query('//*[@data-records]//tr/@data-record-status'))))));
        self::assertSame(12, $show->query('//*[@data-records]//button[@data-copy]')->length);
        $token = RecordingSesClient::dkimTokens('acme.example')[0];
        $target = (string) $show->query('//*[@data-records]//button[@data-copy]/@data-copy')->item(1)?->nodeValue;
        self::assertSame("$token.dkim.amazonses.com", trim((string) $show->query("//*[@id='" . ltrim($target, '#') . "']")->item(0)?->textContent));

        // The row: state, the DKIM count, Check now in its menu.
        $x = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(['Edit', 'Check now', 'Delete'], $this->texts($x, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        self::assertSame('0 of 3 found', trim((string) $x->query("//tr[@data-row='$id']//*[@data-dkim]")->item(0)?->textContent));
        self::assertSame('Verifying', trim((string) $x->query("//tr[@data-row='$id']//*[@data-badge]")->item(0)?->textContent));
        $modal = $this->dom($this->browser($owner, 'GET', "$base/$id/check"));
        self::assertStringContainsString('Check "acme.example" now?', (string) $modal->query('//h2')->item(0)?->textContent);
        self::assertSame("$base/$id/check", $modal->query('//form/@action')->item(0)?->nodeValue);
        $checked = $this->browser($owner, 'POST', "$base/$id/check");
        self::assertSame([303, "$base/$id"], [$checked->status, $checked->headers['Location']]);
        self::assertSame(['Checked. State: Verifying.'], $this->texts($this->dom($this->browser($owner, 'GET', "$base/$id")), '//*[@data-toast="ok"]/span'));

        // Edit: another MAIL FROM; the connection stays as it was.
        $edit = $this->dom($this->browser($owner, 'GET', "$base/$id/edit"));
        self::assertSame(0, $edit->query('//input[@name="domain"]')->length, 'The domain name cannot be edited.');
        self::assertSame($connection, $edit->query('//select[@name="ses_connection_id"]/option[@selected]/@value')->item(0)?->nodeValue);
        self::assertSame('mail.acme.example', $edit->query('//input[@name="mail_from_domain"]/@value')->item(0)?->nodeValue);
        $version = (string) $this->db->value('SELECT version FROM sending_domains WHERE public_id = ?', [$id]);
        self::assertSame(303, $this->browser($owner, 'POST', "$base/$id", ['_version' => $version, 'ses_connection_id' => $connection, 'mail_from_domain' => 'bounce.acme.example'])->status);
        self::assertSame('bounce.acme.example', $this->db->value('SELECT mail_from_domain FROM sending_domains WHERE public_id = ?', [$id]));

        $this->browser($owner, 'POST', "$base/$id/delete");
        $deleted = $this->dom($this->browser($owner, 'GET', $base, query: ['state' => 'deleted']));
        self::assertSame(['Restore', 'Delete permanently'], $this->texts($deleted, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        $confirm = $this->dom($this->browser($owner, 'GET', "$base/$id/delete-permanently"));
        self::assertStringContainsString('SES identity', (string) $confirm->query('//body')->item(0)?->textContent);
        $token = (string) $confirm->query('//input[@name="confirm_token"]/@value')->item(0)?->nodeValue;
        $this->browser($owner, 'POST', "$base/$id/delete-permanently", ['confirm_token' => $token, 'confirm_name' => 'acme.example']);
        self::assertNull($this->db->value('SELECT id FROM sending_domains WHERE public_id = ?', [$id]));
    }

    public function testAPublishedDomainIsVerifiedOnItsPage(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner'));
        $connection = $this->connection($tenant->publicId);
        $base = "/tenants/{$tenant->publicId}/domains";
        $this->browser($owner, 'POST', $base, ['domain' => 'acme-published.example', 'ses_connection_id' => $connection, 'mail_from_domain' => '']);
        $id = (string) $this->db->value('SELECT public_id FROM sending_domains');
        $show = $this->dom($this->browser($owner, 'GET', "$base/$id"));
        self::assertSame('verified', $show->query('//*[@data-state]/@data-state')->item(0)?->nodeValue);
        self::assertSame('Verified', trim((string) $show->query('//*[@data-state]//*[@data-badge]')->item(0)?->textContent));
        self::assertSame(['found'], array_values(array_unique(array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($show->query('//*[@data-records]//tr/@data-record-status'))))));
        self::assertStringContainsString('success', (string) $show->query('//*[@data-facts]')->item(0)?->textContent);
        $x = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame('3 of 3 found', trim((string) $x->query("//tr[@data-row='$id']//*[@data-dkim]")->item(0)?->textContent));
    }

    public function testAMemberSeesDomainsButCannotChangeOrCheckThem(): void
    {
        $tenant = $this->tenant('Acme');
        $connection = $this->connection($tenant->publicId);
        $id = $this->services->domainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'acme.example', 'ses_connection_id' => $connection])->publicId;
        $member = $this->signIn($this->member($tenant, 'member'));
        $base = "/tenants/{$tenant->publicId}/domains";

        $x = $this->dom($this->browser($member, 'GET', $base));
        self::assertSame(['acme.example'], $this->texts($x, '//tr[@data-row]/td[1]/a'));
        self::assertSame(0, $x->query('//a[@data-create]')->length);
        self::assertSame(0, $x->query('//*[@data-kebab]')->length);
        $show = $this->dom($this->browser($member, 'GET', "$base/$id"));
        self::assertSame(1, $show->query('//*[@data-records]')->length, 'Members read the records: they may be the ones who publish them.');
        self::assertSame(0, $show->query('//form[@data-check-form]')->length);
        self::assertSame(303, $this->browser($member, 'POST', "$base/$id/check")->status);
        self::assertStringContainsString('domains:write', implode(' ', $this->texts($this->dom($this->browser($member, 'GET', "$base/$id")), '//*[@data-toast="error"]/span')));
    }

    public function testAnotherTenantsDomainPagesDoNotExist(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $id = $this->services->domainService()->create($this->operatorActor(), $theirs->publicId, ['domain' => 'secret-project.example', 'ses_connection_id' => $this->connection($theirs->publicId)])->publicId;
        $checkedAt = $this->db->value('SELECT last_checked_at FROM sending_domains');
        $owner = $this->signIn($this->member($mine, 'owner'));
        foreach (["/tenants/{$theirs->publicId}/domains", "/tenants/{$theirs->publicId}/domains/$id", "/tenants/{$mine->publicId}/domains/$id"] as $page) {
            $response = $this->browser($owner, 'GET', $page);
            self::assertSame(404, $response->status, $page);
            self::assertStringNotContainsString('secret-project', $response->body, $page);
        }
        $modal = $this->browser($owner, 'GET', "/tenants/{$mine->publicId}/domains/$id/check");
        self::assertStringNotContainsString('secret-project', $modal->body);
        self::assertSame(0, $this->dom($modal)->query('//form')->length);
        $this->tick();
        $this->browser($owner, 'POST', "/tenants/{$mine->publicId}/domains/$id/check");
        self::assertSame($checkedAt, $this->db->value('SELECT last_checked_at FROM sending_domains'));
    }

    public function testTheApiKeyFormRestrictsAKeyToTickedDomains(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner'));
        $connection = $this->connection($tenant->publicId);
        $domain = $this->services->domainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'acme.example', 'ses_connection_id' => $connection])->publicId;
        $base = "/tenants/{$tenant->publicId}/api-keys";

        $form = $this->dom($this->browser($owner, 'GET', "$base/new"));
        self::assertSame(['acme.example'], $this->texts($form, '//*[@data-field="domains"]//label'));
        self::assertSame(1, $form->query('//input[@name="domains_restricted"][@type="checkbox"][not(@checked)]')->length);

        $this->browser($owner, 'POST', $base, ['name' => 'Every domain', 'scopes' => ['api_keys:read'], 'domains' => [$domain]]);
        self::assertSame('0', (string) $this->db->value("SELECT domain_restricted FROM api_keys WHERE name = 'Every domain'"), 'Ticked domains count only with the restriction box ticked.');
        $this->browser($owner, 'POST', $base, ['name' => 'Newsletter', 'scopes' => ['api_keys:read'], 'domains_restricted' => '1', 'domains' => [$domain]]);
        $key = $this->db->row("SELECT id, public_id, version FROM api_keys WHERE name = 'Newsletter'") ?? [];
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM api_key_domains WHERE api_key_id = ?', [$key['id']]));

        $edit = $this->dom($this->browser($owner, 'GET', "$base/{$key['public_id']}/edit"));
        self::assertSame(1, $edit->query('//input[@name="domains_restricted"][@checked]')->length);
        self::assertSame($domain, $edit->query('//input[@name="domains[]"][@checked]/@value')->item(0)?->nodeValue);
        self::assertSame(303, $this->browser($owner, 'POST', "$base/{$key['public_id']}", ['_version' => (string) $key['version'], 'name' => 'Newsletter', 'scopes' => ['api_keys:read'], 'domains_restricted' => '1'])->status);
        self::assertSame(['1', 0], [(string) $this->db->value('SELECT domain_restricted FROM api_keys WHERE id = ?', [$key['id']]), (int) $this->db->value('SELECT COUNT(*) FROM api_key_domains WHERE api_key_id = ?', [$key['id']])], 'Restricted with nothing ticked: no domain, not every domain.');
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        $out = [];
        foreach ($x->query($query) ?: [] as $node) {
            $out[] = trim((string) $node->textContent);
        }
        return $out;
    }
}
