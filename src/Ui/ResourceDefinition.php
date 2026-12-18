<?php

declare(strict_types=1);

namespace Mailkern\Ui;

/**
 * How the admin UI shows one resource: its labels, the API operations behind it, the list columns,
 * the form fields and the row actions. ResourcePages turns a definition into the list page with its
 * Active and Deleted tabs, the create and edit forms, and the delete, restore and delete permanently
 * modals, all through the resource's API operations.
 *
 * Columns: ['label' => …, 'key' => field of the API resource, 'kind' => text|code|badge|state|quota|time|list,
 *           'labels' => [value => label] for state].
 * Fields: ['name', 'label', 'type' => text|email|password|select|checkbox|checkboxes|datetime,
 *          'required', 'max', 'min', 'options' => [value => label], 'help', 'on' => both|create|edit,
 *          'blank' => true for an edit field that starts empty instead of showing the stored value,
 *          'options_from' => ['operation' => list operation, 'value' => key, 'label' => key, 'detail' => key or absent,
 *                             'none' => what to say when the list is empty]: options read from the API (the tenant's
 *                             live rows) when the form is shown,
 *          'omit_blank' => true to leave an empty field out of the body, so the API's default applies,
 *          'form_only' => true for a control that is not sent, 'checked_if_set' => resource key that ticks it when not null,
 *          'null_unless' => form-only checkbox: a checkboxes field sends null unless that box is ticked,
 *          'show_value' => false to hide the option values beside checkbox labels].
 * Columns of kind 'dkim' show how many of a domain's DKIM records DNS shows.
 * Field types 'textarea' (text over several lines), 'list' (one value per line or comma: a JSON list) and
 * 'pairs' (one name=value per line: a JSON object) serve the message form.
 */
final readonly class ResourceDefinition
{
    /**
     * @param list<string> $parentParams path parameters of the parent (api keys: tenant)
     * @param list<array<string, mixed>> $columns
     * @param list<array<string, mixed>> $fields
     * @param \Closure(array<string, mixed>, array<string, string>): list<array{label: string, href: string}>|null $rowLinks non-destructive kebab links
     * @param \Closure(array<string, mixed>, array<string, string>): ?string|null $nameLink where the name column links to
     * @param string|null $intro the list page's subtitle; "%s" is replaced by the parent's name
     * @param array<string, string> $scopes the tenant scope behind 'write' and 'delete', to hide what a member's role does not allow
     * @param \Closure(array<string, mixed>, string): list<array{key: string, label: string, modal: string, danger: bool}>|null $rowActions
     *        extra kebab actions on the Active tab for people who may write; gets the item and the row's path
     * @param \Closure(array<string, mixed>): ?string|null $nameNote a short state shown as a badge after the name, no extra column
     * @param \Closure(): array{template: string, vars: array<string, mixed>}|null $formAside a block shown under the create and edit form
     * @param \Closure(string, array{write: bool, delete: bool}, string): list<array{key: string, label: string, href: string}>|null $headerLinks
     *        non-destructive links beside the create button (import, export); gets the list's path, what the person may do and the tab
     * @param string $createOperation the operation behind the create form (messages: send)
     * @param string|null $createLabel the create button's words; "Create" and the singular when null
     * @param list<array{name: string, label: string, options: array<string, string>|null}> $filters list filters beside the search,
     *        passed to the list operation as query parameters of the same name; options null: an id that only a link sets,
     *        shown above the list with a way to clear it
     * @param \Closure(array<string, mixed>): bool|null $editable whether a row offers Edit (all rows when null)
     * @param \Closure(array<string, mixed>): bool|null $deletable whether a row offers Delete (all rows when null)
     * @param bool $createInModal the create button opens the form in an in-app modal over the list, sent with fetch: the
     *        list behind does not move, and the answer (members: the initial password, or a note that an existing account
     *        was attached) replaces the modal's content. The /new page stays for browsers without scripting. Members only.
     */
    public function __construct(
        public string $operationPrefix,
        public string $routeBase,
        public string $idParam,
        public array $parentParams,
        public string $singular,
        public string $plural,
        public string $title,
        public string $nameKey,
        public array $columns,
        public array $fields,
        public string $deleteEffect,
        public string $restoreEffect,
        public ?\Closure $rowLinks = null,
        public ?\Closure $nameLink = null,
        public ?string $intro = null,
        public array $scopes = [],
        public ?\Closure $rowActions = null,
        public ?\Closure $nameNote = null,
        public ?\Closure $formAside = null,
        public ?\Closure $headerLinks = null,
        public string $createOperation = 'create',
        public ?string $createLabel = null,
        public array $filters = [],
        public ?\Closure $editable = null,
        public ?\Closure $deletable = null,
        public bool $createInModal = false,
        /** An "All" tab beside Active and Deleted, live and deleted rows together (tenants). */
        public bool $allTab = false,
        /**
         * What a delete or restore dialog calls the record when its name key alone says the wrong thing (a message:
         * its subject, not the recipient). The permanent delete still asks for the name key typed.
         *
         * @var \Closure(array<string, mixed>): string|null
         */
        public ?\Closure $confirmLabel = null,
    ) {
    }

    public function createButton(): string
    {
        return $this->createLabel ?? 'Create ' . $this->singular;
    }

    /** The scope a member needs for 'write' (create, edit) or 'delete' (delete, restore, delete permanently); null when no tenant scope applies. */
    public function scopeFor(string $kind): ?string
    {
        return $this->scopes[$kind] ?? null;
    }

    /** @param array<string, string> $params */
    public function basePath(array $params): string
    {
        $path = $this->routeBase;
        foreach ($this->parentParams as $name) {
            $path = str_replace('{' . $name . '}', rawurlencode($params[$name] ?? ''), $path);
        }
        return $path;
    }

    /**
     * @param array<string, string> $params
     * @return array<string, string> the parent path parameters only
     */
    public function parentOf(array $params): array
    {
        return array_intersect_key($params, array_flip($this->parentParams));
    }

    public function op(string $suffix): string
    {
        return $this->operationPrefix . '.' . $suffix;
    }

    /** @return list<array<string, mixed>> */
    public function fieldsFor(string $mode): array
    {
        return array_values(array_filter($this->fields, static fn (array $f): bool => in_array($f['on'] ?? 'both', ['both', $mode], true)));
    }
}
