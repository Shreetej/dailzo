package repository

import (
	"context"
	"errors"
	"testing"
)

// A partner reads and edits their own restaurant profile; bank status comes
// from the stored bank details, and bad values are refused.
func TestMyBusiness(t *testing.T) {
	pool := testDB(t)
	repo := NewRegistrationRepository(pool)
	ctx := context.Background()

	owner, stranger := GetIdToRecord("BIZUSR"), GetIdToRecord("BIZUSR")
	rest := GetIdToRecord("BIZRST")
	for _, u := range []string{owner, stranger} {
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, username) VALUES ($1, $1)`, u); err != nil {
			t.Fatalf("seed user: %v", err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM vendor_registrations WHERE user_id = $1`, owner)
		_, _ = pool.Exec(bg, `DELETE FROM restaurant_registrations WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{owner, stranger})
	})
	if _, err := pool.Exec(ctx, `INSERT INTO restaurants (id, name, address, created_by, cuisines, delivery_time, commission_rate, bank_details)
		VALUES ($1, 'Biz Test', 'x', $2, 'Burgers, Snacks', '20-25', 15, '{"bank_name":"Al Rajhi","account_number":"SA0012345678"}')`, rest, owner); err != nil {
		t.Fatalf("seed restaurant: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO vendor_registrations (user_id, user_type, payload, status)
		VALUES ($1, 'restaurant', '{"first_name":"Owner","mobile_no":"9800000000","city":"Mumbai","restaurant_type":"dine_in"}', 'approved')`, owner); err != nil {
		t.Fatalf("seed registration: %v", err)
	}

	b, err := repo.MyBusiness(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != rest || len(b.Cuisines) != 2 || b.Cuisines[1] != "Snacks" || !b.HasBank || b.BankLast4 != "5678" ||
		b.CommissionPct != 15 || b.Phone != "9800000000" || b.Type != "dine_in" || b.OwnerName != "Owner" {
		t.Errorf("profile = %+v", b)
	}
	// A bank kept only on the restaurant's registration counts too.
	if _, err := pool.Exec(ctx, `UPDATE restaurants SET bank_details = '{}' WHERE id = $1`, rest); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO restaurant_registrations (id, user_id, payload) VALUES ($1, $2, '{"bank_name":"Test Bank","bank_account_number":"0000009876"}')`, rest, owner); err != nil {
		t.Fatalf("seed restaurant registration: %v", err)
	}
	if b, _ := repo.MyBusiness(ctx, owner); !b.HasBank || b.BankName != "Test Bank" || b.BankLast4 != "9876" {
		t.Errorf("registration bank: %+v", b)
	}

	if _, err := repo.MyBusiness(ctx, stranger); !errors.Is(err, ErrBusinessNotFound) {
		t.Errorf("stranger: want ErrBusinessNotFound, got %v", err)
	}

	bad := "soon"
	if err := repo.UpdateMyBusiness(ctx, owner, BusinessChanges{DeliveryTime: &bad}); !errors.Is(err, ErrInvalidBusiness) {
		t.Errorf("bad delivery time: want ErrInvalidBusiness, got %v", err)
	}
	dt, city, typ := "30-35", "Riyadh", "cloud_kitchen"
	if err := repo.UpdateMyBusiness(ctx, owner, BusinessChanges{
		Cuisines: []string{" Burgers ", "Fries"}, DeliveryTime: &dt, City: &city, Type: &typ,
	}); err != nil {
		t.Fatal(err)
	}
	b, _ = repo.MyBusiness(ctx, owner)
	if b.DeliveryTime != "30-35" || b.City != "Riyadh" || b.Type != "cloud_kitchen" || b.Cuisines[0] != "Burgers" || b.Cuisines[1] != "Fries" {
		t.Errorf("after edit = %+v", b)
	}
	if b.OwnerName != "Owner" {
		t.Errorf("the edit dropped other registration fields: %+v", b)
	}
}
