<?php

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\Domains\Dns\DnsLookupFailed;
use Mailkern\Domains\Dns\DnsResolver;

/**
 * DNS as tests see it: no lookup leaves the process. A name has the records a test published for it
 * (publish), an unanswered lookup is one a test made fail (fail), and anything else has no records. Every
 * lookup is recorded.
 *
 * Scripted (the browser proof): names containing "published" also answer with what a sending domain needs
 * (the DKIM CNAMEs, the MAIL FROM MX in eu-west-1 and SPF, DMARC), so a domain called
 * mailkern-proof-…-published.example becomes verified without a real DNS zone; and names under
 * mailkern-proof.example have an A record, so a webhook endpoint there passes the SSRF guard.
 */
final class FakeDnsResolver implements DnsResolver
{
    /** @var array<string, list<string>> "TYPE name" => values */
    private array $records = [];
    /** @var array<string, true> */
    private array $failing = [];
    /** @var list<string> "TYPE name" of every lookup */
    public array $lookups = [];

    public function __construct(private readonly bool $scripted = false)
    {
    }

    public static function scripted(): self
    {
        return new self(true);
    }

    /** @param list<string> $values normalized as DnsResolver returns them */
    public function publish(string $name, string $type, array $values): self
    {
        $this->records[$type . ' ' . strtolower($name)] = $values;
        unset($this->failing[$type . ' ' . strtolower($name)]);
        return $this;
    }

    public function remove(string $name, string $type): self
    {
        unset($this->records[$type . ' ' . strtolower($name)]);
        return $this;
    }

    public function fail(string $name, string $type): self
    {
        $this->failing[$type . ' ' . strtolower($name)] = true;
        return $this;
    }

    /**
     * Publish every record a domain needs, as Mailkern would generate them (the DKIM tokens are the SES
     * fake's), optionally without some purposes.
     *
     * @param list<string>|null $tokens null for RecordingSesClient::dkimTokens($domain)
     */
    public function publishDomain(string $domain, ?array $tokens = null, ?string $mailFrom = null, string $region = 'eu-west-1'): self
    {
        foreach ($tokens ?? RecordingSesClient::dkimTokens($domain) as $token) {
            $this->publish("$token._domainkey.$domain", 'CNAME', ["$token.dkim.amazonses.com"]);
        }
        $mailFrom ??= "mail.$domain";
        $this->publish($mailFrom, 'MX', ["10 feedback-smtp.$region.amazonses.com"]);
        $this->publish($mailFrom, 'TXT', ['v=spf1 include:amazonses.com ~all']);
        $this->publish("_dmarc.$domain", 'TXT', ['v=DMARC1; p=none; rua=mailto:dmarc@' . $domain]);
        return $this;
    }

    public function lookup(string $name, string $type): array
    {
        $key = $type . ' ' . strtolower($name);
        $this->lookups[] = $key;
        if (isset($this->failing[$key])) {
            throw new DnsLookupFailed("The DNS lookup of $type $name got no answer.");
        }
        if (isset($this->records[$key])) {
            return $this->records[$key];
        }
        if ($this->scripted && $type === 'A' && str_ends_with(strtolower($name), '.mailkern-proof.example')) {
            // A webhook endpoint of the proof: a public address (TEST-NET-3) that the fake webhook client answers for.
            return ['203.0.113.10'];
        }
        if ($this->scripted && str_contains($name, 'published')) {
            return $this->scriptedAnswer(strtolower($name), $type);
        }
        return [];
    }

    /** @return list<string> */
    private function scriptedAnswer(string $name, string $type): array
    {
        if ($type === 'CNAME' && preg_match('/^([a-z0-9]+)\._domainkey\.(.+)$/', $name, $m) === 1 && in_array($m[1], RecordingSesClient::dkimTokens($m[2]), true)) {
            return [$m[1] . '.dkim.amazonses.com'];
        }
        if (str_starts_with($name, '_dmarc.')) {
            return $type === 'TXT' ? ['v=DMARC1; p=none; rua=mailto:dmarc@' . substr($name, 7)] : [];
        }
        if (str_starts_with($name, 'mail.')) {
            return match ($type) {
                'MX' => ['10 feedback-smtp.eu-west-1.amazonses.com'],
                'TXT' => ['v=spf1 include:amazonses.com ~all'],
                default => [],
            };
        }
        return [];
    }
}
