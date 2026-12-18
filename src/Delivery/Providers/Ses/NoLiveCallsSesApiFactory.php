<?php

declare(strict_types=1);

namespace Mailkern\Delivery\Providers\Ses;

/**
 * The SES client of the test environment (APP_ENV=test) unless a test puts a fake in its place: every call
 * fails as if AWS could not be reached, so a test that forgot its fake can never call AWS with a key.
 */
final class NoLiveCallsSesApiFactory implements SesApiFactory
{
    public const string MESSAGE = 'Live AWS calls are switched off in the test environment.';

    public function open(string $accessKeyId, #[\SensitiveParameter] string $secretAccessKey, string $region): SesApi
    {
        return new class implements SesApi {
            public function call(string $service, string $operation, array $args = []): array
            {
                throw new SesCallFailed('', NoLiveCallsSesApiFactory::MESSAGE, 0, true);
            }
        };
    }
}
