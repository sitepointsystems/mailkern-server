<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\SystemClock;

/**
 * The dashboards (work item #719): where "/" leads. The platform's at /dashboard for operators, a tenant's at
 * /tenants/{tenant}, where a click on a tenant's name lands. The platform's (work item #739) holds its figures,
 * gathered by PlatformDashboard; the tenant's (work item #738) its own, gathered by TenantDashboard; its sections
 * are in the sidebar. Read-only: a viewer sees the same page, without the parts their role may not read and
 * without "Check now".
 */
final class DashboardPages
{
    public function __construct(private readonly Pages $pages, private readonly Clock $clock = new SystemClock(), private readonly ?PlatformScanCache $scans = null)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        return [
            ['GET', '/dashboard', 'platform'],
            ['GET', '/tenants/{tenant}', 'tenant'],
        ];
    }

    /** @param array<string, string> $params */
    public function platform(Request $r, array $params, UiContext $ctx): Response
    {
        if (!$ctx->user->operator) {
            // A member's dashboards are their tenants'.
            return Response::redirect('/');
        }
        return $this->pages->page($ctx, 'dashboard/platform.twig', [
            'title' => 'Dashboard',
            'active_nav' => 'dashboard',
            'd' => PlatformDashboard::build($ctx, $this->clock, $this->scans),
            // The platform pages without a tile of their own.
            'links' => [['label' => 'Users', 'href' => '/users'], ['label' => 'Audit log', 'href' => '/audit']],
        ]);
    }

    /** @param array<string, string> $params */
    public function tenant(Request $r, array $params, UiContext $ctx): Response
    {
        $parent = $this->pages->tenantContext($ctx, $params['tenant'], 'dashboard');
        if ($parent === null) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'Nothing is here.']));
        }
        return $this->pages->page($ctx, 'dashboard/tenant.twig', [
            'title' => $parent['name'],
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
            'parent' => $parent,
            'd' => TenantDashboard::build($ctx, $parent),
        ]);
    }
}
