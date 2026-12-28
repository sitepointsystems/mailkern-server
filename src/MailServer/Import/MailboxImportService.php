<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Fields;
use Mailkern\Kernel\Ids;
use Mailkern\MailServer\MailboxRecord;
use Mailkern\MailServer\MailboxRepository;
use Mailkern\MailServer\OutboundProbes;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * Imports of mail into a mailbox from another provider (M8.5 slice I1, docs/MAILSERVER.md section 7): create, read,
 * list, pause, resume and cancel, for the tenant's owners only (mailbox_imports:read and :write, which members and
 * viewers do not hold and a key holds only when it is named).
 *
 * Creating one starts a sign-in at the source: the answer shows the person who owns the source mailbox a code to enter
 * at the source's address. The scheduled task mailbox_imports.sign_in (checkSignIns) asks the source whether they
 * approved; when they did, the refresh token is sealed into the import (Encryptor, the import's id and the purpose
 * sealed in), the handle is dropped, and the import is queued for the mail server's import engine (slice I2), which
 * moves it to running and writes its progress. Pause and resume are a person's; the engine also pauses an import when
 * the mailbox's quota is full (quota_full). Cancelling, finishing, failing and deleting the mailbox end it, and its
 * sealed values are set to NULL at once. A mailbox has at most one import that has not ended.
 *
 * Neither the sign-in handle nor the refresh token is ever returned by the API, logged, or put in the audit; the audit
 * names the import, the source and, once signed in, the source account.
 *
 * A Microsoft 365 import signs in with the tenant's own app when it has one (ImportSettingsService, #1095), which is copied
 * onto the import: its sign-in's polls and its token's refreshes use that copy, so changing the settings never breaks an
 * import under way. Without one it is the mail server's own app, for the whole of the import.
 *
 * A Microsoft 365 import can include the Online Archive (#1117, a Microsoft preview, off unless include_archive is
 * true): its sign-in then asks User.Read.All as well, the engine's queue says it brings "archive", and the archive's
 * messages are counted apart. When Microsoft answers that an administrator has to consent first, the import fails with
 * admin_consent_required, which the page explains. An import without it is as it was, in every call and audit entry.
 *
 * A Microsoft 365 import can bring the contacts too (#1147 S4, brings ["mail", "contacts"]; absent is the mail only):
 * its sign-in then asks Contacts.Read as well, the engine's queue says it brings "contacts", and the report keeps the
 * contacts' counts. The kinds are fixed when the import is created, so an import signed in for the mail alone never
 * asks for more; bringing the contacts as well is a new import, with a new sign-in. The calendars (#1697 S4, "calendar"
 * in brings) are the same in every way, with Calendars.Read and their own counts, and so are Outlook's sticky notes
 * ("notes"), with ShortNotes.Read.
 *
 * A Microsoft 365 import can read a shared mailbox instead (#1855, source_mailbox, its address): a person with access to
 * it signs in, the sign-in asks Mail.Read.Shared as well, and the mail alone comes over. Whether they have access shows
 * only when the engine opens the mailbox: without it the import fails with mailbox_refused.
 *
 * An import over IMAP (source imap, slice I5) has no sign-in: the create names the account and its password, mk-mail
 * checks the login first, and the import is queued at once with the password sealed in the refresh token's slot
 * (createImap). It ends and drops its password as any import does.
 */
final class MailboxImportService
{
    public const string PREFIX = 'mim';
    /** Sign-ins asked about in one run of the task. */
    public const int SIGN_IN_BATCH = 50;
    /** Imports the engine's queue lists at once (mailserver/internal/controlplane MaxRunnable). */
    public const int RUNNABLE_BATCH = 100;

    private const string HANDLE = 'sign_in_handle';
    private const string TOKEN = 'refresh_token';
    /** The purpose of the sealed secret of an import over IMAP: its password, in the same slot as a refresh token. */
    private const string PASSWORD = 'imap_password';
    private const int IMAP_PORT = 993;

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly MailboxImportRepository $imports,
        private readonly MailboxRepository $mailboxes,
        private readonly TenantRepository $tenants,
        private readonly MailImportSources $sources,
        private readonly Encryptor $encryptor,
        private readonly AuditLog $audit,
        private readonly OutboundProbes $probes,
        private readonly ImportSettingsService $settings,
    ) {
    }

    /** @param array<string, mixed> $input */
    public function create(Actor $actor, string $tenantPublicId, string $mailboxPublicId, array $input): MailboxImport
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOX_IMPORTS_WRITE);
        $found = $this->mailbox($tenant, $mailboxPublicId);
        $clean = (new Fields($input))->only(['source', 'imap', 'include_archive', 'brings', 'source_mailbox'])->enum('source', 'Source', MailImportSources::KINDS, true)->done();
        $archive = $input['include_archive'] ?? false;
        if (!is_bool($archive)) {
            throw Failure::field('/include_archive', 'type', 'include_archive is true or false.');
        }
        if ($archive && $clean['source'] !== MailImportSources::MICROSOFT_365) {
            throw Failure::field('/include_archive', 'not_allowed', 'Only an import from Microsoft 365 can include the Online Archive.');
        }
        $brings = ImportKinds::fromInput($input['brings'] ?? null, (string) $clean['source']);
        $contacts = in_array(ImportKinds::CONTACTS, $brings, true);
        $calendar = in_array(ImportKinds::CALENDAR, $brings, true);
        $notes = in_array(ImportKinds::NOTES, $brings, true);
        $shared = self::sharedMailbox($input['source_mailbox'] ?? null, (string) $clean['source'], $archive, $brings);
        if ($clean['source'] === MailImportSources::IMAP) {
            $account = self::imapAccount($input['imap'] ?? null);
        } elseif (array_key_exists('imap', $input)) {
            throw Failure::field('/imap', 'not_allowed', 'Only an import with source imap takes imap.');
        }
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before importing mail.');
        }
        $this->refuseIfNotImportable($found);
        if (isset($account)) {
            return $this->createImap($actor, $tenant, $found, $account);
        }
        $source = $this->sources->get($clean['source'])
            ?? throw Failure::unavailable('source_unavailable', 'Importing from this source is not available on this installation yet.');
        $app = $this->settings->forTenant($tenant->id)->microsoft365;
        // The source is asked outside the transaction: it may be a call over the network (slice I3).
        try {
            $signIn = $source->beginSignIn($app, $archive, $contacts, $calendar, $notes, $shared);
        } catch (MailImportRefused $e) {
            throw Failure::unavailable('source_refused', 'The source did not start a sign-in: ' . $e->getMessage());
        }
        return $this->db->transaction(function () use ($actor, $tenant, $found, $clean, $signIn, $app, $archive, $brings, $shared): MailboxImport {
            $mailbox = $this->mailboxes->lock($found->id) ?? throw Failure::notFound('mailbox');
            $this->refuseIfNotImportable($mailbox);
            $publicId = Ids::make(self::PREFIX, $this->clock->now());
            $now = $this->db->now();
            $id = $this->imports->insert([
                'public_id' => $publicId,
                'tenant_id' => $tenant->id,
                'mailbox_id' => $mailbox->id,
                'source' => $clean['source'],
                'm365_client_id' => $app?->clientId,
                'm365_tenant' => $app?->tenant,
                'include_archive' => $archive ? 1 : 0,
                'brings' => ImportKinds::toColumn($brings),
                'source_mailbox' => $shared,
                'state' => MailboxImport::WAITING_FOR_SIGN_IN,
                'sign_in_user_code' => $signIn->userCode,
                'sign_in_uri' => $signIn->verificationUri,
                'sign_in_expires_at' => $this->db->format($signIn->expiresAt),
                'sign_in_handle_sealed' => $this->encryptor->encrypt($signIn->handle, self::context($publicId, self::HANDLE)),
                'created_at' => $now,
                'created_by_label' => $actor->labelIn($tenant->id),
                'updated_at' => $now,
            ]);
            $this->audit->record($actor, $tenant->id, 'mailbox.import_created', 'mailbox', $mailbox->publicId, ['import' => $publicId, 'source' => $clean['source']] + self::archived($archive) + self::kinds($brings) + self::shared($shared));
            return $this->imports->lock($id) ?? throw new \LogicException('The new import is not found.');
        });
    }

    /**
     * The source_mailbox of a create, checked (#1855): the address of a shared mailbox in Microsoft 365, in lower case, of
     * an import of the mail alone; null when left out, the own mailbox of the person who signs in. The form is the one
     * mk-mail takes (graph accountForm), with a dot in the domain.
     *
     * @param list<string> $brings
     */
    private static function sharedMailbox(mixed $address, string $source, bool $archive, array $brings): ?string
    {
        if ($address === null) {
            return null;
        }
        if ($source !== MailImportSources::MICROSOFT_365) {
            throw Failure::field('/source_mailbox', 'not_allowed', 'Only an import from Microsoft 365 can read a shared mailbox.');
        }
        if (!is_string($address)) {
            throw Failure::field('/source_mailbox', 'type', 'source_mailbox is the shared mailbox\'s address.');
        }
        $address = strtolower(trim($address));
        if (preg_match('/\A[a-z0-9._%+\'!#$&*\/=?^{|}~-]{1,64}@(?=[a-z0-9.-]{1,189}\z)[a-z0-9-]+(\.[a-z0-9-]+)+\z/', $address) !== 1) {
            throw Failure::field('/source_mailbox', 'format', 'Enter the shared mailbox\'s address, such as support@example.com.');
        }
        if ($archive || $brings !== [ImportKinds::MAIL]) {
            throw Failure::field('/source_mailbox', 'mail_only', 'An import from a shared mailbox brings the mail only, without contacts, calendars, notes or the Online Archive.');
        }
        return $address;
    }

    /**
     * An import over IMAP (slice I5): mk-mail checks the account first (outside the transaction: it logs in over the
     * network), so a wrong password is a 422 at once. The import is then queued at once, its password sealed into it
     * like a refresh token (the import's id and the purpose sealed in), kept while the import has not ended and
     * dropped when it ends. The account it names is "<host>[:<port>]/<user name>"; the audit names it, never the
     * password.
     *
     * @param array{host: string, port: int, username: string, password: string, name: string} $account
     */
    private function createImap(Actor $actor, Tenant $tenant, MailboxRecord $found, array $account): MailboxImport
    {
        $check = $this->sources->imap()
            ?? throw Failure::unavailable('source_unavailable', 'Importing over IMAP is not available on this installation: it has no mail server.');
        // #1054: the check dials a server the owner typed, so it is counted for the tenant and the installation first
        $try = $this->probes->admit($tenant->id, [['protocol' => OutboundProbes::IMAP, 'host' => $account['host'], 'port' => $account['port']]], $found->id);
        $outcome = 'ok';
        $message = '';
        try {
            $check->check($account['host'], $account['port'], $account['username'], $account['password']);
        } catch (MailImportRefused $e) {
            [$outcome, $message] = [$e->reason, $e->getMessage()];
        } catch (ImapServerUnreachable) {
            $outcome = 'source_unreachable';
        } catch (\RuntimeException) {
            throw Failure::unavailable('source_unreachable', 'The IMAP server could not be reached from the mail server. Check the host and the port, or try again in a minute.');
        }
        // On a port other than 993 every failure but address_refused is the one answer check_failed (#1054).
        $outcome = OutboundProbes::told(OutboundProbes::IMAP, $account['port'], $outcome);
        if ($outcome !== 'ok') {
            $this->audit->record($actor, $tenant->id, 'mailbox.import_check_failed', 'mailbox', $found->publicId, ['source' => MailImportSources::IMAP, 'account' => $account['name'], 'outcome' => $outcome]);
        }
        if ($outcome === OutboundProbes::CHECK_FAILED) {
            throw Failure::field('/imap/port', OutboundProbes::CHECK_FAILED, 'The IMAP server did not take the login on that port. On a port other than 993 the check does not say why (not reached, no TLS, a certificate for another name or a refused login): check the host, the port and the password.');
        }
        if ($outcome === 'source_unreachable') {
            throw Failure::unavailable('source_unreachable', 'The IMAP server could not be reached from the mail server. Check the host and the port, or try again in a minute.');
        }
        if ($outcome !== 'ok') {
            $field = ['sign_in_refused' => 'password', 'address_refused' => 'host'][$outcome] ?? 'port';
            throw Failure::field("/imap/$field", $outcome, $message);
        }
        $try->succeeded(); // #2221: only a check that failed stays counted
        return $this->db->transaction(function () use ($actor, $tenant, $found, $account): MailboxImport {
            $mailbox = $this->mailboxes->lock($found->id) ?? throw Failure::notFound('mailbox');
            $this->refuseIfNotImportable($mailbox);
            $publicId = Ids::make(self::PREFIX, $this->clock->now());
            $now = $this->db->now();
            $id = $this->imports->insert([
                'public_id' => $publicId,
                'tenant_id' => $tenant->id,
                'mailbox_id' => $mailbox->id,
                'source' => MailImportSources::IMAP,
                'state' => MailboxImport::QUEUED,
                'source_account' => $account['name'],
                'refresh_token_sealed' => $this->encryptor->encrypt($account['password'], self::context($publicId, self::PASSWORD)),
                'token_sealed_at' => $now,
                'signed_in_at' => $now,
                'created_at' => $now,
                'created_by_label' => $actor->labelIn($tenant->id),
                'updated_at' => $now,
            ]);
            $this->audit->record($actor, $tenant->id, 'mailbox.import_created', 'mailbox', $mailbox->publicId, ['import' => $publicId, 'source' => MailImportSources::IMAP, 'account' => $account['name'], 'outcome' => 'ok']);
            return $this->imports->lock($id) ?? throw new \LogicException('The new import is not found.');
        });
    }

    /**
     * The imap object of a create: host (a domain name, not an address), port (993 unless given), username and
     * password (supplied for this import, an app password where the provider has them). Every field that is wrong is
     * named at once.
     *
     * @return array{host: string, port: int, username: string, password: string, name: string}
     */
    private static function imapAccount(mixed $imap): array
    {
        if (!is_array($imap) || array_is_list($imap) && $imap !== []) {
            throw Failure::field('/imap', $imap === null ? 'required' : 'type', 'An import over IMAP needs imap: its host, username and password.');
        }
        $fields = new Fields($imap);
        foreach (array_keys($imap) as $name) {
            if (!in_array($name, ['host', 'port', 'username', 'password', OutboundProbes::ANY_PORT], true)) {
                $fields->error("imap/$name", 'unknown_field', "There is no field \"$name\" in imap.");
            }
        }
        $host = $imap['host'] ?? null;
        if (!is_string($host) || $host === '') {
            $fields->error('imap/host', $host === null ? 'required' : 'type', 'The host is required: the IMAP server\'s name, such as imap.example.com.');
            $host = '';
        } else {
            $host = strtolower(trim($host));
            if (strlen($host) > 253 || preg_match('/^(?!-)[a-z0-9-]{1,63}(?<!-)(\.(?!-)[a-z0-9-]{1,63}(?<!-))*$/', $host) !== 1 || preg_match('/[a-z]/', $host) !== 1 || filter_var($host, FILTER_VALIDATE_IP) !== false) {
                $fields->error('imap/host', 'format', 'The host must be a domain name, such as imap.example.com (not an address: the certificate is checked against the name).');
            }
        }
        $port = $imap['port'] ?? self::IMAP_PORT;
        if (!is_int($port) || $port < 1 || $port > 65535) {
            $fields->error('imap/port', 'range', 'The port is a number from 1 to 65535; IMAP over TLS is 993.');
            $port = self::IMAP_PORT;
        }
        $anyPort = $imap[OutboundProbes::ANY_PORT] ?? false;
        if (!is_bool($anyPort)) {
            $fields->error('imap/' . OutboundProbes::ANY_PORT, 'type', OutboundProbes::ANY_PORT . ' is true or false.');
        } elseif (!$anyPort && !OutboundProbes::usualPort(OutboundProbes::IMAP, $port)) {
            // #1054: another port is taken only when asked for, so a scripted scan has to ask (OutboundProbes)
            $fields->error('imap/port', 'port_not_usual', OutboundProbes::portMessage(OutboundProbes::IMAP, $port));
        }
        $username = $imap['username'] ?? null;
        if (!is_string($username) || $username === '') {
            $fields->error('imap/username', $username === null ? 'required' : 'type', 'The user name is required, usually the address of the mailbox.');
        } elseif (strlen($username) > 254 || preg_match('/[\x00-\x20\x7F"<>]/', $username) === 1) {
            $fields->error('imap/username', 'format', 'The user name can be at most 254 bytes, without spaces, quotes, angle brackets or control characters.');
        }
        $password = $imap['password'] ?? null;
        if (!is_string($password) || $password === '') {
            $fields->error('imap/password', $password === null ? 'required' : 'type', 'The password is required: the mailbox\'s password, or an app password where the provider has them.');
        } elseif (strlen($password) > 1024 || preg_match('/[\r\n\x00]/', $password) === 1) {
            $fields->error('imap/password', 'format', 'The password can be at most 1024 bytes, without line breaks.');
        }
        $name = $host . ($port !== self::IMAP_PORT ? ":$port" : '') . '/' . (is_string($username) ? $username : '');
        if (is_string($username) && strlen($username) <= 254 && strlen($name) > 254) {
            $fields->error('imap/username', 'max_length', 'The host and the user name together can be at most 254 bytes.');
        }
        $fields->done();
        /** @var string $username */
        /** @var string $password */
        return ['host' => $host, 'port' => $port, 'username' => $username, 'password' => $password, 'name' => $name];
    }

    public function get(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $publicId): MailboxImport
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOX_IMPORTS_READ);
        $mailbox = $this->mailbox($tenant, $mailboxPublicId);
        return $this->imports->find($mailbox->id, $publicId) ?? throw Failure::notFound('import');
    }

    /** @return Page<MailboxImport> newest first */
    public function list(Actor $actor, string $tenantPublicId, string $mailboxPublicId, ListQuery $query): Page
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOX_IMPORTS_READ);
        $mailbox = $this->mailbox($tenant, $mailboxPublicId);
        return $this->imports->list($mailbox->id, $query->limit, $query->cursor);
    }

    /** Pause a queued or running import. Already paused is not an error, and changes nothing. */
    public function pause(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $publicId): MailboxImport
    {
        return $this->change($actor, $tenantPublicId, $mailboxPublicId, $publicId, function (MailboxImport $import): ?array {
            if ($import->state === MailboxImport::PAUSED) {
                return null;
            }
            if (!in_array($import->state, [MailboxImport::QUEUED, MailboxImport::RUNNING], true)) {
                throw self::wrongState($import, 'not_pausable', 'Only a queued or running import can be paused');
            }
            return [['state' => MailboxImport::PAUSED, 'state_reason' => 'by_person'], 'mailbox.import_paused', ['from' => $import->state]];
        });
    }

    /** Resume a paused import: it is queued again for the import engine. 409 not_paused when it is not paused. */
    public function resume(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $publicId): MailboxImport
    {
        return $this->change($actor, $tenantPublicId, $mailboxPublicId, $publicId, function (MailboxImport $import, MailboxRecord $mailbox): ?array {
            if ($import->state !== MailboxImport::PAUSED) {
                throw self::wrongState($import, 'not_paused', 'Only a paused import can be resumed');
            }
            if ($mailbox->isDeleted()) {
                throw Failure::conflict('deleted', 'This mailbox is deleted. Restore it before importing mail into it.');
            }
            return [['state' => MailboxImport::QUEUED, 'state_reason' => null], 'mailbox.import_resumed', ['was' => $import->stateReason]];
        });
    }

    /**
     * Cancel an import that has not ended: the sign-in and the refresh token are dropped at once. Mail already imported
     * stays in the mailbox. Already cancelled is not an error; a finished or failed one is 409 ended.
     */
    public function cancel(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $publicId): MailboxImport
    {
        return $this->change($actor, $tenantPublicId, $mailboxPublicId, $publicId, function (MailboxImport $import): ?array {
            if ($import->state === MailboxImport::CANCELLED) {
                return null;
            }
            if (!$import->isLive()) {
                throw self::wrongState($import, 'ended', 'This import has ended already');
            }
            return [['state' => MailboxImport::CANCELLED, 'state_reason' => 'by_person', 'ended_at' => $this->db->now()] + MailboxImportRepository::WIPE, 'mailbox.import_cancelled', ['from' => $import->state]];
        });
    }

    /**
     * Ask the sources about the imports waiting for their sign-in (the task mailbox_imports.sign_in): an approved one
     * gets its refresh token sealed and is queued; a declined, refused or expired one fails, its handle dropped; one
     * still waiting stays. A source that cannot be reached now is asked again at the next run.
     *
     * @return array{signed_in: int, failed: int, waiting: int}
     */
    public function checkSignIns(int $limit = self::SIGN_IN_BATCH): array
    {
        $counts = ['signed_in' => 0, 'failed' => 0, 'waiting' => 0];
        foreach ($this->imports->waitingForSignIn($limit) as $waiting) {
            $outcome = $this->checkSignIn($waiting);
            $counts[$outcome]++;
        }
        return $counts;
    }

    /**
     * The import's secret, opened: the refresh token of a sign-in, or the password of an import over IMAP. For the
     * mail server's import engine (tokenForEngine) and for nothing else. Null when the import holds none (it is
     * waiting for its sign-in, or has ended).
     */
    public function refreshToken(MailboxImport $import): ?string
    {
        $sealed = $this->imports->sealed($import->id, 'refresh_token_sealed');
        $purpose = $import->source === MailImportSources::IMAP ? self::PASSWORD : self::TOKEN;
        return $sealed === null ? null : $this->encryptor->decrypt($sealed, self::context($import->publicId, $purpose));
    }

    /**
     * The imports the mail server's engine is to run (GET /internal/v1/mailbox-imports, M8.5 slice I3), without any
     * secret. app is there only for an import that signed in with the tenant's own (#1095); brings only for one that
     * includes the Online Archive (#1117); shared_mailbox only for one that reads a shared mailbox (#1855).
     *
     * @return list<array{id: string, source: string, tenant_store_id: string, mailbox_store_id: string, account: ?string, app?: array{client_id: string, tenant: ?string}, brings?: list<string>, shared_mailbox?: string}>
     */
    public function runnable(int $limit = self::RUNNABLE_BATCH): array
    {
        return $this->imports->runnable($limit);
    }

    /**
     * The refresh token of an import the engine is about to run (POST /internal/v1/mailbox-imports/{id}/token): only
     * while it is queued or running. 404 not_found for an unknown import; null for one that is not to run (paused,
     * ended), holds none, or whose token does not open. Neither the token nor the call is audited or logged: the
     * engine asks at every run.
     */
    public function tokenForEngine(string $publicId): ?string
    {
        $import = $this->imports->findByPublicId($publicId) ?? throw Failure::notFound('import');
        if (!in_array($import->state, [MailboxImport::QUEUED, MailboxImport::RUNNING], true)) {
            return null;
        }
        try {
            return $this->refreshToken($import);
        } catch (CryptoException) {
            return null;
        }
    }

    /**
     * The mail server's import engine reports an import's progress (M8.5 slice I2, POST
     * /internal/v1/mailbox-imports/{id}/progress): its counts, and the state it is in.
     *
     * - A queued or running import takes the counts and the state: running; paused for quota_full (the mailbox is full,
     *   audited as mailbox.import_paused by the system); finished (mailbox.import_finished) or failed with a reason
     *   (mailbox.import_failed), which end it and drop its refresh token at once.
     * - A paused one takes the counts only: a person paused it while the engine was at work, or the mailbox is full.
     * - An ended one takes nothing.
     *
     * The answer is the import's state now, and go_on: whether the engine is to go on with it (only while it runs). The
     * last error is the engine's own description, never content of a message.
     *
     * archive_messages (#1117) is the Online Archive's share of messages, taken only for an import that asked for the
     * archive; a report without it leaves the count as it was. contacts (#1147 S4) is the contacts' counts, imported
     * and left out, taken only for an import that brings them, and kept the same way; so is calendar (#1697 S4), the
     * events' counts, with why events were left out, what the others lost and the calendars not brought, by name;
     * and notes, the same for the notes, with the mail folders left out for them.
     *
     * @param array{state: string, reason?: ?string, folders_total: int, folders_done: int, messages: int, bytes: int, errors: int, last_error?: ?string, archive_messages?: int, contacts?: array<string, mixed>, calendar?: array<string, mixed>, notes?: array<string, mixed>} $report
     * @return array{state: string, state_reason: ?string, go_on: bool}
     */
    public function reportProgress(string $publicId, array $report): array
    {
        $found = $this->imports->findByPublicId($publicId) ?? throw Failure::notFound('import');
        return $this->db->transaction(function () use ($found, $report): array {
            $import = $this->imports->lock($found->id) ?? throw Failure::notFound('import');
            $kindCounts = $import->kindCounts; // a kind for each the import brings besides the mail
            $counts = [
                'folders_total' => self::clamp($report['folders_total'], 4294967295),
                'folders_done' => self::clamp($report['folders_done'], 4294967295),
                'messages_imported' => self::clamp($report['messages'], PHP_INT_MAX),
                'bytes_imported' => self::clamp($report['bytes'], PHP_INT_MAX),
                'errors' => self::clamp($report['errors'], 4294967295),
                'last_error' => isset($report['last_error']) ? mb_substr((string) $report['last_error'], 0, 255) : null,
            ];
            if (isset($report['archive_messages']) && $import->includeArchive) {
                // #1117: of the messages, those from the Online Archive; left out of a report, the count stays
                $counts['archive_messages_imported'] = min(self::clamp($report['archive_messages'], PHP_INT_MAX), $counts['messages_imported']);
            }
            foreach (array_keys($kindCounts) as $kind) {
                // #1147 S4, #1697 S4: each kind's counts; a kind left out of a report keeps its own
                if (isset($report[$kind])) {
                    $kindCounts[$kind] = ImportKinds::counts($kind, $report[$kind]);
                    $counts['kind_counts'] = json_encode($kindCounts, JSON_THROW_ON_ERROR);
                }
            }
            $state = $report['state'];
            $reason = $report['reason'] ?? null;
            if ($import->state === MailboxImport::PAUSED) {
                $this->imports->update($import->id, $import->version, $counts) || throw new \LogicException('The import changed under its lock.');
                return ['state' => $import->state, 'state_reason' => $import->stateReason, 'go_on' => false];
            }
            if (!in_array($import->state, [MailboxImport::QUEUED, MailboxImport::RUNNING], true)) {
                return ['state' => $import->state, 'state_reason' => $import->stateReason, 'go_on' => false];
            }
            $set = $counts;
            $audit = null;
            switch ($state) {
                case MailboxImport::RUNNING:
                    $set += ['state' => MailboxImport::RUNNING, 'state_reason' => null];
                    break;
                case MailboxImport::PAUSED:
                    if ($reason !== 'quota_full') {
                        throw Failure::field('/reason', 'invalid', 'The engine pauses an import for quota_full only.');
                    }
                    $set += ['state' => MailboxImport::PAUSED, 'state_reason' => $reason];
                    $audit = ['mailbox.import_paused', ['from' => $import->state, 'reason' => $reason]];
                    break;
                case MailboxImport::FINISHED:
                    $set += ['state' => MailboxImport::FINISHED, 'state_reason' => null, 'ended_at' => $this->db->now()] + MailboxImportRepository::WIPE;
                    $audit = ['mailbox.import_finished', ['messages' => $counts['messages_imported'], 'errors' => $counts['errors']]
                        + ($import->includeArchive ? ['include_archive' => true, 'archive_messages' => $counts['archive_messages_imported'] ?? $import->archiveMessagesImported] : [])
                        + array_map(static fn (array $c): array => ['imported' => $c['imported'], 'left_out' => $c['left_out']], $kindCounts)];
                    break;
                case MailboxImport::FAILED:
                    if ($reason === null) {
                        throw Failure::field('/reason', 'required', 'A failed import needs its reason.');
                    }
                    $set += ['state' => MailboxImport::FAILED, 'state_reason' => $reason, 'ended_at' => $this->db->now()] + MailboxImportRepository::WIPE;
                    $audit = ['mailbox.import_failed', ['reason' => $reason] + self::archived($import->includeArchive)];
                    break;
                default:
                    throw Failure::field('/state', 'invalid', 'The state is running, paused, finished or failed.');
            }
            $this->imports->update($import->id, $import->version, $set) || throw new \LogicException('The import changed under its lock.');
            if ($audit !== null) {
                $this->audit->record(Actor::system(), $import->tenantId, $audit[0], 'mailbox', $import->mailboxPublicId, ['import' => $import->publicId] + $audit[1]);
            }
            $now = $this->imports->lock($import->id) ?? throw Failure::notFound('import');
            return ['state' => $now->state, 'state_reason' => $now->stateReason, 'go_on' => $now->state === MailboxImport::RUNNING];
        });
    }

    /**
     * What an audit entry adds for an import with the Online Archive (#1117): include_archive true. Nothing for any
     * other, so its entries stay as they were.
     *
     * @return array<string, true>
     */
    private static function archived(bool $archive): array
    {
        return $archive ? ['include_archive' => true] : [];
    }

    /**
     * What an audit entry adds for an import that brings more than the mail (#1147 S4): its kinds. Nothing for one of
     * the mail alone, so its entries stay as they were.
     *
     * @param list<string> $brings
     * @return array<string, list<string>>
     */
    private static function kinds(array $brings): array
    {
        return $brings === [ImportKinds::MAIL] ? [] : ['brings' => $brings];
    }

    /**
     * What an audit entry adds for an import of a shared mailbox (#1855): its address. Nothing for any other.
     *
     * @return array<string, string>
     */
    private static function shared(?string $address): array
    {
        return $address === null ? [] : ['source_mailbox' => $address];
    }

    private static function clamp(int $value, int $max): int
    {
        return max(0, min($value, $max));
    }

    /**
     * @param array{id: int, public_id: string, sign_in_expires_at: ?string, sealed: ?string, app: ?Microsoft365App, archive: bool, contacts: bool, calendar: bool, notes: bool, mailbox: ?string} $waiting
     * @return 'signed_in'|'failed'|'waiting'
     */
    private function checkSignIn(array $waiting): string
    {
        $import = $this->imports->lock($waiting['id']);
        if ($import === null || $import->state !== MailboxImport::WAITING_FOR_SIGN_IN) {
            return 'waiting';
        }
        $source = $this->sources->get($import->source);
        if ($source === null) {
            return $this->failSignIn($import, 'source_unavailable');
        }
        if ($waiting['sign_in_expires_at'] !== null && $waiting['sign_in_expires_at'] <= $this->db->now()) {
            return $this->failSignIn($import, 'sign_in_expired');
        }
        try {
            $handle = $waiting['sealed'] === null ? null : $this->encryptor->decrypt($waiting['sealed'], self::context($import->publicId, self::HANDLE));
        } catch (CryptoException) {
            $handle = null;
        }
        if ($handle === null) {
            return $this->failSignIn($import, 'sign_in_refused');
        }
        try {
            $grant = $source->pollSignIn($handle, $waiting['app'], $waiting['archive'], $waiting['contacts'], $waiting['calendar'], $waiting['notes'], $waiting['mailbox']);
        } catch (MailImportRefused $e) {
            return $this->failSignIn($import, $e->reason);
        } catch (\RuntimeException) {
            return 'waiting'; // the source cannot be reached now: asked again at the next run
        }
        if ($grant === null) {
            return 'waiting';
        }
        $account = $grant->account === null ? null : mb_substr(trim($grant->account), 0, 254);
        return $this->db->transaction(function () use ($import, $grant, $account): string {
            $current = $this->imports->lock($import->id);
            if ($current === null || $current->state !== MailboxImport::WAITING_FOR_SIGN_IN) {
                return 'waiting'; // cancelled while the source was asked: the grant is not kept
            }
            $now = $this->db->now();
            $this->imports->update($current->id, $current->version, [
                'state' => MailboxImport::QUEUED,
                'state_reason' => null,
                'source_account' => $account === '' ? null : $account,
                'refresh_token_sealed' => $this->encryptor->encrypt($grant->refreshToken, self::context($current->publicId, self::TOKEN)),
                'token_sealed_at' => $now,
                'signed_in_at' => $now,
                'sign_in_handle_sealed' => null,
                'sign_in_user_code' => null,
                'sign_in_uri' => null,
            ]) || throw new \LogicException('The import changed under its lock.');
            $this->audit->record(Actor::system(), $current->tenantId, 'mailbox.import_signed_in', 'mailbox', $current->mailboxPublicId, [
                'import' => $current->publicId, 'source' => $current->source, 'account' => $account === '' ? null : $account,
            ] + self::archived($current->includeArchive) + self::shared($current->sourceMailbox));
            return 'signed_in';
        });
    }

    /** @return 'failed' */
    private function failSignIn(MailboxImport $import, string $reason): string
    {
        $this->db->transaction(function () use ($import, $reason): void {
            $current = $this->imports->lock($import->id);
            if ($current === null || $current->state !== MailboxImport::WAITING_FOR_SIGN_IN) {
                return;
            }
            $this->imports->update($current->id, $current->version, ['state' => MailboxImport::FAILED, 'state_reason' => $reason, 'ended_at' => $this->db->now()] + MailboxImportRepository::WIPE)
                || throw new \LogicException('The import changed under its lock.');
            $this->audit->record(Actor::system(), $current->tenantId, 'mailbox.import_failed', 'mailbox', $current->mailboxPublicId, ['import' => $current->publicId, 'reason' => $reason] + self::archived($current->includeArchive));
        });
        return 'failed';
    }

    /**
     * Change one import under its lock. $decide returns null for "nothing to do", or [the columns to set, the audit
     * action, its detail].
     *
     * @param \Closure(MailboxImport, MailboxRecord): (array{0: array<string, mixed>, 1: string, 2: array<string, mixed>}|null) $decide
     */
    private function change(Actor $actor, string $tenantPublicId, string $mailboxPublicId, string $publicId, \Closure $decide): MailboxImport
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOX_IMPORTS_WRITE);
        $mailbox = $this->mailbox($tenant, $mailboxPublicId);
        $found = $this->imports->find($mailbox->id, $publicId) ?? throw Failure::notFound('import');
        return $this->db->transaction(function () use ($actor, $tenant, $mailbox, $found, $decide): MailboxImport {
            $import = $this->imports->lock($found->id) ?? throw Failure::notFound('import');
            $decision = $decide($import, $mailbox);
            if ($decision === null) {
                return $import;
            }
            [$set, $action, $detail] = $decision;
            $this->imports->update($import->id, $import->version, $set) || throw new \LogicException('The import changed under its lock.');
            $this->audit->record($actor, $tenant->id, $action, 'mailbox', $mailbox->publicId, ['import' => $import->publicId] + $detail);
            return $this->imports->lock($import->id) ?? throw Failure::notFound('import');
        });
    }

    private function refuseIfNotImportable(MailboxRecord $mailbox): void
    {
        if ($mailbox->isDeleted()) {
            throw Failure::conflict('deleted', 'This mailbox is deleted. Restore it before importing mail into it.');
        }
        $live = $this->imports->live($mailbox->id);
        if ($live !== null) {
            throw Failure::conflict('import_running', "This mailbox has an import that has not ended ({$live->publicId}, {$live->state}). Cancel it, or wait until it ends.", ['import_id' => $live->publicId]);
        }
    }

    private static function wrongState(MailboxImport $import, string $code, string $what): Failure
    {
        return Failure::conflict($code, "$what; this one is {$import->state}" . ($import->stateReason !== null ? " ({$import->stateReason})" : '') . '.');
    }

    /** What is sealed into a secret: the import and the secret's purpose, so it opens nowhere else. */
    private static function context(string $publicId, string $purpose): string
    {
        return "mailbox_import:$publicId:$purpose";
    }

    /** The mailbox in the path, of the tenant, that logs in (not a shared one); deleted ones included. */
    private function mailbox(Tenant $tenant, string $mailboxPublicId): MailboxRecord
    {
        return $this->mailboxes->find($mailboxPublicId, $tenant->id) ?? throw Failure::notFound('mailbox');
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }
}
