<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;

/**
 * The suppressions pages: the tab, the list with reason and source, create with inline errors, edit, release
 * and restore from the row menu, delete permanently with the typed address, the CSV import with its report,
 * the CSV download, what members and viewers see, and another tenant's pages.
 */
final class SuppressionPagesTest extends AppTestCase
{
    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    public function testAnOwnerSuppressesEditsReleasesRestoresAndErasesAnAddress(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/suppressions";

        $empty = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame('Suppressions', trim((string) $empty->query('//h1')->item(0)?->textContent));
        self::assertSame(['Suppressions'], $this->texts($empty, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame(['Import CSV', 'Export CSV', 'Create suppression'], $this->texts($empty, '//*[@data-header-actions]/a'));
        self::assertSame(1, $empty->query('//*[@data-empty]')->length);

        $form = $this->dom($this->browser($owner, 'GET', "$base/new"));
        self::assertSame('manual', $form->query('//select[@name="reason"]/option[@selected]/@value')->item(0)?->nodeValue);
        self::assertSame(['Complained', 'Hard bounce', 'Repeated soft bounces', 'Invalid address', 'Unsubscribed', 'Manual'], $this->texts($form, '//select[@name="reason"]/option'));
        $bad = $this->browser($owner, 'POST', $base, ['email' => 'pat@localhost', 'reason' => 'manual', 'note' => 'Typed by hand']);
        self::assertSame(422, $bad->status);
        $badForm = $this->dom($bad);
        self::assertStringContainsString('valid address', (string) $badForm->query('//*[@data-error-for="email"]')->item(0)?->textContent);
        self::assertSame('Typed by hand', $badForm->query('//input[@name="note"]/@value')->item(0)?->nodeValue, 'The form keeps what was typed.');

        $created = $this->browser($owner, 'POST', $base, ['email' => 'Pat@Example.com', 'reason' => 'unsubscribed', 'note' => 'Asked by phone']);
        self::assertSame([303, $base], [$created->status, $created->headers['Location'] ?? null], $created->body);
        $id = (string) $this->db->value('SELECT public_id FROM suppressions');
        $list = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(['Suppression created.'], $this->texts($list, '//*[@data-toast="ok"]/span'));
        self::assertSame(['pat@example.com', 'Unsubscribed', 'Added by hand', 'Asked by phone'], array_slice($this->texts($list, "//tr[@data-row='$id']/td"), 0, 4));
        self::assertSame(['Edit', 'Delete'], $this->texts($list, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        $taken = $this->browser($owner, 'POST', $base, ['email' => 'pat@example.com', 'reason' => 'manual', 'note' => '']);
        self::assertStringContainsString('already suppressed', (string) $this->dom($taken)->query('//*[@data-error-for="email"]')->item(0)?->textContent);

        $edit = $this->dom($this->browser($owner, 'GET', "$base/$id/edit"));
        self::assertSame(0, $edit->query('//input[@name="email"]')->length, 'The address cannot be edited.');
        self::assertSame('unsubscribed', $edit->query('//select[@name="reason"]/option[@selected]/@value')->item(0)?->nodeValue);
        self::assertSame(303, $this->browser($owner, 'POST', "$base/$id", ['_version' => '1', 'reason' => 'complained', 'note' => 'Complained too'])->status);
        self::assertSame(['complained', 'Complained too'], array_values($this->db->row('SELECT reason, note FROM suppressions') ?? []));

        $modal = $this->dom($this->browser($owner, 'GET', "$base/$id/delete"));
        self::assertStringContainsString('released', (string) $modal->query('//body')->item(0)?->textContent);
        $this->browser($owner, 'POST', "$base/$id/delete");
        $list = $this->services->suppressionList();
        self::assertSame([], $list->activeReasons($tenant->id, (string) $list->hashOf('pat@example.com')));
        $deleted = $this->dom($this->browser($owner, 'GET', $base, query: ['state' => 'deleted']));
        self::assertSame(['Restore', 'Delete permanently'], $this->texts($deleted, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        self::assertSame(['Export CSV'], $this->texts($deleted, '//*[@data-header-actions]/a'), 'No import or create on the Deleted tab.');
        self::assertStringEndsWith('/export.csv?state=deleted', (string) $deleted->query('//*[@data-header-link="export"]/@href')->item(0)?->nodeValue);

        $this->browser($owner, 'POST', "$base/$id/restore");
        self::assertSame(['complained'], $list->activeReasons($tenant->id, (string) $list->hashOf('pat@example.com')));
        $this->browser($owner, 'POST', "$base/$id/delete");

        $confirm = $this->dom($this->browser($owner, 'GET', "$base/$id/delete-permanently"));
        self::assertStringContainsString('The address itself', (string) $confirm->query('//body')->item(0)?->textContent);
        $token = (string) $confirm->query('//input[@name="confirm_token"]/@value')->item(0)?->nodeValue;
        $this->browser($owner, 'POST', "$base/$id/delete-permanently", ['confirm_token' => $token, 'confirm_name' => 'someone@example.com']);
        self::assertNotNull($this->db->value('SELECT id FROM suppressions'), 'Typed the wrong address: nothing is erased.');
        $this->browser($owner, 'POST', "$base/$id/delete-permanently", ['confirm_token' => $token, 'confirm_name' => 'pat@example.com']);
        self::assertNull($this->db->value('SELECT id FROM suppressions'));
    }

    public function testTheImportReportsEverySkippedRowAndTheExportDownloadsACsvFile(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner'));
        $base = "/tenants/{$tenant->publicId}/suppressions";

        $form = $this->dom($this->browser($owner, 'GET', "$base/import"));
        self::assertSame('#f-csv', $form->query('//input[@type="file"]/@data-file-into')->item(0)?->nodeValue, 'A chosen file is read into the text box in the browser.');
        self::assertSame(0, $form->query('//form[@enctype]')->length, 'The form posts text, never a file upload.');
        $empty = $this->browser($owner, 'POST', "$base/import", ['csv' => '', 'reason' => 'manual', 'note' => '']);
        self::assertSame(422, $empty->status);
        self::assertStringContainsString('Paste the CSV', (string) $this->dom($empty)->query('//*[@data-error-for="csv"]')->item(0)?->textContent);

        $done = $this->browser($owner, 'POST', "$base/import", ['csv' => "email,reason,note\nann@example.com,hard bounce,Old provider\nbroken,manual,\nbob@example.com,,\n", 'reason' => 'unsubscribed', 'note' => 'Spring list']);
        self::assertSame(200, $done->status, $done->body);
        $report = $this->dom($done);
        self::assertSame(['3', '2', '0', '1'], [
            trim((string) $report->query('//*[@data-report="rows"]')->item(0)?->textContent),
            trim((string) $report->query('//*[@data-report="added"]')->item(0)?->textContent),
            trim((string) $report->query('//*[@data-report="already_suppressed"]')->item(0)?->textContent),
            trim((string) $report->query('//*[@data-report="skipped"]')->item(0)?->textContent),
        ]);
        self::assertSame(['Line 3 broken Not a valid e-mail address.'], $this->texts($report, '//*[@data-skipped]//tbody/tr'));
        self::assertSame(['Imported: 2 added, 0 already suppressed, 1 skipped.'], $this->texts($report, '//*[@data-toast="error"]/span'));
        self::assertSame('', trim((string) $report->query('//textarea[@name="csv"]')->item(0)?->textContent), 'The text box is emptied after an import.');
        $reasons = $this->texts($this->dom($this->browser($owner, 'GET', $base)), '//tr[@data-row]/td[2]');
        sort($reasons); // Both rows share a millisecond, so their order in the list is the ids' random part.
        self::assertSame(['Hard bounce', 'Unsubscribed'], $reasons);

        $download = $this->browser($owner, 'GET', "$base/export.csv");
        self::assertSame(200, $download->status);
        self::assertSame('text/csv; charset=utf-8', $download->headers['Content-Type']);
        self::assertMatchesRegularExpression('/^attachment; filename="suppressions-tnt_[0-9A-Z]{26}-active-\d{8}\.csv"$/', $download->headers['Content-Disposition']);
        self::assertSame('no-store', $download->headers['Cache-Control']);
        self::assertSame(3, count(explode("\n", trim($download->body))));
        self::assertStringContainsString("\nann@example.com,hard_bounced,import,\"Old provider\",", $download->body);
        self::assertStringContainsString("\nbob@example.com,unsubscribed,import,\"Spring list\",", $download->body);
    }

    public function testMembersSuppressViewersOnlyReadAndExport(): void
    {
        $tenant = $this->tenant('Acme');
        $id = $this->services->suppressionService()->create($this->operatorActor(), $tenant->publicId, ['email' => 'pat@example.com'])->publicId;
        $base = "/tenants/{$tenant->publicId}/suppressions";

        $member = $this->signIn($this->member($tenant, 'member'));
        $x = $this->dom($this->browser($member, 'GET', $base));
        self::assertSame(['Import CSV', 'Export CSV', 'Create suppression'], $this->texts($x, '//*[@data-header-actions]/a'));
        self::assertSame(['Edit'], $this->texts($x, "//*[@data-kebab-for='$id']//*[@role='menuitem']"), 'Members do not release addresses.');

        $viewer = $this->signIn($this->member($tenant, 'viewer'));
        $v = $this->dom($this->browser($viewer, 'GET', $base));
        self::assertSame(['pat@example.com'], $this->texts($v, '//tr[@data-row]/td[1]'));
        self::assertSame(['Export CSV'], $this->texts($v, '//*[@data-header-actions]/a'));
        self::assertSame(0, $v->query('//*[@data-kebab]')->length);
        self::assertSame(200, $this->browser($viewer, 'GET', "$base/export.csv")->status);
        $refused = $this->browser($viewer, 'POST', "$base/import", ['csv' => "x@example.com\n", 'reason' => 'manual', 'note' => '']);
        self::assertStringContainsString('suppressions:write', $refused->body);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM suppressions'));
    }

    public function testAnotherTenantsSuppressionPagesDoNotExist(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $id = $this->services->suppressionService()->create($this->operatorActor(), $theirs->publicId, ['email' => 'secret.person@example.com'])->publicId;
        $owner = $this->signIn($this->member($mine, 'owner'));
        foreach (["/tenants/{$theirs->publicId}/suppressions", "/tenants/{$theirs->publicId}/suppressions/export.csv", "/tenants/{$theirs->publicId}/suppressions/import", "/tenants/{$mine->publicId}/suppressions/$id/edit", "/tenants/{$theirs->publicId}/suppressions/$id/edit"] as $page) {
            $response = $this->browser($owner, 'GET', $page);
            self::assertSame(404, $response->status, $page);
            self::assertStringNotContainsString('secret.person', $response->body, $page);
        }
        foreach (['delete', 'delete-permanently'] as $modal) {
            self::assertStringNotContainsString('secret.person', $this->browser($owner, 'GET', "/tenants/{$mine->publicId}/suppressions/$id/$modal")->body);
        }
        $this->browser($owner, 'POST', "/tenants/{$mine->publicId}/suppressions/$id/delete");
        $this->browser($owner, 'POST', "/tenants/{$theirs->publicId}/suppressions/import", ['csv' => "sneaky@example.com\n", 'reason' => 'manual', 'note' => '']);
        self::assertSame([null], array_column($this->db->rows('SELECT deleted_at FROM suppressions'), 'deleted_at'), 'Nothing of theirs changed.');
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM suppressions'));
    }
}
