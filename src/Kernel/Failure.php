<?php

declare(strict_types=1);

namespace Mailkern\Kernel;

/**
 * A refusal the caller can act on: the service layer throws it, the API turns it into a problem
 * response with the same status and code, MCP into a tool error, the UI into a message on the page.
 */
final class Failure extends \RuntimeException
{
    /**
     * @param array<string, mixed> $extra
     * @param array<string, string> $headers the response headers it is answered with (Retry-After on a 429)
     */
    private function __construct(
        public readonly int $status,
        public readonly string $errorCode,
        public readonly string $title,
        public readonly string $detail,
        public readonly array $extra = [],
        public readonly array $headers = [],
    ) {
        parent::__construct($detail !== '' ? $detail : $title);
    }

    /** @param list<array{pointer: string, code: string, message: string}> $errors */
    public static function validation(array $errors): self
    {
        return new self(422, 'validation_failed', 'Validation failed', 'One or more fields are not valid.', ['errors' => $errors]);
    }

    public static function field(string $pointer, string $code, string $message): self
    {
        return self::validation([['pointer' => $pointer, 'code' => $code, 'message' => $message]]);
    }

    public static function notFound(string $what): self
    {
        return new self(404, 'not_found', 'Not found', "No $what with that id.");
    }

    public static function unauthenticated(string $detail = 'Send an API key as "Authorization: Bearer <key>".'): self
    {
        return new self(401, 'unauthenticated', 'Authentication required', $detail);
    }

    public static function forbidden(string $code, string $detail): self
    {
        return new self(403, $code, 'Forbidden', $detail);
    }

    /** @param array<string, mixed> $extra */
    public static function conflict(string $code, string $detail, array $extra = []): self
    {
        return new self(409, $code, 'Conflict', $detail, $extra);
    }

    public static function preconditionRequired(string $code, string $detail): self
    {
        return new self(428, $code, 'Precondition required', $detail);
    }

    public static function preconditionFailed(string $detail): self
    {
        return new self(412, 'version_mismatch', 'Precondition failed', $detail);
    }

    /** With $retryAfter, the seconds until it may be tried again: the Retry-After header and retry_after in the body. */
    public static function tooManyRequests(string $detail, ?int $retryAfter = null, string $code = 'too_many_requests'): self
    {
        if ($retryAfter === null) {
            return new self(429, $code, 'Too many requests', $detail);
        }
        $retryAfter = max(1, $retryAfter);
        return new self(429, $code, 'Too many requests', $detail, ['retry_after' => $retryAfter], ['Retry-After' => (string) $retryAfter]);
    }

    /** Something this service needs (the mail server) cannot be reached now: the caller may try again later. */
    public static function unavailable(string $code, string $detail): self
    {
        return new self(503, $code, 'Service unavailable', $detail);
    }

    /** @return array<string, mixed> */
    public function problem(): array
    {
        $body = ['type' => 'https://mailkern.com/problems/' . $this->errorCode, 'title' => $this->title, 'status' => $this->status, 'code' => $this->errorCode];
        if ($this->detail !== '') {
            $body['detail'] = $this->detail;
        }
        return $body + $this->extra;
    }
}
