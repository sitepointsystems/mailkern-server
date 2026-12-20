<?php

declare(strict_types=1);

namespace Mailkern\Api\Messages;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Messages\Message;
use Mailkern\Messages\MessageService;

/**
 * The messages.* operations, nested under their tenant. A send answers 201 with the submission and one message
 * per recipient; the same Idempotency-Key answers 200 with what the first call created.
 */
final class MessageController
{
    public function __construct(private readonly MessageService $messages)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'messages.list' => $this->list(...),
            'messages.send' => $this->send(...),
            'messages.send_mime' => $this->sendMime(...),
            'messages.get' => $this->get(...),
            'messages.timeline' => $this->timeline(...),
            'messages.update' => $this->update(...),
            'messages.cancel' => $this->cancel(...),
            'messages.delete' => $this->delete(...),
            'messages.restore' => $this->restore(...),
            'messages.permanent_delete_preview' => $this->preview(...),
            'messages.delete_permanently' => $this->deletePermanently(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        $filter = static fn (string $name): ?string => isset($r->query[$name]) && is_string($r->query[$name]) && $r->query[$name] !== '' ? $r->query[$name] : null;
        $page = $this->messages->list($r->actor, $tenant, $r->listQuery(), [
            'state' => $filter('message_state'),
            'to' => $filter('to'),
            'to_domain' => $filter('to_domain'),
            'submission_id' => $filter('submission_id'),
            'sending_domain_id' => $filter('sending_domain_id'),
            'trace_id' => $filter('trace_id'),
        ]);
        return new ApiResult(200, [
            'data' => array_map(static fn (Message $m): array => $m->toApi($tenant), $page->items),
            'next_cursor' => $page->nextCursor,
        ]);
    }

    private function send(ApiRequest $r): ApiResult
    {
        return $this->submission($r, $this->messages->send($r->actor, $r->param('tenant'), $r->body, $r->idempotencyKey()));
    }

    private function sendMime(ApiRequest $r): ApiResult
    {
        return $this->submission($r, $this->messages->sendMime($r->actor, $r->param('tenant'), $r->body, $r->idempotencyKey()));
    }

    /** @param array{submission_id: string, created: bool, messages: list<Message>} $result */
    private function submission(ApiRequest $r, array $result): ApiResult
    {
        $tenant = $r->param('tenant');
        return new ApiResult($result['created'] ? 201 : 200, [
            'id' => $result['submission_id'],
            'object' => 'submission',
            'created' => $result['created'],
            'messages' => array_map(static fn (Message $m): array => $m->toApi($tenant), $result['messages']),
        ]);
    }

    private function get(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->messages->get($r->actor, $r->param('tenant'), $r->param('message'))->toApi($r->param('tenant')));
    }

    private function timeline(ApiRequest $r): ApiResult
    {
        // detail is an object in JSON even when empty.
        return new ApiResult(200, ['data' => array_map(
            static fn (array $item): array => ['detail' => (object) $item['detail']] + $item,
            $this->messages->timeline($r->actor, $r->param('tenant'), $r->param('message')),
        )]);
    }

    private function update(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->messages->update($r->actor, $r->param('tenant'), $r->param('message'), $r->ifMatchVersion(), $r->body)->toApi($r->param('tenant')));
    }

    private function cancel(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->messages->cancel($r->actor, $r->param('tenant'), $r->param('message'))->toApi($r->param('tenant')));
    }

    private function delete(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->messages->delete($r->actor, $r->param('tenant'), $r->param('message'))->toApi($r->param('tenant')));
    }

    private function restore(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->messages->restore($r->actor, $r->param('tenant'), $r->param('message'))->toApi($r->param('tenant')));
    }

    private function preview(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->messages->previewHardDelete($r->actor, $r->param('tenant'), $r->param('message')));
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->messages->hardDelete($r->actor, $r->param('tenant'), $r->param('message'), $r->confirmToken());
        return new ApiResult(204, null);
    }
}
