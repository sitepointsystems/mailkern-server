-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1774: a browser session can no longer become a device session. Between #1648 (0066) and #1774 a live
-- browser session became one, without an end, when a request with its cookie carried a Mailkern app's user agent, which
-- any client can write. A stolen session made so cannot be told from a real one, so each of them is signed out once.
--
-- Each was written to the audit log as mailbox.web_session_became_device, with the session's public id in
-- detail.session. The first statement marks exactly those sessions with an end in 1970, which no other session has, and
-- the second removes the marked ones, so the append-only audit log is only read. The person signs in again with the
-- password and has a device session. Devices that signed in with the password, and browser sessions, are not touched.
-- No table changes, and a second run finds nothing. Undo: database/rollbacks/0069_end_converted_device_sessions.sql.
UPDATE mailbox_web_sessions SET expires_at = '1970-01-01 00:00:00.000'
    WHERE kind = 'device' AND public_id IN (
        SELECT CONVERT(JSON_VALUE(detail, '$.session') USING utf8mb4) COLLATE utf8mb4_unicode_ci
        FROM audit_events WHERE action = 'mailbox.web_session_became_device'
    );
DELETE FROM mailbox_web_sessions WHERE kind = 'device' AND expires_at = '1970-01-01 00:00:00.000';
