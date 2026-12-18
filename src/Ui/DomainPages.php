<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Domains\DomainState;
use Mailkern\Http\Request;
use Mailkern\Http\Response;

/**
 * The sending domains' own pages beside the shared resource pages: the domain's page (its state and what to
 * do next, the DNS records to publish with copy buttons and what DNS showed, what SES reported) and
 * "Check now", from the row menu through an in-app modal or straight from the domain's page. All through
 * the API.
 */
final class DomainPages
{
    public const array RECORD_STATUS_LABELS = ['pending' => 'Not checked', 'found' => 'Found', 'missing' => 'Missing', 'mismatch' => 'Different value'];

    public function __construct(private readonly ResourcePages $domains, private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        $base = $this->domains->definition()->routeBase . '/{domain}';
        return [['GET', $base, 'show'], ['GET', "$base/check", 'checkModal'], ['POST', "$base/check", 'check']];
    }

    /** @param array<string, string> $params */
    public function show(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('domains.get', $params);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $def = $this->domains->definition();
        $base = $def->basePath($params);
        return $this->pages->page($ctx, 'domains/show.twig', [
            'title' => (string) $result->body['domain'],
            'domain' => $result->body,
            'state_label' => DomainState::LABELS[(string) $result->body['state']] ?? (string) $result->body['state'],
            'status_labels' => self::RECORD_STATUS_LABELS,
            'base' => $base,
            'at' => $base . '/' . rawurlencode($params['domain']),
            'connection_href' => '/tenants/' . rawurlencode($params['tenant']) . '/ses-connections/' . rawurlencode((string) $result->body['ses_connection_id']),
            'can_write' => $ctx->can($def->scopeFor('write'), $params['tenant']),
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'domains'),
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
        ]);
    }

    /** @param array<string, string> $params */
    public function checkModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('domains.get', $params);
        return $this->pages->fragment($ctx, 'modals/check_domain.twig', [
            'name' => $current->ok() ? (string) $current->body['domain'] : '',
            'connection' => $current->ok() ? (string) $current->body['ses_connection_name'] : '',
            'error' => $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.'),
            'action' => $this->domains->definition()->basePath($params) . '/' . rawurlencode($params['domain']) . '/check',
        ]);
    }

    /** @param array<string, string> $params */
    public function check(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('domains.check', $params);
        $at = $this->domains->definition()->basePath($params) . '/' . rawurlencode($params['domain']);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
            return Response::redirect($at);
        }
        $state = DomainState::LABELS[(string) $result->body['state']] ?? (string) $result->body['state'];
        $error = $result->body['last_error'] ?? null;
        $this->pages->notify($ctx, $error === null ? 'ok' : 'error', $error === null ? "Checked. State: $state." : "Checked. State: $state. $error");
        return Response::redirect($at);
    }
}
