-- Link a refund request to the order it is for, so the customer's refund
-- list can say which order (and restaurant) the money is coming back from.
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS order_id character varying;
CREATE INDEX IF NOT EXISTS refunds_order_id_idx ON refunds (order_id);
