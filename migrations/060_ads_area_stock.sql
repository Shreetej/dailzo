-- Migration: 060_ads_area_stock.sql
-- Description: Paid ads customers see and tap, delivery areas, grocery stock.
-- Apply: go run ./cmd/migrate -file migrations/060_ads_area_stock.sql

--   * Ads: a store paid for N taps, but nothing showed the ad or counted a
--     tap. max_clicks is the taps bought (the ad ends when they are used),
--     slots the times of day it shows (empty = all day). ad_taps keeps one
--     counted tap per customer per ad per day.
--   * Delivery areas: any address could order from any store. Each country
--     has a default distance a store delivers to, set by Trdin; a store can
--     have its own (NULL = the country's).
--   * Stock: nothing new in the database; the server now refuses grocery
--     items that have run out.
-- Safe to run again.

ALTER TABLE ad_campaigns ADD COLUMN IF NOT EXISTS max_clicks INT;
ALTER TABLE ad_campaigns ADD COLUMN IF NOT EXISTS slots TEXT[] NOT NULL DEFAULT '{}';

-- Ads made before this: the taps bought are the first number in the name or
-- budget line ("300 taps", "٣٠٠ نقرة"), the times from the label the app saved.
UPDATE ad_campaigns
SET max_clicks = nullif(substring(translate(name || ' ' || budget_line, '٠١٢٣٤٥٦٧٨٩', '0123456789') FROM '[0-9]+'), '')::int
WHERE max_clicks IS NULL;

UPDATE ad_campaigns SET slots = ARRAY['lunch', 'dinner']
WHERE slots = '{}' AND (timeslot ILIKE '%meal%' OR timeslot LIKE '%الوجبات%');

UPDATE ad_campaigns SET slots = array_remove(ARRAY[
    CASE WHEN timeslot ILIKE '%breakfast%' OR timeslot LIKE '%الفطور%' THEN 'breakfast' END,
    CASE WHEN timeslot ILIKE '%lunch%' OR timeslot LIKE '%الغداء%' THEN 'lunch' END,
    CASE WHEN timeslot ILIKE '%afternoon%' OR timeslot LIKE '%العصر%' THEN 'snacks' END,
    CASE WHEN timeslot ILIKE '%dinner%' OR timeslot LIKE '%العشاء%' THEN 'dinner' END], NULL)
WHERE slots = '{}' AND NOT (timeslot ILIKE '%meal%' OR timeslot LIKE '%الوجبات%');

CREATE TABLE IF NOT EXISTS ad_taps (
    ad_id     VARCHAR(50)  NOT NULL REFERENCES ad_campaigns(id) ON DELETE CASCADE,
    user_id   VARCHAR(255) NOT NULL,
    tap_day   DATE         NOT NULL,
    tapped_on TIMESTAMP    NOT NULL DEFAULT localtimestamp,
    PRIMARY KEY (ad_id, user_id, tap_day)
);

ALTER TABLE billing_config ADD COLUMN IF NOT EXISTS delivery_radius_km NUMERIC(6,2) NOT NULL DEFAULT 10;
ALTER TABLE restaurants ADD COLUMN IF NOT EXISTS delivery_radius_km NUMERIC(6,2);
ALTER TABLE grocery_profiles ADD COLUMN IF NOT EXISTS delivery_radius_km NUMERIC(6,2);
-- Stores with no map pin can't be checked: Trdin chooses per country
-- whether customers who have a pin still see them.
ALTER TABLE billing_config ADD COLUMN IF NOT EXISTS hide_unpinned_stores BOOLEAN NOT NULL DEFAULT false;
