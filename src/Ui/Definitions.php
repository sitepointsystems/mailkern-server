<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Delivery\Providers\Ses\SesProvider;
use Mailkern\Domains\DomainState;
use Mailkern\MailServer\Extensions\MailServerExtensions;
use Mailkern\MailServer\Mailbox;
use Mailkern\MailServer\SendLimits;
use Mailkern\Messages\Message;
use Mailkern\SesConnections\ConnectionState;
use Mailkern\Suppressions\Suppression;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenancy\SendingPolicy;
use Mailkern\Tenants\Tenant;
use Mailkern\Webhooks\WebhookEndpoint;
use Mailkern\Webhooks\WebhookEvents;

/** The resources of the admin UI. */
final class Definitions
{
    public static function tenants(): ResourceDefinition
    {
        return new ResourceDefinition(
            operationPrefix: 'tenants',
            routeBase: '/tenants',
            idParam: 'tenant',
            parentParams: [],
            singular: 'tenant',
            plural: 'tenants',
            title: 'Tenants',
            nameKey: 'name',
            columns: [
                ['label' => 'Name', 'key' => 'name', 'kind' => 'name'],
                ['label' => 'Id', 'key' => 'id', 'kind' => 'code'],
                ['label' => 'Status', 'key' => 'status', 'kind' => 'badge'],
                ['label' => 'Kept', 'key' => 'retention_effective', 'kind' => 'retention'],
                ['label' => 'Created', 'key' => 'created_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'name', 'label' => 'Name', 'type' => 'text', 'required' => true, 'max' => 120],
                ['name' => 'status', 'label' => 'Status', 'type' => 'select', 'options' => ['active' => 'Active', 'suspended' => 'Suspended'], 'help' => 'A suspended tenant keeps its data and API keys but cannot send.'],
                ['name' => 'daily_messages', 'in' => 'limits', 'label' => 'Daily message limit', 'type' => 'number', 'help' => 'Messages it may hand to SES per day (UTC). Leave empty for no limit. Over the limit, messages wait with the reason shown and go out the next day; none is dropped.'],
                ['name' => 'quarantine_bytes', 'in' => 'limits', 'label' => 'Quarantine cap (bytes)', 'type' => 'number', 'help' => 'The most its quarantine may hold, from 1048576 (1 MiB) to 1099511627776 (1 TiB). Leave empty for the platform default (1 GiB unless set otherwise). Above it the oldest held messages are deleted.'],
                ...self::storageCapFields('Leave empty for no cap.'),
                ...self::retentionFields('Leave empty for Mailkern\'s default'),
                ...self::softBounceFields('Leave empty for Mailkern\'s default'),
                ...self::holdFields('any of its mailboxes', 'the tenant\'s name', true),
            ],
            deleteEffect: 'Its API keys stop working and its members lose access at once. Nothing is erased: you can restore the tenant from the Deleted tab.',
            restoreEffect: 'Its API keys that are not deleted or expired work again, and its members reach it again.',
            rowLinks: static fn (array $item, array $params): array => array_map(static fn (array $tab): array => ['label' => $tab['label'], 'href' => $tab['href']], self::tenantTabs((string) $item['id'], ($item['parent_tenant_id'] ?? null) === null)),
            nameLink: static fn (array $item, array $params): ?string => $item['deleted_at'] === null ? '/tenants/' . rawurlencode((string) $item['id']) : null,
            nameNote: static fn (array $item): ?string => ($item['parent_tenant_id'] ?? null) !== null ? 'Child tenant' : null,
            allTab: true,
        );
    }

    /**
     * The retention settings of a tenant's form (slice 13): days, blank for "not set".
     *
     * @return list<array<string, mixed>>
     */
    private static function retentionFields(string $blank): array
    {
        $defaults = Tenant::RETENTION_DEFAULTS;
        return [
            ['name' => 'message_bodies_days', 'in' => 'retention', 'label' => 'Keep message bodies (days)', 'type' => 'number', 'help' => "How long the full text of sent mail is kept, 1 to 365 days. $blank ({$defaults['message_bodies_days']} days). Then the body is erased; the message and its history stay until the ledger goes."],
            ['name' => 'ledger_days', 'in' => 'retention', 'label' => 'Keep the ledger (days)', 'type' => 'number', 'help' => "How long messages, their delivery history, webhook deliveries and feedback are kept, 1 to 3,650 days. $blank ({$defaults['ledger_days']} days). Mail still waiting or being sent is never erased."],
            ['name' => 'audit_days', 'in' => 'retention', 'label' => 'Keep audit events (days)', 'type' => 'number', 'help' => "How long the audit log keeps who did what, with addresses and IP addresses, 30 to 3,650 days. $blank ({$defaults['audit_days']} days). Mailkern's record of each purge, counts only, is kept a year."],
            ['name' => 'usage_days', 'in' => 'retention', 'label' => 'Keep daily usage counts (days)', 'type' => 'number', 'help' => "How long the usage page and the usage API can look back, 30 to 3,650 days. $blank ({$defaults['usage_days']} days)."],
            ['name' => 'trace_days', 'in' => 'retention', 'label' => 'Keep the mail trace (days)', 'type' => 'number', 'help' => "How long every step of your mail through the mail server is kept, 30 to 3,650 days. $blank ({$defaults['trace_days']} days)."],
            ['name' => 'quarantine_days', 'in' => 'retention', 'label' => 'Hold quarantined mail (days)', 'type' => 'number', 'help' => "How long the mail server holds a message it quarantined, 1 to 365 days. $blank ({$defaults['quarantine_days']} days). Then the message is deleted for good, unless someone released it."],
            ['name' => 'mail_trash_days', 'in' => 'retention', 'label' => 'Empty the trash after (days)', 'type' => 'number', 'help' => "How long a message stays in a mailbox's Trash after it was put there, 1 to 3,650 days. $blank ({$defaults['mail_trash_days']} days)."],
            ['name' => 'mail_junk_days', 'in' => 'retention', 'label' => 'Empty the junk folder after (days)', 'type' => 'number', 'help' => "How long a message stays in a mailbox's Junk folder after it came there, 1 to 3,650 days. $blank ({$defaults['mail_junk_days']} days)."],
            ['name' => 'mail_days', 'in' => 'retention', 'label' => 'Delete any mail older than (days)', 'type' => 'number', 'help' => "A retention policy for every folder: messages older than this, by their date, are deleted, 1 to 36,500 days. $blank (none: mail outside Trash and Junk is kept for good). A mailbox on litigation hold keeps what this deletes."],
        ];
    }

    /**
     * The litigation hold of an edit form (M8.3): a checkbox and its reason, and (#969) the confirmation typed in to
     * lift it. $confirm names what is typed (the address, the tenant's name); $tenant adds that a tenant's hold does
     * not cover its child tenants.
     *
     * @return list<array<string, mixed>>
     */
    private static function holdFields(string $what, string $confirm, bool $tenant = false): array
    {
        $children = $tenant ? ' It covers this tenant\'s own mailboxes only, not those of its child tenants: put each child tenant on hold itself.' : '';
        return [
            ['name' => 'on', 'in' => 'litigation_hold', 'label' => 'Litigation hold', 'type' => 'checkbox', 'on' => 'edit', 'help' => "While ticked, the mail server keeps every message $what loses, deleted by a person or by retention, where no mail program sees it, and nobody can erase it.$children Untick to lift the hold: what it kept is removed 24 hours later. Only someone above whoever placed the hold may lift it (a managing tenant above its child tenant's own people, a platform operator above everyone), and a platform operator may lift any hold."],
            ['name' => 'reason', 'in' => 'litigation_hold', 'label' => 'Reason for the hold', 'type' => 'text', 'as_text' => true, 'max' => 255, 'on' => 'edit', 'help' => 'Required with the hold: the case or matter it is for. It is in the audit log.'],
            ['name' => 'confirm', 'in' => 'litigation_hold', 'label' => 'To lift the hold, type ' . $confirm, 'type' => 'text', 'as_text' => true, 'max' => 320, 'on' => 'edit', 'help' => 'Needed only when you untick the hold, so it is never lifted by mistake. Leave it empty otherwise.'],
        ];
    }

    /**
     * The mail storage cap of a tenant's form (#1550): operators set it on any tenant, a parent on its child tenants;
     * a child tenant's own people never reach this form. Blank is no cap.
     *
     * @return list<array<string, mixed>>
     */
    private static function storageCapFields(string $blank): array
    {
        return [
            ['name' => 'mail_storage_bytes', 'in' => 'limits', 'label' => 'Mail storage cap (bytes)', 'type' => 'number', 'help' => "The most all the mail in its mailboxes and shared mailboxes may take together, from 1048576 (1 MiB) to 1125899906842624 (1 PiB); 53687091200 is 50 GiB. $blank At the cap new mail waits and mail programs cannot add any until mail is deleted or the cap is raised; nothing stored is deleted."],
            ['name' => 'mail_storage_messages', 'in' => 'limits', 'label' => 'Mail storage cap (messages)', 'type' => 'number', 'help' => "The most messages its mailboxes and shared mailboxes may hold together, from 1 to 1,000,000,000. $blank"],
        ];
    }

    /**
     * A mailbox's or shared mailbox's quota. On the create form (#1550) a blank field is left out of the request, so
     * the tenant's default quota applies, and the form names that default (ResourcePages::withDefaultQuota); on the
     * edit form blank is no limit.
     *
     * @return list<array<string, mixed>>
     */
    private static function quotaFields(): array
    {
        return [
            ['name' => 'bytes', 'in' => 'quota', 'label' => 'Quota in bytes', 'type' => 'text', 'max' => 16, 'on' => 'create', 'omit_blank' => true, 'default_quota' => 'bytes', 'help' => 'Empty for the tenant\'s default quota, or no limit when it has none. 1073741824 is 1 GiB; at most 1 TiB.'],
            ['name' => 'messages', 'in' => 'quota', 'label' => 'Quota in messages', 'type' => 'text', 'max' => 9, 'on' => 'create', 'omit_blank' => true, 'default_quota' => 'messages', 'help' => 'Empty for the tenant\'s default, or no limit when it has none; at most 10,000,000.'],
            ['name' => 'bytes', 'in' => 'quota', 'label' => 'Quota in bytes', 'type' => 'text', 'max' => 16, 'on' => 'edit', 'help' => 'Empty for no limit. 1073741824 is 1 GiB; at most 1 TiB.'],
            ['name' => 'messages', 'in' => 'quota', 'label' => 'Quota in messages', 'type' => 'text', 'max' => 9, 'on' => 'edit', 'help' => 'Empty for no limit; at most 10,000,000.'],
        ];
    }

    /**
     * The outside address of a mailbox or shared mailbox (#1754); blank is none.
     *
     * @return array<string, mixed>
     */
    private static function forwardToField(string $what): array
    {
        return ['name' => 'forward_to', 'label' => 'Forward to', 'type' => 'email', 'max' => 254, 'blank_null' => true, 'help' => "One outside address that a copy of the mail $what accepts is also sent to, mail to its aliases included; spam and quarantined mail are not. $what always keeps its own copy. Only domains that the platform's operators allow, and no address on this Mailkern. Empty for none."];
    }

    /**
     * The soft bounce rule of a tenant's form (#291): days, blank for "not set".
     *
     * @return list<array<string, mixed>>
     */
    private static function softBounceFields(string $blank): array
    {
        $defaults = Tenant::SOFT_BOUNCES_DEFAULTS;
        return [
            ['name' => 'bounce_days', 'in' => 'soft_bounces', 'label' => 'Suppress after soft bounces on (days)', 'type' => 'number', 'help' => "An address that bounced temporarily on this many different days, with no delivery in between, is suppressed as \"Repeated soft bounces\". 2 to 30. $blank ({$defaults['bounce_days']} days)."],
            ['name' => 'within_days', 'in' => 'soft_bounces', 'label' => 'Within (days)', 'type' => 'number', 'help' => "The window those days must fall in, 2 to 90 days. $blank ({$defaults['within_days']} days). A single soft bounce never suppresses; releasing the suppression starts the count again."],
        ];
    }

    /** A parent tenant's child tenants (slice 12), for operators and for the parent's members. */
    public static function childTenants(): ResourceDefinition
    {
        return new ResourceDefinition(
            operationPrefix: 'child_tenants',
            routeBase: '/tenants/{tenant}/children',
            idParam: 'child',
            parentParams: ['tenant'],
            singular: 'child tenant',
            plural: 'child tenants',
            title: 'Child tenants',
            nameKey: 'name',
            columns: [
                ['label' => 'Name', 'key' => 'name', 'kind' => 'name'],
                ['label' => 'Id', 'key' => 'id', 'kind' => 'code'],
                ['label' => 'Status', 'key' => 'status', 'kind' => 'badge'],
                ['label' => 'Kept', 'key' => 'retention_effective', 'kind' => 'retention'],
                ['label' => 'Created', 'key' => 'created_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'name', 'label' => 'Name', 'type' => 'text', 'required' => true, 'max' => 120, 'help' => 'For example your customer\'s name. The child tenant sees its own name and nothing of this tenant.'],
                ['name' => 'status', 'label' => 'Status', 'type' => 'select', 'options' => ['active' => 'Active', 'suspended' => 'Suspended'], 'help' => 'A suspended child tenant keeps its data and API keys but cannot send; its mail waits.'],
                ['name' => 'daily_messages', 'in' => 'limits', 'label' => 'Daily message limit', 'type' => 'number', 'help' => 'Messages it may hand to SES per day (UTC). Leave empty for no limit of its own; this tenant\'s own limit covers it and every other child tenant together.'],
                ...self::storageCapFields('Leave empty for no cap of its own. Each child tenant\'s cap covers its own mailboxes only, not this tenant\'s.'),
                ...self::retentionFields('Leave empty to keep this tenant\'s setting, or Mailkern\'s default'),
                ...self::softBounceFields('Leave empty to keep this tenant\'s setting, or Mailkern\'s default'),
                ...self::holdFields('any of its mailboxes', 'the child tenant\'s name', true),
            ],
            deleteEffect: 'Its API keys stop working, its members lose access and it sends nothing more, at once. Nothing is erased: you can restore it from the Deleted tab.',
            restoreEffect: 'Its API keys that are not deleted or expired work again, its members reach it again and its waiting mail is sent.',
            rowLinks: static fn (array $item, array $params): array => array_map(static fn (array $tab): array => ['label' => $tab['label'], 'href' => $tab['href']], self::tenantTabs((string) $item['id'], false)),
            nameLink: static fn (array $item, array $params): ?string => $item['deleted_at'] === null ? '/tenants/' . rawurlencode((string) $item['id']) : null,
            intro: 'Tenants under %s, one per customer: each has its own API keys, members, SES connections and domains, and never sees this tenant or the others. Suspending or deleting %1$s stops their sending too.',
            scopes: ['write' => Scope::TENANTS_WRITE, 'delete' => Scope::TENANTS_DELETE],
            createLabel: 'Create child tenant',
        );
    }

    public static function users(): ResourceDefinition
    {
        return new ResourceDefinition(
            operationPrefix: 'users',
            routeBase: '/users',
            idParam: 'user',
            parentParams: [],
            singular: 'user',
            plural: 'users',
            title: 'Users',
            nameKey: 'email',
            columns: [
                ['label' => 'E-mail', 'key' => 'email', 'kind' => 'name'],
                ['label' => 'Name', 'key' => 'name', 'kind' => 'text'],
                ['label' => 'Role', 'key' => 'is_operator', 'kind' => 'operator'],
                ['label' => 'Last sign-in', 'key' => 'last_sign_in_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'email', 'label' => 'E-mail', 'type' => 'email', 'required' => true, 'max' => 254],
                ['name' => 'name', 'label' => 'Name', 'type' => 'text', 'required' => true, 'max' => 120],
                // No password on create (work item #334): Mailkern makes an initial password and shows it once.
                ['name' => 'password', 'label' => 'New password', 'type' => 'password', 'min' => 12, 'max' => 200, 'on' => 'edit', 'strength' => true, 'help' => 'Leave empty to keep the current password. A new password signs the user out everywhere, and they must choose their own at the next sign-in. "New initial password" in the list makes one for you.'],
                ['name' => 'is_operator', 'label' => 'Platform operator', 'type' => 'checkbox', 'help' => 'Operators manage every tenant and every user.'],
            ],
            deleteEffect: 'The user is signed out everywhere and cannot sign in. You can restore the user from the Deleted tab.',
            restoreEffect: 'The user can sign in again. Sessions that were signed out stay signed out.',
            rowLinks: static fn (array $item, array $params): array => [['label' => 'Sessions', 'href' => '/users/' . rawurlencode((string) $item['id']) . '/sessions']],
            rowActions: static fn (array $item, string $at): array => [
                ['key' => 'initial-password', 'label' => 'New initial password', 'modal' => "$at/initial-password", 'danger' => false],
                ...(($item['is_operator'] ?? false) === true ? [] : [['key' => 'view-as', 'label' => 'View as', 'modal' => "$at/view-as", 'danger' => false]]),
            ],
            nameNote: static fn (array $item): ?string => ($item['must_change_password'] ?? false) === true && $item['deleted_at'] === null ? 'Has not chosen a password yet' : null,
        );
    }

    public static function apiKeys(): ResourceDefinition
    {
        $scopes = [];
        foreach (Scope::ALL as $scope) {
            $scopes[$scope] = Scope::LABELS[$scope];
        }
        return new ResourceDefinition(
            operationPrefix: 'api_keys',
            routeBase: '/tenants/{tenant}/api-keys',
            idParam: 'key',
            parentParams: ['tenant'],
            singular: 'API key',
            plural: 'API keys',
            title: 'API keys',
            nameKey: 'name',
            columns: [
                ['label' => 'Name', 'key' => 'name', 'kind' => 'name'],
                ['label' => 'Key', 'key' => 'prefix', 'kind' => 'prefix'],
                ['label' => 'Scopes', 'key' => 'scopes', 'kind' => 'list'],
                ['label' => 'Expires', 'key' => 'expires_at', 'kind' => 'time'],
                ['label' => 'Last used', 'key' => 'last_used_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'name', 'label' => 'Name', 'type' => 'text', 'required' => true, 'max' => 120, 'help' => 'Where the key is used, for example "Production server".'],
                ['name' => 'scopes', 'label' => 'Scopes', 'type' => 'checkboxes', 'options' => $scopes, 'default' => Scope::DEFAULT, 'help' => 'Delete scopes are never given unless you tick them.'],
                ['name' => 'expires_at', 'label' => 'Expires (UTC)', 'type' => 'datetime', 'help' => 'Leave empty for a key that does not expire.'],
                ['name' => 'domains_restricted', 'label' => 'Only the sending domains ticked below', 'type' => 'checkbox', 'form_only' => true, 'checked_if_set' => 'domains',
                    'help' => 'Without this the key may send from every domain of the tenant. With it and nothing ticked, from none. Applies once sending arrives.'],
                ['name' => 'domains', 'label' => 'Sending domains', 'type' => 'checkboxes', 'null_unless' => 'domains_restricted', 'show_value' => false,
                    'options_from' => ['operation' => 'domains.list', 'value' => 'id', 'label' => 'domain', 'none' => 'This tenant has no sending domains yet.']],
            ],
            deleteEffect: 'The key stops working at once. You can restore it from the Deleted tab.',
            restoreEffect: 'The key works again, unless it has expired.',
            intro: 'Keys that act for %s. The secret is shown once, when a key is created.',
            scopes: ['write' => Scope::API_KEYS_WRITE, 'delete' => Scope::API_KEYS_DELETE],
        );
    }

    public static function members(): ResourceDefinition
    {
        $roles = [];
        foreach (Role::ALL as $role) {
            $roles[$role] = Role::LABELS[$role];
        }
        return new ResourceDefinition(
            operationPrefix: 'members',
            routeBase: '/tenants/{tenant}/members',
            idParam: 'member',
            parentParams: ['tenant'],
            singular: 'member',
            plural: 'members',
            title: 'Members',
            nameKey: 'email',
            columns: [
                ['label' => 'E-mail', 'key' => 'email', 'kind' => 'name'],
                ['label' => 'Name', 'key' => 'name', 'kind' => 'text'],
                ['label' => 'Role', 'key' => 'role', 'kind' => 'badge'],
                ['label' => 'Added', 'key' => 'created_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'email', 'label' => 'E-mail', 'type' => 'email', 'required' => true, 'max' => 254, 'on' => 'create', 'help' => 'If this person has no Mailkern account yet, one is created and you see an initial password, once, to give them. They choose their own at their first sign-in.'],
                ['name' => 'name', 'label' => 'Name', 'type' => 'text', 'max' => 120, 'on' => 'create', 'help' => 'Needed only when the person has no account yet. An existing account keeps its own name.'],
                ['name' => 'role', 'label' => 'Role', 'type' => 'select', 'options' => $roles, 'default' => Role::MEMBER, 'help' => 'Owner: everything, including members, mailboxes, webhooks and deletes, releasing and deleting quarantined messages, and the calendars, contacts and notes. Member: sends messages, adds suppressions and makes API keys (without deleting them); reads the other lists, the mail traces and the quarantine included. Viewer: reads the lists of messages, API keys, members, SES connections, domains, mail domains, mailboxes, suppressions, webhooks, spam settings, usage, the audit log, the mail traces and the quarantine, and changes nothing; releasing or deleting a quarantined message, and the calendars, contacts and notes, are for owners.'],
            ],
            deleteEffect: 'They lose access to this tenant at once; their account and other tenants stay. You can restore the membership from the Deleted tab.',
            restoreEffect: 'They reach this tenant again with the same role.',
            intro: 'People who reach %s, and what their role lets them do.',
            scopes: ['write' => Scope::MEMBERS_WRITE, 'delete' => Scope::MEMBERS_DELETE],
            rowActions: static fn (array $item, string $at): array => ($item['invited'] ?? false) === true
                ? [['key' => 'initial-password', 'label' => 'New initial password', 'modal' => "$at/initial-password", 'danger' => false]]
                : [],
            nameNote: static fn (array $item): ?string => ($item['invited'] ?? false) === true && $item['deleted_at'] === null ? 'Invited, has not chosen a password' : null,
            createLabel: 'Add member',
            createInModal: true,
        );
    }

    public static function sesConnections(): ResourceDefinition
    {
        $regions = [];
        foreach (SesProvider::REGIONS as $region) {
            $regions[$region] = $region;
        }
        return new ResourceDefinition(
            operationPrefix: 'ses_connections',
            routeBase: '/tenants/{tenant}/ses-connections',
            idParam: 'connection',
            parentParams: ['tenant'],
            singular: 'SES connection',
            plural: 'SES connections',
            title: 'SES connections',
            nameKey: 'name',
            columns: [
                ['label' => 'Name', 'key' => 'name', 'kind' => 'name'],
                ['label' => 'Region', 'key' => 'region', 'kind' => 'code'],
                ['label' => 'State', 'key' => 'state', 'kind' => 'state', 'labels' => ConnectionState::LABELS],
                ['label' => 'Sent in 24 hours', 'key' => 'quota', 'kind' => 'quota'],
                ['label' => 'Last checked', 'key' => 'last_checked_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'name', 'label' => 'Name', 'type' => 'text', 'max' => 120, 'on' => 'create', 'help' => 'For example "Production, Ireland". Leave empty for "Amazon SES" and the region.'],
                ['name' => 'name', 'label' => 'Name', 'type' => 'text', 'required' => true, 'max' => 120, 'on' => 'edit'],
                ['name' => 'region', 'label' => 'Region', 'type' => 'select', 'options' => $regions, 'default' => 'eu-west-1', 'help' => 'The AWS region of the SES account you send from. SES accounts, quotas and the sandbox are per region.'],
                ['name' => 'access_key_id', 'label' => 'Access key ID', 'type' => 'text', 'max' => 128, 'on' => 'create', 'help' => 'From IAM in your AWS account, for a user with the policy below. Leave both key fields empty to add the key later.'],
                ['name' => 'secret_access_key', 'label' => 'Secret access key', 'type' => 'password', 'max' => 128, 'on' => 'create', 'help' => 'Stored encrypted. Nobody can read it back, not even here.'],
                ['name' => 'access_key_id', 'label' => 'New access key ID', 'type' => 'text', 'max' => 128, 'on' => 'edit', 'blank' => true, 'help' => 'Fill in both key fields only to replace the key. Leave them empty to keep it.'],
                ['name' => 'secret_access_key', 'label' => 'New secret access key', 'type' => 'password', 'max' => 128, 'on' => 'edit', 'help' => 'Stored encrypted. The old key stays valid in AWS until you delete it there.'],
                ['name' => 'paused', 'label' => 'Paused', 'type' => 'checkbox', 'on' => 'edit', 'help' => 'Nothing is sent through a paused connection. Checks go on.'],
            ],
            deleteEffect: 'Nothing is sent through it and its scheduled checks stop. Its key and settings stay: you can restore it from the Deleted tab.',
            restoreEffect: 'It is checked on schedule again and can be used as before, with the same key.',
            nameLink: static fn (array $item, array $params): ?string => $item['deleted_at'] === null ? '/tenants/' . rawurlencode($params['tenant'] ?? '') . '/ses-connections/' . rawurlencode((string) $item['id']) : null,
            intro: 'Amazon SES accounts of %s, reached with an access key from their own AWS account. The secret is stored encrypted and never shown again.',
            scopes: ['write' => Scope::SES_CONNECTIONS_WRITE, 'delete' => Scope::SES_CONNECTIONS_DELETE],
            rowActions: static fn (array $item, string $at): array => [['key' => 'check', 'label' => 'Check now', 'modal' => "$at/check", 'danger' => false]],
            formAside: static fn (): array => ['template' => 'ses_connections/_policy.twig', 'vars' => ['policy' => json_encode(SesProvider::requiredPolicy(), JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES)]],
        );
    }

    public static function domains(): ResourceDefinition
    {
        return new ResourceDefinition(
            operationPrefix: 'domains',
            routeBase: '/tenants/{tenant}/domains',
            idParam: 'domain',
            parentParams: ['tenant'],
            singular: 'sending domain',
            plural: 'sending domains',
            title: 'Sending domains',
            nameKey: 'domain',
            columns: [
                ['label' => 'Domain', 'key' => 'domain', 'kind' => 'name'],
                ['label' => 'SES connection', 'key' => 'ses_connection_name', 'kind' => 'text'],
                ['label' => 'State', 'key' => 'state', 'kind' => 'state', 'labels' => DomainState::LABELS],
                ['label' => 'DKIM records', 'key' => 'records', 'kind' => 'dkim'],
                ['label' => 'Last checked', 'key' => 'last_checked_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'domain', 'label' => 'Domain', 'type' => 'text', 'required' => true, 'max' => 253, 'on' => 'create', 'help' => 'The domain you send from, like example.com or news.example.com. It cannot be changed later.'],
                ['name' => 'ses_connection_id', 'label' => 'SES connection', 'type' => 'select', 'required' => true,
                    'options_from' => ['operation' => 'ses_connections.list', 'value' => 'id', 'label' => 'name', 'detail' => 'region',
                        'none' => 'This tenant has no SES connection yet. Add one under SES connections first.'],
                    'help' => 'The domain becomes an SES identity in the AWS account and region of this connection.'],
                ['name' => 'mail_from_domain', 'label' => 'MAIL FROM domain', 'type' => 'text', 'max' => 253, 'on' => 'create', 'omit_blank' => true,
                    'help' => 'A subdomain for bounces, like mail.example.com. Leave empty for mail. and your domain.'],
                ['name' => 'mail_from_domain', 'label' => 'MAIL FROM domain', 'type' => 'text', 'max' => 253, 'on' => 'edit',
                    'help' => "A subdomain of the domain for bounces. Empty uses SES's own MAIL FROM, which works but does not align SPF with your domain."],
            ],
            deleteEffect: 'Nothing is sent from it and its scheduled checks stop. Its records and state stay, and so does the identity in SES: you can restore it from the Deleted tab.',
            restoreEffect: 'It is checked on schedule again and can be used as before.',
            nameLink: static fn (array $item, array $params): ?string => $item['deleted_at'] === null ? '/tenants/' . rawurlencode($params['tenant'] ?? '') . '/domains/' . rawurlencode((string) $item['id']) : null,
            intro: 'Domains %s sends from. Each is an SES identity in the tenant\'s own AWS account; publish its DNS records to verify it.',
            scopes: ['write' => Scope::DOMAINS_WRITE, 'delete' => Scope::DOMAINS_DELETE],
            rowActions: static fn (array $item, string $at): array => [['key' => 'check', 'label' => 'Check now', 'modal' => "$at/check", 'danger' => false]],
        );
    }

    public static function mailDomains(): ResourceDefinition
    {
        return new ResourceDefinition(
            operationPrefix: 'mail_domains',
            routeBase: '/tenants/{tenant}/mail-domains',
            idParam: 'mail_domain',
            parentParams: ['tenant'],
            singular: 'mail domain',
            plural: 'mail domains',
            title: 'Mail domains',
            nameKey: 'domain',
            columns: [
                ['label' => 'Domain', 'key' => 'domain', 'kind' => 'name'],
                ['label' => 'Inbound mail', 'key' => 'inbound_enabled', 'kind' => 'onoff'],
                ['label' => 'Mailboxes', 'key' => 'mailbox_count', 'kind' => 'text'],
                ['label' => 'DNS records', 'key' => 'dns_status', 'kind' => 'state', 'labels' => MailDomainPages::DNS_STATUS_LABELS],
                ['label' => 'Added', 'key' => 'created_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'domain', 'label' => 'Domain', 'type' => 'text', 'required' => true, 'max' => 253, 'on' => 'create', 'help' => 'The domain to receive mail for, like example.com. It cannot be changed later, and it receives for this tenant only.'],
                ['name' => 'inbound_enabled', 'label' => 'Accept mail for this domain', 'type' => 'checkbox', 'on' => 'edit', 'help' => 'Off: the mail server refuses mail for the domain. Its mailboxes can still log in.'],
            ],
            deleteEffect: 'The mail server stops accepting mail for it and its mailboxes can no longer log in. Their messages stay: you can restore the domain from the Deleted tab.',
            restoreEffect: 'Mail for it is accepted again and its mailboxes log in as before.',
            nameLink: static fn (array $item, array $params): ?string => $item['deleted_at'] === null ? '/tenants/' . rawurlencode($params['tenant'] ?? '') . '/mail-domains/' . rawurlencode((string) $item['id']) : null,
            intro: 'Domains %s receives mail for. Point a domain\'s MX record at the mail server for mail from outside to arrive, and publish its SPF and DMARC records. Each domain\'s page lists them.',
            scopes: ['write' => Scope::MAIL_DOMAINS_WRITE, 'delete' => Scope::MAIL_DOMAINS_DELETE],
            rowActions: static fn (array $item, string $at): array => [
                ['key' => 'check', 'label' => 'Check now', 'modal' => "$at/check", 'danger' => false],
                ['key' => 'inbound', 'label' => $item['inbound_enabled'] ? 'Turn inbound mail off' : 'Turn inbound mail on', 'modal' => "$at/inbound", 'danger' => (bool) $item['inbound_enabled']],
                ['key' => 'rotate', 'label' => 'Rotate DKIM keys', 'modal' => "$at/dkim/rotate", 'danger' => false],
            ],
        );
    }

    /**
     * The protocols a mailbox can be allowed here (#1427 S4): the core's, and those the mail server's extensions add,
     * each with its statement beside the box. Without an extension its protocol is not offered and not named.
     *
     * @param ?array<string, array{label: string, statement: string, extension: string}> $extensionProtocols
     *        MailServerExtensions::protocols(); null for none (no mail server to ask)
     * @return array{options: array<string, string>, notices: array<string, string>, help: ?string}
     */
    public static function mailboxProtocols(?array $extensionProtocols = null): array
    {
        $extensionProtocols ??= MailServerExtensions::protocolsOf(MailServerExtensions::BUILT_IN);
        $options = ['imap' => 'IMAP', 'pop3' => 'POP3', 'smtp' => 'SMTP (sending)', 'jmap' => 'JMAP', 'caldav' => 'CalDAV and CardDAV (calendars and contacts)'];
        $notices = [];
        // the mailboxes table holds any extension's protocol (migration 0051, #1491)
        foreach ($extensionProtocols as $name => $p) {
            if (isset($options[$name])) {
                continue; // an extension cannot take a core protocol's place
            }
            $options[$name] = $p['label'] . ' (off unless you turn it on)';
            if ($p['statement'] !== '') {
                $notices[$name] = $p['statement'];
            }
        }
        $added = array_diff(array_keys($options), Mailbox::DEFAULT_PROTOCOLS);
        return ['options' => $options, 'notices' => $notices, 'help' => $added === [] ? null : 'What the mail server\'s extensions add is off for every mailbox until you tick it here; docs/MAILSERVER.md, "Extensions in the control plane", and each extension\'s own documentation say what it offers.'];
    }

    /** @param ?array<string, array{label: string, statement: string, extension: string}> $extensionProtocols see mailboxProtocols */
    public static function mailboxes(?array $extensionProtocols = null): ResourceDefinition
    {
        $protocols = self::mailboxProtocols($extensionProtocols);
        return new ResourceDefinition(
            operationPrefix: 'mailboxes',
            routeBase: '/tenants/{tenant}/mailboxes',
            idParam: 'mailbox',
            parentParams: ['tenant'],
            singular: 'mailbox',
            plural: 'mailboxes',
            title: 'Mailboxes',
            nameKey: 'address',
            columns: [
                ['label' => 'Address', 'key' => 'address', 'kind' => 'name'],
                ['label' => 'Aliases', 'key' => 'aliases', 'kind' => 'list'],
                ['label' => 'State', 'key' => 'state', 'kind' => 'state', 'labels' => ['active' => 'Active', 'paused' => 'Paused']],
                ['label' => 'Quota', 'key' => 'quota', 'kind' => 'mailbox_quota'],
                ['label' => 'Sending', 'key' => 'send_limits', 'kind' => 'mailbox_sending'],
                ['label' => 'Protocols', 'key' => 'protocols', 'kind' => 'list'],
                ['label' => 'Password changed', 'key' => 'password_changed_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'address', 'label' => 'Address', 'type' => 'email', 'required' => true, 'max' => 254, 'on' => 'create', 'help' => "An address in one of this tenant's mail domains. It is also the login name, and it cannot be changed later."],
                ['name' => 'aliases', 'label' => 'Aliases', 'type' => 'list', 'rows' => 3, 'help' => "Other addresses whose mail lands in this mailbox, one per line; at most 20, each in one of this tenant's mail domains. They receive only: logins and sending use the mailbox's own address. Within a minute the mail server knows a change."],
                ['name' => 'password', 'label' => 'Password', 'type' => 'password', 'required' => true, 'min' => 12, 'max' => 1024, 'on' => 'create', 'strength' => true, 'help' => 'At least 12 characters, not the address, the tenant\'s name, one character repeated or a plain sequence. Stored as a hash: nobody can read it back, not even here.'],
                ['name' => 'password', 'label' => 'New password', 'type' => 'password', 'min' => 12, 'max' => 1024, 'on' => 'edit', 'strength' => true, 'help' => 'Leave empty to keep the current password. Mail clients signed in with the old one may keep working for up to 5 minutes.'],
                self::forwardToField('this mailbox'),
                ...self::quotaFields(),
                ['name' => 'protocols', 'label' => 'May log in with', 'type' => 'checkboxes', 'options' => $protocols['options'], 'notices' => $protocols['notices'], 'default' => Mailbox::DEFAULT_PROTOCOLS, 'show_value' => false, 'help' => $protocols['help']],
                ['name' => 'state', 'label' => 'State', 'type' => 'select', 'options' => ['active' => 'Active', 'paused' => 'Paused: no logins, mail still arrives'], 'default' => 'active'],
                // A default is a placeholder, never a value the edit form fills in (QA "looked odd" list).
                ['name' => 'per_hour', 'in' => 'send_limits', 'label' => 'Send limit per hour', 'type' => 'text', 'max' => 6, 'default_blank' => SendLimits::DEFAULT_PER_HOUR, 'placeholder' => '500 (the default)', 'help' => 'Recipients on other domains per hour (UTC). Empty for the default, 500; at most 10,000.'],
                ['name' => 'per_day', 'in' => 'send_limits', 'label' => 'Send limit per day', 'type' => 'text', 'max' => 7, 'default_blank' => SendLimits::DEFAULT_PER_DAY, 'placeholder' => '2,000 (the default)', 'help' => 'Recipients on other domains per day (UTC). Empty for the default, 2,000; at most 100,000.'],
                ['name' => 'sending_paused', 'label' => 'Paused for sending', 'type' => 'checkbox', 'on' => 'edit', 'help' => 'It still logs in and reads mail, but sends nothing to other domains. The mail server pauses a mailbox by itself when it reaches its hourly limit three hours running or writes to more than 200 new recipients in an hour; untick to resume it.'],
                ...self::holdFields('this mailbox', 'the mailbox\'s address'),
            ],
            deleteEffect: 'It can no longer log in and mail to the address is refused. If it is the catch-all of a mail domain, mail to unknown addresses there is refused too. Its messages stay: you can restore it from the Deleted tab.',
            restoreEffect: 'It logs in and receives mail as before, with its password and messages.',
            intro: 'Mailboxes of %s. Mail clients log in with the address and the password, or with an app password made for that one client.',
            scopes: ['write' => Scope::MAILBOXES_WRITE, 'delete' => Scope::MAILBOXES_DELETE],
            rowLinks: static fn (array $item, array $params): array => [['label' => 'App passwords', 'href' => '/tenants/' . rawurlencode($params['tenant'] ?? '') . '/mailboxes/' . rawurlencode((string) $item['id']) . '/app-passwords']],
            nameLink: static fn (array $item, array $params): ?string => $item['deleted_at'] === null ? '/tenants/' . rawurlencode($params['tenant'] ?? '') . '/mailboxes/' . rawurlencode((string) $item['id']) : null,
            rowActions: static fn (array $item, string $at): array => MailboxPages::actions($item, $at, 'list'),
            // #1550: the tenant's default quota for new mailboxes, and its storage cap (MailboxPages::defaults)
            headerLinks: static fn (string $base, array $can, string $state): array => $state === 'active'
                ? [['key' => 'mail-defaults', 'label' => 'Mail defaults', 'href' => substr($base, 0, -strlen('/mailboxes')) . '/mail-defaults']]
                : [],
        );
    }

    /** Shared mailboxes (M8.2b): an address several mailboxes of the tenant read together, and who those are. */
    public static function sharedMailboxes(): ResourceDefinition
    {
        return new ResourceDefinition(
            operationPrefix: 'shared_mailboxes',
            routeBase: '/tenants/{tenant}/shared-mailboxes',
            idParam: 'shared_mailbox',
            parentParams: ['tenant'],
            singular: 'shared mailbox',
            plural: 'shared mailboxes',
            title: 'Shared mailboxes',
            nameKey: 'address',
            columns: [
                ['label' => 'Address', 'key' => 'address', 'kind' => 'name'],
                ['label' => 'Members', 'key' => 'members', 'kind' => 'list'],
                ['label' => 'Quota', 'key' => 'quota', 'kind' => 'mailbox_quota'],
                ['label' => 'Added', 'key' => 'created_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'address', 'label' => 'Address', 'type' => 'email', 'required' => true, 'max' => 254, 'on' => 'create', 'help' => "An address in one of this tenant's mail domains, like team@ or support@. It receives mail; nobody logs in with it. It cannot be changed later."],
                ['name' => 'members', 'label' => 'Members', 'type' => 'list', 'rows' => 5, 'help' => "The addresses of this tenant's mailboxes that read it, one per line; at most 1,000. Their mail programs show it under Shared Folders, with every right but changing who else may see it. Within a minute the mail server knows a change."],
                self::forwardToField('this shared mailbox'),
                ...self::quotaFields(),
                ...self::holdFields('this shared mailbox', 'the shared mailbox\'s address'),
            ],
            deleteEffect: 'Mail to the address is refused and its members no longer see it. If it is the catch-all of a mail domain, mail to unknown addresses there is refused too. Its messages stay: you can restore it from the Deleted tab.',
            restoreEffect: 'It receives mail again and its members see it as before.',
            intro: 'Shared mailboxes of %s: addresses such as team@ that several of its mailboxes read together. Nobody logs in with a shared mailbox; its members see it in their own mail program.',
            scopes: ['write' => Scope::MAILBOXES_WRITE, 'delete' => Scope::MAILBOXES_DELETE],
        );
    }

    public static function suppressions(): ResourceDefinition
    {
        return new ResourceDefinition(
            operationPrefix: 'suppressions',
            routeBase: '/tenants/{tenant}/suppressions',
            idParam: 'suppression',
            parentParams: ['tenant'],
            singular: 'suppression',
            plural: 'suppressions',
            title: 'Suppressions',
            nameKey: 'email',
            columns: [
                ['label' => 'Address', 'key' => 'email', 'kind' => 'name'],
                ['label' => 'Reason', 'key' => 'reason', 'kind' => 'state', 'labels' => Suppression::REASON_LABELS],
                ['label' => 'Source', 'key' => 'source', 'kind' => 'state', 'labels' => Suppression::SOURCE_LABELS],
                ['label' => 'Note', 'key' => 'note', 'kind' => 'text'],
                ['label' => 'Suppressed', 'key' => 'created_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'email', 'label' => 'E-mail address', 'type' => 'email', 'required' => true, 'max' => 254, 'on' => 'create', 'help' => 'Mail from this tenant will never be sent to it. It cannot be changed later.'],
                ['name' => 'reason', 'label' => 'Reason', 'type' => 'select', 'options' => Suppression::REASON_LABELS, 'default' => 'manual'],
                ['name' => 'note', 'label' => 'Note', 'type' => 'text', 'max' => 500, 'help' => 'Why, for whoever looks later. Optional.'],
            ],
            deleteEffect: 'The address is released: Mailkern stops holding back mail to it. The record stays on the Deleted tab, where you can restore it to suppress the address again.',
            restoreEffect: 'Mail to the address is stopped again.',
            intro: 'Addresses %s never sends to. SES bounces and complaints will be added here automatically once feedback arrives; add others by hand or import a CSV.',
            scopes: ['write' => Scope::SUPPRESSIONS_WRITE, 'delete' => Scope::SUPPRESSIONS_DELETE],
            headerLinks: static fn (string $base, array $can, string $state): array => array_merge(
                $can['write'] && $state === 'active' ? [['key' => 'import', 'label' => 'Import CSV', 'href' => "$base/import"]] : [],
                [['key' => 'export', 'label' => 'Export CSV', 'href' => "$base/export.csv" . ($state === 'deleted' ? '?state=deleted' : '')]],
            ),
        );
    }

    public static function messages(): ResourceDefinition
    {
        $queued = static fn (array $item): bool => $item['state'] === 'queued';
        return new ResourceDefinition(
            operationPrefix: 'messages',
            routeBase: '/tenants/{tenant}/messages',
            idParam: 'message',
            parentParams: ['tenant'],
            singular: 'message',
            plural: 'messages',
            title: 'Messages',
            nameKey: 'to',
            columns: [
                ['label' => 'To', 'key' => 'to', 'kind' => 'name'],
                ['label' => 'Subject', 'key' => 'subject', 'kind' => 'text'],
                ['label' => 'From', 'key' => 'from', 'kind' => 'text'],
                ['label' => 'State', 'key' => 'state', 'kind' => 'state', 'labels' => Message::STATE_LABELS],
                ['label' => 'Submitted', 'key' => 'created_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'from', 'label' => 'From', 'type' => 'email', 'required' => true, 'max' => 254, 'on' => 'create', 'help' => 'An address on one of this tenant\'s verified sending domains.'],
                ['name' => 'from_name', 'label' => 'From name', 'type' => 'text', 'max' => 200, 'on' => 'create', 'omit_blank' => true, 'help' => 'Shown to the recipient beside the address. Optional.'],
                ['name' => 'to', 'label' => 'To', 'type' => 'list', 'required' => true, 'rows' => 2, 'on' => 'create', 'help' => 'Up to 50 addresses, one per line or separated by commas. As in any e-mail to several people, all of them are shown in the To header; each recipient\'s delivery is tracked on its own row.'],
                ['name' => 'subject', 'label' => 'Subject', 'type' => 'text', 'required' => true, 'max' => 998, 'on' => 'create'],
                ['name' => 'text', 'label' => 'Text', 'type' => 'textarea', 'rows' => 8, 'on' => 'create', 'omit_blank' => true, 'help' => 'The plain text version. Fill in text, HTML or both: a missing text version is made from the HTML.'],
                ['name' => 'html', 'label' => 'HTML', 'type' => 'textarea', 'rows' => 6, 'on' => 'create', 'omit_blank' => true, 'help' => 'Optional. Sent as it is: Mailkern does not change or track it.'],
                ['name' => 'reply_to', 'label' => 'Reply-To', 'type' => 'email', 'max' => 254, 'on' => 'create', 'omit_blank' => true, 'help' => 'Where replies go, when not to the From address. Optional.'],
                ['name' => 'tags', 'label' => 'Tags', 'type' => 'pairs', 'rows' => 2, 'on' => 'create', 'omit_blank' => true, 'help' => 'Optional, one name=value per line, for example campaign=welcome. Passed to SES with the message.'],
                ['name' => 'tags', 'label' => 'Tags', 'type' => 'pairs', 'rows' => 3, 'on' => 'edit', 'help' => 'One name=value per line. Remove a line to remove the tag.'],
                ['name' => 'scheduled_at', 'label' => 'Send at (UTC)', 'type' => 'datetime', 'on' => 'create', 'omit_blank' => true, 'help' => 'Leave empty to send now. At most 30 days ahead.'],
                ['name' => 'scheduled_at', 'label' => 'Send at (UTC)', 'type' => 'datetime', 'on' => 'edit', 'help' => 'Empty sends it now. At most 30 days ahead.'],
            ],
            deleteEffect: 'The message is hidden from the list. What happened to it is kept: you can restore it from the Deleted tab.',
            restoreEffect: 'The message shows in the list again.',
            nameLink: static fn (array $item, array $params): ?string => '/tenants/' . rawurlencode($params['tenant'] ?? '') . '/messages/' . rawurlencode((string) $item['id']),
            intro: 'Mail %s sent or is sending, one row per recipient. Open a message to see each step of its delivery.',
            scopes: ['write' => Scope::MESSAGES_WRITE, 'delete' => Scope::MESSAGES_DELETE],
            rowActions: static fn (array $item, string $at): array => $item['state'] === 'queued' ? [['key' => 'cancel', 'label' => 'Cancel sending', 'modal' => "$at/cancel", 'danger' => true]] : [],
            createOperation: 'send',
            createLabel: 'Send message',
            filters: [
                ['name' => 'message_state', 'label' => 'State', 'options' => Message::STATE_LABELS],
                ['name' => 'submission_id', 'label' => 'Submission', 'options' => null],
            ],
            editable: $queued,
            deletable: static fn (array $item): bool => !in_array($item['state'], Message::IN_FLIGHT, true),
            // Held by the tenant's daily limit (slice 10): said on the row, the full reason on the message's page.
            nameNote: static fn (array $item): ?string => $item['state'] === 'queued' && str_starts_with((string) ($item['last_error'] ?? ''), SendingPolicy::DAILY_LIMIT_HELD) ? 'Waiting for the daily limit' : null,
            // QA report 21: the dialog names the message by its subject, and to whom it went.
            confirmLabel: static fn (array $item): string => (trim((string) $item['subject']) !== '' ? (string) $item['subject'] : '(no subject)') . '" to "' . ($item['to'] ?? $item['id']),
        );
    }

    public static function webhooks(): ResourceDefinition
    {
        $events = ['*' => 'Every event, also those added later'];
        foreach (WebhookEvents::catalog() as $types) {
            $events += $types;
        }
        $at = static fn (array $params, array $item): string => '/tenants/' . rawurlencode($params['tenant'] ?? '') . '/webhooks/' . rawurlencode((string) $item['id']);
        return new ResourceDefinition(
            operationPrefix: 'webhooks',
            routeBase: '/tenants/{tenant}/webhooks',
            idParam: 'webhook',
            parentParams: ['tenant'],
            singular: 'webhook endpoint',
            plural: 'webhook endpoints',
            title: 'Webhooks',
            nameKey: 'name',
            columns: [
                ['label' => 'Endpoint', 'key' => 'name', 'kind' => 'name'],
                ['label' => 'URL', 'key' => 'url', 'kind' => 'code'],
                ['label' => 'Events', 'key' => 'event_types', 'kind' => 'list'],
                ['label' => 'State', 'key' => 'state', 'kind' => 'state', 'labels' => WebhookEndpoint::STATE_LABELS],
                ['label' => 'Last success', 'key' => 'last_success_at', 'kind' => 'time'],
            ],
            fields: [
                ['name' => 'url', 'label' => 'URL', 'type' => 'text', 'required' => true, 'max' => 2000, 'help' => 'Where Mailkern posts the events, as JSON. https only, to a public address; redirects are not followed.'],
                ['name' => 'description', 'label' => 'Description', 'type' => 'text', 'max' => 255, 'help' => 'What receives the events, for example "Order system". Optional; the URL\'s host is shown when empty.'],
                ['name' => 'event_types', 'label' => 'Events', 'type' => 'checkboxes', 'options' => $events, 'default' => ['*'],
                    'help' => 'Which events are sent to this endpoint. Tick at least one.'],
            ],
            deleteEffect: 'Nothing is sent to it any more: its pending deliveries wait, and events that happen meanwhile are not delivered to it. You can restore it from the Deleted tab; what waited is then sent.',
            restoreEffect: 'It receives events again, and the deliveries that waited are sent now.',
            nameLink: static fn (array $item, array $params): ?string => $item['deleted_at'] === null ? $at($params, $item) : null,
            intro: 'URLs Mailkern posts %s\'s events to, signed with each endpoint\'s secret. The secret is shown once, when an endpoint is created or its secret is rotated.',
            scopes: ['write' => Scope::WEBHOOKS_WRITE, 'delete' => Scope::WEBHOOKS_DELETE],
            rowActions: static fn (array $item, string $at): array => WebhookPages::actions($item, $at),
            createLabel: 'Add endpoint',
            filters: [['name' => 'delivery_state', 'label' => 'State', 'options' => WebhookEndpoint::STATE_LABELS]],
        );
    }

    /**
     * The sections of a tenant, in the sidebar under the tenant's name (work item #719: they were a tab bar across
     * the top of each tenant page before), its dashboard first. Child tenants only for a top-level tenant
     * ($children): a child has none, and its own people are not shown the section.
     *
     * @return list<array{key: string, label: string, href: string}>
     */
    public static function tenantTabs(string $tenantPublicId, bool $children = true): array
    {
        $base = '/tenants/' . rawurlencode($tenantPublicId);
        return [
            ['key' => 'dashboard', 'label' => 'Dashboard', 'href' => $base],
            ['key' => 'api_keys', 'label' => 'API keys', 'href' => "$base/api-keys"],
            ['key' => 'members', 'label' => 'Members', 'href' => "$base/members"],
            ['key' => 'ses_connections', 'label' => 'SES connections', 'href' => "$base/ses-connections"],
            ['key' => 'domains', 'label' => 'Domains', 'href' => "$base/domains"],
            ['key' => 'mail_domains', 'label' => 'Mail domains', 'href' => "$base/mail-domains"],
            ['key' => 'mailboxes', 'label' => 'Mailboxes', 'href' => "$base/mailboxes"],
            ['key' => 'shared_mailboxes', 'label' => 'Shared mailboxes', 'href' => "$base/shared-mailboxes"],
            ['key' => 'import_sources', 'label' => 'Import sources', 'href' => "$base/import-sources"],
            ['key' => 'domain_icons', 'label' => 'Domain icons', 'href' => "$base/domain-icons"],
            ['key' => 'ai_assist', 'label' => 'AI assist', 'href' => "$base/ai-assist"],
            ['key' => 'mail_traces', 'label' => 'Mail traces', 'href' => "$base/mail-traces"],
            ['key' => 'spam', 'label' => 'Spam', 'href' => "$base/spam"],
            ['key' => 'quarantine', 'label' => 'Quarantine', 'href' => "$base/quarantine"],
            ['key' => 'discovery', 'label' => 'eDiscovery', 'href' => "$base/discovery"],
            ['key' => 'messages', 'label' => 'Messages', 'href' => "$base/messages"],
            ['key' => 'smtp', 'label' => 'SMTP', 'href' => "$base/smtp"],
            ['key' => 'suppressions', 'label' => 'Suppressions', 'href' => "$base/suppressions"],
            ['key' => 'webhooks', 'label' => 'Webhooks', 'href' => "$base/webhooks"],
            ['key' => 'usage', 'label' => 'Usage', 'href' => "$base/usage"],
            ...$children ? [['key' => 'child_tenants', 'label' => 'Child tenants', 'href' => "$base/children"]] : [],
            ['key' => 'audit', 'label' => 'Audit log', 'href' => "$base/audit"],
        ];
    }
}
