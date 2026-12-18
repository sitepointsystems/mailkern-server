<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

use Mailkern\Kernel\Fields;

/**
 * Validation of webhook endpoint input. Whether the URL can be reached safely (https, no credentials, a host
 * that resolves to a public address) is the SsrfGuard's call, made by WebhookService after these rules:
 *
 * - url: required on create; text up to 2000 characters, no spaces or control characters.
 * - description: free text up to 255 characters, no control characters; empty when left out on create.
 * - event_types: required on create; a list of 1 to 20 distinct entries, each "*", a family ("message.*") or a
 *   type of WebhookEvents' catalog.
 * - paused (update only): true pauses the endpoint, false resumes it (a disabled one too, with a fresh streak).
 */
final class WebhookEndpointRules
{
    public const int URL_MAX = 2000;
    public const int DESCRIPTION_MAX = 255;
    public const int EVENT_TYPES_MAX = 20;

    /**
     * @param array<string, mixed> $input
     * @return array{url: string, description: string, event_types: list<string>}
     */
    public static function forCreate(array $input): array
    {
        $f = (new Fields($input))->only(['url', 'description', 'event_types']);
        self::url($f, $input, true);
        $f->text('description', 'Description', 0, self::DESCRIPTION_MAX, false);
        self::eventTypes($f, $input, true);
        $clean = $f->done();
        /** @var array{url: string, description: string, event_types: list<string>} */
        return ['url' => $clean['url'], 'description' => $clean['description'] ?? '', 'event_types' => $clean['event_types']];
    }

    /**
     * @param array<string, mixed> $input
     * @return array{url?: string, description?: string, event_types?: list<string>, paused?: bool}
     */
    public static function forUpdate(array $input): array
    {
        $f = (new Fields($input))->only(['url', 'description', 'event_types', 'paused']);
        self::url($f, $input, false);
        $f->text('description', 'Description', 0, self::DESCRIPTION_MAX, false);
        self::eventTypes($f, $input, false);
        $f->bool('paused', 'Paused');
        /** @var array{url?: string, description?: string, event_types?: list<string>, paused?: bool} */
        return $f->done();
    }

    /** @param array<string, mixed> $input */
    private static function url(Fields $f, array $input, bool $required): void
    {
        if (!array_key_exists('url', $input)) {
            if ($required) {
                $f->error('url', 'required', 'URL is required.');
            }
            return;
        }
        $url = $input['url'];
        if (!is_string($url) || trim($url) === '') {
            $f->error('url', is_string($url) ? 'required' : 'type', is_string($url) ? 'URL is required.' : 'URL must be text.');
            return;
        }
        $url = trim($url);
        if (strlen($url) > self::URL_MAX) {
            $f->error('url', 'max_length', 'URL can be at most 2000 characters.');
        } elseif (preg_match('/[\s\x00-\x1F\x7F]/', $url) === 1) {
            $f->error('url', 'format', 'URL cannot contain spaces or control characters.');
        } elseif (!preg_match('#^[a-z][a-z0-9+.-]*://#i', $url)) {
            $f->error('url', 'format', 'Enter a full URL such as https://example.com/hooks/mailkern.');
        } else {
            $f->accept('url', $url);
        }
    }

    /** @param array<string, mixed> $input */
    private static function eventTypes(Fields $f, array $input, bool $required): void
    {
        if (!array_key_exists('event_types', $input)) {
            if ($required) {
                $f->error('event_types', 'required', 'Pick at least one event type, or "*" for everything.');
            }
            return;
        }
        $value = $input['event_types'];
        if (!is_array($value) || !array_is_list($value)) {
            $f->error('event_types', 'type', 'Event types must be a list.');
            return;
        }
        if ($value === []) {
            $f->error('event_types', 'required', 'Pick at least one event type, or "*" for everything.');
            return;
        }
        if (count($value) > self::EVENT_TYPES_MAX) {
            $f->error('event_types', 'max_items', 'Pick at most 20 event types; use a family such as "message.*" for more.');
            return;
        }
        $clean = [];
        foreach ($value as $i => $entry) {
            if (!is_string($entry) || !WebhookEvents::isValidSubscription(trim($entry))) {
                $f->error("event_types/$i", 'unknown_event', 'Unknown event type ' . (is_string($entry) ? "\"$entry\"" : '') . '. Use "*", a family such as "message.*", or a type of the catalog.');
                return;
            }
            $clean[] = trim($entry);
        }
        if (count(array_unique($clean)) !== count($clean)) {
            $f->error('event_types', 'unique', 'Event types list a value twice.');
            return;
        }
        $f->accept('event_types', $clean);
    }
}
