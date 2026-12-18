<?php

declare(strict_types=1);

namespace Mailkern\Feedback;

/** The test environment's SnsHttp: every call fails, so no test reaches Amazon SNS unless it put a fake in place. */
final class NoLiveCallsSnsHttp implements SnsHttp
{
    public function certificate(string $url): string
    {
        throw new \RuntimeException('No live calls to Amazon SNS in the test environment.');
    }

    public function confirmSubscription(string $url): void
    {
        throw new \RuntimeException('No live calls to Amazon SNS in the test environment.');
    }
}
