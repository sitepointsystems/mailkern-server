<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;

/**
 * The domains a mailbox may forward its mail to, for operators (#1754), through platform_forward_domains.*: the list
 * with how many mailboxes forward to each, a form that adds one, and "Remove" in each row's menu behind a modal that
 * says how many mailboxes stop forwarding. The API says no to anyone but an operator, and the page shows that answer.
 */
final class PlatformForwardDomainPages
{
    public const string BASE = '/platform/forward-domains';

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', self::BASE, 'index'],
            ['POST', self::BASE, 'add'],
            ['GET', self::BASE . '/{forward_domain}/remove', 'removeModal'],
            ['POST', self::BASE . '/{forward_domain}/remove', 'remove'],
        ];
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->render($ctx);
    }

    /** @param array<string, string> $params */
    public function add(Request $r, array $params, UiContext $ctx): Response
    {
        $domain = trim($r->formString('domain'));
        $result = $ctx->call('platform_forward_domains.create', [], [], ['domain' => $domain]);
        if ($result->status === 422 || $result->status === 409) {
            $errors = FormInput::errors($result);
            return $this->render($ctx, $domain, $errors['domain'] ?? (string) reset($errors), $result->status);
        }
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $count = (int) $result->body['mailbox_count'];
        $this->pages->notify($ctx, 'ok', $result->body['domain'] . ' is added: mailboxes may forward to addresses in it.'
            . ($count === 0 ? '' : ' ' . self::mailboxes($count) . ' saved with an address there ' . ($count === 1 ? 'forwards' : 'forward') . ' again.'));
        return Response::redirect(self::BASE);
    }

    /** @param array<string, string> $params */
    public function removeModal(Request $r, array $params, UiContext $ctx): Response
    {
        $list = $ctx->call('platform_forward_domains.list');
        $domain = null;
        foreach ($list->ok() ? $list->body['data'] : [] as $row) {
            if ($row['id'] === $params['forward_domain']) {
                $domain = $row;
            }
        }
        return $this->pages->fragment($ctx, 'modals/forward_domain_remove.twig', [
            'domain' => $domain,
            'mailboxes' => $domain === null ? '' : self::mailboxes((int) $domain['mailbox_count']),
            'error' => $list->ok() ? ($domain === null ? 'This domain is not on the list any more.' : null) : (string) ($list->body['detail'] ?? 'That did not work.'),
            'action' => self::BASE . '/' . rawurlencode($params['forward_domain']) . '/remove',
        ]);
    }

    /** @param array<string, string> $params */
    public function remove(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('platform_forward_domains.delete', ['forward_domain' => $params['forward_domain']]);
        if ($result->status === 403) {
            return $this->pages->failure($ctx, $result);
        }
        $result->ok()
            ? $this->pages->notify($ctx, 'ok', 'Domain removed: nothing is forwarded to it any more. The mailboxes keep the address, and their own copy of every mail.')
            : $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
        return Response::redirect(self::BASE);
    }

    private function render(UiContext $ctx, string $domain = '', ?string $error = null, int $status = 200): Response
    {
        $list = $ctx->call('platform_forward_domains.list');
        if (!$list->ok()) {
            return $this->pages->failure($ctx, $list);
        }
        return $this->pages->page($ctx, 'platform_forward_domains/index.twig', [
            'title' => 'Forwarding domains',
            'active_nav' => 'platform_forward_domains',
            'base' => self::BASE,
            'rows' => $list->body['data'],
            'form' => ['domain' => $domain],
            'errors' => $error === null ? [] : ['domain' => $error],
        ], $status);
    }

    private static function mailboxes(int $count): string
    {
        return $count === 1 ? '1 mailbox' : number_format($count) . ' mailboxes';
    }
}
