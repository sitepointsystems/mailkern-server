<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\MailServer\SenderRuleService;
use Mailkern\MailServer\SpamPolicyService;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Ui\SpamPages;

/**
 * The spam policy and allow and block list screens (M5.5): the Spam tab shows what each score does, an owner sets the
 * thresholds (with Off, the defaults and the version the page saw) and adds and deletes rules for the tenant or a
 * mailbox; the API's refusals land on the forms; members and viewers read only; another tenant's people see nothing.
 */
final class SpamPagesTest extends AppTestCase
{
    use SendingFixtures;

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    /** @return list<string> */
    private function values(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($x->query($query) ?: []));
    }

    /** @return array{0: Tenant, 1: string, 2: string} the tenant and its two mailboxes' ids */
    private function seed(): array
    {
        $tenant = $this->tenant('Acme');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        $directory->addMailbox($tenant, 'one@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        $directory->addMailbox($tenant, 'two@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        $id = fn (string $a): string => (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', [$a]);
        return [$tenant, $id('one@mail.example.com'), $id('two@mail.example.com')];
    }

    public function testTheBandsFollowThePolicy(): void
    {
        $bands = static fn (array $p): array => array_map(static fn (array $b): string => $b['outcome'] . ':' . ($b['from'] ?? '-') . '..' . ($b['below'] ?? '-'), SpamPages::bands($p));
        self::assertSame(['inbox:-..5', 'tag:5..10', 'quarantine:10..15', 'reject:15..-'], $bands(['tag' => 5, 'quarantine' => 10, 'reject' => 15]));
        self::assertSame(['inbox:-..7.5', 'tag:7.5..20', 'reject:20..-'], $bands(['tag' => 7.5, 'quarantine' => null, 'reject' => 20]));
        self::assertSame(['inbox:-..-'], $bands(['tag' => null, 'quarantine' => null, 'reject' => null]));
        self::assertSame(SenderRuleService::MAX_PER_TENANT, SpamPages::RULE_MAX, 'the page counts against the API\'s limit');
    }

    public function testAnOwnerSetsThePolicy(): void
    {
        [$tenant] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/spam";

        $page = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(['Spam'], $this->texts($page, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame(['defaults'], $this->values($page, '//*[@data-policy]/@data-policy'));
        self::assertSame(['inbox', 'tag', 'quarantine', 'reject'], $this->values($page, '//tr/@data-band'));
        self::assertSame(['Below 5', '5 to below 10', '10 to below 15', '15 and above'], $this->texts($page, '//tr[@data-band]/td[1]'));
        self::assertSame(['5', '10', '15', ''], $this->values($page, '//form[@data-policy-form]//input[@type="text"]/@value'), 'the thresholds, and no subject tag (#1555)');
        self::assertSame(0, $page->query('//*[@data-defaults]')->length, 'already the defaults');

        // quarantine off, a decimal with a comma
        $saved = $this->browser($owner, 'POST', "$base/policy", ['_version' => '0', 'tag' => '7,5', 'quarantine' => '10', 'quarantine_off' => '1', 'reject' => '20']);
        self::assertSame([303, $base], [$saved->status, $saved->headers['Location'] ?? null]);
        self::assertSame(['75', null, '200', '1'], array_values(array_map(static fn ($v): ?string => $v === null ? null : (string) $v, (array) $this->db->row('SELECT tag_score, quarantine_score, reject_score, version FROM mail_spam_policies'))));
        $page = $this->dom($this->browser($owner, 'GET', $base));
        self::assertStringContainsString('Spam policy saved', implode(' ', $this->texts($page, '//*[@data-toast]')));
        self::assertSame(['inbox', 'tag', 'reject'], $this->values($page, '//tr/@data-band'));
        self::assertSame(['7.5 to below 20'], $this->texts($page, '//tr[@data-band="tag"]/td[1]'));
        self::assertSame(['quarantine'], $this->values($page, '//input[@data-off][@checked]/@data-off'));
        self::assertSame(['custom'], $this->values($page, '//*[@data-policy]/@data-policy'));
        self::assertStringContainsString('owner@example.com', implode(' ', $this->texts($page, '//*[@data-policy-source]')));
        self::assertSame(['1'], $this->values($page, '//form[@data-policy-form]//input[@name="_version"]/@value'));

        // out of order: the form comes back with what was typed and the reason; nothing changes
        $refused = $this->browser($owner, 'POST', "$base/policy", ['_version' => '1', 'tag' => '30', 'quarantine' => '', 'quarantine_off' => '1', 'reject' => '20']);
        self::assertSame(422, $refused->status);
        $x = $this->dom($refused);
        self::assertStringContainsString('higher than tag', implode(' ', $this->texts($x, '//*[@data-error-for="reject"]')));
        self::assertSame(['30'], $this->values($x, '//input[@name="tag"]/@value'));
        // not a number
        $x = $this->dom($this->browser($owner, 'POST', "$base/policy", ['_version' => '1', 'tag' => 'five', 'quarantine' => '10', 'reject' => '20']));
        self::assertSame(['Give a score from 0.1 to 999.9, with at most one decimal, or tick Off.'], $this->texts($x, '//*[@data-error-for="tag"]'));
        self::assertSame(1, (int) $this->db->value('SELECT version FROM mail_spam_policies'));

        // a page from before someone else's change: refused, said, unchanged
        // in the words of a stale tenant edit, on the form itself (QA "looked odd" list)
        $stale = $this->browser($owner, 'POST', "$base/policy", ['_version' => '0', 'tag' => '1', 'quarantine' => '2', 'reject' => '3']);
        self::assertSame(412, $stale->status);
        self::assertStringContainsString('Someone changed this spam policy after you opened it. Check the values below and save again.', implode(' ', $this->texts($this->dom($stale), '//*[@data-form-error]')));
        self::assertSame(['7.5'], $this->values($this->dom($stale), '//input[@name="tag"]/@value'), 'The form shows the policy as it is now.');
        self::assertSame(75, (int) $this->db->value('SELECT tag_score FROM mail_spam_policies'));

        // back to the defaults
        $this->browser($owner, 'POST', "$base/policy", ['_version' => '1', 'defaults' => '1', 'tag' => '', 'quarantine' => '']);
        self::assertSame(['50', '100', '150'], array_map('strval', array_values((array) $this->db->row('SELECT tag_score, quarantine_score, reject_score FROM mail_spam_policies'))));
        self::assertSame(2, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'spam_policy.updated'"), 'the two changes are audited, the refused ones not');
    }

    /** #1555: the subject tag is set with the policy, refused in words when it cannot be used, and emptied to turn it off. */
    public function testAnOwnerSetsTheSubjectTag(): void
    {
        [$tenant] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/spam";
        $form = ['tag' => '5', 'quarantine' => '10', 'reject' => '15'];

        $saved = $this->browser($owner, 'POST', "$base/policy", ['_version' => '0', 'subject_tag' => ' [SPAM] '] + $form);
        self::assertSame(303, $saved->status);
        self::assertSame('[SPAM]', $this->db->value('SELECT subject_tag FROM mail_spam_policies'));
        self::assertSame(['[SPAM]'], $this->values($this->dom($this->browser($owner, 'GET', $base)), '//input[@name="subject_tag"]/@value'));

        $refused = $this->browser($owner, 'POST', "$base/policy", ['_version' => '1', 'subject_tag' => '[SPÄM]'] + $form);
        self::assertSame(422, $refused->status);
        $x = $this->dom($refused);
        self::assertStringContainsString('1 to 32 plain characters', implode(' ', $this->texts($x, '//*[@data-error-for="subject_tag"]')));
        self::assertSame(['[SPÄM]'], $this->values($x, '//input[@name="subject_tag"]/@value'));
        self::assertSame('[SPAM]', $this->db->value('SELECT subject_tag FROM mail_spam_policies'));

        $this->browser($owner, 'POST', "$base/policy", ['_version' => '1', 'subject_tag' => ''] + $form);
        self::assertNull($this->db->value('SELECT subject_tag FROM mail_spam_policies'));
    }

    public function testAnOwnerAddsFiltersAndDeletesRules(): void
    {
        [$tenant, $one, $two] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/spam";

        $page = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(1, $page->query('//*[@data-rules-section]//*[@data-empty]')->length);
        self::assertSame(['', $one, $two], $this->values($page, '//form[@data-rule-form]//select[@name="mailbox"]/option/@value'), 'the whole tenant, then each live mailbox');

        $added = $this->browser($owner, 'POST', "$base/rules", ['sender' => ' Spam.Example ', 'action' => 'block', 'mailbox' => '']);
        self::assertSame([303, $base], [$added->status, $added->headers['Location'] ?? null]);
        $this->browser($owner, 'POST', "$base/rules", ['sender' => 'friend@partner.example', 'action' => 'allow', 'mailbox' => $one, 'filter' => $one]);
        $page = $this->dom($this->browser($owner, 'GET', $base));
        self::assertStringContainsString('friend@partner.example is now allowed for this mailbox', implode(' ', $this->texts($page, '//*[@data-toast]')));
        self::assertSame(['friend@partner.example', 'spam.example'], $this->texts($page, '//tr[@data-row]//*[@data-sender]'));
        self::assertSame(['one@mail.example.com', 'Whole tenant'], $this->texts($page, '//tr[@data-row]//*[@data-for]'));
        self::assertSame(['delivered', 'rejected'], $this->values($page, '//tr[@data-row]//@data-badge'));
        self::assertSame(['2 of 200 rules used.'], $this->texts($page, '//*[@data-rule-count]'));

        // filters: the tenant's only, or one mailbox's
        self::assertSame(['spam.example'], $this->texts($this->dom($this->browser($owner, 'GET', $base, query: ['mailbox' => 'tenant'])), '//tr[@data-row]//*[@data-sender]'));
        $mine = $this->dom($this->browser($owner, 'GET', $base, query: ['mailbox' => $one]));
        self::assertSame(['friend@partner.example'], $this->texts($mine, '//tr[@data-row]//*[@data-sender]'));
        self::assertSame([$one], $this->values($mine, '//form[@data-rule-form]//select[@name="mailbox"]/option[@selected]/@value'), 'a new rule is for the mailbox shown');
        self::assertSame(['friend@partner.example', 'spam.example'], $this->texts($this->dom($this->browser($owner, 'GET', $base, query: ['mailbox' => 'junk'])), '//tr[@data-row]//*[@data-sender]'), 'an unknown filter shows all');

        // the API's refusals on the form, with what was typed
        $bad = $this->browser($owner, 'POST', "$base/rules", ['sender' => 'not an address', 'action' => 'block', 'mailbox' => $two]);
        self::assertSame(422, $bad->status);
        $x = $this->dom($bad);
        self::assertStringContainsString('Sender is an address', implode(' ', $this->texts($x, '//*[@data-error-for="sender"]')));
        self::assertSame(['not an address'], $this->values($x, '//input[@name="sender"]/@value'));
        self::assertSame([$two], $this->values($x, '//form[@data-rule-form]//select[@name="mailbox"]/option[@selected]/@value'));
        $twice = $this->dom($this->browser($owner, 'POST', "$base/rules", ['sender' => 'spam.example', 'action' => 'allow', 'mailbox' => '']));
        self::assertStringContainsString('already has a rule here', implode(' ', $this->texts($twice, '//*[@data-rule-form]//*[@data-form-error]')));
        $foreign = $this->dom($this->browser($owner, 'POST', "$base/rules", ['sender' => 'x.example', 'action' => 'block', 'mailbox' => 'mbx_00000000000000000000000000']));
        self::assertNotSame([], $this->texts($foreign, '//*[@data-error-for="mailbox"][not(@hidden)]'));
        self::assertSame(2, (int) $this->db->value('SELECT COUNT(*) FROM mail_sender_rules'));

        // Delete is in the row menu and asks first, naming the sender
        $rule = (string) $this->db->value("SELECT public_id FROM mail_sender_rules WHERE sender = 'spam.example'");
        self::assertSame(["$base/rules/$rule/delete"], $this->values($page, "//*[@data-kebab-for=\"$rule\"]//*[@data-action=\"delete\"]/@data-modal-url"));
        $modal = $this->dom($this->browser($owner, 'GET', "$base/rules/$rule/delete"));
        self::assertStringContainsString('spam.example', implode(' ', $this->texts($modal, '//h2')));
        self::assertStringContainsString('no longer blocked for the whole tenant', implode(' ', $this->texts($modal, '//p')));
        self::assertSame(2, (int) $this->db->value('SELECT COUNT(*) FROM mail_sender_rules'), 'opening the dialog changes nothing');
        $this->browser($owner, 'POST', "$base/rules/$rule/delete");
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM mail_sender_rules WHERE sender = 'spam.example'"));
        self::assertStringContainsString('Rule deleted', implode(' ', $this->texts($this->dom($this->browser($owner, 'GET', $base)), '//*[@data-toast]')));
        self::assertSame(['This rule no longer exists.'], $this->texts($this->dom($this->browser($owner, 'GET', "$base/rules/$rule/delete")), '//*[@data-modal-error]'));

        // a deleted mailbox: its rule stays and says so, and it is no longer offered for a new one
        $this->services->mailboxService()->delete(Actor::system(), $tenant->publicId, $one);
        $page = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(['one@mail.example.com deleted'], $this->texts($page, '//tr[@data-row]//*[@data-for]'));
        self::assertSame(['', $two], $this->values($page, '//form[@data-rule-form]//select[@name="mailbox"]/option/@value'));

        // the mailbox's page links to its rules
        $mailbox = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/mailboxes/$two"));
        self::assertSame(["$base?mailbox=$two"], $this->values($mailbox, '//*[@data-spam-rules]/a/@href'));
    }

    public function testMembersReadAndOthersSeeNothing(): void
    {
        [$tenant, $one] = $this->seed();
        $base = "/tenants/{$tenant->publicId}/spam";
        $this->services->senderRuleService()->create(Actor::system(), $tenant->publicId, ['sender' => 'spam.example', 'action' => 'block', 'mailbox_id' => $one]);

        foreach (['member', 'viewer'] as $role) {
            $person = $this->signIn($this->member($tenant, $role, "$role@example.com"));
            $response = $this->browser($person, 'GET', $base);
            self::assertSame(200, $response->status, $role);
            $page = $this->dom($response);
            self::assertSame(['inbox', 'tag', 'quarantine', 'reject'], $this->values($page, '//tr/@data-band'));
            self::assertSame(['spam.example'], $this->texts($page, '//tr[@data-row]//*[@data-sender]'));
            self::assertSame(['one@mail.example.com'], $this->texts($page, '//tr[@data-row]//*[@data-for]'));
            self::assertSame(0, $page->query('//form[@data-policy-form or @data-rule-form]')->length, "$role: no forms");
            self::assertSame(0, $page->query('//*[@data-kebab-menu]')->length, "$role: no row menus");
            // the spam policy's, the Virus scanning card's (V5) and the rules'
            self::assertSame(3, $page->query('//*[@data-read-only]')->length);

            $this->browser($person, 'POST', "$base/policy", ['_version' => '0', 'tag' => '1', 'quarantine' => '2', 'reject' => '3']);
            $this->browser($person, 'POST', "$base/rules", ['sender' => 'friend.example', 'action' => 'allow', 'mailbox' => '']);
            self::assertStringContainsString('Only the tenant\'s owners', implode(' ', $this->texts($this->dom($this->browser($person, 'GET', $base)), '//*[@data-toast]')));
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_spam_policies'));
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mail_sender_rules'));

        $other = $this->tenant('Other');
        $outsider = $this->signIn($this->member($other, 'owner', 'outsider@example.com'));
        self::assertSame(404, $this->browser($outsider, 'GET', $base)->status);
        $rule = (string) $this->db->value('SELECT public_id FROM mail_sender_rules');
        $this->browser($outsider, 'POST', "$base/rules/$rule/delete");
        $this->browser($outsider, 'POST', "/tenants/{$other->publicId}/spam/rules/$rule/delete");
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mail_sender_rules'), 'another tenant\'s rule cannot be reached');
    }

    /** M5.6: DMARC aggregate reports out, off until an owner turns them on, with the latest reports listed. */
    public function testDmarcReportsAreTurnedOnAndListed(): void
    {
        [$tenant] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/spam";

        $page = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(['off'], $this->values($page, '//*[@data-dmarc-reports]/@data-dmarc-reports'));
        self::assertSame(['Turn reports on'], $this->texts($page, '//form[@data-dmarc-form]//button'));
        self::assertSame(1, $page->query('//*[@data-dmarc-empty]')->length);

        // no verified sending domain yet: refused in plain words, and the switch stays off (#709)
        $refused = $this->browser($owner, 'POST', "$base/dmarc-reports", ['_version' => '0', 'dmarc_reports' => '1']);
        self::assertSame([303, $base], [$refused->status, $refused->headers['Location'] ?? null]);
        self::assertStringContainsString(SpamPolicyService::NO_SENDING, implode(' ', $this->texts($this->dom($this->browser($owner, 'GET', $base)), '//*[@data-toast]')));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]));

        $this->readyToSend($tenant);
        $on = $this->browser($owner, 'POST', "$base/dmarc-reports", ['_version' => '0', 'dmarc_reports' => '1']);
        self::assertSame([303, $base], [$on->status, $on->headers['Location'] ?? null]);
        self::assertSame(1, (int) $this->db->value('SELECT dmarc_reports FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]));
        $this->db->execute(
            "INSERT INTO mail_dmarc_reports (public_id, tenant_id, policy_domain, day, report_id, messages, records, recipients, state, note, created_at) VALUES (?, ?, 'bank.example', '2026-12-02', 'mk20261202.x', 4, 2, 2, 'sent', 'Sent to 2 addresses from dmarc-reports@news.example.', '2026-12-03 00:00:00')",
            [\Mailkern\Kernel\Ids::make('dmr'), $tenant->id],
        );
        $page = $this->dom($this->browser($owner, 'GET', $base));
        self::assertStringContainsString('DMARC reports are on', implode(' ', $this->texts($page, '//*[@data-toast]')));
        self::assertSame(['on'], $this->values($page, '//*[@data-dmarc-reports]/@data-dmarc-reports'));
        self::assertSame(['Turn reports off'], $this->texts($page, '//form[@data-dmarc-form]//button'));
        self::assertSame(['2026-12-02 bank.example 4 Sent Sent to 2 addresses from dmarc-reports@news.example.'], $this->texts($page, '//table[@data-dmarc-list]//tr[@data-report]'));
        // the thresholds were not touched
        self::assertSame(['50', '100', '150'], array_map('strval', array_values((array) $this->db->row('SELECT tag_score, quarantine_score, reject_score FROM mail_spam_policies'))));

        // a page from before: refused and said
        $this->browser($owner, 'POST', "$base/dmarc-reports", ['_version' => '0', 'dmarc_reports' => '0']);
        self::assertStringContainsString('Someone changed this spam policy after you opened it. Check it below and change it again.', implode(' ', $this->texts($this->dom($this->browser($owner, 'GET', $base)), '//*[@data-toast]')));
        $this->browser($owner, 'POST', "$base/dmarc-reports", ['_version' => '1', 'dmarc_reports' => '0']);
        self::assertSame(0, (int) $this->db->value('SELECT dmarc_reports FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]));

        // a member sees the state and the list, not the switch, and cannot turn it on
        $member = $this->signIn($this->member($tenant, 'member', 'member@example.com'));
        $page = $this->dom($this->browser($member, 'GET', $base));
        self::assertSame(0, $page->query('//form[@data-dmarc-form]')->length);
        self::assertSame(1, $page->query('//table[@data-dmarc-list]//tr[@data-report]')->length);
        $this->browser($member, 'POST', "$base/dmarc-reports", ['_version' => '2', 'dmarc_reports' => '1']);
        self::assertSame(0, (int) $this->db->value('SELECT dmarc_reports FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]));
    }

    /** M6.4: the quarantine digest, off until an owner sets daily or weekly, with the latest digests for those with quarantine:read. */
    public function testTheQuarantineDigestIsSetAndListed(): void
    {
        [$tenant, $one] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/spam";

        $page = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(['off'], $this->values($page, '//*[@data-quarantine-digest]/@data-quarantine-digest'));
        self::assertSame(['off'], $this->values($page, '//form[@data-digest-form]//select[@name="quarantine_digest"]/option[@selected]/@value'));
        self::assertSame(['Off', 'Daily', 'Weekly'], $this->texts($page, '//form[@data-digest-form]//option'));
        self::assertSame(1, $page->query('//label[@for="f-digest"]')->length);
        self::assertSame(1, $page->query('//*[@data-digest-empty]')->length);

        $set = $this->browser($owner, 'POST', "$base/quarantine-digest", ['_version' => '0', 'quarantine_digest' => 'weekly']);
        self::assertSame([303, $base], [$set->status, $set->headers['Location'] ?? null]);
        self::assertSame('weekly', $this->db->value('SELECT quarantine_digest FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]));
        $mailbox = (int) $this->db->value('SELECT id FROM mailboxes WHERE public_id = ?', [$one]);
        $this->db->execute(
            "INSERT INTO mail_quarantine_digests (public_id, tenant_id, mailbox_id, frequency, period_start, digest_id, held, listed, state, note, uid, created_at) VALUES (?, ?, ?, 'weekly', '2026-11-30', ?, 3, 3, 'sent', 'Put into the Inbox: 3 of 3 held messages listed.', 4, '2026-12-07 00:10:00')",
            [\Mailkern\Kernel\Ids::make('qdg'), $tenant->id, $mailbox, str_repeat('ab', 16)],
        );
        $page = $this->dom($this->browser($owner, 'GET', $base));
        self::assertStringContainsString('Quarantine digests are weekly', implode(' ', $this->texts($page, '//*[@data-toast]')));
        self::assertSame(['weekly'], $this->values($page, '//form[@data-digest-form]//option[@selected]/@value'));
        self::assertSame(['2026-11-30 to 2026-12-06 one@mail.example.com 3 Delivered Put into the Inbox: 3 of 3 held messages listed.'], $this->texts($page, '//table[@data-digest-list]//tr[@data-digest]'));
        self::assertSame(["/tenants/{$tenant->publicId}/quarantine?mailbox=$one"], $this->values($page, '//table[@data-digest-list]//a/@href'));

        // a value the API does not take is refused and said; a page from before likewise
        $this->browser($owner, 'POST', "$base/quarantine-digest", ['_version' => '1', 'quarantine_digest' => 'hourly']);
        self::assertSame('weekly', $this->db->value('SELECT quarantine_digest FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]));
        $this->browser($owner, 'POST', "$base/quarantine-digest", ['_version' => '0', 'quarantine_digest' => 'off']);
        self::assertStringContainsString('Someone changed this spam policy after you opened it. Check it below and change it again.', implode(' ', $this->texts($this->dom($this->browser($owner, 'GET', $base)), '//*[@data-toast]')));
        $this->browser($owner, 'POST', "$base/quarantine-digest", ['_version' => '1', 'quarantine_digest' => 'off']);
        self::assertSame('off', $this->db->value('SELECT quarantine_digest FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]));

        // a member sees the state and the digests (quarantine:read, #873), not the form, and cannot change it
        $member = $this->signIn($this->member($tenant, 'member', 'member@example.com'));
        $page = $this->dom($this->browser($member, 'GET', $base));
        self::assertSame(['off'], $this->values($page, '//*[@data-quarantine-digest]/@data-quarantine-digest'));
        self::assertSame(0, $page->query('//form[@data-digest-form]')->length);
        self::assertSame(1, $page->query('//table[@data-digest-list]')->length);
        $this->browser($member, 'POST', "$base/quarantine-digest", ['_version' => '2', 'quarantine_digest' => 'daily']);
        self::assertSame('off', $this->db->value('SELECT quarantine_digest FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]));
    }

    /**
     * M6.5: the reports that came in are listed on the tab and each has a page with its rows; everything in them is
     * the reporting server's text, shown as text; another tenant's people see nothing.
     */
    public function testIncomingReportsAreListedAndShown(): void
    {
        [$tenant, $one] = $this->seed();
        $member = $this->signIn($this->member($tenant, 'member', 'member@example.com'));
        $base = "/tenants/{$tenant->publicId}/spam";
        $page = $this->dom($this->browser($member, 'GET', $base));
        self::assertSame(1, $page->query('//*[@data-inbound-empty]')->length);

        $store = [
            (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]),
            (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$one]),
        ];
        $answer = $this->services->inboundReportService()->ingest(json_decode(json_encode([
            'tenant' => $store[0], 'mailbox' => $store[1], 'blob' => 'b1', 'received_at' => '2026-12-08T09:30:00Z',
            'report' => ['kind' => 'dmarc', 'org' => '<script>alert(1)</script> receiver', 'report_id' => 'r1', 'domain' => 'mail.example.com',
                'begin' => '2026-12-07T00:00:00Z', 'end' => '2026-12-08T00:00:00Z', 'policy' => 'quarantine', 'messages' => 12, 'passed' => 10, 'failed' => 2,
                'records' => 2, 'skipped' => 0, 'rows_dropped' => 0, 'rows' => [
                    ['count' => 10, 'source_ip' => '192.0.2.10', 'disposition' => 'none', 'dkim' => 'pass', 'spf' => 'fail', 'header_from' => 'mail.example.com'],
                    ['count' => 2, 'source_ip' => '198.51.100.4', 'disposition' => 'quarantine', 'dkim' => 'fail', 'spf' => 'fail', 'header_from' => 'mail.example.com'],
                ]],
        ], JSON_THROW_ON_ERROR), false, 16, JSON_THROW_ON_ERROR));
        self::assertTrue($answer['kept']);
        $id = (string) $this->db->value('SELECT public_id FROM mail_inbound_reports');

        $page = $this->dom($this->browser($member, 'GET', $base));
        self::assertSame(['2026-12-07 to 2026-12-08 DMARC mail.example.com <script>alert(1)</script> receiver 10 2'], $this->texts($page, '//table[@data-inbound-list]//tr[@data-inbound]'));
        self::assertSame(["$base/inbound-reports/$id"], $this->values($page, '//table[@data-inbound-list]//a/@href'));
        self::assertSame(0, $page->query('//script[contains(., "alert(1)")]')->length, 'the org name is text');

        $show = $this->browser($member, 'GET', "$base/inbound-reports/$id");
        self::assertSame(200, $show->status, $show->body);
        $page = $this->dom($show);
        self::assertSame(['DMARC report for mail.example.com'], $this->texts($page, '//h1[@data-heading]'));
        self::assertSame(['12', '10', '2'], [...$this->texts($page, '//*[@data-total]'), ...$this->texts($page, '//*[@data-passed]'), ...$this->texts($page, '//*[@data-failed]')]);
        self::assertSame(['192.0.2.10 10 none pass fail mail.example.com', '198.51.100.4 2 quarantine fail fail mail.example.com'], $this->texts($page, '//table[@data-rows]//tr[@data-row]'));
        self::assertSame(0, $page->query('//script[contains(., "alert(1)")]')->length);
        self::assertSame(404, $this->browser($member, 'GET', "$base/inbound-reports/irp_01KC0Q3W5Z9N7RB4XAV2D6HJTM")->status);

        $other = $this->tenant('Other');
        $outsider = $this->signIn($this->member($other, 'owner', 'outsider@example.com'));
        self::assertSame(404, $this->browser($outsider, 'GET', "$base/inbound-reports/$id")->status);
    }
}
