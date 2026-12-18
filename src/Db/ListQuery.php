<?php

declare(strict_types=1);

namespace Mailkern\Db;

use Mailkern\Kernel\Failure;

/**
 * The common list parameters: which rows (active, deleted, all), how many, from where, and a search
 * text. Lists are newest first; the cursor is the public id of the last row of the previous page
 * (public ids are time-ordered, so they sort like creation time).
 */
final readonly class ListQuery
{
    public const array STATES = ['active', 'deleted', 'all'];

    public function __construct(
        public string $state = 'active',
        public int $limit = 25,
        public ?string $cursor = null,
        public string $search = '',
    ) {
    }

    /** @param array<string, mixed> $query */
    public static function fromArray(array $query): self
    {
        $errors = [];
        $state = (string) ($query['state'] ?? 'active');
        if (!in_array($state, self::STATES, true)) {
            $errors[] = ['pointer' => '/state', 'code' => 'enum', 'message' => 'State must be one of: active, deleted, all.'];
        }
        $limitRaw = $query['limit'] ?? 25;
        $limit = is_int($limitRaw) || (is_string($limitRaw) && preg_match('/^\d+$/', $limitRaw) === 1) ? (int) $limitRaw : 0;
        if ($limit < 1 || $limit > 100) {
            $errors[] = ['pointer' => '/limit', 'code' => 'range', 'message' => 'Limit must be a whole number from 1 to 100.'];
        }
        $cursor = isset($query['cursor']) && $query['cursor'] !== '' ? (string) $query['cursor'] : null;
        if ($cursor !== null && preg_match('/^[a-z]{2,4}_[0-9A-HJKMNP-TV-Z]{26}$/', $cursor) !== 1) {
            $errors[] = ['pointer' => '/cursor', 'code' => 'format', 'message' => 'The cursor is not one this API returned.'];
        }
        $search = trim((string) ($query['q'] ?? ''));
        if (mb_strlen($search) > 100) {
            $errors[] = ['pointer' => '/q', 'code' => 'max_length', 'message' => 'Search text can be at most 100 characters.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        return new self($state, $limit, $cursor, $search);
    }
}
