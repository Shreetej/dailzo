package payments

import (
	"context"
	"dailzo/config"
	"dailzo/models"
	"dailzo/repository"
	"time"
)

// NextRun computes the next reconciliation time after `from` for a cadence.
func NextRun(from time.Time, cadence string, hour int) time.Time {
	base := time.Date(from.Year(), from.Month(), from.Day(), hour, 0, 0, 0, from.Location())
	if !base.After(from) {
		base = base.Add(24 * time.Hour)
	}
	switch cadence {
	case "weekly":
		return base.AddDate(0, 0, 7)
	case "monthly":
		return base.AddDate(0, 1, 0)
	default: // daily
		return base
	}
}

// ReconWindow is the period a reconciliation run covers: whole market days
// ending at the start of today in loc. A daily run at 02:00 therefore checks
// all of yesterday, not the 24 hours before it fired, so every payment falls
// in exactly one run whatever time the run happens.
func ReconWindow(now time.Time, cadence string, loc *time.Location) (start, end time.Time) {
	if loc == nil {
		loc = models.MarketLocation()
	}
	n := now.In(loc)
	end = time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, loc)
	switch cadence {
	case "weekly":
		start = end.AddDate(0, 0, -7)
	case "monthly":
		start = end.AddDate(0, -1, 0)
	default:
		start = end.AddDate(0, 0, -1)
	}
	return start, end
}

// ReconLocation is the zone a reconciliation config names, or the market's
// when it names none or one this server doesn't know.
func ReconLocation(tz string) *time.Location {
	if tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return models.MarketLocation()
}

// StartReconciliationScheduler runs reconciliation on the configured cadence
// (daily|weekly|monthly). It ticks once a minute and fires when now >= next_run.
func StartReconciliationScheduler(ctx context.Context, repo *repository.PaymentV2Repository) {
	log := config.SetupLogger()
	tick := time.NewTicker(1 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			cfg, err := repo.GetReconConfig(ctx)
			if err != nil {
				log.Error().Err(err).Msg("reconciliation config read failed")
				continue
			}
			if !cfg.Enabled {
				continue
			}
			loc := ReconLocation(cfg.Timezone)
			local := now.In(loc)
			if cfg.NextRunOn == nil {
				if terr := repo.TouchReconConfigRun(ctx, now, NextRun(local, cfg.Cadence, cfg.RunAtHour)); terr != nil {
					log.Error().Err(terr).Msg("reconciliation schedule save failed")
				}
				continue
			}
			if now.Before(*cfg.NextRunOn) {
				continue
			}
			start, end := ReconWindow(now, cfg.Cadence, loc)
			run, rerr := repo.RunReconciliation(ctx, cfg.Cadence, start, end)
			if rerr != nil {
				log.Error().Err(rerr).Msg("reconciliation run failed")
			} else {
				log.Info().Str("run", run.ID).Float64("discrepancy", run.DiscrepancyTotal).
					Int("unmatched", run.UnmatchedCount).Msg("reconciliation completed")
			}
			if terr := repo.TouchReconConfigRun(ctx, now, NextRun(local, cfg.Cadence, cfg.RunAtHour)); terr != nil {
				log.Error().Err(terr).Msg("reconciliation schedule save failed")
			}
		}
	}
}

// StartStatusPollBackstop periodically reconciles payments stuck in a
// non-terminal processing/pending_3ds state by polling the gateway (#8). This is
// the safety net for lost/never-delivered webhooks.
func StartStatusPollBackstop(ctx context.Context, repo *repository.PaymentV2Repository, gateways map[string]Gateway, interval, stuckAfter time.Duration) {
	log := config.SetupLogger()
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			stuck, err := repo.ListStuck(ctx, stuckAfter)
			if err != nil {
				log.Error().Err(err).Msg("poll backstop: list stuck payments failed")
				continue
			}
			for _, p := range stuck {
				gw := gateways[p.Gateway]
				if gw == nil || p.GatewayTxnID == "" {
					continue
				}
				status, perr := gw.Poll(ctx, p.GatewayTxnID)
				if perr != nil {
					log.Warn().Err(perr).Str("payment", p.ID).Msg("poll backstop: gateway poll failed")
					continue
				}
				switch status {
				case models.StatusCaptured:
					if _, terr := repo.Transition(ctx, p.ID, models.StatusCaptured, repository.TransitionOpts{
						EventType: models.EntryCapture, CaptureAmount: p.Amount,
						LedgerEntry: models.EntryCapture, LedgerDir: models.DirCredit,
					}); terr != nil {
						log.Error().Err(terr).Str("payment", p.ID).Msg("poll backstop: capture failed")
						continue
					}
					log.Info().Str("payment", p.ID).Msg("poll backstop: converged to captured")
				case models.StatusFailed:
					if _, terr := repo.Transition(ctx, p.ID, models.StatusFailed, repository.TransitionOpts{EventType: models.EntryAdjustment}); terr != nil {
						log.Error().Err(terr).Str("payment", p.ID).Msg("poll backstop: fail transition failed")
						continue
					}
					log.Info().Str("payment", p.ID).Msg("poll backstop: converged to failed")
				}
			}
		}
	}
}
