package repository

import (
	"context"
	"testing"
)

// A status change is recorded without a delivery task, and the trail must
// still read: before, one such event made the whole trail fail.
func TestGetTraceEvents_WithoutTask(t *testing.T) {
	pool := testDB(t)
	repo := NewDeliveryRepository(pool)
	ctx := context.Background()
	order := GetIdToRecord("ORDTEST")
	if _, err := pool.Exec(ctx, `INSERT INTO orders (id, status, items, total_amount, created_on)
		VALUES ($1, 'picked_up', '[]', 10, localtimestamp)`, order); err != nil {
		t.Fatalf("seed order: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM delivery_trace_events WHERE order_id = $1`, order); err != nil {
			t.Errorf("cleanup events: %v", err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM orders WHERE id = $1`, order); err != nil {
			t.Errorf("cleanup order: %v", err)
		}
	})
	if _, err := pool.Exec(ctx, `INSERT INTO delivery_trace_events (id, order_id, status, timestamp, actor_type, notes)
		VALUES ($1, $2, 'picked_up', localtimestamp, NULL, NULL)`, GetIdToRecord("DTRCTEST"), order); err != nil {
		t.Fatalf("seed event: %v", err)
	}
	events, err := repo.GetTraceEvents(ctx, order)
	if err != nil {
		t.Fatalf("GetTraceEvents: %v", err)
	}
	if len(events) != 1 || events[0].Status != "picked_up" || events[0].DeliveryTaskID != "" {
		t.Fatalf("events = %+v", events)
	}
}
