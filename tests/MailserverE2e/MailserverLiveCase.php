<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Config;
use Mailkern\Kernel\Services;
use Mailkern\Kernel\SystemClock;
use Mailkern\Tests\Support\ImapClient;
use Mailkern\Tests\Support\IntegrationTestCase;
use Mailkern\Tests\Support\JmapClient;
use Mailkern\Tests\Support\Pop3Client;
use Mailkern\Tests\Support\SmtpClient;

/**
 * The built tests of the mail server's e2e suite (M4.7) run against a real mk-mail: `php bin/test --testsuite
 * mailserver-e2e` starts them in the mailserver-e2e service beside mk-mail-e2e (compose.local.yml).
 *
 * - **The control plane** is this container: each test class starts the internal API (PHP's built-in server on
 *   8081, public/index.php, the test database and the real clock), and mk-mail-e2e asks it for domains, mailboxes and
 *   logins. Each test starts with empty tables, like the integration tests.
 * - **Mailboxes** are made as the demo makes them (DemoSetup): a tenant, a domain with inbound on, and mailboxes
 *   whose passwords are generated now and live only in the test. mk-mail keeps the control plane's answers for a
 *   while, and the tables are emptied between tests, so each test uses domains of its own.
 * - **The store** is mk-mail-e2e's, mounted read-only at MAILKERN_MAIL_E2E_STORE, to compare the bytes on disk.
 *
 * Mail arrives over SMTP on port 25 from a .example sender; mk-mail-e2e has no route out, so its SPF, DKIM and DMARC
 * lookups find nothing, which refuses no mail.
 */
abstract class MailserverLiveCase extends MailserverSpecCase
{
    private const string API_PORT = '8081';

    protected Services $services;
    protected Connection $db;
    protected string $host;
    protected string $store;

    /** @var resource|null */
    private static $api = null;

    protected function setUp(): void
    {
        parent::setUp();
        $host = getenv('MAILKERN_MAIL_E2E_HOST');
        $store = getenv('MAILKERN_MAIL_E2E_STORE');
        if (!is_string($host) || $host === '' || !is_string($store) || !is_dir($store)) {
            self::fail('This test needs mk-mail: run it with `php bin/test --testsuite mailserver-e2e`.');
        }
        $this->host = $host;
        $this->store = $store;
        $this->services = new Services(Config::fromEnvironment(), new SystemClock());
        $this->db = $this->services->db();
        IntegrationTestCase::emptyTestData($this->services);
        self::startApi();
    }

    public static function tearDownAfterClass(): void
    {
        if (self::$api !== null) {
            proc_terminate(self::$api, 15);
            proc_close(self::$api);
            self::$api = null;
        }
        parent::tearDownAfterClass();
    }

    /**
     * A tenant with a domain and mailboxes on it.
     *
     * @param list<string> $localParts
     * @return array{tenant: string, store: string, mailboxes: list<array{address: string, password: string, store: string}>}
     */
    protected function tenantWithMailboxes(string $domain, string $tenantName, array $localParts): array
    {
        $made = $this->services->demoSetup()->run($domain, $tenantName, $localParts);
        $mailboxes = [];
        foreach ($made['mailboxes'] as $mb) {
            self::assertIsString($mb['password']);
            $mailboxes[] = ['address' => $mb['address'], 'password' => $mb['password'],
                'store' => (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$mb['id']])];
        }
        return ['tenant' => $made['tenant']['id'],
            'store' => (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE public_id = ?', [$made['tenant']['id']]),
            'mailboxes' => $mailboxes];
    }

    /** Delivers one message over SMTP on port 25 and waits until it lies in the mailbox's store. */
    protected function deliver(string $from, string $to, string $tenantStore, string $mailboxStore, string $message): void
    {
        $before = count($this->storedMessages($tenantStore, $mailboxStore));
        $smtp = new SmtpClient($this->host . ':25');
        self::assertSame(220, $smtp->greeting['code'], $smtp->greeting['text']);
        self::assertSame(250, $smtp->ehlo('sender.mailkern-e2e.example')['code']);
        self::assertSame(250, $smtp->send("MAIL FROM:<$from> BODY=8BITMIME")['code']);
        $rcpt = $smtp->send("RCPT TO:<$to>");
        self::assertSame(250, $rcpt['code'], $rcpt['text']);
        $data = $smtp->data($message);
        self::assertSame(250, $data['code'], $data['text']);
        $smtp->quit();
        $this->waitFor(fn (): bool => count($this->storedMessages($tenantStore, $mailboxStore)) > $before, "the message to $to in the store");
    }

    /**
     * The messages in a mailbox's store, as mk-mail wrote them (store: tenants/<t>/mailboxes/<m>/blobs/<xx>/<id>.eml).
     *
     * @return list<string> their paths
     */
    protected function storedMessages(string $tenantStore, string $mailboxStore): array
    {
        return glob("{$this->store}/tenants/$tenantStore/mailboxes/$mailboxStore/blobs/*/*.eml") ?: [];
    }

    /** Every regular file under a directory of the store, recursively. @return list<string> */
    protected function filesUnder(string $dir): array
    {
        if (!is_dir($dir)) {
            return [];
        }
        $out = [];
        foreach (new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator($dir, \FilesystemIterator::SKIP_DOTS)) as $file) {
            if ($file->isFile()) {
                $out[] = (string) $file->getPathname();
            }
        }
        sort($out);
        return $out;
    }

    protected function imap(): ImapClient
    {
        $imap = new ImapClient($this->host . ':993');
        self::assertStringStartsWith('* OK', $imap->greeting);
        return $imap;
    }

    protected function pop3(): Pop3Client
    {
        $pop = new Pop3Client($this->host . ':995');
        self::assertStringStartsWith('+OK', $pop->greeting);
        return $pop;
    }

    protected function jmap(string $user, string $password): JmapClient
    {
        return new JmapClient($this->host . ':8080', $user, $password);
    }

    /** The CalDAV listener (M7.5c), plain HTTP as the proxy forwards it, through the same HTTP client as JMAP. */
    protected function caldav(string $user, string $password): JmapClient
    {
        return new JmapClient($this->host . ':8444', $user, $password);
    }

    /** The CardDAV listener (M7.6b), plain HTTP as the proxy forwards it, through the same HTTP client as JMAP. */
    protected function carddav(string $user, string $password): JmapClient
    {
        return new JmapClient($this->host . ':8445', $user, $password);
    }

    /** IMAP UID FETCH BODY.PEEK[] of the Inbox's only message: its bytes and RFC822.SIZE. @return array{bytes: string, size: int, uid: int} */
    protected function imapOnlyMessage(ImapClient $imap): array
    {
        self::assertSame('OK', $imap->command('SELECT INBOX')['status']);
        $fetch = $imap->command('UID FETCH 1:* (UID RFC822.SIZE BODY.PEEK[])');
        self::assertSame('OK', $fetch['status'], $fetch['text']);
        self::assertCount(1, $fetch['literals'], implode("\n", $fetch['untagged']));
        $line = implode('', $fetch['untagged']);
        self::assertSame(1, preg_match('/RFC822\.SIZE (\d+)/', $line, $size), $line);
        self::assertSame(1, preg_match('/UID (\d+)/', $line, $uid), $line);
        return ['bytes' => $fetch['literals'][0], 'size' => (int) $size[1], 'uid' => (int) $uid[1]];
    }

    /** Waits up to the time given for a condition, or fails naming what it waited for. */
    protected function waitFor(callable $condition, string $what, float $seconds = 15): void
    {
        $deadline = microtime(true) + $seconds;
        while (microtime(true) < $deadline) {
            if ($condition()) {
                return;
            }
            usleep(100_000);
        }
        self::fail("Waited $seconds seconds for $what.");
    }

    /**
     * Header fields as a parser sees them: unfolded, names in lower case, in order.
     *
     * @return list<array{0: string, 1: string}>
     */
    protected static function headers(string $message): array
    {
        $end = strpos($message, "\r\n\r\n");
        $head = $end === false ? $message : substr($message, 0, $end);
        $fields = [];
        foreach (preg_split('/\r\n(?![ \t])/', $head) ?: [] as $field) {
            $pair = explode(':', $field, 2);
            $fields[] = [strtolower(trim($pair[0])), trim((string) preg_replace('/\r\n[ \t]+/', ' ', $pair[1] ?? ''))];
        }
        return $fields;
    }

    /** Stops the internal API, to play a control plane outage, and waits until its port is closed. */
    protected static function stopApi(): void
    {
        if (self::$api === null) {
            return;
        }
        proc_terminate(self::$api, 15);
        proc_close(self::$api);
        self::$api = null;
        $deadline = microtime(true) + 10;
        while (microtime(true) < $deadline) {
            $socket = @stream_socket_client('tcp://127.0.0.1:' . self::API_PORT, $errno, $error, 1);
            if ($socket === false) {
                return;
            }
            fclose($socket);
            usleep(100_000);
        }
        self::fail('The internal API still listened on port ' . self::API_PORT . ' 10 seconds after it was stopped.');
    }

    protected static function startApi(): void
    {
        if (self::$api !== null) {
            return;
        }
        $root = dirname(__DIR__, 2);
        $null = [0 => ['file', '/dev/null', 'r'], 1 => ['file', '/dev/null', 'w'], 2 => ['file', '/dev/null', 'w']];
        $process = proc_open([PHP_BINARY, '-S', '0.0.0.0:' . self::API_PORT, '-t', 'public', 'public/index.php'], $null, $pipes, $root);
        if (!is_resource($process)) {
            self::fail('The internal API did not start.');
        }
        self::$api = $process;
        $deadline = microtime(true) + 10;
        while (microtime(true) < $deadline) {
            $socket = @stream_socket_client('tcp://127.0.0.1:' . self::API_PORT, $errno, $error, 1);
            if ($socket !== false) {
                fclose($socket);
                return;
            }
            usleep(100_000);
        }
        self::fail('The internal API did not listen on port ' . self::API_PORT . ' within 10 seconds.');
    }
}
