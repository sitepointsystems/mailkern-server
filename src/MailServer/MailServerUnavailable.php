<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

/** mk-mail's internal API could not be reached, or did not answer as it does. */
final class MailServerUnavailable extends \RuntimeException
{
}
