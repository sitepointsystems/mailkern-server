<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

/**
 * mk-mail's internal API for a mailbox's calendars, contacts and notes (M7.7, #462, #741; docs/MAILSERVER.md
 * section 7): PHP never reads the calendar, address book or mail files, it asks mk-mail. A mailbox is named by its store ids (the tenant's
 * mail_store_id and the mailbox's store_id).
 */
interface MailboxData
{
    /** The calls, as mk-mail names them under /internal/v1/. */
    public const array CALLS = [
        'calendars/list', 'calendars/events', 'calendars/event', 'calendars/invitations', 'calendars/answer',
        'contacts/books', 'contacts/list', 'contacts/get', 'contacts/photo',
        // the import of a calendar or contacts file (M8.6, #471): the file base64 encoded, at most 10 MiB
        'calendars/import', 'contacts/import',
        // the copy rules between two calendars (#1144 S2): run one rule now, or remove a rule's copies
        'calendars/copy-rules/run', 'calendars/copy-rules/remove',
        'notes/list', 'notes/get',
        // the todos and their comments (#1081; docs/TODOS.md, "The internal calls")
        'todos/list', 'todos/get', 'todos/create', 'todos/update', 'todos/complete', 'todos/reopen', 'todos/delete', 'todos/tags',
        'todo-comments/list', 'todo-comments/create', 'todo-comments/update', 'todo-comments/delete',
        // the Microsoft 365 sign-in of an import (M8.5 slice I3): no mailbox, the handle only
        'imports/microsoft365/sign-in', 'imports/microsoft365/sign-in/poll',
        // the check of an IMAP account before an import (M8.5 slice I5): no mailbox, the account and its password
        'imports/imap/check',
        // the connection test of a linked account (#1031): no mailbox, the IMAP and SMTP servers and the password
        'linked-accounts/check',
        // the removal of a linked account's copy (#1033): the account, the store ids and whether its mail is kept
        'linked-accounts/remove',
        // how far each linked account of a mailbox has got (#1155, S4): the mailbox's store ids
        'linked-accounts/progress',
        // how many linked accounts the mail server syncs, and how many wait for a place (#2240): counts only
        'linked-accounts/status',
        // what the mailboxes hold, for their quota use (#945): one tenant's store id and up to 200 mailboxes' store ids
        'mailboxes/usage',
        // what a tenant holds over all its mailboxes, for its storage cap (#1550): one tenant's store id
        'tenants/usage',
        // Remove icons (#1495): one tenant's store id; the answer is a count, never a domain
        'domain-icons/remove',
        // the erasure of an erased mailbox's or tenant's mail (#1546, #1571): the erasure's id and the store ids
        'erasures',
    ];

    /**
     * An extension's calls (#1427 S4, #1491): ext/<name>/<call>, the extension's name and one of its internal calls,
     * each of package ext's form. Which ones a mail server serves comes from its extension list.
     */
    public const string EXT_CALL = '#\Aext/[a-z][a-z0-9]{0,31}/[a-z0-9][a-z0-9-]{0,63}\z#';

    /**
     * Posts to /internal/v1/{call}. Returns the HTTP status and the decoded answer; throws MailServerUnavailable when
     * mk-mail cannot be reached or answers what is not JSON.
     *
     * @param value-of<self::CALLS>|string $call one of CALLS, or an extension's call (EXT_CALL)
     * @param array<string, mixed> $body tenant and mailbox (the store ids), and what the call needs
     * @return array{status: int, body: array<string, mixed>}
     */
    public function post(string $call, array $body): array;
}
