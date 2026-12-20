<?php

declare(strict_types=1);

namespace Mailkern\MailServer\ClientSetup;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Http\Router;
use Mailkern\Kernel\Failure;
use Mailkern\MailServer\MailDirectory;
use Mailkern\Shared\Email;
use Mailkern\Ui\Favicon;

/**
 * Mail client set-up from the address alone (work item #515; the report "what each client looks up", 2026-12-06):
 * the answers Thunderbird and its relatives (autoconfig) and Outlook (Autodiscover POX) read to fill in the servers.
 * No session, no key: a client asks before it has any account. Served on the app's own host; in production the names
 * autoconfig.<domain>, autodiscover.<domain> and the MX host's autoconfig.<MX domain> reach it once the owner has
 * routed them (DNS, certificate and proxy are his).
 *
 * - **Autoconfig** (draft-ietf-mailmaint-autoconfig-07): `GET /.well-known/client-autoconfig.xml` (the draft's new
 *   URL), `GET /mail/config-v1.1.xml` and `GET /.well-known/autoconfig/mail/config-v1.1.xml` (deployed, which today's
 *   clients use), and `GET /autoconfig/v1.1/{domain}`, the form of Mozilla's ISP database that Thunderbird's
 *   `mailnews.auto_config_url` points at (the local demo uses it, as there is no DNS there). One static answer per
 *   domain, as the draft advises: the user name is `%EMAILADDRESS%`, so the answer never depends on the address and
 *   tells nobody which mailboxes exist.
 * - **Autodiscover POX** (Outlook, [MS-OXDSCLI]): `POST /autodiscover/autodiscover.xml` (both spellings) with the
 *   address; the answer lists IMAP and SMTP with that address as the login name. The outlook 2006a response schema
 *   is offered; EWS is not. Another response schema is answered only when one of the mail server's extensions
 *   declares it (ext API 1.2, setup.autodiscover; #1491) and the address's mailbox has a protocol of that extension
 *   turned on, which no mailbox has by default: the extension writes the answer (its internal call "autodiscover").
 *   For every other address and schema it is the 601 error it always was.
 *
 * - **Calendars and contacts in autoconfig** (work item #728): with CalDAV or CardDAV on, the answer also carries
 *   `<calendar type="caldav">` and `<addressbook type="carddav">` at the root of clientConfig, as
 *   draft-ietf-mailmaint-autoconfig-07 section 3.3 defines them. **Thunderbird does not read them** (its
 *   readFromXML.sys.mjs, read on 2026-12-09, parses only the mail servers): after the mail account it finds address
 *   books and calendars itself, from the address's domain, through the RFC 6764 SRV and TXT records
 *   (MailDomainRecords) and /.well-known on the host they name. The entries are there for clients that follow the
 *   draft.
 * - **Autodiscover JSON** (the "v2" form Outlook and Microsoft's own apps ask first):
 *   `GET /autodiscover/autodiscover.json/v1.0/{address}?Protocol=…` and `GET /autodiscover/autodiscover.json?Email=…&Protocol=…`.
 *   For `AutodiscoverV1` the answer is `{"Protocol":"AutodiscoverV1","Url":"https://<this host>/autodiscover/autodiscover.xml"}`,
 *   so the client goes on to the POX answer above. A protocol an extension declares is answered by the extension, only
 *   for an address whose mailbox has a protocol of that extension turned on, as above; every other address, and EWS
 *   and REST always, get 404 ProtocolNotSupported.
 * - **The Apple profile link** (SetupProfiles): `GET /setup/profile/{token}` is a page saying what the profile sets
 *   up, with one button, `GET /setup/profile/{token}/download`, which spends the link and answers the profile. A link
 *   preview fetches only the page, so it does not spend the link; HEAD spends nothing either.
 *
 * Which domain: the `{domain}` of the path, else the domain of the `emailaddress` query parameter (the MX route asks
 * autoconfig.<MX domain> with the user's address), else the request's host with a leading `autoconfig.` taken off.
 * Only a local domain (MailDirectory::domain: live, inbound on, tenant not deleted) gets an answer; any other is 404.
 * That a domain is served is public anyway, through its MX record. No answer carries a password or any other secret.
 * Without MAILSERVER_CLIENT_HOST the feature is off and every path is 404.
 */
final class ClientSetup
{
    public const string AUTODISCOVER_REQUEST = 'http://schemas.microsoft.com/exchange/autodiscover/outlook/requestschema/2006';
    public const string AUTODISCOVER_RESPONSE = 'http://schemas.microsoft.com/exchange/autodiscover/responseschema/2006';
    public const string AUTODISCOVER_OUTLOOK = 'http://schemas.microsoft.com/exchange/autodiscover/outlook/responseschema/2006a';
    /** An Autodiscover request is a few hundred bytes; anything far larger is not one. */
    public const int MAX_AUTODISCOVER_BODY = 16_384;
    public const array AUTOCONFIG_PATHS = ['/.well-known/client-autoconfig.xml', '/mail/config-v1.1.xml', '/.well-known/autoconfig/mail/config-v1.1.xml'];
    public const string ISPDB_PATH = '/autoconfig/v1.1/{domain}';
    public const array AUTODISCOVER_PATHS = ['/autodiscover/autodiscover.xml', '/Autodiscover/Autodiscover.xml'];
    public const array AUTODISCOVER_JSON_PATHS = ['/autodiscover/autodiscover.json', '/Autodiscover/Autodiscover.json'];
    /** The protocols Autodiscover JSON knows of itself: AutodiscoverV1 is answered, the others are not served. */
    public const array AUTODISCOVER_JSON_PROTOCOLS = ['autodiscoverv1' => 'AutodiscoverV1', 'ews' => 'Ews', 'rest' => 'Rest'];

    public function __construct(
        private readonly MailDirectory $directory,
        private readonly ?ClientServers $servers,
        private readonly ?SetupProfiles $profiles = null,
        /** The mail server's extensions (#1427 S4, #1491): the Autodiscover requests and profile kinds they add. */
        private readonly ?\Mailkern\MailServer\Extensions\MailServerExtensions $extensions = null,
        /** Their set-up calls: the Autodiscover answers they write. */
        private readonly ?\Mailkern\MailServer\Extensions\ExtensionCalls $calls = null,
    ) {
    }

    public function register(Router $router): void
    {
        foreach (self::AUTOCONFIG_PATHS as $path) {
            $router->add('GET', $path, fn (Request $r): Response => $this->autoconfigFor($r, null));
        }
        $router->add('GET', self::ISPDB_PATH, fn (Request $r, array $p): Response => $this->autoconfigFor($r, (string) ($p['domain'] ?? '')));
        foreach (self::AUTODISCOVER_PATHS as $path) {
            $router->add('POST', $path, fn (Request $r): Response => $this->autodiscoverFor($r));
        }
        foreach (self::AUTODISCOVER_JSON_PATHS as $path) {
            $router->add('GET', $path, fn (Request $r): Response => $this->autodiscoverJson($r, $r->query['Email'] ?? $r->query['email'] ?? null));
            $router->add('GET', $path . '/v1.0/{address}', fn (Request $r, array $p): Response => $this->autodiscoverJson($r, (string) ($p['address'] ?? '')));
        }
        $router->add('GET', SetupProfiles::PATH . '{token}', fn (Request $r, array $p): Response => $this->profilePage((string) ($p['token'] ?? '')));
        $router->add('GET', SetupProfiles::PATH . '{token}/download', fn (Request $r, array $p): Response => $this->profileDownload($r, (string) ($p['token'] ?? '')));
    }

    /** The protocols Autodiscover JSON knows: its own, and those the extensions answer. @return array<string, string> */
    private function jsonProtocols(): array
    {
        $known = self::AUTODISCOVER_JSON_PROTOCOLS;
        foreach ($this->extensions?->autodiscoverProtocols() ?? [] as $p) {
            $known[strtolower($p)] ??= $p;
        }
        return $known;
    }

    /** Autodiscover JSON: where the POX answer is for AutodiscoverV1; an extension's protocol is its own answer. */
    private function autodiscoverJson(Request $r, mixed $address): Response
    {
        $protocol = $r->query['Protocol'] ?? $r->query['protocol'] ?? null;
        $protocols = $this->jsonProtocols();
        $known = is_string($protocol) ? ($protocols[strtolower($protocol)] ?? null) : null;
        if ($known === null) {
            $names = array_values($protocols);
            $last = array_pop($names);
            return self::json(400, ['ErrorCode' => 'InvalidProtocol', 'ErrorMessage' => 'The protocol is not one of ' . implode(', ', $names) . ' or ' . $last . '.']);
        }
        $canonical = is_string($address) ? Email::canonical($address) : null;
        $domain = $this->servers === null || $canonical === null ? null : $this->localDomain(Email::domain($canonical));
        $host = self::requestHost($r);
        if ($domain === null || $host === null) {
            return self::json(404, ['ErrorCode' => 'UserNotFound', 'ErrorMessage' => 'No mail settings for this address.']);
        }
        $extension = $this->extensions?->autodiscoverProtocol($known)['extension'] ?? null;
        if ($extension !== null && $canonical !== null) {
            $answer = $this->extensionAutodiscover($extension, $canonical, ['protocol' => $known], 'application/json');
            if ($answer !== null) {
                return new Response(200, $answer, ['Content-Type' => 'application/json; charset=utf-8', 'Cache-Control' => 'no-store', 'X-Content-Type-Options' => 'nosniff']);
            }
        }
        if ($known !== 'AutodiscoverV1') {
            return self::json(404, ['ErrorCode' => 'ProtocolNotSupported', 'ErrorMessage' => "$known is not offered: set the account up with IMAP and SMTP."]);
        }
        return self::json(200, ['Protocol' => 'AutodiscoverV1', 'Url' => 'https://' . $host . self::AUTODISCOVER_PATHS[0]], 'public, max-age=3600');
    }

    /** The host the request came to, when it is a host name (the Autodiscover JSON answer points back at it). */
    private static function requestHost(Request $r): ?string
    {
        $host = strtolower(trim((string) $r->header('host')));
        $host = (string) preg_replace('/:\d{1,5}$/', '', $host);
        return $host !== '' && MailDirectory::validDomain($host) ? $host : null;
    }

    /** The page a profile link opens on: what it sets up, and the one button that spends the link. */
    private function profilePage(string $token): Response
    {
        $link = $this->profiles?->peek($token);
        if ($link === null) {
            return self::page(410, 'This link has been used or has run out', '<p>A set-up link works once, for 10 minutes. Make a new one on the mailbox\'s set-up page.</p>');
        }
        $address = htmlspecialchars($link['address'], ENT_QUOTES | ENT_HTML5, 'UTF-8');
        $device = htmlspecialchars($link['device'], ENT_QUOTES | ENT_HTML5, 'UTF-8');
        $download = htmlspecialchars(SetupProfiles::PATH . rawurlencode($token) . '/download', ENT_QUOTES | ENT_HTML5, 'UTF-8');
        if ($link['kind'] !== AppleProfile::SEPARATE) {
            $kind = $this->extensions?->profileKinds()[$link['kind']] ?? null;
            if ($kind === null) {
                // #1427 S4: a link made while the mail server had the kind's extension, opened after it went: no
                // profile, and no word of it
                return self::page(410, 'This link has been used or has run out', '<p>A set-up link works once, for 10 minutes. Make a new one on the mailbox\'s set-up page.</p>');
            }
            // #1420, #1491: an extension's kind, with its protocol's statement next to the download, as next to the
            // switch, and only for the platforms it names
            $what = htmlspecialchars($kind['sentence'], ENT_QUOTES | ENT_HTML5, 'UTF-8');
            $statement = $this->extensions?->statement($kind['protocol']);
            $notice = $statement === null ? '' : '<p class="notice" data-extension-notice>' . htmlspecialchars($statement, ENT_QUOTES | ENT_HTML5, 'UTF-8') . '</p>';
            $mac = in_array('macos', $kind['platforms'], true)
                ? ' On a Mac: open System Settings, Privacy &amp; Security, Profiles.'
                : ' A Mac cannot install this profile: make one with separate accounts for it.';
            return self::page(200, "Set up $address", <<<HTML
                <p>This sets up <strong>$address</strong> on this $device: $what.</p>
                $notice
                <p><a class="button" href="$download" data-download>Download the profile</a></p>
                <p class="small">For an iPhone or iPad: allow the download, then open Settings, tap "Profile Downloaded" and Install.$mac Installing it replaces this mailbox's profile with separate accounts, if the device has one. The profile holds a password made for this device alone; the link works once.</p>
                HTML);
        }
        $what = htmlspecialchars(AppleProfile::sentence($link['holds']), ENT_QUOTES | ENT_HTML5, 'UTF-8');
        return self::page(200, "Set up $address", <<<HTML
            <p>This sets up <strong>$address</strong> on this $device: $what.</p>
            <p><a class="button" href="$download" data-download>Download the profile</a></p>
            <p class="small">On an iPhone or iPad: allow the download, then open Settings, tap "Profile Downloaded" and Install. On a Mac: open System Settings, Privacy &amp; Security, Profiles. The profile holds a password made for this device alone; the link works once.</p>
            HTML);
    }

    /** Spend the link: the profile, with a new app password inside. HEAD answers without spending it. */
    private function profileDownload(Request $r, string $token): Response
    {
        if ($r->method === 'HEAD') {
            return $this->profiles?->peek($token) === null ? self::page(410, 'Used or run out', '') : new Response(200, '', ['Content-Type' => 'text/html; charset=utf-8', 'Cache-Control' => 'no-store']);
        }
        try {
            $profile = $this->profiles?->open($token);
        } catch (Failure $e) {
            return self::page($e->status, 'The profile was not made', '<p>' . htmlspecialchars($e->detail, ENT_QUOTES | ENT_HTML5, 'UTF-8') . '</p>');
        }
        if ($profile === null) {
            return self::page(410, 'This link has been used or has run out', '<p>A set-up link works once, for 10 minutes. Make a new one on the mailbox\'s set-up page.</p>');
        }
        return new Response(200, $profile['body'], [
            'Content-Type' => 'application/x-apple-aspen-config',
            'Content-Disposition' => 'attachment; filename="' . $profile['file_name'] . '"',
            'Cache-Control' => 'no-store',
            'X-Content-Type-Options' => 'nosniff',
            'X-Mailkern-Profile-Signed' => $profile['signed'] ? 'yes' : 'no',
        ]);
    }

    private static function page(int $status, string $title, string $body): Response
    {
        $t = htmlspecialchars($title, ENT_QUOTES | ENT_HTML5, 'UTF-8');
        $icon = Favicon::LINK;
        $html = <<<HTML
            <!doctype html>
            <html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="robots" content="noindex">
            $icon
            <title>$t</title>
            <style>body{font:16px/1.5 system-ui,sans-serif;max-width:32rem;margin:3rem auto;padding:0 1rem;color:#111}h1{font-size:1.3rem}.button{display:inline-block;background:#1d4ed8;color:#fff;padding:.7rem 1.2rem;border-radius:.5rem;text-decoration:none;font-weight:600}.small{font-size:.875rem;color:#555}.notice{font-size:.875rem;background:#fef3c7;border:1px solid #f59e0b;border-radius:.5rem;padding:.6rem .8rem}</style>
            </head><body><h1>$t</h1>
            $body
            </body></html>

            HTML;
        return new Response($status, $html, [
            'Content-Type' => 'text/html; charset=utf-8',
            'Cache-Control' => 'no-store',
            'X-Content-Type-Options' => 'nosniff',
            'X-Robots-Tag' => 'noindex',
            'Referrer-Policy' => 'no-referrer',
            'Content-Security-Policy' => "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
        ]);
    }

    /** @param array<string, string> $body */
    private static function json(int $status, array $body, string $cache = 'no-store'): Response
    {
        return new Response($status, json_encode($body, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES) . "\n", [
            'Content-Type' => 'application/json; charset=utf-8',
            'Cache-Control' => $cache,
            'X-Content-Type-Options' => 'nosniff',
        ]);
    }

    private function autoconfigFor(Request $r, ?string $pathDomain): Response
    {
        $domain = $this->servers === null ? null : $this->localDomain($pathDomain ?? self::requestedDomain($r));
        if ($domain === null || $this->servers === null) {
            return self::xml(404, self::autoconfigNotFound());
        }
        return self::xml(200, self::autoconfig($domain, $this->servers), 'public, max-age=3600');
    }

    private function autodiscoverFor(Request $r): Response
    {
        if ($this->servers === null) {
            return self::xml(404, self::autodiscoverError('500', 'The e-mail address cannot be found.'));
        }
        $request = self::parseAutodiscover($r->body);
        if ($request === null) {
            return self::xml(400, self::autodiscoverError('600', 'Invalid Request'));
        }
        $extension = $request['schema'] === null ? null : $this->extensions?->autodiscoverSchema($request['schema']);
        if ($extension !== null && $this->localDomain(Email::domain($request['address'])) !== null) {
            $answer = $this->extensionAutodiscover($extension, $request['address'], ['schema' => $request['schema']], 'application/xml');
            if ($answer !== null) {
                return self::xml(200, $answer);
            }
        }
        if ($request['schema'] !== null && $request['schema'] !== self::AUTODISCOVER_OUTLOOK) {
            return self::xml(200, self::autodiscoverError('601', 'Provider is not available'));
        }
        $domain = $this->localDomain(Email::domain($request['address']));
        if ($domain === null) {
            return self::xml(404, self::autodiscoverError('500', 'The e-mail address cannot be found.'));
        }
        return self::xml(200, self::autodiscover($request['address'], $this->servers));
    }

    /**
     * An extension's Autodiscover answer for this address (#1491): only when the mailbox at it has a protocol of that
     * extension turned on (off for every mailbox by default) and may log in now. An alias is not a login, so it never
     * counts. Null for no answer: the mailbox, the mail server or the extension has none, or it is not of this type.
     *
     * @param array<string, string> $what the schema or the protocol asked for
     */
    private function extensionAutodiscover(string $extension, string $address, array $what, string $type): ?string
    {
        $mailbox = $this->servers === null ? null : $this->directory->mailbox($address);
        $own = $this->extensions?->protocolsOfExtension($extension) ?? [];
        if ($mailbox === null || !$mailbox->tenantActive || $mailbox->state !== 'active' || array_intersect($own, $mailbox->protocols) === []) {
            return null;
        }
        $answer = $this->calls?->ask($extension, \Mailkern\MailServer\Extensions\MailServerExtensions::CALL_AUTODISCOVER, ['tenant' => $mailbox->tenantStoreId, 'mailbox' => $mailbox->storeId],
            ['address' => $mailbox->address, 'host' => (string) $this->servers?->host] + $what);
        $body = $answer['body'] ?? null;
        if (($answer['content_type'] ?? null) !== $type || !is_string($body) || $body === '' || strlen($body) > self::MAX_AUTODISCOVER_BODY || !mb_check_encoding($body, 'UTF-8')) {
            return null;
        }
        return $body;
    }

    /** The served domain of this name, as stored, or null. */
    private function localDomain(?string $name): ?string
    {
        $name = strtolower(rtrim(trim((string) $name), '.'));
        if ($name === '' || !MailDirectory::validDomain($name)) {
            return null;
        }
        return $this->directory->domain($name)['domain'] ?? null;
    }

    /** The domain an autoconfig request asks about: the address's, else the host's without autoconfig. in front. */
    public static function requestedDomain(Request $r): ?string
    {
        $address = $r->query['emailaddress'] ?? null;
        if (is_string($address) && $address !== '') {
            $canonical = Email::canonical($address);
            return $canonical === null ? null : Email::domain($canonical);
        }
        $host = strtolower(trim((string) $r->header('host')));
        $host = (string) preg_replace('/:\d{1,5}$/', '', $host);
        if (str_starts_with($host, 'autoconfig.')) {
            $host = substr($host, strlen('autoconfig.'));
        }
        return $host === '' ? null : $host;
    }

    /**
     * The address and the response schema an Autodiscover request asks for, or null when it is not one. Read with
     * patterns, not an XML parser, so no entity or external reference in the body is ever resolved.
     *
     * @return array{address: string, schema: ?string}|null
     */
    public static function parseAutodiscover(string $body): ?array
    {
        if ($body === '' || strlen($body) > self::MAX_AUTODISCOVER_BODY) {
            return null;
        }
        if (preg_match('#<(?:\w+:)?EMailAddress>\s*([^<]{1,320}?)\s*</(?:\w+:)?EMailAddress>#', $body, $m) !== 1) {
            return null;
        }
        $address = Email::canonical(html_entity_decode($m[1], ENT_XML1 | ENT_QUOTES, 'UTF-8'));
        if ($address === null) {
            return null;
        }
        $schema = null;
        if (preg_match('#<(?:\w+:)?AcceptableResponseSchema>\s*([^<]{1,300}?)\s*</(?:\w+:)?AcceptableResponseSchema>#', $body, $s) === 1) {
            $schema = $s[1];
        }
        return ['address' => $address, 'schema' => $schema];
    }

    /**
     * The autoconfig answer for a domain (clientConfig 1.1): IMAP and SMTP submission, both on TLS from the start, POP3
     * on TLS where the installation serves it (as the domain's POP3 SRV record is shown only then), and
     * with CalDAV or CardDAV on their entries at the root (draft-ietf-mailmaint-autoconfig-07 section 3.3).
     */
    public static function autoconfig(string $domain, ClientServers $servers): string
    {
        $d = self::esc($domain);
        $host = self::esc($servers->host);
        $dav = '';
        foreach (['carddav' => 'addressbook', 'caldav' => 'calendar'] as $service => $element) {
            if ($servers->serves($service)) {
                $url = self::esc($servers->davUrl());
                $dav .= <<<XML
                      <{$element} type="{$service}">
                        <url>{$url}</url>
                        <authentication system="http">Basic</authentication>
                        <username>%EMAILADDRESS%</username>
                      </{$element}>

                    XML;
            }
        }
        $pop3 = '';
        if ($servers->pop3sPort !== null) {
            $pop3 = <<<XML
                    <incomingServer type="pop3">
                      <hostname>{$host}</hostname>
                      <port>{$servers->pop3sPort}</port>
                      <socketType>SSL</socketType>
                      <authentication>password-cleartext</authentication>
                      <username>%EMAILADDRESS%</username>
                    </incomingServer>

                XML;
        }
        return <<<XML
            <?xml version="1.0" encoding="UTF-8"?>
            <clientConfig version="1.1">
              <emailProvider id="{$d}">
                <domain>{$d}</domain>
                <displayName>{$d}</displayName>
                <displayShortName>{$d}</displayShortName>
                <incomingServer type="imap">
                  <hostname>{$host}</hostname>
                  <port>{$servers->imapsPort}</port>
                  <socketType>SSL</socketType>
                  <authentication>password-cleartext</authentication>
                  <username>%EMAILADDRESS%</username>
                </incomingServer>
            {$pop3}    <outgoingServer type="smtp">
                  <hostname>{$host}</hostname>
                  <port>{$servers->submissionsPort}</port>
                  <socketType>SSL</socketType>
                  <authentication>password-cleartext</authentication>
                  <username>%EMAILADDRESS%</username>
                </outgoingServer>
              </emailProvider>
            {$dav}</clientConfig>

            XML;
    }

    public static function autoconfigNotFound(): string
    {
        return "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<error>No mail settings for this domain.</error>\n";
    }

    /** The Autodiscover answer (outlook 2006a): IMAP and SMTP, both on TLS from the start, the address as login. */
    public static function autodiscover(string $address, ClientServers $servers): string
    {
        $login = self::esc($address);
        $host = self::esc($servers->host);
        $response = self::AUTODISCOVER_RESPONSE;
        $outlook = self::AUTODISCOVER_OUTLOOK;
        return <<<XML
            <?xml version="1.0" encoding="utf-8"?>
            <Autodiscover xmlns="{$response}">
              <Response xmlns="{$outlook}">
                <Account>
                  <AccountType>email</AccountType>
                  <Action>settings</Action>
                  <Protocol>
                    <Type>IMAP</Type>
                    <Server>{$host}</Server>
                    <Port>{$servers->imapsPort}</Port>
                    <DomainRequired>off</DomainRequired>
                    <LoginName>{$login}</LoginName>
                    <SPA>off</SPA>
                    <SSL>on</SSL>
                    <AuthRequired>on</AuthRequired>
                  </Protocol>
                  <Protocol>
                    <Type>SMTP</Type>
                    <Server>{$host}</Server>
                    <Port>{$servers->submissionsPort}</Port>
                    <DomainRequired>off</DomainRequired>
                    <LoginName>{$login}</LoginName>
                    <SPA>off</SPA>
                    <SSL>on</SSL>
                    <AuthRequired>on</AuthRequired>
                    <UsePOPAuth>on</UsePOPAuth>
                    <SMTPLast>off</SMTPLast>
                  </Protocol>
                </Account>
              </Response>
            </Autodiscover>

            XML;
    }

    /** An Autodiscover error answer ([MS-OXDSCLI] 2.2.4.2.1.1): 500 unknown address, 600 not a request, 601 schema. */
    public static function autodiscoverError(string $code, string $message): string
    {
        $response = self::AUTODISCOVER_RESPONSE;
        $c = self::esc($code);
        $m = self::esc($message);
        return <<<XML
            <?xml version="1.0" encoding="utf-8"?>
            <Autodiscover xmlns="{$response}">
              <Response>
                <Error>
                  <ErrorCode>{$c}</ErrorCode>
                  <Message>{$m}</Message>
                  <DebugData />
                </Error>
              </Response>
            </Autodiscover>

            XML;
    }

    private static function xml(int $status, string $body, string $cache = 'no-store'): Response
    {
        return new Response($status, $body, [
            'Content-Type' => 'application/xml; charset=utf-8',
            'Cache-Control' => $cache,
            'X-Content-Type-Options' => 'nosniff',
        ]);
    }

    private static function esc(string $value): string
    {
        return htmlspecialchars($value, ENT_XML1 | ENT_QUOTES, 'UTF-8');
    }
}
