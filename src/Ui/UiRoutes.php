<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\Api;
use Mailkern\Api\ApiResult;
use Mailkern\Auth\SessionAuth;
use Mailkern\Auth\SetPasswordLinks;
use Mailkern\Auth\ViewAs;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Http\Router;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\SystemClock;
use Mailkern\MailServer\ClientSetup\ClientPorts;

/**
 * The admin UI's routes. Every page but sign-in needs a session; every POST needs the session's CSRF
 * token. Pages build a UiContext and call API operations through it. A session on an initial password
 * reaches only "Choose your password" and sign-out until the person has chosen their own.
 */
final class UiRoutes
{
    public const string SIGN_IN_COOKIE = 'mk_signin';
    public const string SET_PASSWORD_COOKIE = 'mk_setpw';
    /** "collapsed" while the person keeps the sidebar folded on a wide screen (work item #740); set by app.js. */
    public const string NAV_COOKIE = 'mk_nav';
    /** Where a session on an initial password is held until the person chooses their own (docs/PLAN.md, R2a). */
    public const string CHOOSE_PASSWORD = '/choose-password';

    public function __construct(
        private readonly SessionAuth $auth,
        private readonly Api $api,
        private readonly View $view,
        private readonly Pages $pages,
        private readonly bool $secureCookies,
        private readonly SetPasswordLinks $links,
        private readonly ViewAs $viewAs,
        /** Whether "Connect your DNS" (Domain Connect, work item #602) is set up. */
        private readonly bool $domainConnect = false,
        /** One-time form tokens (work item #707): a repeated POST of the same form does not act twice. */
        private readonly ?FormOnce $once = null,
        /** What the SMTP page tells a mail program (work item #707); null: nothing is served. */
        private readonly ?ClientPorts $clientPorts = null,
        /** The platform dashboard's "now", for the time since the last feedback event (work item #739). */
        private readonly ?Clock $clock = null,
        /** The platform dashboard's tenant-by-tenant scan, kept for a minute (work item #961); null: read at every load. */
        private readonly ?PlatformScanCache $scans = null,
        /** The mail server's extensions (#1427 S4): the protocols the mailbox form offers; null for the built-in ones. */
        private readonly ?\Mailkern\MailServer\Extensions\MailServerExtensions $extensions = null,
    ) {
    }

    public function register(Router $router): void
    {
        $router->add('GET', '/', fn (Request $r): Response => $this->signedIn($r, [], static fn (Request $r, array $p, UiContext $ctx): Response => Response::redirect(self::home($ctx))));
        $router->add('GET', '/sign-in', fn (Request $r): Response => $this->signInPage($r));
        $router->add('POST', '/sign-in', fn (Request $r): Response => $this->signIn($r));
        // Signing out while viewing as a user is "Return to my account": the operator's own session stays theirs to end.
        $router->add('POST', '/sign-out', fn (Request $r): Response => $this->signedIn($r, [], fn (Request $r, array $p, UiContext $ctx): Response => $ctx->actor->isViewAs() ? $this->returnFromViewAs($r, $ctx) : $this->signOut($r)));

        $router->add('GET', '/set-password/{token}', fn (Request $r, array $params): Response => $this->setPasswordPage($r, $params['token']));
        $router->add('POST', '/set-password/{token}', fn (Request $r, array $params): Response => $this->setPassword($r, $params['token']));
        $router->add('GET', self::CHOOSE_PASSWORD, fn (Request $r): Response => $this->signedIn($r, [], fn (Request $r, array $p, UiContext $ctx): Response => $this->choosePasswordPage($r, $ctx)));
        $router->add('POST', self::CHOOSE_PASSWORD, fn (Request $r): Response => $this->signedIn($r, [], fn (Request $r, array $p, UiContext $ctx): Response => $this->choosePassword($r, $ctx)));

        // View as (work item #334): the operator's form on the Users page, the one-time start URL, and the way back.
        $router->add('POST', '/users/{user}/view-as', fn (Request $r, array $params): Response => $this->signedIn($r, $params, fn (Request $r, array $p, UiContext $ctx): Response => $this->startViewAs($ctx, $p['user'])));
        $router->add('GET', ViewAs::PATH . '{ticket}', fn (Request $r, array $params): Response => $this->signedIn($r, $params, fn (Request $r, array $p, UiContext $ctx): Response => $this->openViewAs($r, $ctx, $p['ticket'])));
        $router->add('POST', ViewAs::PATH . 'return', fn (Request $r): Response => $this->signedIn($r, [], fn (Request $r, array $p, UiContext $ctx): Response => $this->returnFromViewAs($r, $ctx)));

        foreach ([Definitions::tenants(), Definitions::childTenants(), Definitions::users(), Definitions::apiKeys(), Definitions::members(), Definitions::sesConnections(), Definitions::domains(), Definitions::mailDomains(), Definitions::mailboxes($this->extensions?->protocols()), Definitions::sharedMailboxes(), Definitions::suppressions(), Definitions::messages(), Definitions::webhooks()] as $definition) {
            $pages = new ResourcePages($definition, $this->pages);
            foreach ($pages->routes() as [$method, $path, $handler]) {
                $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $pages->$handler(...)));
            }
            if ($definition->operationPrefix === 'members') {
                $memberPages = new MemberPages($pages, $this->pages);
                foreach ($memberPages->routes() as [$method, $path, $handler]) {
                    $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $memberPages->$handler(...)));
                }
            }
            if ($definition->operationPrefix === 'users') {
                $userPages = new UserPages($pages, $this->pages);
                foreach ($userPages->routes() as [$method, $path, $handler]) {
                    $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $userPages->$handler(...)));
                }
            }
            if ($definition->operationPrefix === 'ses_connections') {
                $connectionPages = new SesConnectionPages($pages, $this->pages);
                foreach ($connectionPages->routes() as [$method, $path, $handler]) {
                    $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $connectionPages->$handler(...)));
                }
            }
            if ($definition->operationPrefix === 'domains') {
                $domainPages = new DomainPages($pages, $this->pages);
                foreach ($domainPages->routes() as [$method, $path, $handler]) {
                    $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $domainPages->$handler(...)));
                }
            }
            if ($definition->operationPrefix === 'mailboxes') {
                $mailboxPages = new MailboxPages($pages, $this->pages, $this->extensions);
                foreach ($mailboxPages->routes() as [$method, $path, $handler]) {
                    $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $mailboxPages->$handler(...)));
                }
                $importPages = new MailboxImportPages($pages, $this->pages);
                foreach ($importPages->routes() as [$method, $path, $handler]) {
                    $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $importPages->$handler(...)));
                }
            }
            if ($definition->operationPrefix === 'mail_domains') {
                $mailDomainPages = new MailDomainPages($pages, $this->pages, $this->domainConnect);
                foreach ($mailDomainPages->routes() as [$method, $path, $handler]) {
                    $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $mailDomainPages->$handler(...)));
                }
            }
            if ($definition->operationPrefix === 'suppressions') {
                $suppressionPages = new SuppressionPages($pages, $this->pages);
                foreach ($suppressionPages->routes() as [$method, $path, $handler]) {
                    $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $suppressionPages->$handler(...)));
                }
            }
            if ($definition->operationPrefix === 'webhooks') {
                $webhookPages = new WebhookPages($pages, $this->pages);
                foreach ($webhookPages->routes() as [$method, $path, $handler]) {
                    $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $webhookPages->$handler(...)));
                }
            }
            if ($definition->operationPrefix === 'messages') {
                $messagePages = new MessagePages($pages, $this->pages);
                foreach ($messagePages->routes() as [$method, $path, $handler]) {
                    $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $messagePages->$handler(...)));
                }
            }
        }

        $account = new AccountPages($this->pages);
        $routes = [
            ['GET', '/profile', 'profile'],
            ['POST', '/profile', 'saveProfile'],
            ['POST', '/profile/password', 'savePassword'],
            ['POST', '/profile/theme', 'saveTheme'],
            ['POST', '/profile/picture', 'savePicture'],
            ['POST', '/profile/picture/remove', 'removePicture'],
            ['GET', '/profile/picture/{version}', 'picture'],
            ['GET', '/profile/sessions', 'mySessions'],
            ['GET', '/profile/sessions/{session}/revoke', 'revokeModal'],
            ['POST', '/profile/sessions/{session}/revoke', 'revoke'],
            ['GET', '/users/{user}/sessions', 'userSessions'],
            ['GET', '/users/{user}/sessions/{session}/revoke', 'revokeModal'],
            ['POST', '/users/{user}/sessions/{session}/revoke', 'revoke'],
        ];
        foreach ($routes as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $account->$handler(...)));
        }
        $audit = new AuditPages($this->pages);
        foreach ($audit->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $audit->$handler(...)));
        }
        $usage = new UsagePages($this->pages);
        foreach ($usage->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $usage->$handler(...)));
        }
        $discovery = new DiscoveryPages($this->pages);
        foreach ($discovery->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $discovery->$handler(...)));
        }
        $smtp = new SmtpPages($this->pages, $this->clientPorts ?? ClientPorts::fromSettings(null, static fn (string $name): string => ''));
        foreach ($smtp->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $smtp->$handler(...)));
        }
        $notices = new NoticePages($this->pages);
        foreach ($notices->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $notices->$handler(...)));
        }
        $traces = new MailTracePages($this->pages);
        foreach ($traces->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $traces->$handler(...)));
        }
        $spam = new SpamPages($this->pages);
        foreach ($spam->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $spam->$handler(...)));
        }
        $importSources = new ImportSourcePages($this->pages);
        foreach ($importSources->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $importSources->$handler(...)));
        }
        $domainIcons = new DomainIconPages($this->pages);
        foreach ($domainIcons->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $domainIcons->$handler(...)));
        }
        $tenantAi = new TenantAiPages($this->pages);
        foreach ($tenantAi->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $tenantAi->$handler(...)));
        }
        $quarantine = new QuarantinePages($this->pages);
        foreach ($quarantine->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $quarantine->$handler(...)));
        }
        $calendars = new CalendarPages($this->pages);
        foreach ($calendars->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $calendars->$handler(...)));
        }
        $dashboards = new DashboardPages($this->pages, $this->clock ?? new SystemClock(), $this->scans);
        foreach ($dashboards->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $dashboards->$handler(...)));
        }
        $rawEvents = new RawEventPages($this->pages);
        foreach ($rawEvents->routes() as [$method, $path, $handler]) {
            $router->add($method, $path, fn (Request $r, array $params): Response => $this->signedIn($r, $params, $rawEvents->$handler(...)));
        }
    }

    /**
     * @param array<string, string> $params
     * @param callable(Request, array<string, string>, UiContext): Response $page
     */
    private function signedIn(Request $r, array $params, callable $page): Response
    {
        $token = (string) $r->cookie(SessionAuth::COOKIE);
        $found = $this->auth->resolve($token);
        if ($found === null) {
            // A view-as that ran out (or was ended elsewhere): back to the operator's own session, if it is alive.
            if ((string) $r->cookie(ViewAs::RETURN_COOKIE) !== '') {
                $this->viewAs->endExpired();
                return $this->backToOperator($r, 'Your view as the user has ended.');
            }
            return Response::redirect('/sign-in');
        }
        $csrf = $this->auth->csrfToken($token);
        if (!$r->isSafe() && !$this->auth->csrfValid($token, $r->formString('_csrf'))) {
            return Response::html($this->view->render('error.twig', ['title' => 'Form expired', 'message' => 'This form was open too long or came from another site. Go back, reload the page and try again.', 'user' => null, 'nav' => [], 'flashes' => [], 'csrf' => '', 'request_id' => $r->requestId, 'active_nav' => '']), 403);
        }
        $user = $found['user'];
        // On an initial password, nothing but choosing one's own (and signing out) is reachable. An operator
        // viewing as the user is not held there: the page is shown to them once, as the user would see it.
        if ($user->mustChangePassword && $found['view_as'] === null && $r->path !== self::CHOOSE_PASSWORD && $r->path !== '/sign-out') {
            return Response::redirect(self::CHOOSE_PASSWORD);
        }
        $ctx = new UiContext($this->auth->actorFor($user, $r->ip, $found['view_as']), $user, $found['session'], $csrf, $r->requestId, $this->api, $r->path, $r->cookie(self::NAV_COOKIE) === 'collapsed');
        $once = $r->isSafe() ? '' : $r->formString(FormOnce::FIELD);
        if ($this->once === null || !FormOnce::valid($once)) {
            return $page($r, $params, $ctx);
        }
        $sessionId = $found['session']->id;
        $seen = $this->once->claim($sessionId, $once);
        if ($seen !== null) {
            return $this->repeated($r, $ctx, FormOnce::isPending($seen) ? $this->once->await($sessionId, $once) : $seen);
        }
        try {
            $response = $page($r, $params, $ctx);
        } catch (\Throwable $e) {
            $this->once->release($sessionId, $once);
            throw $e;
        }
        if ($response->status >= 400) {
            $this->once->release($sessionId, $once);
        } else {
            $this->once->done($sessionId, $once, $response->status >= 300 ? (string) ($response->headers['Location'] ?? '') : '');
        }
        return $response;
    }

    /**
     * A POST whose one-time form token was spent already (a double click, a second submit, Back and submit
     * again): nothing is done again. When the first led to a page, the person goes there with a calm note;
     * otherwise (a modal that answered in place, or the first is still running) the note alone.
     */
    private function repeated(Request $r, UiContext $ctx, string $seen): Response
    {
        $location = FormOnce::location($seen);
        $pending = FormOnce::isPending($seen);
        $message = $pending
            ? 'This form is being sent already. Wait a moment, then reload the page to see the result.'
            : 'This form was sent already, so it was not sent again.';
        if ($location !== null) {
            $this->pages->notify($ctx, 'ok', $message);
            return Response::redirect($location);
        }
        if ($r->header('x-mailkern-modal') !== null) {
            return $this->pages->fragment($ctx, 'modals/already_done.twig', ['message' => $message]);
        }
        return $this->pages->page($ctx, 'error.twig', ['title' => $pending ? 'Being sent' : 'Already done', 'message' => $message, 'active_nav' => '']);
    }

    /** The Users page's "View as" (and "Check sign-in"): the API's one-time start URL, opened at once. */
    private function startViewAs(UiContext $ctx, string $userPublicId): Response
    {
        $result = $ctx->call('users.view_as', ['user' => $userPublicId]);
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
            return Response::redirect('/users');
        }
        return Response::redirect((string) $result->body['start_url']);
    }

    /**
     * The start URL, in the operator's browser: the browser becomes the user's, for ViewAs::MINUTES at most,
     * and the operator's own session waits in its own cookie for "Return to my account". The first page is
     * the one the user sees first: "Choose your password" for an account on an initial password.
     */
    private function openViewAs(Request $r, UiContext $ctx, string $ticket): Response
    {
        if ($ctx->actor->isViewAs() || !$ctx->user->operator) {
            return $this->pages->failure($ctx, new ApiResult(404, ['detail' => 'This view-as link does not work: it was used already, ran out or belongs to another session.']));
        }
        try {
            $opened = $this->viewAs->open($ticket, $ctx->user, $ctx->session->id, $r->ip, (string) $r->header('user-agent'));
        } catch (Failure $failure) {
            return $this->pages->failure($ctx, new ApiResult($failure->status === 404 ? 404 : $failure->status, ['detail' => $failure->status === 404 ? 'This view-as link does not work: it was used already, ran out or belongs to another session.' : $failure->detail]));
        }
        $operatorToken = (string) $r->cookie(SessionAuth::COOKIE);
        return Response::redirect($opened['user']->mustChangePassword ? self::CHOOSE_PASSWORD : '/')
            ->withCookie($this->cookie($opened['token'], ViewAs::MINUTES * 60))
            ->withCookie($this->returnCookie($operatorToken, SessionAuth::LIFETIME_DAYS * 86400));
    }

    /** "Return to my account": the view-as ends (an audit event) and the operator's own session comes back. */
    private function returnFromViewAs(Request $r, UiContext $ctx): Response
    {
        if (!$ctx->actor->isViewAs()) {
            return Response::redirect('/');
        }
        if ($ctx->session->viewAsId !== null) {
            $this->viewAs->end($ctx->session->viewAsId, 'returned', $r->ip);
        }
        return $this->backToOperator($r, 'You are back in your own account. Your view as ' . $ctx->user->email . ' has ended.');
    }

    /** The operator's own session from the return cookie, when it is still alive and an operator's; else sign-in. */
    private function backToOperator(Request $r, string $message): Response
    {
        $operatorToken = (string) $r->cookie(ViewAs::RETURN_COOKIE);
        $found = $operatorToken === '' ? null : $this->auth->resolve($operatorToken);
        if ($found === null || !$found['user']->operator || $found['view_as'] !== null) {
            return Response::redirect('/sign-in')->withCookie($this->cookie('', 0))->withCookie($this->returnCookie('', 0));
        }
        $this->pages->notifySession($found['session']->id, 'ok', $message);
        return Response::redirect('/users')
            ->withCookie($this->cookie($operatorToken, SessionAuth::LIFETIME_DAYS * 86400))
            ->withCookie($this->returnCookie('', 0));
    }

    private function returnCookie(string $value, int $maxAge): string
    {
        return ViewAs::RETURN_COOKIE . '=' . $value . '; Path=/; Max-Age=' . $maxAge . '; HttpOnly; SameSite=Lax' . ($this->secureCookies ? '; Secure' : '');
    }

    /**
     * "Choose your password", for a person who signed in with the initial password "Add member" gave them:
     * the set-password page's form, under their session, with the same rules. Anyone else goes home.
     *
     * @param array<string, string> $errors
     */
    private function choosePasswordPage(Request $r, UiContext $ctx, array $errors = [], int $status = 200): Response
    {
        if (!$ctx->user->mustChangePassword) {
            return Response::redirect('/');
        }
        return $this->publicPage($r, 'auth/set_password.twig', [
            'title' => 'Choose your password',
            'invalid' => null,
            'email' => $ctx->user->email,
            'name' => $ctx->user->name,
            'action' => self::CHOOSE_PASSWORD,
            'errors' => $errors,
            'csrf' => $ctx->csrf,
            'intro' => 'You signed in with the initial password you were given. Choose your own now: the initial password stops working once you have.',
            'button' => 'Save my password',
            'signed_in' => true,
            // Viewing as (work item #334): the page as the user will see it, but the password stays theirs to choose.
            'preview' => $ctx->actor->isViewAs(),
            'view_as' => Pages::viewAsBanner($ctx),
        ], $status);
    }

    private function choosePassword(Request $r, UiContext $ctx): Response
    {
        if (!$ctx->user->mustChangePassword) {
            return Response::redirect('/');
        }
        if ($ctx->actor->isViewAs()) {
            return $this->choosePasswordPage($r, $ctx, ['' => 'Only the user can choose their password, not an operator viewing as them.'], 403);
        }
        $result = $ctx->call('me.choose_password', [], [], (object) ['password' => $r->formString('password')]);
        if ($result->ok()) {
            $this->pages->notify($ctx, 'ok', 'Your password is saved. Welcome to Mailkern.');
            return Response::redirect('/');
        }
        $errors = FormInput::errors($result);
        return $this->choosePasswordPage($r, $ctx, $errors === [] ? ['' => (string) ($result->body['detail'] ?? 'That did not work.')] : $errors, $result->status === 422 ? 422 : $result->status);
    }

    /** Where "/" leads: operators to the tenants, members to their first tenant, everyone else to their profile. */
    private static function home(UiContext $ctx): string
    {
        // A dashboard first (work item #719): the platform's for an operator, the first tenant's for a member.
        if ($ctx->user->operator) {
            return '/dashboard';
        }
        $tenants = $ctx->memberTenants();
        $first = array_key_first(array_filter($tenants, static fn (array $t): bool => $t['via'] === null)) ?? array_key_first($tenants);
        return $first === null ? '/profile' : '/tenants/' . rawurlencode((string) $first);
    }

    /** @param array<string, string> $errors */
    private function signInPage(Request $r, array $errors = [], string $email = '', int $status = 200): Response
    {
        if ($errors === [] && $this->auth->resolve((string) $r->cookie(SessionAuth::COOKIE)) !== null) {
            return Response::redirect('/');
        }
        // Sign-in has no session yet, so its CSRF token is bound to a short-lived cookie of its own.
        $nonce = (string) $r->cookie(self::SIGN_IN_COOKIE);
        if (preg_match('/^[0-9a-f]{32}$/', $nonce) !== 1) {
            $nonce = bin2hex(random_bytes(16));
        }
        return Response::html($this->view->render('auth/sign_in.twig', [
            'title' => 'Sign in',
            'errors' => $errors,
            'email' => $email,
            'user' => null,
            'nav' => [],
            'flashes' => [],
            'csrf' => $this->auth->csrfToken('sign-in:' . $nonce),
            'request_id' => $r->requestId,
            'active_nav' => '',
            // After "Sign out" (QA "looked odd" list): the page says so. Only words, nothing that signs anyone out.
            'signed_out' => $errors === [] && ($r->query['signed_out'] ?? null) === '1',
            // The look of #1447: a wrong address or password marks the password field, and the foot names the host
            // (an app window has no address bar). Only a plain host name is shown.
            'wrong_credentials' => $status === 422,
            'host' => preg_match('/^[A-Za-z0-9.-]{1,253}(:\d{1,5})?$/', (string) $r->header('host')) === 1 ? (string) $r->header('host') : '',
        ]), $status)->withCookie(self::SIGN_IN_COOKIE . '=' . $nonce . '; Path=/sign-in; Max-Age=3600; HttpOnly; SameSite=Strict' . ($this->secureCookies ? '; Secure' : ''));
    }

    private function signIn(Request $r): Response
    {
        $email = $r->formString('email');
        $nonce = (string) $r->cookie(self::SIGN_IN_COOKIE);
        if ($nonce === '' || !$this->auth->csrfValid('sign-in:' . $nonce, $r->formString('_csrf'))) {
            return $this->signInPage($r, ['' => 'The sign-in form expired. Try again.'], $email, 403);
        }
        try {
            $result = $this->auth->signIn($email, $r->formString('password'), $r->ip, (string) $r->header('user-agent'));
        } catch (Failure $failure) {
            $message = $failure->status === 429 ? $failure->detail : 'The e-mail address or the password is not right.';
            return $this->signInPage($r, ['' => $message], $email, $failure->status === 429 ? 429 : 422);
        }
        return Response::redirect('/')->withCookie($this->cookie($result['token'], SessionAuth::LIFETIME_DAYS * 86400));
    }

    /**
     * The public page behind a set-password link (Mailkern\Auth\SetPasswordLinks): a form for the first
     * password while the link works, one neutral message when it does not. Like sign-in, its form's CSRF
     * token is bound to a short-lived cookie of its own, so nobody can sign a visitor in to an account
     * of theirs. The page sends no referrer, so the link does not leak to other sites.
     *
     * @param array<string, string> $errors
     */
    private function setPasswordPage(Request $r, string $token, array $errors = [], int $status = 200): Response
    {
        try {
            $user = $this->links->accountFor($token, $r->ip);
        } catch (Failure $failure) {
            return $this->publicPage($r, 'auth/set_password.twig', ['title' => 'Choose your password', 'invalid' => $failure->detail, 'errors' => []], $failure->status);
        }
        if ($user === null) {
            return $this->publicPage($r, 'auth/set_password.twig', ['title' => 'Choose your password', 'invalid' => SetPasswordLinks::INVALID, 'errors' => []], 404);
        }
        $nonce = (string) $r->cookie(self::SET_PASSWORD_COOKIE);
        if (preg_match('/^[0-9a-f]{32}$/', $nonce) !== 1) {
            $nonce = bin2hex(random_bytes(16));
        }
        return $this->publicPage($r, 'auth/set_password.twig', [
            'title' => 'Choose your password',
            'invalid' => null,
            'email' => $user->email,
            'name' => $user->name,
            'action' => SetPasswordLinks::PATH . $token,
            'errors' => $errors,
            'csrf' => $this->auth->csrfToken('set-password:' . $nonce),
        ], $status)->withCookie(self::SET_PASSWORD_COOKIE . '=' . $nonce . '; Path=/set-password; Max-Age=3600; HttpOnly; SameSite=Strict' . ($this->secureCookies ? '; Secure' : ''));
    }

    private function setPassword(Request $r, string $token): Response
    {
        $nonce = (string) $r->cookie(self::SET_PASSWORD_COOKIE);
        if ($nonce === '' || !$this->auth->csrfValid('set-password:' . $nonce, $r->formString('_csrf'))) {
            return $this->setPasswordPage($r, $token, ['' => 'The form expired. Try again.'], 403);
        }
        try {
            $result = $this->links->complete($token, ['password' => $r->formString('password')], $r->ip, (string) $r->header('user-agent'));
        } catch (Failure $failure) {
            if ($failure->status === 422) {
                return $this->setPasswordPage($r, $token, ['password' => (string) ($failure->extra['errors'][0]['message'] ?? $failure->detail)], 422);
            }
            return $this->publicPage($r, 'auth/set_password.twig', ['title' => 'Choose your password', 'invalid' => $failure->detail, 'errors' => []], $failure->status === 429 ? 429 : 404);
        }
        return Response::redirect('/')->withCookie($this->cookie($result['token'], SessionAuth::LIFETIME_DAYS * 86400));
    }

    /** @param array<string, mixed> $vars */
    private function publicPage(Request $r, string $template, array $vars, int $status): Response
    {
        return Response::html($this->view->render($template, $vars + [
            'user' => null,
            'nav' => [],
            'flashes' => [],
            'csrf' => '',
            'request_id' => $r->requestId,
            'active_nav' => '',
        ]), $status)->withHeader('Referrer-Policy', 'no-referrer');
    }

    private function signOut(Request $r): Response
    {
        $this->auth->signOut((string) $r->cookie(SessionAuth::COOKIE));
        return Response::redirect('/sign-in?signed_out=1')->withCookie($this->cookie('', 0));
    }

    private function cookie(string $value, int $maxAge): string
    {
        return SessionAuth::COOKIE . '=' . $value . '; Path=/; Max-Age=' . $maxAge . '; HttpOnly; SameSite=Lax' . ($this->secureCookies ? '; Secure' : '');
    }
}
