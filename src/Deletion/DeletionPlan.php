<?php

declare(strict_types=1);

namespace Mailkern\Deletion;

use Mailkern\Kernel\Json;

/**
 * What a hard delete would do, per relation (docs/PLAN.md section 5): rows that go with it (cascade),
 * references that become empty while a label stays (detach), and what stops it (block). The digest
 * covers all of it, so a confirmation token made from this preview is refused when anything changed.
 */
final class DeletionPlan
{
    /** @var list<array{type: string, count: int, description: string}> */
    private array $deletes = [];
    /** @var list<array{type: string, count: int, description: string}> */
    private array $detaches = [];
    /** @var list<array{type: string, count: int, description: string}> */
    private array $blocks = [];

    public function __construct(public readonly string $resourceType, public readonly string $publicId, public readonly string $name)
    {
    }

    public function cascade(string $type, int $count, string $description): self
    {
        $this->deletes[] = ['type' => $type, 'count' => $count, 'description' => $description];
        return $this;
    }

    public function detach(string $type, int $count, string $description): self
    {
        $this->detaches[] = ['type' => $type, 'count' => $count, 'description' => $description];
        return $this;
    }

    /** A blocker only counts when there is something blocking. */
    public function blockIf(bool $blocked, string $type, int $count, string $description): self
    {
        if ($blocked) {
            $this->blocks[] = ['type' => $type, 'count' => $count, 'description' => $description];
        }
        return $this;
    }

    public function isBlocked(): bool
    {
        return $this->blocks !== [];
    }

    /** @return list<array{type: string, count: int, description: string}> */
    public function blockers(): array
    {
        return $this->blocks;
    }

    public function digest(): string
    {
        return hash('sha256', Json::encode([$this->resourceType, $this->publicId, $this->deletes, $this->detaches, $this->blocks]));
    }

    /** @return array<string, mixed> */
    public function toApi(): array
    {
        return [
            'resource' => ['type' => $this->resourceType, 'id' => $this->publicId, 'name' => $this->name],
            'will_delete' => $this->deletes,
            'will_detach' => $this->detaches,
            'blocked_by' => $this->blocks,
        ];
    }
}
