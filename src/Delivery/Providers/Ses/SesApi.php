<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Providers\Ses;

/**
 * The AWS calls Mailkern makes in a tenant's own account, one method for all of them: the service (STS,
 * SES v2 or SNS), the operation name as AWS spells it (GetCallerIdentity, GetAccount, CreateTopic, …),
 * its arguments, and the decoded response as an array, exactly as AWS documents it. A refused or failed
 * call throws SesCallFailed with AWS's error code.
 *
 * The real client (AwsSesApi) wraps the AWS SDK for PHP. Tests use Mailkern\Tests\Fakes\RecordingSesClient,
 * which answers from recorded AWS responses and records every call, so no test reaches AWS.
 */
interface SesApi
{
    public const string STS = 'sts';
    public const string SES = 'sesv2';
    public const string SNS = 'sns';

    /**
     * @param array<string, mixed> $args
     * @return array<string, mixed>
     * @throws SesCallFailed
     */
    public function call(string $service, string $operation, array $args = []): array;
}
