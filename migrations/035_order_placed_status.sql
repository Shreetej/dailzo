-- Migration: 035_order_placed_status.sql
-- Description: New orders now start with delivery_status 'placed' (waiting for
--   the restaurant or store to confirm) instead of 'preparing'. The vendor's
--   confirm (status 'preparing') moves them on. Orders the vendor never
--   confirmed (status still 'pending') showed "Preparing" to the customer;
--   set them to 'placed' too.
--   Also names the seller on orders saved without one (mixed food +
--   grocery carts restored from the server sent no name): the restaurant,
--   or for grocery-only orders the grocery store.
-- Apply: go run ./cmd/migrate -file migrations/035_order_placed_status.sql
-- Date: 2026-12-01

BEGIN;

UPDATE public.orders
SET delivery_status = 'placed', last_updated_on = now()
WHERE status = 'pending' AND delivery_status = 'preparing';

UPDATE public.orders AS o
SET restaurant_name = r.name, last_updated_on = now()
FROM public.restaurants AS r
WHERE r.id = o.restaurant_id AND coalesce(o.restaurant_name, '') = '';

UPDATE public.orders AS o
SET restaurant_name = g.store_name, last_updated_on = now()
FROM public.grocery_profiles AS g
WHERE g.id = o.outlet_id AND o.restaurant_id IS NULL
  AND coalesce(o.restaurant_name, '') = '' AND coalesce(g.store_name, '') <> '';

COMMIT;
