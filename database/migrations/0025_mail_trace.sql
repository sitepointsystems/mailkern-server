-- M1.13 (work item #415): the mail trace in the control plane (docs/MAILSERVER.md, section 3).
--
-- mk-mail records every connection and message in its trace journal and posts the events to
-- POST /internal/v1/trace-events. Each event is first kept in mail_connection_events, the platform's table, keyed by
-- (trace_id, seq), so a repeated post adds nothing. As soon as a message is known to reach a tenant (a recipient it
-- accepted is one of the tenant's mailboxes, a copy was stored or quarantined for one, or the tenant's mailbox logged
-- in), the message's events and its connection's events are copied into mail_trace_events for that tenant, and the
-- message's own rows leave the platform table. A message to recipients in two tenants is copied once per tenant;
-- a tenant's query never reads another tenant's rows.
--
-- What stays in mail_connection_events is the connections themselves and what never reached a tenant (refused
-- before any accepted recipient: an unknown recipient, a scanner): a platform table without tenant_id
-- (CodeRulesTest::SYSTEM_TABLES), seen only by platform operators, kept 30 days.
--
-- Addresses are never in clear: address_hmac is the keyed HMAC of the lowercased address (Shared\Crypto\
-- LookupHasher, "email:"), for search by sender or recipient; address_enc is the address encrypted
-- (Shared\Crypto\Encryptor) with "mail_trace:<trace_id>:<seq>" sealed in as context. data holds the event's
-- fields as mk-mail sent them, which carry no address and no message body. message_id and outcome are copied out
-- of the data for the search.
--
-- mail_trace_events is append-only, like the audit events: nothing edits or deletes a row but
-- Retention\AppendOnlyPurge, after the tenant's trace_days (30 by default, never less). Erasing the tenant takes
-- its rows through the foreign key.
CREATE TABLE IF NOT EXISTS mail_connection_events (
    trace_id VARCHAR(40) NOT NULL,
    seq INT UNSIGNED NOT NULL,
    at DATETIME(6) NOT NULL,
    event VARCHAR(32) NOT NULL,
    -- the tenant the event itself names, found when it arrived; it decides where the trace is copied, never shown
    tenant_hint BIGINT UNSIGNED NULL,
    address_hmac VARCHAR(64) NULL,
    address_enc TEXT NULL,
    message_id VARCHAR(255) NULL,
    outcome VARCHAR(16) NULL,
    data LONGTEXT NOT NULL,
    received_at DATETIME(3) NOT NULL,
    PRIMARY KEY (trace_id, seq),
    KEY ix_mail_connection_events_at (at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS mail_trace_events (
    tenant_id BIGINT UNSIGNED NOT NULL,
    trace_id VARCHAR(40) NOT NULL,
    seq INT UNSIGNED NOT NULL,
    at DATETIME(6) NOT NULL,
    event VARCHAR(32) NOT NULL,
    address_hmac VARCHAR(64) NULL,
    address_enc TEXT NULL,
    message_id VARCHAR(255) NULL,
    outcome VARCHAR(16) NULL,
    data LONGTEXT NOT NULL,
    PRIMARY KEY (tenant_id, trace_id, seq),
    KEY ix_mail_trace_events_at (tenant_id, at),
    KEY ix_mail_trace_events_address (tenant_id, address_hmac, at),
    KEY ix_mail_trace_events_message_id (tenant_id, message_id),
    KEY ix_mail_trace_events_trace (trace_id),
    CONSTRAINT fk_mail_trace_events_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
