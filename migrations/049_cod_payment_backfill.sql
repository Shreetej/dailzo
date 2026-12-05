-- Migration: 049_cod_payment_backfill.sql
-- Description: Cash-on-delivery orders still open (not delivered or
--   cancelled) that never got a payment record, because the app's
--   follow-up call failed, get one now: the order total, waiting for the
--   rider to collect it. From now on the server records it when the order
--   is placed. Safe to run again: orders that have a payment are skipped.
-- Apply: go run ./cmd/migrate -file migrations/049_cod_payment_backfill.sql

INSERT INTO payments (id, order_id, user_id, amount, status, payment_date, created_on, last_updated_on,
                      method, gateway, currency, amount_captured, amount_refunded,
                      idempotency_key, is_cod)
SELECT 'PAYCOD' || o.id, o.id, o.user_id, o.total_amount, 'cod_pending', now(), now(), now(),
       'cod', 'cod', 'SAR', 0, 0, 'pay-' || o.id, true
FROM orders o
WHERE (lower(coalesce(o.payment_method, '')) = 'cod' OR lower(coalesce(o.payment_method, '')) LIKE '%cash%')
  AND lower(coalesce(o.status, '')) NOT IN ('delivered', 'cancelled')
  AND NOT EXISTS (SELECT 1 FROM payments p WHERE p.order_id = o.id)
ON CONFLICT DO NOTHING;
