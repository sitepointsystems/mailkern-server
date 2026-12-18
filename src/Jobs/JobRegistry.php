<?php

declare(strict_types=1);

namespace Mailkern\Jobs;

/** Maps job types to handler factories, built lazily. Copied from HeySender (Jobs/JobRegistry). */
final class JobRegistry
{
    /** @var array<string, callable(): JobHandler> */
    private array $factories = [];

    /** @param callable(): JobHandler $factory */
    public function register(string $type, callable $factory): void
    {
        $this->factories[$type] = $factory;
    }

    public function handler(string $type): JobHandler
    {
        $factory = $this->factories[$type] ?? throw new NonRetryableJobException("No handler is registered for job type '$type'.");
        return $factory();
    }

    /** @return list<string> */
    public function types(): array
    {
        return array_keys($this->factories);
    }
}
