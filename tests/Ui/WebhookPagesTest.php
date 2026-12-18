<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Fakes\FakeWebhookHttp;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The webhook pages: the tab, the list, the create form with the signing secret shown once in a modal, the
 * endpoint's page with its deliveries, a delivery's page, and Send test event, Rotate secret, Pause, Resume and
 * Redeliver through in-app modals; edit, delete, restore and delete permanently through the shared pages.
 * A viewer reads it all and is offered nothing that changes it. Endpoints are the fake: no request leaves.
 */
final class WebhookPagesTest extends AppTestCase
{
    private FakeWebhookHttp $hooks;

    protected function setUp(): void
    {
        parent::setUp();
        $this->hooks = new FakeWebhookHttp();
        $this->services->useWebhookHttp($this->hooks);
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    public function testAnOwnerAddsAnEndpointTestsItRotatesItsSecretAndRedelivers(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/webhooks";

        $list = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame('Webhooks', trim((string) $list->query('//h1')->item(0)?->textContent));
        self::assertSame(['Webhooks'], $this->texts($list, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame(['Add endpoint'], $this->texts($list, '(//a[@data-create])[1]'));

        $form = $this->dom($this->browser($owner, 'GET', "$base/new"));
        self::assertSame(['*'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($form->query('//input[@name="event_types[]"][@checked]/@value'))));
        self::assertSame(13, $form->query('//input[@name="event_types[]"]')->length, 'Every event, and each of the catalog.');

        $refused = $this->browser($owner, 'POST', $base, ['url' => 'https://192.168.1.1/hook', 'description' => 'Private', 'event_types' => ['*']]);
        self::assertSame(422, $refused->status);
        self::assertNotSame('', trim((string) $this->dom($refused)->query('//*[@data-error-for="url"]')->item(0)?->textContent));
        $none = $this->browser($owner, 'POST', $base, ['url' => 'http://127.0.0.1:9/orders/ok', 'description' => 'Orders']);
        self::assertSame(422, $none->status, 'No event ticked.');
        self::assertNotSame('', trim((string) $this->dom($none)->query('//*[@data-error-for="event_types"]')->item(0)?->textContent));

        // Created: the signing secret is in this answer only, in a modal over the list.
        $created = $this->browser($owner, 'POST', $base, ['url' => 'http://127.0.0.1:9/orders/ok', 'description' => 'Orders', 'event_types' => ['message.delivered', 'message.hard_bounced']]);
        self::assertSame(200, $created->status, $created->body);
        $x = $this->dom($created);
        self::assertSame('Copy the signing secret', trim((string) $x->query('//*[@data-secret-modal]//h2')->item(0)?->textContent));
        $secret = trim((string) $x->query('//pre[@id="new-secret"]')->item(0)?->textContent);
        self::assertMatchesRegularExpression('/^whsec_[0-9a-f]{48}$/', $secret);
        $id = (string) $this->db->value('SELECT public_id FROM webhook_endpoints');
        self::assertStringNotContainsString($secret, $this->browser($owner, 'GET', $base)->body);
        self::assertStringNotContainsString($secret, $this->browser($owner, 'GET', "$base/$id")->body);

        $x = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(['Edit', 'Send test event', 'Rotate secret', 'Pause', 'Delete'], $this->texts($x, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        self::assertSame("$base/$id", $x->query("//tr[@data-row='$id']//a/@href")->item(0)?->nodeValue);
        self::assertSame(['message.delivered', 'message.hard_bounced'], $this->texts($x, "//tr[@data-row='$id']//span[contains(@class, 'badge-gray')]"));

        // The endpoint's page: no deliveries yet, its actions in the kebab.
        $show = $this->dom($this->browser($owner, 'GET', "$base/$id"));
        self::assertSame('Orders', trim((string) $show->query('//h1')->item(0)?->textContent));
        self::assertSame('active', $show->query('//*[@data-state]/@data-state')->item(0)?->nodeValue);
        self::assertSame(1, $show->query('//*[@data-empty]')->length);
        self::assertSame(['Edit', 'Send test event', 'Rotate secret', 'Pause', 'Delete'], $this->texts($show, "//*[@data-kebab-for='webhook']//*[@role='menuitem']"));

        // Send test event: the modal, then the delivery's page.
        $modal = $this->dom($this->browser($owner, 'GET', "$base/$id/test"));
        self::assertSame('Send a test event to "Orders"?', trim((string) $modal->query('//h2')->item(0)?->textContent));
        self::assertSame("$base/$id/test", $modal->query('//form/@action')->item(0)?->nodeValue);
        $tested = $this->browser($owner, 'POST', "$base/$id/test");
        self::assertSame(303, $tested->status);
        $delivery = (string) $this->db->value('SELECT public_id FROM webhook_deliveries');
        self::assertSame("$base/$id/deliveries/$delivery", $tested->headers['Location']);
        $page = $this->dom($this->browser($owner, 'GET', "$base/$id/deliveries/$delivery"));
        self::assertSame(['Test event delivered: the endpoint answered 200.'], $this->texts($page, '//*[@data-toast="ok"]/span'));
        self::assertSame('succeeded', $page->query('//*[@data-state]/@data-state')->item(0)?->nodeValue);
        self::assertSame(1, $page->query('//*[@data-attempt="1"]')->length);
        self::assertStringContainsString('"type": "webhook.test"', (string) $page->query('//*[@data-request-body]')->item(0)?->textContent);
        self::assertSame('{"received":true}', trim((string) $page->query('//*[@data-response]')->item(0)?->textContent));
        self::assertSame(['Redeliver'], $this->texts($page, "//*[@data-kebab-for='delivery']//*[@role='menuitem']"));
        self::assertSame(1, count($this->hooks->requests));

        // Redeliver: a new delivery that names the original; the original stays as it ended.
        $modal = $this->dom($this->browser($owner, 'GET', "$base/$id/deliveries/$delivery/redeliver"));
        self::assertSame('Redeliver this webhook.test event?', trim((string) $modal->query('//h2')->item(0)?->textContent));
        $this->tick(); // Newest first is by id, whose time part comes from the frozen clock.
        $again = $this->browser($owner, 'POST', "$base/$id/deliveries/$delivery/redeliver");
        self::assertSame(303, $again->status);
        $second = (string) $this->db->value('SELECT public_id FROM webhook_deliveries WHERE redelivery_of IS NOT NULL');
        self::assertSame("$base/$id/deliveries/$second", $again->headers['Location']);
        $page = $this->dom($this->browser($owner, 'GET', "$base/$id/deliveries/$second"));
        self::assertSame("$base/$id/deliveries/$delivery", $page->query('//a[@data-original]/@href')->item(0)?->nodeValue);
        self::assertSame('pending', $page->query('//*[@data-state]/@data-state')->item(0)?->nodeValue);
        self::assertSame([], $this->texts($page, "//*[@data-kebab-for='delivery']//*[@role='menuitem']"), 'Not again while it is pending.');
        $this->services->worker(['default'])->run(drain: true);

        $show = $this->dom($this->browser($owner, 'GET', "$base/$id"));
        self::assertSame([$second, $delivery], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($show->query('//table[@data-resource="webhook_deliveries"]//tr/@data-row'))));
        self::assertSame(1, $show->query('//*[@data-redelivery]')->length);
        self::assertStringContainsString('2 succeeded, 0 pending, 0 exhausted', (string) $show->query('//*[@data-delivery-counts]')->item(0)?->textContent);
        $filtered = $this->dom($this->browser($owner, 'GET', "$base/$id", query: ['state' => 'exhausted']));
        self::assertSame(0, $filtered->query('//table[@data-resource="webhook_deliveries"]//tr[@data-row]')->length);
        $searched = $this->dom($this->browser($owner, 'GET', "$base/$id", query: ['q' => $second]));
        self::assertSame(1, $searched->query('//table[@data-resource="webhook_deliveries"]//tr[@data-row]')->length);

        // Rotate secret: the new one once, in a modal over the endpoint's page.
        $rotated = $this->browser($owner, 'POST', "$base/$id/rotate-secret");
        self::assertSame(200, $rotated->status);
        $x = $this->dom($rotated);
        $new = trim((string) $x->query('//pre[@id="new-secret"]')->item(0)?->textContent);
        self::assertMatchesRegularExpression('/^whsec_[0-9a-f]{48}$/', $new);
        self::assertNotSame($secret, $new);
        self::assertSame(1, $x->query('//*[@data-secret-modal]//*[@data-rotated]')->length);
        self::assertStringNotContainsString($new, $this->browser($owner, 'GET', "$base/$id")->body);

        // Pause and resume, each against the version the modal showed.
        $modal = $this->dom($this->browser($owner, 'GET', "$base/$id/pause"));
        $version = (string) $modal->query('//input[@name="_version"]/@value')->item(0)?->nodeValue;
        self::assertSame("$base/$id", $this->browser($owner, 'POST', "$base/$id/pause", ['_version' => $version])->headers['Location']);
        $show = $this->dom($this->browser($owner, 'GET', "$base/$id"));
        self::assertSame('paused', $show->query('//*[@data-state]/@data-state')->item(0)?->nodeValue);
        self::assertSame(['Edit', 'Send test event', 'Rotate secret', 'Resume', 'Delete'], $this->texts($show, "//*[@data-kebab-for='webhook']//*[@role='menuitem']"));
        $this->browser($owner, 'POST', "$base/$id/resume", ['_version' => $version]);
        self::assertSame(['Someone changed this endpoint after you opened it. Try again.'], $this->texts($this->dom($this->browser($owner, 'GET', "$base/$id")), '//*[@data-toast="error"]/span'));
        $version = (string) $this->dom($this->browser($owner, 'GET', "$base/$id/resume"))->query('//input[@name="_version"]/@value')->item(0)?->nodeValue;
        $this->browser($owner, 'POST', "$base/$id/resume", ['_version' => $version]);
        self::assertSame('active', $this->db->value('SELECT state FROM webhook_endpoints'));

        // Edit through the shared form: the ticked events come back ticked.
        $edit = $this->dom($this->browser($owner, 'GET', "$base/$id/edit"));
        self::assertSame(['message.delivered', 'message.hard_bounced'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($edit->query('//input[@name="event_types[]"][@checked]/@value'))));
        $saved = $this->browser($owner, 'POST', "$base/$id", ['_version' => (string) $edit->query('//input[@name="_version"]/@value')->item(0)?->nodeValue, 'url' => 'http://127.0.0.1:9/orders/ok', 'description' => 'Order system', 'event_types' => ['*']]);
        self::assertSame(303, $saved->status, $saved->body);
        self::assertSame(['Order system', '["*"]'], [$this->db->value('SELECT description FROM webhook_endpoints'), $this->db->value('SELECT event_types FROM webhook_endpoints')]);

        // Delete, restore from the endpoint's own page, then delete permanently with its deliveries.
        self::assertStringContainsString('its pending deliveries wait', (string) $this->dom($this->browser($owner, 'GET', "$base/$id/delete"))->query('//p')->item(0)?->textContent);
        $this->browser($owner, 'POST', "$base/$id/delete");
        $deleted = $this->dom($this->browser($owner, 'GET', "$base/$id"));
        self::assertSame(1, $deleted->query('//*[@data-deleted]')->length);
        self::assertSame(['Restore', 'Delete permanently'], $this->texts($deleted, "//*[@data-kebab-for='webhook']//*[@role='menuitem']"));
        $page = $this->dom($this->browser($owner, 'GET', "$base/$id/deliveries/$delivery"));
        self::assertSame([], $this->texts($page, "//*[@data-kebab-for='delivery']//*[@role='menuitem']"), 'No redelivery to a deleted endpoint.');
        $confirm = $this->dom($this->browser($owner, 'GET', "$base/$id/delete-permanently"));
        $token = (string) $confirm->query('//input[@name="confirm_token"]/@value')->item(0)?->nodeValue;
        $this->browser($owner, 'POST', "$base/$id/delete-permanently", ['confirm_token' => $token, 'confirm_name' => 'Order system']);
        self::assertSame([0, 0], [(int) $this->db->value('SELECT COUNT(*) FROM webhook_endpoints'), (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries')]);
    }

    public function testAViewerReadsEndpointsAndDeliveriesButIsOfferedNoChange(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $endpoint = $this->services->webhookService()->create($owner, $tenant->publicId, ['url' => 'http://127.0.0.1:9/fail', 'description' => 'Flaky', 'event_types' => ['*']]);
        $id = $endpoint['endpoint']->publicId;
        $delivery = $this->services->webhookService()->test($owner, $tenant->publicId, (string) $id)->publicId;
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $base = "/tenants/{$tenant->publicId}/webhooks";

        $list = $this->dom($this->browser($viewer, 'GET', $base));
        self::assertSame(0, $list->query('//a[@data-create]')->length);
        self::assertSame(0, $list->query('//*[@data-kebab-for]')->length);
        $show = $this->dom($this->browser($viewer, 'GET', "$base/$id"));
        self::assertSame(0, $show->query('//*[@data-kebab-for]')->length);
        self::assertStringContainsString('1 failed attempt in a row', (string) $show->query('//*[@data-failure-streak]')->item(0)?->textContent);
        $page = $this->dom($this->browser($viewer, 'GET', "$base/$id/deliveries/$delivery"));
        self::assertSame('pending', $page->query('//*[@data-state]/@data-state')->item(0)?->nodeValue);
        self::assertStringContainsString('Answered 500', (string) $page->query('//*[@data-attempt="1"]')->item(0)?->textContent);
        self::assertSame(0, $page->query('//*[@data-kebab-for]')->length);

        $requests = count($this->hooks->requests);
        $this->browser($viewer, 'POST', "$base/$id/test");
        $this->browser($viewer, 'POST', "$base/$id/rotate-secret");
        self::assertSame($requests, count($this->hooks->requests), 'The API refused the viewer: nothing was sent.');
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries'));
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE action = ?', ['webhook_endpoint.tested']));
    }
}
