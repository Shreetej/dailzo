-- Migration: 058_discount_hours_notifications.sql
-- Description: Discounts that run only at certain hours, and a notifications
--              list every account can read back (canvas p19, Dec 2026).
-- Apply: go run ./cmd/migrate -file migrations/058_discount_hours_notifications.sql

--   * A discount can run only on some days and hours ("20% off, Sun–Thu,
--     3 to 6 PM"). Same JSON as a dish's times (food_products.available_times):
--       {"slots":[{"from":"15:00","to":"18:00"}],"days":["sun","mon"]}
--     NULL means whenever the store is open, as before.
ALTER TABLE discount_campaigns ADD COLUMN IF NOT EXISTS active_times JSONB;

--   * Every phone notification the server sends is kept here too, plus new
--     orders and complaints for the store, so the bell in the apps opens a
--     real list. kind: orders | money | customers | trdin.
CREATE TABLE IF NOT EXISTS user_notifications (
    id         VARCHAR(40)  PRIMARY KEY,
    user_id    VARCHAR(255) NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind       VARCHAR(20)  NOT NULL,
    title      TEXT         NOT NULL,
    body       TEXT         NOT NULL DEFAULT '',
    order_no   VARCHAR(40),
    created_on TIMESTAMP    NOT NULL DEFAULT localtimestamp,
    read_on    TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_user_notifications_user ON user_notifications (user_id, created_on DESC);
