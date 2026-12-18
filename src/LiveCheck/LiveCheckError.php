<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * A wrong flag, a missing or unsafe key file, or a base URL the check will not call: found before any request is
 * made, so nothing was sent. bin/ses-live-check exits 2 with the message. Messages never hold the key.
 */
final class LiveCheckError extends \RuntimeException
{
}
