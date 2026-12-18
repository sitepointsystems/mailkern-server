<?php

declare(strict_types=1);

namespace Mailkern\Mcp;

use Mailkern\Kernel\Json;
use Mailkern\Tenancy\Actor;

/**
 * The MCP server: JSON-RPC 2.0 with initialize, ping, tools/list and tools/call. The transports (stdio
 * in bin/mcp, HTTP at /mcp) decode a message, hand it here with the authenticated actor and write
 * back what this returns; notifications get no answer (null).
 */
final class Server
{
    public const string PROTOCOL_VERSION = '2025-06-18';
    public const array SUPPORTED_VERSIONS = ['2025-06-18', '2025-03-26', '2024-11-05'];

    public function __construct(private readonly ToolCatalog $tools)
    {
    }

    /** @return array<string, mixed>|null */
    public function handleRaw(string $line, Actor $actor): ?array
    {
        try {
            $message = json_decode($line, true, 64, JSON_THROW_ON_ERROR);
        } catch (\JsonException) {
            return self::error(null, -32700, 'Parse error: the message is not JSON.');
        }
        if (!is_array($message)) {
            return self::error(null, -32600, 'Invalid request.');
        }
        return $this->handle($message, $actor);
    }

    /**
     * @param array<mixed> $message
     * @return array<string, mixed>|null
     */
    public function handle(array $message, Actor $actor): ?array
    {
        if (array_is_list($message)) {
            return self::error(null, -32600, 'Batches are not supported.');
        }
        $id = $message['id'] ?? null;
        if (($message['jsonrpc'] ?? null) !== '2.0' || !isset($message['method']) || !is_string($message['method'])) {
            return self::error($id, -32600, 'Invalid request: expected a JSON-RPC 2.0 message with a method.');
        }
        $method = $message['method'];
        if (!array_key_exists('id', $message)) {
            return null;
        }
        $params = is_array($message['params'] ?? null) ? $message['params'] : [];
        return match ($method) {
            'initialize' => self::result($id, [
                'protocolVersion' => in_array($params['protocolVersion'] ?? '', self::SUPPORTED_VERSIONS, true) ? $params['protocolVersion'] : self::PROTOCOL_VERSION,
                'capabilities' => ['tools' => ['listChanged' => false]],
                'serverInfo' => ['name' => 'mailkern', 'title' => 'Mailkern', 'version' => '1.0.0'],
                'instructions' => 'Mailkern operations as tools. Deletes are soft and can be restored; a *_delete_permanently tool first returns a preview and a confirm_token, and deletes only when called again with that token.',
            ]),
            'ping' => self::result($id, new \stdClass()),
            'tools/list' => self::result($id, ['tools' => $this->tools->list()]),
            'tools/call' => $this->call($id, $params, $actor),
            default => self::error($id, -32601, "Method not found: $method."),
        };
    }

    /**
     * @param array<mixed> $params
     * @return array<string, mixed>
     */
    private function call(mixed $id, array $params, Actor $actor): array
    {
        $name = $params['name'] ?? null;
        if (!is_string($name) || !$this->tools->has($name)) {
            return self::error($id, -32602, 'Unknown tool: ' . (is_string($name) ? $name : '(none)') . '.');
        }
        $arguments = $params['arguments'] ?? [];
        if (!is_array($arguments) || ($arguments !== [] && array_is_list($arguments))) {
            return self::error($id, -32602, 'Tool arguments must be an object.');
        }
        $result = $this->tools->call($actor, $name, $arguments);
        $structured = $result->body ?? ['status' => $result->status];
        return self::result($id, [
            'content' => [['type' => 'text', 'text' => Json::encode($structured)]],
            'structuredContent' => $structured,
            'isError' => !$result->ok(),
        ]);
    }

    /** @return array<string, mixed> */
    private static function result(mixed $id, mixed $result): array
    {
        return ['jsonrpc' => '2.0', 'id' => $id, 'result' => $result];
    }

    /** @return array<string, mixed> */
    private static function error(mixed $id, int $code, string $message): array
    {
        return ['jsonrpc' => '2.0', 'id' => $id, 'error' => ['code' => $code, 'message' => $message]];
    }
}
