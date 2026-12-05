-- Migration: 051_auth_throttle.sql
-- Description: Attempts at sign-in, sign-in codes and password resets, counted
--   by the email, phone or account id typed, whether or not an account exists,
--   so the limits answer the same for both and can't reveal which emails or
--   phones have accounts. Only a hash of what was typed is kept, and rows are
--   removed a day after they're made.
-- Apply: go run ./cmd/migrate -file migrations/051_auth_throttle.sql

CREATE TABLE IF NOT EXISTS auth_throttle (
    id          BIGSERIAL PRIMARY KEY,
    action      VARCHAR(16) NOT NULL,
    key_hash    CHAR(64)    NOT NULL,
    created_on  TIMESTAMP   NOT NULL DEFAULT localtimestamp
);

CREATE INDEX IF NOT EXISTS auth_throttle_key_idx ON auth_throttle (action, key_hash, created_on);
CREATE INDEX IF NOT EXISTS auth_throttle_age_idx ON auth_throttle (created_on);
