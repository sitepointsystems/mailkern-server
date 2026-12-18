<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Extensions;

use Mailkern\Kernel\Clock;
use Mailkern\Kernel\RedisProvider;
use Mailkern\MailServer\Mailbox;
use Mailkern\MailServer\MailServerUnavailable;

/**
 * The mail server's extensions as the control plane knows them (#1427 S4, item #1487; docs/MAILSERVER.md, "Extensions in the control plane"):
 * what mk-mail answers at GET /internal/v1/extensions. The protocols a mailbox can be allowed, the statement next to
 * each switch, the device list and the set-up cards follow this list, so a mail server without an extension shows
 * nothing of it.
 *
 *   - The answer is kept in Redis for FRESH seconds, and the last one read for KEEP seconds: while mk-mail cannot be
 *     reached, the control plane goes on with what it last saw. Within one request it is read once.
 *   - With no mail server configured (MAILSERVER_URL), or before mk-mail ever answered, there are none (BUILT_IN):
 *     the core knows no extension by name (#1491).
 *   - An answer is checked field by field (the names as package ext's ValidName and ValidKey, lengths and counts); one
 *     that is not as mk-mail writes it counts as no answer.
 *   - An extension's set-up parts (ext API 1.2, mailserver/ext/setup.go) are what the control plane shows and answers
 *     for it: a device list (devices()), the Autodiscover requests it answers (autodiscoverSchema(),
 *     autodiscoverProtocol()) and Apple profile kinds (profileKinds()), each asked through its internal calls.
 *
 * @phpstan-type DeviceField array{key: string, label: string, kind: string}
 * @phpstan-type Devices array{title: string, help: string, removed: string, fields: list<DeviceField>}
 * @phpstan-type ProfileKind array{kind: string, label: string, sentence: string, protocol: string, password_key: string, platforms: list<string>}
 * @phpstan-type Setup array{devices: ?Devices, autodiscover: array{schemas: list<string>, protocols: list<string>}, profiles: list<ProfileKind>}
 * @phpstan-type Extension array{name: string, version: string, protocols: list<array{name: string, label: string, statement: string}>, internal: list<string>, setup: Setup}
 */
final class MailServerExtensions
{
    public const int FRESH = 60;
    public const int KEEP = 7 * 86400;
    public const string REDIS_KEY = 'mailserver:extensions';

    /** The extensions without a mail server to ask: none (#1491; the core knows none by name). */
    public const array BUILT_IN = [];

    /** The internal calls a set-up part is answered through (package ext, setup.go). */
    public const string CALL_DEVICES = 'devices';
    public const string CALL_REMOVE = 'remove';
    public const string CALL_AUTODISCOVER = 'autodiscover';
    public const string CALL_PROFILE = 'profile';

    /** The device field kinds, and the Apple platforms a profile kind may be for. */
    public const array FIELD_KINDS = ['text', 'time', 'flag'];
    public const array PLATFORMS = ['ios', 'ipados', 'macos', 'visionos'];

    private const int MAX_EXTENSIONS = 32;
    private const int MAX_PROTOCOLS = 8;
    private const int MAX_INTERNAL = 32;
    private const int MAX_LABEL = 100;
    private const int MAX_STATEMENT = 2000;
    private const int MAX_FIELDS = 12;

    /** @var ?list<Extension> */
    private ?array $list = null;

    public function __construct(
        private readonly ?ExtensionSource $source,
        private readonly ?RedisProvider $redis,
        private readonly Clock $clock,
    ) {
    }

    /** @return list<Extension> */
    public function all(): array
    {
        return $this->list ??= $this->read();
    }

    /**
     * The extensions with a device list, by name, with how to show it.
     *
     * @return array<string, Devices>
     */
    public function deviceLists(): array
    {
        $out = [];
        foreach ($this->all() as $e) {
            if ($e['setup']['devices'] !== null) {
                $out[$e['name']] = $e['setup']['devices'];
            }
        }
        return $out;
    }

    /** The extension that answers XML Autodiscover requests of this response schema; null for none. */
    public function autodiscoverSchema(string $schema): ?string
    {
        foreach ($this->all() as $e) {
            if (in_array($schema, $e['setup']['autodiscover']['schemas'], true)) {
                return $e['name'];
            }
        }
        return null;
    }

    /** The extension that answers JSON Autodiscover requests of this protocol (as the client spells it); null for none. */
    public function autodiscoverProtocol(string $protocol): ?array
    {
        foreach ($this->all() as $e) {
            foreach ($e['setup']['autodiscover']['protocols'] as $p) {
                if (strcasecmp($p, $protocol) === 0) {
                    return ['extension' => $e['name'], 'protocol' => $p];
                }
            }
        }
        return null;
    }

    /** The JSON Autodiscover protocols the extensions answer, as they spell them. @return list<string> */
    public function autodiscoverProtocols(): array
    {
        $out = [];
        foreach ($this->all() as $e) {
            array_push($out, ...$e['setup']['autodiscover']['protocols']);
        }
        return $out;
    }

    /**
     * The Apple profile kinds the extensions build, by kind, each with its extension.
     *
     * @return array<string, ProfileKind&array{extension: string}>
     */
    public function profileKinds(): array
    {
        $out = [];
        foreach ($this->all() as $e) {
            foreach ($e['setup']['profiles'] as $k) {
                $out[$k['kind']] ??= $k + ['extension' => $e['name']];
            }
        }
        return $out;
    }

    /** The extension that declares this protocol; null for a core protocol or one no extension here declares. */
    public function extensionOf(string $protocol): ?string
    {
        return $this->protocols()[$protocol]['extension'] ?? null;
    }

    /** The protocols an extension declares. @return list<string> */
    public function protocolsOfExtension(string $extension): array
    {
        $out = [];
        foreach ($this->protocols() as $name => $p) {
            if ($p['extension'] === $extension) {
                $out[] = $name;
            }
        }
        return $out;
    }

    /** Whether the mail server has this extension. */
    public function has(string $extension): bool
    {
        foreach ($this->all() as $e) {
            if ($e['name'] === $extension) {
                return true;
            }
        }
        return false;
    }

    /**
     * The login protocols the extensions add, by name, with the label, the statement and the extension.
     *
     * @return array<string, array{label: string, statement: string, extension: string}>
     */
    public function protocols(): array
    {
        return self::protocolsOf($this->all());
    }

    /**
     * The protocols a mailbox can be allowed here: the core's (Mailbox::PROTOCOLS), then the extensions', in the order
     * they declare them. The mailboxes table holds any of them (migration 0051).
     *
     * @return list<string>
     */
    public function mailboxProtocols(): array
    {
        return array_values(array_unique(array_merge(Mailbox::PROTOCOLS, array_keys($this->protocols()))));
    }

    /** Whether the mail server serves this internal call of this extension (/internal/v1/ext/<name>/<call>). */
    public function serves(string $extension, string $call): bool
    {
        foreach ($this->all() as $e) {
            if ($e['name'] === $extension) {
                return in_array($call, $e['internal'], true);
            }
        }
        return false;
    }

    /**
     * The extension protocols of a list, by name (the first extension to declare one has it).
     *
     * @param list<Extension> $list
     * @return array<string, array{label: string, statement: string, extension: string}>
     */
    public static function protocolsOf(array $list): array
    {
        $out = [];
        foreach ($list as $e) {
            foreach ($e['protocols'] as $p) {
                $out[$p['name']] ??= ['label' => $p['label'], 'statement' => $p['statement'], 'extension' => $e['name']];
            }
        }
        return $out;
    }

    /** Whether a mailbox can be allowed this extension protocol here. */
    public function offers(string $protocol): bool
    {
        return isset($this->protocols()[$protocol]);
    }

    /** The statement shown next to an extension protocol's switch; null for none. */
    public function statement(string $protocol): ?string
    {
        $s = $this->protocols()[$protocol]['statement'] ?? '';
        return $s === '' ? null : $s;
    }

    /** @return list<Extension> */
    private function read(): array
    {
        if ($this->source === null) {
            return self::BUILT_IN;
        }
        $now = $this->clock->now()->getTimestamp();
        $kept = $this->kept();
        if ($kept !== null && $now - $kept['at'] >= 0 && $now - $kept['at'] < self::FRESH) {
            return $kept['list'];
        }
        if (!$this->mayAsk($now)) {
            return $kept['list'] ?? self::BUILT_IN;
        }
        try {
            $list = self::parse($this->source->fetch());
        } catch (MailServerUnavailable) {
            return $kept['list'] ?? self::BUILT_IN;
        }
        $this->keep($now, $list);
        return $list;
    }

    /**
     * Whether this request may ask mk-mail: at most one in FRESH seconds asks, so a mail server that cannot be reached
     * slows one request a minute and not every one (the first request of each FRESH-second window of the clock asks).
     * Without Redis every request may ask.
     */
    private function mayAsk(int $now): bool
    {
        try {
            return $this->redis === null || $this->redis->get()->set(self::REDIS_KEY . ':asked:' . intdiv($now, self::FRESH), '1', ['nx', 'ex' => 2 * self::FRESH]) === true;
        } catch (\RedisException) {
            return true;
        }
    }

    /** @return ?array{at: int, list: list<Extension>} */
    private function kept(): ?array
    {
        try {
            $raw = $this->redis?->get()->get(self::REDIS_KEY);
        } catch (\RedisException) {
            return null;
        }
        if (!is_string($raw)) {
            return null;
        }
        $data = json_decode($raw, true, 16);
        if (!is_array($data) || !is_int($data['at'] ?? null) || !is_array($data['answer'] ?? null)) {
            return null;
        }
        try {
            return ['at' => $data['at'], 'list' => self::parse(['status' => 200, 'body' => $data['answer']])];
        } catch (MailServerUnavailable) {
            return null;
        }
    }

    /** @param list<Extension> $list */
    private function keep(int $now, array $list): void
    {
        try {
            $this->redis?->get()->set(self::REDIS_KEY, json_encode(['at' => $now, 'answer' => ['extensions' => $list]], JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE), ['ex' => self::KEEP]);
        } catch (\RedisException) {
            // the list is still used for this request; the next one asks mk-mail again
        }
    }

    /**
     * mk-mail's answer, checked: a 200 with {extensions: [{name, version, protocols: [{name, label, statement}],
     * internal: [...], setup?: {...}}, ...]}. Anything else is MailServerUnavailable.
     *
     * @param array{status: int, body: array<string, mixed>} $answer
     * @return list<Extension>
     */
    public static function parse(array $answer): array
    {
        $bad = static fn (string $why): MailServerUnavailable => new MailServerUnavailable('The mail server\'s extension list is not as expected: ' . $why . '.');
        if ($answer['status'] !== 200) {
            throw $bad('status ' . $answer['status']);
        }
        $extensions = $answer['body']['extensions'] ?? null;
        if (!is_array($extensions) || !array_is_list($extensions) || count($extensions) > self::MAX_EXTENSIONS) {
            throw $bad('extensions');
        }
        $out = [];
        $names = [];
        $protocolNames = [];
        foreach ($extensions as $e) {
            if (!is_array($e) || !is_string($e['name'] ?? null) || !self::validName($e['name']) || isset($names[$e['name']])) {
                throw $bad('a name');
            }
            $names[$e['name']] = true;
            $version = $e['version'] ?? '';
            if (!is_string($version) || strlen($version) > 64) {
                throw $bad('a version');
            }
            $protocols = $e['protocols'] ?? [];
            if (!is_array($protocols) || !array_is_list($protocols) || count($protocols) > self::MAX_PROTOCOLS) {
                throw $bad('protocols');
            }
            $ps = [];
            foreach ($protocols as $p) {
                if (!is_array($p) || !is_string($p['name'] ?? null) || !self::validName($p['name']) || isset($protocolNames[$p['name']])
                    || !is_string($p['label'] ?? null) || $p['label'] === '' || mb_strlen($p['label']) > self::MAX_LABEL
                    || !is_string($p['statement'] ?? '') || mb_strlen((string) ($p['statement'] ?? '')) > self::MAX_STATEMENT) {
                    throw $bad('a protocol');
                }
                $protocolNames[$p['name']] = true;
                $ps[] = ['name' => $p['name'], 'label' => $p['label'], 'statement' => (string) ($p['statement'] ?? '')];
            }
            $internal = $e['internal'] ?? [];
            if (!is_array($internal) || !array_is_list($internal) || count($internal) > self::MAX_INTERNAL) {
                throw $bad('internal calls');
            }
            foreach ($internal as $call) {
                if (!is_string($call) || preg_match('/\A[a-z0-9][a-z0-9-]{0,63}\z/', $call) !== 1) {
                    throw $bad('an internal call');
                }
            }
            $internal = array_values($internal);
            $out[] = ['name' => $e['name'], 'version' => $version, 'protocols' => $ps, 'internal' => $internal,
                'setup' => self::parseSetup($e['setup'] ?? null, $internal, array_column($ps, 'name'), $bad)];
        }
        return $out;
    }

    /**
     * An extension's set-up parts, checked as package ext's checkSetup checks them: each needs its internal calls, a
     * profile kind one of the extension's protocols. None given is none.
     *
     * @param list<string> $internal
     * @param list<string> $protocols
     * @param \Closure(string): MailServerUnavailable $bad
     * @return Setup
     */
    private static function parseSetup(mixed $s, array $internal, array $protocols, \Closure $bad): array
    {
        $out = ['devices' => null, 'autodiscover' => ['schemas' => [], 'protocols' => []], 'profiles' => []];
        if ($s === null) {
            return $out;
        }
        if (!is_array($s)) {
            throw $bad('a setup');
        }
        $text = static fn (mixed $v, int $max, bool $empty): bool => is_string($v) && ($empty || $v !== '') && mb_strlen($v) <= $max
            && preg_match('/[\x00-\x09\x0b-\x1f\x7f]/', $v) !== 1;
        $needs = static function (string ...$calls) use ($internal, $bad): void {
            foreach ($calls as $c) {
                if (!in_array($c, $internal, true)) {
                    throw $bad('a setup without its internal call ' . $c);
                }
            }
        };
        $d = $s['devices'] ?? null;
        if ($d !== null) {
            $needs(self::CALL_DEVICES, self::CALL_REMOVE);
            $fields = $d['fields'] ?? null;
            if (!is_array($d) || !$text($d['title'] ?? null, 64, false) || !$text($d['help'] ?? '', 500, true) || !$text($d['removed'] ?? '', 500, true)
                || !is_array($fields) || !array_is_list($fields) || $fields === [] || count($fields) > self::MAX_FIELDS) {
                throw $bad('a device list');
            }
            $seen = ['id' => true];
            $fs = [];
            foreach ($fields as $f) {
                if (!is_array($f) || !is_string($f['key'] ?? null) || preg_match('/\A[a-z][a-z0-9_]{0,31}\z/', $f['key']) !== 1 || isset($seen[$f['key']])
                    || !$text($f['label'] ?? null, 64, false) || !in_array($f['kind'] ?? null, self::FIELD_KINDS, true)) {
                    throw $bad('a device field');
                }
                $seen[$f['key']] = true;
                $fs[] = ['key' => $f['key'], 'label' => $f['label'], 'kind' => $f['kind']];
            }
            $out['devices'] = ['title' => $d['title'], 'help' => (string) ($d['help'] ?? ''), 'removed' => (string) ($d['removed'] ?? ''), 'fields' => $fs];
        }
        $a = $s['autodiscover'] ?? null;
        // none, as the list is kept: an extension without Autodiscover is written back with both lists empty
        if (is_array($a) && ($a['schemas'] ?? []) === [] && ($a['protocols'] ?? []) === []) {
            $a = null;
        }
        if ($a !== null) {
            $needs(self::CALL_AUTODISCOVER);
            $schemas = is_array($a) ? ($a['schemas'] ?? []) : null;
            $protos = is_array($a) ? ($a['protocols'] ?? []) : null;
            if (!is_array($schemas) || !array_is_list($schemas) || !is_array($protos) || !array_is_list($protos) || count($schemas) > 8 || count($protos) > 8 || $schemas === [] && $protos === []) {
                throw $bad('an autodiscover');
            }
            foreach ($schemas as $u) {
                if (!is_string($u) || strlen($u) > 200 || preg_match('#\Ahttps?://[\x21-\x7e]+\z#', $u) !== 1 || strpbrk($u, "\"'<>&") !== false) {
                    throw $bad('an autodiscover schema');
                }
            }
            foreach ($protos as $p) {
                if (!is_string($p) || preg_match('/\A[A-Za-z0-9]{1,32}\z/', $p) !== 1) {
                    throw $bad('an autodiscover protocol');
                }
            }
            $out['autodiscover'] = ['schemas' => $schemas, 'protocols' => $protos];
        }
        $profiles = $s['profiles'] ?? [];
        if (!is_array($profiles) || !array_is_list($profiles) || count($profiles) > 8) {
            throw $bad('profiles');
        }
        if ($profiles !== []) {
            $needs(self::CALL_PROFILE);
        }
        $kinds = [];
        foreach ($profiles as $k) {
            $platforms = is_array($k) ? ($k['platforms'] ?? []) : null;
            if (!is_array($k) || !is_string($k['kind'] ?? null) || !self::validName($k['kind']) || $k['kind'] === 'separate' || isset($kinds[$k['kind']])
                || !in_array($k['protocol'] ?? null, $protocols, true) || !$text($k['label'] ?? null, 64, false) || !$text($k['sentence'] ?? null, 200, false)
                || !is_string($k['password_key'] ?? null) || preg_match('/\A[A-Za-z0-9]{1,64}\z/', $k['password_key']) !== 1
                || !is_array($platforms) || !array_is_list($platforms) || count($platforms) > 4 || array_diff($platforms, self::PLATFORMS) !== []) {
                throw $bad('a profile kind');
            }
            $kinds[$k['kind']] = true;
            $out['profiles'][] = ['kind' => $k['kind'], 'label' => $k['label'], 'sentence' => $k['sentence'], 'protocol' => $k['protocol'],
                'password_key' => $k['password_key'], 'platforms' => array_values($platforms)];
        }
        return $out;
    }

    /** As package ext's ValidName: a lower-case letter, then letters and digits, at most 32. */
    public static function validName(string $s): bool
    {
        return preg_match('/\A[a-z][a-z0-9]{0,31}\z/', $s) === 1;
    }
}
