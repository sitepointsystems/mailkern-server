<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * What the calendar and contact services share (M7.7): the tenant in the path with the scope there, the mailbox of
 * the tenant by its public id with its store ids, and the call to mk-mail with the answers every call can give.
 */
final class MailboxDataAccess
{
    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly ?MailboxData $data,
    ) {
    }

    /**
     * The tenant (404 when the actor does not reach it, 403 without the scope there) and its mailbox (404 when it is
     * not one of the tenant's).
     *
     * @return array{tenant: Tenant, mailbox: array{id: int, public_id: string, address: string, store_id: string, tenant_store_id: string, deleted_at: ?string, kind: string}}
     */
    public function open(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $scope): array
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        if (!Ids::valid($mailboxPublicId, MailDirectory::MAILBOX_PREFIX)) {
            throw Failure::notFound('mailbox');
        }
        $row = $this->db->row(
            'SELECT m.id, m.public_id, m.address, m.store_id, m.deleted_at, m.kind, t.mail_store_id AS tenant_store_id'
            . ' FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.tenant_id = ? AND m.public_id = ?',
            [$tenant->id, $mailboxPublicId],
        ) ?? throw Failure::notFound('mailbox');
        if (!is_string($row['store_id']) || !is_string($row['tenant_store_id'])) {
            throw Failure::notFound('mailbox');
        }
        return ['tenant' => $tenant, 'mailbox' => [
            'id' => (int) $row['id'], 'public_id' => (string) $row['public_id'], 'address' => strtolower((string) $row['address']),
            'store_id' => $row['store_id'], 'tenant_store_id' => $row['tenant_store_id'],
            'deleted_at' => $row['deleted_at'] === null ? null : (string) $row['deleted_at'],
            'kind' => (string) $row['kind'],
        ]];
    }

    /**
     * Asks mk-mail for the mailbox. 503 when its address is not configured here or it cannot be reached, or when it
     * says the calendars or contacts cannot be read; 429 when the mailbox is busy. Every other answer is the caller's.
     *
     * @param value-of<MailboxData::CALLS> $call
     * @param array{store_id: string, tenant_store_id: string, address: string} $mailbox
     * @param array<string, mixed> $extra
     * @return array{status: int, body: array<string, mixed>}
     */
    public function ask(string $call, array $mailbox, array $extra = []): array
    {
        if ($this->data === null) {
            throw Failure::unavailable('mail_server_unavailable', 'The mail server\'s internal API is not configured here (MAILSERVER_URL).');
        }
        try {
            $answer = $this->data->post($call, ['tenant' => $mailbox['tenant_store_id'], 'mailbox' => $mailbox['store_id']] + $extra);
        } catch (MailServerUnavailable) {
            throw Failure::unavailable('mail_server_unavailable', 'The mail server cannot be reached now. Try again later.');
        }
        $code = is_string($answer['body']['error'] ?? null) ? $answer['body']['error'] : null;
        if ($answer['status'] === 503 && $code === 'calendars_unavailable') {
            throw Failure::unavailable('calendars_unavailable', 'The mail server does not serve calendars here yet (its CalDAV listener is off), so there are none to show.');
        }
        if ($answer['status'] === 503 && $code === 'contacts_unavailable') {
            throw Failure::unavailable('contacts_unavailable', 'The mail server cannot read address books here (its CalDAV listener is off, or the contacts storage cannot be used).');
        }
        if ($answer['status'] === 503 && $code === 'notes_unavailable') {
            throw Failure::unavailable('notes_unavailable', 'The mail server cannot read notes here (its mail store cannot be used).');
        }
        if ($answer['status'] === 503 && $code === 'todos_unavailable') {
            throw Failure::unavailable('todos_unavailable', 'The mail server does not serve todos here (its CalDAV listener is off; the todos are kept with the calendars).');
        }
        if ($answer['status'] === 429) {
            throw Failure::tooManyRequests('The mailbox has as many calendar requests at once as it may. Try again in a few seconds.');
        }
        if ($answer['status'] >= 500) {
            throw Failure::unavailable('mail_server_error', 'The mail server could not read the mailbox now. Try again later.');
        }
        return $answer;
    }

    /** A Unix time from mk-mail as the API writes it: a date for an all-day event, no zone for a floating time. */
    public static function time(mixed $unix, bool $allDay, bool $floating): ?string
    {
        // years 1 to 9999 only: anything else is not a time a person can read
        if (!is_int($unix) || $unix < -62135596800 || $unix > 253402300799) {
            return null;
        }
        return match (true) {
            $allDay => gmdate('Y-m-d', $unix),
            $floating => gmdate('Y-m-d\TH:i:s', $unix),
            default => gmdate('Y-m-d\TH:i:s\Z', $unix),
        };
    }

    /** A text value from mk-mail, cut to max characters; anything else is the empty string. */
    public static function text(mixed $v, int $max = 500): string
    {
        return is_string($v) ? mb_substr($v, 0, $max) : '';
    }

    /**
     * A list of strings from mk-mail, each cut, at most $count.
     *
     * @return list<string>
     */
    public static function strings(mixed $v, int $count = 20, int $max = 500): array
    {
        $out = [];
        foreach (is_array($v) ? array_slice($v, 0, $count) : [] as $s) {
            if (is_string($s)) {
                $out[] = mb_substr($s, 0, $max);
            }
        }
        return $out;
    }

    /** A Unix time in seconds as the API's time stamp, or null. */
    public static function stamp(mixed $unix): ?string
    {
        return is_int($unix) && $unix > 0 && $unix < 253402300799 ? gmdate('Y-m-d\TH:i:s.000\Z', $unix) : null;
    }
}
