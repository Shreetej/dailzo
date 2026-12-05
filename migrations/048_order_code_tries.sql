-- Migration: 048_order_code_tries.sql
-- Description: Wrong pickup and delivery codes a rider typed for an order.
--   After 5 wrong tries the code stops working for the rider and Trdin
--   support finishes the step, so the 4-digit codes can't be guessed.
-- Apply: go run ./cmd/migrate -file migrations/048_order_code_tries.sql

ALTER TABLE orders ADD COLUMN IF NOT EXISTS pickup_code_tries INT NOT NULL DEFAULT 0;
ALTER TABLE orders ADD COLUMN IF NOT EXISTS delivery_code_tries INT NOT NULL DEFAULT 0;
