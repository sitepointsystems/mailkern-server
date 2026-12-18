<?php

declare(strict_types=1);

namespace Mailkern\Http;

/**
 * Method and path to a handler. A path segment in braces ({id}) matches one segment and is passed to
 * the handler by name; literal segments win over parameters. HEAD is answered by the GET handler. An
 * unknown path is a 404 problem, a known path with another method a 405 problem with an Allow header.
 */
final class Router
{
    /** @var array<string, array<string, \Closure>> pattern => method => handler */
    private array $routes = [];

    /** @param \Closure(Request, array<string, string>): Response $handler */
    public function add(string $method, string $path, \Closure $handler): void
    {
        $method = strtoupper($method);
        if (isset($this->routes[$path][$method])) {
            throw new \LogicException("Route $method $path is defined twice.");
        }
        $this->routes[$path][$method] = $handler;
    }

    /** @return array{0: string, 1: array<string, string>}|null the matching pattern and its parameters */
    public function match(string $path): ?array
    {
        if (isset($this->routes[$path])) {
            return [$path, []];
        }
        $best = null;
        $segments = explode('/', trim($path, '/'));
        foreach (array_keys($this->routes) as $pattern) {
            $parts = explode('/', trim($pattern, '/'));
            if (count($parts) !== count($segments) || !str_contains($pattern, '{')) {
                continue;
            }
            $params = [];
            $literals = 0;
            foreach ($parts as $i => $part) {
                if (preg_match('/^\{(\w+)\}$/', $part, $m) === 1) {
                    if ($segments[$i] === '') {
                        continue 2;
                    }
                    $params[$m[1]] = rawurldecode($segments[$i]);
                } elseif ($part === $segments[$i]) {
                    $literals++;
                } else {
                    continue 2;
                }
            }
            if ($best === null || $literals > $best[2]) {
                $best = [$pattern, $params, $literals];
            }
        }
        return $best === null ? null : [$best[0], $best[1]];
    }

    public function dispatch(Request $request): Response
    {
        $match = $this->match($request->path);
        if ($match === null) {
            return Problem::response(404, 'not_found', 'Not found', "There is nothing at {$request->path}.");
        }
        [$pattern, $params] = $match;
        $methods = $this->routes[$pattern];
        $method = $request->method === 'HEAD' ? 'GET' : $request->method;
        $handler = $methods[$method] ?? null;
        if ($handler === null) {
            $allow = array_keys($methods);
            if (in_array('GET', $allow, true)) {
                $allow[] = 'HEAD';
            }
            return Problem::response(405, 'method_not_allowed', 'Method not allowed', "{$request->method} is not allowed on {$request->path}.")
                ->withHeader('Allow', implode(', ', $allow));
        }
        return $handler($request, $params);
    }

    /** @return list<array{method: string, path: string}> */
    public function routes(): array
    {
        $out = [];
        foreach ($this->routes as $path => $methods) {
            foreach (array_keys($methods) as $method) {
                $out[] = ['method' => $method, 'path' => $path];
            }
        }
        return $out;
    }
}
