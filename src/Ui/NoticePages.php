<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;

/**
 * Notices in the app (work item #304). Open notices are shown at the top of every page of their tenant to the
 * people who hold notices:read there (Pages::tenantContext, templates/resource/_tenant.twig); this class takes
 * the one action, Dismiss, through the API, and goes back to the page it came from within the same tenant.
 */
final class NoticePages
{
    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['POST', '/tenants/{tenant}/notices/{notice}/dismiss', 'dismiss'],
        ];
    }

    /** @param array<string, string> $params */
    public function dismiss(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('notices.dismiss', $params);
        if ($result->ok()) {
            $this->pages->notify($ctx, 'ok', 'Notice dismissed.');
        } else {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
        }
        // Back to the page the notice was dismissed on, but only a page of the same tenant.
        $base = '/tenants/' . rawurlencode($params['tenant']) . '/';
        $back = is_string($r->form['return'] ?? null) ? (string) $r->form['return'] : '';
        return Response::redirect(str_starts_with($back, $base) && !str_contains($back, '//') ? $back : $base . 'webhooks');
    }
}
