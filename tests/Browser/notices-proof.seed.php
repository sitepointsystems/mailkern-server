<?php

declare(strict_types=1);

/*
 * The notices proof's own seed (work item #304, tests/Browser/README.md), run by bin/proof after seed.php: two
 * webhook endpoints of the seed tenant (Acme), "Orders" and "Billing", whose URLs carry a token. Each is one
 * failure short of its streak, then one delivery fails (the proof's fake receiver answers 500 on /fail) and
 * Mailkern disables it the real way, which opens its notice. The notice e-mail job runs: Acme has no sending of
 * its own, so it is skipped. Adds the endpoints' ids to the seed file. The same fakes as tests/Browser/router.php.
 *
 *   php tests/Browser/notices-proof.seed.php /out/seed.json
 */

use Mailkern\Kernel\Services;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\FakeWebhookHttp;
use Mailkern\Webhooks\WebhookService;

// The autoloader only: tests/bootstrap.php would drop the database seed.php just filled.
require dirname(__DIR__, 2) . '/vendor/autoload.php';

$file = $argv[1] ?? '/out/seed.json';
$seed = json_decode((string) file_get_contents($file), true, flags: JSON_THROW_ON_ERROR);
$services = Services::fromEnvironment();
$services->useDnsResolver(FakeDnsResolver::scripted());
$services->useWebhookHttp(new FakeWebhookHttp());
$webhooks = $services->webhookService();

$endpoints = [];
foreach (['Orders', 'Billing'] as $description) {
    $endpoint = $webhooks->create(Actor::system(), $seed['tenant'], [
        'url' => 'https://hooks.mailkern-proof.example/' . strtolower($description) . '/fail?token=mailkern-proof-secret',
        'description' => $description,
        'event_types' => ['*'],
    ])['endpoint'];
    $services->db()->execute('UPDATE webhook_endpoints SET failure_streak = ? WHERE id = ?', [WebhookService::DISABLE_AFTER_STREAK - 1, $endpoint->id]);
    $current = $services->webhookEndpointRepository()->find($endpoint->publicId) ?? throw new LogicException('no endpoint');
    $webhooks->send($webhooks->createDelivery($current, null, 'evt_mailkern_proof_' . strtolower($description), 'message.delivered', '{}', $services->clock()->now()));
    $state = $services->webhookEndpointRepository()->find($endpoint->publicId)?->state;
    if ($state !== 'disabled') {
        fwrite(STDERR, "The endpoint $description is $state, not disabled.\n");
        exit(1);
    }
    $endpoints[$description] = $endpoint->publicId;
}
$services->worker(['default'])->run(drain: true);

file_put_contents($file, json_encode($seed + ['endpoints' => $endpoints], JSON_PRETTY_PRINT));
echo 'Seeded two disabled endpoints with their notices into ' . $file . "\n";
