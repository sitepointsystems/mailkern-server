<?php

declare(strict_types=1);

namespace Mailkern\Api\Webhooks;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Db\ListQuery;
use Mailkern\Kernel\Failure;
use Mailkern\Webhooks\WebhookDelivery;
use Mailkern\Webhooks\WebhookEndpoint;
use Mailkern\Webhooks\WebhookService;

/**
 * The webhooks.* and webhook_deliveries.* operations, nested under their tenant. The signing secret leaves
 * Mailkern only in the answers of create and rotate_secret, once.
 */
final class WebhookController
{
    public function __construct(private readonly WebhookService $webhooks)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'webhooks.list' => $this->list(...),
            'webhooks.create' => $this->create(...),
            'webhooks.get' => $this->get(...),
            'webhooks.update' => $this->update(...),
            'webhooks.delete' => $this->delete(...),
            'webhooks.restore' => $this->restore(...),
            'webhooks.rotate_secret' => $this->rotate(...),
            'webhooks.test' => $this->test(...),
            'webhooks.permanent_delete_preview' => $this->preview(...),
            'webhooks.delete_permanently' => $this->deletePermanently(...),
            'webhook_deliveries.list' => $this->deliveries(...),
            'webhook_deliveries.get' => $this->delivery(...),
            'webhook_deliveries.redeliver' => $this->redeliver(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        $state = self::text($r, 'delivery_state');
        $page = $this->webhooks->list($r->actor, $tenant, $r->listQuery(), $state);
        return new ApiResult(200, [
            'data' => array_map(static fn (WebhookEndpoint $e): array => $e->toApi($tenant), $page->items),
            'next_cursor' => $page->nextCursor,
        ]);
    }

    private function create(ApiRequest $r): ApiResult
    {
        $created = $this->webhooks->create($r->actor, $r->param('tenant'), $r->body);
        return self::withSecret($created, $r->param('tenant'), 201);
    }

    private function get(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->webhooks->get($r->actor, $r->param('tenant'), $r->param('webhook'))->toApi($r->param('tenant')));
    }

    private function update(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->webhooks->update($r->actor, $r->param('tenant'), $r->param('webhook'), $r->ifMatchVersion(), $r->body)->toApi($r->param('tenant')));
    }

    private function delete(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->webhooks->delete($r->actor, $r->param('tenant'), $r->param('webhook'))->toApi($r->param('tenant')));
    }

    private function restore(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->webhooks->restore($r->actor, $r->param('tenant'), $r->param('webhook'))->toApi($r->param('tenant')));
    }

    private function rotate(ApiRequest $r): ApiResult
    {
        return self::withSecret($this->webhooks->rotateSecret($r->actor, $r->param('tenant'), $r->param('webhook')), $r->param('tenant'), 200);
    }

    private function test(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->webhooks->test($r->actor, $r->param('tenant'), $r->param('webhook'))->toApi($r->param('tenant')));
    }

    private function preview(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->webhooks->previewHardDelete($r->actor, $r->param('tenant'), $r->param('webhook')));
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->webhooks->hardDelete($r->actor, $r->param('tenant'), $r->param('webhook'), $r->confirmToken());
        return new ApiResult(204, null);
    }

    private function deliveries(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        $query = ListQuery::fromArray(['limit' => $r->query['limit'] ?? 25, 'cursor' => $r->query['cursor'] ?? null, 'q' => $r->query['q'] ?? '']);
        $page = $this->webhooks->deliveries($r->actor, $tenant, $r->param('webhook'), $query->limit, $query->cursor, self::text($r, 'state'), self::text($r, 'event_type'), $query->search);
        return new ApiResult(200, [
            'data' => array_map(static fn (WebhookDelivery $d): array => $d->toApi($tenant), $page->items),
            'next_cursor' => $page->nextCursor,
        ]);
    }

    private function delivery(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->webhooks->delivery($r->actor, $r->param('tenant'), $r->param('webhook'), $r->param('delivery'))->toApi($r->param('tenant')));
    }

    private function redeliver(ApiRequest $r): ApiResult
    {
        return new ApiResult(202, $this->webhooks->redeliver($r->actor, $r->param('tenant'), $r->param('webhook'), $r->param('delivery'))->toApi($r->param('tenant')));
    }

    /** @param array{endpoint: WebhookEndpoint, secret: string} $result */
    private static function withSecret(array $result, string $tenant, int $status): ApiResult
    {
        return new ApiResult($status, ['webhook_endpoint' => $result['endpoint']->toApi($tenant), 'secret' => $result['secret']], ['ETag' => '"v' . $result['endpoint']->version . '"']);
    }

    private static function text(ApiRequest $r, string $name): ?string
    {
        $value = $r->query[$name] ?? null;
        if ($value === null || $value === '') {
            return null;
        }
        if (!is_string($value)) {
            throw Failure::field("/$name", 'type', ucfirst(str_replace('_', ' ', $name)) . ' must be text.');
        }
        return $value;
    }
}
