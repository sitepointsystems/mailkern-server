<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * The outcome of a run: one line per check (pass, fail, skipped with the reason), the messages with their ids and
 * timings, the clean-up steps and, for each failure, the exact API answer. Rendered as text and as markdown, both
 * through the Masker. The exit code is 0 only when no check failed and at least one passed.
 */
final class Report
{
    public const string PASS = 'pass';
    public const string FAIL = 'fail';
    public const string SKIP = 'skipped';

    /** @var list<array{status: string, name: string, detail: string}> */
    private array $checks = [];

    /** @var list<array{check: string, evidence: string}> */
    private array $failures = [];

    /** @var list<array{n: int, label: string, to: string, id: string, ses_id: string, state: string, seconds: ?int}> */
    private array $messages = [];

    /** @var list<string> */
    private array $cleanup = [];

    /** @var list<string> */
    private array $notes = [];

    private string $tenant = '';
    private ?float $finishedAt = null;

    public function __construct(
        private readonly Masker $masker,
        public readonly string $runId,
        private readonly string $baseUrl,
        private readonly string $from,
        private readonly string $to,
        private readonly float $startedAt,
    ) {
    }

    public function tenant(string $tenant): void
    {
        $this->tenant = $tenant;
    }

    public function pass(string $name, string $detail): void
    {
        $this->checks[] = ['status' => self::PASS, 'name' => $name, 'detail' => $detail];
    }

    public function fail(string $name, string $detail, ?ApiReply $reply = null, ?string $evidence = null): void
    {
        $this->checks[] = ['status' => self::FAIL, 'name' => $name, 'detail' => $detail];
        $evidence ??= $reply?->evidence();
        if ($evidence !== null) {
            $this->failures[] = ['check' => $name, 'evidence' => $evidence];
        }
    }

    public function skip(string $name, string $reason): void
    {
        $this->checks[] = ['status' => self::SKIP, 'name' => $name, 'detail' => $reason];
    }

    public function message(int $n, string $label, string $to, string $id, string $sesId, string $state, ?int $seconds): void
    {
        foreach ($this->messages as $i => $m) {
            if ($m['n'] === $n) {
                $this->messages[$i] = compact('n', 'label', 'to', 'id', 'state', 'seconds') + ['ses_id' => $sesId];

                return;
            }
        }
        $this->messages[] = compact('n', 'label', 'to', 'id', 'state', 'seconds') + ['ses_id' => $sesId];
    }

    public function cleanup(string $line): void
    {
        $this->cleanup[] = $line;
    }

    public function note(string $line): void
    {
        $this->notes[] = $line;
    }

    public function finish(float $at): void
    {
        $this->finishedAt = $at;
    }

    /** @return list<array{status: string, name: string, detail: string}> */
    public function checks(): array
    {
        return $this->checks;
    }

    public function exitCode(): int
    {
        $statuses = array_column($this->checks, 'status');

        return !in_array(self::FAIL, $statuses, true) && in_array(self::PASS, $statuses, true) ? 0 : 1;
    }

    public function text(): string
    {
        $out = ["Mailkern live SES check, run $this->runId", ''];
        foreach ($this->facts() as [$label, $value]) {
            $out[] = sprintf('%-9s %s', $label, $value);
        }
        $out[] = '';
        foreach ($this->checks as $c) {
            $out[] = sprintf('%-7s %s: %s', strtoupper($c['status'] === self::SKIP ? 'skip' : $c['status']), $c['name'], $c['detail']);
        }
        if ($this->messages !== []) {
            $out[] = '';
            $out[] = 'Messages';
            foreach ($this->messages as $m) {
                $out[] = sprintf('  %d %s: %s, %s, SES %s, %s%s', $m['n'], $m['label'], $m['to'], $m['id'], $m['ses_id'] === '' ? '(none)' : $m['ses_id'], $m['state'], $m['seconds'] === null ? '' : " after {$m['seconds']} s");
            }
        }
        foreach ([['Notes', $this->notes], ['Clean-up (this check deletes nothing)', $this->cleanup]] as [$title, $lines]) {
            if ($lines !== []) {
                $out[] = '';
                $out[] = $title;
                foreach ($lines as $line) {
                    $out[] = '  ' . $line;
                }
            }
        }
        if ($this->failures !== []) {
            $out[] = '';
            $out[] = 'Failures: the exact API answers (key and addresses masked)';
            foreach ($this->failures as $f) {
                $out[] = '--- ' . $f['check'];
                $out[] = rtrim($f['evidence']);
            }
        }
        $out[] = '';
        $out[] = $this->summary();

        return $this->masker->text(implode("\n", $out) . "\n");
    }

    public function markdown(): string
    {
        $out = ["# Mailkern live SES check, run `$this->runId`", ''];
        $out[] = '| | |';
        $out[] = '|---|---|';
        foreach ($this->facts() as [$label, $value]) {
            $out[] = "| $label | " . self::cell($value) . ' |';
        }
        $out[] = '';
        $out[] = '## Checks';
        $out[] = '';
        $out[] = '| Result | Check | Detail |';
        $out[] = '|---|---|---|';
        foreach ($this->checks as $c) {
            $out[] = '| ' . $c['status'] . ' | ' . self::cell($c['name']) . ' | ' . self::cell($c['detail']) . ' |';
        }
        if ($this->messages !== []) {
            $out[] = '';
            $out[] = '## Messages';
            $out[] = '';
            $out[] = '| # | Recipient | Message | SES message id | State | Time to end |';
            $out[] = '|---|---|---|---|---|---|';
            foreach ($this->messages as $m) {
                $out[] = sprintf('| %d | %s (%s) | `%s` | %s | %s | %s |', $m['n'], self::cell($m['to']), self::cell($m['label']), $m['id'], $m['ses_id'] === '' ? '(none)' : '`' . $m['ses_id'] . '`', $m['state'], $m['seconds'] === null ? '' : $m['seconds'] . ' s');
            }
        }
        foreach ([['Notes', $this->notes], ['Clean-up', $this->cleanup]] as [$title, $lines]) {
            if ($lines !== []) {
                $out[] = '';
                $out[] = "## $title";
                $out[] = '';
                if ($title === 'Clean-up') {
                    $out[] = 'This check deletes nothing.';
                    $out[] = '';
                }
                foreach ($lines as $line) {
                    $out[] = '- ' . $line;
                }
            }
        }
        if ($this->failures !== []) {
            $out[] = '';
            $out[] = '## Failures';
            $out[] = '';
            $out[] = 'The exact API answers, with the key and every address but the simulator ones masked.';
            foreach ($this->failures as $f) {
                $out[] = '';
                $out[] = '### ' . $f['check'];
                $out[] = '';
                $out[] = '```';
                $out[] = str_replace('```', '` ` `', rtrim($f['evidence']));
                $out[] = '```';
            }
        }
        $out[] = '';
        $out[] = $this->summary();

        return $this->masker->text(implode("\n", $out) . "\n");
    }

    private function summary(): string
    {
        $counts = array_count_values(array_column($this->checks, 'status'));

        return sprintf('Result: %d passed, %d failed, %d skipped. Exit code %d.', $counts[self::PASS] ?? 0, $counts[self::FAIL] ?? 0, $counts[self::SKIP] ?? 0, $this->exitCode());
    }

    /** @return list<array{0: string, 1: string}> */
    private function facts(): array
    {
        $facts = [
            ['Base URL', $this->baseUrl],
            ['Tenant', $this->tenant === '' ? '(not read)' : $this->tenant],
            ['From', $this->from],
            ['To', $this->to . ' and the three SES simulator addresses'],
            ['Started', gmdate('Y-m-d\TH:i:s\Z', (int) $this->startedAt)],
        ];
        if ($this->finishedAt !== null) {
            $facts[] = ['Finished', gmdate('Y-m-d\TH:i:s\Z', (int) $this->finishedAt) . sprintf(' (%d s)', (int) round($this->finishedAt - $this->startedAt))];
        }

        return $facts;
    }

    private static function cell(string $text): string
    {
        return str_replace(['|', "\n"], ['\\|', ' '], $text);
    }
}
