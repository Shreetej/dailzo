-- Migration: 041_complaint_desk.sql
-- Description: Complaints move through partner → support desk → admin.
--   A partner has until partner_due_on (2 hours) to refund or ask Trdin.
--   Asking Trdin sets status 'escalated'; an agent then takes it
--   (assigned_agent_id), decides who was at fault (culprit) and the refund,
--   or, above their limit, sends it to admin (needs_admin) with a
--   suggestion. refund_paid_by ('restaurant'|'grocery'|'fleet'|'trdin') and
--   refund_payer_id (that business's id) record whose payout the refund
--   comes out of.
--   requested_refund and photo_urls are what the customer asked for and sent.
-- Apply: go run ./cmd/migrate -file migrations/041_complaint_desk.sql
-- Date: 2026-12-03

BEGIN;

ALTER TABLE public.complaints
    ADD COLUMN IF NOT EXISTS partner_due_on TIMESTAMP,
    ADD COLUMN IF NOT EXISTS partner_reply TEXT,
    ADD COLUMN IF NOT EXISTS escalated_on TIMESTAMP,
    ADD COLUMN IF NOT EXISTS escalated_by VARCHAR(255),
    ADD COLUMN IF NOT EXISTS assigned_agent_id VARCHAR(255),
    ADD COLUMN IF NOT EXISTS assigned_on TIMESTAMP,
    ADD COLUMN IF NOT EXISTS agent_suggestion TEXT,
    ADD COLUMN IF NOT EXISTS suggested_refund NUMERIC(10,2),
    ADD COLUMN IF NOT EXISTS needs_admin BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS refund_paid_by VARCHAR(30),
    ADD COLUMN IF NOT EXISTS refund_payer_id VARCHAR(255),
    ADD COLUMN IF NOT EXISTS requested_refund NUMERIC(10,2),
    ADD COLUMN IF NOT EXISTS photo_urls JSONB NOT NULL DEFAULT '[]'::jsonb;

-- Complaints filed before this have no reply window; give them one from
-- when they were raised so they read as overdue rather than open-ended.
UPDATE public.complaints SET partner_due_on = created_on + INTERVAL '2 hours'
WHERE partner_due_on IS NULL;

ALTER TABLE public.complaints ALTER COLUMN partner_due_on SET DEFAULT (CURRENT_TIMESTAMP + INTERVAL '2 hours');

CREATE INDEX IF NOT EXISTS idx_complaints_agent ON public.complaints(assigned_agent_id);

COMMIT;
