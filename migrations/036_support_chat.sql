-- Migration: 036_support_chat.sql
-- Description: Trdin Assist chat with a human hand-off.
--   support_conversations: one chat per customer at a time. status:
--     bot           the assistant answers
--     waiting_agent the customer asked for a person (or the bot couldn't
--                   help); it sits in the support queue
--     with_agent    an agent has taken it and replies
--     resolved      closed by the agent; the next message starts a new chat
--   support_messages: what the customer, the assistant and the agent wrote.
--     meta holds what the app shows under a message (suggested topics, the
--     order card, a "Talk to a person" button).
--   help_topics: what the assistant can answer, in English and Arabic, with
--     example phrasings it matches against. Edit these to change answers
--     without an app release. action: order_status (shows the live order),
--     refund_status (Request refund on the order, and Refund status), cancel
--     (says so if the order is already delivered or cancelled, else offers a
--     person), offer_handoff (offers Talk to a person), handoff (passes to a
--     person). about_order: the answer is about one order, so the assistant
--     first finds out which (named in the message, or picked by the
--     customer) and asks them to confirm it.
-- Apply: go run ./cmd/migrate -file migrations/036_support_chat.sql
-- Date: 2026-12-02

BEGIN;

CREATE TABLE IF NOT EXISTS public.support_conversations (
    id                VARCHAR(64) PRIMARY KEY,
    user_id           VARCHAR(255) NOT NULL,
    order_id          VARCHAR(255),
    status            VARCHAR(20)  NOT NULL DEFAULT 'bot'
                      CHECK (status IN ('bot', 'waiting_agent', 'with_agent', 'resolved')),
    assigned_agent_id VARCHAR(255),
    misses            INT          NOT NULL DEFAULT 0,
    resolution_note   TEXT,
    handed_off_on     TIMESTAMP,
    resolved_on       TIMESTAMP,
    created_on        TIMESTAMP    NOT NULL DEFAULT now(),
    last_updated_on   TIMESTAMP    NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS support_conversations_user_idx ON public.support_conversations (user_id, created_on DESC);
CREATE INDEX IF NOT EXISTS support_conversations_queue_idx ON public.support_conversations (status, handed_off_on);

CREATE TABLE IF NOT EXISTS public.support_messages (
    id              VARCHAR(64) PRIMARY KEY,
    conversation_id VARCHAR(64) NOT NULL REFERENCES public.support_conversations (id) ON DELETE CASCADE,
    sender          VARCHAR(10) NOT NULL CHECK (sender IN ('customer', 'bot', 'agent')),
    sender_id       VARCHAR(255),
    body            TEXT        NOT NULL,
    topic_id        VARCHAR(64),
    meta            JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_on      TIMESTAMP   NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS support_messages_conversation_idx ON public.support_messages (conversation_id, created_on);

CREATE TABLE IF NOT EXISTS public.help_topics (
    id          VARCHAR(64) PRIMARY KEY,
    title_en    TEXT    NOT NULL,
    title_ar    TEXT    NOT NULL,
    answer_en   TEXT    NOT NULL,
    answer_ar   TEXT    NOT NULL,
    examples    JSONB   NOT NULL DEFAULT '[]'::jsonb,
    action      VARCHAR(20) CHECK (action IN ('order_status', 'refund_status', 'cancel', 'offer_handoff', 'handoff')),
    about_order BOOLEAN NOT NULL DEFAULT false,
    sort_order  INT     NOT NULL DEFAULT 0,
    is_active   BOOLEAN NOT NULL DEFAULT true,
    last_updated_on TIMESTAMP NOT NULL DEFAULT now()
);

INSERT INTO public.help_topics (id, title_en, title_ar, answer_en, answer_ar, examples, action, sort_order) VALUES
('where_order', 'Where is my order?', 'أين طلبي؟',
 'Here''s your latest order. Tap it to see it live.',
 'هذا أحدث طلب لك. اضغط عليه لمتابعته مباشرة.',
 '["where is my order", "track my order", "my order is late", "how long will my order take", "when will my food arrive", "order status", "أين طلبي", "وين طلبي", "تتبع الطلب", "الطلب متأخر", "متى يصل الطلب"]',
 'order_status', 10),
('refund', 'I want a refund', 'أريد استرداد المبلغ',
 'Open the order and tap Request refund. Once you have asked, you can follow it under Refund status.',
 'افتح الطلب واضغط طلب استرداد. بعد الطلب يمكنك متابعته من حالة الاسترداد.',
 '["i want a refund", "refund my money", "give me my money back", "refund status", "where is my refund", "أريد استرداد المبلغ", "استرجاع المبلغ", "أين المبلغ المسترد", "حالة الاسترداد"]',
 'refund_status', 20),
('cancel', 'Cancel my order', 'إلغاء طلبي',
 'To cancel an order, tap Talk to a person and our team will help with that order.',
 'لإلغاء طلب، اضغط التحدث مع شخص وسيساعدك فريقنا في هذا الطلب.',
 '["cancel my order", "i want to cancel", "stop my order", "cancel order", "إلغاء طلبي", "الغاء الطلب", "أريد إلغاء الطلب"]',
 'cancel', 30),
('order_issue', 'Something''s wrong with my order', 'مشكلة في طلبي',
 'Sorry about that. Tell our team what went wrong and they''ll put it right.',
 'نأسف لذلك. أخبر فريقنا بما حدث وسيعالجون الأمر.',
 '["something is wrong with my order", "missing item", "item missing from my order", "wrong item", "wrong order delivered", "food was cold", "bad quality", "spilled", "damaged", "not what i ordered", "مشكلة في طلبي", "صنف ناقص", "طلب خاطئ", "الأكل بارد", "تالف"]',
 'offer_handoff', 25),
('payment_issue', 'Problem with a payment', 'مشكلة في الدفع',
 'If you were charged incorrectly, tap Talk to a person and our team will look into it.',
 'إذا تم خصم مبلغ غير صحيح، اضغط التحدث مع شخص وسيتحقق فريقنا من ذلك.',
 '["i was charged twice", "wrong charge", "payment failed but money deducted", "extra fee on my bill", "خصم مبلغ مرتين", "الدفع فشل", "رسوم إضافية"]',
 'offer_handoff', 40),
('change_address', 'Change my delivery address', 'تغيير عنوان التوصيل',
 'Go to My Account > Addresses to add, edit, or choose a different saved address.',
 'اذهب إلى حسابي > العناوين لإضافة أو تعديل أو اختيار عنوان محفوظ آخر.',
 '["change my address", "how do i change my delivery address", "wrong address", "add a new address", "تغيير العنوان", "كيف أغير عنوان التوصيل", "إضافة عنوان"]',
 NULL, 50),
('payment_method', 'Add or change a payment method', 'إضافة أو تغيير وسيلة الدفع',
 'Go to My Account > Payments to add a card or choose how you pay.',
 'اذهب إلى حسابي > المدفوعات لإضافة بطاقة أو اختيار طريقة الدفع.',
 '["add a card", "change payment method", "how do i pay", "pay with card", "cash on delivery", "إضافة بطاقة", "تغيير طريقة الدفع", "الدفع عند الاستلام"]',
 NULL, 60),
('favourites', 'Save a favourite', 'حفظ في المفضلة',
 'Tap the heart on any restaurant or grocery item. Everything you save appears under My Account > Favourites, and can be removed the same way.',
 'اضغط على أيقونة القلب على أي مطعم أو منتج بقالة. كل ما تحفظه يظهر في حسابي > المفضلة، ويمكن إزالته بالطريقة نفسها.',
 '["save a restaurant", "add to favourites", "favorite items", "حفظ مطعم", "المفضلة"]',
 NULL, 70),
('order_history', 'See my past orders', 'عرض طلباتي السابقة',
 'Open the Orders tab to see every order you have placed, newest first.',
 'افتح تبويب الطلبات لترى كل طلباتك، الأحدث أولاً.',
 '["past orders", "order history", "my previous orders", "old orders", "الطلبات السابقة", "سجل الطلبات"]',
 NULL, 80),
('mix_cart', 'Order food and groceries together', 'طلب طعام وبقالة معاً',
 'Yes. You can add food and grocery items to one cart and get them in one delivery.',
 'نعم. يمكنك إضافة أصناف الطعام والبقالة إلى سلة واحدة واستلامها في توصيل واحد.',
 '["food and groceries together", "can i mix food and grocery", "one cart for food and grocery", "طعام وبقالة معا", "سلة واحدة"]',
 NULL, 90),
('free_delivery', 'What free delivery covers', 'ما يشمله التوصيل المجاني',
 'With Trdin Membership, free delivery covers all delivery charges, including the delivery fee and any surge or late-night fee.',
 'مع عضوية ترِدن، يشمل التوصيل المجاني جميع رسوم التوصيل، بما فيها رسوم التوصيل وأي رسوم ذروة أو وقت متأخر.',
 '["free delivery", "membership benefits", "what does membership include", "delivery fee", "التوصيل المجاني", "مزايا العضوية", "رسوم التوصيل"]',
 NULL, 100),
('human', 'Talk to a person', 'التحدث مع شخص',
 'I''m passing this to our support team. Someone will reply here.',
 'سأحوّل محادثتك إلى فريق الدعم. سيرد عليك أحدهم هنا.',
 '["talk to a person", "i want a human", "customer care", "speak to an agent", "call me", "this is not helpful", "التحدث مع شخص", "أريد موظف", "خدمة العملاء", "كلمني"]',
 'handoff', 110),
('greeting', 'Hello', 'مرحبًا',
 'Hi! I can help with your orders, refunds, payments and account. What do you need?',
 'مرحبًا! يمكنني مساعدتك في الطلبات والاسترداد والدفع والحساب. بماذا أساعدك؟',
 '["hi", "hello", "hey", "good morning", "مرحبا", "السلام عليكم", "اهلا"]',
 NULL, 900),
('thanks', 'Thanks', 'شكرًا',
 'You''re welcome! Anything else I can help with?',
 'على الرحب والسعة! هل يمكنني مساعدتك في شيء آخر؟',
 '["thanks", "thank you", "great thanks", "شكرا", "شكرًا لك", "مشكور"]',
 NULL, 910)
ON CONFLICT (id) DO NOTHING;

UPDATE public.help_topics SET about_order = true
 WHERE id IN ('where_order', 'refund', 'cancel', 'order_issue', 'payment_issue');

COMMIT;
