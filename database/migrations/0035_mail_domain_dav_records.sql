-- Work item #728: the calendar and contacts discovery records of a mail domain (RFC 6764), shown on the domain page
-- next to the mail SRV records and checked with them: `_caldavs._tcp` and `_carddavs._tcp` SRV records pointing at the
-- shared client host (MAILSERVER_CLIENT_HOST) on 443, and a TXT record at each of those names with the context path
-- (`path=/dav/`). They are optional, like the mail SRV records: a missing one does not make the domain incomplete.
-- No row changes.
ALTER TABLE mail_domain_records MODIFY purpose ENUM('mx','spf','dmarc','srv_submissions','srv_imaps','srv_pop3s','srv_caldavs','txt_caldavs','srv_carddavs','txt_carddavs') NOT NULL;
