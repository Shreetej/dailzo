package repository

import (
	"context"
	"errors"
	"testing"
)

// Admin adds an agent and a supervisor; the agent takes a complaint past the
// partner's 2 hours and settles it within their limit, sends a bigger one to
// admin; a supervisor reassigns; going on a break hands work back; a chat
// handed over goes straight to the online agent.
func TestSupportDesk(t *testing.T) {
	pool := testDB(t)
	repo := NewSupportDeskRepository(pool)
	chats := NewSupportRepository(pool)
	ctx := context.Background()

	admin, customer, owner := GetIdToRecord("SDUSR"), GetIdToRecord("SDUSR"), GetIdToRecord("SDUSR")
	rest, order := GetIdToRecord("SDRST"), GetIdToRecord("ORSD")
	late, big, other := GetIdToRecord("CMPSD"), GetIdToRecord("CMPSD"), GetIdToRecord("CMPSD")
	tag := GetIdToRecord("sd")
	agentEmail, supEmail := tag+"-agent@trdin.test", tag+"-sup@trdin.test"
	var staff []string
	var conv string
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM support_messages WHERE conversation_id = $1`, conv)
		_, _ = pool.Exec(bg, `DELETE FROM support_conversations WHERE id = $1`, conv)
		_, _ = pool.Exec(bg, `DELETE FROM refunds WHERE order_id = $1`, order)
		_, _ = pool.Exec(bg, `DELETE FROM complaints WHERE id = ANY($1)`, []string{late, big, other})
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = $1`, order)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, append(staff, admin, customer, owner))
	})
	exec(`INSERT INTO users (id, username, user_type) VALUES ($1, $1, 'admin'), ($2, $2, 'customer'), ($3, $3, 'restaurant')`, admin, customer, owner)
	exec(`INSERT INTO restaurants (id, name, address, created_by) VALUES ($1, 'Desk Test', 'x', $2)`, rest, owner)
	exec(`INSERT INTO orders (id, status, items, restaurant_id, total_amount, user_id) VALUES ($1, 'delivered', '[]', $2, 300, $3)`, order, rest, customer)
	// One past the partner's 2 hours, one sent to Trdin, one still with the partner.
	exec(`INSERT INTO complaints (id, order_id, user_id, complaint_type, description, status, partner_due_on, escalated_on) VALUES
	      ($1, $4, $5, 'food_quality', 'Cold', 'open', localtimestamp - interval '5 min', NULL),
	      ($2, $4, $5, 'missing_item', 'Missing', 'escalated', localtimestamp + interval '1 hour', localtimestamp),
	      ($3, $4, $5, 'other', 'Hmm', 'open', localtimestamp + interval '1 hour', NULL)`, late, big, other, order, customer)

	// Adding people: bad input refused, the same email twice refused.
	if _, err := repo.AddStaff(ctx, admin, StaffInput{Name: "No Email", Role: "agent", Handles: []string{"chats"}}); !errors.Is(err, ErrInvalidStaff) {
		t.Errorf("no email: %v", err)
	}
	agent, err := repo.AddStaff(ctx, admin, StaffInput{Name: "Sara Ahmed", Email: agentEmail, Role: "agent",
		Languages: []string{"en", "ar"}, Handles: []string{"chats", "complaints"}, RefundLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	staff = append(staff, agent)
	sup, err := repo.AddStaff(ctx, admin, StaffInput{Name: "Omar Lead", Email: supEmail, Role: "supervisor", Handles: []string{"complaints"}})
	if err != nil {
		t.Fatal(err)
	}
	staff = append(staff, sup)
	if _, err := repo.AddStaff(ctx, admin, StaffInput{Name: "Again", Email: agentEmail, Role: "agent", Handles: []string{"chats"}}); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("same email twice: %v", err)
	}
	if role, limit, _ := repo.Role(ctx, agent); role != DeskAgent || limit != 100 {
		t.Errorf("agent role = %s %v", role, limit)
	}
	if role, limit, _ := repo.Role(ctx, sup); role != DeskSupervisor || limit != 500 {
		t.Errorf("supervisor role = %s %v", role, limit)
	}
	if _, _, err := repo.Role(ctx, customer); !errors.Is(err, ErrNotStaff) {
		t.Errorf("a customer on the desk: %v", err)
	}

	// The waiting list has the overdue one and the one sent to Trdin, not the other.
	waiting, err := repo.Cases(ctx, DeskWaiting, "")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, c := range waiting {
		ids[c.ID] = true
	}
	if !ids[late] || !ids[big] || ids[other] {
		t.Errorf("waiting = %v", ids)
	}

	// Take the overdue one: it moves to Trdin. Over the limit is refused.
	if err := repo.Take(ctx, agent, late); err != nil {
		t.Fatal(err)
	}
	if c, _ := repo.Case(ctx, late); c.Stage != StageWithTrdin || c.AgentID != agent || c.EscalatedBy != "overdue" {
		t.Errorf("after taking: %+v", c)
	}
	if err := repo.Decide(ctx, agent, late, Decision{Culprit: "restaurant", Refund: 150}); !errors.Is(err, ErrOverLimit) {
		t.Errorf("over the agent's limit: %v", err)
	}
	if err := repo.Decide(ctx, agent, big, Decision{Culprit: "restaurant", Refund: 10}); !errors.Is(err, ErrNotYours) {
		t.Errorf("deciding one the agent didn't take: %v", err)
	}
	if err := repo.Decide(ctx, agent, late, Decision{Culprit: "restaurant", Refund: 40, Note: "Cold food"}); err != nil {
		t.Fatal(err)
	}
	c, _ := repo.Case(ctx, late)
	if c.Stage != StageResolved || c.RefundAmount != 40 || c.RefundPaidBy != "restaurant" || c.Culprit != "restaurant" {
		t.Errorf("after deciding: %+v", c)
	}

	// The bigger one goes to admin with a suggestion; only admin settles it.
	if err := repo.Take(ctx, agent, big); err != nil {
		t.Fatal(err)
	}
	if err := repo.SendToAdmin(ctx, agent, big, Decision{Culprit: "trdin", Refund: 300, Note: "Full refund"}); err != nil {
		t.Fatal(err)
	}
	if c, _ := repo.Case(ctx, big); c.Stage != StageWithAdmin || c.SuggestedRefund == nil || *c.SuggestedRefund != 300 || c.AgentSuggestion != "Full refund" {
		t.Errorf("sent to admin: %+v", c)
	}
	if err := repo.Decide(ctx, sup, big, Decision{Culprit: "trdin", Refund: 300}); !errors.Is(err, ErrNotYours) {
		t.Errorf("supervisor settling admin's: %v", err)
	}
	// Both complaints are about the same order of 300, and 40 is already
	// back with the customer: the refunds can't add up to more than 300.
	if err := repo.Decide(ctx, admin, big, Decision{Culprit: "trdin", Refund: 300}); !errors.Is(err, ErrBadRefund) {
		t.Errorf("refunding more than is left on the order: %v", err)
	}
	if err := repo.Decide(ctx, admin, big, Decision{Culprit: "trdin", Refund: 260}); err != nil {
		t.Fatal(err)
	}
	if c, _ := repo.Case(ctx, big); c.RefundPaidBy != "trdin" || c.RefundAmount != 260 {
		t.Errorf("admin's decision: %+v", c)
	}

	// The supervisor gives the last one to the agent; a break hands it back.
	if err := repo.Reassign(ctx, other, agent); err != nil {
		t.Fatal(err)
	}
	if mine, _ := repo.Cases(ctx, DeskMine, agent); len(mine) != 1 || mine[0].ID != other {
		t.Errorf("agent's own = %+v", mine)
	}
	if err := repo.SetStatus(ctx, agent, "break"); err != nil {
		t.Fatal(err)
	}
	if mine, _ := repo.Cases(ctx, DeskMine, agent); len(mine) != 0 {
		t.Errorf("still has %d after a break", len(mine))
	}

	// Online again: a chat the bot hands over goes straight to them.
	if err := repo.SetStatus(ctx, agent, "online"); err != nil {
		t.Fatal(err)
	}
	cv, err := chats.OpenConversation(ctx, customer)
	if err != nil {
		t.Fatal(err)
	}
	conv = cv.ID
	if err := chats.HandOff(ctx, conv); err != nil {
		t.Fatal(err)
	}
	if got, _ := chats.Conversation(ctx, conv); got.Status != "with_agent" || got.AssignedAgentID != agent {
		t.Errorf("handed-over chat = %+v", got)
	}
	if err := repo.ChatToAdmin(ctx, agent, conv, "Needs a manager"); err != nil {
		t.Fatal(err)
	}

	me, err := repo.Me(ctx, agent)
	if err != nil || me.Name != "Sara Ahmed" || me.ComplaintsToday != 1 || me.RefundsToday != 40 || me.Status != "online" {
		t.Errorf("me = %+v, %v", me, err)
	}
	o, err := repo.Overview(ctx)
	if err != nil || o.AgentsOnline < 1 || o.ChatsSentToAdmin < 1 {
		t.Errorf("overview = %+v, %v", o, err)
	}
	// Turning the account off takes them off the desk.
	off := false
	if err := repo.UpdateStaff(ctx, agent, nil, nil, &off); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.Role(ctx, agent); !errors.Is(err, ErrNotStaff) {
		t.Errorf("a turned-off agent: %v", err)
	}
}
