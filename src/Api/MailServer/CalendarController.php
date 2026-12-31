<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Http\StreamSink;
use Mailkern\MailServer\CalendarService;
use Mailkern\MailServer\ContactService;
use Mailkern\MailServer\PimImportService;

/**
 * A mailbox's calendars and contacts (M7.7, #462), nested under the mailbox: calendars.list, calendar_events.list,
 * calendar_events.get, calendar_invitations.list and calendar_events.answer (calendars:read, the answer
 * calendars:write); address_books.list, contacts.list, contacts.get and contacts.photo (contacts:read); calendars.import and
 * address_books.import, a calendar or contacts file into the mailbox (M8.6, #471; mailbox_imports:write).
 */
final class CalendarController
{
    public function __construct(
        private readonly CalendarService $calendars,
        private readonly ContactService $contacts,
        private readonly PimImportService $imports,
    ) {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'calendars.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, [
                'data' => $this->calendars->calendars($r->actor, $r->param('tenant'), $r->param('mailbox')),
                'next_cursor' => null,
            ]),
            'calendars.import' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->imports->importCalendar($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->body)),
            'calendar_events.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->calendars->events($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('calendar'), $r->query)),
            'calendar_events.get' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->calendars->event($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('calendar'), $r->param('event'))),
            'calendar_events.answer' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->calendars->answer($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('calendar'), $r->param('event'), $r->body)),
            'calendar_invitations.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->calendars->invitations($r->actor, $r->param('tenant'), $r->param('mailbox'))),
            'address_books.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, [
                'data' => $this->contacts->addressBooks($r->actor, $r->param('tenant'), $r->param('mailbox')),
                'next_cursor' => null,
            ]),
            'address_books.import' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->imports->importContacts($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->body)),
            'contacts.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->contacts->contacts($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('book'), $r->query)),
            'contacts.get' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->contacts->contact($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('book'), $r->param('contact'))),
            'contacts.photo' => fn (ApiRequest $r): ApiResult => self::image($this->contacts->photo($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('book'), $r->param('contact'))),
        ];
    }

    /**
     * The bytes of a photo someone else wrote: only ever an image to the browser that opens it.
     *
     * @param array{content_type: string, data: string, version: string} $photo
     */
    private static function image(array $photo): ApiResult
    {
        return new ApiResult(200, null, [
            'Content-Type' => $photo['content_type'],
            'ETag' => '"' . $photo['version'] . '"',
            'X-Content-Type-Options' => 'nosniff',
            'Content-Security-Policy' => "default-src 'none'; sandbox",
        ], static function (StreamSink $out) use ($photo): void {
            $out->write($photo['data']);
        });
    }
}
