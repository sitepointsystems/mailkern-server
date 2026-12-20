<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ai;

/**
 * What the control plane asks OpenRouter outside of an AI call (work item #1465, plan #1433 S1), both free:
 * - GET https://openrouter.ai/api/v1/key with a key as "Authorization: Bearer": the key's own spend and limit
 *   (data.usage, data.limit, data.limit_remaining, data.limit_reset). Asked once when a key is saved, to tell a working
 *   key from a wrong one (401) before it is kept.
 * - GET https://openrouter.ai/api/v1/models, with no key: every model with its price per token, its context length and
 *   what it takes and gives (architecture.input_modalities, .output_modalities).
 *
 * The key is in the request only: an implementation logs nothing of it, and an exception it throws does not quote it.
 * The real one is CurlOpenRouter; the test environment gets NoLiveOpenRouter, which refuses every call, and tests use
 * FakeOpenRouter.
 *
 * The AI calls themselves (#1466, plan #1433 S2) are POST /api/v1/chat/completions with the tenant's key, on
 * openrouter.ai or, for the region eu, on eu.openrouter.ai. Only AssistService makes them. They are not free: an
 * implementation never retries one.
 */
interface OpenRouter
{
    public const string HOST = 'openrouter.ai';
    public const string KEY_URL = 'https://openrouter.ai/api/v1/key';
    public const string MODELS_URL = 'https://openrouter.ai/api/v1/models';
    /** The chat completions address per region (TenantAiSettings::REGIONS). */
    public const array CHAT_URLS = [
        'global' => 'https://openrouter.ai/api/v1/chat/completions',
        'eu' => 'https://eu.openrouter.ai/api/v1/chat/completions',
    ];

    /**
     * One chat completion: $request is the JSON body (model, messages, max_tokens, provider, usage). Asked once, never
     * again on its own.
     *
     * @param array<string, mixed> $request
     * @return array{status: int, body: array<string, mixed>, retry_after: ?int} the status, the JSON object answered ([]
     *         when none) and the Retry-After header in seconds, when there is one
     * @throws \RuntimeException when no answer came (connection, TLS, timeout)
     */
    public function chat(#[\SensitiveParameter] string $key, string $region, #[\SensitiveParameter] array $request): array;

    /**
     * @return array{status: int, body: array<string, mixed>} the status, and the JSON object answered ([] when none)
     * @throws \RuntimeException when no answer came (connection, TLS, timeout)
     */
    public function key(#[\SensitiveParameter] string $key): array;

    /**
     * @return array{status: int, body: array<string, mixed>} the status, and the JSON object answered ([] when none)
     * @throws \RuntimeException when no answer came (connection, TLS, timeout)
     */
    public function models(): array;
}
