-- Migration: 040_dish_times.sql
-- Description: Dishes can be limited to set times (breakfast only, lunch on
--   weekdays). available_times holds {"slots":[{"from":"12:00","to":"16:00"}],
--   "days":["mon",...]} in the market's local time; NULL means whenever the
--   shop is open, which is every dish today.
-- Apply: go run ./cmd/migrate -file migrations/040_dish_times.sql
-- Date: 2026-12-02

BEGIN;

ALTER TABLE public.food_products ADD COLUMN IF NOT EXISTS available_times JSONB;

COMMIT;
