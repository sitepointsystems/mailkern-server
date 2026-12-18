<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

use Mailkern\MailServer\HeldMail;
use Mailkern\MailServer\MailServerUnavailable;

/** mk-mail's quarantine API as a test answers it: each call takes the next answer; fail makes it unreachable. */
final class FakeHeldMail implements HeldMail
{
    /** @var list<array{status: int, body: array<string, mixed>}> */
    public array $answers = [];
    /** @var list<array{0: string, 1: array<string, string>}> */
    public array $calls = [];
    public bool $fail = false;
    /**
     * When set, answers every call the queue has no answer for (the quarantine digest, M6.4, makes many).
     *
     * @var ?\Closure(string, array<string, string>): array{status: int, body: array<string, mixed>}
     */
    public ?\Closure $responder = null;

    public function post(string $action, array $ids): array
    {
        if ($this->fail) {
            throw new MailServerUnavailable('The fake mail server is down.');
        }
        $this->calls[] = [$action, $ids];
        $answer = array_shift($this->answers);
        if ($answer === null && $this->responder !== null) {
            return ($this->responder)($action, $ids);
        }
        return $answer ?? ['status' => 500, 'body' => ['error' => 'store_error']];
    }
}
