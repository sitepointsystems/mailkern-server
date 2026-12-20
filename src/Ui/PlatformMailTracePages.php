<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;

/**
 * The platform's own mail trace, for operators (#1551; docs/MAILSERVER.md, section 3), through
 * platform_mail_traces.search and platform_mail_traces.get: the connections to the mail server and the messages that
 * reached no tenant (refused before any accepted recipient), searched by an address and a time, and one connection
 * as a timeline, as a tenant's trace page shows one. Read-only. The API says no to anyone but an operator, and the
 * page shows that answer.
 */
final class PlatformMailTracePages
{
    public const string BASE = '/platform/mail-traces';
    private const string TRACE_ID = '/^tr_[A-Z2-7]{26}(?:\.[1-9][0-9]{0,8})?$/';
    private const int PAGE_SIZE = 50;

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', self::BASE, 'index'],
            ['GET', self::BASE . '/{trace}', 'show'],
        ];
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx): Response
    {
        $get = static function (string $name, int $max) use ($r): string {
            $v = $r->query[$name] ?? '';
            return is_string($v) ? mb_substr(trim($v), 0, $max) : '';
        };
        $form = ['address' => $get('address', 255), 'since' => $get('since', 40), 'until' => $get('until', 40), 'trace' => $get('trace', 64)];
        $errors = [];
        if ($form['trace'] !== '') {
            if (preg_match(self::TRACE_ID, $form['trace']) === 1) {
                return Response::redirect(self::BASE . '/' . rawurlencode($form['trace']));
            }
            $errors['trace'] = 'A trace id looks like tr_ followed by 26 letters and digits, and a dot and a number for one message.';
        }
        $query = ['limit' => self::PAGE_SIZE];
        if ($form['address'] !== '') {
            $query['address'] = $form['address'];
        }
        foreach (['since', 'until'] as $name) {
            if ($form[$name] !== '') {
                $query[$name] = self::apiTime($form[$name]);
            }
        }
        $cursor = $r->query['cursor'] ?? null;
        if (is_string($cursor) && $cursor !== '' && strlen($cursor) <= 80) {
            $query['cursor'] = $cursor;
        }
        $rows = [];
        $next = null;
        if ($errors === []) {
            $result = $ctx->call('platform_mail_traces.search', [], $query);
            if ($result->status === 422) {
                $errors = FormInput::errors($result);
            } elseif (!$result->ok()) {
                return $this->pages->failure($ctx, $result);
            } else {
                foreach ((array) $result->body['data'] as $row) {
                    $row = (array) $row;
                    $rows[] = $row + ['href' => self::BASE . '/' . rawurlencode((string) $row['trace_id'])];
                }
                $next = $result->body['next_cursor'];
            }
        }
        $filters = array_filter(array_intersect_key($form, ['address' => 1, 'since' => 1, 'until' => 1]), static fn (string $v): bool => $v !== '');
        return $this->pages->page($ctx, 'platform_mail_traces/index.twig', [
            'title' => 'Platform mail trace',
            'active_nav' => 'platform_mail_traces',
            'base' => self::BASE,
            'form' => $form,
            'errors' => $errors,
            'searched' => $filters !== [],
            'rows' => $rows,
            'next_href' => $next === null ? null : self::BASE . '?' . http_build_query($filters + ['cursor' => (string) $next]),
            'first_href' => isset($query['cursor']) ? self::BASE . '?' . http_build_query($filters) : null,
        ], $errors === [] ? 200 : 422);
    }

    /** @param array<string, string> $params */
    public function show(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('platform_mail_traces.get', ['trace' => $params['trace']]);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result->status === 404
                ? new ApiResult(404, ['detail' => 'The platform\'s trace holds nothing of this connection: it was never recorded, its 30 days have passed, or its message reached a tenant (open it in that tenant\'s mail traces).'])
                : $result);
        }
        $trace = json_decode((string) json_encode($result->body), true);
        $trace = is_array($trace) ? $trace : [];
        $view = MailTracePages::view($trace, '');
        return $this->pages->page($ctx, 'platform_mail_traces/show.twig', [
            'title' => 'Connection ' . ($trace['trace_id'] ?? ''),
            'active_nav' => 'platform_mail_traces',
            'base' => self::BASE,
            'trace' => $trace,
        ] + $view);
    }

    /** A time from the form's datetime-local box, read as UTC, in the API's form; anything else as typed. */
    private static function apiTime(string $v): string
    {
        return match (1) {
            preg_match('/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/', $v) => "$v:00Z",
            preg_match('/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}$/', $v) => "{$v}Z",
            preg_match('/^\d{4}-\d{2}-\d{2}$/', $v) => "{$v}T00:00:00Z",
            default => $v,
        };
    }
}
