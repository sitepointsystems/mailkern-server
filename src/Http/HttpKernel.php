<?php

declare(strict_types=1);

namespace Mailkern\Http;

use Mailkern\Api\Api;
use Mailkern\Auth\ApiKeyAuthenticator;
use Mailkern\Auth\SessionAuth;
use Mailkern\Feedback\SnsIngestService;
use Mailkern\Health\HealthCheck;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Json;
use Mailkern\Kernel\Logger;
use Mailkern\MailServer\ClientSetup\ClientSetup;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\Linked\GoogleOAuthCallback;
use Mailkern\Mcp\Server;
use Mailkern\Tenancy\Actor;
use Mailkern\Ui\Favicon;
use Mailkern\Ui\UiRoutes;

/**
 * Turns a request into a response: /healthz, /favicon.svg, the API under /v1 (routes from openapi/mailkern.yaml),
 * MCP at /mcp, the admin UI, mail client set-up (autoconfig and Autodiscover, MailServer\ClientSetup), Google's redirect back to /oauth/google/callback for a linked account (#1036), and on its own port only the mail server's internal API under /internal/v1. The last line of defence turns an uncaught error into a 500 problem
 * with the request id instead of a PHP error page.
 */
final class HttpKernel
{
    private Router $router;

    public function __construct(
        private readonly HealthCheck $health,
        private readonly Logger $logger,
        private readonly ?Api $api = null,
        private readonly ?ApiKeyAuthenticator $keys = null,
        private readonly ?SessionAuth $sessions = null,
        private readonly ?Server $mcp = null,
        private readonly ?SnsIngestService $feedback = null,
        ?UiRoutes $ui = null,
        private readonly ?InternalApi $internal = null,
        ?ClientSetup $clientSetup = null,
        ?GoogleOAuthCallback $googleCallback = null,
    ) {
        $this->router = new Router();
        $this->router->add('GET', '/healthz', fn (Request $r): Response => $this->healthz($r));
        // The icon tile that every page's <head> links (#1440).
        Favicon::register($this->router);
        if ($api !== null) {
            foreach ($api->openApi()->operations() as $operation) {
                $id = $operation->id;
                if ($operation->access === 'public') {
                    // Posted by Amazon SNS, not by a person or a key: no session, no API key, no JSON content
                    // type. The token in the path and the SNS signature are the authentication.
                    $this->router->add($operation->method, $operation->path, fn (Request $r, array $params): Response => $this->feedback($r, $params));
                    continue;
                }
                $this->router->add($operation->method, $operation->path, fn (Request $r, array $params): Response => $this->api($id, $r, $params));
            }
        }
        if ($mcp !== null) {
            $this->router->add('POST', '/mcp', fn (Request $r): Response => $this->mcp($r));
        }
        $ui?->register($this->router);
        $clientSetup?->register($this->router);
        // Google's redirect back after a linked account's sign-in (#1036): the state is its handle, no session
        $googleCallback?->register($this->router);
    }

    public function router(): Router
    {
        return $this->router;
    }

    public function handle(Request $request): Response
    {
        try {
            $response = $this->route($request);
        } catch (\Throwable $e) {
            $this->logger->error('request failed', ['request_id' => $request->requestId, 'path' => $request->path, 'exception' => $e]);
            $response = Problem::response(500, 'internal_error', 'Internal error', 'The request failed. Quote the request id when you report it.', ['request_id' => $request->requestId]);
        }
        return $response->withHeader('X-Request-Id', $request->requestId);
    }

    /**
     * The internal port (MailServer\InternalApi) serves /internal/ and /healthz and nothing else; every other port
     * serves the rest, where /internal/ is not routed at all, so it gets the 404 of any unknown path.
     */
    private function route(Request $request): Response
    {
        if ($this->internal !== null && $this->internal->serves($request)) {
            if (str_starts_with($request->path, '/internal/')) {
                return $this->internal->handle($request);
            }
            if ($request->path !== '/healthz') {
                return Problem::response(404, 'not_found', 'Not found', "There is nothing at {$request->path}.");
            }
        }
        return $this->router->dispatch($request);
    }

    /**
     * GET /healthz. Anyone gets the status alone, "ok" (200) or "unavailable" (503), which is all a load balancer or
     * uptime check needs. The checks behind it (schema version, pending migrations, timings, the reason a dependency
     * failed) go only to the internal port and to a signed-in operator (work item #709, decided under the owner's
     * delegation): the schema version tells an outsider which release runs.
     */
    private function healthz(Request $r): Response
    {
        $result = $this->health->run();
        $body = ['status' => $result['ok'] ? 'ok' : 'unavailable'];
        if (($this->internal !== null && $this->internal->serves($r)) || $this->isOperator($r)) {
            $body['checks'] = $result['checks'];
        }
        return Response::json($result['ok'] ? 200 : 503, $body);
    }

    /** Whether the request carries the session of an operator signed in as themselves (not viewing as someone). */
    private function isOperator(Request $r): bool
    {
        $token = (string) $r->cookie(SessionAuth::COOKIE);
        if ($token === '' || $this->sessions === null) {
            return false;
        }
        try {
            $found = $this->sessions->resolve($token);
        } catch (\Throwable) {
            // the database may be what is down: then the answer is the plain status
            return false;
        }
        return $found !== null && $found['view_as'] === null && $found['user']->operator;
    }

    /** @param array<string, string> $params */
    private function api(string $operationId, Request $r, array $params): Response
    {
        try {
            [$actor, $sessionId] = $this->authenticate($r);
            $body = null;
            if ($this->api?->openApi()->operation($operationId)->requestSchema !== null && trim($r->body) !== '') {
                if (!$r->isJson()) {
                    return Problem::response(415, 'unsupported_media_type', 'Unsupported media type', 'Send the body as application/json.');
                }
                $body = json_decode($r->body, false, 64);
                if (json_last_error() !== JSON_ERROR_NONE) {
                    return Problem::response(400, 'invalid_json', 'Invalid JSON', 'The request body is not valid JSON.');
                }
            }
            // the door header is set by the MCP tool catalog only: a client over HTTP cannot claim it (#1466)
            $headers = array_diff_key($r->headers, [\Mailkern\Api\Ai\AssistController::DOOR_HEADER => true]);
            $result = $this->api?->call($actor, $operationId, $params, $r->query, $body, $headers, $sessionId) ?? throw new \LogicException('No API.');
        } catch (Failure $failure) {
            return Response::json($failure->status, $failure->problem(), 'application/problem+json');
        }
        if ($result->status === 500) {
            return Problem::response(500, 'internal_error', 'Internal error', 'The request failed. Quote the request id when you report it.', ['request_id' => $r->requestId]);
        }
        return $result->toResponse();
    }

    /**
     * POST /v1/feedback/ses/{token}: SES feedback through SNS (Feedback\SnsIngestService). Every refusal
     * before the signature is verified gives the same neutral answer, and nothing is stored for it.
     *
     * @param array<string, string> $params
     */
    private function feedback(Request $r, array $params): Response
    {
        if ($this->feedback === null) {
            return Problem::response(404, 'not_found', 'Not found', 'Nothing is here.');
        }
        $result = $this->feedback->handle((string) ($params['token'] ?? ''), $r->body);
        if ($result['status'] === 200) {
            return new Response(200, Json::encode(['outcome' => $result['outcome']]), ['Content-Type' => 'application/json', 'Cache-Control' => 'no-store']);
        }
        return match ($result['status']) {
            413 => Problem::response(413, 'too_large', 'Too large', 'The body is larger than an SNS message can be.'),
            500 => Problem::response(500, 'internal_error', 'Internal error', 'The notification was stored but could not be applied. SNS will deliver it again.', ['request_id' => $r->requestId]),
            default => Problem::response(403, 'not_accepted', 'Not accepted', 'This endpoint accepts signed Amazon SNS messages for the topic it belongs to.'),
        };
    }

    private function mcp(Request $r): Response
    {
        try {
            [$actor] = $this->authenticate($r);
        } catch (Failure $failure) {
            return Response::json($failure->status, $failure->problem(), 'application/problem+json')->withHeader('WWW-Authenticate', 'Bearer');
        }
        if (!$r->isJson()) {
            return Problem::response(415, 'unsupported_media_type', 'Unsupported media type', 'MCP messages are application/json.');
        }
        $answer = $this->mcp?->handleRaw($r->body, $actor);
        if ($answer === null) {
            return Response::empty(202);
        }
        return new Response(200, Json::encode($answer), ['Content-Type' => 'application/json', 'Cache-Control' => 'no-store']);
    }

    /**
     * An API key in the Authorization header, or the UI's session cookie (then an unsafe request also
     * needs the X-CSRF-Token header, so another site cannot make the browser call the API).
     *
     * @return array{0: Actor, 1: ?int}
     */
    private function authenticate(Request $r): array
    {
        $authorization = (string) $r->header('authorization');
        if ($authorization !== '') {
            if (preg_match('/^Bearer\s+(\S+)$/i', $authorization, $m) !== 1) {
                throw Failure::unauthenticated();
            }
            return [$this->keys?->authenticate($m[1], $r->ip) ?? throw Failure::unauthenticated(), null];
        }
        $token = (string) $r->cookie(SessionAuth::COOKIE);
        $found = $token === '' ? null : $this->sessions?->resolve($token);
        if ($found === null) {
            throw Failure::unauthenticated();
        }
        if ((!$r->isSafe() || $r->path === '/mcp') && !$this->sessions?->csrfValid($token, $r->header('x-csrf-token'))) {
            throw Failure::forbidden('csrf_failed', 'Requests with the session cookie need the X-CSRF-Token header.');
        }
        $user = $found['user'];
        // An operator viewing as the user (work item #334) is not held at "choose your password": choosing
        // it is the user's, and is refused while viewing as (Api::NOT_WHILE_VIEWING_AS).
        if ($user->mustChangePassword && $found['view_as'] === null && !self::allowedBeforeOwnPassword($r)) {
            throw Failure::forbidden('password_change_required', 'Choose your own password first: you signed in with an initial password. Use POST /v1/me/password, or sign in to the admin UI.');
        }
        return [$this->sessions?->actorFor($user, $r->ip, $found['view_as']) ?? throw Failure::unauthenticated(), $found['session']->id];
    }

    /**
     * What a session on an initial password may call (docs/PLAN.md, R2a): who it is, and choosing its own
     * password. Everything else, MCP included, waits until the password is chosen.
     */
    private static function allowedBeforeOwnPassword(Request $r): bool
    {
        return ($r->method === 'GET' && $r->path === '/v1/me') || ($r->method === 'POST' && $r->path === '/v1/me/password');
    }
}
