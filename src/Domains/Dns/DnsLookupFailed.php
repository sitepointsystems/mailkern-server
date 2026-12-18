<?php

declare(strict_types=1);

namespace Mailkern\Domains\Dns;

/** A DNS lookup that gave no answer at all: nothing is known about the record, so its last status stays. */
final class DnsLookupFailed extends \RuntimeException
{
}
