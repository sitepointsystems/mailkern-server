<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/** No HTTP answer at all: the connection, TLS or the timeout failed. */
final class HttpFailed extends \RuntimeException
{
}
