<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;

/**
 * The platform's "Linked accounts" (#2240) at /platform/linked-accounts, for platform operators only, through
 * platform_linked_accounts.get and .update: the most linked accounts a mailbox may have, empty for no limit, and how
 * many accounts the mail server syncs, with those that wait for a place.
 */
final class PlatformLinkedAccountPages
{
    public const string BASE = '/platform/linked-accounts';
    private const string FIELD = 'max_per_mailbox';

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', self::BASE, 'index'],
            ['POST', self::BASE, 'save'],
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
        $typed = trim($r->formString(self::FIELD));
        // what is not a whole number goes on as 0, which the API refuses in words that fit it; the field keeps what was typed
        $max = $typed === '' ? null : (preg_match('/^[0-9]{1,9}$/D', $typed) === 1 ? (int) $typed : 0);
        $version = (int) $r->formString('_version');
        $result = $ctx->call('platform_linked_accounts.update', [], [], [self::FIELD => $max], ['if-match' => '"v' . $version . '"']);
        if ($result->status === 422) {
            $errors = FormInput::errors($result);
            return $this->render($ctx, $typed, [self::FIELD => $errors[self::FIELD] ?? (string) reset($errors)], $version, 422);
        }
        if ($result->status === 412) {
            return $this->render($ctx, errors: ['' => TenantAiPages::STALE], status: 412);
        }
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $saved = $result->body[self::FIELD];
        $this->pages->notify($ctx, 'ok', $saved === null
            ? 'Saved. A mailbox may have any number of linked accounts.'
            : 'Saved. A mailbox may have at most ' . number_format((int) $saved) . ' linked ' . ($saved === 1 ? 'account' : 'accounts') . '. Accounts linked already keep working.');
        return Response::redirect(self::BASE);
    }

    /** @param array<string, string> $errors */
    private function render(UiContext $ctx, ?string $typed = null, array $errors = [], ?int $version = null, int $status = 200): Response
    {
        $settings = $ctx->call('platform_linked_accounts.get');
        if (!$settings->ok()) {
            return $this->pages->failure($ctx, $settings);
        }
        return $this->pages->page($ctx, 'platform_linked_accounts/index.twig', [
            'title' => 'Linked accounts',
            'active_nav' => 'platform_linked_accounts',
            'base' => self::BASE,
            'sync' => $settings->body['sync'],
            'version' => $version ?? $settings->body['version'],
            'form' => [self::FIELD => $typed ?? (string) $settings->body[self::FIELD]],
            'errors' => $errors,
        ], $status);
    }
}
