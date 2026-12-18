<?php

declare(strict_types=1);

require dirname(__DIR__) . '/vendor/autoload.php';

// The integration suites get a fresh database for every run: dropped, created and migrated here, once.
// Only a database whose name ends in "_test" is ever dropped.
$name = (string) getenv('DB_NAME');
if (getenv('DB_HOST') !== false && getenv('DB_HOST') !== '') {
    if (!str_ends_with($name, '_test')) {
        fwrite(STDERR, "tests/bootstrap.php: DB_NAME must end in _test, got '$name'; refusing to drop it.\n");
        exit(1);
    }
    $server = new PDO(
        'mysql:host=' . getenv('DB_HOST') . ';port=' . (getenv('DB_PORT') ?: '3306') . ';charset=utf8mb4',
        (string) getenv('DB_USER'),
        (string) getenv('DB_PASSWORD'),
        [PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION],
    );
    $server->exec("DROP DATABASE IF EXISTS `$name`");
    $server->exec("CREATE DATABASE `$name` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci");
    $applied = Mailkern\Kernel\Services::fromEnvironment()->migrator()->migrate();
    if ($applied === []) {
        fwrite(STDERR, "tests/bootstrap.php: the fresh test database got no migrations.\n");
        exit(1);
    }
}
