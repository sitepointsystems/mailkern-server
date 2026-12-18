<?php

declare(strict_types=1);

namespace Mailkern\Tenancy;

/**
 * Who is acting: a signed-in person (user), an API key, or the operator command line. Every operation
 * runs as an actor; the actor decides what it may reach.
 *
 * - An operator (a user with is_operator, or the command line) reaches every tenant and every scope.
 * - Any other user reaches the tenants they are a live member of, with the scopes of their role there,
 *   and their own profile and sessions.
 * - An API key reaches only its own tenant, and only within its scopes; the key of a parent tenant (slice 12)
 *   also reaches that tenant's live children, with the same scopes. A child's key reaches only the child.
 * - A member of a parent tenant reaches its live children with the role they hold in the parent.
 */
final readonly class Actor
{
    public const string USER = 'user';
    public const string API_KEY = 'api_key';
    public const string CLI = 'cli';
    public const string SYSTEM = 'system';
    /** A mailbox sending through the mail server (M2.3): its own tenant only, with smtp:send only. */
    public const string MAILBOX = 'mailbox';

    /**
     * @param list<string> $scopes an API key's scopes
     * @param array<int, array{membership_id: string, public_id: string, name: string, role: string}> $tenants a user's live memberships by tenant id
     */
    private function __construct(
        public string $type,
        public ?int $id,
        public string $publicId,
        public string $label,
        public bool $operator,
        public ?int $tenantId,
        public ?string $tenantPublicId,
        public array $scopes,
        public ?string $ip,
        public array $tenants = [],
        /** @var list<int> an API key's tenant's live children (slice 12): it reaches them with its own scopes */
        public array $childTenantIds = [],
        /**
         * A platform operator viewing as this user (work item #334): the session belongs to the user, the person
         * at the keyboard is the operator. Null for everyone else.
         *
         * @var array{id: string, operator_id: int, operator_public_id: string, operator_email: string, expires_at: string}|null
         */
        public ?array $viewAs = null,
        /** An API key's name alone, as its owner gave it; the label has the start of the key too. */
        public ?string $keyName = null,
    ) {
    }

    /**
     * @param array<int, array{membership_id: string, public_id: string, name: string, role: string}> $tenants
     * @param array{id: string, operator_id: int, operator_public_id: string, operator_email: string, expires_at: string}|null $viewAs
     */
    public static function user(int $id, string $publicId, string $email, bool $operator, ?string $ip = null, array $tenants = [], ?array $viewAs = null): self
    {
        // Viewing as: every record names the operator acting as the user, never the user alone.
        $label = $viewAs === null ? $email : $viewAs['operator_email'] . ' as ' . $email;
        return new self(self::USER, $id, $publicId, $label, $operator, null, null, [], $ip, $tenants, [], $viewAs);
    }

    /** Whether a platform operator is acting as this user (work item #334). */
    public function isViewAs(): bool
    {
        return $this->viewAs !== null;
    }

    /**
     * @param list<string> $scopes
     * @param list<int> $childTenantIds the live children of the key's tenant, when it is a parent
     */
    public static function apiKey(int $id, string $publicId, string $label, int $tenantId, string $tenantPublicId, array $scopes, ?string $ip = null, array $childTenantIds = [], ?string $keyName = null): self
    {
        return new self(self::API_KEY, $id, $publicId, $label, false, $tenantId, $tenantPublicId, array_values($scopes), $ip, [], array_values($childTenantIds), null, $keyName);
    }

    /**
     * A mailbox that logged in to the mail server's submission port and sends to other domains (M2.3, the internal
     * outbound call). It reaches its own tenant only and holds smtp:send only; records name it by its address.
     */
    public static function mailbox(int $id, string $publicId, string $address, int $tenantId, string $tenantPublicId): self
    {
        return new self(self::MAILBOX, $id, $publicId, $address, false, $tenantId, $tenantPublicId, [Scope::SMTP_SEND], null);
    }

    public function isMailbox(): bool
    {
        return $this->type === self::MAILBOX;
    }

    /** Whether the tenant is a child of this API key's own tenant (a parent's key reaches it). */
    public function reachesAsParent(int $tenantId): bool
    {
        return $this->type === self::API_KEY && in_array($tenantId, $this->childTenantIds, true);
    }

    /**
     * How this actor is named on a record of the tenant (audit trail, created_by, deleted_by, a message's
     * timeline). A parent tenant's key or person acting in a child (slice 12) is not named there, which would
     * show the child its parent; the parent's own audit trail names them.
     */
    public function labelIn(?int $tenantId): string
    {
        if ($tenantId === null || $this->operator || $this->type === self::SYSTEM) {
            return $this->label;
        }
        if ($this->type === self::API_KEY) {
            return $this->tenantId === $tenantId ? $this->label : 'API key of the managing tenant';
        }
        if ($this->type === self::USER && (!isset($this->tenants[$tenantId]) || isset($this->tenants[$tenantId]['via']))) {
            return 'Member of the managing tenant';
        }
        return $this->label;
    }

    /** The operator command line on the server (bin/mailkern, bin/mcp --as): trusted because it runs there. */
    public static function cli(int $userId, string $userPublicId, string $email): self
    {
        return new self(self::CLI, $userId, $userPublicId, $email . ' (command line)', true, null, null, [], null);
    }

    public static function system(): self
    {
        return new self(self::SYSTEM, null, 'system', 'system', true, null, null, [], null);
    }

    public function isUser(): bool
    {
        return $this->type === self::USER;
    }

    public function isApiKey(): bool
    {
        return $this->type === self::API_KEY;
    }

    /** A person who is not an operator but a member of at least one live tenant. */
    public function isMember(): bool
    {
        return $this->type === self::USER && !$this->operator && $this->tenants !== [];
    }

    /** The user row behind this actor, for the web UI and the command line. */
    public function userId(): ?int
    {
        return $this->type === self::USER || $this->type === self::CLI ? $this->id : null;
    }

    /** The member's role in a tenant, or null. */
    public function roleIn(int $tenantId): ?string
    {
        return $this->tenants[$tenantId]['role'] ?? null;
    }

    /**
     * Whether the actor holds a scope. An API key's scopes hold in its own tenant; a member's scopes
     * are those of their role in $tenantId, so for a member the tenant must be known.
     */
    public function hasScope(string $scope, ?int $tenantId = null): bool
    {
        if ($this->operator) {
            return true;
        }
        if ($this->type === self::API_KEY) {
            return ($tenantId === null || $tenantId === $this->tenantId || $this->reachesAsParent($tenantId)) && in_array($scope, $this->scopes, true);
        }
        if ($this->type === self::MAILBOX) {
            return ($tenantId === null || $tenantId === $this->tenantId) && in_array($scope, $this->scopes, true);
        }
        if ($this->type === self::USER && $tenantId !== null) {
            return in_array($scope, Role::scopes((string) $this->roleIn($tenantId)), true);
        }
        return false;
    }

    /** Whether the actor holds every scope of a role in a tenant: only then may it grant that role. */
    public function holdsRole(string $role, int $tenantId): bool
    {
        foreach (Role::scopes($role) as $scope) {
            if (!$this->hasScope($scope, $tenantId)) {
                return false;
            }
        }
        return true;
    }

    /** Whether this actor may act inside the tenant at all (scopes are checked separately). */
    public function reachesTenant(int $tenantId): bool
    {
        return $this->operator
            || ($this->type === self::API_KEY && ($this->tenantId === $tenantId || $this->reachesAsParent($tenantId)))
            || ($this->type === self::MAILBOX && $this->tenantId === $tenantId)
            || ($this->type === self::USER && isset($this->tenants[$tenantId]));
    }

    /** The type stored in created_by_type / deleted_by_type / actor_type. */
    public function recordType(): string
    {
        return $this->type === self::CLI ? self::USER : $this->type;
    }

    /** A stable key for binding a confirmation token to this actor. */
    public function bindingKey(): string
    {
        return $this->recordType() . ':' . ($this->id ?? 0);
    }
}
