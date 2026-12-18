<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Http;

/**
 * Where a streamed body goes (Response::$stream, M8.4): the status and headers may change until the first byte is
 * written, then only bytes follow. Response::send gives PHP's own output; a test gives a BufferSink.
 */
interface StreamSink
{
    /** Changes the status; ignored once a byte was written. */
    public function status(int $status): void;

    /** Sets a header; ignored once a byte was written. */
    public function header(string $name, string $value): void;

    /** Writes bytes of the body. Returns false when the client is gone, so the writer may stop. */
    public function write(string $bytes): bool;
}
