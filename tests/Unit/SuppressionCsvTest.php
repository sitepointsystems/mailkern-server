<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\Failure;
use Mailkern\Suppressions\Suppression;
use Mailkern\Suppressions\SuppressionCsv;
use PHPUnit\Framework\TestCase;

/** Reading other providers' and spreadsheets' CSV, and writing Mailkern's own, so the two round-trip. */
final class SuppressionCsvTest extends TestCase
{
    public function testOneAddressPerLineWithoutAHeader(): void
    {
        $parsed = SuppressionCsv::parse("a@example.com\nB@Example.com\n\n  c@example.org  \n", 'manual', 'Old list');
        self::assertSame([
            ['line' => 1, 'email' => 'a@example.com', 'reason' => 'manual', 'note' => 'Old list'],
            ['line' => 2, 'email' => 'b@example.com', 'reason' => 'manual', 'note' => 'Old list'],
            ['line' => 4, 'email' => 'c@example.org', 'reason' => 'manual', 'note' => 'Old list'],
        ], $parsed['rows']);
        self::assertSame([[], 3], [$parsed['skipped'], $parsed['total']], 'Blank lines are neither rows nor skipped.');
    }

    public function testAHeaderNamesTheColumnsInAnyOrderAndOthersAreIgnored(): void
    {
        $csv = "\u{FEFF}Created,Note,Email Address,Reason\r\n2026-01-01,\"Bounced, twice\",a@example.com,hard bounce\r\n2026-01-02,,b@example.com,\r\n";
        $parsed = SuppressionCsv::parse($csv, 'unsubscribed', '');
        self::assertSame([
            ['line' => 2, 'email' => 'a@example.com', 'reason' => 'hard_bounced', 'note' => 'Bounced, twice'],
            ['line' => 3, 'email' => 'b@example.com', 'reason' => 'unsubscribed', 'note' => ''],
        ], $parsed['rows'], 'A byte order mark, Windows line ends, a quoted comma, another provider\'s reason word, and the default for an empty reason.');
        self::assertSame(2, $parsed['total'], 'The header is not a row.');
    }

    public function testSemicolonsAndAQuotedNoteOverSeveralLines(): void
    {
        $parsed = SuppressionCsv::parse("email;reason;note\na@example.com;complaint;\"first line\nsecond line\"\nb@example.com;spam;\n", 'manual', '');
        self::assertSame(['a@example.com', 'complained', 'first line second line', 2], [$parsed['rows'][0]['email'], $parsed['rows'][0]['reason'], $parsed['rows'][0]['note'], $parsed['rows'][0]['line']]);
        self::assertSame(['b@example.com', 'complained', 4], [$parsed['rows'][1]['email'], $parsed['rows'][1]['reason'], $parsed['rows'][1]['line']], 'Line numbers count the physical lines, so a person finds the row.');
    }

    /** #708: a file whose header uses commas and whose rows use semicolons, as a spreadsheet saved over it may. */
    public function testSemicolonRowsUnderACommaHeader(): void
    {
        $parsed = SuppressionCsv::parse("email,reason,note\na@example.com;complaint;from the old list\nb@example.com,manual,\n", 'manual', '');
        self::assertSame([
            ['line' => 2, 'email' => 'a@example.com', 'reason' => 'complained', 'note' => 'from the old list'],
            ['line' => 3, 'email' => 'b@example.com', 'reason' => 'manual', 'note' => ''],
        ], $parsed['rows']);
    }

    public function testRowsThatCannotBeReadAreSkippedWithTheirLineAndWhy(): void
    {
        $parsed = SuppressionCsv::parse("email,reason\nnot-an-address,manual\n,manual\na@example.com,deferred\nb@example.com,manual\nB@example.com,manual\n", 'manual', '');
        self::assertSame(['b@example.com'], array_column($parsed['rows'], 'email'));
        self::assertSame([
            [2, 'not-an-address', 'invalid_email'],
            [3, '', 'missing_email'],
            [4, 'a@example.com', 'invalid_reason'],
            [6, 'b@example.com', 'duplicate'],
        ], array_map(static fn (array $s): array => [$s['line'], $s['value'], $s['code']], $parsed['skipped']));
        self::assertStringContainsString('line 5', $parsed['skipped'][3]['message']);
        self::assertSame(5, $parsed['total']);
    }

    public function testAnEmptyOrTooLongFileIsRefused(): void
    {
        $this->assertRefusal(static fn () => SuppressionCsv::parse("\n\n", 'manual', ''), 'empty');
        $this->assertRefusal(static fn () => SuppressionCsv::parse(implode("\n", array_map(static fn (int $i): string => "p$i@example.com", range(1, SuppressionCsv::MAX_ROWS + 1))), 'manual', ''), 'too_many_rows');
        self::assertCount(SuppressionCsv::MAX_ROWS, SuppressionCsv::parse(implode("\n", array_map(static fn (int $i): string => "p$i@example.com", range(1, SuppressionCsv::MAX_ROWS))), 'manual', '')['rows'], 'Exactly the limit is fine.');
    }

    public function testExportGuardsFormulasAndImportReadsItsOwnExportBack(): void
    {
        $rows = [
            $this->suppression('-plus@example.com', 'hard_bounced', 'import', '=HYPERLINK("x")', null),
            $this->suppression('pat@example.com', 'manual', 'manual', 'Asked by phone, 3 Dec', '2026-12-03 12:00:00.000'),
        ];
        $csv = SuppressionCsv::export($rows);
        $lines = explode("\n", trim($csv));
        self::assertSame('email,reason,source,note,created_at,deleted_at', $lines[0]);
        self::assertSame('\'-plus@example.com,hard_bounced,import,"\'=HYPERLINK(""x"")",2026-12-01T10:00:00.000Z,', $lines[1], 'Cells that start like a formula get an apostrophe.');
        self::assertStringEndsWith(',2026-12-03T12:00:00.000Z', $lines[2]);

        $back = SuppressionCsv::parse($csv, 'manual', '');
        self::assertSame([], $back['skipped']);
        self::assertSame([['-plus@example.com', 'hard_bounced', '=HYPERLINK("x")'], ['pat@example.com', 'manual', 'Asked by phone, 3 Dec']], array_map(static fn (array $r): array => [$r['email'], $r['reason'], $r['note']], $back['rows']));
    }

    private function suppression(string $email, string $reason, string $source, string $note, ?string $deletedAt): Suppression
    {
        return new Suppression(1, 'sup_01JEXAMP1E0000000000000000', 1, str_repeat('0', 64), $email, $reason, $source, $note, 1, '2026-12-01 10:00:00.000', 'Olivia Operator', '2026-12-01 10:00:00.000', $deletedAt, $deletedAt === null ? null : 'Olivia Operator');
    }

    private function assertRefusal(callable $fn, string $code): void
    {
        try {
            $fn();
            self::fail("Expected a refusal $code.");
        } catch (Failure $f) {
            self::assertSame([422, '/csv', $code], [$f->status, $f->extra['errors'][0]['pointer'], $f->extra['errors'][0]['code']]);
        }
    }
}
