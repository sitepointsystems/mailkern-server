<?php

declare(strict_types=1);

namespace Mailkern\Db;

/**
 * One page of a list.
 *
 * @template T
 */
final readonly class Page
{
    /** @param list<T> $items */
    public function __construct(public array $items, public ?string $nextCursor)
    {
    }

    /**
     * @template U
     * @param callable(T): U $fn
     * @return Page<U>
     */
    public function map(callable $fn): self
    {
        return new self(array_map($fn, $this->items), $this->nextCursor);
    }
}
