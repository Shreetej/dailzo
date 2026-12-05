-- Migration: 054_search_log_searcher.sql
-- Description: Who made a logged search: the customer's account when signed
--   in, else a keyed hash of where the search came from (never the address
--   itself). The same person searching the same words within 10 minutes is
--   logged once, so the searches partners and admin see are real people's,
--   not one person (or a script) repeating a search.
-- Apply: go run ./cmd/migrate -file migrations/054_search_log_searcher.sql

ALTER TABLE search_logs ADD COLUMN IF NOT EXISTS searcher VARCHAR(255);

CREATE INDEX IF NOT EXISTS search_logs_searcher_idx ON search_logs (searcher, created_on);
