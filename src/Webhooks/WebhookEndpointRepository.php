<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

use Mailkern\Db\ResourceRepository;

/** @extends ResourceRepository<WebhookEndpoint> */
final class WebhookEndpointRepository extends ResourceRepository
{
    public const string PREFIX = 'whk';

    protected function table(): string
    {
        return 'webhook_endpoints';
    }

    protected function prefix(): string
    {
        return self::PREFIX;
    }

    protected function tenantScoped(): bool
    {
        return true;
    }

    protected function searchColumns(): array
    {
        return ['url', 'description', 'public_id'];
    }

    /** The endpoint with the counts of its deliveries by state. */
    protected function source(): string
    {
        return '(SELECT e.*,'
            . " (SELECT COUNT(*) FROM webhook_deliveries d WHERE d.endpoint_id = e.id AND d.state = 'pending') AS deliveries_pending,"
            . " (SELECT COUNT(*) FROM webhook_deliveries d WHERE d.endpoint_id = e.id AND d.state = 'succeeded') AS deliveries_succeeded,"
            . " (SELECT COUNT(*) FROM webhook_deliveries d WHERE d.endpoint_id = e.id AND d.state = 'exhausted') AS deliveries_exhausted"
            . ' FROM webhook_endpoints e) AS webhook_endpoints';
    }

    protected function hydrate(array $row): object
    {
        return WebhookEndpoint::fromRow($row);
    }

    public function byId(int $id): ?WebhookEndpoint
    {
        $row = $this->db->row("SELECT * FROM {$this->source()} WHERE id = ?", [$id]);
        return $row === null ? null : WebhookEndpoint::fromRow($row);
    }

    /** Live endpoints of the tenant, for the limit. */
    public function countLive(int $tenantId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM webhook_endpoints WHERE tenant_id = ? AND deleted_at IS NULL', [$tenantId]);
    }

    /**
     * The tenant's endpoints that take new events now: active, not deleted, of a live tenant.
     *
     * @return list<WebhookEndpoint>
     */
    public function delivering(int $tenantId): array
    {
        $rows = $this->db->rows(
            "SELECT e.* FROM webhook_endpoints e JOIN tenants t ON t.id = e.tenant_id LEFT JOIN tenants tp ON tp.id = t.parent_tenant_id WHERE e.tenant_id = ? AND e.state = 'active' AND e.deleted_at IS NULL AND t.deleted_at IS NULL AND tp.deleted_at IS NULL ORDER BY e.id",
            [$tenantId],
        );
        return array_map(static fn (array $r): WebhookEndpoint => WebhookEndpoint::fromRow($r), $rows);
    }

    /**
     * Change delivery facts (state, streak, last success or failure) without moving the version a person edits
     * against: Mailkern records them, nobody typed them.
     *
     * @param array<string, mixed> $set
     */
    public function record(int $id, array $set): void
    {
        $this->db->update('webhook_endpoints', $set, ['id' => $id]);
    }
}
