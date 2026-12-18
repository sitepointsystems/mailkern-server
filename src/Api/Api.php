<?php

declare(strict_types=1);

namespace Mailkern\Api;

use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Logger;
use Mailkern\Tenancy\Actor;
use Mailkern\Usage\UsageRecorder;

/**
 * Runs an API operation for an actor: checks who may call it (x-mailkern-access) and the scope an API
 * key needs (x-mailkern-scope), validates the request body against the operation's schema, calls the
 * handler and turns a refusal into a problem. The HTTP API, the MCP tools and the admin UI all call
 * operations through here, so they cannot differ.
 */
final class Api
{
    /**
     * What an operator viewing as a user (work item #334) may not do in their name: change the user's
     * password, e-mail address, profile or two-factor settings (all on me.update) or profile picture, end the user's own
     * sessions, make or change an API key, or send a message. Everything else is full impersonation, audited
     * as "operator as user".
     */
    public const array NOT_WHILE_VIEWING_AS = [
        'me.update',
        'me.choose_password',
        'me.sessions.revoke',
        'me.picture.put',
        'me.picture.delete',
        'api_keys.create',
        'api_keys.update',
        'api_keys.delete',
        'api_keys.restore',
        'api_keys.permanent_delete_preview',
        'api_keys.delete_permanently',
        'messages.send',
        'messages.send_mime',
        'users.view_as',
    ];

    /** @param array<string, \Closure(ApiRequest): ApiResult> $handlers by operation id */
    public function __construct(
        private readonly OpenApi $openApi,
        private readonly SchemaValidator $validator,
        private readonly array $handlers,
        private readonly Logger $logger,
        private readonly ?UsageRecorder $usage = null,
    ) {
        // Public operations (SES feedback) are handled by HttpKernel itself, not by an actor's call.
        $called = array_keys(array_filter($openApi->operations(), static fn (Operation $o): bool => $o->access !== 'public'));
        $missing = array_diff($called, array_keys($handlers));
        $extra = array_diff(array_keys($handlers), array_keys($openApi->operations()));
        if ($missing !== [] || $extra !== []) {
            throw new \LogicException('Operations and handlers differ. Without a handler: ' . implode(', ', $missing) . '. Not described: ' . implode(', ', $extra) . '.');
        }
    }

    public function openApi(): OpenApi
    {
        return $this->openApi;
    }

    /**
     * @param array<string, string> $params
     * @param array<string, mixed> $query
     * @param array<string, string> $headers lowercase names
     */
    public function call(Actor $actor, string $operationId, array $params = [], array $query = [], mixed $body = null, array $headers = [], ?int $sessionId = null): ApiResult
    {
        $operation = $this->openApi->operation($operationId);
        if ($operation->access === 'public') {
            throw new \LogicException("$operationId is called by a provider over HTTP, not through Api::call.");
        }
        $this->meter($actor);
        try {
            $this->authorize($actor, $operation);
            $input = [];
            if ($operation->requestSchema !== null && ($body !== null || !$operation->bodyOptional)) {
                if (!is_array($body) && !$body instanceof \stdClass) {
                    throw Failure::field('', 'body_required', 'Send a JSON object as the request body.');
                }
                $errors = $this->validator->errors($body, $operation->requestSchema);
                if ($errors !== []) {
                    throw Failure::validation($errors);
                }
                $input = (array) json_decode(json_encode($body, JSON_THROW_ON_ERROR), true, 64, JSON_THROW_ON_ERROR);
            }
            return ($this->handlers[$operationId])(new ApiRequest($actor, $operation, $params, $query, $input, array_change_key_case($headers), $sessionId));
        } catch (Failure $failure) {
            return ApiResult::fromFailure($failure);
        } catch (\Throwable $e) {
            $this->logger->error('operation failed', ['operation' => $operationId, 'exception' => $e]);
            return new ApiResult(500, ['type' => 'https://mailkern.com/problems/internal_error', 'title' => 'Internal error', 'status' => 500, 'code' => 'internal_error', 'detail' => 'The operation failed. It was logged.']);
        }
    }

    /**
     * Usage (slice 10): every call made with an API key counts as one of its tenant's API requests, over HTTP
     * or MCP, refused or not. The admin UI's calls are a person's session, not a key, and do not count.
     * Counting never fails a call.
     */
    private function meter(Actor $actor): void
    {
        if ($this->usage === null || !$actor->isApiKey() || $actor->tenantId === null) {
            return;
        }
        try {
            $this->usage->increment($actor->tenantId, UsageRecorder::API_REQUESTS);
        } catch (\Throwable $e) {
            $this->logger->error('api request not counted', ['exception' => $e]);
        }
    }

    private function authorize(Actor $actor, Operation $operation): void
    {
        if ($actor->isViewAs() && in_array($operation->id, self::NOT_WHILE_VIEWING_AS, true)) {
            throw Failure::forbidden('not_while_viewing_as', 'Not while viewing as this user: their password, e-mail address, profile, sessions and API keys stay theirs, and no message is sent in their name. Return to your account first.');
        }
        match ($operation->access) {
            'operator' => $actor->operator ?: throw Failure::forbidden('operator_required', 'Only platform operators can do this.'),
            'user' => $actor->userId() !== null ?: throw Failure::forbidden('user_required', 'Only a signed-in person can do this, not an API key.'),
            'tenant' => $actor->operator || $actor->isApiKey() || $actor->isMember() ?: throw Failure::forbidden('member_required', 'Only platform operators, members of the tenant and the tenant\'s own API keys can do this.'),
            // SMTP intake (slice 11): the SMTP password is an API key, so only a key signs in or submits there.
            'key' => $actor->isApiKey() ?: throw Failure::forbidden('api_key_required', 'Only an API key can do this: SMTP submission signs in with an API key as its password.'),
            default => true,
        };
        // A key's scopes hold in its one tenant, so they are checked here; a member's scopes depend on
        // the tenant in the request, so the service checks them once it has found the tenant.
        if ($operation->scope !== null && $actor->isApiKey() && !$actor->hasScope($operation->scope)) {
            throw Failure::forbidden('missing_scope', "This needs the scope \"{$operation->scope}\", which the API key does not hold.");
        }
    }
}
