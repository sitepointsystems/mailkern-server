<?php

declare(strict_types=1);

namespace Mailkern\Http;

/** The parts of an HTTP request the application reads. Header names are lowercase. */
final readonly class Request
{
    /**
     * @param array<string, string> $headers
     * @param array<string, mixed> $query
     * @param array<string, string> $cookies
     * @param array<string, mixed> $form
     */
    public function __construct(
        public string $method,
        public string $path,
        public string $requestId,
        public array $headers = [],
        public array $query = [],
        public string $body = '',
        public array $cookies = [],
        public array $form = [],
        public string $ip = '127.0.0.1',
        /** The local port the request came in on (SERVER_PORT): the internal API answers on its own port only. */
        public ?int $port = null,
        /**
         * Uploaded files of a multipart form by field name (work item #737, the profile picture): the PHP upload
         * error, the size, and the bytes when the upload succeeded (null otherwise).
         *
         * @var array<string, array{error: int, size: int, bytes: ?string}>
         */
        public array $files = [],
    ) {
    }

    /** The largest upload whose bytes are read into a request; a larger one keeps its size and no bytes. */
    public const int MAX_FILE_BYTES = 10 * 1024 * 1024;

    /**
     * $_FILES as Request::$files: single files only (a field sent as an array is skipped), and only files PHP
     * received as uploads in this request.
     *
     * @param array<string, mixed> $files
     * @return array<string, array{error: int, size: int, bytes: ?string}>
     */
    public static function uploadedFiles(array $files): array
    {
        $out = [];
        foreach ($files as $name => $file) {
            if (!is_string($name) || !is_array($file) || !is_int($file['error'] ?? null) || !is_string($file['tmp_name'] ?? null)) {
                continue;
            }
            $size = (int) ($file['size'] ?? 0);
            $bytes = null;
            if ($file['error'] === UPLOAD_ERR_OK && $size <= self::MAX_FILE_BYTES && is_uploaded_file($file['tmp_name'])) {
                $read = file_get_contents($file['tmp_name']);
                $bytes = is_string($read) ? $read : null;
            }
            $out[$name] = ['error' => $bytes === null && $file['error'] === UPLOAD_ERR_OK ? UPLOAD_ERR_INI_SIZE : $file['error'], 'size' => $size, 'bytes' => $bytes];
        }
        return $out;
    }

    /**
     * @param array<string, mixed> $server
     * @param array<string, mixed> $query
     * @param array<string, mixed> $cookies
     * @param array<string, mixed> $form
     * @param array<string, mixed> $files $_FILES
     */
    public static function fromGlobals(array $server, array $query = [], array $cookies = [], array $form = [], string $body = '', array $files = []): self
    {
        $uri = (string) ($server['REQUEST_URI'] ?? '/');
        $path = parse_url($uri, PHP_URL_PATH);
        $incoming = (string) ($server['HTTP_X_REQUEST_ID'] ?? '');
        $requestId = preg_match('/^[A-Za-z0-9._\-]{8,64}$/', $incoming) === 1 ? $incoming : bin2hex(random_bytes(8));
        $headers = [];
        foreach ($server as $key => $value) {
            if (is_string($key) && str_starts_with($key, 'HTTP_')) {
                $headers[strtolower(str_replace('_', '-', substr($key, 5)))] = (string) $value;
            }
        }
        if (isset($server['CONTENT_TYPE'])) {
            $headers['content-type'] = (string) $server['CONTENT_TYPE'];
        }
        return new self(
            strtoupper((string) ($server['REQUEST_METHOD'] ?? 'GET')),
            is_string($path) && $path !== '' ? $path : '/',
            $requestId,
            $headers,
            $query,
            $body,
            array_map('strval', array_filter($cookies, 'is_string')),
            $form,
            (string) ($server['REMOTE_ADDR'] ?? '127.0.0.1'),
            isset($server['SERVER_PORT']) && preg_match('/^\d{1,5}$/', (string) $server['SERVER_PORT']) === 1 ? (int) $server['SERVER_PORT'] : null,
            self::uploadedFiles($files),
        );
    }

    public function header(string $name): ?string
    {
        return $this->headers[strtolower($name)] ?? null;
    }

    public function cookie(string $name): ?string
    {
        return $this->cookies[$name] ?? null;
    }

    public function isJson(): bool
    {
        return str_starts_with(strtolower((string) $this->header('content-type')), 'application/json');
    }

    public function isSafe(): bool
    {
        return in_array($this->method, ['GET', 'HEAD', 'OPTIONS'], true);
    }

    public function formString(string $name): string
    {
        $value = $this->form[$name] ?? '';
        return is_string($value) ? $value : '';
    }
}
