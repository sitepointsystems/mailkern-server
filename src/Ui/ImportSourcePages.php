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
 * "Import sources" of a tenant (#1095): the card "Microsoft 365 app", where its owners enter the app its mailboxes are
 * imported from Microsoft 365 with, once for all of them. Everything goes through import_settings.get, .update and
 * .test_app, which only owners reach.
 *
 * Test asks Microsoft about the IDs as they stand in the form, saved or not, and answers on the page with the form as
 * it was typed: nothing is saved by a test.
 */
final class ImportSourcePages
{
    /** A save from a version that moved on: the words of a stale tenant edit (ResourcePages::update). */
    public const string STALE = 'Someone changed this app after you opened it. Check the values below and save again.';

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', '/tenants/{tenant}/import-sources', 'index'],
            ['POST', '/tenants/{tenant}/import-sources/microsoft-365', 'saveMicrosoft365'],
            ['POST', '/tenants/{tenant}/import-sources/microsoft-365/test', 'testMicrosoft365'],
        ];
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->render($params['tenant'], $ctx);
    }

    /**
     * Saves the two IDs, with the version the page showed; "Use the mail server's app" takes the tenant's own away.
     *
     * @param array<string, string> $params
     */
    public function saveMicrosoft365(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $form = self::form($r);
        $clear = $r->formString('clear') === '1';
        $result = $ctx->call('import_settings.update', ['tenant' => $tenant], [], ['microsoft_365' => $clear ? null : $form], ['if-match' => '"v' . (int) $r->formString('_version') . '"']);
        if ($result->status === 422) {
            return $this->render($tenant, $ctx, $form, self::errors($result), status: 422);
        }
        if ($result->status === 412) {
            // The form again, with the app as it is now.
            return $this->render($tenant, $ctx, errors: ['' => self::STALE], status: 412);
        }
        if ($result->status === 403 || $result->status === 404) {
            return $this->pages->failure($ctx, $result);
        }
        $this->pages->notify($ctx, $result->ok() ? 'ok' : 'error', match (true) {
            !$result->ok() => (string) ($result->body['detail'] ?? 'That did not work.'),
            $clear => 'Your Microsoft 365 app is removed here. New imports use the mail server\'s own app; one under way goes on with yours.',
            default => 'Microsoft 365 app saved. Every new import from Microsoft 365 uses it, from now on.',
        });
        return Response::redirect(self::base($tenant));
    }

    /** @param array<string, string> $params */
    public function testMicrosoft365(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $form = self::form($r);
        $result = $ctx->call('import_settings.test_app', ['tenant' => $tenant], [], ['microsoft_365' => $form]);
        // The version the page showed, not today's: a save after the test still notices a change made meanwhile.
        $version = (int) $r->formString('_version');
        return match ($result->status) {
            200 => $this->render($tenant, $ctx, $form, test: $result->body, version: $version),
            422 => $this->render($tenant, $ctx, $form, self::errors($result), version: $version, status: 422),
            429, 503 => $this->render($tenant, $ctx, $form, ['' => (string) ($result->body['detail'] ?? 'The test did not work. Try again in a minute.')], version: $version, status: $result->status),
            default => $this->pages->failure($ctx, $result),
        };
    }

    /**
     * @param array{client_id: string, tenant: string}|null $form what was typed; null for the app as it is saved
     * @param array<string, string> $errors
     * @param array<string, mixed>|null $test the answer of a test
     */
    private function render(string $tenant, UiContext $ctx, ?array $form = null, array $errors = [], ?array $test = null, ?int $version = null, int $status = 200): Response
    {
        $parent = $this->pages->tenantContext($ctx, $tenant, 'import_sources');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        $settings = $ctx->call('import_settings.get', ['tenant' => $tenant]);
        if (!$settings->ok()) {
            return $this->pages->failure($ctx, $settings);
        }
        $app = $settings->body['microsoft_365'];
        return $this->pages->page($ctx, 'import_sources/index.twig', [
            'title' => 'Import sources of ' . $parent['name'],
            'active_nav' => Pages::tenantNav($ctx, $tenant),
            'parent' => $parent,
            'base' => self::base($tenant),
            'mailboxes_href' => '/tenants/' . rawurlencode($tenant) . '/mailboxes',
            'can_write' => $ctx->can(Scope::MAILBOX_IMPORTS_WRITE, $tenant),
            'settings' => $settings->body,
            'version' => $version ?? $settings->body['version'],
            'form' => $form ?? ['client_id' => (string) ($app['client_id'] ?? ''), 'tenant' => (string) ($app['tenant'] ?? '')],
            'errors' => $errors,
            'test' => $test,
        ], $status);
    }

    /** @return array{client_id: string, tenant: string} */
    private static function form(Request $r): array
    {
        return ['client_id' => trim($r->formString('client_id')), 'tenant' => trim($r->formString('tenant'))];
    }

    /** @return array<string, string> the refusal by field, or '' for the whole form */
    private static function errors(ApiResult $result): array
    {
        $all = FormInput::errors($result);
        // /microsoft_365/tenant comes as both "microsoft_365" and "tenant": the field's own is the one shown
        $errors = array_intersect_key($all, ['client_id' => true, 'tenant' => true]);
        return $errors === [] ? ['' => (string) reset($all)] : $errors;
    }

    private static function base(string $tenant): string
    {
        return '/tenants/' . rawurlencode($tenant) . '/import-sources';
    }
}
