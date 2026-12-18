<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Users\PictureImage;

/**
 * Your profile (name, theme, password), your sessions and, for operators, a user's sessions (the audit log is
 * AuditPages). Signing a session out is destructive, so it sits in the row's kebab menu behind a modal.
 */
final class AccountPages
{
    public function __construct(private readonly Pages $pages)
    {
    }

    /** @param array<string, string> $params */
    public function profile(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->profilePage($ctx, [], []);
    }

    /** @param array<string, string> $params */
    public function saveProfile(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('me.update', [], [], (object) ['name' => $r->formString('name'), 'theme' => $r->formString('theme')]);
        if ($result->ok()) {
            $this->pages->notify($ctx, 'ok', 'Profile saved.');
            return Response::redirect('/profile');
        }
        return $this->profilePage($ctx, $r->form, FormInput::errors($result), 422);
    }

    /**
     * The theme from the account menu (work item #719): saved, then back to the page it was chosen on. Only a
     * path of this site is followed back; anything else goes to "/".
     *
     * @param array<string, string> $params
     */
    public function saveTheme(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('me.update', [], [], (object) ['theme' => $r->formString('theme')]);
        $back = $r->formString('return');
        if (preg_match('#^/(?![/\\\\])[^\s]*$#', $back) !== 1) {
            $back = '/';
        }
        if (!$result->ok()) {
            $this->pages->notify($ctx, 'error', (string) (FormInput::errors($result)['theme'] ?? $result->body['detail'] ?? 'The theme could not be saved.'));
        }
        return Response::redirect($back);
    }

    /**
     * The profile picture's upload (work item #737): the file of the form's `picture` field goes to the API, which
     * checks and re-encodes it. A file too large to send is refused here with the API's own words.
     *
     * @param array<string, string> $params
     */
    public function savePicture(Request $r, array $params, UiContext $ctx): Response
    {
        $file = $r->files['picture'] ?? null;
        $error = match (true) {
            $file === null, $file['error'] === UPLOAD_ERR_NO_FILE => 'Choose a picture to upload.',
            in_array($file['error'], [UPLOAD_ERR_INI_SIZE, UPLOAD_ERR_FORM_SIZE], true), $file['size'] > PictureImage::MAX_BYTES => 'The picture is larger than 2 MB. Choose a smaller one.',
            $file['error'] !== UPLOAD_ERR_OK || $file['bytes'] === null => 'The upload did not arrive whole. Try again.',
            default => null,
        };
        if ($error === null) {
            $result = $ctx->call('me.picture.put', [], [], (object) ['image' => base64_encode((string) $file['bytes'])]);
            if ($result->ok()) {
                $this->pages->notify($ctx, 'ok', 'Profile picture saved.');
                return Response::redirect('/profile');
            }
            $errors = FormInput::errors($result);
            $error = (string) ($errors['image'] ?? $errors[''] ?? $result->body['detail'] ?? 'The picture could not be saved.');
        }
        return $this->profilePage($ctx, [], ['picture' => $error], 422);
    }

    /** @param array<string, string> $params */
    public function removePicture(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('me.picture.delete');
        $this->pages->notify($ctx, $result->ok() ? 'ok' : 'error', $result->ok() ? 'Profile picture removed.' : (string) ($result->body['detail'] ?? 'The picture could not be removed.'));
        return Response::redirect('/profile');
    }

    /**
     * The signed-in person's picture (during a view-as, the viewed user's). The URL carries the picture's version,
     * which changes with every upload, so the browser may keep it for a year; it is private to this browser, and an
     * old version is gone (404).
     *
     * @param array<string, string> $params
     */
    public function picture(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('me.picture.image');
        if (!$result->ok() || !hash_equals((string) $result->body['version'], $params['version'])) {
            return new Response(404, '', ['Cache-Control' => 'no-store', 'Content-Type' => 'text/plain']);
        }
        return new Response(200, (string) base64_decode((string) $result->body['data'], true), [
            'Content-Type' => (string) $result->body['content_type'],
            'Cache-Control' => 'private, max-age=31536000, immutable',
            'X-Content-Type-Options' => 'nosniff',
            'Content-Security-Policy' => "default-src 'none'",
            'Content-Disposition' => 'inline; filename="picture.webp"',
        ]);
    }

    /** @param array<string, string> $params */
    public function savePassword(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('me.update', [], [], (object) ['password' => $r->formString('password'), 'current_password' => $r->formString('current_password')]);
        if ($result->ok()) {
            $this->pages->notify($ctx, 'ok', 'Password changed. Your other sessions were signed out.');
            return Response::redirect('/profile');
        }
        return $this->profilePage($ctx, [], FormInput::errors($result), 422);
    }

    /** @param array<string, string> $params */
    public function mySessions(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('me.sessions.list');
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        return $this->pages->page($ctx, 'account/sessions.twig', [
            'title' => 'Sessions',
            'active_nav' => 'sessions',
            'sessions' => $result->body['data'],
            'base' => '/profile/sessions',
            'owner' => null,
        ]);
    }

    /** @param array<string, string> $params */
    public function userSessions(Request $r, array $params, UiContext $ctx): Response
    {
        $user = $ctx->call('users.get', ['user' => $params['user']]);
        $result = $ctx->call('users.sessions.list', ['user' => $params['user']]);
        if (!$user->ok() || !$result->ok()) {
            return $this->pages->failure($ctx, $user->ok() ? $result : $user);
        }
        return $this->pages->page($ctx, 'account/sessions.twig', [
            'title' => 'Sessions of ' . $user->body['email'],
            'active_nav' => 'users',
            'sessions' => $result->body['data'],
            'base' => '/users/' . rawurlencode($params['user']) . '/sessions',
            'owner' => $user->body,
        ]);
    }

    /** @param array<string, string> $params */
    public function revokeModal(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->pages->fragment($ctx, 'modals/revoke_session.twig', ['action' => $this->sessionsBase($params) . '/' . rawurlencode($params['session']) . '/revoke']);
    }

    /** @param array<string, string> $params */
    public function revoke(Request $r, array $params, UiContext $ctx): Response
    {
        $result = isset($params['user'])
            ? $ctx->call('users.sessions.revoke', ['user' => $params['user'], 'session' => $params['session']])
            : $ctx->call('me.sessions.revoke', ['session' => $params['session']]);
        $this->pages->notify($ctx, $result->ok() ? 'ok' : 'error', $result->ok() ? 'Session signed out.' : (string) ($result->body['detail'] ?? 'That did not work.'));
        if (!isset($params['user']) && $params['session'] === $ctx->session->publicId) {
            return Response::redirect('/sign-in');
        }
        return Response::redirect($this->sessionsBase($params));
    }

    /** @param array<string, string> $params */
    private function sessionsBase(array $params): string
    {
        return isset($params['user']) ? '/users/' . rawurlencode($params['user']) . '/sessions' : '/profile/sessions';
    }

    /**
     * @param array<string, mixed> $values
     * @param array<string, string> $errors
     */
    private function profilePage(UiContext $ctx, array $values, array $errors, int $status = 200): Response
    {
        $me = $ctx->call('me.get');
        return $this->pages->page($ctx, 'account/profile.twig', [
            'title' => 'Your profile',
            'active_nav' => 'profile',
            'me' => $me->body['user'] ?? [],
            'memberships' => $me->body['memberships'] ?? [],
            'values' => $values + ['name' => $me->body['user']['name'] ?? '', 'theme' => $me->body['user']['theme'] ?? 'system'],
            'errors' => $errors,
            // Uploading and removing are the person's own: not offered to an operator viewing as them.
            'picture_editable' => !$ctx->actor->isViewAs(),
            'picture_max_bytes' => PictureImage::MAX_BYTES,
        ], $status);
    }
}
