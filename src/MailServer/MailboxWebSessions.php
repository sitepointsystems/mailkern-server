<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Time;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\TenantRepository;

/**
 * A mailbox owner's browser sessions for the web client (work item #687; docs/MAILSERVER.md section 7, "Browser
 * sign-in"). mk-mail serves the sign-in and the account page on the mail host and asks this class through the
 * internal API; the browser keeps the token in an HttpOnly cookie there.
 *
 * - **Sign-in** takes the mailbox's own password, never an app password (an app password given to one device must
 *   not reach the page where the password is changed), and needs JMAP allowed for the mailbox, the tenant active and
 *   the mailbox not paused: what a JMAP login needs. The token is 32 bytes from the CSPRNG, made here at every
 *   sign-in (never taken from the client, so a session cannot be fixed in advance). Only its SHA-256 is stored.
 * - **A session ends** after 12 hours without use, 14 days after the sign-in, at sign-out, when the mailbox's password
 *   changes (by its owner: every other session; by a tenant member or an operator: all of them), and with the
 *   mailbox. A paused mailbox or a suspended tenant keeps its sessions but each check is refused until it is active.
 * - At most 20 sessions a mailbox: a 21st sign-in ends the oldest.
 * - Nothing here logs or audits a password or a token. Sign-in, password change and app passwords are in the tenant's
 *   audit trail, by the mailbox's address.
 */
final class MailboxWebSessions
{
    public const string PREFIX = 'wss';
    public const string TOKEN_PATTERN = '/^mks_[0-9a-f]{64}$/';
    public const int IDLE_SECONDS = 12 * 3600;
    public const int MAX_SECONDS = 14 * 86400;
    public const int MAX_PER_MAILBOX = 20;
    /** last_seen_at is written at most this often per session: mk-mail checks a session at most once a minute anyway */
    private const int TOUCH_SECONDS = 300;

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly MailDirectory $directory,
        private readonly MailboxRepository $mailboxes,
        private readonly TenantRepository $tenants,
        private readonly MailboxAppPasswordService $appPasswords,
        private readonly AuditLog $audit,
    ) {
    }

    /**
     * Sign a mailbox in with its own password. The token is in this answer only.
     *
     * @return array{token: string, session: array{id: string, expires_at: string, idle_seconds: int}, mailbox: Mailbox}
     */
    public function signIn(#[\SensitiveParameter] string $username, #[\SensitiveParameter] string $password): array
    {
        $mailbox = $this->directory->authenticate($username, $password, 'jmap', false);
        $token = 'mks_' . bin2hex(random_bytes(32));
        $now = $this->clock->now();
        $publicId = Ids::make(self::PREFIX, $now);
        $expires = $now->modify('+' . self::MAX_SECONDS . ' seconds');
        $this->db->transaction(function () use ($mailbox, $token, $now, $publicId, $expires): void {
            $this->db->execute('DELETE FROM mailbox_web_sessions WHERE mailbox_id = ? AND (expires_at <= ? OR last_seen_at <= ?)', [
                $mailbox->id, $this->db->format($now), $this->db->format($now->modify('-' . self::IDLE_SECONDS . ' seconds')),
            ]);
            $ids = array_map('intval', $this->db->column('SELECT id FROM mailbox_web_sessions WHERE mailbox_id = ? ORDER BY id DESC FOR UPDATE', [$mailbox->id]));
            foreach (array_slice($ids, self::MAX_PER_MAILBOX - 1) as $old) {
                $this->db->execute('DELETE FROM mailbox_web_sessions WHERE id = ?', [$old]);
            }
            $this->db->insert('mailbox_web_sessions', [
                'public_id' => $publicId, 'tenant_id' => $mailbox->tenantId, 'mailbox_id' => $mailbox->id,
                'token_hash' => hash('sha256', $token), 'created_at' => $this->db->format($now),
                'last_seen_at' => $this->db->format($now), 'expires_at' => $this->db->format($expires),
            ]);
            $this->audit->record(self::owner($mailbox), $mailbox->tenantId, 'mailbox.web_signed_in', 'mailbox', $mailbox->publicId, ['session' => $publicId]);
        });
        return ['token' => $token, 'session' => $this->sessionAnswer($publicId, $expires), 'mailbox' => $mailbox];
    }

    /**
     * The live session of a token and its mailbox. 401 when there is none (unknown, ended, or its mailbox deleted);
     * 403 with the login's codes while the mailbox may not log in now.
     *
     * @return array{session: array{id: string, expires_at: string, idle_seconds: int}, mailbox: Mailbox, row_id: int}
     */
    public function check(#[\SensitiveParameter] string $token): array
    {
        $now = $this->clock->now();
        $row = preg_match(self::TOKEN_PATTERN, $token) === 1 ? $this->db->row(
            'SELECT id, public_id, mailbox_id, last_seen_at, expires_at FROM mailbox_web_sessions WHERE token_hash = ? AND expires_at > ? AND last_seen_at > ?',
            [hash('sha256', $token), $this->db->format($now), $this->db->format($now->modify('-' . self::IDLE_SECONDS . ' seconds'))],
        ) : null;
        if ($row === null) {
            throw Failure::unauthenticated('Sign in again.');
        }
        $mailbox = $this->directory->mailboxById((int) $row['mailbox_id']);
        if ($mailbox === null) {
            $this->db->execute('DELETE FROM mailbox_web_sessions WHERE id = ?', [(int) $row['id']]);
            throw Failure::unauthenticated('Sign in again.');
        }
        if (!$mailbox->tenantActive) {
            throw Failure::forbidden('tenant_suspended', 'The tenant of this mailbox is suspended.');
        }
        if ($mailbox->state !== 'active') {
            throw Failure::forbidden('mailbox_paused', 'This mailbox is paused.');
        }
        if (!in_array('jmap', $mailbox->protocols, true)) {
            throw Failure::forbidden('protocol_not_allowed', 'This mailbox may not use jmap.');
        }
        $utc = new \DateTimeZone('UTC');
        if (new \DateTimeImmutable((string) $row['last_seen_at'], $utc) <= $now->modify('-' . self::TOUCH_SECONDS . ' seconds')) {
            $this->db->execute('UPDATE mailbox_web_sessions SET last_seen_at = ? WHERE id = ?', [$this->db->format($now), (int) $row['id']]);
        }
        return [
            'session' => $this->sessionAnswer((string) $row['public_id'], new \DateTimeImmutable((string) $row['expires_at'], $utc)),
            'mailbox' => $mailbox,
            'row_id' => (int) $row['id'],
        ];
    }

    /** End the token's session, if there is one: signing out twice is no error. */
    public function signOut(#[\SensitiveParameter] string $token): void
    {
        if (preg_match(self::TOKEN_PATTERN, $token) === 1) {
            $this->db->execute('DELETE FROM mailbox_web_sessions WHERE token_hash = ?', [hash('sha256', $token)]);
        }
    }

    /**
     * The owner changes the mailbox's password: the current one is asked again (a session left open must not be
     * enough), the new one meets the rules every mailbox password meets, and every other session of the mailbox ends.
     * This session stays. App passwords stay, as they do for every password change. Returns how many sessions ended.
     */
    public function changePassword(#[\SensitiveParameter] string $token, #[\SensitiveParameter] string $current, #[\SensitiveParameter] string $new): int
    {
        $s = $this->check($token);
        $mailbox = $s['mailbox'];
        try {
            $this->directory->authenticate($mailbox->address, $current, 'jmap', false);
        } catch (Failure $f) {
            if ($f->status === 401) {
                throw Failure::field('/current_password', 'wrong', 'The current password is wrong.');
            }
            throw $f;
        }
        $tenant = $this->tenants->find($mailbox->tenantPublicId) ?? throw Failure::notFound('tenant');
        try {
            $clean = MailRules::forMailboxUpdate(['password' => $new], $mailbox->address, $tenant->name);
        } catch (Failure $f) {
            // the same checks, reported on the field the owner filled in
            /** @var list<array{pointer?: string, code?: string, message?: string}> $errors */
            $errors = is_array($f->extra['errors'] ?? null) ? array_values($f->extra['errors']) : [];
            throw Failure::validation(array_map(static fn (array $e): array => ['pointer' => '/new_password', 'code' => (string) ($e['code'] ?? 'invalid'), 'message' => (string) ($e['message'] ?? 'Not valid here.')], $errors ?: [['code' => 'invalid', 'message' => 'Not valid here.']]));
        }
        $hash = password_hash((string) ($clean['password'] ?? ''), PASSWORD_ARGON2ID);
        return $this->db->transaction(function () use ($s, $mailbox, $hash): int {
            $record = $this->mailboxes->lock($mailbox->id) ?? throw Failure::notFound('mailbox');
            $this->mailboxes->update($record->id, $record->version, ['password_hash' => $hash, 'password_changed_at' => $this->db->now()])
                || throw Failure::conflict('changed', 'The mailbox changed meanwhile. Try again.');
            $ended = $this->db->execute('DELETE FROM mailbox_web_sessions WHERE mailbox_id = ? AND id <> ?', [$mailbox->id, $s['row_id']]);
            $this->audit->record(self::owner($mailbox), $mailbox->tenantId, 'mailbox.updated', 'mailbox', $mailbox->publicId, ['password' => 'changed', 'by' => 'owner', 'web_sessions_ended' => $ended]);
            return $ended;
        });
    }

    /** @return list<MailboxAppPassword> the session's mailbox's app passwords, newest first */
    public function appPasswords(#[\SensitiveParameter] string $token): array
    {
        return $this->appPasswords->listAsOwner($this->check($token)['mailbox']->id);
    }

    /**
     * @param array<string, mixed> $input
     * @return array{app_password: MailboxAppPassword, password: string}
     */
    public function createAppPassword(#[\SensitiveParameter] string $token, array $input): array
    {
        $mailbox = $this->check($token)['mailbox'];
        return $this->appPasswords->createAsOwner(self::owner($mailbox), $mailbox->id, $input);
    }

    public function revokeAppPassword(#[\SensitiveParameter] string $token, string $publicId): void
    {
        $mailbox = $this->check($token)['mailbox'];
        $this->appPasswords->deleteAsOwner(self::owner($mailbox), $mailbox->id, $publicId);
    }

    /** Ended sessions go: called by the hourly prune job. */
    public function deleteEnded(): int
    {
        $now = $this->clock->now();
        return $this->db->execute('DELETE FROM mailbox_web_sessions WHERE expires_at <= ? OR last_seen_at <= ?', [
            $this->db->format($now), $this->db->format($now->modify('-' . self::IDLE_SECONDS . ' seconds')),
        ]);
    }

    private static function owner(Mailbox $mailbox): Actor
    {
        return Actor::mailbox($mailbox->id, $mailbox->publicId, $mailbox->address, $mailbox->tenantId, $mailbox->tenantPublicId);
    }

    /** @return array{id: string, expires_at: string, idle_seconds: int} */
    private function sessionAnswer(string $publicId, \DateTimeImmutable $expires): array
    {
        return ['id' => $publicId, 'expires_at' => (string) Time::api($this->db->format($expires)), 'idle_seconds' => self::IDLE_SECONDS];
    }
}
