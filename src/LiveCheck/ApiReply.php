<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/** An answer of the Mailkern API: the request line, the status, the raw body and the decoded JSON. */
final class ApiReply
{
    /** @param array<string, mixed>|null $json */
    public function __construct(
        public readonly string $method,
        public readonly string $path,
        public readonly int $status,
        public readonly string $body,
        public readonly ?array $json,
    ) {
    }

    public function ok(): bool
    {
        return $this->status >= 200 && $this->status < 300 && $this->json !== null;
    }

    /** The problem code of a refusal (missing_scope, …), or null. */
    public function code(): ?string
    {
        $code = $this->json['code'] ?? null;

        return is_string($code) ? $code : null;
    }

    /** @return list<array<string, mixed>> */
    public function data(): array
    {
        $data = $this->json['data'] ?? [];
        if (!is_array($data)) {
            return [];
        }

        return array_values(array_filter($data, 'is_array'));
    }

    /** The exact answer, for a failure in the report (masked by the report). */
    public function evidence(): string
    {
        return "$this->method $this->path\nHTTP $this->status\n" . $this->body;
    }
}
