<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Config;
use Mailkern\Kernel\FrozenClock;
use Mailkern\Kernel\Services;
use PHPUnit\Framework\TestCase;

/**
 * Base for tests against the real MariaDB and Redis of the test container. Each test starts with empty
 * job tables and an empty Redis test database, and a frozen clock it can move.
 */
abstract class IntegrationTestCase extends TestCase
{
    protected FrozenClock $clock;
    protected Services $services;
    protected Connection $db;

    protected function setUp(): void
    {
        $this->clock = new FrozenClock(new \DateTimeImmutable('2026-12-03 12:00:00', new \DateTimeZone('UTC')));
        $this->services = new Services(Config::fromEnvironment(), $this->clock);
        $this->db = $this->services->db();
        self::emptyTestData($this->services);
    }

    /** Empties the tables the tests write and the Redis test database; the mail server's e2e suite uses it too. */
    public static function emptyTestData(Services $services): void
    {
        $db = $services->db();
        $db->execute('SET FOREIGN_KEY_CHECKS = 0');
        foreach (['mail_store_erasures', 'mail_changes','mail_trace_events','mail_connection_events', 'mailbox_send_hours', 'mailbox_reports', 'mail_dkim_keys', 'mail_domain_records', 'mail_aliases', 'mailbox_web_sessions', 'mailbox_app_passwords', 'mailbox_imports', 'tenant_import_settings', 'tenant_domain_icons', 'platform_domain_icons','tenant_ai_usage', 'tenant_ai_settings', 'platform_ai_settings','platform_linked_accounts','mailbox_ai_settings', 'mailbox_settings', 'linked_account_sign_ins', 'linked_accounts', 'calendar_copy_rules', 'mailbox_members', 'mail_spam_policies', 'mail_sender_rules', 'mail_inbound_reports', 'mail_quarantine_digests', 'mail_quarantine', 'mail_dmarc_reports', 'mail_forward_domains', 'mailboxes', 'mail_domains', 'job_attempts', 'dead_letters', 'jobs', 'scheduler_runs', 'audit_events', 'api_keys', 'memberships', 'suppressions',
            'outbox_events', 'webhook_deliveries', 'webhook_endpoints', 'notices',
            'provider_raw_events', 'delivery_events', 'delivery_attempts', 'messages', 'message_bodies', 'usage_daily', 'usage_subjects', 'api_key_domains', 'dns_records', 'sending_domains', 'ses_quota_samples', 'ses_connections', 'view_as', 'user_avatars', 'sessions', 'users', 'tenants'] as $table) {
            $db->execute("TRUNCATE TABLE `$table`");
        }
        $db->execute('SET FOREIGN_KEY_CHECKS = 1');
        $services->redis()->flushDB();
    }

    /** Settings of the test container with some values replaced. */
    protected function configWith(array $overrides): Config
    {
        $values = [];
        foreach (getenv() as $name => $value) {
            $values[(string) $name] = (string) $value;
        }
        return Config::fromArray($overrides + $values);
    }
}
