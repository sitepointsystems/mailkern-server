-- M5.7 (work item #450; the owner's yes to question 596): the client set-up SRV records of a mail domain (RFC 6186,
-- RFC 8314), shown on the domain page next to its MX, SPF and DMARC records and checked with them. Each points a
-- client at the shared client host (MAILSERVER_CLIENT_HOST) on an implicit TLS port: submission 465, IMAP 993 and
-- POP3 995. They are optional: a missing one does not make the domain incomplete. No row changes.
ALTER TABLE mail_domain_records MODIFY purpose ENUM('mx','spf','dmarc','srv_submissions','srv_imaps','srv_pop3s') NOT NULL;
