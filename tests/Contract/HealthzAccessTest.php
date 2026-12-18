<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tests\Support\AppTestCase;

/** GET /healthz on the public port (work item #709): the checks for a signed-in operator only, the status for everyone. */
final class HealthzAccessTest extends AppTestCase
{
    public function testOnlyAnOperatorSeesTheChecks(): void
    {
        $operator = $this->httpAs($this->operatorSession(), 'GET', '/healthz');
        self::assertSame(200, $operator->status, $operator->body);
        self::assertArrayHasKey('schema_version', $operator->data()['checks']['database']);

        $tenant = $this->tenant();
        $member = $this->httpAs($this->signIn($this->member($tenant, 'owner', 'owner@example.com')), 'GET', '/healthz');
        self::assertSame(['status' => 'ok'], $member->data(), 'an owner of a tenant is no operator');

        self::assertSame(['status' => 'ok'], $this->http('GET', '/healthz')->data());
        self::assertSame(['status' => 'ok'], $this->httpAs(['token' => 'not-a-session', 'csrf' => ''], 'GET', '/healthz')->data());
    }
}
