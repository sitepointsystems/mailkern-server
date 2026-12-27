<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Response;

/** Rendering shared by every page: the layout's context (navigation, toasts, CSRF) and error pages. */
final class Pages
{
    /** The discs behind a person's initials when they have no picture: one of these, always the same for them. */
    private const array AVATAR_TONES = ['blue', 'teal', 'green', 'amber', 'orange', 'rose', 'violet', 'slate'];

    public function __construct(private readonly View $view, private readonly Flash $flash, private readonly ?RecentTenants $recent = null)
    {
    }

    /** @param array<string, mixed> $vars */
    public function page(UiContext $ctx, string $template, array $vars, int $status = 200): Response
    {
        return Response::html($this->view->render($template, $vars + $this->layout($ctx, $vars)), $status);
    }

    /**
     * A modal's content, loaded into the page by resources/js/app.js, or the answer to a form sent from a
     * modal (422 when it holds the form again with its errors).
     *
     * @param array<string, mixed> $vars
     */
    public function fragment(UiContext $ctx, string $template, array $vars, int $status = 200): Response
    {
        return Response::html($this->view->render($template, $vars + ['csrf' => $ctx->csrf]), $status);
    }

    /** A refusal from the API as a page: 404, 403 and 409 each get their own wording. */
    public function failure(UiContext $ctx, ApiResult $result): Response
    {
        return $this->page($ctx, 'error.twig', [
            'title' => match ($result->status) {
                404 => 'Not found',
                403 => 'Not allowed',
                default => 'That did not work',
            },
            'message' => (string) ($result->body['detail'] ?? $result->body['title'] ?? 'The request failed.'),
            'active_nav' => '',
        ], $result->status >= 400 ? $result->status : 500);
    }

    public function notify(UiContext $ctx, string $kind, string $text): void
    {
        $this->flash->push($ctx->session->id, $kind, $text);
    }

    /** A toast for the next page of a session that is not the request's own: the operator's, after a view-as. */
    public function notifySession(int $sessionId, string $kind, string $text): void
    {
        $this->flash->push($sessionId, $kind, $text);
    }

    /**
     * The banner of a view-as (work item #334): only the two people concerned and when it ends, nothing of any
     * tenant.
     *
     * @return array{user_email: string, operator_email: string, ends: string}|null
     */
    public static function viewAsBanner(UiContext $ctx): ?array
    {
        $viewAs = $ctx->actor->viewAs;
        if ($viewAs === null) {
            return null;
        }
        return [
            'user_email' => $ctx->user->email,
            'operator_email' => $viewAs['operator_email'],
            'ends' => (new \DateTimeImmutable($viewAs['expires_at'], new \DateTimeZone('UTC')))->format('H:i'),
        ];
    }

    /**
     * The tenant a page belongs to, for its breadcrumb and tabs: operators read it through the API
     * and go back to the Tenants page; a member's tenants come with their session. A child tenant's
     * breadcrumb shows its parent to operators and to the parent's members (slice 12), never to the
     * child's own members; the Child tenants tab is there for a top-level tenant only.
     *
     * @return array{id: string, name: string, href: ?string, crumbs: list<array{label: string, href: string}>, role: ?string, tabs: list<array{key: string, label: string, href: string}>, tab: string}|null
     */
    public function tenantContext(UiContext $ctx, string $tenantPublicId, string $tab): ?array
    {
        $crumbs = [];
        if ($ctx->user->operator) {
            $tenant = $ctx->call('tenants.get', ['tenant' => $tenantPublicId]);
            if (!$tenant->ok()) {
                return null;
            }
            $name = (string) $tenant->body['name'];
            $href = '/tenants';
            $role = null;
            $crumbs[] = ['label' => 'Tenants', 'href' => '/tenants'];
            $parentId = $tenant->body['parent_tenant_id'] ?? null;
            $isChild = $parentId !== null;
            if ($isChild) {
                $parent = $ctx->call('tenants.get', ['tenant' => (string) $parentId]);
                $crumbs[] = ['label' => $parent->ok() ? (string) $parent->body['name'] : (string) $parentId, 'href' => '/tenants/' . rawurlencode((string) $parentId) . '/children'];
            }
            if (($tenant->body['deleted_at'] ?? null) === null) {
                $this->recent?->remember($ctx->user->id, $tenantPublicId, $name);
            } else {
                $this->recent?->forget($ctx->user->id, $tenantPublicId);
            }
        } else {
            $tenants = $ctx->memberTenants();
            $mine = $tenants[$tenantPublicId] ?? null;
            if ($mine === null) {
                return null;
            }
            ['name' => $name, 'role' => $role, 'is_child' => $isChild] = $mine;
            $href = null;
            if (!$ctx->actor->isViewAs()) {
                // The tenant they last worked in: its sections fill the left menu on their account pages (#742).
                $this->recent?->remember($ctx->user->id, $tenantPublicId, $name);
            }
            if ($mine['via'] !== null && isset($tenants[$mine['via']])) {
                $crumbs[] = ['label' => $tenants[$mine['via']]['name'], 'href' => '/tenants/' . rawurlencode($mine['via']) . '/children'];
            }
        }
        return ['id' => $tenantPublicId, 'name' => $name, 'href' => $href, 'crumbs' => $crumbs, 'role' => $role, 'is_child' => $isChild, 'tabs' => Definitions::tenantTabs($tenantPublicId, !$isChild), 'tab' => $tab, 'usage' => $this->usageBox($ctx, $tenantPublicId), 'notices' => $this->openNotices($ctx, $tenantPublicId)];
    }

    /**
     * The tenant's open notices (work item #304), at the top of each of its pages. Through the API, so only people
     * who hold notices:read (owners, by default) see them; for anyone else the list is empty.
     *
     * @return list<array<string, mixed>>
     */
    private function openNotices(UiContext $ctx, string $tenantPublicId): array
    {
        $result = $ctx->call('notices.list', ['tenant' => $tenantPublicId], ['state' => 'open', 'limit' => 5]);
        if (!$result->ok()) {
            return [];
        }
        // A notice about an endpoint opens the endpoint's page (its state, streak and deliveries, and Resume); one
        // about the tenant's mail storage (#1550) its Usage tab, with the storage bar.
        return array_map(static fn (array $n): array => $n + [
            'href' => ($n['subject']['type'] ?? '') === 'tenant'
                ? '/tenants/' . rawurlencode($tenantPublicId) . '/usage'
                : '/tenants/' . rawurlencode($tenantPublicId) . '/webhooks'
                    . (($n['subject']['type'] ?? '') === 'webhook_endpoint' ? '/' . rawurlencode((string) $n['subject']['id']) : ''),
            'dismiss' => '/tenants/' . rawurlencode($tenantPublicId) . '/notices/' . rawurlencode((string) $n['id']) . '/dismiss',
        ], array_values((array) $result->body['data']));
    }

    /**
     * The sidebar usage box of a tenant's pages: messages sent today (UTC) against the tenant's daily limit,
     * and how many wait for it. Through the API, so a person whose role lacks usage:read gets no box.
     *
     * @return array{day: string, messages_accepted: int, messages_in_flight: int, daily_messages_limit: ?int, remaining: ?int, held_by_limit: int, sent: int, percent: ?int, href: string}|null
     */
    private function usageBox(UiContext $ctx, string $tenantPublicId): ?array
    {
        $result = $ctx->call('usage.list', [], ['tenant' => $tenantPublicId, 'limit' => 1]);
        $today = $result->ok() ? ($result->body['today'] ?? null) : null;
        if (!is_array($today)) {
            return null;
        }
        // What the limit counts: for a parent, its children's messages too (slice 12).
        $sent = (int) ($today['messages_counted'] ?? ((int) $today['messages_accepted'] + (int) $today['messages_in_flight']));
        $limit = $today['daily_messages_limit'];
        return $today + [
            'sent' => $sent,
            'percent' => $limit === null ? null : (int) min(100, floor($sent * 100 / max(1, (int) $limit))),
            'href' => '/tenants/' . rawurlencode($tenantPublicId) . '/usage',
        ];
    }

    /**
     * The main navigation entry a tenant's pages belong to: Tenants for operators, the tenant itself for members,
     * and for a child tenant reached through its parent, the parent.
     */
    public static function tenantNav(UiContext $ctx, string $tenantPublicId): string
    {
        if ($ctx->user->operator) {
            return 'tenants';
        }
        return 'tenant:' . ($ctx->memberTenants()[$tenantPublicId]['via'] ?? $tenantPublicId);
    }

    /**
     * The shell around every page (work items #719 and #742). The left menu is the primary menu of where the
     * person is, never two at once: on a platform page an operator's platform menu (`nav`); on a tenant page
     * (one with a `parent`) the tenant's sections, which layout.twig takes from that `parent`; for someone who
     * is not an operator, on their account pages, the sections of the tenant they last worked in
     * (`home_tenant`). An operator inside a tenant reaches the platform menu as a section of the account menu
     * (`account.platform`). The tenant switcher (`tenant_switcher`: an operator's search and recently opened
     * tenants, a member's own tenants) sits in the header.
     *
     * @param array<string, mixed> $vars the page's own variables
     * @return array<string, mixed>
     */
    private function layout(UiContext $ctx, array $vars = []): array
    {
        $parent = is_array($vars['parent'] ?? null) ? $vars['parent'] : null;
        $operator = $ctx->user->operator;
        $platform = $operator ? self::platformMenu() : [];
        $members = $operator ? [] : $ctx->memberTenants();

        $tenants = [];
        if ($operator) {
            foreach ($this->recent?->list($ctx->user->id) ?? [] as $t) {
                $tenants[] = ['key' => 'tenant:' . $t['id'], 'id' => $t['id'], 'label' => $t['name'], 'href' => '/tenants/' . rawurlencode($t['id'])];
            }
        } else {
            foreach ($members as $publicId => $tenant) {
                if ($tenant['via'] !== null) {
                    continue; // a child reached through its parent: under the parent's Child tenants section
                }
                $tenants[] = ['key' => 'tenant:' . $publicId, 'id' => $publicId, 'label' => $tenant['name'], 'href' => '/tenants/' . rawurlencode($publicId)];
            }
        }
        // The entry the open tenant belongs to: itself, or for a member's child reached through its parent, the parent.
        $current = $parent === null ? null : (string) ($members[$parent['id']]['via'] ?? $parent['id']);

        $user = $ctx->user->toApi();
        return [
            'user' => $user,
            'view_as' => self::viewAsBanner($ctx),
            'csrf' => $ctx->csrf,
            'nav' => $parent === null ? $platform : [],
            'home_tenant' => $operator || $parent !== null ? null : $this->homeTenant($ctx, $members),
            'tenant_switcher' => [
                'operator' => $operator,
                'tenants' => $tenants,
                'current' => $current,
                // A panel for an operator (search and recent tenants) and for a member of more than one tenant.
                'panel' => $operator || count($tenants) > 1,
            ],
            'account' => [
                'avatar' => self::avatar($ctx->user->publicId, $ctx->user->name, $ctx->user->email, self::pictureVersion($ctx)),
                'themes' => !$ctx->actor->isViewAs(),
                'platform' => $parent !== null ? $platform : [],
            ],
            'flashes' => $this->flash->pull($ctx->session->id),
            'request_id' => $ctx->requestId,
            // Where the account menu's theme form comes back to: this page.
            'request_path' => $ctx->path,
            // The sidebar folded away on a wide screen (#740), drawn so from the first paint.
            'nav_collapsed' => $ctx->navCollapsed,
        ];
    }

    /**
     * The platform menu of an operator: in the left menu on platform pages, in the account menu on tenant pages.
     *
     * @return list<array{key: string, label: string, href: string}>
     */
    public static function platformMenu(): array
    {
        return [
            ['key' => 'dashboard', 'label' => 'Dashboard', 'href' => '/dashboard'],
            ['key' => 'tenants', 'label' => 'Tenants', 'href' => '/tenants'],
            ['key' => 'users', 'label' => 'Users', 'href' => '/users'],
            ['key' => 'usage', 'label' => 'Usage', 'href' => '/usage'],
            ['key' => 'audit', 'label' => 'Audit log', 'href' => '/audit'],
            ['key' => 'raw_events', 'label' => 'Feedback events', 'href' => '/raw-events'],
            ['key' => 'domain_icons', 'label' => 'Domain icons', 'href' => '/platform/domain-icons'],
            ['key' => 'platform_ai', 'label' => 'AI assist', 'href' => '/platform/ai-assist'],
            ['key' => 'platform_mail_traces', 'label' => 'Platform mail trace', 'href' => '/platform/mail-traces'],
            ['key' => 'platform_backups', 'label' => 'Backups', 'href' => '/platform/backups'],
            ['key' => 'platform_forward_domains', 'label' => 'Forwarding domains', 'href' => '/platform/forward-domains'],
            ['key' => 'platform_linked_accounts', 'label' => 'Linked accounts', 'href' => '/platform/linked-accounts'],
        ];
    }

    /**
     * The tenant whose sections fill a member's left menu outside a tenant (their profile, their sessions): the
     * one they last worked in that they still belong to, or else their first; null with no tenant at all.
     *
     * @param array<string, array{name: string, role: string, is_child: bool, via: ?string}> $members
     * @return array{id: string, name: string, tabs: list<array{key: string, label: string, href: string}>, tab: string}|null
     */
    private function homeTenant(UiContext $ctx, array $members): ?array
    {
        if ($members === []) {
            return null;
        }
        $id = null;
        if (!$ctx->actor->isViewAs()) {
            foreach ($this->recent?->list($ctx->user->id) ?? [] as $t) {
                if (isset($members[$t['id']])) {
                    $id = $t['id'];
                    break;
                }
            }
        }
        $id ??= (string) array_key_first($members);
        return ['id' => $id, 'name' => $members[$id]['name'], 'tabs' => Definitions::tenantTabs($id, !$members[$id]['is_child']), 'tab' => ''];
    }

    /** The version of the signed-in person's uploaded picture (work item #737), or null when they have none. */
    private static function pictureVersion(UiContext $ctx): ?string
    {
        $picture = $ctx->call('me.picture.get');
        return $picture->ok() ? (string) $picture->body['version'] : null;
    }

    /**
     * A person's picture in the header, the account menu and on their profile: the picture they uploaded (`src`, a
     * URL with its version, served only to them by AccountPages::picture), and always their initials on a disc of
     * a tone that stays theirs (from their public id), shown when there is no picture. Made here, never by a
     * third-party service: nothing about the person leaves the server.
     *
     * @return array{initials: string, tone: string, src: ?string}
     */
    public static function avatar(string $publicId, string $name, string $email, ?string $pictureVersion = null): array
    {
        $words = preg_split('/[\s._-]+/u', trim($name !== '' ? $name : (string) strstr($email, '@', true)), -1, PREG_SPLIT_NO_EMPTY) ?: [];
        $initials = '';
        foreach (array_slice($words, 0, 2) as $word) {
            $initials .= mb_strtoupper(mb_substr($word, 0, 1));
        }
        if (count($words) === 1) {
            $initials = mb_strtoupper(mb_substr($words[0], 0, 2));
        }
        return [
            'initials' => $initials !== '' ? $initials : '?',
            'tone' => self::AVATAR_TONES[crc32($publicId) % count(self::AVATAR_TONES)],
            'src' => $pictureVersion === null ? null : '/profile/picture/' . rawurlencode($pictureVersion),
        ];
    }
}
