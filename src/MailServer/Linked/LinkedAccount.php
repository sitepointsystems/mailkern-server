<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Kernel\Time;
use Mailkern\MailServer\ClientSetup\ClientServers;

/**
 * A linked account as the resource shows it (work item #1031): another provider's mailbox a mailbox reads and answers
 * from, its servers, its Identity (the address and the name mail is sent as), its state and its last connection test.
 * Never the sealed password, and never its store id: credentials_held only says whether a password is kept.
 *
 * An account whose auth is oauth (#1036) signs in with Google, through the person's own OAuth client:
 * - Its refresh token is kept where a password would be, so credentials_held says whether one is kept.
 * - oauth names the client by its id only. The client secret is sealed and never shown.
 * - When Google no longer takes the refresh token, the account is paused with state_reason sign_in_again until the
 *   person signs in again.
 */
final readonly class LinkedAccount
{
    public const string ACTIVE = 'active';
    public const string PAUSED = 'paused';

    public const string AUTH_PASSWORD = 'password';
    public const string AUTH_OAUTH = 'oauth';

    /** The state_reason of an OAuth account whose sign-in Google no longer takes (#1036). */
    public const string SIGN_IN_AGAIN = 'sign_in_again';

    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public int $mailboxId,
        public string $mailboxPublicId,
        public string $address,
        public ?string $displayName,
        public ?string $preset,
        public string $username,
        public string $imapHost,
        public int $imapPort,
        public string $smtpHost,
        public int $smtpPort,
        public string $smtpSecurity,
        public string $auth,
        public bool $credentialsHeld,
        public ?int $historyMonths,
        public string $state,
        public ?string $stateReason,
        public ?string $lastCheckedAt,
        public ?string $lastCheckImap,
        public ?string $lastCheckSmtp,
        public int $version,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
        /** The store mailbox its copy of the mail is kept in (#1032); never in the console's resource. */
        public string $storeId = '',
        public ?string $oauthClientId = null,
        /** What Google granted at the last sign-in, space separated (#1418); null for a password account or one from before. */
        public ?string $oauthScopes = null,
        /** Whether the person wants the account's Google calendars here (#1418; LinkedAccountCalendar). */
        public bool $calendarEnabled = false,
        public ?string $calendarState = null,
        public ?string $calendarStateReason = null,
        /** An account on this installation itself (#1840): its servers are the installation's of now, not kept in the row. */
        public bool $here = false,
    ) {
    }

    /**
     * The JMAP account the mail is served in on the owner's session (#1032): mk-mail's accountId of the store
     * mailbox, "m" and the store id without hyphens. Null without a store id.
     */
    public function mailAccountId(): ?string
    {
        return preg_match('/^[0-9a-f-]{36}$/', $this->storeId) === 1 ? 'm' . str_replace('-', '', $this->storeId) : null;
    }

    /**
     * @param array<string, mixed> $row
     * @param ?ClientServers $servers this installation's own servers, for an account on it (#1840)
     */
    public static function fromRow(array $row, ?ClientServers $servers = null): self
    {
        $here = LinkedServers::isHere($row);
        if ($here) {
            $now = LinkedServers::ofHere($servers);
            $row = ['imap_host' => $now->imap['host'], 'imap_port' => $now->imap['port'], 'smtp_host' => $now->smtp['host'], 'smtp_port' => $now->smtp['port'], 'smtp_security' => $now->smtp['security']] + $row;
        }
        $optional = static fn (string $k): ?string => $row[$k] === null ? null : (string) $row[$k];
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (int) $row['mailbox_id'],
            (string) $row['mailbox_public_id'],
            (string) $row['address'],
            $optional('display_name'),
            $optional('preset'),
            (string) $row['username'],
            (string) $row['imap_host'],
            (int) $row['imap_port'],
            (string) $row['smtp_host'],
            (int) $row['smtp_port'],
            (string) $row['smtp_security'],
            (string) $row['auth'],
            (bool) $row['credentials_held'],
            $row['history_months'] === null ? null : (int) $row['history_months'],
            (string) $row['state'],
            $optional('state_reason'),
            $optional('last_checked_at'),
            $optional('last_check_imap'),
            $optional('last_check_smtp'),
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            (string) ($row['store_id'] ?? ''),
            $optional('oauth_client_id'),
            array_key_exists('oauth_scopes', $row) ? $optional('oauth_scopes') : null,
            (bool) ($row['calendar_enabled'] ?? false),
            array_key_exists('calendar_state', $row) ? $optional('calendar_state') : null,
            array_key_exists('calendar_state_reason', $row) ? $optional('calendar_state_reason') : null,
            $here,
        );
    }

    /** @return array{host: string, port: int} */
    public function imap(): array
    {
        return ['host' => $this->imapHost, 'port' => $this->imapPort];
    }

    /** @return array{host: string, port: int, security: string} */
    public function smtp(): array
    {
        return ['host' => $this->smtpHost, 'port' => $this->smtpPort, 'security' => $this->smtpSecurity];
    }

    public function isOAuth(): bool
    {
        return $this->auth === self::AUTH_OAUTH;
    }

    /** @return array{provider: string, client_id: string}|null the OAuth client an oauth account signs in with */
    public function oauth(): ?array
    {
        return $this->isOAuth() && $this->oauthClientId !== null ? ['provider' => GoogleOAuth::PROVIDER, 'client_id' => $this->oauthClientId] : null;
    }

    /** @return array<string, mixed> */
    public function toApi(): array
    {
        $checked = $this->lastCheckedAt !== null && $this->lastCheckImap !== null && $this->lastCheckSmtp !== null
            && LinkedAccountCheckResult::known($this->lastCheckImap) && LinkedAccountCheckResult::known($this->lastCheckSmtp);
        return [
            'id' => $this->publicId,
            'object' => 'linked_account',
            'mailbox_id' => $this->mailboxPublicId,
            'address' => $this->address,
            'display_name' => $this->displayName,
            'identity' => ['email' => $this->address, 'name' => $this->displayName ?? ''],
            'preset' => $this->preset,
            'username' => $this->username,
            'imap' => $this->imap(),
            'smtp' => $this->smtp(),
            'auth' => $this->auth,
            'oauth' => $this->oauth(),
            'credentials_held' => $this->credentialsHeld,
            'history_months' => $this->historyMonths,
            'state' => $this->state,
            'state_reason' => $this->stateReason,
            'calendar' => LinkedAccountCalendar::of($this),
            'last_check' => $checked ? [
                'at' => Time::api($this->lastCheckedAt),
                'ok' => $this->lastCheckImap === LinkedAccountCheckResult::OK && $this->lastCheckSmtp === LinkedAccountCheckResult::OK,
                'imap' => LinkedAccountCheckResult::part((string) $this->lastCheckImap, 'IMAP'),
                'smtp' => LinkedAccountCheckResult::part((string) $this->lastCheckSmtp, 'SMTP'),
            ] : null,
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
        ];
    }
}
