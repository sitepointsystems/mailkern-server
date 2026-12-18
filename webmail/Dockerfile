# SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
# SPDX-License-Identifier: AGPL-3.0-only
#
# The webmail image (work item #688, docs/OPERATIONS.md "Serve the web client"): nginx serving the web client's
# built files on plain HTTP port 8080, for the proxy that ends TLS for the mail host. install-bundle.sh picks the
# files: a release of the client repository (WEBMAIL_RELEASE_URL with WEBMAIL_RELEASE_SHA256, or a webmail-*.tgz in
# release/), otherwise the placeholder page. It runs as uid 101 (nginx) and writes only to /tmp, so the container's
# root can be read-only.
FROM nginx:1.30-alpine@sha256:f0727776f9401cbf050049551a438f4a5343b007220b14c9432af54a0bb9a849

ARG WEBMAIL_RELEASE_URL=""
ARG WEBMAIL_RELEASE_SHA256=""

# The image's own site and its start scripts (which rewrite files under /etc/nginx) are not used.
RUN rm -f /etc/nginx/conf.d/default.conf

COPY install-bundle.sh /tmp/install-bundle.sh
COPY placeholder/ /placeholder/
COPY release/ /release/
RUN WEBMAIL_RELEASE_URL="$WEBMAIL_RELEASE_URL" WEBMAIL_RELEASE_SHA256="$WEBMAIL_RELEASE_SHA256" sh /tmp/install-bundle.sh \
    && rm -rf /tmp/install-bundle.sh /placeholder /release

COPY nginx.conf /etc/nginx/nginx.conf
COPY security-headers.conf /etc/nginx/webmail/security-headers.conf
RUN nginx -t -c /etc/nginx/nginx.conf

USER 101:101
EXPOSE 8080
STOPSIGNAL SIGQUIT
HEALTHCHECK --interval=15s --timeout=5s --start-period=10s --retries=3 \
    CMD ["wget", "-q", "-O", "/dev/null", "http://127.0.0.1:8080/healthz"]
ENTRYPOINT []
CMD ["nginx", "-g", "daemon off;"]
