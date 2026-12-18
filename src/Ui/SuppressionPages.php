<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Suppressions\Suppression;
use Mailkern\Tenancy\Scope;

/**
 * The suppressions' own pages beside the shared resource pages: the CSV import (paste the text or choose a
 * file, which the browser reads into the text box, so the form posts text and the server never takes a
 * file upload) with its report, and the CSV export as a file download. Both through the API.
 */
final class SuppressionPages
{
    public function __construct(private readonly ResourcePages $suppressions, private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        $base = $this->suppressions->definition()->routeBase;
        return [['GET', "$base/import", 'importForm'], ['POST', "$base/import", 'import'], ['GET', "$base/export.csv", 'export']];
    }

    /** @param array<string, string> $params */
    public function importForm(Request $r, array $params, UiContext $ctx): Response
    {
        $reach = $ctx->call('suppressions.list', ['tenant' => $params['tenant']], ['limit' => 1]);
        if (!$reach->ok()) {
            return $this->pages->failure($ctx, $reach);
        }
        if (!$ctx->can(Scope::SUPPRESSIONS_WRITE, $params['tenant'])) {
            // QA report 16: a form the role cannot send is not shown live.
            return $this->pages->failure($ctx, new ApiResult(403, ['detail' => 'Your role in this tenant does not include adding suppressions. Ask an owner of the tenant if you need it.']));
        }
        return $this->form($ctx, $params, ['reason' => 'manual', 'note' => '', 'csv' => ''], [], null);
    }

    /** @param array<string, string> $params */
    public function import(Request $r, array $params, UiContext $ctx): Response
    {
        $values = ['csv' => $r->formString('csv'), 'reason' => $r->formString('reason') ?: 'manual', 'note' => $r->formString('note')];
        $result = $ctx->call('suppressions.import', ['tenant' => $params['tenant']], [], $values);
        if ($result->status === 422) {
            return $this->form($ctx, $params, $values, FormInput::errors($result), null, 422);
        }
        if (!$result->ok()) {
            return $this->form($ctx, $params, $values, ['' => (string) ($result->body['detail'] ?? 'The import failed.')], null, $result->status);
        }
        $report = (array) $result->body;
        $skipped = count((array) $report['skipped']);
        $this->pages->notify($ctx, $skipped === 0 ? 'ok' : 'error', sprintf('Imported: %d added, %d already suppressed, %d skipped.', $report['added'], $report['already_suppressed'], $skipped));
        // The report replaces the text: the same file imported again only adds what is new.
        return $this->form($ctx, $params, ['csv' => '', 'reason' => $values['reason'], 'note' => $values['note']], [], $report);
    }

    /** @param array<string, string> $params */
    public function export(Request $r, array $params, UiContext $ctx): Response
    {
        $state = ($r->query['state'] ?? '') === 'deleted' ? 'deleted' : 'active';
        $result = $ctx->call('suppressions.export', ['tenant' => $params['tenant']], ['state' => $state]);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $filename = preg_replace('/[^A-Za-z0-9._-]/', '', (string) $result->body['filename']) ?: 'suppressions.csv';
        return new Response(200, (string) $result->body['csv'], [
            'Content-Type' => 'text/csv; charset=utf-8',
            'Content-Disposition' => 'attachment; filename="' . $filename . '"',
            'Cache-Control' => 'no-store',
            'X-Content-Type-Options' => 'nosniff',
        ]);
    }

    /**
     * @param array<string, string> $params
     * @param array<string, string> $values
     * @param array<string, string> $errors
     * @param array<string, mixed>|null $report
     */
    private function form(UiContext $ctx, array $params, array $values, array $errors, ?array $report, int $status = 200): Response
    {
        $def = $this->suppressions->definition();
        return $this->pages->page($ctx, 'suppressions/import.twig', [
            'title' => 'Import suppressions',
            'values' => $values,
            'errors' => $errors,
            'report' => $report,
            'reasons' => Suppression::REASON_LABELS,
            'base' => $def->basePath($params),
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'suppressions'),
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
        ], $status);
    }
}
