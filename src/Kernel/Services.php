<?php

declare(strict_types=1);

namespace Mailkern\Kernel;

use Mailkern\ApiKeys\ApiKeyRepository;
use Mailkern\ApiKeys\ApiKeyService;
use Mailkern\Api\Api;
use Mailkern\Api\ApiKeys\ApiKeyController;
use Mailkern\Api\Audit\AuditController;
use Mailkern\Api\Me\MeController;
use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Api\Tenants\ChildTenantController;
use Mailkern\Api\Tenants\TenantController;
use Mailkern\Api\Users\UserController;
use Mailkern\Audit\AuditLog;
use Mailkern\Auth\ApiKeyAuthenticator;
use Mailkern\Auth\SessionAuth;
use Mailkern\Auth\ViewAs;
use Mailkern\Api\Notices\NoticeController;
use Mailkern\Notices\NoticeEmailHandler;
use Mailkern\Notices\NoticeRepository;
use Mailkern\Notices\NoticeService;
use Mailkern\Retention\AppendOnlyPurge;
use Mailkern\Retention\RetentionPurge;
use Mailkern\Retention\RetentionPurgeHandler;
use Mailkern\Retention\RetentionPurgeTask;
use Mailkern\Db\Connection;
use Mailkern\Db\Migrator;
use Mailkern\Deletion\ActorReferences;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Api\Members\MembershipController;
use Mailkern\Memberships\MembershipRepository;
use Mailkern\Memberships\MembershipService;
use Mailkern\Mcp\Server;
use Mailkern\Mcp\ToolCatalog;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\TenantRepository;
use Mailkern\Tenants\TenantService;
use Mailkern\Ui\Flash;
use Mailkern\Ui\Pages;
use Mailkern\Ui\RecentTenants;
use Mailkern\Ui\UiRoutes;
use Mailkern\Ui\View;
use Mailkern\Users\SessionRepository;
use Mailkern\Users\UserRepository;
use Mailkern\Users\UserService;
use Mailkern\Users\ViewAsRepository;
use Mailkern\Health\HealthCheck;
use Mailkern\Health\Heartbeat;
use Mailkern\Http\HttpKernel;
use Mailkern\Api\MailServer\MailboxAppPasswordController;
use Mailkern\Api\MailServer\MailboxDeviceController;
use Mailkern\Api\MailServer\ImportSettingsController;
use Mailkern\Api\MailServer\DomainIconController;
use Mailkern\MailServer\DomainIcons\CurlLogoDevAccount;
use Mailkern\MailServer\DomainIcons\DomainIconService;
use Mailkern\MailServer\DomainIcons\LogoDevAccount;
use Mailkern\MailServer\DomainIcons\NoLiveLogoDevAccount;
use Mailkern\Ai\CurlOpenRouter;
use Mailkern\Ai\NoLiveOpenRouter;
use Mailkern\Ai\OpenRouter;
use Mailkern\Ai\OpenRouterModels;
use Mailkern\Ai\AiJmap;
use Mailkern\Ai\AssistService;
use Mailkern\Ai\MailboxAiService;
use Mailkern\Ai\TenantAiService;
use Mailkern\Ai\TenantAiUsagePruneTask;
use Mailkern\Api\Ai\AssistController;
use Mailkern\Api\Ai\MailboxAiController;
use Mailkern\Api\Ai\TenantAiController;
use Mailkern\Shared\Crypto\TenantSecret;
use Mailkern\Api\MailServer\MailboxImportController;
use Mailkern\Api\MailServer\LinkedAccountController;
use Mailkern\Api\MailServer\MailboxSetupController;
use Mailkern\Api\MailServer\MailboxController;
use Mailkern\Api\MailServer\SharedMailboxController;
use Mailkern\Api\MailServer\MailDomainController;
use Mailkern\Api\MailServer\MailTraceController;
use Mailkern\Api\MailServer\DmarcReportController;
use Mailkern\Api\MailServer\InboundReportController;
use Mailkern\Api\MailServer\CalendarController;
use Mailkern\Api\MailServer\DiscoveryController;
use Mailkern\Api\MailServer\NoteController;
use Mailkern\Api\MailServer\TodoController;
use Mailkern\Api\MailServer\ExtensionDeviceController;
use Mailkern\Api\MailServer\QuarantineController;
use Mailkern\Api\MailServer\QuarantineDigestController;
use Mailkern\Api\MailServer\SenderRuleController;
use Mailkern\Api\MailServer\SpamPolicyController;
use Mailkern\MailServer\ClientSetup\ClientPorts;
use Mailkern\MailServer\ClientSetup\ClientServers;
use Mailkern\MailServer\ClientSetup\ClientSetup;
use Mailkern\MailServer\ClientSetup\CurlProfileSigner;
use Mailkern\MailServer\ClientSetup\ProfileSigner;
use Mailkern\MailServer\ClientSetup\SetupProfiles;
use Mailkern\MailServer\DemoSetup;
use Mailkern\MailServer\DkimKeys;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\MailboxAppPasswordService;
use Mailkern\MailServer\Import\CurlMicrosoftDeviceCode;
use Mailkern\MailServer\Import\ImportSettingsService;
use Mailkern\MailServer\Import\Microsoft365AppTest;
use Mailkern\MailServer\Import\MicrosoftDeviceCode;
use Mailkern\MailServer\Import\NoLiveMicrosoftDeviceCode;
use Mailkern\MailServer\Import\MailboxImportRepository;
use Mailkern\MailServer\Import\MailboxImportService;
use Mailkern\MailServer\Import\MailImportSources;
use Mailkern\MailServer\Import\MailServerImapCheck;
use Mailkern\MailServer\Linked\CurlGoogleOAuthHttp;
use Mailkern\MailServer\Linked\GoogleOAuthCallback;
use Mailkern\MailServer\Linked\GoogleOAuthHttp;
use Mailkern\MailServer\Linked\LinkedAccountCheck;
use Mailkern\MailServer\Linked\LinkedAccountJmap;
use Mailkern\MailServer\Linked\LinkedAccountPull;
use Mailkern\MailServer\Linked\LinkedAccountProgress;
use Mailkern\MailServer\Linked\LinkedAccountRemoval;
use Mailkern\MailServer\Linked\LinkedAccountOAuth;
use Mailkern\MailServer\Linked\LinkedAccountRepository;
use Mailkern\MailServer\Linked\LinkedAccountService;
use Mailkern\MailServer\Linked\LinkedAccountSignInRepository;
use Mailkern\MailServer\Linked\LinkedAccountTokens;
use Mailkern\MailServer\Linked\LinkedServersLookup;
use Mailkern\MailServer\Linked\NoLiveGoogleOAuthHttp;
use Mailkern\MailServer\OutboundProbes;
use Mailkern\MailServer\Linked\MailServerLinkedAccountCheck;
use Mailkern\MailServer\Linked\MailServerLinkedAccountProgress;
use Mailkern\MailServer\Linked\MailServerLinkedAccountRemoval;
use Mailkern\MailServer\Import\MailServerMicrosoft365Source;
use Mailkern\MailServer\MailboxWebSessions;
use Mailkern\MailServer\MailboxReports;
use Mailkern\MailServer\MailboxRepository;
use Mailkern\MailServer\MailboxService;
use Mailkern\MailServer\MailboxSettingsJmap;
use Mailkern\MailServer\MailboxSettingsService;
use Mailkern\MailServer\SharedMailboxRepository;
use Mailkern\MailServer\SharedMailboxService;
use Mailkern\MailServer\MailDirectory;
use Mailkern\MailServer\MailDomainRepository;
use Mailkern\MailServer\MailDomainRecords;
use Mailkern\MailServer\MailDomainService;
use Mailkern\MailServer\MailTrace;
use Mailkern\MailServer\CalendarService;
use Mailkern\MailServer\ContactService;
use Mailkern\MailServer\NoteService;
use Mailkern\MailServer\TodoService;
use Mailkern\MailServer\PimImportService;
use Mailkern\MailServer\ExtensionDeviceService;
use Mailkern\MailServer\CurlHeldMail;
use Mailkern\MailServer\CurlMailboxData;
use Mailkern\MailServer\Discovery\CurlMailDiscovery;
use Mailkern\MailServer\Discovery\DiscoveryService;
use Mailkern\MailServer\Discovery\MailDiscovery;
use Mailkern\MailServer\HeldMail;
use Mailkern\MailServer\MailboxData;
use Mailkern\MailServer\MailboxDataAccess;
use Mailkern\MailServer\QuarantineDigestService;
use Mailkern\MailServer\QuarantineService;
use Mailkern\MailServer\SenderRuleService;
use Mailkern\MailServer\DmarcReportService;
use Mailkern\MailServer\InboundReportService;
use Mailkern\MailServer\SpamPolicyService;
use Mailkern\MailServer\SendLimits;
use Mailkern\MailServer\DomainConnect\CurlDomainConnectHttp;
use Mailkern\MailServer\DomainConnect\DomainConnect;
use Mailkern\MailServer\DomainConnect\DomainConnectDiscovery;
use Mailkern\MailServer\DomainConnect\DomainConnectHttp;
use Mailkern\MailServer\DomainConnect\DomainConnectSigner;
use Mailkern\MailServer\DomainConnect\DomainConnectTemplate;
use Mailkern\MailServer\DomainConnect\NoLiveDomainConnectHttp;
use Mailkern\Jobs\Handlers\PruneJobsHandler;
use Mailkern\Jobs\JobQueue;
use Mailkern\Jobs\JobRegistry;
use Mailkern\Jobs\Scheduler;
use Mailkern\Jobs\Tasks\PruneJobsTask;
use Mailkern\Jobs\Tasks\ConnectionRefreshTask;
use Mailkern\Jobs\Tasks\RecoverLeasesTask;
use Mailkern\Jobs\Worker;
use Mailkern\Api\SesConnections\SesConnectionController;
use Mailkern\Delivery\Providers\Ses\AwsSesApiFactory;
use Mailkern\Delivery\Providers\Ses\NoLiveCallsSesApiFactory;
use Mailkern\Delivery\Providers\Ses\SesApiFactory;
use Mailkern\Delivery\Providers\Ses\SesClientFactory;
use Mailkern\Delivery\Providers\Ses\SesProvider;
use Mailkern\SesConnections\SesConnectionRepository;
use Mailkern\SesConnections\SesConnectionService;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Api\Domains\DomainController;
use Mailkern\Domains\Dns\DnsGetRecordResolver;
use Mailkern\Domains\Dns\DnsResolver;
use Mailkern\Domains\Dns\NoLiveDnsResolver;
use Mailkern\Domains\DnsRecordRepository;
use Mailkern\Domains\DomainRepository;
use Mailkern\Domains\DomainService;
use Mailkern\Jobs\Tasks\DomainRefreshTask;
use Mailkern\Jobs\Tasks\DmarcReportTask;
use Mailkern\Jobs\Tasks\InboundReportPruneTask;
use Mailkern\Jobs\Tasks\MailboxImportSignInTask;
use Mailkern\Jobs\Tasks\QuarantineDigestTask;
use Mailkern\Jobs\Tasks\MailDomainRefreshTask;
use Mailkern\Api\Suppressions\SuppressionController;
use Mailkern\Shared\Crypto\LookupHasher;
use Mailkern\Suppressions\DatabaseSuppressionList;
use Mailkern\Suppressions\SuppressionList;
use Mailkern\Suppressions\SuppressionRepository;
use Mailkern\Suppressions\SuppressionService;
use Mailkern\Api\Messages\MessageController;
use Mailkern\Delivery\Mime\MimeBuilder;
use Mailkern\Jobs\Tasks\DeliveryReconcileTask;
use Mailkern\Messages\Dispatcher;
use Mailkern\Messages\DispatchJob;
use Mailkern\Messages\MessageRepository;
use Mailkern\Messages\MessageService;
use Mailkern\Shared\RateLimit\RateLimiter;
use Mailkern\Usage\UsageRecorder;
use Mailkern\Usage\UsageService;
use Mailkern\Api\Usage\UsageController;
use Mailkern\Api\Smtp\SmtpController;
use Mailkern\Smtp\SmtpService;
use Mailkern\Api\RawEvents\RawEventController;
use Mailkern\Feedback\AnomalyGuard;
use Mailkern\Feedback\FeedbackProcessor;
use Mailkern\Feedback\NoLiveCallsSnsHttp;
use Mailkern\Feedback\RawEventRepository;
use Mailkern\Feedback\SesEventNormalizer;
use Mailkern\Feedback\SnsHttp;
use Mailkern\Feedback\SnsIngestService;
use Mailkern\Feedback\SnsVerifier;
use Mailkern\Feedback\SoftBounceRule;
use Mailkern\Feedback\StreamSnsHttp;
use Mailkern\Api\Webhooks\WebhookController;
use Mailkern\Jobs\Tasks\OutboxDispatchTask;
use Mailkern\Shared\Outbox\Outbox;
use Mailkern\Shared\Outbox\OutboxDispatcher;
use Mailkern\Webhooks\CurlWebhookHttp;
use Mailkern\Webhooks\LocalOnlyWebhookHttp;
use Mailkern\Webhooks\SsrfGuard;
use Mailkern\Webhooks\WebhookDeliveryJob;
use Mailkern\Webhooks\WebhookDeliveryRepository;
use Mailkern\Webhooks\WebhookEndpointRepository;
use Mailkern\Webhooks\WebhookHttp;
use Mailkern\Webhooks\WebhookOutboxSubscriber;
use Mailkern\Webhooks\WebhookRetryTask;
use Mailkern\Webhooks\WebhookService;

/**
 * The wiring: every service is built here, once, from the configuration. Entry points (public/index.php
 * and the bin/ commands) ask this class for what they need; nothing else constructs services.
 */
final class Services
{
    public const array REQUIRED = ['DB_HOST', 'DB_NAME', 'DB_USER', 'DB_PASSWORD', 'REDIS_HOST', 'APP_KEY'];

    private ?Connection $db = null;
    private ?\Redis $redis = null;
    private ?Logger $logger = null;
    private ?JobQueue $queue = null;
    private ?Secrets $secrets = null;
    private ?OpenApi $openApi = null;
    private ?Api $api = null;
    private ?RedisProvider $redisProvider = null;
    private ?SesApiFactory $sesApis = null;
    private ?DnsResolver $dns = null;
    private ?SnsHttp $snsHttp = null;
    private ?WebhookHttp $webhookHttp = null;
    private ?DomainConnectHttp $domainConnectHttp = null;
    private ?HeldMail $heldMail = null;
    private ?\Mailkern\MailServer\MailServerHealth $mailServerHealth = null;
    private ?MailboxData $mailboxData = null;
    private ?\Mailkern\MailServer\Extensions\MailServerExtensions $mailServerExtensions = null;
    private ?MailDiscovery $mailDiscovery = null;
    private ?MailImportSources $mailImportSources = null;
    /** false: not made from the settings yet (#1031). */
    private LinkedAccountCheck|null|false $linkedAccountCheck = false;
    private LinkedAccountRemoval|null|false $linkedAccountRemoval = false;
    private LinkedAccountProgress|null|false $linkedAccountProgress = false;
    private ?GoogleOAuthHttp $googleOAuthHttp = null;
    private ?MicrosoftDeviceCode $microsoftDeviceCode = null;
    private ?LogoDevAccount $logoDevAccount = null;
    private ?OpenRouter $openRouter = null;
    /** @var array{0: int, 1: int, 2: int, 3: int} checks an hour a tenant, the installation (#1054), a mailbox over JMAP (#1060) and a mailbox in all (#2221) */
    private array $outboundProbeLimits = [OutboundProbes::PER_TENANT, OutboundProbes::PER_INSTALLATION, OutboundProbes::PER_MAILBOX, OutboundProbes::PER_MAILBOX_IN_ALL];
    /** false: not read from the settings yet. */
    private string|null|false $feedbackBaseUrl = false;
    /** false: not made from the settings yet (work item #728). */
    private ProfileSigner|null|false $profileSigner = false;

    public function __construct(
        private readonly Config $config,
        private readonly Clock $clock = new SystemClock(),
        private readonly string $root = __DIR__ . '/../..',
    ) {
        $config->requireAll(self::REQUIRED);
        $this->oauthBaseUrl(); // a bad address stops the start (bin/migrate, in every container), not the first sign-in
    }

    public static function fromEnvironment(): self
    {
        return new self(Config::fromEnvironment());
    }

    public function clock(): Clock
    {
        return $this->clock;
    }

    public function logger(): Logger
    {
        return $this->logger ??= new Logger($this->config->string('LOG_LEVEL', 'info'));
    }

    /** Tests: log to a stream of their own, so they can read what was logged. Call before anything logs. */
    public function useLogger(Logger $logger): void
    {
        $this->logger = $logger;
    }

    public function db(): Connection
    {
        return $this->db ??= new Connection(
            Connection::dsn($this->config->string('DB_HOST'), $this->config->int('DB_PORT', 3306), $this->config->string('DB_NAME')),
            $this->config->string('DB_USER'),
            $this->config->string('DB_PASSWORD'),
            $this->clock,
        );
    }

    public function migrator(): Migrator
    {
        return new Migrator($this->db(), $this->root . '/database/migrations');
    }

    /** A connected, authenticated Redis client on the configured database. Throws when Redis is unreachable. */
    public function redis(): \Redis
    {
        if ($this->redis !== null) {
            return $this->redis;
        }
        $redis = new \Redis();
        $redis->connect($this->config->string('REDIS_HOST'), $this->config->int('REDIS_PORT', 6379), 2.0, null, 0, 2.0);
        $password = $this->config->string('REDIS_PASSWORD', '');
        if ($password !== '' && !$redis->auth($password)) {
            throw new \RedisException('Redis refused the password.');
        }
        $redis->select($this->config->int('REDIS_DB', 0));
        return $this->redis = $redis;
    }

    /** Redis for the queue's wake-up signal: null when Redis is down, because the queue then polls. */
    private function optionalRedis(): ?\Redis
    {
        try {
            return $this->redis();
        } catch (\RedisException $e) {
            $this->logger()->warning('redis unavailable; the queue polls the database instead', ['exception' => $e]);
            return null;
        }
    }

    public function healthCheck(): HealthCheck
    {
        return new HealthCheck($this->db(), $this->migrator(), fn (): \Redis => $this->redis());
    }

    public function httpKernel(): HttpKernel
    {
        return new HttpKernel(
            $this->healthCheck(),
            $this->logger(),
            $this->api(),
            $this->apiKeyAuthenticator(),
            $this->sessionAuth(),
            $this->mcpServer(),
            $this->snsIngestService(),
            new UiRoutes($this->sessionAuth(), $this->api(), $this->view(), $this->pages(), $this->config->string('APP_ENV', 'production') === 'production', $this->viewAs(), $this->domainConnect()->enabled(), new \Mailkern\Ui\FormOnce($this->redisProvider()), $this->clientPorts(), $this->clock, new \Mailkern\Ui\PlatformScanCache($this->redisProvider()), $this->mailServerExtensions()),
            $this->internalApi(),
            new ClientSetup($this->mailDirectory(), $this->clientServers(), $this->setupProfiles(), $this->mailServerExtensions(), $this->extensionCalls()),
            new GoogleOAuthCallback($this->linkedAccountOAuth(), $this->rateLimiter(), $this->clock),
        );
    }

    /**
     * A mailbox's set-up on a phone or computer (work item #728): the values to type in, and the one-time links to an
     * Apple profile, signed by mk-mail when it is reachable (profileSigner). Links name the app's public address
     * (PUBLIC_URL and the like, as feedbackBaseUrl) when it is known; the admin UI otherwise uses the host it is on.
     */
    public function setupProfiles(): SetupProfiles
    {
        // Who made a link, as they are now: a live user with today's memberships, or a live key with today's scopes.
        $actorNow = function (string $type, string $publicId, ?int $id, ?string $ip): ?Actor {
            if ($type === Actor::API_KEY) {
                return $this->apiKeyAuthenticator()->submitter($publicId);
            }
            $user = $type === Actor::USER && $id !== null ? $this->userRepository()->byId($id) : null;
            if ($user === null || $user->isDeleted() || $user->publicId !== $publicId) {
                return null;
            }
            return $this->sessionAuth()->actorFor($user, $ip);
        };
        return new SetupProfiles($this->redisProvider(), $this->clock, $this->tenantRepository(), new MailboxRepository($this->db(), $this->clock),
            $this->mailboxAppPasswordService(), $this->audit(), $this->clientServers(), $this->profileSigner(), $this->feedbackBaseUrl(), $actorNow, $this->mailServerExtensions(), $this->extensionCalls());
    }

    /**
     * mk-mail signs set-up profiles with the mail host's certificate (work item #728): the same MAILSERVER_URL and
     * MAILSERVER_SERVICE_TOKEN as mailboxData; null while either is not set, and profiles are then served unsigned.
     */
    public function profileSigner(): ?ProfileSigner
    {
        if ($this->profileSigner !== false) {
            return $this->profileSigner;
        }
        $url = $this->config->string('MAILSERVER_URL', '');
        $token = $this->config->string('MAILSERVER_SERVICE_TOKEN', '');
        return $this->profileSigner = $url === '' || $token === '' ? null : new CurlProfileSigner(rtrim($url, '/'), $token);
    }

    /** For tests: sign profiles with this one (a fake, or none). */
    public function useProfileSigner(?ProfileSigner $signer): void
    {
        $this->profileSigner = $signer;
        $this->api = null;
    }

    /**
     * Where mail clients connect (work item #515), for autoconfig, Autodiscover and the SRV records: the host
     * MAILSERVER_CLIENT_HOST (empty: no client set-up at all) on the ports clients reach from outside,
     * MAILSERVER_CLIENT_IMAPS_PORT (993) and MAILSERVER_CLIENT_SUBMISSIONS_PORT (465). The local demo sets them to the
     * published host ports. A port outside 1 to 65535 stops the start, like any bad setting.
     */
    public function clientServers(): ?ClientServers
    {
        $host = $this->mailHost('MAILSERVER_CLIENT_HOST', 'mail.mailkern.example');
        $ports = [];
        foreach (['MAILSERVER_CLIENT_IMAPS_PORT' => ClientServers::DEFAULT_IMAPS_PORT, 'MAILSERVER_CLIENT_SUBMISSIONS_PORT' => ClientServers::DEFAULT_SUBMISSIONS_PORT] as $setting => $default) {
            $port = $this->config->int($setting, $default);
            if ($port < 1 || $port > 65535) {
                throw new ConfigException("$setting must be a port from 1 to 65535, or empty for $default.");
            }
            $ports[] = $port;
        }
        return $host === null ? null : new ClientServers($host, $ports[0], $ports[1], $this->clientPorts()->davServices(), $this->clientPorts()->servedPort('pop3s'));
    }

    /**
     * What the SMTP page tells a mail program (work item #707): the client host and the listeners and published ports
     * of mk-mail, from the same deployment settings that start and publish them (ClientSetup\ClientPorts).
     */
    public function clientPorts(): ClientPorts
    {
        return ClientPorts::fromSettings(
            $this->mailHost('MAILSERVER_CLIENT_HOST', 'mail.mailkern.example'),
            fn (string $name): string => $this->config->string($name, ''),
        );
    }

    public function mailDirectory(): MailDirectory
    {
        return new MailDirectory($this->db(), $this->clock, $this->quarantineCapDefault());
    }

    /**
     * The platform's quarantine cap per tenant in bytes (#1549), for a tenant without its own: MAILSERVER_QUARANTINE_CAP_BYTES,
     * 1 MiB to 1 TiB, default 1 GiB. A value outside stops the start, like any bad setting.
     */
    public function quarantineCapDefault(): int
    {
        $cap = $this->config->int('MAILSERVER_QUARANTINE_CAP_BYTES', \Mailkern\Tenants\Tenant::QUARANTINE_CAP_DEFAULT);
        if ($cap < \Mailkern\Tenants\Tenant::QUARANTINE_CAP_MIN || $cap > \Mailkern\Tenants\Tenant::QUARANTINE_CAP_MAX) {
            throw new ConfigException('MAILSERVER_QUARANTINE_CAP_BYTES must be a number of bytes from 1048576 (1 MiB) to 1099511627776 (1 TiB), or empty for 1 GiB.');
        }
        return $cap;
    }

    /** The mail server's change feed (#1548): what changed, for mk-mail to drop its cached answers within a poll. */
    public function mailChanges(): \Mailkern\MailServer\MailChanges
    {
        return new \Mailkern\MailServer\MailChanges($this->db(), $this->clock);
    }

    public function mailDomainRepository(): MailDomainRepository
    {
        return new MailDomainRepository($this->db(), $this->clock);
    }

    public function mailDomainService(): MailDomainService
    {
        return new MailDomainService($this->db(), new MailDomainRepository($this->db(), $this->clock), $this->tenantRepository(), $this->audit(), $this->confirmTokens(), $this->dkimKeys(), $this->dnsResolver(), $this->actorReferences(), $this->mailDomainRecords(), $this->domainConnect(), $this->mailStoreErasures());
    }

    /**
     * The erasure of an erased mailbox's or tenant's mail from mk-mail's store (#1546, #1571): written with the hard
     * deletes, sent by mail_store.erase on MAILSERVER_URL; nothing is sent while that is empty.
     */
    public function mailStoreErasures(): \Mailkern\MailServer\MailStoreErasures
    {
        return new \Mailkern\MailServer\MailStoreErasures($this->db(), $this->clock, $this->audit(), $this->mailboxData(), $this->logger());
    }

    /**
     * Connect your DNS (work item #602): Domain Connect's synchronous flow. DOMAIN_CONNECT_PRIVATE_KEY is the signing
     * key, a secret the owner sets (made by bin/domain-connect keygen; never in the repository); empty, the feature is
     * off and the domain page shows only the records to copy. DOMAIN_CONNECT_KEY_ID names the TXT record that publishes
     * its public key under the template's syncPubKeyDomain. A key that is not an RSA key of 2048 bits or more stops the
     * start, like any bad setting, with a message that names the setting and never shows its value.
     */
    public function domainConnect(): DomainConnect
    {
        $key = trim($this->config->string('DOMAIN_CONNECT_PRIVATE_KEY', ''));
        $signer = $key === '' ? null : DomainConnectSigner::fromSetting($key, trim($this->config->string('DOMAIN_CONNECT_KEY_ID', DomainConnectSigner::DEFAULT_KEY_ID)));
        return new DomainConnect(
            $signer,
            DomainConnectTemplate::load(),
            new DomainConnectDiscovery($this->dnsResolver(), $this->ssrfGuard(), $this->domainConnectHttp()),
            $this->mailHost('MAILSERVER_MX_HOST', 'mx.mailkern.example'),
            $this->mailHost('MAILSERVER_CLIENT_HOST', 'mail.mailkern.example'),
            $this->feedbackBaseUrl(),
        );
    }

    /** How Domain Connect discovery reaches DNS providers: curl, except in the test environment, where nothing goes out. */
    public function domainConnectHttp(): DomainConnectHttp
    {
        return $this->domainConnectHttp ??= $this->isTest() ? new NoLiveDomainConnectHttp() : new CurlDomainConnectHttp();
    }

    /** For tests: a fake DNS provider. */
    public function useDomainConnectHttp(DomainConnectHttp $http): void
    {
        $this->domainConnectHttp = $http;
        $this->api = null;
    }

    /**
     * The MX, SPF and DMARC records of the mail domains (M2.7), and the client set-up SRV records (M5.7).
     * MAILSERVER_MX_HOST names the mail server's MX host (like mx.mailkern.example); empty, the domain page shows no MX
     * record. MAILSERVER_CLIENT_HOST names the host clients connect to (like mail.mailkern.example); empty, no SRV
     * records. A name that is not a host name stops the start, like any bad setting.
     */
    public function mailDomainRecords(): MailDomainRecords
    {
        $client = $this->clientServers();
        return new MailDomainRecords(
            $this->db(),
            $this->mailHost('MAILSERVER_MX_HOST', 'mx.mailkern.example'),
            $client?->host,
            $client === null ? [] : ['srv_imaps' => $client->imapsPort, 'srv_submissions' => $client->submissionsPort] + ($client->pop3sPort === null ? [] : ['srv_pop3s' => $client->pop3sPort]),
            // work item #728: the calendar and contacts records, for the services this installation serves
            $this->clientPorts()->davServices(),
            // POP3's SRV record only where autoconfig offers POP3 too
            $client !== null && $client->pop3sPort !== null,
        );
    }

    private function mailHost(string $setting, string $example): ?string
    {
        $host = strtolower(rtrim(trim($this->config->string($setting, '')), '.'));
        if ($host !== '' && !MailDirectory::validDomain($host)) {
            throw new ConfigException("$setting must be a host name of at least two labels, like $example, or empty.");
        }
        return $host === '' ? null : $host;
    }

    /** The mail domains' DKIM keys (M2.2): made, checked, rotated, and handed to mk-mail decrypted. */
    public function dkimKeys(): DkimKeys
    {
        return new DkimKeys($this->db(), $this->encryptor(), $this->clock);
    }

    public function demoSetup(): DemoSetup
    {
        return new DemoSetup($this->db(), $this->tenantService(), $this->mailDomainService(), $this->mailboxService(), new MailboxRepository($this->db(), $this->clock), new MailDomainRepository($this->db(), $this->clock));
    }

    /** The control-plane demo (#1490): Brightlane's fictional data; its DNS checks answer from a DemoZone, never the network. */
    public function controlPlaneDemo(): \Mailkern\MailServer\ControlPlaneDemo
    {
        return new \Mailkern\MailServer\ControlPlaneDemo(
            $this->db(),
            $this->demoSetup(),
            $this->mailboxService(),
            new MailboxRepository($this->db(), $this->clock),
            new MailDomainRepository($this->db(), $this->clock),
            $this->membershipService(),
            new \Mailkern\MailServer\Import\MailboxImportRepository($this->db()),
            $this->audit(),
            function (DnsResolver $dns): MailDomainService {
                $copy = clone $this;
                $copy->dns = $dns;
                return $copy->mailDomainService();
            },
        );
    }

    public function mailboxService(): MailboxService
    {
        return new MailboxService($this->db(), new MailboxRepository($this->db(), $this->clock), new MailDomainRepository($this->db(), $this->clock), $this->tenantRepository(), $this->audit(), $this->confirmTokens(), $this->actorReferences(), $this->sendLimits(), $this->mailTrace(), $this->mailServerExtensions(), $this->mailStoreErasures());
    }

    /** The settings document that follows a mailbox from device to device (#2235). */
    public function mailboxSettingsService(): MailboxSettingsService
    {
        return new MailboxSettingsService($this->db());
    }

    /** Shared mailboxes and their members (M8.2b). */
    public function sharedMailboxService(): SharedMailboxService
    {
        return new SharedMailboxService($this->db(), new SharedMailboxRepository($this->db(), $this->clock), new MailboxRepository($this->db(), $this->clock), new MailDomainRepository($this->db(), $this->clock), $this->tenantRepository(), $this->audit(), $this->confirmTokens(), $this->mailStoreErasures());
    }

    /** The app passwords of mailboxes (M5.2). */
    public function mailboxAppPasswordService(): MailboxAppPasswordService
    {
        return new MailboxAppPasswordService($this->db(), $this->clock, new MailboxRepository($this->db(), $this->clock), $this->tenantRepository(), $this->audit());
    }

    /** Imports of mail into a mailbox from another provider (M8.5). */
    public function mailboxImportService(): MailboxImportService
    {
        return new MailboxImportService($this->db(), $this->clock, new MailboxImportRepository($this->db()), new MailboxRepository($this->db(), $this->clock), $this->tenantRepository(), $this->mailImportSources(), $this->encryptor(), $this->audit(), $this->outboundProbes(), $this->importSettingsService());
    }

    /** The Microsoft 365 app a tenant's imports sign in with, set by its owners (#1095). */
    public function importSettingsService(): ImportSettingsService
    {
        return new ImportSettingsService($this->db(), $this->tenantRepository(), $this->audit(), new Microsoft365AppTest($this->microsoftDeviceCode()), $this->outboundProbes());
    }

    /** A tenant's domain icons from logo.dev (#1425): its opt-in, its sealed logo.dev key and the credit cap, owners only. */
    public function domainIconService(): DomainIconService
    {
        return new DomainIconService($this->db(), $this->clock, $this->tenantRepository(), $this->tenantSecret(), $this->audit(), $this->logoDevAccount(), $this->rateLimiter(), $this->logger(), $this->mailboxData());
    }

    /** logo.dev's account call: live in production, refused in the test environment unless a test puts a fake in place. */
    public function logoDevAccount(): LogoDevAccount
    {
        return $this->logoDevAccount ??= $this->isTest() ? new NoLiveLogoDevAccount() : new CurlLogoDevAccount();
    }

    /** For tests: check logo.dev keys against this (a fake) instead of logo.dev. */
    public function useLogoDevAccount(LogoDevAccount $logoDev): void
    {
        $this->logoDevAccount = $logoDev;
        $this->api = null;
    }

    /** A tenant's AI assist setting (#1465, plan #1433 S1): its sealed OpenRouter key, the model, the cap; owners only. */
    public function tenantAiService(): TenantAiService
    {
        return new TenantAiService($this->db(), $this->clock, $this->tenantRepository(), $this->tenantSecret(), $this->audit(), $this->openRouter(), new OpenRouterModels($this->openRouter(), $this->redisProvider(), $this->logger()), $this->rateLimiter());
    }

    /** AI assist's calls to OpenRouter (#1466, plan #1433 S2): the one service that opens a tenant's OpenRouter key. */
    public function assistService(): AssistService
    {
        return new AssistService($this->db(), $this->clock, $this->tenantSecret(), $this->audit(), $this->openRouter(), new OpenRouterModels($this->openRouter(), $this->redisProvider(), $this->logger()), $this->rateLimiter(), $this->logger(), $this->mailboxAiService());
    }

    /** A mailbox user's own AI assist setting (#1467, plan #1433 S3): the off switch, the statement read, the language. */
    public function mailboxAiService(): MailboxAiService
    {
        return new MailboxAiService($this->db(), $this->tenantRepository(), $this->audit());
    }

    /** OpenRouter's key check and model list: live in production, refused in the test environment unless a test puts a fake in place. */
    public function openRouter(): OpenRouter
    {
        return $this->openRouter ??= $this->isTest() ? new NoLiveOpenRouter() : new CurlOpenRouter();
    }

    /** For tests: ask this (a fake) instead of OpenRouter. */
    public function useOpenRouter(OpenRouter $openRouter): void
    {
        $this->openRouter = $openRouter;
        $this->api = null;
    }

    /** Microsoft's device code endpoint: live in production, refused in the test environment unless a test puts a fake in place. */
    public function microsoftDeviceCode(): MicrosoftDeviceCode
    {
        return $this->microsoftDeviceCode ??= $this->isTest() ? new NoLiveMicrosoftDeviceCode() : new CurlMicrosoftDeviceCode();
    }

    /** For tests: test a Microsoft 365 app against this (a fake) instead of Microsoft. */
    public function useMicrosoftDeviceCode(MicrosoftDeviceCode $microsoft): void
    {
        $this->microsoftDeviceCode = $microsoft;
        $this->api = null;
    }

    /** The one limit and port policy of every call that dials a server an owner typed (#1054). */
    public function outboundProbes(): OutboundProbes
    {
        return new OutboundProbes($this->rateLimiter(), ...$this->outboundProbeLimits);
    }

    /** For tests: other limits a tenant, the installation, a mailbox over JMAP and a mailbox in all (checks an hour). */
    public function useOutboundProbeLimits(int $perTenant, int $perInstallation, int $perMailbox = OutboundProbes::PER_MAILBOX, int $perMailboxInAll = OutboundProbes::PER_MAILBOX_IN_ALL): void
    {
        $this->outboundProbeLimits = [$perTenant, $perInstallation, $perMailbox, $perMailboxInAll];
        $this->api = null;
    }

    /**
     * The import sources this installation has: Microsoft 365 (M8.5 slice I3), whose sign-in mk-mail makes, and any other
     * server over IMAP (slice I5), whose account mk-mail checks, when mk-mail's internal API is set (MAILSERVER_URL and
     * MAILSERVER_SERVICE_TOKEN); none otherwise, and creating an import is then 503 source_unavailable. A mail server
     * without a Microsoft Entra app of its own (MK_MAIL_M365_CLIENT_ID) refuses the Microsoft 365 sign-in of a tenant that
     * has set none either (#1095); IMAP needs no app.
     */
    public function mailImportSources(): MailImportSources
    {
        if ($this->mailImportSources !== null) {
            return $this->mailImportSources;
        }
        $mailServer = $this->mailboxData();
        return $this->mailImportSources = $mailServer === null
            ? new MailImportSources()
            : (new MailImportSources(new MailServerMicrosoft365Source($mailServer, $this->clock)))->withImap(new MailServerImapCheck($mailServer));
    }

    /** For tests: test linked accounts with this check (a fake), or with none (no mail server). */
    public function useLinkedAccountCheck(?LinkedAccountCheck $check): void
    {
        $this->linkedAccountCheck = $check;
        $this->api = null;
    }

    /** For tests: remove the copies of linked accounts with this (a fake), or with none (no mail server). */
    public function useLinkedAccountRemoval(?LinkedAccountRemoval $removal): void
    {
        $this->linkedAccountRemoval = $removal;
        $this->api = null;
    }

    /** The removal of a linked account's copy, by mk-mail when its internal API is set; none otherwise. */
    public function linkedAccountRemoval(): ?LinkedAccountRemoval
    {
        if ($this->linkedAccountRemoval === false) {
            $mailServer = $this->mailboxData();
            $this->linkedAccountRemoval = $mailServer === null ? null : new MailServerLinkedAccountRemoval($mailServer);
        }
        return $this->linkedAccountRemoval;
    }

    /** For tests: how far linked accounts have got, by this (a fake), or by none. */
    public function useLinkedAccountProgress(?LinkedAccountProgress $progress): void
    {
        $this->linkedAccountProgress = $progress;
        $this->api = null;
    }

    /** How far each linked account has got (#1155, S4), by mk-mail when its internal API is set; none otherwise. */
    public function linkedAccountProgress(): ?LinkedAccountProgress
    {
        if ($this->linkedAccountProgress === false) {
            $mailServer = $this->mailboxData();
            $this->linkedAccountProgress = $mailServer === null ? null : new MailServerLinkedAccountProgress($mailServer);
        }
        return $this->linkedAccountProgress;
    }

    private function linkedAccountRepository(): LinkedAccountRepository
    {
        return new LinkedAccountRepository($this->db(), $this->clientServers());
    }

    /** The servers of a Mailkern address, from the address alone (#1840). */
    public function linkedServersLookup(): LinkedServersLookup
    {
        return new LinkedServersLookup($this->mailDirectory(), $this->clientServers(), $this->dnsResolver(), $this->ssrfGuard(), $this->domainConnectHttp());
    }

    /** The linked accounts of the mailboxes at other providers (#1031). */
    public function linkedAccountService(): LinkedAccountService
    {
        return new LinkedAccountService($this->db(), $this->clock, $this->linkedAccountRepository(), new MailboxRepository($this->db(), $this->clock), $this->tenantRepository(), $this->linkedAccountCheck(), $this->encryptor(), $this->audit(), $this->outboundProbes(), $this->linkedAccountLimit(), $this->linkedAccountTokens(), $this->linkedAccountRemoval(), $this->linkedServersLookup());
    }

    /** The most linked accounts a mailbox may have, and how many the mail server syncs (#2240). */
    public function linkedAccountLimit(): \Mailkern\MailServer\Linked\LinkedAccountLimit
    {
        return new \Mailkern\MailServer\Linked\LinkedAccountLimit($this->db(), $this->audit(), $this->mailboxData());
    }

    /** The OAuth tokens of the linked accounts that sign in with Google (#1036). */
    public function linkedAccountTokens(): LinkedAccountTokens
    {
        return new LinkedAccountTokens($this->db(), $this->clock, $this->linkedAccountRepository(), $this->encryptor(), $this->audit(), $this->googleOAuthHttp());
    }

    /**
     * Signing a linked Gmail account in with Google, through the person's own OAuth client (#1036). It is offered
     * where Mailkern has an HTTPS address for it: MAILSERVER_OAUTH_BASE_URL when set (#1093), else its own address
     * (PUBLIC_URL, as feedbackBaseUrl). Google's redirect comes back to that address.
     */
    public function linkedAccountOAuth(): LinkedAccountOAuth
    {
        return new LinkedAccountOAuth($this->db(), $this->clock, $this->linkedAccountService(), $this->linkedAccountRepository(), new LinkedAccountSignInRepository($this->db()), $this->linkedAccountTokens(), $this->encryptor(), $this->audit(), $this->oauthBaseUrl() ?? $this->feedbackBaseUrl(), $this->rateLimiter());
    }

    /**
     * MAILSERVER_OAUTH_BASE_URL (#1093), an address for the Google sign-in alone; null when it is empty. A test copy of
     * production sets it and leaves PUBLIC_URL empty, so it offers the sign-in and never subscribes SES feedback.
     */
    private function oauthBaseUrl(): ?string
    {
        $value = trim($this->config->string('MAILSERVER_OAUTH_BASE_URL', ''));
        if ($value === '') {
            return null;
        }
        $url = preg_match('~^https://[a-z0-9.-]+(?::[0-9]{1,5})?$~i', $value) === 1 ? self::httpsBase(strtolower($value)) : null;
        return $url ?? throw new ConfigException('MAILSERVER_OAUTH_BASE_URL must be an https address without a path or a closing slash, such as https://app.mailkern.example, or empty to use PUBLIC_URL.');
    }

    /** Google's token endpoint: live in production, refused in the test environment unless a test puts a fake in place. */
    public function googleOAuthHttp(): GoogleOAuthHttp
    {
        return $this->googleOAuthHttp ??= $this->isTest() ? new NoLiveGoogleOAuthHttp() : new CurlGoogleOAuthHttp();
    }

    /** For tests: talk to this OAuth server (a fake) instead of Google's. */
    public function useGoogleOAuthHttp(GoogleOAuthHttp $http): void
    {
        $this->googleOAuthHttp = $http;
        $this->api = null;
    }

    /**
     * The connection test of a linked account, made by mk-mail when its internal API is set (MAILSERVER_URL and
     * MAILSERVER_SERVICE_TOKEN); none otherwise, and linking an account is then 503 check_unavailable.
     */
    public function linkedAccountCheck(): ?LinkedAccountCheck
    {
        if ($this->linkedAccountCheck === false) {
            $mailServer = $this->mailboxData();
            $this->linkedAccountCheck = $mailServer === null ? null : new MailServerLinkedAccountCheck($mailServer);
        }
        return $this->linkedAccountCheck;
    }

    /** For tests: import through these sources (a fake). */
    public function useMailImportSources(MailImportSources $sources): void
    {
        $this->mailImportSources = $sources;
        $this->api = null;
    }

    /** A mailbox owner's browser sessions for the web client (#687), asked by mk-mail through the internal API. */
    public function mailboxWebSessions(): MailboxWebSessions
    {
        return new MailboxWebSessions($this->db(), $this->clock, $this->mailDirectory(), new MailboxRepository($this->db(), $this->clock), $this->tenantRepository(), $this->mailboxAppPasswordService(), $this->audit());
    }

    /** Per-mailbox send limits and the pause for sending (M2.6). */
    public function sendLimits(): SendLimits
    {
        return new SendLimits($this->db(), $this->lookupHasher(), $this->audit(), $this->clock);
    }

    /**
     * The mail server's internal API (docs/MAILSERVER.md, section 1): only with MAILSERVER_SERVICE_TOKEN set, on
     * MAILSERVER_INTERNAL_PORT (8081). A token that is set but too short stops the start, like any bad setting.
     */
    public function mailboxReports(): MailboxReports
    {
        return new MailboxReports($this->db(), $this->messageRepository(), $this->mailDirectory(), $this->clock);
    }

    /** The tenant's spam policy (M1.11 part 2). */
    public function spamPolicyService(): SpamPolicyService
    {
        return new SpamPolicyService($this->db(), $this->tenantRepository(), $this->audit());
    }

    /** DMARC aggregate reports out (M5.6): through the tenant's own sending, as notices go. */
    public function dmarcReportService(): DmarcReportService
    {
        return new DmarcReportService($this->db(), $this->tenantRepository(), $this->messageService(), $this->dnsResolver(), $this->clock, $this->audit());
    }

    /** The allow and block lists (M1.11 part 3). */
    public function senderRuleService(): SenderRuleService
    {
        return new SenderRuleService($this->db(), $this->clock, new MailboxRepository($this->db(), $this->clock), $this->tenantRepository(), $this->audit());
    }

    /** The tenant's quarantine (M1.11 part 3): the list here, the messages in mk-mail's store. */
    public function quarantineService(): QuarantineService
    {
        return new QuarantineService($this->db(), $this->tenantRepository(), $this->mailTrace(), $this->senderRuleService(), $this->audit(), $this->heldMail(), $this->quarantineCapDefault());
    }

    /**
     * The quarantine digest (M6.4): put into each mailbox's Inbox by mk-mail, never sent out; its link to the
     * Quarantine screen uses the HTTPS address Mailkern is reached at, when one is known.
     */
    public function inboundReportService(): InboundReportService
    {
        return new InboundReportService($this->db(), $this->tenantRepository(), $this->clock);
    }

    public function quarantineDigestService(): QuarantineDigestService
    {
        return new QuarantineDigestService($this->db(), $this->tenantRepository(), $this->mailTrace(), $this->clock, $this->audit(), $this->heldMail(), $this->feedbackBaseUrl());
    }

    /**
     * mk-mail's internal API for held messages: at MAILSERVER_URL (such as http://mk-mail:8025) with
     * MAILSERVER_SERVICE_TOKEN; null while either is not set, and the quarantine's release and delete then answer 503.
     */
    public function heldMail(): ?HeldMail
    {
        if ($this->heldMail !== null) {
            return $this->heldMail;
        }
        $url = $this->config->string('MAILSERVER_URL', '');
        $token = $this->config->string('MAILSERVER_SERVICE_TOKEN', '');
        return $url === '' || $token === '' ? null : $this->heldMail = new CurlHeldMail(rtrim($url, '/'), $token);
    }

    /** For tests: reach mk-mail's internal API through this one (a fake, or a live mk-mail). */
    public function useHeldMail(HeldMail $mail): void
    {
        $this->heldMail = $mail;
        $this->api = null;
    }

    /**
     * mk-mail's /healthz, for the virus scanner's state (docs/VIRUS-SCANNING.md, slice V5): at MAILSERVER_URL, which
     * needs no token; null while it is not set, and the scanner's state is then unknown.
     */
    public function mailServerHealth(): ?\Mailkern\MailServer\MailServerHealth
    {
        if ($this->mailServerHealth !== null) {
            return $this->mailServerHealth;
        }
        $url = $this->config->string('MAILSERVER_URL', '');
        return $url === '' ? null : $this->mailServerHealth = new \Mailkern\MailServer\CurlMailServerHealth(rtrim($url, '/'));
    }

    /** For tests: read mk-mail's health through this one. */
    public function useMailServerHealth(\Mailkern\MailServer\MailServerHealth $health): void
    {
        $this->mailServerHealth = $health;
        $this->api = null;
    }

    public function virusScannerService(): \Mailkern\MailServer\VirusScannerService
    {
        return new \Mailkern\MailServer\VirusScannerService($this->tenantRepository(), $this->mailServerHealth());
    }

    public function forwardDomainService(): \Mailkern\MailServer\ForwardDomainService
    {
        return new \Mailkern\MailServer\ForwardDomainService($this->db(), $this->clock, $this->audit());
    }

    public function backupStatusService(): \Mailkern\MailServer\BackupStatusService
    {
        return new \Mailkern\MailServer\BackupStatusService($this->db(), $this->clock, $this->mailServerHealth());
    }

    /**
     * mk-mail's internal API for the mailboxes' calendars and contacts (M7.7): the same MAILSERVER_URL and
     * MAILSERVER_SERVICE_TOKEN as heldMail; null while either is not set, and the calendar and contact calls then
     * answer 503.
     */
    /** What the mailboxes hold, from mk-mail (#945): no figures while mailboxData is not set. */
    public function mailboxUsage(): \Mailkern\MailServer\MailboxUsage
    {
        return new \Mailkern\MailServer\MailboxUsage($this->db(), $this->mailboxData());
    }

    /** #1550 S6: the tenant's default quota applied to its mailboxes without one, with its preview. */
    public function defaultQuotaApply(): \Mailkern\MailServer\DefaultQuotaApply
    {
        return new \Mailkern\MailServer\DefaultQuotaApply($this->db(), $this->tenantRepository(), $this->audit(), $this->mailboxUsage());
    }

    /** #1550: what a tenant holds over all its mailboxes, against its storage cap (mk-mail's tenant counter). */
    public function tenantStorage(): \Mailkern\MailServer\TenantStorage
    {
        return new \Mailkern\MailServer\TenantStorage($this->db(), $this->mailboxData());
    }

    /** #1550 S4: the scheduled mail_storage.check, the notices at 90 % and 100 % of a tenant's storage cap. */
    public function mailStorageCheck(): \Mailkern\MailServer\MailStorageCheck
    {
        return new \Mailkern\MailServer\MailStorageCheck($this->db(), $this->tenantRepository(), $this->tenantStorage(), $this->noticeService());
    }

    public function mailboxData(): ?MailboxData
    {
        if ($this->mailboxData !== null) {
            return $this->mailboxData;
        }
        $url = $this->config->string('MAILSERVER_URL', '');
        $token = $this->config->string('MAILSERVER_SERVICE_TOKEN', '');
        return $url === '' || $token === '' ? null : $this->mailboxData = new CurlMailboxData(rtrim($url, '/'), $token);
    }

    /** For tests: reach mk-mail's calendars and contacts through this one (a fake, or a live mk-mail). */
    public function useMailboxData(MailboxData $data): void
    {
        $this->mailboxData = $data;
        $this->api = null;
    }

    /**
     * The mail server's extensions (#1427 S4): read from mk-mail's GET /internal/v1/extensions with the same
     * MAILSERVER_URL and MAILSERVER_SERVICE_TOKEN as mailboxData, kept in Redis. Without a live mk-mail (no URL, or a
     * fake in the tests) it is the extensions this repository's image is built with.
     */
    public function mailServerExtensions(): \Mailkern\MailServer\Extensions\MailServerExtensions
    {
        if ($this->mailServerExtensions !== null) {
            return $this->mailServerExtensions;
        }
        $source = null;
        if ($this->mailboxData() instanceof CurlMailboxData) {
            $source = new \Mailkern\MailServer\Extensions\CurlExtensionSource(rtrim($this->config->string('MAILSERVER_URL', ''), '/'), $this->config->string('MAILSERVER_SERVICE_TOKEN', ''));
        }
        return $this->mailServerExtensions = new \Mailkern\MailServer\Extensions\MailServerExtensions($source, $source === null ? null : $this->redisProvider(), $this->clock);
    }

    /** The set-up calls of the mail server's extensions (#1491): Autodiscover answers and profile payloads. */
    public function extensionCalls(): \Mailkern\MailServer\Extensions\ExtensionCalls
    {
        return new \Mailkern\MailServer\Extensions\ExtensionCalls($this->mailboxData(), $this->db());
    }

    /** For tests: the mail server's extensions as this one says them (a fake source, or none). */
    public function useMailServerExtensions(\Mailkern\MailServer\Extensions\MailServerExtensions $extensions): void
    {
        $this->mailServerExtensions = $extensions;
        $this->api = null;
    }

    public function calendarService(): CalendarService
    {
        return new CalendarService(new MailboxDataAccess($this->db(), $this->tenantRepository(), $this->mailboxData()), $this->audit(), $this->clock);
    }

    public function calendarCopyRuleService(): \Mailkern\MailServer\CalendarCopyRuleService
    {
        return new \Mailkern\MailServer\CalendarCopyRuleService($this->db(), new MailboxDataAccess($this->db(), $this->tenantRepository(), $this->mailboxData()), $this->audit(), $this->clock);
    }

    public function contactService(): ContactService
    {
        return new ContactService(new MailboxDataAccess($this->db(), $this->tenantRepository(), $this->mailboxData()));
    }

    /** The import of a calendar or contacts file into a mailbox (M8.6, #471), stored by mk-mail. */
    public function pimImportService(): PimImportService
    {
        return new PimImportService(new MailboxDataAccess($this->db(), $this->tenantRepository(), $this->mailboxData()), $this->audit());
    }

    public function todoService(): TodoService
    {
        return new TodoService(new MailboxDataAccess($this->db(), $this->tenantRepository(), $this->mailboxData()), $this->audit());
    }

    /**
     * mk-mail's eDiscovery calls (M8.4, #469), on the same MAILSERVER_URL and MAILSERVER_SERVICE_TOKEN; null while
     * either is not set, and a search or export then answers 503.
     */
    public function mailDiscovery(): ?MailDiscovery
    {
        if ($this->mailDiscovery !== null) {
            return $this->mailDiscovery;
        }
        $url = $this->config->string('MAILSERVER_URL', '');
        $token = $this->config->string('MAILSERVER_SERVICE_TOKEN', '');
        return $url === '' || $token === '' ? null : $this->mailDiscovery = new CurlMailDiscovery(rtrim($url, '/'), $token);
    }

    /** For tests: reach mk-mail's eDiscovery through this one (a fake, or a live mk-mail). */
    public function useMailDiscovery(MailDiscovery $discovery): void
    {
        $this->mailDiscovery = $discovery;
        $this->api = null;
    }

    /** eDiscovery across a tenant (M8.4, #469): search and export, owners only (discovery:read), audited. */
    public function discoveryService(): DiscoveryService
    {
        return new DiscoveryService($this->db(), $this->tenantRepository(), $this->audit(), $this->mailDiscovery());
    }

    public function noteService(): NoteService
    {
        return new NoteService(new MailboxDataAccess($this->db(), $this->tenantRepository(), $this->mailboxData()));
    }

    /** A mailbox's devices of the mail server's extensions that keep a device list (#782, #1491). */
    public function extensionDeviceService(): ExtensionDeviceService
    {
        return new ExtensionDeviceService(new MailboxDataAccess($this->db(), $this->tenantRepository(), $this->mailboxData()), $this->audit(), $this->mailServerExtensions());
    }

    /** The mail trace (M1.13): ingestion from mk-mail and the tenant's reading. */
    public function mailTrace(): MailTrace
    {
        // #1549: a batch that brought a tenant new held copies queues that tenant's quarantine trim (one queued at a time)
        $trim = function (array $tenantIds): void {
            foreach ($tenantIds as $id) {
                $this->queue()->enqueue(QuarantineService::TRIM_JOB, ['tenant_id' => $id], ['tenant_id' => $id, 'unique_key' => QuarantineService::TRIM_JOB . ':' . $id, 'max_attempts' => 1]);
            }
        };
        return new MailTrace($this->db(), $this->mailDirectory(), $this->lookupHasher(), $this->encryptor(), $this->clock, $this->usageRecorder(), $trim);
    }

    public function internalApi(): ?InternalApi
    {
        $token = $this->config->string('MAILSERVER_SERVICE_TOKEN', '');
        if ($token === '') {
            return null;
        }
        return new InternalApi(
            new OpenApi($this->root . '/openapi/internal.yaml'),
            $this->mailDirectory(),
            $this->dkimKeys(),
            $this->messageService(),
            $this->mailboxReports(),
            $this->sendLimits(),
            $this->mailTrace(),
            $this->apiKeyAuthenticator(),
            $this->smtpService(),
            $this->db(),
            $this->inboundReportService(),
            $this->mailboxWebSessions(),
            $this->mailboxImportService(),
            $this->linkedAccountCheck() === null ? null : new LinkedAccountJmap($this->linkedAccountService(), $this->linkedAccountOAuth(), $this->linkedAccountProgress()),
            $token,
            $this->config->int('MAILSERVER_INTERNAL_PORT', InternalApi::DEFAULT_PORT),
            new LinkedAccountPull($this->db(), $this->linkedAccountRepository(), $this->linkedAccountService(), $this->audit(), $this->linkedAccountTokens(), $this->logger(), $this->rateLimiter(), $this->clock, $this->clientServers()),
            $this->domainIconService(),
            new AiJmap($this->db(), $this->assistService(), $this->mailboxAiService()),
            $this->mailChanges(),
            new \Mailkern\MailServer\CalendarCopyRuleJmap($this->calendarCopyRuleService()),
            new MailboxSettingsJmap($this->mailboxSettingsService()),
        );
    }

    public function secrets(): Secrets
    {
        return $this->secrets ??= Secrets::fromConfig($this->config);
    }

    public function audit(): AuditLog
    {
        return new AuditLog($this->db(), $this->clock, new \Mailkern\MailServer\MailChangeRecorder($this->db(), $this->mailChanges()));
    }

    public function confirmTokens(): ConfirmTokens
    {
        return new ConfirmTokens($this->secrets(), $this->redisProvider(), $this->clock);
    }

    public function tenantRepository(): TenantRepository
    {
        return new TenantRepository($this->db(), $this->clock);
    }

    public function userRepository(): UserRepository
    {
        return new UserRepository($this->db(), $this->clock);
    }

    public function sessionRepository(): SessionRepository
    {
        return new SessionRepository($this->db(), $this->clock);
    }

    public function apiKeyRepository(): ApiKeyRepository
    {
        return new ApiKeyRepository($this->db(), $this->clock);
    }

    public function actorReferences(): ActorReferences
    {
        return new ActorReferences([$this->tenantRepository(), $this->userRepository(), $this->apiKeyRepository(), $this->membershipRepository(), $this->sesConnectionRepository(), $this->domainRepository(), $this->suppressionRepository(), $this->messageRepository(), $this->webhookEndpointRepository()], $this->audit());
    }

    private function isTest(): bool
    {
        return $this->config->string('APP_ENV', 'production') === 'test';
    }

    /**
     * How webhooks reach their endpoints: PHP's curl extension, except in the test environment (APP_ENV=test),
     * where only this machine can be reached (a test's own receiver) unless a test put a fake in its place.
     */
    public function webhookHttp(): WebhookHttp
    {
        return $this->webhookHttp ??= $this->isTest() ? new LocalOnlyWebhookHttp() : new CurlWebhookHttp();
    }

    /** For tests and the browser proof: answer webhook posts from a fake. */
    public function useWebhookHttp(WebhookHttp $http): void
    {
        $this->webhookHttp = $http;
        $this->api = null;
    }

    /**
     * The SSRF guard of webhook URLs. In the test environment it accepts this machine over http, where the tests
     * run their receiver; everywhere else only https to public addresses.
     */
    public function ssrfGuard(): SsrfGuard
    {
        return new SsrfGuard($this->dnsResolver(), $this->webhookHttp(), allowLoopback: $this->isTest(), allowHttp: $this->isTest());
    }

    public function outbox(): Outbox
    {
        return new Outbox($this->db(), $this->clock);
    }

    /** The outbox's subscribers: the tenants' webhook endpoints. */
    public function outboxDispatcher(): OutboxDispatcher
    {
        $dispatcher = new OutboxDispatcher($this->outbox(), $this->logger());
        $dispatcher->subscribe(new WebhookOutboxSubscriber($this->webhookService(), $this->messageRepository(), $this->tenantRepository(), $this->clock));
        $dispatcher->subscribe($this->mailboxReports());
        return $dispatcher;
    }

    public function webhookEndpointRepository(): WebhookEndpointRepository
    {
        return new WebhookEndpointRepository($this->db(), $this->clock);
    }

    public function webhookDeliveryRepository(): WebhookDeliveryRepository
    {
        return new WebhookDeliveryRepository($this->db(), $this->clock, $this->encryptor());
    }

    public function webhookService(): WebhookService
    {
        return new WebhookService($this->db(), $this->clock, $this->webhookEndpointRepository(), $this->webhookDeliveryRepository(), $this->tenantRepository(), $this->audit(), $this->confirmTokens(), $this->encryptor(), $this->queue(), $this->ssrfGuard(), $this->noticeService());
    }

    public function messageRepository(): MessageRepository
    {
        return new MessageRepository($this->db(), $this->clock, $this->encryptor());
    }

    public function usageRecorder(): UsageRecorder
    {
        return new UsageRecorder($this->db());
    }

    /** Token buckets for the send rates, in Redis. */
    public function rateLimiter(): RateLimiter
    {
        return new RateLimiter(fn (): \Redis => $this->redis(), clock: $this->clock);
    }

    public function dispatcher(): Dispatcher
    {
        return new Dispatcher(
            $this->db(),
            $this->clock,
            $this->messageRepository(),
            $this->tenantRepository(),
            $this->domainRepository(),
            $this->sesConnectionRepository(),
            $this->sesProvider(),
            $this->suppressionList(),
            $this->rateLimiter(),
            $this->usageRecorder(),
            $this->queue(),
            $this->logger(),
        );
    }

    public function messageService(): MessageService
    {
        return new MessageService(
            $this->db(),
            $this->clock,
            $this->messageRepository(),
            $this->tenantRepository(),
            $this->domainRepository(),
            $this->apiKeyRepository(),
            $this->suppressionList(),
            $this->lookupHasher(),
            new MimeBuilder(),
            $this->dispatcher(),
            $this->audit(),
            $this->confirmTokens(),
            $this->usageRecorder(),
        );
    }

    /** SMTP intake (slice 11): the key logins and submissions, for the mail server (M2.8) and smtp.auth and smtp.submit. */
    public function smtpService(): SmtpService
    {
        return new SmtpService($this->messageService(), $this->apiKeyRepository(), $this->domainRepository());
    }

    /** Keyed hashes of e-mail addresses, for exact lookups over encrypted columns; key derived from APP_KEY. */
    public function lookupHasher(): LookupHasher
    {
        return new LookupHasher($this->secrets()->key('lookup'));
    }

    public function suppressionRepository(): SuppressionRepository
    {
        return new SuppressionRepository($this->db(), $this->clock, $this->encryptor());
    }

    /** The suppression list the sending path (slice 7) and feedback (slice 8) use. */
    public function suppressionList(): SuppressionList
    {
        return new DatabaseSuppressionList($this->db(), $this->suppressionRepository(), $this->lookupHasher(), $this->audit());
    }

    public function suppressionService(): SuppressionService
    {
        return new SuppressionService($this->db(), $this->suppressionRepository(), $this->tenantRepository(), $this->audit(), $this->confirmTokens(), $this->lookupHasher());
    }

    /** Encryption of stored secrets, under a master key derived from APP_KEY (never stored). */
    public function encryptor(): Encryptor
    {
        return new Encryptor($this->secrets()->key('encryption'));
    }

    /** A tenant's own keys of other services, sealed per area, tenant and purpose (#1465): logo.dev's and OpenRouter's. */
    public function tenantSecret(): TenantSecret
    {
        return new TenantSecret($this->encryptor());
    }

    /**
     * How Mailkern reaches AWS: the AWS SDK, except in the test environment (APP_ENV=test), where every
     * call fails as unreachable unless a test put a recorded client in its place (useSesApis).
     */
    public function sesApis(): SesApiFactory
    {
        return $this->sesApis ??= $this->config->string('APP_ENV', 'production') === 'test' ? new NoLiveCallsSesApiFactory() : new AwsSesApiFactory();
    }

    /** For tests and the browser proof: answer AWS calls from a fake. */
    public function useSesApis(SesApiFactory $apis): void
    {
        $this->sesApis = $apis;
        $this->api = null;
    }

    public function sesClientFactory(): SesClientFactory
    {
        return new SesClientFactory($this->encryptor(), $this->sesApis());
    }

    public function sesProvider(): SesProvider
    {
        return new SesProvider($this->sesClientFactory());
    }

    public function sesConnectionRepository(): SesConnectionRepository
    {
        return new SesConnectionRepository($this->db(), $this->clock);
    }

    public function sesConnectionService(): SesConnectionService
    {
        return new SesConnectionService($this->db(), $this->sesConnectionRepository(), $this->tenantRepository(), $this->audit(), $this->confirmTokens(), $this->sesClientFactory(), $this->sesProvider(), $this->domainRepository(), $this->feedbackBaseUrl());
    }

    /**
     * The HTTPS address Mailkern is reached at, which SNS posts feedback to (slice 8): PUBLIC_URL when set,
     * else the address Coolify gives the web service (SERVICE_URL_WEB, or SERVICE_FQDN_WEB_8080 /
     * SERVICE_FQDN_WEB, which it sets on the web container). Null when none is known or it is not HTTPS: SNS
     * delivers only to HTTPS, and a connection then waits to be subscribed by a check that runs where the
     * address is known (Check now, in the web container).
     */
    public function feedbackBaseUrl(): ?string
    {
        if ($this->feedbackBaseUrl !== false) {
            return $this->feedbackBaseUrl;
        }
        foreach (['PUBLIC_URL', 'SERVICE_URL_WEB', 'SERVICE_FQDN_WEB_8080', 'SERVICE_FQDN_WEB'] as $name) {
            $url = self::httpsBase($this->config->string($name, ''));
            if ($url !== null) {
                return $this->feedbackBaseUrl = $url;
            }
        }
        return $this->feedbackBaseUrl = null;
    }

    /** For tests and the browser proof: the address SNS would post to. */
    public function useFeedbackBaseUrl(?string $url): void
    {
        $this->feedbackBaseUrl = $url === null ? null : self::httpsBase($url);
        $this->api = null;
    }

    /** "https://host" from a URL or a bare host name (Coolify sets either, depending on its version), or null. */
    public static function httpsBase(string $value): ?string
    {
        $value = trim(explode(',', $value)[0]);
        if ($value === '') {
            return null;
        }
        if (!str_contains($value, '://')) {
            $value = 'https://' . $value;
        }
        $parts = parse_url($value);
        if (!is_array($parts) || ($parts['scheme'] ?? '') !== 'https' || !isset($parts['host']) || isset($parts['user']) || preg_match('/^[a-z0-9.-]+$/i', $parts['host']) !== 1) {
            return null;
        }
        return 'https://' . strtolower($parts['host']) . (isset($parts['port']) && $parts['port'] !== 443 ? ':' . $parts['port'] : '');
    }

    /** How Mailkern reaches Amazon SNS's certificates and subscription confirmations; never in the test environment. */
    public function snsHttp(): SnsHttp
    {
        return $this->snsHttp ??= $this->config->string('APP_ENV', 'production') === 'test' ? new NoLiveCallsSnsHttp() : new StreamSnsHttp($this->redisProvider());
    }

    /** For tests and the browser proof: answer SNS's certificate and confirmation calls from a fake. */
    public function useSnsHttp(SnsHttp $http): void
    {
        $this->snsHttp = $http;
        $this->api = null;
    }

    public function rawEventRepository(): RawEventRepository
    {
        return new RawEventRepository($this->db(), $this->clock, $this->encryptor());
    }

    public function anomalyGuard(): AnomalyGuard
    {
        return new AnomalyGuard($this->db(), $this->clock, $this->audit());
    }

    public function feedbackProcessor(): FeedbackProcessor
    {
        return new FeedbackProcessor($this->db(), $this->messageRepository(), $this->suppressionList(), $this->usageRecorder(), $this->anomalyGuard(), $this->softBounceRule());
    }

    public function softBounceRule(): SoftBounceRule
    {
        return new SoftBounceRule($this->db(), $this->tenantRepository(), $this->messageRepository(), $this->suppressionList());
    }

    public function snsIngestService(): SnsIngestService
    {
        return new SnsIngestService($this->db(), new SnsVerifier($this->snsHttp()), $this->snsHttp(), new SesEventNormalizer(), $this->feedbackProcessor(), $this->rawEventRepository(), $this->audit(), $this->logger());
    }

    /**
     * How Mailkern looks up DNS records: PHP's resolver, except in the test environment (APP_ENV=test),
     * where every lookup fails unless a test put a fake in its place (useDnsResolver).
     */
    public function dnsResolver(): DnsResolver
    {
        return $this->dns ??= $this->config->string('APP_ENV', 'production') === 'test' ? new NoLiveDnsResolver() : new DnsGetRecordResolver();
    }

    /** For tests and the browser proof: answer DNS lookups from a fake. */
    public function useDnsResolver(DnsResolver $dns): void
    {
        $this->dns = $dns;
        $this->api = null;
    }

    public function domainRepository(): DomainRepository
    {
        return new DomainRepository($this->db(), $this->clock);
    }

    public function dnsRecordRepository(): DnsRecordRepository
    {
        return new DnsRecordRepository($this->db(), $this->clock);
    }

    public function domainService(): DomainService
    {
        return new DomainService($this->db(), $this->domainRepository(), $this->dnsRecordRepository(), $this->sesConnectionRepository(), $this->tenantRepository(), $this->audit(), $this->confirmTokens(), $this->sesProvider(), $this->dnsResolver());
    }

    public function membershipRepository(): MembershipRepository
    {
        return new MembershipRepository($this->db(), $this->clock);
    }

    public function membershipService(): MembershipService
    {
        return new MembershipService($this->db(), $this->membershipRepository(), $this->tenantRepository(), $this->userRepository(), $this->audit(), $this->confirmTokens());
    }

    public function tenantService(): TenantService
    {
        return new TenantService($this->db(), $this->tenantRepository(), $this->audit(), $this->confirmTokens(), $this->domainIconService(), $this->mailStoreErasures());
    }

    public function userService(): UserService
    {
        return new UserService($this->db(), $this->userRepository(), $this->sessionRepository(), $this->audit(), $this->confirmTokens(), $this->actorReferences(), $this->membershipRepository(), $this->viewAsRepository(), $this->viewAs());
    }

    /** A person's profile picture (work item #737). */
    public function userPictureService(): \Mailkern\Users\UserPictureService
    {
        return new \Mailkern\Users\UserPictureService($this->db(), new \Mailkern\Users\UserPictureRepository($this->db()), $this->audit());
    }

    public function apiKeyService(): ApiKeyService
    {
        return new ApiKeyService($this->db(), $this->apiKeyRepository(), $this->tenantRepository(), $this->audit(), $this->confirmTokens(), $this->actorReferences(), $this->secrets(), $this->clock, $this->domainRepository());
    }

    public function apiKeyAuthenticator(): ApiKeyAuthenticator
    {
        return new ApiKeyAuthenticator($this->apiKeyRepository(), $this->secrets(), $this->clock, $this->tenantRepository());
    }

    public function sessionAuth(): SessionAuth
    {
        return new SessionAuth($this->userRepository(), $this->sessionRepository(), $this->audit(), $this->secrets(), $this->redisProvider(), $this->clock, $this->membershipRepository(), $this->viewAsRepository());
    }

    public function viewAsRepository(): ViewAsRepository
    {
        return new ViewAsRepository($this->db(), $this->clock);
    }

    public function viewAs(): ViewAs
    {
        return new ViewAs($this->db(), $this->viewAsRepository(), $this->userRepository(), $this->sessionRepository(), $this->sessionAuth(), $this->audit(), $this->secrets(), $this->clock);
    }

    public function openApi(): OpenApi
    {
        return $this->openApi ??= new OpenApi($this->root . '/openapi/mailkern.yaml');
    }

    public function api(): Api
    {
        return $this->api ??= new Api($this->openApi(), new SchemaValidator(), array_merge(
            (new MeController($this->userService(), $this->tenantRepository(), $this->apiKeyRepository(), $this->membershipRepository(), $this->viewAs(), $this->userPictureService()))->handlers(),
            (new UserController($this->userService(), $this->viewAs()))->handlers(),
            (new TenantController($this->tenantService()))->handlers(),
            (new ChildTenantController($this->tenantService()))->handlers(),
            (new ApiKeyController($this->apiKeyService()))->handlers(),
            (new MembershipController($this->membershipService()))->handlers(),
            (new SesConnectionController($this->sesConnectionService()))->handlers(),
            (new DomainController($this->domainService()))->handlers(),
            (new MailDomainController($this->mailDomainService()))->handlers(),
            (new MailboxController($this->mailboxService(), $this->mailboxUsage(), $this->defaultQuotaApply()))->handlers(),
            (new MailboxAppPasswordController($this->mailboxAppPasswordService()))->handlers(),
            (new MailboxDeviceController($this->mailboxWebSessions()))->handlers(),
            (new MailboxImportController($this->mailboxImportService()))->handlers(),
            (new ImportSettingsController($this->importSettingsService()))->handlers(),
            (new DomainIconController($this->domainIconService(), $this->clock))->handlers(),
            (new TenantAiController($this->tenantAiService(), $this->clock))->handlers(),
            (new AssistController($this->assistService()))->handlers(),
            (new MailboxAiController($this->mailboxAiService()))->handlers(),
            (new LinkedAccountController($this->linkedAccountService()))->handlers(),
            (new \Mailkern\Api\MailServer\LinkedAccountLimitController($this->linkedAccountLimit()))->handlers(),
            (new SharedMailboxController($this->sharedMailboxService()))->handlers(),
            (new MailboxSetupController($this->setupProfiles(), $this->clientPorts()))->handlers(),
            (new MailTraceController($this->mailTrace(), $this->tenantRepository(), new \Mailkern\MailServer\MailTraceStatusService($this->mailServerHealth())))->handlers(),
            (new SpamPolicyController($this->spamPolicyService()))->handlers(),
            (new \Mailkern\Api\MailServer\VirusScannerController($this->virusScannerService()))->handlers(),
            (new \Mailkern\Api\MailServer\BackupStatusController($this->backupStatusService()))->handlers(),
            (new \Mailkern\Api\MailServer\ForwardDomainController($this->forwardDomainService()))->handlers(),
            (new \Mailkern\Api\MailServer\MailStoreErasureController($this->mailStoreErasures()))->handlers(),
            (new SenderRuleController($this->senderRuleService()))->handlers(),
            (new QuarantineController($this->quarantineService()))->handlers(),
            (new QuarantineDigestController($this->quarantineDigestService()))->handlers(),
            (new CalendarController($this->calendarService(), $this->contactService(), $this->pimImportService()))->handlers(),
            (new \Mailkern\Api\MailServer\CalendarCopyRuleController($this->calendarCopyRuleService()))->handlers(),
            (new NoteController($this->noteService()))->handlers(),
            (new DiscoveryController($this->discoveryService()))->handlers(),
            (new TodoController($this->todoService()))->handlers(),
            (new ExtensionDeviceController($this->extensionDeviceService()))->handlers(),
            (new DmarcReportController($this->dmarcReportService()))->handlers(),
            (new InboundReportController($this->inboundReportService()))->handlers(),
            (new SuppressionController($this->suppressionService()))->handlers(),
            (new MessageController($this->messageService()))->handlers(),
            (new AuditController($this->audit(), $this->tenantRepository()))->handlers(),
            (new RawEventController($this->rawEventRepository(), $this->snsIngestService(), $this->tenantRepository(), $this->sesConnectionRepository()))->handlers(),
            (new WebhookController($this->webhookService()))->handlers(),
            (new UsageController($this->usageService()))->handlers(),
            (new NoticeController($this->noticeService()))->handlers(),
            (new SmtpController($this->smtpService()))->handlers(),
        ), $this->logger(), $this->usageRecorder());
    }

    public function usageService(): UsageService
    {
        return new UsageService($this->db(), $this->tenantRepository(), $this->clock, $this->tenantStorage());
    }

    public function mcpServer(): Server
    {
        return new Server(new ToolCatalog($this->api()));
    }

    public function view(): View
    {
        $cache = $this->config->string('APP_ENV', 'production') === 'production' ? sys_get_temp_dir() . '/mailkern-twig' : null;
        return new View($this->root . '/templates', $cache, array_map(static fn (array $p): string => $p['label'], $this->mailServerExtensions()->protocols()));
    }

    public function pages(): Pages
    {
        return new Pages($this->view(), new Flash($this->redisProvider()), new RecentTenants($this->redisProvider()));
    }

    /** Redis on first use, so wiring the web kernel works while Redis is down. */
    public function redisProvider(): RedisProvider
    {
        return $this->redisProvider ??= new RedisProvider(fn (): \Redis => $this->redis());
    }

    public function queue(): JobQueue
    {
        return $this->queue ??= new JobQueue($this->db(), $this->optionalRedis(), $this->clock, $this->config->int('WORKER_LEASE_SECONDS', 120));
    }

    public function jobRegistry(): JobRegistry
    {
        $registry = new JobRegistry();
        $registry->register(PruneJobsHandler::TYPE, fn (): PruneJobsHandler => new PruneJobsHandler($this->queue(), $this->db(), $this->clock, $this->config->int('JOBS_RETENTION_DAYS', 14), $this->viewAs(), $this->mailboxWebSessions()));
        $registry->register(RetentionPurgeHandler::TYPE, fn (): RetentionPurgeHandler => new RetentionPurgeHandler($this->retentionPurge()));
        $registry->register(QuarantineService::TRIM_JOB, fn (): \Mailkern\MailServer\QuarantineTrimHandler => new \Mailkern\MailServer\QuarantineTrimHandler($this->quarantineService()));
        $registry->register(Dispatcher::JOB,fn (): DispatchJob => new DispatchJob($this->dispatcher()));
        $registry->register(WebhookService::JOB, fn (): WebhookDeliveryJob => new WebhookDeliveryJob($this->webhookService()));
        $registry->register(NoticeEmailHandler::TYPE, fn (): NoticeEmailHandler => new NoticeEmailHandler($this->db(), $this->noticeRepository(), $this->tenantRepository(), $this->messageService(), $this->audit()));
        return $registry;
    }

    public function noticeRepository(): NoticeRepository
    {
        return new NoticeRepository($this->db(), $this->clock);
    }

    public function noticeService(): NoticeService
    {
        return new NoticeService($this->db(), $this->noticeRepository(), $this->tenantRepository(), $this->audit(), $this->queue());
    }

    /** @param string|non-empty-list<string> $lanes */
    public function worker(string|array $lanes): Worker
    {
        $id = (gethostname() ?: 'worker') . ':' . getmypid();
        return new Worker($this->queue(), $this->jobRegistry(), $this->db(), $this->logger(), Heartbeat::forRole('worker'), $lanes, $id);
    }

    public function scheduler(): Scheduler
    {
        $scheduler = new Scheduler($this->db(), $this->clock, $this->logger(), Heartbeat::forRole('scheduler'));
        $scheduler->add(new RecoverLeasesTask($this->queue()));
        $scheduler->add(new PruneJobsTask($this->queue()));
        $scheduler->add(new ConnectionRefreshTask($this->sesConnectionRepository(), $this->sesConnectionService(), $this->logger()));
        $scheduler->add(new DomainRefreshTask($this->domainRepository(), $this->domainService(), $this->logger()));
        $scheduler->add(new MailDomainRefreshTask($this->mailDomainRepository(), $this->mailDomainService(), $this->logger()));
        $scheduler->add(new DmarcReportTask($this->dmarcReportService(), $this->logger()));
        $scheduler->add(new QuarantineDigestTask($this->quarantineDigestService(), $this->logger()));
        $scheduler->add(new InboundReportPruneTask($this->inboundReportService()));
        $scheduler->add(new MailboxImportSignInTask($this->mailboxImportService()));
        $scheduler->add(new DeliveryReconcileTask($this->dispatcher()));
        $scheduler->add(new OutboxDispatchTask($this->outbox(), $this->outboxDispatcher()));
        $scheduler->add(new WebhookRetryTask($this->webhookService()));
        $scheduler->add(new RetentionPurgeTask($this->queue()));
        $scheduler->add(new TenantAiUsagePruneTask($this->db()));
        $scheduler->add(new \Mailkern\MailServer\MailChangesPruneTask($this->mailChanges()));
        $scheduler->add(new \Mailkern\MailServer\CalendarCopyRuleRunTask($this->calendarCopyRuleService()));
        $scheduler->add(new \Mailkern\MailServer\MailStoreEraseTask($this->mailStoreErasures()));
        $scheduler->add(new \Mailkern\MailServer\MailStorageCheckTask($this->mailStorageCheck())); // #1550 S4
        $scheduler->add(new \Mailkern\Messages\MessageDomainBackfillTask($this->db(), $this->encryptor(), $this->lookupHasher(), $this->logger()));
        return $scheduler;
    }

    public function retentionPurge(): RetentionPurge
    {
        return new RetentionPurge($this->db(), $this->tenantRepository(), $this->audit(), $this->clock, new AppendOnlyPurge($this->db()), $this->quarantineService());
    }
}
