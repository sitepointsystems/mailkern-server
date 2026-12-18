<?php

declare(strict_types=1);

namespace Mailkern\Suppressions;

/** What SuppressionList::add() did, and the live suppression of the address afterwards. */
final readonly class SuppressionAdded
{
    public const string ADDED = 'added';
    public const string STRENGTHENED = 'strengthened';
    public const string UNCHANGED = 'unchanged';

    public function __construct(public Suppression $suppression, public string $outcome)
    {
    }
}
