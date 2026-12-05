package repository

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ThrottleRule is one limit: at most Max attempts at Action for the same
// key within Window.
type ThrottleRule struct {
	Action string
	Max    int
	Window time.Duration
}

// The limits on sign-in. Each counts by what was typed (an email, a phone or
// an account id), before anything is looked up, so a real account and an
// unknown one reach the limit at the same point and get the same answer.
var (
	// Sign-in codes and password-reset codes asked for.
	ThrottleSendCode = ThrottleRule{"send_code", otpSendMax, otpSendWindow}
	// Guesses at a sign-in or password-reset code. A code lives 5 minutes.
	ThrottleCheckCode = ThrottleRule{"check_code", otpVerifyAttempt, 5 * time.Minute}
	// Wrong passwords for one email.
	ThrottleLogin = ThrottleRule{"login", 10, 15 * time.Minute}
)

// throttleKeep is how long attempts are kept before they're removed.
const throttleKeep = 24 * time.Hour

// AuthThrottle counts sign-in attempts in auth_throttle. It keeps only a
// keyed hash of what was typed, never the email or phone itself.
type AuthThrottle struct {
	db     *pgxpool.Pool
	secret []byte
}

func NewAuthThrottle(db *pgxpool.Pool, secret string) *AuthThrottle {
	return &AuthThrottle{db: db, secret: []byte(secret)}
}

func (t *AuthThrottle) hash(rule ThrottleRule, key string) string {
	mac := hmac.New(sha256.New, t.secret)
	mac.Write([]byte(rule.Action))
	mac.Write([]byte{0})
	mac.Write([]byte(strings.ToLower(strings.TrimSpace(key))))
	return hex.EncodeToString(mac.Sum(nil))
}

// Take counts one attempt and reports whether it is within the limit. An
// attempt over the limit isn't counted, so waiting out the window always
// works.
func (t *AuthThrottle) Take(ctx context.Context, rule ThrottleRule, key string) (bool, error) {
	h := t.hash(rule, key)
	tx, err := t.db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("throttle %s: %w", rule.Action, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Two attempts at the same moment mustn't both read "one left".
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, h); err != nil {
		return false, fmt.Errorf("throttle %s: %w", rule.Action, err)
	}
	n, err := t.count(ctx, tx, rule, h)
	if err != nil {
		return false, err
	}
	if n >= rule.Max {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO auth_throttle (action, key_hash) VALUES ($1, $2)`, rule.Action, h); err != nil {
		return false, fmt.Errorf("throttle %s: %w", rule.Action, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("throttle %s: %w", rule.Action, err)
	}
	t.sweep(ctx)
	return true, nil
}

// Blocked reports whether key has used up its attempts, without counting one.
func (t *AuthThrottle) Blocked(ctx context.Context, rule ThrottleRule, key string) (bool, error) {
	n, err := t.count(ctx, t.db, rule, t.hash(rule, key))
	if err != nil {
		return false, err
	}
	return n >= rule.Max, nil
}

// Record counts one attempt, e.g. a wrong password.
func (t *AuthThrottle) Record(ctx context.Context, rule ThrottleRule, key string) error {
	if _, err := t.db.Exec(ctx, `INSERT INTO auth_throttle (action, key_hash) VALUES ($1, $2)`,
		rule.Action, t.hash(rule, key)); err != nil {
		return fmt.Errorf("throttle %s: %w", rule.Action, err)
	}
	t.sweep(ctx)
	return nil
}

// Clear forgets key's attempts, e.g. after the right password.
func (t *AuthThrottle) Clear(ctx context.Context, rule ThrottleRule, key string) error {
	if _, err := t.db.Exec(ctx, `DELETE FROM auth_throttle WHERE action = $1 AND key_hash = $2`,
		rule.Action, t.hash(rule, key)); err != nil {
		return fmt.Errorf("throttle %s: %w", rule.Action, err)
	}
	return nil
}

func (t *AuthThrottle) count(ctx context.Context, q rowQuerier, rule ThrottleRule, h string) (int, error) {
	var n int
	if err := q.QueryRow(ctx, `SELECT count(*) FROM auth_throttle
		WHERE action = $1 AND key_hash = $2 AND created_on > localtimestamp - make_interval(secs => $3)`,
		rule.Action, h, rule.Window.Seconds()).Scan(&n); err != nil {
		return 0, fmt.Errorf("throttle %s: %w", rule.Action, err)
	}
	return n, nil
}

// sweep now and then removes attempts older than a day. A failure only
// leaves old rows for the next sweep, so it's logged, not returned.
func (t *AuthThrottle) sweep(ctx context.Context) {
	if rand.IntN(50) != 0 {
		return
	}
	if _, err := t.db.Exec(ctx, `DELETE FROM auth_throttle WHERE created_on < localtimestamp - make_interval(secs => $1)`,
		throttleKeep.Seconds()); err != nil {
		log.Printf("auth throttle sweep: %v", err)
	}
}
