<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Ai\TenantAiSettings;
use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Tenancy\Scope;

/**
 * "AI assist" of a tenant (#1465, plan #1433 S1): its owners paste the tenant's own OpenRouter key, pick the model from
 * OpenRouter's list with its prices, set the monthly cap, zero-retention providers only and the region, and read the
 * plain statement of what is sent where. The key is the opt-in: there is no switch.
 * Everything goes through tenant_ai.get, .models, .update and .key_delete, which only owners reach.
 *
 * The key field is always empty: the page says only that a key is set, since when and by whom, never the key. A save
 * with the field empty keeps the key as it is. A form refused or answered with an error is shown again with the key
 * field empty, so the key is not written back into the page.
 */
final class TenantAiPages
{
    /** A save from a version that moved on: the words of a stale tenant edit (ResourcePages::update). */
    public const string STALE = 'Someone changed this setting after you opened it. Check the values below and save again.';

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', '/tenants/{tenant}/ai-assist', 'index'],
            ['POST', '/tenants/{tenant}/ai-assist', 'save'],
            ['POST', '/tenants/{tenant}/ai-assist/key-remove', 'removeKey'],
        ];
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->render($params['tenant'], $ctx);
    }

    /**
     * Saves the model, the cap, zero retention, the region and, when one was pasted, the key, with the version the page
     * showed.
     *
     * @param array<string, string> $params
     */
    public function save(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $form = [
            'model' => trim($r->formString('model')),
            'monthly_cap_usd' => trim($r->formString('monthly_cap_usd')),
            'zero_retention' => $r->formString('zero_retention') === '1',
            'region' => $r->formString('region') === 'eu' ? 'eu' : 'global',
        ];
        $cap = $form['monthly_cap_usd'];
        $body = [
            'monthly_cap_usd' => match (true) {
                $cap === '' => null, // refused by the service as required, under its field
                preg_match('/\A\d{1,9}(\.\d{1,2})?\z/', $cap) === 1 => (float) $cap,
                default => -1, // refused by the service, under its field
            },
            'zero_retention' => $form['zero_retention'],
            'region' => $form['region'],
        ];
        // no model picked yet is not an error (#1679): the key and the rest are kept, and AI assist stays off until one is
        if ($form['model'] !== '') {
            $body['model'] = $form['model'];
        }
        $key = trim($r->formString('key'));
        if ($key !== '') {
            $body['key'] = $key;
        }
        $version = (int) $r->formString('_version');
        $result = $ctx->call('tenant_ai.update', ['tenant' => $tenant], [], $body, ['if-match' => '"v' . $version . '"']);
        if ($result->status === 422) {
            return $this->render($tenant, $ctx, $form, self::errors($result), $version, 422);
        }
        if ($result->status === 412) {
            return $this->render($tenant, $ctx, errors: ['' => self::STALE], status: 412);
        }
        if ($result->status === 429 || $result->status === 503 || $result->status === 409) {
            return $this->render($tenant, $ctx, $form, ['' => (string) ($result->body['detail'] ?? 'That did not work. Try again in a minute.')], $version, $result->status);
        }
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $check = $result->body['key_check'];
        $this->pages->notify($ctx, 'ok', match (true) {
            !$result->body['key']['set'] => 'AI assist saved. No OpenRouter key is set, so AI assist stays off for everyone.',
            $result->body['model'] === null => 'AI assist saved' . ($check === null ? '' : ', and OpenRouter took the key') . '. No model is picked yet, so AI assist stays off for everyone: pick a model to turn it on.',
            $check === null => 'AI assist saved.',
            $check['limit_usd'] === null => 'AI assist saved, and OpenRouter took the key: AI assist is on for everyone in the organisation. The key has no limit of its own at OpenRouter; setting one there too is a second guard.',
            default => 'AI assist saved, and OpenRouter took the key: AI assist is on for everyone in the organisation. OpenRouter says the key has a limit of ' . self::money((float) $check['limit_usd'])
                . ($check['limit_remaining_usd'] === null ? '' : ', with ' . self::money((float) $check['limit_remaining_usd']) . ' left') . '.',
        });
        return Response::redirect(self::base($tenant));
    }

    /** @param array<string, string> $params */
    public function removeKey(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $result = $ctx->call('tenant_ai.key_delete', ['tenant' => $tenant]);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $this->pages->notify($ctx, 'ok', 'Your OpenRouter key is removed here: AI assist is off for everyone from their next session refresh. The key still works at OpenRouter until you delete it there.');
        return Response::redirect(self::base($tenant));
    }

    /**
     * @param array{model: string, monthly_cap_usd: string, zero_retention: bool, region: string}|null $form what was sent; null for the setting as saved
     * @param array<string, string> $errors
     */
    private function render(string $tenant, UiContext $ctx, ?array $form = null, array $errors = [], ?int $version = null, int $status = 200): Response
    {
        $parent = $this->pages->tenantContext($ctx, $tenant, 'ai_assist');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        $settings = $ctx->call('tenant_ai.get', ['tenant' => $tenant]);
        if (!$settings->ok()) {
            return $this->pages->failure($ctx, $settings);
        }
        $s = $settings->body;
        $list = $ctx->call('tenant_ai.models', ['tenant' => $tenant]);
        $models = $list->ok() ? array_map(static fn (array $m): array => $m + [
            'label' => $m['name'] . ' (' . self::money((float) $m['prompt_usd_per_million']) . ' in, ' . self::money((float) $m['completion_usd_per_million']) . ' out per million tokens'
                . ($m['context_length'] === null ? '' : ', ' . number_format((int) $m['context_length'], 0, '.', ',') . ' tokens of context') . ')',
        ], array_values((array) $list->body['data'])) : null;
        $chosen = null;
        foreach ($models ?? [] as $m) {
            if ($s['model'] !== null && $m['id'] === $s['model']) {
                $chosen = $m;
            }
        }
        $provider = $chosen['provider'] ?? ($s['provider'] === null ? 'the maker of the model you pick' : (string) $s['provider']);
        // the picker's options by provider, each provider's models in OpenRouter's order (#1661)
        $groups = [];
        foreach ($models ?? [] as $m) {
            $groups[(string) $m['provider']][] = $m;
        }
        uksort($groups, static fn (int|string $a, int|string $b): int => strnatcasecmp((string) $a, (string) $b));
        return $this->pages->page($ctx, 'tenant_ai/index.twig', [
            'title' => 'AI assist of ' . $parent['name'],
            'active_nav' => Pages::tenantNav($ctx, $tenant),
            'parent' => $parent,
            'base' => self::base($tenant),
            'can_write' => $ctx->can(Scope::TENANT_AI_WRITE, $tenant),
            'settings' => $s,
            'models' => $models,
            'model_groups' => $groups,
            'model_ids' => array_column($models ?? [], 'id'),
            'chosen' => $chosen,
            'provider' => $provider,
            'statement' => TenantAiSettings::statement($provider),
            'spent' => self::money((float) $s['usage']['spent_usd']),
            'cap' => self::money((float) $s['monthly_cap_usd']),
            'renews' => (new \DateTimeImmutable((string) $s['usage']['renews_on']))->format('j F'),
            'version' => $version ?? $s['version'],
            'form' => $form ?? [
                'model' => (string) $s['model'],
                'monthly_cap_usd' => number_format((float) $s['monthly_cap_usd'], 2, '.', ''),
                'zero_retention' => $s['zero_retention'],
                'region' => $s['region'],
            ],
            'errors' => $errors,
        ], $status);
    }

    /** US dollars as the page writes them: $10.00, $0.0008. */
    private static function money(float $usd): string
    {
        if ($usd > 0 && $usd < 0.01) {
            return '$' . rtrim(number_format($usd, 6, '.', ''), '0');
        }
        return '$' . number_format($usd, 2, '.', ',');
    }

    /** @return array<string, string> the refusal by field, or '' for the whole form */
    private static function errors(ApiResult $result): array
    {
        $all = FormInput::errors($result);
        $errors = array_intersect_key($all, ['model' => true, 'monthly_cap_usd' => true, 'zero_retention' => true, 'region' => true, 'key' => true]);
        return $errors === [] ? ['' => (string) reset($all)] : $errors;
    }

    private static function base(string $tenant): string
    {
        return '/tenants/' . rawurlencode($tenant) . '/ai-assist';
    }
}
