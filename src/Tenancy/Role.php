<?php

declare(strict_types=1);

namespace Mailkern\Tenancy;

/**
 * A member's role in a tenant, and the scopes it carries. A person reaches a tenant only through a
 * live membership; what they may do there is the scopes of their role, checked exactly like an API
 * key's scopes.
 *
 * - owner: everything in the tenant, including members, SES connections, sending domains and deletes.
 * - member: API keys (create and edit, not delete), the audit log, the member list, reading the SES
 *   connections (never their secret, which nobody can read) and the sending domains, and suppressing
 *   addresses (add, edit, import, not release: releasing lets mail reach an address again), and sending
 *   messages (send, also by SMTP, change and cancel queued ones; not delete or erase), and reading the webhook endpoints
 *   and their deliveries (tenant admins, the owners, manage them: R8), usage, the child tenants, and the mail
 *   domains and mailboxes (reading only: their passwords and quotas are the owners' to set).
 * - viewer: read only.
 *
 * The mail trace (mail_traces:read, #415) and the quarantine's list and detail (quarantine:read) are read by
 * owners, members and viewers alike (the owner's yes of 2026-12-17 for viewers, and to question 2034 for members;
 * #873): they show what the tenant's own lists show. Releasing and deleting a held message (quarantine:write and
 * :delete) stay the owners'. A new API key gets mail_traces:read only when it is named.
 * The mailboxes' calendars and contacts (calendars:read, calendars:write to answer invitations, contacts:read;
 * M7.7, #462), their notes (notes:read, #741) and their todos (todos:read, todos:write; #1081) are personal content
 * in the same way and follow the same rule: owners only, keys only by name. Imports of mail into the mailboxes (mailbox_imports:read, :write; M8.5, #470) bring
 * a whole mailbox's mail in from another provider with a sign-in there, so they follow the same rule, and so do the
 * mailboxes' linked accounts at other providers (linked_accounts:read, :write; #1031), which hold their passwords.
 * eDiscovery (discovery:read; M8.4, #469) searches and exports the mail of every mailbox of the tenant at once, what
 * litigation holds kept included, so it is the owners' too (the owner's yes of 2026-12-15) and a key's only by name.
 * The domain icons from logo.dev (domain_icons:read, :write; #1425) hold the tenant's logo.dev secret key and decide
 * whether its correspondents' domains are sent to logo.dev: the owners' (decision 7 of the plan), a key's only by name.
 * AI assist (tenant_ai:read, :write; #1465) holds the tenant's OpenRouter key, which turns AI on for every mailbox and is
 * paid by the tenant, so it is the owners' too (choice 1 of plan #1433's S1 addendum), a key's only by name.
 * Using AI assist (ai:use; #1466) sends the text given to OpenRouter and spends from the tenant's cap: owners and
 * members hold it, viewers do not, and a key gets it only by name.
 *
 * A role held in a parent tenant (slice 12) is held in each of its live child tenants as well, unless the
 * person is a member of the child itself; creating, editing and deleting child tenants is for owners.
 */
final class Role
{
    public const string OWNER = 'owner';
    public const string MEMBER = 'member';
    public const string VIEWER = 'viewer';

    public const array ALL = [self::OWNER, self::MEMBER, self::VIEWER];

    public const array LABELS = [self::OWNER => 'Owner', self::MEMBER => 'Member', self::VIEWER => 'Viewer'];

    /** @return list<string> */
    public static function scopes(string $role): array
    {
        return match ($role) {
            self::OWNER => Scope::ALL,
            self::MEMBER => [Scope::API_KEYS_READ, Scope::API_KEYS_WRITE, Scope::AUDIT_READ, Scope::MEMBERS_READ, Scope::SES_CONNECTIONS_READ, Scope::DOMAINS_READ, Scope::SUPPRESSIONS_READ, Scope::SUPPRESSIONS_WRITE, Scope::MESSAGES_READ, Scope::MESSAGES_WRITE, Scope::SMTP_SEND, Scope::WEBHOOKS_READ, Scope::USAGE_READ, Scope::TENANTS_READ, Scope::MAIL_DOMAINS_READ, Scope::MAILBOXES_READ, Scope::SPAM_READ, Scope::AI_USE, Scope::MAIL_TRACES_READ, Scope::QUARANTINE_READ],
            self::VIEWER => [Scope::API_KEYS_READ, Scope::AUDIT_READ, Scope::MEMBERS_READ, Scope::SES_CONNECTIONS_READ, Scope::DOMAINS_READ, Scope::SUPPRESSIONS_READ, Scope::MESSAGES_READ, Scope::WEBHOOKS_READ, Scope::USAGE_READ, Scope::TENANTS_READ, Scope::MAIL_DOMAINS_READ, Scope::MAILBOXES_READ, Scope::SPAM_READ, Scope::MAIL_TRACES_READ, Scope::QUARANTINE_READ],
            default => [],
        };
    }
}
