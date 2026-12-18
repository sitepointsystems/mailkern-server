<?php

declare(strict_types=1);

namespace Mailkern\MailServer\DomainConnect;

use Mailkern\MailServer\MailDomain;
use Mailkern\MailServer\MailDomainRecords;

/**
 * "Connect your DNS" (work item #602): instead of copying records by hand, the user is sent to their DNS provider's
 * own page, which signs them in, shows the records and adds them once they confirm, the way Microsoft 365 sets up a
 * domain. That is the synchronous flow of the Domain Connect protocol, the only one Cloudflare supports. Mailkern holds
 * no credential for the zone at any point: the provider asks the user.
 *
 * The plan for a domain, from its last check:
 *
 * - **Only what is missing** is asked for, by the template's groups: mx (when the platform names its MX host and the
 *   domain takes mail), spf (merged into an existing SPF record by the provider, never a second one), dkim (the
 *   domain's current pair), dmarc (only when the domain has no DMARC record at all: Cloudflare ignores the template's
 *   conflict matching, so a second record would be added beside a wrong one, and two DMARC records count as none)
 *   and srv (when the platform names its client host). What cannot be fixed this way is listed as by hand.
 * - **An existing MX** that points elsewhere is replaced only after the user sees it on the provider's confirmation
 *   page: MX records conflict with each other in the protocol, and the provider shows the conflict.
 * - **The apply URL** carries the zone, the host below it, the groups and their variables, sorted, then the key id and
 *   the signature last (Cloudflare requires the signature last). It returns to the domain's page when the platform's
 *   address is known; no `state` is sent, since Cloudflare ignores it, and the return only runs a check.
 *
 * Off (not_configured) until the owner sets the signing key, DOMAIN_CONNECT_PRIVATE_KEY.
 */
final class DomainConnect
{
    public const string SPF_NOTE = 'Merged into the domain\'s SPF record when it has one, so it never gets a second; this is the record when it has none.';

    public function __construct(
        private readonly ?DomainConnectSigner $signer,
        private readonly DomainConnectTemplate $template,
        private readonly DomainConnectDiscovery $discovery,
        private readonly ?string $mxHost,
        private readonly ?string $clientHost,
        private readonly ?string $appBase,
    ) {
    }

    public function enabled(): bool
    {
        return $this->signer !== null;
    }

    /**
     * The groups to apply and the variables they need, from the domain's records as the API shows them.
     *
     * @param list<array<string, mixed>> $dkim
     * @param list<array<string, mixed>> $records
     * @return array{groups: list<string>, variables: array<string, string>, by_hand: list<array{purpose: string, reason: string}>}
     */
    public function needs(MailDomain $domain, array $dkim, array $records): array
    {
        $by = array_column($records, null, 'purpose');
        $groups = [];
        $variables = [];
        $byHand = [];
        if (isset($by['mx']) && $by['mx']['status'] !== 'found' && $this->mxHost !== null) {
            if ($domain->inboundEnabled) {
                $groups[] = 'mx';
                $variables['mxhost'] = $this->mxHost;
            } else {
                $byHand[] = ['purpose' => 'mx', 'reason' => 'Inbound mail is off for this domain, so its MX record is left as it is. Turn inbound mail on first if the domain should receive mail here.'];
            }
        }
        if (isset($by['spf']) && $by['spf']['status'] !== 'found') {
            $groups[] = 'spf';
        }
        $current = [];
        foreach ($dkim as $key) {
            if (($key['retire_after'] ?? null) === null && !isset($current[$key['algorithm']])) {
                $current[$key['algorithm']] = $key;
            }
        }
        if (isset($current['rsa-sha256'], $current['ed25519-sha256'])
            && ($current['rsa-sha256']['status'] !== 'found' || $current['ed25519-sha256']['status'] !== 'found')) {
            $groups[] = 'dkim';
            $variables['dkimrsa'] = (string) $current['rsa-sha256']['selector'];
            $variables['dkimrsakey'] = self::publicKey((string) $current['rsa-sha256']['value']);
            $variables['dkimed'] = (string) $current['ed25519-sha256']['selector'];
            $variables['dkimedkey'] = self::publicKey((string) $current['ed25519-sha256']['value']);
        }
        $dmarc = $by['dmarc']['status'] ?? 'found';
        if ($dmarc === 'missing') {
            $groups[] = 'dmarc';
        } elseif ($dmarc === 'mismatch') {
            $byHand[] = ['purpose' => 'dmarc', 'reason' => 'The domain has a DMARC record that needs fixing by hand: ' . ($by['dmarc']['note'] ?? 'it differs.') . ' A provider would add a second record beside it, and two DMARC records count as none.'];
        } elseif ($dmarc === 'pending') {
            $byHand[] = ['purpose' => 'dmarc', 'reason' => 'DNS did not answer for the DMARC record, so Mailkern cannot tell whether one exists. Check again, then connect.'];
        }
        if ($this->clientHost !== null) {
            foreach ($records as $record) {
                if (array_key_exists((string) $record['purpose'], MailDomainRecords::SRV) && $record['status'] !== 'found') {
                    $groups[] = 'srv';
                    $variables['clienthost'] = $this->clientHost;
                    break;
                }
            }
            // #728: the calendar and contacts records are not in the published template (its srv group is the mail
            // SRV records only), so a provider cannot add them: they are listed to add by hand.
            foreach ($records as $record) {
                if (in_array((string) $record['purpose'], ['srv_caldavs', 'txt_caldavs', 'srv_carddavs', 'txt_carddavs'], true) && $record['status'] !== 'found') {
                    $byHand[] = ['purpose' => 'dav', 'reason' => 'The calendar and contacts records (_caldavs._tcp and _carddavs._tcp) are not in the Domain Connect template yet: add them by hand from the list. They are optional.'];
                    break;
                }
            }
        }
        return ['groups' => $groups, 'variables' => $variables, 'by_hand' => $byHand];
    }

    /**
     * The plan for a domain, as mail_domains.dns_connect answers it.
     *
     * @param list<array<string, mixed>> $dkim
     * @param list<array<string, mixed>> $records
     * @return array<string, mixed>
     */
    public function plan(MailDomain $domain, string $tenantPublicId, array $dkim, array $records): array
    {
        $needs = $this->needs($domain, $dkim, $records);
        try {
            if ($this->signer === null) {
                throw new DomainConnectUnavailable('not_configured', 'Connecting a DNS provider is not set up on this Mailkern: add the records by hand as listed below.');
            }
            if ($needs['groups'] === []) {
                throw new DomainConnectUnavailable('nothing_to_apply', $needs['by_hand'] === []
                    ? 'Every record is in place already: there is nothing to add.'
                    : 'Nothing is left that your DNS provider can add for you: the records below need a change by hand.');
            }
            $provider = $this->discovery->discover($domain->domain);
            $this->discovery->requireTemplate($provider);
        } catch (DomainConnectUnavailable $e) {
            return self::answer('unavailable', $e->reason, $e->getMessage(), $e->provider, null, null, [], [], $needs['by_hand']);
        }
        $returnsTo = $this->appBase === null ? null
            : $this->appBase . '/tenants/' . rawurlencode($tenantPublicId) . '/mail-domains/' . rawurlencode($domain->publicId) . '/dns-connect/done';
        $url = $this->applyUrl((string) $provider->urlSyncUx, $provider->zone, $provider->host, $needs['groups'], $needs['variables'], $returnsTo);
        $rendered = $this->template->render($provider->zone, $provider->host, $needs['groups'], $needs['variables']);
        $shown = array_map(static fn (array $r): array => $r + ['note' => $r['group'] === 'spf' ? self::SPF_NOTE : null], $rendered);
        $detail = "$provider->name shows these records and adds them once you confirm there. "
            . (in_array('mx', $needs['groups'], true) ? 'If the domain receives mail elsewhere today, its MX records are replaced only when you confirm. ' : '')
            . ($returnsTo === null ? 'Come back to this page afterwards and check.' : 'It sends you back here, and Mailkern checks the records.');
        return self::answer('ready', null, $detail, $provider, $url, $returnsTo, $needs['groups'], $shown, $needs['by_hand']);
    }

    /**
     * The signed apply URL (Domain Connect 2.3, "Apply Template URL" and "Digitally Sign Requests").
     *
     * @param list<string> $groups
     * @param array<string, string> $variables
     */
    public function applyUrl(string $urlSyncUx, string $zone, string $host, array $groups, array $variables, ?string $redirectUri): string
    {
        if ($this->signer === null) {
            throw new \LogicException('Domain Connect has no signing key.');
        }
        return self::signedUrl($this->signer, $urlSyncUx, $zone, $host, $groups, $variables, $redirectUri);
    }

    /**
     * @param list<string> $groups
     * @param array<string, string> $variables
     */
    public static function signedUrl(DomainConnectSigner $signer, string $urlSyncUx, string $zone, string $host, array $groups, array $variables, ?string $redirectUri): string
    {
        $params = $variables + ['domain' => $zone, 'groupId' => implode(',', $groups)];
        if ($host !== '') {
            $params['host'] = $host;
        }
        if ($redirectUri !== null) {
            $params['redirect_uri'] = $redirectUri;
        }
        ksort($params, SORT_STRING);
        $query = implode('&', array_map(static fn (string $k, string $v): string => rawurlencode($k) . '=' . rawurlencode($v), array_keys($params), $params));
        return rtrim($urlSyncUx, '/') . '/v2/domainTemplates/providers/' . rawurlencode(DomainConnectTemplate::PROVIDER_ID)
            . '/services/' . rawurlencode(DomainConnectTemplate::SERVICE_ID) . '/apply?' . $query
            . '&key=' . rawurlencode($signer->keyId) . '&sig=' . rawurlencode($signer->sign($query));
    }

    /** The p= value of a DKIM record: the base64 public key the template's %dkim…key% stands for. */
    private static function publicKey(string $record): string
    {
        return preg_match('/(?:^|;)\s*p=([A-Za-z0-9+\/=]+)\s*(;|$)/', $record, $m) === 1 ? $m[1] : '';
    }

    /**
     * @param list<string> $groups
     * @param list<array<string, mixed>> $records
     * @param list<array{purpose: string, reason: string}> $byHand
     * @return array<string, mixed>
     */
    private static function answer(string $status, ?string $reason, string $detail, ?DnsProvider $provider, ?string $url, ?string $returnsTo, array $groups, array $records, array $byHand): array
    {
        return [
            'status' => $status,
            'reason' => $reason,
            'detail' => $detail,
            'provider' => $provider === null ? null : ['id' => $provider->id, 'name' => $provider->name],
            'zone' => $provider?->zone,
            'host' => $provider?->host,
            'apply_url' => $url,
            'returns_to' => $returnsTo,
            'groups' => $groups,
            'records' => $records,
            'by_hand' => $byHand,
        ];
    }
}
