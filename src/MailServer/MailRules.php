<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Fields;
use Mailkern\Retention\LitigationHold;
use Mailkern\Users\PasswordRule;

/**
 * Validation of mail domain and mailbox input (docs/MAILSERVER.md section 1):
 *
 * - domain (create only, fixed afterwards): a lower-case host name of at least two labels (MailDirectory::validDomain).
 * - inbound_enabled: whether mk-mail accepts mail for the domain; off, its mailboxes still log in.
 * - catch_all_mailbox_id (#1704): the public id of the mailbox that takes mail to unknown addresses in the domain, or
 *   null for none. The service checks that it is a live mailbox of the tenant.
 * - address (create only, fixed afterwards): local@domain, a dot-atom local part of at most 64 characters, in one of
 *   the tenant's live mail domains (the service checks that), 254 characters in all.
 * - password: 12 to 1024 bytes, write-only; stored as an Argon2id hash.
 * - quota: {bytes, messages}; each null or 0 for no limit, at most 1 TiB and ten million messages.
 * - protocols: the protocols the mailbox may log in with, a list without repeats.
 * - state: active or paused (a paused mailbox cannot log in; mail for it is still delivered).
 * - send_limits: {per_hour, per_day}, the recipients on other domains it may send to per UTC hour (1 to 10,000,
 *   default 500) and per UTC day (1 to 100,000, default 2,000); the hourly one at most the daily one (M2.6).
 * - sending_paused (update only): true pauses the mailbox for sending, false resumes it (SendLimits).
 * - aliases (M5.2): the other addresses that deliver into the mailbox, the whole list each time; at most 20, each an
 *   address like the mailbox's, repeats taken once. The service checks that each is in one of the tenant's live mail
 *   domains and is no mailbox's address and no other mailbox's alias.
 * - forward_to (#1754): the one outside address the mailbox's mail is also sent to, or null for none. The service checks
 *   that its domain is on the operators' list and not on this Mailkern (ForwardDomainService).
 */
final class MailRules
{
    public const array STATES = ['active', 'paused'];
    public const int MAX_ALIASES = 20;
    /** The most members a shared mailbox has (M8.2b): mk-mail's mailbox file allows as many. */
    public const int MAX_MEMBERS = 1000;

    /** A valid address, lower-cased, or null: local@domain with a dot-atom local part, 254 characters in all. */
    public static function address(mixed $value): ?string
    {
        $address = is_string($value) ? strtolower(trim($value)) : '';
        [$local, $domain] = array_pad(explode('@', $address, 2), 2, '');
        return strlen($address) <= 254 && MailDirectory::validLocalPart($local) && MailDirectory::validDomain($domain) ? $address : null;
    }

    /**
     * @param array<string, mixed> $input
     * @return array{domain: string, inbound_enabled?: bool, catch_all_mailbox_id?: ?string}
     */
    public static function forDomainCreate(array $input): array
    {
        $f = (new Fields($input))->only(['domain', 'inbound_enabled', 'catch_all_mailbox_id']);
        if (!$f->has('domain')) {
            $f->error('domain', 'required', 'Domain is required.');
        } elseif (!is_string($input['domain']) || !MailDirectory::validDomain(strtolower(trim($input['domain'])))) {
            $f->error('domain', 'format', 'Domain must be a domain name of at least two labels (letters, digits and hyphens), like example.com.');
        } else {
            $f->accept('domain', strtolower(trim($input['domain'])));
        }
        $f->bool('inbound_enabled', 'Inbound mail');
        self::catchAll($f, $input);
        /** @var array{domain: string, inbound_enabled?: bool, catch_all_mailbox_id?: ?string} */
        return $f->done();
    }

    /** @param array<string, mixed> $input */
    private static function catchAll(Fields $f, array $input): void
    {
        if (!$f->has('catch_all_mailbox_id')) {
            return;
        }
        $id = $input['catch_all_mailbox_id'];
        if ($id !== null && (!is_string($id) || preg_match('/^' . MailDirectory::MAILBOX_PREFIX . '_[0-9A-Z]{26}\z/', $id) !== 1)) {
            $f->error('catch_all_mailbox_id', 'format', 'The catch-all must be the id of a mailbox (mbx_…), or null for none.');
            return;
        }
        $f->accept('catch_all_mailbox_id', $id);
    }

    /**
     * @param array<string, mixed> $input
     * @return array{inbound_enabled?: bool, catch_all_mailbox_id?: ?string}
     */
    public static function forDomainUpdate(array $input): array
    {
        $f = new Fields($input);
        if (array_key_exists('domain', $input)) {
            $f->error('domain', 'read_only', 'The domain name cannot be changed. Add the new domain and delete this one.');
        }
        $f->only(['inbound_enabled', 'catch_all_mailbox_id', 'domain'])->bool('inbound_enabled', 'Inbound mail');
        self::catchAll($f, $input);
        /** @var array{inbound_enabled?: bool, catch_all_mailbox_id?: ?string} */
        return $f->done();
    }

    /**
     * @param array<string, mixed> $input
     * @param list<string> $protocols the protocols a mailbox can be allowed here
     * @return array{address: string, local_part: string, domain: string, password: string, quota_bytes?: ?int, quota_messages?: ?int, forward_to?: ?string, aliases?: list<string>, protocols?: list<string>, state?: string, send_limit_hour?: int, send_limit_day?: int}
     */
    public static function forMailboxCreate(array $input, string $tenantName = '', array $protocols = Mailbox::PROTOCOLS): array
    {
        $f = (new Fields($input))->only(['address', 'aliases', 'password', 'quota', 'forward_to', 'protocols', 'state', 'send_limits']);
        if (!$f->has('address')) {
            $f->error('address', 'required', 'Address is required.');
        } else {
            $address = is_string($input['address']) ? strtolower(trim($input['address'])) : '';
            [$local, $domain] = array_pad(explode('@', $address, 2), 2, '');
            if (strlen($address) > 254 || !MailDirectory::validLocalPart($local) || !MailDirectory::validDomain($domain)) {
                $f->error('address', 'format', 'Address must be local@domain, with a local part of at most 64 letters, digits and the characters a mail address allows.');
            } else {
                $f->accept('address', $address)->accept('local_part', $local)->accept('domain', $domain);
            }
        }
        if (!$f->has('password')) {
            $f->error('password', 'required', 'Password is required.');
        }
        self::common($f, $input, ['address' => is_string($input['address'] ?? null) ? $input['address'] : '', 'tenant' => $tenantName], $protocols);
        /** @var array{address: string, local_part: string, domain: string, password: string, quota_bytes?: ?int, quota_messages?: ?int, forward_to?: ?string, aliases?: list<string>, protocols?: list<string>, state?: string, send_limit_hour?: int, send_limit_day?: int} */
        return $f->done();
    }

    /**
     * @param array<string, mixed> $input
     * @param list<string> $protocols the protocols a mailbox can be allowed here
     * @return array{password?: string, quota_bytes?: ?int, quota_messages?: ?int, forward_to?: ?string, aliases?: list<string>, protocols?: list<string>, state?: string, send_limit_hour?: int, send_limit_day?: int, sending_paused?: bool}
     */
    public static function forMailboxUpdate(array $input, string $address = '', string $tenantName = '', array $protocols = Mailbox::PROTOCOLS): array
    {
        $f = new Fields($input);
        if (array_key_exists('address', $input)) {
            $f->error('address', 'read_only', 'The address cannot be changed. Add a mailbox at the new address.');
        }
        $f->only(['address', 'aliases', 'password', 'quota', 'forward_to', 'protocols', 'state', 'send_limits', 'sending_paused', 'litigation_hold']);
        self::common($f, $input, ['address' => $address, 'tenant' => $tenantName], $protocols);
        $f->bool('sending_paused', 'Paused for sending');
        LitigationHold::rules($f, $input); // M8.3
        /** @var array{password?: string, quota_bytes?: ?int, quota_messages?: ?int, forward_to?: ?string, aliases?: list<string>, protocols?: list<string>, state?: string, send_limit_hour?: int, send_limit_day?: int, sending_paused?: bool, litigation_hold?: array{on: bool, reason: ?string}} */
        return $f->done();
    }

    /**
     * @param array<string, mixed> $input
     * @param array{address?: string, tenant?: string} $context what the password may not be (Users\PasswordRule)
     * @param list<string> $protocols the protocols a mailbox can be allowed here (#1427 S4: the core's and the mail
     *                                server's extensions'; MailServerExtensions::mailboxProtocols)
     */
    private static function common(Fields $f, array $input, array $context = [], array $protocols = Mailbox::PROTOCOLS): void
    {
        if ($f->has('password')) {
            $password = $input['password'];
            if (!is_string($password)) {
                $f->error('password', 'type', 'Password must be text.');
            } elseif (strlen($password) < MailDirectory::MIN_PASSWORD || strlen($password) > MailDirectory::MAX_PASSWORD) {
                // Never repeat the password, not even its length.
                $f->error('password', 'length', 'Password must be ' . MailDirectory::MIN_PASSWORD . ' to ' . MailDirectory::MAX_PASSWORD . ' bytes long.');
            } elseif (($problem = PasswordRule::problem($password, $context)) !== null) {
                $f->error('password', 'weak', $problem);
            } else {
                $f->accept('password', $password);
            }
        }
        self::quota($f, $input);
        self::forwardTo($f, $input);
        if ($f->has('aliases')) {
            $aliases = $input['aliases'];
            if (!is_array($aliases) || !array_is_list($aliases)) {
                $f->error('aliases', 'type', 'Aliases must be a list of addresses.');
            } elseif (count($aliases) > self::MAX_ALIASES) {
                $f->error('aliases', 'too_many', 'At most ' . self::MAX_ALIASES . ' aliases a mailbox.');
            } else {
                $clean = [];
                foreach ($aliases as $i => $alias) {
                    $address = self::address($alias);
                    if ($address === null) {
                        $f->error('aliases/' . $i, 'format', 'Each alias must be an address local@domain, like the mailbox\'s own.');
                    } else {
                        $clean[$address] = true;
                    }
                }
                $f->accept('aliases', array_keys($clean));
            }
        }
        $f->set('protocols', 'Protocols', $protocols);
        $f->enum('state', 'State', self::STATES, false);
        if ($f->has('send_limits')) {
            $limits = $input['send_limits'];
            if (!is_array($limits) || ($limits !== [] && array_is_list($limits))) {
                $f->error('send_limits', 'type', 'Send limits must be an object with per_hour and per_day.');
                return;
            }
            foreach (array_keys($limits) as $key) {
                if ($key !== 'per_hour' && $key !== 'per_day') {
                    $f->error('send_limits/' . $key, 'unknown_field', "There is no field \"$key\" in send_limits.");
                }
            }
            $limitsOf = [
                'per_hour' => ['hour', SendLimits::MAX_PER_HOUR, SendLimits::DEFAULT_PER_HOUR],
                'per_day' => ['day', SendLimits::MAX_PER_DAY, SendLimits::DEFAULT_PER_DAY],
            ];
            foreach ($limitsOf as $key => [$column, $max, $default]) {
                if (!array_key_exists($key, $limits)) {
                    continue;
                }
                $value = $limits[$key] ?? $default;
                if (!is_int($value) || $value < 1 || $value > $max) {
                    $f->error('send_limits/' . $key, 'out_of_range', 'The send limit per ' . $column . ' must be a whole number from 1 to ' . number_format($max) . ', or empty for the default (' . number_format($default) . ').');
                } else {
                    $f->accept('send_limit_' . $column, $value);
                }
            }
        }
    }

    /**
     * A shared mailbox's input (M8.2b): address (create only), quota, and members, the addresses of the tenant's
     * mailboxes that log in and reach it, the whole list each time.
     *
     * @param array<string, mixed> $input
     * @return array{address: string, local_part: string, domain: string, quota_bytes?: ?int, quota_messages?: ?int, forward_to?: ?string, members?: list<string>}
     */
    public static function forSharedMailboxCreate(array $input): array
    {
        $f = (new Fields($input))->only(['address', 'members', 'quota', 'forward_to']);
        if (!$f->has('address')) {
            $f->error('address', 'required', 'Address is required.');
        } else {
            $address = is_string($input['address']) ? strtolower(trim($input['address'])) : '';
            [$local, $domain] = array_pad(explode('@', $address, 2), 2, '');
            if (strlen($address) > 254 || !MailDirectory::validLocalPart($local) || !MailDirectory::validDomain($domain)) {
                $f->error('address', 'format', 'Address must be local@domain, with a local part of at most 64 letters, digits and the characters a mail address allows.');
            } else {
                $f->accept('address', $address)->accept('local_part', $local)->accept('domain', $domain);
            }
        }
        self::quota($f, $input);
        self::forwardTo($f, $input);
        self::members($f, $input);
        /** @var array{address: string, local_part: string, domain: string, quota_bytes?: ?int, quota_messages?: ?int, forward_to?: ?string, members?: list<string>} */
        return $f->done();
    }

    /**
     * @param array<string, mixed> $input
     * @return array{quota_bytes?: ?int, quota_messages?: ?int, forward_to?: ?string, members?: list<string>, litigation_hold?: array{on: bool, reason: ?string}}
     */
    public static function forSharedMailboxUpdate(array $input): array
    {
        $f = new Fields($input);
        if (array_key_exists('address', $input)) {
            $f->error('address', 'read_only', 'The address cannot be changed. Add a shared mailbox at the new address.');
        }
        $f->only(['address', 'members', 'quota', 'forward_to', 'litigation_hold']);
        self::quota($f, $input);
        self::forwardTo($f, $input);
        self::members($f, $input);
        LitigationHold::rules($f, $input); // M8.3
        /** @var array{quota_bytes?: ?int, quota_messages?: ?int, forward_to?: ?string, members?: list<string>, litigation_hold?: array{on: bool, reason: ?string}} */
        return $f->done();
    }

    /** @param array<string, mixed> $input */
    private static function forwardTo(Fields $f, array $input): void
    {
        if (!$f->has('forward_to')) {
            return;
        }
        $address = $input['forward_to'] === null ? null : ForwardDomainService::address($input['forward_to']);
        if ($address === null && $input['forward_to'] !== null) {
            $f->error('forward_to', 'format', 'Forward to must be one outside address like someone@example.com, with a plain local part (no quotes, % or !) and a domain name, or null for none.');
            return;
        }
        $f->accept('forward_to', $address);
    }

    /** @param array<string, mixed> $input */
    private static function members(Fields $f, array $input): void
    {
        if (!$f->has('members')) {
            return;
        }
        $members = $input['members'];
        if (!is_array($members) || !array_is_list($members)) {
            $f->error('members', 'type', 'Members must be a list of addresses.');
            return;
        }
        if (count($members) > self::MAX_MEMBERS) {
            $f->error('members', 'too_many', 'At most ' . number_format(self::MAX_MEMBERS) . ' members a shared mailbox.');
            return;
        }
        $clean = [];
        foreach ($members as $i => $member) {
            $address = self::address($member);
            if ($address === null) {
                $f->error('members/' . $i, 'format', 'Each member must be the address of a mailbox, local@domain.');
            } else {
                $clean[$address] = true;
            }
        }
        $f->accept('members', array_keys($clean));
    }

    /** @param array<string, mixed> $input */
    private static function quota(Fields $f, array $input): void
    {
        if (!$f->has('quota')) {
            return;
        }
        $quota = $input['quota'];
        if (!is_array($quota) || ($quota !== [] && array_is_list($quota))) {
            $f->error('quota', 'type', 'Quota must be an object with bytes and messages.');
            return;
        }
        foreach (array_keys($quota) as $key) {
            if ($key !== 'bytes' && $key !== 'messages') {
                $f->error('quota/' . $key, 'unknown_field', "There is no field \"$key\" in quota.");
            }
        }
        self::limit($f, $quota, 'bytes', MailDirectory::MAX_QUOTA_BYTES, 'The quota in bytes can be at most 1 TiB (1,099,511,627,776 bytes); leave it empty for no limit.');
        self::limit($f, $quota, 'messages', MailDirectory::MAX_QUOTA_MESSAGES, 'The quota in messages can be at most 10,000,000; leave it empty for no limit.');
    }

    /** @param array<mixed> $quota */
    private static function limit(Fields $f, array $quota, string $key, int $max, string $message): void
    {
        if (!array_key_exists($key, $quota)) {
            return;
        }
        $value = $quota[$key];
        if ($value === null || $value === 0) {
            $f->accept('quota_' . $key, null);
        } elseif (!is_int($value) || $value < 0 || $value > $max) {
            $f->error('quota/' . $key, 'out_of_range', $message);
        } else {
            $f->accept('quota_' . $key, $value);
        }
    }
}
