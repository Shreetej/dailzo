package repository

import (
	"context"
	"errors"
	"testing"
)

// A partner saves a dish's choices: new groups and options are added, sent
// ones are updated in the order given, missing ones are removed (hidden from
// customers but kept for carts), and ids from another dish are refused.
func TestSaveProductOptionGroups(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()

	// Two throwaway dishes, so no real menu is touched; deleting them takes
	// their choices with them.
	productID, otherID := GetIdToRecord("PFTEST"), GetIdToRecord("PFTEST")
	for _, id := range []string{productID, otherID} {
		if _, err := pool.Exec(ctx, `INSERT INTO food_products (id, name, type, price, kind) VALUES ($1, 'Test dish', 'veg', 10, 'food')`, id); err != nil {
			t.Fatalf("seed dish: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM food_products WHERE id = ANY($1)`, []string{productID, otherID})
	})

	save := func(id string, groups []OptionGroupInput) []map[string]any {
		t.Helper()
		if err := repo.SaveProductOptionGroups(ctx, id, groups); err != nil {
			t.Fatalf("save: %v", err)
		}
		got, err := repo.VendorProductOptionGroups(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	got := save(productID, []OptionGroupInput{
		{Name: "Size", Selection: "single", IsRequired: true, IsActive: true, Options: []OptionInput{
			{Label: "Regular", IsActive: true}, {Label: "Large", PriceDelta: 90, IsActive: true},
		}},
		{Name: "Extras", Selection: "multi", IsActive: true, Options: []OptionInput{
			{Label: "Cheese", PriceDelta: 50, IsActive: true}, {Label: "Gravy", PriceDelta: 40, IsActive: false},
		}},
	})
	if len(got) != 2 || got[0]["name"] != "Size" || got[1]["name"] != "Extras" {
		t.Fatalf("groups = %v", got)
	}
	inputs := toInputs(got)

	// Customers see only switched-on options.
	public, err := repo.GetProductOptionGroups(ctx, productID)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(toInputs(public)[1].Options); n != 1 {
		t.Fatalf("customers see %d extras, want 1 (gravy is off)", n)
	}

	// Reorder, rename, drop "Regular" and the whole Extras group.
	size := inputs[0]
	size.Name = "Portion"
	size.Options = []OptionInput{size.Options[1]}
	got = save(productID, []OptionGroupInput{size})
	if len(got) != 1 || got[0]["name"] != "Portion" || len(toInputs(got)[0].Options) != 1 {
		t.Fatalf("after removing = %v", got)
	}
	var removed int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM product_options o JOIN product_option_groups g ON g.id = o.group_id
		WHERE g.product_id = $1 AND o.id = ANY($2) AND o.removed_at IS NOT NULL AND NOT o.is_active`,
		productID, []string{inputs[0].Options[0].ID, inputs[1].Options[0].ID}).Scan(&removed); err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("removed options kept and switched off: %d, want 2", removed)
	}

	// Another dish can't take over this dish's group.
	err = repo.SaveProductOptionGroups(ctx, otherID, []OptionGroupInput{size})
	if !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("foreign group id: err = %v, want ErrInvalidOptions", err)
	}

	for _, bad := range [][]OptionGroupInput{
		{{Name: " ", Selection: "single", Options: []OptionInput{{Label: "a"}}}},
		{{Name: "x", Selection: "some", Options: []OptionInput{{Label: "a"}}}},
		{{Name: "x", Selection: "single"}},
		{{Name: "x", Selection: "multi", Options: []OptionInput{{Label: "a", PriceDelta: -1}}}},
	} {
		if err := repo.SaveProductOptionGroups(ctx, productID, bad); !errors.Is(err, ErrInvalidOptions) {
			t.Fatalf("%+v: err = %v, want ErrInvalidOptions", bad, err)
		}
	}
}

// toInputs turns the listed groups back into what the app would send.
func toInputs(groups []map[string]any) []OptionGroupInput {
	var out []OptionGroupInput
	for _, g := range groups {
		in := OptionGroupInput{
			ID:         strVal(g["id"]),
			Name:       strVal(g["name"]),
			Selection:  strVal(g["selection"]),
			IsRequired: g["is_required"] == true,
			IsActive:   g["is_active"] != false,
		}
		opts, _ := g["options"].([]any)
		for _, raw := range opts {
			o, _ := raw.(map[string]any)
			in.Options = append(in.Options, OptionInput{
				ID:         strVal(o["id"]),
				Label:      strVal(o["label"]),
				PriceDelta: toFloat(o["price_delta"]),
				IsActive:   o["is_active"] != false,
			})
		}
		out = append(out, in)
	}
	return out
}
