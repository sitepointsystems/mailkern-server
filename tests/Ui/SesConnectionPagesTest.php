<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The SES connections pages: the tab, the list with its state and quota, the create and edit forms with
 * the IAM policy beside them, the connection's page, and "Check now" from the row menu (an in-app modal)
 * and from the connection's page. AWS is the scripted fake: the key ID decides what AWS answers.
 */
final class SesConnectionPagesTest extends AppTestCase
{
    private const string SECRET = 'wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY';

    protected function setUp(): void
    {
        parent::setUp();
        $this->services->useSesApis(RecordingSesClient::scripted());
    }

    public function testAnOwnerConnectsSesChecksItEditsItAndDeletesIt(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/ses-connections";

        $list = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame('SES connections', trim((string) $list->query('//h1')->item(0)?->textContent));
        self::assertSame('page', $list->query('//*[@data-tenant-tabs]/a[4]/@aria-current')->item(0)?->nodeValue);
        self::assertSame("$base/new", $list->query('//a[@data-create]/@href')->item(0)?->nodeValue);

        $form = $this->dom($this->browser($owner, 'GET', "$base/new"));
        self::assertSame('eu-west-1', $form->query('//select[@name="region"]/option[@selected]/@value')->item(0)?->nodeValue);
        self::assertSame('password', $form->query('//input[@name="secret_access_key"]/@type')->item(0)?->nodeValue);
        self::assertStringContainsString('"ses:SendRawEmail"', (string) $form->query('//*[@data-policy]//pre[@id="iam-policy"]')->item(0)?->textContent);
        self::assertSame('#iam-policy', $form->query('//*[@data-policy]//button/@data-copy')->item(0)?->nodeValue);

        $half = $this->browser($owner, 'POST', $base, ['name' => '', 'region' => 'eu-west-1', 'access_key_id' => 'AKIAIOSFODNN7EXAMPLE', 'secret_access_key' => '']);
        self::assertSame(422, $half->status);
        self::assertNotSame('', trim((string) $this->dom($half)->query('//*[@data-error-for="secret_access_key"]')->item(0)?->textContent));
        self::assertSame(0, $this->dom($half)->query('//input[@name="secret_access_key"][@value!=""]')->length, 'A secret is never sent back into the form.');

        // A key in the sandbox: created, checked at once, and the connection's page says what to do next.
        $created = $this->browser($owner, 'POST', $base, ['name' => 'Production', 'region' => 'eu-west-1', 'access_key_id' => 'AKIAIOSFODNN7EXAMPLE', 'secret_access_key' => self::SECRET]);
        self::assertSame(303, $created->status, $created->body);
        $id = (string) $this->db->value('SELECT public_id FROM ses_connections WHERE name = ?', ['Production']);
        self::assertSame("$base/$id", $created->headers['Location']);
        $show = $this->dom($this->browser($owner, 'GET', "$base/$id"));
        self::assertSame(['SES connection created.'], $this->texts($show, '//*[@data-toast="ok"]/span'));
        self::assertSame('sandbox', $show->query('//*[@data-state]/@data-state')->item(0)?->nodeValue);
        self::assertSame('Sandbox', trim((string) $show->query('//*[@data-state]//*[@data-badge]')->item(0)?->textContent));
        self::assertStringContainsString('production access', (string) $show->query('//*[@data-state-reason]')->item(0)?->textContent);
        $facts = (string) $show->query('//*[@data-facts]')->item(0)?->textContent;
        self::assertStringContainsString('444455556666', $facts);
        self::assertStringContainsString('3 of 200', $facts);
        self::assertStringContainsString('arn:aws:sns:eu-west-1:444455556666:mailkern-feedback-', $facts);
        self::assertStringNotContainsString(self::SECRET, $this->browser($owner, 'GET', "$base/$id")->body);
        self::assertSame(1, $show->query('//*[@data-policy]')->length);

        // The row: state, quota, and Check now in its menu.
        $x = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(['Edit', 'Check now', 'Delete'], $this->texts($x, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        self::assertSame("$base/$id", $x->query("//tr[@data-row='$id']//a/@href")->item(0)?->nodeValue);
        self::assertStringContainsString('3 of 200', (string) $x->query("//tr[@data-row='$id']")->item(0)?->textContent);
        self::assertSame("$base/$id/check", $x->query("//*[@data-kebab-for='$id']//*[@role='menuitem'][normalize-space()='Check now']/@data-modal-url")->item(0)?->nodeValue);

        $modal = $this->dom($this->browser($owner, 'GET', "$base/$id/check"));
        self::assertStringContainsString('Check "Production" now?', (string) $modal->query('//h2')->item(0)?->textContent);
        self::assertSame("$base/$id/check", $modal->query('//form/@action')->item(0)?->nodeValue);
        $checked = $this->browser($owner, 'POST', "$base/$id/check");
        self::assertSame([303, "$base/$id"], [$checked->status, $checked->headers['Location']]);
        self::assertSame(['Checked. State: Sandbox.'], $this->texts($this->dom($this->browser($owner, 'GET', "$base/$id")), '//*[@data-toast="ok"]/span'));

        // A production key through Edit: the old key fields stay empty, the new one is checked at once.
        $edit = $this->dom($this->browser($owner, 'GET', "$base/$id/edit"));
        self::assertSame('', (string) $edit->query('//input[@name="access_key_id"]/@value')->item(0)?->nodeValue, 'The key fields start empty: they replace the key.');
        self::assertSame(1, $edit->query('//input[@name="paused"][@type="checkbox"]')->length);
        $version = (string) $this->db->value('SELECT version FROM ses_connections WHERE public_id = ?', [$id]);
        self::assertSame(303, $this->browser($owner, 'POST', "$base/$id", ['_version' => $version, 'name' => 'Production', 'region' => 'eu-west-1', 'access_key_id' => 'AKIAPRODKEY000000001', 'secret_access_key' => self::SECRET])->status);
        self::assertSame('ready', $this->db->value('SELECT state FROM ses_connections WHERE public_id = ?', [$id]));
        $version = (string) $this->db->value('SELECT version FROM ses_connections WHERE public_id = ?', [$id]);
        self::assertSame(303, $this->browser($owner, 'POST', "$base/$id", ['_version' => $version, 'name' => 'Production', 'region' => 'eu-west-1', 'access_key_id' => '', 'secret_access_key' => '', 'paused' => '1'])->status);
        self::assertSame(['paused', 'AKIAPRODKEY000000001'], array_values($this->db->row('SELECT state, access_key_id FROM ses_connections WHERE public_id = ?', [$id]) ?? []), 'Empty key fields keep the key.');

        $this->browser($owner, 'POST', "$base/$id/delete");
        $deleted = $this->dom($this->browser($owner, 'GET', $base, query: ['state' => 'deleted']));
        self::assertSame(['Restore', 'Delete permanently'], $this->texts($deleted, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        $confirm = $this->dom($this->browser($owner, 'GET', "$base/$id/delete-permanently"));
        self::assertStringContainsString('stored AWS access key', (string) $confirm->query('//body')->item(0)?->textContent);
        $token = (string) $confirm->query('//input[@name="confirm_token"]/@value')->item(0)?->nodeValue;
        $this->browser($owner, 'POST', "$base/$id/delete-permanently", ['confirm_token' => $token, 'confirm_name' => 'Production']);
        self::assertNull($this->db->value('SELECT id FROM ses_connections WHERE public_id = ?', [$id]));
    }

    public function testARefusedKeyIsShownOnTheConnectionsPageAndInTheFlash(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner'));
        $base = "/tenants/{$tenant->publicId}/ses-connections";
        $this->browser($owner, 'POST', $base, ['name' => 'Wrong', 'region' => 'eu-west-1', 'access_key_id' => 'AKIAREFUSED000000001', 'secret_access_key' => self::SECRET]);
        $id = (string) $this->db->value('SELECT public_id FROM ses_connections');
        $show = $this->dom($this->browser($owner, 'GET', "$base/$id"));
        self::assertStringContainsString('The check found a problem', implode(' ', $this->texts($show, '//*[@data-toast="error"]/span')));
        self::assertSame('credentials_invalid', $show->query('//*[@data-state]/@data-state')->item(0)?->nodeValue);
        self::assertStringContainsString('does not recognise that access key ID', (string) $show->query('//*[@data-state-reason]')->item(0)?->textContent);

        $this->browser($owner, 'POST', $base, ['name' => 'No SNS', 'region' => 'eu-west-1', 'access_key_id' => 'AKIANOSNS00000000001', 'secret_access_key' => self::SECRET]);
        $id = (string) $this->db->value("SELECT public_id FROM ses_connections WHERE name = 'No SNS'");
        $show = $this->dom($this->browser($owner, 'GET', "$base/$id"));
        self::assertSame('feedback_pending', $show->query('//*[@data-state]/@data-state')->item(0)?->nodeValue);
        self::assertSame(1, $show->query('//*[@data-last-error]')->length);
    }

    public function testAMemberSeesConnectionsButCannotChangeOrCheckThem(): void
    {
        $tenant = $this->tenant('Acme');
        $this->services->sesConnectionService()->create($this->operatorActor(), $tenant->publicId, ['name' => 'Main', 'region' => 'eu-west-1']);
        $id = (string) $this->db->value('SELECT public_id FROM ses_connections');
        $member = $this->signIn($this->member($tenant, 'member'));
        $base = "/tenants/{$tenant->publicId}/ses-connections";

        $x = $this->dom($this->browser($member, 'GET', $base));
        self::assertSame(['Main'], $this->texts($x, '//tr[@data-row]/td[1]'));
        self::assertSame(0, $x->query('//a[@data-create]')->length);
        self::assertSame(0, $x->query('//*[@data-kebab]')->length);
        $show = $this->dom($this->browser($member, 'GET', "$base/$id"));
        self::assertSame('pending_credentials', $show->query('//*[@data-state]/@data-state')->item(0)?->nodeValue);
        self::assertSame(0, $show->query('//form[@data-check-form]')->length);
        self::assertSame(303, $this->browser($member, 'POST', "$base/$id/check")->status);
        self::assertStringContainsString('ses_connections:write', implode(' ', $this->texts($this->dom($this->browser($member, 'GET', "$base/$id")), '//*[@data-toast="error"]/span')), 'The API refuses what the page does not offer.');
    }

    public function testAnotherTenantsConnectionPagesDoNotExist(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $this->services->sesConnectionService()->create($this->operatorActor(), $theirs->publicId, ['name' => 'Secret project', 'region' => 'eu-west-1']);
        $id = (string) $this->db->value('SELECT public_id FROM ses_connections');
        $owner = $this->signIn($this->member($mine, 'owner'));
        foreach (["/tenants/{$theirs->publicId}/ses-connections", "/tenants/{$theirs->publicId}/ses-connections/$id", "/tenants/{$mine->publicId}/ses-connections/$id"] as $page) {
            $response = $this->browser($owner, 'GET', $page);
            self::assertSame(404, $response->status, $page);
            self::assertStringNotContainsString('Secret project', $response->body, $page);
        }
        $modal = $this->browser($owner, 'GET', "/tenants/{$mine->publicId}/ses-connections/$id/check");
        self::assertStringNotContainsString('Secret project', $modal->body);
        self::assertSame(0, $this->dom($modal)->query('//form')->length, 'Nothing to check: no form.');
        $this->browser($owner, 'POST', "/tenants/{$mine->publicId}/ses-connections/$id/check");
        self::assertNull($this->db->value('SELECT last_checked_at FROM ses_connections'));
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
