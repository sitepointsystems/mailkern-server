<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Failure;
use Mailkern\MailServer\Linked\LinkedAccountPresets;
use Mailkern\Shared\RateLimit\RateLimiter;

/**
 * The one policy for every call that makes the mail server connect, from this installation's own address, to a host
 * and a port a tenant's owner typed (work item #1054): the IMAP import's check (mailbox_imports.create with source
 * imap), and the linked account's check, create, update of its connection and check_saved. Without it such a call is
 * a port scanner and an oracle for what is open, at the cost of the installation's reputation.
 *
 * - The limit: at most PER_TENANT checks an hour for a tenant and PER_INSTALLATION for the whole installation (fixed
 *   windows of an hour, in Redis), each request that connects counting once; over it, 429 probe_limit with
 *   Retry-After. A request whose every server is a preset's (imap.gmail.com:993 and the like, LinkedAccountPresets)
 *   is not counted: those hosts are fixed and probe nothing. When Redis cannot be asked the check is refused (503),
 *   not let through.
 * - What works is given back (#2221): a check is counted before the connection is made, and one whose every server took
 *   the login gives its own count back afterwards (OutboundTry), so a person who links many accounts in a row is not
 *   locked out. Failed ones stay counted, and a success takes no failure away. So that nobody uses the server for
 *   endless connections, every counted check for one mailbox, worked or not, also counts towards PER_MAILBOX_IN_ALL an
 *   hour, and that count is not given back.
 * - The ports: 993 for IMAP and 465 or 587 for SMTP need nothing. Any other port is taken only when its server
 *   object says allow_any_port: true, so a scripted scan has to ask for it; a person on a self-hosted server with an
 *   unusual port says so once.
 * - Per mailbox (#1060): a call a mailbox makes itself over JMAP (LinkedAccount/check and /set, which every login of
 *   the mailbox reaches) is counted for that mailbox too, at most PER_MAILBOX an hour, before the tenant's and the
 *   installation's. That count takes a preset's servers too: a login to Gmail with a password a person guesses is still
 *   a login this installation makes.
 * - The answer on another port: every way a check can fail there (not reached, no TLS, a certificate for another
 *   name, a login refused) is the one reason check_failed, in the answer and in the audit, so the check does not tell
 *   what is open. Only address_refused stays apart: it is decided on the host's address before anything is dialled,
 *   and says nothing about the port.
 * - Mailkern as a provider (#1840): servers found from the address's domain (LinkedServersLookup) are the domain
 *   owner's to name, so they count as typed ones do, and another port among them is told as check_failed. This
 *   installation's own servers are counted too (a guessed password is still a guess), but nobody typed them: their
 *   failures are told as they are, whatever the port.
 */
final class OutboundProbes
{
    public const int PER_TENANT = 20;
    public const int PER_INSTALLATION = 100;
    public const int PER_MAILBOX = 10;
    /** The ceiling: every counted check for one mailbox, those that worked included (#2221). */
    public const int PER_MAILBOX_IN_ALL = 60;
    public const int WINDOW_SECONDS = 3600;

    public const string IMAP = 'imap';
    public const string SMTP = 'smtp';
    /** The ports that need nothing, by protocol. */
    public const array USUAL_PORTS = [self::IMAP => [993], self::SMTP => [465, 587]];

    /** The field of a server object that takes another port. */
    public const string ANY_PORT = 'allow_any_port';
    /** The one reason a check on another port fails with. */
    public const string CHECK_FAILED = 'check_failed';
    /** The reason that is told on every port: the host's address, refused before anything is dialled. */
    public const string ADDRESS_REFUSED = 'address_refused';

    public function __construct(
        private readonly RateLimiter $limiter,
        private readonly int $perTenant = self::PER_TENANT,
        private readonly int $perInstallation = self::PER_INSTALLATION,
        private readonly int $perMailbox = self::PER_MAILBOX,
        private readonly int $perMailboxInAll = self::PER_MAILBOX_IN_ALL,
    ) {
    }

    /**
     * Count one check for the tenant and the installation before the mail server is asked to connect to $servers;
     * 429 probe_limit with Retry-After when either is used up (the tenant's is asked first, so a tenant over its own
     * limit spends nothing of the installation's). The caller tells the answer when the check worked
     * (OutboundTry::succeeded), and only then is it given back.
     *
     * $mailboxId is the mailbox the check is for, whose ceiling it counts towards. With $own (the mailbox's own call
     * over JMAP, #1060) the mailbox's limit is asked before the others, and it counts a preset's servers too.
     *
     * @param list<array{protocol: string, host: string, port: int}> $servers
     */
    public function admit(int $tenantId, array $servers, ?int $mailboxId = null, bool $own = false): OutboundTry
    {
        $fixed = $servers !== [] && array_all($servers, static fn (array $s): bool => self::fixed($s['protocol'], $s['host'], $s['port']));
        return $this->count('probe', $tenantId, $fixed, $mailboxId, $own);
    }

    /**
     * Count one lookup of an address's servers on the network (LinkedServersLookup, #1840), made by a mailbox before a
     * password is typed: in windows of its own with the same limits and ceiling, so looking servers up spends none of
     * the tries to sign in. One that finds servers is given back, as a check that worked is. A lookup that is part of a
     * create, an update or a check is counted with it, by admit.
     */
    public function admitLookup(int $tenantId, int $mailboxId): OutboundTry
    {
        return $this->count('lookup', $tenantId, false, $mailboxId, true);
    }

    private function count(string $what, int $tenantId, bool $fixed, ?int $mailboxId, bool $own): OutboundTry
    {
        $now = time();
        if ($fixed && !$own) {
            return new OutboundTry($this->limiter, [], $now);
        }
        $presets = ' A preset\'s servers are not counted.';
        $limits = [];
        if ($own && $mailboxId !== null) {
            $limits["$what:mailbox:$mailboxId"] = [$this->perMailbox, "This mailbox has checked as many mail servers this hour as it may ($this->perMailbox)", ''];
        }
        if (!$fixed) {
            $limits["$what:tenant:$tenantId"] = [$this->perTenant, "This tenant has checked as many mail servers this hour as it may ($this->perTenant)", $presets];
            $limits["$what:installation"] = [$this->perInstallation, 'This installation has checked as many mail servers this hour as it may', $presets];
        }
        $givenBack = array_keys($limits);
        if ($mailboxId !== null) {
            $limits["$what:mailbox-in-all:$mailboxId"] = [$this->perMailboxInAll, "This mailbox has checked as many mail servers this hour as it may, those that worked included ($this->perMailboxInAll)", ''];
        }
        $counted = [];
        try {
            foreach ($limits as $key => [$limit, $message, $more]) {
                [$ok, , $reset] = $this->limiter->hit($key, $limit, self::WINDOW_SECONDS, $now);
                $counted[] = $key;
                if (!$ok) {
                    throw Failure::tooManyRequests("$message: try again in " . self::wait($reset) . ".$more", $reset, 'probe_limit');
                }
            }
        } catch (Failure $f) {
            // Nothing is dialled, so nothing is spent. Left counted, the refused ones of many tries at once would still
            // hold the limit after the others had worked and were given back.
            (new OutboundTry($this->limiter, $counted, $now))->succeeded();
            throw $f;
        } catch (\Throwable) {
            throw Failure::unavailable('probe_limit_unavailable', 'The mail server cannot be asked to check a server now (its limit cannot be read). Try again in a minute.');
        }
        return new OutboundTry($this->limiter, $givenBack, $now);
    }

    /** Whether $port needs nothing for $protocol (993 for IMAP, 465 or 587 for SMTP). */
    public static function usualPort(string $protocol, int $port): bool
    {
        return in_array($port, self::USUAL_PORTS[$protocol] ?? [], true);
    }

    /** Whether the server is a preset's own: a fixed host and port, not counted. */
    public static function fixed(string $protocol, string $host, int $port): bool
    {
        foreach (LinkedAccountPresets::ALL as $preset) {
            $server = $preset[$protocol] ?? null;
            if ($server !== null && $server['host'] === strtolower($host) && $server['port'] === $port) {
                return true;
            }
        }
        return false;
    }

    /**
     * The outcome as it is told: on a usual port, as it is; on another, any failure but address_refused is
     * check_failed. $ok names the caller's own outcome for a check that worked.
     */
    public static function told(string $protocol, int $port, string $outcome, string $ok = 'ok'): string
    {
        if ($outcome === $ok || $outcome === self::ADDRESS_REFUSED || self::usualPort($protocol, $port)) {
            return $outcome;
        }
        return self::CHECK_FAILED;
    }

    /** The error for a port that is not a usual one and was not asked for. */
    public static function portMessage(string $protocol, int $port): string
    {
        $usual = implode(' or ', self::USUAL_PORTS[$protocol] ?? []);
        $label = strtoupper($protocol);
        return "Port $port is not the usual port for $label over TLS ($usual). If the server really listens there, send "
            . self::ANY_PORT . ': true with it; a check on another port then says only whether it worked, not why it did not.';
    }

    private static function wait(int $seconds): string
    {
        $minutes = intdiv($seconds + 59, 60);
        return $minutes <= 1 ? 'a minute' : "$minutes minutes";
    }
}
