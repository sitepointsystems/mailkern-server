<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;

/**
 * The members' own kebab action, "New initial password", for an account whose owner has not chosen a
 * password yet. Confirmed in an in-app modal because it stops the earlier initial password; the new one
 * then replaces the modal's content (sent with fetch, so the list behind does not move), in the same form
 * as after "Add member". Without scripting the form posts and the list comes back with the same modal.
 */
final class MemberPages
{
    public function __construct(private readonly ResourcePages $members, private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        $path = $this->members->definition()->routeBase . '/{member}/initial-password';
        return [['GET', $path, 'confirmModal'], ['POST', $path, 'newPassword']];
    }

    /** @param array<string, string> $params */
    public function confirmModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('members.get', $params);
        return $this->pages->fragment($ctx, 'modals/initial_password_confirm.twig', [
            'email' => $current->ok() ? (string) $current->body['email'] : '',
            'error' => $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.'),
            'action' => $this->members->definition()->basePath($params) . '/' . rawurlencode($params['member']) . '/initial-password',
        ]);
    }

    /** @param array<string, string> $params */
    public function newPassword(Request $r, array $params, UiContext $ctx): Response
    {
        $modal = ResourcePages::fromModal($r);
        $result = $ctx->call('members.initial_password', $params);
        if (!$result->ok()) {
            $detail = (string) ($result->body['detail'] ?? 'That did not work.');
            if ($modal) {
                return $this->pages->fragment($ctx, 'modals/initial_password_confirm.twig', ['email' => '', 'error' => $detail, 'action' => ''], $result->status);
            }
            $this->pages->notify($ctx, 'error', $detail);
            return Response::redirect($this->members->definition()->basePath($params));
        }
        return $this->members->showInitialPassword($r, $params, $ctx, $result, 'New initial password: give them this', $modal);
    }
}
