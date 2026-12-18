<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

/**
 * One DMARC aggregate report in the making (M5.6; RFC 9990): the messages of one UTC day whose author domain's policy
 * was found at one policy domain, counted by what a report row says (source IP, the disposition applied, DMARC's SPF
 * and DKIM verdicts, the identifiers and the authentication results).
 *
 * It reads the trace events mk-mail sent (MailTrace), which the control plane checked for shape but not for meaning,
 * so every value is checked again here: a value that is not what it should be leaves the message out of the report
 * (counted in skipped), it never reaches the XML. Rows are capped at MAX_RECORDS; messages for a row beyond the cap
 * are counted in overflow, and the report says it is partial.
 */
final class DmarcAggregate
{
    public const int MAX_RECORDS = 5000;
    public const int MAX_SIGNATURES = 5;
    private const string DOMAIN = '/^(?=.{1,253}$)(?:[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9])?\.)*[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9])?$/';
    private const string SELECTOR = '/^[a-z0-9_](?:[a-z0-9_.-]{0,62})$/i';
    private const array POLICIES = ['none', 'quarantine', 'reject'];
    private const array SPF_RESULTS = ['none', 'neutral', 'pass', 'fail', 'softfail', 'temperror', 'permerror'];
    private const array DKIM_RESULTS = ['none', 'pass', 'fail', 'policy', 'neutral', 'temperror', 'permerror'];

    /** @var array{p: string, sp: string, np: string, adkim: string, aspf: string, t: bool}|null the latest seen */
    public ?array $published = null;
    public int $messages = 0;
    public int $overflow = 0;
    /** @var array<string, array{row: array<string, mixed>, count: int}> */
    private array $records = [];

    public function __construct(public readonly string $policyDomain)
    {
    }

    /** A lower-case domain name without the trailing dot, or null when the value is not one. */
    public static function domain(mixed $v): ?string
    {
        if (!is_string($v)) {
            return null;
        }
        $d = strtolower(rtrim($v, '.'));
        return preg_match(self::DOMAIN, $d) === 1 ? $d : null;
    }

    /**
     * The policy domain of one result of a dmarc event, when it is one a report is made for: pass or fail, with a
     * policy found (temperror, permerror and none have no record to report to).
     *
     * @param array<string, mixed> $result
     */
    public static function reportable(array $result): ?string
    {
        if (!in_array($result['result'] ?? null, ['pass', 'fail'], true) || !is_array($result['published'] ?? null)) {
            return null;
        }
        return self::domain($result['policy_domain'] ?? null);
    }

    /**
     * Counts one message for one of its author domains.
     *
     * @param array<string, mixed> $result one entry of the dmarc event's results
     * @param array<string, mixed>|null $spf the spf event's data
     * @param array<string, mixed>|null $dkim the dkim event's data
     * @param string|null $verdict the spam_verdict event's outcome (accept, tag, quarantine, reject), null without one
     * @param bool $refused whether the message was refused in the session (a rejected event)
     * @return bool whether it was counted
     */
    public function add(array $result, string $sourceIp, ?array $spf, ?array $dkim, ?string $verdict, bool $refused): bool
    {
        $published = self::published($result['published'] ?? null);
        $headerFrom = self::domain($result['from_domain'] ?? null);
        $ip = filter_var($sourceIp, FILTER_VALIDATE_IP) === false ? null : $sourceIp;
        $asked = $result['disposition'] ?? null;
        if ($published === null || $headerFrom === null || $ip === null || !in_array($asked, self::POLICIES, true)
            || !is_bool($result['spf_aligned'] ?? null) || !is_bool($result['dkim_aligned'] ?? null)) {
            return false;
        }
        $this->published = $published;
        [$disposition, $reason] = self::applied((string) $asked, $verdict, $refused);

        $envelopeFrom = '';
        $spfResult = ['domain' => '', 'scope' => 'mfrom', 'result' => 'none'];
        if ($spf !== null && in_array($spf['result'] ?? null, self::SPF_RESULTS, true)) {
            $domain = self::domain($spf['domain'] ?? null);
            if ($domain !== null) {
                $helo = ($spf['identity'] ?? null) === 'helo';
                $spfResult = ['domain' => $domain, 'scope' => $helo ? 'helo' : 'mfrom', 'result' => (string) $spf['result']];
                $envelopeFrom = $helo ? '' : $domain;
            }
        }
        $signatures = [];
        foreach (is_array($dkim['signatures'] ?? null) ? $dkim['signatures'] : [] as $sig) {
            if (count($signatures) === self::MAX_SIGNATURES) {
                break;
            }
            $domain = is_array($sig) ? self::domain($sig['domain'] ?? null) : null;
            $selector = is_array($sig) && is_string($sig['selector'] ?? null) && preg_match(self::SELECTOR, $sig['selector']) === 1 ? strtolower($sig['selector']) : null;
            $res = is_array($sig) && in_array($sig['result'] ?? null, self::DKIM_RESULTS, true) ? (string) $sig['result'] : null;
            if ($domain !== null && $selector !== null && $res !== null) {
                $signatures[] = ['domain' => $domain, 'selector' => $selector, 'result' => $res];
            }
        }
        $row = [
            'source_ip' => $ip,
            'disposition' => $disposition,
            'dkim' => $result['dkim_aligned'] ? 'pass' : 'fail',
            'spf' => $result['spf_aligned'] ? 'pass' : 'fail',
            'reason' => $reason,
            'header_from' => $headerFrom,
            'envelope_from' => $envelopeFrom,
            'auth_dkim' => $signatures,
            'auth_spf' => $spfResult,
        ];
        $this->messages++;
        $key = hash('sha256', json_encode($row, JSON_THROW_ON_ERROR));
        if (isset($this->records[$key])) {
            $this->records[$key]['count']++;
        } elseif (count($this->records) < self::MAX_RECORDS) {
            $this->records[$key] = ['row' => $row, 'count' => 1];
        } else {
            $this->overflow++;
        }
        return true;
    }

    /**
     * What was done, as the report says it: reject when the session refused the message under a reject policy;
     * quarantine when a quarantine policy put it in Junk or quarantine; none otherwise. A quarantine the tenant's
     * own filter did not apply (an allow rule, a policy that turned quarantine off) is none with local_policy.
     *
     * @return array{0: string, 1: ?string}
     */
    private static function applied(string $asked, ?string $verdict, bool $refused): array
    {
        return match ($asked) {
            'reject' => $refused ? ['reject', null] : ['none', 'local_policy'],
            'quarantine' => in_array($verdict, ['tag', 'quarantine', 'reject'], true) || $refused ? ['quarantine', null] : ['none', 'local_policy'],
            default => ['none', null],
        };
    }

    /** @return array{p: string, sp: string, np: string, adkim: string, aspf: string, t: bool}|null */
    private static function published(mixed $p): ?array
    {
        if (!is_array($p) || !in_array($p['p'] ?? null, self::POLICIES, true)) {
            return null;
        }
        $optional = static fn (mixed $v): ?string => $v === '' ? '' : (in_array($v, self::POLICIES, true) ? (string) $v : null);
        $sp = $optional($p['sp'] ?? '');
        $np = $optional($p['np'] ?? '');
        $adkim = $p['adkim'] ?? 'r';
        $aspf = $p['aspf'] ?? 'r';
        if ($sp === null || $np === null || !in_array($adkim, ['r', 's'], true) || !in_array($aspf, ['r', 's'], true) || !is_bool($p['t'] ?? false)) {
            return null;
        }
        return ['p' => (string) $p['p'], 'sp' => $sp, 'np' => $np, 'adkim' => (string) $adkim, 'aspf' => (string) $aspf, 't' => (bool) ($p['t'] ?? false)];
    }

    /** @return list<array{row: array<string, mixed>, count: int}> the rows, most messages first */
    public function records(): array
    {
        $out = array_values($this->records);
        usort($out, static fn (array $a, array $b): int => [$b['count'], $a['row']['source_ip']] <=> [$a['count'], $b['row']['source_ip']]);
        return $out;
    }

    /**
     * The report as RFC 9990 XML (namespace urn:ietf:params:xml:ns:dmarc-2.0).
     *
     * @param string $orgDomain the reporting organisation: the tenant's sending domain
     * @param string $contact the address reports come from
     */
    public function xml(string $orgDomain, string $contact, string $reportId, \DateTimeImmutable $begin, \DateTimeImmutable $end): string
    {
        if ($this->published === null) {
            throw new \LogicException('An aggregate without a counted message has no report.');
        }
        $w = new \XMLWriter();
        $w->openMemory();
        $w->setIndent(true);
        $w->startDocument('1.0', 'UTF-8');
        $w->startElement('feedback');
        $w->writeAttribute('xmlns', 'urn:ietf:params:xml:ns:dmarc-2.0');
        $w->writeElement('version', '1.0');
        $w->startElement('report_metadata');
        $w->writeElement('org_name', $orgDomain);
        $w->writeElement('email', $contact);
        $w->writeElement('report_id', $reportId);
        $w->startElement('date_range');
        $w->writeElement('begin', (string) $begin->getTimestamp());
        $w->writeElement('end', (string) $end->getTimestamp());
        $w->endElement();
        $w->writeElement('generator', 'Mailkern');
        if ($this->overflow > 0) {
            $w->writeElement('error', sprintf('%d messages left out: the report holds at most %d rows', $this->overflow, self::MAX_RECORDS));
        }
        $w->endElement();
        $p = $this->published;
        $w->startElement('policy_published');
        $w->writeElement('domain', $this->policyDomain);
        $w->writeElement('adkim', $p['adkim']);
        $w->writeElement('aspf', $p['aspf']);
        $w->writeElement('p', $p['p']);
        if ($p['sp'] !== '') {
            $w->writeElement('sp', $p['sp']);
        }
        if ($p['np'] !== '') {
            $w->writeElement('np', $p['np']);
        }
        $w->writeElement('discovery_method', 'treewalk');
        $w->writeElement('testing', $p['t'] ? 'y' : 'n');
        $w->endElement();
        foreach ($this->records() as $r) {
            $row = $r['row'];
            $w->startElement('record');
            $w->startElement('row');
            $w->writeElement('source_ip', (string) $row['source_ip']);
            $w->writeElement('count', (string) $r['count']);
            $w->startElement('policy_evaluated');
            $w->writeElement('disposition', (string) $row['disposition']);
            $w->writeElement('dkim', (string) $row['dkim']);
            $w->writeElement('spf', (string) $row['spf']);
            if ($row['reason'] !== null) {
                $w->startElement('reason');
                $w->writeElement('type', (string) $row['reason']);
                $w->endElement();
            }
            $w->endElement();
            $w->endElement();
            $w->startElement('identifiers');
            if ($row['envelope_from'] !== '') {
                $w->writeElement('envelope_from', (string) $row['envelope_from']);
            }
            $w->writeElement('header_from', (string) $row['header_from']);
            $w->endElement();
            $w->startElement('auth_results');
            foreach ($row['auth_dkim'] as $sig) {
                $w->startElement('dkim');
                $w->writeElement('domain', $sig['domain']);
                $w->writeElement('selector', $sig['selector']);
                $w->writeElement('result', $sig['result']);
                $w->endElement();
            }
            $w->startElement('spf');
            $w->writeElement('domain', (string) $row['auth_spf']['domain']);
            $w->writeElement('scope', (string) $row['auth_spf']['scope']);
            $w->writeElement('result', (string) $row['auth_spf']['result']);
            $w->endElement();
            $w->endElement();
            $w->endElement();
        }
        $w->endElement();
        $w->endDocument();
        return $w->outputMemory();
    }
}
