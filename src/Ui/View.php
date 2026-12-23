<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Twig\Environment;
use Twig\Loader\FilesystemLoader;
use Twig\TwigFilter;
use Twig\TwigFunction;

/** Twig with autoescaping and strict variables; templates live in templates/. */
final class View
{
    private Environment $twig;

    /**
     * @param array<string, string> $protocolLabels the names of the protocols the mail server's extensions add, such as
     *                                              oldsync => Old Sync (#1427 S4)
     */
    public function __construct(string $templates, ?string $cache, array $protocolLabels = [])
    {
        $this->twig = new Environment(new FilesystemLoader($templates), [
            'cache' => $cache ?? false,
            'strict_variables' => true,
            'autoescape' => 'html',
        ]);
        $this->twig->addFilter(new TwigFilter('when', static function (?string $iso): string {
            if ($iso === null || $iso === '') {
                return '—';
            }
            return (new \DateTimeImmutable($iso))->setTimezone(new \DateTimeZone('UTC'))->format('j M Y, H:i') . ' UTC';
        }));
        // Every POST form's one-time token (Mailkern\Ui\FormOnce, work item #707): a fresh one each time a form is drawn.
        $this->twig->addFunction(new TwigFunction('form_once', static fn (): string => FormOnce::newToken()));
        // A DNS name that wraps only after a dot or a hyphen, never inside a label (QA report 23: "_domain key").
        $this->twig->addFilter(new TwigFilter('dns_name', static function (?string $name): string {
            $escaped = htmlspecialchars((string) $name, ENT_QUOTES | ENT_SUBSTITUTE | ENT_HTML5, 'UTF-8');
            return str_replace(['.', '-'], ['.<wbr>', '-<wbr>'], $escaped);
        }, ['is_safe' => ['html']]));
        // A size in the largest binary unit it fills (QA report 23: 1 GiB, not "1024 MiB").
        $this->twig->addFilter(new TwigFilter('bytes', self::bytes(...)));
        // A mailbox protocol as it is written everywhere else (QA report 23: CalDAV, not "CALDAV").
        $this->twig->addFilter(new TwigFilter('protocol', static fn (string $p): string => [
            'imap' => 'IMAP', 'pop3' => 'POP3', 'smtp' => 'SMTP', 'jmap' => 'JMAP', 'caldav' => 'CalDAV and CardDAV',
        ][$p] ?? $protocolLabels[$p] ?? strtoupper($p)));
        $this->twig->addFilter(new TwigFilter('local_input', static function (?string $iso): string {
            return $iso === null || $iso === '' ? '' : (new \DateTimeImmutable($iso))->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d\TH:i');
        }));
    }

    /** A size in the largest binary unit it fills (QA report 23: 1 GiB, not "1024 MiB"); also for help texts (#1550). */
    public static function bytes(int|float|null $bytes): string
    {
        if ($bytes === null) {
            return '';
        }
        $units = ['bytes', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
        $i = 0;
        $n = (float) $bytes;
        while ($n >= 1024 && $i < count($units) - 1) {
            $n /= 1024;
            $i++;
        }
        return ($i === 0 ? number_format($n) : rtrim(rtrim(number_format($n, 1), '0'), '.')) . ' ' . $units[$i];
    }

    /** @param array<string, mixed> $context */
    public function render(string $template, array $context = []): string
    {
        return $this->twig->render($template, $context);
    }
}
