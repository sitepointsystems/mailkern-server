<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Tests\Support\AppTestCase;

/**
 * --secret-file on php bin/mailkern user:create-operator and mail:demo-setup (work item #1434 B0): the new passwords
 * go to a new file with mode 0600, never to stdout; a path that exists, or whose folder is missing, is refused
 * before any account or mailbox is made, and an existing file is never overwritten.
 */
final class SecretFileCommandTest extends AppTestCase
{
    private string $folder;

    protected function setUp(): void
    {
        parent::setUp();
        $this->folder = sys_get_temp_dir() . '/mk-secret-file-' . bin2hex(random_bytes(6));
        mkdir($this->folder, 0700);
    }

    protected function tearDown(): void
    {
        foreach (glob($this->folder . '/*') ?: [] as $file) {
            @unlink($file);
        }
        @rmdir($this->folder . '/sub');
        @rmdir($this->folder);
        parent::tearDown();
    }

    public function testTheOperatorsPasswordGoesToTheFileAndNotToStdout(): void
    {
        $path = $this->folder . '/operator.secret';
        [$out, $err, $status] = $this->runCommand(['user:create-operator', 'first@example.com', 'First Operator', '--secret-file', $path]);
        self::assertSame(0, $status, $err);
        self::assertSame(0600, fileperms($path) & 0777);
        $password = rtrim((string) file_get_contents($path), "\n");
        self::assertSame($password . "\n", file_get_contents($path));
        self::assertGreaterThanOrEqual(12, strlen($password));
        self::assertStringNotContainsString($password, $out . $err);
        self::assertStringContainsString($path, $out);
        self::assertStringContainsString('Created operator first@example.com', $out);

        // The password in the file is the one the operator signs in with.
        $row = $this->db->rows('SELECT password_hash, is_operator FROM users WHERE email = ?', ['first@example.com']);
        self::assertCount(1, $row);
        self::assertSame(1, (int) $row[0]['is_operator']);
        self::assertTrue(password_verify($password, (string) $row[0]['password_hash']));
    }

    public function testDemoSetupWritesOneLinePerNewMailboxAndAnEmptyFileWhenNoneIsNew(): void
    {
        $path = $this->folder . '/mailboxes.secret';
        [$out, $err, $status] = $this->runCommand(['mail:demo-setup', 'demo.example.com', "--secret-file=$path"]);
        self::assertSame(0, $status, $err);
        self::assertSame(0600, fileperms($path) & 0777);
        $lines = explode("\n", rtrim((string) file_get_contents($path), "\n"));
        self::assertCount(2, $lines);
        $directory = $this->services->mailDirectory();
        foreach ($lines as $i => $line) {
            [$address, $password] = explode(' ', $line, 2);
            self::assertSame('demo' . ($i + 1) . '@demo.example.com', $address);
            self::assertSame($address, $directory->authenticate($address, $password, 'imap')->address);
            self::assertStringNotContainsString($password, $out . $err);
        }
        self::assertStringNotContainsString('Password:', $out);

        // Again: nothing is new, so the second file is empty, and the first one is untouched.
        $again = $this->folder . '/again.secret';
        [$out2, $err2, $status2] = $this->runCommand(['mail:demo-setup', 'demo.example.com', '--secret-file', $again]);
        self::assertSame(0, $status2, $err2);
        self::assertSame('', file_get_contents($again));
        self::assertStringContainsString('its password is unchanged', $out2);
        self::assertSame(implode("\n", $lines) . "\n", file_get_contents($path));
    }

    public function testAPathThatExistsIsRefusedBeforeAnythingIsMadeAndIsNotOverwritten(): void
    {
        $existing = $this->folder . '/taken.secret';
        file_put_contents($existing, "keep me\n");
        [, $err, $status] = $this->runCommand(['user:create-operator', 'second@example.com', 'Second Operator', '--secret-file', $existing]);
        self::assertSame(1, $status);
        self::assertStringContainsString('exists already', $err);
        self::assertSame("keep me\n", file_get_contents($existing));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM users WHERE email = ?', ['second@example.com']));

        // A folder is a path that exists, too.
        [, , $folderStatus] = $this->runCommand(['mail:demo-setup', 'demo.example.net', '--secret-file', $this->folder]);
        self::assertSame(1, $folderStatus);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_domains'));

        // A missing folder is refused as well, and no file is left behind.
        [, $missingErr, $missingStatus] = $this->runCommand(['mail:demo-setup', 'demo.example.net', '--secret-file', $this->folder . '/sub/x.secret']);
        self::assertSame(1, $missingStatus);
        self::assertStringContainsString('does not exist', $missingErr);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailboxes'));
    }

    public function testAFailedRunRemovesTheFileItMade(): void
    {
        $path = $this->folder . '/failed.secret';
        [, $err, $status] = $this->runCommand(['mail:demo-setup', 'not a domain', '--secret-file', $path]);
        self::assertSame(1, $status);
        self::assertNotSame('', $err);
        self::assertFileDoesNotExist($path);
    }

    public function testTheOptionNeedsAValueOnceAndOnlyOnTheTwoCommands(): void
    {
        foreach ([
            ['user:create-operator', 'third@example.com', 'Third', '--secret-file'],
            ['user:create-operator', 'third@example.com', 'Third', '--secret-file='],
            ['user:create-operator', 'third@example.com', 'Third', '--secret-file', $this->folder . '/a', '--secret-file', $this->folder . '/b'],
            ['demo:control-plane-seed', '--secret-file', $this->folder . '/c'],
        ] as $args) {
            [, $err, $status] = $this->runCommand($args);
            self::assertSame(2, $status, implode(' ', $args));
            self::assertStringContainsString('[--secret-file PATH]', $err);
        }
        self::assertSame([], glob($this->folder . '/*'));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM users WHERE email = ?', ['third@example.com']));
    }

    /**
     * @param list<string> $args
     * @return array{0: string, 1: string, 2: int}
     */
    private function runCommand(array $args): array
    {
        $process = proc_open(array_merge([PHP_BINARY, dirname(__DIR__, 2) . '/bin/mailkern'], $args), [0 => ['pipe', 'r'], 1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes, null, getenv());
        self::assertIsResource($process);
        fclose($pipes[0]);
        $out = (string) stream_get_contents($pipes[1]);
        $err = (string) stream_get_contents($pipes[2]);
        fclose($pipes[1]);
        fclose($pipes[2]);
        return [$out, $err, proc_close($process)];
    }
}
