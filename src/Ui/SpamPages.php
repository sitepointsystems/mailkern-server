<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\MailServer\SpamPolicy;
use Mailkern\Tenancy\Scope;

/**
 * The spam policy and allow and block list screens (M5.5; docs/MAILSERVER.md section 4): a tenant's *Spam* tab shows
 * the score from which received mail is tagged, quarantined or refused, and the senders allowed or blocked for the
 * whole tenant or for one mailbox. Everything goes through spam_policy.get and .update and sender_rules.list, .create
 * and .delete: everyone with spam:read sees the page, and only spam:write (owners and operators) gets the forms.
 * Since M5.6 it also has the switch for DMARC aggregate reports out (spam_policy.update's dmarc_reports) and the
 * latest reports (dmarc_reports.list), and since M6.4 the quarantine digest's frequency (spam_policy.update's
 * quarantine_digest) and the latest digests (quarantine_digests.list, for those with quarantine:read).
 */
final class SpamPages
{
    /** A save from a version that moved on: the words of a stale tenant edit (ResourcePages::update). */
    public const string STALE = 'Someone changed this spam policy after you opened it. Check the values below and save again.';
    /** The same for the DMARC report and digest switches, which have no values of their own to check. */
    public const string STALE_TOGGLE = 'Someone changed this spam policy after you opened it. Check it below and change it again.';
    public const array OUTCOME_LABELS = ['tag' => 'Tag', 'quarantine' => 'Quarantine', 'reject' => 'Refuse'];
    public const array BAND_LABELS = [
        'inbox' => 'Delivered to the Inbox',
        'tag' => 'Delivered to Junk, marked as spam',
        'quarantine' => 'Held in quarantine, outside the mailbox',
        'reject' => 'Refused while the sender is still connected',
    ];
    public const array ACTION_LABELS = ['allow' => 'Allow', 'block' => 'Block'];
    /** A tenant's rules at most, as the API documents it (sender_rules.create, 409 limit_reached); SpamPagesTest holds it to the service's. */
    public const int RULE_MAX = 200;
    /** The latest DMARC aggregate reports the page shows (M5.6); the API pages through them all. */
    public const int REPORTS_SHOWN = 10;
    public const array REPORT_STATE_LABELS = ['sent' => 'Sent', 'skipped' => 'Not sent', 'failed' => 'Failed'];
    /** The quarantine digest's choices (M6.4) and the latest digests the page shows; the API pages through them all. */
    public const array DIGEST_LABELS = ['off' => 'Off', 'daily' => 'Daily', 'weekly' => 'Weekly'];
    public const array DIGEST_STATE_LABELS = ['sent' => 'Delivered', 'skipped' => 'Not delivered'];
    public const int DIGESTS_SHOWN = 10;
    /** The DMARC and TLS reports read in (M6.5) the page shows; the API pages through them all. */
    public const int INBOUND_SHOWN = 10;
    public const array INBOUND_KINDS = ['dmarc' => 'DMARC', 'tlsrpt' => 'TLS'];
    /** The mailbox picker reads at most this many pages of 100 mailboxes. */
    private const int MAILBOX_PAGES = 10;

    /**
     * The virus policy's four settings (docs/VIRUS-SCANNING.md section 3, slice V5): each choice in words, with what it
     * does to mail, the scanner being away included, for the Virus scanning card and its modal.
     */
    public const array VIRUS_CHOICES = [
        'virus_scan' => [
            'label' => 'Received mail',
            'choices' => [
                'on' => ['Scan it', 'Each message received from other servers is scanned before the mail server answers the sender.'],
                'off' => ['Do not scan it', 'Received mail is delivered as before, a message with a virus too. While the scanner is away, nothing waits for it.'],
            ],
        ],
        'virus_action' => [
            'label' => 'A message with a virus',
            'choices' => [
                'reject' => ['Refuse it', 'The sender\'s server is told at once (550) and tells its user. Nothing is stored and no one here sees it.'],
                'quarantine' => ['Hold it in quarantine', 'It is taken and held outside the mailbox. An owner can release it after a second confirmation; the digest lists it as held for a virus.'],
            ],
        ],
        'virus_unscanned' => [
            'label' => 'While the scanner is away',
            'choices' => [
                'defer' => ['Make the sender try again later', 'The sender\'s server is told to retry (451) and keeps the message, usually for days: received mail arrives late, none is lost. Sent mail stays in the mail program\'s outbox and is sent once the scanner is back.'],
                'accept' => ['Deliver it unscanned', 'Mail arrives on time, with the field X-Mailkern-Virus: unscanned. Sent mail goes out unscanned. A virus that comes in then is not caught.'],
            ],
        ],
        'virus_outbound' => [
            'label' => 'Sent mail',
            'choices' => [
                'on' => ['Scan it', 'Each message a mailbox sends is scanned before it leaves. One with a virus is refused (554), and the mailbox\'s page counts it: a sign that the mailbox or the computer behind it is compromised.'],
                'off' => ['Do not scan it', 'Sent mail goes out without a scan.'],
            ],
        ],
    ];
    public const array SCANNER_STATE_LABELS = ['ok' => 'Working', 'unreachable' => 'Not reachable', 'unknown' => 'Not known', 'off' => 'Not available'];
    /** The days the card counts scans over, today included. */
    public const int VIRUS_DAYS = 7;

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', '/tenants/{tenant}/spam', 'index'],
            ['POST', '/tenants/{tenant}/spam/policy', 'savePolicy'],
            ['POST', '/tenants/{tenant}/spam/dmarc-reports', 'saveDmarcReports'],
            ['POST', '/tenants/{tenant}/spam/quarantine-digest', 'saveDigest'],
            ['GET', '/tenants/{tenant}/spam/virus', 'virusModal'],
            ['POST', '/tenants/{tenant}/spam/virus', 'saveVirus'],
            ['GET', '/tenants/{tenant}/spam/inbound-reports/{report}', 'inboundReport'],
            ['POST', '/tenants/{tenant}/spam/rules', 'createRule'],
            ['GET', '/tenants/{tenant}/spam/rules/{rule}/delete', 'deleteModal'],
            ['POST', '/tenants/{tenant}/spam/rules/{rule}/delete', 'deleteRule'],
        ];
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->render($r, $params['tenant'], $ctx);
    }

    /**
     * Sets all three thresholds from the form, with the version the page showed: a change made meanwhile is never
     * overwritten. "Off" sends null for that outcome; "Use the defaults" sends 5, 10 and 15.
     *
     * @param array<string, string> $params
     */
    public function savePolicy(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $form = self::policyForm($r);
        $body = [];
        if ($r->formString('defaults') === '1') {
            $body = array_map(SpamPolicy::points(...), SpamPolicy::DEFAULTS);
        } else {
            foreach (SpamPolicy::OUTCOMES as $key) {
                $body[$key] = $form["{$key}_off"] === '1' ? null : self::number($form[$key]);
            }
            // #1555: empty is off
            $body['subject_tag'] = $form['subject_tag'] === '' ? null : $form['subject_tag'];
        }
        $result = $ctx->call('spam_policy.update', ['tenant' => $tenant], [], $body, ['if-match' => '"v' . (int) $r->formString('_version') . '"']);
        if ($result->status === 422) {
            return $this->render($r, $tenant, $ctx, policyForm: $form, policyErrors: self::policyErrors($result));
        }
        if ($result->status === 412) {
            // The same answer as a stale tenant edit (QA "looked odd" list): the form again, with the policy as it is now.
            return $this->render($r, $tenant, $ctx, policyErrors: ['' => self::STALE], status: 412);
        }
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', self::refusal($result));
        } else {
            $this->pages->notify($ctx, 'ok', 'Spam policy saved. The mail server applies it to new mail within a minute.');
        }
        return Response::redirect(self::base($tenant));
    }

    /**
     * Turns DMARC aggregate reports out on or off (M5.6) through spam_policy.update, with the version the page showed.
     *
     * @param array<string, string> $params
     */
    public function saveDmarcReports(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $on = $r->formString('dmarc_reports') === '1';
        $result = $ctx->call('spam_policy.update', ['tenant' => $tenant], [], ['dmarc_reports' => $on], ['if-match' => '"v' . (int) $r->formString('_version') . '"']);
        if ($result->status === 412) {
            $this->pages->notify($ctx, 'error', self::STALE_TOGGLE);
        } elseif (!$result->ok()) {
            $this->pages->notify($ctx, 'error', self::refusal($result));
        } else {
            $this->pages->notify($ctx, 'ok', $on
                ? 'DMARC reports are on. The first report goes out after the next whole day (UTC), from dmarc-reports@ your oldest verified sending domain.'
                : 'DMARC reports are off. No more reports are sent.');
        }
        return Response::redirect(self::base($tenant));
    }

    /**
     * Sets how often each mailbox gets a quarantine digest (M6.4) through spam_policy.update, with the version the
     * page showed.
     *
     * @param array<string, string> $params
     */
    public function saveDigest(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $frequency = $r->formString('quarantine_digest');
        $result = $ctx->call('spam_policy.update', ['tenant' => $tenant], [], ['quarantine_digest' => $frequency], ['if-match' => '"v' . (int) $r->formString('_version') . '"']);
        if ($result->status === 412) {
            $this->pages->notify($ctx, 'error', self::STALE_TOGGLE);
        } elseif (!$result->ok()) {
            $this->pages->notify($ctx, 'error', self::refusal($result));
        } else {
            $this->pages->notify($ctx, 'ok', match ($frequency) {
                'daily' => 'Quarantine digests are daily. After each day (UTC) with held mail, each mailbox concerned gets one in its Inbox.',
                'weekly' => 'Quarantine digests are weekly. After each week (Monday to Sunday, UTC) with held mail, each mailbox concerned gets one in its Inbox.',
                default => 'Quarantine digests are off. No more are delivered.',
            });
        }
        return Response::redirect(self::base($tenant));
    }

    /**
     * The virus policy's modal (V5): the four settings, each choice saying what it does to mail, the scanner being
     * away included. Without a scanner on the platform the settings are kept, so they can still be set for later.
     *
     * @param array<string, string> $params
     */
    public function virusModal(Request $r, array $params, UiContext $ctx): Response
    {
        $policy = $ctx->call('spam_policy.get', ['tenant' => $params['tenant']]);
        return $this->pages->fragment($ctx, 'modals/virus_policy.twig', [
            'policy' => $policy->ok() ? $policy->body : null,
            'error' => $policy->ok() ? null : self::refusal($policy),
            'choices' => self::VIRUS_CHOICES,
            'action' => self::base($params['tenant']) . '/virus',
        ]);
    }

    /**
     * Saves the four virus settings through spam_policy.update, with the version the modal showed.
     *
     * @param array<string, string> $params
     */
    public function saveVirus(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $body = [];
        foreach (array_keys(self::VIRUS_CHOICES) as $key) {
            $body[$key] = $r->formString($key);
        }
        $result = $ctx->call('spam_policy.update', ['tenant' => $tenant], [], $body, ['if-match' => '"v' . (int) $r->formString('_version') . '"']);
        if ($result->status === 412) {
            $this->pages->notify($ctx, 'error', self::STALE_TOGGLE);
        } elseif (!$result->ok()) {
            $this->pages->notify($ctx, 'error', $result->status === 422 ? 'Choose one of the offered settings for each.' : self::refusal($result));
        } else {
            $this->pages->notify($ctx, 'ok', 'Virus scanning settings saved. The mail server applies them to new mail within a minute.');
        }
        return Response::redirect(self::base($tenant));
    }

    /**
     * The Virus scanning card's figures (V5): the scanner's state (virus_scanner.get), and the scans of the last
     * VIRUS_DAYS days from the usage metrics, for those with usage:read. Either may be missing; the card says so.
     *
     * @return array{scanner: ?array<string, mixed>, counts: ?array<string, int>, days: int}
     */
    private function virus(UiContext $ctx, string $tenant): array
    {
        $scanner = $ctx->call('virus_scanner.get', [], ['tenant' => $tenant]);
        $counts = null;
        if ($ctx->can(Scope::USAGE_READ, $tenant)) {
            $range = $ctx->call('usage.list', [], ['tenant' => $tenant, 'metric' => \Mailkern\Usage\UsageRecorder::VIRUS_SCANNED, 'limit' => 1]);
            if ($range->ok()) {
                $to = new \DateTimeImmutable((string) $range->body['to'], new \DateTimeZone('UTC'));
                $all = $ctx->call('usage.list', [], ['tenant' => $tenant, 'from' => $to->modify('-' . (self::VIRUS_DAYS - 1) . ' days')->format('Y-m-d'), 'to' => $to->format('Y-m-d'), 'limit' => 1]);
                if ($all->ok()) {
                    $counts = [];
                    foreach (\Mailkern\Usage\UsageRecorder::VIRUS_METRICS as $metric) {
                        $counts[$metric] = (int) ($all->body['totals'][$metric] ?? 0);
                    }
                }
            }
        }
        return ['scanner' => $scanner->ok() ? $scanner->body : null, 'counts' => $counts, 'days' => self::VIRUS_DAYS];
    }

    /** @param array<string, string> $params */
    public function createRule(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $form = ['sender' => trim($r->formString('sender')), 'action' => $r->formString('action'), 'mailbox' => $r->formString('mailbox')];
        $result = $ctx->call('sender_rules.create', ['tenant' => $tenant], [], [
            'sender' => $form['sender'],
            'action' => $form['action'],
            'mailbox_id' => $form['mailbox'] === '' ? null : $form['mailbox'],
        ]);
        if ($result->status === 422 || $result->status === 409) {
            $errors = [];
            foreach (FormInput::errors($result) as $field => $message) {
                $errors[$field === 'mailbox_id' ? 'mailbox' : $field] = $message;
            }
            return $this->render($r, $tenant, $ctx, ruleForm: $form, ruleErrors: $errors);
        }
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', self::refusal($result));
            return Response::redirect(self::base($tenant));
        }
        $rule = $result->body;
        $this->pages->notify($ctx, 'ok', sprintf(
            '%s is now %s for %s. The mail server applies it to new mail within a minute.',
            (string) $rule['sender'],
            $rule['action'] === 'block' ? 'blocked' : 'allowed',
            $rule['mailbox_id'] === null ? 'the whole tenant' : 'this mailbox',
        ));
        $filter = $r->formString('filter');
        return Response::redirect(self::base($tenant) . (self::validFilter($filter) && $filter !== '' ? '?' . http_build_query(['mailbox' => $filter]) : ''));
    }

    /**
     * Delete opens from the row menu and says what happens first.
     *
     * @param array<string, string> $params
     */
    public function deleteModal(Request $r, array $params, UiContext $ctx): Response
    {
        $list = $ctx->call('sender_rules.list', ['tenant' => $params['tenant']]);
        $rule = null;
        foreach ($list->ok() ? (array) $list->body['data'] : [] as $row) {
            if (($row['id'] ?? null) === $params['rule']) {
                $rule = (array) $row;
            }
        }
        return $this->pages->fragment($ctx, 'modals/sender_rule_delete.twig', [
            'rule' => $rule,
            'error' => $list->ok() ? ($rule === null ? 'This rule no longer exists.' : null) : self::refusal($list),
            'action' => self::base($params['tenant']) . '/rules/' . rawurlencode($params['rule']) . '/delete',
        ]);
    }

    /** @param array<string, string> $params */
    public function deleteRule(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('sender_rules.delete', ['tenant' => $params['tenant'], 'rule' => $params['rule']]);
        $result->ok()
            ? $this->pages->notify($ctx, 'ok', 'Rule deleted. Within a minute the sender\'s mail is judged by its score again.')
            : $this->pages->notify($ctx, 'error', self::refusal($result));
        return Response::redirect(self::base($params['tenant']));
    }

    /**
     * The page, with the forms as the person left them when one was refused (422 then).
     *
     * @param array<string, string>|null $policyForm
     * @param array<string, string> $policyErrors
     * @param array<string, string>|null $ruleForm
     * @param array<string, string> $ruleErrors
     */
    private function render(Request $r, string $tenant, UiContext $ctx, ?array $policyForm = null, array $policyErrors = [], ?array $ruleForm = null, array $ruleErrors = [], ?int $status = null): Response
    {
        $base = self::base($tenant);
        $parent = $this->pages->tenantContext($ctx, $tenant, 'spam');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        $policy = $ctx->call('spam_policy.get', ['tenant' => $tenant]);
        $rules = $policy->ok() ? $ctx->call('sender_rules.list', ['tenant' => $tenant]) : $policy;
        if (!$rules->ok()) {
            return $this->pages->failure($ctx, $rules);
        }
        $p = $policy->body;
        $reports = $ctx->call('dmarc_reports.list', ['tenant' => $tenant], ['limit' => self::REPORTS_SHOWN]);
        $reportRows = $reports->ok() ? array_values(array_map(static fn (mixed $row): array => (array) $row, (array) $reports->body['data'])) : [];
        // the digests list mailboxes' periods, which only those with quarantine:read see
        $digests = $ctx->can(Scope::QUARANTINE_READ, $tenant) ? $ctx->call('quarantine_digests.list', ['tenant' => $tenant], ['limit' => self::DIGESTS_SHOWN]) : null;
        $digestRows = $digests !== null && $digests->ok() ? array_values(array_map(static fn (mixed $row): array => (array) $row, (array) $digests->body['data'])) : null;
        $inbound = $ctx->call('inbound_reports.list', ['tenant' => $tenant], ['limit' => self::INBOUND_SHOWN]);
        $inboundRows = $inbound->ok() ? array_values(array_map(static fn (mixed $row): array => (array) $row, (array) $inbound->body['data'])) : [];
        $allRules =array_values(array_map(static fn (mixed $row): array => (array) $row, (array) $rules->body['data']));

        $filter = $r->query['mailbox'] ?? $r->formString('filter');
        $filter = is_string($filter) && self::validFilter($filter) ? $filter : '';
        $needed = array_values(array_unique(array_filter([...array_column($allRules, 'mailbox_id'), str_starts_with($filter, 'mbx_') ? $filter : null])));
        [$mailboxes, $complete] = $this->mailboxes($ctx, $tenant, $needed);

        $rows = [];
        foreach ($allRules as $rule) {
            $mailboxId = $rule['mailbox_id'] ?? null;
            if (($filter === 'tenant' && $mailboxId !== null) || (str_starts_with($filter, 'mbx_') && $mailboxId !== $filter)) {
                continue;
            }
            $rows[] = $rule + [
                'mailbox_address' => $mailboxId === null ? null : ($mailboxes[$mailboxId]['address'] ?? $mailboxId),
                'mailbox_href' => $mailboxId === null ? null : '/tenants/' . rawurlencode($tenant) . '/mailboxes/' . rawurlencode((string) $mailboxId),
                'mailbox_deleted' => $mailboxId !== null && ($mailboxes[$mailboxId]['deleted'] ?? false),
                'delete' => "$base/rules/" . rawurlencode((string) $rule['id']) . '/delete',
            ];
        }
        $filters = ['' => 'All rules', 'tenant' => 'Whole tenant'];
        foreach ($needed as $id) {
            $filters[$id] = $mailboxes[$id]['address'] ?? $id;
        }
        $choices = ['' => 'The whole tenant'];
        foreach ($mailboxes as $id => $m) {
            if (!$m['deleted']) {
                $choices[$id] = $m['address'];
            }
        }

        $policyForm ??= self::policyValues($p);
        $ruleForm ??= ['sender' => '', 'action' => 'block', 'mailbox' => str_starts_with($filter, 'mbx_') ? $filter : ''];
        return $this->pages->page($ctx, 'spam/index.twig', [
            'title' => 'Spam of ' . $parent['name'],
            'active_nav' => Pages::tenantNav($ctx, $tenant),
            'parent' => $parent,
            'base' => $base,
            'can_write' => $ctx->can(Scope::SPAM_WRITE, $tenant),
            'policy' => $p,
            'bands' => self::bands($p),
            'outcomes' => self::OUTCOME_LABELS,
            'defaults' => array_map(SpamPolicy::points(...), SpamPolicy::DEFAULTS),
            'policy_form' => $policyForm,
            'policy_errors' => $policyErrors,
            'dmarc_reports' => $reportRows,
            'report_states' => self::REPORT_STATE_LABELS,
            'digest_labels' => self::DIGEST_LABELS,
            'digest_states' => self::DIGEST_STATE_LABELS,
            'digests' => $digestRows,
            'inbound_reports' => $inboundRows,
            'inbound_kinds' => self::INBOUND_KINDS,
            'quarantine_base' => '/tenants/' . rawurlencode($tenant) . '/quarantine',
            'rules' => $rows,
            'rule_count' => count($allRules),
            'rule_max' => self::RULE_MAX,
            'filter' => $filter,
            'filters' => $filters,
            'actions' => self::ACTION_LABELS,
            'mailbox_choices' => $choices,
            'mailboxes_complete' => $complete,
            'rule_form' => $ruleForm,
            'rule_errors' => $ruleErrors,
            'virus' => $this->virus($ctx, $tenant),
            'virus_choices' => self::VIRUS_CHOICES,
            'scanner_states' => self::SCANNER_STATE_LABELS,
            'usage_labels' => \Mailkern\Usage\UsageRecorder::LABELS,
        ], $status ?? ($policyErrors === [] && $ruleErrors === [] ? 200 : 422));
    }

    /**
     * The tenant's mailboxes by id, deleted ones too (a rule keeps naming its mailbox), through mailboxes.list: at
     * most MAILBOX_PAGES pages; a mailbox a rule or the filter names beyond them is read on its own. The second value
     * says whether every mailbox was read. Without mailboxes:read the map is empty and the rules show ids.
     *
     * @param list<string> $needed
     * @return array{0: array<string, array{address: string, deleted: bool}>, 1: bool}
     */
    private function mailboxes(UiContext $ctx, string $tenant, array $needed): array
    {
        $out = [];
        $cursor = null;
        $complete = false;
        for ($page = 0; $page < self::MAILBOX_PAGES; $page++) {
            $query = ['state' => 'all', 'limit' => 100] + ($cursor === null ? [] : ['cursor' => $cursor]);
            $result = $ctx->call('mailboxes.list', ['tenant' => $tenant], $query);
            if (!$result->ok()) {
                return [$out, false];
            }
            foreach ((array) $result->body['data'] as $m) {
                $m = (array) $m;
                $out[(string) $m['id']] = ['address' => (string) $m['address'], 'deleted' => ($m['deleted_at'] ?? null) !== null];
            }
            $cursor = $result->body['next_cursor'] ?? null;
            if ($cursor === null) {
                $complete = true;
                break;
            }
        }
        foreach ($needed as $id) {
            if (!isset($out[$id])) {
                $one = $ctx->call('mailboxes.get', ['tenant' => $tenant, 'mailbox' => $id]);
                if ($one->ok()) {
                    $out[$id] = ['address' => (string) $one->body['address'], 'deleted' => ($one->body['deleted_at'] ?? null) !== null];
                }
            }
        }
        uasort($out, static fn (array $a, array $b): int => strcmp($a['address'], $b['address']));
        return [$out, $complete];
    }

    /**
     * What happens to a message by its score under a policy: the bands from the Inbox up to the strictest outcome
     * that is on, each with the score it starts at (null: any) and the score it ends below (null: no end).
     *
     * @param array<string, mixed> $policy the API's spam_policy
     * @return list<array{outcome: string, label: string, from: int|float|null, below: int|float|null}>
     */
    public static function bands(array $policy): array
    {
        $bands = [];
        $outcome = 'inbox';
        $from = null;
        foreach (SpamPolicy::OUTCOMES as $key) {
            $at = $policy[$key] ?? null;
            if (!is_int($at) && !is_float($at)) {
                continue;
            }
            $bands[] = ['outcome' => $outcome, 'label' => self::BAND_LABELS[$outcome], 'from' => $from, 'below' => $at];
            [$outcome, $from] = [$key, $at];
        }
        $bands[] = ['outcome' => $outcome, 'label' => self::BAND_LABELS[$outcome], 'from' => $from, 'below' => null];
        return $bands;
    }

    /**
     * A threshold as the form gives it: a number with a dot or a comma becomes points for the API; anything else is
     * sent as it is, so the API refuses it with its own reason.
     */
    private static function number(string $raw): int|float|string
    {
        $s = str_replace(',', '.', trim($raw));
        if (preg_match('/^\d{1,4}$/', $s) === 1) {
            return (int) $s;
        }
        if (preg_match('/^\d{0,4}\.\d{1,6}$/', $s) === 1) {
            return (float) $s;
        }
        return $s;
    }

    /** @return array<string, string> the form's fields as the person sent them */
    private static function policyForm(Request $r): array
    {
        $form = [];
        foreach (SpamPolicy::OUTCOMES as $key) {
            $form[$key] = mb_substr(trim($r->formString($key)), 0, 20);
            $form["{$key}_off"] = $r->formString("{$key}_off") === '1' ? '1' : '';
        }
        $form['subject_tag'] = mb_substr(trim($r->formString('subject_tag')), 0, 64);
        return $form;
    }

    /**
     * @param array<string, mixed> $policy
     * @return array<string, string>
     */
    private static function policyValues(array $policy): array
    {
        $form = [];
        foreach (SpamPolicy::OUTCOMES as $key) {
            $v = $policy[$key] ?? null;
            $form[$key] = is_int($v) || is_float($v) ? (string) $v : '';
            $form["{$key}_off"] = $v === null ? '1' : '';
        }
        $form['subject_tag'] = is_string($policy['subject_tag'] ?? null) ? $policy['subject_tag'] : '';
        return $form;
    }

    /**
     * The API's reasons by field, in the form's words: the form has an Off box where the API says null.
     *
     * @return array<string, string>
     */
    private static function policyErrors(ApiResult $result): array
    {
        $errors = [];
        foreach ((array) ($result->body['errors'] ?? []) as $error) {
            $field = ltrim((string) ($error['pointer'] ?? ''), '/');
            if ($field === 'subject_tag') {
                $errors['subject_tag'] ??= 'Give 1 to 32 plain characters (letters, digits, brackets and the like, no accents), or leave it empty.';
                continue;
            }
            $field = in_array($field, SpamPolicy::OUTCOMES, true) ? $field : '';
            // The order of the thresholds is said as the API says it; anything else about one score is its form.
            $errors[$field] ??= $field !== '' && ($error['code'] ?? '') !== 'order'
                ? 'Give a score from 0.1 to 999.9, with at most one decimal, or tick Off.'
                : (string) ($error['message'] ?? 'Not valid.');
        }
        return $errors === [] ? ['' => (string) ($result->body['detail'] ?? 'Not valid.')] : $errors;
    }

    private static function validFilter(string $filter): bool
    {
        return $filter === '' || $filter === 'tenant' || preg_match('/^mbx_[0-9A-Z]{26}$/', $filter) === 1;
    }

    private static function refusal(ApiResult $result): string
    {
        return match ($result->status) {
            403 => 'Only the tenant\'s owners may change the spam policy and the allow and block lists.',
            404 => 'Not found: it may have been deleted meanwhile.',
            default => (string) ($result->body['detail'] ?? 'That did not work.'),
        };
    }

    /**
     * One DMARC or TLS report read in (M6.5, inbound_reports.get): what it says, and its rows. Everything in it came
     * from another server: shown as text, never as a link.
     *
     * @param array<string, string> $params
     */
    public function inboundReport(Request $r, array $params, UiContext $ctx): Response
    {
        $tenant = $params['tenant'];
        $parent = $this->pages->tenantContext($ctx, $tenant, 'spam');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        $result = $ctx->call('inbound_reports.get', $params);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $report = (array) $result->body;
        $report['rows'] = array_values(array_map(static fn (mixed $row): array => (array) $row, (array) $report['rows']));
        $kind = self::INBOUND_KINDS[$report['kind']] ?? (string) $report['kind'];
        return $this->pages->page($ctx, 'spam/inbound_report.twig', [
            'title' => "$kind report for " . $report['policy_domain'],
            'active_nav' => Pages::tenantNav($ctx, $tenant),
            'parent' => $parent,
            'base' => self::base($tenant),
            'report' => $report,
            'kind_label' => $kind,
        ]);
    }

    private static function base(string $tenant): string
    {
        return '/tenants/' . rawurlencode($tenant) . '/spam';
    }
}
