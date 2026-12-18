<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * The flags of bin/ses-live-check. Nothing secret is a flag: the key comes from --key-file. Every flag is checked
 * before a request is made.
 */
final class Options
{
    public const string DEFAULT_BASE_URL = 'https://app.mailkern.com';
    public const int DEFAULT_WAIT = 600;
    public const int DEFAULT_INTERVAL = 5;

    public const string USAGE = <<<'TXT'
        Usage: php bin/ses-live-check --from=SENDER --to=YOUR_ADDRESS [options]

        The controlled live test against Amazon SES (docs/PLAN.md, decision 3). Through the public API, with the
        API key in --key-file, it reads the tenant's SES connection, sends exactly four messages (to --to and to
        SES's success, bounce and complaint simulator addresses), waits for each to end, and checks the states,
        the SES message ids, the suppressions, webhooks or the audit trail, and usage. It deletes nothing.

          --from=ADDRESS      the verified sender, on one of the tenant's verified sending domains (required)
          --to=ADDRESS        your own address, verified in the SES sandbox (required)
          --base-url=URL      default https://app.mailkern.com
          --key-file=PATH     the file holding the API key, one line; default ~/.config/mailkern/api-key
          --report=PATH       also write the report as markdown to this new file
          --wait=SECONDS      how long to wait for the messages to end, 60 to 1800; default 600
          --interval=SECONDS  how often to look, 1 to 60; default 5
          --dry-run           print the plan (every request, without the key) and exit; sends nothing
          --help              this text

        Exit code: 0 when every check that ran passed, 1 when one failed, 2 when a flag or the key file is wrong
        (nothing was sent).
        TXT;

    private function __construct(
        public readonly string $baseUrl,
        public readonly string $keyFile,
        public readonly string $from,
        public readonly Recipients $recipients,
        public readonly bool $dryRun,
        public readonly ?string $reportPath,
        public readonly int $wait,
        public readonly int $interval,
    ) {
    }

    /**
     * @param list<string> $args the arguments after the script name
     * @return self|null null for --help
     */
    public static function parse(array $args): ?self
    {
        $values = [];
        $dryRun = false;
        $known = ['base-url', 'key-file', 'from', 'to', 'report', 'wait', 'interval'];
        for ($i = 0, $n = count($args); $i < $n; $i++) {
            $arg = $args[$i];
            if ($arg === '--help' || $arg === '-h') {
                return null;
            }
            if ($arg === '--dry-run') {
                $dryRun = true;
                continue;
            }
            if (preg_match('/^--([a-z-]+)(?:=(.*))?$/s', $arg, $m) !== 1 || !in_array($m[1], $known, true)) {
                throw new LiveCheckError('Unknown argument ' . self::shown($arg) . '. See --help.');
            }
            $name = $m[1];
            if (array_key_exists(2, $m)) {
                $value = $m[2];
            } elseif ($i + 1 < $n && !str_starts_with($args[$i + 1], '--')) {
                $value = $args[++$i];
            } else {
                throw new LiveCheckError("--$name needs a value.");
            }
            if (array_key_exists($name, $values)) {
                throw new LiveCheckError("--$name is given twice.");
            }
            $values[$name] = $value;
        }

        $from = strtolower(trim($values['from'] ?? ''));
        if ($from === '' || filter_var($from, FILTER_VALIDATE_EMAIL) === false) {
            throw new LiveCheckError('--from must be the verified sender address, on one of the tenant\'s verified sending domains.');
        }
        if (Recipients::isSimulator($from)) {
            throw new LiveCheckError('--from must be your verified sender, not a simulator address.');
        }
        if (!isset($values['to'])) {
            throw new LiveCheckError('--to is required: your own address, verified in the SES sandbox.');
        }
        $recipients = Recipients::withOwner($values['to']);

        $report = $values['report'] ?? null;
        if ($report !== null) {
            if ($report === '' || file_exists($report)) {
                throw new LiveCheckError('--report must name a new file; ' . ($report === '' ? 'it is empty' : "$report already exists") . '.');
            }
            if (!is_dir(dirname($report))) {
                throw new LiveCheckError('--report: the folder ' . dirname($report) . ' does not exist.');
            }
        }

        return new self(
            ApiClient::baseUrl($values['base-url'] ?? self::DEFAULT_BASE_URL),
            $values['key-file'] ?? KeyFile::DEFAULT_PATH,
            $from,
            $recipients,
            $dryRun,
            $report,
            self::number($values, 'wait', self::DEFAULT_WAIT, 60, 1800),
            self::number($values, 'interval', self::DEFAULT_INTERVAL, 1, 60),
        );
    }

    /** @param array<string, string> $values */
    private static function number(array $values, string $name, int $default, int $min, int $max): int
    {
        if (!isset($values[$name])) {
            return $default;
        }
        if (preg_match('/^\d{1,5}$/', $values[$name]) !== 1 || (int) $values[$name] < $min || (int) $values[$name] > $max) {
            throw new LiveCheckError("--$name must be a whole number of seconds from $min to $max.");
        }

        return (int) $values[$name];
    }

    /** An unknown argument, shown without anything that could be a key. */
    private static function shown(string $arg): string
    {
        $masker = new Masker();

        return "'" . $masker->text(strlen($arg) > 60 ? substr($arg, 0, 60) . '…' : $arg) . "'";
    }
}
