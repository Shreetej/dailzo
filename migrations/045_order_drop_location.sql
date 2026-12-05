-- Migration: 045_order_drop_location.sql
-- Description: Where an order is delivered, as a map point.
--   The customer app sends the pin of the chosen address at checkout. With
--   the outlet's own pin it gives riders the distance from pickup to drop
--   on each delivery request. Older orders and addresses without a pin
--   leave these empty, and the request then shows no distance.
-- Apply: go run ./cmd/migrate -file migrations/045_order_drop_location.sql
-- Date: 2026-12-04

BEGIN;

ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS drop_lat DOUBLE PRECISION;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS drop_lng DOUBLE PRECISION;

COMMIT;
