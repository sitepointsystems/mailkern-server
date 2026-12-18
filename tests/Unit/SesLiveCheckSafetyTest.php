<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\LiveCheck\ApiClient;
use Mailkern\LiveCheck\ApiKeySecret;
use Mailkern\LiveCheck\KeyFile;
use Mailkern\LiveCheck\LiveCheckError;
use Mailkern\LiveCheck\Masker;
use Mailkern\LiveCheck\Options;
use Mailkern\LiveCheck\Recipients;
use Mailkern\LiveCheck\SendGuard;
use PHPUnit\Framework\TestCase;

/**
 * The live SES check's safety rules (work item #21): the key only from a file that others cannot read, masked
 * everywhere; addresses masked except SES's simulator; only the allowlisted recipients and never more than four
 * messages; flags checked before anything is sent.
 */
final class SesLiveCheckSafetyTest extends TestCase
{
    private string $dir;

    protected function setUp(): void
    {
        $this->dir = sys_get_temp_dir() . '/mailkern-livecheck-' . bin2hex(random_bytes(4));
        mkdir($this->dir, 0o700);
    }

    protected function tearDown(): void
    {
        foreach ((array) glob($this->dir . '/*') as $file) {
            unlink((string) $file);
        }
        rmdir($this->dir);
    }

    private function keyFile(string $content, int $mode = 0o600): string
    {
        $path = $this->dir . '/api-key-' . bin2hex(random_bytes(3));
        file_put_contents($path, $content);
        chmod($path, $mode);

        return $path;
    }

    private static function newKey(): string
    {
        return 'mk_' . bin2hex(random_bytes(24));
    }

    private static function refusal(callable $fn): string
    {
        try {
            $fn();
        } catch (LiveCheckError $e) {
            return $e->getMessage();
        }
        self::fail('Expected a LiveCheckError.');
    }

    public function testTheKeyIsReadFromItsFileTrimmed(): void
    {
        $key = self::newKey();

        self::assertSame($key, KeyFile::read($this->keyFile("$key\n"), posix: true)->reveal());
    }

    public function testAKeyFileOthersCanReadIsRefusedWhereThereArePermissions(): void
    {
        $key = self::newKey();
        $path = $this->keyFile($key, 0o644);

        $message = self::refusal(static fn () => KeyFile::read($path, posix: true));
        self::assertStringContainsString('can be read by every user on this system (mode 644). Run: chmod 600 ' . $path, $message);
        self::assertStringNotContainsString($key, $message);
        self::assertSame($key, KeyFile::read($this->keyFile($key, 0o640), posix: true)->reveal(), 'readable by the group only is allowed');
        self::assertSame($key, KeyFile::read($path, posix: false)->reveal(), 'Windows has no such mode bits to check');
    }

    public function testAMissingEmptyOrMalformedKeyFileIsRefusedWithoutShowingItsContent(): void
    {
        self::assertStringContainsString('does not exist', self::refusal(fn () => KeyFile::read($this->dir . '/nothing-here', posix: true)));
        self::assertStringContainsString('is empty', self::refusal(fn () => KeyFile::read($this->keyFile("  \n"), posix: true)));

        $almost = self::newKey() . "\nsecond line";
        $message = self::refusal(fn () => KeyFile::read($this->keyFile($almost), posix: true));
        self::assertStringContainsString('does not hold one Mailkern API key', $message);
        self::assertStringContainsString('Its content is not shown.', $message);
        self::assertStringNotContainsString(substr($almost, 0, 20), $message);
    }

    public function testATildeIsTheHomeDirectory(): void
    {
        self::assertSame('/home/someone/.config/mailkern/api-key', KeyFile::resolve(KeyFile::DEFAULT_PATH, '/home/someone'));
        self::assertSame('/etc/elsewhere', KeyFile::resolve('/etc/elsewhere', '/home/someone'));
    }

    public function testTheKeyObjectNeverPrintsTheKey(): void
    {
        $key = self::newKey();
        $secret = new ApiKeySecret($key);

        foreach ([(string) $secret, json_encode([$secret]), print_r($secret, true), 'Key: ' . $secret] as $shown) {
            self::assertStringNotContainsString($key, (string) $shown);
        }
        ob_start();
        var_dump($secret);
        self::assertStringNotContainsString($key, (string) ob_get_clean());
        $this->expectException(\LogicException::class);
        serialize($secret);
    }

    public function testTheMaskerHidesKeysTokensAndEveryAddressButTheSimulators(): void
    {
        $key = self::newKey();
        $masker = new Masker();
        $masker->addSecret($key);

        self::assertSame('key mk_**** here', $masker->text("key $key here"));
        self::assertSame('other mk_**** too', $masker->text('other mk_0123456789abcdef too'), 'anything shaped like a Mailkern key');
        self::assertSame('Authorization: Bearer mk_****', $masker->text('Authorization: Bearer abcdefABCDEF0123456789'));
        self::assertSame('to o***@example.net from n***@news.example.com', $masker->text('to owner@example.net from news@news.example.com'));
        self::assertSame(Recipients::BOUNCE . ' and ' . Recipients::SUCCESS, $masker->text(Recipients::BOUNCE . ' and ' . Recipients::SUCCESS));
        self::assertSame('"Authorization: Bearer $(cat ~/.config/mailkern/api-key)"', $masker->text('"Authorization: Bearer $(cat ~/.config/mailkern/api-key)"'), 'a command that reads the key file stays readable');
    }

    public function testOnlyTheSimulatorAddressesAndTheOwnersAddressAreAllowed(): void
    {
        $recipients = Recipients::withOwner('Owner@Example.net');

        self::assertSame([Recipients::SUCCESS, Recipients::BOUNCE, Recipients::COMPLAINT, 'owner@example.net'], array_column($recipients->plan(), 'to'));
        self::assertTrue($recipients->allows('owner@example.net'));
        self::assertTrue($recipients->allows(Recipients::COMPLAINT));
        self::assertFalse($recipients->allows('someone.else@example.net'));
        self::assertFalse($recipients->allows('ooto@simulator.amazonses.com'), 'only the three simulator addresses the check needs');
        self::assertStringContainsString('not a simulator address', self::refusal(static fn () => Recipients::withOwner(Recipients::SUCCESS)));
        self::assertStringContainsString('one e-mail address', self::refusal(static fn () => Recipients::withOwner('a@example.net, b@example.net')));
    }

    public function testTheGuardSendsOnlyToAllowedRecipientsOneEachAndNeverMoreThanFour(): void
    {
        $guard = new SendGuard(Recipients::withOwner('owner@example.net'));

        foreach ([[1, Recipients::SUCCESS], [2, Recipients::BOUNCE], [3, Recipients::COMPLAINT], [4, 'owner@example.net']] as [$slot, $to]) {
            $guard->admit($slot, [$to]);
        }
        $guard->admit(4, ['owner@example.net']);
        self::assertSame(4, $guard->count(), 'a retry of the same send does not count again');

        foreach ([
            'a fifth message' => static fn () => $guard->admit(5, [Recipients::SUCCESS]),
            'another recipient' => static fn () => (new SendGuard(Recipients::withOwner('owner@example.net')))->admit(1, ['stranger@example.org']),
            'two recipients at once' => static fn () => (new SendGuard(Recipients::withOwner('owner@example.net')))->admit(1, [Recipients::SUCCESS, Recipients::BOUNCE]),
            'the same recipient twice' => static function (): void {
                $g = new SendGuard(Recipients::withOwner('owner@example.net'));
                $g->admit(1, [Recipients::SUCCESS]);
                $g->admit(2, [Recipients::SUCCESS]);
            },
            'a slot reused for someone else' => static function (): void {
                $g = new SendGuard(Recipients::withOwner('owner@example.net'));
                $g->admit(1, [Recipients::SUCCESS]);
                $g->admit(1, [Recipients::BOUNCE]);
            },
        ] as $case => $fn) {
            $refused = false;
            try {
                $fn();
            } catch (\LogicException) {
                $refused = true;
            }
            self::assertTrue($refused, "Expected a refusal: $case.");
        }
    }

    public function testTheFlagsAreCheckedBeforeAnythingIsSent(): void
    {
        $options = Options::parse(['--from', 'Sender@Example.com', '--to=owner@example.net']);
        self::assertNotNull($options);
        self::assertSame(['https://app.mailkern.com', KeyFile::DEFAULT_PATH, 'sender@example.com', 'owner@example.net', false, null, 600, 5], [
            $options->baseUrl, $options->keyFile, $options->from, $options->recipients->owner, $options->dryRun, $options->reportPath, $options->wait, $options->interval,
        ]);
        self::assertNull(Options::parse(['--help']));

        $existing = $this->keyFile('x');
        foreach ([
            [['--to=owner@example.net'], '--from must be the verified sender'],
            [['--from=sender@example.com'], '--to is required'],
            [['--from=sender@example.com', '--to=owner@example.net', '--cc=x@example.org'], "Unknown argument '--cc=x***@example.org'"],
            [['--from=sender@example.com', '--to=owner@example.net', '--to=other@example.net'], '--to is given twice'],
            [['--from=' . Recipients::BOUNCE, '--to=owner@example.net'], 'not a simulator address'],
            [['--from=sender@example.com', '--to=owner@example.net', '--base-url=http://app.mailkern.com'], 'must use https'],
            [['--from=sender@example.com', '--to=owner@example.net', '--base-url=https://user:pw@app.mailkern.com'], 'without a user, query or fragment'],
            [['--from=sender@example.com', '--to=owner@example.net', '--wait=5'], '--wait must be a whole number of seconds from 60 to 1800'],
            [['--from=sender@example.com', '--to=owner@example.net', '--interval=0'], '--interval must be a whole number of seconds from 1 to 60'],
            [['--from=sender@example.com', '--to=owner@example.net', '--report=' . $existing], 'already exists'],
            [['--from=sender@example.com', '--to=owner@example.net', '--report=' . $this->dir . '/missing/report.md'], 'does not exist'],
            [['--from=sender@example.com', '--to=owner@example.net', '--key-file'], '--key-file needs a value'],
        ] as [$args, $expected]) {
            self::assertStringContainsString($expected, self::refusal(static fn () => Options::parse($args)), implode(' ', $args));
        }
        self::assertSame('http://localhost:8090', ApiClient::baseUrl('http://localhost:8090/'), 'plain http only for this machine');
    }

    public function testAKeyGivenAsAnArgumentIsNeverEchoed(): void
    {
        $key = self::newKey();

        $message = self::refusal(static fn () => Options::parse(['--from=sender@example.com', '--to=owner@example.net', '--key=' . $key]));

        self::assertStringContainsString("Unknown argument '--key=mk_****'", $message);
        self::assertStringNotContainsString(substr($key, 3, 12), $message);
    }
}
