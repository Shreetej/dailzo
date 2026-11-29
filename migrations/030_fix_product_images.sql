-- Migration: 030_fix_product_images.sql
-- Description: Seeded products and restaurants pointed at image files that
--              were never bundled in the customer app (e.g. veg_momos.png),
--              so they showed a placeholder. Repoint the ones whose real
--              picture IS bundled under another file name. Products without
--              any bundled picture fall back to their category picture in
--              the app instead.
-- Apply: psql -h $DB_HOST -p $DB_PORT -U $DB_USER -d $DB_NAME -f migrations/030_fix_product_images.sql
-- Date: 2026-11-28

BEGIN;

UPDATE public.food_products AS p
SET image_url = v.image_url
FROM (VALUES
    ('PF76abe4b5feebb2a409c3112a5ca51283', 'assets/images/Chicken Fried Momos.jpg'),  -- Chicken Fried Momos
    ('PFd56172b956e132f50bc70cae47c9af47', 'assets/images/Veg Fried Momos.jpg'),  -- Veg Fried Momos
    ('PF7a23d368e843ef1868e8527356f8a904', 'assets/images/Paneer Momos.jpg'),  -- Paneer Momos
    ('PF397683b0cb892d9bbc8a7ec82f1fe9a4', 'assets/images/Cheese Momos.jpg'),  -- Cheese Momos
    ('PF7c060c7b0df45bcd16fb8b544f5ff692', 'assets/images/butterchicken.png'),  -- Butter Chicken
    ('PF53a260ed15a8490c83b965b73cfea4f5', 'assets/images/Coca cola.png'),  -- Coca-Cola
    ('PG199f74185409d0bbe815ee8105dc3454', 'assets/images/Coca cola.png'),  -- Coca Cola
    ('PF4496b2e927d03c6b7f1fb6ad28801d0c', 'assets/images/Cheeseburger.jpg'),  -- Cheeseburger
    ('PF24520d52a91e509fbcd621927163ab37', 'assets/images/Veggie Delight Burger.jpg'),  -- Veggie Delight Burger
    ('PF457175eb8234591997228919f86d5d9c', 'assets/images/Chicken Burger.jpg'),  -- Chicken Burger
    ('PF6e1001b07d542297f0d02c10d2dd57cd', 'assets/images/Fish Burger.jpg'),  -- Fish Burger
    ('PF3cc7b88831c6b30580fd4e55719de4ea', 'assets/images/Crispy Chicken Burger.jpg'),  -- Crispy Chicken Burger
    ('PG70c6ceeb9d59bdf5e97c6027acf15bef', 'assets/images/fanta.webp'),  -- Fanta
    ('PGb26bfd0c305a9c1d83eae71714cf28b7', 'assets/images/maaza.webp'),  -- Maaza
    ('PFe9fd693696c4463f09be96c4a5964c8b', 'assets/images/BBQ Burger.jpg'),  -- BBQ Burger
    ('PG93fb306948061e04043f3e3bf00952c3', 'assets/images/Red Bull.jpg'),  -- Red Bull
    ('PFa07fd0b115e1263bb851bb346681b924', 'assets/images/Tandoori Momos.jpg'),  -- Tandoori Momos
    ('PG6c9d592b0406f50534573f15a6f95359', 'assets/images/chocolateIcecream.jpg'),  -- Chocolate Icecream
    ('PGec8e879e870aafa8b21c239daab0e1e9', 'assets/images/strawberryIcecream.jpg'),  -- Strawberry Icecream
    ('PGf805a8c43697cc6de12fe11227cfd1b2', 'assets/images/kesarPistaIcecream.jpg'),  -- Kesar Pista Icecream
    ('PG7d41792fc1c2f08a2b4b39a558213e25', 'assets/images/Kaju Katli.jpg'),  -- Kaju Katli
    ('PF7b65724a7f0c5f2a1f800185c09b373b', 'assets/images/Classic Caesar Salad.jpg'),  -- Classic Caesar Salad
    ('PGb388a7dc885030cbd36d5b647161a79b', 'assets/images/vanillaIcecream.jpg'),  -- Vanilla Icecream
    ('PGf8ac28a26e8b3d5d17375a8c85bb40b5', 'assets/images/Strawberry.jpg'),  -- Strawberry
    ('PGf95ed54f92fcb60e875137508216229b', 'assets/images/Banana.jpg'),  -- Banana
    ('PGed2c20110cf92da7e5d39ea6805268f9', 'assets/images/Amul Paneer.avif'),  -- Amul Paneer
    ('PF9f97661a5475f4648148b5723952e3c6', 'assets/images/Veg Momos Platter.jpg'),  -- Momos Platter
    ('PG4926a68a52daf8f364632d03f967378d', 'assets/images/Veg Hakka Noodles.jpg'),  -- Hakka Noodles
    ('PG7beede65527794f85f3f2a075f77e930', 'assets/images/Pomegrante.jpg'),  -- Pomegranate
    ('PG56028d07b64eda15ea3ed7e9d07086d9', 'assets/images/Oranges.jpg')   -- Orange
) AS v(id, image_url)
WHERE TRIM(p.id) = v.id;

UPDATE public.restaurants AS r
SET image_path = v.image_path
FROM (VALUES
    ('Burger Point', 'assets/images/Burger Point.jpg'),
    ('Gupta Sandwich', 'assets/images/guptaSandwich.jpg'),
    ('Kolkata Rolls', 'assets/images/Kolkata Rolls.jpg'),
    ('Oho Shawarma', 'assets/images/ohoshawarma.jpg'),
    ('Temptation Chinese', 'assets/images/Temptation Chinese.jpg'),
    ('Frozon Bottle', 'assets/images/frozenbottle.jpg')
) AS v(name, image_path)
WHERE r.name = v.name;

COMMIT;
