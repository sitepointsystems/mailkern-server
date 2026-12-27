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
 * "Domain icons" of a tenant (#1425): its owners turn the icons from logo.dev on or off, set the monthly credit cap and
 * paste the tenant's own logo.dev secret key, with what is sent to logo.dev said beside the switch, and
 * keep the tenant's own list of domains never to look up (#1492), one a line. A tenant that never chose is shown as on
 * (#2227): it runs on the operator key below while that is on.
 * Everything goes through domain_icons.get, .update, .key_delete and .remove_icons (#1495, offered while icons are
 * stored), which only owners reach.
 *
 * The key field is always empty: the page says only that a key is set, since when and by whom, never the key. A save
 * with the field empty keeps the key as it is. A form refused or answered with an error is shown again with the key
 * field empty, so the key is not written back into the page.
 *
 * The platform's "Domain icons" (#1498) at /platform/domain-icons, for platform operators only: the operator key that
 * every tenant without a key of its own runs on, with its switch, source and the monthly caps of that shared account,
 * through platform_domain_icons.get, .update and .key_delete. The key field behaves as on a tenant's page.
 */
final class DomainIconPages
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
            ['GET', '/tenants/{tenant}/domain-icons', 'index'],
            ['POST', '/tenants/{tenant}/domain-icons', 'save'],
            ['POST', '/tenants/{tenant}/domain-icons/key-remove', 'removeKey'],
            ['POST', '/tenants/{tenant}/domain-icons/remove-icons', 'removeIcons'],
            // #1498: the platform operator's key, operators only (platform_domain_icons.*)
            ['GET', self::PLATFORM, 'platform'],
            ['POST', self::PLATFORM, 'platformSave'],
            ['POST', self::PLATFORM . '/key-remove', 'platformRemoveKey'],
        ];
    }

    /** The operator key's page (#1498). */
    public const string PLATFORM = '/platform/domain-icons';

    /** @param array<string, string> $params */
    public function platform(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->renderPlatform($ctx);
    }

    /**
     * Saves the operator key's switch, source, caps and, when one was pasted, the key.
     *
     * @param array<string, string> $params
     */
    public function platformSave(Request $r, array $params, UiContext $ctx): Response
    {
        $form = [
            'enabled' => $r->formString('enabled') === '1',
            'source' => $r->formString('source') === 'cdn_test' ? 'cdn_test' : 'api',
            'monthly_credit_cap' => trim($r->formString('monthly_credit_cap')),
            'monthly_request_cap' => trim($r->formString('monthly_request_cap')),
        ];
        $body = [
            'enabled' => $form['enabled'],
            'source' => $form['source'],
            'monthly_credit_cap' => self::number($form['monthly_credit_cap']),
            'monthly_request_cap' => self::number($form['monthly_request_cap']),
        ];
        $key = trim($r->formString('key'));
        if ($key !== '') {
            $body['key'] = $key;
        }
        $version = (int) $r->formString('_version');
        $result = $ctx->call('platform_domain_icons.update', [], [], $body, ['if-match' => '"v' . $version . '"']);
        if ($result->status === 422) {
            return $this->renderPlatform($ctx, $form, self::errors($result), $version, 422, $key !== '');
        }
        if ($result->status === 412) {
            return $this->renderPlatform($ctx, errors: ['' => self::STALE], status: 412, keyTyped: $key !== '');
        }
        if ($result->status === 429 || $result->status === 503) {
            return $this->renderPlatform($ctx, $form, ['' => (string) ($result->body['detail'] ?? 'That did not work. Try again in a minute.')], $version, $result->status, $key !== '');
        }
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $this->pages->notify($ctx, 'ok', match (true) {
            !$result->body['enabled'] => 'Operator key saved. It is off: tenants without a key of their own look nothing up.',
            !$result->body['key']['set'] => 'Operator key saved. It is on, but nothing is looked up until you add the logo.dev key.',
            !$result->body['active'] => 'Operator key saved. It is on, but nothing is looked up until you replace the key that logo.dev refused.',
            default => 'Operator key saved. Every tenant without a key of its own now runs on this logo.dev account, unless its owner switched domain icons off.',
        });
        return Response::redirect(self::PLATFORM);
    }

    /** @param array<string, string> $params */
    public function platformRemoveKey(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('platform_domain_icons.key_delete');
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $this->pages->notify($ctx, 'ok', 'The operator key is removed here. Tenants without a key of their own look nothing up until one is set again; the icons found so far stay. The key still works at logo.dev until you rotate it there.');
        return Response::redirect(self::PLATFORM);
    }

    /**
     * @param array{enabled: bool, source: string, monthly_credit_cap: string, monthly_request_cap: string}|null $form
     * @param array<string, string> $errors
     * @param bool $keyTyped whether the refused save carried a key: the page says it was not saved, never the key
     */
    private function renderPlatform(UiContext $ctx, ?array $form = null, array $errors = [], ?int $version = null, int $status = 200, bool $keyTyped = false): Response
    {
        $settings = $ctx->call('platform_domain_icons.get');
        if (!$settings->ok()) {
            return $this->pages->failure($ctx, $settings);
        }
        $cap = $settings->body['monthly_credit_cap'];
        $requestCap = $settings->body['monthly_request_cap'];
        return $this->pages->page($ctx, 'domain_icons/platform.twig', [
            'title' => 'Domain icons: the operator key',
            'active_nav' => 'domain_icons',
            'base' => self::PLATFORM,
            'settings' => $settings->body,
            'version' => $version ?? $settings->body['version'],
            'form' => $form ?? [
                'enabled' => $settings->body['enabled'],
                'source' => $settings->body['source'],
                'monthly_credit_cap' => $cap === null ? '' : (string) $cap,
                'monthly_request_cap' => $requestCap === null ? '' : (string) $requestCap,
            ],
            'errors' => $errors,
            'key_not_saved' => $keyTyped,
        ], $status);
    }

    private static function number(string $v): ?int
    {
        return match (true) {
            $v === '' => null,
            preg_match('/\A\d{1,9}\z/', $v) === 1 => (int) $v,
            default => -1, // refused by the service, under its field
        };
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->render($params['tenant'], $ctx);
    }

    /**
     * Saves the switch, the cap and, when one was pasted, the key, with the version the page showed.
     *
     * @param array<string, string> $params
     */
    public function save(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $form = [
            'enabled' => $r->formString('enabled') === '1',
            'source' => $r->formString('source') === 'cdn_test' ? 'cdn_test' : 'api',
            'monthly_credit_cap' => trim($r->formString('monthly_credit_cap')),
            'monthly_request_cap' => trim($r->formString('monthly_request_cap')),
            'never_look_up' => $r->formString('never_look_up'),
        ];
        $number = static fn (string $v): ?int => match (true) {
            $v === '' => null,
            preg_match('/\A\d{1,9}\z/', $v) === 1 => (int) $v,
            default => -1, // refused by the service, under its field
        };
        $body = [
            'enabled' => $form['enabled'],
            'source' => $form['source'],
            'monthly_credit_cap' => $number($form['monthly_credit_cap']),
            // one domain a line; blank lines are no entry (#1492)
            'never_look_up' => array_values(array_filter(array_map('trim', preg_split('/\R/', $form['never_look_up']) ?: []), static fn (string $l): bool => $l !== '')),
        ];
        if ($form['source'] === 'cdn_test' || $r->formString('monthly_request_cap') !== '') {
            $body['monthly_request_cap'] = $number($form['monthly_request_cap']);
        }
        $key = trim($r->formString('key'));
        if ($key !== '') {
            $body['key'] = $key;
        }
        $result = $ctx->call('domain_icons.update', ['tenant' => $tenant], [], $body, ['if-match' => '"v' . (int) $r->formString('_version') . '"']);
        $version = (int) $r->formString('_version');
        if ($result->status === 422) {
            return $this->render($tenant, $ctx, $form, self::errors($result), $version, 422, $key !== '');
        }
        if ($result->status === 412) {
            return $this->render($tenant, $ctx, errors: ['' => self::STALE], status: 412, keyTyped: $key !== '');
        }
        if ($result->status === 429 || $result->status === 503 || $result->status === 409) {
            return $this->render($tenant, $ctx, $form, ['' => (string) ($result->body['detail'] ?? 'That did not work. Try again in a minute.')], $version, $result->status, $key !== '');
        }
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $this->pages->notify($ctx, 'ok', match (true) {
            !$result->body['enabled'] => 'Domain icons saved. They are off: nothing is sent to logo.dev.',
            $result->body['shared_account'] => 'Domain icons saved. They are on, with the server\'s shared logo.dev account.',
            !$result->body['key']['set'] => 'Domain icons saved. They are on, but nothing is looked up until you add your logo.dev secret key.',
            !$result->body['active'] => 'Domain icons saved. They are on, but nothing is looked up until you replace the key that logo.dev refused.',
            default => 'Domain icons saved. The mail server looks up the icons of the domains it has none for, a few at a time.',
        });
        return Response::redirect(self::base($tenant));
    }

    /** @param array<string, string> $params */
    public function removeKey(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $result = $ctx->call('domain_icons.key_delete', ['tenant' => $tenant]);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $this->pages->notify($ctx, 'ok', 'Your logo.dev key is removed here. '
            . ($result->body['shared_account'] ? 'Domain icons go on with the server\'s shared logo.dev account' : 'Nothing is looked up until you add one again')
            . '; the icons found so far stay. The key still works at logo.dev until you rotate it there.');
        return Response::redirect(self::base($tenant));
    }

    /**
     * Remove icons (#1495): only with the box ticked that says it cannot be undone. It turns the setting off too.
     *
     * @param array<string, string> $params
     */
    public function removeIcons(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        if ($r->formString('confirm') !== '1') {
            return $this->render($tenant, $ctx, errors: ['remove' => 'Tick the box to confirm: removed icons cannot be brought back.'], status: 422);
        }
        $result = $ctx->call('domain_icons.remove_icons', ['tenant' => $tenant], [], ['confirm' => true]);
        if ($result->status === 503) {
            return $this->render($tenant, $ctx, errors: ['remove' => (string) ($result->body['detail'] ?? 'That did not work. Try again in a minute.')], status: 503);
        }
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $this->pages->notify($ctx, 'ok', 'The icons are removed, and domain icons are off. The webmail shows initials. Turning them on again looks every icon up anew.');
        return Response::redirect(self::base($tenant));
    }

    /**
     * @param array{enabled: bool, source: string, monthly_credit_cap: string, monthly_request_cap: string, never_look_up: string}|null $form what was sent; null for the setting as saved
     * @param array<string, string> $errors
     * @param bool $keyTyped whether the refused save carried a key: the page says it was not saved, never the key
     */
    private function render(string $tenant, UiContext $ctx, ?array $form = null, array $errors = [], ?int $version = null, int $status = 200, bool $keyTyped = false): Response
    {
        $parent = $this->pages->tenantContext($ctx, $tenant, 'domain_icons');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        $settings = $ctx->call('domain_icons.get', ['tenant' => $tenant]);
        if (!$settings->ok()) {
            return $this->pages->failure($ctx, $settings);
        }
        $cap = $settings->body['monthly_credit_cap'];
        $requestCap = $settings->body['monthly_request_cap'];
        return $this->pages->page($ctx, 'domain_icons/index.twig', [
            'title' => 'Domain icons of ' . $parent['name'],
            'active_nav' => Pages::tenantNav($ctx, $tenant),
            'parent' => $parent,
            'base' => self::base($tenant),
            'can_write' => $ctx->can(Scope::DOMAIN_ICONS_WRITE, $tenant),
            'settings' => $settings->body,
            'version' => $version ?? $settings->body['version'],
            'form' => $form ?? [
                'enabled' => $settings->body['enabled'],
                'source' => $settings->body['source'],
                'monthly_credit_cap' => $cap === null ? '' : (string) $cap,
                'monthly_request_cap' => $requestCap === null ? '' : (string) $requestCap,
                'never_look_up' => implode("\n", $settings->body['never_look_up']),
            ],
            'errors' => $errors,
            'key_not_saved' => $keyTyped,
        ], $status);
    }

    /** @return array<string, string> the refusal by field, or '' for the whole form */
    private static function errors(ApiResult $result): array
    {
        $all = FormInput::errors($result);
        $errors = array_intersect_key($all, ['enabled' => true, 'source' => true, 'monthly_credit_cap' => true, 'monthly_request_cap' => true, 'never_look_up' => true, 'key' => true]);
        return $errors === [] ? ['' => (string) reset($all)] : $errors;
    }

    private static function base(string $tenant): string
    {
        return '/tenants/' . rawurlencode($tenant) . '/domain-icons';
    }
}
