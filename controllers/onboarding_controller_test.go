package controllers

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"dailzo/config"
	"dailzo/db"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// Each refusal reaches admin as itself, not as a generic failure.
func TestOnboardingControllerAnswers(t *testing.T) {
	if db.DB == nil {
		db.ConnectDatabase(config.LoadConfig())
	}
	if db.DB == nil {
		t.Skip("no reachable database")
	}
	ctx := context.Background()
	customer, grocer := repository.GetIdToRecord("TESTUSR"), repository.GetIdToRecord("TESTUSR")
	if _, err := db.DB.Exec(ctx, `INSERT INTO users (id, username, email, password, user_type, mobileno, created_on, last_updated_on)
		VALUES ($1, $1, $2, 'x', 'customer', '', localtimestamp, localtimestamp),
		       ($3, $3, $4, 'x', 'grocery', '966500000002', localtimestamp, localtimestamp)`,
		customer, customer+"@test.local", grocer, grocer+"@test.local"); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.DB.Exec(ctx, `DELETE FROM users WHERE id = ANY($1)`, []string{customer, grocer}); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})

	c := NewOnboardingController(repository.NewOnboardingRepository(db.DB))
	c.send = func(string, string, string) error { return errors.New("smtp down") }
	app := fiber.New()
	app.Use(func(ctx *fiber.Ctx) error { ctx.Locals("user_id", "ADMIN"); return ctx.Next() })
	app.Post("/onb/:userId/remind", c.Remind)
	app.Post("/onb/:userId/call", c.Call)
	app.Post("/onb/:userId/take-off", c.TakeOff)
	app.Post("/onb/:userId/put-back", c.PutBack)

	cases := []struct {
		name, path, body string
		want             int
	}{
		{"unknown outcome", "/onb/" + grocer + "/call", `{"outcome":"great"}`, 400},
		{"call a customer", "/onb/" + customer + "/call", `{"outcome":"will_finish"}`, 404},
		{"header in subject", "/onb/" + grocer + "/remind", `{"subject":"Hi\r\nBcc: x@y.z","message":"m"}`, 400},
		{"remind a customer", "/onb/" + customer + "/remind", `{"subject":"s","message":"m"}`, 404},
		{"email fails", "/onb/" + grocer + "/remind", `{"subject":"s","message":"m"}`, 502},
		{"call saved", "/onb/" + grocer + "/call", `{"outcome":"no_answer"}`, 200},
		{"take off, unknown reason", "/onb/" + grocer + "/take-off", `{"reason":"meh"}`, 400},
		{"take off a customer", "/onb/" + customer + "/take-off", `{"reason":"not_interested"}`, 404},
		{"take off", "/onb/" + grocer + "/take-off", `{"reason":"not_interested"}`, 200},
		{"remind someone taken off", "/onb/" + grocer + "/remind", `{"subject":"s","message":"m"}`, 409},
		{"put back", "/onb/" + grocer + "/put-back", ``, 200},
		{"put back a customer", "/onb/" + customer + "/put-back", ``, 404},
	}
	for _, tc := range cases {
		req := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if res.StatusCode != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, res.StatusCode, tc.want)
		}
	}
	var reminders int
	if err := db.DB.QueryRow(ctx, `SELECT count(*) FROM onboarding_contacts WHERE user_id = $1 AND kind = 'reminder'`, grocer).Scan(&reminders); err != nil {
		t.Fatal(err)
	}
	if reminders != 0 {
		t.Errorf("a failed email was recorded")
	}
}
