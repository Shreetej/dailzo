package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A partner lists and edits only their own outlets; bad hours are refused
// and the address is merged so its photo and pin survive an edit.
func TestMyOutlets(t *testing.T) {
	pool := testDB(t)
	repo := NewRegistrationRepository(pool)
	ctx := context.Background()

	owner, stranger := GetIdToRecord("OUTUSR"), GetIdToRecord("OUTUSR")
	rest, outlet := GetIdToRecord("OUTRST"), GetIdToRecord("OUTVO")
	for _, u := range []string{owner, stranger} {
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, username) VALUES ($1, $1)`, u); err != nil {
			t.Fatalf("seed user: %v", err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM vendor_outlets WHERE id = $1`, outlet)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{owner, stranger})
	})
	if _, err := pool.Exec(ctx, `INSERT INTO restaurants (id, name, address, created_by) VALUES ($1, 'Outlet Test', 'x', $2)`, rest, owner); err != nil {
		t.Fatalf("seed restaurant: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO vendor_outlets (id, restaurant_id, address) VALUES ($1, $2, '{"city":"Old","latitude":"24.7"}')`, outlet, rest); err != nil {
		t.Fatalf("seed outlet: %v", err)
	}

	mine, err := repo.MyOutlets(ctx, owner)
	if err != nil || len(mine) != 1 || mine[0]["id"] != outlet || mine[0]["restaurant_name"] != "Outlet Test" {
		t.Fatalf("my outlets = %v, %v", mine, err)
	}
	if theirs, _ := repo.MyOutlets(ctx, stranger); len(theirs) != 0 {
		t.Errorf("a stranger sees %d outlets", len(theirs))
	}

	hours := map[string]map[string]string{"monday": {"open": "09:00", "close": "24:00"}}
	if err := repo.UpdateMyOutlet(ctx, stranger, outlet, OutletChanges{OperatingHours: hours}); !errors.Is(err, ErrOutletNotFound) {
		t.Errorf("stranger edit: want ErrOutletNotFound, got %v", err)
	}
	bad := map[string]map[string]string{"monday": {"open": "9am", "close": "23:00"}}
	if err := repo.UpdateMyOutlet(ctx, owner, outlet, OutletChanges{OperatingHours: bad}); !errors.Is(err, ErrInvalidOutlet) {
		t.Errorf("bad hours: want ErrInvalidOutlet, got %v", err)
	}

	cost, off := 150, false
	err = repo.UpdateMyOutlet(ctx, owner, outlet+" ", OutletChanges{
		OperatingHours: hours, CostForTwo: &cost, IsActive: &off,
		Cuisines: []string{" Burgers ", ""}, Address: map[string]interface{}{"city": "Riyadh"},
	})
	if err != nil {
		t.Fatalf("owner edit: %v", err)
	}
	var gotHours, gotAddress string
	var gotCost int
	var gotActive bool
	var gotCuisines []string
	if err := pool.QueryRow(ctx, `SELECT operating_hours::text, address::text, cost_for_two, is_active, cuisines FROM vendor_outlets WHERE id = $1`, outlet).
		Scan(&gotHours, &gotAddress, &gotCost, &gotActive, &gotCuisines); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotHours, `"close": "24:00"`) || gotCost != 150 || gotActive ||
		len(gotCuisines) != 1 || gotCuisines[0] != "Burgers" {
		t.Errorf("saved hours=%s cost=%d active=%v cuisines=%v", gotHours, gotCost, gotActive, gotCuisines)
	}
	if !strings.Contains(gotAddress, `"city": "Riyadh"`) || !strings.Contains(gotAddress, `"latitude": "24.7"`) {
		t.Errorf("address not merged: %s", gotAddress)
	}
}

// A partner with a restaurant can add an outlet; someone without one can't.
func TestCreateMyOutlet(t *testing.T) {
	pool := testDB(t)
	repo := NewRegistrationRepository(pool)
	ctx := context.Background()
	owner, nobody := GetIdToRecord("OUTUSR"), GetIdToRecord("OUTUSR")
	rest := GetIdToRecord("OUTRST")
	for _, u := range []string{owner, nobody} {
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, username) VALUES ($1, $1)`, u); err != nil {
			t.Fatalf("seed user: %v", err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM vendor_outlets WHERE restaurant_id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{owner, nobody})
	})
	if _, err := pool.Exec(ctx, `INSERT INTO restaurants (id, name, address, created_by) VALUES ($1, 'New Outlet Test', 'x', $2)`, rest, owner); err != nil {
		t.Fatalf("seed restaurant: %v", err)
	}
	cost := 80
	id, err := repo.CreateMyOutlet(ctx, owner, OutletChanges{CostForTwo: &cost,
		Address: map[string]interface{}{"street": "King Fahd Rd", "city": "Riyadh"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	mine, _ := repo.MyOutlets(ctx, owner)
	if len(mine) != 1 || mine[0]["id"] != id || mine[0]["cost_for_two"] != 80 || mine[0]["is_active"] != true {
		t.Errorf("after create: %v", mine)
	}
	if _, err := repo.CreateMyOutlet(ctx, nobody, OutletChanges{}); !errors.Is(err, ErrOutletNotFound) {
		t.Errorf("no restaurant: want ErrOutletNotFound, got %v", err)
	}
}
