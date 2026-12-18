<?php

declare(strict_types=1);

namespace Mailkern\Auth;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Secrets;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Users\SessionRepository;
use Mailkern\Users\User;
use Mailkern\Users\UserRepository;
use Mailkern\Users\ViewAsRepository;

/**
 * "View as": a platform operator signs in as a user to check the account before handing over its initial
 * password (work item #334; docs/PLAN.md, section 3, "Access"). Full impersonation, as the owner chose
 * (question 282), within hard limits:
 *
 * - only a platform operator, signed in to the admin UI (a session of their own), may start it; never as
 *   another operator, never as themselves, never as a deleted user;
 * - it takes two steps: start() gives a one-time ticket, good for two minutes and only in the operator's own
 *   session, and opening /view-as/{ticket} starts a session of the user marked with the view-as; the
 *   operator's own session stays alive in its own cookie for "Return to my account";
 * - it ends when the operator returns, signs out or the user's sessions end, and at the latest after
 *   MINUTES; start and end are audit events (operator, user, time, source address);
 * - while it lasts, every action is recorded as "operator as user", and the user's password, e-mail address,
 *   profile and API keys cannot be changed and no message can be sent (Mailkern\Api\Api::NOT_WHILE_VIEWING_AS).
 */
final class ViewAs
{
    public const int MINUTES = 30;
    public const int TICKET_SECONDS = 120;
    public const string PATH = '/view-as/';
    public const string RETURN_COOKIE = 'mk_return';

    public function __construct(
        private readonly Connection $db,
        private readonly ViewAsRepository $views,
        private readonly UserRepository $users,
        private readonly SessionRepository $sessions,
        private readonly SessionAuth $auth,
        private readonly AuditLog $audit,
        private readonly Secrets $secrets,
        private readonly Clock $clock,
    ) {
    }

    /**
     * Step one, the API's users.view_as: a one-time start URL for the operator's own browser.
     *
     * @return array<string, mixed>
     */
    public function start(Actor $actor, ?int $operatorSessionId, string $targetPublicId): array
    {
        Access::requireOperator($actor);
        if ($actor->type !== Actor::USER || $operatorSessionId === null || $actor->isViewAs()) {
            throw Failure::conflict('session_required', 'View as works in the admin UI: sign in there as yourself and use "View as" on the user.');
        }
        $target = $this->users->find($targetPublicId) ?? throw Failure::notFound('user');
        $this->refuseTarget($actor, $target);
        $ticket = rtrim(strtr(base64_encode(random_bytes(32)), '+/', '-_'), '=');
        $expires = $this->clock->now()->modify('+' . self::TICKET_SECONDS . ' seconds');
        $row = $this->views->create((int) $actor->id, $operatorSessionId, $target->id, $this->hash($ticket), $expires, (string) $actor->ip);
        return [
            'object' => 'view_as',
            'id' => $row['public_id'],
            'user_id' => $target->publicId,
            'user_email' => $target->email,
            'start_url' => self::PATH . $ticket,
            'start_url_expires_at' => $expires->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d\TH:i:s.v\Z'),
            'minutes' => self::MINUTES,
        ];
    }

    /**
     * Step two, in the operator's browser: the ticket becomes a session of the user. Refused (404) unless the
     * ticket is unused, not expired and was issued to this very session of the operator.
     *
     * @return array{token: string, user: User}
     */
    public function open(string $ticket, User $operator, int $operatorSessionId, string $ip, string $userAgent): array
    {
        if ($ticket === '' || strlen($ticket) > 64) {
            throw Failure::notFound('view-as link');
        }
        return $this->db->transaction(function () use ($ticket, $operator, $operatorSessionId, $ip, $userAgent): array {
            $row = $this->views->lockByTicket($this->hash($ticket));
            if ($row === null || (int) $row['operator_user_id'] !== $operator->id || (int) $row['operator_session_id'] !== $operatorSessionId) {
                throw Failure::notFound('view-as link');
            }
            $actor = $this->auth->actorFor($operator, $ip);
            $target = $this->users->byId((int) $row['target_user_id']) ?? throw Failure::notFound('user');
            $this->refuseTarget($actor, $target);
            $token = rtrim(strtr(base64_encode(random_bytes(32)), '+/', '-_'), '=');
            $expires = $this->clock->now()->modify('+' . self::MINUTES . ' minutes');
            $session = $this->sessions->create($target->id, $this->auth->hashToken($token), $ip, $userAgent, $expires, (int) $row['id']);
            $this->views->markStarted((int) $row['id'], $session->id, $expires);
            $this->audit->record($actor, null, 'user.view_as_started', 'user', $target->publicId, [
                'view_as' => (string) $row['public_id'],
                'email' => $target->email,
                'expires_at' => $expires->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d\TH:i:s.v\Z'),
            ]);
            return ['token' => $token, 'user' => $target];
        });
    }

    /** Ends a view-as: its session goes, and the end is audited once. $reason: returned, expired, signed_out, ended. */
    public function end(int $viewAsId, string $reason, ?string $ip = null): void
    {
        $this->db->transaction(function () use ($viewAsId, $reason, $ip): void {
            $row = $this->views->lock($viewAsId);
            if ($row === null || $row['ended_at'] !== null || $row['started_at'] === null) {
                return;
            }
            if ($row['session_id'] !== null) {
                $this->sessions->delete((int) $row['session_id']);
            }
            $this->views->markEnded($viewAsId, $reason);
            $operator = $this->users->byId((int) $row['operator_user_id']);
            $target = $this->users->byId((int) $row['target_user_id']);
            if ($operator === null || $target === null) {
                return;
            }
            $this->audit->record(Actor::user($operator->id, $operator->publicId, $operator->email, $operator->operator, $ip ?? (string) $row['ip']), null, 'user.view_as_ended', 'user', $target->publicId, [
                'view_as' => (string) $row['public_id'],
                'email' => $target->email,
                'reason' => $reason,
            ]);
        });
    }

    /** The running view-as behind a session of the user viewed, or null. */
    public function idOfSession(int $sessionId): ?int
    {
        return $this->views->idForSession($sessionId);
    }

    /** Ends, with an audit event, every view-as past its time limit. Run by the prune job and on return. */
    public function endExpired(): int
    {
        $ended = 0;
        foreach ($this->views->expiredOpen() as $id) {
            $this->end($id, 'expired');
            $ended++;
        }
        return $ended;
    }

    /** Ends every running view-as of a user: their password was replaced, or the account was deleted. */
    public function endForTarget(int $userId, string $reason): void
    {
        foreach ($this->views->openForTarget($userId) as $id) {
            $this->end($id, $reason);
        }
    }

    private function refuseTarget(Actor $actor, User $target): void
    {
        if ($target->isDeleted()) {
            throw Failure::conflict('deleted', 'This user is deleted. Restore it before viewing as it.');
        }
        if ($target->id === $actor->id) {
            throw Failure::conflict('own_account', 'This is your own account.');
        }
        if ($target->operator) {
            throw Failure::forbidden('target_is_operator', 'Nobody can view as a platform operator.');
        }
    }

    private function hash(string $ticket): string
    {
        return $this->secrets->mac('view-as', $ticket);
    }
}
