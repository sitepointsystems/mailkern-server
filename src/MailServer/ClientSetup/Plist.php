<?php

declare(strict_types=1);

namespace Mailkern\MailServer\ClientSetup;

/**
 * An XML property list (Apple's plist 1.0) written the way Apple's own tools write it: one tab per level, the keys of
 * a dictionary in the order given. Values: string, int, bool, a list (array) and an array with string keys (dict).
 * Strings are escaped for XML and stripped of the control characters XML 1.0 cannot carry.
 */
final class Plist
{
    public const string HEADER = "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n"
        . "<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n"
        . "<plist version=\"1.0\">\n";

    /** @param array<string, mixed> $root */
    public static function encode(array $root): string
    {
        return self::HEADER . self::value($root, 0) . "\n</plist>\n";
    }

    private static function value(mixed $v, int $depth): string
    {
        $pad = str_repeat("\t", $depth);
        if (is_bool($v)) {
            return $pad . ($v ? '<true/>' : '<false/>');
        }
        if (is_int($v)) {
            return $pad . '<integer>' . $v . '</integer>';
        }
        if (is_string($v)) {
            return $pad . '<string>' . self::esc($v) . '</string>';
        }
        if (!is_array($v)) {
            throw new \InvalidArgumentException('A plist holds strings, integers, booleans, lists and dictionaries.');
        }
        if ($v === []) {
            return $pad . '<array/>';
        }
        $lines = [];
        if (array_is_list($v)) {
            $lines[] = $pad . '<array>';
            foreach ($v as $item) {
                $lines[] = self::value($item, $depth + 1);
            }
            $lines[] = $pad . '</array>';
            return implode("\n", $lines);
        }
        $lines[] = $pad . '<dict>';
        foreach ($v as $key => $item) {
            $lines[] = $pad . "\t<key>" . self::esc((string) $key) . '</key>';
            $lines[] = self::value($item, $depth + 1);
        }
        $lines[] = $pad . '</dict>';
        return implode("\n", $lines);
    }

    private static function esc(string $s): string
    {
        $s = (string) preg_replace('/[\x00-\x08\x0B\x0C\x0E-\x1F\x7F]/', '', mb_scrub($s, 'UTF-8'));
        return htmlspecialchars($s, ENT_XML1 | ENT_QUOTES, 'UTF-8');
    }
}
