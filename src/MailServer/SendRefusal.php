<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

/**
 * Why SendLimits refused a mailbox's submission: the mailbox is paused for sending (permanent until a person resumes
 * it: 403, SMTP 550) or a send limit is reached (temporary: 429, SMTP 452). $detail is said to the sender.
 */
final readonly class SendRefusal
{
    public const string PAUSED = 'sending_paused';
    public const string LIMIT = 'send_limit';

    public function __construct(public string $code, public string $detail)
    {
    }

    public function status(): int
    {
        return $this->code === self::PAUSED ? 403 : 429;
    }
}
