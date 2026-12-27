<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Kernel\Failure;
use Mailkern\MailServer\OutboundProbes;
use Mailkern\Tenancy\Actor;

/**
 * The linked accounts over the mailbox's own JMAP session (work item #1060; the contract is mailkern-client's
 * docs/LINKED-ACCOUNTS.md): the methods LinkedAccount/get, /set and /check of the capability
 * urn:mailkern:params:jmap:linkedaccounts, which mk-mail's JMAP server hands here through the internal API with the
 * mailbox that signed in. They run on LinkedAccountService's owner methods, so the rules, the tests before saving, the
 * sealed password, the audit (the mailbox as the actor) and the limit and port policy of #1054 are L1's; this class
 * only turns JMAP's names and errors into L1's and back.
 *
 * - The password is write only: it is taken in a create, an update or a check and is in no answer, whatever
 *   `properties` asks for, and in no error: every description is the service's own sentence, which never quotes it.
 * - A refusal is a SetError (or for /check a method error) of the contract's types, with `properties` in L1's pointer
 *   style without the slash in front. Two types are added to the contract's: `checkFailed` (#1054: a check on a port
 *   other than 993, 465 or 587 says only that it failed) and `rateLimit` with `retryAfter` in seconds (the limit of
 *   #1054, per mailbox, tenant and installation).
 *
 * Google sign-in (#1036, slice L6) is added where the installation has an HTTPS address of its own:
 * - The capability's authMethods gets "oauth", and `oauth.google` carries the redirect address to register, the scope
 *   and the step-by-step guide (GoogleOAuth::guide).
 * - LinkedAccount/signIn starts a sign-in for a new account or an existing one, with the person's OAuth client, and
 *   answers the Google address to open. LinkedAccount/signInStatus says how it ended (LinkedAccountOAuth).
 * - The client secret is write only, like the password.
 * - An account that waits for a new sign-in is paused with stateReason sign_in_again; resuming it is the SetError
 *   `signInAgain`.
 *
 * Mailkern as a provider (#1840): the preset mailkern has no servers but `lookup: true`; they are found from the
 * address (LinkedServersLookup). LinkedAccount/lookup answers them before a password is typed, and a create that finds
 * none is the SetError `serversNotFound` on address.
 *
 * The calendar of a linked Gmail account (#1418, slice S1):
 * - `oauth.google.calendarScopes` lists the scopes a sign-in adds for it. `scope` stays Gmail's, which every sign-in
 *   asks for.
 * - LinkedAccount/signIn takes `calendar` (true or false): whether Google is asked for the calendar too. Left out, a
 *   new account is without it and an account signed in again keeps what it has. "Add calendar" is signIn with the
 *   account's id and calendar true.
 * - The LinkedAccount object has `calendar` (enabled, state, reason, calendars, skipped; LinkedAccountCalendar), and
 *   an update takes `calendar: {enabled}` or the patch path `calendar/enabled`. Turning it on without the calendar's
 *   scopes is the SetError `calendarSignInNeeded`.
 */
final class LinkedAccountJmap
{
    public const string CAPABILITY = 'urn:mailkern:params:jmap:linkedaccounts';

    /** Creates, updates and destroys in one LinkedAccount/set. */
    public const int MAX_IN_SET = 20;
    /** Ids in one LinkedAccount/get. */
    public const int MAX_IN_GET = 100;
    /**
     * Creates and updates of the login or a server in one LinkedAccount/set: each logs in to two servers first (up to
     * 25 seconds), and the call must answer within mk-mail's 50.
     */
    public const int MAX_DIALS_IN_SET = 1;
    /** The update properties that make the server test the account first. */
    private const array DIALLING = ['password' => 1, 'username' => 1, 'preset' => 1, 'imap' => 1, 'smtp' => 1];

    /** The LinkedAccount object's properties, in the contract's order (the password is not one: it is write only). */
    public const array PROPERTIES = ['id', 'address', 'displayName', 'preset', 'username', 'imap', 'smtp', 'auth', 'oauthClientId', 'credentialsHeld', 'historyMonths', 'state', 'stateReason', 'lastCheck', 'mailAccountId', 'progress', 'calendar'];

    /** What a create or an update takes, JMAP name => L1's field. */
    private const array WRITABLE = [
        'address' => 'address', 'displayName' => 'display_name', 'preset' => 'preset', 'username' => 'username',
        'password' => 'password', 'imap' => 'imap', 'smtp' => 'smtp', 'historyMonths' => 'history_months',
    ];
    /** What an update takes besides (#1418): the calendar switch, as `calendar` or the patch path `calendar/enabled`. */
    private const array UPDATE_ONLY = ['calendar' => 'calendar'];
    /** A server object's fields, JMAP name => L1's. */
    private const array SERVER_FIELDS = ['host' => 'host', 'port' => 'port', 'security' => 'security', 'allowAnyPort' => OutboundProbes::ANY_PORT];

    /** L1's refusal codes that are SetError types of their own, in the order they are told when several are. */
    private const array REASON_TYPES = [
        'own_address' => 'ownAddress',
        'servers_not_found' => 'serversNotFound',
        'address_refused' => 'addressRefused',
        'certificate_refused' => 'certificateRefused',
        'tls_unavailable' => 'tlsUnavailable',
        'check_failed' => 'checkFailed',
        'sign_in_refused' => 'signInRefused',
        'signs_in_with_google' => 'signsInWithGoogle',
    ];

    /** A sign-in's fields, JMAP name => LinkedAccountOAuth's. */
    private const array SIGN_IN_FIELDS = ['address' => 'address', 'displayName' => 'display_name', 'historyMonths' => 'history_months'];

    public function __construct(
        private readonly LinkedAccountService $service,
        private readonly ?LinkedAccountOAuth $oauth = null,
        // how far each account has got (#1155, S4): the `progress` property, null without it
        private readonly ?LinkedAccountProgress $progress = null,
    ) {
    }

    /** The capability of this installation: with Google sign-in when it has an HTTPS address of its own (#1036). */
    public function offer(): array
    {
        return self::capability($this->oauth?->redirectUri(), $this->service->maxPerMailbox());
    }

    /**
     * The capability as the primary account's accountCapabilities carry it: the most a mailbox may link ($max, left
     * out while there is no limit, #2240), how an account may sign in, and the presets in the order they are shown.
     * With $redirectUri (#1036), "oauth" is one of the ways, and oauth.google says what the person registers in their
     * own OAuth client and how.
     *
     * @return array{maxLinkedAccounts?: int, authMethods: list<string>, presets: list<array<string, mixed>>, oauth?: array<string, mixed>}
     */
    public static function capability(?string $redirectUri = null, ?int $max = null): array
    {
        // #1840: Mailkern has no servers in the list; `lookup` says that they are found from the address
        $presets = [['id' => LinkedAccountPresets::MAILKERN, 'name' => LinkedAccountPresets::MAILKERN_NAME, 'password' => LinkedAccountPresets::MAILKERN_PASSWORD, 'lookup' => true]];
        foreach (LinkedAccountPresets::ALL as $id => $p) {
            $presets[] = ['id' => $id, 'name' => $p['name'], 'password' => $p['password'], 'imap' => $p['imap'], 'smtp' => $p['smtp']];
        }
        $out = ($max === null ? [] : ['maxLinkedAccounts' => $max]) + ['authMethods' => [LinkedAccount::AUTH_PASSWORD], 'presets' => $presets];
        if ($redirectUri !== null) {
            $out['authMethods'][] = LinkedAccount::AUTH_OAUTH;
            $out['oauth'] = ['google' => [
                'preset' => GoogleOAuth::PRESET,
                'redirectUri' => $redirectUri,
                'scope' => GoogleOAuth::SCOPE,
                'calendarScopes' => GoogleOAuth::CALENDAR_SCOPES,
                'signInMinutes' => LinkedAccountOAuth::SIGN_IN_MINUTES,
                'guide' => GoogleOAuth::guide($redirectUri),
            ]];
        }
        return $out;
    }

    /**
     * One method call of the mailbox's person $owner (Actor::mailbox). The answer is the method's response arguments,
     * or a method error.
     *
     * @param array<string, mixed> $args
     * @return array{response: array<string, mixed>}|array{error: array<string, mixed>}
     */
    public function call(Actor $owner, string $method, array $args): array
    {
        try {
            return ['response' => match ($method) {
                'LinkedAccount/get' => $this->get($owner, $args),
                'LinkedAccount/set' => $this->set($owner, $args),
                'LinkedAccount/check' => $this->check($owner, $args),
                'LinkedAccount/lookup' => $this->lookup($owner, $args),
                'LinkedAccount/signIn' => $this->signIn($owner, $args),
                'LinkedAccount/signInStatus' => $this->signInStatus($owner, $args),
                default => throw new LinkedAccountJmapError('unknownMethod'),
            }];
        } catch (LinkedAccountJmapError $e) {
            return ['error' => $e->toJmap()];
        } catch (Failure $f) {
            return ['error' => self::methodError($f)->toJmap()];
        }
    }

    /**
     * @param array<string, mixed> $args
     * @return array<string, mixed>
     */
    private function get(Actor $owner, array $args): array
    {
        $accountId = self::arguments($args, ['accountId', 'ids', 'properties']);
        $ids = $args['ids'] ?? null;
        if ($ids !== null && (!is_array($ids) || !array_is_list($ids) || !array_all($ids, static fn (mixed $v): bool => is_string($v)) || count($ids) > self::MAX_IN_GET)) {
            throw new LinkedAccountJmapError($ids !== null && is_array($ids) && count($ids) > self::MAX_IN_GET ? 'requestTooLarge' : 'invalidArguments', 'ids is null or a list of at most ' . self::MAX_IN_GET . ' linked account ids.');
        }
        $properties = $args['properties'] ?? null;
        if ($properties !== null) {
            if (!is_array($properties) || !array_is_list($properties) || !array_all($properties, static fn (mixed $v): bool => is_string($v))) {
                throw new LinkedAccountJmapError('invalidArguments', 'properties is null or a list of property names.');
            }
            $unknown = array_values(array_diff($properties, self::PROPERTIES, ['password']));
            if ($unknown !== []) {
                throw new LinkedAccountJmapError('invalidArguments', 'A LinkedAccount has no property ' . self::quoted($unknown[0]) . '.');
            }
        }
        $all = $this->service->listAsOwner($owner);
        $byId = [];
        foreach ($all as $a) {
            $byId[$a->publicId] = $a;
        }
        // asked of mk-mail only when shown, once for the whole list
        $progress = [];
        if ($this->progress !== null && $all !== [] && ($properties === null || in_array('progress', $properties, true))
            && ($stores = $this->service->ownerStoreIds($owner)) !== null) {
            $progress = $this->progress->of($stores['tenant'], $stores['mailbox']);
        }
        $list = [];
        $notFound = [];
        foreach ($ids === null ? array_keys($byId) : array_values(array_unique($ids)) as $id) {
            $id = (string) $id;
            if (isset($byId[$id])) {
                $list[] = self::object($byId[$id], $properties, $progress[$id] ?? null);
            } else {
                $notFound[] = $id;
            }
        }
        return ['accountId' => $accountId, 'state' => self::state($all), 'list' => $list, 'notFound' => $notFound];
    }

    /**
     * @param array<string, mixed> $args
     * @return array<string, mixed>
     */
    private function set(Actor $owner, array $args): array
    {
        $accountId = self::arguments($args, ['accountId', 'ifInState', 'create', 'update', 'destroy', 'onDestroyKeepMail']);
        $create = self::map($args, 'create');
        $update = self::map($args, 'update');
        $destroy = $args['destroy'] ?? [];
        if (!is_array($destroy) || !array_is_list($destroy) || !array_all($destroy, static fn (mixed $v): bool => is_string($v))) {
            throw new LinkedAccountJmapError('invalidArguments', 'destroy is null or a list of linked account ids.');
        }
        if (count($create) + count($update) + count($destroy) > self::MAX_IN_SET) {
            throw new LinkedAccountJmapError('requestTooLarge', 'At most ' . self::MAX_IN_SET . ' creates, updates and destroys in one LinkedAccount/set.');
        }
        $dials = count($create) + count(array_filter($update, static fn (mixed $p): bool => is_array($p) && array_intersect_key($p, self::DIALLING) !== []));
        if ($dials > self::MAX_DIALS_IN_SET) {
            throw new LinkedAccountJmapError('requestTooLarge', 'One LinkedAccount/set may add, or change the login or the servers of, one linked account: each is tested by logging in, which takes a while.');
        }
        $keepMail = $args['onDestroyKeepMail'] ?? null;
        if ($destroy !== [] && !is_bool($keepMail)) {
            throw new LinkedAccountJmapError('invalidArguments', 'A destroy needs onDestroyKeepMail: true keeps the mail copied so far in a folder of this mailbox, false deletes it.');
        }
        if ($keepMail !== null && !is_bool($keepMail)) {
            throw new LinkedAccountJmapError('invalidArguments', 'onDestroyKeepMail is true or false.');
        }
        $oldState = self::state($this->service->listAsOwner($owner));
        if (array_key_exists('ifInState', $args) && $args['ifInState'] !== null && $args['ifInState'] !== $oldState) {
            throw new LinkedAccountJmapError('stateMismatch', 'The linked accounts changed since that state. Load them again.');
        }

        $created = $notCreated = $updated = $notUpdated = $notDestroyed = [];
        $destroyed = [];
        foreach ($create as $cid => $object) {
            try {
                $created[(string) $cid] = self::object($this->service->createAsOwner($owner, self::input($object, true)), null);
            } catch (LinkedAccountJmapError $e) {
                $notCreated[(string) $cid] = $e->toJmap();
            } catch (Failure $f) {
                $notCreated[(string) $cid] = self::setError($f)->toJmap();
            }
        }
        foreach ($update as $id => $patch) {
            try {
                $this->update($owner, (string) $id, $patch);
                $updated[(string) $id] = null;
            } catch (LinkedAccountJmapError $e) {
                $notUpdated[(string) $id] = $e->toJmap();
            } catch (Failure $f) {
                $notUpdated[(string) $id] = self::setError($f)->toJmap();
            }
        }
        foreach (array_values(array_unique($destroy)) as $id) {
            try {
                $this->service->deleteAsOwner($owner, (string) $id, (bool) $keepMail);
                $destroyed[] = (string) $id;
            } catch (Failure $f) {
                $notDestroyed[(string) $id] = self::setError($f)->toJmap();
            }
        }
        return [
            'accountId' => $accountId,
            'oldState' => $oldState,
            'newState' => self::state($this->service->listAsOwner($owner)),
            'created' => self::objectOrNull($created),
            'updated' => self::objectOrNull($updated),
            'destroyed' => $destroyed === [] ? null : $destroyed,
            'notCreated' => self::objectOrNull($notCreated),
            'notUpdated' => self::objectOrNull($notUpdated),
            'notDestroyed' => self::objectOrNull($notDestroyed),
        ];
    }

    /**
     * One update: the fields first (a change of the login or a server is tested first, as L1's update is), then the
     * state, `paused` as L1's pause and `active` as its resume. A resume that cannot be (no kept password and none in
     * the patch) is refused before anything changes.
     */
    private function update(Actor $owner, string $id, mixed $patch): void
    {
        if (!is_array($patch)) {
            throw new LinkedAccountJmapError('invalidPatch', 'An update is an object of the properties to change.');
        }
        $current = $this->find($owner, $id);
        $state = null;
        if (array_key_exists('state', $patch)) {
            $state = $patch['state'];
            unset($patch['state']);
            if ($state !== LinkedAccount::ACTIVE && $state !== LinkedAccount::PAUSED) {
                throw new LinkedAccountJmapError('invalidProperties', 'The state is active or paused.', ['state']);
            }
        }
        $input = self::input($patch, false);
        if ($state === LinkedAccount::ACTIVE && $current->state === LinkedAccount::PAUSED && $current->isOAuth() && ($current->stateReason === LinkedAccount::SIGN_IN_AGAIN || !$current->credentialsHeld)) {
            throw new LinkedAccountJmapError('signInAgain', 'Google no longer takes this account\'s sign-in. Sign in with Google again (LinkedAccount/signIn with its id).');
        }
        if ($state === LinkedAccount::ACTIVE && $current->state === LinkedAccount::PAUSED && !$current->credentialsHeld && !isset($input['password'])) {
            throw new LinkedAccountJmapError('noPassword', 'This linked account keeps no password. Give the password again with the change, then resume it.', ['password']);
        }
        if ($input !== []) {
            $this->service->updateAsOwner($owner, $id, $input);
        }
        if ($state === LinkedAccount::PAUSED) {
            $this->service->pauseAsOwner($owner, $id);
        } elseif ($state === LinkedAccount::ACTIVE && $current->state === LinkedAccount::PAUSED) {
            $this->service->resumeAsOwner($owner, $id);
        }
    }

    /**
     * @param array<string, mixed> $args
     * @return array<string, mixed>
     */
    private function check(Actor $owner, array $args): array
    {
        $accountId = self::arguments($args, ['accountId', 'account', 'id']);
        $account = $args['account'] ?? null;
        $id = $args['id'] ?? null;
        if (($account === null) === ($id === null) || ($account !== null && !is_array($account)) || ($id !== null && !is_string($id))) {
            throw new LinkedAccountJmapError('invalidArguments', 'Give either account, a linked account to test before it is saved, or id, a saved one.');
        }
        try {
            if (is_string($id)) {
                $this->find($owner, $id, 'invalidArguments');
                $saved = $this->service->checkSavedAsOwner($owner, $id)->toApi()['last_check'];
                if (!is_array($saved)) {
                    throw new LinkedAccountJmapError('serverFail', 'The test was made but its outcome could not be read.');
                }
                return ['accountId' => $accountId, 'check' => ['ok' => $saved['ok'], 'imap' => $saved['imap'], 'smtp' => $saved['smtp']]];
            }
            try {
                $input = self::input($account, true);
            } catch (LinkedAccountJmapError $e) {
                throw new LinkedAccountJmapError('invalidArguments', $e->description, $e->properties);
            }
            $result = $this->service->checkAsOwner($owner, $input)->toApi();
            return ['accountId' => $accountId, 'check' => ['ok' => $result['ok'], 'imap' => $result['imap'], 'smtp' => $result['smtp']]];
        } catch (Failure $f) {
            if ($f->status === 422) {
                $e = self::setError($f);
                throw new LinkedAccountJmapError('invalidArguments', $e->description, $e->properties);
            }
            throw self::methodError($f);
        }
    }

    /**
     * LinkedAccount/lookup (#1840): the servers the preset mailkern would use for an address, so the form can show the
     * ones that are not this installation's before the password is sent. `servers` is null when none were found; its
     * `source` is here, autoconfig or srv. It says nothing of whether the mailbox exists.
     *
     * @param array<string, mixed> $args
     * @return array<string, mixed>
     */
    private function lookup(Actor $owner, array $args): array
    {
        $accountId = self::arguments($args, ['accountId', 'address']);
        $address = $args['address'] ?? null;
        if (!is_string($address)) {
            throw new LinkedAccountJmapError('invalidArguments', 'address is the address to look the servers up for.', ['address']);
        }
        try {
            $found = $this->service->lookupAsOwner($owner, $address);
        } catch (Failure $f) {
            if ($f->status !== 422) {
                throw $f;
            }
            $e = self::setError($f);
            throw new LinkedAccountJmapError($e->type === 'invalidProperties' ? 'invalidArguments' : $e->type, $e->description, $e->properties);
        }
        return ['accountId' => $accountId, 'servers' => $found === null ? null : ['source' => $found->source, 'imap' => $found->imap, 'smtp' => $found->smtp]];
    }

    /**
     * LinkedAccount/signIn (#1036): start a Google sign-in, for a new account (`account`: address, and optionally
     * displayName and historyMonths) or an existing one (`id`), with the person's OAuth client (clientId and
     * clientSecret; signing in again may leave both out to use the account's own). The answer is the Google address
     * to open in the browser, and the sign-in's id for LinkedAccount/signInStatus.
     *
     * @param array<string, mixed> $args
     * @return array<string, mixed>
     */
    private function signIn(Actor $owner, array $args): array
    {
        $accountId = self::arguments($args, ['accountId', 'account', 'id', 'clientId', 'clientSecret', 'calendar']);
        $oauth = $this->oauth ?? throw new LinkedAccountJmapError('serverUnavailable', 'Google sign-in is not available on this server.');
        $account = $args['account'] ?? null;
        $id = $args['id'] ?? null;
        if (($account === null) === ($id === null) || ($account !== null && (!is_array($account) || ($account !== [] && array_is_list($account)))) || ($id !== null && !is_string($id))) {
            throw new LinkedAccountJmapError('invalidArguments', 'Give either account, the account to link (address, and optionally displayName and historyMonths), or id, a linked account to sign in again.');
        }
        $input = [];
        if (is_array($account)) {
            $bad = [];
            foreach ($account as $key => $value) {
                if (isset(self::SIGN_IN_FIELDS[(string) $key])) {
                    $input[self::SIGN_IN_FIELDS[(string) $key]] = $value;
                } else {
                    $bad[] = 'account/' . $key;
                }
            }
            if ($bad !== []) {
                throw new LinkedAccountJmapError('invalidArguments', 'A Google sign-in takes address, displayName and historyMonths; its servers are Gmail\'s.', $bad);
            }
        } else {
            $this->find($owner, (string) $id, 'invalidArguments');
            $input['linked_account'] = $id;
        }
        foreach (['clientId' => 'client_id', 'clientSecret' => 'client_secret', 'calendar' => 'calendar'] as $jmap => $field) {
            if (array_key_exists($jmap, $args)) {
                $input[$field] = $args[$jmap];
            }
        }
        try {
            $started = $oauth->start($owner, $input);
        } catch (Failure $f) {
            if ($f->status === 422 || $f->status === 409) {
                $e = self::setError($f);
                $properties = array_map(static fn (string $p): string => match ($p) {
                    'client_id' => 'clientId', 'client_secret' => 'clientSecret', 'linked_account', 'linkedAccount' => 'id',
                    'address', 'displayName', 'historyMonths' => "account/$p",
                    default => $p,
                }, $e->properties);
                throw new LinkedAccountJmapError($e->type === 'invalidProperties' ? 'invalidArguments' : $e->type, str_replace(['client_id', 'client_secret'], ['clientId', 'clientSecret'], $e->description), $properties);
            }
            throw self::methodError($f);
        }
        return ['accountId' => $accountId, 'signInId' => $started['sign_in'], 'url' => $started['url'], 'expiresAt' => $started['expires_at']];
    }

    /**
     * LinkedAccount/signInStatus (#1036): where a sign-in stands. state is pending, linked (with linkedAccountId) or
     * failed (with reason and description, in words for the person).
     *
     * @param array<string, mixed> $args
     * @return array<string, mixed>
     */
    private function signInStatus(Actor $owner, array $args): array
    {
        $accountId = self::arguments($args, ['accountId', 'signInId']);
        $oauth = $this->oauth ?? throw new LinkedAccountJmapError('serverUnavailable', 'Google sign-in is not available on this server.');
        $signInId = $args['signInId'] ?? null;
        if (!is_string($signInId) || $signInId === '' || strlen($signInId) > 40) {
            throw new LinkedAccountJmapError('invalidArguments', 'signInId is the id LinkedAccount/signIn answered.');
        }
        try {
            $status = $oauth->status($owner, $signInId);
        } catch (Failure $f) {
            if ($f->status === 404) {
                throw new LinkedAccountJmapError('invalidArguments', 'This mailbox has no sign-in with that id (an ended one is kept for an hour).', ['signInId']);
            }
            throw self::methodError($f);
        }
        return ['accountId' => $accountId, 'signInId' => $signInId, 'state' => $status['state'], 'linkedAccountId' => $status['linked_account'], 'reason' => $status['reason'], 'description' => $status['message']];
    }

    /** One of the owner's linked accounts, or the error $type (notFound for a SetError). */
    private function find(Actor $owner, string $id, string $type = 'notFound'): LinkedAccount
    {
        foreach ($this->service->listAsOwner($owner) as $a) {
            if ($a->publicId === $id) {
                return $a;
            }
        }
        throw new LinkedAccountJmapError($type, 'This mailbox has no linked account with that id.');
    }

    /**
     * A create (or test) or an update in L1's names. A property the client may not write is invalidProperties, with
     * every such property named.
     *
     * @return array<string, mixed>
     */
    private static function input(mixed $object, bool $create): array
    {
        if (!is_array($object) || ($object !== [] && array_is_list($object))) {
            throw new LinkedAccountJmapError('invalidProperties', 'A linked account is an object.');
        }
        $out = [];
        $bad = [];
        foreach ($object as $key => $value) {
            $key = (string) $key;
            if (isset(self::WRITABLE[$key]) && ($create || $key !== 'address')) {
                if (($key === 'imap' || $key === 'smtp') && is_array($value) && ($value === [] || !array_is_list($value))) {
                    $server = [];
                    foreach ($value as $k => $v) {
                        $server[self::SERVER_FIELDS[(string) $k] ?? (string) $k] = $v;
                    }
                    $value = $server;
                }
                $out[self::WRITABLE[$key]] = $value;
            } elseif (!$create && isset(self::UPDATE_ONLY[$key])) {
                $out[self::UPDATE_ONLY[$key]] = $value;
            } elseif (!$create && $key === 'calendar/enabled') {
                $out['calendar'] = ['enabled' => $value];
            } elseif ($key === 'auth' && $value === LinkedAccount::AUTH_PASSWORD) {
                continue; // the way this method signs in, so naming it changes nothing
            } elseif ($key === 'auth' && $value === LinkedAccount::AUTH_OAUTH) {
                throw new LinkedAccountJmapError('invalidProperties', 'An account that signs in with Google is made by LinkedAccount/signIn, not by LinkedAccount/set.', ['auth']);
            } else {
                $bad[] = $key;
            }
        }
        if ($bad !== []) {
            $what = in_array('address', $bad, true) && !$create ? 'The address of a linked account cannot change: another address is another linked account.' : 'These properties cannot be set: ' . implode(', ', array_map(self::quoted(...), $bad)) . '.';
            throw new LinkedAccountJmapError('invalidProperties', $what, $bad);
        }
        return $out;
    }

    /**
     * A LinkedAccount as JMAP shows it: never the password.
     *
     * @param list<string>|null $properties
     * @param array{state: string, pulled: int, total: ?int, lastSync: ?string}|null $progress how far it has got, null when not known
     */
    private static function object(LinkedAccount $a, ?array $properties, ?array $progress = null): array
    {
        $api = $a->toApi();
        $all = [
            'id' => $a->publicId,
            'address' => $a->address,
            'displayName' => $a->displayName,
            'preset' => $a->preset,
            'username' => $a->username,
            'imap' => $a->imap(),
            'smtp' => $a->smtp(),
            'auth' => $a->auth,
            'oauthClientId' => $a->isOAuth() ? $a->oauthClientId : null,
            'credentialsHeld' => $a->credentialsHeld,
            'historyMonths' => $a->historyMonths,
            'state' => $a->state,
            'stateReason' => $a->stateReason,
            'lastCheck' => $api['last_check'],
            'mailAccountId' => $a->mailAccountId(),
            'progress' => $progress,
            'calendar' => LinkedAccountCalendar::of($a),
        ];
        if ($properties === null) {
            return $all;
        }
        return array_intersect_key($all, array_flip(['id', ...$properties]));
    }

    /** The state of the mailbox's linked accounts: changes with any create, change or removal. @param list<LinkedAccount> $all */
    private static function state(array $all): string
    {
        $parts = array_map(static fn (LinkedAccount $a): string => $a->publicId . ':' . $a->version, $all);
        return substr(hash('sha256', 'mailkern linked accounts v1' . "\x00" . implode(',', $parts)), 0, 16);
    }

    /**
     * Checks that no argument but $known is given, and answers accountId (mk-mail has checked that it is the session's
     * own account).
     *
     * @param array<string, mixed> $args
     * @param list<string> $known
     */
    private static function arguments(array $args, array $known): string
    {
        foreach (array_keys($args) as $key) {
            if (!in_array((string) $key, $known, true)) {
                throw new LinkedAccountJmapError('invalidArguments', 'Unknown argument ' . self::quoted((string) $key) . '.');
            }
        }
        $accountId = $args['accountId'] ?? null;
        if (!is_string($accountId) || $accountId === '') {
            throw new LinkedAccountJmapError('invalidArguments', 'accountId is required.');
        }
        return $accountId;
    }

    /** @param array<string, mixed> $args @return array<array-key, mixed> */
    private static function map(array $args, string $name): array
    {
        $value = $args[$name] ?? [];
        if (!is_array($value) || ($value !== [] && array_is_list($value))) {
            throw new LinkedAccountJmapError('invalidArguments', "$name is null or an object.");
        }
        return $value;
    }

    /** @param array<array-key, mixed> $map */
    private static function objectOrNull(array $map): ?object
    {
        return $map === [] ? null : (object) $map;
    }

    /** A refusal of one create, update or destroy, as the contract's SetError. */
    private static function setError(Failure $f): LinkedAccountJmapError
    {
        $detail = self::said($f->detail);
        switch ($f->status) {
            case 422:
                /** @var list<array{pointer: string, code: string, message: string}> $errors */
                $errors = $f->extra['errors'] ?? [];
                foreach (self::REASON_TYPES as $code => $type) {
                    $hits = array_values(array_filter($errors, static fn (array $e): bool => $e['code'] === $code));
                    if ($hits !== []) {
                        return new LinkedAccountJmapError($type, self::said($hits[0]['message']), array_values(array_unique(array_map(static fn (array $e): string => self::pointer($e['pointer']), $hits))));
                    }
                }
                $messages = array_values(array_unique(array_map(static fn (array $e): string => self::said($e['message']), $errors)));
                return new LinkedAccountJmapError('invalidProperties', implode(' ', $messages), array_values(array_unique(array_map(static fn (array $e): string => self::pointer($e['pointer']), $errors))));
            case 409:
                return match ($f->errorCode) {
                    'limit_reached' => new LinkedAccountJmapError('limitReached', $detail),
                    'already_linked' => new LinkedAccountJmapError('alreadyLinked', $detail, ['address']),
                    'no_password' => new LinkedAccountJmapError('noPassword', $detail, ['password']),
                    LinkedAccount::SIGN_IN_AGAIN => new LinkedAccountJmapError('signInAgain', $detail),
                    LinkedAccountCalendar::SIGN_IN_NEEDED => new LinkedAccountJmapError('calendarSignInNeeded', $detail, ['calendar']),
                    'over_quota' => new LinkedAccountJmapError('overQuota', $detail),
                    'not_paused' => new LinkedAccountJmapError('invalidProperties', $detail, ['state']),
                    default => new LinkedAccountJmapError('forbidden', $detail),
                };
            case 404:
                return new LinkedAccountJmapError('notFound', 'This mailbox has no linked account with that id.');
            case 503:
                return new LinkedAccountJmapError($f->errorCode === 'server_unreachable' ? 'serverUnreachable' : 'serverUnavailable', $detail);
            case 412:
                return new LinkedAccountJmapError('serverUnavailable', 'The linked account changed meanwhile. Load it again and try once more.');
        }
        return self::methodError($f);
    }

    /** A refusal of the whole call, as a method error (and the types a SetError shares with it). */
    private static function methodError(Failure $f): LinkedAccountJmapError
    {
        $detail = self::said($f->detail);
        return match (true) {
            $f->status === 403 => new LinkedAccountJmapError('forbidden', $detail),
            $f->status === 429 => new LinkedAccountJmapError('rateLimit', $detail, [], max(1, (int) ($f->extra['retry_after'] ?? 60))),
            $f->status === 503 => new LinkedAccountJmapError('serverUnavailable', $detail),
            $f->status === 409 && $f->errorCode === 'no_password' => new LinkedAccountJmapError('noPassword', $detail, ['password']),
            $f->status === 409 && $f->errorCode === LinkedAccount::SIGN_IN_AGAIN => new LinkedAccountJmapError('signInAgain', $detail),
            $f->status === 404 => new LinkedAccountJmapError('invalidArguments', 'This mailbox has no linked account with that id.'),
            default => new LinkedAccountJmapError('serverFail', 'The linked accounts could not be changed now. Try again in a minute.'),
        };
    }

    /** L1's pointer as JMAP names the property: no slash in front, JMAP's names ("/history_months" is historyMonths). */
    private static function pointer(string $pointer): string
    {
        static $names = null;
        $names ??= array_flip(self::WRITABLE) + array_flip(self::SERVER_FIELDS);
        $parts = array_map(static fn (string $p): string => $names[$p] ?? $p, explode('/', ltrim($pointer, '/')));
        return implode('/', $parts);
    }

    /** L1's sentence in JMAP's names: allow_any_port is allowAnyPort here. */
    private static function said(string $text): string
    {
        return str_replace([OutboundProbes::ANY_PORT, 'history_months', 'display_name'], ['allowAnyPort', 'historyMonths', 'displayName'], $text);
    }

    private static function quoted(string $name): string
    {
        return '"' . substr(preg_replace('/[^\x20-\x7e]/', '?', $name) ?? '', 0, 64) . '"';
    }
}
