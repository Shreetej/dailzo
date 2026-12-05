-- Migration: 055_partner_joining.sql
-- Description: Partners join in short steps, saved on Trdin after each one,
--   with the documents and formats of their country (pkg/market). Adds:
--   * join_drafts: what a partner has filled in so far, so they can stop and
--     carry on from any phone, and Onboarding can say where they stopped.
--   * Trdin can ask a partner to fix one part instead of turning the whole
--     sign-up down (approvals / vendor_registrations status 'needs_fix').
--   * the country on each partner, rider and fleet bank details, fleet
--     documents, and the store's map pin.
--   * pending_signups: a partner account is only made once the email's owner
--     types the code sent to it.
--   * option lists per country, with the Saudi lists.
-- Apply: go run ./cmd/migrate -file migrations/055_partner_joining.sql

CREATE TABLE IF NOT EXISTS join_drafts (
    user_id         VARCHAR(255) PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    user_type       VARCHAR(32)  NOT NULL,
    country         CHAR(2)      NOT NULL,
    data            JSONB        NOT NULL DEFAULT '{}'::jsonb,
    steps_done      TEXT[]       NOT NULL DEFAULT '{}',
    created_on      TIMESTAMP    NOT NULL DEFAULT localtimestamp,
    last_updated_on TIMESTAMP    NOT NULL DEFAULT localtimestamp
);

ALTER TABLE vendor_registrations
    ADD COLUMN IF NOT EXISTS country  CHAR(2),
    ADD COLUMN IF NOT EXISTS fix_step VARCHAR(20),
    ADD COLUMN IF NOT EXISTS fix_note TEXT,
    ADD COLUMN IF NOT EXISTS fix_on   TIMESTAMP;

ALTER TABLE approvals DROP CONSTRAINT IF EXISTS approvals_status_check;
ALTER TABLE approvals ADD CONSTRAINT approvals_status_check
    CHECK (status IN ('pending', 'approved', 'rejected', 'needs_fix'));
ALTER TABLE approvals ADD COLUMN IF NOT EXISTS fix_step VARCHAR(20);

ALTER TABLE restaurants
    ADD COLUMN IF NOT EXISTS country   CHAR(2),
    ADD COLUMN IF NOT EXISTS latitude  DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS longitude DOUBLE PRECISION;
ALTER TABLE grocery_profiles
    ADD COLUMN IF NOT EXISTS country   CHAR(2),
    ADD COLUMN IF NOT EXISTS latitude  DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS longitude DOUBLE PRECISION;
ALTER TABLE delivery_vendor_profiles
    ADD COLUMN IF NOT EXISTS country       CHAR(2),
    ADD COLUMN IF NOT EXISTS bank_details  JSONB,
    ADD COLUMN IF NOT EXISTS kyc_documents JSONB;
ALTER TABLE delivery_profiles
    ADD COLUMN IF NOT EXISTS country      CHAR(2),
    ADD COLUMN IF NOT EXISTS bank_details JSONB;

CREATE TABLE IF NOT EXISTS pending_signups (
    id           VARCHAR(64)  PRIMARY KEY,
    email        VARCHAR(255) NOT NULL,
    user_type    VARCHAR(32)  NOT NULL,
    full_name    VARCHAR(100) NOT NULL DEFAULT '',
    mobile       VARCHAR(20)  NOT NULL DEFAULT '',
    -- bcrypt of the chosen password; empty when the email already has an
    -- account (the row then only exists so both cases answer the same).
    password     TEXT         NOT NULL DEFAULT '',
    has_account  BOOLEAN      NOT NULL DEFAULT false,
    code_hash    CHAR(64)     NOT NULL,
    tries        INT          NOT NULL DEFAULT 0,
    expires_on   TIMESTAMP    NOT NULL,
    created_on   TIMESTAMP    NOT NULL DEFAULT localtimestamp
);
CREATE INDEX IF NOT EXISTS pending_signups_age_idx ON pending_signups (created_on);

-- Option lists per country. NULL means every country.
ALTER TABLE option_items ADD COLUMN IF NOT EXISTS country CHAR(2);
ALTER TABLE option_items DROP CONSTRAINT IF EXISTS option_items_set_kind_code_key;
CREATE UNIQUE INDEX IF NOT EXISTS option_items_kind_code_country
    ON option_items (set_kind, code, coalesce(country, ''));

-- The lists made for India stay India's.
UPDATE option_items SET country = 'IN'
 WHERE country IS NULL AND set_kind IN ('cuisine', 'vehicle', 'menu_type');

INSERT INTO option_items (id, set_kind, code, label, sort_order, is_active, country) VALUES
    ('opt_sa_cuisine_saudi',     'cuisine', 'saudi',     'Saudi',               1, true, 'SA'),
    ('opt_sa_cuisine_arabic',    'cuisine', 'arabic',    'Arabic',              2, true, 'SA'),
    ('opt_sa_cuisine_lebanese',  'cuisine', 'lebanese',  'Lebanese',            3, true, 'SA'),
    ('opt_sa_cuisine_indian',    'cuisine', 'indian',    'Indian',              4, true, 'SA'),
    ('opt_sa_cuisine_pakistani', 'cuisine', 'pakistani', 'Pakistani',           5, true, 'SA'),
    ('opt_sa_cuisine_burgers',   'cuisine', 'burgers',   'Burgers',             6, true, 'SA'),
    ('opt_sa_cuisine_pizza',     'cuisine', 'pizza',     'Pizza',               7, true, 'SA'),
    ('opt_sa_cuisine_shawarma',  'cuisine', 'shawarma',  'Shawarma',            8, true, 'SA'),
    ('opt_sa_cuisine_coffee',    'cuisine', 'coffee',    'Coffee and desserts', 9, true, 'SA'),
    ('opt_sa_cuisine_healthy',   'cuisine', 'healthy',   'Healthy',            10, true, 'SA'),
    ('opt_sa_store_supermarket', 'store_type', 'supermarket', 'Supermarket',           1, true, 'SA'),
    ('opt_sa_store_baqala',      'store_type', 'baqala',      'Mini market (baqala)',  2, true, 'SA'),
    ('opt_sa_store_convenience', 'store_type', 'convenience', 'Convenience store',     3, true, 'SA'),
    ('opt_sa_store_produce',     'store_type', 'produce',     'Fruits and vegetables', 4, true, 'SA'),
    ('opt_sa_size_small',        'store_size', 'small',  'Small',  1, true, 'SA'),
    ('opt_sa_size_medium',       'store_size', 'medium', 'Medium', 2, true, 'SA'),
    ('opt_sa_size_large',        'store_size', 'large',  'Large',  3, true, 'SA'),
    ('opt_sa_area_2',            'service_area', '2km', '2 km', 1, true, 'SA'),
    ('opt_sa_area_3',            'service_area', '3km', '3 km', 2, true, 'SA'),
    ('opt_sa_area_5',            'service_area', '5km', '5 km', 3, true, 'SA'),
    ('opt_sa_prep_10',           'prep_time', '10-15', '10–15 min', 1, true, 'SA'),
    ('opt_sa_prep_15',           'prep_time', '15-25', '15–25 min', 2, true, 'SA'),
    ('opt_sa_prep_25',           'prep_time', '25-40', '25–40 min', 3, true, 'SA'),
    ('opt_sa_prep_40',           'prep_time', '40-60', '40+ min',   4, true, 'SA'),
    ('opt_sa_vehicle_motorbike', 'vehicle', 'motorbike', 'Motorbike', 1, true, 'SA'),
    ('opt_sa_vehicle_car',       'vehicle', 'car',       'Car',       2, true, 'SA'),
    ('opt_sa_vehicle_van',       'vehicle', 'van',       'Van',       3, true, 'SA')
ON CONFLICT DO NOTHING;

INSERT INTO content_translations (id, entity_type, entity_id, field, lang, value, source, updated_on)
SELECT 'ctr_' || left(md5('option|' || t.id || '|label|ar'), 24), 'option', t.id, 'label', 'ar', t.ar, 'manual', localtimestamp
FROM (VALUES
    ('opt_sa_cuisine_saudi', 'سعودي'), ('opt_sa_cuisine_arabic', 'عربي'), ('opt_sa_cuisine_lebanese', 'لبناني'),
    ('opt_sa_cuisine_indian', 'هندي'), ('opt_sa_cuisine_pakistani', 'باكستاني'), ('opt_sa_cuisine_burgers', 'برجر'),
    ('opt_sa_cuisine_pizza', 'بيتزا'), ('opt_sa_cuisine_shawarma', 'شاورما'), ('opt_sa_cuisine_coffee', 'قهوة وحلويات'),
    ('opt_sa_cuisine_healthy', 'صحي'),
    ('opt_sa_store_supermarket', 'سوبرماركت'), ('opt_sa_store_baqala', 'بقالة'),
    ('opt_sa_store_convenience', 'متجر صغير'), ('opt_sa_store_produce', 'خضار وفواكه'),
    ('opt_sa_size_small', 'صغير'), ('opt_sa_size_medium', 'متوسط'), ('opt_sa_size_large', 'كبير'),
    ('opt_sa_area_2', '2 كم'), ('opt_sa_area_3', '3 كم'), ('opt_sa_area_5', '5 كم'),
    ('opt_sa_prep_10', '10–15 دقيقة'), ('opt_sa_prep_15', '15–25 دقيقة'), ('opt_sa_prep_25', '25–40 دقيقة'),
    ('opt_sa_prep_40', 'أكثر من 40 دقيقة'),
    ('opt_sa_vehicle_motorbike', 'دراجة نارية'), ('opt_sa_vehicle_car', 'سيارة'), ('opt_sa_vehicle_van', 'فان')
) AS t(id, ar)
ON CONFLICT (entity_type, entity_id, field, lang) DO NOTHING;
