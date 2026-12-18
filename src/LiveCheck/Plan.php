<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * What --dry-run prints: every request a run would make, in order, with the bodies of the four sends, and without
 * the key. It makes no request.
 */
final class Plan
{
    public static function render(Options $options, string $keyFile, string $runId, Masker $masker): string
    {
        $t = '{tenant}';
        $out = [
            "Mailkern live SES check, dry run: nothing is sent and no request is made (run id would be like $runId).",
            '',
            'Base URL:  ' . $options->baseUrl,
            "API key:   read from $keyFile (found and readable; shown only as " . ApiKeySecret::MASK . '). Every request carries Authorization: Bearer ' . ApiKeySecret::MASK . '.',
            'From:      ' . $options->from,
            'Recipients (the allowlist; one message each, ' . Recipients::MAX_MESSAGES . ' in all):',
        ];
        foreach ($options->recipients->plan() as $i => $p) {
            $out[] = sprintf('  %d. %s, %s, must end as %s', $i + 1, $p['to'], $p['label'], $p['expect']);
        }
        $out[] = '';
        $out[] = 'Requests, in order:';
        $out[] = '  GET  /v1/me                                      the key\'s tenant and scopes (needs ' . implode(', ', SesLiveCheck::REQUIRED_SCOPES) . ')';
        $out[] = "  GET  /v1/tenants/$t/ses-connections          stop unless a connection is sandbox or ready (not paused) and SES's quota leaves " . Recipients::MAX_MESSAGES;
        $out[] = '  GET  /v1/usage?from={today}&to={today}          stop if the daily message limit leaves fewer than ' . Recipients::MAX_MESSAGES . '; the counts before';
        foreach ($options->recipients->plan() as $p) {
            $out[] = "  GET  /v1/tenants/$t/suppressions?q=" . $p['to'] . '   stop if already suppressed';
        }
        foreach ($options->recipients->plan() as $i => $p) {
            $slot = $i + 1;
            $out[] = "  POST /v1/tenants/$t/messages   Idempotency-Key: ses-live-check-$runId-$slot";
            $out[] = '       ' . json_encode(SesLiveCheck::payload($options->from, $p['to'], $runId, $slot, $p['label']), JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE);
        }
        $out[] = sprintf("  GET  /v1/tenants/$t/messages/{message}      every %d s until each message ends, at most %d s", $options->interval, $options->wait);
        $out[] = "  GET  /v1/tenants/$t/messages/{message}/timeline   the SES message id in the history";
        $out[] = "  GET  /v1/tenants/$t/suppressions?q=" . Recipients::BOUNCE . ' and ?q=' . Recipients::COMPLAINT . '   reason and source feedback';
        $out[] = "  GET  /v1/tenants/$t/webhooks, then …/webhooks/{webhook}/deliveries?q={message}   skipped without an endpoint or webhooks:read";
        $out[] = '  GET  /v1/audit-events?action=messages.submitted&q={submission}   skipped without audit:read';
        $out[] = '  GET  /v1/usage?from={today}&to={today}          accepted moved by at least ' . Recipients::MAX_MESSAGES;
        $out[] = sprintf('  (suppressions, webhook deliveries, the audit trail and usage get up to %d s more to catch up)', SesLiveCheck::SETTLE_SECONDS);
        $out[] = '';
        $out[] = 'It deletes nothing; the report lists the suppressions it causes and how to release them.';
        $out[] = 'Report: ' . ($options->reportPath ?? 'on this screen only (add --report=PATH for a markdown file)');

        return $masker->text(implode("\n", $out) . "\n");
    }
}
