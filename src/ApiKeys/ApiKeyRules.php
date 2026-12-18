<?php

declare(strict_types=1);

namespace Mailkern\ApiKeys;

use Mailkern\Domains\DomainRepository;
use Mailkern\Kernel\Fields;
use Mailkern\Kernel\Ids;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;

/**
 * Validation of API key input: a name of 1 to 120 characters, scopes from the known list without
 * repeats, an optional expiry in the future. A key acting through the API can only hand out scopes it
 * holds itself, so a key can never create a stronger key than itself.
 */
final class ApiKeyRules
{
    private const array FIELDS = ['name', 'scopes', 'expires_at', 'domains'];

    /** At most this many domains in one key's restriction. */
    public const int MAX_DOMAINS = 100;

    /**
     * @param array<string, mixed> $input
     * @return array{name: string, scopes: list<string>, expires_at: ?string, domains: ?list<string>}
     */
    public static function forCreate(array $input, Actor $actor, \DateTimeImmutable $now, ?int $tenantId = null): array
    {
        $f = (new Fields($input))
            ->only(self::FIELDS)
            ->text('name', 'Name', 1, 120, true)
            ->set('scopes', 'Scopes', Scope::ALL)
            ->futureTime('expires_at', 'Expiry', $now);
        self::noEscalation($f, $actor, $tenantId);
        self::domains($f, $input);
        $clean = $f->done();
        /** @var array{name: string, scopes: list<string>, expires_at: ?string, domains: ?list<string>} */
        return ['name' => $clean['name'], 'scopes' => $clean['scopes'] ?? self::defaultScopes($actor, $tenantId), 'expires_at' => $clean['expires_at'] ?? null, 'domains' => $clean['domains'] ?? null];
    }

    /**
     * @param array<string, mixed> $input
     * @return array{name?: string, scopes?: list<string>, expires_at?: ?string, domains?: ?list<string>}
     */
    public static function forUpdate(array $input, Actor $actor, \DateTimeImmutable $now, ?int $tenantId = null): array
    {
        $f = (new Fields($input))
            ->only(self::FIELDS)
            ->text('name', 'Name', 1, 120, false)
            ->set('scopes', 'Scopes', Scope::ALL)
            ->futureTime('expires_at', 'Expiry', $now);
        self::noEscalation($f, $actor, $tenantId);
        self::domains($f, $input);
        /** @var array{name?: string, scopes?: list<string>, expires_at?: ?string, domains?: ?list<string>} */
        return $f->done();
    }

    /**
     * The domain restriction: null (or left out on create) lets the key send from every domain of its
     * tenant; a list of sending domain ids lets it send only from those (from slice 7, when sending
     * arrives). An empty list is allowed and means no domain. The service checks the ids are the tenant's.
     *
     * @param array<string, mixed> $input
     */
    private static function domains(Fields $f, array $input): void
    {
        if (!array_key_exists('domains', $input)) {
            return;
        }
        $value = $input['domains'];
        if ($value === null) {
            $f->accept('domains', null);
            return;
        }
        if (!is_array($value) || !array_is_list($value)) {
            $f->error('domains', 'type', 'Domains must be a list of sending domain ids, or null for every domain.');
            return;
        }
        if (count($value) > self::MAX_DOMAINS) {
            $f->error('domains', 'max_items', 'A key can be restricted to at most ' . self::MAX_DOMAINS . ' domains.');
            return;
        }
        foreach ($value as $i => $id) {
            if (!is_string($id) || !Ids::valid($id, DomainRepository::PREFIX)) {
                $f->error("domains/$i", 'format', 'Each entry must be the id of one of the tenant\'s sending domains.');
                return;
            }
        }
        if (count(array_unique($value)) !== count($value)) {
            $f->error('domains', 'unique', 'Domains lists a domain twice.');
            return;
        }
        $f->accept('domains', array_values($value));
    }

    /** @return list<string> */
    private static function defaultScopes(Actor $actor, ?int $tenantId): array
    {
        return array_values(array_filter(Scope::DEFAULT, static fn (string $s): bool => $actor->hasScope($s, $tenantId)));
    }

    private static function noEscalation(Fields $f, Actor $actor, ?int $tenantId): void
    {
        if (!$f->valid('scopes')) {
            return;
        }
        if ($f->value('scopes') === []) {
            // A key that may do nothing is a mistake, never a choice (QA report 12).
            $f->error('scopes', 'required', 'Choose at least one scope: a key without one can do nothing.');
            return;
        }
        foreach ((array) $f->value('scopes') as $scope) {
            if (!$actor->hasScope((string) $scope, $tenantId)) {
                $f->error('scopes', 'scope_escalation', $actor->isApiKey()
                    ? "You cannot grant \"$scope\": the key you are using does not hold it."
                    : "You cannot grant \"$scope\": your role in this tenant does not include it.");
                return;
            }
        }
    }
}
