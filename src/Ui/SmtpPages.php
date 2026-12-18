<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\MailServer\ClientSetup\ClientPorts;
use Mailkern\Tenancy\Scope;

/**
 * SMTP submission (slice 11), a tenant's *SMTP* tab: what to paste into a mail program (work item #707: the mail host,
 * SMTP on 465 and 587, IMAP, POP3, CalDAV and CardDAV, each only as this installation serves it, from
 * ClientSetup\ClientPorts), how to sign in (a mailbox's address and password, or any user name and an API key with
 * "Send by SMTP"), the tenant's keys that may sign in, and the SMTP
 * messages of the last days. Read through api_keys.list and usage.list; nothing is edited here. A key for SMTP is
 * made on the API keys form, which this page opens with smtp:send ticked.
 */
final class SmtpPages
{
    public function __construct(private readonly Pages $pages, private readonly ClientPorts $clientPorts)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [['GET', '/tenants/{tenant}/smtp', 'tenant']];
    }

    /** @param array<string, string> $params */
    public function tenant(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $keys = [];
        $cursor = null;
        // Every live key of the tenant, a page at a time (at most 5 pages of 100), keeping those with smtp:send.
        for ($i = 0; $i < 5; $i++) {
            $page = $ctx->call('api_keys.list', ['tenant' => $tenant], ['limit' => 100] + ($cursor === null ? [] : ['cursor' => $cursor]));
            if (!$page->ok()) {
                return $this->pages->failure($ctx, $page);
            }
            foreach ((array) $page->body['data'] as $key) {
                if (in_array(Scope::SMTP_SEND, (array) $key['scopes'], true)) {
                    $keys[] = $key;
                }
            }
            $cursor = $page->body['next_cursor'] ?? null;
            if ($cursor === null) {
                break;
            }
        }
        $parent = $this->pages->tenantContext($ctx, $tenant, 'smtp');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        // SMTP messages of the usage report's default range (the last 30 days), when the person may read usage; the
        // tab works without it.
        $usage = $ctx->call('usage.list', [], ['tenant' => $tenant, 'metric' => 'smtp_messages', 'limit' => 1]);
        $base = '/tenants/' . rawurlencode($tenant);
        return $this->pages->page($ctx, 'smtp/index.twig', [
            'title' => 'SMTP for ' . $parent['name'],
            'active_nav' => Pages::tenantNav($ctx, $tenant),
            'parent' => $parent,
            'keys' => $keys,
            'smtp_messages' => $usage->ok() ? ['count' => (int) ($usage->body['totals']['smtp_messages'] ?? 0), 'from' => (string) $usage->body['from'], 'href' => "$base/usage"] : null,
            'create_href' => $ctx->can(Scope::API_KEYS_WRITE, $tenant) ? "$base/api-keys/new?for=smtp" : null,
            'keys_href' => "$base/api-keys",
            'messages_href' => "$base/messages",
            'scope_label' => Scope::LABELS[Scope::SMTP_SEND],
            'client' => $this->clientPorts,
        ]);
    }
}
