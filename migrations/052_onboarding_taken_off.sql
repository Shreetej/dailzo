-- Migration: 052_onboarding_taken_off.sql
-- Description: Admin can take a partner off Onboarding's follow-up list (they
--   don't want to continue, can't be reached, or signed up by mistake) and put
--   them back. Each is one more row in onboarding_contacts, so the history of
--   who did it, when and why is kept. A partner taken off gets no reminders.
-- Apply: go run ./cmd/migrate -file migrations/052_onboarding_taken_off.sql

ALTER TABLE onboarding_contacts DROP CONSTRAINT IF EXISTS onboarding_contacts_kind_check;
ALTER TABLE onboarding_contacts ADD CONSTRAINT onboarding_contacts_kind_check
    CHECK (kind IN ('call', 'reminder', 'taken_off', 'put_back'));

-- Calls: will_finish | needs_help | not_interested | no_answer.
-- Taken off: not_interested | unreachable | mistake | other.
ALTER TABLE onboarding_contacts DROP CONSTRAINT IF EXISTS onboarding_contacts_outcome_check;
ALTER TABLE onboarding_contacts ADD CONSTRAINT onboarding_contacts_outcome_check
    CHECK (outcome IS NULL OR outcome IN ('will_finish', 'needs_help', 'not_interested', 'no_answer',
                                          'unreachable', 'mistake', 'other'));
