<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;

/**
 * The pages of one resource (see ResourceDefinition): list with Active and Deleted tabs and search,
 * create and edit forms with the API's validation errors under each field, and the delete, restore
 * and delete permanently modals. Every destructive action is reached from the row's kebab menu and
 * confirmed in an in-app modal; the permanent delete modal shows the API's preview and needs the
 * record's name typed before its button works.
 */
final class ResourcePages
{
    public function __construct(private readonly ResourceDefinition $def, private readonly Pages $pages)
    {
    }

    public function definition(): ResourceDefinition
    {
        return $this->def;
    }

    /** @return list<array{0: string, 1: string, 2: string}> method, route, handler method */
    public function routes(): array
    {
        $b = $this->def->routeBase;
        $id = '{' . $this->def->idParam . '}';
        return [
            ['GET', $b, 'index'],
            ['GET', "$b/new", 'createForm'],
            ['POST', $b, 'create'],
            ['GET', "$b/$id/edit", 'editForm'],
            ['POST', "$b/$id", 'update'],
            ['GET', "$b/$id/delete", 'deleteModal'],
            ['POST', "$b/$id/delete", 'delete'],
            ['GET', "$b/$id/restore", 'restoreModal'],
            ['POST', "$b/$id/restore", 'restore'],
            ['GET', "$b/$id/delete-permanently", 'deletePermanentlyModal'],
            ['POST', "$b/$id/delete-permanently", 'deletePermanently'],
        ];
    }

    /** @param array<string, string> $params */
    public function index(Request $r, array $params, UiContext $ctx, array $extra = []): Response
    {
        $state = match ($r->query['state'] ?? '') {
            'deleted' => 'deleted',
            'all' => $this->def->allTab ? 'all' : 'active',
            default => 'active',
        };
        $query = ['state' => $state, 'limit' => 50];
        $q = FormInput::search($r->query['q'] ?? null);
        if ($q !== '') {
            $query['q'] = $q;
        }
        if (isset($r->query['cursor']) && is_string($r->query['cursor']) && $r->query['cursor'] !== '') {
            $query['cursor'] = $r->query['cursor'];
        }
        $filters = [];
        foreach ($this->def->filters as $filter) {
            $value = $r->query[$filter['name']] ?? '';
            // A filter with options is a select; one without takes an id from a link (messages: a submission).
            $accepted = $filter['options'] === null ? preg_match('/^[A-Za-z0-9_]{1,40}$/', is_string($value) ? $value : '') === 1 : is_string($value) && isset($filter['options'][$value]);
            if ($accepted && is_string($value)) {
                $query[$filter['name']] = $value;
                $filters[$filter['name']] = $value;
            }
        }
        $result = $ctx->call($this->def->op('list'), $this->def->parentOf($params), $query);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        $base = $this->def->basePath($params);
        $can = $this->abilities($ctx, $params);
        $parent = $this->parent($ctx, $params);
        // A child tenant's own Child tenants page (QA report 20): one level only, so it says so and offers no Create.
        $noChildren = $this->def->operationPrefix === 'child_tenants' && ($parent['is_child'] ?? false) === true;
        if ($noChildren) {
            $can = ['write' => false, 'delete' => $can['delete']];
        }
        $rows = [];
        foreach ($result->body['data'] ?? [] as $item) {
            $rows[] = [
                'item' => $item,
                'id' => $item['id'],
                'name' => (string) $item[$this->def->nameKey],
                'name_link' => $this->def->nameLink !== null ? ($this->def->nameLink)($item, $params) : null,
                'note' => $this->def->nameNote !== null ? ($this->def->nameNote)($item) : null,
                'menu' => $this->menu($item, $params, $base, $state, $can),
            ];
        }
        return $this->pages->page($ctx, 'resource/index.twig', $extra + [
            'def' => $this->def,
            'title' => $this->def->title,
            'active_nav' => $this->activeNav($ctx, $params),
            'can' => $can,
            'base' => $base,
            'state' => $state,
            'q' => (string) ($query['q'] ?? ''),
            'filters' => $filters,
            'filter_query' => $filters === [] ? '' : '&' . http_build_query($filters),
            'rows' => $rows,
            'next_cursor' => $result->body['next_cursor'] ?? null,
            'parent' => $parent,
            'no_children' => $noChildren,
            'secret' => $extra['secret'] ?? null,
            'initial' => $extra['initial'] ?? null,
            'header_links' => $this->def->headerLinks !== null ? ($this->def->headerLinks)($base, $can, $state) : [],
        ]);
    }

    /**
     * A row's menu: on the Active tab, Edit and the definition's links, then Delete; on the Deleted tab,
     * Restore and Delete permanently. Only what the person's role allows; an empty menu shows no button.
     *
     * @param array<string, mixed> $item
     * @param array<string, string> $params
     * @param array{write: bool, delete: bool} $can
     * @return array{links: list<array{label: string, href: string}>, actions: list<array{key: string, label: string, modal: string, danger: bool}>}
     */
    private function menu(array $item, array $params, string $base, string $state, array $can): array
    {
        $at = $base . '/' . rawurlencode((string) $item['id']);
        if ($state === 'deleted' || ($state === 'all' && ($item['deleted_at'] ?? null) !== null)) {
            return ['links' => [], 'actions' => $can['delete'] ? [
                ['key' => 'restore', 'label' => 'Restore', 'modal' => "$at/restore", 'danger' => false],
                ['key' => 'delete-permanently', 'label' => 'Delete permanently', 'modal' => "$at/delete-permanently", 'danger' => true],
            ] : []];
        }
        $editable = $this->def->editable === null || ($this->def->editable)($item);
        $links = $can['write'] && $editable ? [['label' => 'Edit', 'href' => "$at/edit"]] : [];
        if ($this->def->rowLinks !== null) {
            $links = array_merge($links, ($this->def->rowLinks)($item, $params));
        }
        $actions = $can['write'] && $this->def->rowActions !== null ? ($this->def->rowActions)($item, $at) : [];
        if ($can['delete'] && ($this->def->deletable === null || ($this->def->deletable)($item))) {
            $actions[] = ['key' => 'delete', 'label' => 'Delete', 'modal' => "$at/delete", 'danger' => true];
        }
        return ['links' => $links, 'actions' => $actions];
    }

    /** @param array<string, string> $params */
    public function createForm(Request $r, array $params, UiContext $ctx): Response
    {
        if ($this->inTenant($params)) {
            // The form itself reads nothing, so ask the API whether this tenant exists for the person.
            $reach = $ctx->call($this->def->op('list'), $this->def->parentOf($params), ['limit' => 1]);
            if (!$reach->ok()) {
                return $this->pages->failure($ctx, $reach);
            }
        }
        if (!$this->abilities($ctx, $params)['write']) {
            return $this->notYours($ctx);
        }
        if ($this->def->operationPrefix === 'child_tenants' && ($this->parent($ctx, $params)['is_child'] ?? false) === true) {
            return $this->pages->failure($ctx, new ApiResult(403, ['detail' => 'A child tenant cannot have tenants of its own: there is one level below a tenant.']));
        }
        $defaults = [];
        foreach ($this->def->fieldsFor('create') as $field) {
            if (array_key_exists('default', $field)) {
                $defaults[(string) $field['name']] = $field['default'];
            }
        }
        if ($this->def->operationPrefix === 'api_keys' && ($r->query['for'] ?? null) === 'smtp') {
            // From the SMTP tab (slice 11): a key for SMTP submission, with smtp:send and nothing else ticked.
            $defaults['name'] = 'SMTP';
            $defaults['scopes'] = [Scope::SMTP_SEND];
        }
        if ($this->def->createInModal && ($r->query['modal'] ?? null) === '1') {
            return $this->modalForm($ctx, $params, $defaults, []);
        }
        return $this->form($ctx, $params, 'create', $defaults, [], null);
    }

    /** @param array<string, string> $params */
    public function create(Request $r, array $params, UiContext $ctx): Response
    {
        // Sent from the in-app modal by app.js: the answer replaces the modal's content, the list stays put.
        $modal = $this->def->createInModal && self::fromModal($r);
        $body = FormInput::toBody($r->form, $this->def->fieldsFor('create'), 'create');
        $result = $ctx->call($this->def->op($this->def->createOperation), $this->def->parentOf($params), [], $body);
        if ($result->status === 422) {
            $errors = $this->withMissing(FormInput::errors($result), $r->form, 'create');
            return $modal
                ? $this->modalForm($ctx, $params, $r->form, $errors, 422)
                : $this->form($ctx, $params, 'create', $r->form, $errors, null, 422);
        }
        if (!$result->ok()) {
            $error = ['' => (string) ($result->body['detail'] ?? 'The request failed.')];
            return $modal
                ? $this->modalForm($ctx, $params, $r->form, $error, 422)
                : $this->form($ctx, $params, 'create', $r->form, $error, null, $result->status);
        }
        if (isset($result->body['secret'])) {
            $this->pages->notify($ctx, 'ok', ucfirst($this->def->singular) . ' created.');
            // An API key's secret or a webhook endpoint's signing secret: in this answer only, so show it now.
            $created = (array) ($result->body['api_key'] ?? $result->body['webhook_endpoint'] ?? []);
            return $this->index(new Request('GET', $r->path, $r->requestId), $params, $ctx, ['secret' => [
                'value' => $result->body['secret'], 'name' => (string) ($created[$this->def->nameKey] ?? ''), 'kind' => $this->def->operationPrefix,
            ]]);
        }
        if (isset($result->body['initial_password'])) {
            // A new account: its initial password is in this answer only, so show it now.
            return $this->showInitialPassword($r, $params, $ctx, $result, $this->def->operationPrefix === 'users' ? 'User created: give them this' : 'Member added: give them this', $modal);
        }
        if ($modal && $this->def->operationPrefix === 'members') {
            // An existing account, attached as it is: nothing to hand over.
            return $this->pages->fragment($ctx, 'modals/member_added.twig', ['email' => (string) ($result->body['email'] ?? ''), 'role' => strtolower(Role::LABELS[(string) ($result->body['role'] ?? '')] ?? (string) ($result->body['role'] ?? ''))]);
        }
        if (($result->body['object'] ?? null) === 'ses_connection') {
            // A connection that came with a key was checked at once: say what the check found, on its page.
            $error = $result->body['last_error'] ?? null;
            $this->pages->notify($ctx, $error === null ? 'ok' : 'error', 'SES connection created.' . ($error === null ? '' : ' The check found a problem: ' . $error));
            return Response::redirect($this->def->basePath($params) . '/' . rawurlencode((string) $result->body['id']));
        }
        if (($result->body['object'] ?? null) === 'domain') {
            // A domain is checked at once: its page shows the records to publish.
            $error = $result->body['last_error'] ?? null;
            $this->pages->notify($ctx, $error === null ? 'ok' : 'error', 'Sending domain added. Publish the DNS records below at your DNS host.' . ($error === null ? '' : ' The check found a problem: ' . $error));
            return Response::redirect($this->def->basePath($params) . '/' . rawurlencode((string) $result->body['id']));
        }
        if (($result->body['object'] ?? null) === 'submission') {
            // One message per recipient: one goes to its page, several to the list of the submission.
            $messages = (array) $result->body['messages'];
            $suppressed = count(array_filter($messages, static fn (array $m): bool => $m['state'] === 'suppressed'));
            // A message for later says when it goes (QA report 21), not "queued".
            $at = is_string($messages[0]['scheduled_at'] ?? null) ? (new \DateTimeImmutable((string) $messages[0]['scheduled_at']))->setTimezone(new \DateTimeZone('UTC'))->format('j M Y, H:i') . ' UTC' : null;
            $this->pages->notify($ctx, $suppressed === 0 ? 'ok' : 'error', match (true) {
                $suppressed === 0 && $at !== null => count($messages) === 1 ? "Message scheduled for $at." : count($messages) . " messages scheduled for $at, one per recipient.",
                $suppressed === 0 => count($messages) === 1 ? 'Message queued.' : count($messages) . ' messages queued, one per recipient.',
                $suppressed === count($messages) => 'Not sent: every recipient is suppressed.',
                default => sprintf('%d queued, %d not sent because the address is suppressed.', count($messages) - $suppressed, $suppressed),
            });
            return Response::redirect(count($messages) === 1
                ? $this->def->basePath($params) . '/' . rawurlencode((string) $messages[0]['id'])
                : $this->def->basePath($params) . '?submission_id=' . rawurlencode((string) $result->body['id']));
        }
        $this->pages->notify($ctx, 'ok', $this->def->operationPrefix === 'members' ? 'Member added.' : ucfirst($this->def->singular) . ' created.');
        return Response::redirect($this->def->basePath($params));
    }

    /**
     * The one-time initial password of an answer (Add member, New initial password), with the e-mail address
     * and a ready invitation to copy. From the modal: the modal's new content, over the list that has not
     * moved. Without scripting: the list again with the same content in a modal.
     *
     * @param array<string, string> $params
     */
    public function showInitialPassword(Request $r, array $params, UiContext $ctx, ApiResult $result, string $heading, bool $modal): Response
    {
        $initial = [
            'heading' => $heading,
            'email' => (string) ($result->body['email'] ?? ''),
            'password' => (string) $result->body['initial_password'],
            'origin' => self::origin($r),
            // On the Users page (work item #334), "Check sign-in": view as the user, starting where they start.
            'check' => ($result->body['object'] ?? null) === 'user' && ($result->body['is_operator'] ?? false) === false && $ctx->user->operator
                ? '/users/' . rawurlencode((string) $result->body['id']) . '/view-as'
                : null,
        ];
        if ($modal) {
            return $this->pages->fragment($ctx, 'modals/initial_password.twig', $initial);
        }
        return $this->index(new Request('GET', $this->def->basePath($params), $r->requestId), $params, $ctx, ['initial' => $initial]);
    }

    /** Whether app.js sent the form from an in-app modal (resources/js/app.js, forms with data-modal-form). */
    public static function fromModal(Request $r): bool
    {
        return $r->header('x-mailkern-modal') === '1';
    }

    /**
     * The address the browser reached Mailkern on, for the invitation text when scripting is off; app.js puts
     * the page's own origin in its place, which is always right behind a proxy.
     */
    private static function origin(Request $r): string
    {
        $host = (string) $r->header('host');
        if (preg_match('/^[A-Za-z0-9.-]+(:\d{1,5})?$/', $host) !== 1) {
            return '';
        }
        $scheme = $r->header('x-forwarded-proto') === 'http' || str_starts_with($host, 'localhost') || str_starts_with($host, '127.') ? 'http' : 'https';
        return $scheme . '://' . $host;
    }

    /**
     * The create form as an in-app modal's content (createInModal), or again with its errors.
     *
     * @param array<string, string> $params
     * @param array<string, mixed> $values
     * @param array<string, string> $errors
     */
    private function modalForm(UiContext $ctx, array $params, array $values, array $errors, int $status = 200): Response
    {
        return $this->pages->fragment($ctx, 'modals/create_form.twig', [
            'def' => $this->def,
            'title' => $this->def->createButton(),
            'fields' => $this->withOptions($ctx, $params, $this->def->fieldsFor('create'), $values),
            'values' => $values,
            'errors' => $errors,
            'action' => $this->def->basePath($params),
        ], $status);
    }

    /** @param array<string, string> $params */
    public function editForm(Request $r, array $params, UiContext $ctx): Response
    {
        $result = $ctx->call($this->def->op('get'), $params);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, $result);
        }
        if (!$this->abilities($ctx, $params)['write']) {
            return $this->notYours($ctx);
        }
        return $this->form($ctx, $params, 'edit', $this->editValues((array) $result->body), [], (array) $result->body);
    }

    /**
     * An edit form's values from the resource: a field whose value is its default (default_blank) starts empty, with
     * the default as its placeholder, as on the create form; saving it empty keeps the default.
     *
     * @param array<string, mixed> $resource
     * @return array<string, mixed>
     */
    private function editValues(array $resource): array
    {
        $fields = $this->def->fieldsFor('edit');
        $values = FormInput::fromResource($resource, $fields);
        foreach ($fields as $field) {
            if (isset($field['default_blank']) && ($values[(string) $field['name']] ?? null) === (string) $field['default_blank']) {
                $values[(string) $field['name']] = '';
            }
        }
        return $values;
    }

    /**
     * A form the person's role cannot send, opened by its address (QA report 16): the "Not allowed" page, never a
     * live form that the API would refuse on submit.
     */
    private function notYours(UiContext $ctx): Response
    {
        return $this->pages->failure($ctx, new ApiResult(403, ['detail' => 'Your role in this tenant does not include changing ' . $this->def->plural . '. Ask an owner of the tenant if you need it.']));
    }

    /** @param array<string, string> $params */
    public function update(Request $r, array $params, UiContext $ctx): Response
    {
        $version = (int) $r->formString('_version');
        $body = FormInput::toBody($r->form, $this->def->fieldsFor('edit'), 'edit');
        $result = $ctx->call($this->def->op('update'), $params, [], $body, ['if-match' => '"v' . $version . '"']);
        if ($result->ok()) {
            $this->pages->notify($ctx, 'ok', 'Changes saved.');
            return Response::redirect($this->def->basePath($params));
        }
        $current = $ctx->call($this->def->op('get'), $params);
        if (!$current->ok()) {
            return $this->pages->failure($ctx, $current);
        }
        $errors = $result->status === 422 ? $this->withMissing(FormInput::errors($result), $r->form, 'edit') : ['' => match ($result->status) {
            412 => 'Someone changed this ' . $this->def->singular . ' after you opened it. Check the values below and save again.',
            default => (string) ($result->body['detail'] ?? 'The request failed.'),
        }];
        $resource = (array) $current->body;
        if ($result->status === 412) {
            $resource['version'] = $current->body['version'];
        } else {
            $resource['version'] = $version;
        }
        return $this->form($ctx, $params, 'edit', $r->form, $errors, $resource, $result->status);
    }

    /** @param array<string, string> $params */
    public function deleteModal(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->confirmModal($ctx, $params, 'delete');
    }

    /** @param array<string, string> $params */
    public function restoreModal(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->confirmModal($ctx, $params, 'restore');
    }

    /** @param array<string, string> $params */
    public function delete(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->act($ctx, $params, $ctx->call($this->def->op('delete'), $params), ucfirst($this->def->singular) . ' deleted. You can restore it from the Deleted tab.', 'active');
    }

    /** @param array<string, string> $params */
    public function restore(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->act($ctx, $params, $ctx->call($this->def->op('restore'), $params), ucfirst($this->def->singular) . ' restored.', 'deleted');
    }

    /** @param array<string, string> $params */
    public function deletePermanentlyModal(Request $r, array $params, UiContext $ctx): Response
    {
        $preview = $ctx->call($this->def->op('permanent_delete_preview'), $params);
        return $this->pages->fragment($ctx, 'modals/delete_permanently.twig', [
            'def' => $this->def,
            'action' => $this->def->basePath($params) . '/' . rawurlencode($params[$this->def->idParam]) . '/delete-permanently',
            'preview' => $preview->ok() ? $preview->body : null,
            'error' => $preview->ok() ? null : (string) ($preview->body['detail'] ?? 'The preview failed.'),
        ]);
    }

    /** @param array<string, string> $params */
    public function deletePermanently(Request $r, array $params, UiContext $ctx): Response
    {
        $current = $ctx->call($this->def->op('get'), $params);
        if (!$current->ok()) {
            return $this->pages->failure($ctx, $current);
        }
        if (trim($r->formString('confirm_name')) !== (string) $current->body[$this->def->nameKey]) {
            $this->pages->notify($ctx, 'error', 'The name you typed did not match, so nothing was deleted.');
            return Response::redirect($this->def->basePath($params) . '?state=deleted');
        }
        $result = $ctx->call($this->def->op('delete_permanently'), $params, [], null, ['mailkern-confirm' => $r->formString('confirm_token')]);
        return $this->act($ctx, $params, $result, ucfirst($this->def->singular) . ' deleted permanently.', 'deleted');
    }

    /** @param array<string, string> $params */
    private function confirmModal(UiContext $ctx, array $params, string $action): Response
    {
        $current = $ctx->call($this->def->op('get'), $params);
        return $this->pages->fragment($ctx, 'modals/confirm.twig', [
            'def' => $this->def,
            'kind' => $action,
            'name' => !$current->ok() ? '' : ($this->def->confirmLabel !== null ? ($this->def->confirmLabel)((array) $current->body) : (string) $current->body[$this->def->nameKey]),
            'error' => $current->ok() ? null : (string) ($current->body['detail'] ?? 'Not found.'),
            'action' => $this->def->basePath($params) . '/' . rawurlencode($params[$this->def->idParam]) . '/' . $action,
        ]);
    }

    /** @param array<string, string> $params */
    private function act(UiContext $ctx, array $params, ApiResult $result, string $done, string $tab): Response
    {
        if ($result->ok()) {
            $this->pages->notify($ctx, 'ok', $done);
        } else {
            $this->pages->notify($ctx, 'error', (string) ($result->body['detail'] ?? 'That did not work.'));
        }
        return Response::redirect($this->def->basePath($params) . ($tab === 'deleted' ? '?state=deleted' : ''));
    }

    /**
     * Every error of a refused submit at once (QA report 15): the API checks the body's shape before its rules, so a
     * refusal may name one field while another required one was left empty too. Each required field that came back
     * empty gets its own "is required" under it, beside what the API said.
     *
     * @param array<string, string> $errors
     * @param array<string, mixed> $form
     * @return array<string, string>
     */
    private function withMissing(array $errors, array $form, string $mode): array
    {
        foreach ($this->def->fieldsFor($mode) as $field) {
            $name = (string) $field['name'];
            if (($field['required'] ?? false) !== true || isset($errors[$name])) {
                continue;
            }
            $raw = $form[$name] ?? null;
            $blank = is_array($raw) ? $raw === [] : trim(is_string($raw) ? $raw : '') === '';
            if ($blank) {
                $errors[$name] = $field['label'] . ' is required.';
            }
        }
        if (count($errors) > 1 && isset($errors['']) && $errors[''] === 'One or more fields are not valid.') {
            unset($errors['']); // the fields say it, each under itself
        }
        return $errors;
    }

    /**
     * @param array<string, string> $params
     * @param array<string, mixed> $values
     * @param array<string, string> $errors
     * @param array<string, mixed>|null $resource
     */
    private function form(UiContext $ctx, array $params, string $mode, array $values, array $errors, ?array $resource, int $status = 200): Response
    {
        $base = $this->def->basePath($params);
        $fields = $this->def->fieldsFor($mode);
        $back = $base;
        $crumbs = [];
        $parentId = $this->def->operationPrefix === 'tenants' ? ($resource['parent_tenant_id'] ?? null) : null;
        if ($parentId !== null) {
            // A child tenant edited from the Tenants page (QA report 20): its parent in the breadcrumb, and the help
            // of a child's form ("this tenant's own limit covers it"), not the top-level one.
            $fields = Definitions::childTenants()->fieldsFor($mode);
            $above = $ctx->call('tenants.get', ['tenant' => (string) $parentId]);
            $back = '/tenants/' . rawurlencode((string) $parentId) . '/children';
            $crumbs = [['label' => 'Tenants', 'href' => '/tenants'], ['label' => $above->ok() ? (string) $above->body['name'] : (string) $parentId, 'href' => $back]];
        }
        return $this->pages->page($ctx, 'resource/form.twig', [
            'def' => $this->def,
            'title' => $mode === 'create' ? $this->def->createButton() : 'Edit ' . ($parentId !== null ? 'child tenant' : $this->def->singular),
            'active_nav' => $this->activeNav($ctx, $params),
            'can' => $this->abilities($ctx, $params),
            'mode' => $mode,
            'fields' => $this->withOptions($ctx, $params, $fields, $values),
            'values' => $values,
            'errors' => $errors,
            'resource' => $resource,
            'action' => $mode === 'create' ? $base : $base . '/' . rawurlencode((string) ($resource['id'] ?? '')),
            'back' => $back,
            'crumbs' => $crumbs,
            'parent' => $this->parent($ctx, $params),
            'aside' => $this->def->formAside !== null ? ($this->def->formAside)() : null,
        ], $status);
    }

    /**
     * Fill in the options of fields that read them from the API (options_from): the parent's live rows, in
     * the order the API lists them. A value the form already holds that is not among them (a deleted
     * connection, for example) stays selectable, so saving the form never changes it silently. When the
     * list is empty or cannot be read, the field carries its "none" sentence.
     *
     * @param array<string, string> $params
     * @param list<array<string, mixed>> $fields
     * @param array<string, mixed> $values
     * @return list<array<string, mixed>>
     */
    private function withOptions(UiContext $ctx, array $params, array $fields, array $values): array
    {
        $fields = $this->withDefaultQuota($ctx, $params, $fields);
        foreach ($fields as $i => $field) {
            if (!isset($field['options_from']) || !is_array($field['options_from'])) {
                continue;
            }
            $from = $field['options_from'];
            $options = [];
            $result = $ctx->call((string) $from['operation'], $this->def->parentOf($params), ['limit' => 100, 'state' => 'active']);
            foreach ($result->ok() ? (array) ($result->body['data'] ?? []) : [] as $item) {
                $label = (string) ($item[$from['label']] ?? '');
                if (isset($from['detail']) && isset($item[$from['detail']])) {
                    $label .= ' (' . $item[$from['detail']] . ')';
                }
                $options[(string) $item[$from['value']]] = $label;
            }
            $held = $values[(string) $field['name']] ?? null;
            foreach (is_array($held) ? $held : [$held] as $value) {
                if (is_string($value) && $value !== '' && !isset($options[$value])) {
                    $options[$value] = $value . ' (not available)';
                }
            }
            $fields[$i]['options'] = $options;
            if ($options === []) {
                $fields[$i]['none'] = (string) ($from['none'] ?? 'Nothing to choose from yet.');
            }
        }
        return $fields;
    }

    /**
     * The quota fields of a mailbox's or shared mailbox's create form (#1550): what a new one gets when they are left
     * empty, the tenant's default quota (tenants.mail_defaults_get), as their placeholder and in their help. Without
     * a default, or when it cannot be read, they keep their own help.
     *
     * @param array<string, string> $params
     * @param list<array<string, mixed>> $fields
     * @return list<array<string, mixed>>
     */
    private function withDefaultQuota(UiContext $ctx, array $params, array $fields): array
    {
        $default = null;
        foreach ($fields as $i => $field) {
            if (!isset($field['default_quota']) || !isset($params['tenant'])) {
                continue;
            }
            if ($default === null) {
                $read = $ctx->call('tenants.mail_defaults_get', ['tenant' => $params['tenant']]);
                $default = $read->ok() ? (array) ($read->body['mail_default_quota'] ?? []) : [];
            }
            $value = $default[(string) $field['default_quota']] ?? null;
            if (!is_int($value) || $value <= 0) {
                $fields[$i]['help'] = $field['default_quota'] === 'bytes'
                    ? 'Empty for no limit: this tenant has no default quota. 1073741824 is 1 GiB; at most 1 TiB.'
                    : 'Empty for no limit: this tenant has no default. At most 10,000,000.';
                continue;
            }
            $fields[$i]['placeholder'] = number_format($value) . ' (the default)';
            $fields[$i]['help'] = $field['default_quota'] === 'bytes'
                ? 'Empty for this tenant\'s default quota, ' . number_format($value) . ' bytes (' . View::bytes($value) . '). 1073741824 is 1 GiB; at most 1 TiB.'
                : 'Empty for this tenant\'s default, ' . number_format($value) . ' messages. At most 10,000,000.';
        }
        return $fields;
    }

    /**
     * The parent tenant for the breadcrumb and the tenant's tabs (API keys and members).
     *
     * @param array<string, string> $params
     * @return array<string, mixed>|null
     */
    private function parent(UiContext $ctx, array $params): ?array
    {
        if (!$this->inTenant($params)) {
            return null;
        }
        return $this->pages->tenantContext($ctx, $params['tenant'], $this->def->operationPrefix);
    }

    /** @param array<string, string> $params */
    private function inTenant(array $params): bool
    {
        return isset($params['tenant']) && in_array('tenant', $this->def->parentParams, true);
    }

    /** @param array<string, string> $params */
    private function activeNav(UiContext $ctx, array $params): string
    {
        return $this->inTenant($params) ? Pages::tenantNav($ctx, $params['tenant']) : $this->def->operationPrefix;
    }

    /**
     * Which controls to offer: the API refuses the rest, so this only spares a member buttons their role does not allow.
     *
     * @param array<string, string> $params
     * @return array{write: bool, delete: bool}
     */
    private function abilities(UiContext $ctx, array $params): array
    {
        if ($this->def->parentParams === [] && !$ctx->user->operator) {
            return ['write' => false, 'delete' => false]; // tenants and users: the platform's, for operators
        }
        $tenant = $this->inTenant($params) ? $params['tenant'] : null;
        return ['write' => $ctx->can($this->def->scopeFor('write'), $tenant), 'delete' => $ctx->can($this->def->scopeFor('delete'), $tenant)];
    }
}
