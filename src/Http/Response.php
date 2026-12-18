<?php

declare(strict_types=1);

namespace Mailkern\Http;

use Mailkern\Kernel\Json;

final readonly class Response
{
    /**
     * @param array<string, string> $headers
     * @param list<string> $cookies Set-Cookie values
     * @param ?\Closure(StreamSink): void $stream a body too large to hold (an eDiscovery export, M8.4): send() sends
     *        the status and headers, then calls it with PHP's output to write the body as it comes; it may still change
     *        the status and headers before its first byte. $body is then empty.
     */
    public function __construct(
        public int $status,
        public string $body,
        public array $headers = [],
        public array $cookies = [],
        public ?\Closure $stream = null,
    ) {
    }

    /** @param array<string, mixed> $data */
    public static function json(int $status, array $data, string $contentType = 'application/json'): self
    {
        return new self($status, Json::encode($data), ['Content-Type' => $contentType, 'Cache-Control' => 'no-store']);
    }

    public static function empty(int $status = 204): self
    {
        return new self($status, '', ['Cache-Control' => 'no-store']);
    }

    public static function html(string $html, int $status = 200): self
    {
        return new self($status, $html, [
            'Content-Type' => 'text/html; charset=utf-8',
            'Cache-Control' => 'no-store',
            'X-Frame-Options' => 'DENY',
            'X-Content-Type-Options' => 'nosniff',
            'Referrer-Policy' => 'same-origin',
            'Content-Security-Policy' => "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'",
        ]);
    }

    public static function redirect(string $location, int $status = 303): self
    {
        return new self($status, '', ['Location' => $location, 'Cache-Control' => 'no-store']);
    }

    public function withHeader(string $name, string $value): self
    {
        return new self($this->status, $this->body, [$name => $value] + $this->headers, $this->cookies, $this->stream);
    }

    public function withCookie(string $setCookie): self
    {
        return new self($this->status, $this->body, $this->headers, [...$this->cookies, $setCookie], $this->stream);
    }

    /** A streamed response read whole into an ordinary one (tests); any other is itself. */
    public function drain(): self
    {
        if ($this->stream === null) {
            return $this;
        }
        $sink = new BufferSink($this->status, $this->headers);
        ($this->stream)($sink);
        return new self($sink->statusCode, $sink->body, $sink->headers, $this->cookies);
    }

    /** @return array<string, mixed> the JSON body */
    public function data(): array
    {
        return Json::decodeObject($this->body);
    }

    public function send(bool $withBody = true): void
    {
        http_response_code($this->status);
        foreach ($this->headers as $name => $value) {
            header($name . ': ' . $value);
        }
        foreach ($this->cookies as $cookie) {
            header('Set-Cookie: ' . $cookie, false);
        }
        if ($withBody && $this->stream !== null) {
            ($this->stream)(new PhpStreamSink());
            return;
        }
        if ($withBody) {
            echo $this->body;
        }
    }
}
