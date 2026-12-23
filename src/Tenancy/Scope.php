<?php

declare(strict_types=1);

namespace Mailkern\Tenancy;

/**
 * The scopes of a tenant. An API key holds a list of them; a member holds the scopes of their role in
 * the tenant (Role::scopes). Each API operation names the scope it needs (x-mailkern-scope in
 * openapi/mailkern.yaml). Delete scopes are never granted by default: a key gets them only when they
 * are asked for by name.
 */
final class Scope
{
    public const string API_KEYS_READ = 'api_keys:read';
    public const string API_KEYS_WRITE = 'api_keys:write';
    public const string API_KEYS_DELETE = 'api_keys:delete';
    public const string AUDIT_READ = 'audit:read';
    public const string MEMBERS_READ = 'members:read';
    public const string MEMBERS_WRITE = 'members:write';
    public const string MEMBERS_DELETE = 'members:delete';
    public const string SES_CONNECTIONS_READ = 'ses_connections:read';
    public const string SES_CONNECTIONS_WRITE = 'ses_connections:write';
    public const string SES_CONNECTIONS_DELETE = 'ses_connections:delete';
    public const string DOMAINS_READ = 'domains:read';
    public const string DOMAINS_WRITE = 'domains:write';
    public const string DOMAINS_DELETE = 'domains:delete';
    public const string SUPPRESSIONS_READ = 'suppressions:read';
    public const string SUPPRESSIONS_WRITE = 'suppressions:write';
    public const string SUPPRESSIONS_DELETE = 'suppressions:delete';
    public const string MESSAGES_READ = 'messages:read';
    public const string MESSAGES_WRITE = 'messages:write';
    public const string MESSAGES_DELETE = 'messages:delete';
    public const string SMTP_SEND = 'smtp:send';
    public const string WEBHOOKS_READ = 'webhooks:read';
    public const string WEBHOOKS_WRITE = 'webhooks:write';
    public const string WEBHOOKS_DELETE = 'webhooks:delete';
    public const string USAGE_READ = 'usage:read';
    public const string NOTICES_READ = 'notices:read';
    public const string NOTICES_WRITE = 'notices:write';
    public const string TENANTS_READ = 'tenants:read';
    public const string TENANTS_WRITE = 'tenants:write';
    public const string TENANTS_DELETE = 'tenants:delete';
    public const string MAIL_DOMAINS_READ = 'mail_domains:read';
    public const string MAIL_DOMAINS_WRITE = 'mail_domains:write';
    public const string MAIL_DOMAINS_DELETE = 'mail_domains:delete';
    public const string MAILBOXES_READ = 'mailboxes:read';
    public const string MAILBOXES_WRITE = 'mailboxes:write';
    public const string MAILBOXES_DELETE = 'mailboxes:delete';
    public const string MAIL_TRACES_READ = 'mail_traces:read';
    public const string SPAM_READ = 'spam:read';
    public const string SPAM_WRITE = 'spam:write';
    public const string QUARANTINE_READ = 'quarantine:read';
    public const string QUARANTINE_WRITE = 'quarantine:write';
    public const string QUARANTINE_DELETE = 'quarantine:delete';
    public const string CALENDARS_READ = 'calendars:read';
    public const string CALENDARS_WRITE = 'calendars:write';
    public const string CONTACTS_READ = 'contacts:read';
    public const string NOTES_READ = 'notes:read';
    public const string TODOS_READ = 'todos:read';
    public const string TODOS_WRITE = 'todos:write';
    public const string MAILBOX_IMPORTS_READ = 'mailbox_imports:read';
    public const string MAILBOX_IMPORTS_WRITE = 'mailbox_imports:write';
    public const string LINKED_ACCOUNTS_READ = 'linked_accounts:read';
    public const string LINKED_ACCOUNTS_WRITE = 'linked_accounts:write';
    public const string DISCOVERY_READ = 'discovery:read';
    public const string DOMAIN_ICONS_READ = 'domain_icons:read';
    public const string DOMAIN_ICONS_WRITE = 'domain_icons:write';
    public const string TENANT_AI_READ = 'tenant_ai:read';
    public const string TENANT_AI_WRITE = 'tenant_ai:write';
    public const string AI_USE = 'ai:use';

    public const array ALL = [
        self::API_KEYS_READ, self::API_KEYS_WRITE, self::API_KEYS_DELETE,
        self::AUDIT_READ,
        self::MEMBERS_READ, self::MEMBERS_WRITE, self::MEMBERS_DELETE,
        self::SES_CONNECTIONS_READ, self::SES_CONNECTIONS_WRITE, self::SES_CONNECTIONS_DELETE,
        self::DOMAINS_READ, self::DOMAINS_WRITE, self::DOMAINS_DELETE,
        self::SUPPRESSIONS_READ, self::SUPPRESSIONS_WRITE, self::SUPPRESSIONS_DELETE,
        self::MESSAGES_READ, self::MESSAGES_WRITE, self::MESSAGES_DELETE,
        self::SMTP_SEND,
        self::WEBHOOKS_READ, self::WEBHOOKS_WRITE, self::WEBHOOKS_DELETE,
        self::USAGE_READ,
        self::NOTICES_READ, self::NOTICES_WRITE,
        self::TENANTS_READ, self::TENANTS_WRITE, self::TENANTS_DELETE,
        self::MAIL_DOMAINS_READ, self::MAIL_DOMAINS_WRITE, self::MAIL_DOMAINS_DELETE,
        self::MAILBOXES_READ, self::MAILBOXES_WRITE, self::MAILBOXES_DELETE,
        self::MAIL_TRACES_READ,
        self::SPAM_READ, self::SPAM_WRITE,
        self::QUARANTINE_READ, self::QUARANTINE_WRITE, self::QUARANTINE_DELETE,
        self::CALENDARS_READ, self::CALENDARS_WRITE,
        self::CONTACTS_READ,
        self::NOTES_READ,
        self::TODOS_READ, self::TODOS_WRITE,
        self::MAILBOX_IMPORTS_READ, self::MAILBOX_IMPORTS_WRITE,
        self::LINKED_ACCOUNTS_READ, self::LINKED_ACCOUNTS_WRITE,
        self::DISCOVERY_READ,
        self::DOMAIN_ICONS_READ, self::DOMAIN_ICONS_WRITE,
        self::TENANT_AI_READ, self::TENANT_AI_WRITE,
        self::AI_USE,
    ];

    /** What a key gets when its creator names no scopes. */
    public const array DEFAULT = [self::API_KEYS_READ, self::AUDIT_READ];

    /** Human labels for the UI, sentence case. */
    public const array LABELS = [
        self::API_KEYS_READ => 'Read API keys',
        self::API_KEYS_WRITE => 'Create and edit API keys',
        self::API_KEYS_DELETE => 'Delete API keys',
        self::AUDIT_READ => 'Read the audit log',
        self::MEMBERS_READ => 'Read members',
        self::MEMBERS_WRITE => 'Add members and change roles',
        self::MEMBERS_DELETE => 'Remove members',
        self::SES_CONNECTIONS_READ => 'Read SES connections',
        self::SES_CONNECTIONS_WRITE => 'Add, edit and check SES connections',
        self::SES_CONNECTIONS_DELETE => 'Delete SES connections',
        self::DOMAINS_READ => 'Read sending domains',
        self::DOMAINS_WRITE => 'Add, edit and check sending domains',
        self::DOMAINS_DELETE => 'Delete sending domains',
        self::SUPPRESSIONS_READ => 'Read and export suppressions',
        self::SUPPRESSIONS_WRITE => 'Suppress addresses, edit and import suppressions',
        self::SUPPRESSIONS_DELETE => 'Release and erase suppressed addresses',
        self::MESSAGES_READ => 'Read messages and their timelines',
        self::MESSAGES_WRITE => 'Send messages, change and cancel queued ones',
        self::MESSAGES_DELETE => 'Delete and erase messages',
        self::SMTP_SEND => 'Send by SMTP',
        self::WEBHOOKS_READ => 'Read webhook endpoints and their deliveries',
        self::WEBHOOKS_WRITE => 'Add, edit, test and pause webhook endpoints, rotate secrets, redeliver',
        self::WEBHOOKS_DELETE => 'Delete and erase webhook endpoints',
        self::USAGE_READ => 'Read usage and limits',
        self::NOTICES_READ => 'Read notices',
        self::NOTICES_WRITE => 'Dismiss notices',
        self::TENANTS_READ => 'Read child tenants',
        self::TENANTS_WRITE => 'Create and edit child tenants, set their limits, suspend them',
        self::TENANTS_DELETE => 'Delete and erase child tenants',
        self::MAIL_DOMAINS_READ => 'Read mail domains',
        self::MAIL_DOMAINS_WRITE => 'Add mail domains and turn inbound mail on or off',
        self::MAIL_DOMAINS_DELETE => 'Delete and erase mail domains',
        self::MAILBOXES_READ => 'Read mailboxes',
        self::MAILBOXES_WRITE => 'Add mailboxes, set their passwords, quotas and protocols, pause them',
        self::MAILBOXES_DELETE => 'Delete and erase mailboxes',
        self::MAIL_TRACES_READ => 'Read the mail trace: every step of a message through the mail server',
        self::SPAM_READ => 'Read the spam policy and the allow and block lists',
        self::SPAM_WRITE => 'Set the spam policy (the scores from which mail is tagged, quarantined or refused) and the allow and block lists',
        self::QUARANTINE_READ => 'List the messages held in quarantine',
        self::QUARANTINE_WRITE => 'Release held messages into their Inbox',
        self::QUARANTINE_DELETE => 'Delete held messages',
        self::CALENDARS_READ => 'Read the mailboxes\' calendars, events and invitations',
        self::CALENDARS_WRITE => 'Answer the mailboxes\' invitations (accept, maybe, decline)',
        self::CONTACTS_READ => 'Read the mailboxes\' address books and contacts',
        self::NOTES_READ => 'Read the mailboxes\' notes',
        self::TODOS_READ => 'Read the mailboxes\' todos and their comments',
        self::TODOS_WRITE => 'Create, change, complete and delete the mailboxes\' todos, and comment on them',
        self::MAILBOX_IMPORTS_READ => 'Read the imports of mail into the mailboxes and their progress',
        self::MAILBOX_IMPORTS_WRITE => 'Start, pause, resume and cancel imports of mail into the mailboxes, and import calendar and contact files',
        self::LINKED_ACCOUNTS_READ => 'Read the mailboxes\' linked accounts at other providers (never their passwords)',
        self::LINKED_ACCOUNTS_WRITE => 'Link, test, change, pause and remove the mailboxes\' accounts at other providers',
        self::DISCOVERY_READ => 'Search and export the mail of all the tenant\'s mailboxes for a case (eDiscovery), what litigation holds kept included',
        self::DOMAIN_ICONS_READ => 'Read the domain icon setting (whether a logo.dev key is set, never the key)',
        self::DOMAIN_ICONS_WRITE => 'Turn domain icons from logo.dev on or off, set the monthly credit cap, set and remove the logo.dev key',
        self::TENANT_AI_READ => 'Read the AI assist setting and this month\'s spend (whether an OpenRouter key is set, never the key)',
        self::TENANT_AI_WRITE => 'Turn AI assist on or off for the tenant, set its model, monthly cap, privacy and region, set and remove the OpenRouter key',
        self::AI_USE => 'Use AI assist (translate, rewrite, summarise, draft a reply, suggest a subject): sends the text given to OpenRouter and spends from the monthly cap',
    ];

    public static function isDelete(string $scope): bool
    {
        return str_ends_with($scope, ':delete');
    }
}
