package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"dailzo/config"
	"dailzo/db"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// A partner account is made only with the code emailed to it, and a new
// email and one that already has an account get the same answers.
func TestSignupWithEmailCode(t *testing.T) {
	if db.DB == nil {
		db.ConnectDatabase(config.LoadConfig())
	}
	if db.DB == nil {
		t.Skip("no reachable database")
	}
	if os.Getenv("JWT_SECRET") == "" {
		t.Setenv("JWT_SECRET", "signup-code-test-secret")
	}
	ctx := context.Background()
	throttle := repository.NewAuthThrottle(db.DB, os.Getenv("JWT_SECRET"))
	h := NewSignupCodes(repository.NewUserRepository(db.DB), repository.NewPendingSignupRepository(db.DB, os.Getenv("JWT_SECRET")), throttle)
	codes := map[string]string{}
	exists := map[string]int{}
	h.sendCode = func(email, code string) error { codes[email] = code; return nil }
	h.sendExists = func(email string) error { exists[email]++; return nil }
	h.send = func(f func() error) {
		if err := f(); err != nil {
			t.Error(err)
		}
	}
	s := &Server{userRepo: repository.NewUserRepository(db.DB), throttle: throttle}
	app := fiber.New()
	app.Post("/start", h.Start)
	app.Post("/resend", h.Resend)
	app.Post("/confirm", h.Confirm)
	app.Post("/signup", s.PostAuthSignup)

	tag := strings.ToLower(repository.GetIdToRecord("SGNTEST"))
	newEmail, oldEmail := tag+"-new@test.local", tag+"-old@test.local"
	oldID := repository.GetIdToRecord("TESTUSR")
	if _, err := db.DB.Exec(ctx, `INSERT INTO users (id, username, email, password, user_type, created_on, last_updated_on)
		VALUES ($1, $1, $2, 'x', 'restaurant', localtimestamp, localtimestamp)`, oldID, oldEmail); err != nil {
		t.Fatal(err)
	}
	var signupIDs []string
	t.Cleanup(func() {
		for _, id := range signupIDs {
			if err := throttle.Clear(ctx, repository.ThrottleCheckCode, "signup:"+id); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
		for _, q := range []string{
			`DELETE FROM pending_signups WHERE email IN ($1, $2, $3)`,
			`DELETE FROM users WHERE email IN ($1, $2, $3)`,
		} {
			if _, err := db.DB.Exec(ctx, q, newEmail, oldEmail, tag+"-cust@test.local"); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
		for _, e := range []string{newEmail, oldEmail} {
			if err := throttle.Clear(ctx, repository.ThrottleSendCode, "signup:"+e); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})

	post := func(path, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req, 30_000)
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
	start := func(email string) string {
		return fmt.Sprintf(`{"full_name":"Faisal Al-Harbi","email":%q,"mobile":"55 123 4567","password":"Saffron-2026","user_type":"restaurant"}`, email)
	}
	data := func(m map[string]any) map[string]any { d, _ := m["data"].(map[string]any); return d }

	// Bad answers come back by field.
	code, body := post("/start", `{"full_name":"F","email":"nope","mobile":"123","password":"short","user_type":"restaurant"}`)
	if code != 400 || len(body["error"].(map[string]any)["details"].([]any)) != 4 {
		t.Fatalf("bad answers: %d %v", code, body)
	}
	if code, _ := post("/start", strings.Replace(start(newEmail), "restaurant", "admin", 1)); code != 400 {
		t.Errorf("admin sign-up: %d", code)
	}

	// Both emails: the same answer.
	codeNew, bodyNew := post("/start", start(newEmail))
	codeOld, bodyOld := post("/start", start(strings.ToUpper(oldEmail)))
	if codeNew != 200 || codeOld != 200 || len(data(bodyNew)) != len(data(bodyOld)) {
		t.Fatalf("start: new %d %v, existing %d %v", codeNew, bodyNew, codeOld, bodyOld)
	}
	if codes[newEmail] == "" || codes[oldEmail] != "" || exists[oldEmail] != 1 {
		t.Fatalf("emails: codes %v, exists %v", codes, exists)
	}
	newID, _ := data(bodyNew)["signup_id"].(string)
	oldSignup, _ := data(bodyOld)["signup_id"].(string)
	signupIDs = append(signupIDs, newID, oldSignup)

	// No code opens the existing email's sign-up.
	if code, body := post("/confirm", fmt.Sprintf(`{"signup_id":%q,"code":%q}`, oldSignup, codes[newEmail])); code != 400 {
		t.Errorf("existing email confirmed: %d %v", code, body)
	}

	// A wrong code, then a new code replaces the first.
	if code, _ := post("/confirm", fmt.Sprintf(`{"signup_id":%q,"code":"000000"}`, newID)); code != 400 {
		t.Errorf("wrong code: %d", code)
	}
	first := codes[newEmail]
	if code, _ := post("/resend", fmt.Sprintf(`{"signup_id":%q}`, newID)); code != 200 {
		t.Fatalf("resend: %d", code)
	}
	if codes[newEmail] == first {
		// One in a million: the same code twice.
		t.Log("resend made the same code")
	} else if code, _ := post("/confirm", fmt.Sprintf(`{"signup_id":%q,"code":%q}`, newID, first)); code != 400 {
		t.Errorf("old code after resend: %d", code)
	}

	code, body = post("/confirm", fmt.Sprintf(`{"signup_id":%q,"code":%q}`, newID, codes[newEmail]))
	if code != 201 || data(body)["token"] == "" {
		t.Fatalf("right code: %d %v", code, body)
	}
	var userType, mobile, firstName string
	if err := db.DB.QueryRow(ctx, `SELECT user_type, mobileno, first_name FROM users WHERE email = $1`, newEmail).
		Scan(&userType, &mobile, &firstName); err != nil || userType != "restaurant" || mobile != "+966551234567" || firstName != "Faisal" {
		t.Errorf("account: %q %q %q %v", userType, mobile, firstName, err)
	}
	if code, _ := post("/confirm", fmt.Sprintf(`{"signup_id":%q,"code":%q}`, newID, codes[newEmail])); code != 410 {
		t.Errorf("code used twice: %d", code)
	}

	// The old instant sign-up is closed to partners, open to customers.
	if code, _ := post("/signup", fmt.Sprintf(`{"email":%q,"password":"Saffron-2026","user_type":"grocery"}`, tag+"-g@test.local")); code != 410 {
		t.Errorf("instant partner sign-up: %d", code)
	}
	if code, body := post("/signup", fmt.Sprintf(`{"email":%q,"password":"Saffron-2026"}`, tag+"-cust@test.local")); code != 201 {
		t.Errorf("customer sign-up: %d %v", code, body)
	}
}
