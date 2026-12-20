<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\Ai\OpenRouter;

/**
 * A fake of OpenRouter's GET /api/v1/key and GET /api/v1/models (#1465), as OpenRouter's API reference gives them
 * (openrouter.ai/docs/api_reference/limits and the Models API): a known key gets 200 with data.limit,
 * data.limit_remaining, data.limit_reset and data.usage; an unknown key 401 with OpenRouter's error object. The model
 * list answers $models in the shape of /api/v1/models. $down is no answer at all (a \RuntimeException), $status another
 * answer to both (a 500, a 429).
 *
 * It keeps the keys it was asked with and counts the model list reads, so a test can see that OpenRouter, and only
 * OpenRouter, saw a key, and that the list is kept for a day.
 */
final class FakeOpenRouter implements OpenRouter
{
    /** @var array<string, array{limit: int|float|null, limit_remaining: int|float|null, limit_reset: ?string}> key => what /key answers of it */
    public array $keys = [];

    /** @var list<string> the keys asked with, in order */
    public array $asked = [];

    public int $modelReads = 0;
    public bool $down = false;
    public ?int $status = null;

    /** @var list<array<string, mixed>> the models, as /api/v1/models answers each */
    public array $models;

    public function __construct()
    {
        $this->models = [
            self::model('mistralai/mistral-small-2603', 'Mistral: Mistral Small 4', '0.00000015', '0.0000006', 131072),
            self::model('google/gemini-3.8-flash', 'Google: Gemini 3.8 Flash', '0.000000825', '0.000004125', 1048576, ['text', 'image', 'file']),
            self::model('example/image-maker', 'Example: Image Maker', '0.000001', '0.00004', 8192, ['text'], ['image', 'text']),
            self::model('openrouter/auto', 'Auto Router', '-1', '-1', 2000000),
        ];
    }

    /**
     * @param list<string> $in
     * @param list<string> $out
     * @return array<string, mixed>
     */
    public static function model(string $id, string $name, string $prompt, string $completion, int $context, array $in = ['text'], array $out = ['text']): array
    {
        return [
            'id' => $id, 'canonical_slug' => $id, 'name' => $name, 'created' => 1765000000, 'description' => "$name, a model.",
            'context_length' => $context,
            'architecture' => ['modality' => implode('+', $in) . '->' . implode('+', $out), 'input_modalities' => $in, 'output_modalities' => $out, 'tokenizer' => 'Other', 'instruct_type' => null],
            'pricing' => ['prompt' => $prompt, 'completion' => $completion, 'request' => '0', 'image' => '0'],
            'top_provider' => ['context_length' => $context, 'max_completion_tokens' => 16384, 'is_moderated' => false],
            'supported_parameters' => ['max_tokens', 'temperature', 'response_format'],
        ];
    }

    public function key(#[\SensitiveParameter] string $key): array
    {
        $this->asked[] = $key;
        if ($this->down) {
            throw new \RuntimeException('OpenRouter did not answer (curl error 28).');
        }
        if ($this->status !== null) {
            return ['status' => $this->status, 'body' => ['error' => ['code' => $this->status, 'message' => 'Internal Server Error']]];
        }
        $known = $this->keys[$key] ?? null;
        if ($known === null) {
            return ['status' => 401, 'body' => ['error' => ['code' => 401, 'message' => 'No auth credentials found']]];
        }
        return ['status' => 200, 'body' => ['data' => [
            'label' => 'sk-or-v1-abc...xyz', 'limit' => $known['limit'], 'limit_remaining' => $known['limit_remaining'], 'limit_reset' => $known['limit_reset'],
            'usage' => 0.25, 'usage_daily' => 0, 'usage_weekly' => 0.25, 'usage_monthly' => 0.25, 'is_free_tier' => false, 'include_byok_in_limit' => false,
        ]]];
    }

    /** @var list<array{key: string, region: string, request: array<string, mixed>}> every chat completion asked, in order (#1466) */
    public array $chats = [];

    /**
     * What the next chat completions answer: null for a 200 with $content and $usage, a \RuntimeException to throw
     * (no answer), or an answer of OpenRouter's as it is (status, body, retry_after).
     *
     * @var array{status: int, body: array<string, mixed>, retry_after: ?int}|\RuntimeException|null
     */
    public array|\RuntimeException|null $chatAnswer = null;
    public string $content = 'An answer from the model.';
    /** @var array<string, mixed> */
    public array $usage = ['prompt_tokens' => 120, 'completion_tokens' => 40, 'total_tokens' => 160, 'cost' => 0.000123];

    public function chat(#[\SensitiveParameter] string $key, string $region, #[\SensitiveParameter] array $request): array
    {
        $this->chats[] = ['key' => $key, 'region' => $region, 'request' => $request];
        if ($this->chatAnswer instanceof \RuntimeException) {
            throw $this->chatAnswer;
        }
        if ($this->chatAnswer !== null) {
            return $this->chatAnswer;
        }
        return ['status' => 200, 'retry_after' => null, 'body' => [
            'id' => 'gen-' . count($this->chats), 'model' => $request['model'] ?? '', 'object' => 'chat.completion',
            'choices' => [['index' => 0, 'finish_reason' => 'stop', 'message' => ['role' => 'assistant', 'content' => $this->content]]],
            'usage' => $this->usage,
        ]];
    }

    public function models(): array
    {
        $this->modelReads++;
        if ($this->down) {
            throw new \RuntimeException('OpenRouter did not answer (curl error 28).');
        }
        if ($this->status !== null) {
            return ['status' => $this->status, 'body' => ['error' => ['code' => $this->status, 'message' => 'Internal Server Error']]];
        }
        return ['status' => 200, 'body' => ['data' => $this->models]];
    }
}
