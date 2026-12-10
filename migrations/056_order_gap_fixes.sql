-- Migration: 056_order_gap_fixes.sql
-- Description: Rules chosen for orders, refunds and payouts (Dec 2026).
--   * A customer cancels free until the store accepts; after that they ask
--     Trdin, and the request is kept on the order until support answers.
-- Apply: go run ./cmd/migrate -file migrations/056_order_gap_fixes.sql

ALTER TABLE orders ADD COLUMN IF NOT EXISTS cancel_asked_on   TIMESTAMP;
ALTER TABLE orders ADD COLUMN IF NOT EXISTS cancel_ask_reason VARCHAR(40);

--   * A store that runs out of an item asks the customer: go on without it
--     (total worked out again) or cancel free. No answer in 5 minutes goes
--     on without it. Lines taken off move to removed_items.
ALTER TABLE orders ADD COLUMN IF NOT EXISTS stock_asked_on    TIMESTAMP;
ALTER TABLE orders ADD COLUMN IF NOT EXISTS stock_items       JSONB;
ALTER TABLE orders ADD COLUMN IF NOT EXISTS stock_new_total   NUMERIC(10, 2);
ALTER TABLE orders ADD COLUMN IF NOT EXISTS stock_answer      VARCHAR(20);
ALTER TABLE orders ADD COLUMN IF NOT EXISTS stock_answered_on TIMESTAMP;
ALTER TABLE orders ADD COLUMN IF NOT EXISTS removed_items     JSONB;

--   * Riders take orders only while online, at most 2 at a time, and can't
--     go offline holding one. A fleet Trdin puts on shifts also needs its
--     riders on a booked shift to take orders.
ALTER TABLE delivery_vendor_profiles ADD COLUMN IF NOT EXISTS require_shift BOOLEAN NOT NULL DEFAULT false;

--   * Refunds: a customer's request is decided on the support desk (who
--     pays, within the staff member's limit). The customer then picks Trdin
--     credit (added at once, used first at checkout) or a bank transfer
--     (name and IBAN; admin sends it and records the bank's reference).
--     Status: requested → approved | rejected; approved → credited, or
--     sending → sent. paid_by / payer_id say whose payout it comes from.
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS origin           VARCHAR(20);
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS paid_by          VARCHAR(20);
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS payer_id         VARCHAR(255);
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS decided_by       VARCHAR(255);
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS decided_on       TIMESTAMP;
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS decision_note    TEXT;
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS method           VARCHAR(10);
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS method_chosen_on TIMESTAMP;
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS account_name     VARCHAR(100);
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS iban             VARCHAR(34);
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS bank_name        VARCHAR(100);
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS send_by          DATE;
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS sent_on          TIMESTAMP;
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS sent_by          VARCHAR(255);
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS bank_reference   VARCHAR(60);
CREATE INDEX IF NOT EXISTS idx_refunds_status ON refunds (status);

-- Trdin credit: every addition (a refund, credit given back when an order
-- is cancelled) and every use (an order) is one row; the balance is the sum.
CREATE TABLE IF NOT EXISTS customer_credit (
    id         VARCHAR(40)   PRIMARY KEY,
    user_id    VARCHAR(255)  NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    amount     NUMERIC(10,2) NOT NULL CHECK (amount <> 0),
    kind       VARCHAR(20)   NOT NULL CHECK (kind IN ('refund', 'order', 'order_return')),
    refund_id  VARCHAR(255)  UNIQUE,
    order_id   VARCHAR(255),
    created_on TIMESTAMP     NOT NULL DEFAULT localtimestamp
);
CREATE INDEX IF NOT EXISTS idx_customer_credit_user ON customer_credit (user_id);
ALTER TABLE orders ADD COLUMN IF NOT EXISTS credit_used NUMERIC(10,2) NOT NULL DEFAULT 0;

--   * Weekly payouts: every Monday Trdin makes a statement for each store
--     and fleet for the week before, Monday to Sunday by delivery time.
--     Admin pays by bank and records the bank's reference; Hold payouts
--     keeps one from being paid. Trdin pays the fleet trips × its trip rate
--     (set per fleet by Trdin; empty = SAR 12), one payment for all its
--     riders; Trdin never pays riders. Each fleet pays its riders itself:
--     in cash its own way, or "through Trdin", where Trdin works out each
--     rider's share (trips × the fleet's rider rate, tips, rewards) and
--     shows it to the fleet and the rider.
ALTER TABLE delivery_vendor_profiles ADD COLUMN IF NOT EXISTS trip_rate       NUMERIC(10,2);
ALTER TABLE delivery_vendor_profiles ADD COLUMN IF NOT EXISTS rider_payout    VARCHAR(10) NOT NULL DEFAULT 'cash';
ALTER TABLE delivery_vendor_profiles ADD COLUMN IF NOT EXISTS rider_trip_rate NUMERIC(10,2);

CREATE TABLE IF NOT EXISTS payout_weeks (
    week_start DATE      PRIMARY KEY,
    made_on    TIMESTAMP NOT NULL DEFAULT localtimestamp
);

CREATE TABLE IF NOT EXISTS payout_statements (
    id              VARCHAR(40)   PRIMARY KEY,
    week_start      DATE          NOT NULL,
    partner_type    VARCHAR(20)   NOT NULL CHECK (partner_type IN ('restaurant', 'grocery', 'fleet', 'rider')),
    partner_id      VARCHAR(255)  NOT NULL,
    partner_name    VARCHAR(255)  NOT NULL DEFAULT '',
    owner_user_id   VARCHAR(255),
    orders          INT           NOT NULL DEFAULT 0,
    gross           NUMERIC(12,2) NOT NULL DEFAULT 0,
    commission_rate NUMERIC(5,2)  NOT NULL DEFAULT 0,
    commission      NUMERIC(12,2) NOT NULL DEFAULT 0,
    trips           INT           NOT NULL DEFAULT 0,
    trip_rate       NUMERIC(10,2) NOT NULL DEFAULT 0,
    tips            NUMERIC(12,2) NOT NULL DEFAULT 0,
    rewards         NUMERIC(12,2) NOT NULL DEFAULT 0,
    rider_shares    NUMERIC(12,2) NOT NULL DEFAULT 0,
    refunds         NUMERIC(12,2) NOT NULL DEFAULT 0,
    cash_held       NUMERIC(12,2) NOT NULL DEFAULT 0,
    cash_returned   NUMERIC(12,2) NOT NULL DEFAULT 0,
    carried_in      NUMERIC(12,2) NOT NULL DEFAULT 0,
    net             NUMERIC(12,2) NOT NULL DEFAULT 0,
    status          VARCHAR(20)   NOT NULL CHECK (status IN ('to_pay', 'paid', 'owed', 'carried', 'nothing')),
    details         JSONB         NOT NULL DEFAULT '{}'::jsonb,
    bank_name       VARCHAR(100),
    iban            VARCHAR(34),
    account_name    VARCHAR(100),
    paid_on         TIMESTAMP,
    paid_by         VARCHAR(255),
    bank_reference  VARCHAR(60),
    created_on      TIMESTAMP     NOT NULL DEFAULT localtimestamp,
    UNIQUE (week_start, partner_type, partner_id)
);
CREATE INDEX IF NOT EXISTS idx_payout_statements_owner ON payout_statements (owner_user_id);
CREATE INDEX IF NOT EXISTS idx_payout_statements_status ON payout_statements (status);
