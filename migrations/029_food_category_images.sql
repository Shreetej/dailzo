-- Migration: 029_food_category_images.sql
-- Description: Food categories had no image, so the customer app showed a
--              placeholder for every one. Point each top-level food category
--              at the matching illustration bundled in the customer app, the
--              same way grocery categories already reference app assets.
--              Only fills empty values, so an image set from admin is kept.
-- Apply: psql -h $DB_HOST -p $DB_PORT -U $DB_USER -d $DB_NAME -f migrations/029_food_category_images.sql
-- Date: 2026-11-28

BEGIN;

UPDATE public.categories AS c
SET image_url = v.image_url,
    last_updated_on = CURRENT_TIMESTAMP
FROM (VALUES
    ('CATF_beverage',     'assets/images/coffeeIcon.png'),
    ('CATF_biryani',      'assets/images/biryaniIcon.png'),
    ('CATF_breakfast',    'assets/images/purevegIcon.png'),
    ('CATF_burger',       'assets/images/burgerIcon.webp'),
    ('CATF_burgers',      'assets/images/burgerIcon.webp'),
    ('CATF_chinese',      'assets/images/chineseIcon.png'),
    ('CATF_dessert',      'assets/images/cakeIcon.png'),
    ('CATF_ice_cream',    'assets/images/icecreamIcon.png'),
    ('CATF_momos',        'assets/images/momosIcon.webp'),
    ('CATF_north_indian', 'assets/images/northindianIcon.png'),
    ('CATF_pav_bhaji',    'assets/images/pavbhajiIcon.png'),
    ('CATF_pizza',        'assets/images/pizzaIcon.png'),
    ('CATF_rolls',        'assets/images/rollsIcon.webp'),
    ('CATF_sandwich',     'assets/images/sandwichIcon.png'),
    ('CATF_shakes',       'assets/images/shakesIcon.png'),
    ('CATF_shawarma',     'assets/images/shawarmaIcon.png'),
    ('CATF_snacks',       'assets/images/noodlesIcon.png'),
    ('CATF_south_indian', 'assets/images/southindianIcon.png')
) AS v(id, image_url)
WHERE c.id = v.id
  AND (c.image_url IS NULL OR c.image_url = '');

COMMIT;
