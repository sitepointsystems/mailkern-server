<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

use Mailkern\MailServer\MailboxData;
use Mailkern\MailServer\MailServerUnavailable;

/**
 * mk-mail's calendar and contact calls as a test answers them: each call takes the next answer queued for its call,
 * else the responder's, else 500; fail makes it unreachable.
 */
final class FakeMailboxData implements MailboxData
{
    /** @var array<string, list<array{status: int, body: array<string, mixed>}>> by call */
    public array $answers = [];
    /** @var list<array{0: string, 1: array<string, mixed>}> */
    public array $calls = [];
    public bool $fail = false;
    /** @var ?\Closure(string, array<string, mixed>): array{status: int, body: array<string, mixed>} */
    public ?\Closure $responder = null;

    /** @param array<string, mixed> $body */
    public function answer(string $call, int $status, array $body): void
    {
        $this->answers[$call][] = ['status' => $status, 'body' => $body];
    }

    /**
     * The usage calls (#945, and the tenant's total of #1550), kept apart from $calls: every mailbox page asks for them, and the other tests follow
     * only their own calls. Each takes the next answer queued for it, else $usageResponder's, else 503 (not known).
     *
     * @var list<array{0: string, 1: array<string, mixed>}>
     */
    public array $usageCalls = [];
    /** @var ?\Closure(array<string, mixed>): array{status: int, body: array<string, mixed>} */
    public ?\Closure $usageResponder = null;

    public function post(string $call, array $body): array
    {
        if ($this->fail) {
            throw new MailServerUnavailable('The fake mail server is down.');
        }
        if ($call === \Mailkern\MailServer\MailboxUsage::CALL || $call === \Mailkern\MailServer\TenantStorage::CALL) {
            $this->usageCalls[] = [$call, $body];
            $queued = isset($this->answers[$call]) ? array_shift($this->answers[$call]) : null;
            return $queued ?? ($this->usageResponder !== null ? ($this->usageResponder)($body) : ['status' => 503, 'body' => ['error' => 'store_unavailable']]);
        }
        $this->calls[] = [$call, $body];
        $answer = isset($this->answers[$call]) ? array_shift($this->answers[$call]) : null;
        if ($answer === null && $this->responder !== null) {
            return ($this->responder)($call, $body);
        }
        return $answer ?? ['status' => 500, 'body' => ['error' => 'store_error']];
    }
}
