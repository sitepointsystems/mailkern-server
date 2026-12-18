<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Tenancy\Scope;

/**
 * A tenant's *eDiscovery* page (M8.4, #469): the case, which mailboxes (all, or the ones chosen), the conditions,
 * and whether what litigation holds kept is searched; then the hits a page at a time, and "Export" of the same
 * query as a ZIP, a part at a time. Through discovery.search and discovery.export, so the owners only, and each
 * search and export is audited by the API. No one-time form token: searching or downloading again changes nothing.
 */
final class DiscoveryPages
{
    private const array FIELDS = ['case', 'text', 'from', 'to', 'subject', 'after', 'before', 'held', 'cursor'];
    /** The mailboxes offered to choose from, a page of 100 at a time. */
    private const int MAX_CHOICES = 1000;

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', '/tenants/{tenant}/discovery', 'form'],
            ['POST', '/tenants/{tenant}/discovery', 'search'],
            ['POST', '/tenants/{tenant}/discovery/export', 'export'],
        ];
    }

    /** @param array<string, string> $params */
    public function form(Request $r, array $params, UiContext $ctx): Response
    {
        if (!$ctx->can(Scope::DISCOVERY_READ, $params['tenant'])) {
            return $this->notAllowed($ctx, $params['tenant']);
        }
        return $this->render($ctx, $params['tenant'], ['held' => 'include'], [], [], null);
    }

    /** @param array<string, string> $params */
    public function search(Request $r, array $params, UiContext $ctx): Response
    {
        if (!$ctx->can(Scope::DISCOVERY_READ, $params['tenant'])) {
            return $this->notAllowed($ctx, $params['tenant']);
        }
        [$values, $chosen] = self::values($r);
        $result = $ctx->call('discovery.search', ['tenant' => $params['tenant']], [], self::body($values, $chosen, 100));
        if ($result->status === 422) {
            return $this->render($ctx, $params['tenant'], $values, $chosen, FormInput::errors($result), null, 422);
        }
        if (!$result->ok()) {
            return $this->render($ctx, $params['tenant'], $values, $chosen, ['' => (string) ($result->body['detail'] ?? 'The search did not work.')], null, $result->status);
        }
        return $this->render($ctx, $params['tenant'], $values, $chosen, [], (array) $result->body);
    }

    /** The ZIP, streamed from the API; a refusal before it begins is a page. @param array<string, string> $params */
    public function export(Request $r, array $params, UiContext $ctx): Response
    {
        if (!$ctx->can(Scope::DISCOVERY_READ, $params['tenant'])) {
            return $this->notAllowed($ctx, $params['tenant']);
        }
        [$values, $chosen] = self::values($r);
        $result = $ctx->call('discovery.export', ['tenant' => $params['tenant']], [], self::body($values, $chosen, 200));
        if ($result->stream !== null) {
            return $result->toResponse();
        }
        if ($result->status === 422) {
            return $this->render($ctx, $params['tenant'], $values, $chosen, FormInput::errors($result), null, 422);
        }
        return $this->render($ctx, $params['tenant'], $values, $chosen, ['' => (string) ($result->body['detail'] ?? 'The export did not work.')], null, $result->status >= 400 ? $result->status : 500);
    }

    /**
     * The form's values, and the mailbox ids chosen.
     *
     * @return array{0: array<string, string>, 1: list<string>}
     */
    private static function values(Request $r): array
    {
        $values = [];
        foreach (self::FIELDS as $f) {
            $values[$f] = $r->formString($f);
        }
        $values['held'] = $values['held'] ?: 'include';
        $chosen = [];
        $raw = $r->form['mailboxes'] ?? [];
        foreach (is_array($raw) ? array_slice($raw, 0, 10000) : [] as $id) {
            if (is_string($id) && $id !== '') {
                $chosen[] = $id;
            }
        }
        return [$values, array_values(array_unique($chosen))];
    }

    /**
     * @param array<string, string> $values
     * @param list<string> $chosen
     * @return array<string, mixed>
     */
    private static function body(array $values, array $chosen, int $limit): array
    {
        $body = ['case' => $values['case'], 'held' => $values['held'], 'limit' => $limit];
        foreach (['text', 'from', 'to', 'subject'] as $f) {
            if (trim($values[$f]) !== '') {
                $body[$f] = $values[$f];
            }
        }
        foreach (['after', 'before', 'cursor'] as $f) {
            if ($values[$f] !== '') {
                $body[$f] = $values[$f];
            }
        }
        if ($chosen !== []) {
            $body['mailboxes'] = $chosen;
        }
        return $body;
    }

    /**
     * @param array<string, string> $values
     * @param list<string> $chosen
     * @param array<string, string> $errors
     * @param array<string, mixed>|null $found
     */
    private function render(UiContext $ctx, string $tenant, array $values, array $chosen, array $errors, ?array $found, int $status = 200): Response
    {
        $parent = $this->pages->tenantContext($ctx, $tenant, 'discovery');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        $base = '/tenants/' . rawurlencode($tenant) . '/discovery';
        return $this->pages->page($ctx, 'discovery/index.twig', [
            'title' => 'eDiscovery for ' . $parent['name'],
            'active_nav' => Pages::tenantNav($ctx, $tenant),
            'parent' => $parent,
            'base' => $base,
            'values' => $values + array_fill_keys(self::FIELDS, ''),
            'chosen' => array_flip($chosen),
            'choices' => $this->choices($ctx, $tenant),
            'errors' => $errors,
            'found' => $found,
        ], $status);
    }

    /**
     * The live mailboxes and shared mailboxes to choose from, by address (at most MAX_CHOICES); with none chosen, the
     * search covers all, deleted ones too.
     *
     * @return list<array{id: string, label: string}>
     */
    private function choices(UiContext $ctx, string $tenant): array
    {
        $out = [];
        foreach (['mailboxes.list' => '', 'shared_mailboxes.list' => ' (shared)'] as $op => $suffix) {
            $cursor = null;
            do {
                $page = $ctx->call($op, ['tenant' => $tenant], ['limit' => 100] + ($cursor === null ? [] : ['cursor' => $cursor]));
                if (!$page->ok()) {
                    break;
                }
                foreach ((array) $page->body['data'] as $m) {
                    $out[] = ['id' => (string) $m['id'], 'label' => (string) $m['address'] . $suffix];
                }
                $cursor = $page->body['next_cursor'] ?? null;
            } while ($cursor !== null && count($out) < self::MAX_CHOICES);
        }
        usort($out, static fn (array $a, array $b): int => strcmp($a['label'], $b['label']));
        return array_slice($out, 0, self::MAX_CHOICES);
    }

    private function notAllowed(UiContext $ctx, string $tenant): Response
    {
        if ($this->pages->tenantContext($ctx, $tenant, 'discovery') === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        return $this->pages->failure($ctx, new ApiResult(403, ['detail' => 'eDiscovery searches and exports the mail of every mailbox of the tenant, so only the tenant\'s owners can use it.']));
    }
}
