<?php

declare(strict_types=1);

namespace Mailkern\Deletion;

use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Json;
use Mailkern\Kernel\RedisProvider;
use Mailkern\Kernel\Secrets;
use Mailkern\Tenancy\Actor;

/**
 * Confirmation tokens for hard deletes. A token is issued by a preview and binds the actor, the row and
 * the preview's digest, signed with a key derived from APP_KEY. It is valid for ten minutes and works
 * once: Redis records each use. A hard delete without a token is refused with 428, a token whose
 * preview no longer matches with 409 preview_stale.
 */
final class ConfirmTokens
{
    public const int TTL_SECONDS = 600;

    public function __construct(private readonly Secrets $secrets, private readonly RedisProvider $redis, private readonly Clock $clock)
    {
    }

    /** @return array{confirm_token: string, expires_at: string} */
    public function issue(Actor $actor, DeletionPlan $plan): array
    {
        $expires = $this->clock->now()->getTimestamp() + self::TTL_SECONDS;
        $payload = self::b64(Json::encode([
            'a' => $actor->bindingKey(),
            't' => $plan->resourceType,
            'r' => $plan->publicId,
            'd' => $plan->digest(),
            'e' => $expires,
            'n' => bin2hex(random_bytes(8)),
        ]));
        return [
            'confirm_token' => $payload . '.' . self::b64((string) hex2bin($this->secrets->mac('confirm-token', $payload))),
            'expires_at' => gmdate('Y-m-d\TH:i:s.000\Z', $expires),
        ];
    }

    /**
     * Check a token against the plan as it is now, and use it up. Throws the refusal to give otherwise.
     */
    public function consume(?string $token, Actor $actor, DeletionPlan $plan): void
    {
        if ($token === null || trim($token) === '') {
            throw Failure::preconditionRequired('confirmation_required', 'Preview the permanent delete first and send its confirm_token in the Mailkern-Confirm header.');
        }
        $parts = explode('.', trim($token));
        if (count($parts) !== 2 || !hash_equals(self::b64((string) hex2bin($this->secrets->mac('confirm-token', $parts[0]))), $parts[1])) {
            throw Failure::conflict('confirmation_invalid', 'The confirmation token is not valid. Preview again.');
        }
        $claims = json_decode((string) self::unb64($parts[0]), true);
        if (!is_array($claims) || ($claims['a'] ?? null) !== $actor->bindingKey() || ($claims['t'] ?? null) !== $plan->resourceType || ($claims['r'] ?? null) !== $plan->publicId) {
            throw Failure::conflict('confirmation_invalid', 'The confirmation token was made for another record or by someone else. Preview again.');
        }
        if ((int) ($claims['e'] ?? 0) <= $this->clock->now()->getTimestamp()) {
            throw Failure::conflict('confirmation_expired', 'The confirmation token has expired. Preview again.');
        }
        if (($claims['d'] ?? null) !== $plan->digest()) {
            throw Failure::conflict('preview_stale', 'What would be deleted changed since the preview. Preview again and check the new list.', ['preview' => $plan->toApi()]);
        }
        $used = $this->redis->get()->set('mk:confirm:used:' . hash('sha256', $token), '1', ['nx', 'ex' => self::TTL_SECONDS + 60]);
        if ($used !== true) {
            throw Failure::conflict('confirmation_used', 'This confirmation token was already used. Preview again.');
        }
    }

    private static function b64(string $raw): string
    {
        return rtrim(strtr(base64_encode($raw), '+/', '-_'), '=');
    }

    private static function unb64(string $text): string|false
    {
        return base64_decode(strtr($text, '-_', '+/'), true);
    }
}
