package repository

import (
	"context"
	"encoding/json"
	"testing"
)

// An outlet saved with only its hours (no type, menu or delivery time) still
// lists, with its hours as saved, so the partner app shows what was set.
func TestGetVendorOutletsWithBlanks(t *testing.T) {
	pool := testDB(t)
	repo := NewRegistrationRepository(pool)
	ctx := context.Background()
	rest, outlet := GetIdToRecord("QARST"), GetIdToRecord("QAOUT")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM vendor_outlets WHERE id = $1`, outlet)
	})
	if _, err := pool.Exec(ctx, `INSERT INTO vendor_outlets (id, restaurant_id, operating_hours)
VALUES ($1, $2, '{"monday": {"open": "09:00", "close": "05:00"}}')`, outlet, rest); err != nil {
		t.Fatalf("seed: %v", err)
	}
	list, err := repo.GetVendorOutlets(ctx, rest)
	if err != nil || len(list) != 1 {
		t.Fatalf("outlets = %v %v, want one", list, err)
	}
	var hours map[string]map[string]string
	if err := json.Unmarshal(list[0]["operating_hours"].(json.RawMessage), &hours); err != nil || hours["monday"]["close"] != "05:00" {
		t.Fatalf("hours = %v %v", hours, err)
	}
	if list[0]["menu"] != "" || list[0]["outlet_type"] != "" {
		t.Fatalf("blank fields = %v / %v, want empty", list[0]["menu"], list[0]["outlet_type"])
	}
}
