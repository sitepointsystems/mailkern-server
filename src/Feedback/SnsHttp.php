<?php

declare(strict_types=1);

namespace Mailkern\Feedback;

/**
 * The two HTTP calls feedback makes to Amazon SNS: fetching the certificate an SNS message is signed with,
 * and confirming a subscription by opening its SubscribeURL. Both go only to an sns.<region>.amazonaws.com
 * HTTPS address (SnsVerifier::isAwsUrl); the caller checks that before it calls. Tests use a fake
 * (tests/Fakes/FakeSns.php); the test environment refuses every real call (NoLiveCallsSnsHttp).
 */
interface SnsHttp
{
    /**
     * The PEM certificate at an SNS signing certificate URL.
     *
     * @throws \RuntimeException when it cannot be fetched or is not a certificate
     */
    public function certificate(string $url): string;

    /**
     * Opens a verified SubscribeURL, which confirms the subscription at SNS.
     *
     * @throws \RuntimeException when SNS did not answer with success
     */
    public function confirmSubscription(string $url): void;
}
