<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;

/**
 * The audit log (work item #709, report 7 of the browser QA), one page for the platform's log at /audit (operators)
 * and a tenant's at /tenants/{tenant}/audit (operators, and members whose role includes audit:read). Filters: who,
 * action (one, or a family such as "api_key"), tenant (platform log only) and a time range; the search matches the
 * record, the action, the record's type and who. Each row opens the full entry. Tenants and records are shown by
 * name with the id as secondary text. Read-only: nothing on these pages changes the log.
 */
final class AuditPages
{
    private const int PAGE_SIZE = 50;

    /** The query fields of the filter form, with the most characters each keeps. */
    private const array FIELDS = ['q' => 100, 'actor' => 254, 'action' => 60, 'tenant' => 40, 'since' => 40, 'until' => 40];

    /** Families for the action filter's suggestions; any action or family can be typed. */
    public const array FAMILIES = [
        'tenant' => 'Tenants', 'child_tenant' => 'Child tenants', 'platform' => 'Platform', 'user' => 'Users',
        'membership' => 'Members', 'api_key' => 'API keys', 'ses_connection' => 'SES connections',
        'sending_domain' => 'Sending domains', 'mail_domain' => 'Mail domains', 'mailbox' => 'Mailboxes',
        'shared_mailbox' => 'Shared mailboxes', 'webhook_endpoint' => 'Webhooks', 'suppression' => 'Suppressions', 'message' => 'Messages',
        'spam_policy' => 'Spam policy', 'sender_rule' => 'Allow and block lists', 'quarantine' => 'Quarantine',
        'import_settings' => 'Import sources', 'domain_icons' => 'Domain icons',
        'tenant_ai' => 'AI assist',
    ];

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', '/audit', 'index'],
            ['GET', '/audit/{event}', 'show'],
            ['GET', '/tenants/{tenant}/audit', 'index'],
            ['GET', '/tenants/{tenant}/audit/{event}', 'show'],
        ];
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'] ?? null;
        if ($tenant === null && !$ctx->actor->operator) {
            return $this->pages->failure($ctx, self::operatorsOnly());
        }
        $parent = null;
        if ($tenant !== null) {
            $parent = $this->pages->tenantContext($ctx, $tenant, 'audit');
            if ($parent === null) {
                return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
            }
        }
        $base = self::base($tenant);
        $form = self::form($r);
        if ($tenant !== null) {
            $form['tenant'] = '';
        }
        $query = ['limit' => self::PAGE_SIZE];
        foreach ($form as $name => $value) {
            if ($value !== '') {
                $query[$name] = in_array($name, ['since', 'until'], true) ? self::apiTime($value) : $value;
            }
        }
        if ($tenant !== null) {
            $query['tenant'] = $tenant;
        }
        $cursor = $r->query['cursor'] ?? null;
        if (is_string($cursor) && preg_match('/^aud_[0-9A-Z]{26}$/', $cursor) === 1) {
            $query['cursor'] = $cursor;
        }
        $result = $ctx->call('audit_events.list', [], $query);
        $errors = [];
        if ($result->status === 422) {
            $errors = FormInput::errors($result);
        } elseif ($result->status === 404 && $tenant === null && $form['tenant'] !== '') {
            $errors = ['tenant' => 'No tenant has this id.'];
        } elseif (!$result->ok()) {
            return $this->pages->failure($ctx, $result->status === 403 ? self::noAuditRead() : $result);
        }
        $filters = array_filter($form, static fn (string $v): bool => $v !== '');
        $rows = [];
        foreach ($result->ok() ? (array) $result->body['data'] : [] as $event) {
            $event = (array) $event;
            $rows[] = $event + ['href' => "$base/" . rawurlencode((string) $event['id']) . ($filters === [] ? '' : '?' . http_build_query($filters))];
        }
        $next = $result->ok() ? $result->body['next_cursor'] : null;
        return $this->pages->page($ctx, 'account/audit.twig', [
            'title' => $parent === null ? 'Audit log' : 'Audit log of ' . $parent['name'],
            'active_nav' => $tenant !== null ? Pages::tenantNav($ctx, $tenant) : 'audit',
            'parent' => $parent,
            'base' => $base,
            'form' => $form,
            'errors' => $errors,
            'searched' => $filters !== [],
            'rows' => $rows,
            'tenants' => $tenant === null ? $this->tenantChoices($ctx, $form['tenant']) : [],
            'families' => self::FAMILIES,
            'next_href' => $next === null ? null : "$base?" . http_build_query($filters + ['cursor' => (string) $next]),
            'first_href' => isset($query['cursor']) ? $base . ($filters === [] ? '' : '?' . http_build_query($filters)) : null,
        ], $errors === [] ? 200 : 422);
    }

    /** @param array<string, string> $params */
    public function show(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'] ?? null;
        if ($tenant === null && !$ctx->actor->operator) {
            return $this->pages->failure($ctx, self::operatorsOnly());
        }
        $parent = null;
        if ($tenant !== null) {
            $parent = $this->pages->tenantContext($ctx, $tenant, 'audit');
            if ($parent === null) {
                return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
            }
        }
        $result = preg_match('/^aud_[0-9A-Z]{26}$/', $params['event']) === 1
            ? $ctx->call('audit_events.get', ['event' => $params['event']])
            : new ApiResult(404, []);
        // a tenant's log shows that tenant's events only, whoever looks
        if ($result->ok() && $tenant !== null && ($result->body['tenant_id'] ?? null) !== $tenant) {
            $result = new ApiResult(404, []);
        }
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result->status === 404
                ? new ApiResult(404, ['detail' => 'No such entry in this audit log. Entries are kept for the audit period (30 days unless set longer).'])
                : $result);
        }
        $event = $result->body;
        $base = self::base($tenant);
        $back = self::form($r);
        $back = array_filter($tenant === null ? $back : ['tenant' => ''] + $back, static fn (string $v): bool => $v !== '');
        return $this->pages->page($ctx, 'account/audit_show.twig', [
            'title' => 'Audit entry ' . $event['id'],
            'active_nav' => $tenant !== null ? Pages::tenantNav($ctx, $tenant) : 'audit',
            'parent' => $parent,
            'base' => $base,
            'back_href' => $base . ($back === [] ? '' : '?' . http_build_query($back)),
            'event' => $event,
            'details' => self::details((array) $event['detail']),
            'tenant_href' => is_string($event['tenant_id'] ?? null) && $ctx->actor->operator ? '/tenants/' . rawurlencode($event['tenant_id']) : null,
        ]);
    }

    /**
     * The entry's detail as label and text pairs: a scalar as it is, a list or object as indented JSON, so nothing the
     * event recorded is left out.
     *
     * @param array<array-key, mixed> $detail
     * @return list<array{key: string, value: string, block: bool}>
     */
    public static function details(array $detail): array
    {
        $out = [];
        foreach ($detail as $key => $value) {
            $block = is_array($value) || is_object($value);
            $text = match (true) {
                $value === null => '—',
                is_bool($value) => $value ? 'yes' : 'no',
                $block => (string) json_encode($value, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE),
                default => (string) $value,
            };
            $out[] = ['key' => (string) $key, 'value' => $text, 'block' => $block];
        }
        return $out;
    }

    /**
     * The tenant filter's choices: every tenant by name, up to a hundred (operators only reach this page). A tenant
     * named in the address but not among them is kept as its id, so the filter still shows what is applied.
     *
     * @return array<string, string>
     */
    private function tenantChoices(UiContext $ctx, string $current): array
    {
        $choices = ['' => 'Every tenant and the platform'];
        $list = $ctx->call('tenants.list', [], ['state' => 'all', 'limit' => 100]);
        foreach ($list->ok() ? (array) $list->body['data'] : [] as $t) {
            $t = (array) $t;
            $choices[(string) $t['id']] = (string) $t['name'];
        }
        if ($current !== '' && !isset($choices[$current])) {
            $choices[$current] = $current;
        }
        return $choices;
    }

    /** @return array<string, string> the filter form as sent, each value trimmed and cut to its length */
    private static function form(Request $r): array
    {
        $out = [];
        foreach (self::FIELDS as $name => $max) {
            $v = $r->query[$name] ?? '';
            $out[$name] = is_string($v) ? mb_substr(trim($v), 0, $max) : '';
        }
        return $out;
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

    private static function operatorsOnly(): ApiResult
    {
        return new ApiResult(403, ['detail' => 'The platform\'s audit log is for operators. A tenant\'s own log is on its Audit log tab, for members whose role includes it.']);
    }

    private static function noAuditRead(): ApiResult
    {
        return new ApiResult(403, ['detail' => 'Your role in this tenant does not include the audit log. Ask an owner if you need it.']);
    }

    private static function base(?string $tenant): string
    {
        return $tenant === null ? '/audit' : '/tenants/' . rawurlencode($tenant) . '/audit';
    }
}
