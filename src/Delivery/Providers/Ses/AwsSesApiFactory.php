<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Providers\Ses;

/** The SES client of every environment but tests: the AWS SDK, signed with the tenant's own key. */
final class AwsSesApiFactory implements SesApiFactory
{
    public function open(string $accessKeyId, #[\SensitiveParameter] string $secretAccessKey, string $region): SesApi
    {
        return new AwsSesApi($accessKeyId, $secretAccessKey, $region);
    }
}
