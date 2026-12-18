<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

final class HttpReply
{
    public function __construct(public readonly int $status, public readonly string $body)
    {
    }
}
