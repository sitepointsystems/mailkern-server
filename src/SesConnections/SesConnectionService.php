<?php

declare(strict_types=1);

namespace Mailkern\SesConnections;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Deletion\DeletionPlan;
use Mailkern\Deletion\NotDeleted;
use Mailkern\Delivery\Providers\ErrorCategory;
use Mailkern\Delivery\Providers\ProviderException;
use Mailkern\Delivery\Providers\Ses\SesClientFactory;
use Mailkern\Delivery\Providers\Ses\SesProvider;
use Mailkern\Domains\DomainRepository;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * SES connections of a tenant: create, read, list, update, soft delete, restore and hard delete (docs/PLAN.md
 * section 4), plus "check now". Adapted from HeySender's ConnectionService (SES only, no identities, no
 * sending yet).
 *
 * A check asks AWS, with the tenant's own key: whose key it is (STS), the SES account's quota, rate and
 * sandbox state, and, the first time the key works, creates the feedback plumbing in the tenant's account
 * (a configuration set and an SNS topic with an event destination). What it finds becomes the state
 * (ConnectionState). A refused key gives credentials_invalid; AWS being unreachable keeps the previous
 * state and records the error. A check never runs inside a database transaction, and its results are
 * dropped when a person changed the connection while it ran.
 *
 * The secret access key is encrypted under a key derived from APP_KEY, with the connection's public id
 * as context, and leaves this class only to sign a call to AWS: never in a response, log line or audit
 * event.
 *
 * Delete rules (section 5): soft delete stops the connection from being used and keeps everything, so
 * restore brings it back as it was; hard delete erases the row, its stored key and its quota samples. What
 * Mailkern created in the tenant's AWS account (configuration set, SNS topic) stays there: it belongs to
 * the tenant. A hard delete is blocked while any sending domain uses the connection, soft-deleted ones
 * included: erase those first, or move them to another connection. A new key or region resets the SES
 * identities of the connection's domains, which are created again at their next check.
 */
final class SesConnectionService
{
    public function __construct(
        private readonly Connection $db,
        private readonly SesConnectionRepository $connections,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly ConfirmTokens $tokens,
        private readonly SesClientFactory $clients,
        private readonly SesProvider $ses,
        private readonly DomainRepository $domains,
        private readonly ?string $feedbackBaseUrl = null,
    ) {
    }

    /** @param array<string, mixed> $input */
    public function create(Actor $actor, string $tenantPublicId, array $input): SesConnection
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SES_CONNECTIONS_WRITE);
        $clean = SesConnectionRules::forCreate($input);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before adding SES connections.');
        }
        $connection = $this->db->transaction(function () use ($actor, $tenant, $clean): SesConnection {
            if ($this->connections->liveNameTaken($tenant->id, $clean['name'])) {
                throw Failure::field('/name', 'taken', 'This tenant already has an SES connection with that name.');
            }
            $created = $this->connections->create([
                'name' => $clean['name'],
                'region' => $clean['region'],
                'state' => ConnectionState::PENDING_CREDENTIALS,
                'state_reason' => '',
                'configuration_set' => '',
                'feedback_token' => bin2hex(random_bytes(20)),
            ], $actor, $tenant->id);
            $set = ['configuration_set' => SesProvider::configurationSetName($created->publicId)];
            if (isset($clean['access_key_id'], $clean['secret_access_key'])) {
                $set['access_key_id'] = $clean['access_key_id'];
                $set['secret_access_key_encrypted'] = $this->clients->encryptSecret($created->publicId, $clean['secret_access_key']);
            }
            $this->db->update('ses_connections', $set, ['id' => $created->id]);
            $connection = $this->settleState($created->id);
            $this->audit->record($actor, $tenant->id, 'ses_connection.created', 'ses_connection', $connection->publicId, [
                'name' => $connection->name,
                'region' => $connection->region,
                'access_key_id' => $connection->accessKeyId,
            ]);
            return $connection;
        });
        return $connection->hasKey() ? $this->checkAs($actor, $connection) : $connection;
    }

    public function get(Actor $actor, string $tenantPublicId, string $publicId): SesConnection
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SES_CONNECTIONS_READ);
        return $this->connections->find($publicId, $tenant->id) ?? throw Failure::notFound('SES connection');
    }

    /** @return Page<SesConnection> */
    public function list(Actor $actor, string $tenantPublicId, ListQuery $query): Page
    {
        return $this->connections->list($query, $this->tenant($actor, $tenantPublicId, Scope::SES_CONNECTIONS_READ)->id);
    }

    /** @param array<string, mixed> $input */
    public function update(Actor $actor, string $tenantPublicId, string $publicId, ?int $version, array $input): SesConnection
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SES_CONNECTIONS_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        $clean = SesConnectionRules::forUpdate($input);
        $result = $this->db->transaction(function () use ($actor, $tenant, $publicId, $version, $clean): array {
            $found = $this->connections->find($publicId, $tenant->id) ?? throw Failure::notFound('SES connection');
            $current = $this->connections->lock($found->id) ?? throw Failure::notFound('SES connection');
            if ($current->isDeleted()) {
                throw Failure::conflict('deleted', 'This SES connection is deleted. Restore it before editing it.');
            }
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The SES connection changed since version $version; it is at version {$current->version}. Load it again.");
            }
            $set = [];
            if (isset($clean['name']) && $clean['name'] !== $current->name) {
                if ($this->connections->liveNameTaken($tenant->id, $clean['name'], $current->id)) {
                    throw Failure::field('/name', 'taken', 'This tenant already has an SES connection with that name.');
                }
                $set['name'] = $clean['name'];
            }
            if (isset($clean['paused'])) {
                $set['paused'] = $clean['paused'] ? 1 : 0;
                // Resuming clears the AnomalyGuard's reason; a person pausing gives none.
                if ($clean['paused'] !== $current->paused) {
                    $set['paused_reason'] = null;
                }
            }
            $newKey = isset($clean['access_key_id'], $clean['secret_access_key']);
            if ($newKey) {
                // A new key is a new identity in AWS: what the old one proved no longer counts.
                $set += [
                    'access_key_id' => $clean['access_key_id'],
                    'secret_access_key_encrypted' => $this->clients->encryptSecret($current->publicId, $clean['secret_access_key']),
                    'aws_account_id' => null, 'key_verified_at' => null, 'key_error' => null, 'last_error' => null,
                    'feedback_configured_at' => null, 'feedback_error' => null, 'sns_topic_arn' => null,
                    'feedback_subscription_arn' => null, 'feedback_subscribed_at' => null, 'feedback_confirmed_at' => null, 'feedback_endpoint' => null,
                ];
            }
            $newRegion = isset($clean['region']) && $clean['region'] !== $current->region;
            if ($newRegion) {
                // SES accounts, quotas, configuration sets and topics are per region.
                $set += [
                    'region' => $clean['region'],
                    'key_verified_at' => null, 'key_error' => null, 'last_error' => null,
                    'feedback_configured_at' => null, 'feedback_error' => null, 'sns_topic_arn' => null,
                    'feedback_subscription_arn' => null, 'feedback_subscribed_at' => null, 'feedback_confirmed_at' => null, 'feedback_endpoint' => null,
                    'sandbox' => null, 'sending_enabled' => null, 'max_24h_send' => null, 'max_send_rate' => null, 'sent_last_24h' => null,
                ];
            }
            if ($set !== []) {
                $this->connections->update($current->id, $version, $set) || throw Failure::preconditionFailed('The SES connection changed while you saved. Load it again.');
            }
            $resetDomains = $newKey || $newRegion ? $this->domains->resetIdentitiesOfConnection($current->id) : 0;
            $connection = $this->settleState($current->id);
            $detail = ['fields' => array_values(array_diff(array_keys($clean), ['secret_access_key']))];
            if ($newKey) {
                $detail['access_key_id'] = $clean['access_key_id'];
                $detail['new_key'] = true;
            }
            if (isset($clean['paused'])) {
                $detail['paused'] = $clean['paused'];
            }
            if ($resetDomains > 0) {
                $detail['domains_reset'] = $resetDomains;
            }
            $this->audit->record($actor, $tenant->id, 'ses_connection.updated', 'ses_connection', $connection->publicId, $detail);
            return ['connection' => $connection, 'check' => ($newKey || $newRegion) && $connection->hasKey()];
        });
        return $result['check'] ? $this->checkAs($actor, $result['connection']) : $result['connection'];
    }

    public function delete(Actor $actor, string $tenantPublicId, string $publicId): SesConnection
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SES_CONNECTIONS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): SesConnection {
            $connection = $this->connections->find($publicId, $tenant->id) ?? throw Failure::notFound('SES connection');
            if ($connection->isDeleted()) {
                return $connection;
            }
            $this->connections->softDelete($connection->id, $actor);
            $this->audit->record($actor, $tenant->id, 'ses_connection.deleted', 'ses_connection', $connection->publicId, ['name' => $connection->name]);
            return $this->connections->find($publicId, $tenant->id) ?? throw Failure::notFound('SES connection');
        });
    }

    public function restore(Actor $actor, string $tenantPublicId, string $publicId): SesConnection
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SES_CONNECTIONS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): SesConnection {
            $found = $this->connections->find($publicId, $tenant->id) ?? throw Failure::notFound('SES connection');
            $connection = $this->connections->lock($found->id) ?? throw Failure::notFound('SES connection');
            if (!$connection->isDeleted()) {
                throw Failure::conflict('not_deleted', 'This SES connection is not deleted.');
            }
            if ($tenant->isInactive()) {
                throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
            }
            if ($this->connections->liveNameTaken($tenant->id, $connection->name, $connection->id)) {
                throw Failure::conflict('restore_conflict', "Another SES connection of this tenant is called \"{$connection->name}\". Rename that one first.");
            }
            $this->connections->restore($connection->id);
            $this->audit->record($actor, $tenant->id, 'ses_connection.restored', 'ses_connection', $connection->publicId, ['name' => $connection->name]);
            return $this->connections->find($publicId, $tenant->id) ?? throw Failure::notFound('SES connection');
        });
    }

    /** @return array<string, mixed> */
    public function previewHardDelete(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SES_CONNECTIONS_DELETE);
        $connection = $this->connections->find($publicId, $tenant->id) ?? throw Failure::notFound('SES connection');
        NotDeleted::refuse($connection->isDeleted(), 'SES connection');
        $plan = $this->plan($connection);
        return $plan->toApi() + ($plan->isBlocked() ? ['confirm_token' => null, 'expires_at' => null] : $this->tokens->issue($actor, $plan));
    }

    public function hardDelete(Actor $actor, string $tenantPublicId, string $publicId, ?string $token): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SES_CONNECTIONS_DELETE);
        $this->db->transaction(function () use ($actor, $tenant, $publicId, $token): void {
            $found = $this->connections->find($publicId, $tenant->id) ?? throw Failure::notFound('SES connection');
            $connection = $this->connections->lock($found->id) ?? throw Failure::notFound('SES connection');
            NotDeleted::refuse($connection->isDeleted(), 'SES connection');
            $plan = $this->plan($connection);
            if ($plan->isBlocked()) {
                throw Failure::conflict('blocked', 'Something still depends on this SES connection.', ['blocked_by' => $plan->blockers()]);
            }
            $this->tokens->consume($token, $actor, $plan);
            $this->connections->hardDelete($connection->id);
            $this->audit->record($actor, $tenant->id, 'ses_connection.erased', 'ses_connection', $connection->publicId, ['name' => $connection->name] + $plan->toApi());
        });
    }

    /**
     * What erasing the connection does: its quota samples go with it, and its stored key with the row. It
     * is blocked while a sending domain uses the connection, soft-deleted ones included (they are named).
     * Slices 7 and 8 add the detach of messages and raw provider events.
     */
    public function plan(SesConnection $connection): DeletionPlan
    {
        $domains = $this->domains->ofConnection($connection->id);
        $names = implode(', ', array_map(static fn (array $d): string => $d['domain'] . ($d['deleted'] ? ' (deleted)' : ''), $domains));
        return (new DeletionPlan('ses_connection', $connection->publicId, $connection->name))
            ->cascade('ses_quota_sample', $this->connections->countQuotaSamples($connection->id), 'Quota readings of this connection')
            ->cascade('aws_access_key', $connection->hasKey() ? 1 : 0, "The stored AWS access key (the key itself stays valid in the tenant's AWS account until they delete it there)")
            ->detach('message', $this->connections->countMessages($connection->id), 'Messages sent through this connection stay; they no longer name it')
            ->detach('raw_event', $this->connections->countRawEvents($connection->id), 'Feedback SES sent through this connection stays on record for operators; it no longer names the connection')
            ->blockIf($domains !== [], 'domain', count($domains), mb_substr("Sending domains on this connection, deleted ones included; erase them or move them to another connection first: $names", 0, 1000));
    }

    /** "Check now": the same check the scheduler runs, at once, for a person or a key with the write scope. */
    public function check(Actor $actor, string $tenantPublicId, string $publicId): SesConnection
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SES_CONNECTIONS_WRITE);
        $connection = $this->connections->find($publicId, $tenant->id) ?? throw Failure::notFound('SES connection');
        if ($connection->isDeleted()) {
            throw Failure::conflict('deleted', 'This SES connection is deleted. Restore it before checking it.');
        }
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
        }
        return $this->checkAs($actor, $connection);
    }

    /**
     * Subscribe this installation to the connection's feedback too (#785), for a connection whose feedback goes
     * elsewhere: a copied database inherits the other installation's confirmed subscription and so never subscribes
     * itself. SNS Subscribe adds a subscription and never removes another, so the other installation keeps getting
     * its feedback as well. Needs ses_connections:write, since it changes the tenant's AWS account, like Check now.
     * The confirmation then arrives here; a check asks again if it has not after ten minutes.
     */
    public function subscribeFeedback(Actor $actor, string $tenantPublicId, string $publicId): SesConnection
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SES_CONNECTIONS_WRITE);
        $connection = $this->connections->find($publicId, $tenant->id) ?? throw Failure::notFound('SES connection');
        if ($connection->isDeleted()) {
            throw Failure::conflict('deleted', 'This SES connection is deleted. Restore it first.');
        }
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
        }
        $endpoint = $this->feedbackEndpoint($connection);
        if ($endpoint === null || $this->feedbackBaseUrl === null) {
            throw Failure::conflict('no_public_url', 'This installation does not know the address it is reached at (PUBLIC_URL), so SNS cannot be given one.');
        }
        if (!$connection->hasKey() || $connection->snsTopicArn === null) {
            throw Failure::conflict('feedback_not_configured', 'The feedback set-up is not done yet. Check the connection first.');
        }
        $before = $connection->feedbackEndpoint;
        $now = $this->db->now();
        try {
            $arn = $this->ses->subscribeFeedback($connection, $connection->snsTopicArn, $endpoint);
        } catch (ProviderException $e) {
            throw Failure::unavailable('aws_unavailable', 'AWS did not take the subscription: ' . mb_substr($e->getMessage(), 0, 300));
        }
        $origin = SesConnection::origin($this->feedbackBaseUrl);
        $updated = $this->db->transaction(function () use ($connection, $arn, $now, $origin, $actor, $before): SesConnection {
            $this->connections->recordCheck($connection->id, $connection->version, [
                'feedback_subscription_arn' => $arn, 'feedback_subscribed_at' => $now, 'feedback_confirmed_at' => null, 'feedback_endpoint' => $origin,
            ]) || throw Failure::preconditionFailed('The SES connection changed meanwhile. Load it again.');
            $this->audit->record($actor, $connection->tenantId, 'ses_connection.feedback_subscribed', 'ses_connection', $connection->publicId, ['endpoint' => $origin, 'before' => $before]);
            return $this->connections->byId($connection->id) ?? throw Failure::notFound('SES connection');
        });
        return $updated;
    }

    /** This installation's origin (PUBLIC_URL), for feedback_endpoint_here; null when it is not known. */
    public function here(): ?string
    {
        return $this->feedbackBaseUrl === null ? null : SesConnection::origin($this->feedbackBaseUrl);
    }

    /**
     * The scheduled check of one connection (ConnectionRefreshTask). A change of state is audited with
     * the system as actor. Returns null when the connection is gone or deleted.
     */
    public function refresh(int $connectionId): ?SesConnection
    {
        $connection = $this->connections->byId($connectionId);
        if ($connection === null || $connection->isDeleted()) {
            return null;
        }
        $checked = $this->runCheck($connection);
        if ($checked->state !== $connection->state) {
            $this->audit->record(Actor::system(), $checked->tenantId, 'ses_connection.state_changed', 'ses_connection', $checked->publicId, ['from' => $connection->state, 'to' => $checked->state, 'reason' => $checked->stateReason]);
        }
        return $checked;
    }

    private function checkAs(Actor $actor, SesConnection $connection): SesConnection
    {
        $checked = $this->runCheck($connection);
        $this->audit->record($actor, $checked->tenantId, 'ses_connection.checked', 'ses_connection', $checked->publicId, [
            'from' => $connection->state,
            'to' => $checked->state,
            'aws_account_id' => $checked->awsAccountId,
            'error' => $checked->lastError,
        ]);
        return $checked;
    }

    /** Ask AWS, outside any transaction, then store what it said if nobody changed the connection meanwhile. */
    private function runCheck(SesConnection $connection): SesConnection
    {
        $now = $this->db->now();
        $set = ['last_checked_at' => $now];
        $account = null;
        $error = null;
        if ($connection->hasKey()) {
            try {
                $set['aws_account_id'] = $this->ses->verify($connection);
                $set['key_verified_at'] = $now;
                $set['key_error'] = null;
            } catch (ProviderException $e) {
                $error = $e->getMessage();
                if ($e->category !== ErrorCategory::Transient) {
                    $set += ['key_verified_at' => null, 'key_error' => mb_substr($error, 0, 500)];
                }
            }
            if ($error === null) {
                try {
                    $account = $this->ses->readAccount($connection);
                    $set += [
                        'sandbox' => $account['sandbox'] ? 1 : 0,
                        'sending_enabled' => $account['sending_enabled'] ? 1 : 0,
                        'max_24h_send' => $account['max_24h_send'],
                        'max_send_rate' => $account['max_send_rate'],
                        'sent_last_24h' => $account['sent_last_24h'],
                    ];
                } catch (ProviderException $e) {
                    $error = $e->getMessage();
                    if ($e->category !== ErrorCategory::Transient) {
                        $set['key_error'] = mb_substr($error, 0, 500);
                    }
                }
            }
            if ($error === null && $connection->feedbackConfiguredAt === null) {
                try {
                    $set['sns_topic_arn'] = $this->ses->configureFeedback($connection);
                    $set['feedback_configured_at'] = $now;
                    $set['feedback_error'] = null;
                } catch (ProviderException $e) {
                    $error = $e->getMessage();
                    if ($e->category !== ErrorCategory::Transient) {
                        $set['feedback_error'] = mb_substr($error, 0, 500);
                    }
                }
            }
            $topic = $set['sns_topic_arn'] ?? $connection->snsTopicArn;
            if ($error === null && $topic !== null && $this->subscriptionDue($connection)) {
                // The topic is stored first: SNS sends its confirmation at once, and the feedback endpoint
                // accepts nothing but the connection's own topic.
                $this->db->execute('UPDATE ses_connections SET sns_topic_arn = ? WHERE id = ?', [$topic, $connection->id]);
                try {
                    $set['feedback_subscription_arn'] = $this->ses->subscribeFeedback($connection, $topic, $this->feedbackEndpoint($connection));
                    $set['feedback_subscribed_at'] = $now;
                    $set['feedback_endpoint'] = SesConnection::origin((string) $this->feedbackBaseUrl);
                } catch (ProviderException $e) {
                    $error = $e->getMessage();
                }
            }
        }
        $set['last_error'] = $error === null ? null : mb_substr($error, 0, 1000);
        return $this->db->transaction(function () use ($connection, $set, $account): SesConnection {
            if (!$this->connections->recordCheck($connection->id, $connection->version, $set)) {
                // Someone changed or deleted the connection while AWS answered: their change wins.
                return $this->connections->byId($connection->id) ?? $connection;
            }
            if ($account !== null) {
                $this->connections->addQuotaSample($connection, $account);
            }
            return $this->settleState($connection->id);
        });
    }

    /**
     * Whether a check should (again) subscribe the connection's topic to Mailkern's feedback endpoint: never
     * when the address Mailkern is reached at is unknown (docs/PLAN.md slice 8, "Where SNS posts"), not once
     * confirmed, and again when SNS's confirmation has not arrived ten minutes after asking (asking again
     * makes SNS send it again).
     */
    private function subscriptionDue(SesConnection $connection): bool
    {
        if ($this->feedbackBaseUrl === null || $connection->feedbackConfirmedAt !== null) {
            return false;
        }
        return $connection->feedbackSubscribedAt === null
            || $connection->feedbackSubscribedAt < $this->db->format(new \DateTimeImmutable($this->db->now() . ' UTC')->modify('-10 minutes'));
    }

    /** The HTTPS address SNS posts this connection's feedback to. */
    public function feedbackEndpoint(SesConnection $connection): ?string
    {
        return $this->feedbackBaseUrl === null ? null : rtrim($this->feedbackBaseUrl, '/') . '/v1/feedback/ses/' . $connection->feedbackToken;
    }

    /** Store the state the connection's facts lead to, and return the connection. */
    private function settleState(int $id): SesConnection
    {
        $connection = $this->connections->byId($id) ?? throw Failure::notFound('SES connection');
        $derived = $connection->derivedState();
        if ($derived['state'] !== $connection->state || $derived['reason'] !== $connection->stateReason) {
            $this->db->update('ses_connections', ['state' => $derived['state'], 'state_reason' => $derived['reason']], ['id' => $id]);
            $connection = $this->connections->byId($id) ?? throw Failure::notFound('SES connection');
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
