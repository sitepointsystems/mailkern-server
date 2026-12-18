<?php

declare(strict_types=1);

namespace Mailkern\Notices;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Jobs\JobQueue;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;
use Mailkern\Webhooks\WebhookEndpoint;

/**
 * Notices (work item #304): what Mailkern tells a tenant's owners. Read with notices:read and dismissed with
 * notices:write, which owners hold and members and viewers do not; a key gets them when they are ticked. A
 * parent's owners reach their children's notices as they reach the rest of a child (slice 12).
 *
 * Mailkern opens a notice when it disables a webhook endpoint after its failure streak (one per endpoint while
 * it stays disabled), records `notice.created`, and queues the e-mail job (NoticeEmailHandler), which tells the
 * owners by e-mail only when the tenant's own sending is set up. Resuming or deleting the endpoint resolves the
 * notice; a person may dismiss it before that (`notice.dismissed`).
 */
final class NoticeService
{
    public function __construct(
        private readonly Connection $db,
        private readonly NoticeRepository $notices,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly JobQueue $queue,
    ) {
    }

    public function list(Actor $actor, string $tenantPublicId, ListQuery $query, ?string $state): Page
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::NOTICES_READ);
        if ($state !== null && !in_array($state, Notice::STATES, true)) {
            throw Failure::field('/state', 'enum', 'State must be one of: ' . implode(', ', Notice::STATES) . '.');
        }
        return $this->notices->list($tenant->id, $query->limit, $query->cursor, $state);
    }

    public function get(Actor $actor, string $tenantPublicId, string $publicId): Notice
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::NOTICES_READ);
        return $this->notices->byPublicId($tenant->id, $publicId) ?? throw Failure::notFound('notice');
    }

    /** Dismiss an open notice. Dismissing one that is already closed changes nothing and answers it as it is. */
    public function dismiss(Actor $actor, string $tenantPublicId, string $publicId): Notice
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::NOTICES_WRITE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): Notice {
            $notice = $this->notices->byPublicId($tenant->id, $publicId) ?? throw Failure::notFound('notice');
            if ($this->notices->close($notice->id, 'dismissed', $actor->labelIn($tenant->id))) {
                $this->audit->record($actor, $tenant->id, 'notice.dismissed', 'notice', $notice->publicId, ['kind' => $notice->kind]);
            }
            return $this->notices->byId($notice->id) ?? $notice;
        });
    }

    /**
     * Mailkern disabled $endpoint after its failure streak: an open notice for the tenant's owners and the e-mail
     * job. Never the URL (it may hold a secret): the description, or the host, names the endpoint.
     */
    public function endpointDisabled(WebhookEndpoint $endpoint, string $reason): Notice
    {
        $name = $endpoint->description !== '' ? '"' . $endpoint->description . '"' : 'to ' . (parse_url($endpoint->url, PHP_URL_HOST) ?: 'its host');
        // The reason carries the last error, which may quote a URL (a redirect's target, a client error): never one.
        $reason = (string) preg_replace('~[a-z][a-z0-9+.-]*://\S+~i', '(a URL)', str_replace($endpoint->url, '(the endpoint URL)', $reason));
        $title = 'Webhook endpoint ' . mb_substr($name, 0, 120) . ' was disabled';
        $body = "Mailkern stopped sending events to the webhook endpoint $name ({$endpoint->publicId}). $reason"
            . ' Events wait and are sent once the endpoint is resumed: fix the receiving side, then open Webhooks and resume it.';
        $opened = $this->notices->open($endpoint->tenantId, 'webhook_endpoint_disabled', 'webhook_endpoint', $endpoint->publicId, $title, $body);
        if ($opened['created']) {
            $notice = $opened['notice'];
            $this->audit->record(Actor::system(), $endpoint->tenantId, 'notice.created', 'notice', $notice->publicId, ['kind' => $notice->kind, 'subject' => $endpoint->publicId]);
            $this->queue->enqueue(NoticeEmailHandler::TYPE, ['notice_id' => $notice->id], ['unique_key' => NoticeEmailHandler::TYPE . ':' . $notice->publicId, 'lane' => 'default', 'max_attempts' => 3, 'tenant_id' => $endpoint->tenantId]);
        }
        return $opened['notice'];
    }

    /** The cause of a subject's open notices is gone (an endpoint resumed or deleted): resolved, by Mailkern. */
    public function resolve(int $tenantId, string $subjectType, string $subjectPublicId, string $why): void
    {
        foreach ($this->notices->openFor($tenantId, $subjectType, $subjectPublicId) as $notice) {
            if ($this->notices->close($notice->id, 'resolved', $why)) {
                $this->audit->record(Actor::system(), $tenantId, 'notice.resolved', 'notice', $notice->publicId, ['kind' => $notice->kind, 'why' => $why]);
            }
        }
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }
}
