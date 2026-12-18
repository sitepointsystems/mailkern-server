<?php

declare(strict_types=1);

namespace Mailkern\Jobs;

/** Thrown by a handler when retrying cannot help: bad payload, unknown type, policy refusal. */
final class NonRetryableJobException extends \RuntimeException
{
}
