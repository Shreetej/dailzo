package repository

import (
	"context"
	"testing"

	"dailzo/models"
)

//nolint:staticcheck // the repository reads the user id from a plain string key
func userCtx(id string) context.Context {
	return context.WithValue(context.Background(), "user_id", id) //nolint:staticcheck
}

func strPtr(s string) *string { return &s }

// Saved delivery instructions come back in the address list, so the app can
// show them when editing (an edit used to send them back empty).
func TestGetAddresses_ReturnsBenchmark(t *testing.T) {
	pool := testDB(t)
	user := seedTestUser(t, pool)
	ctx := userCtx(user)
	repo := NewAddressRepository(pool)
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM addresses WHERE user_id = $1`, user) })

	id, err := repo.CreateAddress(ctx, models.Address{
		Name: "Home", Type: "Home", AddressLine1: "Flat 12", ZIPPin: "",
		Benchmark: strPtr("Ring the bell"), City: strPtr("Riyadh"),
	})
	if err != nil {
		t.Fatalf("CreateAddress: %v", err)
	}

	list, err := repo.GetAddresses(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("GetAddresses = %v, %v", list, err)
	}
	if list[0].Benchmark == nil || *list[0].Benchmark != "Ring the bell" {
		t.Fatalf("benchmark = %v, want Ring the bell", list[0].Benchmark)
	}

	// An edit that sends the instructions back keeps them.
	if err := repo.UpdateAddress(ctx, models.Address{
		ID: id, Name: "Home", Type: "Work", AddressLine1: "Flat 14",
		Benchmark: list[0].Benchmark, City: strPtr("Riyadh"),
	}); err != nil {
		t.Fatalf("UpdateAddress: %v", err)
	}
	list, _ = repo.GetAddresses(ctx)
	if list[0].AddressLine1 != "Flat 14" || list[0].Type != "Work" || *list[0].Benchmark != "Ring the bell" {
		t.Errorf("after update: line1=%q type=%q benchmark=%v", list[0].AddressLine1, list[0].Type, *list[0].Benchmark)
	}
}
