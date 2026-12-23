<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Logger;
use Mailkern\MailServer\ClientSetup\ClientServers;
use Mailkern\Shared\RateLimit\RateLimiter;
use Mailkern\Tenancy\Actor;

/**
 * The mail server's side of the continuous pull of the linked accounts (work item #1032, slice L2; docs/MAILSERVER.md
 * section 7, openapi/internal.yaml): what mk-mail pulls and serves, the password for its sign-in, and the pause of an
 * account the pull cannot go on with.
 *
 * - The list holds every linked account of a mailbox that is not deleted, of kind user, in a tenant that is not, with
 *   its store ids: active when the account and its mailbox are, else paused (served over the owner's JMAP session,
 *   not pulled). Its quota is the allowance that the copies of all the mailbox's linked accounts share (#1199,
 *   allowance()): mk-mail counts them together, paused ones included. No secret is in it.
 * - The password is opened only for an active account of a live mailbox. The call is not audited, as mk-mail asks at
 *   every sign-in, but each one that hands a secret over is logged at info with the account's public id and nothing
 *   else (#1067), and counted per account and hour in the rate-limit store: at the first read past READS_PER_HOUR in
 *   an hour, a warning names the account and the count. A worker signs in a few times an hour, so a loop over the
 *   account ids with a stolen service token shows. Neither slows nor refuses the call, and a count that cannot be
 *   made (Redis down) is a warning of its own. An account that signs in with Google (#1036) gets an access token in its
 *   place; the refresh token and the client secret never leave the control plane. When Google no longer takes the
 *   sign-in, the account is paused with sign_in_again here (LinkedAccountTokens) and there is nothing to hand out.
 * - A pause by the pull (a refused sign-in, a full copy, ...) pauses an active account with that reason, audited as
 *   mailbox.linked_account_paused by the system, so the person sees why and signs in again or makes room; it is never
 *   a silent stop. A resume (L1's) makes it active again.
 */
final class LinkedAccountPull
{
    public const int MAX_LISTED = 10000;

    /**
     * What the copies of all linked accounts of one mailbox may hold together, 10 GiB (#1199, the owner's number):
     * never more than the mailbox's own quota. The mailbox's own mail is not in it.
     */
    public const int ALLOWANCE_BYTES = 10 * 1024 * 1024 * 1024;

    /** Reads of one account's secret in an hour before a warning (#1067). */
    public const int READS_PER_HOUR = 30;

    /** The reasons the pull pauses an account with. */
    public const array REASONS = ['sign_in_refused', 'certificate_refused', 'tls_unavailable', 'address_refused', 'quota_full', 'ledger_damaged', 'too_many_folders', 'source_unavailable'];

    public function __construct(
        private readonly Connection $db,
        private readonly LinkedAccountRepository $accounts,
        private readonly LinkedAccountService $service,
        private readonly AuditLog $audit,
        private readonly LinkedAccountTokens $tokens,
        private readonly Logger $log,
        private readonly RateLimiter $limiter,
        private readonly Clock $clock,
        /** This installation's own servers, for the accounts on it (#1840); null while it names no client host. */
        private readonly ?ClientServers $servers = null,
    ) {
    }

    /** @return list<array<string, mixed>> the accounts as GET /internal/v1/linked-accounts/pull lists them */
    public function listed(): array
    {
        $rows = $this->db->rows(
            'SELECT l.public_id, t.mail_store_id, m.store_id AS mailbox_store_id, l.store_id, l.address, l.display_name, l.imap_host, l.imap_port, l.smtp_host, l.smtp_port, l.smtp_security, l.username,'
            . ' l.auth, l.history_months, l.state, m.state AS mailbox_state, l.version, m.quota_bytes, m.quota_messages'
            . ' FROM linked_accounts l JOIN mailboxes m ON m.id = l.mailbox_id JOIN tenants t ON t.id = l.tenant_id'
            . " WHERE m.deleted_at IS NULL AND t.deleted_at IS NULL AND m.kind = 'user' AND t.mail_store_id IS NOT NULL AND m.store_id IS NOT NULL"
            . ' ORDER BY l.id LIMIT ' . self::MAX_LISTED,
        );
        return array_map($this->entry(...), $rows);
    }

    /**
     * An account on this installation (#1840) is listed with the servers of now and `here`, so mk-mail follows a
     * changed host or port and keeps its ledger. `here` is left out for every other account. While the installation
     * names no client host there is nothing to connect to: it is listed as paused, and its copy is still served.
     *
     * @param array<string, mixed> $r
     * @return array<string, mixed>
     */
    private function entry(array $r): array
    {
        $here = LinkedServers::isHere($r) ? LinkedServers::ofHere($this->servers) : null;
        $active = $r['state'] === LinkedAccount::ACTIVE && $r['mailbox_state'] === 'active' && ($here === null || $this->servers !== null);
        return [
            'id' => (string) $r['public_id'],
            'tenant_store_id' => (string) $r['mail_store_id'],
            'mailbox_store_id' => (string) $r['mailbox_store_id'],
            'store_id' => (string) $r['store_id'],
            'address' => (string) $r['address'],
            'imap' => $here->imap ?? ['host' => (string) $r['imap_host'], 'port' => (int) $r['imap_port']],
            'smtp' => $here->smtp ?? ['host' => (string) $r['smtp_host'], 'port' => (int) $r['smtp_port'], 'security' => (string) $r['smtp_security']],
            'display_name' => $r['display_name'] === null ? null : (string) $r['display_name'],
            'username' => (string) $r['username'],
            'auth' => (string) $r['auth'],
            'history_months' => $r['history_months'] === null ? null : (int) $r['history_months'],
            'state' => $active ? LinkedAccount::ACTIVE : LinkedAccount::PAUSED,
            'version' => (int) $r['version'],
            'quota' => self::allowance($r['quota_bytes'] === null ? 0 : (int) $r['quota_bytes'], $r['quota_messages'] === null ? 0 : (int) $r['quota_messages']),
        ] + ($here === null ? [] : ['here' => true]);
    }

    /**
     * The room that the copies of all a mailbox's linked accounts share (#1199): ALLOWANCE_BYTES, never more than the
     * mailbox's own quota; its message quota, when it has one. A mailbox without a quota gets the allowance.
     *
     * @return array{bytes: int, messages: int}
     */
    public static function allowance(int $quotaBytes, int $quotaMessages): array
    {
        return [
            'bytes' => $quotaBytes > 0 ? min($quotaBytes, self::ALLOWANCE_BYTES) : self::ALLOWANCE_BYTES,
            'messages' => max($quotaMessages, 0),
        ];
    }

    /**
     * What an active account signs in with, for the pull: its password, or for one that signs in with Google an access
     * token good for at least another minute. 404 not_found for an unknown account; null for one that is paused, whose
     * mailbox is not live, that keeps no password, whose sealed password does not open, or whose sign-in Google has
     * just refused (it is paused with sign_in_again then); and for one whose password no longer works at this
     * installation's own host (#1850: it is paused with sign_in_refused, and the mail server does not try it at
     * itself). 503 google_unavailable when Google cannot be reached: the pull tries again later.
     *
     * @return array{password: string}|array{access_token: string}|null
     */
    public function secret(string $publicId): ?array
    {
        $account = $this->find($publicId);
        if ($account->state !== LinkedAccount::ACTIVE || !$account->credentialsHeld || !$this->live($account)) {
            return null;
        }
        if ($account->isOAuth()) {
            try {
                $token = $this->tokens->accessToken($account);
            } catch (Failure $f) {
                if ($f->status === 409) {
                    return null;
                }
                throw $f;
            }
            $this->handedOver($publicId, 'access_token');
            return ['access_token' => $token];
        }
        $password = $this->service->password($account);
        if ($password === null) {
            return null;
        }
        if (!$this->service->mayTry($account->imap(), $account->smtp(), $account->username, $password)) {
            $this->pause($publicId, 'sign_in_refused');
            return null;
        }
        $this->handedOver($publicId, 'password');
        return ['password' => $password];
    }

    /**
     * Makes a secret handed over visible (#1067): a log line with the account's public id and the kind of secret, never
     * the secret, the address or the login, and the hour's count, with a warning at the first read past READS_PER_HOUR.
     */
    private function handedOver(string $publicId, string $kind): void
    {
        $this->log->info('linked account secret read', ['linked_account' => $publicId, 'kind' => $kind]);
        try {
            $count = $this->limiter->count('linked-secret:' . $publicId, 3600, $this->clock->now()->getTimestamp());
        } catch (\Throwable $e) {
            $this->log->warning('linked account secret reads cannot be counted', ['linked_account' => $publicId, 'error' => $e::class]);
            return;
        }
        if ($count === self::READS_PER_HOUR + 1) {
            $this->log->warning('linked account secret read more often than a pull needs', ['linked_account' => $publicId, 'reads_this_hour' => $count, 'limit' => self::READS_PER_HOUR]);
        }
    }

    /**
     * The pull pauses an account with $reason (one of REASONS). An active one is paused and audited; a paused one stays
     * as it is.
     *
     * @return array{state: string, state_reason: ?string}
     */
    public function pause(string $publicId, string $reason): array
    {
        if (!in_array($reason, self::REASONS, true)) {
            throw Failure::validation([['pointer' => '/reason', 'code' => 'invalid', 'message' => 'Not a reason the pull pauses with.']]);
        }
        $found = $this->find($publicId);
        if ($reason === 'sign_in_refused' && $found->isOAuth() && $found->state === LinkedAccount::ACTIVE) {
            // Gmail refused the access token: a sign-in that has ended at Google is sign_in_again, not sign_in_refused.
            // Asked outside the transaction: it calls Google.
            $this->tokens->refused($found);
        }
        return $this->db->transaction(function () use ($found, $reason): array {
            $account = $this->accounts->lock($found->id) ?? throw Failure::notFound('linked_account');
            if ($account->state === LinkedAccount::ACTIVE) {
                $this->accounts->update($account->id, $account->version, ['state' => LinkedAccount::PAUSED, 'state_reason' => $reason])
                    || throw new \LogicException('The linked account changed under its lock.');
                $this->audit->record(Actor::system(), $account->tenantId, 'mailbox.linked_account_paused', 'mailbox', $account->mailboxPublicId, [
                    'linked_account' => $account->publicId, 'reason' => $reason,
                ]);
                $account = $this->accounts->lock($account->id) ?? throw Failure::notFound('linked_account');
            }
            return ['state' => $account->state, 'state_reason' => $account->stateReason];
        });
    }

    private function find(string $publicId): LinkedAccount
    {
        return $this->accounts->findByPublicId($publicId) ?? throw Failure::notFound('linked_account');
    }

    /** The account's mailbox is not deleted, active, of kind user, in a tenant that is not deleted. */
    private function live(LinkedAccount $account): bool
    {
        return $this->db->value(
            "SELECT m.id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.id = ? AND m.deleted_at IS NULL AND m.state = 'active' AND m.kind = 'user' AND t.deleted_at IS NULL",
            [$account->mailboxId],
        ) !== null;
    }
}
