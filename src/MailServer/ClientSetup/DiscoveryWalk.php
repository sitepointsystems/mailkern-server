<?php

declare(strict_types=1);

namespace Mailkern\MailServer\ClientSetup;

use Mailkern\Domains\Dns\DnsLookupFailed;
use Mailkern\Domains\Dns\DnsResolver;
use Mailkern\MailServer\MailDomainRecords;

/**
 * Walks the set-up of an address the way each client does it (work item #728, slice 5), so a deployment can be
 * checked from outside before a person tries a real device: bin/client-discovery runs it against DNS and HTTPS,
 * the contract tests run it against the real kernel.
 *
 * What each client looks up, in its order (from their sources and documentation, 2026-12-09):
 *
 * - **Thunderbird** (mail): autoconfig on autoconfig.<domain>, then /.well-known/autoconfig on the domain, then on
 *   autoconfig.<MX domain> with the address; after the mail account, address books and calendars from the domain
 *   (CardDAVUtils, CalDavProvider): the `_carddavs._tcp` / `_caldavs._tcp` SRV and its TXT path, then /.well-known on
 *   the SRV target. A target on another site than the domain makes it ask for the password once, naming the server.
 * - **Outlook** and Microsoft's apps: Autodiscover JSON, then the POX answer, on autodiscover.<domain> and the domain,
 *   then the `_autodiscover._tcp` SRV.
 * - **iPhone, iPad, Mac** with a typed CalDAV or CardDAV account ("Other"): the SRV and TXT records, then
 *   /.well-known on the domain and the SRV target. With the set-up profile they need no lookup: the profile is the
 *   last step, when a link is given.
 * - **DAVx5** (Android), "Log in with an e-mail address": the SRV and TXT records, then /.well-known on the target.
 * - **The mail host itself**: /.well-known/caldav and /.well-known/carddav redirect to /dav/, and /dav/ asks for a
 *   login (401), on every host a client may land on.
 *
 * No step sends a password. A step is ok, warn (works, with a caveat), fail (that client does not find the
 * mailbox) or skip (not configured, or not asked for).
 */
final class DiscoveryWalk
{
    public const string OK = 'ok';
    public const string WARN = 'warn';
    public const string FAIL = 'fail';
    public const string SKIP = 'skip';

    /** @var list<array{client: string, step: string, target: string, status: string, detail: string}> */
    private array $steps = [];

    /**
     * @param \Closure(string $method, string $url, array<string, string> $headers, string $body): array{status: int, headers: array<string, string>, body: string}|null $http
     *        one HTTP request, redirects not followed, header names in lower case; null when there was no answer
     */
    public function __construct(private readonly DnsResolver $dns, private readonly \Closure $http)
    {
    }

    /**
     * @param ?string $clientHost the mail host programs connect to, when known (else what the SRV records name)
     * @param ?string $profileLink a one-time set-up link to try last (it is spent)
     * @return list<array{client: string, step: string, target: string, status: string, detail: string}>
     */
    public function walk(string $address, ?string $clientHost = null, ?string $profileLink = null): array
    {
        $this->steps = [];
        $domain = strtolower(substr($address, (int) strrpos($address, '@') + 1));
        $mx = $this->dnsStep('DNS', 'MX record', $domain, 'MX', 'mail does not reach the mail server without one');
        $srv = [];
        foreach (['_imaps._tcp' => 'IMAP', '_submissions._tcp' => 'SMTP submission', '_caldavs._tcp' => 'CalDAV', '_carddavs._tcp' => 'CardDAV', '_autodiscover._tcp' => 'Autodiscover'] as $label => $what) {
            $srv[$label] = $this->srvStep("$what SRV record", "$label.$domain", $label === '_autodiscover._tcp' ? self::WARN : self::FAIL);
        }
        $clientHost ??= $srv['_caldavs._tcp'][0] ?? $srv['_imaps._tcp'][0] ?? null;

        $this->thunderbird($address, $domain, $mx, $srv);
        $this->outlook($address, $domain);
        foreach (['caldav' => '_caldavs._tcp', 'carddav' => '_carddavs._tcp'] as $service => $label) {
            $this->davClients($service, $domain, $label, $srv[$label]);
        }
        if ($clientHost !== null) {
            foreach (['caldav', 'carddav'] as $service) {
                $this->wellKnown('Mail host', $service, $clientHost, true);
            }
            $this->davRoot($clientHost);
        } else {
            $this->add('Mail host', 'calendars and contacts', '(unknown host)', self::SKIP, 'No SRV record names the mail host and none was given (--client-host).');
        }
        if ($profileLink !== null) {
            $this->profile($profileLink);
        } else {
            $this->add('iPhone, iPad, Mac', 'set-up profile', '(no link)', self::SKIP, 'Give a one-time link from the mailbox\'s set-up page (--profile-link) to try the download; it is spent.');
        }
        return $this->steps;
    }

    /**
     * @param list<string> $mx
     * @param array<string, array{0: ?string, 1: ?int}> $srv
     */
    private function thunderbird(string $address, string $domain, array $mx, array $srv): void
    {
        $q = '?emailaddress=' . rawurlencode($address);
        $found = $this->autoconfig("https://autoconfig.$domain/mail/config-v1.1.xml$q", 'autoconfig.<domain>')
            || $this->autoconfig("https://$domain/.well-known/autoconfig/mail/config-v1.1.xml", '/.well-known on the domain');
        foreach ($mx as $record) {
            $host = (string) preg_replace('/^\d+\s+/', '', $record);
            $parts = explode('.', $host);
            if ($found || count($parts) < 2) {
                break;
            }
            $mxDomain = implode('.', array_slice($parts, -2));
            $found = $this->autoconfig("https://autoconfig.$mxDomain/mail/config-v1.1.xml$q", 'autoconfig.<MX domain>');
        }
        if (!$found) {
            $this->add('Thunderbird', 'mail settings', $domain, self::FAIL, 'No autoconfig answer: Thunderbird then guesses host names and asks the person to type the servers.');
        }
        foreach (['_carddavs._tcp' => 'address books', '_caldavs._tcp' => 'calendars'] as $label => $what) {
            [$target] = $srv[$label];
            if ($target === null) {
                $this->add('Thunderbird', $what, "$label.$domain", self::FAIL, "No SRV record: Thunderbird finds no $what for the account (it tries https://$domain/.well-known only).");
            } elseif (self::site($target) !== self::site($domain)) {
                $this->add('Thunderbird', $what, $target, self::WARN, "Found through the SRV record. The server is on another site than $domain, so Thunderbird asks for the password once more, naming $target.");
            } else {
                $this->add('Thunderbird', $what, $target, self::OK, 'Found through the SRV record; the password of the mail account is used.');
            }
        }
    }

    private function autoconfig(string $url, string $where): bool
    {
        $r = ($this->http)('GET', $url, [], '');
        if ($r === null) {
            $this->add('Thunderbird', "autoconfig ($where)", $url, self::FAIL, 'No answer (DNS, TLS or connection).');
            return false;
        }
        if ($r['status'] !== 200) {
            $this->add('Thunderbird', "autoconfig ($where)", $url, self::FAIL, "HTTP {$r['status']}.");
            return false;
        }
        $xml = @simplexml_load_string($r['body'], 'SimpleXMLElement', LIBXML_NONET);
        if ($xml === false || $xml->getName() !== 'clientConfig' || !isset($xml->emailProvider->incomingServer)) {
            $this->add('Thunderbird', "autoconfig ($where)", $url, self::FAIL, 'The answer is not a clientConfig with an incoming server.');
            return false;
        }
        $in = $xml->emailProvider->incomingServer;
        $out = $xml->emailProvider->outgoingServer;
        $detail = sprintf('IMAP %s:%s %s, SMTP %s:%s %s.', $in->hostname, $in->port, $in->socketType, $out->hostname, $out->port, $out->socketType);
        $dav = [];
        foreach (['calendar' => 'calendar', 'addressbook' => 'address book'] as $element => $label) {
            if (isset($xml->{$element})) {
                $dav[] = $label;
            }
        }
        if ($dav !== []) {
            $detail .= ' Carries ' . implode(' and ', $dav) . ' entries (draft-ietf-mailmaint-autoconfig); Thunderbird itself does not read them.';
        }
        $this->add('Thunderbird', "autoconfig ($where)", $url, self::OK, $detail);
        return true;
    }

    private function outlook(string $address, string $domain): void
    {
        $json = null;
        foreach (["https://autodiscover.$domain", "https://$domain"] as $base) {
            $url = $base . '/autodiscover/autodiscover.json/v1.0/' . rawurlencode($address) . '?Protocol=AutodiscoverV1';
            $r = ($this->http)('GET', $url, [], '');
            $data = $r === null ? null : json_decode($r['body'], true);
            if ($r !== null && $r['status'] === 200 && is_array($data) && is_string($data['Url'] ?? null)) {
                $json = (string) $data['Url'];
                $this->add('Outlook', 'Autodiscover JSON', $url, self::OK, "Points at $json.");
                break;
            }
            $this->add('Outlook', 'Autodiscover JSON', $url, self::WARN, $r === null ? 'No answer.' : "HTTP {$r['status']}: Outlook goes on to the POX form.");
        }
        $body = '<?xml version="1.0" encoding="utf-8"?><Autodiscover xmlns="' . ClientSetup::AUTODISCOVER_REQUEST . '"><Request>'
            . '<EMailAddress>' . htmlspecialchars($address, ENT_XML1) . '</EMailAddress><AcceptableResponseSchema>' . ClientSetup::AUTODISCOVER_OUTLOOK . '</AcceptableResponseSchema></Request></Autodiscover>';
        $urls = array_values(array_unique(array_filter([$json, "https://autodiscover.$domain/autodiscover/autodiscover.xml", "https://$domain/autodiscover/autodiscover.xml"])));
        foreach ($urls as $url) {
            $r = ($this->http)('POST', $url, ['content-type' => 'text/xml'], $body);
            if ($r !== null && $r['status'] === 200 && str_contains($r['body'], '<Type>IMAP</Type>')) {
                preg_match('#<Type>IMAP</Type>\s*<Server>([^<]*)</Server>\s*<Port>(\d+)</Port>#', $r['body'], $m);
                $this->add('Outlook', 'Autodiscover (POX)', $url, self::OK, 'IMAP ' . ($m[1] ?? '?') . ':' . ($m[2] ?? '?') . ' and SMTP, the address as the login.');
                return;
            }
            $this->add('Outlook', 'Autodiscover (POX)', $url, self::WARN, $r === null ? 'No answer.' : "HTTP {$r['status']}.");
        }
        $this->add('Outlook', 'mail settings', $domain, self::FAIL, 'No Autodiscover answer: Outlook asks the person to type the servers.');
    }

    /** @param array{0: ?string, 1: ?int} $srv */
    private function davClients(string $service, string $domain, string $label, array $srv): void
    {
        $what = $service === 'caldav' ? 'calendars' : 'contacts';
        [$target, $port] = $srv;
        $path = null;
        if ($target !== null) {
            try {
                foreach ($this->dns->lookup("$label.$domain", 'TXT') as $txt) {
                    if (preg_match('/^path=(\S+)$/', trim($txt), $m) === 1) {
                        $path = $m[1];
                        break;
                    }
                }
            } catch (DnsLookupFailed) {
            }
            $this->add('DNS', ($service === 'caldav' ? 'CalDAV' : 'CardDAV') . ' TXT path', "$label.$domain", $path === MailDomainRecords::DAV_PATH ? self::OK : self::WARN,
                $path === null ? 'No path: clients go to /.well-known on the target first.' : "path=$path.");
        }
        $onDomain = $this->wellKnown('iPhone, iPad, Mac; DAVx5', $service, $domain, false);
        if ($target === null) {
            $this->add('iPhone, iPad, Mac; DAVx5', $what . ' from the address', $domain, $onDomain ? self::OK : self::FAIL,
                $onDomain ? "Found through https://$domain/.well-known/$service." : "No SRV record and no redirect on the domain: a typed account finds no $what (the set-up profile still works).");
            return;
        }
        $this->add('iPhone, iPad, Mac; DAVx5', $what . ' from the address', "$target:$port", self::OK,
            'Found through the SRV record' . ($path !== null ? " and its path $path" : '') . ($onDomain ? '' : "; https://$domain/.well-known/$service does not redirect, which these clients do not need") . '.');
    }

    /** /.well-known/<service> on a host: a redirect to the DAV root. On the mail host it must be there. */
    private function wellKnown(string $client, string $service, string $host, bool $required): bool
    {
        $url = "https://$host/.well-known/$service";
        $r = ($this->http)('PROPFIND', $url, ['depth' => '0'], '');
        $location = $r['headers']['location'] ?? '';
        $ok = $r !== null && in_array($r['status'], [301, 302, 307, 308], true) && $location !== '';
        if ($ok) {
            $this->add($client, "/.well-known/$service", $url, self::OK, "Redirects to $location.");
        } else {
            $this->add($client, "/.well-known/$service", $url, $required ? self::FAIL : self::WARN, $r === null ? 'No answer.' : "HTTP {$r['status']}, no redirect.");
        }
        return $ok;
    }

    private function davRoot(string $host): void
    {
        $url = "https://$host" . MailDomainRecords::DAV_PATH;
        $r = ($this->http)('PROPFIND', $url, ['depth' => '0'], '');
        $basic = str_contains(strtolower($r['headers']['www-authenticate'] ?? ''), 'basic');
        $this->add('Mail host', 'DAV root asks for a login', $url, $r !== null && $r['status'] === 401 && $basic ? self::OK : self::FAIL,
            $r === null ? 'No answer.' : "HTTP {$r['status']}" . ($basic ? ' with Basic' : ', no Basic login offered') . '.');
    }

    private function profile(string $link): void
    {
        $page = ($this->http)('GET', $link, [], '');
        if ($page === null || $page['status'] !== 200 || !str_contains($page['body'], 'data-download')) {
            $this->add('iPhone, iPad, Mac', 'set-up profile page', $link, self::FAIL, $page === null ? 'No answer.' : "HTTP {$page['status']}: used, expired or wrong.");
            return;
        }
        $this->add('iPhone, iPad, Mac', 'set-up profile page', $link, self::OK, 'Says what it sets up; opening it spends nothing.');
        $r = ($this->http)('GET', rtrim($link, '/') . '/download', [], '');
        if ($r === null || $r['status'] !== 200 || ($r['headers']['content-type'] ?? '') !== 'application/x-apple-aspen-config') {
            $this->add('iPhone, iPad, Mac', 'set-up profile', $link, self::FAIL, $r === null ? 'No answer.' : "HTTP {$r['status']}, " . ($r['headers']['content-type'] ?? 'no type') . '.');
            return;
        }
        $signed = ($r['headers']['x-mailkern-profile-signed'] ?? '') === 'yes';
        $xml = $signed ? self::signedContent($r['body']) : $r['body'];
        $payloads = [];
        if ($xml !== null && preg_match_all('#<key>PayloadType</key>\s*<string>(com\.apple\.[a-z.]+)</string>#', $xml, $m) > 0) {
            $payloads = $m[1];
        }
        $this->add('iPhone, iPad, Mac', 'set-up profile', $link, $payloads === [] ? self::FAIL : ($signed ? self::OK : self::WARN),
            ($signed ? 'Signed' : 'Not signed: the device shows "Not Verified"') . '; holds ' . ($payloads === [] ? 'no account' : implode(', ', $payloads)) . '. Its app password is now made: revoke it if this was only a test.');
        $again = ($this->http)('GET', rtrim($link, '/') . '/download', [], '');
        $this->add('iPhone, iPad, Mac', 'the link works once', $link, $again !== null && $again['status'] === 410 ? self::OK : self::FAIL, $again === null ? 'No answer.' : "A second download: HTTP {$again['status']}.");
    }

    /** The profile inside a signed one (CMS SignedData in DER), checked by OpenSSL; null when it does not verify. */
    public static function signedContent(string $der): ?string
    {
        $dir = sys_get_temp_dir();
        $in = tempnam($dir, 'mkp');
        $out = tempnam($dir, 'mkp');
        $signer = tempnam($dir, 'mkp');
        if ($in === false || $out === false || $signer === false) {
            return null;
        }
        try {
            file_put_contents($in, $der);
            // NOVERIFY: the signature and content are checked here; whether the chain is trusted is the device's call.
            $ok = openssl_cms_verify($in, OPENSSL_CMS_NOVERIFY | OPENSSL_CMS_BINARY, $signer, [], null, $out, null, null, OPENSSL_ENCODING_DER);
            return $ok === true ? (string) file_get_contents($out) : null;
        } finally {
            @unlink($in);
            @unlink($out);
            @unlink($signer);
        }
    }

    /** @return list<string> */
    private function dnsStep(string $client, string $step, string $name, string $type, string $missing): array
    {
        try {
            $values = $this->dns->lookup($name, $type);
        } catch (DnsLookupFailed $e) {
            $this->add($client, $step, $name, self::FAIL, 'No answer: ' . $e->getMessage());
            return [];
        }
        $this->add($client, $step, $name, $values === [] ? self::FAIL : self::OK, $values === [] ? "None: $missing." : implode(', ', $values));
        return $values;
    }

    /** @return array{0: ?string, 1: ?int} the target and port of the first usable SRV record */
    private function srvStep(string $step, string $name, string $missingStatus): array
    {
        try {
            $values = $this->dns->lookup($name, 'SRV');
        } catch (DnsLookupFailed $e) {
            $this->add('DNS', $step, $name, self::FAIL, 'No answer: ' . $e->getMessage());
            return [null, null];
        }
        $best = null;
        foreach ($values as $v) {
            if (preg_match('/^(\d+) (\d+) (\d+) (\S+)$/', $v, $m) === 1 && $m[4] !== '.' && ($best === null || (int) $m[1] < $best[0])) {
                $best = [(int) $m[1], (int) $m[3], rtrim(strtolower($m[4]), '.')];
            }
        }
        if ($best === null) {
            $this->add('DNS', $step, $name, $missingStatus, $values === [] ? 'None.' : 'Says the service is not offered.');
            return [null, null];
        }
        $this->add('DNS', $step, $name, self::OK, "{$best[2]}:{$best[1]}");
        return [$best[2], $best[1]];
    }

    /** The registrable part of a host, approximately (the last two labels): what Thunderbird calls the site. */
    private static function site(string $host): string
    {
        return implode('.', array_slice(explode('.', strtolower($host)), -2));
    }

    private function add(string $client, string $step, string $target, string $status, string $detail): void
    {
        $this->steps[] = ['client' => $client, 'step' => $step, 'target' => $target, 'status' => $status, 'detail' => $detail];
    }
}
