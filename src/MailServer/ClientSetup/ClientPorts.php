<?php

declare(strict_types=1);

namespace Mailkern\MailServer\ClientSetup;

/**
 * What a person pastes into a mail program (work item #707, QA report 4), for the SMTP page: the mail host and,
 * for each way in (SMTP submission on 465 and 587, IMAP 993, POP3 995, CalDAV and CardDAV), whether this
 * installation really serves it and on which port. Built only from the deployment's settings, the same ones that
 * start mk-mail's listeners and publish its ports (docker-compose.yml), so nothing here names a host of its own:
 *
 * - the listener: MK_MAIL_<NAME>_ADDR ("off" or empty: not served);
 * - the port mail programs reach: MAILSERVER_CLIENT_<NAME>_PORT when set (a port forwarded elsewhere), else the host
 *   side of MK_MAIL_PUBLISH_<NAME> ("1465" or "203.0.113.5:1465"); unset or on a loopback address only, the port is
 *   not published and the page says so;
 * - CalDAV and CardDAV are served by the proxy over HTTPS on the mail host (docs/OPERATIONS.md), so their listener
 *   alone decides.
 */
final readonly class ClientPorts
{
    public const string ON = 'on';
    public const string UNPUBLISHED = 'unpublished';
    public const string OFF = 'off';

    /**
     * Each way in, in the order the page shows it: [key, label, standard port, security, listener setting, publish
     * setting, client port setting].
     */
    private const array SERVICES = [
        ['submissions', 'SMTP (sending)', 465, 'SSL/TLS', 'MK_MAIL_SUBMISSIONS_ADDR', 'MK_MAIL_PUBLISH_SUBMISSIONS', 'MAILSERVER_CLIENT_SUBMISSIONS_PORT'],
        ['submission', 'SMTP (sending)', 587, 'STARTTLS', 'MK_MAIL_SUBMISSION_ADDR', 'MK_MAIL_PUBLISH_SUBMISSION', 'MAILSERVER_CLIENT_SUBMISSION_PORT'],
        ['imaps', 'IMAP (reading)', 993, 'SSL/TLS', 'MK_MAIL_IMAPS_ADDR', 'MK_MAIL_PUBLISH_IMAPS', 'MAILSERVER_CLIENT_IMAPS_PORT'],
        ['pop3s', 'POP3 (reading)', 995, 'SSL/TLS', 'MK_MAIL_POP3S_ADDR', 'MK_MAIL_PUBLISH_POP3S', 'MAILSERVER_CLIENT_POP3S_PORT'],
    ];

    /**
     * @param list<array{key: string, label: string, standard_port: int, port: ?int, security: string, state: string}> $ports
     * @param list<array{key: string, label: string, url: ?string, state: string}> $dav
     */
    public function __construct(public ?string $host, public array $ports, public array $dav)
    {
    }

    /**
     * @param ?string $host MAILSERVER_CLIENT_HOST, already checked
     * @param \Closure(string): string $setting a deployment setting by name, '' when unset
     */
    public static function fromSettings(?string $host, \Closure $setting): self
    {
        $ports = [];
        foreach (self::SERVICES as [$key, $label, $standard, $security, $listener, $publish, $clientPort]) {
            $port = null;
            $state = self::OFF;
            if (self::listening($setting($listener))) {
                $port = self::port($setting($clientPort)) ?? self::published($setting($publish));
                $state = $port === null ? self::UNPUBLISHED : self::ON;
            }
            $ports[] = ['key' => $key, 'label' => $label, 'standard_port' => $standard, 'port' => $port, 'security' => $security, 'state' => $state];
        }
        $dav = [];
        foreach ([['caldav', 'CalDAV (calendars)', 'MK_MAIL_CALDAV_ADDR'], ['carddav', 'CardDAV (contacts)', 'MK_MAIL_CARDDAV_ADDR']] as [$key, $label, $listener]) {
            $on = $host !== null && self::listening($setting($listener));
            $dav[] = ['key' => $key, 'label' => $label, 'url' => $on ? "https://$host/.well-known/$key" : null, 'state' => $on ? self::ON : self::OFF];
        }
        return new self($host, $ports, $dav);
    }

    /** The port mail programs reach a way in on (submissions, submission, imaps, pop3s), or null when it is not served and published. */
    public function servedPort(string $key): ?int
    {
        foreach ($this->ports as $p) {
            if ($p['key'] === $key) {
                return $p['state'] === self::ON ? $p['port'] : null;
            }
        }
        return null;
    }

    /**
     * The calendar and contacts services this installation serves (work item #728), for the DNS records and the set-up
     * answers: 'caldav', 'carddav' or both.
     *
     * @return list<'caldav'|'carddav'>
     */
    public function davServices(): array
    {
        $on = [];
        foreach ($this->dav as $service) {
            if ($service['state'] === self::ON && in_array($service['key'], ['caldav', 'carddav'], true)) {
                $on[] = $service['key'];
            }
        }
        return $on;
    }

    /** The way in of this key ('imaps', 'submissions', ...), or null. @return ?array{key: string, label: string, standard_port: int, port: ?int, security: string, state: string} */
    public function service(string $key): ?array
    {
        foreach ($this->ports as $port) {
            if ($port['key'] === $key) {
                return $port;
            }
        }
        return null;
    }

    private static function listening(string $addr): bool
    {
        $addr = strtolower(trim($addr));
        return $addr !== '' && $addr !== 'off';
    }

    private static function port(string $value): ?int
    {
        $value = trim($value);
        if (preg_match('/^\d{1,5}$/', $value) !== 1 || (int) $value < 1 || (int) $value > 65535) {
            return null;
        }
        return (int) $value;
    }

    /**
     * The host side of a Docker port mapping: "1465" (every address), "203.0.113.5:1465", "[2001:db8::1]:1465". Null
     * when unset or bound to a loopback address only (reachable from the host itself, not from mail programs).
     */
    private static function published(string $value): ?int
    {
        $value = trim($value);
        if ($value === '') {
            return null;
        }
        $colon = strrpos($value, ':');
        if ($colon === false) {
            return self::port($value);
        }
        $address = trim(substr($value, 0, $colon), '[]');
        if ($address === 'localhost' || str_starts_with($address, '127.') || $address === '::1') {
            return null;
        }
        return self::port(substr($value, $colon + 1));
    }
}
