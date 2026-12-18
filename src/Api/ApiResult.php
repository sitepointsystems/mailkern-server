<?php

declare(strict_types=1);

namespace Mailkern\Api;

use Mailkern\Http\Response;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Json;

/**
 * The outcome of an operation: a status, a JSON body (or none) and headers; or, for a file too large to hold (an
 * eDiscovery export, M8.4), a stream that echoes it (Response::$stream), with the headers that describe it.
 */
final readonly class ApiResult
{
    /**
     * @param array<string, mixed>|null $body
     * @param array<string, string> $headers
     * @param ?\Closure(\Mailkern\Http\StreamSink): void $stream
     */
    public function __construct(public int $status, public ?array $body, public array $headers = [], public ?\Closure $stream = null)
    {
    }

    /** @param array<string, mixed> $resource a resource with a version, answered with its ETag */
    public static function resource(array $resource, int $status = 200): self
    {
        return new self($status, $resource, isset($resource['version']) ? ['ETag' => '"v' . $resource['version'] . '"'] : []);
    }

    public static function fromFailure(Failure $failure): self
    {
        return new self($failure->status, $failure->problem(), $failure->headers);
    }

    public function ok(): bool
    {
        return $this->status >= 200 && $this->status < 300;
    }

    public function errorCode(): ?string
    {
        return $this->ok() ? null : (string) ($this->body['code'] ?? '');
    }

    public function toResponse(): Response
    {
        if ($this->stream !== null) {
            return new Response($this->status, '', $this->headers + ['Cache-Control' => 'no-store'], [], $this->stream);
        }
        if ($this->body === null) {
            $response = Response::empty($this->status);
        } else {
            $response = new Response($this->status, Json::encode($this->body), [
                'Content-Type' => $this->ok() ? 'application/json' : 'application/problem+json',
                'Cache-Control' => 'no-store',
            ]);
        }
        foreach ($this->headers as $name => $value) {
            $response = $response->withHeader($name, $value);
        }
        return $response;
    }
}
