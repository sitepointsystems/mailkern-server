-- Initial passwords for accounts created by "Add member" (docs/PLAN.md, R2a and decision 13). Such an
-- account starts with a generated password, shown once to the person who added it, and this flag: while
-- it is set, a session of the account reaches only the "Choose your password" page (and GET /v1/me and
-- POST /v1/me/password over the API). Choosing a password clears it, and the initial password is dead.
-- Additive: existing accounts get 0 and are unchanged.
ALTER TABLE users ADD COLUMN IF NOT EXISTS must_change_password TINYINT(1) NOT NULL DEFAULT 0 AFTER password_hash;
