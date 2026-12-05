package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// nextPayoutDate is when partners are next paid: the reconciliation
// schedule's next run, or an estimate from its cadence when no run is
// planned yet. A schedule that can't be read is an error, not a guess.
func nextPayoutDate(ctx context.Context, db *pgxpool.Pool) (time.Time, error) {
	var cadence string
	var nextRun *time.Time
	err := db.QueryRow(ctx,
		`SELECT cadence, next_run_on FROM reconciliation_config LIMIT 1`).
		Scan(&cadence, &nextRun)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, fmt.Errorf("reconciliation schedule: %w", err)
	}
	now := time.Now()
	switch {
	case nextRun != nil:
		return *nextRun, nil
	case cadence == "weekly":
		return now.AddDate(0, 0, 7), nil
	case cadence == "monthly":
		return now.AddDate(0, 1, 0), nil
	default:
		return now.AddDate(0, 0, 1), nil
	}
}
