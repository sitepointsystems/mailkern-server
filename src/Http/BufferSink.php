<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Http;

/** A StreamSink that keeps what it is given: for the tests, and to read a streamed body whole. */
final class BufferSink implements StreamSink
{
    public string $body = '';

    /** @param array<string, string> $headers */
    public function __construct(public int $statusCode = 200, public array $headers = [])
    {
    }

    public function status(int $status): void
    {
        if ($this->body === '') {
            $this->statusCode = $status;
        }
    }

    public function header(string $name, string $value): void
    {
        if ($this->body === '') {
            $this->headers = [$name => $value] + $this->headers;
        }
    }

    public function write(string $bytes): bool
    {
        $this->body .= $bytes;
        return true;
    }
}
