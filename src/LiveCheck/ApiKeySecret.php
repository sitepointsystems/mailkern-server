<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * The API key read from the key file. It is only revealed to build the Authorization header; printing, dumping or
 * serialising the object shows the mask, never the key.
 */
final class ApiKeySecret implements \Stringable, \JsonSerializable
{
    public const string MASK = 'mk_****';

    public function __construct(#[\SensitiveParameter] private readonly string $key)
    {
    }

    public function reveal(): string
    {
        return $this->key;
    }

    public function __toString(): string
    {
        return self::MASK;
    }

    public function jsonSerialize(): string
    {
        return self::MASK;
    }

    /** @return array{key: string} */
    public function __debugInfo(): array
    {
        return ['key' => self::MASK];
    }

    /** @return array{key: string} */
    public function __serialize(): array
    {
        throw new \LogicException('An API key is never serialised.');
    }
}
