<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Providers\Ses;

/** Opens an SesApi in one AWS region with one access key. The secret is passed in plain text only here. */
interface SesApiFactory
{
    public function open(string $accessKeyId, #[\SensitiveParameter] string $secretAccessKey, string $region): SesApi;
}
