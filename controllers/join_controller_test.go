package controllers

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"dailzo/config"
	"dailzo/db"
	"dailzo/pkg/market"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// Before signing in, the create-account screen reads the country's rules
// for the kind of partner picked; nothing else is open without a sign-in.
// A refused change request emails nobody.
func TestJoinControllerAnswers(t *testing.T) {
	if db.DB == nil {
		db.ConnectDatabase(config.LoadConfig())
	}
	if db.DB == nil {
		t.Skip("no reachable database")
	}
	c := NewJoinController(repository.NewJoinRepository(db.DB, nil),
		repository.NewConfigRepository(db.DB, repository.NewTranslationRepository(db.DB, nil)), nil)
	told := 0
	c.tellFix = func(*repository.FixAsked) { told++ }
	app := fiber.New()
	app.Get("/spec/:role", c.PublicSpec)
	app.Post("/approvals/:id/ask-fix", c.AskFix)

	get := func(path, lang string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Accept-Language", lang)
		res, err := app.Test(req, 10_000)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s: %s", path, raw)
		}
		return res.StatusCode, out
	}

	code, body := get("/spec/delivery_partner", "ar")
	if code != 200 {
		t.Fatalf("rider spec: %d %v", code, body)
	}
	data := body["data"].(map[string]any)
	spec := data["spec"].(map[string]any)
	mobile := spec["mobile"].(map[string]any)
	if spec["phone_prefix"] == "" || !strings.Contains(mobile["label"].(string), "جوال") {
		t.Errorf("rider spec in Arabic: %v", mobile)
	}
	if steps := data["steps"].([]any); len(steps) != 3 || steps[2] != "bank" {
		t.Errorf("rider steps: %v", steps)
	}
	if vehicles, _ := spec["options"].(map[string]any)["vehicle"].([]any); len(vehicles) == 0 {
		t.Error("rider spec has no vehicles")
	}
	// The admin's view of a sign-up names the store type and the rest from
	// the same lists, for the sign-up's own country.
	app.Get("/spec-for/:role", func(ctx *fiber.Ctx) error {
		sa, ok := market.Get("SA")
		if !ok {
			t.Fatal("no Saudi market")
		}
		spec, err := c.specFor(ctx, sa, ctx.Params("role"))
		if err != nil {
			return err
		}
		return ctx.JSON(fiber.Map{"data": fiber.Map{"spec": spec}})
	})
	_, body = get("/spec-for/grocery", "en")
	options := body["data"].(map[string]any)["spec"].(map[string]any)["options"].(map[string]any)
	for _, kind := range []string{"store_type", "store_size", "service_area"} {
		if list, _ := options[kind].([]any); len(list) == 0 {
			t.Errorf("grocery spec for an admin has no %s", kind)
		}
	}
	app.Get("/approvals/:id/application", c.Application)
	if code, _ := get("/approvals/APRVNOPE/application", "en"); code != 404 {
		t.Errorf("application that isn't there: %d", code)
	}

	for _, role := range []string{"admin", "customer", "nope"} {
		if code, _ := get("/spec/"+role, "en"); code != 404 {
			t.Errorf("spec for %s: %d", role, code)
		}
	}

	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"step":"documents","note":"no"}`, 400},
		{`{"step":"documents","note":"The CR photo is cut off."}`, 404},
	} {
		req := httptest.NewRequest("POST", "/approvals/APRVNOPE/ask-fix", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req, 10_000)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != tc.want {
			t.Errorf("ask fix %s: %d, want %d", tc.body, res.StatusCode, tc.want)
		}
	}
	if told != 0 {
		t.Errorf("a refused change request emailed the partner %d times", told)
	}
}
