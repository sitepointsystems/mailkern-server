<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Http\Response;
use Mailkern\MailServer\Linked\LinkedAccountCalendar;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Fakes\FakeLinkedAccountCheck;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Linked accounts (#1031, slice L1 of the live linked accounts): another provider's mailbox linked to a mailbox, with
 * its servers (a preset or typed by hand), its Identity and its password, tested by the mail server before it is kept
 * and sealed once kept. The password never comes out of the API, the audit or MCP, and a refused account leaves
 * nothing behind.
 */
final class LinkedAccountApiTest extends AppTestCase
{
    private const string MAILBOX_PASSWORD = 'mailkern-first-password';
    private const string APP_PASSWORD = 'linked-app-password-never-shown-0123';
    private const string NEW_PASSWORD = 'linked-app-password-the-second-4567';
    private const string ADDRESS = 'person@gmail.example';

    private FakeLinkedAccountCheck $check;

    protected function setUp(): void
    {
        parent::setUp();
        $this->check = new FakeLinkedAccountCheck();
        foreach (['imap.gmail.com:993', 'smtp.gmail.com:465'] as $server) {
            $this->check->logins["$server/" . self::ADDRESS] = self::APP_PASSWORD;
        }
        $this->services->useLinkedAccountCheck($this->check);
    }

    /** @return array<string, mixed> */
    private static function gmail(array $change = []): array
    {
        return $change + ['address' => 'Person@Gmail.example', 'display_name' => 'A Person', 'preset' => 'gmail', 'password' => self::APP_PASSWORD];
    }

    /** @return array<string, mixed> */
    private static function ownServers(array $change = []): array
    {
        return $change + [
            'address' => 'someone@example.net', 'password' => self::APP_PASSWORD,
            'imap' => ['host' => 'IMAP.Example.net'], 'smtp' => ['host' => 'smtp.example.net', 'security' => 'starttls'],
        ];
    }

    public function testALinkedAccountFromTheTestToItsRemoval(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'base' => $base, 'secret' => $secret] = $this->setUpMailbox();
        $bodies = [];

        $presets = $this->http('GET', "/v1/tenants/{$tenant->publicId}/linked-account-presets", $secret);
        self::assertSame(200, $presets->status, $presets->body);
        $this->assertMatchesResponseSchema('linked_accounts.presets', 200, $presets->data());
        self::assertSame(['mailkern', 'gmail', 'icloud', 'fastmail'], array_column($presets->data()['data'], 'id'));
        self::assertSame(['host' => 'smtp.gmail.com', 'port' => 465, 'security' => 'tls'], $presets->data()['data'][1]['smtp']);

        // a test before saving: a refusal is an answer, and nothing is kept either way
        $tested = $this->http('POST', "$base/check", $secret, self::gmail(['password' => 'not-the-password']));
        self::assertSame(200, $tested->status, $tested->body);
        $this->assertMatchesResponseSchema('linked_accounts.check', 200, $tested->data());
        self::assertSame([false, 'refused', 'sign_in_refused', 'refused'], [$tested->data()['ok'], $tested->data()['imap']['state'], $tested->data()['imap']['reason'], $tested->data()['smtp']['state']]);
        $tested = $this->http('POST', "$base/check", $secret, self::gmail());
        self::assertSame([true, 'ok', 'ok'], [$tested->data()['ok'], $tested->data()['imap']['state'], $tested->data()['smtp']['state']]);
        $bodies[] = $tested->body;
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM linked_accounts'));
        // each test is audited with the servers and its outcome (#1054), never the password
        $tests = $this->db->rows("SELECT action, detail FROM audit_events WHERE action LIKE 'mailbox.linked_account%' ORDER BY id");
        self::assertSame(['mailbox.linked_account_tested', 'mailbox.linked_account_tested'], array_column($tests, 'action'));
        self::assertSame(['address' => self::ADDRESS, 'imap' => 'imap.gmail.com:993', 'smtp' => 'smtp.gmail.com:465', 'outcome' => 'failed', 'imap_outcome' => 'sign_in_refused', 'smtp_outcome' => 'sign_in_refused'], json_decode((string) $tests[0]['detail'], true));
        self::assertSame(['ok', 'ok', 'ok'], array_values(array_intersect_key(json_decode((string) $tests[1]['detail'], true), ['outcome' => 1, 'imap_outcome' => 1, 'smtp_outcome' => 1])));

        $created = $this->http('POST', $base, $secret, self::gmail());
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('linked_accounts.create', 201, $created->data());
        $bodies[] = $created->body;
        $account = $created->data();
        $id = $account['id'];
        self::assertSame([self::ADDRESS, ['email' => self::ADDRESS, 'name' => 'A Person'], 'gmail', self::ADDRESS, ['host' => 'imap.gmail.com', 'port' => 993], ['host' => 'smtp.gmail.com', 'port' => 465, 'security' => 'tls'], 'password', true, 12, 'active', null],
            [$account['address'], $account['identity'], $account['preset'], $account['username'], $account['imap'], $account['smtp'], $account['auth'], $account['credentials_held'], $account['history_months'], $account['state'], $account['state_reason']]);
        self::assertTrue($account['last_check']['ok']);
        self::assertSame('"v1"', $created->headers['ETag'] ?? null);
        self::assertSame('imap imap.gmail.com:993/' . self::ADDRESS . ' smtp smtp.gmail.com:465/tls/' . self::ADDRESS, $this->check->asked[2], 'the mail server tested the preset\'s servers with the address as the login');

        // the password is sealed to this account, not in the row in clear; the store is its own
        $row = $this->db->row('SELECT password_sealed, store_id FROM linked_accounts WHERE public_id = ?', [$id]);
        self::assertStringStartsWith('v1.', (string) $row['password_sealed']);
        self::assertStringNotContainsString(self::APP_PASSWORD, (string) $row['password_sealed']);
        self::assertMatchesRegularExpression('/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/', (string) $row['store_id']);
        self::assertNotSame($row['store_id'], $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$mailbox]));
        $service = $this->services->linkedAccountService();
        $record = $service->get($this->operatorActor(), $tenant->publicId, $mailbox, $id);
        self::assertSame(self::APP_PASSWORD, $service->password($record));
        // a sealed value copied onto another account does not open there
        $this->tick();
        $other = $this->http('POST', $base, $secret, self::ownServers(['address' => 'other@example.net']));
        self::assertSame([422, 'validation_failed'], $this->answer($other), 'the fake knows no login there');
        $this->check->logins['imap.example.net:993/someone@example.net'] = self::APP_PASSWORD;
        $this->check->logins['smtp.example.net:587/someone@example.net'] = self::APP_PASSWORD;
        $second = $this->http('POST', $base, $secret, self::ownServers());
        self::assertSame(201, $second->status, $second->body);
        self::assertSame([null, ['host' => 'imap.example.net', 'port' => 993], ['host' => 'smtp.example.net', 'port' => 587, 'security' => 'starttls'], ''], [$second->data()['preset'], $second->data()['imap'], $second->data()['smtp'], $second->data()['identity']['name']]);
        $this->db->execute('UPDATE linked_accounts SET password_sealed = ? WHERE public_id = ?', [$row['password_sealed'], $second->data()['id']]);
        self::assertNull($service->password($service->get($this->operatorActor(), $tenant->publicId, $mailbox, $second->data()['id'])));

        $list = $this->http('GET', $base, $secret);
        $this->assertMatchesResponseSchema('linked_accounts.list', 200, $list->data());
        self::assertSame([$id, $second->data()['id']], array_column($list->data()['data'], 'id'));
        $bodies[] = $list->body;

        // a display name or the history alone is not tested
        $asked = count($this->check->asked);
        $renamed = $this->http('PATCH', "$base/$id", $secret, ['display_name' => 'Person at Gmail', 'history_months' => null], ['If-Match' => '"v1"']);
        self::assertSame(200, $renamed->status, $renamed->body);
        $this->assertMatchesResponseSchema('linked_accounts.update', 200, $renamed->data());
        self::assertSame(['Person at Gmail', null, 2], [$renamed->data()['identity']['name'], $renamed->data()['history_months'], $renamed->data()['version']]);
        self::assertCount($asked, $this->check->asked);
        self::assertSame([412, 'version_mismatch'],$this->answer($this->http('PATCH', "$base/$id", $secret, ['display_name' => 'Late'], ['If-Match' => '"v1"'])));
        self::assertSame([428, 'version_required'], $this->answer($this->http('PATCH', "$base/$id", $secret, ['display_name' => 'Late'])));
        // a new password is tested before it is kept; a refused one changes nothing
        $refused = $this->http('PATCH', "$base/$id", $secret, ['password' => self::NEW_PASSWORD], ['If-Match' => '"v2"']);
        self::assertSame([422, '/password', 'sign_in_refused'], [$refused->status, $refused->data()['errors'][0]['pointer'] ?? null, $refused->data()['errors'][0]['code'] ?? null]);
        self::assertSame(self::APP_PASSWORD, $service->password($record));
        foreach (['imap.gmail.com:993', 'smtp.gmail.com:465'] as $server) {
            $this->check->logins["$server/" . self::ADDRESS] = self::NEW_PASSWORD;
        }
        $changed = $this->http('PATCH', "$base/$id", $secret, ['password' => self::NEW_PASSWORD], ['If-Match' => '"v2"']);
        self::assertSame([200, 3, true], [$changed->status, $changed->data()['version'] ?? null, $changed->data()['credentials_held'] ?? null], $changed->body);
        self::assertSame(self::NEW_PASSWORD, $service->password($record));
        $bodies[] = $changed->body;

        // the saved account is tested again with its kept password, and the outcome is kept
        $this->check->servers['smtp.gmail.com:465'] = 'certificate_refused';
        $checked = $this->http('POST', "$base/$id/check", $secret);
        self::assertSame(200, $checked->status, $checked->body);
        $this->assertMatchesResponseSchema('linked_accounts.check_saved', 200, $checked->data());
        self::assertSame([false, 'ok', 'certificate_refused'], [$checked->data()['last_check']['ok'], $checked->data()['last_check']['imap']['state'], $checked->data()['last_check']['smtp']['reason']]);
        unset($this->check->servers['smtp.gmail.com:465']);

        // pause and resume
        $paused = $this->http('POST', "$base/$id/pause", $secret);
        $this->assertMatchesResponseSchema('linked_accounts.pause', 200, $paused->data());
        self::assertSame(['paused', 'by_person'], [$paused->data()['state'], $paused->data()['state_reason']]);
        self::assertSame($paused->data()['version'], $this->http('POST', "$base/$id/pause", $secret)->data()['version'], 'paused again changes nothing');
        $resumed = $this->http('POST', "$base/$id/resume", $secret);
        $this->assertMatchesResponseSchema('linked_accounts.resume', 200, $resumed->data());
        self::assertSame(['active', null], [$resumed->data()['state'], $resumed->data()['state_reason']]);
        self::assertSame([409, 'not_paused'], $this->answer($this->http('POST', "$base/$id/resume", $secret)));
        $got = $this->http('GET', "$base/$id", $secret);
        $this->assertMatchesResponseSchema('linked_accounts.get', 200, $got->data());
        $bodies[] = $got->body;

        // removed: the row and its sealed password go
        self::assertSame(204, $this->http('DELETE', "$base/$id", $secret)->status);
        self::assertSame([404, 'not_found'], $this->answer($this->http('GET', "$base/$id", $secret)));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM linked_accounts WHERE public_id = ?', [$id]));

        // the audit names the account, its address and its servers, never a password
        $audit = $this->db->rows("SELECT action, detail FROM audit_events WHERE action LIKE 'mailbox.linked_account%' AND action <> 'mailbox.linked_account_tested' ORDER BY id");
        self::assertSame(['mailbox.linked_account_created', 'mailbox.linked_account_created', 'mailbox.linked_account_updated', 'mailbox.linked_account_updated', 'mailbox.linked_account_checked', 'mailbox.linked_account_paused', 'mailbox.linked_account_resumed', 'mailbox.linked_account_removed'], array_column($audit, 'action'));
        self::assertSame(['linked_account' => $id, 'address' => self::ADDRESS, 'preset' => 'gmail', 'imap' => 'imap.gmail.com:993', 'smtp' => 'smtp.gmail.com:465'], json_decode((string) $audit[0]['detail'], true));
        self::assertSame(['linked_account' => $id, 'password' => 'changed'], json_decode((string) $audit[3]['detail'], true));
        self::assertSame(['linked_account' => $id, 'outcome' => 'failed', 'imap' => 'ok', 'smtp' => 'certificate_refused'], json_decode((string) $audit[4]['detail'], true));
        foreach ([...array_column($audit, 'detail'), ...array_column($tests, 'detail'), ...$bodies] as $text) {
            self::assertStringNotContainsString(self::APP_PASSWORD, (string) $text);
            self::assertStringNotContainsString(self::NEW_PASSWORD, (string) $text);
        }
    }

    public function testWhatTheTestRefusesLeavesNothing(): void
    {
        ['base' => $base, 'secret' => $secret] = $this->setUpMailbox();
        $this->check->logins['imap.example.net:993/someone@example.net'] = self::APP_PASSWORD;
        $this->check->logins['smtp.example.net:587/someone@example.net'] = self::APP_PASSWORD;
        $cases = [
            [self::gmail(['password' => 'wrong']), 422, ['/password' => 'sign_in_refused']],
            [['servers' => ['imap.example.net:993' => 'certificate_refused']], 422, ['/imap/port' => 'certificate_refused']],
            [['servers' => ['smtp.example.net:587' => 'tls_unavailable']], 422, ['/smtp/port' => 'tls_unavailable']],
            [['servers' => ['imap.example.net:993' => 'address_refused', 'smtp.example.net:587' => 'address_refused']], 422, ['/imap/host' => 'address_refused', '/smtp/host' => 'address_refused']],
            [['servers' => ['smtp.example.net:587' => 'unreachable']], 503, 'server_unreachable'],
            [['down' => true], 503, 'mail_server_unavailable'],
        ];
        foreach ($cases as [$setup, $status, $want]) {
            $this->check->servers = $setup['servers'] ?? [];
            $this->check->down = $setup['down'] ?? false;
            $body = isset($setup['servers']) || isset($setup['down']) ? self::ownServers() : $setup;
            $r = $this->http('POST', $base, $secret, $body);
            self::assertSame($status, $r->status, $r->body);
            if (is_array($want)) {
                $got = [];
                foreach ($r->data()['errors'] as $e) {
                    $got[$e['pointer']] = $e['code'];
                }
                self::assertSame($want, $got, $r->body);
            } else {
                self::assertSame($want, $r->data()['code'] ?? null);
            }
            self::assertStringNotContainsString(self::APP_PASSWORD, $r->body);
        }
        // a preset's server refusing its certificate is the preset's to answer for
        $this->check->down = false;
        $this->check->servers = ['smtp.gmail.com:465' => 'certificate_refused'];
        $r = $this->http('POST', $base, $secret, self::gmail());
        self::assertSame(['/preset', 'certificate_refused'], [$r->data()['errors'][0]['pointer'] ?? null, $r->data()['errors'][0]['code'] ?? null]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM linked_accounts'), 'nothing is kept of a refused account');
        // but every refused test that dialled is audited (#1054): six, not the one the mail server did not answer
        self::assertSame(['mailbox.linked_account_tested' => 6], array_count_values(array_column($this->db->rows("SELECT action FROM audit_events WHERE action LIKE 'mailbox.linked_account%'"), 'action')));

        // no mail server: linked accounts are not available, not even their test
        $this->services->useLinkedAccountCheck(null);
        self::assertSame([503, 'check_unavailable'], $this->answer($this->http('POST', $base, $secret, self::gmail())));
        self::assertSame([503, 'check_unavailable'], $this->answer($this->http('POST', "$base/check", $secret, self::gmail())));
    }

    public function testTheBodyIsValidatedFieldByField(): void
    {
        ['base' => $base, 'secret' => $secret] = $this->setUpMailbox();
        $cases = [
            [new \stdClass(), ['/address' => 'required', '/imap' => 'required', '/smtp' => 'required', '/password' => 'required']],
            [self::gmail(['address' => 'not an address']), ['/address' => 'format']],
            [self::gmail(['preset' => 'hotmail']), ['/preset' => 'enum']],
            [self::gmail(['imap' => ['host' => 'imap.example.net']]), ['/imap' => 'not_allowed']],
            [self::ownServers(['imap' => 'imap.example.net']), ['/imap' => 'type']],
            [self::ownServers(['imap' => ['host' => '10.0.0.1']]), ['/imap/host' => 'format']],
            [self::ownServers(['imap' => ['host' => 'imap.example.net', 'starttls' => true]]), ['/imap/starttls' => 'unknown_field']],
            [self::ownServers(['smtp' => ['host' => 'smtp.example.net', 'security' => 'none']]), ['/smtp/security' => 'enum']],
            [self::ownServers(['smtp' => ['host' => 'smtp.example.net', 'port' => 70000]]), ['/smtp/port' => 'range']],
            [self::ownServers(['smtp' => ['host' => 'smtp.example.net', 'port' => '465']]), ['/smtp/port' => 'type']],
            [self::ownServers(['imap' => ['host' => 'imap.example.net', 'port' => 143]]), ['/imap/port' => 'port_not_usual']],
            [self::ownServers(['smtp' => ['host' => 'smtp.example.net', 'port' => 25]]), ['/smtp/port' => 'port_not_usual']],
            [self::ownServers(['smtp' => ['host' => 'smtp.example.net', 'port' => 2525, 'allow_any_port' => 1]]), ['/smtp/allow_any_port' => 'type']],
            [self::gmail(['username' => 'a person']), ['/username' => 'format']],
            [self::gmail(['password' => "line\nbreak"]), ['/password' => 'format']],
            [self::gmail(['password' => str_repeat('p', 1025)]), ['/password' => 'max_length']],
            [self::gmail(['history_months' => -1]), ['/history_months' => 'range']],
            [self::gmail(['display_name' => str_repeat('n', 257)]), ['/display_name' => 'max_length']],
            [self::gmail(['oauth' => true]), ['/oauth' => 'unknown_field']],
        ];
        foreach ($cases as [$body, $want]) {
            foreach ([$base, "$base/check"] as $path) {
                $r = $this->http('POST', $path, $secret, $body);
                self::assertSame(422, $r->status, json_encode($body) . ' ' . $r->body);
                $got = [];
                foreach ($r->data()['errors'] ?? [] as $e) {
                    $got[$e['pointer']] = $e['code'];
                }
                self::assertSame($want, $got, "$path " . json_encode($body));
                self::assertStringNotContainsString(self::APP_PASSWORD, $r->body);
            }
        }
        self::assertSame([], $this->check->asked, 'an account that is not one is never sent to the mail server');
    }

    public function testWhatAMailboxCanLink(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'base' => $base, 'secret' => $secret] = $this->setUpMailbox();
        self::assertSame([422, '/address', 'own_address'], $this->fieldAnswer($this->http('POST', $base, $secret, self::gmail(['address' => 'ONE@mail.example.com']))));
        self::assertSame(201, $this->http('POST', $base, $secret, self::gmail())->status);
        self::assertSame([409, 'already_linked'], $this->answer($this->http('POST', $base, $secret, self::gmail(['address' => self::ADDRESS]))));
        $link = function (int $i) use ($base, $secret): \Mailkern\Http\Response {
            $this->tick();
            $address = "person$i@example.net";
            $this->check->logins["imap.example.net:993/$address"] = self::APP_PASSWORD;
            $this->check->logins["smtp.example.net:587/$address"] = self::APP_PASSWORD;
            return $this->http('POST', $base, $secret, self::ownServers(['address' => $address]));
        };
        // #2240: no limit unless an operator sets one, so an 11th account links
        for ($i = 2; $i <= 11; $i++) {
            self::assertSame(201, $link($i)->status, "account $i");
        }
        $limit = $this->services->linkedAccountLimit();
        $limit->update($this->operatorActor(), 0, ['max_per_mailbox' => 11]);
        self::assertSame([409, 'limit_reached'], $this->answer($link(12)), 'a set limit refuses the next one');

        // a lower limit keeps the accounts there are, working: they are listed for the pull, paused and resumed
        $limit->update($this->operatorActor(), 1, ['max_per_mailbox' => 1]);
        self::assertSame([409, 'limit_reached'], $this->answer($link(12)));
        self::assertSame(11, (int) $this->db->value("SELECT COUNT(*) FROM linked_accounts WHERE state = 'active'"));
        $id = (string) $this->db->value('SELECT public_id FROM linked_accounts ORDER BY id DESC LIMIT 1');
        self::assertSame('paused', $this->http('POST', "$base/$id/pause", $secret)->data()['state'] ?? null);
        self::assertSame('active', $this->http('POST', "$base/$id/resume", $secret)->data()['state'] ?? null);

        // and taking the limit away lets the next one in at once
        $limit->update($this->operatorActor(), 2, ['max_per_mailbox' => null]);
        self::assertSame(201, $link(12)->status);

        // a shared mailbox never logs in, and has no linked accounts
        $shared = $this->services->sharedMailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'team@mail.example.com'])->publicId;
        self::assertSame([404, 'not_found'], $this->answer($this->http('POST', "/v1/tenants/{$tenant->publicId}/mailboxes/$shared/linked-accounts", $secret, self::gmail())));

        // a key without the scope, and a key with read only
        $other = $this->key($tenant, [Scope::MAILBOXES_READ, Scope::MAILBOXES_WRITE], 'Mailbox key')['secret'];
        self::assertSame(403, $this->http('GET', $base, $other)->status);
        $read = $this->key($tenant, [Scope::LINKED_ACCOUNTS_READ], 'Read key')['secret'];
        self::assertSame(200, $this->http('GET', $base, $read)->status);
        self::assertSame(403, $this->http('POST', "$base/check", $read, self::gmail())->status);
        unset($mailbox);
    }

    public function testDeletingTheMailboxPausesItsAccountsAndDropsTheirPasswords(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'base' => $base, 'secret' => $secret] = $this->setUpMailbox();
        $id = $this->http('POST', $base, $secret, self::gmail())->data()['id'];
        $actor = $this->operatorActor();
        $this->services->mailboxService()->delete($actor, $tenant->publicId, $mailbox);
        $after = $this->http('GET', "$base/$id", $secret)->data();
        self::assertSame(['paused', 'mailbox_deleted', false], [$after['state'], $after['state_reason'], $after['credentials_held']]);
        self::assertNull($this->db->value('SELECT password_sealed FROM linked_accounts WHERE public_id = ?', [$id]));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.linked_account_paused'"));
        self::assertSame([409, 'deleted'], $this->answer($this->http('POST', "$base/$id/resume", $secret)));
        self::assertSame([409, 'no_password'], $this->answer($this->http('POST', "$base/$id/check", $secret)));
        self::assertSame([409, 'deleted'], $this->answer($this->http('POST', $base, $secret, self::ownServers())));

        // erasing it would take its linked accounts with it
        $plan = $this->services->mailboxService()->previewHardDelete($actor, $tenant->publicId, $mailbox);
        self::assertContains('linked_account', array_column($plan['will_delete'] ?? [], 'type'), json_encode($plan));

        // restored: the account stays paused until it has a password again
        $this->services->mailboxService()->restore($actor, $tenant->publicId, $mailbox);
        self::assertSame([409, 'no_password'], $this->answer($this->http('POST', "$base/$id/resume", $secret)));
        $version = $after['version'];
        self::assertSame([422, '/password', 'required'], $this->fieldAnswer($this->http('PATCH', "$base/$id", $secret, ['username' => 'person'], ['If-Match' => "\"v$version\""])));
        $given = $this->http('PATCH', "$base/$id", $secret, ['password' => self::APP_PASSWORD], ['If-Match' => "\"v$version\""]);
        self::assertSame([200, true], [$given->status, $given->data()['credentials_held'] ?? null], $given->body);
        self::assertSame('active', $this->http('POST', "$base/$id/resume", $secret)->data()['state'] ?? null);
    }

    public function testTheToolsOverMcp(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $actor = $this->key($tenant, [Scope::LINKED_ACCOUNTS_READ, Scope::LINKED_ACCOUNTS_WRITE], 'Tool key')['actor'];
        $call = function (string $tool, array $arguments) use ($actor): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $tool, 'arguments' => $arguments]], $actor);
            $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
            self::assertStringNotContainsString(self::APP_PASSWORD, json_encode($result, JSON_THROW_ON_ERROR));
            return $result;
        };
        $tested = $call('linked_accounts_check', ['tenant' => $tenant->publicId, 'mailbox' => $mailbox] + self::gmail());
        self::assertTrue($tested['structuredContent']['ok'] ?? null, json_encode($tested));
        $created = $call('linked_accounts_create', ['tenant' => $tenant->publicId, 'mailbox' => $mailbox] + self::gmail());
        self::assertFalse($created['isError'] ?? false, json_encode($created));
        self::assertSame(['gmail', 'active'], [$created['structuredContent']['preset'] ?? null, $created['structuredContent']['state'] ?? null]);
        $listed = $call('linked_accounts_list', ['tenant' => $tenant->publicId, 'mailbox' => $mailbox]);
        self::assertCount(1, $listed['structuredContent']['data'] ?? []);
    }

    /**
     * #1418 S1: an account linked with an app password has no calendar to turn on. A Gmail one says that the calendar
     * comes with a sign-in with Google; any other provider's says it brings none. Turning it off is always taken.
     */
    public function testTheCalendarSwitchOfAPasswordAccount(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'base' => $base, 'secret' => $secret] = $this->setUpMailbox();
        $created = $this->http('POST', $base, $secret, self::gmail());
        $account = $created->data();
        $id = $account['id'];
        self::assertSame(['enabled' => false, 'state' => 'needs_google_sign_in', 'reason' => LinkedAccountCalendar::WORDS['needs_google_sign_in'], 'calendars' => null, 'skipped' => null], $account['calendar']);

        $on = $this->http('PATCH', "$base/$id", $secret, ['calendar' => ['enabled' => true]], ['If-Match' => '"v1"']);
        self::assertSame([409, 'calendar_sign_in_needed'], $this->answer($on), $on->body);
        // the body's schema refuses anything but {"enabled": bool}
        self::assertSame([422, '/calendar/enabled'], array_slice($this->fieldAnswer($this->http('PATCH', "$base/$id", $secret, ['calendar' => ['enabled' => 'yes']], ['If-Match' => '"v1"'])), 0, 2));
        self::assertSame([422, '/calendar'], array_slice($this->fieldAnswer($this->http('PATCH', "$base/$id", $secret, ['calendar' => true], ['If-Match' => '"v1"'])), 0, 2));
        $off = $this->http('PATCH', "$base/$id", $secret, ['calendar' => ['enabled' => false]], ['If-Match' => '"v1"']);
        self::assertSame([200, 1, 'needs_google_sign_in'], [$off->status, $off->data()['version'], $off->data()['calendar']['state']], 'off already: nothing changes');
        $this->assertMatchesResponseSchema('linked_accounts.update', 200, $off->data());

        // another provider's account brings no calendar
        $this->check->logins['imap.example.net:993/someone@example.net'] = self::APP_PASSWORD;
        $this->check->logins['smtp.example.net:587/someone@example.net'] = self::APP_PASSWORD;
        $this->tick();
        $other = $this->http('POST', $base, $secret, self::ownServers())->data();
        self::assertSame(['unavailable', false], [$other['calendar']['state'], $other['calendar']['enabled']]);
        self::assertSame([422, '/calendar', 'not_offered'], $this->fieldAnswer($this->http('PATCH', "$base/{$other['id']}", $secret, ['calendar' => ['enabled' => true]], ['If-Match' => '"v1"'])));

        // over MCP the same: the tool takes the switch, and says why it cannot be on
        $actor = $this->key($tenant, [Scope::LINKED_ACCOUNTS_READ, Scope::LINKED_ACCOUNTS_WRITE], 'Tool key')['actor'];
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'linked_accounts_get', 'arguments' => ['tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'linked_account' => $id]]], $actor);
        $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        self::assertSame('needs_google_sign_in', $result['structuredContent']['calendar']['state'] ?? null, json_encode($result));
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action LIKE 'mailbox.linked_account_calendar%'"));
    }

    /** @return array{tenant: \Mailkern\Tenants\Tenant, mailbox: string, base: string, secret: string} */
    private function setUpMailbox(): array
    {
        $tenant = $this->tenant('Mail Co');
        $actor = $this->operatorActor();
        $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD])->publicId;
        $secret = $this->key($tenant, [Scope::LINKED_ACCOUNTS_READ, Scope::LINKED_ACCOUNTS_WRITE], 'Linked key')['secret'];
        return ['tenant' => $tenant, 'mailbox' => $mailbox, 'base' => "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/linked-accounts", 'secret' => $secret];
    }

    /** @return array{0: int, 1: ?string} */
    private function answer(Response $response): array
    {
        return [$response->status, $response->data()['code'] ?? null];
    }

    /** @return array{0: int, 1: ?string, 2: ?string} */
    private function fieldAnswer(Response $response): array
    {
        return [$response->status, $response->data()['errors'][0]['pointer'] ?? null, $response->data()['errors'][0]['code'] ?? null];
    }
}
