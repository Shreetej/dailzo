-- Migration: 044_fleet_reward_weeks.sql
-- Description: Keep each finished week's fleet rewards.
--   Rewards are worked out from delivered trips while a week runs. Once the
--   week is over, what each rider earned is saved here with the rules that
--   were in force that week, so later rule changes don't rewrite it. The
--   fleet's payout has these taken off; each rider's payout has theirs added.
--   fleet_rewards.closed_until: weeks before this Monday have been saved.
-- Apply: go run ./cmd/migrate -file migrations/044_fleet_reward_weeks.sql
-- Date: 2026-12-04

BEGIN;

CREATE TABLE IF NOT EXISTS public.fleet_reward_weeks (
    fleet_id       VARCHAR(255) NOT NULL,
    week_from      DATE NOT NULL,
    rider_id       VARCHAR(255) NOT NULL, -- delivery_profiles.id
    rider_user_id  VARCHAR(255) NOT NULL, -- users.id, as orders.delivery_person_id
    daily          NUMERIC(12,2) NOT NULL DEFAULT 0,
    rush           NUMERIC(12,2) NOT NULL DEFAULT 0,
    streak         NUMERIC(12,2) NOT NULL DEFAULT 0,
    best           NUMERIC(12,2) NOT NULL DEFAULT 0,
    total          NUMERIC(12,2) NOT NULL DEFAULT 0,
    recorded_on    TIMESTAMP NOT NULL DEFAULT localtimestamp,
    PRIMARY KEY (fleet_id, week_from, rider_id)
);
CREATE INDEX IF NOT EXISTS idx_fleet_reward_weeks_rider ON public.fleet_reward_weeks(rider_user_id);

ALTER TABLE public.fleet_rewards ADD COLUMN IF NOT EXISTS closed_until DATE;

COMMIT;
