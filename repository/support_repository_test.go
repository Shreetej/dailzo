package repository

import (
	"context"
	"testing"
)

// A customer's chat moves bot -> waiting_agent (handed off) -> with_agent
// (an agent took it) -> resolved; the next message opens a new chat.
func TestSupportConversationLifecycle(t *testing.T) {
	pool := testDB(t)
	repo := NewSupportRepository(pool)
	ctx := context.Background()
	user := seedTestUser(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM support_conversations WHERE user_id = $1`, user)
	})

	c, err := repo.OpenConversation(ctx, user)
	if err != nil || c.Status != "bot" {
		t.Fatalf("open: %+v %v", c, err)
	}
	again, _ := repo.OpenConversation(ctx, user)
	if again.ID != c.ID {
		t.Fatalf("a second open made a new chat %s, want %s", again.ID, c.ID)
	}

	m1, err := repo.AddMessage(ctx, SupportMessage{ConversationID: c.ID, Sender: "customer", SenderID: user, Body: "where is my order"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if _, err := repo.AddMessage(ctx, SupportMessage{ConversationID: c.ID, Sender: "bot", Body: "Here it is", TopicID: "where_order",
		Meta: map[string]any{"suggestions": []string{"refund"}}}); err != nil {
		t.Fatalf("add bot: %v", err)
	}
	if last, err := repo.LastBotMessage(ctx, c.ID); err != nil || last == nil || last.TopicID != "where_order" || last.Meta["suggestions"] == nil {
		t.Fatalf("last bot message = %+v %v, want the where_order reply", last, err)
	}
	if o, err := repo.CustomerOrder(ctx, user, "NOT-AN-ORDER"); err != nil || o != nil {
		t.Fatalf("someone else's / no order = %v %v, want nil", o, err)
	}
	if list, err := repo.RecentOrders(ctx, user, 5); err != nil || len(list) != 0 {
		t.Fatalf("new user's orders = %v %v, want none", list, err)
	}
	after, _ := repo.Messages(ctx, c.ID, m1.ID)
	if len(after) != 1 || after[0].Sender != "bot" || after[0].Meta["suggestions"] == nil {
		t.Fatalf("messages after the first = %+v, want the bot reply with its meta", after)
	}

	if err := repo.HandOff(ctx, c.ID); err != nil {
		t.Fatalf("handoff: %v", err)
	}
	queue, _ := repo.Queue(ctx, "waiting_agent", "")
	if !hasConversation(queue, c.ID) {
		t.Fatalf("handed-off chat not in the waiting queue")
	}

	agent := seedTestUser(t, pool)
	if err := repo.Claim(ctx, c.ID, agent); err != nil {
		t.Fatalf("claim: %v", err)
	}
	other := seedTestUser(t, pool)
	if err := repo.Claim(ctx, c.ID, other); err != ErrConversationTaken {
		t.Fatalf("second agent claim = %v, want ErrConversationTaken", err)
	}
	mine, _ := repo.Queue(ctx, "with_agent", agent)
	if !hasConversation(mine, c.ID) {
		t.Fatalf("claimed chat not in the agent's list")
	}

	if err := repo.Resolve(ctx, c.ID, agent, "Refund issued"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	// Polling after a message still finds its (now resolved) chat.
	held, err := repo.ConversationOfMessage(ctx, user, m1.ID)
	if err != nil || held.ID != c.ID || held.Status != "resolved" {
		t.Fatalf("chat of the first message = %+v %v, want the resolved chat", held, err)
	}
	if _, err := repo.ConversationOfMessage(ctx, agent, m1.ID); err != ErrConversationNotFound {
		t.Fatalf("someone else's message = %v, want not found", err)
	}
	next, _ := repo.OpenConversation(ctx, user)
	if next.ID == c.ID || next.Status != "bot" {
		t.Fatalf("after resolving, open = %+v, want a new bot chat", next)
	}
}

func TestHelpTopics(t *testing.T) {
	pool := testDB(t)
	topics, err := NewSupportRepository(pool).HelpTopics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(topics) == 0 {
		t.Skip("no help topics (migration 036 not applied)")
	}
	for _, tp := range topics {
		if tp.TitleEn == "" || tp.TitleAr == "" || tp.AnswerEn == "" || tp.AnswerAr == "" || len(tp.Examples) == 0 {
			t.Errorf("topic %s is missing text or examples: %+v", tp.ID, tp)
		}
	}
}

func hasConversation(list []SupportConversationSummary, id string) bool {
	for _, c := range list {
		if c.ID == id {
			return true
		}
	}
	return false
}
