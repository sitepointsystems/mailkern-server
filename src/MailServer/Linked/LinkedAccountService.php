<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Fields;
use Mailkern\Kernel\Ids;
use Mailkern\MailServer\MailboxRecord;
use Mailkern\MailServer\MailboxRepository;
use Mailkern\MailServer\MailDirectory;
use Mailkern\MailServer\OutboundProbes;
use Mailkern\MailServer\OutboundTry;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Shared\Email;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * The linked accounts of a mailbox (work item #1031, slice L1 of the live linked accounts, docs/MAILSERVER.md section
 * 7): another provider's mailbox, Gmail or any IMAP and SMTP server, that the mailbox is to read and answer from.
 * Create, test, read, list, update, pause, resume and remove, for the tenant's owners only (linked_accounts:read and
 * :write, which members and viewers do not hold and a key holds only when it is named).
 *
 * Creating one names the address (with the display name, the Identity mail from it is sent as), the servers (a preset
 * such as gmail, or the IMAP and SMTP hosts typed by hand, TLS only) and the password (an app password where the
 * provider has them). The mail server logs in to both servers first (LinkedAccountCheck): a refusal is a 422 under its
 * field, and nothing is kept. The password is then sealed into the account (Encryptor, the account's id and the
 * purpose sealed in), never returned, logged or audited, and set to NULL when the mailbox is deleted. The test can be
 * run before saving (check) and again on the saved account (checkSaved), which keeps its outcome. Every test dials a
 * server the owner typed, so each goes through OutboundProbes (#1054): a limit per tenant and per installation, port
 * 993 for IMAP and 465 or 587 for SMTP unless the server says allow_any_port, and one reason for a failure elsewhere.
 *
 * The preset mailkern (#1840) names no servers: they are looked up from the address (LinkedServersLookup). An account
 * whose domain this installation serves keeps no copy of them (LinkedServers::NOT_KEPT), so it follows a changed host
 * or port; one on another installation keeps what was found, until the preset is given again. Nothing found is a 422
 * servers_not_found under /address.
 *
 * mk-mail pulls an active account's mail into its own store mailbox (L2, #1032, LinkedAccountPull), writes the
 * changes made here back, and sends mail from the address through the account's own SMTP server (L3, #1033).
 */
final class LinkedAccountService
{
    public const string PREFIX = 'lnk';
    public const int DEFAULT_HISTORY_MONTHS = 12;
    public const int MAX_HISTORY_MONTHS = 600;
    public const string HISTORY_RANGE = 'How far back the first pull goes, in months: 1 to ' . self::MAX_HISTORY_MONTHS . ', or 0 for all of it.';

    /**
     * How far back an account's pull goes, from what was given (#1155, S4): 1 to MAX_HISTORY_MONTHS months, or 0 for
     * all of it. For a new account, null and "" are no choice made: DEFAULT_HISTORY_MONTHS. (The add screen sent an
     * empty value for no choice, which was taken as all of it.) For an account already linked, null is all of it, as
     * it always was, so an account linked with all of it keeps it until it is changed.
     *
     * @return array{0: bool, 1: ?int} whether it reads, and the months (null: all of it)
     */
    public static function history(mixed $given, bool $new): array
    {
        return match (true) {
            $given === 0 => [true, null],
            $new && ($given === null || $given === '') => [true, self::DEFAULT_HISTORY_MONTHS],
            $given === null => [true, null],
            !is_int($given) || $given < 1 || $given > self::MAX_HISTORY_MONTHS => [false, null],
            default => [true, $given],
        };
    }
    public const int IMAP_PORT = 993;
    public const array SMTP_PORTS = ['tls' => 465, 'starttls' => 587];

    private const string PASSWORD = 'password';
    private const array CREATE_FIELDS = ['address', 'display_name', 'preset', 'username', 'password', 'imap', 'smtp', 'history_months'];
    private const array UPDATE_FIELDS = ['display_name', 'preset', 'username', 'password', 'imap', 'smtp', 'history_months'];

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly LinkedAccountRepository $accounts,
        private readonly MailboxRepository $mailboxes,
        private readonly TenantRepository $tenants,
        private readonly ?LinkedAccountCheck $check,
        private readonly Encryptor $encryptor,
        private readonly AuditLog $audit,
        private readonly OutboundProbes $probes,
        /** The most linked accounts a mailbox may have, the platform's setting (#2240). */
        private readonly LinkedAccountLimit $limit,
        /** The OAuth tokens of the accounts that sign in with Google (#1036); null where Google sign-in is not offered. */
        private readonly ?LinkedAccountTokens $tokens = null,
        /** Removes the mail server's copy of an account's mail (#1033); null without a mail server, where there is none. */
        private readonly ?LinkedAccountRemoval $removal = null,
        /** The servers of the preset mailkern, from the address (#1840). */
        private readonly ?LinkedServersLookup $lookup = null,
    ) {
    }

    /** @return list<array<string, mixed>> the providers a linked account can take by name */
    public function presets(Actor $actor, string $tenantPublicId): array
    {
        $this->tenant($actor, $tenantPublicId, Scope::LINKED_ACCOUNTS_READ);
        return LinkedAccountPresets::toApi();
    }

    /**
     * Test an account before it is saved: the same body as a create. Nothing is kept, whatever the outcome; a refusal
     * is part of the answer, not an error. The test is audited (mailbox.linked_account_tested, never the password).
     *
     * @param array<string, mixed> $input
     */
    public function check(Actor $actor, string $tenantPublicId, string $mailboxPublicId, array $input): LinkedAccountCheckResult
    {
        return $this->checkIn($actor, ...$this->console($actor, $tenantPublicId, $mailboxPublicId, Scope::LINKED_ACCOUNTS_WRITE), input: $input);
    }

    /** @param array<string, mixed> $input */
    public function create(Actor $actor, string $tenantPublicId, string $mailboxPublicId, array $input): LinkedAccount
    {
        return $this->createIn($actor, ...$this->console($actor, $tenantPublicId, $mailboxPublicId, Scope::LINKED_ACCOUNTS_WRITE), input: $input);
    }

    public function get(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $publicId): LinkedAccount
    {
        [, $mailbox] = $this->console($actor, $tenantPublicId, $mailboxPublicId, Scope::LINKED_ACCOUNTS_READ);
        return $this->accounts->find($mailbox->id, $publicId) ?? throw Failure::notFound('linked_account');
    }

    /** @return Page<LinkedAccount> oldest first */
    public function list(Actor $actor, string $tenantPublicId, string $mailboxPublicId, ListQuery $query): Page
    {
        [, $mailbox] = $this->console($actor, $tenantPublicId, $mailboxPublicId, Scope::LINKED_ACCOUNTS_READ);
        return $this->accounts->list($mailbox->id, $query->limit, $query->cursor);
    }

    /**
     * Change the display name, the user name, the password, the servers (a preset, or imap and smtp: either one alone
     * keeps the other) or how far back the first pull goes. A change of the user name, the password or a server is
     * tested first, with the new password or the kept one; a refusal changes nothing. The address is the account's:
     * another address is another linked account.
     *
     * @param array<string, mixed> $input
     */
    public function update(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $publicId, ?int $version, array $input): LinkedAccount
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::LINKED_ACCOUNTS_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        return $this->updateIn($actor, $tenant, $this->mailbox($tenant, $mailboxPublicId), $publicId, $version, $input);
    }

    /** Pause an account: nothing is fetched or sent through it until it is resumed. Already paused changes nothing. */
    public function pause(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $publicId): LinkedAccount
    {
        return $this->change($actor, ...$this->console($actor, $tenantPublicId, $mailboxPublicId, Scope::LINKED_ACCOUNTS_WRITE), publicId: $publicId, decide: self::pausing(...));
    }

    /**
     * Resume a paused account. 409 not_paused when it is not; 409 deleted for a deleted mailbox; 409 no_password when
     * it keeps no password (its mailbox was deleted): give a new one with an update first.
     */
    public function resume(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $publicId): LinkedAccount
    {
        return $this->change($actor, ...$this->console($actor, $tenantPublicId, $mailboxPublicId, Scope::LINKED_ACCOUNTS_WRITE), publicId: $publicId, decide: self::resuming(...));
    }

    /**
     * Test the saved account again with its kept password, and keep the outcome (last_check). A refusal is part of the
     * answer, not an error; 409 no_password when it keeps none.
     */
    public function checkSaved(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $publicId): LinkedAccount
    {
        return $this->checkSavedIn($actor, ...$this->console($actor, $tenantPublicId, $mailboxPublicId, Scope::LINKED_ACCOUNTS_WRITE), publicId: $publicId);
    }

    /**
     * Remove an account, with its sealed password. Nothing changes at the other provider, and the mail copied so far goes
     * into a folder named after the address in the mailbox.
     */
    public function delete(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $publicId): void
    {
        $this->deleteIn($actor, ...$this->console($actor, $tenantPublicId, $mailboxPublicId, Scope::LINKED_ACCOUNTS_WRITE), publicId: $publicId);
    }

    /*
     * The same, for the mailbox's own person (#1060, the webmail over the mailbox's JMAP session): $owner is
     * Actor::mailbox, the mailbox that signed in, and it reaches its own linked accounts only (owned). No tenant scope
     * is asked; the audit names the mailbox as the actor. Every test it makes is counted for the mailbox as well as
     * for the tenant and the installation (OutboundProbes).
     */

    /** @param array<string, mixed> $input */
    public function checkAsOwner(Actor $owner, array $input): LinkedAccountCheckResult
    {
        return $this->checkIn($owner, ...$this->owned($owner), input: $input);
    }

    /** @param array<string, mixed> $input */
    public function createAsOwner(Actor $owner, array $input): LinkedAccount
    {
        return $this->createIn($owner, ...$this->owned($owner), input: $input);
    }

    /**
     * The servers the preset mailkern would use for an address (#1840), before a password is typed; null when none are
     * found. An address of this installation's own domains is answered without a request and is not counted; any other
     * lookup is (OutboundProbes::admitLookup).
     */
    public function lookupAsOwner(Actor $owner, string $address): ?LinkedServers
    {
        [$tenant, $mailbox] = $this->owned($owner);
        $canonical = Email::canonical($address) ?? throw Failure::field('/address', 'format', 'The address is not an e-mail address.');
        $lookup = $this->lookup ?? throw self::noLookup();
        $here = $lookup->here($canonical);
        if ($here !== null) {
            return $here;
        }
        $try = $this->probes->admitLookup($tenant->id, $mailbox->id);
        $found = $lookup->elsewhere($canonical);
        if ($found !== null) {
            $try->succeeded();
        }
        return $found;
    }

    /**
     * The store ids of the owner's mailbox, for asking mk-mail about its linked accounts; null when it has none yet.
     *
     * @return array{tenant: string, mailbox: string}|null
     */
    public function ownerStoreIds(Actor $owner): ?array
    {
        [, $mailbox] = $this->owned($owner);
        return $this->accounts->storeIds($mailbox->id);
    }

    /** @return list<LinkedAccount> every linked account of the owner's mailbox, oldest first */
    public function listAsOwner(Actor $owner): array
    {
        [, $mailbox] = $this->owned($owner);
        $out = [];
        $cursor = null;
        do {
            $page = $this->accounts->list($mailbox->id, 100, $cursor);
            array_push($out, ...$page->items);
            $cursor = $page->nextCursor;
        } while ($cursor !== null);
        return $out;
    }

    /**
     * An update by the owner: the version is the one it has now, as a JMAP update names none.
     *
     * @param array<string, mixed> $input
     */
    public function updateAsOwner(Actor $owner, string $publicId, array $input): LinkedAccount
    {
        [$tenant, $mailbox] = $this->owned($owner);
        $found = $this->accounts->find($mailbox->id, $publicId) ?? throw Failure::notFound('linked_account');
        return $this->updateIn($owner, $tenant, $mailbox, $publicId, $found->version, $input);
    }

    public function pauseAsOwner(Actor $owner, string $publicId): LinkedAccount
    {
        return $this->change($owner, ...$this->owned($owner), publicId: $publicId, decide: self::pausing(...));
    }

    public function resumeAsOwner(Actor $owner, string $publicId): LinkedAccount
    {
        return $this->change($owner, ...$this->owned($owner), publicId: $publicId, decide: self::resuming(...));
    }

    public function checkSavedAsOwner(Actor $owner, string $publicId): LinkedAccount
    {
        return $this->checkSavedIn($owner, ...$this->owned($owner), publicId: $publicId);
    }

    /**
     * Remove an account; $keepMail is the person's choice for the mail copied so far, kept in the audit: true moves it
     * into a folder named after the address in the own mailbox, false deletes it (#1033). 409 over_quota when the own
     * mailbox has no room for it; nothing is changed then.
     */
    public function deleteAsOwner(Actor $owner, string $publicId, bool $keepMail): void
    {
        $this->deleteIn($owner, ...$this->owned($owner), publicId: $publicId, keepMail: $keepMail);
    }

    /** @param array<string, mixed> $input */
    private function checkIn(Actor $actor, Tenant $tenant, MailboxRecord $mailbox, array $input): LinkedAccountCheckResult
    {
        $clean = $this->located($actor, $tenant, $mailbox, self::clean($input, null));
        $result = $this->test($actor, $tenant, $mailbox, $clean['imap'], $clean['smtp'], $clean['username'], (string) $clean['password'], here: $clean['here'], try: $clean['try']);
        $this->auditTest($actor, $tenant, $mailbox, $clean['address'], $clean['imap'], $clean['smtp'], $result);
        return $result;
    }

    /** @param array<string, mixed> $input */
    private function createIn(Actor $actor, Tenant $tenant, MailboxRecord $found, array $input): LinkedAccount
    {
        $clean = self::clean($input, null);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before linking accounts.');
        }
        $this->refuseIfNotLinkable($found, $clean['address']);
        // The servers are looked up and asked outside the transaction: both go over the network.
        $clean = $this->located($actor, $tenant, $found, $clean);
        $result = $this->test($actor, $tenant, $found, $clean['imap'], $clean['smtp'], $clean['username'], (string) $clean['password'], here: $clean['here'], try: $clean['try']);
        if (!$result->ok()) {
            $this->auditTest($actor, $tenant, $found, $clean['address'], $clean['imap'], $clean['smtp'], $result);
        }
        $this->refuseUnlessOk($result, $clean['preset']);
        return $this->db->transaction(function () use ($actor, $tenant, $found, $clean): LinkedAccount {
            $mailbox = $this->mailboxes->lock($found->id) ?? throw Failure::notFound('mailbox');
            $this->refuseIfNotLinkable($mailbox, $clean['address']);
            $publicId = Ids::make(self::PREFIX, $this->clock->now());
            $now = $this->db->now();
            $id = $this->accounts->insert([
                'public_id' => $publicId,
                'tenant_id' => $tenant->id,
                'mailbox_id' => $mailbox->id,
                'store_id' => MailDirectory::storeId(),
                'address' => $clean['address'],
                'display_name' => $clean['display_name'],
                'preset' => $clean['preset'],
                'username' => $clean['username'],
                ...self::serverColumns($clean),
                'auth' => LinkedAccount::AUTH_PASSWORD,
                'password_sealed' => $this->encryptor->encrypt((string) $clean['password'], self::context($publicId, self::PASSWORD)),
                'password_sealed_at' => $now,
                'history_months' => $clean['history_months'],
                'state' => LinkedAccount::ACTIVE,
                'last_checked_at' => $now,
                'last_check_imap' => LinkedAccountCheckResult::OK,
                'last_check_smtp' => LinkedAccountCheckResult::OK,
                'created_at' => $now,
                'created_by_label' => $actor->labelIn($tenant->id),
                'updated_at' => $now,
            ]);
            $this->audit->record($actor, $tenant->id, 'mailbox.linked_account_created', 'mailbox', $mailbox->publicId, [
                'linked_account' => $publicId, 'address' => $clean['address'], 'preset' => $clean['preset'],
                'imap' => self::serverName($clean['imap']), 'smtp' => self::serverName($clean['smtp']),
            ]);
            return $this->accounts->lock($id) ?? throw new \LogicException('The new linked account is not found.');
        });
    }

    /** @param array<string, mixed> $input */
    private function updateIn(Actor $actor, Tenant $tenant, MailboxRecord $mailbox, string $publicId, int $version, array $input): LinkedAccount
    {
        $found = $this->accounts->find($mailbox->id, $publicId) ?? throw Failure::notFound('linked_account');
        $calendar = null;
        if (array_key_exists('calendar', $input)) {
            $calendar = self::calendarWish($input['calendar'], $found);
            unset($input['calendar']);
        }
        if ($found->isOAuth()) {
            // #1036: its login is Google's sign-in, on Gmail's servers; a new sign-in changes it, not an update
            $errors = [];
            foreach (['password', 'username', 'preset', 'imap', 'smtp'] as $field) {
                if (array_key_exists($field, $input)) {
                    $errors[] = ['pointer' => "/$field", 'code' => 'signs_in_with_google', 'message' => 'This account signs in with Google: its login and servers change only by signing in with Google again.'];
                }
            }
            if ($errors !== []) {
                throw Failure::validation($errors);
            }
        }
        $clean = self::clean($input, $found);
        if ($mailbox->isDeleted()) {
            throw Failure::conflict('deleted', 'This mailbox is deleted. Restore it before changing its linked accounts.');
        }
        if ($found->version !== $version) {
            throw Failure::preconditionFailed("The linked account changed since version $version; it is at version {$found->version}. Load it again.");
        }
        $clean = $this->located($actor, $tenant, $mailbox, $clean);
        $connection = $clean['password'] !== null || $clean['username'] !== $found->username || $clean['imap'] !== $found->imap() || $clean['smtp'] !== $found->smtp();
        if ($connection) {
            $password = $clean['password'] ?? $this->password($found)
                ?? throw Failure::field('/password', 'required', 'This linked account keeps no password (its mailbox was deleted): give the password with the change.');
            $result = $this->test($actor, $tenant, $mailbox, $clean['imap'], $clean['smtp'], $clean['username'], $password, here: $clean['here'], try: $clean['try']);
            if (!$result->ok()) {
                $this->auditTest($actor, $tenant, $mailbox, $found->address, $clean['imap'], $clean['smtp'], $result, $found->publicId);
            }
            $this->refuseUnlessOk($result, $clean['preset']);
        } else {
            $clean['try']?->succeeded(); // the lookup found the servers it has already: nothing is left to test
        }
        return $this->db->transaction(function () use ($actor, $tenant, $mailbox, $found, $version, $clean, $connection, $calendar): LinkedAccount {
            $current = $this->accounts->lock($found->id) ?? throw Failure::notFound('linked_account');
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The linked account changed since version $version; it is at version {$current->version}. Load it again.");
            }
            $set = [];
            $detail = [];
            foreach ([
                'display_name' => [$current->displayName, $clean['display_name']],
                'preset' => [$current->preset, $clean['preset']],
                'username' => [$current->username, $clean['username']],
                'imap_host' => [$current->imapHost, $clean['imap']['host']],
                'imap_port' => [$current->imapPort, $clean['imap']['port']],
                'smtp_host' => [$current->smtpHost, $clean['smtp']['host']],
                'smtp_port' => [$current->smtpPort, $clean['smtp']['port']],
                'smtp_security' => [$current->smtpSecurity, $clean['smtp']['security']],
                'history_months' => [$current->historyMonths, $clean['history_months']],
            ] as $column => [$was, $now]) {
                if ($was !== $now) {
                    $set[$column] = $now;
                    $detail[$column] = ['from' => $was, 'to' => $now];
                }
            }
            if ($clean['here'] || $current->here) {
                // #1840: an account on this installation keeps no servers; one that comes here or leaves writes them all
                $set = ($clean['here'] === $current->here ? [] : self::serverColumns($clean)) + array_diff_key($set, LinkedServers::NOT_KEPT);
            }
            if ($clean['password'] !== null) {
                $set['password_sealed'] = $this->encryptor->encrypt($clean['password'], self::context($current->publicId, self::PASSWORD));
                $set['password_sealed_at'] = $this->db->now();
                $detail['password'] = 'changed';
            }
            if ($connection) {
                $set += ['last_checked_at' => $this->db->now(), 'last_check_imap' => LinkedAccountCheckResult::OK, 'last_check_smtp' => LinkedAccountCheckResult::OK];
            }
            $turned = $calendar !== null && $calendar !== $current->calendarEnabled;
            if ($turned) {
                $set += LinkedAccountCalendar::columns($calendar, $current->oauthScopes);
            }
            if ($set === []) {
                return $current;
            }
            $this->accounts->update($current->id, $current->version, $set) || throw new \LogicException('The linked account changed under its lock.');
            if ($detail !== []) {
                $this->audit->record($actor, $tenant->id, 'mailbox.linked_account_updated', 'mailbox', $mailbox->publicId, ['linked_account' => $current->publicId] + $detail);
            }
            $account = $this->accounts->lock($current->id) ?? throw Failure::notFound('linked_account');
            if ($turned) {
                $this->audit->record($actor, $tenant->id, $calendar ? 'mailbox.linked_account_calendar_enabled' : 'mailbox.linked_account_calendar_disabled', 'mailbox', $mailbox->publicId, [
                    'linked_account' => $account->publicId, 'address' => $account->address, 'via' => 'update', 'state' => LinkedAccountCalendar::state($account),
                ]);
            }
            return $account;
        });
    }

    /**
     * The calendar switch of an update (#1418): `{"enabled": true}` or `{"enabled": false}`. Turning it on needs the
     * calendar's scopes from Google: an account that signs in with Google without them, or a Gmail account linked
     * with an app password, is 409 calendar_sign_in_needed (sign in with Google with the calendar: "Add calendar").
     * An account on another provider's servers has no calendar to turn on. Turning it off always works.
     */
    private static function calendarWish(mixed $value, LinkedAccount $account): bool
    {
        if (!is_array($value) || array_keys($value) !== ['enabled'] || !is_bool($value['enabled'])) {
            throw Failure::field('/calendar', 'format', 'calendar is {"enabled": true} or {"enabled": false}: whether the account\'s Google calendars are brought here.');
        }
        $on = $value['enabled'];
        if (!$on || $account->calendarEnabled && GoogleOAuth::grantsCalendar($account->oauthScopes)) {
            return $on;
        }
        if (!$account->isOAuth() && $account->preset !== GoogleOAuth::PRESET) {
            throw Failure::field('/calendar', 'not_offered', LinkedAccountCalendar::WORDS[LinkedAccountCalendar::UNAVAILABLE]);
        }
        if (!$account->isOAuth() || !GoogleOAuth::grantsCalendar($account->oauthScopes)) {
            throw Failure::conflict(LinkedAccountCalendar::SIGN_IN_NEEDED, 'The calendar needs a sign-in with Google that allows it. Sign in with Google again with the calendar ticked (LinkedAccount/signIn with this account\'s id and calendar true).');
        }
        return $on;
    }

    /** @return array{0: array<string, mixed>, 1: string, 2: array<string, mixed>}|null the pause, or nothing when paused already */
    private static function pausing(LinkedAccount $account): ?array
    {
        if ($account->state === LinkedAccount::PAUSED) {
            return null;
        }
        return [['state' => LinkedAccount::PAUSED, 'state_reason' => 'by_person'], 'mailbox.linked_account_paused', []];
    }

    /** @return array{0: array<string, mixed>, 1: string, 2: array<string, mixed>} the resume, or a refusal */
    private static function resuming(LinkedAccount $account, MailboxRecord $mailbox): array
    {
        if ($account->state !== LinkedAccount::PAUSED) {
            throw Failure::conflict('not_paused', "Only a paused linked account can be resumed; this one is {$account->state}.");
        }
        if ($mailbox->isDeleted()) {
            throw Failure::conflict('deleted', 'This mailbox is deleted. Restore it before resuming its linked accounts.');
        }
        if ($account->isOAuth() && ($account->stateReason === LinkedAccount::SIGN_IN_AGAIN || !$account->credentialsHeld)) {
            throw LinkedAccountTokens::signInAgain();
        }
        if (!$account->credentialsHeld) {
            throw Failure::conflict('no_password', 'This linked account keeps no password (its mailbox was deleted). Give the password again with an update, then resume it.');
        }
        return [['state' => LinkedAccount::ACTIVE, 'state_reason' => null], 'mailbox.linked_account_resumed', ['was' => $account->stateReason]];
    }

    private function checkSavedIn(Actor $actor, Tenant $tenant, MailboxRecord $mailbox, string $publicId): LinkedAccount
    {
        $found = $this->accounts->find($mailbox->id, $publicId) ?? throw Failure::notFound('linked_account');
        if ($found->isOAuth()) {
            // #1036: a fresh access token, or 409 sign_in_again when Google no longer takes the sign-in
            $tokens = $this->tokens ?? throw Failure::unavailable('oauth_unavailable', 'Google sign-in is not available on this installation.');
            $result = $this->test($actor, $tenant, $mailbox, $found->imap(), $found->smtp(), $found->username, $tokens->accessToken($found), LinkedAccount::AUTH_OAUTH);
        } else {
            $password = $this->password($found)
                ?? throw Failure::conflict('no_password', 'This linked account keeps no password (its mailbox was deleted). Give the password again with an update.');
            $result = $this->test($actor, $tenant, $mailbox, $found->imap(), $found->smtp(), $found->username, $password, here: $found->here);
        }
        return $this->db->transaction(function () use ($actor, $tenant, $mailbox, $found, $result): LinkedAccount {
            $current = $this->accounts->lock($found->id) ?? throw Failure::notFound('linked_account');
            $this->accounts->update($current->id, $current->version, [
                'last_checked_at' => $this->db->now(), 'last_check_imap' => $result->imap, 'last_check_smtp' => $result->smtp,
            ]) || throw new \LogicException('The linked account changed under its lock.');
            $this->audit->record($actor, $tenant->id, 'mailbox.linked_account_checked', 'mailbox', $mailbox->publicId, ['linked_account' => $current->publicId, 'outcome' => $result->ok() ? LinkedAccountCheckResult::OK : 'failed', 'imap' => $result->imap, 'smtp' => $result->smtp]);
            return $this->accounts->lock($current->id) ?? throw Failure::notFound('linked_account');
        });
    }

    /**
     * The removal. First the mail server moves the copied mail into the own mailbox ($keepMail, and where nobody chose:
     * nothing is lost then) or deletes it; only once it has taken that on does the account go. A refusal changes nothing.
     */
    private function deleteIn(Actor $actor, Tenant $tenant, MailboxRecord $mailbox, string $publicId, ?bool $keepMail = null): void
    {
        $found = $this->accounts->find($mailbox->id, $publicId) ?? throw Failure::notFound('linked_account');
        $removal = $this->removal;
        if ($removal !== null && ($stores = $this->accounts->storeIds($mailbox->id)) !== null) {
            // outside the transaction: it waits for the mail server
            $removal->remove($found, $stores['tenant'], $stores['mailbox'], $keepMail ??= true);
        }
        $this->db->transaction(function () use ($actor, $tenant, $mailbox, $found, $keepMail): void {
            $current = $this->accounts->lock($found->id) ?? throw Failure::notFound('linked_account');
            $this->accounts->delete($current->id);
            $this->audit->record($actor, $tenant->id, 'mailbox.linked_account_removed', 'mailbox', $mailbox->publicId, ['linked_account' => $current->publicId, 'address' => $current->address]
                + ($keepMail === null ? [] : ['keep_mail' => $keepMail]));
        });
    }

    /**
     * The account's password, opened: for the mail server's pull and send (slices L2 and L3) and the tests here, and
     * for nothing else. Null when it keeps none, or when the sealed value does not open.
     */
    public function password(LinkedAccount $account): ?string
    {
        if ($account->isOAuth()) {
            return null; // its login is an access token (LinkedAccountTokens::accessToken)
        }
        $sealed = $this->accounts->sealedPassword($account->id);
        if ($sealed === null) {
            return null;
        }
        try {
            return $this->encryptor->decrypt($sealed, self::context($account->publicId, self::PASSWORD));
        } catch (CryptoException) {
            return null;
        }
    }

    /**
     * The connection test, under the one policy for every call that dials a typed server (OutboundProbes, #1054):
     * counted for the tenant and the installation first (429 probe_limit when either is used up; a preset's servers
     * are not counted), and answered with another port's failures as the one reason check_failed. A mailbox's own call
     * (#1060, $actor a mailbox) is counted for the mailbox before those, presets included.
     *
     * Also for LinkedAccountOAuth (#1036), with $auth oauth and an access token as $secret. $here says that the servers
     * are this installation's own (#1840): nobody typed them, so a failure is told as it is on any port. $try is
     * the call's count when it is counted already, with the lookup of its servers. A test that both servers pass gives
     * its count back (#2221). A wrong login at this installation's own host is answered here, without the mail server
     * (#1850, mayTry).
     *
     * @param array{host: string, port: int} $imap
     * @param array{host: string, port: int, security: string} $smtp
     */
    public function test(Actor $actor, Tenant $tenant, MailboxRecord $mailbox, array $imap, array $smtp, string $username, #[\SensitiveParameter] string $secret, string $auth = LinkedAccount::AUTH_PASSWORD, bool $here = false, ?OutboundTry $try = null): LinkedAccountCheckResult
    {
        $check = $this->check ?? throw self::noCheck();
        $try ??= $this->probes->admit($tenant->id, [
            ['protocol' => OutboundProbes::IMAP, 'host' => $imap['host'], 'port' => $imap['port']],
            ['protocol' => OutboundProbes::SMTP, 'host' => $smtp['host'], 'port' => $smtp['port']],
        ], $mailbox->id, $actor->isMailbox());
        try {
            $result = $auth === LinkedAccount::AUTH_PASSWORD && !$this->mayTry($imap, $smtp, $username, $secret)
                ? new LinkedAccountCheckResult('sign_in_refused', 'sign_in_refused')
                : $check->check($imap, $smtp, $username, $secret, $auth);
        } catch (\RuntimeException) {
            throw Failure::unavailable('mail_server_unavailable', 'The mail server could not be asked to test the account. Try again in a minute.');
        }
        if ($result->ok()) {
            $try->succeeded();
        }
        return $here ? $result : $result->told($imap['port'], $smtp['port']);
    }

    /**
     * Whether the mail server may try this login: not a wrong one at itself (#1850, LinkedServersLookup::mayTry). Also
     * for the pull, before it is handed a kept password.
     *
     * @param array{host: string, port: int} $imap
     * @param array{host: string, port: int, security: string} $smtp
     */
    public function mayTry(array $imap, array $smtp, string $username, #[\SensitiveParameter] string $password): bool
    {
        return $this->lookup === null || $this->lookup->mayTry($imap, $smtp, $username, $password);
    }

    private static function noCheck(): Failure
    {
        return Failure::unavailable('check_unavailable', 'Linked accounts are not available on this installation: it has no mail server.');
    }

    private static function noLookup(): Failure
    {
        return Failure::unavailable('lookup_unavailable', 'Mail servers cannot be looked up from an address on this installation. Give the servers by hand.');
    }

    /**
     * The fields with their servers (#1840): the preset mailkern's are looked up from the address here, any other's are
     * there already. A lookup on the network is counted first, as the one try that it and its test are.
     *
     * @param array{address: string, display_name: ?string, preset: ?string, username: string, password: ?string, imap: ?array{host: string, port: int}, smtp: ?array{host: string, port: int, security: string}, history_months: ?int, lookup: bool, here: bool} $clean
     * @return array{address: string, display_name: ?string, preset: ?string, username: string, password: ?string, imap: array{host: string, port: int}, smtp: array{host: string, port: int, security: string}, history_months: ?int, lookup: bool, here: bool, try: ?OutboundTry}
     */
    private function located(Actor $actor, Tenant $tenant, MailboxRecord $mailbox, array $clean): array
    {
        if (!$clean['lookup']) {
            if ($clean['imap'] === null || $clean['smtp'] === null) {
                throw new \LogicException('A linked account without servers.');
            }
            return ['try' => null] + $clean;
        }
        if ($this->check === null) {
            throw self::noCheck();
        }
        $lookup = $this->lookup ?? throw self::noLookup();
        $found = $lookup->here($clean['address']);
        $try = null;
        if ($found === null) {
            $try = $this->probes->admit($tenant->id, [], $mailbox->id, $actor->isMailbox());
            $found = $lookup->elsewhere($clean['address'])
                ?? throw Failure::field('/address', 'servers_not_found', 'No mail servers were found for ' . Email::domain($clean['address']) . '. Check the address, or choose another provider and give its servers by hand.');
        }
        return ['imap' => $found->imap, 'smtp' => $found->smtp, 'here' => $found->here(), 'try' => $try] + $clean;
    }

    /**
     * The row's server columns: none are kept for an account on this installation (#1840, LinkedServers).
     *
     * @param array{imap: array{host: string, port: int}, smtp: array{host: string, port: int, security: string}, here: bool, ...} $clean
     * @return array<string, int|string>
     */
    private static function serverColumns(array $clean): array
    {
        return $clean['here'] ? LinkedServers::NOT_KEPT : [
            'imap_host' => $clean['imap']['host'],
            'imap_port' => $clean['imap']['port'],
            'smtp_host' => $clean['smtp']['host'],
            'smtp_port' => $clean['smtp']['port'],
            'smtp_security' => $clean['smtp']['security'],
        ];
    }

    /**
     * mailbox.linked_account_tested: a test that kept nothing (a check before saving, a refused create or update),
     * with the servers dialled and the outcome as it was told, so every connection a tenant had made is in its audit.
     *
     * @param array{host: string, port: int} $imap
     * @param array{host: string, port: int, security: string} $smtp
     */
    public function auditTest(Actor $actor, Tenant $tenant, MailboxRecord $mailbox, string $address, array $imap, array $smtp, LinkedAccountCheckResult $result, ?string $linkedAccount = null): void
    {
        $this->audit->record($actor, $tenant->id, 'mailbox.linked_account_tested', 'mailbox', $mailbox->publicId, ($linkedAccount === null ? [] : ['linked_account' => $linkedAccount]) + [
            'address' => $address, 'imap' => self::serverName($imap), 'smtp' => self::serverName($smtp),
            'outcome' => $result->ok() ? LinkedAccountCheckResult::OK : 'failed', 'imap_outcome' => $result->imap, 'smtp_outcome' => $result->smtp,
        ]);
    }

    /**
     * A test that did not pass, as an error: a refusal is a 422 under its field (the password for a refused login; the
     * preset, or the server's host or port, for the rest), a server that could not be reached a 503 server_unreachable.
     */
    private function refuseUnlessOk(LinkedAccountCheckResult $result, ?string $preset): void
    {
        if ($result->ok()) {
            return;
        }
        $errors = [];
        foreach (['imap' => $result->imap, 'smtp' => $result->smtp] as $server => $outcome) {
            if (!in_array($outcome, LinkedAccountCheckResult::REASONS, true)) {
                continue;
            }
            $pointer = match (true) {
                $outcome === 'sign_in_refused' => '/password',
                $preset !== null => '/preset',
                $outcome === 'address_refused' => "/$server/host",
                default => "/$server/port",
            };
            $errors[$pointer . ':' . $outcome] = ['pointer' => $pointer, 'code' => $outcome, 'message' => LinkedAccountCheckResult::part($outcome, strtoupper($server))['message']];
        }
        if ($errors !== []) {
            throw Failure::validation(array_values($errors));
        }
        $which = $result->imap === LinkedAccountCheckResult::UNREACHABLE ? ($result->smtp === LinkedAccountCheckResult::UNREACHABLE ? 'Neither the IMAP nor the SMTP server' : 'The IMAP server') : 'The SMTP server';
        throw Failure::unavailable('server_unreachable', "$which could not be reached from the mail server. Check the host and the port, or try again in a minute.");
    }

    /**
     * The body of a create or a test ($current null), or of an update: every field that is wrong is named at once. An
     * update answers the account as it is to be, with password null when it is not changed. With `lookup` its servers
     * are still to be found (located); `here` says that they are this installation's.
     *
     * @param array<string, mixed> $input
     * @return array{address: string, display_name: ?string, preset: ?string, username: string, password: ?string, imap: ?array{host: string, port: int}, smtp: ?array{host: string, port: int, security: string}, history_months: ?int, lookup: bool, here: bool}
     */
    private static function clean(array $input, ?LinkedAccount $current): array
    {
        $fields = (new Fields($input))->only($current === null ? self::CREATE_FIELDS : self::UPDATE_FIELDS);
        $address = $current?->address;
        if ($current === null) {
            $fields->email('address', 'The address', true);
            $address = $fields->value('address');
        }
        $displayName = $current?->displayName;
        if (array_key_exists('display_name', $input)) {
            $displayName = null;
            if ($input['display_name'] !== null) {
                $fields->text('display_name', 'The display name', 0, 256, false);
                $displayName = $fields->value('display_name');
                $displayName = $displayName === '' ? null : $displayName;
            }
        }
        $preset = $current?->preset;
        $presetGiven = array_key_exists('preset', $input) && $input['preset'] !== null;
        if ($presetGiven) {
            $fields->enum('preset', 'The preset', LinkedAccountPresets::ids(), false);
            $preset = $fields->value('preset');
        } elseif (array_key_exists('preset', $input)) {
            $preset = null;
        }
        $imap = $current?->imap();
        $smtp = $current?->smtp();
        foreach (['imap', 'smtp'] as $server) {
            if ($presetGiven && array_key_exists($server, $input)) {
                $fields->error($server, 'not_allowed', "With a preset the servers are the preset's: leave out $server, or leave out the preset and give both servers.");
            }
        }
        $lookup = $presetGiven && $preset === LinkedAccountPresets::MAILKERN;
        if ($lookup) {
            $imap = $smtp = null; // #1840: found from the address, once every field is right
        } elseif ($presetGiven && is_string($preset) && isset(LinkedAccountPresets::ALL[$preset])) {
            $imap = LinkedAccountPresets::ALL[$preset]['imap'];
            $smtp = LinkedAccountPresets::ALL[$preset]['smtp'];
        } elseif (!$presetGiven) {
            if (array_key_exists('imap', $input)) {
                $imap = self::server($fields, 'imap', $input['imap']);
                $preset = null;
            } elseif ($current === null) {
                $fields->error('imap', 'required', 'The IMAP server is required (host, and port 993 unless given), or a preset.');
            }
            if (array_key_exists('smtp', $input)) {
                $smtp = self::server($fields, 'smtp', $input['smtp']);
                $preset = null;
            } elseif ($current === null) {
                $fields->error('smtp', 'required', 'The SMTP server is required (host, security tls or starttls, and port), or a preset.');
            }
        }
        $username = $current?->username;
        if (array_key_exists('username', $input) && $input['username'] !== null) {
            $u = $input['username'];
            if (!is_string($u) || $u === '') {
                $fields->error('username', 'type', 'The user name is text, usually the address of the linked mailbox.');
            } elseif (strlen($u) > 254 || preg_match('/[\x00-\x20\x7F"<>]/', $u) === 1) {
                $fields->error('username', 'format', 'The user name can be at most 254 bytes, without spaces, quotes, angle brackets or control characters.');
            } else {
                $username = $u;
            }
        } elseif ($current === null || array_key_exists('username', $input)) {
            $username = is_string($address) ? $address : $current?->address; // the address, unless a user name is given
        }
        $password = null;
        if (array_key_exists('password', $input)) {
            $p = $input['password'];
            if (!is_string($p) || $p === '') {
                $fields->error('password', $p === null ? 'required' : 'type', 'The password is text: an app password where the provider has them.');
            } elseif (strlen($p) > 1024) {
                $fields->error('password', 'max_length', 'The password can be at most 1024 bytes.');
            } elseif (preg_match('/[\r\n\x00]/', $p) === 1) {
                $fields->error('password', 'format', 'The password cannot contain line breaks.');
            } else {
                $password = $p;
            }
        } elseif ($current === null) {
            $fields->error('password', 'required', 'The password is required: an app password where the provider has them (Gmail, iCloud and Fastmail need one).');
        }
        $history = $current === null ? self::DEFAULT_HISTORY_MONTHS : $current->historyMonths;
        if (array_key_exists('history_months', $input)) {
            [$reads, $h] = self::history($input['history_months'], $current === null);
            if (!$reads) {
                $fields->error('history_months', 'range', self::HISTORY_RANGE);
            } else {
                $history = $h;
            }
        }
        $fields->done();
        /** @var ?array{host: string, port: int} $imap */
        /** @var ?array{host: string, port: int, security: string} $smtp */
        return [
            'address' => (string) $address,
            'display_name' => $displayName,
            'preset' => $preset,
            'username' => (string) $username,
            'password' => $password,
            'imap' => $imap,
            'smtp' => $smtp,
            'history_months' => $history,
            'lookup' => $lookup,
            'here' => !$lookup && $current !== null && $current->here && $preset === LinkedAccountPresets::MAILKERN,
        ];
    }

    /**
     * One server object: host (a domain name, not an address: the certificate is checked against it), port, and for
     * SMTP the security (tls, the default, or starttls; the port follows it unless given).
     *
     * @return array{host: string, port: int}|array{host: string, port: int, security: string}|null
     */
    private static function server(Fields $fields, string $name, mixed $value): ?array
    {
        $label = strtoupper($name);
        if (!is_array($value) || array_is_list($value) && $value !== []) {
            $fields->error($name, 'type', "The $label server is an object: its host" . ($name === 'smtp' ? ', security' : '') . ' and port.');
            return null;
        }
        $known = $name === 'smtp' ? ['host', 'port', 'security', OutboundProbes::ANY_PORT] : ['host', 'port', OutboundProbes::ANY_PORT];
        foreach (array_keys($value) as $key) {
            if (!in_array($key, $known, true)) {
                $fields->error("$name/$key", 'unknown_field', "There is no field \"$key\" in $name.");
            }
        }
        $ok = true;
        $host = $value['host'] ?? null;
        if (!is_string($host) || $host === '') {
            $fields->error("$name/host", $host === null ? 'required' : 'type', "The host is required: the $label server's name, such as " . ($name === 'imap' ? 'imap' : 'smtp') . '.example.com.');
            $ok = false;
        } else {
            $host = strtolower(trim($host));
            if (strlen($host) > 253 || preg_match('/^(?!-)[a-z0-9-]{1,63}(?<!-)(\.(?!-)[a-z0-9-]{1,63}(?<!-))*$/', $host) !== 1 || preg_match('/[a-z]/', $host) !== 1 || filter_var($host, FILTER_VALIDATE_IP) !== false) {
                $fields->error("$name/host", 'format', 'The host must be a domain name, such as ' . ($name === 'imap' ? 'imap' : 'smtp') . '.example.com (not an address: the certificate is checked against the name).');
                $ok = false;
            }
        }
        $security = 'tls';
        if ($name === 'smtp' && array_key_exists('security', $value)) {
            if (!in_array($value['security'], ['tls', 'starttls'], true)) {
                $fields->error('smtp/security', 'enum', 'The security is tls (TLS from the first byte, usually port 465) or starttls (usually port 587). There is no clear text way.');
                $ok = false;
            } else {
                $security = $value['security'];
            }
        }
        $port = $value['port'] ?? ($name === 'imap' ? self::IMAP_PORT : self::SMTP_PORTS[$security]);
        if (!is_int($port)) {
            $fields->error("$name/port", 'type', 'The port is a number from 1 to 65535.');
            $ok = false;
        } elseif ($port < 1 || $port > 65535) {
            $fields->error("$name/port", 'range', 'The port is a number from 1 to 65535.');
            $ok = false;
        }
        $anyPort = $value[OutboundProbes::ANY_PORT] ?? false;
        if (!is_bool($anyPort)) {
            $fields->error("$name/" . OutboundProbes::ANY_PORT, 'type', OutboundProbes::ANY_PORT . ' is true or false.');
            $ok = false;
        } elseif (is_int($port) && $port >= 1 && $port <= 65535 && !$anyPort && !OutboundProbes::usualPort($name, $port)) {
            // #1054: another port is taken only when asked for, so a scripted scan has to ask (OutboundProbes)
            $fields->error("$name/port", 'port_not_usual', OutboundProbes::portMessage($name, $port));
            $ok = false;
        }
        if (!$ok) {
            return null;
        }
        /** @var string $host */
        /** @var int $port */
        return $name === 'smtp' ? ['host' => $host, 'port' => $port, 'security' => $security] : ['host' => $host, 'port' => $port];
    }

    /** "<host>:<port>", as the audit names a server. @param array{host: string, port: int} $server */
    private static function serverName(array $server): string
    {
        return $server['host'] . ':' . $server['port'];
    }

    /** The mailbox, its row locked for the rest of the transaction (LinkedAccountOAuth, #1036, as createIn does). */
    public function lockedMailbox(int $id): MailboxRecord
    {
        $mailbox = $this->mailboxes->lock($id) ?? throw Failure::notFound('mailbox');
        assert($mailbox instanceof MailboxRecord);
        return $mailbox;
    }

    /** Also for LinkedAccountOAuth (#1036), before a sign-in starts and again before its account is made. */
    public function refuseIfNotLinkable(MailboxRecord $mailbox, string $address): void
    {
        if ($mailbox->isDeleted()) {
            throw Failure::conflict('deleted', 'This mailbox is deleted. Restore it before linking accounts to it.');
        }
        if ($address === strtolower($mailbox->address) || in_array($address, array_map('strtolower', $mailbox->aliases), true)) {
            throw Failure::field('/address', 'own_address', 'This is the mailbox\'s own address. A linked account is another provider\'s mailbox.');
        }
        if ($this->accounts->addressTaken($mailbox->id, $address)) {
            throw Failure::conflict('already_linked', "$address is linked to this mailbox already.");
        }
        $max = $this->limit->perMailbox();
        if ($max !== null && $this->accounts->countFor($mailbox->id) >= $max) {
            throw Failure::conflict('limit_reached', 'A mailbox can have at most ' . $max . ' linked ' . ($max === 1 ? 'account' : 'accounts') . '. Remove one first.');
        }
    }

    /** The most linked accounts a mailbox may have now; null for no limit (#2240). */
    public function maxPerMailbox(): ?int
    {
        return $this->limit->perMailbox();
    }

    /**
     * Change one account under its lock. $decide returns null for "nothing to do", or [the columns to set, the audit
     * action, its detail].
     *
     * @param \Closure(LinkedAccount, MailboxRecord): (array{0: array<string, mixed>, 1: string, 2: array<string, mixed>}|null) $decide
     */
    private function change(Actor $actor, Tenant $tenant, MailboxRecord $mailbox, string $publicId, \Closure $decide): LinkedAccount
    {
        $found = $this->accounts->find($mailbox->id, $publicId) ?? throw Failure::notFound('linked_account');
        return $this->db->transaction(function () use ($actor, $tenant, $mailbox, $found, $decide): LinkedAccount {
            $account = $this->accounts->lock($found->id) ?? throw Failure::notFound('linked_account');
            $decision = $decide($account, $mailbox);
            if ($decision === null) {
                return $account;
            }
            [$set, $action, $detail] = $decision;
            $this->accounts->update($account->id, $account->version, $set) || throw new \LogicException('The linked account changed under its lock.');
            $this->audit->record($actor, $tenant->id, $action, 'mailbox', $mailbox->publicId, ['linked_account' => $account->publicId] + $detail);
            return $this->accounts->lock($account->id) ?? throw Failure::notFound('linked_account');
        });
    }

    /** What is sealed into the password (and an OAuth account's tokens, #1036): the account and the purpose, so it opens nowhere else. */
    public static function context(string $publicId, string $purpose): string
    {
        return "linked_account:$publicId:$purpose";
    }

    /** The mailbox in the path, of the tenant, that logs in (not a shared one); deleted ones included. */
    private function mailbox(Tenant $tenant, string $mailboxPublicId): MailboxRecord
    {
        return $this->mailboxes->find($mailboxPublicId, $tenant->id) ?? throw Failure::notFound('mailbox');
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }

    /**
     * A console call's tenant (with the scope) and the mailbox in its path.
     *
     * @return array{0: Tenant, 1: MailboxRecord}
     */
    private function console(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $scope): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, $scope);
        return [$tenant, $this->mailbox($tenant, $mailboxPublicId)];
    }

    /**
     * The mailbox's own person (#1060): $owner must be Actor::mailbox, and it reaches its own mailbox only, a mailbox
     * of kind user (a shared one never signs in, and MailboxRepository finds none) that is not deleted, in a tenant
     * that is not. Anything else is 403 forbidden, before anything is read or dialled.
     *
     * Also for LinkedAccountOAuth (#1036).
     *
     * @return array{0: Tenant, 1: MailboxRecord}
     */
    public function owned(Actor $owner): array
    {
        if (!$owner->isMailbox() || $owner->id === null || $owner->tenantId === null) {
            throw Failure::forbidden('not_the_mailbox', 'Only the person signed in to a mailbox links accounts to it this way.');
        }
        $tenant = $this->tenants->byId($owner->tenantId);
        $mailbox = $this->mailboxes->find($owner->publicId, $owner->tenantId);
        if ($tenant === null || $tenant->isInactive() || $mailbox === null || $mailbox->id !== $owner->id || $mailbox->isDeleted()) {
            throw Failure::forbidden('may_not_link', 'This mailbox may not link accounts.');
        }
        return [$tenant, $mailbox];
    }
}
