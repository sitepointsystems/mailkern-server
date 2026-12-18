<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\MailServer\Extensions\MailServerExtensions;
use Mailkern\MailServer\MailServerUnavailable;
use Mailkern\Tests\Support\FakeExtensionSource;
use Mailkern\Tests\Support\IntegrationTestCase;
use Mailkern\Tests\Support\SampleExtension;

/**
 * The mail server's extensions as the control plane knows them (#1427 S4): read from mk-mail, kept in Redis for a
 * minute and the last answer for a week, none before mk-mail ever answered (the core knows no extension by name, #1491),
 * and every answer checked, the set-up parts of ext API 1.2 too.
 */
final class MailServerExtensionsTest extends IntegrationTestCase
{
    private const array EXAMPLE = ['name' => 'example', 'version' => '1.0.0', 'api' => '1.1',
        'protocols' => [['name' => 'examplesync', 'label' => 'Example sync', 'statement' => 'Use it with care.']], 'paths' => ['/example/'], 'internal' => ['note']];

    private function catalog(FakeExtensionSource $source): MailServerExtensions
    {
        return new MailServerExtensions($source, $this->services->redisProvider(), $this->clock);
    }

    public function testTheListComesFromTheMailServerAndIsKeptAMinute(): void
    {
        $source = FakeExtensionSource::with([self::EXAMPLE]);
        $first = $this->catalog($source);
        self::assertTrue($first->has('example'));
        self::assertFalse($first->has('devsync'), 'what mk-mail says');
        self::assertSame(['examplesync' => ['label' => 'Example sync', 'statement' => 'Use it with care.', 'extension' => 'example']], $first->protocols());
        self::assertSame('Use it with care.', $first->statement('examplesync'));
        self::assertTrue($first->serves('example', 'note'));
        self::assertFalse($first->serves('example', 'other'));
        $first->all();
        self::assertSame(1, $source->asked, 'read once a request');

        // another request within the minute reads Redis, not mk-mail
        $this->catalog($source)->all();
        self::assertSame(1, $source->asked);
        // after it, mk-mail is asked again
        $this->clock->advance('PT61S');
        $source->answer = ['status' => 200, 'body' => ['api' => '1.1', 'extensions' => []]];
        self::assertFalse($this->catalog($source)->has('example'), 'the extension went');
        self::assertSame(2, $source->asked);
    }

    public function testWhileTheMailServerCannotBeReachedTheLastListStands(): void
    {
        $source = FakeExtensionSource::with([self::EXAMPLE]);
        self::assertTrue($this->catalog($source)->has('example'));
        $this->clock->advance('PT2M');
        $source->fail = true;
        self::assertTrue($this->catalog($source)->has('example'), 'the last list, not the built-in one');
        self::assertSame(2, $source->asked);
        // and within the minute after a failed ask, mk-mail is not asked again: one slow request a minute at most
        self::assertTrue($this->catalog($source)->has('example'));
        self::assertSame(2, $source->asked);
    }

    public function testBeforeTheMailServerEverAnsweredThereAreNone(): void
    {
        self::assertSame([], MailServerExtensions::BUILT_IN, 'the core knows no extension by name');
        $source = FakeExtensionSource::none();
        $source->fail = true;
        self::assertSame([], $this->catalog($source)->all());
        $none = new MailServerExtensions(null, null, $this->clock);
        self::assertSame([], $none->all(), 'no mail server configured');
        self::assertSame([[], [], null], [$none->deviceLists(), $none->profileKinds(), $none->autodiscoverSchema(SampleExtension::SCHEMA)]);
        self::assertSame(['imap', 'pop3', 'smtp', 'jmap', 'caldav'], $none->mailboxProtocols());
        self::assertSame(['imap', 'pop3', 'smtp', 'jmap', 'caldav'], (new MailServerExtensions(FakeExtensionSource::none(), null, $this->clock))->mailboxProtocols(), 'the core alone');
    }

    public function testAnAnswerNotAsMkMailWritesItIsNoAnswer(): void
    {
        $bad = [
            'status' => ['status' => 500, 'body' => ['extensions' => []]],
            'no list' => ['status' => 200, 'body' => ['extensions' => 'devsync']],
            'a bad name' => ['status' => 200, 'body' => ['extensions' => [['name' => 'Dev-Sync']]]],
            'a repeated name' => ['status' => 200, 'body' => ['extensions' => [['name' => 'a'], ['name' => 'a']]]],
            'a bad protocol' => ['status' => 200, 'body' => ['extensions' => [['name' => 'a', 'protocols' => [['name' => 'x y', 'label' => 'X']]]]]],
            'a protocol twice' => ['status' => 200, 'body' => ['extensions' => [['name' => 'a', 'protocols' => [['name' => 'p', 'label' => 'P']]], ['name' => 'b', 'protocols' => [['name' => 'p', 'label' => 'P']]]]]],
            'no label' => ['status' => 200, 'body' => ['extensions' => [['name' => 'a', 'protocols' => [['name' => 'p', 'label' => '']]]]]],
            'a long statement' => ['status' => 200, 'body' => ['extensions' => [['name' => 'a', 'protocols' => [['name' => 'p', 'label' => 'P', 'statement' => str_repeat('x', 2001)]]]]]],
            'a bad call' => ['status' => 200, 'body' => ['extensions' => [['name' => 'a', 'internal' => ['../x']]]]],
            'too many' => ['status' => 200, 'body' => ['extensions' => array_map(static fn (int $i): array => ['name' => 'e' . $i], range(1, 33))]],
        ];
        foreach ($bad as $why => $answer) {
            try {
                MailServerExtensions::parse($answer);
                self::fail("$why was read");
            } catch (MailServerUnavailable) {
                self::addToAssertionCount(1);
            }
            // such an answer leaves the built-in list (nothing was kept yet) and is not kept
            $this->services->redis()->flushDB();
            self::assertSame(MailServerExtensions::BUILT_IN, $this->catalog(new FakeExtensionSource($answer))->all(), $why);
            self::assertFalse($this->services->redis()->exists(MailServerExtensions::REDIS_KEY) > 0, $why);
        }
        self::assertSame([['name' => 'example', 'version' => '1.0.0', 'protocols' => self::EXAMPLE['protocols'], 'internal' => ['note'],
            'setup' => ['devices' => null, 'autodiscover' => ['schemas' => [], 'protocols' => []], 'profiles' => []]]],
            MailServerExtensions::parse(['status' => 200, 'body' => ['api' => '1.1', 'extensions' => [self::EXAMPLE]]]), 'paths and api are not kept; no setup is an empty one');
    }

    /** #1491: an extension's set-up parts are read as package ext writes them, and what they say is asked by name. */
    public function testTheSetUpPartsAreReadAndChecked(): void
    {
        $m = SampleExtension::manifest();
        $c = $this->catalog(FakeExtensionSource::with([$m]));
        self::assertSame(['devsync' => $m['setup']['devices']], $c->deviceLists());
        self::assertSame('devsync', $c->autodiscoverSchema(SampleExtension::SCHEMA));
        self::assertNull($c->autodiscoverSchema('https://schemas.example.com/other'));
        self::assertSame(['extension' => 'devsync', 'protocol' => 'DevSync'], $c->autodiscoverProtocol('devsync'), 'the client may spell it in any case');
        self::assertSame(['DevSync'], $c->autodiscoverProtocols());
        self::assertSame(['onebox' => $m['setup']['profiles'][0] + ['extension' => 'devsync']], $c->profileKinds());
        self::assertSame(['devsync', null], [$c->extensionOf('devsync'), $c->extensionOf('imap')]);
        self::assertSame(['devsync'], $c->protocolsOfExtension('devsync'));
        self::assertSame(['imap', 'pop3', 'smtp', 'jmap', 'caldav', 'devsync'], $c->mailboxProtocols());

        $with = static function (callable $change) use ($m): array {
            $e = $m;
            $change($e);
            return ['status' => 200, 'body' => ['api' => '1.2', 'extensions' => [$e]]];
        };
        $bad = [
            'a device list without its calls' => $with(static function (array &$e): void { $e['internal'] = ['autodiscover', 'profile']; }),
            'no title' => $with(static function (array &$e): void { $e['setup']['devices']['title'] = ''; }),
            'no fields' => $with(static function (array &$e): void { $e['setup']['devices']['fields'] = []; }),
            'a field of no kind' => $with(static function (array &$e): void { $e['setup']['devices']['fields'][0]['kind'] = 'blob'; }),
            'a field named id' => $with(static function (array &$e): void { $e['setup']['devices']['fields'][0]['key'] = 'id'; }),
            'a field twice' => $with(static function (array &$e): void { $e['setup']['devices']['fields'][1]['key'] = 'friendly_name'; }),
            'a schema that is not a URL' => $with(static function (array &$e): void { $e['setup']['autodiscover']['schemas'] = ['urn:x']; }),
            'a schema with markup' => $with(static function (array &$e): void { $e['setup']['autodiscover']['schemas'] = ['https://x.example/"><a>']; }),
            'a JSON protocol with a space' => $with(static function (array &$e): void { $e['setup']['autodiscover']['protocols'] = ['Dev Sync']; }),
            'the core\'s kind' => $with(static function (array &$e): void { $e['setup']['profiles'][0]['kind'] = 'separate'; }),
            'a kind for a protocol not its own' => $with(static function (array &$e): void { $e['setup']['profiles'][0]['protocol'] = 'imap'; }),
            'a platform there is none of' => $with(static function (array &$e): void { $e['setup']['profiles'][0]['platforms'] = ['android']; }),
            'a password key that is not one' => $with(static function (array &$e): void { $e['setup']['profiles'][0]['password_key'] = 'Pass word'; }),
            'a profile without its call' => $with(static function (array &$e): void { $e['internal'] = ['devices', 'remove', 'autodiscover']; }),
        ];
        foreach ($bad as $why => $answer) {
            try {
                MailServerExtensions::parse($answer);
                self::fail("$why was read");
            } catch (MailServerUnavailable) {
                self::addToAssertionCount(1);
            }
        }
    }
}
