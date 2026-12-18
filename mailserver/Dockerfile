# The mail server's image (docs/MAILSERVER.md, sections 1 and 7; M0 slice 3).
#
#   toolchain  the official Go image the owner approved on 2026-12-05 (question 350). Its tag and digest are
#              written here and nowhere else: compose.local.yml's tests-go service builds this stage, and
#              `php bin/test --go` runs the Go tests in it.
#   race       the toolchain with a C compiler, for `php bin/test --go-race` only (#1143): Go's race detector needs
#              cgo. Local only: no other stage is built from it, so the binaries and the runtime never see it, and
#              no CI job runs it. It is the one stage with system packages, and the one that downloads while it is
#              built: gcc and musl-dev from Alpine's package index, pinned to their alpine 3.24 versions.
#   build      compiles mk-mail and mk-admin: static, no cgo, no network, standard library only.
#   runtime    scratch: the two binaries, the CA bundle and a passwd line for uid 10001. No shell, no package
#              manager, nothing else. It runs as 10001 and writes nothing to its root filesystem, so it runs
#              with a read-only one.

FROM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS toolchain
# Offline and reproducible: no cgo, no toolchain download, no module download (the module has no dependency,
# DEPENDENCIES.md), no VCS stamping, no file paths of the build machine in the binaries.
ENV CGO_ENABLED=0 \
    GOTOOLCHAIN=local \
    GOPROXY=off \
    GOFLAGS="-mod=readonly -buildvcs=false -trimpath"
WORKDIR /src

FROM toolchain AS race
RUN apk add --no-cache gcc=15.2.0-r5 musl-dev=1.2.6-r3
ENV CGO_ENABLED=1

FROM toolchain AS build
COPY go.* ./
COPY cmd ./cmd
COPY server ./server
COPY ext ./ext
COPY extensions ./extensions
COPY applenote ./applenote
COPY ical ./ical
COPY imip ./imip
COPY mailtext ./mailtext
COPY mimeparse ./mimeparse
COPY sendas ./sendas
COPY vcard ./vcard
COPY internal ./internal
RUN go build -ldflags="-s -w" -o /out/mk-mail ./cmd/mk-mail \
 && go build -ldflags="-s -w" -o /out/mk-admin ./cmd/mk-admin \
 && mkdir -p /out/etc /out/var/lib/mailkern-mail \
 && chmod 0700 /out/var/lib/mailkern-mail \
 && echo 'mkmail:x:10001:10001:mk-mail:/nonexistent:/nonexistent' > /out/etc/passwd \
 && echo 'mkmail:x:10001:' > /out/etc/group

FROM scratch AS runtime
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/etc/passwd /out/etc/group /etc/
COPY --from=build /out/mk-mail /out/mk-admin /
# The store's root (MK_MAIL_STORE_DIR): empty and owned by the daemon, so a named volume mounted here (docker-compose.yml,
# #646) starts with this owner and mode. Without a volume the read-only root keeps it unwritable, as before.
COPY --from=build --chown=10001:10001 /out/var/lib/mailkern-mail /var/lib/mailkern-mail
USER 10001:10001
# The internal port only (/healthz now; the internal API later). Mail ports arrive with M1.
EXPOSE 8025
# No shell in scratch: the binary checks itself (mk-mail healthcheck dials 127.0.0.1:8025/healthz).
HEALTHCHECK --interval=5s --timeout=5s --start-period=5s --retries=3 CMD ["/mk-mail", "healthcheck"]
STOPSIGNAL SIGTERM
ENTRYPOINT ["/mk-mail"]
CMD ["serve"]
