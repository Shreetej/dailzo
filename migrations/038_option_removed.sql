-- Migration: 038_option_removed.sql
-- Description: Partners can now edit their dishes' customer choices
--   (product_option_groups / product_options) from the partner app.
--   removed_at marks a group or option the partner deleted. It is kept, not
--   deleted, because carts may still hold its id; it is also switched off
--   (is_active = false) so customers no longer see it. is_active alone is the
--   partner's on/off switch for a choice that is out for now.
-- Apply: go run ./cmd/migrate -file migrations/038_option_removed.sql
-- Date: 2026-12-02

BEGIN;

ALTER TABLE public.product_option_groups ADD COLUMN IF NOT EXISTS removed_at TIMESTAMP;
ALTER TABLE public.product_options       ADD COLUMN IF NOT EXISTS removed_at TIMESTAMP;

COMMIT;
