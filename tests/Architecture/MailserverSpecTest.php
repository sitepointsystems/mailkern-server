<?php

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;

/**
 * Keeps the mail server's end-to-end specification and its executable skeleton in step (docs/MAILSERVER.md,
 * section 8; tests/MailserverE2e). The table in the document and the tests in the folder name the same tests with
 * the same numbers and milestones, and a test is only ever skipped through MailserverSpecCase::notBuilt, which
 * names its milestone.
 */
final class MailserverSpecTest extends TestCase
{
    private const string DOC = 'docs/MAILSERVER.md';
    private const string DIR = 'tests/MailserverE2e';

    public function testEveryTestInTheTableExistsInTheSuiteAndTheOtherWayRound(): void
    {
        $documented = $this->documented();
        $written = $this->written();
        self::assertNotSame([], $documented, 'The table in section 8 of ' . self::DOC . ' lists no test.');

        $missing = array_diff(array_keys($documented), array_keys($written));
        self::assertSame([], array_values($missing), 'Listed in ' . self::DOC . ' but not written in ' . self::DIR . '.');
        $unlisted = array_diff(array_keys($written), array_keys($documented));
        self::assertSame([], array_values($unlisted), 'Written in ' . self::DIR . ' but not listed in ' . self::DOC . ', section 8.');
    }

    public function testEachTestCarriesTheNumberAndMilestoneOfTheTable(): void
    {
        $written = $this->written();
        foreach ($this->documented() as $test => [$number, $milestone]) {
            if (!isset($written[$test])) {
                continue; // reported by the test above
            }
            self::assertSame($number, $written[$test]['number'], "$test: its doc comment starts with a different number than the table.");
            if ($written[$test]['milestone'] !== null) {
                self::assertSame($milestone, $written[$test]['milestone'], "$test: skipped under a different milestone than the table names.");
            }
        }
    }

    public function testATestIsSkippedOnlyThroughNotBuiltNamingAMilestone(): void
    {
        $files = glob($this->root() . '/' . self::DIR . '/*Test.php') ?: [];
        self::assertNotSame([], $files);
        foreach ($files as $file) {
            $code = (string) file_get_contents($file);
            self::assertDoesNotMatchRegularExpression('/markTest(Skipped|Incomplete)\s*\(/', $code, basename($file) . ' skips a test without naming its milestone: use $this->notBuilt(\'Mx\').');
            preg_match_all('/notBuilt\(\s*\'([^\']*)\'\s*\)/', $code, $calls);
            foreach ($calls[1] as $milestone) {
                self::assertMatchesRegularExpression('/^M[0-8]$/', $milestone, basename($file) . " names an unknown milestone \"$milestone\".");
            }
        }
    }

    public function testTheSuiteRunsOnItsOwnAndNotInTheDefaultRun(): void
    {
        $config = (string) file_get_contents($this->root() . '/phpunit.xml');
        self::assertMatchesRegularExpression('#<testsuite name="mailserver-e2e">\s*<directory>' . self::DIR . '</directory>\s*</testsuite>#', $config);
        self::assertMatchesRegularExpression('#<testsuite name="all">((?!</testsuite>).)*</testsuite>#s', $config);
        preg_match('#<testsuite name="all">((?:(?!</testsuite>).)*)</testsuite>#s', $config, $all);
        self::assertStringNotContainsString(self::DIR, $all[1], 'The mail server suite needs the mail server; it must not be part of the default run.');
    }

    /** @return array<string, array{0: int, 1: string}> "Class::method" => [number, milestone] */
    private function documented(): array
    {
        $doc = (string) file_get_contents($this->root() . '/' . self::DOC);
        preg_match_all('/^\| (\d+) \| `(\w+::test\w+)` \| (M[0-8])\b/m', $doc, $rows, PREG_SET_ORDER);
        $tests = [];
        foreach ($rows as [, $number, $test, $milestone]) {
            self::assertArrayNotHasKey($test, $tests, "$test is listed twice in " . self::DOC . '.');
            $tests[$test] = [(int) $number, $milestone];
        }
        return $tests;
    }

    /** @return array<string, array{number: int|null, milestone: string|null}> */
    private function written(): array
    {
        $tests = [];
        foreach (glob($this->root() . '/' . self::DIR . '/*Test.php') ?: [] as $file) {
            $class = basename($file, '.php');
            $code = (string) file_get_contents($file);
            preg_match_all('#/\*\*\s*\n\s*\*\s*(\d+)\.(?:(?!\*/).)*\*/\s*public function (test\w+)\(\): void\s*\{([^}]*)\}#s', $code, $methods, PREG_SET_ORDER);
            preg_match_all('/public function (test\w+)\(/', $code, $all);
            self::assertCount(count($all[1]), $methods, "$class: every test needs a doc comment that starts with its number from the table.");
            foreach ($methods as [, $number, $method, $body]) {
                $milestone = preg_match('/notBuilt\(\s*\'(M[0-8])\'/', $body, $m) === 1 ? $m[1] : null;
                $tests["$class::$method"] = ['number' => (int) $number, 'milestone' => $milestone];
            }
        }
        return $tests;
    }

    private function root(): string
    {
        return dirname(__DIR__, 2);
    }
}
