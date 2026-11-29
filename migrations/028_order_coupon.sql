-- Record the coupon on the order.
--
-- Coupons are now priced on the server from coupon_code (see
-- repository/coupon.go); the client-sent `discount` amount is no longer
-- accepted. Storing what was applied keeps an order's total explainable
-- (subtotal + fees + tax - discount + tip) and lets vendors and support see
-- which campaign paid for it.
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS discount_amount NUMERIC(10,2) NOT NULL DEFAULT 0;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS coupon_code     VARCHAR(50);
