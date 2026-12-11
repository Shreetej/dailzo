package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SupportRepository stores Trdin Assist chats (support_conversations,
// support_messages) and the help topics the assistant answers from.
type SupportRepository struct {
	db *pgxpool.Pool
}

func NewSupportRepository(db *pgxpool.Pool) *SupportRepository {
	return &SupportRepository{db: db}
}

// ErrConversationTaken: another agent already has this chat, or it's closed.
var ErrConversationTaken = errors.New("conversation is taken or closed")

// ErrConversationNotFound: no chat with that id.
var ErrConversationNotFound = errors.New("conversation not found")

type SupportConversation struct {
	ID              string     `json:"id"`
	UserID          string     `json:"user_id"`
	OrderID         string     `json:"order_id,omitempty"`
	Status          string     `json:"status"`
	AssignedAgentID string     `json:"assigned_agent_id,omitempty"`
	Misses          int        `json:"-"`
	ResolutionNote  string     `json:"resolution_note,omitempty"`
	HandedOffOn     *time.Time `json:"handed_off_on,omitempty"`
	ResolvedOn      *time.Time `json:"resolved_on,omitempty"`
	CreatedOn       time.Time  `json:"created_on"`
	LastUpdatedOn   time.Time  `json:"last_updated_on"`
	NeedsAdmin      bool       `json:"needs_admin"`
	AdminNote       string     `json:"admin_note,omitempty"`
}

type SupportMessage struct {
	ID             string         `json:"id"`
	ConversationID string         `json:"conversation_id"`
	Sender         string         `json:"sender"` // customer | bot | agent
	SenderID       string         `json:"-"`
	Body           string         `json:"body"`
	TopicID        string         `json:"topic_id,omitempty"`
	Meta           map[string]any `json:"meta,omitempty"`
	CreatedOn      time.Time      `json:"created_on"`
}

// SupportConversationSummary is one row of an agent's queue.
type SupportConversationSummary struct {
	SupportConversation
	CustomerName  string    `json:"customer_name"`
	CustomerPhone string    `json:"customer_phone,omitempty"`
	LastMessage   string    `json:"last_message"`
	LastMessageOn time.Time `json:"last_message_on"`
}

type HelpTopic struct {
	ID       string   `json:"id"`
	TitleEn  string   `json:"title_en"`
	TitleAr  string   `json:"title_ar"`
	AnswerEn string   `json:"answer_en"`
	AnswerAr string   `json:"answer_ar"`
	Examples []string `json:"examples"`
	Action   string   `json:"action,omitempty"`
	// AboutOrder: answering needs to know which order (refund, cancel, ...).
	AboutOrder bool `json:"about_order"`
	SortOrder  int  `json:"sort_order"`
}

const conversationCols = `id, user_id, coalesce(order_id, ''), status, coalesce(assigned_agent_id, ''), misses,
	coalesce(resolution_note, ''), handed_off_on, resolved_on, created_on, last_updated_on,
	needs_admin, coalesce(admin_note, '')`

const conversationColsC = `c.id, c.user_id, coalesce(c.order_id, ''), c.status, coalesce(c.assigned_agent_id, ''), c.misses,
	coalesce(c.resolution_note, ''), c.handed_off_on, c.resolved_on, c.created_on, c.last_updated_on,
	c.needs_admin, coalesce(c.admin_note, '')`

func scanConversation(row pgx.Row) (*SupportConversation, error) {
	var c SupportConversation
	err := row.Scan(&c.ID, &c.UserID, &c.OrderID, &c.Status, &c.AssignedAgentID, &c.Misses,
		&c.ResolutionNote, &c.HandedOffOn, &c.ResolvedOn, &c.CreatedOn, &c.LastUpdatedOn,
		&c.NeedsAdmin, &c.AdminNote)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConversationNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan conversation: %w", err)
	}
	return &c, nil
}

// OpenConversation returns the customer's chat that isn't resolved, or
// starts one.
func (r *SupportRepository) OpenConversation(ctx context.Context, userID string) (*SupportConversation, error) {
	c, err := scanConversation(r.db.QueryRow(ctx, `SELECT `+conversationCols+` FROM support_conversations
		WHERE user_id = $1 AND status <> 'resolved' ORDER BY created_on DESC LIMIT 1`, userID))
	if err == nil || !errors.Is(err, ErrConversationNotFound) {
		return c, err
	}
	return scanConversation(r.db.QueryRow(ctx, `INSERT INTO support_conversations (id, user_id)
		VALUES ($1, $2) RETURNING `+conversationCols, GetIdToRecord("CHAT"), userID))
}

func (r *SupportRepository) Conversation(ctx context.Context, id string) (*SupportConversation, error) {
	return scanConversation(r.db.QueryRow(ctx, `SELECT `+conversationCols+` FROM support_conversations WHERE id = $1`, id))
}

// ConversationOfMessage returns the customer's chat that holds the message,
// open or not, so polling after a message still sees that chat's last words
// (e.g. "resolved") once it closes.
func (r *SupportRepository) ConversationOfMessage(ctx context.Context, userID, messageID string) (*SupportConversation, error) {
	return scanConversation(r.db.QueryRow(ctx, `SELECT `+conversationColsC+` FROM support_conversations c
		JOIN support_messages m ON m.conversation_id = c.id
		WHERE m.id = $1 AND c.user_id = $2`, messageID, userID))
}

// AddMessage stores a message and touches the chat's last_updated_on.
func (r *SupportRepository) AddMessage(ctx context.Context, m SupportMessage) (SupportMessage, error) {
	if m.ID == "" {
		m.ID = GetIdToRecord("MSG")
	}
	if m.Meta == nil {
		m.Meta = map[string]any{}
	}
	meta, err := json.Marshal(m.Meta)
	if err != nil {
		return m, fmt.Errorf("encode meta: %w", err)
	}
	err = r.db.QueryRow(ctx, `INSERT INTO support_messages (id, conversation_id, sender, sender_id, body, topic_id, meta)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5, NULLIF($6, ''), $7) RETURNING created_on`,
		m.ID, m.ConversationID, m.Sender, m.SenderID, m.Body, m.TopicID, meta).Scan(&m.CreatedOn)
	if err != nil {
		return m, fmt.Errorf("add message: %w", err)
	}
	_, err = r.db.Exec(ctx, `UPDATE support_conversations SET last_updated_on = now() WHERE id = $1`, m.ConversationID)
	return m, err
}

// Messages returns the chat's messages in order; with afterID, only the ones
// after that message (for polling).
func (r *SupportRepository) Messages(ctx context.Context, conversationID, afterID string) ([]SupportMessage, error) {
	q := `SELECT id, conversation_id, sender, coalesce(sender_id, ''), body, coalesce(topic_id, ''), meta, created_on
		FROM support_messages WHERE conversation_id = $1`
	args := []any{conversationID}
	if afterID != "" {
		q += ` AND created_on > (SELECT created_on FROM support_messages WHERE id = $2 AND conversation_id = $1)`
		args = append(args, afterID)
	}
	rows, err := r.db.Query(ctx, q+` ORDER BY created_on, id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}
	defer rows.Close()
	out := []SupportMessage{}
	for rows.Next() {
		var m SupportMessage
		var meta []byte
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.Sender, &m.SenderID, &m.Body, &m.TopicID, &meta, &m.CreatedOn); err != nil {
			return nil, fmt.Errorf("scan message: %w", err)
		}
		_ = json.Unmarshal(meta, &m.Meta)
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetMisses records how many messages in a row the assistant couldn't place.
func (r *SupportRepository) SetMisses(ctx context.Context, id string, misses int) error {
	_, err := r.db.Exec(ctx, `UPDATE support_conversations SET misses = $2 WHERE id = $1`, id, misses)
	return err
}

// SetOrder ties the chat to the order the customer is asking about now: a
// chat that goes on to a newer order shows that one to the agent. An empty
// id leaves the chat's order as it is.
func (r *SupportRepository) SetOrder(ctx context.Context, id, orderID string) error {
	_, err := r.db.Exec(ctx, `UPDATE support_conversations SET order_id = $2
		WHERE id = $1 AND $2 <> '' AND order_id IS DISTINCT FROM $2`, id, strings.TrimSpace(orderID))
	if err != nil {
		return fmt.Errorf("set chat order: %w", err)
	}
	return nil
}

// HandOff puts the chat in the support queue (once; later calls keep it).
func (r *SupportRepository) HandOff(ctx context.Context, id string) error {
	if _, err := r.db.Exec(ctx, `UPDATE support_conversations
		SET status = 'waiting_agent', handed_off_on = coalesce(handed_off_on, now()), last_updated_on = now()
		WHERE id = $1 AND status = 'bot'`, id); err != nil {
		return err
	}
	return r.autoAssign(ctx, id)
}

// autoAssign gives a waiting chat to the online agent who handles chats, has
// the fewest open, and has waited longest since their last one, when the desk
// shares chats out itself. With nobody online it stays in the queue.
func (r *SupportRepository) autoAssign(ctx context.Context, id string) error {
	_, err := r.db.Exec(ctx, `
WITH pick AS (
  SELECT s.user_id FROM support_staff s
  WHERE s.is_active AND s.status = 'online' AND 'chats' = ANY(s.handles)
    AND coalesce((SELECT assign_mode FROM support_settings WHERE id = 1), 'auto') = 'auto'
  ORDER BY (SELECT count(*) FROM support_conversations c WHERE c.assigned_agent_id = s.user_id AND c.status = 'with_agent'),
           coalesce((SELECT max(c.last_updated_on) FROM support_conversations c WHERE c.assigned_agent_id = s.user_id), 'epoch'::timestamptz)
  LIMIT 1)
UPDATE support_conversations SET status = 'with_agent', assigned_agent_id = (SELECT user_id FROM pick), last_updated_on = now()
WHERE id = $1 AND status = 'waiting_agent' AND NOT needs_admin AND EXISTS (SELECT 1 FROM pick)`, id)
	if err != nil {
		return fmt.Errorf("auto-assign chat: %w", err)
	}
	return nil
}

// requeueUnanswered hands back chats an agent was given but hasn't answered
// within the desk's time, then shares them out again. A chat the agent did
// answer goes back too once the customer has written again and the agent is
// no longer online to see it.
func (r *SupportRepository) requeueUnanswered(ctx context.Context) error {
	rows, err := r.db.Query(ctx, `
UPDATE support_conversations c SET status = 'waiting_agent', assigned_agent_id = NULL, last_updated_on = now()
WHERE c.status = 'with_agent'
  AND c.last_updated_on < now() - make_interval(mins => coalesce((SELECT unanswered_minutes FROM support_settings WHERE id = 1), 3))
  AND (NOT EXISTS (SELECT 1 FROM support_messages m WHERE m.conversation_id = c.id AND m.sender = 'agent'
                   AND m.created_on >= coalesce(c.handed_off_on, c.created_on))
       OR (NOT EXISTS (SELECT 1 FROM support_staff s WHERE s.user_id = c.assigned_agent_id
                       AND s.is_active AND s.status = 'online')
           AND (SELECT m.sender FROM support_messages m WHERE m.conversation_id = c.id
                ORDER BY m.created_on DESC LIMIT 1) = 'customer'))
RETURNING c.id`)
	if err != nil {
		return fmt.Errorf("requeue chats: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		if err := r.autoAssign(ctx, id); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Claim gives a waiting chat to an agent. Claiming one you already have is
// fine; one another agent has, or a closed one, is ErrConversationTaken.
func (r *SupportRepository) Claim(ctx context.Context, id, agentID string) error {
	tag, err := r.db.Exec(ctx, `UPDATE support_conversations
		SET status = 'with_agent', assigned_agent_id = $2, last_updated_on = now()
		WHERE id = $1 AND (status IN ('bot', 'waiting_agent') OR (status = 'with_agent' AND assigned_agent_id = $2))`, id, agentID)
	if err != nil {
		return fmt.Errorf("claim conversation: %w", err)
	}
	if tag.RowsAffected() == 0 {
		if _, err := r.Conversation(ctx, id); err != nil {
			return err
		}
		return ErrConversationTaken
	}
	return nil
}

// Resolve closes a chat the agent has (or one still waiting).
func (r *SupportRepository) Resolve(ctx context.Context, id, agentID, note string) error {
	tag, err := r.db.Exec(ctx, `UPDATE support_conversations
		SET status = 'resolved', resolved_on = now(), resolution_note = NULLIF($3, ''),
		    assigned_agent_id = coalesce(assigned_agent_id, $2), last_updated_on = now()
		WHERE id = $1 AND (status = 'waiting_agent' OR (status = 'with_agent' AND assigned_agent_id = $2))`, id, agentID, note)
	if err != nil {
		return fmt.Errorf("resolve conversation: %w", err)
	}
	if tag.RowsAffected() == 0 {
		if _, err := r.Conversation(ctx, id); err != nil {
			return err
		}
		return ErrConversationTaken
	}
	return nil
}

// Queue lists chats for agents by status: oldest hand-off first, closed
// chats newest first. With agentID, only that agent's (for "mine").
func (r *SupportRepository) Queue(ctx context.Context, status, agentID string) ([]SupportConversationSummary, error) {
	if err := r.requeueUnanswered(ctx); err != nil {
		return nil, err
	}
	q := `SELECT c.id, c.user_id, coalesce(c.order_id, ''), c.status, coalesce(c.assigned_agent_id, ''), c.misses,
		coalesce(c.resolution_note, ''), c.handed_off_on, c.resolved_on, c.created_on, c.last_updated_on,
		c.needs_admin, coalesce(c.admin_note, ''),
		trim(concat_ws(' ', u.first_name, u.last_name)), coalesce(u.mobileno, ''),
		coalesce(lm.body, ''), coalesce(lm.created_on, c.created_on)
		FROM support_conversations c
		LEFT JOIN users u ON u.id = c.user_id
		LEFT JOIN LATERAL (SELECT body, created_on FROM support_messages m
		                   WHERE m.conversation_id = c.id ORDER BY created_on DESC LIMIT 1) lm ON true
		WHERE c.status = $1
		  -- A chat opened and left without a word isn't one to watch.
		  AND (c.status <> 'bot' OR lm.created_on IS NOT NULL)`
	args := []any{status}
	if agentID != "" {
		q += ` AND c.assigned_agent_id = $2`
		args = append(args, agentID)
	}
	// Open chats: longest waiting first. Closed ones: latest first, or the
	// cap would hide every chat closed after the first 200.
	order := ` ORDER BY coalesce(c.handed_off_on, c.created_on)`
	if status == "resolved" {
		order = ` ORDER BY coalesce(c.resolved_on, c.last_updated_on) DESC`
	}
	rows, err := r.db.Query(ctx, q+order+` LIMIT 200`, args...)
	if err != nil {
		return nil, fmt.Errorf("support queue: %w", err)
	}
	defer rows.Close()
	out := []SupportConversationSummary{}
	for rows.Next() {
		var s SupportConversationSummary
		c := &s.SupportConversation
		if err := rows.Scan(&c.ID, &c.UserID, &c.OrderID, &c.Status, &c.AssignedAgentID, &c.Misses,
			&c.ResolutionNote, &c.HandedOffOn, &c.ResolvedOn, &c.CreatedOn, &c.LastUpdatedOn,
			&c.NeedsAdmin, &c.AdminNote,
			&s.CustomerName, &s.CustomerPhone, &s.LastMessage, &s.LastMessageOn); err != nil {
			return nil, fmt.Errorf("scan queue: %w", err)
		}
		if s.CustomerName == "" {
			s.CustomerName = "Customer"
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// HelpTopics returns the active topics in display order.
func (r *SupportRepository) HelpTopics(ctx context.Context) ([]HelpTopic, error) {
	rows, err := r.db.Query(ctx, `SELECT id, title_en, title_ar, answer_en, answer_ar, examples, coalesce(action, ''), about_order, sort_order
		FROM help_topics WHERE is_active ORDER BY sort_order, id`)
	if err != nil {
		return nil, fmt.Errorf("help topics: %w", err)
	}
	defer rows.Close()
	out := []HelpTopic{}
	for rows.Next() {
		var t HelpTopic
		var ex []byte
		if err := rows.Scan(&t.ID, &t.TitleEn, &t.TitleAr, &t.AnswerEn, &t.AnswerAr, &ex, &t.Action, &t.AboutOrder, &t.SortOrder); err != nil {
			return nil, fmt.Errorf("scan topic: %w", err)
		}
		_ = json.Unmarshal(ex, &t.Examples)
		out = append(out, t)
	}
	return out, rows.Err()
}

// Orders as the assistant shows them ("order cards"): id, store, status,
// total, placed_on and the item names.
const orderCardCols = `trim(id), coalesce(restaurant_name, ''), coalesce(nullif(delivery_status, ''), status),
	coalesce(total_amount, 0)::float8, created_on,
	coalesce((SELECT jsonb_agg(e->>'name') FROM jsonb_array_elements(coalesce(items, '[]'::jsonb)) e
		WHERE coalesce(e->>'name', '') <> ''), '[]'::jsonb)`

func (r *SupportRepository) orderCards(ctx context.Context, query string, args ...any) ([]map[string]any, error) {
	rows, err := r.db.Query(ctx, `SELECT `+orderCardCols+` FROM orders `+query, args...)
	if err != nil {
		return nil, fmt.Errorf("orders: %w", err)
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, store, status string
		var total float64
		var placed time.Time
		var itemsJSON []byte
		if err := rows.Scan(&id, &store, &status, &total, &placed, &itemsJSON); err != nil {
			return nil, fmt.Errorf("scan order: %w", err)
		}
		items := []string{}
		if err := json.Unmarshal(itemsJSON, &items); err != nil {
			return nil, fmt.Errorf("order items: %w", err)
		}
		out = append(out, map[string]any{"id": id, "store": strings.TrimSpace(store), "status": status,
			"total": total, "placed_on": placed, "items": items})
	}
	return out, rows.Err()
}

func firstCard(cards []map[string]any, err error) (map[string]any, error) {
	if err != nil || len(cards) == 0 {
		return nil, err
	}
	return cards[0], nil
}

// LatestActiveOrder is the customer's most recent order from the last day
// that isn't delivered or cancelled, for "Where is my order?".
func (r *SupportRepository) LatestActiveOrder(ctx context.Context, userID string) (map[string]any, error) {
	return firstCard(r.orderCards(ctx, `WHERE user_id = $1 AND created_on > now() - interval '1 day'
		  AND coalesce(delivery_status, '') NOT IN ('delivered', 'cancelled') AND status NOT IN ('delivered', 'cancelled')
		ORDER BY created_on DESC LIMIT 1`, userID))
}

// RecentOrders are the customer's orders of the last 30 days, newest first
// (at most limit), for recognising which order they mean.
func (r *SupportRepository) RecentOrders(ctx context.Context, userID string, limit int) ([]map[string]any, error) {
	return r.orderCards(ctx, `WHERE user_id = $1 AND created_on > now() - interval '30 days'
		ORDER BY created_on DESC LIMIT $2`, userID, limit)
}

// CustomerOrder is one of the customer's own orders (nil if it isn't theirs).
func (r *SupportRepository) CustomerOrder(ctx context.Context, userID, orderID string) (map[string]any, error) {
	return firstCard(r.orderCards(ctx, `WHERE user_id = $1 AND trim(id) = trim($2)`, userID, orderID))
}

// LastBotMessage is the assistant's latest message in a chat (nil if none):
// its topic shows what it just answered, its meta what it's waiting for.
func (r *SupportRepository) LastBotMessage(ctx context.Context, conversationID string) (*SupportMessage, error) {
	var m SupportMessage
	var meta []byte
	err := r.db.QueryRow(ctx, `SELECT id, coalesce(topic_id, ''), coalesce(meta, '{}'::jsonb) FROM support_messages
		WHERE conversation_id = $1 AND sender = 'bot' ORDER BY created_on DESC LIMIT 1`, conversationID).Scan(&m.ID, &m.TopicID, &meta)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("last bot message: %w", err)
	}
	if err := json.Unmarshal(meta, &m.Meta); err != nil {
		return nil, fmt.Errorf("last bot message meta: %w", err)
	}
	return &m, nil
}
