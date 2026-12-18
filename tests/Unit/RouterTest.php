<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Http\Router;
use PHPUnit\Framework\TestCase;

final class RouterTest extends TestCase
{
    public function testAKnownRouteRunsItsHandlerAndHeadUsesGet(): void
    {
        $router = $this->router();
        self::assertSame('hello', $router->dispatch(new Request('GET', '/hello', 'req-00000001'))->body);
        self::assertSame(200, $router->dispatch(new Request('HEAD', '/hello', 'req-00000001'))->status);
    }

    public function testAnUnknownPathIsA404Problem(): void
    {
        $response = $this->router()->dispatch(new Request('GET', '/nowhere', 'req-00000001'));
        self::assertSame(404, $response->status);
        self::assertSame('application/problem+json', $response->headers['Content-Type']);
        $body = json_decode($response->body, true, 8, JSON_THROW_ON_ERROR);
        self::assertSame(['not_found', 404], [$body['code'], $body['status']]);
    }

    public function testAnotherMethodIsA405ProblemWithAllow(): void
    {
        $response = $this->router()->dispatch(new Request('POST', '/hello', 'req-00000001'));
        self::assertSame(405, $response->status);
        self::assertSame('GET, HEAD', $response->headers['Allow']);
    }

    public function testARouteCannotBeDefinedTwice(): void
    {
        $router = $this->router();
        $this->expectException(\LogicException::class);
        $router->add('GET', '/hello', fn (Request $r): Response => new Response(200, 'again'));
    }

    public function testTheRequestIdIsTakenOnlyWhenWellFormed(): void
    {
        self::assertSame('abc-1234_x', Request::fromGlobals(['REQUEST_URI' => '/a?b=1', 'HTTP_X_REQUEST_ID' => 'abc-1234_x'])->requestId);
        $generated = Request::fromGlobals(['REQUEST_URI' => '/a', 'HTTP_X_REQUEST_ID' => "bad\nid"]);
        self::assertMatchesRegularExpression('/^[0-9a-f]{16}$/', $generated->requestId);
        self::assertSame('/a', $generated->path);
    }

    /** The internal API answers on its own port only (MailServer\InternalApi): the port comes from SERVER_PORT. */
    public function testTheLocalPortIsTakenFromServerPort(): void
    {
        self::assertSame(8081, Request::fromGlobals(['REQUEST_URI' => '/internal/v1/auth', 'SERVER_PORT' => '8081'])->port);
        self::assertSame(8080, Request::fromGlobals(['REQUEST_URI' => '/', 'SERVER_PORT' => 8080])->port);
        foreach (['', '80a', '8081 ', '123456', '-1'] as $bad) {
            self::assertNull(Request::fromGlobals(['REQUEST_URI' => '/', 'SERVER_PORT' => $bad])->port, var_export($bad, true));
        }
        self::assertNull(Request::fromGlobals(['REQUEST_URI' => '/'])->port);
    }

    public function testParametersAreDecodedAndLiteralSegmentsWin(): void
    {
        $router = new Router();
        $echo = static fn (string $name): \Closure => static fn (Request $r, array $p): Response => new Response(200, $name . ':' . json_encode($p));
        $router->add('GET', '/v1/tenants/{tenant}', $echo('one'));
        $router->add('GET', '/v1/tenants/{tenant}/api-keys/{key}', $echo('key'));
        $router->add('POST', '/v1/tenants/{tenant}/restore', $echo('restore'));
        $router->add('GET', '/v1/tenants/{tenant}/{thing}', $echo('any'));

        self::assertSame('one:{"tenant":"tnt_1 2"}', $router->dispatch(new Request('GET', '/v1/tenants/tnt_1%202', 'req-00000001'))->body);
        self::assertSame('key:{"tenant":"t","key":"k"}', $router->dispatch(new Request('GET', '/v1/tenants/t/api-keys/k', 'req-00000001'))->body);
        self::assertSame('restore:{"tenant":"t"}', $router->dispatch(new Request('POST', '/v1/tenants/t/restore', 'req-00000001'))->body);
        self::assertSame(405, $router->dispatch(new Request('GET', '/v1/tenants/t/restore', 'req-00000001'))->status, 'The more literal route wins, even for another method.');
        self::assertSame('any:{"tenant":"t","thing":"other"}', $router->dispatch(new Request('GET', '/v1/tenants/t/other', 'req-00000001'))->body);
        self::assertSame(404, $router->dispatch(new Request('GET', '/v1/tenants/', 'req-00000001'))->status, 'An empty segment is no parameter.');
        self::assertSame(404, $router->dispatch(new Request('GET', '/v1/tenants/t/api-keys/k/extra/more', 'req-00000001'))->status);
    }

    private function router(): Router
    {
        $router = new Router();
        $router->add('GET', '/hello', fn (Request $r): Response => new Response(200, 'hello'));
        return $router;
    }
}
