package controllers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"dailzo/config"
	"dailzo/db"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// A rider picking up with a photo instead of the store's code needs a photo
// taken for this very order, really uploaded, and to have said they're at
// the store first.
func TestPickupWithPhoto(t *testing.T) {
	if db.DB == nil {
		db.ConnectDatabase(config.LoadConfig())
	}
	if db.DB == nil {
		t.Skip("no reachable database")
	}
	ctx := context.Background()
	customer, rider := repository.GetIdToRecord("TESTUSR"), repository.GetIdToRecord("TESTUSR")
	order := repository.GetIdToRecord("ORDTEST")
	if _, err := db.DB.Exec(ctx, `INSERT INTO users (id, username, email, password, user_type, created_on, last_updated_on)
		VALUES ($1, $1, $2, 'x', 'customer', localtimestamp, localtimestamp),
		       ($3, $3, $4, 'x', 'delivery_partner', localtimestamp, localtimestamp)`,
		customer, customer+"@test.local", rider, rider+"@test.local"); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := db.DB.Exec(ctx, `INSERT INTO orders (id, status, items, total_amount, user_id, delivery_person_id, pickup_otp, created_on)
		VALUES ($1, 'ready', '[]', 10, $2, $3, '4821', localtimestamp)`, order, customer, rider); err != nil {
		t.Fatalf("seed order: %v", err)
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM delivery_trace_events WHERE order_id = $1`,
			`DELETE FROM order_status_history WHERE order_id = $1`,
			`DELETE FROM orders WHERE id = $1`,
		} {
			if _, err := db.DB.Exec(ctx, q, order); err != nil && !strings.Contains(err.Error(), "does not exist") {
				t.Errorf("cleanup %q: %v", q, err)
			}
		}
		if _, err := db.DB.Exec(ctx, `DELETE FROM users WHERE id = ANY($1)`, []string{customer, rider}); err != nil {
			t.Errorf("cleanup users: %v", err)
		}
	})

	uploaded := errors.New("not uploaded")
	c := &StorefrontController{
		repo:          repository.NewStorefrontRepository(db.DB),
		photoUploaded: func(context.Context, string) error { return uploaded },
	}
	app := fiber.New()
	app.Use(func(ctx *fiber.Ctx) error {
		ctx.Locals("user_id", rider)
		ctx.Locals("user_type", "delivery_partner")
		return ctx.Next()
	})
	app.Put("/orders/:id/status", c.UpdateVendorOrderStatus)
	pickup := func(photo string) (int, string) {
		t.Helper()
		body := fmt.Sprintf(`{"status":"picked_up","pickupImageUrl":%q}`, photo)
		req := httptest.NewRequest("PUT", "/orders/"+order+"/status", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req, 10_000)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, string(raw)
	}
	photo := func(o string) string {
		return "https://firebasestorage.googleapis.com/v0/b/dailzo.firebasestorage.app/o/delivery_pickups%2F" +
			o + "%2F1_a.jpg?alt=media&token=t"
	}

	if code, body := pickup(photo("ORSOMEOTHER")); code != 400 || !strings.Contains(body, "PICKUP_PHOTO_INVALID") {
		t.Errorf("another order's photo: %d %s", code, body)
	}
	if code, body := pickup(photo(order)); code != 409 || !strings.Contains(body, "NOT_AT_STORE") {
		t.Errorf("photo before arriving: %d %s", code, body)
	}
	if _, err := repository.NewDeliveryRepository(db.DB).RecordStoreArrival(ctx, rider, order, nil, nil); err != nil {
		t.Fatalf("arrive: %v", err)
	}
	if code, body := pickup(photo(order)); code != 400 || !strings.Contains(body, "PICKUP_PHOTO_INVALID") {
		t.Errorf("photo not in storage: %d %s", code, body)
	}
	var status string
	if err := db.DB.QueryRow(ctx, `SELECT status FROM orders WHERE id = $1`, order).Scan(&status); err != nil || status != "ready" {
		t.Fatalf("refused pickups moved the order: %q %v", status, err)
	}

	uploaded = nil
	if code, body := pickup(photo(order)); code != 200 {
		t.Fatalf("good photo: %d %s", code, body)
	}
	var by string
	if err := db.DB.QueryRow(ctx, `SELECT coalesce(actor_id, '') FROM delivery_trace_events
		WHERE order_id = $1 AND status = 'pickup_photo'`, order).Scan(&by); err != nil || by != rider {
		t.Errorf("photo on the history by %q, err %v", by, err)
	}
}
