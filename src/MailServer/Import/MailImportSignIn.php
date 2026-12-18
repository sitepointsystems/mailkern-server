<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

/**
 * A sign-in a source started: what the person who owns the source mailbox is shown ($userCode, entered at
 * $verificationUri until $expiresAt), and the handle only the control plane keeps, sealed (the device code).
 */
final readonly class MailImportSignIn
{
    public function __construct(
        public string $userCode,
        public string $verificationUri,
        public \DateTimeImmutable $expiresAt,
        #[\SensitiveParameter] public string $handle,
    ) {
        if (preg_match('/^[A-Za-z0-9-]{4,32}$/', $userCode) !== 1) {
            throw new \InvalidArgumentException('A sign-in code is 4 to 32 letters, digits and hyphens.');
        }
        if (!str_starts_with($verificationUri, 'https://') || strlen($verificationUri) > 255) {
            throw new \InvalidArgumentException('A sign-in address is an https address of at most 255 characters.');
        }
        if ($handle === '') {
            throw new \InvalidArgumentException('A sign-in has a handle.');
        }
    }

    /** @return array<string, mixed> never the handle */
    public function __debugInfo(): array
    {
        return ['userCode' => $this->userCode, 'verificationUri' => $this->verificationUri, 'expiresAt' => $this->expiresAt, 'handle' => '[sealed]'];
    }
}
