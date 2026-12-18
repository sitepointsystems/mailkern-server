<?php

declare(strict_types=1);

namespace Mailkern\MailServer\ClientSetup;

/**
 * The Apple configuration profile (.mobileconfig) that sets a mailbox up on an iPhone, iPad or Mac in one tap (work
 * item #728, slice 2): one account each for mail (IMAP and SMTP), calendars (CalDAV) and contacts (CardDAV), all with
 * the address as the login and one app password made for this device. The device then shows the account with its
 * switches: Mail and Notes (Notes on an IMAP account keeps the notes in its folder "Notes"), Calendars, Contacts.
 *
 * The payload keys are Apple's, as its Device Management reference documents them: com.apple.mail.managed,
 * com.apple.caldav.account and com.apple.carddav.account inside a Configuration. Everything is on TLS from the
 * start: IMAP on the implicit TLS port (993), SMTP submission on 465 (RFC 8314), CalDAV and CardDAV on 443 through
 * the proxy, starting at /dav/.
 *
 * **An extension's kinds** (work item #1420; #1491): iOS lists every account payload above as an account of its own,
 * so that profile adds three accounts. A mail server extension may declare a profile kind of its own (ext API 1.2,
 * setup.profiles): one account payload it builds through its internal call "profile" (buildExtension). The control
 * plane puts the app password in under the key the extension names and sets the payload's identifier, UUID and
 * version itself; the extension never sees the password. The kind is offered while the mailbox has its protocol.
 *
 * The profile's identifier is stable per mailbox (<the client host reversed>.mailkern.setup.<mailbox id>, such as
 * com.example.mail.mailkern.setup.mbx01... for mail.example.com) and the same for every kind, so installing a new one
 * on the same device replaces the old one there (the separate accounts by an extension's one, or back) instead of adding
 * the same mail a second time.
 * The payload UUIDs are new each time.
 */
final class AppleProfile
{
    /** What a profile can carry for a mailbox: mail needs its imap protocol, calendars and contacts its caldav one. */
    public const string MAIL = 'mail';
    public const string CALENDARS = 'calendars';
    public const string CONTACTS = 'contacts';

    /** The core's kind of profile (#1420): the separate accounts (IMAP, CalDAV, CardDAV). The others are the extensions'. */
    public const string SEPARATE = 'separate';

    /** The keys the control plane sets in an extension's payload; the extension's own values for them are dropped. */
    public const array CORE_KEYS = ['PayloadIdentifier', 'PayloadUUID', 'PayloadVersion'];
    private const int MAX_PAYLOAD_KEYS = 40;
    private const int MAX_PAYLOAD_VALUE = 1000;

    /**
     * What a profile for this mailbox would hold, from its protocols and what the installation serves.
     *
     * @param list<string> $protocols the mailbox's protocols
     * @return list<string> MAIL, CALENDARS, CONTACTS
     */
    public static function parts(array $protocols, ClientServers $servers): array
    {
        $parts = [];
        if (in_array('imap', $protocols, true)) {
            $parts[] = self::MAIL;
        }
        if (in_array('caldav', $protocols, true) && $servers->serves('caldav')) {
            $parts[] = self::CALENDARS;
        }
        if (in_array('caldav', $protocols, true) && $servers->serves('carddav')) {
            $parts[] = self::CONTACTS;
        }
        return $parts;
    }

    /**
     * The profile as XML, unsigned.
     *
     * @param list<string> $parts what it holds (parts())
     * @param \Closure(): string|null $uuid a new UUID for each payload (tests give fixed ones)
     */
    public static function build(
        string $address,
        string $mailboxPublicId,
        #[\SensitiveParameter] string $password,
        ClientServers $servers,
        array $parts,
        string $device,
        ?\Closure $uuid = null,
    ): string {
        if ($parts === []) {
            throw new \InvalidArgumentException('A profile holds mail, calendars or contacts.');
        }
        $uuid ??= self::uuid(...);
        $base = self::identifier($servers, $mailboxPublicId);
        $content = [];
        if (in_array(self::MAIL, $parts, true)) {
            $content[] = [
                'EmailAccountDescription' => $address,
                'EmailAccountName' => $address,
                'EmailAccountType' => 'EmailTypeIMAP',
                'EmailAddress' => $address,
                'IncomingMailServerAuthentication' => 'EmailAuthPassword',
                'IncomingMailServerHostName' => $servers->host,
                'IncomingMailServerPortNumber' => $servers->imapsPort,
                'IncomingMailServerUseSSL' => true,
                'IncomingMailServerUsername' => $address,
                'IncomingPassword' => $password,
                'OutgoingMailServerAuthentication' => 'EmailAuthPassword',
                'OutgoingMailServerHostName' => $servers->host,
                'OutgoingMailServerPortNumber' => $servers->submissionsPort,
                'OutgoingMailServerUseSSL' => true,
                'OutgoingMailServerUsername' => $address,
                'OutgoingPassword' => $password,
                'OutgoingPasswordSameAsIncomingPassword' => true,
                'PayloadDescription' => 'Mail for ' . $address . ' (IMAP and SMTP)',
                'PayloadDisplayName' => 'Mail: ' . $address,
                'PayloadIdentifier' => $base . '.mail',
                'PayloadType' => 'com.apple.mail.managed',
                'PayloadUUID' => $uuid(),
                'PayloadVersion' => 1,
            ];
        }
        if (in_array(self::CALENDARS, $parts, true)) {
            $content[] = [
                'CalDAVAccountDescription' => 'Calendars: ' . $address,
                'CalDAVHostName' => $servers->host,
                'CalDAVPassword' => $password,
                'CalDAVPort' => ClientServers::DAV_PORT,
                'CalDAVPrincipalURL' => $servers->davUrl(),
                'CalDAVUseSSL' => true,
                'CalDAVUsername' => $address,
                'PayloadDescription' => 'Calendars for ' . $address . ' (CalDAV)',
                'PayloadDisplayName' => 'Calendars: ' . $address,
                'PayloadIdentifier' => $base . '.caldav',
                'PayloadType' => 'com.apple.caldav.account',
                'PayloadUUID' => $uuid(),
                'PayloadVersion' => 1,
            ];
        }
        if (in_array(self::CONTACTS, $parts, true)) {
            $content[] = [
                'CardDAVAccountDescription' => 'Contacts: ' . $address,
                'CardDAVHostName' => $servers->host,
                'CardDAVPassword' => $password,
                'CardDAVPort' => ClientServers::DAV_PORT,
                'CardDAVPrincipalURL' => $servers->davUrl(),
                'CardDAVUseSSL' => true,
                'CardDAVUsername' => $address,
                'PayloadDescription' => 'Contacts for ' . $address . ' (CardDAV)',
                'PayloadDisplayName' => 'Contacts: ' . $address,
                'PayloadIdentifier' => $base . '.carddav',
                'PayloadType' => 'com.apple.carddav.account',
                'PayloadUUID' => $uuid(),
                'PayloadVersion' => 1,
            ];
        }
        return self::configuration($address, $base, $content, self::sentence($parts), $device, $uuid);
    }

    /**
     * An extension's kind as XML, unsigned (#1420, #1491): the one account payload the extension built (its "profile"
     * call), with the app password under its password key and the identifier, UUID and version set here. Nothing goes
     * beside it: an IMAP or DAV payload would bring the extra accounts back, and the same mail twice.
     *
     * @param array<string, mixed> $payload the extension's payload: keys of letters and digits, values strings, whole
     *                                      numbers or true/false, with its PayloadType
     * @param \Closure(): string|null $uuid a new UUID for each payload (tests give fixed ones)
     * @throws \InvalidArgumentException when the payload is not one
     */
    public static function buildExtension(
        string $address,
        string $mailboxPublicId,
        #[\SensitiveParameter] string $password,
        ClientServers $servers,
        string $kind,
        string $sentence,
        string $passwordKey,
        array $payload,
        string $device,
        ?\Closure $uuid = null,
    ): string {
        $uuid ??= self::uuid(...);
        if (!self::validPayload($payload) || preg_match('/\A[A-Za-z][A-Za-z0-9]{0,63}\z/', $passwordKey) !== 1 || in_array($passwordKey, self::CORE_KEYS, true)) {
            throw new \InvalidArgumentException('The extension\'s profile payload is not one.');
        }
        $base = self::identifier($servers, $mailboxPublicId);
        $content = array_diff_key($payload, array_flip(self::CORE_KEYS));
        $content[$passwordKey] = $password;
        $content['PayloadIdentifier'] = $base . '.' . $kind;
        $content['PayloadUUID'] = $uuid();
        $content['PayloadVersion'] = 1;
        ksort($content, SORT_STRING);
        return self::configuration($address, $base, [$content], $sentence, $device, $uuid);
    }

    /** @param array<mixed> $payload */
    public static function validPayload(array $payload): bool
    {
        if ($payload === [] || count($payload) > self::MAX_PAYLOAD_KEYS || !is_string($payload['PayloadType'] ?? null) || $payload['PayloadType'] === '') {
            return false;
        }
        foreach ($payload as $k => $v) {
            if (!is_string($k) || preg_match('/\A[A-Za-z][A-Za-z0-9]{0,63}\z/', $k) !== 1) {
                return false;
            }
            if (!(is_bool($v) || is_int($v) || (is_string($v) && strlen($v) <= self::MAX_PAYLOAD_VALUE && mb_check_encoding($v, 'UTF-8')))) {
                return false;
            }
        }
        return true;
    }

    /** The profile's identifier, the same for every kind: the client host reversed, then the mailbox. */
    private static function identifier(ClientServers $servers, string $mailboxPublicId): string
    {
        return self::reverse($servers->host) . '.mailkern.setup.' . strtolower((string) preg_replace('/[^A-Za-z0-9]/', '', $mailboxPublicId));
    }

    /**
     * The Configuration around the account payloads.
     *
     * @param list<array<string, mixed>> $content
     * @param \Closure(): string $uuid
     */
    private static function configuration(string $address, string $base, array $content, string $what, string $device, \Closure $uuid): string
    {
        return Plist::encode([
            'PayloadContent' => $content,
            'PayloadDescription' => 'Sets up ' . $address . ' on this device: ' . $what . '. The password inside is an app password made for "' . $device . '" alone; revoke it on the mailbox page to cut this device off.',
            'PayloadDisplayName' => $address,
            'PayloadIdentifier' => $base,
            'PayloadOrganization' => substr($address, (int) strrpos($address, '@') + 1),
            'PayloadRemovalDisallowed' => false,
            'PayloadType' => 'Configuration',
            'PayloadUUID' => $uuid(),
            'PayloadVersion' => 1,
        ]);
    }

    /** The file name the download suggests: the address with what a file name may not hold replaced. */
    public static function fileName(string $address): string
    {
        return (string) preg_replace('/[^A-Za-z0-9@._-]/', '_', $address) . '.mobileconfig';
    }

    /** @param list<string> $parts */
    public static function sentence(array $parts): string
    {
        $words = array_map(static fn (string $p): string => match ($p) {
            self::MAIL => 'mail and notes',
            self::CALENDARS => 'calendars',
            self::CONTACTS => 'contacts',
            default => $p,
        }, $parts);
        if (count($words) <= 1) {
            return implode('', $words);
        }
        $last = array_pop($words);
        return implode(', ', $words) . ' and ' . $last;
    }

    /** "mail.example.com" as "com.example.mail", the reverse-DNS style profile identifiers use. */
    private static function reverse(string $host): string
    {
        return implode('.', array_reverse(explode('.', strtolower($host))));
    }

    /** A random (version 4) UUID in upper case, as Apple's tools write them. */
    public static function uuid(): string
    {
        $b = random_bytes(16);
        $b[6] = chr((ord($b[6]) & 0x0F) | 0x40);
        $b[8] = chr((ord($b[8]) & 0x3F) | 0x80);
        $h = strtoupper(bin2hex($b));
        return substr($h, 0, 8) . '-' . substr($h, 8, 4) . '-' . substr($h, 12, 4) . '-' . substr($h, 16, 4) . '-' . substr($h, 20);
    }
}
