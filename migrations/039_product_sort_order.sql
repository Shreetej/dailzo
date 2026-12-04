-- Migration: 039_product_sort_order.sql
-- Description: Partners can drag a category's dishes into the order customers
--   see (Menu -> category -> Reorder dishes). sort_order holds that position;
--   dishes nobody has reordered all stay 0 and keep sorting by name.
-- Apply: go run ./cmd/migrate -file migrations/039_product_sort_order.sql
-- Date: 2026-12-02

BEGIN;

ALTER TABLE public.food_products ADD COLUMN IF NOT EXISTS sort_order INTEGER NOT NULL DEFAULT 0;

COMMIT;
