<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\MailServer\DomainIcons\LogoDevAccount;

/**
 * A fake of logo.dev's GET /v2/account (#1425), as its documentation gives it
 * (www.logo.dev/docs/api-reference/account/get-your-account): a known secret key gets its account, 200 with
 * data.object account, the plan and the credits; an unknown key 401 with logo.dev's error object; a suspended one 403.
 * $down is no answer at all (a \RuntimeException), $status another answer (a 500, a 429).
 *
 * It keeps the keys it was asked with, so a test can see that logo.dev, and only logo.dev, saw a key.
 */
final class FakeLogoDev implements LogoDevAccount
{
    /** @var array<string, array{plan: string, remaining: int, allowance: int, renews_at: string}> key => its account */
    public array $accounts = [];

    /** @var list<string> keys logo.dev's dashboard has suspended */
    public array $suspended = [];

    /** @var list<string> the keys asked with, in order */
    public array $asked = [];

    public bool $down = false;
    public ?int $status = null;

    /** @var list<string> publishable keys the CDN takes (#1480) */
    public array $publishable = [];

    /** @var list<string> the publishable keys the CDN was asked with, in order */
    public array $cdnAsked = [];

    /** The CDN's answer to a known publishable key: logo.dev's own logo as a JPEG, unless a test changes it. */
    public string $cdnType = 'image/jpeg';

    public function checkPublishable(#[\SensitiveParameter] string $key): array
    {
        $this->cdnAsked[] = $key;
        if ($this->down) {
            throw new \RuntimeException('logo.dev did not answer (curl error 28).');
        }
        if ($this->status !== null) {
            return ['status' => $this->status, 'type' => 'application/json'];
        }
        if (!in_array($key, $this->publishable, true)) {
            return ['status' => 401, 'type' => 'application/json'];
        }
        return ['status' => 200, 'type' => $this->cdnType];
    }

    public function get(#[\SensitiveParameter] string $key): array
    {
        $this->asked[] = $key;
        if ($this->down) {
            throw new \RuntimeException('logo.dev did not answer (curl error 28).');
        }
        if ($this->status !== null) {
            return ['status' => $this->status, 'body' => ['error' => ['code' => 'internal', 'message' => 'failed to read account'], 'docs_url' => 'https://www.logo.dev/docs/platform/errors']];
        }
        if (in_array($key, $this->suspended, true)) {
            return ['status' => 403, 'body' => ['msg' => 'account suspended. contact team@logo.dev for more information', 'docs_url' => 'https://www.logo.dev/docs/platform/errors']];
        }
        $account = $this->accounts[$key] ?? null;
        if ($account === null) {
            return ['status' => 401, 'body' => ['error' => ['code' => 'unauthorized', 'message' => 'invalid api key'], 'docs_url' => 'https://www.logo.dev/docs/platform/errors']];
        }
        return ['status' => 200, 'body' => [
            'data' => ['object' => 'account', 'plan' => $account['plan'], 'credits' => [
                'remaining' => $account['remaining'], 'monthly_allowance' => $account['allowance'], 'purchased' => 0,
                'renews_at' => $account['renews_at'], 'can_buy_credits' => true,
            ]],
            'metadata' => ['request_id' => 'request_' . bin2hex(random_bytes(8))],
        ]];
    }
}
