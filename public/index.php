<?php

declare(strict_types=1);

use Mailkern\Http\Problem;
use Mailkern\Http\Request;
use Mailkern\Kernel\Services;

require dirname(__DIR__) . '/vendor/autoload.php';

$request = Request::fromGlobals($_SERVER, $_GET, $_COOKIE, $_POST, (string) file_get_contents('php://input'), $_FILES);
try {
    $response = Services::fromEnvironment()->httpKernel()->handle($request);
} catch (\Throwable $e) {
    // Wiring failed (a missing setting): log it for the operator, answer with a problem, not a stack trace.
    error_log('mailkern: ' . $e::class . ': ' . $e->getMessage());
    $response = Problem::response(500, 'misconfigured', 'Service misconfigured', 'The service cannot start its components. The operator log has the reason.', ['request_id' => $request->requestId])
        ->withHeader('X-Request-Id', $request->requestId);
}
$response->send($request->method !== 'HEAD');
