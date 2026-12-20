<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;

/**
 * The agent set-up prompt (work item #1434 slice B, docs/AGENT-SETUP.md) stays true to the code: every MCP tool, API
 * operation, scope, setting, command and mk-admin command it names exists; it states the agent's rules and the
 * "unproven" banner; and it holds no secret-shaped value.
 */
final class AgentSetupDocTest extends TestCase
{
    private const string ROOT = __DIR__ . '/../..';
    private const string DOC = self::ROOT . '/docs/AGENT-SETUP.md';
    private const string OPENAPI = self::ROOT . '/openapi/mailkern.yaml';

    private function doc(): string
    {
        return (string) file_get_contents(self::DOC);
    }

    private function openapi(): string
    {
        return (string) file_get_contents(self::OPENAPI);
    }

    public function testTheBannerAndThePromptMarkersAreThere(): void
    {
        $doc = $this->doc();
        self::assertStringContainsString('**Unproven until the recorded run.**', $doc);
        self::assertSame(1, substr_count($doc, "\n--- PROMPT START ---\n"));
        self::assertSame(1, substr_count($doc, "\n--- PROMPT END ---\n"));
        self::assertLessThan(strpos($doc, "\n--- PROMPT END ---\n"), strpos($doc, "\n--- PROMPT START ---\n"));
    }

    public function testThePromptStatesTheAgentsRules(): void
    {
        $prompt = $this->prompt();
        self::assertSame(1, preg_match('/## The rules you follow, in every step\n(.*?)\n## /s', $prompt, $m), 'The rules come before the steps.');
        foreach ([
            'Never print, log or store a secret outside a file of mode 0600',
            'Ask before every DNS change, port opening or firewall change',
            'Back up before a migration, and dry-run first',
            'One step at a time, with a check after each',
            'Stop and report on anything unexpected',
            'Claim nothing you did not check',
        ] as $rule) {
            self::assertStringContainsString($rule, $m[1]);
        }
        self::assertLessThan(strpos($prompt, '## Step 1.'), strpos($prompt, '## The rules you follow'));
    }

    public function testEveryStepEndsWithACheck(): void
    {
        $parts = preg_split('/\n(?=## Step \d+\.)/', $this->prompt());
        self::assertIsArray($parts);
        $steps = array_slice($parts, 1);
        self::assertGreaterThanOrEqual(15, count($steps));
        foreach ($steps as $step) {
            $title = strtok($step, "\n");
            if (str_contains((string) $title, 'final report')) {
                continue;
            }
            self::assertStringContainsString('**Check', $step, "$title has a check");
        }
    }

    public function testEveryToolItNamesExists(): void
    {
        preg_match_all('/x-mcp-tool: ([a-z0-9_]+)/', $this->openapi(), $m);
        $tools = array_flip($m[1]);
        preg_match_all('/\btool `([a-z0-9_]+)`/', $this->doc(), $named);
        self::assertGreaterThanOrEqual(15, count(array_unique($named[1])), 'The prompt names the tools it uses.');
        $missing = array_values(array_unique(array_filter($named[1], static fn (string $t): bool => !isset($tools[$t]))));
        self::assertSame([], $missing, 'docs/AGENT-SETUP.md names an MCP tool that does not exist.');
    }

    public function testEveryApiOperationItNamesExists(): void
    {
        $operations = [];
        $path = null;
        foreach (explode("\n", $this->openapi()) as $line) {
            if (preg_match('~^  (/\S+):\s*$~', $line, $p) === 1) {
                $path = self::shape($p[1]);
            } elseif ($path !== null && preg_match('/^    (get|post|put|patch|delete):/', $line, $v) === 1) {
                $operations[strtoupper($v[1]) . ' ' . $path] = true;
            }
        }
        preg_match_all('~\b(GET|POST|PUT|PATCH|DELETE) (/v1/[A-Za-z0-9_{}$/.-]+)~', $this->doc(), $m, PREG_SET_ORDER);
        self::assertGreaterThanOrEqual(10, count($m), 'The prompt names the API operations it calls.');
        $missing = [];
        foreach ($m as [, $method, $docPath]) {
            $key = $method . ' ' . self::shape($docPath);
            if (!isset($operations[$key])) {
                $missing[] = "$method $docPath";
            }
        }
        self::assertSame([], array_values(array_unique($missing)), 'docs/AGENT-SETUP.md calls an API operation that does not exist.');
    }

    public function testEveryScopeTheApiKeyAsksForExists(): void
    {
        self::assertSame(1, preg_match('/^    Scope: \{ type: string, enum: \[(.*?)\] \}/m', $this->openapi(), $enum));
        preg_match_all('/"([a-z_]+:[a-z]+)"/', $enum[1], $s);
        self::assertSame(1, preg_match('/scopes:\[(.*?)\]/', $this->doc(), $asked), 'The API key step names its scopes.');
        preg_match_all('/"([a-z_]+:[a-z]+)"/', $asked[1], $a);
        self::assertNotEmpty($a[1]);
        self::assertSame([], array_values(array_diff($a[1], $s[1])), 'docs/AGENT-SETUP.md asks for a scope that does not exist.');
    }

    public function testEverySettingItNamesIsReadByTheComposeFile(): void
    {
        $compose = (string) file_get_contents(self::ROOT . '/docker-compose.yml');
        preg_match_all('/\b((?:MK_MAIL|MAILSERVER|WEBMAIL)_[A-Z0-9_]+|APP_KEY|DB_PASSWORD|DB_ROOT_PASSWORD|REDIS_PASSWORD|PUBLIC_URL)\b/', $this->doc(), $m);
        self::assertGreaterThanOrEqual(20, count(array_unique($m[1])));
        $missing = array_values(array_unique(array_filter($m[1], static fn (string $v): bool => !str_contains($compose, '${' . $v))));
        self::assertSame([], $missing, 'docs/AGENT-SETUP.md sets a variable docker-compose.yml does not read.');

        $check = (string) file_get_contents(self::ROOT . '/bin/test-server-check');
        preg_match_all('/\b(MK_CHECK_[A-Z_]+)\b/', $this->doc(), $c);
        self::assertNotEmpty($c[1]);
        foreach (array_unique($c[1]) as $v) {
            self::assertStringContainsString($v, $check, "bin/test-server-check reads $v");
        }
    }

    public function testEveryCommandItNamesExists(): void
    {
        $doc = $this->doc();
        preg_match_all('~\bphp bin/([a-z-]+)~', $doc, $bins);
        self::assertNotEmpty($bins[1]);
        foreach (array_unique($bins[1]) as $bin) {
            self::assertFileExists(self::ROOT . '/bin/' . $bin);
        }
        $mailkern = (string) file_get_contents(self::ROOT . '/bin/mailkern');
        preg_match_all('~bin/mailkern ([a-z]+:[a-z-]+)~', $doc, $commands);
        self::assertNotEmpty($commands[1]);
        foreach (array_unique($commands[1]) as $command) {
            self::assertStringContainsString("'$command'", $mailkern, "bin/mailkern has $command");
        }
        self::assertStringContainsString('--secret-file', $mailkern);
        $mkAdmin = (string) file_get_contents(self::ROOT . '/mailserver/cmd/mk-admin/main.go');
        preg_match_all('~/mk-admin ([a-z-]+)~', $doc, $admin);
        self::assertNotEmpty($admin[1]);
        foreach (array_unique($admin[1]) as $command) {
            self::assertStringContainsString("case \"$command\"", $mkAdmin, "mk-admin has $command");
        }
        self::assertStringContainsString('mk-mail healthcheck', (string) file_get_contents(self::ROOT . '/mailserver/cmd/mk-mail/main.go'));
        preg_match_all('~`docs/([A-Z-]+\.md)`|\]\(([A-Z-]+\.md)\)~', $doc, $docs);
        foreach (array_filter(array_merge($docs[1], $docs[2])) as $file) {
            self::assertFileExists(self::ROOT . '/docs/' . $file);
        }
        self::assertStringContainsString("\n## SES connections\n", (string) file_get_contents(self::ROOT . '/README.md'), 'The README section the SES step points at');
    }

    public function testItHoldsNoSecretShapedValue(): void
    {
        $doc = $this->doc();
        foreach ([
            '/mk_[0-9a-f]{48}/' => 'an API key',
            '/AKIA[0-9A-Z]{16}/' => 'an AWS access key ID',
            '/\b[0-9a-f]{32,}\b/' => 'a long hex secret',
            '/[A-Za-z0-9+\/]{40,}={0,2}/' => 'a long base64 value',
            '/-----BEGIN [A-Z ]*PRIVATE KEY-----/' => 'a private key',
        ] as $pattern => $what) {
            self::assertSame(0, preg_match($pattern, $doc), "docs/AGENT-SETUP.md holds $what");
        }
        self::assertStringNotContainsString('Exchange', $doc, 'The public text names Microsoft 365, not that product (website plan, D3).');
    }

    private function prompt(): string
    {
        $doc = $this->doc();
        $start = (int) strpos($doc, "\n--- PROMPT START ---\n");
        return substr($doc, $start, (int) strpos($doc, "\n--- PROMPT END ---\n") - $start);
    }

    /** A path with each parameter, {name}, $VAR or AN_ID placeholder, as {}. */
    private static function shape(string $path): string
    {
        $segments = explode('/', rtrim($path, '.'));
        foreach ($segments as $i => $s) {
            if (preg_match('/^(\{[^}]+\}|\$[A-Za-z_]+|[A-Z][A-Z_]+)$/', $s) === 1) {
                $segments[$i] = '{}';
            }
        }
        return implode('/', $segments);
    }
}
