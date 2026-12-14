-- Migration: 059_rating_averages.sql
-- Description: Store, grocery and rider averages from customers' ratings.
-- Apply: go run ./cmd/migrate -file migrations/059_rating_averages.sql

--   * Rating an order never updated the stored averages, so a rated
--     restaurant showed "★ 0" to customers and a rated rider's profile said
--     "No ratings yet". The server now updates them on each rating; this
--     brings the ones already rated up to date. Only stores and riders that
--     have ratings change. Safe to run again.
UPDATE restaurants r SET rating = a.avg, total_ratings = a.n
FROM (SELECT trim(entity_id) AS id, round(avg(rating)::numeric, 1) AS avg, count(*)::int AS n
      FROM ratings WHERE entity_type = 'restaurant' GROUP BY 1) a
WHERE trim(r.id) = a.id;

UPDATE grocery_profiles g SET rating = a.avg
FROM (SELECT trim(entity_id) AS id, round(avg(rating)::numeric, 1) AS avg
      FROM ratings WHERE entity_type = 'grocery' GROUP BY 1) a
WHERE trim(g.id) = a.id;

UPDATE delivery_profiles d SET rating = a.avg
FROM (SELECT trim(entity_id) AS id, round(avg(rating)::numeric, 1) AS avg
      FROM ratings WHERE entity_type = 'delivery' GROUP BY 1) a
WHERE trim(d.user_id) = a.id;
