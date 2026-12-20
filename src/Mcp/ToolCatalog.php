<?php

declare(strict_types=1);

namespace Mailkern\Mcp;

use Mailkern\Api\Api;
use Mailkern\Api\ApiResult;
use Mailkern\Api\Operation;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Actor;

/**
 * The MCP tools, built from the API operations that name an x-mcp-tool. A tool's arguments are the
 * operation's path parameters, query parameters and body fields side by side. Three additions:
 * "_update" tools take the "version" being edited (sent as If-Match); "_delete_permanently" tools
 * take an optional "confirm_token": called without it they return the preview and a token and change
 * nothing; called again with the token they delete; and the operations that declare the
 * Idempotency-Key header (the sends) take an optional "idempotency_key".
 */
final class ToolCatalog
{
    /**
     * The updates of what the mail server keeps, not this database (docs/TODOS.md): they take no If-Match. A todo's
     * version is a text in the body, and optional; only its author changes a comment.
     */
    public const array WITHOUT_IF_MATCH = ['todos.update', 'todo_comments.update'];

    /** @var array<string, array{operation: Operation, schema: array<string, mixed>}>|null */
    private ?array $tools = null;

    public function __construct(private readonly Api $api)
    {
    }

    /** @return list<array{name: string, title: string, description: string, inputSchema: array<string, mixed>}> */
    public function list(): array
    {
        $out = [];
        foreach ($this->tools() as $name => $tool) {
            $op = $tool['operation'];
            $out[] = [
                'name' => $name,
                'title' => $op->summary,
                'description' => $this->describe($op),
                'inputSchema' => $tool['schema'],
            ];
        }
        return $out;
    }

    public function has(string $name): bool
    {
        return isset($this->tools()[$name]);
    }

    /**
     * @param array<string, mixed> $arguments
     */
    public function call(Actor $actor, string $name, array $arguments): ApiResult
    {
        $tool = $this->tools()[$name] ?? throw new \InvalidArgumentException("Unknown tool $name.");
        $op = $tool['operation'];
        $properties = $tool['schema']['properties'];
        foreach (array_keys($arguments) as $argument) {
            if (!isset($properties[$argument])) {
                return ApiResult::fromFailure(Failure::field('/' . $argument, 'unknown_argument', "The tool $name has no argument \"$argument\"."));
            }
        }
        foreach ($tool['schema']['required'] as $required) {
            if (!array_key_exists($required, $arguments)) {
                return ApiResult::fromFailure(Failure::field('/' . $required, 'required', "The argument \"$required\" is required."));
            }
        }
        $params = [];
        $query = [];
        $headers = [];
        foreach ($op->parametersIn('path') as $p) {
            $params[$p['name']] = (string) $arguments[$p['name']];
        }
        foreach ($op->parametersIn('query') as $p) {
            if (array_key_exists($p['name'], $arguments)) {
                $query[$p['name']] = $arguments[$p['name']];
            }
        }
        if (self::takesVersion($op)) {
            $headers['if-match'] = '"v' . (int) $arguments['version'] . '"';
        }
        if (self::takesIdempotencyKey($op) && isset($arguments['idempotency_key'])) {
            $headers['idempotency-key'] = (string) $arguments['idempotency_key'];
        }
        if (str_ends_with($op->id, '.delete_permanently')) {
            $token = $arguments['confirm_token'] ?? null;
            if (!is_string($token) || $token === '') {
                return $this->api->call($actor, substr($op->id, 0, -strlen('delete_permanently')) . 'permanent_delete_preview', $params);
            }
            $headers['mailkern-confirm'] = $token;
        }
        $body = null;
        if ($op->requestSchema !== null) {
            $body = new \stdClass();
            foreach (array_keys($op->requestSchema['properties'] ?? []) as $field) {
                if (array_key_exists($field, $arguments)) {
                    $body->{$field} = $arguments[$field];
                }
            }
        }
        if (str_starts_with($op->id, 'ai.')) {
            // AI assist's audit line names the door the call came through (#1466)
            $headers[\Mailkern\Api\Ai\AssistController::DOOR_HEADER] = 'mcp';
        }
        return $this->api->call($actor, $op->id, $params, $query, $body, $headers);
    }

    /** @return array<string, array{operation: Operation, schema: array<string, mixed>}> */
    private function tools(): array
    {
        if ($this->tools !== null) {
            return $this->tools;
        }
        $tools = [];
        foreach ($this->api->openApi()->operations() as $op) {
            if ($op->mcpTool === null) {
                continue;
            }
            $properties = [];
            $required = [];
            foreach ($op->parametersIn('path') as $p) {
                $properties[$p['name']] = ['type' => 'string', 'description' => (string) ($p['description'] ?? $p['name'])];
                $required[] = $p['name'];
            }
            foreach ($op->parametersIn('query') as $p) {
                $properties[$p['name']] = ($p['schema'] ?? ['type' => 'string']) + (isset($p['description']) ? ['description' => $p['description']] : []);
                if (($p['required'] ?? false) === true) {
                    $required[] = $p['name'];
                }
            }
            foreach ($op->requestSchema['properties'] ?? [] as $field => $schema) {
                $properties[$field] = $schema;
            }
            foreach ($op->requestSchema['required'] ?? [] as $field) {
                $required[] = $field;
            }
            if (self::takesVersion($op)) {
                $properties['version'] = ['type' => 'integer', 'minimum' => 1, 'description' => 'The version you read and are editing (from the get or list result)'];
                $required[] = 'version';
            }
            if (str_ends_with($op->id, '.delete_permanently')) {
                $properties['confirm_token'] = ['type' => 'string', 'description' => 'Leave out to get the preview of what will be lost and a token; send the token to delete'];
            }
            if (self::takesIdempotencyKey($op)) {
                $properties['idempotency_key'] = ['type' => 'string', 'minLength' => 1, 'maxLength' => 255, 'description' => 'Sent as the Idempotency-Key header: calling again with the same key returns the first result instead of sending twice'];
            }
            $tools[$op->mcpTool] = [
                'operation' => $op,
                'schema' => ['type' => 'object', 'properties' => $properties === [] ? new \stdClass() : $properties, 'required' => $required, 'additionalProperties' => false],
            ];
        }
        return $this->tools = $tools;
    }

    /** Whether the tool takes the whole-number version being edited, sent as If-Match. */
    private static function takesVersion(Operation $op): bool
    {
        return str_ends_with($op->id, '.update') && !in_array($op->id, self::WITHOUT_IF_MATCH, true);
    }

    /** Whether the operation declares the Idempotency-Key header (the sends): the tool then takes idempotency_key. */
    private static function takesIdempotencyKey(Operation $op): bool
    {
        foreach ($op->parametersIn('header') as $p) {
            if (strcasecmp((string) $p['name'], 'Idempotency-Key') === 0) {
                return true;
            }
        }
        return false;
    }

    private function describe(Operation $op): string
    {
        $who = match ($op->access) {
            'operator' => 'Platform operators only.',
            'user' => 'A signed-in person only.',
            'tenant' => 'Operators, or an API key of the tenant' . ($op->scope !== null ? " with the scope {$op->scope}" : '') . '.',
            'key' => 'An API key only' . ($op->scope !== null ? ", with the scope {$op->scope}" : '') . '.',
            default => 'Any caller.',
        };
        $more = $op->description === '' ? '' : ' ' . (string) preg_replace('/\s+/', ' ', $op->description);
        return trim($op->summary . '. ' . $who . $more . ' (' . $op->method . ' ' . $op->path . ')');
    }
}
