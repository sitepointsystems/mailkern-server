<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\Import\MailImportRefused;
use Mailkern\MailServer\Import\MailImportSources;
use Mailkern\MailServer\InternalApi;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Fakes\FakeImapAccountCheck;
use Mailkern\Tests\Fakes\FakeMailImportSource;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Imports over IMAP from any other server (M8.5 slice I5, #899): created with the account and its password, which
 * mk-mail checks first; queued at once, the password sealed into the import, handed to the engine only while it is
 * to run, and dropped when it ends. The password never comes out of the API, the audit, the queue or MCP.
 */
final class MailboxImportImapTest extends AppTestCase
{
    private const string SERVICE_TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PASSWORD = 'mailkern-first-password';
    private const string IMAP_PASSWORD = 'imap-app-password-never-shown-0123';
    private const string ACCOUNT = 'imap.example.com:993/person@example.com';

    private FakeImapAccountCheck $check;
    private OpenApi $internalSpec;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::SERVICE_TOKEN]), $this->clock);
        $this->check = new FakeImapAccountCheck();
        $this->check->accounts[self::ACCOUNT] = self::IMAP_PASSWORD;
        $this->services->useMailImportSources(FakeMailImportSource::sources(new FakeMailImportSource($this->clock))->withImap($this->check));
        $this->internalSpec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
    }

    /** @return array<string, mixed> */
    private static function imap(array $change = []): array
    {
        return ['source' => 'imap', 'imap' => $change + ['host' => 'IMAP.Example.com', 'username' => 'person@example.com', 'password' => self::IMAP_PASSWORD]];
    }

    public function testAnImportOverImapFromCreateToItsEnd(): void
    {
        ['tenant' => $tenant, 'base' => $base, 'secret' => $secret] = $this->setUpMailbox();
        $bodies = [];

        $created = $this->http('POST', $base, $secret, self::imap());
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('mailbox_imports.create', 201, $created->data());
        $bodies[] = $created->body;
        $import = $created->data();
        $id = $import['id'];
        self::assertSame(['imap', 'queued', null, null, true, 'imap.example.com/person@example.com'], [$import['source'], $import['state'], $import['state_reason'], $import['sign_in'], $import['token_held'], $import['source_account']]);
        self::assertNotNull($import['signed_in_at']);
        self::assertSame([self::ACCOUNT], $this->check->asked, 'mk-mail checked the account first, the host in lower case');

        // the password is sealed to this import, not in the row in clear
        $row = $this->db->row('SELECT refresh_token_sealed, sign_in_handle_sealed FROM mailbox_imports WHERE public_id = ?', [$id]);
        self::assertStringStartsWith('v1.', (string) $row['refresh_token_sealed']);
        self::assertStringNotContainsString(self::IMAP_PASSWORD, (string) $row['refresh_token_sealed']);
        self::assertNull($row['sign_in_handle_sealed']);

        // the engine's queue names the account, without the password; the token call hands the password over
        $queue = $this->internal('GET', '/internal/v1/mailbox-imports', '');
        self::assertSame(200, $queue->status, $queue->body);
        $this->assertInternalSchema($queue, 'internalImportQueue');
        self::assertSame([['imap', 'imap.example.com/person@example.com']], array_map(static fn (array $i): array => [$i['source'], $i['account']], $queue->data()['imports']));
        $bodies[] = $queue->body;
        $token = $this->internal('POST', "/internal/v1/mailbox-imports/$id/token", '{}');
        self::assertSame(['refresh_token' => self::IMAP_PASSWORD], $token->data());

        // one import at a time a mailbox, whatever its source
        self::assertSame([409, 'import_running'], $this->answer($this->http('POST', $base, $secret, ['source' => 'microsoft_365'])));
        // pause keeps the password, for the resume; the end drops it
        $paused = $this->http('POST', "$base/$id/pause", $secret);
        self::assertSame(['paused', true], [$paused->data()['state'], $paused->data()['token_held']]);
        self::assertSame('queued', $this->http('POST', "$base/$id/resume", $secret)->data()['state']);
        $end = $this->internal('POST', "/internal/v1/mailbox-imports/$id/progress", json_encode(['state' => 'failed', 'reason' => 'sign_in_refused', 'folders_total' => 3, 'folders_done' => 1, 'messages' => 4, 'bytes' => 400, 'errors' => 0, 'last_error' => 'the source refused the login'], JSON_THROW_ON_ERROR));
        self::assertSame(['failed', 'sign_in_refused', false], [$end->data()['state'], $end->data()['state_reason'], $end->data()['go_on']]);
        self::assertNull($this->db->value('SELECT refresh_token_sealed FROM mailbox_imports WHERE public_id = ?', [$id]));
        self::assertSame([404, 'no_token'], $this->answer($this->internal('POST', "/internal/v1/mailbox-imports/$id/token", '{}')));
        $got = $this->http('GET', "$base/$id", $secret);
        $this->assertMatchesResponseSchema('mailbox_imports.get', 200, $got->data());
        $bodies[] = $got->body;

        // a new import of the same account may start now, and is cancelled: the password goes at once
        $this->tick();
        $again = $this->http('POST', $base, $secret, self::imap());
        self::assertSame(201, $again->status, $again->body);
        $cancelled = $this->http('POST', "$base/{$again->data()['id']}/cancel", $secret);
        self::assertSame(['cancelled', false], [$cancelled->data()['state'], $cancelled->data()['token_held']]);
        $bodies[] = $cancelled->body;

        // the audit names the import, the source and the account, never the password
        $audit = $this->db->rows("SELECT action, detail FROM audit_events WHERE action LIKE 'mailbox.import%' ORDER BY id");
        self::assertSame(['import' => $id, 'source' => 'imap', 'account' => 'imap.example.com/person@example.com', 'outcome' => 'ok'], json_decode((string) $audit[0]['detail'], true));
        foreach ([...array_column($audit, 'detail'), ...$bodies] as $text) {
            self::assertStringNotContainsString(self::IMAP_PASSWORD, (string) $text);
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_imports WHERE refresh_token_sealed IS NOT NULL'));
        unset($tenant);
    }

    public function testAnAccountOnAnotherPortIsNamedWithIt(): void
    {
        ['base' => $base, 'secret' => $secret] = $this->setUpMailbox();
        $this->check->accounts['mail.example.net:1993/person'] = 'other-password';
        $account = ['host' => 'mail.example.net', 'port' => 1993, 'username' => 'person', 'password' => 'other-password'];
        // another port than 993 is asked for (#1054): without allow_any_port it is not dialled
        $refused = $this->http('POST', $base, $secret, ['source' => 'imap', 'imap' => $account]);
        self::assertSame([422, '/imap/port', 'port_not_usual'], [$refused->status, $refused->data()['errors'][0]['pointer'] ?? null, $refused->data()['errors'][0]['code'] ?? null], $refused->body);
        self::assertSame([], $this->check->asked);
        $created = $this->http('POST', $base, $secret, ['source' => 'imap', 'imap' => $account + ['allow_any_port' => true]]);
        self::assertSame([201, 'mail.example.net:1993/person'], [$created->status, $created->data()['source_account'] ?? null], $created->body);
    }

    public function testWhatTheCheckRefuses(): void
    {
        ['base' => $base, 'secret' => $secret] = $this->setUpMailbox();
        $wrong = $this->http('POST', $base, $secret, self::imap(['password' => 'not-the-password']));
        self::assertSame([422, 'validation_failed'], $this->answer($wrong));
        self::assertSame([['pointer' => '/imap/password', 'code' => 'sign_in_refused']], array_map(static fn (array $e): array => ['pointer' => $e['pointer'], 'code' => $e['code']], $wrong->data()['errors']));
        foreach (['certificate_refused' => '/imap/port', 'tls_unavailable' => '/imap/port', 'address_refused' => '/imap/host'] as $reason => $pointer) {
            $this->check->otherwise = new MailImportRefused($reason, "Refused: $reason.");
            $r = $this->http('POST', $base, $secret, self::imap(['password' => 'not-the-password']));
            self::assertSame([$pointer, $reason], [$r->data()['errors'][0]['pointer'] ?? null, $r->data()['errors'][0]['code'] ?? null], $reason);
        }
        $this->check->otherwise = new \RuntimeException('The mail server did not answer.');
        self::assertSame([503, 'source_unreachable'], $this->answer($this->http('POST', $base, $secret, self::imap(['password' => 'not-the-password']))));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_imports'), 'nothing is kept of a refused account');
        // each refused check is audited with its outcome (#1054); the mail server not answering dialled nothing
        $audit = $this->db->rows("SELECT action, detail FROM audit_events WHERE action LIKE 'mailbox.import%' ORDER BY id");
        self::assertSame(array_fill(0, 4, 'mailbox.import_check_failed'), array_column($audit, 'action'));
        self::assertSame(['sign_in_refused', 'certificate_refused', 'tls_unavailable', 'address_refused'], array_map(static fn (array $a): string => json_decode((string) $a['detail'], true)['outcome'], $audit));
        self::assertSame(['source' => 'imap', 'account' => 'imap.example.com/person@example.com', 'outcome' => 'sign_in_refused'], json_decode((string) $audit[0]['detail'], true));

        // no mail server: imports over IMAP are not available
        $this->services->useMailImportSources(new MailImportSources());
        self::assertSame([503, 'source_unavailable'], $this->answer($this->http('POST', $base, $secret, self::imap())));
    }

    public function testTheAccountIsValidatedFieldByField(): void
    {
        ['base' => $base, 'secret' => $secret] = $this->setUpMailbox();
        $cases = [
            [['source' => 'imap'], ['/imap' => 'required']],
            [['source' => 'imap', 'imap' => 'imap.example.com'], ['/imap' => 'type']],
            [['source' => 'microsoft_365', 'imap' => ['host' => 'imap.example.com']], ['/imap' => 'not_allowed']],
            [['source' => 'imap', 'imap' => new \stdClass()], ['/imap/host' => 'required', '/imap/username' => 'required', '/imap/password' => 'required']],
            [['source' => 'imap', 'imap' => []], ['/imap' => 'type']],
            [self::imap(['host' => '10.0.0.1']), ['/imap/host' => 'format']],
            [self::imap(['host' => 'imap.example.com.']), ['/imap/host' => 'format']],
            [self::imap(['host' => 'imap_example.com']), ['/imap/host' => 'format']],
            [self::imap(['port' => 0]), ['/imap/port' => 'range']],
            [self::imap(['port' => '993']), ['/imap/port' => 'type']],
            [self::imap(['username' => 'a person']), ['/imap/username' => 'format']],
            [self::imap(['username' => str_repeat('u', 250)]), ['/imap/username' => 'max_length']],
            [self::imap(['password' => "line\nbreak"]), ['/imap/password' => 'format']],
            [self::imap(['password' => str_repeat('p', 1025)]), ['/imap/password' => 'max_length']],
            [self::imap(['starttls' => true]), ['/imap/starttls' => 'unknown_field']],
            [self::imap(['port' => 143]), ['/imap/port' => 'port_not_usual']],
            [self::imap(['port' => 143, 'allow_any_port' => 'yes']), ['/imap/allow_any_port' => 'type']],
        ];
        foreach ($cases as [$body, $want]) {
            $r = $this->http('POST', $base, $secret, $body);
            self::assertSame(422, $r->status, json_encode($body) . ' ' . $r->body);
            $got = [];
            foreach ($r->data()['errors'] ?? [] as $e) {
                $got[$e['pointer']] = $e['code'];
            }
            self::assertSame($want, $got, json_encode($body));
            self::assertStringNotContainsString(self::IMAP_PASSWORD, $r->body);
        }
        self::assertSame([], $this->check->asked, 'an account that is not one is never sent to the mail server');
        // a password is taken as it is: spaces at its ends belong to it
        $this->check->accounts[self::ACCOUNT] = ' spaced password ';
        self::assertSame(201, $this->http('POST', $base, $secret, self::imap(['password' => ' spaced password ']))->status);
    }

    public function testTheToolOverMcp(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $actor = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Tool key')['actor'];
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'mailbox_imports_create', 'arguments' => ['tenant' => $tenant->publicId, 'mailbox' => $mailbox] + self::imap()]], $actor);
        $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        self::assertFalse($result['isError'] ?? false, json_encode($result));
        self::assertSame(['imap', 'queued'], [$result['structuredContent']['source'] ?? null, $result['structuredContent']['state'] ?? null]);
        self::assertStringNotContainsString(self::IMAP_PASSWORD, json_encode($result, JSON_THROW_ON_ERROR));
    }

    /** @return array{tenant: \Mailkern\Tenants\Tenant, mailbox: string, base: string, secret: string} */
    private function setUpMailbox(): array
    {
        $tenant = $this->tenant('Mail Co');
        $actor = $this->operatorActor();
        $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD])->publicId;
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret'];
        return ['tenant' => $tenant, 'mailbox' => $mailbox, 'base' => "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports", 'secret' => $secret];
    }

    private function internal(string $method, string $path, string $body): Response
    {
        $headers = ['authorization' => 'Bearer ' . self::SERVICE_TOKEN, 'content-type' => 'application/json'];
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $headers, [], $body, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    private function assertInternalSchema(Response $r, string $operation): void
    {
        $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 16, JSON_THROW_ON_ERROR), $this->internalSpec->operation($operation)->responses['200'] ?? []);
        self::assertSame([], $errors, $r->body);
    }

    /** @return array{0: int, 1: ?string} */
    private function answer(Response $response): array
    {
        return [$response->status, $response->data()['code'] ?? null];
    }
}
