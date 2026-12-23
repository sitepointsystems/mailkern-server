<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ai;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;
use Mailkern\Tenancy\Actor;

/**
 * AI assist over JMAP (work item #1467, plan #1433 S3): the control plane's half of the capability
 * urn:mailkern:params:jmap:ai and its methods, which mk-mail hands on through the internal API with the mailbox that
 * signed in (as linked accounts do). mk-mail checks the login and the accountId, and builds the text of Ai/summarize
 * and Ai/draftReply itself from the messages the session may read, so what reaches this class is always text.
 *
 * - capability(): the capability object, or null when the tenant has no AI (AiSource: switched off, or neither a key of
 *   its own nor the platform's, #1880): then mk-mail leaves the capability out of the session, and the webmail shows no AI. It carries the model, its provider, the statement the user reads first,
 *   the sizes, the styles and a short list of languages, and the user's own setting so a client knows at once whether
 *   to show the buttons (off: no buttons, but Settings keeps the switch). translateSegments and maxSegments (#1671)
 *   say that Ai/translate takes segments: the text pieces of a message, translated one for one, so the client can
 *   put each back in its place and keep the formatting.
 * - call(): one of Ai/translate, Ai/rewrite, Ai/summarize, Ai/draftReply, Ai/suggestSubject (AssistService::run on the
 *   door jmap, which refuses while the user's switch is off or the statement is unread), AiSettings/get or
 *   AiSettings/set (MailboxAiService). The answer is the method's response or its method error: the types are 3.3's in
 *   JMAP's camel case (aiNotAvailable, noticeRequired, rateLimit with retryAfter, capReached, tooLarge, providerKey, …),
 *   each with its sentence. Spend is not in an answer to a user (decision 9: the audit only).
 */
final class AiJmap
{
    public const string CAPABILITY = 'urn:mailkern:params:jmap:ai';
    /** The method's name and the operation it runs. */
    public const array METHODS = [
        'Ai/translate' => AssistPrompts::TRANSLATE,
        'Ai/rewrite' => AssistPrompts::REWRITE,
        'Ai/summarize' => AssistPrompts::SUMMARIZE,
        'Ai/draftReply' => AssistPrompts::DRAFT_REPLY,
        'Ai/suggestSubject' => AssistPrompts::SUGGEST_SUBJECT,
    ];
    public const array SETTINGS_METHODS = ['AiSettings/get', 'AiSettings/set'];
    /** A JMAP argument and the field AssistService and MailboxAiService take it as. */
    private const array ARGUMENTS = [
        'text' => 'text',
        'segments' => 'segments',
        'toLanguage' => 'target_language',
        'style' => 'style',
        'instruction' => 'instruction',
    ];
    private const array SETTINGS_ARGUMENTS = ['enabled' => 'enabled', 'noticeSeen' => 'notice_seen', 'language' => 'language'];
    /** Which arguments each operation takes over JMAP. */
    private const array TAKES = [
        AssistPrompts::TRANSLATE => ['text', 'segments', 'toLanguage'],
        AssistPrompts::REWRITE => ['text', 'style'],
        AssistPrompts::SUMMARIZE => ['text'],
        AssistPrompts::DRAFT_REPLY => ['text', 'instruction'],
        AssistPrompts::SUGGEST_SUBJECT => ['text'],
    ];
    /** The short list of Translate's menu (plan 3.4), with "Other…" beside it in the client. */
    public const array LANGUAGES = ['en', 'da', 'de', 'es', 'fi', 'fr', 'it', 'nb', 'nl', 'pl', 'pt', 'sv'];

    public function __construct(
        private readonly Connection $db,
        private readonly AssistService $assist,
        private readonly MailboxAiService $settings,
    ) {
    }

    /**
     * The capability object for the mailbox that signed in, or null when its tenant has no AI: switched off, a key of its
     * own without a model (#1679), or no key of its own and none of the platform's (#1880). Then the webmail shows no AI
     * button. Another tenant's key is never looked at.
     *
     * @return array<string, mixed>|null
     */
    public function capability(Actor $mailbox): ?array
    {
        if (!$mailbox->isMailbox() || $mailbox->tenantId === null) {
            throw new \InvalidArgumentException('The capability is a mailbox\'s.');
        }
        $source = AiSource::forTenant($this->db, $mailbox->tenantId);
        if (!$source->on()) {
            return null;
        }
        $provider = OpenRouterModels::author($source->model);
        $maxChars = [];
        foreach (self::METHODS as $method => $op) {
            $maxChars[substr($method, 3)] = AssistPrompts::MAX_CHARS[$op];
        }
        return [
            'model' => $source->model,
            'provider' => $provider,
            'statement' => TenantAiSettings::userStatement($provider, $source->zeroRetention, $source->platform !== null),
            'maxChars' => $maxChars,
            'maxInstructionChars' => AssistPrompts::MAX_INSTRUCTION_CHARS,
            'translateSegments' => true,
            'maxSegments' => AssistPrompts::MAX_SEGMENTS,
            'styles' => AssistPrompts::STYLES,
            'languages' => self::LANGUAGES,
            'settings' => self::settings($this->settings->forMailbox((int) $mailbox->id)),
        ];
    }

    /**
     * One method call of the mailbox that signed in.
     *
     * @param array<string, mixed> $arguments
     * @return array{response: array<string, mixed>}|array{error: array<string, mixed>}
     */
    public function call(Actor $mailbox, string $method, #[\SensitiveParameter] array $arguments): array
    {
        if (!$mailbox->isMailbox()) {
            throw new \InvalidArgumentException('AI assist over JMAP runs for a mailbox.');
        }
        try {
            if ($method === 'AiSettings/get') {
                return ['response' => self::settings($this->settings->forMailbox((int) $mailbox->id))];
            }
            if ($method === 'AiSettings/set') {
                return ['response' => self::settings($this->settings->set($mailbox, self::rename($arguments, self::SETTINGS_ARGUMENTS)))];
            }
            $op = self::METHODS[$method] ?? null;
            if ($op === null) {
                return ['error' => ['type' => 'unknownMethod']];
            }
            $unknown = array_values(array_diff(array_keys($arguments), self::TAKES[$op]));
            if ($unknown !== []) {
                return ['error' => ['type' => 'invalidArguments', 'description' => 'These arguments are not taken: ' . implode(', ', $unknown) . '.', 'properties' => $unknown]];
            }
            $result = $this->assist->run($mailbox, 'jmap', $op, self::rename($arguments, self::ARGUMENTS));
        } catch (Failure $f) {
            return ['error' => self::error($f)];
        }
        $response = ['model' => $result['model'], 'text' => $result['text'] ?? null];
        if ($op === AssistPrompts::TRANSLATE) {
            $response['detectedLanguage'] = $result['detected_language'] ?? null;
            if (isset($result['segments'])) {
                // #1671: the pieces translated, as many and in the order sent, each plain text
                $response = ['model' => $result['model'], 'segments' => $result['segments'], 'detectedLanguage' => $response['detectedLanguage']];
            }
        }
        if ($op === AssistPrompts::SUGGEST_SUBJECT) {
            $response['subjects'] = $result['subjects'] ?? [];
            unset($response['text']);
        }
        return ['response' => $response + ['charsIn' => $result['chars_in'], 'charsOut' => $result['chars_out']]];
    }

    /**
     * @param array{enabled: bool, notice_seen_at: ?string, language: ?string, updated_at: ?string} $s
     * @return array{enabled: bool, noticeSeenAt: ?string, language: ?string}
     */
    private static function settings(array $s): array
    {
        return ['enabled' => $s['enabled'], 'noticeSeenAt' => Time::api($s['notice_seen_at']), 'language' => $s['language']];
    }

    /**
     * @param array<string, mixed> $arguments
     * @param array<string, string> $names
     * @return array<string, mixed>
     */
    private static function rename(array $arguments, array $names): array
    {
        $out = [];
        foreach ($arguments as $k => $v) {
            $out[$names[$k] ?? $k] = $v;
        }
        return $out;
    }

    /**
     * A refusal as a JMAP method error: the code in camel case with its sentence, retryAfter on a rate limit. A field
     * refused names the JMAP argument (properties), never what was sent; a text too long is tooLarge.
     *
     * @return array<string, mixed>
     */
    private static function error(Failure $f): array
    {
        if ($f->errorCode === 'validation_failed') {
            $back = array_flip(self::ARGUMENTS + self::SETTINGS_ARGUMENTS);
            $errors = is_array($f->extra['errors'] ?? null) ? $f->extra['errors'] : [];
            $properties = [];
            $messages = [];
            $tooLarge = false;
            foreach ($errors as $e) {
                $field = ltrim((string) ($e['pointer'] ?? ''), '/');
                $properties[] = $back[$field] ?? $field;
                $messages[] = (string) ($e['message'] ?? '');
                $tooLarge = $tooLarge || ($e['code'] ?? '') === 'too_large';
            }
            return ['type' => $tooLarge ? 'tooLarge' : 'invalidArguments', 'description' => trim(implode(' ', $messages)), 'properties' => $properties];
        }
        $type = lcfirst(str_replace('_', '', ucwords($f->errorCode, '_')));
        $error = ['type' => $type, 'description' => $f->detail];
        if (is_int($f->extra['retry_after'] ?? null)) {
            $error['retryAfter'] = $f->extra['retry_after'];
        }
        return $error;
    }
}
