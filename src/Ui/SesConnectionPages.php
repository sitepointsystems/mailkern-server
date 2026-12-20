<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Delivery\Providers\Ses\SesProvider;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\SesConnections\ConnectionState;

/**
 * The SES connections' own pages beside the shared resource pages: the connection's page (its state and
 * what to do next, what the last check read from AWS, the IAM policy to paste into AWS) and "Check now",
 * from the row menu through an in-app modal or straight from the connection's page. All through the API.
 */
final class SesConnectionPages
{
    public function __construct(private readonly ResourcePages $connections, private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        $base = $this->connections->definition()->routeBase . '/{connection}';
        return [['GET', $base, 'show'], ['GET', "$base/check", 'checkModal'], ['POST', "$base/check", 'check'], ['POST', "$base/subscribe-feedback", 'subscribeFeedback']];
    }

    /**
     * "Subscribe this installation too" (#785), from the warning on the connection's page when its feedback goes to
     * another installation or nobody knows where.
     *
     * @param array<string, string> $params
     */
    public function subscribeFeedback(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('ses_connections.subscribe_feedback', $params);
        $at = $this->connections->definition()->basePath($params) . '/' . rawurlencode($params['connection']);
        $result->ok()
            ? $this->pages->notify($ctx, 'ok', 'Subscribed this installation too. Amazon SNS confirms it within a minute or so; then bounces and complaints arrive here.')
            : $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
        return Response::redirect($at);
    }

    /** @param array<string, string> $params */
    public function show(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('ses_connections.get', $params);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $def = $this->connections->definition();
        $base = $def->basePath($params);
        return $this->pages->page($ctx, 'ses_connections/show.twig', [
            'title' => (string) $result->body['name'],
            'connection' => $result->body,
            'state_label' => ConnectionState::LABELS[(string) $result->body['state']] ?? (string) $result->body['state'],
            'base' => $base,
            'at' => $base . '/' . rawurlencode($params['connection']),
            'can_write' => $ctx->can($def->scopeFor('write'), $params['tenant']),
            'feedback_events_href' => $ctx->user->operator ? '/raw-events?ses_connection_id=' . rawurlencode($params['connection']) : null,
            'policy' => json_encode(SesProvider::requiredPolicy(), JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES),
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'ses_connections'),
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
        ]);
    }

    /** @param array<string, string> $params */
    public function checkModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('ses_connections.get', $params);
        return $this->pages->fragment($ctx, 'modals/check_connection.twig', [
            'name' => $current->ok() ? (string) $current->body['name'] : '',
            'has_key' => $current->ok() && (bool) $current->body['has_secret'],
            'error' => $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.'),
            'action' => $this->connections->definition()->basePath($params) . '/' . rawurlencode($params['connection']) . '/check',
        ]);
    }

    /** @param array<string, string> $params */
    public function check(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('ses_connections.check', $params);
        $at = $this->connections->definition()->basePath($params) . '/' . rawurlencode($params['connection']);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
            return Response::redirect($at);
        }
        $state = ConnectionState::LABELS[(string) $result->body['state']] ?? (string) $result->body['state'];
        $error = $result->body['last_error'] ?? null;
        $this->pages->notify($ctx, $error === null ? 'ok' : 'error', $error === null ? "Checked. State: $state." : "Checked. State: $state. $error");
        return Response::redirect($at);
    }
}
