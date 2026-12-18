<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Kernel\RedisProvider;

/** One-time messages shown as toasts on the next page, kept in Redis per session for a minute. */
final class Flash
{
    public function __construct(private readonly RedisProvider $redis)
    {
    }

    public function push(int $sessionId, string $kind, string $text): void
    {
        $key = 'mk:flash:' . $sessionId;
        $this->redis->get()->rPush($key, json_encode(['kind' => $kind, 'text' => $text], JSON_THROW_ON_ERROR));
        $this->redis->get()->expire($key, 60);
    }

    /** @return list<array{kind: string, text: string}> */
    public function pull(int $sessionId): array
    {
        $key = 'mk:flash:' . $sessionId;
        $items = $this->redis->get()->lRange($key, 0, -1);
        $this->redis->get()->del($key);
        $out = [];
        foreach (is_array($items) ? $items : [] as $item) {
            $decoded = json_decode((string) $item, true);
            if (is_array($decoded) && isset($decoded['kind'], $decoded['text'])) {
                $out[] = ['kind' => (string) $decoded['kind'], 'text' => (string) $decoded['text']];
            }
        }
        return $out;
    }
}
