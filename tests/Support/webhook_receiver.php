<?php

declare(strict_types=1);

/*
 * Router for PHP's built-in server, started by Tests\Support\WebhookReceiver on 127.0.0.1. Copied from
 * HeySender (tests/Fixtures/webhook_receiver.php, commit 8e7b90f). Appends every request as a JSON line to the
 * file named by RECEIVER_LOG and answers according to the path: /ok -> 200, /fail -> 500, /redirect -> 302,
 * anything else -> 404.
 */
$log = getenv('RECEIVER_LOG') ?: sys_get_temp_dir() . '/mailkern-webhook-receiver.log';
$path = (string) parse_url($_SERVER['REQUEST_URI'] ?? '/', PHP_URL_PATH);
$headers = [];
foreach ($_SERVER as $key => $value) {
    if (str_starts_with($key, 'HTTP_')) {
        $headers[strtolower(str_replace('_', '-', substr($key, 5)))] = $value;
    }
}
file_put_contents($log, json_encode(['path' => $path, 'headers' => $headers, 'body' => file_get_contents('php://input')]) . "\n", FILE_APPEND | LOCK_EX);
header('Content-Type: application/json');
switch ($path) {
    case '/ok':
        http_response_code(200);
        echo '{"received":true}';
        break;
    case '/fail':
        http_response_code(500);
        echo '{"error":"receiver exploded"}';
        break;
    case '/redirect':
        http_response_code(302);
        header('Location: http://127.0.0.1:1/elsewhere');
        break;
    default:
        http_response_code(404);
        echo '{"error":"not found"}';
}
