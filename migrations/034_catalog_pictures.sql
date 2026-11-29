-- Migration: 034_catalog_pictures.sql
-- Description: Product pictures come from the server, not the app.
--   Pictures live in the object storage bucket under catalog/products/ and
--   are served by GET /api/v1/media/<key>. image_url holds that path without
--   a host, so each app puts its own API address in front. Vendors' new
--   pictures go to product/<user>/ through POST /uploads (purpose=product).
--   - Products seen on first screens get openly licensed pictures (credits
--     in docs/catalog-picture-credits.md); before, every burger looked the
--     same and a few showed the wrong food.
--   - Pictures that were bundled in the customer app move to the bucket.
--   - Paths to files that never existed are cleared, so the app shows the
--     category picture, which is what it showed already.
--   Also fixes the product name "Coco-Cola".
--   Needs the bucket objects uploaded by the picture import (they are in the
--   dailzouploads bucket).
-- Apply: go run ./cmd/migrate -file migrations/034_catalog_pictures.sql
-- Date: 2026-11-29

BEGIN;

UPDATE public.food_products AS p
SET image_url = v.image_url, last_updated_on = now()
FROM (VALUES
    ('PF0062379a4b7b054953e4f845b32420bd', '/api/v1/media/catalog/products/7501deccb3175f5edb3a.jpg'),  -- Mutton Momos
    ('PF094120f0633975ae73af6add5a8aa46d', '/api/v1/media/catalog/products/1e5c3ba6f8d13ab5037e.jpg'),  -- Chicken Nuggets
    ('PF0e8a91cf8ec5e90fa85720bd5593b328', '/api/v1/media/catalog/products/4386dfa7a19323509ae3.jpg'),  -- Prawn Momos
    ('PF0f92afa020833ea25154222bdb5929c9', '/api/v1/media/catalog/products/ba48bbc026539036521b.jpg'),  -- Dal Makhani
    ('PF12a33362e1cee8695c38a0b0a35066f6', '/api/v1/media/catalog/products/e0ed14df5588bc044873.jpg'),  -- Coconut Chutney
    ('PF214084f589a8efe544dedf7bb44ed3ac', '/api/v1/media/catalog/products/e3553cceff2b5ced8a85.jpg'),  -- Masala Dosa
    ('PF2a8defa11d719a2d2675ad9351aea4a8', '/api/v1/media/catalog/products/d026e49dc9d1aee6d621.jpg'),  -- Aloo Tikki Burger
    ('PF35dc46772778c63cda8a8d9f4086c7d5', '/api/v1/media/catalog/products/ba54c6377eceb534635c.jpg'),  -- Corn Cheese Sandwich
    ('PF397d829a1192c544720c2dc7b70f8cb8', '/api/v1/media/catalog/products/9d2ffb8868a2bc9a12c4.jpg'),  -- Lassi
    ('PF3aff4f18a59516093cb3410546bd8868', '/api/v1/media/catalog/products/25e099e7c0a3427ea19e.jpg'),  -- Chicken Momos
    ('PF40e70477f5009260c39d6d6e24807f09', '/api/v1/media/catalog/products/8618a03984ab27511618.jpg'),  -- Chicken Shawarma Plate
    ('PF4496b2e927d03c6b7f1fb6ad28801d0c', '/api/v1/media/catalog/products/1b8fecdaeee48e1a7812.jpg'),  -- Cheeseburger
    ('PF450b59276f5dfed8b636f9256f21c860', '/api/v1/media/catalog/products/81ed54284b39e383ceea.jpg'),  -- French Fries
    ('PF45826120dab6bcf0b46f315cd300dcc0', '/api/v1/media/catalog/products/9e71e4b2dc4290bbe165.jpg'),  -- Steamed Chicken Momos
    ('PF497a961cb1fb167ef9bda7578cee508a', '/api/v1/media/catalog/products/5c1abec0936ab0a04cfd.jpg'),  -- Beef Shawarma
    ('PF4ac930b5ede0c53fa1864c255c00b449', '/api/v1/media/catalog/products/e0ed14df5588bc044873.jpg'),  -- Coconut Chutney
    ('PF4dae02057f45aa919045fb4290f71ccd', '/api/v1/media/catalog/products/eeff5fa099285f3ed6d0.jpg'),  -- Chocolate Banana Shake
    ('PF509c2440c360695f3141fc418b31e7e0', '/api/v1/media/catalog/products/33f045657a086452fdd1.jpg'),  -- Chicken Momos
    ('PF5c06b63200c259a80372e4ec567cd02d', '/api/v1/media/catalog/products/6d7b694fa4a4ada9e00d.jpg'),  -- Idli Sambar
    ('PF603ad688ac51a720139bffb59d8b0b98', '/api/v1/media/catalog/products/b025616c7fd1e2ecaf36.jpg'),  -- Onion Uttapam
    ('PF60ccd20373041e958049aec222109826', '/api/v1/media/catalog/products/9984bf48fd95e28d6041.jpg'),  -- Chole Bhature
    ('PF66f71ddd17a6a966299c7947f326215e', '/api/v1/media/catalog/products/d85b145a722c286d366d.jpg'),  -- Chicken Tikka Biryani
    ('PF6a8e8f5d4da3809b57ed878fb79052d9', '/api/v1/media/catalog/products/4aee777c36a79109263c.jpg'),  -- Berry Yogurt Smoothie
    ('PF6aa5c34e2e3333686873ef390001f1b4', '/api/v1/media/catalog/products/9687341deb2e81eeb637.jpg'),  -- Pav Bhaji with Cheese
    ('PF72aee5cb0559bd07386be72efa1e75bd', '/api/v1/media/catalog/products/d3fb65bfca62305a94be.jpg'),  -- Crispy Fish Burger
    ('PF785613c1ed852295720bfe8c83761ff1', '/api/v1/media/catalog/products/09f7bf6c9f9c946b2df6.jpg'),  -- Aloo Paratha
    ('PF7bfe221fe905a6f8ff9069ebfa1f5579', '/api/v1/media/catalog/products/58831b05ffdef002e33e.jpg'),  -- BBQ Chicken Burger
    ('PF7e4a65fc8970ba0ecfc68a5e9a045cd4', '/api/v1/media/catalog/products/e0f4583797c0022b342c.jpg'),  -- Mutton Momos
    ('PF8e535eb8e8b58ba58e0b4041df98dd61', '/api/v1/media/catalog/products/319456fae910f8b2dbe1.jpg'),  -- Chicken Schezwan Momos
    ('PF8e9d8732e0baa6c3bbbde3c9c250b733', '/api/v1/media/catalog/products/485a05e12a4709d53aea.jpg'),  -- Veg Momos
    ('PF91e4481f83af51cccd24a23c9996b30b', '/api/v1/media/catalog/products/f8300860e6129018e495.jpg'),  -- Egg Biryani
    ('PF960ef889d2c95b5c06171790716348f3', '/api/v1/media/catalog/products/e7ef3a1a7fb2b6f2a446.jpg'),  -- Cheese Chutney Sandwich
    ('PF972d18a02fde8971ec035c89a69c5cf1', '/api/v1/media/catalog/products/c5d8f500abf01171878e.jpg'),  -- Bhaji Puri
    ('PF9e2c4fe9a5e8d40058fb8e05276cb1ff', '/api/v1/media/catalog/products/33ae9cf777cba10d7e91.jpg'),  -- Idli Sambar
    ('PF9f97661a5475f4648148b5723952e3c6', '/api/v1/media/catalog/products/39b435c27529802614fa.jpg'),  -- Momos Platter
    ('PFab9f0fa880c877a1fcba3e6446451903', '/api/v1/media/catalog/products/919b9e62123487fd8e55.jpg'),  -- Lemon Mint Cooler
    ('PFade07081ca2c8879c77efcc9444f6863', '/api/v1/media/catalog/products/1796cf485647780c220c.jpg'),  -- Masala Dosa
    ('PFb5ef87c39459f7f6dacc1e9892f3d171', '/api/v1/media/catalog/products/d675b461918ef786ceb5.jpg'),  -- Biryani Combo
    ('PFb93c84429b8b954926fd24c3652ec3d1', '/api/v1/media/catalog/products/a1dc5255f7f95c3fe104.jpg'),  -- Momos Combo
    ('PFba5b71274eeacdde0a42cab728c7cf14', '/api/v1/media/catalog/products/2e6ab3965777e3f50d03.jpg'),  -- Onion Uttapam
    ('PFbfd5b08358a7622c2beff1ffd4107781', '/api/v1/media/catalog/products/c41d5e814167a7f8079a.jpg'),  -- Chicken Biryani
    ('PFc42d329e39a0553479c0bd06a5ff099a', '/api/v1/media/catalog/products/809a2539c0fede5f495e.jpg'),  -- Cheese Dosa
    ('PFde71159285296e8e107f8ea10bade70e', '/api/v1/media/catalog/products/3e2a4e9172dac1300c28.jpg'),  -- Chicken Dum Biryani
    ('PFde8a57a6dc5e19ee11d5f5c8e4717605', '/api/v1/media/catalog/products/5161291d5b623be5d28a.jpg'),  -- Chicken Biryani
    ('PFe09d94624118f27d21792d30e8f1beb4', '/api/v1/media/catalog/products/85f376be8dfbd3996fc4.jpg'),  -- Club Sandwich
    ('PFfe512c83b4bb347261282f42b1cbef8b', '/api/v1/media/catalog/products/2eff6e946371597021b0.jpg'),  -- Butter Pav Bhaji
    ('PG02c47da92794eb82f54bd10709fed52f', '/api/v1/media/catalog/products/34762805f63782afffe2.jpg'),  -- Bingo Chips
    ('PG033a08705d1beb7eaab51aba88422b54', '/api/v1/media/catalog/products/c88c4d31615387957a20.jpg'),  -- Frozen Parfait
    ('PG045bafcdc64b2cb8d4656c94a74080c3', '/api/v1/media/catalog/products/bdf7f1956d4d8000b60a.jpg'),  -- Dove Shampoo
    ('PG07b415257d1534a065014cf4be91066e', '/api/v1/media/catalog/products/8d397cd3eba626b68fbf.jpg'),  -- Frooti Juice
    ('PG084e75ef2d5b47295fbfda3997a49dd6', '/api/v1/media/catalog/products/2941fc5b929ca39b9b96.jpg'),  -- Britannia 100% Whole Wheat Bread
    ('PG0f8764f2b29c5d5054f5e8b3599b76f2', '/api/v1/media/catalog/products/937852d2d4fce13d6784.jpg'),  -- Cantaloupe
    ('PG122637b3b5542ce3e8aff977a931b767', '/api/v1/media/catalog/products/6a2fc80db1201c6cb356.jpg'),  -- Energy Snack Bar
    ('PG13a1f218d2a040edf6dedb584b968324', '/api/v1/media/catalog/products/0e9400e041bf773804ab.jpg'),  -- Club Soda
    ('PG16206c36773e5c1128868e836c99ac5b', '/api/v1/media/catalog/products/0f568c7ef72cbb076745.jpg'),  -- Biotique Sunscreen
    ('PG171883999658c17f82745e939a8170c7', '/api/v1/media/catalog/products/873e38ad5b222632d5cb.jpg'),  -- Boondi Laddoo
    ('PG17f7b13d57a58ab35a1784851dd5e88d', '/api/v1/media/catalog/products/486bfc40460bd740d2e4.jpg'),  -- Lays Chips
    ('PG199f74185409d0bbe815ee8105dc3454', '/api/v1/media/catalog/products/0826c811f6d7c88dc8df.jpg'),  -- Coca Cola
    ('PG1a9389dc978cfb982969c35c15f1bfa8', '/api/v1/media/catalog/products/cc57e9543745d5bf0391.jpg'),  -- Chana Dal
    ('PG1b861d25ecf4db0bf4867ca3b964f450', '/api/v1/media/catalog/products/397264f5b3f25cba9e42.jpg'),  -- Dove Deodorant
    ('PG1f26557572ef40338a7a813b02ae7f47', '/api/v1/media/catalog/products/e9b93c26bcd6b259783b.jpg'),  -- Country Eggs
    ('PG22720363af93babb14bd0e393edf326d', '/api/v1/media/catalog/products/85ca756c7d093fd3d225.jpg'),  -- Cadbury Chocolate
    ('PG23e0db32b2aad89bb63c82e33eab6a08', '/api/v1/media/catalog/products/2219b86e49e36327eecd.jpg'),  -- Lollipop Candy
    ('PG252f00504ee54506efecef4e7f6cfe3e', '/api/v1/media/catalog/products/9ab5b43059126e784ede.jpg'),  -- Gummy Candy
    ('PG25690804999cb2d9ea2cd272f7e18027', '/api/v1/media/catalog/products/8b94cd5b3d65cf13aac9.jpg'),  -- Nivea Conditioner
    ('PG25da69982b682d9e8817ffafd17b3b02', '/api/v1/media/catalog/products/9155bdc8c78fd8bc2ff2.jpg'),  -- Modern Bread
    ('PG2e0a814367e20a8200db4a40e9b8a2a0', '/api/v1/media/catalog/products/dd339c0d11922b6740b6.jpg'),  -- Amul Butter
    ('PG2f9859083a534f4710a2596a658d645a', '/api/v1/media/catalog/products/263acfa9786a556207b5.jpg'),  -- Aate Ka Halwa
    ('PG305b2d392cdb2d422544a88c64854b5f', '/api/v1/media/catalog/products/c3476a8f70d7b9975482.jpg'),  -- Dalda Oil
    ('PG334d60b9805115fa956523a7e198eba5', '/api/v1/media/catalog/products/d2a8be536dbefa34b531.jpg'),  -- Frozen Momos
    ('PG3369a845f5a07b9fbaf1331bd4db9c78', '/api/v1/media/catalog/products/03cb467f67c22a7d9b35.jpg'),  -- Boysenberry
    ('PG34cc599d1d33de5426a7f4d37afb6c52', '/api/v1/media/catalog/products/06651225345f68c0d90b.jpg'),  -- Badam Halwa
    ('PG34e0ce0217b583b032e7e249945f544d', '/api/v1/media/catalog/products/097d9c11df6c4ca4c214.jpg'),  -- Organic Chana Dal
    ('PG35d56d13ddc5b35425388a5f4bfed4d3', '/api/v1/media/catalog/products/50089fc223b605391cf0.jpg'),  -- B Natural Juice
    ('PG35e1b56d01eeb98b28ec6e9a247a59e3', '/api/v1/media/catalog/products/1d580553671015091fff.jpg'),  -- Gooseberry
    ('PG380f11e52e9812f2d2e7adf906529386', '/api/v1/media/catalog/products/1a8b5ece2d28fca410ee.jpg'),  -- Balaji Chips
    ('PG383405bce5cbb6b85e5505390b9b1cff', '/api/v1/media/catalog/products/7c2133b63b73eab5aa00.jpg'),  -- Chilli Vinegar
    ('PG3a169817a437a50e376ab7a51b522b6c', '/api/v1/media/catalog/products/bcf5fdf527b3c629d790.jpg'),  -- Dhara Soyabean Oil
    ('PG3a95067922b9130f94f11d444a498ea6', '/api/v1/media/catalog/products/94029ec2bc5ffae37ace.jpg'),  -- Burn Energy Drink
    ('PG40f56a73e2f6599f427d49c498c1d36d', '/api/v1/media/catalog/products/bd1e12ec08fad75a785a.jpg'),  -- Bertolli Olive Oil
    ('PG446588785db58efdf911a76a9a18feb6', '/api/v1/media/catalog/products/d473f25212cbfbc9ada3.jpg'),  -- Arhar Dal
    ('PG45f38fab9a4bf3d521ad6e3535edd38e', '/api/v1/media/catalog/products/97e04d526c69f93c8123.jpg'),  -- Chupa Chups Candy
    ('PG481cd5d209360c7e6540bddcd305d412', '/api/v1/media/catalog/products/ee036d9aee94a23f2320.jpg'),  -- Frozen Sherbet
    ('PG498c6d268f8c60bbffe0df614f03d784', '/api/v1/media/catalog/products/f835c9cb8e58925699a6.jpg'),  -- Pillsbury Atta
    ('PG4c71fc9170fc7a64210a04e17fb45f86', '/api/v1/media/catalog/products/fb18e817e3ad2665c11d.jpg'),  -- Act II Popcorn
    ('PG4cac5b6dc9dc804d9efb39ece1f968fd', '/api/v1/media/catalog/products/c899176b3027ba99bdc8.jpg'),  -- Nivea Body Lotion
    ('PG4e8608897aabeb090e69591d3da48da3', '/api/v1/media/catalog/products/0e9deca04f17081173a4.jpg'),  -- Harvest Gold Bread
    ('PG4f0c8a5903149fc87b0935ef1cb8a39b', '/api/v1/media/catalog/products/1d75769ff00887089a22.jpg'),  -- Angie's Boom Chicka Pop Popcorn
    ('PG50daa81a3936d8b2c3da1a47b7869d54', '/api/v1/media/catalog/products/e2f30ff32a60070ffe6a.jpg'),  -- Duck Eggs
    ('PG519d5b5c93560543304f6464b1fe2da6', '/api/v1/media/catalog/products/b8aaf491733d9e9e8553.jpg'),  -- Mango Bite Candy
    ('PG52bd8c1e555b2f6c9c85367ed25c4fab', '/api/v1/media/catalog/products/cd3708094039040901c7.jpg'),  -- Blackberry
    ('PG5450632c8f34f6ee45c3f00731d64c6f', '/api/v1/media/catalog/products/c31093cbc90f76dcf1d5.jpg'),  -- Elderberry
    ('PG54c7856d350ae19c8a2a1176bad040d8', '/api/v1/media/catalog/products/f8c4e6c1e73ef7738689.jpg'),  -- Apricots
    ('PG5781557829b5604c797c1bb270a84945', '/api/v1/media/catalog/products/d378e263785816769858.jpg'),  -- Frozen Mousse
    ('PG583a178eca0e6ad88132749bd079a3d4', '/api/v1/media/catalog/products/c195f9b0ba2b30d81579.jpg'),  -- Dove Conditioner
    ('PG5956f7c12ee33062f242950867a2d788', '/api/v1/media/catalog/products/4f01e82d4dde61e60cbd.jpg'),  -- Blueberry
    ('PG5aa340ec26b0a79ffc85618db3d44b48', '/api/v1/media/catalog/products/be22a51050aca154f88d.jpg'),  -- Khadi Conditioner
    ('PG5cd066a66d2ed10a81799de654a93ea8', '/api/v1/media/catalog/products/ba2f5adeeca1191a8ee1.jpg'),  -- Cereal Snack Bar
    ('PG5ed1fd357c26cffb1fff9e66560a96fe', '/api/v1/media/catalog/products/1fa449fe953561347a88.jpg'),  -- Fortune Atta
    ('PG5fd80bc81729d10109f52b325c9d89b7', '/api/v1/media/catalog/products/0197cfe20db3865903a1.jpg'),  -- Asparagus
    ('PG601149b65e84642e75414f7f9fb70f09', '/api/v1/media/catalog/products/e13c15d064589b6a4a98.jpg'),  -- Coconut
    ('PG6032519525d01967faa0250228b32b00', '/api/v1/media/catalog/products/62144eecf07bb3f23fa6.jpg'),  -- Big Babol Chewing Gum
    ('PG6273beaace01e5882b3309bcfa01c156', '/api/v1/media/catalog/products/6565df0a010235a7a2fa.jpg'),  -- Blood Orange
    ('PG650f05de7807941fe44dfa547cc7c8aa', '/api/v1/media/catalog/products/aebee81c035bd5f62560.jpg'),  -- Frozen Custard
    ('PG6811cf6aedc82315ce68a6bc578a6582', '/api/v1/media/catalog/products/8ae00d038096ad0972ab.jpg'),  -- Ching's Noodles
    ('PG6a767b42cdcbfcf033d2beb220f24e47', '/api/v1/media/catalog/products/72212ed32290dca871ec.jpg'),  -- Carrot
    ('PG6ad23c857c338c3cdd49837ce47d4631', '/api/v1/media/catalog/products/69fbc9193bfd0942473f.jpg'),  -- Dove Soap
    ('PG6b2673d20be4dc292a11b4edcfeb82b5', '/api/v1/media/catalog/products/e559710122763a6d59c7.jpg'),  -- Besan Laddoo
    ('PG6d3be3f328479f3982e6825a395190ed', '/api/v1/media/catalog/products/3eeaa777d90f08127e37.jpg'),  -- Bertolli Extra Virgin Olive Oil
    ('PG6d900fd3f67d806b2614347bec717d42', '/api/v1/media/catalog/products/4af4e1b52b20fa4dbdc0.jpg'),  -- Lauki Halwa
    ('PG6ed87fee0d86bf69e77717824411d3e7', '/api/v1/media/catalog/products/0ecdb7236c42a5326ff4.jpg'),  -- Britannia Brown Bread
    ('PG7012e4dcc8945491659e218b888e92b7', '/api/v1/media/catalog/products/cce9064d719490ec91cd.jpg'),  -- Biotique Shampoo
    ('PG70a3ecd001dc66b44eae091ce147157e', '/api/v1/media/catalog/products/86435d3731960e390da1.jpg'),  -- Alpenliebe Candy
    ('PG7fe36ffb94cf7af1ba191cca6e60a908', '/api/v1/media/catalog/products/e5208728359e4f5981c7.jpg'),  -- Wibs White Bread
    ('PG82c235aa59bafe9c2bba63d2a08c33aa', '/api/v1/media/catalog/products/35159048b5e2133eab56.jpg'),  -- Cardamom Powder
    ('PG877ab01dcde0430a79f4db9820d09e5b', '/api/v1/media/catalog/products/ed9f26e951d2e3f93241.jpg'),  -- Anik Ghee
    ('PG8930d237670da300450afb8754e9f569', '/api/v1/media/catalog/products/09ed9a904ecc45a3853b.jpg'),  -- 7 Up
    ('PG8a4b35f22f8b0dfe137d2fbd563c73c5', '/api/v1/media/catalog/products/04b3cf8626536dc91b9f.jpg'),  -- Bru Coffee
    ('PG8aa496a5aa9c7813ba820dd124cbbacd', '/api/v1/media/catalog/products/b31476c7881e83062df4.jpg'),  -- Curry Leaves
    ('PG8cc6f14ccb578d7329fb6ee96e711147', '/api/v1/media/catalog/products/7471e4eb93007f635718.jpg'),  -- Biotique Face Wash
    ('PG8d084d15677596063213ca65fa547845', '/api/v1/media/catalog/products/8943d1f468e6892b9648.jpg'),  -- Quinoa Seeds
    ('PG8fd5c909b4aadee508b722e7190dd616', '/api/v1/media/catalog/products/48285501a05ff95934fa.jpg'),  -- Amaranth Seeds
    ('PG8ff1dae7bfe297433b4931cdbb6a00ae', '/api/v1/media/catalog/products/efe7150873e77479d0d7.jpg'),  -- Black Eyed Peas
    ('PG91781793983f82b2ceeb742dbe0ec4dd', '/api/v1/media/catalog/products/87b68f8f412c5af9cdc8.jpg'),  -- Appy Fizz
    ('PG91c47ddc08127a266d596acc007208a9', '/api/v1/media/catalog/products/d33c086eb89026ed5711.jpg'),  -- Frozen Pudding
    ('PG94c7bbed5fb37f45b1c493c91c0ad4ba', '/api/v1/media/catalog/products/16ae33dfe4d0a4c46645.jpg'),  -- Gajar Halwa
    ('PG96812adea634e07252675cb841598256', '/api/v1/media/catalog/products/dc311b9e89f1c0156b1e.jpg'),  -- Frozen Cheesecake
    ('PG9685de801696520d82c73710d59ca175', '/api/v1/media/catalog/products/f900dcf4bb0ca77d4932.jpg'),  -- English Oven Sandwich Bread
    ('PG9b6928f5214394a4e73c44ed22d96199', '/api/v1/media/catalog/products/1aba9ba703c37ec34e6d.jpg'),  -- Banana Chips
    ('PG9cfb74dc7fe32319c9aac584328616b5', '/api/v1/media/catalog/products/9c29c73afcbc03f3c6d8.jpg'),  -- Beetroot
    ('PG9f39762ac09ff0dde6a88e87ba65614f', '/api/v1/media/catalog/products/58eacc14f4c1bed8cfcf.jpg'),  -- Frozen French Fries
    ('PGa1fc4ef44e85bc65541adc18c2c0a503', '/api/v1/media/catalog/products/93fc3f19427904fce0e4.jpg'),  -- Amul Lassi
    ('PGa407defef74e3b3928d933faa2297b0f', '/api/v1/media/catalog/products/958eca070bd640ff51c7.jpg'),  -- Chia Seeds
    ('PGa40a139fd5e3ddcdb7bbef8c054a6a77', '/api/v1/media/catalog/products/5143e08b5214f57a5b28.jpg'),  -- Anjeer Barfi
    ('PGa54f648659affee09482aa51940901df', '/api/v1/media/catalog/products/0199079c10af0a427326.jpg'),  -- Butterscotch Icecream
    ('PGa6a55313dac9aa05e3231bbe9bb55beb', '/api/v1/media/catalog/products/55a20e54d347c3a0bf51.jpg'),  -- Amul Gold
    ('PGa8f14791cde55cf920d8e6a09164b60a', '/api/v1/media/catalog/products/4e2986e69af4a1123c4c.jpg'),  -- Patanjali Atta
    ('PGaa2667de00b37bbbc95c14152cf44ec6', '/api/v1/media/catalog/products/90b0de4b733982fb6b44.jpg'),  -- Frozen Gelato
    ('PGac15928202345a54baf36129a57d85b3', '/api/v1/media/catalog/products/be00fb97ec2d410bcf4a.jpg'),  -- Himalaya Mouthwash
    ('PGae5ab123cdbb9777538e363dd8c3d121', '/api/v1/media/catalog/products/cc970b44289b32126a34.jpg'),  -- Chilli Sauce
    ('PGaf07f11008ca62780b0fc95ba63a42aa', '/api/v1/media/catalog/products/f884fe67567b04bc38e7.jpg'),  -- Dhara Rice Bran Oil
    ('PGaf1bb56dd4d461cada5f6eb74841fa46', '/api/v1/media/catalog/products/a0ff78c44874976067af.jpg'),  -- Dove Shower Gel
    ('PGb01493acb921a82a3fab5f2e63050e80', '/api/v1/media/catalog/products/c926684a8e2f4333c9bf.jpg'),  -- Biotique Conditioner
    ('PGb025be910e66f9ac2a15fd6d6b0ede03', '/api/v1/media/catalog/products/8ebeb33da12d971ee8d6.jpg'),  -- Amull Butter Sandwich Bread
    ('PGb13063da46945da4647171829665bfaf', '/api/v1/media/catalog/products/8b089a26da6606ebd095.jpg'),  -- Frozen Brownie
    ('PGb2c8f8746b83003195662ef3a2b16ebe', '/api/v1/media/catalog/products/0df51aa87e5b89d88f51.jpg'),  -- Almonds
    ('PGbdee63b197ec9fda87fc57ac09aae114', '/api/v1/media/catalog/products/086be849224b7dbe5cb7.jpg'),  -- Ching's Soup
    ('PGc18f5b2f50b7210f4965b69fd66780ac', '/api/v1/media/catalog/products/6e3d090eb07da3cab869.jpg'),  -- Cup Soup
    ('PGc1d97a5a7e2ca0eaf94f5fafd3584417', '/api/v1/media/catalog/products/1b1a0b8f3356335be8f0.jpg'),  -- Bergamot
    ('PGc242af73b15b7cfc16f822d350363238', '/api/v1/media/catalog/products/9d364ce9ec6aa2f49b9c.jpg'),  -- Black Pepper Powder
    ('PGce9bf204c98258c88ef3dacc79bcf90c', '/api/v1/media/catalog/products/ee5d88668c1468e30d0a.jpg'),  -- Himalaya Body Lotion
    ('PGcfdc9245a30ab56230c3320061670276', '/api/v1/media/catalog/products/c1e04f6cb24e360b3fa8.jpg'),  -- Cloudberry
    ('PGcffff06156ee2a79a3e9e2252e88b430', '/api/v1/media/catalog/products/7e3a251f32f9447909f0.jpg'),  -- Limca
    ('PGd3a792149a283a8f6ceb66940b30ef4a', '/api/v1/media/catalog/products/9d23b87a37666f11b034.jpg'),  -- Cornitos Chips
    ('PGd3a86593a01026818714d9443b06b132', '/api/v1/media/catalog/products/345f8a365b8186a3f05c.jpg'),  -- Ready to Eat Biryani
    ('PGd49447f817ba960b4f9bf42693b2da16', '/api/v1/media/catalog/products/1ab826fd2c82db4cc19d.jpg'),  -- Basmati Rice
    ('PGd49fcfce9c2b20ecc542d90c70b17235', '/api/v1/media/catalog/products/30e908ad88a4df8cbfc1.jpg'),  -- Cup Noodles
    ('PGd89380e04ab37f6a9975b65889ef5777', '/api/v1/media/catalog/products/694cc485fa91ba8415b9.jpg'),  -- Beetroot Halwa
    ('PGd981c5ed085ef6fbd5c7f2fbaf4be525', '/api/v1/media/catalog/products/d84983412f287e163c25.jpg'),  -- Himalaya Face Serum
    ('PGda2918050123a5da55e4abacc4d926aa', '/api/v1/media/catalog/products/7024d5aafc1b812f2e77.jpg'),  -- Mentos Candy
    ('PGdbdbd6c9c6dc8b6bb3e4c13409312544', '/api/v1/media/catalog/products/c04da178b6238b10c418.jpg'),  -- Barista Coffee
    ('PGe02e641af99c32407d04f3dcac8c0484', '/api/v1/media/catalog/products/49e10430c87ecfecc953.jpg'),  -- Mirinda
    ('PGe03cdb3e6b52417e234972e648dd4d39', '/api/v1/media/catalog/products/55bb2e81c06964a4c939.jpg'),  -- Dalda Soyabean Oil
    ('PGe07de9ff3321117480c5e47512110f44', '/api/v1/media/catalog/products/10975e70c765358dcdf5.jpg'),  -- Arborio Rice
    ('PGe22065dc860f1c9e03699acd55809def', '/api/v1/media/catalog/products/b9c8c77da7f80b0fa12d.jpg'),  -- Carrot Halwa
    ('PGe37a363602cb549b33205d1e9ed4ea74', '/api/v1/media/catalog/products/349d07fd8938a0dd8a25.jpg'),  -- Chana Papad
    ('PGe4023647f6f89d82fb78f9f53a79a40d', '/api/v1/media/catalog/products/0b039990f0981adfa415.jpg'),  -- Mountain Dew
    ('PGe51aae69087e536b17f0c2891ce1557c', '/api/v1/media/catalog/products/c27d8d1365838fe4c3b7.jpg'),  -- Baby Corn
    ('PGe78b1e9c682e3a8478225c21ba2d3aa9', '/api/v1/media/catalog/products/a29f0c2712767f788a8c.jpg'),  -- Hemp Seeds
    ('PGe826bb6567c690d913a7ce458a500daf', '/api/v1/media/catalog/products/f00e0130617ecd2d7f51.jpg'),  -- Dove Body Wash
    ('PGe8cc3354396c01db05e1a664dead3bd5', '/api/v1/media/catalog/products/4a33a1a58304a37223c1.jpg'),  -- Aachi Biryani Masala
    ('PGec57fd79b6fb563e1779bca1c7519547', '/api/v1/media/catalog/products/78e26369ce55eaba4a97.jpg'),  -- Organic Arhar Dal
    ('PGece16efadb8744319f5053216ff46c0d', '/api/v1/media/catalog/products/8dc28547ad7d42c1ff14.jpg'),  -- Frozen Pizza
    ('PGf03d7309d48396aaad29459dc6f3ed62', '/api/v1/media/catalog/products/ecdeead28b860e797f84.jpg'),  -- Pumpkin Seeds
    ('PGf084ac79a5457e400538914619018fe8', '/api/v1/media/catalog/products/78900dd19eeda76db337.jpg'),  -- Frozen Nuggets
    ('PGf60f4f563b65eebaed5ee65c09d1ebc6', '/api/v1/media/catalog/products/6960138cabec3a12723b.jpg'),  -- Dove Face Wash
    ('PGf737a1f151e7f41f6b045394ccbf89d5', '/api/v1/media/catalog/products/27fd8c63b0b04ffe9905.jpg'),  -- Flax Seeds
    ('PGf791b552746ae37cd2584ae57ecc6392', '/api/v1/media/catalog/products/caf5cd21cc69cced1e88.jpg'),  -- Dove Body Lotion
    ('PGf91a7ef2719a22f55f19e7c332093675', '/api/v1/media/catalog/products/03dac90e750fe6c15672.jpg'),  -- Bay Leaves
    ('PGf9e8c5583c2fe72ff6ce208df9a072c8', '/api/v1/media/catalog/products/de2c9b0f3578cc0a8fa1.jpg'),  -- Dhara Oil
    ('PGfb0eda3d7a34aee40e8476499d118a9c', '/api/v1/media/catalog/products/67f742edb15a4b6bd297.jpg'),  -- Amul Gold Milk
    ('PGfc64965953532fdde4d7f4924882bf6b', '/api/v1/media/catalog/products/377af810a86dcb459f08.jpg'),  -- Jelly Belly Candy
    ('PGfc9ebe323cecb036cbdb88ae39023049', '/api/v1/media/catalog/products/70ed9d98c328c28e71bb.jpg'),  -- Brown Sugar
    ('PGfd5ddf1683f492cdd8316dd4e22dbade', '/api/v1/media/catalog/products/db54f8b213805b7b4e65.jpg'),  -- Biotique Body Wash
    ('PGfd886a6275a874c5501d71e823d3501e', '/api/v1/media/catalog/products/814cc63e4c09ea7b7738.jpg'),  -- Modern Supreme Sandwich Bread
    ('PGffeff8813dd654869546cdf0db5b626e', '/api/v1/media/catalog/products/48a10ff74ade4022b77d.jpg')  -- Chilli Pickle
) AS v(id, image_url)
WHERE p.id = v.id;

UPDATE public.food_products
SET name = replace(name, 'Coco-Cola', 'Coca-Cola'), last_updated_on = now()
WHERE id = 'PGcc22a157828256fc50f35c7d6daa698c' AND name LIKE 'Coco-Cola%';

-- Pictures that showed the wrong food. The avocado veggie burger photo was
-- filed as PeriPeriBurger.jpg and the mushroom burger as ClassicEggBurger.jpg;
-- give each to the dish it shows. Dishes left without a correct picture are
-- cleared so the app shows their category picture instead of the wrong food.
UPDATE public.food_products SET image_url = '/api/v1/media/catalog/products/a472e385768b1fd35186.jpg', last_updated_on = now()
WHERE id IN ('PF24520d52a91e509fbcd621927163ab37', 'PF19e85d89a44fa97dd83d8a88a6c8332d');  -- Veggie Delight Burger
UPDATE public.food_products SET image_url = '/api/v1/media/catalog/products/c0751955c518fababd0c.jpg', last_updated_on = now()
WHERE id = 'PF470c205ed1da3d7f2444be9ae7801c0a';  -- Mushroom Swiss Burger
UPDATE public.food_products SET image_url = '', last_updated_on = now()
WHERE id IN ('PFdcd0ca97623676a588887992ec0af39f',   -- Classic Egg Burger (showed a mushroom burger)
             'PF0b0d86aea440ffc5a9d74fbeaed05cf5',   -- Peri Peri Chicken Burger (showed a veggie burger)
             'PF1c2ca1f947be30f9a1727c732ffb4ddb',   -- Double Decker Burger (same veggie burger)
             'PFa2e62ba9e58e55b2173644624efea4ad');  -- Spicy Mutton Roll (showed cheese sticks)

-- Pictures that were bundled in the customer app, now in the bucket.
UPDATE public.food_products AS p
SET image_url = v.image_url, last_updated_on = now()
FROM (VALUES
    ('assets/images/BBQ Burger.jpg', '/api/v1/media/catalog/products/fc8386679f62ec7c6f05.jpg'),
    ('assets/images/BBQ Chicken Pizza.jpg', '/api/v1/media/catalog/products/c035103b11fc9fed2bfc.jpg'),
    ('assets/images/Banana.jpg', '/api/v1/media/catalog/products/3674cdd0694cd773d65c.jpg'),
    ('assets/images/Cheese Burst Pizza.jpg', '/api/v1/media/catalog/products/0b101519cc5630f38098.jpg'),
    ('assets/images/Cheese Momos.jpg', '/api/v1/media/catalog/products/5320039e0ee5690f108c.jpg'),
    ('assets/images/Cheese Roll.jpg', '/api/v1/media/catalog/products/9f5fcf782eb1cc9afb21.jpg'),
    ('assets/images/CheeseBombBurger.jpg', '/api/v1/media/catalog/products/bb08ffa9737f44248b36.jpg'),
    ('assets/images/Cheeseburger.jpg', '/api/v1/media/catalog/products/06a6c431d158b894e25a.jpg'),
    ('assets/images/Chicken Burger.jpg', '/api/v1/media/catalog/products/9dd5f363ca1309732abb.jpg'),
    ('assets/images/Chicken Egg Roll.jpg', '/api/v1/media/catalog/products/3a011add4609ccf9e20f.jpg'),
    ('assets/images/Chicken Fried Momos.jpg', '/api/v1/media/catalog/products/c198c6db1da1e18ad4e4.jpg'),
    ('assets/images/Chicken Kathi Roll.jpg', '/api/v1/media/catalog/products/2311c72d9ca8434a3d56.jpg'),
    ('assets/images/Chicken Manchurian.jpg', '/api/v1/media/catalog/products/79c6b3bb593413f06d17.jpg'),
    ('assets/images/Chicken Schezwan Noodles.jpg', '/api/v1/media/catalog/products/dcc0bbff7879b0d093ba.jpg'),
    ('assets/images/Chicken Steamed Momos.jpg', '/api/v1/media/catalog/products/abb3a4744204b4373b64.jpg'),
    ('assets/images/Chicken Tandoori Momos.jpg', '/api/v1/media/catalog/products/6a41d1f0405bb0631c7c.jpg'),
    ('assets/images/Chicken Wings.jpg', '/api/v1/media/catalog/products/aa89dd6ca03d7863e905.jpg'),
    ('assets/images/Chilli Paneer.jpg', '/api/v1/media/catalog/products/13d771b8b49427621dc1.jpg'),
    ('assets/images/Choco Lava Cake.jpg', '/api/v1/media/catalog/products/b3e826e2eb6b791b5f4f.jpg'),
    ('assets/images/Chocolate Momos.jpg', '/api/v1/media/catalog/products/343bcc438a7b65b1ea33.jpg'),
    ('assets/images/Chocolate Roll.jpg', '/api/v1/media/catalog/products/7a9246f10c2d0cdcad12.jpg'),
    ('assets/images/Classic Caesar Salad.jpg', '/api/v1/media/catalog/products/73684dc0df01f414d639.jpg'),
    ('assets/images/ClassicChickenBurger.jpg', '/api/v1/media/catalog/products/7b1f2c127bd80af01702.jpg'),
    ('assets/images/ClassicEggBurger.jpg', '/api/v1/media/catalog/products/c0751955c518fababd0c.jpg'),
    ('assets/images/Coca cola.png', '/api/v1/media/catalog/products/3f75c388b77d78056015.png'),
    ('assets/images/Crispy Chicken Burger.jpg', '/api/v1/media/catalog/products/ec07d50f75d5054c682f.jpg'),
    ('assets/images/Double Egg Roll.jpg', '/api/v1/media/catalog/products/29be63b6c1c06aeffcb9.jpg'),
    ('assets/images/Egg Roll.jpg', '/api/v1/media/catalog/products/6fe1671792169a8f94f0.jpg'),
    ('assets/images/FantaAppleDelight.webp', '/api/v1/media/catalog/products/4ec3c001870a068e5975.webp'),
    ('assets/images/Fish Burger.jpg', '/api/v1/media/catalog/products/62fda85699ca24720149.jpg'),
    ('assets/images/Garlic Breadsticks.jpg', '/api/v1/media/catalog/products/f8453f2287261fd28d1a.jpg'),
    ('assets/images/Honey Chilli Potatoes.jpg', '/api/v1/media/catalog/products/a23f8039d4c50c4f5bd0.jpg'),
    ('assets/images/Hot and Sour Soup.jpg', '/api/v1/media/catalog/products/3134a7a7c7096fa0f205.jpg'),
    ('assets/images/Kaju Katli.jpg', '/api/v1/media/catalog/products/3387fdad38b1fd8734fd.jpg'),
    ('assets/images/Lay_s STAX.jpg', '/api/v1/media/catalog/products/3290132cb6b37cf81df2.jpg'),
    ('assets/images/Lays 1.jpg', '/api/v1/media/catalog/products/4b61a03e7adb51766ac7.jpg'),
    ('assets/images/Lays3.jpg', '/api/v1/media/catalog/products/c363336bb90c7e0c20bd.jpg'),
    ('assets/images/Margherita Pizza.jpg', '/api/v1/media/catalog/products/b884e6e915549da77c9f.jpg'),
    ('assets/images/Oranges.jpg', '/api/v1/media/catalog/products/60a87aafa4ac988fd1f4.jpg'),
    ('assets/images/Paneer Momos.jpg', '/api/v1/media/catalog/products/286efb7e1b2667dd021d.jpg'),
    ('assets/images/Paneer Roll.jpg', '/api/v1/media/catalog/products/dd5cdd0460dedd314879.jpg'),
    ('assets/images/PanteneHairBiologyConditionerCleanse.webp', '/api/v1/media/catalog/products/396b8c06f81ded9b2f37.webp'),
    ('assets/images/Pepperoni Pizza.jpg', '/api/v1/media/catalog/products/546caa867435cbcee1f2.jpg'),
    ('assets/images/PeriPeriBurger.jpg', '/api/v1/media/catalog/products/a472e385768b1fd35186.jpg'),
    ('assets/images/Pomegrante.jpg', '/api/v1/media/catalog/products/0752a036d57bf47a10c9.jpg'),
    ('assets/images/Prawn Fried Rice.jpg', '/api/v1/media/catalog/products/2adfceef5fa43d9c9f4c.jpg'),
    ('assets/images/Red Bull.jpg', '/api/v1/media/catalog/products/5fe797d74cd1282db80e.jpg'),
    ('assets/images/Schezwan Chicken Roll.jpg', '/api/v1/media/catalog/products/76e9e61a3507ace833ce.jpg'),
    ('assets/images/Spring Rolls.jpg', '/api/v1/media/catalog/products/1e118de4d7fe01a54706.jpg'),
    ('assets/images/Strawberry.jpg', '/api/v1/media/catalog/products/5efd85ae120c5ff3a73f.jpg'),
    ('assets/images/Sweet and Sour Chicken.jpg', '/api/v1/media/catalog/products/73dfaffe84b02dbfe616.jpg'),
    ('assets/images/Tandoori Momos.jpg', '/api/v1/media/catalog/products/f42887e288409127323f.jpg'),
    ('assets/images/Tandoori Paneer Pizza.jpg', '/api/v1/media/catalog/products/70e4b855970e9426a1bd.jpg'),
    ('assets/images/Veg Fried Momos.jpg', '/api/v1/media/catalog/products/51093e0b8b7ca1a24681.jpg'),
    ('assets/images/Veg Fried Rice.jpg', '/api/v1/media/catalog/products/85be8a76f42d5775ce2b.jpg'),
    ('assets/images/Veg Hakka Noodles.jpg', '/api/v1/media/catalog/products/b63b394d5f4342a57b11.jpg'),
    ('assets/images/Veg Momos Platter.jpg', '/api/v1/media/catalog/products/8930b17ca09b230b4e0e.jpg'),
    ('assets/images/Veg Steamed Momos.jpg', '/api/v1/media/catalog/products/6b189a86785d16b38793.jpg'),
    ('assets/images/Veggie Delight Pizza.jpg', '/api/v1/media/catalog/products/a78e27cf33f1f0ce3f8e.jpg'),
    ('assets/images/Veggie Delight Roll.jpg', '/api/v1/media/catalog/products/1ae71997e09d92d7cf12.jpg'),
    ('assets/images/alphonsoMangoIcecream.jpg', '/api/v1/media/catalog/products/8b9a7475d59bfeb694e4.jpg'),
    ('assets/images/ambipur.jpg', '/api/v1/media/catalog/products/a64854f2985300a751b0.jpg'),
    ('assets/images/anjeerIcecream.jpg', '/api/v1/media/catalog/products/fb952176db6820e759d8.jpg'),
    ('assets/images/arielMatic.webp', '/api/v1/media/catalog/products/dd5a941b3d524312aa3f.webp'),
    ('assets/images/butterchicken.png', '/api/v1/media/catalog/products/c421e1b4e13ab935bf46.png'),
    ('assets/images/chikooIcecream.jpg', '/api/v1/media/catalog/products/def5f1dc07dc7df61b85.jpg'),
    ('assets/images/chocolateIcecream.jpg', '/api/v1/media/catalog/products/739cf0ce49fe24e4dc35.jpg'),
    ('assets/images/cocacolabrand1.webp', '/api/v1/media/catalog/products/4b0624abd685b1d4a34b.webp'),
    ('assets/images/fanta.webp', '/api/v1/media/catalog/products/611a8a9d50ee0e943ef9.webp'),
    ('assets/images/h&sitchbrandimage3.jpg', '/api/v1/media/catalog/products/d801b584cebfa55e9245.jpg'),
    ('assets/images/h&ssmoothsilkybrandimage4.jpg', '/api/v1/media/catalog/products/2ce02fb4517be8993636.jpg'),
    ('assets/images/h&ssupremebrandimage2.jpg', '/api/v1/media/catalog/products/67652868384d85f6a76e.jpg'),
    ('assets/images/haldirambhelpuri.jpg', '/api/v1/media/catalog/products/e0df6f76a7a27af4f025.jpg'),
    ('assets/images/haldiramboondi.webp', '/api/v1/media/catalog/products/3a5cf69354f83fcb1a41.webp'),
    ('assets/images/haldiramchatpatadal.webp', '/api/v1/media/catalog/products/19325dffddc5605e77a5.webp'),
    ('assets/images/haldiramlemonbhel.jpg', '/api/v1/media/catalog/products/70fb9c55fee31521c865.jpg'),
    ('assets/images/haldirammixture.jpg', '/api/v1/media/catalog/products/f829a03df19ab9e1433a.jpg'),
    ('assets/images/haldirammoongdal.jpg', '/api/v1/media/catalog/products/9564594fb77a8147770a.jpg'),
    ('assets/images/haldiramsaltedpeanuts.webp', '/api/v1/media/catalog/products/8bbf7ab1de3c14d8aa83.webp'),
    ('assets/images/haldiramsoyasticks.webp', '/api/v1/media/catalog/products/fc300b4309f727efebe8.webp'),
    ('assets/images/haldiramtastynuts.webp', '/api/v1/media/catalog/products/4160a9049b5b93359c21.webp'),
    ('assets/images/kesarPistaIcecream.jpg', '/api/v1/media/catalog/products/317111f45c062d576e4a.jpg'),
    ('assets/images/lays4.jpg', '/api/v1/media/catalog/products/0c68ec657514128a7def.jpg'),
    ('assets/images/laystop_picks.png', '/api/v1/media/catalog/products/a9a168ba404c13e84141.png'),
    ('assets/images/maaza.webp', '/api/v1/media/catalog/products/76dd7267786225447f8c.webp'),
    ('assets/images/maazaAamPanna.webp', '/api/v1/media/catalog/products/a4d14ef93cfe1fa3a412.webp'),
    ('assets/images/malaiIcecream.jpg', '/api/v1/media/catalog/products/a3e2c4eb1bef8d520806.jpg'),
    ('assets/images/oralbcrisscross.jpg', '/api/v1/media/catalog/products/4fca7535a1b964866f75.jpg'),
    ('assets/images/oralbfamily4.jpg', '/api/v1/media/catalog/products/bb0f5ae76c1a409729b2.jpg'),
    ('assets/images/panteneProV.webp', '/api/v1/media/catalog/products/0eb00674851d4ce724d9.webp'),
    ('assets/images/sitafalIcecream.jpg', '/api/v1/media/catalog/products/b8c7d2df88a7360ecb74.jpg'),
    ('assets/images/strawberryIcecream.jpg', '/api/v1/media/catalog/products/4bb6480f374601598788.jpg'),
    ('assets/images/tenderCoconutIceCream.jpg', '/api/v1/media/catalog/products/2d05536ad3017ce812f5.jpg'),
    ('assets/images/tideBar.jpg', '/api/v1/media/catalog/products/fc816c295e491538e127.jpg'),
    ('assets/images/tidePlusDoublePowerDetergentWashing.jpg', '/api/v1/media/catalog/products/b7bf8f64e88c4ad07f18.jpg'),
    ('assets/images/vanillaIcecream.jpg', '/api/v1/media/catalog/products/d15e29267c758b44ba96.jpg')
) AS v(old_url, image_url)
WHERE p.image_url = v.old_url;

-- Every other app path named a file that was never bundled.
UPDATE public.food_products SET image_url = '', last_updated_on = now()
WHERE image_url LIKE 'assets/%';

COMMIT;
