<?php

declare(strict_types=1);

namespace Mailkern\MailServer\ClientSetup;

/**
 * Where a mail client connects (work item #515): the clients' host (MAILSERVER_CLIENT_HOST) with IMAP and submission
 * on implicit TLS (RFC 8314). The ports are the ones clients reach from outside: 993 and 465 in production, the
 * published host ports in the local demo (MAILSERVER_CLIENT_IMAPS_PORT, MAILSERVER_CLIENT_SUBMISSIONS_PORT). Every
 * set-up answer (autoconfig, Autodiscover, the SRV records, the Apple profile) is built from this one value, so they
 * cannot disagree.
 *
 * Calendars and contacts (work item #728): CalDAV and CardDAV are served by the proxy over HTTPS on the same host,
 * port 443, from the context path /dav/ (one principal for both); $dav says which of them this installation serves.
 */
final readonly class ClientServers
{
    public const int DEFAULT_IMAPS_PORT = 993;
    public const int DEFAULT_SUBMISSIONS_PORT = 465;
    public const int DAV_PORT = 443;
    public const string DAV_PATH = '/dav/';

    /** @param list<'caldav'|'carddav'> $dav */
    public function __construct(
        public string $host,
        public int $imapsPort = self::DEFAULT_IMAPS_PORT,
        public int $submissionsPort = self::DEFAULT_SUBMISSIONS_PORT,
        public array $dav = [],
        /**
         * POP3 on implicit TLS where this installation serves and publishes it (ClientPorts), else null: autoconfig
         * offers it and the domains get its SRV record only then, so the two agree (QA "looked odd" list).
         */
        public ?int $pop3sPort = null,
    ) {
        if ($pop3sPort !== null && ($pop3sPort < 1 || $pop3sPort > 65535)) {
            throw new \InvalidArgumentException('A POP3 port from 1 to 65535, or none.');
        }
        if ($host === '' || $imapsPort < 1 || $imapsPort > 65535 || $submissionsPort < 1 || $submissionsPort > 65535) {
            throw new \InvalidArgumentException('A client host and two ports from 1 to 65535.');
        }
        foreach ($dav as $service) {
            if (!in_array($service, ['caldav', 'carddav'], true)) {
                throw new \InvalidArgumentException('The calendar and contacts services are caldav and carddav.');
            }
        }
    }

    public function serves(string $service): bool
    {
        return in_array($service, $this->dav, true);
    }

    /** Where calendar and contacts programs start: https://<host>/dav/, which names the principal of the login. */
    public function davUrl(): string
    {
        return 'https://' . $this->host . self::DAV_PATH;
    }
}
