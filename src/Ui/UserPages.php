<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Auth\ViewAs;
use Mailkern\Http\Request;
use Mailkern\Http\Response;

/**
 * The Users page's own kebab actions (work item #334):
 *
 * - "New initial password": confirmed in a modal, because the user's password and sessions end; the new
 *   password then replaces the modal's content, shown once, as after creating the user.
 * - "View as": confirmed in a modal that says what it does and what stays off; its form posts to
 *   /users/{user}/view-as (UiRoutes), which opens the view-as in this browser.
 */
final class UserPages
{
    public function __construct(private readonly ResourcePages $users, private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        $base = $this->users->definition()->routeBase . '/{user}';
        return [
            ['GET', $base . '/initial-password', 'confirmModal'],
            ['POST', $base . '/initial-password', 'newPassword'],
            ['GET', $base . '/view-as', 'viewAsModal'],
        ];
    }

    /** @param array<string, string> $params */
    public function confirmModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('users.get', $params);
        return $this->pages->fragment($ctx, 'modals/initial_password_confirm.twig', [
            'email' => $current->ok() ? (string) $current->body['email'] : '',
            'error' => $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.'),
            'action' => '/users/' . rawurlencode($params['user']) . '/initial-password',
            'effect' => 'Their current password stops working at once and they are signed out everywhere. The new one is shown only now, for you to pass on; they choose their own at their next sign-in.',
        ]);
    }

    /** @param array<string, string> $params */
    public function newPassword(Request $r, array $params, UiContext $ctx): Response
    {
        $modal = ResourcePages::fromModal($r);
        $result = $ctx->call('users.initial_password', $params);
        if (!$result->ok()) {
            $detail = (string) ($result->body['detail'] ?? 'That did not work.');
            if ($modal) {
                return $this->pages->fragment($ctx, 'modals/initial_password_confirm.twig', ['email' => '', 'error' => $detail, 'action' => ''], $result->status);
            }
            $this->pages->notify($ctx, 'error', $detail);
            return Response::redirect('/users');
        }
        return $this->users->showInitialPassword($r, $params, $ctx, $result, 'New initial password: give them this', $modal);
    }

    /** @param array<string, string> $params */
    public function viewAsModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('users.get', $params);
        $error = $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.');
        if ($error === null && ($current->body['is_operator'] ?? false) === true) {
            $error = 'Nobody can view as a platform operator.';
        }
        return $this->pages->fragment($ctx, 'modals/view_as_confirm.twig', [
            'email' => $current->ok() ? (string) $current->body['email'] : '',
            'error' => $error,
            'action' => '/users/' . rawurlencode($params['user']) . '/view-as',
            'minutes' => ViewAs::MINUTES,
        ]);
    }
}
