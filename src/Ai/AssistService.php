<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ai;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Logger;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\TenantSecret;
use Mailkern\Shared\RateLimit\RateLimiter;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;

/**
 * AI assist (#1466, plan #1433 S2): the one place that calls OpenRouter's chat completions, and the one place that
 * opens an OpenRouter key: the tenant's own, or the platform's for a tenant without one (#1880, AiSource). The /v1 API
 * and MCP reach it through AssistController; JMAP (S3) through the internal API. No job, cron, rule, import or push handler calls it (an architecture test checks the callers).
 *
 * Before a call, in this order (3.3):
 * 1. the tenant has AI, on its own key or the platform's: otherwise ai_not_available (409); for a mailbox
 *    (JMAP, #1467) its user has not turned AI off (ai_not_available) and has read the statement (notice_required, 409), both in MailboxAiService;
 * 2. the caller is under 30 actions an hour and 200 a day (per API key, or per mailbox over JMAP): otherwise rate_limit
 *    (429, Retry-After);
 * 3. the text is within the operation's size: otherwise too_large (422 under /text); translate's segments (#1671) are
 *    at most AssistPrompts::MAX_SEGMENTS, and their characters together within translate's size (too_large under
 *    /segments);
 * 4. this month's spend plus the call's worst case (the input at characters ÷ 3 tokens plus max_tokens, at the model's
 *    prices) stays within the cap: otherwise cap_reached (409). On the platform's key there are two caps (#1880): the
 *    operator's ceiling per tenant, and the cap all tenants on the key share. A cap counts only what was spent on its
 *    own key. Calls that run at the same moment are each checked before any of them is counted, so a cap can be passed
 *    by at most what those calls cost.
 * Then one request goes to OpenRouter with the tenant's model, provider.data_collection "deny", provider.zdr when the
 * tenant keeps zero-retention providers only, max_tokens, and no user field. Nothing is retried: a retry costs the
 * tenant money, so the user retries.
 *
 * After it, the real cost (usage.cost, or the tokens at the model's prices) is added to the month's counter in the same
 * transaction as the audit line. The audit line holds the door, the model, the prompt version, the characters in and
 * out, the cost and the outcome: never the text, an address, a subject or a message id. OpenRouter's errors map to
 * the types of 3.3, each with its sentence; a refused key, used-up credits or a model no longer offered marks the
 * status of the setting whose key it was, the tenant's (its AI assist page shows it) or the platform's.
 * Every failure says its cause in its sentence and in one warning line (#1680): the counter away, the model list away, the model not listed, no answer in time, OpenRouter not
 * reached, an error of the model's provider, an empty answer, an answer that does not fit.
 *
 * No text goes into a log, Redis, an exception's message or the audit.
 */
final class AssistService
{
    public const int PER_HOUR = 30;
    public const int PER_DAY = 200;
    public const array DOORS = ['api', 'mcp', 'jmap'];
    /** curl's CURLE_OPERATION_TIMEDOUT, the code CurlOpenRouter gives its exception when the chat had no answer in time */
    public const int CURL_TIMEOUT = 28;

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly TenantSecret $secrets,
        private readonly AuditLog $audit,
        private readonly OpenRouter $openRouter,
        private readonly OpenRouterModels $models,
        private readonly RateLimiter $limiter,
        private readonly Logger $log,
        private readonly MailboxAiService $mailboxes,
    ) {
    }

    /**
     * Runs one operation for an API key (the doors api and mcp: the /v1 API and MCP), or for the mailbox that signed
     * in to JMAP (the door jmap, #1467: through AiJmap and the internal API). $input is the request body, or the JMAP
     * method's arguments as AiJmap names them.
     *
     * @param array<string, mixed> $input
     * @return array<string, mixed> the answer: operation, model, text (or subjects, or segments for translate with
     *         segments, then text is null), detected_language for translate, chars_in, chars_out, cost_usd
     */
    public function run(Actor $actor, string $door, string $operation, #[\SensitiveParameter] array $input): array
    {
        if (!in_array($operation, AssistPrompts::OPERATIONS, true) || !in_array($door, self::DOORS, true)) {
            throw new \InvalidArgumentException('No such operation or door.');
        }
        $mailbox = $door === 'jmap';
        if ($actor->tenantId === null || $actor->tenantPublicId === null || ($mailbox ? !$actor->isMailbox() : !$actor->isApiKey())) {
            if ($mailbox) {
                throw new \InvalidArgumentException('Over JMAP, AI assist runs for the mailbox that signed in.');
            }
            throw Failure::forbidden('api_key_required', 'AI assist over the API is used with an API key of the tenant.');
        }
        if (!$mailbox && !$actor->hasScope(Scope::AI_USE, $actor->tenantId)) {
            throw Failure::forbidden('missing_scope', 'This API key lacks the scope ' . Scope::AI_USE . '.');
        }
        $tenantId = $actor->tenantId;
        $tenant = $actor->tenantPublicId;
        $settings = AiSource::forTenant($this->db, $tenantId);
        if ($settings->unavailable !== null) {
            throw Failure::conflict('ai_not_available', $settings->unavailable);
        }
        $platform = $settings->platform;
        $shared = $platform !== null;
        if ($mailbox) {
            // #1467: the user's own switch and the statement come before anything is counted or sent
            $own = $this->mailboxes->forMailbox((int) $actor->id);
            if (!$own['enabled']) {
                throw Failure::conflict('ai_not_available', 'You turned AI assist off. You can turn it on again under Settings, AI assist.');
            }
            if ($own['notice_seen_at'] === null) {
                throw Failure::conflict('notice_required', 'Read what AI assist sends where, and choose Continue, before the first use.');
            }
        }
        $this->limit($mailbox ? "ai:mailbox:{$actor->id}" : "ai:key:{$actor->id}", $tenant, $door, $operation, $settings->model);
        $checked = self::input($operation, $input);
        $segments = $checked['segments'] ?? null;
        // the audit counts the characters of the text, or of every segment (#1671); the size of the request (for
        // max_tokens and the worst case) is the JSON list the model sees, with its quotes and commas
        $charsIn = $segments === null
            ? mb_strlen($checked['text'] ?? '') + mb_strlen($checked['instruction'] ?? '')
            : array_sum(array_map(mb_strlen(...), $segments));
        $sizeIn = $segments === null ? $charsIn : mb_strlen(AssistPrompts::segmentsJson($segments));
        $maxTokens = AssistPrompts::maxTokens($operation, $sizeIn);

        $model = $this->model($tenantId, $settings->model, $tenant, $door, $operation, $shared);
        $worst = self::micro((int) ceil($sizeIn / 3) * $model['prompt_usd_per_million'] + $maxTokens * $model['completion_usd_per_million']);
        // each cap against what its own key spent: the platform's part of the tenant's month, or the rest of it
        $usage = $this->db->row('SELECT spent_micro_usd, platform_spent_micro_usd FROM tenant_ai_usage WHERE tenant_id = ? AND month = ?', [$tenantId, $this->month()]);
        $onPlatform = (int) ($usage['platform_spent_micro_usd'] ?? 0);
        $spent = $shared ? $onPlatform : (int) ($usage['spent_micro_usd'] ?? 0) - $onPlatform;
        $usedUp = match (true) {
            $spent + $worst > $settings->tenantCapMicroUsd => 'Your organisation\'s AI budget for this month is used up.',
            $platform !== null && $platform->spentIn($this->month()) + $worst > (int) $platform->capMicroUsd => 'The AI budget that the organisations on this mail service share is used up for this month.',
            default => null,
        };
        if ($usedUp !== null) {
            $this->record($actor, $tenantId, $tenant, $door, $operation, $settings->model, $charsIn, 0, 0, 'cap_reached', $shared);
            throw Failure::conflict('cap_reached', $usedUp . ' It renews on 1 ' . $this->nextMonthName() . '.');
        }

        [$holder, $purpose] = $shared ? [TenantAiService::OPERATOR, TenantAiService::OPERATOR_PURPOSE] : [$tenant, TenantAiService::PURPOSE];
        try {
            $key = $this->secrets->open(TenantAiService::AREA, $holder, $purpose, $settings->keySealed);
        } catch (CryptoException) {
            $this->log->warning('OpenRouter key does not open', ['tenant' => $holder]);
            throw Failure::conflict('ai_not_available', $shared
                ? 'The OpenRouter key of this mail service cannot be used: its operator can set it again.'
                : 'Your organisation\'s OpenRouter key cannot be used: an owner can set it again on the AI assist page.');
        }
        $provider = ['data_collection' => 'deny'];
        if ($settings->zeroRetention) {
            $provider['zdr'] = true;
        }
        $request = [
            'model' => $settings->model,
            'messages' => AssistPrompts::messages($operation, $checked),
            'max_tokens' => $maxTokens,
            'provider' => $provider,
            'usage' => ['include' => true],
        ];
        $timedOut = false;
        try {
            $answer = $this->openRouter->chat($key, $settings->region, $request);
        } catch (\RuntimeException $e) {
            // CurlOpenRouter gives curl's error number as the code; its message holds neither the key nor the text
            $answer = null;
            $timedOut = $e->getCode() === self::CURL_TIMEOUT;
        }
        unset($key, $request);
        $failed = $this->failure($answer, $settings->model, $timedOut, $shared);
        if ($failed !== null) {
            [$failure, $cause] = $failed;
            $marks = ['provider_key' => TenantAiSettings::ERROR_KEY, 'provider_credits' => TenantAiSettings::ERROR_CREDITS, 'model_unavailable' => TenantAiSettings::ERROR_MODEL];
            if (isset($marks[$failure->errorCode])) {
                $this->mark($tenantId, $marks[$failure->errorCode], $shared);
            }
            $this->logFailure($tenant, $door, $operation, $settings->model, $failure, $cause, $answer['status'] ?? null);
            $this->record($actor, $tenantId, $tenant, $door, $operation, $settings->model, $charsIn, 0, 0, $failure->errorCode, $shared);
            throw $failure;
        }
        /** @var array{status: int, body: array<string, mixed>, retry_after: ?int} $answer */
        $content = $answer['body']['choices'][0]['message']['content'];
        if ($segments === null) {
            $result = AssistPrompts::answer($operation, $content);
            $charsOut = mb_strlen($result['text'] ?? implode("\n", $result['subjects'] ?? []));
        } else {
            // a list of another length, or not a list of strings, is not an answer: as an empty one, and not asked again
            $result = AssistPrompts::segmentsAnswer($content, count($segments));
            if ($result === null) {
                $failure = self::unavailable("The model {$settings->model} answered, but not with the pieces of text it was given, so the answer cannot be used. " . self::again($shared));
                $this->logFailure($tenant, $door, $operation, $settings->model, $failure, 'unusable_reply', 200);
                $this->record($actor, $tenantId, $tenant, $door, $operation, $settings->model, $charsIn, 0, 0, 'provider_unavailable', $shared);
                throw $failure;
            }
            $charsOut = array_sum(array_map(mb_strlen(...), $result['segments']));
        }
        $cost = $this->cost($answer['body']['usage'] ?? null, $model);
        $this->db->transaction(function () use ($actor, $tenantId, $tenant, $door, $operation, $settings, $shared, $charsIn, $charsOut, $cost): void {
            $month = $this->month();
            $this->db->execute(
                'INSERT INTO tenant_ai_usage (tenant_id, month, spent_micro_usd, actions, platform_spent_micro_usd, platform_actions) VALUES (?, ?, ?, 1, ?, ?)'
                . ' ON DUPLICATE KEY UPDATE spent_micro_usd = spent_micro_usd + VALUES(spent_micro_usd), actions = actions + 1,'
                . ' platform_spent_micro_usd = platform_spent_micro_usd + VALUES(platform_spent_micro_usd), platform_actions = platform_actions + VALUES(platform_actions)',
                [$tenantId, $month, $cost, $shared ? $cost : 0, $shared ? 1 : 0],
            );
            if ($shared) {
                // assignments run left to right: the spend is set while spent_month is still the month it was counted for
                $this->db->execute('UPDATE platform_ai_settings SET spent_micro_usd = IF(spent_month = ?, spent_micro_usd, 0) + ?, spent_month = ? WHERE id = 1', [$month, $cost, $month]);
            }
            $this->record($actor, $tenantId, $tenant, $door, $operation, $settings->model, $charsIn, $charsOut, $cost, 'ok', $shared);
        });
        return ['object' => 'ai_result', 'operation' => $operation, 'model' => $settings->model] + $result + [
            'chars_in' => $charsIn,
            'chars_out' => $charsOut,
            'cost_usd' => TenantAiSettings::usd($cost),
        ];
    }

    /**
     * The fields of an operation, checked: the text (trimmed, required, within the size), and the language, the style
     * or the instruction where the operation takes one. Translate takes segments instead of the text (#1671): a list of
     * at most MAX_SEGMENTS non-empty strings, kept as they are, whose characters together are within the size; never
     * both. A 422 names every field that is wrong; it never quotes the text.
     *
     * @param array<string, mixed> $input
     * @return array{text?: string, segments?: list<string>, target_language?: string, style?: string, instruction?: string}
     */
    private static function input(string $operation, array $input): array
    {
        $out = [];
        $errors = [];
        $text = $input['text'] ?? null;
        $max = AssistPrompts::MAX_CHARS[$operation];
        if ($operation === AssistPrompts::TRANSLATE && array_key_exists('segments', $input)) {
            if (array_key_exists('text', $input)) {
                $errors[] = ['pointer' => '/segments', 'code' => 'conflict', 'message' => 'Send either the text or the segments, not both.'];
            } else {
                $segments = self::segments($input['segments'], $max);
                if (array_is_list($segments)) {
                    $out['segments'] = $segments;
                } else {
                    $errors[] = $segments;
                }
            }
        } elseif (!is_string($text) || trim($text) === '') {
            $errors[] = ['pointer' => '/text', 'code' => 'required', 'message' => 'Send the text to work on.'];
        } elseif (!mb_check_encoding($text, 'UTF-8')) {
            $errors[] = ['pointer' => '/text', 'code' => 'format', 'message' => 'The text is not valid UTF-8.'];
        } elseif (mb_strlen($text) > $max) {
            $errors[] = ['pointer' => '/text', 'code' => 'too_large', 'message' => 'The text is longer than this action takes: at most ' . number_format($max, 0, '.', ',') . ' characters.'];
        } else {
            $out['text'] = trim($text);
        }
        if ($operation === AssistPrompts::TRANSLATE) {
            $language = $input['target_language'] ?? null;
            if (is_string($language) && preg_match(AssistPrompts::LANGUAGE, $language) === 1) {
                $out['target_language'] = $language;
            } else {
                $errors[] = ['pointer' => '/target_language', 'code' => 'format', 'message' => 'Name the language to translate into as a BCP 47 tag, such as en, de or pt-BR.'];
            }
        }
        if ($operation === AssistPrompts::REWRITE) {
            $style = $input['style'] ?? null;
            if (is_string($style) && in_array($style, AssistPrompts::STYLES, true)) {
                $out['style'] = $style;
            } else {
                $errors[] = ['pointer' => '/style', 'code' => 'enum', 'message' => 'The style is shorter, professional, legal, casual, friendly or fix (spelling and grammar only).'];
            }
        }
        if ($operation === AssistPrompts::DRAFT_REPLY) {
            $instruction = $input['instruction'] ?? null;
            if (!is_string($instruction) || trim($instruction) === '') {
                $errors[] = ['pointer' => '/instruction', 'code' => 'required', 'message' => 'Say what the reply should say, such as "say yes, Thursday 10:00 works".'];
            } elseif (!mb_check_encoding($instruction, 'UTF-8') || mb_strlen($instruction) > AssistPrompts::MAX_INSTRUCTION_CHARS) {
                $errors[] = ['pointer' => '/instruction', 'code' => 'too_large', 'message' => 'The instruction is at most ' . number_format(AssistPrompts::MAX_INSTRUCTION_CHARS, 0, '.', ',') . ' characters.'];
            } else {
                $out['instruction'] = trim($instruction);
            }
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        /** @var array{text?: string, segments?: list<string>, target_language?: string, style?: string, instruction?: string} */
        return $out;
    }

    /**
     * Translate's segments (#1671), checked: the list, or the one error that refuses it (never quoting a piece).
     *
     * @return list<string>|array{pointer: string, code: string, message: string}
     */
    private static function segments(mixed $segments, int $max): array
    {
        $most = AssistPrompts::MAX_SEGMENTS;
        if (!is_array($segments) || !array_is_list($segments) || $segments === []) {
            return ['pointer' => '/segments', 'code' => 'required', 'message' => 'Send the segments as a list of one or more pieces of text.'];
        }
        if (count($segments) > $most) {
            return ['pointer' => '/segments', 'code' => 'too_large', 'message' => 'The segments are more than this action takes: at most ' . number_format($most, 0, '.', ',') . ' pieces.'];
        }
        $chars = 0;
        foreach ($segments as $i => $piece) {
            if (!is_string($piece) || $piece === '') {
                return ['pointer' => '/segments', 'code' => 'format', 'message' => 'Segment ' . ($i + 1) . ' is not a piece of text: each segment is a non-empty string.'];
            }
            if (!mb_check_encoding($piece, 'UTF-8')) {
                return ['pointer' => '/segments', 'code' => 'format', 'message' => 'Segment ' . ($i + 1) . ' is not valid UTF-8.'];
            }
            $chars += mb_strlen($piece);
        }
        if ($chars > $max) {
            return ['pointer' => '/segments', 'code' => 'too_large', 'message' => 'The segments are longer than this action takes: at most ' . number_format($max, 0, '.', ',') . ' characters together.'];
        }
        /** @var list<string> $segments */
        return $segments;
    }

    /** 30 an hour and 200 a day; over either, rate_limit with the seconds until the window turns. */
    private function limit(string $who, string $tenant, string $door, string $operation, string $model): void
    {
        try {
            [$hourOk, , $hourReset] = $this->limiter->hit("$who:h", self::PER_HOUR, 3600);
            [$dayOk, , $dayReset] = $this->limiter->hit("$who:d", self::PER_DAY, 86400);
        } catch (\Throwable $e) {
            // Mailkern's own side: the counter (Redis) is away, so nothing is sent rather than sent uncounted
            $failure = self::unavailable('AI assist cannot count its uses right now, so nothing was sent to the AI service. Try again in a few minutes.');
            $this->logFailure($tenant, $door, $operation, $model, $failure, 'limiter_unavailable', null, $e::class);
            throw $failure;
        }
        if (!$hourOk || !$dayOk) {
            $after = !$hourOk ? $hourReset : $dayReset;
            throw Failure::tooManyRequests('You have used AI assist as often as it may be used for now (' . self::PER_HOUR . ' an hour, ' . self::PER_DAY . ' a day). Try again later.', $after, 'rate_limit');
        }
    }

    /**
     * The tenant's model with its prices; a model OpenRouter no longer lists marks the status and is refused before a
     * request is sent.
     *
     * @return array{id: string, prompt_usd_per_million: float, completion_usd_per_million: float}
     */
    private function model(int $tenantId, string $slug, string $tenant, string $door, string $operation, bool $shared): array
    {
        try {
            $model = $this->models->find($slug);
        } catch (\RuntimeException $e) {
            $failure = self::unavailable("Mailkern could not load OpenRouter's model list to check the model $slug and its price, so nothing was sent. Try again in a few minutes.");
            $this->logFailure($tenant, $door, $operation, $slug, $failure, 'model_list_unavailable', null, $e::class);
            throw $failure;
        }
        if ($model === null) {
            $this->mark($tenantId, TenantAiSettings::ERROR_MODEL, $shared);
            $failure = self::modelGone($slug, $shared);
            $this->logFailure($tenant, $door, $operation, $slug, $failure, 'model_not_listed', null);
            throw $failure;
        }
        return $model;
    }

    /**
     * OpenRouter's answer as one of 3.3's errors with the cause the log names (#1680), or null when it is a usable
     * answer. provider_unavailable stays the type of every cause a tenant cannot fix in the settings, but its sentence
     * says which it was: no answer in time, OpenRouter not reached, an error of the model's provider, an empty answer.
     * On the platform's key ($shared, #1880) the sentences name its operator: no one in the tenant can fix it.
     *
     * @param array{status: int, body: array<string, mixed>, retry_after: ?int}|null $answer
     * @return array{0: Failure, 1: string}|null
     */
    private function failure(?array $answer, string $model, bool $timedOut, bool $shared): ?array
    {
        $who = self::who($shared);
        $whose = $shared ? 'this mail service\'s' : 'your organisation\'s';
        $timeout = [self::unavailable("The model $model did not answer in time. " . self::again($shared)), 'timeout'];
        if ($answer === null) {
            return $timedOut ? $timeout : [self::unavailable('OpenRouter could not be reached, so nothing was done. Try again in a few minutes.'), 'unreachable'];
        }
        $status = $answer['status'];
        $body = $answer['body'];
        $message = is_string($body['error']['message'] ?? null) ? $body['error']['message'] : '';
        $empty = [self::unavailable("The model $model sent back an empty answer. " . self::again($shared)), 'empty_reply'];
        if ($status === 200 && !isset($body['error']) && !isset($body['choices'][0]['error'])) {
            $content = $body['choices'][0]['message']['content'] ?? null;
            return is_string($content) && trim($content) !== '' ? null : $empty;
        }
        $inside = $status === 200;
        if ($inside) {
            // an error inside a 200: OpenRouter's code, if any, is the status the provider gave
            $inner = $body['error'] ?? $body['choices'][0]['error'];
            $status = is_array($inner) && is_int($inner['code'] ?? null) ? $inner['code'] : 502;
            $message = is_array($inner) && is_string($inner['message'] ?? null) ? $inner['message'] : '';
            if ($status === 200) {
                $status = 502;
            }
        }
        // OpenRouter's words when no provider of the model passes the account's or the request's privacy rules
        $privacy = $message !== '' && preg_match('/data policy|allowed providers|zero data retention|\bzdr\b/i', $message) === 1;
        $namesModel = $message !== '' && (str_contains($message, $model) || preg_match('/\bmodel\b/i', $message) === 1);
        $noProvider = Failure::unavailable('no_provider', "No provider of $model meets $whose privacy setting. $who can pick another model.");
        $providerError = [self::unavailable("The provider of the model $model answered with an error (" . ($inside ? 'inside OpenRouter\'s answer, ' : '') . "status $status). " . self::again($shared)), 'provider_error'];
        return match (true) {
            $status === 402 => [Failure::unavailable('provider_credits', ucfirst($whose) . " OpenRouter credits are used up. $who can add credits at OpenRouter."), 'credits'],
            $status === 401 => [Failure::unavailable('provider_key', "OpenRouter refused $whose key. $who can replace it in the settings."), 'key_refused'],
            $status === 403 => [Failure::unavailable('provider_refused', "OpenRouter refused this request (a limit or a rule on $whose account)."), 'refused'],
            $status === 429 => [Failure::tooManyRequests('The AI service is busy. Try again in a minute.', $answer['retry_after'] ?? 60, 'rate_limit'), 'busy'],
            $status === 408 || $status === 504 => $timeout,
            $status === 503 || (($status === 404 || $status === 400) && $privacy) => [$noProvider, 'no_provider'],
            // a 404 of the chat address is a model OpenRouter no longer routes, whatever its words
            $status === 404 || ($status === 400 && $namesModel) => [self::modelGone($model, $shared), 'model_unavailable'],
            default => $providerError,
        };
    }

    /** provider_unavailable (503) with the sentence of its cause. */
    private static function unavailable(string $sentence): Failure
    {
        return Failure::unavailable('provider_unavailable', $sentence);
    }

    /**
     * One warning line per failed action (#1680), naming the cause: the tenant, the door, the operation, the model,
     * the type, the cause and OpenRouter's status. Never the text, the key or OpenRouter's own message (it can quote
     * either).
     */
    private function logFailure(string $tenant, string $door, string $operation, string $model, Failure $failure, string $cause, ?int $status, ?string $error = null): void
    {
        $this->log->warning('ai assist failed', array_filter([
            'tenant' => $tenant,
            'door' => $door,
            'operation' => $operation,
            'model' => $model,
            'code' => $failure->errorCode,
            'cause' => $cause,
            'status' => $status,
            'error' => $error,
        ], static fn (mixed $v): bool => $v !== null));
    }

    private static function modelGone(string $model, bool $shared): Failure
    {
        return Failure::unavailable('model_unavailable', "The model $model is no longer offered. " . self::who($shared) . ' can pick another.');
    }

    /** Who can change the setting a call ran on: an admin of the tenant, or on the platform's key its operator (#1880). */
    private static function who(bool $shared): string
    {
        return $shared ? 'The operator of this mail service' : 'An admin';
    }

    private static function again(bool $shared): string
    {
        return 'Try again. If it keeps happening, ' . lcfirst(self::who($shared)) . ' can pick another model' . ($shared ? '.' : ' on the AI assist page.');
    }

    /**
     * What the call cost, in micro-dollars: OpenRouter's usage.cost when it gives one, else the tokens at the prices.
     *
     * @param array{id: string, prompt_usd_per_million: float, completion_usd_per_million: float} $model
     */
    private function cost(mixed $usage, array $model): int
    {
        if (!is_array($usage)) {
            return 0;
        }
        $cost = $usage['cost'] ?? null;
        if ((is_int($cost) || is_float($cost)) && $cost >= 0 && $cost < 1000) {
            return (int) round($cost * 1_000_000);
        }
        $in = is_int($usage['prompt_tokens'] ?? null) ? max(0, $usage['prompt_tokens']) : 0;
        $out = is_int($usage['completion_tokens'] ?? null) ? max(0, $usage['completion_tokens']) : 0;
        return (int) round($in * $model['prompt_usd_per_million'] + $out * $model['completion_usd_per_million']);
    }

    /** Tokens times US dollars per million tokens, as micro-dollars, rounded up. */
    private static function micro(float $tokensTimesUsdPerMillion): int
    {
        return (int) ceil($tokensTimesUsdPerMillion);
    }

    /** The error on the status of the setting whose key it was. */
    private function mark(int $tenantId, string $error, bool $shared): void
    {
        if ($shared) {
            $this->db->execute('UPDATE platform_ai_settings SET last_error = ?, last_error_at = ? WHERE id = 1', [$error, $this->db->now()]);
            return;
        }
        $this->db->execute('UPDATE tenant_ai_settings SET last_error = ?, last_error_at = ? WHERE tenant_id = ?', [$error, $this->db->now(), $tenantId]);
    }

    private function record(Actor $actor, int $tenantId, string $tenant, string $door, string $operation, string $model, int $charsIn, int $charsOut, int $costMicro, string $outcome, bool $shared): void
    {
        $this->audit->record($actor, $tenantId, 'ai.' . $operation, 'tenant', $tenant, [
            'door' => $door,
            'model' => $model,
            'prompt_version' => AssistPrompts::VERSION,
            'chars_in' => $charsIn,
            'chars_out' => $charsOut,
            'cost_micro_usd' => $costMicro,
            'outcome' => $outcome,
        ] + ($shared ? ['key' => 'platform'] : []));
    }

    private function month(): string
    {
        return $this->clock->now()->setTimezone(new \DateTimeZone('UTC'))->format('Y-m');
    }

    private function nextMonthName(): string
    {
        return $this->clock->now()->setTimezone(new \DateTimeZone('UTC'))->modify('first day of next month')->format('F');
    }
}
