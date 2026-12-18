<?php

declare(strict_types=1);

namespace Mailkern\Notices;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Jobs\Job;
use Mailkern\Jobs\JobContext;
use Mailkern\Jobs\JobHandler;
use Mailkern\Kernel\Failure;
use Mailkern\Messages\MessageService;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\SendingPolicy;
use Mailkern\Tenants\TenantRepository;

/**
 * Tells a tenant's owners about a new notice by e-mail (work item #304), but only when the tenant's own sending
 * is set up: Mailkern has no mail of its own, so the message goes through the tenant's SES like any message of
 * the tenant (in its ledger, counted in its usage and daily limit, never to a suppressed address). Set up means
 * the tenant may send now and has a verified sending domain that is not deleted; the oldest such domain sends,
 * from notices@ that domain. The owners are the tenant's own live owners (a parent's owners see the notice in
 * the app). Plain text and no link: the e-mail says where to look, and nothing depends on it arriving.
 * Otherwise the notice records why no e-mail went (email_state skipped). The in-app notice is the promise.
 */
final class NoticeEmailHandler implements JobHandler
{
    public const string TYPE = 'notice.email';
    /** The local part notices are sent from, on the tenant's own domain. */
    public const string FROM_LOCAL = 'notices';

    public function __construct(
        private readonly Connection $db,
        private readonly NoticeRepository $notices,
        private readonly TenantRepository $tenants,
        private readonly MessageService $messages,
        private readonly AuditLog $audit,
    ) {
    }

    public function handle(Job $job, JobContext $ctx): ?array
    {
        $notice = $this->notices->byId((int) ($job->payload['notice_id'] ?? 0));
        if ($notice === null || $notice->emailState !== 'pending') {
            return ['outcome' => 'nothing to do'];
        }
        $outcome = $this->send($notice);
        $this->notices->recordEmail($notice->id, $outcome['state'], $outcome['note']);
        return $outcome;
    }

    /** @return array{state: string, note: string} */
    private function send(Notice $notice): array
    {
        if (!$notice->isOpen()) {
            return ['state' => 'skipped', 'note' => 'The notice was closed before the e-mail was due.'];
        }
        $tenant = $this->tenants->byId($notice->tenantId);
        if ($tenant === null || $tenant->isInactive()) {
            return ['state' => 'skipped', 'note' => 'The tenant is deleted.'];
        }
        if (!SendingPolicy::for($tenant)->allowed) {
            return ['state' => 'skipped', 'note' => 'The tenant may not send now (' . (string) SendingPolicy::for($tenant)->reason . ').'];
        }
        $domain = $this->db->value("SELECT domain FROM sending_domains WHERE tenant_id = ? AND deleted_at IS NULL AND state = 'verified' ORDER BY id LIMIT 1", [$tenant->id]);
        if ($domain === null || $domain === false) {
            return ['state' => 'skipped', 'note' => "The tenant's own sending is not set up: it has no verified sending domain."];
        }
        $owners = array_map('strval', $this->db->column(
            "SELECT u.email FROM memberships m JOIN users u ON u.id = m.user_id WHERE m.tenant_id = ? AND m.role = 'owner' AND m.deleted_at IS NULL AND u.deleted_at IS NULL ORDER BY m.id LIMIT 50",
            [$tenant->id],
        ));
        if ($owners === []) {
            return ['state' => 'skipped', 'note' => 'The tenant has no owner to tell.'];
        }
        $from = self::FROM_LOCAL . '@' . $domain;
        $text = $notice->body . "\n\n"
            . "This notice is also shown to the tenant's owners in Mailkern, on the tenant's pages, until it is dismissed or the endpoint is resumed.\n"
            . "It was sent through your own sending domain $domain. You do not need to act on this e-mail itself.\n";
        try {
            $result = $this->messages->send(Actor::system(), $tenant->publicId, [
                'from' => $from,
                'from_name' => 'Mailkern',
                'to' => $owners,
                'subject' => $notice->title,
                'text' => $text,
            ], 'notice-' . $notice->publicId);
        } catch (Failure $f) {
            return ['state' => 'skipped', 'note' => mb_substr('The e-mail was refused: ' . $f->getMessage(), 0, 255)];
        }
        $submission = $result['submission_id'];
        $this->audit->record(Actor::system(), $tenant->id, 'notice.emailed', 'notice', $notice->publicId, ['recipients' => count($owners), 'submission' => $submission]);
        return ['state' => 'sent', 'note' => sprintf('Sent to %d owner%s from %s (%s).', count($owners), count($owners) === 1 ? '' : 's', $from, $submission)];
    }
}
