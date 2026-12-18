<?php

declare(strict_types=1);

namespace Mailkern\Api;

use Mailkern\Db\ListQuery;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Actor;

/** An operation call, however it arrived (HTTP, MCP or the admin UI). Header names are lowercase. */
final readonly class ApiRequest
{
    /**
     * @param array<string, string> $params path parameters
     * @param array<string, mixed> $query
     * @param array<string, mixed> $body
     * @param array<string, string> $headers
     */
    public function __construct(
        public Actor $actor,
        public Operation $operation,
        public array $params,
        public array $query,
        public array $body,
        public array $headers,
        public ?int $sessionId = null,
    ) {
    }

    public function param(string $name): string
    {
        return $this->params[$name] ?? throw new \LogicException("Path parameter $name is missing.");
    }

    public function listQuery(): ListQuery
    {
        return ListQuery::fromArray($this->query);
    }

    /** The version in If-Match ("v3"); null when the header is missing. */
    public function ifMatchVersion(): ?int
    {
        $value = $this->headers['if-match'] ?? null;
        if ($value === null || trim($value) === '') {
            return null;
        }
        if (preg_match('/^(?:W\/)?"?v(\d{1,9})"?$/', trim($value), $m) !== 1) {
            throw Failure::preconditionFailed('If-Match must be the ETag of the version you edited, for example "v3".');
        }
        return (int) $m[1];
    }

    public function confirmToken(): ?string
    {
        return $this->headers['mailkern-confirm'] ?? null;
    }

    /** The Idempotency-Key header of a send; null when it is missing. */
    public function idempotencyKey(): ?string
    {
        return $this->headers['idempotency-key'] ?? null;
    }
}
