<?php

declare(strict_types=1);

// Router for PHP's built-in server in the browser proofs: built assets as files, everything else through
// the same kernel as public/index.php, as nginx does in the image. Two differences: AWS and DNS are the
// scripted fakes (tests/Fakes/RecordingSesClient.php and FakeDnsResolver.php), so the SES connection and
// sending domain pages can be proven without a live call, a real key or a real DNS zone; and there is no
// worker container, so each request first runs the delivery lane until nothing is due, as the worker would
// between two clicks. A message sent in one request has its outcome on the page the browser is sent to next.
//   php -S 0.0.0.0:8000 -t public tests/Browser/router.php

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\FakeMicrosoftDeviceCode;
use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Fakes\FakeWebhookHttp;
use Mailkern\Tests\Fakes\RecordingSesClient;

$path = (string) parse_url((string) ($_SERVER['REQUEST_URI'] ?? '/'), PHP_URL_PATH);
if ($path !== '/' && is_file(dirname(__DIR__, 2) . '/public' . $path)) {
    return false;
}
require dirname(__DIR__, 2) . '/vendor/autoload.php';

$request = Request::fromGlobals($_SERVER, $_GET, $_COOKIE, $_POST, (string) file_get_contents('php://input'), $_FILES);
$services = Services::fromEnvironment();
$services->useSesApis(RecordingSesClient::scripted());
$dns = FakeDnsResolver::scripted();
// Mail domains (M5.1): one whose name contains "published" has its records in the scripted DNS, with the DKIM keys
// Mailkern made for it, SPF with SES and a DMARC policy, so a check finds every one.
foreach ($services->db()->rows("SELECT id FROM mail_domains WHERE deleted_at IS NULL AND domain LIKE '%published%'") as $row) {
    $mailDomain = $services->mailDomainRepository()->byId((int) $row['id']);
    if ($mailDomain === null) {
        continue;
    }
    foreach ($services->mailDomainService()->dkimRecords($mailDomain) as $record) {
        $dns->publish((string) $record['name'], 'TXT', [(string) $record['value']]);
    }
    $dns->publish($mailDomain->domain, 'TXT', ['v=spf1 include:amazonses.com -all']);
    $dns->publish('_dmarc.' . $mailDomain->domain, 'TXT', ['v=DMARC1; p=quarantine']);
}
$services->useDnsResolver($dns);
// Virus scanning (slice V5): with the virus proof's mail domain seeded, mk-mail is tests/Fakes/ProofMailServer.php, a
// scanner that answers (signatures 3 days old) and a quarantine API that releases; other proofs have no mail server.
if ($services->db()->value("SELECT 1 FROM mail_domains WHERE deleted_at IS NULL AND domain = 'virus-proof.example.com'") !== null) {
    $proofMail = new \Mailkern\Tests\Fakes\ProofMailServer();
    $services->useHeldMail($proofMail);
    $services->useMailServerHealth($proofMail);
}
// Feedback (slice 8): Amazon SNS is tests/Fakes/FakeSns.php, whose certificate verifies what it signs, and the
// public address SNS would post to is a made-up one, so a check subscribes the connection's topic.
$sns = new FakeSns();
$services->useSnsHttp($sns);
$services->useFeedbackBaseUrl('https://mailkern-proof.example');
// The test of a Microsoft 365 app (#1095): Microsoft is tests/Fakes/FakeMicrosoftDeviceCode.php, which knows one app.
$microsoft = new FakeMicrosoftDeviceCode();
$microsoft->apps = ['11111111-2222-3333-4444-555555555555' => 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee'];
$services->useMicrosoftDeviceCode($microsoft);
// Webhooks (slice 9): endpoints are tests/Fakes/FakeWebhookHttp.php, which answers by the URL's path (/ok, /fail,
// /redirect, /down) without a request leaving; names under mailkern-proof.example resolve to a public address in
// the scripted DNS. Like the worker between two clicks, each request first hands the outbox's events to the
// endpoints and runs the default lane (webhook deliveries) until nothing is due.
$services->useWebhookHttp(new FakeWebhookHttp());
$services->worker(['delivery'])->run(drain: true);
$services->outboxDispatcher()->dispatchBatch();
$services->worker(['default'])->run(drain: true);

// Proof only: play Amazon SNS. POST /_proof/sns with kind (confirm, Bounce, Complaint, Delivery, unmatched)
// and connection or message signs the message as SNS would and posts it through the real endpoint,
// POST /v1/feedback/ses/{token}, so the signature, the topic and the ledger are checked as in production.
if ($path === '/_proof/sns' && $request->method === 'POST') {
    $db = $services->db();
    $kind = (string) ($_GET['kind'] ?? '');
    $message = isset($_GET['message']) ? $db->row('SELECT public_id, provider_message_id, ses_connection_id FROM messages WHERE public_id = ?', [(string) $_GET['message']]) : null;
    $connection = $message !== null
        ? $db->row('SELECT feedback_token, sns_topic_arn FROM ses_connections WHERE id = ?', [$message['ses_connection_id']])
        : $db->row('SELECT feedback_token, sns_topic_arn FROM ses_connections WHERE public_id = ?', [(string) ($_GET['connection'] ?? '')]);
    if ($connection === null || $connection['sns_topic_arn'] === null) {
        Response::json(404, ['error' => 'no such connection or message, or no topic yet'])->send();
        return true;
    }
    $topic = (string) $connection['sns_topic_arn'];
    $snsMessage = match (true) {
        $kind === 'confirm' => $sns->subscriptionConfirmation($topic),
        $kind === 'unmatched' => $sns->notification($topic, FakeSns::sesEvent('Delivery', 'mailkern-proof-not-recorded-' . bin2hex(random_bytes(4)), null, 'mailkern-proof-unknown@example.com')),
        $message !== null && in_array($kind, ['Bounce', 'Complaint', 'Delivery'], true) => $sns->notification($topic, FakeSns::sesEvent($kind, (string) $message['provider_message_id'], (string) $message['public_id'], 'mailkern-proof-reader@example.com')),
        default => null,
    };
    if ($snsMessage === null) {
        Response::json(422, ['error' => 'unknown kind'])->send();
        return true;
    }
    $post = new Request('POST', '/v1/feedback/ses/' . $connection['feedback_token'], $request->requestId, ['content-type' => 'text/plain; charset=UTF-8', 'x-amz-sns-message-type' => (string) $snsMessage['Type']], [], FakeSns::body($snsMessage), [], [], '10.0.0.9');
    $services->httpKernel()->handle($post)->send();
    return true;
}
$services->httpKernel()->handle($request)->send($request->method !== 'HEAD');
