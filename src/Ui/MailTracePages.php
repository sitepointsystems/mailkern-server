<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\MailServer\MailTrace;

/**
 * The mail trace screens (M5.4; docs/MAILSERVER.md, sections 3 and 7), read-only, through mail_traces.search and
 * mail_traces.get: a tenant's *Mail traces* tab searches its messages by recipient, sender, Message-ID, outcome and
 * time, and one trace is a timeline of what the mail server did with it, with the checks and the spam verdict's
 * rule scores in a table. Only those holding mail_traces:read (owners, members and viewers since #873, operators, and
 * keys that name it) see them; the API says no to anyone else, and the page says so. Nothing here changes a trace.
 */
final class MailTracePages
{
    public const array OUTCOME_LABELS = ['accepted' => 'Accepted', 'rejected' => 'Rejected', 'tag' => 'Tagged as spam', 'quarantine' => 'Quarantined'];
    /** The search's outcome filter: the outcomes, and virus (V5): a virus was found in it, received or sent. */
    public const array FILTER_LABELS = self::OUTCOME_LABELS + ['virus' => 'Virus found'];
    /** What a virus scan's reason for not scanning means (docs/VIRUS-SCANNING.md section 5). */
    public const array UNSCANNED_REASONS = ['unavailable' => 'scanner unavailable', 'timeout' => 'timed out', 'busy' => 'scanner busy', 'too_large' => 'too large to scan', 'error' => 'scanner error'];
    /** What the mail server did after a virus scan. */
    public const array VIRUS_OUTCOMES = ['accept' => 'accepted', 'quarantine' => 'held in quarantine', 'reject' => 'refused', 'defer' => 'deferred'];

    public const array EVENT_LABELS = [
        'connected' => 'Connected', 'tls' => 'TLS started', 'helo' => 'Greeting', 'auth' => 'Login',
        'mail_from' => 'Sender', 'spf' => 'SPF', 'rcpt' => 'Recipient', 'data_received' => 'Message received',
        'dkim' => 'DKIM', 'dmarc' => 'DMARC', 'virus_verdict' => 'Virus scan', 'spam_verdict' => 'Spam verdict', 'accepted' => 'Accepted',
        'rejected' => 'Rejected', 'stored' => 'Stored', 'quarantined' => 'Quarantined', 'released' => 'Released from quarantine', 'submitted' => 'Submitted',
        'outbound_handed' => 'Handed on for delivery', 'flagged_spam' => 'Marked as junk', 'flagged_ham' => 'Marked as not junk',
        'discarded' => 'Not delivered', 'rdns' => 'Reverse DNS', 'dnsbl' => 'Blocklists',
        'outbound_spooled' => 'Waiting to be sent', 'outbound_refused_later' => 'Refused after waiting', 'outbound_expired' => 'Expired while waiting',
        'forward_queued' => 'To be forwarded', 'forward_sent' => 'Forwarded', 'forward_waiting' => 'Forward waits', 'forward_failed' => 'Forward failed', 'forward_skipped' => 'Not forwarded',
    ];
    /** Why a try to forward a message did not send it (#1755; mailserver/internal/forward). */
    public const array FORWARD_REASONS = [
        'no_mx' => 'the domain has no mail server', 'bad_address' => 'the saved address is not one that mail can be sent to',
        'bad_message' => 'the message has line ends that mail servers do not accept', 'too_large' => 'the message is too large',
        'no_8bit' => 'the receiving server does not accept the text of the message', 'refused' => 'the receiving server refused it',
        'expired' => 'the receiving server could not take it for three days', 'deferred' => 'the receiving server asked to try again later',
        'dns' => 'a DNS lookup failed', 'private_address' => 'the receiving server has no public address', 'connect' => 'no connection to the receiving server',
        'dropped' => 'the connection was lost', 'protocol' => 'the receiving server gave an answer that is not valid', 'no_tls' => 'the receiving server does not offer TLS',
        'tls' => 'the TLS connection failed', 'certificate' => 'the receiving server\'s certificate is not valid for its name',
    ];
    /** Why a message was not forwarded at all (#1755). */
    public const array FORWARD_SKIPPED = [
        'own_address' => 'the message is from the mailbox itself', 'already_delivered' => 'the message had been delivered to the mailbox before',
        'too_many_hops' => 'the message has passed too many servers', 'not_allowed' => 'the mailbox no longer forwards there, or the domain is no longer allowed',
    ];

    /** The search's text fields and the most characters each takes (as the API does). */
    private const array TEXT_FIELDS = ['recipient' => 254, 'sender' => 254, 'message_id' => 255];
    private const string TRACE_ID = '/^tr_[A-Z2-7]{26}(?:\.[1-9][0-9]{0,8})?$/';
    private const int PAGE_SIZE = 50;

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', '/tenants/{tenant}/mail-traces', 'index'],
            ['GET', '/tenants/{tenant}/mail-traces/{trace}', 'show'],
        ];
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $base = self::base($tenant);
        $form = self::form($r);
        $errors = [];
        // "Open a trace": the id from an SMTP reply, a log line or a header goes straight to its page.
        if ($form['trace'] !== '') {
            if (preg_match(self::TRACE_ID, $form['trace']) === 1) {
                return Response::redirect("$base/" . rawurlencode($form['trace']));
            }
            $errors['trace'] = 'A trace id looks like tr_ followed by 26 letters and digits, and a dot and a number for one message.';
        }
        // A range that ends before it starts finds nothing: say why instead of "No message matches" (QA report 15).
        $since = $form['since'] !== '' ? MailTrace::time(self::apiTime($form['since'])) : null;
        $until = $form['until'] !== '' ? MailTrace::time(self::apiTime($form['until'])) : null;
        if ($since !== null && $until !== null && $since >= $until) {
            $errors['since'] = 'First event from must be before Until.';
        }
        $query = ['limit' => self::PAGE_SIZE];
        foreach (['recipient', 'sender', 'message_id', 'outcome'] as $name) {
            if ($form[$name] !== '') {
                $query[$name] = $form[$name];
            }
        }
        foreach (['since', 'until'] as $name) {
            if ($form[$name] !== '') {
                $query[$name] = self::apiTime($form[$name]);
            }
        }
        $cursor = $r->query['cursor'] ?? null;
        if (is_string($cursor) && $cursor !== '' && strlen($cursor) <= 512) {
            $query['cursor'] = $cursor;
        }
        // Someone outside the tenant learns nothing, not even that it exists; its members learn who may look.
        $parent = $this->pages->tenantContext($ctx, $tenant, 'mail_traces');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        $result = $errors === [] ? $ctx->call('mail_traces.search', ['tenant' => $tenant], $query) : new ApiResult(422, ['data' => [], 'next_cursor' => null]);
        if ($result->status === 422 && $errors === []) {
            $errors = FormInput::errors($result);
        } elseif (!$result->ok() && $result->status !== 422) {
            return $this->pages->failure($ctx, $result->status === 403 ? self::ownersOnly() : $result);
        }
        $rows = [];
        foreach ($result->ok() ? (array) $result->body['data'] : [] as $row) {
            $row = (array) $row;
            $rows[] = $row + ['href' => "$base/" . rawurlencode((string) $row['trace_id']), 'more' => max(0, (int) $row['recipient_count'] - count((array) $row['recipients']))];
        }
        $filters = array_filter(array_intersect_key($form, ['recipient' => 1, 'sender' => 1, 'message_id' => 1, 'outcome' => 1, 'since' => 1, 'until' => 1]), static fn (string $v): bool => $v !== '');
        $next = $result->ok() ? $result->body['next_cursor'] : null;
        return $this->pages->page($ctx, 'mail_traces/index.twig', [
            'title' => 'Mail traces of ' . $parent['name'],
            'active_nav' => Pages::tenantNav($ctx, $tenant),
            'parent' => $parent,
            'base' => $base,
            'form' => $form,
            'errors' => $errors,
            'searched' => $filters !== [],
            'rows' => $rows,
            'outcomes' => self::OUTCOME_LABELS,
            'filter_outcomes' => self::FILTER_LABELS,
            'next_href' => $next === null ? null : "$base?" . http_build_query($filters + ['cursor' => (string) $next]),
            'first_href' => isset($query['cursor']) ? "$base?" . http_build_query($filters) : null,
        ], $errors === [] ? 200 : 422);
    }

    /** @param array<string, string> $params */
    public function show(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $parent = $this->pages->tenantContext($ctx, $tenant, 'mail_traces');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        $result = $ctx->call('mail_traces.get', ['tenant' => $tenant, 'trace' => $params['trace']]);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, match ($result->status) {
                403 => self::ownersOnly(),
                404 => new ApiResult(404, ['detail' => 'No such trace here. Traces are kept for the tenant\'s trace retention (30 days unless set longer), and each tenant sees only its own messages.']),
                default => $result,
            });
        }
        $trace = self::plain($result->body);
        $view = self::view($trace, '/tenants/' . rawurlencode($tenant) . '/mailboxes');
        return $this->pages->page($ctx, 'mail_traces/show.twig', [
            'title' => 'Mail trace ' . $trace['trace_id'],
            'active_nav' => Pages::tenantNav($ctx, $tenant),
            'parent' => $parent,
            'base' => self::base($tenant),
            'trace' => $trace,
            'outcomes' => self::OUTCOME_LABELS,
            'unscanned_reasons' => self::UNSCANNED_REASONS,
            'virus_outcomes' => self::VIRUS_OUTCOMES,
            'sent_as' => $this->sentAs($ctx, $tenant, (string) $trace['trace_id']),
        ] + $view);
    }

    /**
     * The message(s) a submission through the mail server became (QA report 8): what a mailbox or an SMTP login
     * handed over for recipients elsewhere is sent as messages keyed by this trace. One opens its page; several (one
     * per recipient) open the list of their submission. Null when there are none or the person may not read them.
     *
     * @return array{href: string, count: int, label: string}|null
     */
    private function sentAs(UiContext $ctx, string $tenant, string $traceId): ?array
    {
        if (!str_contains($traceId, '.')) {
            return null;
        }
        $result = $ctx->call('messages.list', ['tenant' => $tenant], ['trace_id' => $traceId, 'limit' => 100, 'state' => 'all']);
        $data = $result->ok() ? array_values((array) $result->body['data']) : [];
        if ($data === []) {
            return null;
        }
        $first = (array) $data[0];
        $messages = '/tenants/' . rawurlencode($tenant) . '/messages';
        return count($data) === 1
            ? ['href' => "$messages/" . rawurlencode((string) $first['id']), 'count' => 1, 'label' => 'The message it was sent as']
            : ['href' => "$messages?submission_id=" . rawurlencode((string) $first['submission_id']), 'count' => count($data), 'label' => 'The ' . count($data) . ' messages it was sent as, one per recipient'];
    }

    /**
     * What the trace page shows, read from its events: the envelope, the checks, the verdict with its rules
     * (highest score first), where the message went, and the timeline with a line saying what each event was.
     * Every value is checked for its type: the data is what the mail server wrote, and a field it did not write
     * shows as nothing, never as an error.
     *
     * @param array<string, mixed> $trace
     * @param string $mailboxes the tenant's mailboxes page, which a stored copy links into
     * @return array<string, mixed>
     */
    public static function view(array $trace, string $mailboxes): array
    {
        $out = [
            'connection' => [], 'sender' => null, 'null_sender' => false, 'recipients' => [], 'size' => null,
            'spf' => null, 'dkim' => [], 'dmarc' => [], 'verdict' => null, 'virus' => null, 'delivered' => [], 'outcome' => null,
            'message_id' => null, 'reply' => null, 'first_at' => null, 'last_at' => null, 'timeline' => [],
        ];
        $outcomes = [];
        foreach (is_array($trace['events'] ?? null) ? $trace['events'] : [] as $e) {
            if (!is_array($e)) {
                continue;
            }
            $event = self::str($e['event'] ?? null);
            $data = is_array($e['data'] ?? null) ? $e['data'] : [];
            $address = is_string($e['address'] ?? null) ? $e['address'] : null;
            $at = self::str($e['at'] ?? null);
            $out['first_at'] ??= $at;
            $out['last_at'] = $at;
            switch ($event) {
                case 'connected':
                    $out['connection']['remote'] = self::str($data['remote_ip'] ?? null);
                    $out['connection']['listener'] = self::str($data['listener'] ?? null);
                    break;
                case 'tls':
                    $out['connection']['tls'] = trim(self::str($data['version'] ?? null) . ' ' . self::str($data['cipher'] ?? null));
                    break;
                case 'helo':
                    $out['connection']['helo'] = self::str($data['name'] ?? null);
                    break;
                case 'auth':
                    $out['connection']['auth'] = trim(self::str($data['mechanism'] ?? null) . ' ' . self::str($data['result'] ?? null));
                    break;
                case 'mail_from':
                    $out['sender'] = $address;
                    $out['null_sender'] = $address === null;
                    break;
                case 'rcpt':
                    $out['recipients'][] = ['address' => $address, 'code' => self::str($data['code'] ?? null), 'ok' => self::str($data['code'] ?? null) === '250', 'reason' => self::str($data['reason'] ?? null)];
                    break;
                case 'data_received':
                    $out['size'] = is_int($data['size'] ?? null) ? $data['size'] : null;
                    break;
                case 'spf':
                    $out['spf'] = ['result' => self::str($data['result'] ?? null), 'domain' => self::str($data['domain'] ?? null), 'identity' => self::str($data['identity'] ?? null), 'mechanism' => self::str($data['mechanism'] ?? null)];
                    break;
                case 'dkim':
                    foreach (is_array($data['signatures'] ?? null) ? $data['signatures'] : [] as $s) {
                        if (is_array($s)) {
                            $out['dkim'][] = ['domain' => self::str($s['domain'] ?? null), 'selector' => self::str($s['selector'] ?? null), 'algorithm' => self::str($s['algorithm'] ?? null), 'result' => self::str($s['result'] ?? null), 'reason' => self::str($s['reason'] ?? null)];
                        }
                    }
                    break;
                case 'dmarc':
                    foreach (is_array($data['results'] ?? null) ? $data['results'] : [] as $d) {
                        if (is_array($d)) {
                            $out['dmarc'][] = ['result' => self::str($d['result'] ?? null), 'from_domain' => self::str($d['from_domain'] ?? null), 'policy' => self::str($d['policy'] ?? null), 'disposition' => self::str($d['disposition'] ?? null), 'spf_aligned' => ($d['spf_aligned'] ?? null) === true, 'dkim_aligned' => ($d['dkim_aligned'] ?? null) === true, 'reason' => self::str($d['reason'] ?? null)];
                        }
                    }
                    break;
                case 'virus_verdict':
                    // the virus scan (docs/VIRUS-SCANNING.md section 8): the names only with infected
                    $out['virus'] = [
                        'result' => self::str($data['result'] ?? null),
                        'names' => MailTrace::names($data['names'] ?? null),
                        'scanner' => self::str($data['scanner'] ?? null),
                        'engine' => self::str($data['engine'] ?? null),
                        'signatures' => self::str($data['signatures'] ?? null),
                        'reason' => self::str($data['reason'] ?? null),
                        'took_ms' => is_int($data['took_ms'] ?? null) ? $data['took_ms'] : null,
                        'outcome' => self::str($data['outcome'] ?? null),
                        'direction' => self::str($data['direction'] ?? null),
                        'mixed' => ($data['mixed_policies'] ?? null) === true,
                    ];
                    break;
                case 'spam_verdict':
                    $rules = [];
                    foreach (is_array($data['rules'] ?? null) ? $data['rules'] : [] as $rule) {
                        if (is_array($rule) && self::str($rule['rule'] ?? null) !== '') {
                            $rules[] = ['rule' => self::str($rule['rule']), 'score' => self::str($rule['score'] ?? null)];
                        }
                    }
                    usort($rules, static fn (array $a, array $b): int => [(float) $b['score'], $a['rule']] <=> [(float) $a['score'], $b['rule']]);
                    $t = is_array($data['thresholds'] ?? null) ? $data['thresholds'] : [];
                    $out['verdict'] = [
                        'score' => self::str($data['score'] ?? null),
                        'outcome' => self::str($data['outcome'] ?? null),
                        'rules' => $rules,
                        'thresholds' => ['tag' => self::str($t['tag'] ?? null), 'quarantine' => self::str($t['quarantine'] ?? null), 'reject' => self::str($t['reject'] ?? null)],
                        'defects' => array_values(array_filter(array_map(self::str(...), is_array($data['defects'] ?? null) ? $data['defects'] : []), static fn (string $s): bool => $s !== '')),
                        // recipients of tenants with different policies (M1.11 part 2): each copy says its own outcome
                        'mixed' => ($data['mixed_policies'] ?? null) === true,
                    ];
                    $out['message_id'] = self::str($data['message_id'] ?? null) ?: null;
                    if (($data['mixed_policies'] ?? null) !== true && in_array($data['outcome'] ?? null, ['tag', 'quarantine'], true)) {
                        $outcomes[] = (string) $data['outcome'];
                    }
                    break;
                case 'accepted':
                case 'rejected':
                    $outcomes[] = $event;
                    $out['reply'] = trim(self::str($data['code'] ?? null) . ' ' . self::str($data['status'] ?? null) . ' ' . self::str($data['reason'] ?? null));
                    break;
                case 'stored':
                case 'quarantined':
                    $mailbox = self::str($data['mailbox'] ?? null);
                    $out['delivered'][] = [
                        'how' => $event,
                        'mailbox' => $mailbox,
                        'href' => $mailbox !== '' ? "$mailboxes/" . rawurlencode($mailbox) : null,
                        'folder' => self::str($data['folder'] ?? null),
                        'size' => is_int($data['blob_size'] ?? null) ? $data['blob_size'] : null,
                    ];
                    if (in_array($data['verdict'] ?? null, ['tag', 'quarantine'], true)) {
                        $outcomes[] = (string) $data['verdict'];
                    }
                    break;
            }
            $out['timeline'][] = [
                'at' => $at,
                'event' => $event,
                'label' => self::EVENT_LABELS[$event] ?? $event,
                'address' => $address,
                'says' => self::describe($event, $data, $address),
                'connection' => !str_contains(self::str($e['trace_id'] ?? null), '.'),
                'bad' => self::bad($event, $data),
                'raw' => (string) json_encode($data, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE),
            ];
        }
        foreach (['rejected', 'quarantine', 'tag', 'accepted'] as $o) {
            if (in_array($o, $outcomes, true)) {
                $out['outcome'] = $o;
                break;
            }
        }
        foreach ($out['dmarc'] as $i => $d) {
            $out['dmarc'][$i] = self::alignment($d, $out['spf'], $out['dkim']);
        }
        return $out;
    }

    /**
     * What the DMARC line of the trace says about alignment, in plain words (work item #709). With no DMARC policy,
     * mail servers before #709 did not work alignment out and wrote "not aligned" for both; for those the page works it
     * out from the SPF and DKIM results the trace holds, relaxed (the same domain, or one under the other). A pass for
     * another domain is named, so "not aligned" says why: typically SPF passes for the sending provider's bounce
     * domain (no custom MAIL FROM domain under the From domain) or a signature is the provider's own.
     *
     * @param array<string, mixed> $dmarc one entry of the view's dmarc list
     * @param array<string, string>|null $spf
     * @param list<array<string, string>> $dkim
     * @return array<string, mixed> the entry with spf_aligned and dkim_aligned settled and `notes`
     */
    public static function alignment(array $dmarc, ?array $spf, array $dkim): array
    {
        $from = strtolower(rtrim((string) $dmarc['from_domain'], '.'));
        $spfPass = $spf !== null && $spf['result'] === 'pass' && ($spf['identity'] === '' || $spf['identity'] === 'mailfrom') ? strtolower(rtrim($spf['domain'], '.')) : '';
        $dkimPass = array_values(array_unique(array_filter(array_map(
            static fn (array $s): string => $s['result'] === 'pass' ? strtolower(rtrim($s['domain'], '.')) : '',
            $dkim,
        ), static fn (string $d): bool => $d !== '')));
        $relaxed = static fn (string $a, string $b): bool => $a !== '' && $b !== '' && ($a === $b || str_ends_with($a, ".$b") || str_ends_with($b, ".$a"));
        if ($dmarc['result'] === 'none' && $from !== '') {
            $dmarc['spf_aligned'] = $dmarc['spf_aligned'] || $relaxed($spfPass, $from);
            foreach ($dkimPass as $d) {
                $dmarc['dkim_aligned'] = $dmarc['dkim_aligned'] || $relaxed($d, $from);
            }
        }
        $notes = [];
        if (!$dmarc['spf_aligned'] && $from !== '') {
            $notes[] = match (true) {
                $spfPass === '' => "SPF did not pass for the envelope sender, so it cannot align with $from.",
                // under the From domain, yet not aligned: the policy asks for strict alignment
                $relaxed($spfPass, $from) => "SPF passes for $spfPass, but the DMARC policy of $from asks for strict alignment (aspf=s): only $from itself counts.",
                default => "SPF passes for $spfPass, not for the From domain $from: mail goes out with that domain as its envelope sender (often the sending provider's bounce domain). A custom MAIL FROM domain under $from would align it.",
            };
        }
        if (!$dmarc['dkim_aligned'] && $from !== '') {
            $others = array_values(array_filter($dkimPass, static fn (string $d): bool => !$relaxed($d, $from)));
            $notes[] = match (true) {
                $dkimPass === [] => "No DKIM signature passed for $from.",
                $others === [] => 'DKIM passes for ' . implode(', ', $dkimPass) . ", but the DMARC policy of $from asks for strict alignment (adkim=s): only a signature of $from itself counts.",
                default => 'DKIM passes for ' . implode(', ', $others) . ", not for the From domain $from: no signature of $from (or a domain under it) passed.",
            };
        }
        $dmarc['notes'] = $notes;
        return $dmarc;
    }

    /**
     * One line saying what an event was, for the timeline.
     *
     * @param array<array-key, mixed> $data
     */
    public static function describe(string $event, array $data, ?string $address): string
    {
        $s = static fn (string $key): string => self::str($data[$key] ?? null);
        $reply = static fn (): string => trim($s('code') . ' ' . $s('status') . ' ' . $s('reason'));
        $line = match ($event) {
            'connected' => 'From ' . ($s('remote_ip') ?: 'an unknown address') . ($s('listener') !== '' ? ' on ' . $s('listener') : ''),
            'tls' => trim($s('version') . ' ' . $s('cipher')) . ($s('sni') !== '' ? ', for ' . $s('sni') : ''),
            'helo' => (($data['esmtp'] ?? null) === true ? 'EHLO ' . $s('name') : 'HELO ' . $s('name')) . self::describeHeloChecks($data),
            'rdns' => self::describeRdns($data),
            'dnsbl' => self::describeDnsbl($data),
            'auth' => trim($s('mechanism') . ': ' . $s('result'), ': '),
            'mail_from' => $address === null ? 'The null sender (a bounce or a notice)' : 'From ' . $address . ($s('declared_size') !== '' ? ', ' . $s('declared_size') . ' bytes declared' : ''),
            'spf' => trim($s('result') . ($s('domain') !== '' ? ' for ' . $s('domain') : '') . ($s('mechanism') !== '' ? ' (' . $s('mechanism') . ')' : '')),
            'rcpt' => trim(($address ?? 'A recipient') . ': ' . $reply()),
            'data_received' => $s('size') !== '' ? $s('size') . ' bytes' : '',
            'dkim' => implode('; ', array_map(static fn (mixed $sig): string => is_array($sig) ? trim(self::str($sig['result'] ?? null) . ' for ' . self::str($sig['domain'] ?? null)) : '', is_array($data['signatures'] ?? null) ? $data['signatures'] : [])) ?: 'No signature',
            'dmarc' => implode('; ', array_map(static fn (mixed $d): string => is_array($d) ? trim(self::str($d['result'] ?? null) . ' for ' . self::str($d['from_domain'] ?? null) . (self::str($d['policy'] ?? null) !== '' ? ', policy ' . self::str($d['policy'] ?? null) : '')) : '', is_array($data['results'] ?? null) ? $data['results'] : [])),
            'virus_verdict' => self::describeVirus($data),
            'spam_verdict' => 'Score ' . ($s('score') ?: '?') . ', ' . (self::OUTCOME_LABELS[$s('outcome')] ?? ($s('outcome') === 'accept' ? 'not spam' : ($s('outcome') === 'reject' ? 'refused' : $s('outcome')))),
            'accepted', 'rejected' => $reply(),
            'stored' => 'In ' . ($s('folder') ?: 'the inbox') . ($s('blob_size') !== '' ? ', ' . $s('blob_size') . ' bytes' : '') . ($s('via') === 'catch_all' ? ', through the domain\'s catch-all' : ''),
            'quarantined' => 'Held in quarantine' . ($s('blob_size') !== '' ? ', ' . $s('blob_size') . ' bytes' : ''),
            'released' => 'Released into ' . ($s('folder') ?: 'the inbox') . ($s('by') !== '' ? ' by ' . $s('by') : ''),
            'outbound_handed' => ($s('recipients') !== '' ? $s('recipients') . ' recipients' : '') . ($s('spooled') === 'yes' ? ' (after waiting)' : ''),
            'outbound_spooled' => 'The sending service did not answer; waiting' . ($s('recipients') !== '' ? ', ' . $s('recipients') . ' recipients' : ''),
            'outbound_refused_later' => 'Not sent: refused when handed on' . ($s('code') !== '' ? ' (' . $s('code') . ')' : ''),
            'outbound_expired' => 'Not sent: the sending service did not answer in time',
            'forward_queued', 'forward_sent', 'forward_waiting', 'forward_failed', 'forward_skipped' => self::describeForward($event, $data, $address),
            'flagged_spam', 'flagged_ham' => self::describeFlag($data),
            'discarded' => $s('reason') === 'mailbox_erased' ? 'The mailbox was erased after the message was accepted for it' : '',
            default => '',
        };
        return mb_substr($line, 0, 300);
    }

    /**
     * A forward to the mailbox's outside address in one line (#1755): where it goes, the mail server that answered, its
     * reply, and why it waits or was not sent.
     *
     * @param array<array-key, mixed> $data
     */
    private static function describeForward(string $event, array $data, ?string $address): string
    {
        $s = static fn (string $key): string => self::str($data[$key] ?? null);
        $to = 'To ' . ($address ?? ($s('domain') ?: 'the outside address'));
        $host = $s('host') !== '' ? ', ' . $s('host') : '';
        $reply = trim($s('code') . ' ' . $s('status'));
        $reply = $reply !== '' ? " ($reply)" : '';
        $attempts = is_int($data['attempts'] ?? null) && $data['attempts'] > 0 ? ', ' . $data['attempts'] . ($data['attempts'] === 1 ? ' try' : ' tries') : '';
        $reason = self::FORWARD_REASONS[$s('reason')] ?? $s('reason');
        return match ($event) {
            'forward_queued' => $to . ($s('size') !== '' ? ', ' . $s('size') . ' bytes' : ''),
            'forward_sent' => $to . $host . $reply . ($s('tls') !== '' ? ', ' . $s('tls') : '') . $attempts,
            'forward_waiting' => $to . $host . ($reason !== '' ? ': ' . $reason : '') . $reply . $attempts . ($s('next_at') !== '' ? ', next at ' . $s('next_at') : ''),
            'forward_failed' => $to . $host . ($reason !== '' ? ': ' . $reason : '') . $reply . $attempts . '. The mailbox has its copy and a notice',
            default => $to . ($s('reason') !== '' ? ': ' . (self::FORWARD_SKIPPED[$s('reason')] ?? $s('reason')) : ''),
        };
    }

    /**
     * What the HELO name says (#1554), after it: nothing for an event from before the checks.
     *
     * @param array<array-key, mixed> $data
     */
    private static function describeHeloChecks(array $data): string
    {
        $notes = [];
        if (($data['fqdn'] ?? null) === false && ($data['is_ip_literal'] ?? null) === false) {
            $notes[] = 'not a full domain name';
        }
        if (($data['our_name'] ?? null) === true) {
            $notes[] = "this server's own name, from another host";
        }
        $notes[] = match ($data['matches_rdns'] ?? null) {
            true => 'matches the reverse DNS name',
            false => 'does not match the reverse DNS name',
            default => '',
        };
        $notes = array_values(array_filter($notes));
        return $notes === [] ? '' : ' (' . implode('; ', $notes) . ')';
    }

    /**
     * A reverse DNS check in words (#1554): "mail.example.net, which resolves back to the address".
     *
     * @param array<array-key, mixed> $data
     */
    public static function describeRdns(array $data): string
    {
        $name = self::str($data['name'] ?? null);
        $line = match (self::str($data['result'] ?? null)) {
            'pass' => $name . ', which resolves back to the address',
            'mismatch' => ($name !== '' ? $name . ', which does not' : 'A name that does not') . ' resolve back to the address',
            'none' => 'The address has no reverse DNS name',
            'temperror' => 'Not known: the DNS lookup failed or took too long' . ($name !== '' ? " (first name $name)" : ''),
            default => '',
        };
        return $line . (is_int($data['ms'] ?? null) && $line !== '' ? ', ' . $data['ms'] . ' ms' : '');
    }

    /**
     * The blocklists' answers in words (#1554): which listed the client, which failed, and what was done.
     *
     * @param array<array-key, mixed> $data
     */
    public static function describeDnsbl(array $data): string
    {
        $listed = [];
        $failed = [];
        foreach (is_array($data['zones'] ?? null) ? $data['zones'] : [] as $z) {
            if (!is_array($z)) {
                continue;
            }
            $zone = self::str($z['zone'] ?? null);
            if (($z['listed'] ?? null) === true) {
                $codes = array_filter(is_array($z['codes'] ?? null) ? $z['codes'] : [], 'is_string');
                $listed[] = $zone . ($codes !== [] ? ' (' . implode(', ', $codes) . ')' : '');
            } elseif (self::str($z['error'] ?? null) !== '') {
                $failed[] = $zone . ': ' . self::str($z['error'] ?? null);
            }
        }
        $line = $listed === [] ? 'Not listed' : 'Listed by ' . implode(', ', $listed);
        $line .= match (self::str($data['action'] ?? null)) {
            'reject' => ', refused at the recipients',
            'score' => ', added to the spam score',
            'log' => ', recorded only',
            default => '',
        };
        return $line . ($failed !== [] ? '; ' . implode('; ', $failed) : '');
    }

    /**
     * A virus scan in one line (V5), as "Virus scan: infected, Eicar-Test-Signature (ClamAV 1.5.5, signatures 28196),
     * 23 ms, refused": the result, what was found or why it was not scanned, the engine, the time and what was done.
     *
     * @param array<array-key, mixed> $data
     */
    public static function describeVirus(array $data): string
    {
        $result = self::str($data['result'] ?? null);
        $names = MailTrace::names($data['names'] ?? null);
        $engine = self::str($data['engine'] ?? null) ?: self::str($data['scanner'] ?? null);
        $signatures = self::str($data['signatures'] ?? null);
        $reason = self::str($data['reason'] ?? null);
        $line = ($result ?: 'no result')
            . ($result === 'infected' && $names !== [] ? ', ' . implode(', ', $names) : '')
            . ($result === 'unscanned' && $reason !== '' ? ' (' . (self::UNSCANNED_REASONS[$reason] ?? $reason) . ')' : '')
            . ($engine !== '' ? ' (' . $engine . ($signatures !== '' ? ', signatures ' . $signatures : '') . ')' : '')
            . (is_int($data['took_ms'] ?? null) ? ', ' . $data['took_ms'] . ' ms' : '');
        $outcome = self::VIRUS_OUTCOMES[self::str($data['outcome'] ?? null)] ?? '';
        $direction = self::str($data['direction'] ?? null) === 'outbound' ? 'sent mail' : '';
        return $line . ($outcome !== '' ? ', ' . $outcome : '') . ($direction !== '' ? ' (' . $direction . ')' : '');
    }

    /**
     * A Junk or Not-junk action (M6.2): how the user did it, and over which protocol; it teaches the tenant's
     * learning filter.
     *
     * @param array<array-key, mixed> $data
     */
    private static function describeFlag(array $data): string
    {
        $folder = static fn (string $role): string => match ($role) {
            'inbox' => 'the inbox', 'junk' => 'Junk', 'trash' => 'Trash', 'archive' => 'Archive', 'sent' => 'Sent', 'drafts' => 'Drafts',
            default => 'a folder',
        };
        $from = self::str($data['from'] ?? null);
        $to = self::str($data['to'] ?? null);
        $how = match (self::str($data['via'] ?? null)) {
            'move' => 'Moved from ' . $folder($from) . ' to ' . $folder($to),
            'copy' => 'Copied from ' . $folder($from) . ' to ' . $folder($to),
            'keyword' => 'Flagged in ' . $folder($to),
            default => 'Judged by the user',
        };
        $protocol = self::str($data['protocol'] ?? null);
        return $how . (in_array($protocol, ['imap', 'jmap'], true) ? ' over ' . strtoupper($protocol) : '');
    }

    /** An event that went against the message: a refused recipient or reply, a failed check, quarantine. @param array<array-key, mixed> $data */
    private static function bad(string $event, array $data): bool
    {
        return match ($event) {
            'rejected', 'quarantined', 'forward_failed' => true,
            'virus_verdict' => in_array($data['result'] ?? null, ['infected', 'unscanned'], true),
            'rcpt' => self::str($data['code'] ?? null) !== '250',
            'spf' => in_array($data['result'] ?? null, ['fail', 'softfail', 'permerror', 'temperror'], true),
            'auth' => ($data['result'] ?? null) !== null && ($data['result'] ?? null) !== 'ok' && ($data['result'] ?? null) !== 'success',
            default => false,
        };
    }

    /** A scalar as text, anything else as nothing; never longer than the page needs. */
    private static function str(mixed $v): string
    {
        return match (true) {
            is_string($v) => mb_substr($v, 0, 500),
            is_int($v), is_float($v) => (string) $v,
            is_bool($v) => $v ? 'yes' : 'no',
            default => '',
        };
    }

    /** The API's answer as plain arrays (its event data arrives as objects). @return array<string, mixed> */
    private static function plain(mixed $body): array
    {
        $plain = json_decode((string) json_encode($body), true);
        return is_array($plain) ? $plain : [];
    }

    /** @return array{recipient: string, sender: string, message_id: string, outcome: string, since: string, until: string, trace: string} */
    private static function form(Request $r): array
    {
        $get = static function (string $name, int $max) use ($r): string {
            $v = $r->query[$name] ?? '';
            return is_string($v) ? mb_substr(trim($v), 0, $max) : '';
        };
        return [
            'recipient' => $get('recipient', self::TEXT_FIELDS['recipient'] + 1),
            'sender' => $get('sender', self::TEXT_FIELDS['sender'] + 1),
            'message_id' => trim($get('message_id', self::TEXT_FIELDS['message_id'] + 3), '<>'),
            'outcome' => $get('outcome', 16),
            'since' => $get('since', 40),
            'until' => $get('until', 40),
            'trace' => $get('trace', 64),
        ];
    }

    /** A time from the form's datetime-local box, read as UTC, in the API's form; anything else as typed. */
    private static function apiTime(string $v): string
    {
        return match (1) {
            preg_match('/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/', $v) => "$v:00Z",
            preg_match('/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}$/', $v) => "{$v}Z",
            preg_match('/^\d{4}-\d{2}-\d{2}$/', $v) => "{$v}T00:00:00Z",
            default => $v,
        };
    }

    private static function ownersOnly(): ApiResult
    {
        return new ApiResult(403, ['detail' => 'You may not read this tenant\'s mail traces: they name who wrote to whom. Ask an owner of the tenant.']);
    }

    private static function base(string $tenant): string
    {
        return '/tenants/' . rawurlencode($tenant) . '/mail-traces';
    }
}
