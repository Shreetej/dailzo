-- Migration: 050_onboarding_contacts.sql
-- Description: Trdin's calls and email reminders to partners who haven't
--   finished joining (admin Onboarding). One row per contact: a call with how
--   it went, or a reminder email with what was sent.
-- Apply: go run ./cmd/migrate -file migrations/050_onboarding_contacts.sql

CREATE TABLE IF NOT EXISTS onboarding_contacts (
    id          VARCHAR(64) PRIMARY KEY,
    user_id     VARCHAR(255) NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind        VARCHAR(16)  NOT NULL CHECK (kind IN ('call', 'reminder')),
    -- Calls only: will_finish | needs_help | not_interested | no_answer.
    outcome     VARCHAR(32)  CHECK (outcome IS NULL OR outcome IN ('will_finish', 'needs_help', 'not_interested', 'no_answer')),
    note        TEXT         NOT NULL DEFAULT '',
    -- Reminders only: where it went and what it said.
    sent_to     VARCHAR(255) NOT NULL DEFAULT '',
    subject     VARCHAR(200) NOT NULL DEFAULT '',
    message     TEXT         NOT NULL DEFAULT '',
    created_by  VARCHAR(255) NOT NULL,
    created_on  TIMESTAMP    NOT NULL DEFAULT localtimestamp
);

CREATE INDEX IF NOT EXISTS onboarding_contacts_user_idx ON onboarding_contacts (user_id, created_on DESC);
