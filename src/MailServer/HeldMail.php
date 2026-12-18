<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

/**
 * mk-mail's internal API for the held messages (M1.11 part 3; docs/MAILSERVER.md section 1): PHP never touches the
 * message files, it asks mk-mail. A held message is named by its store ids and its blob id, as the quarantined trace
 * event named it.
 */
interface HeldMail
{
    /**
     * Posts to /internal/v1/quarantine/{release|delete|headers|digest}. Returns the HTTP status and the decoded
     * answer; throws MailServerUnavailable when mk-mail cannot be reached or answers what is not JSON. headers (M6.3)
     * is a summary of the held message's header section for the quarantine screen; it changes nothing. digest (M6.4)
     * names the mailbox, the digest's id and its message instead of a blob, and puts it into the mailbox's Inbox.
     *
     * @param 'release'|'delete'|'headers'|'digest' $action
     * @param array{tenant: string, mailbox: string, blob: string}|array{tenant: string, mailbox: string, digest: string, message: string} $ids
     * @return array{status: int, body: array<string, mixed>}
     */
    public function post(string $action, array $ids): array;
}
