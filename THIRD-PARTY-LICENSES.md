# Third-party licences

Made by `php bin/third-party-licenses` from the lock files, the Dockerfiles and the compose files. Do not edit it by
hand. It is an inventory, not legal advice.

Mailkern itself is AGPL-3.0-only with an enterprise licence available on request ([LICENSING.md](LICENSING.md)).

## Flags

No library that is part of Mailkern (Composer, npm, Go) is without a licence, has a licence that cannot be combined with AGPL-3.0, or forbids competing use.

To read before publishing or signing:

- **php** (PHP-3.01): The PHP licence is not GPL-compatible in the FSF's view. Mailkern's scripts run on the interpreter and ship no PHP source of it, so this is recorded as a question for the lawyer, not as a known conflict. The image's PHP is also linked with GNU readline (GPL-3.0-or-later), as the official image is published.
- **golang** (BSD-3-Clause): The BSD notice of Go must go with a distributed binary.
- **mariadb** (GPL-2.0-only): GPL-2.0-only code cannot be combined into an AGPL work. Mailkern contains none of the server and uses no MariaDB client library (PHP's mysqlnd is built into PHP).
- **redis** (RSALv2 OR SSPL-1.0 OR AGPL-3.0-only): Two of the three choices (RSALv2, SSPL) forbid or burden offering Redis as a service. Take it under AGPL-3.0-only, the third choice of Redis 8.
- **nginx** (BSD-2-Clause): Its Alpine base holds busybox (GPL-2.0-only) as a separate program beside nginx (aggregation): whoever distributes the image must meet its licence (offer the source).
- **Alpine system packages** under terms that cannot be combined with AGPL-3.0, shipped in the PHP image as separate programs beside Mailkern (aggregation): alpine-baselayout, alpine-baselayout-data, apk-tools, busybox, busybox-binsh, libapk, scanelf, ssl_client, supervisor, supervisor-pyc. Whoever distributes the image must meet their licences (for the GPL, offer the source).
- **Copyleft libraries** (MPL-2.0, build only): `lightningcss`, `lightningcss-android-arm64`, `lightningcss-darwin-arm64`, `lightningcss-darwin-x64`, `lightningcss-freebsd-x64`, `lightningcss-linux-arm-gnueabihf`, `lightningcss-linux-arm64-gnu`, `lightningcss-linux-arm64-musl`, `lightningcss-linux-x64-gnu`, `lightningcss-linux-x64-musl`, `lightningcss-win32-arm64-msvc`, `lightningcss-win32-x64-msvc`. Not shipped inside Mailkern, so the enterprise licence is not affected.

## PHP packages (composer.lock)

| Package | Version | Licence | Use |
|---|---|---|---|
| aws/aws-crt-php | v1.2.7 | Apache-2.0 | shipped |
| aws/aws-sdk-php | 3.411.1 | Apache-2.0 | shipped |
| guzzlehttp/guzzle | 8.8.1 | MIT | shipped |
| guzzlehttp/promises | 3.2.0 | MIT | shipped |
| guzzlehttp/psr7 | 3.8.0 | MIT | shipped |
| mtdowling/jmespath.php | 2.11.0 | MIT | shipped |
| myclabs/deep-copy | 1.14.0 | MIT | tests only |
| nikic/php-parser | v5.10.0 | BSD-3-Clause | tests only |
| opis/json-schema | 2.6.3 | Apache-2.0 | shipped |
| opis/string | 2.2.0 | Apache-2.0 | shipped |
| opis/uri | 1.2.0 | Apache-2.0 | shipped |
| phar-io/manifest | 2.0.4 | BSD-3-Clause | tests only |
| phar-io/version | 3.2.1 | BSD-3-Clause | tests only |
| phpunit/php-code-coverage | 14.5.2 | BSD-3-Clause | tests only |
| phpunit/php-file-iterator | 7.0.2 | BSD-3-Clause | tests only |
| phpunit/php-invoker | 7.0.0 | BSD-3-Clause | tests only |
| phpunit/php-text-template | 6.0.1 | BSD-3-Clause | tests only |
| phpunit/php-timer | 9.0.0 | BSD-3-Clause | tests only |
| phpunit/phpunit | 13.4.8 | BSD-3-Clause | tests only |
| psr/http-client | 1.0.3 | MIT | shipped |
| psr/http-factory | 1.1.0 | MIT | shipped |
| psr/http-message | 2.0 | MIT | shipped |
| sebastian/cli-parser | 5.0.1 | BSD-3-Clause | tests only |
| sebastian/comparator | 8.4.0 | BSD-3-Clause | tests only |
| sebastian/complexity | 6.0.0 | BSD-3-Clause | tests only |
| sebastian/diff | 9.0.1 | BSD-3-Clause | tests only |
| sebastian/environment | 9.3.3 | BSD-3-Clause | tests only |
| sebastian/exporter | 8.2.1 | BSD-3-Clause | tests only |
| sebastian/file-filter | 1.0.0 | BSD-3-Clause | tests only |
| sebastian/git-state | 1.1.0 | BSD-3-Clause | tests only |
| sebastian/global-state | 9.0.1 | BSD-3-Clause | tests only |
| sebastian/lines-of-code | 5.0.2 | BSD-3-Clause | tests only |
| sebastian/object-enumerator | 8.1.0 | BSD-3-Clause | tests only |
| sebastian/object-reflector | 6.1.0 | BSD-3-Clause | tests only |
| sebastian/recursion-context | 8.0.1 | BSD-3-Clause | tests only |
| sebastian/type | 7.0.2 | BSD-3-Clause | tests only |
| sebastian/version | 7.1.0 | BSD-3-Clause | tests only |
| staabm/side-effects-detector | 1.0.5 | MIT | tests only |
| symfony/deprecation-contracts | v3.8.1 | MIT | shipped |
| symfony/filesystem | v8.2.0 | MIT | shipped |
| symfony/polyfill-ctype | v1.37.0 | MIT | shipped |
| symfony/polyfill-mbstring | v1.43.3 | MIT | shipped |
| symfony/polyfill-php80 | v1.43.0 | MIT | shipped |
| symfony/polyfill-php82 | v1.43.0 | MIT | shipped |
| symfony/yaml | v8.2.0 | MIT | shipped |
| twig/twig | v3.32.1 | BSD-3-Clause | shipped |

## npm packages (package-lock.json)

| Package | Version | Licence | Use |
|---|---|---|---|
| @emnapi/core | 1.11.3 | MIT | build only |
| @emnapi/runtime | 1.11.3 | MIT | build only |
| @emnapi/wasi-threads | 1.2.3 | MIT | build only |
| @jridgewell/gen-mapping | 0.3.13 | MIT | build only |
| @jridgewell/remapping | 2.3.5 | MIT | build only |
| @jridgewell/resolve-uri | 3.1.3 | MIT | build only |
| @jridgewell/sourcemap-codec | 1.6.0 | MIT | build only |
| @jridgewell/trace-mapping | 0.3.31 | MIT | build only |
| @napi-rs/wasm-runtime | 1.2.2 | MIT | build only |
| @parcel/watcher | 2.6.0 | MIT | build only |
| @parcel/watcher-android-arm64 | 2.6.0 | MIT | build only |
| @parcel/watcher-darwin-arm64 | 2.6.0 | MIT | build only |
| @parcel/watcher-darwin-x64 | 2.6.0 | MIT | build only |
| @parcel/watcher-freebsd-x64 | 2.6.0 | MIT | build only |
| @parcel/watcher-linux-arm-glibc | 2.6.0 | MIT | build only |
| @parcel/watcher-linux-arm-musl | 2.6.0 | MIT | build only |
| @parcel/watcher-linux-arm64-glibc | 2.6.0 | MIT | build only |
| @parcel/watcher-linux-arm64-musl | 2.6.0 | MIT | build only |
| @parcel/watcher-linux-x64-glibc | 2.6.0 | MIT | build only |
| @parcel/watcher-linux-x64-musl | 2.6.0 | MIT | build only |
| @parcel/watcher-win32-arm64 | 2.6.0 | MIT | build only |
| @parcel/watcher-win32-x64 | 2.6.0 | MIT | build only |
| @tailwindcss/cli | 4.3.5 | MIT | build only |
| @tailwindcss/node | 4.3.5 | MIT | build only |
| @tailwindcss/oxide | 4.3.5 | MIT | build only |
| @tailwindcss/oxide-android-arm64 | 4.3.5 | MIT | build only |
| @tailwindcss/oxide-darwin-arm64 | 4.3.5 | MIT | build only |
| @tailwindcss/oxide-darwin-x64 | 4.3.5 | MIT | build only |
| @tailwindcss/oxide-freebsd-x64 | 4.3.5 | MIT | build only |
| @tailwindcss/oxide-linux-arm-gnueabihf | 4.3.5 | MIT | build only |
| @tailwindcss/oxide-linux-arm64-gnu | 4.3.5 | MIT | build only |
| @tailwindcss/oxide-linux-arm64-musl | 4.3.5 | MIT | build only |
| @tailwindcss/oxide-linux-x64-gnu | 4.3.5 | MIT | build only |
| @tailwindcss/oxide-linux-x64-musl | 4.3.5 | MIT | build only |
| @tailwindcss/oxide-wasm32-wasi | 4.3.5 | MIT | build only |
| @tailwindcss/oxide-win32-arm64-msvc | 4.3.5 | MIT | build only |
| @tailwindcss/oxide-win32-x64-msvc | 4.3.5 | MIT | build only |
| @tybys/wasm-util | 0.10.3 | MIT | build only |
| detect-libc | 2.1.2 | Apache-2.0 | build only |
| enhanced-resolve | 5.27.1 | MIT | build only |
| graceful-fs | 4.2.12 | BlueOak-1.0.0 | build only |
| is-extglob | 2.1.1 | MIT | build only |
| is-glob | 4.0.3 | MIT | build only |
| jiti | 2.7.0 | MIT | build only |
| lightningcss | 1.33.0 | MPL-2.0 | build only |
| lightningcss-android-arm64 | 1.33.0 | MPL-2.0 | build only |
| lightningcss-darwin-arm64 | 1.33.0 | MPL-2.0 | build only |
| lightningcss-darwin-x64 | 1.33.0 | MPL-2.0 | build only |
| lightningcss-freebsd-x64 | 1.33.0 | MPL-2.0 | build only |
| lightningcss-linux-arm-gnueabihf | 1.33.0 | MPL-2.0 | build only |
| lightningcss-linux-arm64-gnu | 1.33.0 | MPL-2.0 | build only |
| lightningcss-linux-arm64-musl | 1.33.0 | MPL-2.0 | build only |
| lightningcss-linux-x64-gnu | 1.33.0 | MPL-2.0 | build only |
| lightningcss-linux-x64-musl | 1.33.0 | MPL-2.0 | build only |
| lightningcss-win32-arm64-msvc | 1.33.0 | MPL-2.0 | build only |
| lightningcss-win32-x64-msvc | 1.33.0 | MPL-2.0 | build only |
| magic-string | 1.4.5 | MIT | build only |
| mri | 1.2.0 | MIT | build only |
| node-addon-api | 7.1.1 | MIT | build only |
| picocolors | 1.1.1 | ISC | build only |
| picomatch | 4.0.7 | MIT | build only |
| source-map-js | 1.3.0 | BSD-3-Clause | build only |
| tailwindcss | 4.3.5 | MIT | build only |
| tapable | 2.3.4 | MIT | build only |
| tslib | 2.8.1 | 0BSD | build only |

## Go modules (mailserver/go.mod)

None: the mail server uses the Go standard library only (BSD-3-Clause, see the golang image below).

## Protocols under others' patents

- **Exchange ActiveSync** (Microsoft): implemented in `mailserver/extensions/activesync`, Mailkern's own code from Microsoft's published specifications, and off by default for every mailbox. Using ActiveSync is at your own risk: Microsoft holds patents on the ActiveSync protocol, and you should obtain a licence from Microsoft before you use it. Mailkern holds no licence from Microsoft for ActiveSync, and the AGPL gives you none.

## Container images

| Image | Licence of its main program | Use | Note |
|---|---|---|---|
| `axllent/mailpit:v1.27` | MIT | local development only (captures test mail) |  |
| `composer:2` | MIT | build stage only (installs the PHP dependencies) |  |
| `golang:1.27.5-alpine3.24` | BSD-3-Clause | builds mk-mail and mk-admin; the Go standard library is linked into both | The BSD notice of Go must go with a distributed binary. |
| `mariadb:12.3` | GPL-2.0-only | the database, a separate program reached over its network protocol | GPL-2.0-only code cannot be combined into an AGPL work. Mailkern contains none of the server and uses no MariaDB client library (PHP's mysqlnd is built into PHP). |
| `nginx:1.30-alpine` | BSD-2-Clause | serves the web client's static files (the webmail container), a separate program | Its Alpine base holds busybox (GPL-2.0-only) as a separate program beside nginx (aggregation): whoever distributes the image must meet its licence (offer the source). |
| `node:24-alpine` | MIT | build stage only (builds the stylesheet) |  |
| `php:8.5-fpm-alpine` | PHP-3.01 | runtime of the web, worker and scheduler containers | The PHP licence is not GPL-compatible in the FSF's view. Mailkern's scripts run on the interpreter and ship no PHP source of it, so this is recorded as a question for the lawyer, not as a known conflict. The image's PHP is also linked with GNU readline (GPL-3.0-or-later), as the official image is published. |
| `redis:8.10-alpine` | RSALv2 OR SSPL-1.0 OR AGPL-3.0-only | rate limits and wake-ups, a separate program reached over its network protocol | Two of the three choices (RSALv2, SSPL) forbid or burden offering Redis as a service. Take it under AGPL-3.0-only, the third choice of Redis 8. |

## Code and data outside the lock files

| Name | Licence | Where |
|---|---|---|
| phpredis (PECL redis, version not pinned) | PHP-3.01 | PHP extension compiled into the runtime image |
| pdo_mysql and pcntl (PHP's own extensions) | PHP-3.01 | compiled into the runtime image |
| CA certificate bundle (Alpine ca-certificates) | MPL-2.0 AND MIT | copied into the mk-mail image |
| Tailwind CSS base styles | MIT | part of the built stylesheet, public/assets/app.css |
| Unicode CLDR windowsZones (release-49), the Windows-to-IANA time zone table | Unicode-3.0 | data in mk-mail, mailserver/ical/windowszones.go (made by bin/windows-zones) |

No font files, icon sets or images by others are in the repository: the style names the font Inter and falls back to the system's when it is not installed.

## System packages of the PHP runtime image

| Package | Version | Licence | Note |
|---|---|---|---|
| acl-libs | 2.3.2-r1 | LGPL-2.1-or-later AND GPL-2.0-or-later |  |
| alpine-baselayout | 3.8.0-r0 | GPL-2.0-only | not combinable: separate program, not part of Mailkern |
| alpine-baselayout-data | 3.8.0-r0 | GPL-2.0-only | not combinable: separate program, not part of Mailkern |
| alpine-keys | 2.6-r0 | MIT |  |
| alpine-release | 3.25.0-r0 | MIT |  |
| apk-tools | 3.0.11-r0 | GPL-2.0-only | not combinable: separate program, not part of Mailkern |
| argon2-libs | 20190702-r5 | Apache-2.0 OR CC0-1.0 |  |
| brotli-libs | 1.2.1-r0 | MIT |  |
| busybox | 1.38.0-r9 | GPL-2.0-only | not combinable: separate program, not part of Mailkern |
| busybox-binsh | 1.38.0-r9 | GPL-2.0-only | not combinable: separate program, not part of Mailkern |
| c-ares | 1.34.9-r0 | MIT |  |
| ca-certificates | 20261020-r0 | MPL-2.0 AND MIT |  |
| ca-certificates-bundle | 20261020-r0 | MPL-2.0 AND MIT |  |
| curl | 8.23.0-r0 | curl |  |
| gnu-libiconv-libs | 1.18-r0 | LGPL-2.1-or-later |  |
| libapk | 3.0.11-r0 | GPL-2.0-only | not combinable: separate program, not part of Mailkern |
| libbz2 | 1.0.8-r6 | bzip2-1.0.6 |  |
| libcrypto3 | 3.5.10-r0 | Apache-2.0 |  |
| libcurl | 8.23.0-r0 | curl |  |
| libexpat | 2.11.0-r0 | MIT |  |
| libffi | 3.8.3-r0 | MIT |  |
| libgcc | 15.2.0-r9 | GPL-2.0-or-later AND LGPL-2.1-or-later |  |
| libidn2 | 2.3.8-r0 | GPL-2.0-or-later OR LGPL-3.0-or-later |  |
| libjpeg-turbo | 3.1.3-r0 | BSD-3-Clause AND IJG AND Zlib |  |
| libncursesw | 6.6_p20261114-r0 | X11 |  |
| libpanelw | 6.6_p20261114-r0 | X11 |  |
| libpng | 1.6.59-r0 | Libpng |  |
| libpsl | 0.21.5-r3 | MIT |  |
| libsharpyuv | 1.6.0-r0 | BSD-3-Clause |  |
| libsodium | 1.0.22-r0 | ISC |  |
| libssl3 | 3.5.10-r0 | Apache-2.0 |  |
| libstdc++ | 15.2.0-r9 | GPL-2.0-or-later AND LGPL-2.1-or-later |  |
| libunistring | 1.4.2-r0 | GPL-2.0-or-later OR LGPL-3.0-or-later |  |
| libwebp | 1.6.0-r0 | BSD-3-Clause |  |
| libxml2 | 2.13.9-r5 | MIT |  |
| mpdecimal | 4.0.1-r0 | BSD-2-Clause |  |
| musl | 1.2.6-r7 | MIT |  |
| musl-utils | 1.2.6-r7 | MIT AND BSD-2-Clause AND GPL-2.0-or-later |  |
| ncurses-terminfo-base | 6.6_p20261114-r0 | X11 |  |
| nghttp2-libs | 1.71.0-r0 | MIT |  |
| nginx | 1.30.8-r4 | BSD-2-Clause |  |
| oniguruma | 6.9.10-r0 | BSD-2-Clause |  |
| openssl | 3.5.10-r0 | Apache-2.0 |  |
| pcre2 | 10.49-r0 | BSD-3-Clause |  |
| py3-packaging | 26.3-r0 | Apache-2.0 AND BSD-2-Clause |  |
| py3-packaging-pyc | 26.3-r0 | Apache-2.0 AND BSD-2-Clause |  |
| py3-parsing | 3.3.3-r0 | MIT |  |
| py3-parsing-pyc | 3.3.3-r0 | MIT |  |
| py3-setuptools | 84.0.0-r0 | MIT |  |
| py3-setuptools-pyc | 84.0.0-r0 | MIT |  |
| pyc | 3.14.11-r0 | PSF-2.0 |  |
| python3 | 3.14.11-r0 | PSF-2.0 |  |
| python3-pyc | 3.14.11-r0 | PSF-2.0 |  |
| python3-pycache-pyc0 | 3.14.11-r0 | PSF-2.0 |  |
| readline | 8.3.3-r1 | GPL-3.0-or-later |  |
| scanelf | 1.3.11-r0 | GPL-2.0-only | not combinable: separate program, not part of Mailkern |
| sqlite-libs | 3.54.1-r0 | blessing |  |
| ssl_client | 1.38.0-r9 | GPL-2.0-only | not combinable: separate program, not part of Mailkern |
| supervisor | 4.3.0-r1 | BSD-4-Clause AND BSD-3-Clause-Clear | not combinable: separate program, not part of Mailkern |
| supervisor-pyc | 4.3.0-r1 | BSD-4-Clause AND BSD-3-Clause-Clear | not combinable: separate program, not part of Mailkern |
| tar | 1.35-r5 | GPL-3.0-or-later |  |
| xz | 5.8.5-r0 | GPL-2.0-or-later AND 0BSD AND Public-Domain AND LGPL-2.1-or-later |  |
| xz-libs | 5.8.5-r0 | GPL-2.0-or-later AND 0BSD AND Public-Domain AND LGPL-2.1-or-later |  |
| zlib | 1.4-r0 | Zlib |  |
| zstd-libs | 1.6.0-r1 | BSD-3-Clause OR GPL-2.0-or-later |  |
