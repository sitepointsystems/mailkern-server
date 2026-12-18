-- M7.5c (work item #657): CalDAV logins (calendars, served by mk-mail behind the proxy) are a protocol of their own,
-- so a mailbox's calendars can be turned off without its JMAP (the decision to question 751). A new mailbox may use
-- it by default, as the other protocols, and every existing mailbox gets it too, except one that may use no
-- protocol at all: that one was shut out on purpose and stays so. Both statements can run again without harm.
ALTER TABLE mailboxes MODIFY COLUMN protocols SET('imap','pop3','smtp','jmap','caldav') NOT NULL DEFAULT 'imap,pop3,smtp,jmap,caldav';
UPDATE mailboxes SET protocols = CONCAT(protocols, ',caldav') WHERE protocols <> '' AND NOT FIND_IN_SET('caldav', protocols);
