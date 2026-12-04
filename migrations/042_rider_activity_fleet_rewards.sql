-- Migration: 042_rider_activity_fleet_rewards.sql
-- Description: What fleets need to rank and reward their riders.
--   rider_online_sessions: each stretch a rider was online (hours online).
--   rider_request_log: requests a rider took or skipped (accepted %).
--   fleet_rewards: the rewards a fleet owner chose for their riders, how
--     riders see them (name, logo, colour), and changes waiting to start on
--     the next Monday. Rewards are worked out from delivered trips when read,
--     so nothing else has to record them.
-- Apply: go run ./cmd/migrate -file migrations/042_rider_activity_fleet_rewards.sql
-- Date: 2026-12-03

BEGIN;

CREATE TABLE IF NOT EXISTS public.rider_online_sessions (
    id          BIGSERIAL PRIMARY KEY,
    rider_id    VARCHAR(255) NOT NULL,
    started_on  TIMESTAMP NOT NULL DEFAULT localtimestamp,
    ended_on    TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_rider_online_sessions_rider ON public.rider_online_sessions(rider_id, started_on);

CREATE TABLE IF NOT EXISTS public.rider_request_log (
    rider_id    VARCHAR(255) NOT NULL,
    order_id    VARCHAR(255) NOT NULL,
    action      VARCHAR(10) NOT NULL CHECK (action IN ('claimed', 'skipped')),
    created_on  TIMESTAMP NOT NULL DEFAULT localtimestamp,
    PRIMARY KEY (rider_id, order_id, action)
);

CREATE TABLE IF NOT EXISTS public.fleet_rewards (
    fleet_id      VARCHAR(255) PRIMARY KEY,
    enabled       BOOLEAN NOT NULL DEFAULT FALSE,
    display_name  VARCHAR(80),
    logo_path     VARCHAR(300),
    color         VARCHAR(9),
    rules         JSONB NOT NULL DEFAULT '{}'::jsonb,
    next_rules    JSONB,
    next_from     DATE,
    active_from   DATE,
    updated_on    TIMESTAMP NOT NULL DEFAULT localtimestamp,
    updated_by    VARCHAR(255)
);

COMMIT;
