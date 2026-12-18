<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Auth\InitialPassword;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\TenantService;

/**
 * The demo's mail setup (php bin/mailkern mail:demo-setup): a tenant, a mail domain and mailboxes in it, made through
 * the same services as the API, with the system as actor (so the audit log names it).
 *
 * The domain is a parameter; nothing here names a real one. Running it again changes nothing that exists: the live
 * top-level tenant of that name, the domain (when it is already that tenant's) and each mailbox are reused, and an
 * existing mailbox keeps its password. A new mailbox gets a generated password, returned to the caller once to show
 * to the person at the terminal; it is not stored anywhere but as its hash, and not written to any log.
 */
final class DemoSetup
{
    public const string DEFAULT_TENANT = 'MailKern';
    /** @var list<string> */
    public const array DEFAULT_MAILBOXES = ['demo1', 'demo2'];

    public function __construct(
        private readonly Connection $db,
        private readonly TenantService $tenants,
        private readonly MailDomainService $domains,
        private readonly MailboxService $mailboxes,
        private readonly MailboxRepository $mailboxRows,
        private readonly MailDomainRepository $domainRows,
    ) {
    }

    /**
     * @param list<string> $localParts
     * @return array{tenant: array{id: string, name: string, created: bool}, domain: array{id: string, domain: string, created: bool},
     *               mailboxes: list<array{id: string, address: string, password: ?string}>}
     */
    public function run(string $domain, string $tenantName = self::DEFAULT_TENANT, array $localParts = self::DEFAULT_MAILBOXES): array
    {
        $actor = Actor::system();
        $domain = strtolower(trim($domain));
        if (!MailDirectory::validDomain($domain)) {
            throw Failure::field('/domain', 'format', 'The domain must be a domain name of at least two labels, like example.com.');
        }
        if ($localParts === [] || count($localParts) > 10) {
            throw Failure::field('/mailboxes', 'count', 'Name 1 to 10 mailboxes.');
        }

        $tenantId = $this->db->value('SELECT public_id FROM tenants WHERE name = ? AND parent_tenant_id IS NULL AND deleted_at IS NULL ORDER BY id LIMIT 1', [$tenantName]);
        // Another tenant's domain: refused before anything is made.
        $owner = $this->db->value('SELECT t.public_id FROM mail_domains d JOIN tenants t ON t.id = d.tenant_id WHERE d.live_domain = ?', [$domain]);
        if ($owner !== null && $owner !== $tenantId) {
            throw Failure::conflict('domain_taken', "$domain already receives mail for another tenant.");
        }
        $tenantCreated = $tenantId === null;
        $tenant = $tenantCreated ? $this->tenants->create($actor, ['name' => $tenantName]) : $this->tenants->get($actor, (string) $tenantId);

        $existing = $this->domainRows->liveByName($tenant->id, $domain);
        $mailDomain = $existing ?? $this->domains->create($actor, $tenant->publicId, ['domain' => $domain]);
        if (!$mailDomain->inboundEnabled) {
            $mailDomain = $this->domains->update($actor, $tenant->publicId, $mailDomain->publicId, $mailDomain->version, ['inbound_enabled' => true]);
        }

        $made = [];
        foreach ($localParts as $local) {
            $address = strtolower(trim($local)) . '@' . $domain;
            $mailbox = $this->mailboxRows->liveByAddress($tenant->id, $address);
            $password = null;
            if ($mailbox === null) {
                $password = InitialPassword::generate();
                $mailbox = $this->mailboxes->create($actor, $tenant->publicId, ['address' => $address, 'password' => $password]);
            }
            $made[] = ['id' => $mailbox->publicId, 'address' => $mailbox->address, 'password' => $password];
        }
        return [
            'tenant' => ['id' => $tenant->publicId, 'name' => $tenant->name, 'created' => $tenantCreated],
            'domain' => ['id' => $mailDomain->publicId, 'domain' => $mailDomain->domain, 'created' => $existing === null],
            'mailboxes' => $made,
        ];
    }
}
