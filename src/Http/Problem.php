<?php

declare(strict_types=1);

namespace Mailkern\Http;

/** RFC 9457 problem details, the one error shape of the API. */
final class Problem
{
    /** @param array<string, mixed> $extra */
    public static function response(int $status, string $code, string $title, string $detail = '', array $extra = []): Response
    {
        $body = ['type' => 'https://mailkern.com/problems/' . $code, 'title' => $title, 'status' => $status, 'code' => $code];
        if ($detail !== '') {
            $body['detail'] = $detail;
        }
        return Response::json($status, $body + $extra, 'application/problem+json');
    }
}
