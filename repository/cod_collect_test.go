package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"dailzo/models"
)

// Only the rider carrying a cash order (or Trdin) records its cash; the whole
// amount is captured and written to the ledger once.
func TestCODCollected(t *testing.T) {
	pool := testDB(t)
	repo := NewPaymentV2Repository(pool)
	started := time.Now()
	ctx := context.Background()

	customer, rider, stranger := GetIdToRecord("CODU"), GetIdToRecord("CODU"), GetIdToRecord("CODU")
	o1, o2 := GetIdToRecord("ORCOD"), GetIdToRecord("ORCOD")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	orders := []string{o1, o2}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM payment_ledger WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM payment_events WHERE payment_id IN (SELECT id FROM payments WHERE order_id = ANY($1))`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM payments WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_profiles WHERE user_id = $1`, rider)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{customer, rider, stranger})
	})
	exec(`INSERT INTO users (id, username) VALUES ($1, $1), ($2, $2), ($3, $3)`, customer, rider, stranger)
	exec(`INSERT INTO orders (id, status, user_id, total_amount, delivery_person_id, payment_method) VALUES
	      ($1, 'picked_up', $3, 57.5, $4, 'Cash On Delivery'), ($2, 'picked_up', $3, 20, $4, 'Cash On Delivery')`,
		o1, o2, customer, rider)
	pay := func(order string, amount float64) string {
		t.Helper()
		p, err := repo.Create(ctx, models.PaymentV2{OrderID: order, UserID: customer, Method: "cod", Gateway: "cod",
			Currency: "SAR", Amount: amount, Status: models.StatusCODPending, IsCOD: true})
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	p1, p2 := pay(o1, 57.5), pay(o2, 20)

	// The rider's task says how much cash to take.
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, city, vehicle_type, vehicle_number, license_number, kyc_status, created_on, last_updated_on)
	      VALUES ($1, $2, 'Cash Rider', '1', 'Riyadh', 'bike', 'X1', 'L1', 'verified', localtimestamp, localtimestamp)`, GetIdToRecord("DLVR"), rider)
	exec(`UPDATE orders SET last_updated_on = localtimestamp + interval '1 minute' WHERE id = $1`, o1)
	task, err := NewDeliveryRepository(pool).GetActiveTask(ctx, rider)
	if err != nil || task == nil || task.OrderID != o1 || task.CashDue != 57.5 {
		t.Fatalf("task = %+v, %v", task, err)
	}

	got, err := repo.PendingCOD(ctx, o1)
	if err != nil || got == nil || got.ID != p1 {
		t.Fatalf("pending = %+v, %v", got, err)
	}
	if _, err := repo.SetCODCollected(ctx, p1, stranger, false); !errors.Is(err, ErrNotOrderRider) {
		t.Fatalf("a stranger recorded the cash: %v", err)
	}
	p, err := repo.SetCODCollected(ctx, p1, rider, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != models.StatusCODCollected || p.AmountCaptured != 57.5 || p.CODCollectedBy != rider || p.CODCollectedAt == nil {
		t.Errorf("collected = %+v", p)
	}
	var ledger float64
	var entries int
	if err := pool.QueryRow(ctx, `SELECT coalesce(sum(amount), 0)::float8, count(*)::int FROM payment_ledger
	      WHERE payment_id = $1 AND entry_type = $2`, p1, models.EntryCODCollect).Scan(&ledger, &entries); err != nil {
		t.Fatal(err)
	}
	if ledger != 57.5 || entries != 1 {
		t.Errorf("ledger %v in %d rows, want 57.5 in 1", ledger, entries)
	}
	if got, err := repo.PendingCOD(ctx, o1); err != nil || got != nil {
		t.Errorf("still pending after collection: %+v, %v", got, err)
	}
	if task, err := NewDeliveryRepository(pool).GetActiveTask(ctx, rider); err != nil || task == nil || task.CashDue != 0 {
		t.Errorf("cash still due after collection: %+v, %v", task, err)
	}
	// A retry (the app lost the answer) changes nothing.
	if p, err := repo.SetCODCollected(ctx, p1, rider, false); err != nil || p.AmountCaptured != 57.5 {
		t.Errorf("retry = %+v, %v", p, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*)::int FROM payment_ledger WHERE payment_id = $1`, p1).Scan(&entries); err != nil || entries != 1 {
		t.Errorf("ledger rows after retry = %d, %v", entries, err)
	}
	// Trdin can record it for the rider.
	if p, err := repo.SetCODCollected(ctx, p2, stranger, true); err != nil || p.Status != models.StatusCODCollected {
		t.Errorf("admin collect = %+v, %v", p, err)
	}

	// Reconciliation counts the cash collected in its window.
	run, err := repo.RunReconciliation(ctx, "daily", started, time.Now().Add(time.Minute))
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM reconciliation_runs WHERE id = $1`, run.ID)
	})
	if err != nil || run.Status != "completed" || run.CODCollectedTotal != 77.5 {
		t.Errorf("run = %+v, %v", run, err)
	}
}
