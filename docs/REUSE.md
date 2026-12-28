# Code reused from HeySender

Where each file taken from HeySender (`C:\Projects\heysender.io`, read-only) came from, so a later fix there can be found and carried over. Newest first. Each copied file also says so in its own header comment.

## Slice 9

HeySender at commit `8e7b90f` (2026-12-02).

| Mailkern file | HeySender file | How it was changed |
|---|---|---|
| `src/Shared/Outbox/Outbox.php` | `src/Shared/Outbox/Outbox.php` | copied: `tenant_id` for the account and workspace, the message the event is about, the prefix `evt`, and `prune()` for dispatched events |
| `src/Shared/Outbox/OutboxDispatcher.php`, `OutboxSubscriber.php` | the same files in `src/Shared/Outbox/` | copied: the namespace, `tenant_id` and `message_id`, Mailkern's logger |
| `src/Webhooks/WebhookSigner.php` | `src/Integrations/Webhooks/WebhookSigner.php` | copied: the headers `Mailkern-Event-Id`, `-Event-Type`, `-Timestamp`, `-Signature`, the user agent `Mailkern-Webhooks/1.0`, `tenant_id` in the body |
| `src/Webhooks/WebhookEvents.php` | `src/Integrations/Webhooks/WebhookEvents.php` | copied with Mailkern's catalog (what happens to a message, and the test event) and the mapping from the ledger's and SES's event types |
| `src/Webhooks/SsrfGuard.php`, `SsrfException.php` | `src/Integrations/Webhooks/SsrfGuard.php`, `SsrfException.php` | copied: names resolved through slice 5's `DnsResolver`, the post through the `WebhookHttp` interface (curl) instead of Guzzle; loopback and http allowed only in the test environment |
| `src/Webhooks/WebhookService.php` | `src/Integrations/Webhooks/WebhookService.php` | adapted to the resource contract (versions, soft delete and restore, preview and permanent delete) and the tenant's scopes; bodies stored encrypted; redeliver makes a new delivery instead of resetting one (`replay`); deliveries wait while their endpoint or tenant is deleted; no notification on disable |
| `src/Webhooks/WebhookDeliveryJob.php`, `WebhookRetryTask.php`, `WebhookOutboxSubscriber.php` | the same files in `src/Integrations/Webhooks/` | copied: the namespace and `tenant_id`; the subscriber builds `data` from the message and drops an event whose message belongs to another tenant |
| `tests/Integration/WebhookTest.php` | `tests/Integration/WebhookTest.php` | adapted: Mailkern's events from a sent message and feedback, the receiver on this machine through `LocalOnlyWebhookHttp` |
| `tests/Support/webhook_receiver.php` | `tests/fixtures/webhook_receiver.php` | copied |
| `tests/Unit/SsrfGuardTest.php` | `tests/Unit/SsrfGuardTest.php` | adapted to the fake resolver and `WebhookHttp`, plus the pinned post and the test environment's guard |

Written for Mailkern: `src/Webhooks/WebhookHttp.php`, `CurlWebhookHttp.php`, `LocalOnlyWebhookHttp.php`, `WebhookEndpoint*.php`, `WebhookDelivery*.php`, `src/Jobs/Tasks/OutboxDispatchTask.php`, the API, MCP tools and pages, `tests/Support/WebhookReceiver.php` and `tests/Fakes/FakeWebhookHttp.php`.

## Slice 8

HeySender at commit `8e7b90f` (2026-12-02).

| Mailkern file | HeySender file | How it was changed |
|---|---|---|
| `src/Feedback/SnsVerifier.php` | `src/Delivery/Feedback/SnsVerifier.php` | copied: the namespace, and the certificate comes through the `SnsHttp` interface instead of a callable. Mailkern also requires the certificate's region to be the topic's |
| `src/Feedback/NormalizedEvent.php` | `src/Delivery/Feedback/NormalizedEvent.php` | copied without the open, click and unsubscribe types and the bot flag |
| `src/Feedback/SesEventNormalizer.php` | `src/Delivery/Providers/Ses/SesEventNormalizer.php` | copied: the tag `mk_msg` instead of `hs_msg`, open and click left out, and a non-string event type read as unknown instead of warning |
| `src/Feedback/StreamSnsHttp.php` | `src/Delivery/Feedback/HttpCertFetcher.php` | adapted: behind `SnsHttp`, which also opens a subscription's `SubscribeURL`; PHP's HTTPS streams with the peer verified and no redirects; the cache key prefix `mk:sns:cert:` |
| `src/Feedback/FeedbackProcessor.php` | `src/Delivery/Feedback/FeedbackProcessor.php` | adapted: without contacts, opens, clicks and the outbox. A message is matched only within the connection's tenant and connection; suppression goes through `Suppressions\SuppressionList`; the event's dedupe key is bound to the message's id; late feedback for a timed-out send marks its attempts accepted and counts usage once |
| `src/Feedback/AnomalyGuard.php` | `src/Delivery/Feedback/AnomalyGuard.php` | adapted: pauses the SES connection (with a reason in words) instead of a sender profile, since Mailkern's domains have no paused state |
| `src/Feedback/SnsIngestService.php` | `src/Delivery/Feedback/SnsIngestService.php` | adapted: one neutral `403` for every refusal, the connection's own topic only, the body stored encrypted, subscription confirmation through `SnsHttp`, and the operators' replay |
| `tests/Unit/SnsVerifierTest.php` | `tests/Unit/DeliverySnsVerifierTest.php` | adapted to `FakeSns`, which signs with a key made at test time; plus SignatureVersion 2, the region rule and missing fields |
| `tests/Unit/SesEventNormalizerTest.php` | `tests/Unit/DeliverySesNormalizerTest.php`, and `testComplaintRateUsesStricterLimitAndSmallSamplesNeverPause` from `tests/Unit/DeliveryHeuristicsAndWizardTest.php` | adapted: Mailkern's event types and ranks |
| `tests/Integration/FeedbackTest.php` (`testProjectionMovesForwardOnlyAndDuplicatesAreIgnored`, `testFailedProcessingIsRetriedOnRedeliveryAndReplayable`, `testComplaintDuringProcessingSuppressesBeforeUnsentMessageDispatches`) | `tests/Integration/DeliveryFeedbackTest.php` | adapted to Mailkern's ledger, suppressions and fakes |
| `tests/Unit/SesProviderTest.php` (`testSesEventDestinationNeverEnablesSesOwnTracking`) | `tests/Unit/DeliveryHeuristicsAndWizardTest.php` | adapted to Mailkern's `RecordingSesClient`, plus the normalizer ignoring open and click records |

Written for Mailkern: `src/Feedback/SnsHttp.php`, `NoLiveCallsSnsHttp.php`, `RawEvent.php`, `RawEventRepository.php`, the raw events API, MCP tools and pages, the subscription in `SesConnectionService`, and `tests/Fakes/FakeSns.php`.

## Slice 7

HeySender at commit `8e7b90f` (2026-12-02).

| Mailkern file | HeySender file | How it was changed |
|---|---|---|
| `src/Delivery/Mime/MimeBuilder.php` | `src/Delivery/Mime/MimeBuilder.php` | copied: the namespace, the boundary prefix `mk-`, the fallback domain `mailkern.invalid`, the extra headers a caller may set (HeySender's campaign headers dropped), and `To` takes a list, since one submission is one body for all its recipients |
| `src/Delivery/Providers/OutboundEmail.php` | `src/Delivery/Providers/OutboundEmail.php` | copied: the namespace, and the tenant for the workspace |
| `src/Shared/RateLimit/RateLimiter.php` | `src/Shared/RateLimit/RateLimiter.php` | copied: the namespace and the key prefix `mk:rl:`; Redis is connected on first use. **A fix to carry back:** HeySender's `reset()` missed the token bucket's key (stored under `tb:`) and matched every key that only starts alike; Mailkern's deletes `tb:<key>` and scans `<key>:*`. **Added here:** `giveBack()`, which takes one `hit()` back (#2221) |
| `src/Messages/DispatchJob.php` | `src/Delivery/Messages/DispatchJob.php` | copied: the namespace |
| `src/Messages/Dispatcher.php` | `src/Delivery/Messages/Dispatcher.php` | adapted: kept the lease, the race-safe suppression recheck, the three rate buckets, the timeout wait and the reconcile; dropped composing, tracking, footers, web versions, sender profiles, streams and the outbox (the body is final MIME when it is queued). Holds and failures follow Mailkern's connection and domain states |
| `src/Delivery/Providers/Ses/SesProvider.php` (`send`, `mapSendError`) | `src/Delivery/Providers/Ses/SesProvider.php` (the send and its error mapping) | on Mailkern's `SesApi` (SES v2 `SendEmail` with `Content.Raw`), with the connection's configuration set and the message's tags |
| `src/Jobs/Tasks/DeliveryReconcileTask.php` | `src/Delivery/Tasks/DeliveryReconcileTask.php` | adapted: without the SMTP connections' 24-hour counter, which SES connections read from SES at their check |
| `tests/Unit/MimeBuilderTest.php` | `tests/Unit/DeliveryMimeBuilderTest.php` | copied, with several `To` recipients, the `mk-` boundary and the caller's own unsubscribe headers |
| `tests/Integration/DeliveryPipelineTest.php` | `tests/Integration/DeliveryPipelineTest.php` | adapted: the eight tests named in `docs/PLAN.md` without composing or tracking; `testPausedDomainWaitsAndRevokedConnectionFails` became `testPausedConnectionOrUnverifiedDomainWaitsAndRevokedConnectionFails` |

Written for Mailkern, after HeySender's `MessageService` but not copied: `src/Messages/MessageService.php`, `MessageRules`, `MessageRepository`, `Message` and `RawMime`. HeySender sends to contacts from campaigns; Mailkern takes a submission over the API, one body for its recipients, with an idempotency key. `src/Usage/UsageRecorder.php` and the worker's lanes are new.

## Slice 6

HeySender at commit `7250b5e`, where both copied files were last changed.

| Mailkern file | HeySender file | How it was changed |
|---|---|---|
| `src/Shared/Crypto/LookupHasher.php` | `src/Shared/Crypto/LookupHasher.php` | namespace. The key is `Secrets::key('lookup')`, derived from `APP_KEY` |
| `src/Shared/Email.php` | `src/Shared/Email.php` | namespace; `canonical()` and `domain()` only. `mask()` and the role-address list are left out. The image has no `intl` extension, so a Unicode domain is refused rather than converted (the `function_exists` fallback was already there) |

Written for Mailkern, after HeySender's `Audience/SuppressionService` but not copied: `src/Suppressions/*`. HeySender's suppression is tied to contacts and workspaces; Mailkern's has no contacts, keeps one live row per tenant and address, and puts `activeReasons` and `add` behind the `SuppressionList` interface for the dispatcher and the feedback processor. HeySender's lock on releasing complaints is left out (`docs/PLAN.md`, slice 6). The CSV reader and writer are new.

## Slice 5

HeySender at commit `8e7b90f` (2026-12-02). Nothing was copied whole; two pieces were written after HeySender's:

| Mailkern file | After HeySender's | How it differs |
|---|---|---|
| `src/Domains/DnsRecords.php` (`expected`) | `src/Delivery/Connections/ConnectionService.php` (`dnsRecords`) | the same records and values (DKIM CNAMEs, DMARC `p=none` with `rua`, MAIL FROM MX in the region and SPF), with a `purpose` code and a `required` flag; domains only, no e-mail identities. `judge` (what DNS answered against what is expected) is new |
| `src/Delivery/Providers/Ses/SesProvider.php` (`createIdentity`, `describeIdentity`, `setMailFrom`) | `src/Delivery/Providers/Ses/SesProvider.php` (`createIdentity`, `setMailFrom`, the identity detail read) | on Mailkern's `SesApi` interface instead of the SDK clients; an identity that already exists counts as created; a missing one reads as `null`; DKIM tokens are checked before they become DNS names; refusals say what to do |

Written for Mailkern: `Domains\DomainState`, the DNS resolver interface and adapter, the domain service, repositories, check and scheduled task. Not taken: HeySender's identity list and `upsertIdentity` (Mailkern keeps one row per domain it created, not a mirror of the SES account), e-mail address identities, `Dns/CloudflareDns` and `DnsSetupService` (phase 2).

## Slice 4

HeySender at commit `8e7b90f` (2026-12-02); the copied files were last changed there in `5976b32`.

| Mailkern file | HeySender file | How it was changed |
|---|---|---|
| `src/Shared/Crypto/Encryptor.php` | `src/Shared/Crypto/Encryptor.php` | namespace; a too-short envelope is refused before it is unpacked. The master key is `Secrets::key('encryption')`, derived from `APP_KEY` |
| `src/Shared/Crypto/CryptoException.php` | `src/Shared/Crypto/CryptoException.php` | namespace |
| `src/Delivery/Providers/ErrorCategory.php`, `SendResult.php`, `ProviderException.php` | the same files in `src/Delivery/Providers/` | namespace |

Written for Mailkern, after HeySender's `Delivery/Providers/Ses/SesProvider` and `SesClientFactory` but not copied: `src/Delivery/Providers/Ses/*`. AWS sits behind Mailkern's own `SesApi` interface so tests use a recorded AWS; the error mapping of a send follows HeySender's. Not taken: `LookupHasher` (Mailkern never looks a connection up by its key), the provider registry and the SMTP provider (later slices).

## Slice 1a

HeySender at commit `8e7b90f` (2026-12-02); the three UI files were last changed there in `238e340`.

| Mailkern file | HeySender file | How it was changed |
|---|---|---|
| `resources/css/app.css` | `resources/css/app.css` | copied as is; Mailkern's `@source` paths and the kebab menu styles added at the end |
| `templates/layout.twig` | `templates/layout.twig` | the shell (sticky 240 px sidebar, header with the account menu, toasts, theme from the saved choice) kept; the workspace switcher, usage box and HeySender's navigation removed; Mailkern's navigation added |

Written for Mailkern, after HeySender's patterns but not copied: `resources/js/app.js` (HeySender's script is tied to its own pages), the resource pages and modals, the API, MCP and authentication code.

## Slice 0b

The HeySender commit was not recorded at the time; these files name their HeySender origin in their header comment.

| Mailkern file | HeySender file |
|---|---|
| `src/Db/Connection.php` | `Db/Connection` |
| `src/Db/Migrator.php` | `Db/Migrator` (the version table became the first migration) |
| `src/Kernel/Clock.php`, `SystemClock.php`, `FrozenClock.php` | `Kernel/Clock`, `SystemClock`, `FrozenClock` |
| `src/Kernel/Json.php` | `Shared/Json`, reduced |
| `src/Jobs/*` | `Jobs/*` (`tenant_id` for the workspace; the scheduler without cron expressions) |
| `database/migrations/0002_jobs.sql` | `0001_foundation.sql`, the queue tables |
| the image layout (nginx, PHP-FPM and supervisord in one container) | the HeySender image |
