<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;
use Mailkern\Tenancy\Actor;

/**
 * A mailbox's settings document over JMAP (work item #2236): the control plane's half of the methods of the capability
 * urn:mailkern:params:jmap:mailboxsettings (mk-mail offers the capability itself, with MailboxSettingsRules::MAX_BYTES),
 * which mk-mail hands on through the internal API with the mailbox that signed in, as the copy rules calls are. The
 * mailbox is the actor and reaches its own document only: no argument names a mailbox.
 *
 * - MailboxSettings/get takes nothing and answers {version, settings, updatedAt}: version 0, no settings and a null
 *   updatedAt while nothing was saved.
 * - MailboxSettings/set takes the whole document (settings) and the version it was made from (version, as last read or
 *   saved; 0 for the first), and answers {version, updatedAt}. Another version than the saved one is stateMismatch and
 *   changes nothing: the client reads the document again and decides.
 * - The other refusals: invalidArguments (an argument, or a setting that is unknown or not in its form; properties
 *   names where), tooLarge, and forbidden for a mailbox that is gone.
 */
final class MailboxSettingsJmap
{
    public const string CAPABILITY = 'urn:mailkern:params:jmap:mailboxsettings';
    public const array METHODS = ['MailboxSettings/get', 'MailboxSettings/set'];
    /** What mk-mail takes as the name of a property (controlplane.DecodeLinkedAnswer). */
    private const string PROPERTY = '/\A[\x21-\x7e]{1,64}\z/';

    public function __construct(private readonly MailboxSettingsService $settings)
    {
    }

    /** @return array{response: array<string, mixed>}|array{error: array<string, mixed>} */
    public function call(Actor $mailbox, string $method, \stdClass $arguments): array
    {
        $takes = match ($method) {
            'MailboxSettings/get' => [],
            'MailboxSettings/set' => ['version', 'settings'],
            default => null,
        };
        if ($takes === null) {
            return ['error' => ['type' => 'unknownMethod']];
        }
        $args = get_object_vars($arguments);
        if (array_diff(array_map('strval', array_keys($args)), $takes) !== []) {
            return self::invalid($takes === [] ? 'This method takes no arguments but accountId.' : 'This method takes accountId, version and settings only.');
        }
        try {
            if ($method === 'MailboxSettings/get') {
                $s = $this->settings->get($mailbox);
                return ['response' => ['version' => $s->version, 'settings' => $s->settings, 'updatedAt' => Time::api($s->updatedAt)]];
            }
            $version = $args['version'] ?? null;
            if (!is_int($version) || $version < 0) {
                return self::invalid('version is the version these settings were made from: a whole number, 0 when nothing was saved yet.', ['version']);
            }
            // an object, told from an empty list: a list sent by mistake must not empty the document
            $settings = $args['settings'] ?? null;
            if (!$settings instanceof \stdClass) {
                return self::invalid('settings is an object: the whole document.', ['settings']);
            }
            $s = $this->settings->save($mailbox, $version, self::plain($settings));
            return ['response' => ['version' => $s->version, 'updatedAt' => Time::api($s->updatedAt)]];
        } catch (Failure $f) {
            return ['error' => self::error($f)];
        }
    }

    /**
     * The object with every object in it as an array, as MailboxSettingsRules takes it.
     *
     * @return array<array-key, mixed>
     */
    private static function plain(\stdClass $object): array
    {
        $deep = static function (mixed $value) use (&$deep): mixed {
            if ($value instanceof \stdClass) {
                $value = get_object_vars($value);
            }
            return is_array($value) ? array_map($deep, $value) : $value;
        };
        return array_map($deep, get_object_vars($object));
    }

    /**
     * @param list<string> $properties
     * @return array{error: array<string, mixed>}
     */
    private static function invalid(string $description, array $properties = []): array
    {
        return ['error' => ['type' => 'invalidArguments', 'description' => $description] + ($properties === [] ? [] : ['properties' => $properties])];
    }

    /** @return array<string, mixed> a refusal of the service as a method error */
    private static function error(Failure $f): array
    {
        if ($f->errorCode !== 'validation_failed') {
            return match ($f->errorCode) {
                'version_mismatch' => ['type' => 'stateMismatch', 'description' => $f->detail],
                'not_found' => ['type' => 'forbidden', 'description' => 'This mailbox may not keep settings.'],
                default => throw $f,
            };
        }
        $errors = is_array($f->extra['errors'] ?? null) ? $f->extra['errors'] : [];
        $properties = [];
        foreach ($errors as $e) {
            $at = 'settings' . $e['pointer'];
            $properties[] = preg_match(self::PROPERTY, $at) === 1 ? $at : 'settings';
        }
        // the first fault in words, the others by their place: a description stays short
        return [
            'type' => ($errors[0]['code'] ?? '') === 'too_large' ? 'tooLarge' : 'invalidArguments',
            'description' => (string) ($errors[0]['message'] ?? $f->detail),
            'properties' => array_values(array_unique($properties)),
        ];
    }
}
