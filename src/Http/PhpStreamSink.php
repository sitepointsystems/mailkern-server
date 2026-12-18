<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Http;

/** PHP's own output as a StreamSink: http_response_code and header until the first byte, then echo and flush. */
final class PhpStreamSink implements StreamSink
{
    private bool $started = false;

    public function status(int $status): void
    {
        if (!$this->started) {
            http_response_code($status);
        }
    }

    public function header(string $name, string $value): void
    {
        if (!$this->started) {
            header($name . ': ' . $value);
        }
    }

    public function write(string $bytes): bool
    {
        if (!$this->started) {
            $this->started = true;
            while (ob_get_level() > 0) {
                ob_end_flush();
            }
        }
        echo $bytes;
        flush();
        return connection_status() === CONNECTION_NORMAL;
    }
}
