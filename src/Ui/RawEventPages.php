<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Feedback\RawEvent;
use Mailkern\Http\Request;
use Mailkern\Http\Response;

/**
 * Feedback events, for operators: every SNS message SES feedback brought, as received, with what applying it
 * did. The list filters by state and searches by id; an event's page shows its facts and the body exactly as
 * SNS sent it. Raw events are append-only: the only action is "Replay" (received, unmatched and failed
 * notifications), from the row menu or the event's page, through an in-app modal. All through the API.
 */
final class RawEventPages
{
    public const string BASE = '/raw-events';

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', self::BASE, 'index'],
            ['GET', self::BASE . '/{event}', 'show'],
            ['GET', self::BASE . '/{event}/replay', 'replayModal'],
            ['POST', self::BASE . '/{event}/replay', 'replay'],
        ];
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx): Response
    {
        $query = ['limit' => 50];
        foreach (['q', 'cursor', 'state', 'tenant', 'ses_connection_id'] as $name) {
            if (isset($r->query[$name]) && is_string($r->query[$name]) && $r->query[$name] !== '') {
                $query[$name] = $name === 'q' ? FormInput::search($r->query[$name]) : $r->query[$name];
            }
        }
        $result = $ctx->call('raw_events.list', [], $query);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $rows = [];
        foreach ((array) $result->body['data'] as $event) {
            $at = self::BASE . '/' . rawurlencode((string) $event['id']);
            $actions = $event['replayable'] ? [['key' => 'replay', 'label' => 'Replay', 'modal' => "$at/replay", 'danger' => false]] : [];
            $rows[] = $event + ['href' => $at, 'menu' => ['links' => [['label' => 'Open', 'href' => $at]], 'actions' => $actions]];
        }
        $filters = array_intersect_key($query, ['q' => 1, 'state' => 1, 'tenant' => 1, 'ses_connection_id' => 1]);
        return $this->pages->page($ctx, 'raw_events/index.twig', [
            'title' => 'Feedback events',
            'active_nav' => 'raw_events',
            'rows' => $rows,
            'next_cursor' => $result->body['next_cursor'],
            'q' => (string) ($query['q'] ?? ''),
            'state' => (string) ($query['state'] ?? ''),
            'states' => RawEvent::STATE_LABELS,
            'scope' => array_intersect_key($filters, ['tenant' => 1, 'ses_connection_id' => 1]),
            'next_query' => http_build_query($filters + ['cursor' => (string) $result->body['next_cursor']]),
            'base' => self::BASE,
        ]);
    }

    /** @param array<string, string> $params */
    public function show(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('raw_events.get', $params);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $event = (array) $result->body;
        $at = self::BASE . '/' . rawurlencode((string) $event['id']);
        return $this->pages->page($ctx, 'raw_events/show.twig', [
            'title' => 'Feedback event ' . $event['id'],
            'active_nav' => 'raw_events',
            'event' => $event,
            'state_label' => RawEvent::STATE_LABELS[(string) $event['state']] ?? (string) $event['state'],
            'payload' => self::pretty((string) ($event['payload'] ?? '')),
            'sns_message' => self::innerMessage((string) ($event['payload'] ?? '')),
            'base' => self::BASE,
            'menu' => ['links' => [], 'actions' => $event['replayable'] ? [['key' => 'replay', 'label' => 'Replay', 'modal' => "$at/replay", 'danger' => false]] : []],
        ]);
    }

    /** @param array<string, string> $params */
    public function replayModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('raw_events.get', $params);
        $error = $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.');
        if ($error === null && !$current->body['replayable']) {
            $error = 'This event cannot be replayed: only notifications that are received, unmatched or failed are applied again.';
        }
        return $this->pages->fragment($ctx, 'modals/replay_raw_event.twig', [
            'event' => $current->ok() ? (array) $current->body : [],
            'error' => $error,
            'action' => self::BASE . '/' . rawurlencode($params['event']) . '/replay',
        ]);
    }

    /** @param array<string, string> $params */
    public function replay(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('raw_events.replay', $params);
        if ($result->ok()) {
            $label = RawEvent::STATE_LABELS[(string) $result->body['state']] ?? (string) $result->body['state'];
            $this->pages->notify($ctx, 'ok', 'Replayed. The event is now: ' . mb_strtolower($label) . '.');
        } else {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
        }
        return Response::redirect(self::BASE . '/' . rawurlencode($params['event']));
    }

    /** The body as SNS sent it, indented when it is JSON (it always is once verified). */
    private static function pretty(string $body): string
    {
        $data = json_decode($body, true);
        return is_array($data) ? (string) json_encode($data, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE) : $body;
    }

    /** The SES record inside a notification's Message field, indented; null when there is none. */
    private static function innerMessage(string $body): ?string
    {
        $data = json_decode($body, true);
        $inner = is_array($data) && is_string($data['Message'] ?? null) ? json_decode($data['Message'], true) : null;
        return is_array($inner) ? (string) json_encode($inner, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE) : null;
    }
}
