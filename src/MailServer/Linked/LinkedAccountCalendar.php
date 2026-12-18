<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

/**
 * The calendar of a linked Gmail account (work item #1418, slice S1 of its plan): whether the person wants the
 * account's Google calendars here, and how far that has got. The sign-in with Google asks for the calendar scopes
 * when the calendar is wanted, with the mail's in one consent (decision 1), and the account keeps what Google said it
 * granted. Reading and writing the calendars is slices S2 and S3; until then a calendar that is on waits in pending.
 *
 * The states, as the API, MCP and JMAP show them in `calendar.state`:
 * - off: not wanted (an account that signs in with Google, without the calendar).
 * - pending: wanted, and Google granted the calendar scopes; the sync (S2) has not read it yet.
 * - scope_missing: wanted, but Google's consent left the calendar scopes out. The mail is linked; signing in again
 *   with the calendar ticked brings it.
 * - sign_in_again: wanted, and the account waits for the person to sign in with Google again (mail and calendar share
 *   the one sign-in).
 * - needs_google_sign_in: a Gmail account linked with an app password. Google's calendar takes only a Google sign-in,
 *   so the calendar comes with signing the account in with Google.
 * - unavailable: an account on another provider's servers; only a Gmail account brings a calendar.
 *
 * `reason` is the words the webmail shows for it, null when there is nothing to say. `calendars` and `skipped` (the
 * mirrored calendars, and the events left out because another calendar of the mailbox holds them, decision 3) are
 * null until the sync has run: S2 fills them.
 */
final class LinkedAccountCalendar
{
    public const string OFF = 'off';
    public const string PENDING = 'pending';
    public const string SCOPE_MISSING = 'scope_missing';
    public const string SIGN_IN_AGAIN = 'sign_in_again';
    public const string NEEDS_GOOGLE_SIGN_IN = 'needs_google_sign_in';
    public const string UNAVAILABLE = 'unavailable';

    /** The state_reason a calendar wanted without its scopes is kept with. */
    public const string SCOPE_NOT_GRANTED = 'calendar_scope_not_granted';

    /** The words for each state that has some. */
    public const array WORDS = [
        self::PENDING => 'The calendar is switched on. Your Google calendars are shown here once the calendar sync reads them.',
        self::SCOPE_MISSING => 'Access to Google Calendar was not ticked on Google\'s screen, so only the mail is linked. Choose Add calendar and leave the calendar ticked when you sign in with Google.',
        self::SIGN_IN_AGAIN => 'Google no longer takes this account\'s sign-in, so neither the mail nor the calendar is brought. Sign in with Google again.',
        self::NEEDS_GOOGLE_SIGN_IN => 'This account signs in with an app password. Google\'s calendar needs a Google sign-in: choose Add calendar to sign in with Google.',
        self::UNAVAILABLE => 'Only a Gmail account brings a calendar.',
    ];

    /** The error code of a calendar switched on that needs a new sign-in with Google first. */
    public const string SIGN_IN_NEEDED = 'calendar_sign_in_needed';

    /**
     * The calendar part of an account, as the API and MCP show it (JMAP uses the same names).
     *
     * @return array{enabled: bool, state: string, reason: ?string, calendars: ?int, skipped: ?int}
     */
    public static function of(LinkedAccount $a): array
    {
        $state = self::state($a);
        return ['enabled' => $a->calendarEnabled, 'state' => $state, 'reason' => self::WORDS[$state] ?? null, 'calendars' => null, 'skipped' => null];
    }

    public static function state(LinkedAccount $a): string
    {
        return match (true) {
            !$a->isOAuth() => $a->preset === GoogleOAuth::PRESET ? self::NEEDS_GOOGLE_SIGN_IN : self::UNAVAILABLE,
            !$a->calendarEnabled => self::OFF,
            $a->stateReason === LinkedAccount::SIGN_IN_AGAIN => self::SIGN_IN_AGAIN,
            $a->calendarState === self::SCOPE_MISSING || !GoogleOAuth::grantsCalendar($a->oauthScopes) => self::SCOPE_MISSING,
            default => self::PENDING,
        };
    }

    /**
     * The columns of a calendar wanted or not, with the scopes Google granted: on with them is pending, on without
     * them scope_missing, off is off.
     *
     * @return array{calendar_enabled: int, calendar_state: ?string, calendar_state_reason: ?string}
     */
    public static function columns(bool $wanted, ?string $scopes): array
    {
        if (!$wanted) {
            return ['calendar_enabled' => 0, 'calendar_state' => null, 'calendar_state_reason' => null];
        }
        return GoogleOAuth::grantsCalendar($scopes)
            ? ['calendar_enabled' => 1, 'calendar_state' => self::PENDING, 'calendar_state_reason' => null]
            : ['calendar_enabled' => 1, 'calendar_state' => self::SCOPE_MISSING, 'calendar_state_reason' => self::SCOPE_NOT_GRANTED];
    }

    /** The scopes Google granted, as they are kept: space separated, at most 1024 characters (whole scopes only). */
    public static function scopeText(mixed $scope): string
    {
        $out = '';
        foreach (GoogleOAuth::granted($scope) as $one) {
            $next = $out === '' ? $one : "$out $one";
            if (strlen($next) > 1024) {
                break;
            }
            $out = $next;
        }
        return $out;
    }
}
