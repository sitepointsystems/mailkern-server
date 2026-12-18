<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\MailDomain;
use Mailkern\MailServer\MailDomainService;

/**
 * The mail_domains.* operations, nested under their tenant. A domain comes with its DKIM records (M2.2) and its MX,
 * SPF and DMARC records (M2.7). dns_connect (work item #602) gives the signed Domain Connect URL that adds the missing
 * records at the domain's DNS provider once the user confirms there.
 */
final class MailDomainController
{
    public function __construct(private readonly MailDomainService $domains)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'mail_domains.list' => $this->list(...),
            'mail_domains.create' => $this->create(...),
            'mail_domains.get' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->domains->get($r->actor, $r->param('tenant'), $r->param('mail_domain'))),
            'mail_domains.update' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->domains->update($r->actor, $r->param('tenant'), $r->param('mail_domain'), $r->ifMatchVersion(), $r->body)),
            'mail_domains.delete' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->domains->delete($r->actor, $r->param('tenant'), $r->param('mail_domain'))),
            'mail_domains.restore' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->domains->restore($r->actor, $r->param('tenant'), $r->param('mail_domain'))),
            'mail_domains.check' => $this->check(...),
            'mail_domains.dns_connect' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->domains->dnsConnect($r->actor, $r->param('tenant'), $r->param('mail_domain'))),
            'mail_domains.rotate_dkim' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->domains->rotateDkim($r->actor, $r->param('tenant'), $r->param('mail_domain'))),
            'mail_domains.permanent_delete_preview' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->domains->previewHardDelete($r->actor, $r->param('tenant'), $r->param('mail_domain'))),
            'mail_domains.delete_permanently' => $this->deletePermanently(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        $page = $this->domains->list($r->actor, $tenant, $r->listQuery());
        $dkim = $this->domains->dkimRecordsOf($page->items);
        $records = $this->domains->dnsRecordsOf($page->items);
        return new ApiResult(200, [
            'data' => array_map(static fn (MailDomain $d): array => self::represent($d, $tenant, $dkim[$d->id] ?? [], $records[$d->id] ?? []), $page->items),
            'next_cursor' => $page->nextCursor,
        ]);
    }

    private function create(ApiRequest $r): ApiResult
    {
        $created = $this->domains->create($r->actor, $r->param('tenant'), $r->body);
        $domain = $this->full($created, $r->param('tenant'));
        return new ApiResult(201, $domain, ['ETag' => '"v' . $domain['version'] . '"']);
    }

    private function check(ApiRequest $r): ApiResult
    {
        [$domain, $error] = $this->domains->check($r->actor, $r->param('tenant'), $r->param('mail_domain'));
        return ApiResult::resource($this->full($domain, $r->param('tenant')) + ['check_error' => $error]);
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->domains->hardDelete($r->actor, $r->param('tenant'), $r->param('mail_domain'), $r->confirmToken());
        return new ApiResult(204, null);
    }

    private function show(ApiRequest $r, MailDomain $domain): ApiResult
    {
        return ApiResult::resource($this->full($domain, $r->param('tenant')));
    }

    /** @return array<string, mixed> */
    private function full(MailDomain $domain, string $tenant): array
    {
        return self::represent($domain, $tenant, $this->domains->dkimRecords($domain), $this->domains->dnsRecords($domain));
    }

    /**
     * @param list<array<string, mixed>> $dkim
     * @param list<array<string, mixed>> $records
     * @return array<string, mixed>
     */
    private static function represent(MailDomain $domain, string $tenant, array $dkim, array $records): array
    {
        $api = $domain->toApi($tenant);
        // the records sit after mailbox_count, as the schema lists them
        $at = array_search('mailbox_count', array_keys($api), true);
        return array_slice($api, 0, (int) $at + 1, true) + ['dkim' => $dkim, 'records' => $records] + array_slice($api, (int) $at + 1, null, true);
    }
}
