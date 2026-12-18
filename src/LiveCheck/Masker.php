<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * Everything the check prints or writes passes through here. The API key never appears: the key itself, anything
 * shaped like a Mailkern key and every Bearer token are replaced. Every e-mail address except SES's simulator
 * addresses keeps only its first character and its domain (o***@example.com).
 */
final class Masker
{
    private const string EMAIL = '/[A-Za-z0-9._%+\-]+@[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)+/';

    /** @var list<string> */
    private array $secrets = [];

    public function addSecret(#[\SensitiveParameter] string $secret): void
    {
        if ($secret !== '' && !in_array($secret, $this->secrets, true)) {
            $this->secrets[] = $secret;
        }
    }

    public function text(string $text): string
    {
        foreach ($this->secrets as $secret) {
            $text = str_replace($secret, ApiKeySecret::MASK, $text);
        }
        $text = (string) preg_replace('/\bmk_[0-9a-f]{8,}/i', ApiKeySecret::MASK, $text);
        $text = (string) preg_replace('/(Bearer\s+)[A-Za-z0-9._~+\/=-]{12,}/i', '$1' . ApiKeySecret::MASK, $text);

        return (string) preg_replace_callback(self::EMAIL, static fn (array $m): string => self::address($m[0]), $text);
    }

    public static function address(string $address): string
    {
        if (Recipients::isSimulator($address)) {
            return strtolower($address);
        }
        $at = strrpos($address, '@');
        if ($at === false || $at === 0) {
            return '***';
        }

        return substr($address, 0, 1) . '***' . substr($address, $at);
    }
}
