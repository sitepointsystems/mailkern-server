<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\MailServer\Linked\AutoconfigHttp;
use Mailkern\Webhooks\SsrfException;

/**
 * Domains' autoconfig as tests see it (#1840): no request leaves the process. A URL answers what a test scripted for it;
 * any other has no answer. Every request is recorded with the address it was pinned to.
 */
final class FakeAutoconfigHttp implements AutoconfigHttp
{
    /** @var array<string, array{status: int, body: string, location: ?string}> */
    private array $answers = [];
    /** @var list<string> "<url> at <ip>" */
    public array $requests = [];

    public function answer(string $url, string $body, int $status = 200): self
    {
        $this->answers[$url] = ['status' => $status, 'body' => $body, 'location' => null];
        return $this;
    }

    public function redirect(string $url, string $location): self
    {
        $this->answers[$url] = ['status' => 302, 'body' => '', 'location' => $location];
        return $this;
    }

    public function get(string $url, string $host, int $port, string $ip, float $timeout): array
    {
        $this->requests[] = "$url at $ip";
        return $this->answers[$url] ?? throw new SsrfException('Could not connect: Connection refused');
    }
}
