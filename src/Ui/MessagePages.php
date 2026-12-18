<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Messages\Message;
use Mailkern\Suppressions\Suppression;
use Mailkern\Tenancy\Scope;

/**
 * The messages' own pages beside the shared resource pages: a message's page (who, what, where it stands and
 * its timeline, each call to SES and each event, oldest first) with its actions in a kebab menu, and
 * "Cancel sending" for a queued message, from the row menu or the message's page, through an in-app modal.
 * All through the API.
 */
final class MessagePages
{
    public const array TIMELINE_LABELS = [
        'queued' => 'Queued', 'suppressed' => 'Not sent: the address is suppressed', 'held' => 'Waiting',
        'deferred' => 'Will try again', 'accepted' => 'Accepted by SES', 'timeout' => 'No answer from SES in time',
        'rejected' => 'Rejected by SES', 'failed' => 'Failed', 'cancelled' => 'Cancelled', 'rescheduled' => 'Rescheduled',
        'requeued' => 'Queued again', 'attempt_in_flight' => 'Handed to SES', 'attempt_accepted' => 'SES call: accepted',
        'attempt_failed' => 'SES call: failed', 'attempt_rejected' => 'SES call: rejected', 'attempt_unknown' => 'SES call: outcome unknown',
        // Feedback from SES through SNS (slice 8).
        'delivered' => 'Delivered to the recipient\'s mail server', 'delayed' => 'Delivery delayed: SES keeps trying',
        'soft_bounce' => 'Soft bounce: temporary; the address is suppressed only if it keeps bouncing', 'hard_bounce' => 'Hard bounce: the address is suppressed',
        'complained' => 'Complaint: the recipient marked it as spam; the address is suppressed', 'rendering_failed' => 'SES could not render it',
    ];

    public function __construct(private readonly ResourcePages $messages, private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        $base = $this->messages->definition()->routeBase . '/{message}';
        return [['GET', $base, 'show'], ['GET', "$base/cancel", 'cancelModal'], ['POST', "$base/cancel", 'cancel']];
    }

    /** @param array<string, string> $params */
    public function show(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('messages.get', $params);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $timeline = $ctx->call('messages.timeline', $params);
        if (!$timeline->ok()) {
            return $this->pages->failure($ctx, $timeline);
        }
        $def = $this->messages->definition();
        $message = (array) $result->body;
        $base = $def->basePath($params);
        $at = $base . '/' . rawurlencode($params['message']);
        $canWrite = $ctx->can($def->scopeFor('write'), $params['tenant']);
        $canDelete = $ctx->can($def->scopeFor('delete'), $params['tenant']);
        $deleted = $message['deleted_at'] !== null;
        $links = [];
        $actions = [];
        if ($deleted) {
            if ($canDelete) {
                $actions[] = ['key' => 'restore', 'label' => 'Restore', 'modal' => "$at/restore", 'danger' => false];
                $actions[] = ['key' => 'delete-permanently', 'label' => 'Delete permanently', 'modal' => "$at/delete-permanently", 'danger' => true];
            }
        } else {
            if ($canWrite && $message['state'] === 'queued') {
                $links[] = ['label' => 'Edit', 'href' => "$at/edit"];
                $actions[] = ['key' => 'cancel', 'label' => 'Cancel sending', 'modal' => "$at/cancel", 'danger' => true];
            }
            if ($canDelete && !in_array($message['state'], Message::IN_FLIGHT, true)) {
                $actions[] = ['key' => 'delete', 'label' => 'Delete', 'modal' => "$at/delete", 'danger' => true];
            }
        }
        $links[] = ['label' => 'All recipients of this submission', 'href' => $base . '?submission_id=' . rawurlencode((string) $message['submission_id'])];
        return $this->pages->page($ctx, 'messages/show.twig', [
            'title' => (string) $message['subject'],
            'message' => $message,
            'tags' => (array) $message['tags'],
            'state_label' => Message::STATE_LABELS[(string) $message['state']] ?? (string) $message['state'],
            'reason_label' => self::reasonLabel((string) $message['state'], $message['reason'] ?? null),
            // The API answers detail as an object (JSON {}); Twig loops over arrays.
            'timeline' => array_map(static fn (array $item): array => ['detail' => self::readable((array) $item['detail'])] + $item, (array) ($timeline->body['data'] ?? [])),
            'timeline_labels' => self::TIMELINE_LABELS,
            'base' => $base,
            'domain_href' => $message['sending_domain_id'] === null ? null : '/tenants/' . rawurlencode($params['tenant']) . '/domains/' . rawurlencode((string) $message['sending_domain_id']),
            // A message the mail server handed over links to its mail trace (QA report 8), for those who may read traces.
            'trace_href' => ($message['trace_id'] ?? null) !== null && $ctx->can(Scope::MAIL_TRACES_READ, $params['tenant'])
                ? '/tenants/' . rawurlencode($params['tenant']) . '/mail-traces/' . rawurlencode((string) $message['trace_id'])
                : null,
            'menu' => ['links' => $links, 'actions' => $actions],
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'messages'),
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
        ]);
    }

    /** Reasons in words; one that only repeats the state ("cancelled" on a cancelled message) is not shown. */
    private const array REASON_LABELS = [
        'invalid_recipient' => 'SES refused the address', 'domain_missing' => 'The sending domain is gone',
        'sender_unavailable' => 'The sending domain or its SES connection cannot send', 'provider_timeout' => 'SES did not answer in time',
        'internal_error' => 'An error in Mailkern', 'delivery_delay' => 'Delivery delayed', 'ses_reject' => 'SES rejected it',
    ];
    private const array SAME_AS_STATE = ['cancelled' => 'cancelled', 'hard_bounce' => 'hard_bounced', 'soft_bounce' => 'soft_bounced', 'complaint' => 'complained', 'delivery_delay' => 'delayed'];

    /** What the reason adds to the state, in words (QA report 21); null when it adds nothing. */
    public static function reasonLabel(string $state, mixed $reason): ?string
    {
        if (!is_string($reason) || $reason === '' || (self::SAME_AS_STATE[$reason] ?? null) === $state) {
            return null;
        }
        if (str_starts_with($reason, 'suppressed:')) {
            $why = array_map(static fn (string $r): string => strtolower(Suppression::REASON_LABELS[$r] ?? str_replace('_', ' ', $r)), explode(',', substr($reason, 11)));
            return 'The address is suppressed: ' . implode(', ', $why) . '.';
        }
        if (str_starts_with($reason, 'provider_') && !isset(self::REASON_LABELS[$reason])) {
            return 'SES: ' . str_replace('_', ' ', substr($reason, 9)) . '.';
        }
        return (self::REASON_LABELS[$reason] ?? ucfirst(str_replace('_', ' ', $reason))) . '.';
    }

    /**
     * An event's detail as lines a person reads: empty values left out, a time as a time ("9 Dec 2026, 12:15 UTC",
     * not its ISO text: QA report 21), and nested values (a bounce's recipients, each with its status and
     * diagnostic) written out instead of "Array".
     *
     * @param array<string, mixed> $detail
     * @return array<string, string>
     */
    private static function readable(array $detail): array
    {
        $text = static function (mixed $value) use (&$text): string {
            if (is_object($value)) {
                $value = (array) $value;
            }
            if (!is_array($value)) {
                if (is_string($value) && preg_match('/^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?$/', $value) === 1) {
                    try {
                        return (new \DateTimeImmutable($value, new \DateTimeZone('UTC')))->setTimezone(new \DateTimeZone('UTC'))->format('j M Y, H:i') . ' UTC';
                    } catch (\Exception) {
                        return $value;
                    }
                }
                return is_bool($value) ? ($value ? 'yes' : 'no') : (string) $value;
            }
            $parts = [];
            foreach ($value as $key => $inner) {
                $line = $text($inner);
                if ($line !== '') {
                    $parts[] = is_int($key) ? $line : str_replace('_', ' ', (string) $key) . ' ' . $line;
                }
            }
            return implode(array_is_list($value) ? '; ' : ', ', $parts);
        };
        $lines = [];
        foreach ($detail as $key => $value) {
            $line = $text($value);
            if ($line !== '') {
                $lines[(string) $key] = $line;
            }
        }
        return $lines;
    }

    /** @param array<string, string> $params */
    public function cancelModal(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call('messages.get', $params);
        return $this->pages->fragment($ctx, 'modals/cancel_message.twig', [
            'to' => $current->ok() ? (string) ($current->body['to'] ?? '') : '',
            'subject' => $current->ok() ? (string) $current->body['subject'] : '',
            'error' => $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.'),
            'action' => $this->messages->definition()->basePath($params) . '/' . rawurlencode($params['message']) . '/cancel',
        ]);
    }

    /** @param array<string, string> $params */
    public function cancel(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call('messages.cancel', $params);
        $this->pages->notify($ctx, $result->ok() ? 'ok' : 'error', $result->ok() ? 'Message cancelled. It will not be sent.' : (string) ($result->body['detail'] ?? 'That did not work.'));
        return Response::redirect($this->messages->definition()->basePath($params) . '/' . rawurlencode($params['message']));
    }
}
