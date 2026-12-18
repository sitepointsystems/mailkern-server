<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Support;

use Mailkern\MailServer\Discovery\MailDiscovery;
use Mailkern\MailServer\MailServerUnavailable;

/**
 * mk-mail's eDiscovery calls as a test answers them (its Go side is tested in mailserver/internal/discovery): search
 * takes the next answer queued, else 500; export writes the queued bytes in chunks after a 200, or answers the queued
 * refusal. fail makes it unreachable.
 */
final class FakeMailDiscovery implements MailDiscovery
{
    /** @var list<array{status: int, body: array<string, mixed>}> */
    public array $searches = [];
    /** @var list<array{status: int, body: array<string, mixed>, bytes: string}> */
    public array $exports = [];
    /** @var list<array{0: string, 1: array<string, mixed>}> */
    public array $calls = [];
    public bool $fail = false;

    /** @param array<string, mixed> $body */
    public function answerSearch(int $status, array $body): void
    {
        $this->searches[] = ['status' => $status, 'body' => $body];
    }

    /** @param array<string, mixed> $refusal */
    public function answerExport(int $status, string $bytes, array $refusal = []): void
    {
        $this->exports[] = ['status' => $status, 'body' => $refusal, 'bytes' => $bytes];
    }

    public function search(array $body): array
    {
        if ($this->fail) {
            throw new MailServerUnavailable('The fake mail server is down.');
        }
        $this->calls[] = ['search', $body];
        return array_shift($this->searches) ?? ['status' => 500, 'body' => ['error' => 'store_error']];
    }

    public function export(array $body, \Closure $begin, \Closure $write): array
    {
        if ($this->fail) {
            throw new MailServerUnavailable('The fake mail server is down.');
        }
        $this->calls[] = ['export', json_decode(json_encode($body, JSON_THROW_ON_ERROR), true, 64, JSON_THROW_ON_ERROR)];
        $answer = array_shift($this->exports) ?? ['status' => 500, 'body' => ['error' => 'store_error'], 'bytes' => ''];
        if ($answer['status'] !== 200) {
            return ['status' => $answer['status'], 'body' => $answer['body'], 'bytes' => 0, 'complete' => false];
        }
        $begin();
        foreach (str_split($answer['bytes'], 7) as $chunk) {
            if (!$write($chunk)) {
                return ['status' => 200, 'body' => [], 'bytes' => 0, 'complete' => false];
            }
        }
        return ['status' => 200, 'body' => [], 'bytes' => strlen($answer['bytes']), 'complete' => true];
    }
}
