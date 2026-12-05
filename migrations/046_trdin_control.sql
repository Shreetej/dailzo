-- Migration: 046_trdin_control.sql
-- Description: Trdin has the final say, and Trdin sets rider shifts.
--   1. Shifts: Trdin admin sets common shifts (days, times, riders per
--      fleet) and can give one fleet its own. Riders book them; places are
--      counted per fleet, and riders without a fleet share one set.
--   2. Live orders: when an order's status last changed, when a rider took
--      it, when it was offered again or the store asked Trdin for a rider,
--      and how Trdin cancelled it: why, the refund and whose payout it
--      comes from. A rider's last real move (more than 50 m) shows a rider
--      holding an order without moving.
--   3. Order rules: minutes after which an unaccepted order is cancelled,
--      a ready order with no rider is flagged, and a still rider is flagged.
--      All empty (off) until admin sets them, so nothing changes until then.
--   4. Partner actions: Trdin's warnings, suspensions, stopped orders and
--      held payouts on any restaurant, grocery, fleet or rider, and a fleet's
--      suspensions of its riders, each with its reason, end, appeal and
--      Trdin's decision. It is the history admin and the partner see.
--   5. Help: riders, fleet owners and stores talk to Trdin support in the
--      same chats customers use, marked with who is asking and the topic.
-- Apply: go run ./cmd/migrate -file migrations/046_trdin_control.sql
-- Date: 2026-12-04

BEGIN;

-- 1. Shifts -----------------------------------------------------------------
-- days: ISO weekdays the shift runs on (1 = Monday … 7 = Sunday).
-- fleet_id: NULL for a common shift, else the fleet that has its own shifts.
-- max_partners is "riders per fleet". A shift whose end_time is before its
-- start_time ends on the next day.
ALTER TABLE public.delivery_shifts ADD COLUMN IF NOT EXISTS days SMALLINT[] NOT NULL DEFAULT '{1,2,3,4,5,6,7}';
ALTER TABLE public.delivery_shifts ADD COLUMN IF NOT EXISTS fleet_id VARCHAR
    REFERENCES public.delivery_vendor_profiles(id) ON DELETE CASCADE;
ALTER TABLE public.delivery_shifts ADD COLUMN IF NOT EXISTS deleted_on TIMESTAMP;
ALTER TABLE public.delivery_shifts ADD COLUMN IF NOT EXISTS created_by VARCHAR;
CREATE INDEX IF NOT EXISTS delivery_shifts_fleet_idx ON public.delivery_shifts (fleet_id) WHERE deleted_on IS NULL;

ALTER TABLE public.delivery_vendor_profiles ADD COLUMN IF NOT EXISTS own_shifts BOOLEAN NOT NULL DEFAULT false;

-- fleet_id: whose places a booking takes (NULL: riders without a fleet).
ALTER TABLE public.delivery_shift_bookings ADD COLUMN IF NOT EXISTS fleet_id VARCHAR;
ALTER TABLE public.delivery_shift_bookings ADD COLUMN IF NOT EXISTS cancelled_on TIMESTAMP;
ALTER TABLE public.delivery_shift_bookings ADD COLUMN IF NOT EXISTS cancel_reason VARCHAR;
CREATE INDEX IF NOT EXISTS delivery_shift_bookings_day_idx ON public.delivery_shift_bookings (date, shift_id) WHERE status = 'booked';

-- 2. Live orders --------------------------------------------------------------
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS status_changed_on TIMESTAMP;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS rider_assigned_on TIMESTAMP;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS reoffered_on TIMESTAMP;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS rider_asked_on TIMESTAMP;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS store_warned_on TIMESTAMP;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS fleet_warned_on TIMESTAMP;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS cancel_reason VARCHAR;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS cancel_message TEXT;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS cancelled_by VARCHAR;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS cancelled_on TIMESTAMP;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS refund_amount NUMERIC;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS refund_paid_by VARCHAR;
ALTER TABLE public.orders ADD COLUMN IF NOT EXISTS refund_payer_id VARCHAR;

UPDATE public.orders SET status_changed_on = coalesce(last_updated_on, order_date, created_on)
WHERE status_changed_on IS NULL;
UPDATE public.orders SET rider_assigned_on = coalesce(last_updated_on, order_date)
WHERE rider_assigned_on IS NULL AND delivery_person_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS orders_open_status_idx ON public.orders (status)
    WHERE status NOT IN ('delivered', 'cancelled');

-- Every status change, by any path, is stamped and goes into the order's
-- history (delivery_trace_events), so "how long has it waited" and the
-- history admin sees don't depend on each caller remembering to log it.
-- Likewise a rider taking, being given or losing the order stamps
-- rider_assigned_on, whichever path changed delivery_person_id.
CREATE OR REPLACE FUNCTION public.orders_status_stamp() RETURNS trigger AS $$
BEGIN
    IF NEW.status IS DISTINCT FROM OLD.status THEN
        NEW.status_changed_on := localtimestamp;
    END IF;
    IF NEW.delivery_person_id IS DISTINCT FROM OLD.delivery_person_id THEN
        NEW.rider_assigned_on := CASE WHEN NEW.delivery_person_id IS NULL THEN NULL ELSE localtimestamp END;
    END IF;
    RETURN NEW;
END $$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION public.orders_status_history() RETURNS trigger AS $$
BEGIN
    IF NEW.status IS DISTINCT FROM OLD.status THEN
        INSERT INTO public.delivery_trace_events (id, order_id, status, timestamp, actor_type, notes)
        VALUES ('DTRC' || to_char(clock_timestamp(), 'YYYYMMDDHH24MISSUS') || floor(random() * 1000000)::text,
                NEW.id, NEW.status, localtimestamp, 'system', 'status');
    END IF;
    RETURN NULL;
END $$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS orders_status_stamp ON public.orders;
CREATE TRIGGER orders_status_stamp BEFORE UPDATE OF status, delivery_person_id ON public.orders
    FOR EACH ROW EXECUTE FUNCTION public.orders_status_stamp();
DROP TRIGGER IF EXISTS orders_status_history ON public.orders;
CREATE TRIGGER orders_status_history AFTER UPDATE OF status ON public.orders
    FOR EACH ROW EXECUTE FUNCTION public.orders_status_history();

-- Trdin steps (admin), fleets and stores also write to an order's history.
ALTER TABLE public.delivery_trace_events DROP CONSTRAINT IF EXISTS delivery_trace_events_actor_type_check;
ALTER TABLE public.delivery_trace_events ADD CONSTRAINT delivery_trace_events_actor_type_check
    CHECK (actor_type IN ('system', 'delivery_partner', 'customer', 'restaurant', 'grocery', 'delivery_vendor', 'admin'));

ALTER TABLE public.delivery_profiles ADD COLUMN IF NOT EXISTS last_moved_on TIMESTAMP;

-- 3. Order rules (one row; empty minutes = the rule is off) -------------------
CREATE TABLE IF NOT EXISTS public.order_rules (
    id                        SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    cancel_unaccepted_minutes INTEGER CHECK (cancel_unaccepted_minutes BETWEEN 1 AND 1440),
    no_rider_minutes          INTEGER CHECK (no_rider_minutes BETWEEN 1 AND 1440),
    rider_still_minutes       INTEGER CHECK (rider_still_minutes BETWEEN 1 AND 1440),
    warn_store_first          BOOLEAN NOT NULL DEFAULT true,
    warn_fleet_first          BOOLEAN NOT NULL DEFAULT true,
    updated_on                TIMESTAMP,
    updated_by                VARCHAR
);
INSERT INTO public.order_rules (id) VALUES (1) ON CONFLICT (id) DO NOTHING;

-- 4. Partner actions ------------------------------------------------------------
-- partner_id: restaurants.id, grocery_profiles.id, delivery_vendor_profiles.id
-- or delivery_profiles.id. ends_on NULL: until lifted. A warning is done once
-- the partner taps "I understand" (acknowledged_on).
CREATE TABLE IF NOT EXISTS public.partner_actions (
    id              VARCHAR PRIMARY KEY,
    partner_type    VARCHAR NOT NULL CHECK (partner_type IN ('restaurant', 'grocery', 'fleet', 'rider')),
    partner_id      VARCHAR NOT NULL,
    action          VARCHAR NOT NULL CHECK (action IN ('warn', 'suspend', 'stop_orders', 'hold_payouts', 'remove_from_fleet')),
    by_role         VARCHAR NOT NULL CHECK (by_role IN ('trdin', 'fleet')),
    by_user         VARCHAR,
    reason          TEXT NOT NULL,
    note            TEXT,
    ends_on         TIMESTAMP,
    lifted_on       TIMESTAMP,
    lifted_by       VARCHAR,
    lift_reason     VARCHAR CHECK (lift_reason IN ('ended', 'trdin', 'fleet', 'appeal')),
    acknowledged_on TIMESTAMP,
    appeal          TEXT,
    appealed_on     TIMESTAMP,
    appeal_decision VARCHAR CHECK (appeal_decision IN ('kept', 'reinstated')),
    decided_on      TIMESTAMP,
    decided_by      VARCHAR,
    created_on      TIMESTAMP NOT NULL DEFAULT localtimestamp
);
CREATE INDEX IF NOT EXISTS partner_actions_partner_idx ON public.partner_actions (partner_type, partner_id, created_on DESC);
CREATE INDEX IF NOT EXISTS partner_actions_live_idx ON public.partner_actions (action)
    WHERE lifted_on IS NULL;

-- 5. Help for partners ----------------------------------------------------------
ALTER TABLE public.support_conversations ADD COLUMN IF NOT EXISTS requester VARCHAR NOT NULL DEFAULT 'customer';
ALTER TABLE public.support_conversations ADD COLUMN IF NOT EXISTS topic VARCHAR;
ALTER TABLE public.support_conversations ADD COLUMN IF NOT EXISTS about_id VARCHAR;
ALTER TABLE public.support_conversations DROP CONSTRAINT IF EXISTS support_conversations_requester_check;
ALTER TABLE public.support_conversations ADD CONSTRAINT support_conversations_requester_check
    CHECK (requester IN ('customer', 'rider', 'fleet', 'restaurant', 'grocery'));

COMMIT;
