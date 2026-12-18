<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Support;

use Mailkern\Kernel\Services;
use Mailkern\MailServer\Extensions\MailServerExtensions;

/**
 * A made-up mail server extension for the control plane's tests (#1491): "devsync", with a login protocol of the same
 * name, a device list, an Autodiscover schema and protocol of its own and an Apple profile kind ("onebox"). The core
 * knows no extension by name, so its tests use this one; a real extension's own tests live with it.
 */
final class SampleExtension
{
    public const string NAME = 'devsync';
    public const string PROTOCOL = 'devsync';
    public const string LABEL = 'Device Sync';
    public const string STATEMENT = 'Device Sync is a sample extension: use it at your own risk.';
    public const string SCHEMA = 'https://schemas.example.com/devsync/responseschema/2026';
    public const string JSON_PROTOCOL = 'DevSync';
    public const string KIND = 'onebox';
    public const string SENTENCE = 'one account with mail, calendars and contacts';
    public const string TITLE = 'Synced devices';
    public const string HELP = 'The devices that set this mailbox up over Device Sync.';
    public const string REMOVED = 'The device was removed and syncs from the start.';

    /** @return array<string, mixed> its entry in GET /internal/v1/extensions */
    public static function manifest(): array
    {
        return [
            'name' => self::NAME,
            'version' => '1.0.0',
            'protocols' => [['name' => self::PROTOCOL, 'label' => self::LABEL, 'statement' => self::STATEMENT]],
            'internal' => ['devices', 'remove', 'autodiscover', 'profile'],
            'setup' => [
                'devices' => [
                    'title' => self::TITLE,
                    'help' => self::HELP,
                    'removed' => self::REMOVED,
                    'fields' => [
                        ['key' => 'friendly_name', 'label' => 'Name', 'kind' => 'text'],
                        ['key' => 'model', 'label' => 'Model', 'kind' => 'text'],
                        ['key' => 'last_sync', 'label' => 'Last sync', 'kind' => 'time'],
                        ['key' => 'set_up', 'label' => 'Set up', 'kind' => 'flag'],
                    ],
                ],
                'autodiscover' => ['schemas' => [self::SCHEMA], 'protocols' => [self::JSON_PROTOCOL]],
                'profiles' => [[
                    'kind' => self::KIND, 'label' => 'One account', 'sentence' => self::SENTENCE, 'protocol' => self::PROTOCOL,
                    'password_key' => 'Password', 'platforms' => ['ios', 'ipados'],
                ]],
            ],
        ];
    }

    public static function source(): FakeExtensionSource
    {
        return FakeExtensionSource::with([self::manifest()]);
    }

    /** Give the kernel a mail server that has this extension (or, with $source, these extensions). */
    public static function use(Services $services, ?FakeExtensionSource $source = null): FakeExtensionSource
    {
        $source ??= self::source();
        // what an earlier mail server answered is forgotten: the new one is asked at once
        $window = intdiv($services->clock()->now()->getTimestamp(), MailServerExtensions::FRESH);
        $services->redis()->del(MailServerExtensions::REDIS_KEY, MailServerExtensions::REDIS_KEY . ':asked:' . $window);
        $services->useMailServerExtensions(new MailServerExtensions($source, $services->redisProvider(), $services->clock()));
        return $source;
    }

    /** The extension's profile answer: the account payload without the password and identifiers. @return array<string, mixed> */
    public static function payload(string $address, string $host): array
    {
        return ['payload' => [
            'EmailAddress' => $address, 'Host' => $host, 'PayloadDescription' => 'Everything for ' . $address,
            'PayloadDisplayName' => $address, 'PayloadType' => 'com.example.devsync.account', 'SSL' => true, 'UserName' => $address,
        ]];
    }
}
