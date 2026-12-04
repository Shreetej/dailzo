package repository

import (
	"context"
	"strings"
	"testing"
	"time"

	"dailzo/models"
)

// A grocery item keeps its low-stock alert, expiry and storage when added,
// and its brand, unit and pack size when edited.
func TestGroceryItemFields(t *testing.T) {
	pool := testDB(t)
	repo := NewFoodProductRepository(pool)
	user := GetIdToRecord("GIFUSR")
	if _, err := pool.Exec(context.Background(), `INSERT INTO users (id, username) VALUES ($1, $1)`, user); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	//nolint:staticcheck // the repository reads the signed-in user from this key
	ctx := context.WithValue(context.Background(), "user_id", user)

	threshold, stock := 7, 40
	storage, brand, unit := "chilled", "Almarai", "L"
	weight := 1.0
	expiry := time.Now().AddDate(0, 0, 10).Truncate(24 * time.Hour)
	id, err := repo.CreateFoodProduct(ctx, models.FoodProduct{
		Name: "Test Laban", Kind: "grocery", Type: "veg", Price: 6, StockQuantity: &stock,
		LowStockThreshold: &threshold, ExpiryDate: &expiry, StorageType: &storage,
		Brand: &brand, Unit: &unit, Weight: &weight,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM food_products WHERE id = $1`, id)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, user)
	})

	var gotThreshold int
	var gotStorage string
	var gotExpiry time.Time
	if err := pool.QueryRow(ctx, `SELECT low_stock_threshold, storage_type, expiry_date FROM food_products WHERE id = $1`, id).
		Scan(&gotThreshold, &gotStorage, &gotExpiry); err != nil {
		t.Fatal(err)
	}
	if gotThreshold != 7 || gotStorage != "chilled" || gotExpiry.Format("2006-01-02") != expiry.Format("2006-01-02") {
		t.Errorf("saved threshold=%d storage=%q expiry=%v", gotThreshold, gotStorage, gotExpiry)
	}

	if err := repo.PatchProduct(ctx, id, map[string]interface{}{"brand": "Nadec", "unit": "ml", "weight": 500.0, "low_stock_threshold": 3}); err != nil {
		t.Fatal(err)
	}
	var b, u string
	var w float64
	if err := pool.QueryRow(ctx, `SELECT brand, unit, weight::float8, low_stock_threshold FROM food_products WHERE id = $1`, id).
		Scan(&b, &u, &w, &gotThreshold); err != nil {
		t.Fatal(err)
	}
	if b != "Nadec" || u != "ml" || w != 500 || gotThreshold != 3 {
		t.Errorf("after edit brand=%q unit=%q weight=%v threshold=%d", b, u, w, gotThreshold)
	}

	// The partner's product list carries them too.
	role := "grocery"
	list, err := repo.GetProductsWithFilters(ctx, nil, nil, nil, nil, &role, user)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range list {
		if p.ID == id || strings.TrimSpace(p.ID) == strings.TrimSpace(id) {
			found = true
			if p.Brand == nil || *p.Brand != "Nadec" || p.Unit == nil || *p.Unit != "ml" || p.StorageType == nil || *p.StorageType != "chilled" {
				t.Errorf("listed item lost its details: %+v", p)
			}
		}
	}
	if !found {
		t.Errorf("the item isn't in the partner's list")
	}
}
