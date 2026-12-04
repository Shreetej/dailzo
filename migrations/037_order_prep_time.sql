-- Migration: 037_order_prep_time.sql
-- Description: The kitchen's promise on each order.
--   prep_minutes  the preparation time the restaurant or store picked when it
--                 accepted the order (10, 15, 20, 30, 45 ...). It used to be
--                 asked for and thrown away.
--   accepted_at   when the order was accepted (moved to preparing), so the
--                 partner app counts cooking time from acceptance rather than
--                 from when the customer ordered.
-- Apply: go run ./cmd/migrate -file migrations/037_order_prep_time.sql
-- Date: 2026-12-02

BEGIN;

ALTER TABLE public.orders
    ADD COLUMN IF NOT EXISTS prep_minutes INTEGER,
    ADD COLUMN IF NOT EXISTS accepted_at  TIMESTAMP;

COMMIT;
