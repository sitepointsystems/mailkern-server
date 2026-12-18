<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Webhooks\WebhookDelivery;
use Mailkern\Webhooks\WebhookEndpoint;

/**
 * The webhook endpoints' own pages beside the shared resource pages: an endpoint's page (where it stands, its
 * signing secret's dates and its deliveries, filtered by state and searched by id), a delivery's page (every
 * attempt, the endpoint's last answer and the body sent), and the actions "Send test event", "Rotate secret",
 * "Pause", "Resume" and "Redeliver", from a kebab menu through in-app modals. A new secret is shown once, in
 * a modal over the endpoint's page. Deliveries are append-only: nothing edits or deletes one. All through the API.
 */
final class WebhookPages
{
    /** What each action's modal says and does: heading, text, button, whether it is destructive. */
    private const array ACTIONS = [
        'test' => ['Send a test event to "%s"?', 'Mailkern posts a signed webhook.test event to the endpoint now, whatever its state, and shows what it answered. A failure counts towards the failure streak and is tried again like any delivery.', 'Send test event', false],
        'rotate-secret' => ['Rotate the secret of "%s"?', 'Mailkern makes a new signing secret and shows it once. For 24 hours deliveries are signed with both the new and the old secret, so the endpoint can switch without missing one; then the old one stops.', 'Rotate secret', false],
        'pause' => ['Pause "%s"?', 'Nothing is sent to it until you resume it: its pending deliveries wait, and events that happen meanwhile are not delivered to it.', 'Pause', false],
        'resume' => ['Resume "%s"?', 'It receives events again with a fresh failure streak, and the deliveries that waited are sent now.', 'Resume', false],
        'redeliver' => ['Redeliver this %s event?', 'Mailkern sends the same event, with the same event id and body, again as a new delivery with a fresh run of attempts. This delivery stays as it ended.', 'Redeliver', false],
    ];

    public function __construct(private readonly ResourcePages $endpoints, private readonly Pages $pages)
    {
    }

    /**
     * The row and page actions of a live endpoint for someone who may write: test, rotate, and pause or resume.
     *
     * @param array<string, mixed> $item
     * @return list<array{key: string, label: string, modal: string, danger: bool}>
     */
    public static function actions(array $item, string $at): array
    {
        $actions = [
            ['key' => 'test', 'label' => 'Send test event', 'modal' => "$at/test", 'danger' => false],
            ['key' => 'rotate-secret', 'label' => 'Rotate secret', 'modal' => "$at/rotate-secret", 'danger' => false],
        ];
        $actions[] = $item['state'] === 'active'
            ? ['key' => 'pause', 'label' => 'Pause', 'modal' => "$at/pause", 'danger' => false]
            : ['key' => 'resume', 'label' => 'Resume', 'modal' => "$at/resume", 'danger' => false];
        return $actions;
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        $base = $this->endpoints->definition()->routeBase . '/{webhook}';
        $delivery = "$base/deliveries/{delivery}";
        $routes = [['GET', $base, 'show'], ['GET', $delivery, 'delivery'], ['GET', "$delivery/redeliver", 'actionModal'], ['POST', "$delivery/redeliver", 'redeliver']];
        foreach (['test', 'rotate-secret', 'pause', 'resume'] as $action) {
            $routes[] = ['GET', "$base/$action", 'actionModal'];
            $routes[] = ['POST', "$base/$action", str_replace('-s', 'S', $action)];
        }
        return $routes;
    }

    /**
     * @param array<string, string> $params
     * @param array<string, mixed> $extra
     */
    public function show(Request $r, array $params, UiContext $ctx, array $extra = []): Response
    {
        $result = $ctx->call('webhooks.get', $params);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $endpoint = (array) $result->body;
        $query = ['limit' => 50];
        foreach (['q', 'cursor', 'state'] as $name) {
            $value = $name === 'q' ? FormInput::search($r->query['q'] ?? null) : ($r->query[$name] ?? null);
            if (is_string($value) && $value !== '' && ($name !== 'state' || isset(WebhookDelivery::STATE_LABELS[$value]))) {
                $query[$name] = $value;
            }
        }
        $deliveries = $ctx->call('webhook_deliveries.list', $params, $query);
        if (!$deliveries->ok()) {
            return $this->pages->failure($ctx, $deliveries);
        }
        $at = $this->at($params);
        $rows = [];
        foreach ((array) ($deliveries->body['data'] ?? []) as $delivery) {
            $rows[] = $delivery + ['href' => "$at/deliveries/" . rawurlencode((string) $delivery['id'])];
        }
        $filters = array_intersect_key($query, ['q' => 1, 'state' => 1]);
        return $this->pages->page($ctx, 'webhooks/show.twig', $extra + [
            'title' => (string) $endpoint['name'],
            'endpoint' => $endpoint,
            'state_label' => WebhookEndpoint::STATE_LABELS[(string) $endpoint['state']] ?? (string) $endpoint['state'],
            'delivery_states' => WebhookDelivery::STATE_LABELS,
            'rows' => $rows,
            'q' => (string) ($query['q'] ?? ''),
            'delivery_state' => (string) ($query['state'] ?? ''),
            'next_query' => http_build_query($filters + ['cursor' => (string) ($deliveries->body['next_cursor'] ?? '')]),
            'next_cursor' => $deliveries->body['next_cursor'] ?? null,
            'base' => $this->endpoints->definition()->basePath($params),
            'at' => $at,
            'menu' => $this->menu($ctx, $params, $endpoint),
            'secret' => $extra['secret'] ?? null,
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'webhooks'),
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
        ]);
    }

    /** @param array<string, string> $params */
    public function delivery(Request $r, array $params, UiContext $ctx): Response
    {
        $endpoint = $ctx->call('webhooks.get', $params);
        if (!$endpoint->ok()) {
            return $this->pages->failure($ctx, $endpoint);
        }
        $result = $ctx->call('webhook_deliveries.get', $params);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $delivery = (array) $result->body;
        $at = $this->at($params);
        $here = "$at/deliveries/" . rawurlencode($params['delivery']);
        $canRedeliver = $ctx->can($this->endpoints->definition()->scopeFor('write'), $params['tenant'])
            && $delivery['state'] !== 'pending' && $endpoint->body['deleted_at'] === null;
        return $this->pages->page($ctx, 'webhooks/delivery.twig', [
            'title' => (string) $delivery['event_type'] . ' to ' . (string) $endpoint->body['name'],
            'endpoint' => (array) $endpoint->body,
            'delivery' => $delivery,
            'state_label' => WebhookDelivery::STATE_LABELS[(string) $delivery['state']] ?? (string) $delivery['state'],
            'request_body' => $delivery['request_body'] === null ? null : (string) json_encode($delivery['request_body'], JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE),
            'at' => $at,
            'message_href' => $delivery['message_id'] === null ? null : '/tenants/' . rawurlencode($params['tenant']) . '/messages/' . rawurlencode((string) $delivery['message_id']),
            'original_href' => $delivery['redelivery_of'] === null ? null : "$at/deliveries/" . rawurlencode((string) $delivery['redelivery_of']),
            'menu' => ['links' => [], 'actions' => $canRedeliver ? [['key' => 'redeliver', 'label' => 'Redeliver', 'modal' => "$here/redeliver", 'danger' => false]] : []],
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'webhooks'),
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
        ]);
    }

    /** The confirmation modal of test, rotate secret, pause, resume and redeliver. @param array<string, string> $params */
    public function actionModal(Request $r, array $params, UiContext $ctx): Response
    {
        $action = basename($r->path);
        [$heading, $text, $button, $danger] = self::ACTIONS[$action];
        $current = isset($params['delivery']) ? $ctx->call('webhook_deliveries.get', $params) : $ctx->call('webhooks.get', $params);
        $error = $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.');
        if ($error === null && $action === 'redeliver' && $current->body['state'] === 'pending') {
            $error = 'This delivery is still being tried. Wait until it succeeded or was exhausted, then redeliver it.';
        }
        return $this->pages->fragment($ctx, 'modals/webhook_action.twig', [
            'action_key' => $action,
            'heading' => sprintf($heading, $current->ok() ? (string) ($current->body['name'] ?? $current->body['event_type'] ?? '') : ''),
            'text' => $text,
            'button' => $button,
            'danger' => $danger,
            'version' => $current->ok() ? ($current->body['version'] ?? null) : null,
            'error' => $error,
            'action' => $r->path,
        ]);
    }

    /** @param array<string, string> $params */
    public function test(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('webhooks.test', $params);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
            return Response::redirect($this->at($params));
        }
        $status = $result->body['response_status'];
        $this->pages->notify($ctx, $result->body['state'] === 'succeeded' ? 'ok' : 'error', $result->body['state'] === 'succeeded'
            ? "Test event delivered: the endpoint answered $status."
            : 'The test event was not delivered: ' . (string) ($result->body['error'] ?? 'no answer') . '. It will be tried again.');
        return Response::redirect($this->at($params) . '/deliveries/' . rawurlencode((string) $result->body['id']));
    }

    /** The new secret, shown once in a modal over the endpoint's page. @param array<string, string> $params */
    public function rotateSecret(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('webhooks.rotate_secret', $params);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
            return Response::redirect($this->at($params));
        }
        $this->pages->notify($ctx, 'ok', 'Secret rotated.');
        return $this->show(new Request('GET', $this->at($params), $r->requestId), $params, $ctx, ['secret' => [
            'value' => (string) $result->body['secret'], 'name' => (string) $result->body['webhook_endpoint']['name'], 'kind' => 'webhooks', 'rotated' => true,
        ]]);
    }

    /** @param array<string, string> $params */
    public function pause(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->setPaused($r, $params, $ctx, true);
    }

    /** @param array<string, string> $params */
    public function resume(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->setPaused($r, $params, $ctx, false);
    }

    /** @param array<string, string> $params */
    public function redeliver(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('webhook_deliveries.redeliver', $params);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
            return Response::redirect($this->at($params) . '/deliveries/' . rawurlencode($params['delivery']));
        }
        $this->pages->notify($ctx, 'ok', 'Queued again as a new delivery. It is sent in a moment.');
        return Response::redirect($this->at($params) . '/deliveries/' . rawurlencode((string) $result->body['id']));
    }

    /** @param array<string, string> $params */
    private function setPaused(Request $r, array $params, UiContext $ctx, bool $paused): Response
    {
        $result = $ctx->call('webhooks.update', $params, [], (object) ['paused' => $paused], ['if-match' => '"v' . (int) $r->formString('_version') . '"']);
        $this->pages->notify($ctx, $result->ok() ? 'ok' : 'error', match (true) {
            !$result->ok() && $result->status === 412 => 'Someone changed this endpoint after you opened it. Try again.',
            !$result->ok() => (string) ($result->body['detail'] ?? 'That did not work.'),
            $paused => 'Endpoint paused. Nothing is sent to it until you resume it.',
            default => 'Endpoint resumed. What waited is sent now.',
        });
        return Response::redirect($this->at($params));
    }

    /**
     * An endpoint page's menu: on a live endpoint Edit and, by role, the actions and Delete; on a deleted one,
     * Restore and Delete permanently.
     *
     * @param array<string, string> $params
     * @param array<string, mixed> $endpoint
     * @return array{links: list<array{label: string, href: string}>, actions: list<array{key: string, label: string, modal: string, danger: bool}>}
     */
    private function menu(UiContext $ctx, array $params, array $endpoint): array
    {
        $def = $this->endpoints->definition();
        $at = $this->at($params);
        $canWrite = $ctx->can($def->scopeFor('write'), $params['tenant']);
        $canDelete = $ctx->can($def->scopeFor('delete'), $params['tenant']);
        if ($endpoint['deleted_at'] !== null) {
            return ['links' => [], 'actions' => $canDelete ? [
                ['key' => 'restore', 'label' => 'Restore', 'modal' => "$at/restore", 'danger' => false],
                ['key' => 'delete-permanently', 'label' => 'Delete permanently', 'modal' => "$at/delete-permanently", 'danger' => true],
            ] : []];
        }
        $actions = $canWrite ? self::actions($endpoint, $at) : [];
        if ($canDelete) {
            $actions[] = ['key' => 'delete', 'label' => 'Delete', 'modal' => "$at/delete", 'danger' => true];
        }
        return ['links' => $canWrite ? [['label' => 'Edit', 'href' => "$at/edit"]] : [], 'actions' => $actions];
    }

    /** @param array<string, string> $params */
    private function at(array $params): string
    {
        return $this->endpoints->definition()->basePath($params) . '/' . rawurlencode($params['webhook']);
    }
}
