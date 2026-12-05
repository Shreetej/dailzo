-- Migration: 047_rating_per_order.sql
-- Description: A customer rates the food and the delivery of an order they
--   received, once each. The server works out the store and the rider from
--   the order, so a rating can't be put on a store or rider the customer
--   never ordered from, or repeated to push an average up or down.
--   Rating the same order again changes the earlier rating.
-- Apply: go run ./cmd/migrate -file migrations/047_rating_per_order.sql

ALTER TABLE ratings ADD COLUMN IF NOT EXISTS order_id VARCHAR(255);

CREATE UNIQUE INDEX IF NOT EXISTS ratings_order_kind_uq
  ON ratings (order_id, entity_type)
  WHERE order_id IS NOT NULL;
