<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\MailServer\ClientSetup\AppleProfile;
use Mailkern\Shared\QrCode;
use Mailkern\Tenancy\Scope;

/**
 * The mailboxes' own pages beside the shared resource pages (M5.2, work item #445): a mailbox's app passwords, from
 * "App passwords" in its row menu. The list says which device has each and when it last logged in; "Create app
 * password" makes one and shows it once; "Revoke" (in each row's menu, behind a modal) cuts that device off. All
 * through the API (mailbox_app_passwords.*).
 *
 * M5.3 (work item #446): the mailbox's own page, from its address in the list. It shows its settings (logins,
 * protocols, quota, aliases, app passwords) and its sending: the limits with what it used this hour and today, the
 * new recipients against the pause rule, why it is paused for sending, and the last 24 hours (mailboxes.send_usage).
 * From its menu, and from the row menu, each behind a modal that says what happens and carries the version it saw:
 * pause or resume the mailbox (logins), pause or resume its sending, and revoke all its app passwords at once.
 *
 * #782, #1491: for each of the mail server's extensions that keeps a device list (ext API 1.2, setup.devices), while
 * the mailbox has a protocol of that extension, its page lists the devices (extension_devices.list) with the fields
 * and words the extension declares, each with "Remove" behind a modal (extension_devices.delete). The extension's
 * statement stands next to the list.
 *
 * #1467: once the tenant has AI assist, the page says whether the mailbox's user has it on or turned it off for
 * themselves (mailbox_ai.get), read only: it is the user's choice.
 */
final class MailboxPages
{
    /** The API's limit (409 limit_reached past it); the page hides the form at it. A UI test keeps the two equal. */
    public const int MAX_APP_PASSWORDS = 10;
    public const array STATE_LABELS = ['active' => 'Active', 'paused' => 'Paused'];

    public function __construct(
        private readonly ResourcePages $mailboxes,
        private readonly Pages $pages,
        /** The mail server's extensions (#1491): their device lists; none without them. */
        private readonly ?\Mailkern\MailServer\Extensions\MailServerExtensions $extensions = null,
    ) {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        $mailbox = $this->mailboxes->definition()->routeBase . '/{mailbox}';
        $base = "$mailbox/app-passwords";
        return [
            ['GET', $mailbox, 'show'],
            ['GET', "$mailbox/state", 'stateModal'],
            ['POST', "$mailbox/state", 'state'],
            ['GET', "$mailbox/sending", 'sendingModal'],
            ['POST', "$mailbox/sending", 'sending'],
            ['GET', "$mailbox/setup", 'setup'],
            ['POST', "$mailbox/setup", 'createProfileLink'],
            ['GET', $base, 'appPasswords'],
            ['POST', $base, 'createAppPassword'],
            ['GET', "$base/revoke-all", 'revokeAllModal'],
            ['POST', "$base/revoke-all", 'revokeAll'],
            ['GET', "$base/{app_password}/revoke", 'revokeModal'],
            ['POST', "$base/{app_password}/revoke", 'revoke'],
            ['GET', "$mailbox/extensions/{extension}/devices/{device}/remove", 'removeDeviceModal'],
            ['POST', "$mailbox/extensions/{extension}/devices/{device}/remove", 'removeDevice'],
            ['GET', '/tenants/{tenant}/mail-defaults', 'defaults'],
            ['POST', '/tenants/{tenant}/mail-defaults', 'saveDefaults'],
        ];
    }

    /** The Mail defaults card's fields (#1550): blank is no default. */
    private const array DEFAULT_FIELDS = [
        ['name' => 'bytes', 'in' => 'quota', 'label' => 'Default quota in bytes', 'type' => 'text', 'max' => 16, 'placeholder' => '10737418240 (10 GiB)', 'help' => 'What a new mailbox or shared mailbox gets when it is created without a quota of its own. Empty for none. 10737418240 is 10 GiB; at most 1 TiB, and not above the mail storage cap.'],
        ['name' => 'messages', 'in' => 'quota', 'label' => 'Default quota in messages', 'type' => 'text', 'max' => 9, 'help' => 'Empty for none; at most 10,000,000, and not above the cap on stored messages.'],
    ];

    /**
     * The tenant's Mail defaults (#1550, decision Q3), from the Mailboxes page: the default quota a new mailbox gets,
     * which the owners set (tenants.mail_defaults_update, mailboxes:write), and the tenant's mail storage cap, read only
     * here: operators set it on the tenant's form, a parent on its child tenant's. Anyone with mailboxes:read sees it.
     *
     * @param array<string, string> $params
     * @param ?array<string, mixed> $values the form as sent, after a refusal
     * @param array<string, string> $errors
     */
    public function defaults(Request $r, array $params, UiContext $ctx, ?array $values = null, array $errors = [], int $status = 200): Response
    {
        $read = $ctx->call('tenants.mail_defaults_get', ['tenant' => $params['tenant']]);
        if (!$read->ok()) {
            return $this->pages->failure($ctx, $read);
        }
        $parent = $this->pages->tenantContext($ctx, $params['tenant'], 'mailboxes');
        $tenant = (array) $read->body;
        $limits = (array) ($tenant['limits'] ?? []);
        $base = '/tenants/' . rawurlencode($params['tenant']);
        return $this->pages->page($ctx, 'mailboxes/defaults.twig', [
            'title' => 'Mail defaults',
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
            'parent' => $parent,
            'fields' => self::DEFAULT_FIELDS,
            'values' => $values ?? FormInput::fromResource(['quota' => (array) ($tenant['mail_default_quota'] ?? [])], self::DEFAULT_FIELDS),
            'errors' => $errors,
            'current' => ['bytes' => $tenant['mail_default_quota']['bytes'] ?? null, 'messages' => $tenant['mail_default_quota']['messages'] ?? null],
            'can_write' => $ctx->can(Scope::MAILBOXES_WRITE, $params['tenant']),
            'cap' => ['bytes' => $limits['mail_storage_bytes'] ?? null, 'messages' => $limits['mail_storage_messages'] ?? null],
            // Who sets the cap: an operator on the tenant's form; the people of a child tenant's parent on the child's.
            'edit_cap_href' => $ctx->user->operator ? "$base/edit" : null,
            'usage_href' => "$base/usage",
            'action' => "$base/mail-defaults",
            'back' => "$base/mailboxes",
        ], $status);
    }

    /** @param array<string, string> $params */
    public function saveDefaults(Request $r, array $params, UiContext $ctx): Response
    {
        $body = FormInput::toBody($r->form, self::DEFAULT_FIELDS, 'edit');
        $result = $ctx->call('tenants.mail_defaults_update', ['tenant' => $params['tenant']], [], $body);
        if ($result->status === 422) {
            return $this->defaults($r, $params, $ctx, $r->form, FormInput::errors($result), 422);
        }
        if (!$result->ok()) {
            return $this->defaults($r, $params, $ctx, $r->form, ['' => (string) ($result->body['detail'] ?? 'The request failed.')], $result->status === 403 ? 403 : 422);
        }
        $this->pages->notify($ctx, 'ok', 'Mail defaults saved. New mailboxes get them; existing mailboxes keep their quota.');
        return Response::redirect('/tenants/' . rawurlencode($params['tenant']) . '/mailboxes');
    }

    /**
     * The mailbox's page (M5.3): its settings and its sending, all from the API.
     *
     * @param array<string, string> $params
     */
    public function show(Request $r, array $params, UiContext $ctx): Response
    {
        $ids = ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']];
        $mailbox = $ctx->call('mailboxes.get', $ids);
        if (!$mailbox->ok()) {
            return $this->pages->failure($ctx, $mailbox);
        }
        $usage = $ctx->call('mailboxes.send_usage', $ids);
        $appPasswords = $ctx->call('mailbox_app_passwords.list', $ids);
        if (!$usage->ok() || !$appPasswords->ok()) {
            return $this->pages->failure($ctx, $usage->ok() ? $appPasswords : $usage);
        }
        $def = $this->mailboxes->definition();
        $at = $def->basePath($params) . '/' . rawurlencode($params['mailbox']);
        $canWrite = $ctx->can($def->scopeFor('write'), $params['tenant']) && $mailbox->body['deleted_at'] === null;
        // #1467: the user's own AI assist switch; the page stands without it
        $ai = $ctx->call('mailbox_ai.get', $ids);
        return $this->pages->page($ctx, 'mailboxes/show.twig', [
            'ai' => $ai->ok() ? $ai->body : null,
            'device_lists' => $this->deviceLists($ctx, $ids, $mailbox->body['protocols'] ?? []),
            'title' => (string) $mailbox->body['address'],
            'mailbox' => $mailbox->body,
            'usage' => $usage->body,
            'app_password_count' => count($appPasswords->body['data'] ?? []),
            'state_labels' => self::STATE_LABELS,
            'base' => $def->basePath($params),
            'at' => $at,
            'can_write' => $canWrite,
            // V5: the sent messages refused for a virus link to their traces, for those who may read them
            'traces_href' => $ctx->can(Scope::MAIL_TRACES_READ, $params['tenant']) ? '/tenants/' . rawurlencode($params['tenant']) . '/mail-traces' : null,
            'spam_href' => $ctx->can(Scope::SPAM_READ, $params['tenant'])
                ? '/tenants/' . rawurlencode($params['tenant']) . '/spam?' . http_build_query(['mailbox' => $params['mailbox']]) : null,
            'actions' => $canWrite ? self::actions($mailbox->body, $at, 'page') : [],
            // M7.7: the mailbox's own calendar and contacts, for those who hold the scopes (the tenant's owners).
            'calendar_href' => $ctx->can(Scope::CALENDARS_READ, $params['tenant']) ? "$at/calendar" : null,
            'contacts_href' => $ctx->can(Scope::CONTACTS_READ, $params['tenant']) ? "$at/contacts" : null,
            'notes_href' => $ctx->can(Scope::NOTES_READ, $params['tenant']) ? "$at/notes" : null,
            // M8.5 slice I4: importing mail into it, for the tenant's owners
            'import_href' => $ctx->can(Scope::MAILBOX_IMPORTS_READ, $params['tenant']) ? "$at/import" : null,
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'mailboxes'),
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
        ]);
    }

    /**
     * "Set up on a phone or computer" (work item #728): the Apple profile through a one-time link with its QR code,
     * and the values to type into any other program, each with a copy button. All from mailbox_setup.*.
     *
     * @param array<string, string> $params
     * @param array<string, mixed> $extra
     */
    public function setup(Request $r, array $params, UiContext $ctx, array $extra = []): Response
    {
        $ids = ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']];
        $mailbox = $ctx->call('mailboxes.get', $ids);
        if (!$mailbox->ok()) {
            return $this->pages->failure($ctx, $mailbox);
        }
        $setup = $ctx->call('mailbox_setup.get', $ids);
        if (!$setup->ok()) {
            return $this->pages->failure($ctx, $setup);
        }
        $def = $this->mailboxes->definition();
        $at = $this->mailboxAt($params);
        return $this->pages->page($ctx, 'mailboxes/setup.twig', $extra + [
            'title' => 'Set up ' . $mailbox->body['address'],
            'mailbox' => $mailbox->body,
            'setup' => $setup->body,
            'holds' => AppleProfile::sentence($setup->body['profile']['holds'] ?? []),
            'base' => $def->basePath($params),
            'at' => $at,
            'can_write' => $ctx->can($def->scopeFor('write'), $params['tenant']) && $mailbox->body['deleted_at'] === null,
            'device' => 'iPhone',
            'error' => null,
            'link' => null,
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'mailboxes'),
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
        ], $extra['status'] ?? 200);
    }

    /**
     * Make a one-time profile link and show it with its QR code, at once and only here (no redirect): it is a way in
     * for 10 minutes.
     *
     * @param array<string, string> $params
     */
    public function createProfileLink(Request $r, array $params, UiContext $ctx): Response
    {
        $device = $r->formString('device');
        // #1420: which button, when an extension offers a kind of its own; the API's default otherwise
        $kind = $r->formString('kind');
        $body = ['device' => $device] + ($kind === '' ? [] : ['kind' => $kind]);
        $result = $ctx->call('mailbox_setup.profile_link', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']], [], $body);
        $get = new Request('GET', $r->path, $r->requestId, $r->headers);
        if (!$result->ok() && !in_array($result->status, [409, 422], true)) {
            return $this->pages->failure($ctx, $result);
        }
        if (!$result->ok()) {
            $error = FormInput::errors($result);
            return $this->setup($get, $params, $ctx, ['device' => $device, 'error' => $error['device'] ?? $error[''] ?? reset($error), 'status' => $result->status]);
        }
        $url = is_string($result->body['url'] ?? null) ? (string) $result->body['url'] : self::origin($r) . (string) $result->body['path'];
        $qr = QrCode::encode($url);
        return $this->setup($get, $params, $ctx, ['device' => $device, 'link' => [
            'url' => $url,
            'qr_path' => $qr->path(),
            'qr_size' => $qr->viewSize(),
            'expires_at' => (string) $result->body['expires_at'],
            'device' => (string) $result->body['device'],
            'app_password_name' => (string) $result->body['app_password_name'],
            'kind' => (string) ($result->body['kind'] ?? AppleProfile::SEPARATE),
            'sentence' => (string) ($result->body['sentence'] ?? ''),
        ]]);
    }

    /** The scheme and host this page was asked on, for a link the phone opens when no public address is configured. */
    private static function origin(Request $r): string
    {
        $host = strtolower(trim((string) $r->header('host')));
        if (preg_match('/^[a-z0-9.-]+(:\d{1,5})?$|^\[[0-9a-f:]+\](:\d{1,5})?$/', $host) !== 1) {
            $host = 'localhost';
        }
        $proto = strtolower(trim((string) $r->header('x-forwarded-proto')));
        $local = preg_match('/^(localhost|127\.\d+\.\d+\.\d+|\[::1\])(:\d+)?$/', $host) === 1;
        $scheme = in_array($proto, ['http', 'https'], true) ? $proto : ($local ? 'http' : 'https');
        return $scheme . '://' . $host;
    }

    /**
     * The switches of a live mailbox, for its row menu and its page's menu: logins, sending, all app passwords.
     *
     * @param array<string, mixed> $mailbox
     * @return list<array{key: string, label: string, modal: string, danger: bool}>
     */
    public static function actions(array $mailbox, string $at, string $from): array
    {
        $active = ($mailbox['state'] ?? 'active') === 'active';
        $sendingPaused = ($mailbox['sending_paused'] ?? false) === true;
        return [
            ['key' => 'state', 'label' => $active ? 'Pause mailbox' : 'Resume mailbox', 'modal' => "$at/state?from=$from", 'danger' => $active],
            ['key' => 'sending', 'label' => $sendingPaused ? 'Resume sending' : 'Pause sending', 'modal' => "$at/sending?from=$from", 'danger' => !$sendingPaused],
            ['key' => 'revoke-all', 'label' => 'Revoke all app passwords', 'modal' => "$at/app-passwords/revoke-all?from=$from", 'danger' => true],
        ];
    }

    /**
     * Pause or resume the mailbox's logins: the modal says what happens, and on pausing offers to revoke its app
     * passwords too (the design's one action for a mailbox thought misused).
     *
     * @param array<string, string> $params
     */
    public function stateModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('mailboxes.get', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']]);
        $count = $current->ok() ? $ctx->call('mailbox_app_passwords.list', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']]) : null;
        return $this->pages->fragment($ctx, 'modals/mailbox_action.twig', [
            'kind' => 'state',
            'name' => $current->ok() ? (string) $current->body['address'] : '',
            'pause' => $current->ok() && $current->body['state'] === 'active',
            'app_password_count' => $count !== null && $count->ok() ? count($count->body['data'] ?? []) : 0,
            'version' => $current->ok() ? (int) $current->body['version'] : 0,
            'error' => $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.'),
            'action' => $this->mailboxAt($params) . '/state',
            'back' => $this->opener($r, $params),
        ]);
    }

    /** @param array<string, string> $params */
    public function state(Request $r, array $params, UiContext $ctx): Response
    {
        $want = $r->formString('state');
        if (!in_array($want, ['active', 'paused'], true)) {
            $this->pages->notify($ctx, 'error', 'Choose whether to pause or resume the mailbox.');
            return Response::redirect($this->back($r, $params));
        }
        $ids = ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']];
        $result = $ctx->call('mailboxes.update', $ids, [], ['state' => $want], ['if-match' => '"v' . (int) $r->formString('_version') . '"']);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
            return Response::redirect($this->back($r, $params));
        }
        $text = $want === 'paused'
            ? 'Mailbox paused: within five minutes it can no longer log in. Mail for it still arrives.'
            : 'Mailbox resumed: it logs in again with its password and app passwords.';
        if ($want === 'paused' && $r->formString('revoke_app_passwords') === '1') {
            $revoked = $ctx->call('mailbox_app_passwords.revoke_all', $ids);
            $text .= $revoked->ok() ? ' ' . self::revokedText((int) $revoked->body['revoked']) : ' Its app passwords were not revoked: ' . (string) ($revoked->body['detail'] ?? 'that did not work.');
        }
        $this->pages->notify($ctx, 'ok', $text);
        return Response::redirect($this->back($r, $params));
    }

    /** Pause or resume the mailbox's sending to other domains. @param array<string, string> $params */
    public function sendingModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('mailboxes.get', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']]);
        return $this->pages->fragment($ctx, 'modals/mailbox_action.twig', [
            'kind' => 'sending',
            'name' => $current->ok() ? (string) $current->body['address'] : '',
            'pause' => $current->ok() && $current->body['sending_paused'] === false,
            'reason' => $current->ok() ? $current->body['sending_paused_reason'] : null,
            'version' => $current->ok() ? (int) $current->body['version'] : 0,
            'error' => $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.'),
            'action' => $this->mailboxAt($params) . '/sending',
            'back' => $this->opener($r, $params),
        ]);
    }

    /** @param array<string, string> $params */
    public function sending(Request $r, array $params, UiContext $ctx): Response
    {
        $want = $r->formString('sending');
        if (!in_array($want, ['pause', 'resume'], true)) {
            $this->pages->notify($ctx, 'error', 'Choose whether to pause or resume sending.');
            return Response::redirect($this->back($r, $params));
        }
        $result = $ctx->call('mailboxes.update', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']], [], ['sending_paused' => $want === 'pause'], ['if-match' => '"v' . (int) $r->formString('_version') . '"']);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
        } else {
            $this->pages->notify($ctx, 'ok', $want === 'pause'
                ? 'Sending paused: the mailbox sends nothing to other domains until it is resumed. It still logs in and receives mail.'
                : 'Sending resumed: the mailbox sends again, within its limits.');
        }
        return Response::redirect($this->back($r, $params));
    }

    /** @param array<string, string> $params */
    public function revokeAllModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('mailboxes.get', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']]);
        $list = $current->ok() ? $ctx->call('mailbox_app_passwords.list', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']]) : $current;
        return $this->pages->fragment($ctx, 'modals/mailbox_action.twig', [
            'kind' => 'revoke-all',
            'name' => $current->ok() ? (string) $current->body['address'] : '',
            'app_password_count' => $list->ok() ? count($list->body['data'] ?? []) : 0,
            'error' => $list->ok() ? null : (string) ($list->body['detail'] ?? 'Not found.'),
            'action' => $this->at($params) . '/revoke-all',
            'back' => $this->opener($r, $params),
        ]);
    }

    /** @param array<string, string> $params */
    public function revokeAll(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('mailbox_app_passwords.revoke_all', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']]);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
        } else {
            $this->pages->notify($ctx, 'ok', self::revokedText((int) $result->body['revoked']));
        }
        return Response::redirect($this->back($r, $params));
    }

    private static function revokedText(int $revoked): string
    {
        return match ($revoked) {
            0 => 'It had no app passwords to revoke.',
            1 => 'Its app password is revoked; within five minutes the mail server refuses it.',
            default => "All $revoked of its app passwords are revoked; within five minutes the mail server refuses them.",
        };
    }

    /**
     * Where a switch goes back to: the page it came from when that is one of this mailbox's pages or the list
     * (the form's _back), otherwise the mailbox's page. Never anywhere else.
     *
     * @param array<string, string> $params
     */
    private function back(Request $r, array $params): string
    {
        $list = $this->mailboxes->definition()->basePath($params);
        $page = $this->mailboxAt($params);
        $back = $r->formString('_back');
        return in_array($back, [$list, $page, "$page/app-passwords"], true) ? $back : $page;
    }

    /**
     * The page a modal was opened from (?from=list from the row menu), for its form's _back.
     *
     * @param array<string, string> $params
     */
    private function opener(Request $r, array $params): string
    {
        return ($r->query['from'] ?? '') === 'list' ? $this->mailboxes->definition()->basePath($params) : $this->mailboxAt($params);
    }

    /** @param array<string, string> $params */
    private function mailboxAt(array $params): string
    {
        return $this->mailboxes->definition()->basePath($params) . '/' . rawurlencode($params['mailbox']);
    }

    /**
     * @param array<string, string> $params
     * @param array<string, mixed> $extra
     */
    public function appPasswords(Request $r, array $params, UiContext $ctx, array $extra = []): Response
    {
        $mailbox = $ctx->call('mailboxes.get', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']]);
        if (!$mailbox->ok()) {
            return $this->pages->failure($ctx, $mailbox);
        }
        $list = $ctx->call('mailbox_app_passwords.list', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']]);
        if (!$list->ok()) {
            return $this->pages->failure($ctx, $list);
        }
        $def = $this->mailboxes->definition();
        $at = $this->at($params);
        $items = $list->body['data'] ?? [];
        return $this->pages->page($ctx, 'mailboxes/app_passwords.twig', $extra + [
            'title' => 'App passwords of ' . $mailbox->body['address'],
            'mailbox' => $mailbox->body,
            'items' => $items,
            'max' => self::MAX_APP_PASSWORDS,
            'base' => $def->basePath($params),
            'at' => $at,
            'can_write' => $ctx->can($def->scopeFor('write'), $params['tenant']) && $mailbox->body['deleted_at'] === null,
            'name' => '',
            'error' => null,
            'secret' => null,
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'mailboxes'),
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
        ], $extra['status'] ?? 200);
    }

    /**
     * Make an app password: the answer is the only place its password is, so this page shows it at once (no
     * redirect) and never again.
     *
     * @param array<string, string> $params
     */
    public function createAppPassword(Request $r, array $params, UiContext $ctx): Response
    {
        $name = $r->formString('name');
        $result = $ctx->call('mailbox_app_passwords.create', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']], [], ['name' => $name]);
        $get = new Request('GET', $r->path, $r->requestId);
        if (!$result->ok() && !in_array($result->status, [409, 422], true)) {
            return $this->pages->failure($ctx, $result);
        }
        if (!$result->ok()) {
            // a name the API refused, the most app passwords, or a mailbox deleted meanwhile: said on the form
            $error = FormInput::errors($result);
            return $this->appPasswords($get, $params, $ctx, ['name' => $name, 'error' => $error['name'] ?? $error[''] ?? reset($error), 'status' => $result->status]);
        }
        return $this->appPasswords($get, $params, $ctx, ['secret' => [
            'kind' => 'app_password',
            'value' => (string) $result->body['password'],
            'name' => (string) $result->body['app_password']['name'],
        ]]);
    }

    /** @param array<string, string> $params */
    public function revokeModal(Request $r, array $params, UiContext $ctx): Response
    {
        $list = $ctx->call('mailbox_app_passwords.list', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']]);
        $found = null;
        foreach ($list->ok() ? $list->body['data'] ?? [] : [] as $item) {
            if ($item['id'] === $params['app_password']) {
                $found = $item;
            }
        }
        return $this->pages->fragment($ctx, 'modals/app_password_revoke.twig', [
            'name' => $found === null ? '' : (string) $found['name'],
            'error' => $found === null ? (string) ($list->body['detail'] ?? 'This app password is not there any more.') : null,
            'action' => $this->at($params) . '/' . rawurlencode($params['app_password']) . '/revoke',
        ]);
    }

    /** @param array<string, string> $params */
    public function revoke(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('mailbox_app_passwords.delete', $params);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
        } else {
            $this->pages->notify($ctx, 'ok', 'App password revoked. Within five minutes the mail server refuses it; the device has to be given a new one.');
        }
        return Response::redirect($this->at($params));
    }

    /**
     * The mailbox's device lists (#782, #1491): one per extension that keeps one, while the mailbox has a protocol of
     * that extension. The mail server may not be reachable, which costs the list, not the page.
     *
     * @param array{tenant: string, mailbox: string} $ids
     * @param list<string> $protocols the mailbox's
     * @return list<array<string, mixed>>
     */
    private function deviceLists(UiContext $ctx, array $ids, array $protocols): array
    {
        $out = [];
        foreach ($this->extensions?->deviceLists() ?? [] as $name => $list) {
            $own = $this->extensions?->protocolsOfExtension($name) ?? [];
            if (array_intersect($own, $protocols) === []) {
                continue;
            }
            $statement = null;
            foreach ($own as $p) {
                $statement ??= $this->extensions?->statement($p);
            }
            $result = $ctx->call('extension_devices.list', $ids + ['extension' => $name]);
            $devices = $result->ok() ? $result->body['data'] ?? [] : null;
            $out[] = [
                'extension' => $name,
                'title' => $list['title'],
                'help' => $list['help'],
                'statement' => $statement,
                'name_field' => array_values(array_filter($list['fields'], static fn (array $f): bool => $f['kind'] === 'text'))[0]['key'] ?? null,
                'text_fields' => array_values(array_filter($list['fields'], static fn (array $f): bool => $f['kind'] === 'text')),
                'time_fields' => array_values(array_filter($list['fields'], static fn (array $f): bool => $f['kind'] === 'time')),
                'flag_fields' => array_values(array_filter($list['fields'], static fn (array $f): bool => $f['kind'] === 'flag')),
                'devices' => array_map(static fn (array $d): array => $d + ['name' => self::deviceName($d, $list['fields'])], is_array($devices) ? $devices : []),
                'error' => $devices === null ? (string) ($result->body['detail'] ?? 'The devices could not be read now.') : null,
            ];
        }
        return $out;
    }

    /**
     * "Remove device" (#782), from the device's row on the mailbox page: says what happens before it does, in the
     * extension's words.
     *
     * @param array<string, string> $params
     */
    public function removeDeviceModal(Request $r, array $params, UiContext $ctx): Response
    {
        $list = $ctx->call('extension_devices.list', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox'], 'extension' => $params['extension']]);
        $fields = $this->extensions?->deviceLists()[$params['extension']]['fields'] ?? [];
        $found = null;
        foreach ($list->ok() ? $list->body['data'] ?? [] : [] as $item) {
            if ($item['id'] === strtolower($params['device'])) {
                $found = $item;
            }
        }
        return $this->pages->fragment($ctx, 'modals/extension_device_remove.twig', [
            'name' => $found === null ? '' : self::deviceName($found, $fields),
            'help' => $this->extensions?->deviceLists()[$params['extension']]['help'] ?? '',
            'error' => $found === null ? (string) ($list->body['detail'] ?? 'This device is not there any more.') : null,
            'action' => $this->mailboxAt($params) . '/extensions/' . rawurlencode($params['extension']) . '/devices/' . rawurlencode($params['device']) . '/remove',
        ]);
    }

    /** @param array<string, string> $params */
    public function removeDevice(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('extension_devices.delete', $params);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
        } else {
            $removed = $this->extensions?->deviceLists()[$params['extension']]['removed'] ?? '';
            $this->pages->notify($ctx, 'ok', ($removed === '' ? 'Device removed.' : $removed) . ' Its login still works: to keep it out, revoke its app password too.');
        }
        return Response::redirect($this->mailboxAt($params));
    }

    /**
     * What a device is called on the page: its first text field that has a value, in the extension's order (a name
     * its owner gave it comes first), else its id.
     *
     * @param array<string, mixed> $d an extension_device
     * @param list<array{key: string, label: string, kind: string}> $fields the extension's
     */
    public static function deviceName(array $d, array $fields): string
    {
        foreach ($fields as $f) {
            $v = $d['fields'][$f['key']] ?? null;
            if ($f['kind'] === 'text' && is_string($v) && $v !== '') {
                return $v;
            }
        }
        return (string) ($d['id'] ?? '');
    }

    /** @param array<string, string> $params */
    private function at(array $params): string
    {
        return $this->mailboxes->definition()->basePath($params) . '/' . rawurlencode($params['mailbox']) . '/app-passwords';
    }
}
