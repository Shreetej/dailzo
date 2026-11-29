-- Migration: 031_fix_grocery_category_images.sql
-- Description: Several top-level grocery categories pointed at image files the
--              customer app never bundled (e.g. chipsnamkeens.png), so their
--              tiles showed a placeholder. Point them at the matching picture
--              the app does bundle. Categories with no bundled picture (Health
--              Care, Baby Care, Top Brands) are left as-is; the app falls back
--              to a product picture from the category.
-- Apply: psql -h $DB_HOST -p $DB_PORT -U $DB_USER -d $DB_NAME -f migrations/031_fix_grocery_category_images.sql
-- Date: 2026-11-28

BEGIN;

UPDATE public.categories AS c
SET image_url = v.image_url,
    last_updated_on = CURRENT_TIMESTAMP
FROM (VALUES
    ('CATG_chips_and_namkeens',      'assets/images/Snacks.jpg'),
    ('CATG_instant_and_frozen_food', 'assets/images/instantfrozen.png'),
    ('CATG_ice_cream',               'assets/images/icecreamIcon.png'),
    ('CATG_chocolates_and_sweets',   'assets/images/cakeIcon.png'),
    ('CATG_bath_and_body',           'assets/images/Bath & Beauty.jpg'),
    ('CATG_hair_care',               'assets/images/h&ssmoothsilkybrandimage4.jpg'),
    ('CATG_skincare_and_beauty',     'assets/images/Skincare.jpg'),
    ('CATG_cold_drink_and_juices',   'assets/images/juices.png'),
    ('CATG_oral_care',               'assets/images/Oral care.jpg')
) AS v(id, image_url)
WHERE c.id = v.id;

COMMIT;
