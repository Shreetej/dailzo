-- Migration: 033_fix_food_categories.sql
-- Description: Two catalog mistakes that showed up in the customer app.
--   1. The QA item "Test Kitchen Special Thali" was filed under Burger, so
--      Dailzo Test Kitchen was listed as a restaurant serving Burger. A thali
--      belongs under North Indian.
--   2. There were two burger categories, "Burger" and "Burgers" (only The
--      Burger Beats used the second). Search and the category rows showed
--      Burger twice, each with half the burgers. Burgers is folded into
--      Burger and switched off.
-- Apply: go run ./cmd/migrate -file migrations/033_fix_food_categories.sql
-- Date: 2026-11-28

BEGIN;

UPDATE public.food_products
SET category_id = 'CATF_north_indian', last_updated_on = now()
WHERE id = 'PFtestkitchenitem00000000000000001' AND category_id = 'CATF_burger';

UPDATE public.food_products
SET category_id = 'CATF_burger', last_updated_on = now()
WHERE category_id = 'CATF_burgers';

UPDATE public.categories
SET is_active = false, last_updated_on = now()
WHERE id = 'CATF_burgers';

COMMIT;
