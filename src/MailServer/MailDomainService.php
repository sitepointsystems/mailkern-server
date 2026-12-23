<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Deletion\ActorReferences;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Deletion\DeletionPlan;
use Mailkern\Deletion\NotDeleted;
use Mailkern\Domains\Dns\DnsResolver;
use Mailkern\Kernel\Failure;
use Mailkern\MailServer\DomainConnect\DomainConnect;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * The domains a tenant receives mail for, as a resource (docs/MAILSERVER.md section 1, M1.15): create, read, list,
 * update (inbound on or off, the catch-all), soft delete, restore and hard delete. mk-mail learns of a change through /internal/v1
 * when its cache entry expires (at most 5 minutes; the change feed comes later).
 *
 * A live domain is one tenant's only: adding a domain another tenant has is refused with 409, and so is restoring a
 * domain someone added meanwhile. The first mail domain gives the tenant its directory name in mk-mail's store.
 *
 * The catch-all (#1704) is one domain's, never the whole tenant's: a live mailbox or shared mailbox of the same tenant,
 * in any of its mail domains, that takes mail to the domain's unknown addresses (MailDirectory::recipient).
 *
 * Delete rules (docs/PLAN.md section 5): soft delete keeps the domain and its mailboxes as they are; mk-mail no longer
 * takes mail for it and its mailboxes no longer log in, until it is restored. Hard delete is blocked while the domain
 * has live mailboxes (delete them first); its deleted mailboxes go with it.
 */
final class MailDomainService
{
    public function __construct(
        private readonly Connection $db,
        private readonly MailDomainRepository $domains,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly ConfirmTokens $tokens,
        private readonly DkimKeys $dkim,
        private readonly DnsResolver $dns,
        private readonly ActorReferences $references,
        private readonly MailDomainRecords $records,
        private readonly ?DomainConnect $domainConnect = null,
        /** The erasure of the deleted mailboxes' mail from mk-mail's store (#1546, #1571), written with the hard delete. */
        private readonly ?MailStoreErasures $erasures = null,
    ) {
    }

    /** Whether "Connect your DNS" (work item #602) is set up: the signing key is configured. */
    public function domainConnectEnabled(): bool
    {
        return $this->domainConnect?->enabled() ?? false;
    }

    /**
     * Connect your DNS (work item #602): check the records now, then find out whether the domain's DNS provider takes
     * Mailkern's Domain Connect template, and if so the signed URL of the provider's page where the user confirms the
     * missing records. Nothing changes in DNS here, and no credential for the zone is asked for or kept: the provider
     * asks the user. The audit log keeps the outcome, the provider and the groups, not the URL.
     *
     * @return array<string, mixed> the plan, with check_error when a lookup of the check got no answer
     */
    public function dnsConnect(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAIL_DOMAINS_WRITE);
        $domain = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('mail domain');
        if ($domain->isDeleted()) {
            throw Failure::conflict('deleted', 'This mail domain is deleted. Restore it before connecting its DNS.');
        }
        $error = null;
        if ($this->domainConnectEnabled()) {
            [$domain, $error] = $this->runCheck($domain);
        }
        $plan = ($this->domainConnect ?? throw new \LogicException('Domain Connect is not wired.'))
            ->plan($domain, $tenant->publicId, $this->dkim->records($domain), $this->records->records($domain));
        $this->audit->record($actor, $tenant->id, 'mail_domain.dns_connect', 'mail_domain', $domain->publicId, [
            'status' => $plan['status'],
            'reason' => $plan['reason'],
            'provider' => $plan['provider']['id'] ?? null,
            'groups' => $plan['groups'],
        ] + ($error === null ? [] : ['error' => mb_substr($error, 0, 300)]));
        return $plan + ['check_error' => $error];
    }

    /**
     * The MX, SPF and DMARC records of a domain (M2.7), for its API representation.
     *
     * @return list<array<string, mixed>>
     */
    public function dnsRecords(MailDomain $domain): array
    {
        return $this->records->records($domain);
    }

    /**
     * @param list<MailDomain> $domains
     * @return array<int, list<array<string, mixed>>>
     */
    public function dnsRecordsOf(array $domains): array
    {
        return $this->records->recordsOf($domains);
    }

    /**
     * The DKIM records of a domain (M2.2), for its API representation.
     *
     * @return list<array<string, mixed>>
     */
    public function dkimRecords(MailDomain $domain): array
    {
        return $this->dkim->records($domain);
    }

    /**
     * @param list<MailDomain> $domains
     * @return array<int, list<array<string, mixed>>>
     */
    public function dkimRecordsOf(array $domains): array
    {
        return $this->dkim->recordsOf($domains);
    }

    /**
     * Check now: look up the domain's DKIM records, and its MX, SPF and DMARC records (M2.7), in DNS. A domain without
     * keys (added before M2.2) gets its first pair here. A lookup that gets no answer leaves that record's status as it
     * was, and the first error is returned.
     *
     * @return array{0: MailDomain, 1: ?string}
     */
    public function check(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAIL_DOMAINS_WRITE);
        $domain = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('mail domain');
        if ($domain->isDeleted()) {
            throw Failure::conflict('deleted', 'This mail domain is deleted. Restore it before checking it.');
        }
        [$checked, $error] = $this->runCheck($domain);
        $this->audit->record($actor, $tenant->id, 'mail_domain.checked', 'mail_domain', $domain->publicId, [
            'dkim' => array_map(static fn (array $r): array => ['selector' => $r['selector'], 'status' => $r['status']], $this->dkim->records($domain)),
            'records' => array_column($this->records->records($domain), 'status', 'purpose'),
            'dns_status' => ['from' => $domain->dnsStatus, 'to' => $checked->dnsStatus],
        ] + ($error === null ? [] : ['error' => mb_substr($error, 0, 300)]));
        return [$checked, $error];
    }

    /**
     * The scheduled check (M5.1, MailDomainRefreshTask): the same lookups as Check now, as the system, for a live domain
     * of a tenant that is not deleted. Only a change of the domain's DNS status goes to the audit log, so an hourly
     * check of a domain that stays complete leaves no trace there. Null when the domain is not to be checked.
     */
    public function refresh(int $domainId): ?MailDomain
    {
        $domain = $this->domains->byId($domainId);
        if ($domain === null || $domain->isDeleted()) {
            return null;
        }
        $tenant = $this->tenants->byId($domain->tenantId);
        if ($tenant === null || $tenant->isInactive()) {
            return null;
        }
        [$checked, $error] = $this->runCheck($domain);
        if ($checked->dnsStatus !== $domain->dnsStatus) {
            $this->audit->record(Actor::system(), $domain->tenantId, 'mail_domain.dns_status_changed', 'mail_domain', $domain->publicId, [
                'from' => $domain->dnsStatus,
                'to' => $checked->dnsStatus,
                'records' => array_column($this->records->records($checked), 'status', 'purpose'),
            ] + ($error === null ? [] : ['error' => mb_substr($error, 0, 300)]));
        }
        return $checked;
    }

    /**
     * Look the records up, keep what DNS showed and the summary. A domain without keys (added before M2.2) gets its first
     * pair here. A lookup without an answer leaves its record as it was; the summary is then of what is known.
     *
     * @return array{0: MailDomain, 1: ?string} the domain as checked, and the first lookup error
     */
    private function runCheck(MailDomain $domain): array
    {
        $this->dkim->ensure($domain);
        $error = $this->dkim->check($domain, $this->dns);
        $recordsError = $this->records->check($domain, $this->dns);
        $error ??= $recordsError;
        $this->domains->recordCheck($domain->id, self::dnsStatus($this->dkim->records($domain), $this->records->records($domain)), $this->db->now());
        return [$this->domains->byId($domain->id) ?? $domain, $error];
    }

    /**
     * The summary of a domain's records: complete when every record it should have was found. A DKIM key that is retiring
     * does not count: it leaves DNS on its own schedule, and neither does an optional record (the SRV records, M5.7). A
     * domain with no records known yet is unchecked.
     *
     * @param list<array<string, mixed>> $dkim
     * @param list<array<string, mixed>> $records
     */
    public static function dnsStatus(array $dkim, array $records): string
    {
        $current = array_values(array_filter($dkim, static fn (array $r): bool => ($r['retire_after'] ?? null) === null));
        // the client set-up SRV records (M5.7) are optional: they help clients, mail works without them
        $required = array_values(array_filter($records, static fn (array $r): bool => ($r['required'] ?? true) !== false));
        $all = [...$current, ...$required];
        if ($all === [] || array_filter($all, static fn (array $r): bool => $r['status'] !== 'pending') === []) {
            return 'unchecked';
        }
        foreach ($all as $r) {
            if ($r['status'] !== 'found') {
                return 'incomplete';
            }
        }
        return 'complete';
    }

    /** Rotate the domain's DKIM keys: a new pair, the old one retiring in seven days. */
    public function rotateDkim(Actor $actor, string $tenantPublicId, string $publicId): MailDomain
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAIL_DOMAINS_WRITE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): MailDomain {
            $found = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('mail domain');
            $domain = $this->domains->lock($found->id) ?? throw Failure::notFound('mail domain');
            if ($domain->isDeleted()) {
                throw Failure::conflict('deleted', 'This mail domain is deleted. Restore it before rotating its keys.');
            }
            $selectors = $this->dkim->rotate($domain);
            $this->audit->record($actor, $tenant->id, 'mail_domain.dkim_rotated', 'mail_domain', $domain->publicId, $selectors);
            return $domain;
        });
    }

    /** @param array<string, mixed> $input */
    public function create(Actor $actor, string $tenantPublicId, array $input): MailDomain
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAIL_DOMAINS_WRITE);
        $clean = MailRules::forDomainCreate($input);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before adding mail domains.');
        }
        return $this->db->transaction(function () use ($actor, $tenant, $clean): MailDomain {
            if ($this->domains->liveDomainTaken($clean['domain'])) {
                throw Failure::conflict('domain_taken', "{$clean['domain']} already receives mail in Mailkern.");
            }
            $catchAll = $this->catchAllTarget($tenant, $clean['catch_all_mailbox_id'] ?? null);
            $this->domains->ensureTenantStoreId($tenant->id);
            $created = $this->domains->create([
                'domain' => $clean['domain'],
                'inbound_enabled' => ($clean['inbound_enabled'] ?? true) ? 1 : 0,
                'catch_all_mailbox_id' => $catchAll,
            ], $actor, $tenant->id);
            $this->dkim->ensure($created);
            $this->audit->record($actor, $tenant->id, 'mail_domain.created', 'mail_domain', $created->publicId, [
                'domain' => $created->domain,
                'inbound_enabled' => $created->inboundEnabled,
                'catch_all' => $created->catchAllMailboxId,
                'dkim_selectors' => array_column($this->dkim->records($created), 'selector'),
            ]);
            return $created;
        });
    }

    public function get(Actor $actor, string $tenantPublicId, string $publicId): MailDomain
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAIL_DOMAINS_READ);
        return $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('mail domain');
    }

    /** @return Page<MailDomain> */
    public function list(Actor $actor, string $tenantPublicId, ListQuery $query): Page
    {
        return $this->domains->list($query, $this->tenant($actor, $tenantPublicId, Scope::MAIL_DOMAINS_READ)->id);
    }

    /** @param array<string, mixed> $input */
    public function update(Actor $actor, string $tenantPublicId, string $publicId, ?int $version, array $input): MailDomain
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAIL_DOMAINS_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        $found = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('mail domain');
        $clean = MailRules::forDomainUpdate($input);
        return $this->db->transaction(function () use ($actor, $tenant, $found, $version, $clean): MailDomain {
            $current = $this->domains->lock($found->id) ?? throw Failure::notFound('mail domain');
            if ($current->isDeleted()) {
                throw Failure::conflict('deleted', 'This mail domain is deleted. Restore it before editing it.');
            }
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The mail domain changed since version $version; it is at version {$current->version}. Load it again.");
            }
            $set = [];
            $detail = [];
            if (isset($clean['inbound_enabled']) && $clean['inbound_enabled'] !== $current->inboundEnabled) {
                $set['inbound_enabled'] = $clean['inbound_enabled'] ? 1 : 0;
                $detail['inbound_enabled'] = ['from' => $current->inboundEnabled, 'to' => $clean['inbound_enabled']];
            }
            if (array_key_exists('catch_all_mailbox_id', $clean)) {
                $target = $this->catchAllTarget($tenant, $clean['catch_all_mailbox_id']);
                if ($clean['catch_all_mailbox_id'] !== $current->catchAllMailboxId) {
                    $set['catch_all_mailbox_id'] = $target;
                    $detail['catch_all'] = ['from' => $current->catchAllMailboxId, 'to' => $clean['catch_all_mailbox_id']];
                }
            }
            if ($set !== []) {
                $this->domains->update($current->id, $version, $set)
                    || throw Failure::preconditionFailed('The mail domain changed while you saved. Load it again.');
                $this->audit->record($actor, $tenant->id, 'mail_domain.updated', 'mail_domain', $current->publicId, $detail);
            }
            return $this->domains->lock($current->id) ?? throw Failure::notFound('mail domain');
        });
    }

    /**
     * The row id of the mailbox a catch-all names (#1704), null for none. A mailbox of another tenant, a deleted one and
     * an unknown id get the same 422, so the answer does not tell which ids exist elsewhere.
     */
    private function catchAllTarget(Tenant $tenant, ?string $mailboxPublicId): ?int
    {
        if ($mailboxPublicId === null) {
            return null;
        }
        return $this->domains->liveMailboxId($tenant->id, $mailboxPublicId)
            ?? throw Failure::field('/catch_all_mailbox_id', 'unknown_mailbox', 'The catch-all must be one of this tenant\'s mailboxes or shared mailboxes, and not a deleted one.');
    }

    public function delete(Actor $actor, string $tenantPublicId, string $publicId): MailDomain
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAIL_DOMAINS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): MailDomain {
            $domain = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('mail domain');
            if ($domain->isDeleted()) {
                return $domain;
            }
            $this->domains->softDelete($domain->id, $actor);
            $this->audit->record($actor, $tenant->id, 'mail_domain.deleted', 'mail_domain', $domain->publicId, ['domain' => $domain->domain]);
            return $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('mail domain');
        });
    }

    public function restore(Actor $actor, string $tenantPublicId, string $publicId): MailDomain
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAIL_DOMAINS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): MailDomain {
            $found = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('mail domain');
            $domain = $this->domains->lock($found->id) ?? throw Failure::notFound('mail domain');
            if (!$domain->isDeleted()) {
                throw Failure::conflict('not_deleted', 'This mail domain is not deleted.');
            }
            if ($tenant->isInactive()) {
                throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
            }
            if ($this->domains->liveDomainTaken($domain->domain, $domain->id)) {
                throw Failure::conflict('restore_conflict', "{$domain->domain} receives mail in Mailkern again since this domain was deleted. Delete that one first.");
            }
            $this->domains->restore($domain->id);
            $this->audit->record($actor, $tenant->id, 'mail_domain.restored', 'mail_domain', $domain->publicId, ['domain' => $domain->domain]);
            return $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('mail domain');
        });
    }

    /** @return array<string, mixed> */
    public function previewHardDelete(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAIL_DOMAINS_DELETE);
        $domain = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('mail domain');
        NotDeleted::refuse($domain->isDeleted(), 'mail domain');
        $plan = $this->plan($domain);
        return $plan->toApi() + ($plan->isBlocked() ? ['confirm_token' => null, 'expires_at' => null] : $this->tokens->issue($actor, $plan));
    }

    public function hardDelete(Actor $actor, string $tenantPublicId, string $publicId, ?string $token): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAIL_DOMAINS_DELETE);
        $this->db->transaction(function () use ($actor, $tenant, $publicId, $token): void {
            $found = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('mail domain');
            $domain = $this->domains->lock($found->id) ?? throw Failure::notFound('mail domain');
            NotDeleted::refuse($domain->isDeleted(), 'mail domain');
            $plan = $this->plan($domain);
            if ($plan->isBlocked()) {
                throw Failure::conflict('blocked', 'Something still depends on this mail domain.', ['blocked_by' => $plan->blockers()]);
            }
            $this->tokens->consume($token, $actor, $plan);
            // Its deleted mailboxes go too: what they sent to other domains (M2.3) keeps their address as a label.
            foreach ($this->db->column('SELECT id FROM mailboxes WHERE mail_domain_id = ?', [$domain->id]) as $mailboxId) {
                $this->references->detach(Actor::MAILBOX, (int) $mailboxId);
                $this->erasures?->forMailbox($tenant->id, (int) $mailboxId); // its store ids, before the row goes (#1571)
            }
            $this->domains->hardDelete($domain->id);
            $this->audit->record($actor, $tenant->id, 'mail_domain.erased', 'mail_domain', $domain->publicId, ['domain' => $domain->domain] + $plan->toApi());
        });
    }

    /** What erasing the domain does: its deleted mailboxes go with it; live ones block it. */
    public function plan(MailDomain $domain): DeletionPlan
    {
        $plan = (new DeletionPlan('mail_domain', $domain->publicId, $domain->domain))
            ->cascade('mailbox', $domain->deletedMailboxes, "Deleted mailboxes in this domain, with their password hashes; the mail server erases their stored mail within minutes, and backups keep it until they rotate (14 days)")
            ->cascade('dkim_key', $this->dkim->count($domain), 'The DKIM keys of this domain; mail they signed no longer verifies once their DNS records are removed');
        // Aliases in this domain (M5.2), also of mailboxes in other domains: they go with it.
        $aliases = (int) $this->db->value('SELECT COUNT(*) FROM mail_aliases WHERE mail_domain_id = ?', [$domain->id]);
        if ($aliases > 0) {
            $plan->cascade('mail_alias', $aliases, 'Aliases in this domain, of any of the tenant\'s mailboxes; mail to them is refused from then on');
        }
        return $plan->blockIf($domain->liveMailboxes > 0, 'mailbox', $domain->liveMailboxes, 'Mailboxes in this domain that are not deleted; delete them first');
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
