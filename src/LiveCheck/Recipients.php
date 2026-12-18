<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * The only recipients the live check sends to: SES's mailbox simulator (which works in the SES sandbox with a
 * verified sender) and the owner's own verified address given with --to. One message each, four in all.
 */
final class Recipients
{
    public const string SUCCESS = 'success@simulator.amazonses.com';
    public const string BOUNCE = 'bounce@simulator.amazonses.com';
    public const string COMPLAINT = 'complaint@simulator.amazonses.com';

    /** The hard-coded part of the allowlist. */
    public const array SIMULATOR = [self::SUCCESS, self::BOUNCE, self::COMPLAINT];

    public const int MAX_MESSAGES = 4;

    private function __construct(public readonly string $owner)
    {
    }

    public static function withOwner(string $to): self
    {
        $to = strtolower(trim($to));
        if (filter_var($to, FILTER_VALIDATE_EMAIL) === false) {
            throw new LiveCheckError('--to must be one e-mail address: the owner\'s own address, verified in the SES sandbox.');
        }
        if (in_array($to, self::SIMULATOR, true) || str_ends_with($to, '@simulator.amazonses.com')) {
            throw new LiveCheckError('--to must be the owner\'s own verified address, not a simulator address: the check sends to the three simulator addresses itself.');
        }

        return new self($to);
    }

    /**
     * The four sends, in order: what each proves and the state it must end in.
     *
     * @return list<array{role: string, to: string, expect: string, label: string}>
     */
    public function plan(): array
    {
        return [
            ['role' => 'success', 'to' => self::SUCCESS, 'expect' => 'delivered', 'label' => 'SES simulator: delivered'],
            ['role' => 'bounce', 'to' => self::BOUNCE, 'expect' => 'hard_bounced', 'label' => 'SES simulator: hard bounce'],
            ['role' => 'complaint', 'to' => self::COMPLAINT, 'expect' => 'complained', 'label' => 'SES simulator: complaint'],
            ['role' => 'owner', 'to' => $this->owner, 'expect' => 'delivered', 'label' => 'the owner\'s own inbox'],
        ];
    }

    public function allows(string $address): bool
    {
        $address = strtolower(trim($address));

        return in_array($address, self::SIMULATOR, true) || $address === $this->owner;
    }

    public static function isSimulator(string $address): bool
    {
        return in_array(strtolower($address), self::SIMULATOR, true);
    }
}
