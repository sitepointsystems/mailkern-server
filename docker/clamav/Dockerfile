# ClamAV for mk-mail's virus scanning (docs/VIRUS-SCANNING.md, section 6). The official image, pinned by tag and
# digest here and nowhere else; our settings are part of the image. ClamAV is a separate program (GPL-2.0) that
# mk-mail talks to over a socket.
# Keep it current: the signature mirror refuses releases past their end of life (section 7).
FROM clamav/clamav:1.5.5@sha256:46eb6eaa5c37f92e472b9347090a5bb09f6d2ed57a0fce36af0843ddea98eddd
COPY clamd.conf freshclam.conf /etc/clamav/
# Our start passes --checks to freshclam from this variable, as the image's /init does (1 when unset), which wins
# over Checks in freshclam.conf. 12 a day: every 2 hours.
ENV FRESHCLAM_CHECKS=12
# Our start in place of /init (#1183): it ends when clamd or freshclam ends, so Docker restarts the container.
COPY --chmod=0755 start.sh /usr/local/bin/mailkern-start
ENTRYPOINT ["/usr/local/bin/mailkern-start"]
