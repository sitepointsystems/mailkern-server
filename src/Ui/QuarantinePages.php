<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Tenancy\Scope;

/**
 * The quarantine screen (M1.11 part 3, M6.3; docs/MAILSERVER.md section 4), through quarantine.list, .get, .headers,
 * .release and .delete: a tenant's *Quarantine* tab lists the messages the mail server held outside their mailboxes,
 * newest first, one mailbox's or all; each opens on a page of its own with its header and why it was held, and can
 * be released into its Inbox (optionally allowing its sender for that mailbox) or deleted. Owners, members and
 * viewers read the list and the detail (quarantine:read, #873); only those who may release (quarantine:write, and
 * spam:write to allow the sender) or delete (quarantine:delete), the owners and operators, see those actions, and
 * the API says no to a posted form from anyone else.
 */
final class QuarantinePages
{
    /** The tabs: the states, and virus (V5): the messages still held for a virus. */
    public const array STATE_LABELS = ['held' => 'Held', 'virus' => 'Virus', 'released' => 'Released', 'deleted' => 'Deleted', 'expired' => 'Expired', 'evicted' => 'Evicted', 'all' => 'All'];
    private const int PAGE_SIZE = 50;

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', '/tenants/{tenant}/quarantine', 'index'],
            ['GET', '/tenants/{tenant}/quarantine/{held}', 'show'],
            ['POST', '/tenants/{tenant}/quarantine/{held}/release', 'release'],
            ['GET', '/tenants/{tenant}/quarantine/{held}/release-virus', 'releaseVirusModal'],
            ['GET', '/tenants/{tenant}/quarantine/{held}/delete', 'deleteModal'],
            ['POST', '/tenants/{tenant}/quarantine/{held}/delete', 'delete'],
        ];
    }

    /**
     * Delete opens from the row menu and asks first: it cannot be undone.
     *
     * @param array<string, string> $params
     */
    public function deleteModal(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->pages->fragment($ctx, 'modals/quarantine_delete.twig', [
            'action' => self::base($params['tenant']) . '/' . rawurlencode($params['held']) . '/delete',
        ]);
    }

    /**
     * Releasing a message held for a virus (D25): the modal names what was found and asks for the second confirmation,
     * a box to tick, which the API asks for too (confirm_virus).
     *
     * @param array<string, string> $params
     */
    public function releaseVirusModal(Request $r, array $params, UiContext $ctx): Response
    {
        $held = $ctx->call('quarantine.get', $params);
        $row = $held->ok() ? (array) $held->body : null;
        return $this->pages->fragment($ctx, 'modals/quarantine_release_virus.twig', [
            'held' => $row,
            'error' => match (true) {
                !$held->ok() => self::refusal($held),
                ($row['state'] ?? null) !== 'held' => 'This message is no longer held.',
                ($row['reason'] ?? null) !== 'virus' => 'This message was not held for a virus: release it from its row.',
                default => null,
            },
            'action' => self::base($params['tenant']) . '/' . rawurlencode($params['held']) . '/release',
        ]);
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $base = self::base($tenant);
        $parent = $this->pages->tenantContext($ctx, $tenant, 'quarantine');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        $state = $r->query['state'] ?? 'held';
        $state = is_string($state) && isset(self::STATE_LABELS[$state]) ? $state : 'held';
        $filters = ['state' => $state];
        // one mailbox's only (M6.3): the mailbox's address in a row links here
        $mailbox = $r->query['mailbox'] ?? null;
        if (is_string($mailbox) && preg_match('/^mbx_[0-9A-Z]{26}$/', $mailbox) === 1) {
            $filters['mailbox'] = $mailbox;
        }
        $query = ['limit' => self::PAGE_SIZE, 'state' => $state === 'virus' ? 'held' : $state] + ($state === 'virus' ? ['reason' => 'virus'] : [])
            + (isset($filters['mailbox']) ? ['mailbox_id' => $filters['mailbox']] : []);
        $cursor = $r->query['cursor'] ?? null;
        if (is_string($cursor) && $cursor !== '' && strlen($cursor) <= 40) {
            $query['cursor'] = $cursor;
        }
        $result = $ctx->call('quarantine.list', ['tenant' => $tenant], $query);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result->status === 403 ? self::ownersOnly() : $result);
        }
        $rows = [];
        $mailboxAddress = null;
        foreach ((array) $result->body['data'] as $row) {
            $row = (array) $row;
            $rows[] = $row + self::links($tenant, $row) + [
                'mailbox_href' => "$base?" . http_build_query(['state' => $state, 'mailbox' => (string) $row['mailbox_id']]),
            ];
            $mailboxAddress ??= isset($filters['mailbox']) ? (string) $row['mailbox_address'] : null;
        }
        $next = $result->body['next_cursor'] ?? null;
        return $this->pages->page($ctx, 'quarantine/index.twig', [
            'usage' => self::usageLine($result->body['usage'] ?? null),
            'title' => 'Quarantine of ' . $parent['name'],
            'active_nav' => Pages::tenantNav($ctx, $tenant),
            'parent' => $parent,
            'base' => $base,
            'state' => $state,
            'states' => self::STATE_LABELS,
            'state_hrefs' => array_map(static fn (string $s): string => "$base?" . http_build_query(['state' => $s] + $filters), array_combine(array_keys(self::STATE_LABELS), array_keys(self::STATE_LABELS))),
            'mailbox' => $filters['mailbox'] ?? null,
            'mailbox_address' => $mailboxAddress,
            'all_mailboxes_href' => "$base?" . http_build_query(['state' => $state]),
            'rows' => $rows,
            'next_href' => $next === null ? null : "$base?" . http_build_query($filters + ['cursor' => (string) $next]),
            'first_href' => isset($query['cursor']) ? "$base?" . http_build_query($filters) : null,
        ] + self::may($ctx, $tenant));
    }

    /**
     * The usage line of the Quarantine tab (#1549, K6), for everyone who reads the list: what the held copies add up to
     * against the tenant's cap, a warning from 80%, and a note while the oldest are being evicted (above the cap).
     *
     * @return ?array{text: string, percent: int, level: string}
     */
    public static function usageLine(mixed $usage): ?array
    {
        if (!is_array($usage) || !is_int($usage['bytes'] ?? null) || !is_int($usage['messages'] ?? null) || !is_int($usage['cap_bytes'] ?? null) || $usage['cap_bytes'] <= 0) {
            return null;
        }
        $percent = (int) floor($usage['bytes'] * 100 / $usage['cap_bytes']);
        return [
            'text' => 'Held: ' . self::bytes($usage['bytes']) . ' of ' . self::bytes($usage['cap_bytes'])
                . ' (' . number_format($usage['messages']) . ($usage['messages'] === 1 ? ' message)' : ' messages)'),
            'percent' => $percent,
            'level' => match (true) {
                $usage['bytes'] > $usage['cap_bytes'] => 'evicting',
                $percent >= 80 => 'warning',
                default => 'ok',
            },
        ];
    }

    /** A size in bytes as people read it: 312 MB, 1 GB (powers of 1024, as the cap is set). */
    public static function bytes(int $n): string
    {
        foreach (['TB' => 1024 ** 4, 'GB' => 1024 ** 3, 'MB' => 1024 ** 2, 'KB' => 1024] as $unit => $size) {
            if ($n >= $size) {
                $v = $n / $size;
                return ($v >= 10 || $v == floor($v) ? number_format(floor($v)) : number_format($v, 1)) . ' ' . $unit;
            }
        }
        return $n . ' bytes';
    }

    /**
     * One held message (M6.3): what its header says (from the mail server, while it is held), why it was held (the
     * trace's verdict, with this copy's own learned rule), when it expires, and Release, Release and allow sender,
     * and Delete. The header and the trace may be missing (the mail server away, the trace past its retention): the
     * page says so and still offers the actions.
     *
     * @param array<string, string> $params
     */
    public function show(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $parent = $this->pages->tenantContext($ctx, $tenant, 'quarantine');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        $result = $ctx->call('quarantine.get', $params);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result->status === 403 ? self::ownersOnly() : $result);
        }
        $held = (array) $result->body;
        $headers = null;
        $headersProblem = null;
        if ($held['state'] === 'held') {
            $h = $ctx->call('quarantine.headers', $params);
            if ($h->ok()) {
                $headers = self::plain($h->body);
            } else {
                $headersProblem = match ($h->status) {
                    503 => 'The mail server cannot be reached now, so the message\'s header cannot be shown. Try again in a while.',
                    409 => 'The mail server no longer holds this message.',
                    default => 'The header cannot be shown now.',
                };
            }
        }
        $verdict = null;
        $virus = null;
        $learned = null;
        $trace = $ctx->call('mail_traces.get', ['tenant' => $tenant, 'trace' => (string) $held['trace_id']]);
        if ($trace->ok()) {
            $plain = self::plain($trace->body);
            $view = MailTracePages::view($plain, '/tenants/' . rawurlencode($tenant) . '/mailboxes');
            $verdict = $view['verdict'];
            $virus = $view['virus'];
            $learned = self::learned($plain);
        }
        $subject = is_array($headers) && is_string($headers['subject'] ?? null) && $headers['subject'] !== '' ? $headers['subject'] : null;
        return $this->pages->page($ctx, 'quarantine/show.twig', [
            'title' => 'Held message' . ($subject !== null ? ': ' . mb_strimwidth($subject, 0, 80, '…') : ''),
            'active_nav' => Pages::tenantNav($ctx, $tenant),
            'parent' => $parent,
            'base' => self::base($tenant),
            'held' => $held + self::links($tenant, $held),
            'headers' => $headers,
            'headers_problem' => $headersProblem,
            'subject' => $subject,
            'heading' => $subject ?? ($headers !== null ? 'No subject' : 'Held message'),
            'verdict' => $verdict,
            'virus' => $virus,
            'learned' => $learned,
        ] + self::may($ctx, $tenant));
    }

    /**
     * Which actions the person may take (#873): a member or a viewer reads the quarantine and sees none of them.
     *
     * @return array{can_release: bool, can_allow: bool, can_delete: bool}
     */
    private static function may(UiContext $ctx, string $tenant): array
    {
        $release = $ctx->can(Scope::QUARANTINE_WRITE, $tenant);
        return [
            'can_release' => $release,
            'can_allow' => $release && $ctx->can(Scope::SPAM_WRITE, $tenant),
            'can_delete' => $ctx->can(Scope::QUARANTINE_DELETE, $tenant),
        ];
    }

    /**
     * This copy's own learned rule (M6.2): the Bayesian rule rides on the copy's quarantined event, not on the shared
     * verdict, so the page adds it to the verdict's rules. The tenant's filter scores a message once for all of its
     * recipients, so any of this tenant's quarantined copies carries the same rule.
     *
     * @param array<string, mixed> $trace
     * @return ?array{rule: string, score: string}
     */
    private static function learned(array $trace): ?array
    {
        foreach (is_array($trace['events'] ?? null) ? $trace['events'] : [] as $e) {
            if (!is_array($e) || ($e['event'] ?? null) !== 'quarantined') {
                continue;
            }
            $bayes = is_array($e['data'] ?? null) && is_array($e['data']['bayes'] ?? null) ? $e['data']['bayes'] : null;
            if ($bayes !== null && is_string($bayes['rule'] ?? null) && is_string($bayes['score'] ?? null)) {
                return ['rule' => $bayes['rule'], 'score' => $bayes['score']];
            }
        }
        return null;
    }

    /**
     * @param array<array-key, mixed> $row
     * @return array{show: string, trace_href: string, release: string, release_virus: string, delete: string}
     */
    private static function links(string $tenant, array $row): array
    {
        $one = self::base($tenant) . '/' . rawurlencode((string) $row['id']);
        return [
            'show' => $one,
            'trace_href' => '/tenants/' . rawurlencode($tenant) . '/mail-traces/' . rawurlencode((string) $row['trace_id']),
            'release' => "$one/release",
            'release_virus' => "$one/release-virus",
            'delete' => "$one/delete",
        ];
    }

    /** @return array<string, mixed> */
    private static function plain(mixed $body): array
    {
        $decoded = json_decode((string) json_encode($body), true);
        return is_array($decoded) ? $decoded : [];
    }

    /** @param array<string, string> $params */
    public function release(Request $r, array $params, UiContext $ctx): Response
    {
        $allow = $r->formString('allow_sender') === '1';
        $confirm = $r->formString('confirm_virus') === '1';
        $result = $ctx->call('quarantine.release', $params, [], ['allow_sender' => $allow] + ($confirm ? ['confirm_virus' => true] : []));
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', ($result->body['code'] ?? null) === 'virus_confirmation_required'
                ? 'This message contains a virus. Tick the box that you understand it goes into the mailbox, virus and all, to release it.'
                : self::refusal($result));
        } else {
            $this->pages->notify($ctx, 'ok', match (true) {
                $confirm => 'Released into the Inbox, virus and all. Its field X-Mailkern-Virus says what was found.',
                $allow => 'Released into the Inbox. Its sender is allowed for this mailbox from now on (within a minute).',
                default => 'Released into the Inbox.',
            });
        }
        return Response::redirect(self::base($params['tenant']));
    }

    /** @param array<string, string> $params */
    public function delete(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('quarantine.delete', $params);
        $result->ok()
            ? $this->pages->notify($ctx, 'ok', 'Deleted for good.')
            : $this->pages->notify($ctx, 'error', self::refusal($result));
        return Response::redirect(self::base($params['tenant']));
    }

    private static function refusal(ApiResult $result): string
    {
        return match ($result->status) {
            403 => 'Only the tenant\'s owners may do this' . (($result->body['detail'] ?? '') !== '' ? ': ' . (string) $result->body['detail'] : '.'),
            503 => 'The mail server cannot be reached now. Try again in a while.',
            default => (string) ($result->body['detail'] ?? 'That did not work.'),
        };
    }

    private static function ownersOnly(): ApiResult
    {
        return new ApiResult(403, ['detail' => 'You may not read this tenant\'s quarantine: it shows who wrote to whom. Ask an owner of the tenant.']);
    }

    private static function base(string $tenant): string
    {
        return '/tenants/' . rawurlencode($tenant) . '/quarantine';
    }
}
