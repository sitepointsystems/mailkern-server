<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ai;

use Mailkern\Kernel\Logger;
use Mailkern\Kernel\RedisProvider;

/**
 * OpenRouter's models a tenant can pick for AI assist (work item #1465, plan #1433 3.2): the text-in, text-out ones from
 * OpenRouter's public model list, each with its price per million tokens in and out and its context length. The list is
 * kept in Redis for a day (TTL); Redis being away only costs a fresh ask. Nothing of a tenant is in it.
 *
 * A model is text-in, text-out when it takes text and gives text only. A model without a usable price (OpenRouter's
 * routers answer -1) is left out, as a call's worst case could not be counted against the cap (S2).
 */
final class OpenRouterModels
{
    public const int TTL = 86400;
    public const int MAX_MODELS = 2000;
    private const string CACHE_KEY = 'openrouter:models:v1';
    public const string SLUG_PATTERN = '/\A[a-z0-9~][a-z0-9._~-]{0,60}\/[A-Za-z0-9][A-Za-z0-9._:~-]{0,138}\z/';

    /** @var list<array{id: string, name: string, provider: string, prompt_usd_per_million: float, completion_usd_per_million: float, context_length: ?int}>|null */
    private ?array $list = null;

    public function __construct(private readonly OpenRouter $openRouter, private readonly RedisProvider $redis, private readonly Logger $log)
    {
    }

    /**
     * The models, sorted by id.
     *
     * @return list<array{id: string, name: string, provider: string, prompt_usd_per_million: float, completion_usd_per_million: float, context_length: ?int}>
     * @throws \RuntimeException when OpenRouter cannot be asked and nothing is kept
     */
    public function all(): array
    {
        if ($this->list !== null) {
            return $this->list;
        }
        $cached = $this->cached();
        if ($cached !== null) {
            return $this->list = $cached;
        }
        ['status' => $status, 'body' => $body] = $this->openRouter->models();
        $data = $body['data'] ?? null;
        if ($status !== 200 || !is_array($data) || !array_is_list($data)) {
            throw new \RuntimeException("OpenRouter's model list answered $status.");
        }
        $list = self::parse($data);
        if ($list === []) {
            throw new \RuntimeException("OpenRouter's model list holds no text model.");
        }
        try {
            $this->redis->get()->setex(self::CACHE_KEY, self::TTL, json_encode($list, JSON_THROW_ON_ERROR));
        } catch (\Throwable $e) {
            $this->log->warning('openrouter model list cannot be kept', ['error' => $e::class]);
        }
        return $this->list = $list;
    }

    /**
     * One model by its slug, or null when OpenRouter does not list it as a text model.
     *
     * @return array{id: string, name: string, provider: string, prompt_usd_per_million: float, completion_usd_per_million: float, context_length: ?int}|null
     * @throws \RuntimeException when OpenRouter cannot be asked and nothing is kept
     */
    public function find(string $slug): ?array
    {
        foreach ($this->all() as $model) {
            if ($model['id'] === $slug) {
                return $model;
            }
        }
        return null;
    }

    /** The model maker's part of a slug ("mistralai" of "mistralai/mistral-small-2603"), which names the provider. */
    public static function author(string $slug): string
    {
        return ltrim(explode('/', $slug, 2)[0], '~');
    }

    /**
     * @param list<mixed> $data
     * @return list<array{id: string, name: string, provider: string, prompt_usd_per_million: float, completion_usd_per_million: float, context_length: ?int}>
     */
    public static function parse(array $data): array
    {
        $out = [];
        foreach ($data as $m) {
            if (!is_array($m) || !is_string($m['id'] ?? null) || preg_match(self::SLUG_PATTERN, $m['id']) !== 1) {
                continue;
            }
            $arch = is_array($m['architecture'] ?? null) ? $m['architecture'] : [];
            $in = $arch['input_modalities'] ?? null;
            $outModes = $arch['output_modalities'] ?? null;
            if (!is_array($in) || !is_array($outModes)) {
                // the older form: "text+image->text"
                $modality = is_string($arch['modality'] ?? null) ? explode('->', $arch['modality'], 2) : [];
                if (count($modality) !== 2) {
                    continue;
                }
                [$in, $outModes] = [explode('+', $modality[0]), explode('+', $modality[1])];
            }
            if (!in_array('text', $in, true) || array_values($outModes) !== ['text']) {
                continue;
            }
            $pricing = is_array($m['pricing'] ?? null) ? $m['pricing'] : [];
            $prompt = self::perMillion($pricing['prompt'] ?? null);
            $completion = self::perMillion($pricing['completion'] ?? null);
            if ($prompt === null || $completion === null) {
                continue;
            }
            $name = is_string($m['name'] ?? null) ? mb_substr(trim($m['name']), 0, 120) : $m['id'];
            $context = $m['context_length'] ?? null;
            $out[$m['id']] = [
                'id' => $m['id'],
                'name' => $name === '' ? $m['id'] : $name,
                'provider' => self::providerName($m['id'], $name),
                'prompt_usd_per_million' => $prompt,
                'completion_usd_per_million' => $completion,
                'context_length' => is_int($context) && $context > 0 ? $context : null,
            ];
            if (count($out) >= self::MAX_MODELS) {
                break;
            }
        }
        ksort($out, SORT_STRING);
        return array_values($out);
    }

    /** The maker's name as OpenRouter writes it before the colon of the model's name ("Mistral: Mistral Small 4"), else the slug's author. */
    private static function providerName(string $slug, string $name): string
    {
        $prefix = str_contains($name, ': ') ? trim(explode(': ', $name, 2)[0]) : '';
        return $prefix !== '' && mb_strlen($prefix) <= 40 ? $prefix : self::author($slug);
    }

    /** OpenRouter's price per token (a decimal string) as US dollars per million tokens; null for none or a negative one. */
    private static function perMillion(mixed $price): ?float
    {
        if (is_int($price) || is_float($price)) {
            $price = (string) $price;
        }
        if (!is_string($price) || preg_match('/\A\d{1,6}(\.\d{1,20})?([eE]-?\d{1,2})?\z/', $price) !== 1) {
            return null;
        }
        return round((float) $price * 1_000_000, 6);
    }

    /** @return list<array{id: string, name: string, provider: string, prompt_usd_per_million: float, completion_usd_per_million: float, context_length: ?int}>|null */
    private function cached(): ?array
    {
        try {
            $raw = $this->redis->get()->get(self::CACHE_KEY);
        } catch (\Throwable) {
            return null;
        }
        if (!is_string($raw)) {
            return null;
        }
        $list = json_decode($raw, true, 8);
        if (!is_array($list) || !array_is_list($list) || $list === []) {
            return null;
        }
        /** @var list<array{id: string, name: string, provider: string, prompt_usd_per_million: float, completion_usd_per_million: float, context_length: ?int}> */
        return array_map(static fn (array $m): array => [
            'id' => (string) $m['id'],
            'name' => (string) $m['name'],
            'provider' => (string) $m['provider'],
            'prompt_usd_per_million' => (float) $m['prompt_usd_per_million'],
            'completion_usd_per_million' => (float) $m['completion_usd_per_million'],
            'context_length' => $m['context_length'] === null ? null : (int) $m['context_length'],
        ], $list);
    }
}
