<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Json;
use Mailkern\MailServer\MailboxSettingsRules;
use PHPUnit\Framework\TestCase;

/** What a mailbox's settings document may hold (#2235): known keys only, at every level, each part and the whole limited. */
final class MailboxSettingsRulesTest extends TestCase
{
    /** @return array<string, mixed> a document with every key, in the order it is stored */
    public static function full(): array
    {
        $font = ['family' => 'system', 'size' => 14];
        return [
            'theme' => 'dark',
            'palettes' => ['light' => 'warm-paper', 'dark' => 'dark-black'],
            'fonts' => ['list' => $font, 'reading' => $font, 'compose' => $font],
            'messageBackground' => ['mode' => 'as-sent', 'colour' => '#fdf6e3'],
            'mailLayout' => ['readingPane' => 'right', 'density' => 'compact', 'groupByDate' => true],
            'listOrders' => ['m2|f9' => ['by' => 'from', 'ascending' => true], 'm1|f1' => ['by' => 'receivedAt', 'ascending' => true]],
            'swipe' => ['left' => 'delete', 'right' => 'read'],
            'readDelayMs' => 1000,
            'undoSendMs' => 5000,
            'favourites' => ['f1', 'view:saved:s1'],
            'sectionOrder' => ['account', 'labels', 'linked', 'shared'],
            'labelsTitle' => 'Mærker',
            'savedSearches' => [['id' => 's1', 'name' => 'Invoices', 'match' => 'any', 'conditions' => [['field' => 'subject', 'value' => 'invoice'], ['field' => 'unread', 'value' => '']], 'folder' => '']],
            'allInboxes' => ['show' => true, 'shared' => false],
            'unreadView' => ['show' => true, 'markRead' => false],
            'calendarOptions' => ['weekNumbers' => true, 'firstDay' => 'monday'],
            'senderPaneOptions' => ['includeSent' => false, 'showAppointments' => true, 'daysBack' => 0, 'daysAhead' => 90],
            'remoteImages' => 'ask',
            'imageSenders' => ['news@example.com'],
            'signatureOptions' => ['onNew' => true, 'onAnswer' => false, 'position' => 'above'],
        ];
    }

    /**
     * @param array<array-key, mixed> $settings
     * @return list<string> "pointer code" of each fault
     */
    private static function errors(array $settings): array
    {
        try {
            MailboxSettingsRules::clean($settings);
            return [];
        } catch (Failure $f) {
            self::assertSame(422, $f->status);
            return array_map(static fn (array $e): string => $e['pointer'] . ' ' . $e['code'], $f->extra['errors'] ?? []);
        }
    }

    public function testEveryKnownKeyIsKeptAsItWasGiven(): void
    {
        self::assertSame(MailboxSettingsRules::keys(), array_keys(self::full()), 'the sample has every key');
        self::assertSame(Json::encode(self::full()), MailboxSettingsRules::clean(self::full()));
    }

    public function testTheSameSettingsAreTheSameTextWhateverTheOrderOfTheirKeys(): void
    {
        self::assertSame(MailboxSettingsRules::clean(self::full()), MailboxSettingsRules::clean(array_reverse(self::full(), true)));
        $orders = self::full()['listOrders'];
        self::assertNotSame(
            MailboxSettingsRules::clean(['listOrders' => $orders]),
            MailboxSettingsRules::clean(['listOrders' => array_reverse($orders, true)]),
            'the order of the list orders is kept: the latest choice is last',
        );
    }

    public function testAKeyLeftOutStaysOutAndAnEmptyObjectStaysAnObject(): void
    {
        self::assertSame('{}', MailboxSettingsRules::clean([]));
        self::assertSame('{"listOrders":{},"favourites":[]}', MailboxSettingsRules::clean(['favourites' => [], 'listOrders' => []]));
    }

    public function testAnUnknownKeyIsRefusedAtEveryLevel(): void
    {
        foreach (['password', 'token', 'linkedAccounts', 'mk.theme', 'paneSizes', 'collapsedFolders', 'newMailNotify', 'snoozed', 'startView'] as $key) {
            self::assertSame(["/$key unknown_field"], self::errors(['theme' => 'dark', $key => 'x']), $key);
        }
        self::assertSame(['/swipe/token unknown_field'], self::errors(['swipe' => ['left' => 'read', 'token' => 'x']]));
        self::assertSame(['/fonts/list/password unknown_field'], self::errors(['fonts' => ['list' => ['password' => 'x']]]));
        self::assertSame(['/savedSearches/0/conditions/0/secret unknown_field'], self::errors(['savedSearches' => [['conditions' => [['secret' => 'x']]]]]));
        self::assertSame(['/listOrders/m1|f1/secret unknown_field'], self::errors(['listOrders' => ['m1|f1' => ['secret' => 'x']]]));
        self::assertSame(['/0 unknown_field'], self::errors(['theme']), 'a list is no document');
    }

    public function testAValueOfAnotherShapeIsRefused(): void
    {
        foreach ([
            '/theme format' => ['theme' => 'dark blue'],
            '/remoteImages format' => ['remoteImages' => null],
            '/readDelayMs out_of_range' => ['readDelayMs' => '1000'],
            '/undoSendMs out_of_range' => ['undoSendMs' => 60_001],
            '/messageBackground/colour format' => ['messageBackground' => ['colour' => 'red;}']],
            '/allInboxes/show type' => ['allInboxes' => ['show' => 1]],
            '/swipe type' => ['swipe' => 'left'],
            '/favourites type' => ['favourites' => ['a' => 'f1']],
            '/favourites/1 format' => ['favourites' => ['f1', ['f2']]],
            '/labelsTitle format' => ['labelsTitle' => "a\nb"],
            '/imageSenders/0 format' => ['imageSenders' => ["\xff@example.com"]],
            '/listOrders/f1 format' => ['listOrders' => ['f1' => ['by' => 'from', 'ascending' => true]]],
        ] as $error => $settings) {
            self::assertSame([$error], self::errors($settings));
        }
    }

    public function testEachPartHasItsLimit(): void
    {
        foreach ([
            '/favourites too_many' => fn (int $over): array => ['favourites' => array_fill(0, 500 + $over, 'f')],
            '/imageSenders too_many' => fn (int $over): array => ['imageSenders' => array_fill(0, 1_000 + $over, 'a@example.com')],
            '/savedSearches too_many' => fn (int $over): array => ['savedSearches' => array_fill(0, 20 + $over, ['id' => 's'])],
            '/savedSearches/0/conditions too_many' => fn (int $over): array => ['savedSearches' => [['conditions' => array_fill(0, 30 + $over, ['field' => 'unread'])]]],
            '/listOrders too_many' => fn (int $over): array => ['listOrders' => array_fill_keys(array_map(static fn (int $i): string => "m1|f$i", range(1, 200 + $over)), ['by' => 'from'])],
            '/labelsTitle format' => fn (int $over): array => ['labelsTitle' => str_repeat('æ', 40 + $over)],
        ] as $error => $settings) {
            self::assertSame([], self::errors($settings(0)), "$error: the most there may be");
            self::assertSame([$error], self::errors($settings(1)));
        }
    }

    public function testAnOversizedDocumentIsRefusedThoughEachPartIsWithinItsLimit(): void
    {
        // {"imageSenders":["…","…"]}: 19 bytes around the list, 3 per address less one comma
        $senders = array_fill(0, 256, str_repeat('a', 252));
        $size = strlen(MailboxSettingsRules::clean(['imageSenders' => $senders]));
        self::assertLessThan(MailboxSettingsRules::MAX_BYTES, $size);
        $senders[] = str_repeat('a', MailboxSettingsRules::MAX_BYTES - $size - 3);
        self::assertSame(MailboxSettingsRules::MAX_BYTES, strlen(MailboxSettingsRules::clean(['imageSenders' => $senders])));
        $senders[256] .= 'a';
        self::assertSame([' too_large'], self::errors(['imageSenders' => $senders]));
    }

    public function testARefusalNamesAtMostTwentyFaultsAndCutsALongKeyShort(): void
    {
        self::assertCount(20, self::errors(array_fill_keys(array_map(static fn (int $i): string => "k$i", range(1, 5_000)), 1)));
        self::assertSame(['/' . str_repeat('k', 64) . ' unknown_field'], self::errors([str_repeat('k', 10_000) => 1]));
        self::assertSame(['/a~1b~0c unknown_field'], self::errors(['a/b~c' => 1]));
    }
}
