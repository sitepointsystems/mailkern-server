<?php

declare(strict_types=1);

namespace Mailkern\Api;

/** One API operation as openapi/mailkern.yaml describes it, with every $ref resolved. */
final readonly class Operation
{
    /**
     * @param list<array<string, mixed>> $parameters
     * @param array<string, mixed>|null $requestSchema
     * @param array<string, array<string, mixed>|null> $responses status => body schema (null: no body)
     */
    public function __construct(
        public string $id,
        public string $method,
        public string $path,
        public string $summary,
        public string $access,
        public ?string $scope,
        public ?string $mcpTool,
        public array $parameters,
        public ?array $requestSchema,
        public array $responses,
        public string $description = '',
        /** The request body may be left out, which is the same as an empty object. */
        public bool $bodyOptional = false,
    ) {
    }

    /** @return list<array<string, mixed>> parameters of one location: path, query or header */
    public function parametersIn(string $in): array
    {
        return array_values(array_filter($this->parameters, static fn (array $p): bool => ($p['in'] ?? '') === $in));
    }

    /** The success status this operation answers with. */
    public function successStatus(): int
    {
        foreach (array_keys($this->responses) as $status) {
            if ((int) $status >= 200 && (int) $status < 300) {
                return (int) $status;
            }
        }
        return 200;
    }
}
