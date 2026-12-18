<?php

declare(strict_types=1);

namespace Mailkern\Api;

use Symfony\Component\Yaml\Yaml;

/**
 * Loads openapi/mailkern.yaml: the one description of the API, from which the routes, the request
 * validation and the MCP tools are built. The parsed form is cached in the temporary directory and
 * rebuilt when the file changes.
 */
final class OpenApi
{
    private const array METHODS = ['get', 'post', 'put', 'patch', 'delete'];
    /**
     * public: called by a provider (SES feedback through SNS), handled by HttpKernel itself, never a tool. service:
     * the mail server's internal API (openapi/internal.yaml, MailServer\InternalApi), never in the public document.
     */
    private const array ACCESS = ['any', 'user', 'operator', 'tenant', 'key', 'public', 'service'];

    /** @var array<string, mixed> */
    private array $document;
    /** @var array<string, Operation>|null */
    private ?array $operations = null;

    public function __construct(private readonly string $file)
    {
        $cache = sys_get_temp_dir() . '/mailkern-openapi-' . hash('sha256', $file . '|' . (string) filemtime($file)) . '.php';
        if (is_file($cache)) {
            /** @var array<string, mixed> $document */
            $document = require $cache;
            $this->document = $document;
            return;
        }
        $document = Yaml::parseFile($file);
        if (!is_array($document) || !isset($document['paths']) || !is_array($document['paths'])) {
            throw new \RuntimeException("$file is not an OpenAPI document.");
        }
        $this->document = $document;
        @file_put_contents($cache . '.tmp', '<?php return ' . var_export($document, true) . ';');
        @rename($cache . '.tmp', $cache);
    }

    /** @return array<string, mixed> */
    public function document(): array
    {
        return $this->document;
    }

    /** @return array<string, Operation> by operation id */
    public function operations(): array
    {
        if ($this->operations !== null) {
            return $this->operations;
        }
        $operations = [];
        foreach ($this->document['paths'] as $path => $item) {
            $shared = $item['parameters'] ?? [];
            foreach (self::METHODS as $method) {
                if (!isset($item[$method])) {
                    continue;
                }
                $op = $item[$method];
                $id = (string) ($op['operationId'] ?? throw new \RuntimeException("$method $path has no operationId."));
                $access = (string) ($op['x-mailkern-access'] ?? '');
                if (!in_array($access, self::ACCESS, true)) {
                    throw new \RuntimeException("Operation $id has no valid x-mailkern-access.");
                }
                if (isset($operations[$id])) {
                    throw new \RuntimeException("Operation id $id is used twice.");
                }
                $responses = [];
                foreach ($op['responses'] ?? [] as $status => $response) {
                    $response = $this->resolve($response);
                    $content = $response['content'] ?? [];
                    $schema = $content['application/json']['schema'] ?? $content['application/problem+json']['schema'] ?? null;
                    $responses[(string) $status] = $schema === null ? null : $this->resolve($schema);
                }
                $request = $op['requestBody']['content']['application/json']['schema'] ?? null;
                $tool = $op['x-mcp-tool'] ?? null;
                $operations[$id] = new Operation(
                    $id,
                    strtoupper($method),
                    (string) $path,
                    (string) ($op['summary'] ?? ''),
                    $access,
                    isset($op['x-mailkern-scope']) ? (string) $op['x-mailkern-scope'] : null,
                    is_string($tool) ? $tool : null,
                    array_map(fn (mixed $p): array => $this->resolve($p), array_merge($shared, $op['parameters'] ?? [])),
                    $request === null ? null : $this->resolve($request),
                    $responses,
                    trim((string) ($op['description'] ?? '')),
                    ($op['requestBody']['required'] ?? true) === false,
                );
            }
        }
        return $this->operations = $operations;
    }

    public function operation(string $id): Operation
    {
        return $this->operations()[$id] ?? throw new \LogicException("Unknown operation $id.");
    }

    /**
     * Replace every local $ref by what it points to, recursively.
     *
     * @return array<string, mixed>
     */
    public function resolve(mixed $node, int $depth = 0): array
    {
        if (!is_array($node)) {
            throw new \RuntimeException('Expected an object in the OpenAPI document.');
        }
        if ($depth > 32) {
            throw new \RuntimeException('OpenAPI references nest too deeply.');
        }
        if (isset($node['$ref']) && is_string($node['$ref'])) {
            return $this->resolve($this->pointer($node['$ref']), $depth + 1);
        }
        foreach ($node as $key => $value) {
            if (is_array($value)) {
                $node[$key] = array_is_list($value)
                    ? array_map(fn (mixed $v): mixed => is_array($v) ? $this->resolve($v, $depth + 1) : $v, $value)
                    : $this->resolve($value, $depth + 1);
            }
        }
        return $node;
    }

    private function pointer(string $ref): mixed
    {
        if (!str_starts_with($ref, '#/')) {
            throw new \RuntimeException("Only local references are supported, got $ref.");
        }
        $node = $this->document;
        foreach (explode('/', substr($ref, 2)) as $part) {
            $part = str_replace(['~1', '~0'], ['/', '~'], $part);
            if (!is_array($node) || !array_key_exists($part, $node)) {
                throw new \RuntimeException("Reference $ref points nowhere.");
            }
            $node = $node[$part];
        }
        return $node;
    }
}
