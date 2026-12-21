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
            $this->created($opened['notice'], $endpoint->publicId);
        }
        return $opened['notice'];
    }

    /**
     * The tenant's mail storage reached a level of its cap (#1550, decision Q9): mail_storage_high at 90 %,
     * mail_storage_full at 100 %. Opened once per crossing: not again while the crossing's notice is open, nor after a
     * person dismissed it, until storageEased saw the tenant below 85 %. A full notice takes the place of an open high
     * one, and a high notice is not opened while a full crossing lasts. Null when nothing was opened.
     *
     * @param string $usedText what is used of what, in words ("45 of 50 GiB")
     */
    public function storageLevel(Tenant $tenant, string $kind, int $percent, string $usedText): ?Notice
    {
        if (!in_array($kind, Notice::STORAGE_KINDS, true)) {
            throw new \InvalidArgumentException("Not a storage notice: $kind");
        }
        return $this->db->transaction(function () use ($tenant, $kind, $percent, $usedText): ?Notice {
            if ($this->crossingLasts($tenant->id, $kind) || ($kind === Notice::STORAGE_HIGH && $this->crossingLasts($tenant->id, Notice::STORAGE_FULL))) {
                return null;
            }
            if ($kind === Notice::STORAGE_FULL) {
                $this->closeStorage($tenant->id, Notice::STORAGE_HIGH, 'the storage is full: a new notice says so');
            }
            [$title, $body] = $kind === Notice::STORAGE_FULL
                ? ['Mail storage is full', "Mail storage is full ($usedText): new mail waits until room is made or the cap is raised. Senders are asked to try again later, and mail people keep is not touched. Delete mail, or ask for a larger cap."]
                : ["Mail storage is $percent % full", "Mail storage is $percent % full ($usedText). At the cap new mail waits until room is made. Delete mail, or ask for a larger cap."];
            $opened = $this->notices->open($tenant->id, $kind, Notice::SUBJECT_TENANT, $tenant->publicId, $title, $body);
            if (!$opened['created']) {
                return null;
            }
            $this->created($opened['notice'], $tenant->publicId);
            return $opened['notice'];
        });
    }

    /**
     * The tenant's mail storage is below 85 % of its cap, or it has no cap any more (#1550): its storage crossings end.
     * An open notice is resolved; a dismissed one is marked ended (`notice.crossing_ended`), so the next crossing
     * opens a new one. Returns how many it ended.
     */
    public function storageEased(Tenant $tenant, string $why): int
    {
        return $this->db->transaction(function () use ($tenant, $why): int {
            $ended = 0;
            foreach (Notice::STORAGE_KINDS as $kind) {
                $ended += $this->closeStorage($tenant->id, $kind, $why);
            }
            return $ended;
        });
    }

    /** Whether the tenant's newest notice of $kind is open, or dismissed with its crossing not ended yet. */
    private function crossingLasts(int $tenantId, string $kind): bool
    {
        $newest = $this->notices->newestOf($tenantId, $kind);
        if ($newest === null || $newest->state === 'resolved') {
            return false;
        }
        return $newest->isOpen() || !$this->crossingEnded($tenantId, $newest);
    }

    private function crossingEnded(int $tenantId, Notice $notice): bool
    {
        return $this->db->value("SELECT 1 FROM audit_events WHERE tenant_id = ? AND action = 'notice.crossing_ended' AND target_type = 'notice' AND target_public_id = ? LIMIT 1", [$tenantId, $notice->publicId]) !== null;
    }

    /** Ends the crossing of the tenant's newest notice of $kind: resolves it if open, marks it ended if dismissed. */
    private function closeStorage(int $tenantId, string $kind, string $why): int
    {
        $newest = $this->notices->newestOf($tenantId, $kind);
        if ($newest === null || $newest->state === 'resolved') {
            return 0;
        }
        if ($newest->isOpen()) {
            if ($this->notices->close($newest->id, 'resolved', $why)) {
                $this->audit->record(Actor::system(), $tenantId, 'notice.resolved', 'notice', $newest->publicId, ['kind' => $newest->kind, 'why' => $why]);
                return 1;
            }
            return 0;
        }
        if ($this->crossingEnded($tenantId, $newest)) {
            return 0;
        }
        $this->audit->record(Actor::system(), $tenantId, 'notice.crossing_ended', 'notice', $newest->publicId, ['kind' => $newest->kind, 'why' => $why]);
        return 1;
    }

    /** A new notice: audited, and the owners' e-mail queued. */
    private function created(Notice $notice, string $subjectPublicId): void
    {
        $this->audit->record(Actor::system(), $notice->tenantId, 'notice.created', 'notice', $notice->publicId, ['kind' => $notice->kind, 'subject' => $subjectPublicId]);
        $this->queue->enqueue(NoticeEmailHandler::TYPE, ['notice_id' => $notice->id], ['unique_key' => NoticeEmailHandler::TYPE . ':' . $notice->publicId, 'lane' => 'default', 'max_attempts' => 3, 'tenant_id' => $notice->tenantId]);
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
