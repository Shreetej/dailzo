-- Migration: 053_trace_actor.sql
-- Description: Which account a delivery history entry is about, where it
--   matters: the rider who said they're at the store, and the rider who
--   took the pickup photo. A photo pickup needs that same rider's arrival.
-- Apply: go run ./cmd/migrate -file migrations/053_trace_actor.sql

ALTER TABLE delivery_trace_events ADD COLUMN IF NOT EXISTS actor_id VARCHAR(255);

CREATE INDEX IF NOT EXISTS delivery_trace_events_order_status_idx ON delivery_trace_events (order_id, status);
