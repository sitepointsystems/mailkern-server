<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

/**
 * A mailbox as the mail server sees it (docs/MAILSERVER.md, section 1): its address, its tenant, the store ids that
 * name their directories in mk-mail's store, the quota and the protocols it may use. The password hash stays inside
 * MailDirectory and never leaves it.
 */
final readonly class Mailbox
{
    /**
     * The core's protocols. Which of the extensions' a mailbox can be allowed here comes from the mail server
     * (MailServerExtensions, #1427 S4); the mailboxes table holds any of them (migration 0051, #1491).
     */
    public const array PROTOCOLS = ['imap', 'pop3', 'smtp', 'jmap', 'caldav'];

    /**
     * What a new mailbox may use when nothing is said: the core's protocols. An extension's protocol is off by default
     * everywhere (#778; the owner's decision on question 845) and turned on per mailbox.
     */
    public const array DEFAULT_PROTOCOLS = self::PROTOCOLS;

    /** A mailbox holds at most this many protocols (package ext's names, at most 32 characters each). */
    public const int MAX_PROTOCOLS = 32;

    public const array NO_RULES = ['mailbox' => ['allow' => [], 'block' => []], 'tenant' => ['allow' => [], 'block' => []]];

    /** @param list<string> $protocols */
    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public string $tenantPublicId,
        public string $tenantStoreId,
        public string $address,
        public string $storeId,
        public ?int $quotaBytes,
        public ?int $quotaMessages,
        public array $protocols,
        public string $state,
        /** The tenant (or for a child its parent) is active: mail is taken and logins are let in. */
        public bool $tenantActive,
        /** The tenant's spam policy (M1.11 part 2): the defaults when it set none. */
        public SpamPolicy $spamPolicy = new SpamPolicy(SpamPolicy::DEFAULTS['tag'], SpamPolicy::DEFAULTS['quarantine'], SpamPolicy::DEFAULTS['reject']),
        /**
         * The allow and block lists of the mailbox and its tenant (M1.11 part 3): SenderRuleService::forMailbox.
         *
         * @var array{mailbox: array{allow: list<string>, block: list<string>}, tenant: array{allow: list<string>, block: list<string>}}
         */
        public array $senderRules = self::NO_RULES,
        /**
         * The mailbox's live aliases, in a live mail domain, lower case and sorted (M5.2b): the other addresses it may
         * send as.
         *
         * @var list<string>
         */
        public array $aliases = [],
        /** A shared mailbox (M8.2b): it receives mail and its members reach it, but it never logs in itself. */
        public bool $shared = false,
        /** The tenant's quarantine cap in bytes (#1549): its own, else the platform default; mk-mail's backstop. */
        public int $quarantineCapBytes = \Mailkern\Tenants\Tenant::QUARANTINE_CAP_DEFAULT,
        /** @var array{bytes: int, messages: int} the tenant's mail storage cap (#1550); 0: no cap */
        public array $tenantStorage = ['bytes' => 0, 'messages' => 0],
        /** The mailbox's own hourly send limit (#1553): mk-mail's outbound spool caps what it keeps at the lower of it and 100. */
        public int $sendLimitHour = SendLimits::DEFAULT_PER_HOUR,
        /**
         * The mailbox's own address (#1695): the same as $address, except in an answer about an alias or a catch-all,
         * where $address is the one asked for. mk-mail writes it into Delivered-To.
         */
        public ?string $mailboxAddress = null,
        /** How the answer about $address was found (#1695): VIA_MAILBOX, VIA_ALIAS or VIA_CATCH_ALL (#1704). */
        public string $via = self::VIA_MAILBOX,
        /** The outside address its mail is also sent to (#1754), only while its domain is on the operators' list; else null. */
        public ?string $forwardTo = null,
    ) {
    }

    public const string VIA_MAILBOX = 'mailbox';
    public const string VIA_ALIAS = 'alias';
    public const string VIA_CATCH_ALL = 'catch_all';

    /**
     * The mailbox as an alias of it (M5.2) or a catch-all (#1704) answers: the asked address, everything else the
     * mailbox's, so mail to it lands in the mailbox's store. mk-mail checks that an answer is about the address it asked for. The mailbox's
     * own address stays in mailbox_address, and via says how it was found (#1695).
     */
    public function withAddress(string $address, string $via = self::VIA_ALIAS): self
    {
        return new self($this->id, $this->publicId, $this->tenantId, $this->tenantPublicId, $this->tenantStoreId, $address, $this->storeId,
            $this->quotaBytes, $this->quotaMessages, $this->protocols, $this->state, $this->tenantActive, $this->spamPolicy, $this->senderRules, $this->aliases, $this->shared, $this->quarantineCapBytes, $this->tenantStorage, $this->sendLimitHour,
            $this->mailboxAddress ?? $this->address, $via, $this->forwardTo);
    }

    /** Whether the mailbox may send as the address (M5.2b): its own, or one of its live aliases. */
    public function maySendAs(string $address): bool
    {
        $address = strtolower($address);
        return $address === $this->address || in_array($address, $this->aliases, true);
    }

    /** @return array<string, mixed> what /internal/v1 answers about the mailbox */
    public function toInternal(): array
    {
        return [
            'address' => $this->address,
            'tenant_id' => $this->tenantPublicId,
            'mailbox_id' => $this->publicId,
            'store' => ['tenant' => $this->tenantStoreId, 'mailbox' => $this->storeId],
            'quota' => ['bytes' => $this->quotaBytes ?? 0, 'messages' => $this->quotaMessages ?? 0],
            'protocols' => $this->protocols,
            'state' => $this->state,
            'accepts_mail' => $this->tenantActive,
            'spam_policy' => $this->spamPolicy->toInternal(),
            'subject_tag' => $this->spamPolicy->subjectTag,
            'virus_policy' => $this->spamPolicy->virusToInternal(),
            'sender_rules' => $this->senderRules,
            'aliases' => $this->aliases,
            'quarantine_cap_bytes' => $this->quarantineCapBytes,
            'tenant_storage' => $this->tenantStorage,
            'send_limit_hour' => $this->sendLimitHour,
            'mailbox_address' => $this->mailboxAddress ?? $this->address,
            'via' => $this->via,
            // left out, not null, when there is none: an mk-mail from before #1754 refuses a field it does not know
        ] + ($this->forwardTo === null ? [] : ['forward_to' => $this->forwardTo]);
    }
}
