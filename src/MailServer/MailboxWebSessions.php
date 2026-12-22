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
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * A mailbox owner's sessions for the web client (work item #687; docs/MAILSERVER.md section 7, "Browser sign-in") and
 * for the Mailkern apps (#1648, plan #1647). mk-mail serves the sign-in and the account page on the mail host and asks
 * this class through the internal API; the browser or the app keeps the token in an HttpOnly cookie there.
 *
 * - **Sign-in** takes the mailbox's own password, never an app password (an app password given to one device must
 *   not reach the page where the password is changed), and needs JMAP allowed for the mailbox, the tenant active and
 *   the mailbox not paused: what a JMAP login needs. The token is 32 bytes from the CSPRNG, made here at every
 *   sign-in (never taken from the client, so a session cannot be fixed in advance). Only its SHA-256 is stored.
 * - **Two kinds.** A session signed in, or checked, by a Mailkern app (mk-mail passes the platform of its user agent's
 *   `MailkernApp/<platform>` marker) is a *device* session; every other one is a *browser* session. A browser session
 *   that an app checks becomes a device session then, so an app updated while signed in stays signed in.
 * - **A browser session ends** after 12 hours without use, 14 days after the sign-in, at sign-out, when the mailbox's
 *   password changes (by its owner: every other session; by a tenant member or an operator: all of them), and with the
 *   mailbox. **A device session never ends by time**: it ends at sign-out, when it is signed out from the owner's
 *   device list or by a tenant member or operator, at a password change as above, and with the mailbox. A paused
 *   mailbox or a suspended tenant keeps its sessions of either kind, but each check is refused until it is active.
 * - At most 20 sessions of each kind a mailbox, counted apart: a 21st browser sign-in ends the oldest browser session
 *   and never a device; a 21st device ends the device used longest ago.
 * - Nothing here logs or audits a password or a token. Sign-in, password change, app passwords and signing devices
 *   out are in the tenant's audit trail, by the mailbox's address.
 */
final class MailboxWebSessions
{
    public const string PREFIX = 'wss';
    public const string TOKEN_PATTERN = '/^mks_[0-9a-f]{64}$/';
    public const string PLATFORM_PATTERN = '/^[a-z][a-z0-9-]{0,15}$/';
    public const int IDLE_SECONDS = 12 * 3600;
    public const int MAX_SECONDS = 14 * 86400;
    public const int MAX_PER_MAILBOX = 20;
    public const int MAX_DEVICES = 20;
    public const int MAX_DEVICE_NAME = 100;
    /** What a device session tells mk-mail to keep its cookie for, set again at every use: the longest a browser keeps one. */
    public const int DEVICE_COOKIE_SECONDS = 400 * 86400;
    public const string BROWSER = 'browser';
    public const string DEVICE = 'device';
    /** A device session's stored expires_at: never reached and never read, so no query that ends sessions by time finds it. */
    private const string NEVER = '9999-12-31 23:59:59.000';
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
     * Sign a mailbox in with its own password. The token is in this answer only. With a platform the session is a
     * device session.
     *
     * @return array{token: string, session: array{id: string, kind: string, expires_at: string, idle_seconds: int}, mailbox: Mailbox}
     */
    public function signIn(#[\SensitiveParameter] string $username, #[\SensitiveParameter] string $password, ?string $platform = null, ?string $deviceName = null): array
    {
        $platform = self::platform($platform);
        $deviceName = $platform === null ? null : self::deviceName($deviceName);
        $mailbox = $this->directory->authenticate($username, $password, 'jmap', false);
        $token = 'mks_' . bin2hex(random_bytes(32));
        $now = $this->clock->now();
        $publicId = Ids::make(self::PREFIX, $now);
        $kind = $platform === null ? self::BROWSER : self::DEVICE;
        $expires = $kind === self::BROWSER ? $now->modify('+' . self::MAX_SECONDS . ' seconds') : null;
        $this->db->transaction(function () use ($mailbox, $token, $now, $publicId, $kind, $platform, $deviceName, $expires): void {
            $this->deleteEndedOf($mailbox->id, $now);
            $this->makeRoom($mailbox->id, $kind, null);
            $this->db->insert('mailbox_web_sessions', [
                'public_id' => $publicId, 'tenant_id' => $mailbox->tenantId, 'mailbox_id' => $mailbox->id,
                'token_hash' => hash('sha256', $token), 'kind' => $kind, 'platform' => $platform, 'device_name' => $deviceName,
                'created_at' => $this->db->format($now), 'last_seen_at' => $this->db->format($now),
                'expires_at' => $expires === null ? self::NEVER : $this->db->format($expires),
            ]);
            $this->audit->record(self::owner($mailbox), $mailbox->tenantId, 'mailbox.web_signed_in', 'mailbox', $mailbox->publicId, ['session' => $publicId, 'kind' => $kind] + ($platform === null ? [] : ['platform' => $platform]));
        });
        return ['token' => $token, 'session' => $this->sessionAnswer($publicId, $kind, $expires), 'mailbox' => $mailbox];
    }

    /**
     * The live session of a token and its mailbox. 401 when there is none (unknown, ended, or its mailbox deleted);
     * 403 with the login's codes while the mailbox may not log in now. A live browser session checked with an app's
     * platform becomes a device session.
     *
     * @return array{session: array{id: string, kind: string, expires_at: string, idle_seconds: int}, mailbox: Mailbox, row_id: int}
     */
    public function check(#[\SensitiveParameter] string $token, ?string $platform = null): array
    {
        $platform = self::platform($platform);
        $now = $this->clock->now();
        $row = preg_match(self::TOKEN_PATTERN, $token) === 1 ? $this->db->row(
            "SELECT id, public_id, mailbox_id, kind, last_seen_at, expires_at FROM mailbox_web_sessions WHERE token_hash = ? AND (kind = 'device' OR (expires_at > ? AND last_seen_at > ?))",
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
        $id = (int) $row['id'];
        $kind = (string) $row['kind'];
        if ($kind === self::BROWSER && $platform !== null) {
            $kind = $this->convert($mailbox, $id, (string) $row['public_id'], $platform);
        }
        $utc = new \DateTimeZone('UTC');
        if (new \DateTimeImmutable((string) $row['last_seen_at'], $utc) <= $now->modify('-' . self::TOUCH_SECONDS . ' seconds')) {
            $this->db->execute('UPDATE mailbox_web_sessions SET last_seen_at = ? WHERE id = ?', [$this->db->format($now), $id]);
        }
        $expires = $kind === self::BROWSER ? new \DateTimeImmutable((string) $row['expires_at'], $utc) : null;
        return ['session' => $this->sessionAnswer((string) $row['public_id'], $kind, $expires), 'mailbox' => $mailbox, 'row_id' => $id];
    }

    /** End the token's session, if there is one: signing out twice is no error. */
    public function signOut(#[\SensitiveParameter] string $token): void
    {
        if (preg_match(self::TOKEN_PATTERN, $token) === 1) {
            $this->db->execute('DELETE FROM mailbox_web_sessions WHERE token_hash = ?', [hash('sha256', $token)]);
        }
    }

    /**
     * The owner's list of the mailbox's live sessions, devices first (each by last use), then browsers; the token's own
     * session is marked current.
     *
     * @return list<array{id: string, kind: string, platform: ?string, device_name: ?string, created_at: string, last_seen_at: string, current: bool}>
     */
    public function sessions(#[\SensitiveParameter] string $token): array
    {
        $s = $this->check($token);
        return $this->liveOf($s['mailbox']->id, $s['row_id']);
    }

    /** The owner signs one session of the mailbox out, another device or this one. 404 when the mailbox has none such. */
    public function endSession(#[\SensitiveParameter] string $token, string $publicId): void
    {
        $s = $this->check($token);
        $mailbox = $s['mailbox'];
        $this->db->transaction(function () use ($mailbox, $publicId): void {
            $row = $this->db->row('SELECT id, kind, platform FROM mailbox_web_sessions WHERE mailbox_id = ? AND public_id = ? FOR UPDATE', [$mailbox->id, $publicId]);
            if ($row === null) {
                throw Failure::notFound('session');
            }
            $this->db->execute('DELETE FROM mailbox_web_sessions WHERE id = ?', [(int) $row['id']]);
            $this->audit->record(self::owner($mailbox), $mailbox->tenantId, 'mailbox.web_session_ended', 'mailbox', $mailbox->publicId, ['session' => $publicId, 'kind' => (string) $row['kind'], 'by' => 'owner']);
        });
    }

    /**
     * A tenant member or an operator lists a mailbox's signed-in devices (mailbox_devices.list).
     *
     * @return list<array{id: string, kind: string, platform: ?string, device_name: ?string, created_at: string, last_seen_at: string, current: bool}>
     */
    public function devices(Actor $actor, string $tenantPublicId, string $mailboxPublicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_READ);
        $mailbox = $this->mailboxes->find($mailboxPublicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        return array_values(array_filter($this->liveOf($mailbox->id, 0), static fn (array $s): bool => $s['kind'] === self::DEVICE));
    }

    /**
     * A tenant member or an operator signs one device of a mailbox out (mailbox_devices.sign_out), or all of them when
     * $publicId is null (mailbox_devices.sign_out_all). Returns how many ended; one that is not a device of the mailbox
     * is a 404. Allowed on a deleted mailbox too. mk-mail lets an ended session go within its one-minute cache.
     */
    public function signOutDevices(Actor $actor, string $tenantPublicId, string $mailboxPublicId, ?string $publicId = null): int
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_WRITE);
        $mailbox = $this->mailboxes->find($mailboxPublicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        return $this->db->transaction(function () use ($actor, $tenant, $mailbox, $publicId): int {
            $rows = $this->db->rows(
                "SELECT id, public_id, platform FROM mailbox_web_sessions WHERE mailbox_id = ? AND kind = 'device'" . ($publicId === null ? '' : ' AND public_id = ?') . ' ORDER BY id FOR UPDATE',
                $publicId === null ? [$mailbox->id] : [$mailbox->id, $publicId],
            );
            if ($rows === []) {
                if ($publicId !== null) {
                    throw Failure::notFound('device');
                }
                return 0;
            }
            foreach ($rows as $r) {
                $this->db->execute('DELETE FROM mailbox_web_sessions WHERE id = ?', [(int) $r['id']]);
            }
            $this->audit->record($actor, $tenant->id, 'mailbox.devices_signed_out', 'mailbox', $mailbox->publicId, [
                'devices' => array_map(static fn (array $r): array => ['id' => (string) $r['public_id'], 'platform' => $r['platform'] === null ? null : (string) $r['platform']], $rows),
            ]);
            return count($rows);
        });
    }

    /**
     * The owner changes the mailbox's password: the current one is asked again (a session left open must not be
     * enough), the new one meets the rules every mailbox password meets, and every other session of the mailbox ends,
     * devices too. This session stays. App passwords stay, as they do for every password change. Returns how many
     * sessions ended.
     */
    public function changePassword(#[\SensitiveParameter] string $token, #[\SensitiveParameter] string $current, #[\SensitiveParameter] string $new): int
    {
        $s = $this->check($token);
        $mailbox = $s['mailbox'];
        $this->requireCurrentPassword($mailbox, $current);
        $tenant =$this->tenants->find($mailbox->tenantPublicId) ?? throw Failure::notFound('tenant');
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
     * The owner makes an app password: the current password is asked again first (#1778). An app password has no end
     * date and outlives the session and a password change, so a session left open must not be enough.
     *
     * @param array<string, mixed> $input
     * @return array{app_password: MailboxAppPassword, password: string}
     */
    public function createAppPassword(#[\SensitiveParameter] string $token, #[\SensitiveParameter] string $current, array $input): array
    {
        $mailbox = $this->check($token)['mailbox'];
        $this->requireCurrentPassword($mailbox, $current);
        return $this->appPasswords->createAsOwner(self::owner($mailbox), $mailbox->id, $input);
    }

    public function revokeAppPassword(#[\SensitiveParameter] string $token, string $publicId): void
    {
        $mailbox = $this->check($token)['mailbox'];
        $this->appPasswords->deleteAsOwner(self::owner($mailbox), $mailbox->id, $publicId);
    }

    /** Ended browser sessions go: called by the hourly prune job. A device session never ends by time. */
    public function deleteEnded(): int
    {
        $now = $this->clock->now();
        return $this->db->execute("DELETE FROM mailbox_web_sessions WHERE kind = 'browser' AND (expires_at <= ? OR last_seen_at <= ?)", [
            $this->db->format($now), $this->db->format($now->modify('-' . self::IDLE_SECONDS . ' seconds')),
        ]);
    }

    /** 422 on /current_password unless it is the mailbox's own password: an app password does not count. */
    private function requireCurrentPassword(Mailbox $mailbox, #[\SensitiveParameter] string $current): void
    {
        try {
            $this->directory->authenticate($mailbox->address, $current, 'jmap', false);
        } catch (Failure $f) {
            if ($f->status === 401) {
                throw Failure::field('/current_password', 'wrong', 'The current password is wrong.');
            }
            throw $f;
        }
    }

    /** The platform of an app's marker, checked; null for none. A value not in the marker's form counts as none. */
    public static function platform(?string $platform): ?string
    {
        return $platform !== null && preg_match(self::PLATFORM_PATTERN, $platform) === 1 ? $platform : null;
    }

    private static function deviceName(?string $name): ?string
    {
        if ($name === null) {
            return null;
        }
        $clean = trim((string) preg_replace('/[\x00-\x1f\x7f]+/u', ' ', $name));
        if ($clean === '' || preg_match('//u', $clean) !== 1) {
            return null;
        }
        return mb_substr($clean, 0, self::MAX_DEVICE_NAME);
    }

    /** A live browser session becomes a device session; the devices are made room for first. Returns the new kind. */
    private function convert(Mailbox $mailbox, int $id, string $publicId, string $platform): string
    {
        $this->db->transaction(function () use ($mailbox, $id, $publicId, $platform): void {
            $this->makeRoom($mailbox->id, self::DEVICE, $id);
            $this->db->execute("UPDATE mailbox_web_sessions SET kind = 'device', platform = ?, expires_at = ? WHERE id = ? AND kind = 'browser'", [$platform, self::NEVER, $id]);
            $this->audit->record(self::owner($mailbox), $mailbox->tenantId, 'mailbox.web_session_became_device', 'mailbox', $mailbox->publicId, ['session' => $publicId, 'platform' => $platform]);
        });
        return self::DEVICE;
    }

    /**
     * Room for one more session of a kind, in a transaction: at most MAX - 1 stay. Browser sessions keep the newest;
     * devices keep the ones used last. $except is never ended (a session being converted).
     */
    private function makeRoom(int $mailboxId, string $kind, ?int $except): void
    {
        $order = $kind === self::DEVICE ? 'last_seen_at DESC, id DESC' : 'id DESC';
        $ids = array_map('intval', $this->db->column("SELECT id FROM mailbox_web_sessions WHERE mailbox_id = ? AND kind = ? ORDER BY $order FOR UPDATE", [$mailboxId, $kind]));
        $ids = array_values(array_filter($ids, static fn (int $i): bool => $i !== $except));
        $max = $kind === self::DEVICE ? self::MAX_DEVICES : self::MAX_PER_MAILBOX;
        foreach (array_slice($ids, $max - 1) as $old) {
            $this->db->execute('DELETE FROM mailbox_web_sessions WHERE id = ?', [$old]);
        }
    }

    private function deleteEndedOf(int $mailboxId, \DateTimeImmutable $now): void
    {
        $this->db->execute("DELETE FROM mailbox_web_sessions WHERE mailbox_id = ? AND kind = 'browser' AND (expires_at <= ? OR last_seen_at <= ?)", [
            $mailboxId, $this->db->format($now), $this->db->format($now->modify('-' . self::IDLE_SECONDS . ' seconds')),
        ]);
    }

    /**
     * @return list<array{id: string, kind: string, platform: ?string, device_name: ?string, created_at: string, last_seen_at: string, current: bool}>
     */
    private function liveOf(int $mailboxId, int $currentRowId): array
    {
        $now = $this->clock->now();
        $rows = $this->db->rows(
            "SELECT id, public_id, kind, platform, device_name, created_at, last_seen_at FROM mailbox_web_sessions WHERE mailbox_id = ?"
            . " AND (kind = 'device' OR (expires_at > ? AND last_seen_at > ?)) ORDER BY kind = 'browser', last_seen_at DESC, id DESC",
            [$mailboxId, $this->db->format($now), $this->db->format($now->modify('-' . self::IDLE_SECONDS . ' seconds'))],
        );
        return array_map(static fn (array $r): array => [
            'id' => (string) $r['public_id'],
            'kind' => (string) $r['kind'],
            'platform' => $r['platform'] === null ? null : (string) $r['platform'],
            'device_name' => $r['device_name'] === null ? null : (string) $r['device_name'],
            'created_at' => (string) Time::api((string) $r['created_at']),
            'last_seen_at' => (string) Time::api((string) $r['last_seen_at']),
            'current' => (int) $r['id'] === $currentRowId,
        ], $rows);
    }

    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }

    private static function owner(Mailbox $mailbox): Actor
    {
        return Actor::mailbox($mailbox->id, $mailbox->publicId, $mailbox->address, $mailbox->tenantId, $mailbox->tenantPublicId);
    }

    /**
     * A browser session's end is its expires_at, with the 12-hour idle limit. A device session has neither: it tells
     * mk-mail to keep the cookie 400 days from now, and its idle_seconds is that too.
     *
     * @return array{id: string, kind: string, expires_at: string, idle_seconds: int}
     */
    private function sessionAnswer(string $publicId, string $kind, ?\DateTimeImmutable $expires): array
    {
        if ($kind === self::DEVICE || $expires === null) {
            $until = $this->clock->now()->modify('+' . self::DEVICE_COOKIE_SECONDS . ' seconds');
            return ['id' => $publicId, 'kind' => self::DEVICE, 'expires_at' => (string) Time::api($this->db->format($until)), 'idle_seconds' => self::DEVICE_COOKIE_SECONDS];
        }
        return ['id' => $publicId, 'kind' => self::BROWSER, 'expires_at' => (string) Time::api($this->db->format($expires)), 'idle_seconds' => self::IDLE_SECONDS];
    }
}
