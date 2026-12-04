-- Migration: 043_support_team.sql
-- Description: Trdin's support team. Admin adds agents and supervisors
--   (users.user_type 'support_agent' / 'support_supervisor'); each has the
--   languages they speak, what they handle, a refund limit and an
--   online/break/offline status. support_settings holds how chats are
--   shared out and the default limits. A chat an agent can't settle can be
--   sent up to admin (support_conversations.needs_admin).
-- Apply: go run ./cmd/migrate -file migrations/043_support_team.sql
-- Date: 2026-12-03

BEGIN;

CREATE TABLE IF NOT EXISTS public.support_staff (
    user_id       VARCHAR(255) PRIMARY KEY REFERENCES public.users(id) ON DELETE CASCADE,
    role          VARCHAR(12) NOT NULL CHECK (role IN ('agent', 'supervisor')),
    languages     TEXT[] NOT NULL DEFAULT ARRAY['en'],
    handles       TEXT[] NOT NULL DEFAULT ARRAY['chats', 'complaints'],
    refund_limit  NUMERIC(10,2) NOT NULL DEFAULT 100,
    status        VARCHAR(8) NOT NULL DEFAULT 'offline' CHECK (status IN ('online', 'break', 'offline')),
    status_on     TIMESTAMP NOT NULL DEFAULT localtimestamp,
    is_active     BOOLEAN NOT NULL DEFAULT TRUE,
    created_on    TIMESTAMP NOT NULL DEFAULT localtimestamp,
    created_by    VARCHAR(255)
);

CREATE TABLE IF NOT EXISTS public.support_settings (
    id                       INT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    assign_mode              VARCHAR(8) NOT NULL DEFAULT 'auto' CHECK (assign_mode IN ('auto', 'pick')),
    unanswered_minutes       INT NOT NULL DEFAULT 3,
    agent_refund_limit       NUMERIC(10,2) NOT NULL DEFAULT 100,
    supervisor_refund_limit  NUMERIC(10,2) NOT NULL DEFAULT 500,
    move_chats_on_break      BOOLEAN NOT NULL DEFAULT TRUE,
    keep_complaints_on_break BOOLEAN NOT NULL DEFAULT FALSE,
    updated_on               TIMESTAMP NOT NULL DEFAULT localtimestamp,
    updated_by               VARCHAR(255)
);
INSERT INTO public.support_settings (id) VALUES (1) ON CONFLICT DO NOTHING;

ALTER TABLE public.support_conversations
    ADD COLUMN IF NOT EXISTS needs_admin BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS admin_note TEXT;

COMMIT;
