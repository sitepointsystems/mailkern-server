<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * The last word before a message goes out: only an allowed recipient, one address per request, and never more than
 * four messages in a run. A retry of the same send (same slot, same Idempotency-Key) does not count again.
 */
final class SendGuard
{
    /** @var array<int, string> slot => recipient */
    private array $sent = [];

    public function __construct(private readonly Recipients $recipients)
    {
    }

    /** @param list<string> $to */
    public function admit(int $slot, array $to): void
    {
        if (count($to) !== 1) {
            throw new \LogicException('The live check sends to one recipient per request.');
        }
        $address = strtolower(trim($to[0]));
        if (!$this->recipients->allows($address)) {
            throw new \LogicException('Refused: the live check sends only to the three SES simulator addresses and --to.');
        }
        if (isset($this->sent[$slot])) {
            if ($this->sent[$slot] !== $address) {
                throw new \LogicException("Refused: send $slot was already used for another recipient.");
            }

            return;
        }
        if ($slot < 1 || $slot > Recipients::MAX_MESSAGES || count($this->sent) >= Recipients::MAX_MESSAGES) {
            throw new \LogicException('Refused: the live check never sends more than ' . Recipients::MAX_MESSAGES . ' messages in a run.');
        }
        if (in_array($address, $this->sent, true)) {
            throw new \LogicException('Refused: one message per recipient.');
        }
        $this->sent[$slot] = $address;
    }

    public function count(): int
    {
        return count($this->sent);
    }
}
