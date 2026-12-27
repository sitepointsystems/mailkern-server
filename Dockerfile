# syntax=docker/dockerfile:1.7
#
# Mailkern image. One image runs every role: "web" (nginx in front of PHP-FPM, under supervisord),
# "worker" and "scheduler" (PHP CLI processes); docker/entrypoint.sh picks the role. The admin UI's
# stylesheet is built in a Node stage; Node is not in the final image. Targets:
#   app   (the default, last stage)  production: no dev dependencies, runs as the non-root user mailkern
#   test                             the same runtime plus dev dependencies, runs php bin/test

# 1. Composer dependencies, built with the official Composer image (this repository needs Composer 2.2+).
FROM composer:2@sha256:e9b7acaf51666397cca0df2e570b7e1bf01a3bb8154737244025b6e215baaa0e AS vendor-prod
WORKDIR /build
COPY composer.json composer.lock ./
RUN composer install --no-dev --no-scripts --no-autoloader --prefer-dist --no-interaction --ignore-platform-reqs
COPY src ./src
RUN composer dump-autoload --no-dev --optimize --classmap-authoritative

FROM composer:2@sha256:e9b7acaf51666397cca0df2e570b7e1bf01a3bb8154737244025b6e215baaa0e AS vendor-dev
WORKDIR /build
COPY composer.json composer.lock ./
RUN composer install --no-scripts --no-autoloader --prefer-dist --no-interaction --ignore-platform-reqs
COPY src ./src
COPY tests ./tests
RUN composer dump-autoload --optimize

# 2. The admin UI's assets: Tailwind builds the stylesheet from the templates; the script is copied as is.
# Node exists only in this stage; nothing from it runs in production.
FROM node:24-alpine@sha256:deb5d6677935319519001805859a80efb24b45a7e9e291f574809f3b938eba6f AS assets
WORKDIR /build
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund --ignore-scripts
COPY resources ./resources
COPY templates ./templates
COPY src/Ui ./src/Ui
RUN mkdir -p public/assets \
 && npx tailwindcss -i resources/css/app.css -o public/assets/app.css --minify \
 && cp resources/js/app.js public/assets/app.js

# 3. The runtime: PHP 8.5 FPM on Alpine with only the extensions the code uses. mbstring, openssl,
# sodium and PDO are compiled into the official image; pdo_mysql, pcntl (clean shutdown of the worker
# and scheduler on SIGTERM), gd (decoding and re-encoding profile pictures, work item #737: PNG, JPEG and
# WebP only) and redis are added here.
FROM php:8.5-fpm-alpine@sha256:5773ad51c021843cfb14c27c52b65ac090eb246ff49e46431379dee1b4cefe9c AS runtime
RUN apk add --no-cache nginx supervisor libpng libjpeg-turbo libwebp \
 && apk add --no-cache --virtual .build-deps $PHPIZE_DEPS linux-headers libpng-dev libjpeg-turbo-dev libwebp-dev \
 && docker-php-ext-configure gd --with-jpeg --with-webp \
 && docker-php-ext-install -j"$(nproc)" pdo_mysql pcntl gd \
 && pecl install redis \
 && docker-php-ext-enable redis \
 && apk del .build-deps \
 && rm -rf /tmp/pear \
 && addgroup -S -g 10001 mailkern \
 && adduser -S -D -H -u 10001 -G mailkern -s /sbin/nologin mailkern

COPY docker/php/php.ini            /usr/local/etc/php/conf.d/zz-mailkern.ini
COPY docker/php/fpm.conf           /usr/local/etc/php-fpm.d/zz-mailkern.conf
COPY docker/nginx/nginx.conf       /etc/nginx/nginx.conf
COPY docker/supervisor/web.conf    /etc/supervisor/web.conf
COPY docker/entrypoint.sh          /usr/local/bin/mailkern-entrypoint

WORKDIR /app
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/mailkern-entrypoint"]
CMD ["web"]

# 4. Tests: the runtime plus dev dependencies. Used by compose.local.yml's "tests" service and CI.
FROM runtime AS test
ENV MAILKERN_TEST_IN_CONTAINER=1 APP_ENV=test
COPY --from=vendor-dev /build/vendor ./vendor
COPY . .
COPY --from=assets /build/public/assets ./public/assets
RUN mkdir -p var/cache && chown -R mailkern:mailkern var && chmod 0755 bin/* /usr/local/bin/mailkern-entrypoint
USER mailkern
ENTRYPOINT []
CMD ["php", "bin/test"]

# 5. Production (default target).
FROM runtime AS app
ENV APP_ENV=production
COPY --from=vendor-prod /build/vendor ./vendor
COPY bin ./bin
COPY database ./database
COPY openapi ./openapi
COPY public ./public
COPY --from=assets /build/public/assets ./public/assets
COPY src ./src
COPY templates ./templates
COPY composer.json ./
RUN chmod 0755 bin/* /usr/local/bin/mailkern-entrypoint
USER mailkern
