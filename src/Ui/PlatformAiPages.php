<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;

/**
 * The platform's "AI assist" (#1884, slice S2 of the plan #1880) at /platform/ai-assist, for platform operators only:
 * the OpenRouter key that every tenant without a key of its own runs on, with its switch, model, shared monthly cap,
 * ceiling per tenant, zero retention and region, and who spent what on it this month. Everything goes through
 * platform_ai.get, .models, .update and .key_delete.
 *
 * The key field behaves as on a tenant's page (TenantAiPages): always empty, never written back, and a save with it
 * empty keeps the key.
 */
final class PlatformAiPages
{
    private const string PATH = '/platform/ai-assist';

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', self::PATH, 'index'],
            ['POST', self::PATH, 'save'],
            ['POST', self::PATH . '/key-remove', 'removeKey'],
        ];
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->render($ctx);
    }

    /** @param array<string, string> $params */
    public function save(Request $r, array $params, UiContext $ctx): Response
    {
        $form = [
            'enabled' => $r->formString('enabled') === '1',
            'model' => trim($r->formString('model')),
            'monthly_cap_usd' => trim($r->formString('monthly_cap_usd')),
            'tenant_monthly_cap_usd' => trim($r->formString('tenant_monthly_cap_usd')),
            'zero_retention' => $r->formString('zero_retention') === '1',
            'region' => $r->formString('region') === 'eu' ? 'eu' : 'global',
        ];
        $body = [
            'enabled' => $form['enabled'],
            'monthly_cap_usd' => TenantAiPages::usd($form['monthly_cap_usd']),
            'tenant_monthly_cap_usd' => TenantAiPages::usd($form['tenant_monthly_cap_usd']),
            'zero_retention' => $form['zero_retention'],
            'region' => $form['region'],
        ];
        // as on a tenant's page: no model picked yet is not an error, the key serves no one until one is
        if ($form['model'] !== '') {
            $body['model'] = $form['model'];
        }
        $key = trim($r->formString('key'));
        if ($key !== '') {
            $body['key'] = $key;
        }
        $version = (int) $r->formString('_version');
        $result = $ctx->call('platform_ai.update', [], [], $body, ['if-match' => '"v' . $version . '"']);
        if ($result->status === 422) {
            return $this->render($ctx, $form, TenantAiPages::errors($result), $version, 422, $key !== '');
        }
        if ($result->status === 412) {
            return $this->render($ctx, errors: ['' => TenantAiPages::STALE], status: 412, keyTyped: $key !== '');
        }
        if ($result->status === 429 || $result->status === 503) {
            return $this->render($ctx, $form, ['' => (string) ($result->body['detail'] ?? 'That did not work. Try again in a minute.')], $version, $result->status, $key !== '');
        }
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $this->pages->notify($ctx, 'ok', match (true) {
            !$result->body['enabled'] => 'AI assist saved. The platform\'s key is off: tenants without a key of their own have no AI assist.',
            !$result->body['key']['set'] => 'AI assist saved. It is switched on, but serves no one until you add the OpenRouter key.',
            $result->body['model'] === null => 'AI assist saved. It is switched on, but serves no one until you pick a model.',
            default => 'AI assist saved. Every tenant without a key of its own now has AI assist on the platform\'s key, unless it switched AI assist off.',
        });
        return Response::redirect(self::PATH);
    }

    /** @param array<string, string> $params */
    public function removeKey(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('platform_ai.key_delete');
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $this->pages->notify($ctx, 'ok', 'The platform\'s OpenRouter key is removed here: tenants without a key of their own have no AI assist from their users\' next session refresh. The key still works at OpenRouter until you delete it there.');
        return Response::redirect(self::PATH);
    }

    /**
     * @param array{enabled: bool, model: string, monthly_cap_usd: string, tenant_monthly_cap_usd: string, zero_retention: bool, region: string}|null $form what was sent; null for the setting as saved
     * @param array<string, string> $errors
     * @param bool $keyTyped whether the refused save carried a key: the page says it was not saved, never the key
     */
    private function render(UiContext $ctx, ?array $form = null, array $errors = [], ?int $version = null, int $status = 200, bool $keyTyped = false): Response
    {
        $settings = $ctx->call('platform_ai.get');
        if (!$settings->ok()) {
            return $this->pages->failure($ctx, $settings);
        }
        $s = $settings->body;
        $cap = $s['monthly_cap_usd'];
        return $this->pages->page($ctx, 'tenant_ai/platform.twig', TenantAiPages::picker($ctx->call('platform_ai.models')) + [
            'title' => 'AI assist: the platform\'s key',
            'active_nav' => 'platform_ai',
            'base' => self::PATH,
            'settings' => $s,
            'spent' => TenantAiPages::money((float) $s['usage']['spent_usd']),
            'cap' => $cap === null ? null : TenantAiPages::money((float) $cap),
            'renews' => (new \DateTimeImmutable((string) $s['usage']['renews_on']))->format('j F'),
            'split' => array_map(static fn (array $t): array => ['spent' => TenantAiPages::money((float) $t['spent_usd'])] + $t, $s['usage']['tenants']),
            'version' => $version ?? $s['version'],
            'form' => $form ?? [
                'enabled' => $s['enabled'],
                'model' => (string) $s['model'],
                'monthly_cap_usd' => $cap === null ? '' : number_format((float) $cap, 2, '.', ''),
                'tenant_monthly_cap_usd' => number_format((float) $s['tenant_monthly_cap_usd'], 2, '.', ''),
                'zero_retention' => $s['zero_retention'],
                'region' => $s['region'],
            ],
            'errors' => $errors,
            'key_not_saved' => $keyTyped,
        ], $status);
    }
}
