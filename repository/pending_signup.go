package repository

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A partner's account is only made once the owner of the email types the
// code sent to it (canvas p14). Until then the sign-up waits in
// pending_signups. An email that already has an account gets a pending row
// too, and a different email, so the app's answers are the same either way
// and sign-up can't be used to find out who has an account.

const (
	SignupCodeLife  = 10 * time.Minute
	signupMaxTries  = 5
	signupResendFor = time.Hour // a code can be sent again within this time of starting
	signupKeep      = 24 * time.Hour
)

var (
	ErrSignupGone      = errors.New("this sign-up has run out; start again")
	ErrSignupWrongCode = errors.New("that code isn't right")
	ErrSignupTooMany   = errors.New("too many wrong codes; ask for a new one")
)

// PendingSignup is one sign-up waiting for its code.
type PendingSignup struct {
	ID, Email, UserType, FullName, Mobile, Password string
	HasAccount                                      bool
}

type PendingSignupRepository struct {
	db     *pgxpool.Pool
	secret []byte
	now    func() time.Time
}

func NewPendingSignupRepository(db *pgxpool.Pool, secret string) *PendingSignupRepository {
	return &PendingSignupRepository{db: db, secret: []byte(secret), now: time.Now}
}

func (r *PendingSignupRepository) codeHash(id, code string) string {
	mac := hmac.New(sha256.New, r.secret)
	mac.Write([]byte(id + "\x00" + code))
	return hex.EncodeToString(mac.Sum(nil))
}

func newSignupCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", fmt.Errorf("sign-up code: %w", err)
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func newSignupID() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("sign-up id: %w", err)
	}
	return "SGN" + hex.EncodeToString(b), nil
}

// EmailHasAccount reports whether any account uses this email, in any case.
func (r *PendingSignupRepository) EmailHasAccount(ctx context.Context, email string) (bool, error) {
	var yes bool
	if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE lower(email) = lower($1))`,
		strings.TrimSpace(email)).Scan(&yes); err != nil {
		return false, fmt.Errorf("sign-up email: %w", err)
	}
	return yes, nil
}

// Start keeps a sign-up and returns its id and the code to email.
func (r *PendingSignupRepository) Start(ctx context.Context, p PendingSignup) (id, code string, err error) {
	if id, err = newSignupID(); err != nil {
		return "", "", err
	}
	if code, err = newSignupCode(); err != nil {
		return "", "", err
	}
	now := r.now()
	if p.HasAccount {
		p.Password = ""
	}
	if _, err := r.db.Exec(ctx, `INSERT INTO pending_signups (id, email, user_type, full_name, mobile, password,
		  has_account, code_hash, expires_on, created_on)
		VALUES ($1, lower($2), $3, $4, $5, $6, $7, $8, $9, $10)`,
		id, strings.TrimSpace(p.Email), p.UserType, p.FullName, p.Mobile, p.Password, p.HasAccount,
		r.codeHash(id, code), now.Add(SignupCodeLife), now); err != nil {
		return "", "", fmt.Errorf("sign-up start: %w", err)
	}
	r.sweep(ctx)
	return id, code, nil
}

// Resend makes a new code for a sign-up started within the last hour.
func (r *PendingSignupRepository) Resend(ctx context.Context, id string) (*PendingSignup, string, error) {
	code, err := newSignupCode()
	if err != nil {
		return nil, "", err
	}
	now := r.now()
	p := &PendingSignup{ID: id}
	err = r.db.QueryRow(ctx, `UPDATE pending_signups SET code_hash = $2, tries = 0, expires_on = $3
		WHERE id = $1 AND created_on > $4
		RETURNING email, user_type, has_account`,
		id, r.codeHash(id, code), now.Add(SignupCodeLife), now.Add(-signupResendFor)).
		Scan(&p.Email, &p.UserType, &p.HasAccount)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrSignupGone
	}
	if err != nil {
		return nil, "", fmt.Errorf("sign-up resend: %w", err)
	}
	return p, code, nil
}

// Confirm checks the code. The right code returns the sign-up and removes
// it; a sign-up for an email that already has an account never matches.
func (r *PendingSignupRepository) Confirm(ctx context.Context, id, code string) (*PendingSignup, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("sign-up confirm: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	p := &PendingSignup{ID: id}
	var hash string
	var tries int
	var expires time.Time
	err = tx.QueryRow(ctx, `SELECT email, user_type, full_name, mobile, password, has_account, code_hash, tries, expires_on
		FROM pending_signups WHERE id = $1 FOR UPDATE`, id).
		Scan(&p.Email, &p.UserType, &p.FullName, &p.Mobile, &p.Password, &p.HasAccount, &hash, &tries, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSignupGone
	}
	if err != nil {
		return nil, fmt.Errorf("sign-up confirm: %w", err)
	}
	if !r.now().Before(expires) {
		return nil, ErrSignupGone
	}
	if tries >= signupMaxTries {
		return nil, ErrSignupTooMany
	}
	right := hmac.Equal([]byte(hash), []byte(r.codeHash(id, strings.TrimSpace(code))))
	if !right || p.HasAccount {
		if _, err := tx.Exec(ctx, `UPDATE pending_signups SET tries = tries + 1 WHERE id = $1`, id); err != nil {
			return nil, fmt.Errorf("sign-up confirm: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("sign-up confirm: %w", err)
		}
		return nil, ErrSignupWrongCode
	}
	if _, err := tx.Exec(ctx, `DELETE FROM pending_signups WHERE id = $1`, id); err != nil {
		return nil, fmt.Errorf("sign-up confirm: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("sign-up confirm: %w", err)
	}
	return p, nil
}

// Forget removes a sign-up, e.g. after its account was made.
func (r *PendingSignupRepository) Forget(ctx context.Context, id string) error {
	if _, err := r.db.Exec(ctx, `DELETE FROM pending_signups WHERE id = $1`, id); err != nil {
		return fmt.Errorf("sign-up forget: %w", err)
	}
	return nil
}

// sweep removes sign-ups older than a day. A failure only leaves them for
// the next time, so it's logged.
func (r *PendingSignupRepository) sweep(ctx context.Context) {
	if _, err := r.db.Exec(ctx, `DELETE FROM pending_signups WHERE created_on < $1`, r.now().Add(-signupKeep)); err != nil {
		log.Printf("sign-up sweep: %v", err)
	}
}
