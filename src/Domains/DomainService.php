<?php

declare(strict_types=1);

namespace Mailkern\Domains;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Deletion\DeletionPlan;
use Mailkern\Deletion\NotDeleted;
use Mailkern\Delivery\Providers\ErrorCategory;
use Mailkern\Delivery\Providers\ProviderException;
use Mailkern\Delivery\Providers\Ses\SesProvider;
use Mailkern\Domains\Dns\DnsLookupFailed;
use Mailkern\Domains\Dns\DnsResolver;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Json;
use Mailkern\SesConnections\SesConnection;
use Mailkern\SesConnections\SesConnectionRepository;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * Sending domains of a tenant: create, read, list, update, soft delete, restore and hard delete (docs/PLAN.md
 * section 4), plus "check now" and the scheduled check (DomainRefreshTask). Adapted from HeySender's
 * identity handling (Delivery/Providers/Ses/SesProvider createIdentity, setMailFrom, describe, and
 * ConnectionService::dnsRecords).
 *
 * A check, through the domain's SES connection and with the tenant's own key: creates the SES identity when
 * it does not exist yet, reads its DKIM tokens and statuses, sets the custom MAIL FROM domain when SES does
 * not have it, then looks up every record the domain needs (DnsResolver) and derives the state
 * (DomainState): verified only when SES and DNS agree. A check never runs inside a database transaction,
 * and its results are dropped when a person changed the domain while it ran.
 *
 * Delete rules (section 5): soft delete keeps everything, so restore brings the domain back as it was.
 * Hard delete erases the domain and its records, and removes it from the domain list of every API key
 * restricted to it (the preview names keys that would be left with no domain). The SES identity in the
 * tenant's AWS account stays: it belongs to the tenant, and the records at their DNS host are theirs too.
 * Messages, which will block a hard delete, arrive in slice 7.
 */
final class DomainService
{
    public function __construct(
        private readonly Connection $db,
        private readonly DomainRepository $domains,
        private readonly DnsRecordRepository $records,
        private readonly SesConnectionRepository $connections,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly ConfirmTokens $tokens,
        private readonly SesProvider $ses,
        private readonly DnsResolver $dns,
    ) {
    }

    /** @param array<string, mixed> $input */
    public function create(Actor $actor, string $tenantPublicId, array $input): Domain
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::DOMAINS_WRITE);
        $clean = DomainRules::forCreate($input);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before adding sending domains.');
        }
        $domain = $this->db->transaction(function () use ($actor, $tenant, $clean): Domain {
            $connection = $this->liveConnection($tenant, $clean['ses_connection_id']);
            if ($this->domains->liveDomainTaken($tenant->id, $clean['domain'])) {
                throw Failure::field('/domain', 'taken', 'This tenant already has that sending domain.');
            }
            $created = $this->domains->create([
                'ses_connection_id' => $connection->id,
                'domain' => $clean['domain'],
                'state' => DomainState::PENDING,
                'state_reason' => '',
                'mail_from_domain' => $clean['mail_from_domain'],
            ], $actor, $tenant->id);
            $domain = $this->settle($created->id);
            $this->audit->record($actor, $tenant->id, 'domain.created', 'domain', $domain->publicId, [
                'domain' => $domain->domain,
                'ses_connection_id' => $connection->publicId,
                'mail_from_domain' => $domain->mailFromDomain,
            ]);
            return $domain;
        });
        return $this->checkAs($actor, $domain);
    }

    public function get(Actor $actor, string $tenantPublicId, string $publicId): Domain
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::DOMAINS_READ);
        return $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('domain');
    }

    /** @return Page<Domain> */
    public function list(Actor $actor, string $tenantPublicId, ListQuery $query): Page
    {
        return $this->domains->list($query, $this->tenant($actor, $tenantPublicId, Scope::DOMAINS_READ)->id);
    }

    /** @return list<DnsRecord> the records of a domain, in the order to show them */
    public function records(Domain $domain): array
    {
        return $this->records->forDomain($domain->id);
    }

    /**
     * @param list<Domain> $domains
     * @return array<int, list<DnsRecord>> by domain id
     */
    public function recordsOf(array $domains): array
    {
        return $this->records->forDomains(array_map(static fn (Domain $d): int => $d->id, $domains));
    }

    /** @param array<string, mixed> $input */
    public function update(Actor $actor, string $tenantPublicId, string $publicId, ?int $version, array $input): Domain
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::DOMAINS_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        $found = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('domain');
        $clean = DomainRules::forUpdate($input, $found->domain);
        $result = $this->db->transaction(function () use ($actor, $tenant, $found, $version, $clean): array {
            $current = $this->domains->lock($found->id) ?? throw Failure::notFound('domain');
            if ($current->isDeleted()) {
                throw Failure::conflict('deleted', 'This sending domain is deleted. Restore it before editing it.');
            }
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The sending domain changed since version $version; it is at version {$current->version}. Load it again.");
            }
            $set = [];
            $detail = ['fields' => array_keys($clean)];
            $newConnection = null;
            if (isset($clean['ses_connection_id']) && $clean['ses_connection_id'] !== $current->connectionPublicId) {
                $newConnection = $this->liveConnection($tenant, $clean['ses_connection_id']);
                $set['ses_connection_id'] = $newConnection->id;
                $detail['ses_connection_id'] = ['from' => $current->connectionPublicId, 'to' => $newConnection->publicId];
            }
            if (array_key_exists('mail_from_domain', $clean) && $clean['mail_from_domain'] !== $current->mailFromDomain) {
                $set['mail_from_domain'] = $clean['mail_from_domain'];
                $set['mail_from_synced'] = 0;
                $detail['mail_from_domain'] = ['from' => $current->mailFromDomain, 'to' => $clean['mail_from_domain']];
            }
            if ($set !== []) {
                $this->domains->update($current->id, $version, $set) || throw Failure::preconditionFailed('The sending domain changed while you saved. Load it again.');
                if ($newConnection !== null) {
                    // Another connection is another AWS account or region: the identity starts again there.
                    $this->domains->resetIdentity($current->id);
                }
            }
            $domain = $this->settle($current->id);
            $this->audit->record($actor, $tenant->id, 'domain.updated', 'domain', $domain->publicId, $detail);
            return ['domain' => $domain, 'check' => $set !== []];
        });
        return $result['check'] ? $this->checkAs($actor, $result['domain']) : $result['domain'];
    }

    public function delete(Actor $actor, string $tenantPublicId, string $publicId): Domain
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::DOMAINS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): Domain {
            $domain = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('domain');
            if ($domain->isDeleted()) {
                return $domain;
            }
            $this->domains->softDelete($domain->id, $actor);
            $this->audit->record($actor, $tenant->id, 'domain.deleted', 'domain', $domain->publicId, ['domain' => $domain->domain]);
            return $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('domain');
        });
    }

    public function restore(Actor $actor, string $tenantPublicId, string $publicId): Domain
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::DOMAINS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): Domain {
            $found = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('domain');
            $domain = $this->domains->lock($found->id) ?? throw Failure::notFound('domain');
            if (!$domain->isDeleted()) {
                throw Failure::conflict('not_deleted', 'This sending domain is not deleted.');
            }
            if ($tenant->isInactive()) {
                throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
            }
            if ($domain->connectionDeletedAt !== null) {
                throw Failure::conflict('parent_deleted', "The SES connection \"{$domain->connectionName}\" is deleted. Restore it first.");
            }
            if ($this->domains->liveDomainTaken($tenant->id, $domain->domain, $domain->id)) {
                throw Failure::conflict('restore_conflict', "This tenant already has {$domain->domain} as a live sending domain. Delete that one first.");
            }
            $this->domains->restore($domain->id);
            $this->audit->record($actor, $tenant->id, 'domain.restored', 'domain', $domain->publicId, ['domain' => $domain->domain]);
            return $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('domain');
        });
    }

    /** @return array<string, mixed> */
    public function previewHardDelete(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::DOMAINS_DELETE);
        $domain = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('domain');
        NotDeleted::refuse($domain->isDeleted(), 'domain');
        $plan = $this->plan($domain);
        return $plan->toApi() + ($plan->isBlocked() ? ['confirm_token' => null, 'expires_at' => null] : $this->tokens->issue($actor, $plan));
    }

    public function hardDelete(Actor $actor, string $tenantPublicId, string $publicId, ?string $token): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::DOMAINS_DELETE);
        $this->db->transaction(function () use ($actor, $tenant, $publicId, $token): void {
            $found = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('domain');
            $domain = $this->domains->lock($found->id) ?? throw Failure::notFound('domain');
            NotDeleted::refuse($domain->isDeleted(), 'domain');
            $plan = $this->plan($domain);
            if ($plan->isBlocked()) {
                throw Failure::conflict('blocked', 'Something still depends on this sending domain.', ['blocked_by' => $plan->blockers()]);
            }
            $this->tokens->consume($token, $actor, $plan);
            $this->domains->hardDelete($domain->id);
            $this->audit->record($actor, $tenant->id, 'domain.erased', 'domain', $domain->publicId, ['domain' => $domain->domain] + $plan->toApi());
        });
    }

    /**
     * What erasing the domain does: its records go with it, and it leaves the domain list of every API key
     * restricted to it; keys left with an empty list are named, because they can then send from no domain.
     * Slice 7 adds the block while messages refer to the domain.
     */
    public function plan(Domain $domain): DeletionPlan
    {
        $keys = $this->domains->restrictedKeys($domain->id);
        $emptied = array_values(array_filter($keys, static fn (array $k): bool => $k['others'] === 0));
        $description = 'API keys restricted to this domain lose it from their domain list';
        if ($emptied !== []) {
            $description .= '; ' . (count($emptied) === 1 ? 'this key is' : 'these keys are') . ' left with no domain and can send from none until one is added: '
                . implode(', ', array_map(static fn (array $k): string => "{$k['name']} ({$k['public_id']})", $emptied));
        }
        $messages = $this->domains->messageCounts($domain->id);
        return (new DeletionPlan('domain', $domain->publicId, $domain->domain))
            ->cascade('dns_record', $this->records->countForDomain($domain->id), "DNS records Mailkern generated for this domain (what is published at the DNS host stays, and so does the SES identity in the tenant's AWS account)")
            ->detach('api_key_domain', count($keys), mb_substr($description, 0, 1000))
            ->detach('message', $messages['total'] - $messages['in_flight'], 'Messages sent from this domain stay, with their from address')
            ->blockIf($messages['in_flight'] > 0, 'message', $messages['in_flight'], 'Messages from this domain that may still go out (queued or being sent); cancel them or wait until they are sent');
    }

    /** "Check now": the same check the scheduler runs, at once, for a person or a key with the write scope. */
    public function check(Actor $actor, string $tenantPublicId, string $publicId): Domain
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::DOMAINS_WRITE);
        $domain = $this->domains->find($publicId, $tenant->id) ?? throw Failure::notFound('domain');
        if ($domain->isDeleted()) {
            throw Failure::conflict('deleted', 'This sending domain is deleted. Restore it before checking it.');
        }
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
        }
        if ($domain->connectionDeletedAt !== null) {
            throw Failure::conflict('parent_deleted', "The SES connection \"{$domain->connectionName}\" is deleted. Restore it, or move the domain to another connection.");
        }
        return $this->checkAs($actor, $domain);
    }

    /**
     * The scheduled check of one domain (DomainRefreshTask). A change of state is audited with the system as
     * actor. Returns null when the domain, its connection or its tenant is gone or deleted.
     */
    public function refresh(int $domainId): ?Domain
    {
        $domain = $this->domains->byId($domainId);
        if ($domain === null || $domain->isDeleted() || $domain->connectionDeletedAt !== null) {
            return null;
        }
        $tenant = $this->tenants->byId($domain->tenantId);
        if ($tenant === null || $tenant->isInactive()) {
            return null;
        }
        $checked = $this->runCheck($domain);
        if ($checked->state !== $domain->state) {
            $this->audit->record(Actor::system(), $checked->tenantId, 'domain.state_changed', 'domain', $checked->publicId, ['from' => $domain->state, 'to' => $checked->state, 'reason' => $checked->stateReason]);
        }
        return $checked;
    }

    private function checkAs(Actor $actor, Domain $domain): Domain
    {
        $checked = $this->runCheck($domain);
        $this->audit->record($actor, $checked->tenantId, 'domain.checked', 'domain', $checked->publicId, [
            'from' => $domain->state,
            'to' => $checked->state,
            'dkim_status' => $checked->dkimStatus,
            'error' => $checked->lastError,
        ]);
        return $checked;
    }

    /** Ask SES and DNS, outside any transaction, then store what they said if nobody changed the domain meanwhile. */
    private function runCheck(Domain $domain): Domain
    {
        $now = $this->db->now();
        $set = ['last_checked_at' => $now];
        $error = null;
        $connection = $this->connections->byId($domain->sesConnectionId);
        $usable = $connection !== null && $connection->hasKey() && $connection->keyVerifiedAt !== null;
        $tokens = $domain->dkimTokens;
        $region = $domain->identityRegion ?? $domain->connectionRegion;
        if ($connection !== null && $usable) {
            try {
                $facts = $this->identityFacts($connection, $domain, $now);
                $set += $facts['set'];
                $tokens = $facts['tokens'];
                $region = $facts['region'];
            } catch (ProviderException $e) {
                $error = $e->getMessage();
                if ($e->category !== ErrorCategory::Transient) {
                    $set['identity_error'] = mb_substr($error, 0, 500);
                }
            }
        } elseif ($domain->identityCreated()) {
            $error = "The SES connection \"{$domain->connectionName}\" has no working key, so SES was not asked. DNS was checked.";
        }
        // DNS: every record the domain needs with what SES said now.
        $expected = DnsRecords::expected($domain->domain, $tokens, $domain->mailFromDomain, $region);
        $seen = [];
        $dnsError = null;
        foreach ($expected as $record) {
            try {
                $values = $this->dns->lookup($record['name'], $record['type']);
            } catch (DnsLookupFailed $e) {
                $dnsError ??= $e->getMessage();
                continue;
            }
            $seen[$record['purpose'] . ' ' . $record['name']] = ['value' => $record['value']] + DnsRecords::judge($record['purpose'], $record['value'], $values);
        }
        $error ??= $dnsError;
        $set['last_error'] = $error === null ? null : mb_substr($error, 0, 1000);
        return $this->db->transaction(function () use ($domain, $set, $expected, $seen, $now): Domain {
            if (!$this->domains->recordCheck($domain->id, $domain->version, $set)) {
                // Someone changed or deleted the domain while SES and DNS answered: their change wins.
                return $this->domains->byId($domain->id) ?? $domain;
            }
            $this->records->replaceExpected($domain->tenantId, $domain->id, $expected);
            foreach ($this->records->forDomain($domain->id) as $record) {
                $result = $seen[$record->purpose . ' ' . $record->name] ?? null;
                if ($result !== null && $result['value'] === $record->expectedValue) {
                    $this->records->updateSeen($record->id, $result['status'], $result['seen'], $now);
                }
            }
            return $this->settle($domain->id);
        });
    }

    /**
     * Create the identity when needed, read it, and put the MAIL FROM domain right.
     *
     * @return array{set: array<string, mixed>, tokens: list<string>, region: string}
     * @throws ProviderException
     */
    private function identityFacts(SesConnection $connection, Domain $domain, string $now): array
    {
        $set = [];
        if (!$domain->identityCreated()) {
            $this->ses->createIdentity($connection, $domain->domain);
            $set += ['identity_created_at' => $now, 'identity_region' => $connection->region];
        }
        $identity = $this->ses->describeIdentity($connection, $domain->domain);
        if ($identity === null) {
            // Deleted in the SES console since: create it again (new DKIM keys, so new records).
            $this->ses->createIdentity($connection, $domain->domain);
            $set += ['identity_created_at' => $now, 'identity_region' => $connection->region, 'verified_at' => null];
            $identity = $this->ses->describeIdentity($connection, $domain->domain)
                ?? throw new ProviderException('SES created the identity but cannot find it yet. Check again in a minute.', ErrorCategory::Transient);
        }
        $set += [
            'identity_status' => $identity['verification_status'],
            'dkim_status' => $identity['dkim_status'],
            'dkim_tokens' => $identity['dkim_tokens'] === [] ? null : Json::encode($identity['dkim_tokens']),
            'mail_from_status' => $identity['mail_from_domain'] === $domain->mailFromDomain ? $identity['mail_from_status'] : null,
            'identity_error' => null,
        ];
        if ($identity['mail_from_domain'] !== $domain->mailFromDomain) {
            $this->ses->setMailFrom($connection, $domain->domain, $domain->mailFromDomain);
            $set['mail_from_status'] = $domain->mailFromDomain === null ? null : 'pending';
        }
        $set['mail_from_synced'] = 1;
        return ['set' => $set, 'tokens' => $identity['dkim_tokens'], 'region' => $domain->identityRegion ?? $connection->region];
    }

    /** Store the state the domain's facts and records lead to, and return the domain. */
    private function settle(int $id): Domain
    {
        $domain = $this->domains->byId($id) ?? throw Failure::notFound('domain');
        if (!$domain->identityCreated()) {
            // Before SES minted the keys, the records that do not depend on them can be published already.
            $this->records->replaceExpected($domain->tenantId, $domain->id, $domain->expectedRecords());
        }
        $derived = $domain->derivedState($this->records->forDomain($id));
        $set = [];
        if ($derived['state'] !== $domain->state || $derived['reason'] !== $domain->stateReason) {
            $set += ['state' => $derived['state'], 'state_reason' => $derived['reason']];
        }
        if ($derived['state'] === DomainState::VERIFIED && $domain->verifiedAt === null) {
            $set['verified_at'] = $this->db->now();
        }
        if ($set !== []) {
            $this->domains->setDerived($id, $set);
            $domain = $this->domains->byId($id) ?? throw Failure::notFound('domain');
        }
        return $domain;
    }

    /** One of the tenant's connections by public id: 422 when it is not the tenant's, 409 when it is deleted. */
    private function liveConnection(Tenant $tenant, string $publicId): SesConnection
    {
        $connection = $this->connections->find($publicId, $tenant->id)
            ?? throw Failure::field('/ses_connection_id', 'not_found', 'This tenant has no SES connection with that id.');
        if ($connection->isDeleted()) {
            throw Failure::conflict('parent_deleted', "The SES connection \"{$connection->name}\" is deleted. Restore it or choose another connection.");
        }
        return $connection;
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
