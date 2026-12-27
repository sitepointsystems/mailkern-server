<?php

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;

/** Rules over the code and the migrations themselves. */
final class CodeRulesTest extends TestCase
{
    /**
     * Tables without tenant_id, each with its reason. Every other table carries tenant_id; see
     * docs/PLAN.md, "Data model".
     */
    private const array SYSTEM_TABLES = [
        'schema_migrations' => 'the migrator\'s own record',
        'job_attempts' => 'belongs to a job, which carries tenant_id',
        'dead_letters' => 'belongs to a job, which carries tenant_id',
        'scheduler_runs' => 'platform maintenance, no tenant',
        'tenants' => 'is the tenant itself',
        'users' => 'people belong to the platform, not to one tenant',
        'sessions' => 'belongs to a user',
        'password_tokens' => 'a set-password link belonged to a person, who belongs to the platform, not to one tenant; made by 0005, dropped by 0064 (#1552)',
        'user_avatars' => 'a profile picture belongs to a person, who belongs to the platform, not to one tenant (work item #737); it cascades with the user, and a tenant erase removes the pictures of the people it leaves without any tenant',
        'view_as' =>'a platform operator viewing as a person (work item #334): both belong to the platform, not to one tenant; it cascades with either user',
        'mail_store_erasures' => 'the erasures of mk-mail\'s store still to be seen through (work item #1571): written with the erasure of a mailbox or tenant and kept after it, so its tenant_id is NULL for a tenant\'s own erasure and once the tenant is erased; store ids, dates and counts only',
        'mail_changes' => 'the mail server\'s change feed (work item #1548): mk-mail reads it for every tenant at once, by mail store id; a row names only what changed, never to what, and is pruned after 24 hours',
        'platform_domain_icons' => 'the platform operator\'s logo.dev key for the domain icons (work item #1498): one server-wide row, set by platform operators only, which every tenant without a key of its own runs on; it names no tenant',
        'platform_ai_settings' => 'the platform operator\'s OpenRouter key for AI assist (work item #1880): one server-wide row, set by platform operators only, which every tenant without a key of its own runs on; it names no tenant',
        'mail_forward_domains' => 'the domains a mailbox may forward its mail to (work item #1754): one list for the whole platform, kept by platform operators only; it names no tenant',
        'platform_linked_accounts' => 'the most linked accounts a mailbox may have (work item #2240): one server-wide row, set by platform operators only; it names no tenant',
        'mail_connection_events' => 'trace events of the mail server before they are known to reach a tenant (work item #415): connections and mail refused before any accepted recipient; platform operators only, kept 30 days, and the rows of a message move to mail_trace_events, per tenant, as soon as it reaches one',
    ];

    public function testEveryTableCarriesTenantIdOrIsAListedSystemTable(): void
    {
        $tables = $this->tables();
        self::assertNotSame([], $tables);
        foreach ($tables as $name => $body) {
            if (isset(self::SYSTEM_TABLES[$name])) {
                continue;
            }
            self::assertMatchesRegularExpression('/^\s*tenant_id\s+BIGINT UNSIGNED\b/m', $body, "Table $name has no tenant_id column and is not listed as a system table.");
        }
        foreach (array_keys(self::SYSTEM_TABLES) as $listed) {
            self::assertArrayHasKey($listed, $tables, "System table $listed is listed but does not exist.");
        }
    }

    /**
     * A marker of unfinished work. A todo is also a thing the product has (docs/TODOS.md), so that word counts only
     * as a marker is written: in capitals, at the start of a comment, or before a colon.
     */
    private const string UNFINISHED = '~\bTODO\b|(?i:(?://|\#|/\*|^\h*\*)\h*todo\b|\btodo:|\b(?:FIXME|XXX|HACK)\b|not implemented|implement(?:ed)? later)~m';

    public function testWhatCountsAsAMarkerOfUnfinishedWork(): void
    {
        foreach (['// TODO check this', '$x = 1; // todo check this', '# Todo: later', "/**\n * todo finish\n */", '/* todo */', 'todo: finish', 'a TODO in a text', '// fixme', 'XXX', 'hack', 'Not implemented', 'implemented later'] as $marker) {
            self::assertSame(1, preg_match(self::UNFINISHED, $marker), $marker);
        }
        foreach (["'todos.get'", '$todo = $r->param(\'todo\');', "'todo-comments/list'", '// the id of a todo', '/v1/…/todos/{todo}', 'docs/TODOS.md', 'self::TODO_ID'] as $name) {
            self::assertSame(0, preg_match(self::UNFINISHED, $name), $name);
        }
    }

    public function testNoTodoFixmeOrPlaceholderInTheCode(): void
    {
        $root = dirname(__DIR__, 2);
        $offenders = [];
        foreach (['src', 'bin', 'public', 'docker', 'database', 'tests'] as $dir) {
            $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator($root . '/' . $dir, \FilesystemIterator::SKIP_DOTS));
            foreach ($files as $file) {
                if (!$file->isFile() || $file->getPathname() === __FILE__) {
                    continue;
                }
                $text = (string) file_get_contents($file->getPathname());
                if (preg_match(self::UNFINISHED, $text, $m) === 1) {
                    $offenders[] = substr($file->getPathname(), strlen($root) + 1) . ': ' . $m[0];
                }
            }
        }
        self::assertSame([], $offenders);
    }

    /**
     * Work item #345: audit_events and usage_daily (and, #415, mail_trace_events) stay append-only for everything the app does. The only code
     * that deletes from them is Retention\AppendOnlyPurge, which the retention job alone calls; no repository
     * hands either table to the generic hard delete; no migration or script empties or drops them. Erasing a
     * tenant takes its rows through the foreign keys, not through a statement.
     */
    public function testOnlyTheRetentionPathDeletesAuditEventsUsageCountsAndMailTraces(): void
    {
        $root = dirname(__DIR__, 2);
        $allowed = 'src/Retention/AppendOnlyPurge.php';
        $offenders = [];
        $deleters = [];
        foreach (['src', 'bin', 'public', 'database'] as $dir) {
            $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator($root . '/' . $dir, \FilesystemIterator::SKIP_DOTS));
            foreach ($files as $file) {
                if (!$file->isFile()) {
                    continue;
                }
                $path = str_replace('\\', '/', substr($file->getPathname(), strlen($root) + 1));
                $text = (string) file_get_contents($file->getPathname());
                // A deleting statement that names either table before the statement (PHP or SQL) ends.
                if (preg_match('/\b(DELETE|TRUNCATE|DROP\s+TABLE|REPLACE\s+INTO)\b[^;]{0,400}?\b(audit_events|usage_daily|mail_trace_events)\b/i', $text, $m) === 1) {
                    $path === $allowed ? $deleters[] = $path : $offenders[] = "$path: " . preg_replace('/\s+/', ' ', $m[0]);
                }
                // A repository whose table is one of them would give it the generic hardDelete.
                if (preg_match("/function table\(\)[^}]*'(audit_events|usage_daily|mail_trace_events)'/", $text) === 1) {
                    $offenders[] = "$path: a repository over an append-only table";
                }
            }
        }
        self::assertSame([], $offenders, 'Only ' . $allowed . ' may delete audit events, usage counts and mail trace events.');
        self::assertSame([$allowed], $deleters, 'The dedicated path exists and deletes.');
        // And only the retention purge uses the dedicated path.
        $users = [];
        $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator($root . '/src', \FilesystemIterator::SKIP_DOTS));
        foreach ($files as $file) {
            $path = str_replace('\\', '/', substr($file->getPathname(), strlen($root) + 1));
            if ($file->isFile() && $path !== $allowed && str_contains((string) file_get_contents($file->getPathname()), 'AppendOnlyPurge')) {
                $users[] = $path;
            }
        }
        sort($users);
        self::assertSame(['src/Kernel/Services.php', 'src/Retention/RetentionPurge.php'], $users, 'Services builds it for the purge; only the purge calls it.');
    }

    /** @return array<string, string> table name => column block */
    private function tables(): array
    {
        $tables = [];
        foreach (glob(dirname(__DIR__, 2) . '/database/migrations/*.sql') ?: [] as $file) {
            preg_match_all('/CREATE TABLE (?:IF NOT EXISTS )?`?(\w+)`?\s*\((.*?)\n\)\s*ENGINE/s', (string) file_get_contents($file), $m, PREG_SET_ORDER);
            foreach ($m as [, $name, $body]) {
                $tables[$name] = $body;
            }
        }
        return $tables;
    }
}
