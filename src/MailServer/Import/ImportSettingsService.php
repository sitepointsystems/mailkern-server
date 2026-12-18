<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Fields;
use Mailkern\MailServer\OutboundProbes;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * The import settings of a tenant (#1095): the Microsoft 365 app its imports sign in with, read and set by its owners
 * under the imports' own scopes. It is used for this tenant's imports only: a child tenant does not inherit it, and a
 * tenant without one uses the mail server's own app.
 *
 * An import copies the app when it starts (MailboxImportService::create), so a change here never touches one under way.
 * Each change is audited with the app before and after: the two IDs are not secret.
 */
final class ImportSettingsService
{
    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly Microsoft365AppTest $microsoft365Test,
        private readonly OutboundProbes $probes,
    ) {
    }

    public function get(Actor $actor, string $tenantPublicId): ImportSettings
    {
        return $this->forTenant($this->tenant($actor, $tenantPublicId, Scope::MAILBOX_IMPORTS_READ)->id);
    }

    /** The settings of a tenant by its id, for the import about to start. */
    public function forTenant(int $tenantId): ImportSettings
    {
        return ImportSettings::fromRow($this->db->row('SELECT * FROM tenant_import_settings WHERE tenant_id = ?', [$tenantId]));
    }

    /**
     * Sets the settings as a whole, from the version the caller saw (If-Match; 0 for a tenant that never set any).
     * microsoft_365 null takes the app away. The same app again changes nothing and keeps the version. Nothing is asked
     * of Microsoft: that is test().
     *
     * @param array<string, mixed> $input
     */
    public function update(Actor $actor, string $tenantPublicId, ?int $version, array $input): ImportSettings
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOX_IMPORTS_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag; "v0" when nothing was set yet) so a concurrent change is not overwritten.');
        }
        if (!array_key_exists('microsoft_365', $input)) {
            throw Failure::field('/microsoft_365', 'required', 'Give microsoft_365: the app\'s client_id and tenant, or null for none.');
        }
        $app = $input['microsoft_365'] === null ? null : self::app($input);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before changing its import settings.');
        }
        return $this->db->transaction(function () use ($actor, $tenant, $version, $app): ImportSettings {
            // The tenant's row, not the settings': there may be none yet, and two first saves must not both insert.
            $this->db->row('SELECT id FROM tenants WHERE id = ? FOR UPDATE', [$tenant->id]);
            $current = $this->forTenant($tenant->id);
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The import settings changed since version $version; they are at version {$current->version}. Load them again.");
            }
            if ($app === null ? $current->microsoft365 === null : $app->equals($current->microsoft365)) {
                return $current;
            }
            $set = ['m365_client_id' => $app?->clientId, 'm365_tenant' => $app?->tenant, 'version' => $version + 1,
                'updated_at' => $this->db->now(), 'updated_by_label' => $actor->labelIn($tenant->id)];
            if ($version === 0) {
                $this->db->insert('tenant_import_settings', ['tenant_id' => $tenant->id] + $set);
            } else {
                $this->db->update('tenant_import_settings', $set, ['tenant_id' => $tenant->id]);
            }
            $action = match (true) {
                $app === null => 'import_settings.microsoft_365_removed',
                $current->microsoft365 === null => 'import_settings.microsoft_365_set',
                default => 'import_settings.microsoft_365_changed',
            };
            $this->audit->record($actor, $tenant->id, $action, 'tenant', $tenant->publicId, [
                'before' => $current->microsoft365?->toArray(), 'after' => $app?->toArray(),
            ]);
            return $this->forTenant($tenant->id);
        });
    }

    /**
     * Asks Microsoft whether an app works, saved or not; nothing is kept. Counted with the tenant's other checks of
     * outside servers (OutboundProbes): the host is always Microsoft's, but Microsoft would hold a flood of tests
     * against this installation's address.
     *
     * @param array<string, mixed> $input microsoft_365, as update() takes it, but never null
     */
    public function test(Actor $actor, string $tenantPublicId, array $input): Microsoft365AppTestResult
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOX_IMPORTS_WRITE);
        $app = self::app($input);
        $this->probes->admit($tenant->id, [['protocol' => 'https', 'host' => MicrosoftDeviceCode::HOST, 'port' => 443]]);
        try {
            return $this->microsoft365Test->run($app);
        } catch (\RuntimeException) {
            throw Failure::unavailable('source_unreachable', 'Microsoft did not answer the test as it should. Try again in a minute.');
        }
    }

    /**
     * The app in a request's microsoft_365; a 422 naming every field that is wrong.
     *
     * @param array<string, mixed> $input
     */
    private static function app(array $input): Microsoft365App
    {
        $fields = (new Fields($input))->only(['microsoft_365']);
        $given = $input['microsoft_365'] ?? null;
        if (!is_array($given)) {
            $fields->error('microsoft_365', $given === null ? 'required' : 'type', 'microsoft_365 is an object with the app\'s client_id and tenant.');
        }
        $app = is_array($given) ? Microsoft365App::parse($given, $fields) : null;
        $fields->done();
        return $app ?? throw new \LogicException('An app that does not read has its errors.');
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
