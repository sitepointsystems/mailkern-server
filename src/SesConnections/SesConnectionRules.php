<?php

declare(strict_types=1);

namespace Mailkern\SesConnections;

use Mailkern\Delivery\Providers\Ses\SesProvider;
use Mailkern\Kernel\Fields;

/**
 * Validation of SES connection input:
 *
 * - name: 1 to 120 characters; on create it may be left out ("Amazon SES <region>").
 * - region: an AWS region where SES v2 is available.
 * - access_key_id and secret_access_key: always together. A key id is 16 to 128 capital letters and
 *   digits (AKIA… for a long-lived key); a secret is 16 to 128 characters without spaces. On create the
 *   pair may be left out and added later; on update a new pair replaces the old one.
 * - paused (update only): true stops sending through the connection, false resumes it.
 *
 * The secret is never echoed back, not even in an error message.
 */
final class SesConnectionRules
{
    private const array CREATE = ['name', 'region', 'access_key_id', 'secret_access_key'];
    private const array UPDATE = ['name', 'region', 'access_key_id', 'secret_access_key', 'paused'];

    /**
     * @param array<string, mixed> $input
     * @return array{name: string, region: string, access_key_id?: string, secret_access_key?: string}
     */
    public static function forCreate(array $input): array
    {
        $f = (new Fields($input))
            ->only(self::CREATE)
            ->enum('region', 'Region', SesProvider::REGIONS, true);
        if (self::blank($input, 'name')) {
            unset($input['name']);
        } else {
            $f->text('name', 'Name', 1, 120, false);
        }
        self::keyPair($f, $input);
        $clean = $f->done();
        $clean['name'] ??= 'Amazon SES ' . $clean['region'];
        /** @var array{name: string, region: string, access_key_id?: string, secret_access_key?: string} */
        return $clean;
    }

    /**
     * @param array<string, mixed> $input
     * @return array{name?: string, region?: string, access_key_id?: string, secret_access_key?: string, paused?: bool}
     */
    public static function forUpdate(array $input): array
    {
        $f = (new Fields($input))
            ->only(self::UPDATE)
            ->text('name', 'Name', 1, 120, false)
            ->enum('region', 'Region', SesProvider::REGIONS, false)
            ->bool('paused', 'Paused');
        self::keyPair($f, $input);
        /** @var array{name?: string, region?: string, access_key_id?: string, secret_access_key?: string, paused?: bool} */
        return $f->done();
    }

    /** @param array<string, mixed> $input */
    private static function keyPair(Fields $f, array $input): void
    {
        $hasId = !self::blank($input, 'access_key_id');
        $hasSecret = !self::blank($input, 'secret_access_key');
        if (!$hasId && !$hasSecret) {
            return;
        }
        if (!$hasId) {
            $f->error('access_key_id', 'required', 'Enter the access key ID that belongs to this secret.');
        } elseif (!is_string($input['access_key_id'])) {
            $f->error('access_key_id', 'type', 'Access key ID must be text.');
        } elseif (preg_match('/^[A-Z0-9]{16,128}$/', trim($input['access_key_id'])) !== 1) {
            $f->error('access_key_id', 'format', 'An access key ID is 16 to 128 capital letters and digits, like AKIAIOSFODNN7EXAMPLE. Copy it from the AWS console.');
        } else {
            $f->accept('access_key_id', trim($input['access_key_id']));
        }
        if (!$hasSecret) {
            $f->error('secret_access_key', 'required', 'Enter the secret access key AWS showed when the key was created.');
        } elseif (!is_string($input['secret_access_key'])) {
            $f->error('secret_access_key', 'type', 'Secret access key must be text.');
        } else {
            $secret = trim($input['secret_access_key']);
            if (strlen($secret) < 16 || strlen($secret) > 128 || preg_match('/^[\x21-\x7E]+$/', $secret) !== 1) {
                $f->error('secret_access_key', 'format', 'A secret access key is 16 to 128 characters without spaces. Paste it as AWS showed it.');
            } else {
                $f->accept('secret_access_key', $secret);
            }
        }
    }

    /** @param array<string, mixed> $input */
    private static function blank(array $input, string $name): bool
    {
        return !array_key_exists($name, $input) || $input[$name] === null || (is_string($input[$name]) && trim($input[$name]) === '');
    }
}
