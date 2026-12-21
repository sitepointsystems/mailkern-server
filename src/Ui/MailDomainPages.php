<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;

/**
 * The mail domains' own pages beside the shared resource pages (M2.2, work item #428): the domain's page with its
 * DKIM records to publish (copy buttons, what DNS showed, which key signs), "Check now" and "Rotate keys", from the
 * row menu through an in-app modal or straight from the domain's page. All through the API.
 *
 * M5.1 (work item #444): the page says whether the domain takes mail, with a switch to turn inbound mail on or off
 * (mail_domains.update, behind a modal that says what happens), and how its DNS records stand as a whole, with when
 * they were last checked; Mailkern's scheduled check keeps that fresh.
 *
 * Work item #1704: the page shows the domain's catch-all, and its menu sets, changes and removes it through a modal.
 *
 * Work item #602: "Connect your DNS" sends the user to their DNS provider's page through Domain Connect, where they
 * confirm the missing records, and checks them when the provider sends the user back. Shown only when the platform
 * has its signing key.
 */
final class MailDomainPages
{
    public const array ALGORITHM_LABELS = ['rsa-sha256' => 'RSA', 'ed25519-sha256' => 'Ed25519'];
    public const array RECORD_LABELS = [
        'mx' => 'MX: mail reaches the mail server', 'spf' => 'SPF: SES may send for the domain', 'dmarc' => 'DMARC policy',
        // M5.7: client set-up (RFC 6186, RFC 8314), optional
        'srv_submissions' => 'Sending (submission, port 465)', 'srv_imaps' => 'IMAP (port 993)', 'srv_pop3s' => 'POP3 (port 995)',
        // #728: calendars and contacts (RFC 6764), optional
        'srv_caldavs' => 'Calendars (CalDAV): the server', 'txt_caldavs' => 'Calendars (CalDAV): where they start',
        'srv_carddavs' => 'Contacts (CardDAV): the server', 'txt_carddavs' => 'Contacts (CardDAV): where they start',
    ];
    /** Short names of the records, for the copy buttons' labels to screen readers (QA report 11). */
    public const array RECORD_NAMES = [
        'mx' => 'MX', 'spf' => 'SPF', 'dmarc' => 'DMARC', 'srv_submissions' => 'submission SRV', 'srv_imaps' => 'IMAP SRV',
        'srv_pop3s' => 'POP3 SRV', 'srv_caldavs' => 'CalDAV SRV', 'txt_caldavs' => 'CalDAV TXT', 'srv_carddavs' => 'CardDAV SRV',
        'txt_carddavs' => 'CardDAV TXT',
    ];
    /** The records as a whole (M5.1), in the list and on the domain's page. */
    public const array DNS_STATUS_LABELS = ['complete' => 'All found', 'incomplete' => 'Incomplete', 'unchecked' => 'Not checked yet'];

    public function __construct(private readonly ResourcePages $domains, private readonly Pages $pages, private readonly bool $domainConnect = false)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        $base = $this->domains->definition()->routeBase . '/{mail_domain}';
        return [
            ['GET', $base, 'show'],
            ['GET', "$base/check", 'checkModal'],
            ['POST', "$base/check", 'check'],
            ['GET', "$base/inbound", 'inboundModal'],
            ['POST', "$base/inbound", 'inbound'],
            ['GET', "$base/catch-all", 'catchAllModal'],
            ['POST', "$base/catch-all", 'catchAll'],
            ['GET', "$base/dkim/rotate", 'rotateModal'],
            ['POST', "$base/dkim/rotate", 'rotate'],
            ['POST', "$base/dns-connect", 'connect'],
            ['GET', "$base/dns-connect/done", 'connected'],
        ];
    }

    /**
     * Connect your DNS (work item #602): ask the API for the Domain Connect link and send the browser to the DNS
     * provider's page, where the user confirms the records. When the provider cannot do it, the page says why and the
     * records stay to be copied by hand.
     *
     * @param array<string, string> $params
     */
    public function connect(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('mail_domains.dns_connect', $params);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
            return Response::redirect($this->at($params));
        }
        if ($result->body['status'] === 'ready' && is_string($result->body['apply_url'])) {
            return Response::redirect($result->body['apply_url']);
        }
        $byHand = array_map(static fn (array $b): string => (string) $b['reason'], is_array($result->body['by_hand'] ?? null) ? $result->body['by_hand'] : []);
        $this->pages->notify($ctx, ($result->body['reason'] ?? null) === 'nothing_to_apply' && $byHand === [] ? 'ok' : 'error', trim((string) $result->body['detail'] . ' ' . implode(' ', $byHand)));
        return Response::redirect($this->at($params));
    }

    /**
     * Back from the DNS provider: it sends error=… when the user cancelled or it refused (Domain Connect 2.3, "Same
     * Browser Window"). Either way the records are checked now, since only DNS says what was really applied.
     *
     * @param array<string, string> $params
     */
    public function connected(Request $r, array $params, UiContext $ctx): Response
    {
        $error = is_string($r->query['error'] ?? null) ? (string) $r->query['error'] : '';
        $result = $ctx->call('mail_domains.check', $params);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
            return Response::redirect($this->at($params));
        }
        $complete = ($result->body['dns_status'] ?? null) === 'complete';
        if ($error !== '') {
            $text = $error === 'access_denied'
                ? 'Your DNS provider did not add the records: you cancelled there, or it refused. Nothing was changed.'
                : 'Your DNS provider could not add the records. Add them by hand as listed below.';
        } else {
            $text = $complete
                ? 'Your DNS provider added the records, and the check found every one.'
                : 'Back from your DNS provider. The check does not find every record yet: changes can take a few minutes to show. Mailkern checks again on its own.';
        }
        $this->pages->notify($ctx, $error === '' && $complete ? 'ok' : 'error', $text);
        return Response::redirect($this->at($params));
    }

    /** @param array<string, string> $params */
    public function show(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('mail_domains.get', $params);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $def = $this->domains->definition();
        $base = $def->basePath($params);
        return $this->pages->page($ctx, 'mail_domains/show.twig', [
            'title' => (string) $result->body['domain'],
            'domain' => $result->body,
            'status_labels' => DomainPages::RECORD_STATUS_LABELS,
            'algorithm_labels' => self::ALGORITHM_LABELS,
            'record_labels' => self::RECORD_LABELS,
            'record_names' => self::RECORD_NAMES,
            'dns_status_labels' => self::DNS_STATUS_LABELS,
            'base' => $base,
            'at' => $base . '/' . rawurlencode($params['mail_domain']),
            'can_write' => $ctx->can($def->scopeFor('write'), $params['tenant']) && $result->body['deleted_at'] === null,
            // the list's Delete, on the domain's own page too (QA "looked odd" list)
            'can_delete' => $ctx->can($def->scopeFor('delete'), $params['tenant']) && $result->body['deleted_at'] === null,
            'catch_all_state' => $this->catchAllState($ctx, $params['tenant'], $result->body['catch_all'] ?? null),
            'dns_connect' => $this->domainConnect,
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'mail_domains'),
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
        ]);
    }

    /** @param array<string, string> $params */
    public function checkModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('mail_domains.get', $params);
        return $this->pages->fragment($ctx, 'modals/mail_domain_action.twig', [
            'kind' => 'check',
            'name' => $current->ok() ? (string) $current->body['domain'] : '',
            'error' => $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.'),
            'action' => $this->at($params) . '/check',
        ]);
    }

    /** @param array<string, string> $params */
    public function check(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('mail_domains.check', $params);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
            return Response::redirect($this->at($params));
        }
        $error = $result->body['check_error'] ?? null;
        $summary = self::checkSummary(
            is_array($result->body['dkim'] ?? null) ? $result->body['dkim'] : [],
            is_array($result->body['records'] ?? null) ? $result->body['records'] : [],
        );
        $this->pages->notify($ctx, $error === null && $summary['complete'] ? 'ok' : 'error', $error === null ? $summary['text'] : $summary['text'] . " $error");
        return Response::redirect($this->at($params));
    }

    /** What the verdict of a check names (QA report 11): the records mail needs. The SRV and TXT records are hints. */
    private const array REQUIRED_NAMES = ['mx' => 'MX', 'spf' => 'SPF', 'dmarc' => 'DMARC'];

    /**
     * What a check found, in plain words (QA report 11): the verdict on MX, SPF, DKIM and DMARC, naming what is
     * missing; then the optional client set-up records that are missing, as a hint. It says "every required record"
     * only when nothing required is missing, never names a record by its key, and the optional ones never decide.
     *
     * @param list<array<string, mixed>> $dkim
     * @param list<array<string, mixed>> $records
     * @return array{text: string, complete: bool}
     */
    public static function checkSummary(array $dkim, array $records): array
    {
        $current = array_values(array_filter($dkim, static fn (array $d): bool => ($d['retire_after'] ?? null) === null));
        $dkimFound = count(array_filter($current, static fn (array $d): bool => $d['status'] === 'found'));
        $missing = [];
        $wrong = [];
        foreach ($records as $r) {
            $purpose = (string) $r['purpose'];
            if (($r['required'] ?? true) === false || !isset(self::REQUIRED_NAMES[$purpose]) || $r['status'] === 'found') {
                continue;
            }
            if ($r['status'] === 'mismatch') {
                $wrong[] = self::REQUIRED_NAMES[$purpose];
            } else {
                $missing[] = self::REQUIRED_NAMES[$purpose];
            }
        }
        if ($current !== [] && $dkimFound < count($current)) {
            $missing[] = count($current) === 1 ? 'the DKIM record' : (count($current) - $dkimFound) . ' of ' . count($current) . ' DKIM records';
        }
        $optional = [];
        foreach ($records as $r) {
            if (($r['required'] ?? true) === false && $r['status'] !== 'found') {
                $optional[] = self::RECORD_LABELS[(string) $r['purpose']] ?? (string) $r['purpose'];
            }
        }
        $list = static fn (array $names): string => count($names) <= 1 ? implode('', $names) : implode(', ', array_slice($names, 0, -1)) . ' and ' . end($names);
        $complete = $missing === [] && $wrong === [];
        if ($complete) {
            $text = 'Checked. Every required record is in place: MX, SPF, DKIM and DMARC.';
        } else {
            $text = 'Checked.' . ($missing !== [] ? ' Missing: ' . $list($missing) . '.' : '') . ($wrong !== [] ? ' Not as shown below: ' . $list($wrong) . '.' : '')
                . ' Mail needs these: publish them as shown below, then check again.';
        }
        if ($optional !== []) {
            $text .= ' Optional and not found: ' . $list($optional) . '. They help mail programs find the server; mail works without them.';
        }
        return ['text' => $text, 'complete' => $complete];
    }

    /**
     * Turn inbound mail on or off (M5.1): the modal says what happens to mail and to the mailboxes, and carries the
     * state it asks for and the version it saw, so a second click or a stale page changes nothing by surprise.
     *
     * @param array<string, string> $params
     */
    public function inboundModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('mail_domains.get', $params);
        return $this->pages->fragment($ctx, 'modals/mail_domain_action.twig', [
            'kind' => 'inbound',
            'name' => $current->ok() ? (string) $current->body['domain'] : '',
            'turn_on' => $current->ok() && !$current->body['inbound_enabled'],
            'version' => $current->ok() ? (int) $current->body['version'] : 0,
            'error' => $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.'),
            'action' => $this->at($params) . '/inbound',
        ]);
    }

    /** @param array<string, string> $params */
    public function inbound(Request $r, array $params, UiContext $ctx): Response
    {
        $want = $r->formString('inbound');
        if (!in_array($want, ['on', 'off'], true)) {
            $this->pages->notify($ctx, 'error', 'Choose whether to turn inbound mail on or off.');
            return Response::redirect($this->at($params));
        }
        $version = (int) $r->formString('_version');
        $result = $ctx->call('mail_domains.update', $params, [], ['inbound_enabled' => $want === 'on'], ['if-match' => '"v' . $version . '"']);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
        } else {
            $this->pages->notify($ctx, 'ok', $want === 'on'
                ? 'Inbound mail is on: the mail server takes mail for ' . $result->body['domain'] . ' again within five minutes.'
                : 'Inbound mail is off: within five minutes the mail server refuses mail for ' . $result->body['domain'] . '. Its mailboxes still log in.');
        }
        return Response::redirect($this->at($params));
    }

    /**
     * The catch-all (#1704): the modal has a select of the tenant's live mailboxes and shared mailboxes, with "none" to
     * remove it, and carries the version it saw.
     *
     * @param array<string, string> $params
     */
    public function catchAllModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('mail_domains.get', $params);
        $catchAll = $current->ok() ? ($current->body['catch_all'] ?? null) : null;
        $deleted = $this->catchAllState($ctx, $params['tenant'], $catchAll) === 'deleted';
        $choices = $current->ok() ? $this->mailboxChoices($ctx, $params['tenant']) : [];
        $chosen = $catchAll === null || $deleted ? '' : (string) $catchAll['mailbox_id'];
        if ($chosen !== '' && !in_array($chosen, array_column($choices, 'id'), true)) {
            array_unshift($choices, ['id' => $chosen, 'label' => (string) $catchAll['address']]); // past MAX_CHOICES: saving never changes it silently
        }
        return $this->pages->fragment($ctx, 'modals/mail_domain_action.twig', [
            'kind' => 'catch-all',
            'name' => $current->ok() ? (string) $current->body['domain'] : '',
            'choices' => $choices,
            'chosen' => $chosen,
            'deleted' => $deleted ? (string) $catchAll['address'] : null,
            'version' => $current->ok() ? (int) $current->body['version'] : 0,
            'error' => $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.'),
            'action' => $this->at($params) . '/catch-all',
        ]);
    }

    /** @param array<string, string> $params */
    public function catchAll(Request $r, array $params, UiContext $ctx): Response
    {
        $want = $r->formString('catch_all');
        if ($want === '') {
            $this->pages->notify($ctx, 'error', 'Choose the mailbox for the catch-all, or no catch-all.');
            return Response::redirect($this->at($params));
        }
        $version = (int) $r->formString('_version');
        $result = $ctx->call('mail_domains.update', $params, [], ['catch_all_mailbox_id' => $want === 'none' ? null : $want], ['if-match' => '"v' . $version . '"']);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['errors'][0]['message'] ?? $result->body['detail'] ?? 'That did not work.'));
        } else {
            $catchAll = $result->body['catch_all'];
            $this->pages->notify($ctx, 'ok', $catchAll === null
                ? 'No catch-all: within a minute the mail server refuses mail to unknown addresses in ' . $result->body['domain'] . '.'
                : 'The catch-all is set: within a minute mail to unknown addresses in ' . $result->body['domain'] . ' goes to ' . $catchAll['address'] . '.');
        }
        return Response::redirect($this->at($params));
    }

    /** The most mailboxes the catch-all's select lists. */
    private const int MAX_CHOICES = 1000;

    /**
     * How the catch-all stands: off, on, or deleted (its mailbox is, so it takes nothing until that is restored).
     *
     * @param ?array{mailbox_id: string, address: string} $catchAll
     */
    private function catchAllState(UiContext $ctx, string $tenant, ?array $catchAll): string
    {
        if ($catchAll === null) {
            return 'off';
        }
        $mailbox = $ctx->call('mailboxes.get', ['tenant' => $tenant, 'mailbox' => $catchAll['mailbox_id']]);
        if (!$mailbox->ok()) {
            $mailbox = $ctx->call('shared_mailboxes.get', ['tenant' => $tenant, 'shared_mailbox' => $catchAll['mailbox_id']]);
        }
        return $mailbox->ok() && $mailbox->body['deleted_at'] !== null ? 'deleted' : 'on';
    }

    /**
     * The tenant's live mailboxes and shared mailboxes, by address, at most MAX_CHOICES.
     *
     * @return list<array{id: string, label: string}>
     */
    private function mailboxChoices(UiContext $ctx, string $tenant): array
    {
        $out = [];
        foreach (['mailboxes.list' => '', 'shared_mailboxes.list' => ' (shared)'] as $operation => $suffix) {
            $cursor = null;
            do {
                $page = $ctx->call($operation, ['tenant' => $tenant], ['limit' => 100] + ($cursor === null ? [] : ['cursor' => $cursor]));
                if (!$page->ok()) {
                    break;
                }
                foreach ((array) $page->body['data'] as $m) {
                    $out[] = ['id' => (string) $m['id'], 'label' => (string) $m['address'] . $suffix];
                }
                $cursor = $page->body['next_cursor'] ?? null;
            } while ($cursor !== null && count($out) < self::MAX_CHOICES);
        }
        usort($out, static fn (array $a, array $b): int => strcmp($a['label'], $b['label']));
        return array_slice($out, 0, self::MAX_CHOICES);
    }

    /** @param array<string, string> $params */
    public function rotateModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('mail_domains.get', $params);
        return $this->pages->fragment($ctx, 'modals/mail_domain_action.twig', [
            'kind' => 'rotate',
            'name' => $current->ok() ? (string) $current->body['domain'] : '',
            'error' => $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.'),
            'action' => $this->at($params) . '/dkim/rotate',
        ]);
    }

    /** @param array<string, string> $params */
    public function rotate(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('mail_domains.rotate_dkim', $params);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
        } else {
            $this->pages->notify($ctx, 'ok', 'New DKIM keys made. Publish their two records, then check: the mail server signs with them once they are found.');
        }
        return Response::redirect($this->at($params));
    }

    /** @param array<string, string> $params */
    private function at(array $params): string
    {
        return $this->domains->definition()->basePath($params) . '/' . rawurlencode($params['mail_domain']);
    }
}
