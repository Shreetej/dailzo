package repository

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"dailzo/models"

	"github.com/jackc/pgx/v5"
)

// StoreOpen says whether a store takes orders now. A store is closed when its
// owner switched it off in the partner app, or outside its opening hours.
// Stores without hours are open (their partner hasn't set any).
type StoreOpen struct {
	Open bool `json:"is_open"`
	// Why it is closed: "switched_off" or "hours".
	ClosedReason string `json:"closed_reason,omitempty"`
	// OpensAt is when ordering opens again (HH:MM, market time); empty when
	// switched off, since that lasts until the owner switches it on.
	OpensAt string `json:"opens_at,omitempty"`
}

// StoreClosedError refuses an order or a cart line from a closed store.
type StoreClosedError struct {
	Store string
	StoreOpen
}

func (e *StoreClosedError) Error() string {
	if e.OpensAt != "" {
		return fmt.Sprintf("%s is closed now; ordering opens at %s", e.Store, e.OpensAt)
	}
	return e.Store + " is closed now"
}

// WithinHours tells whether a wall-clock time falls in opens–closes (HH:MM).
// Closing before opening runs past midnight (18:00–02:00). Unreadable or
// equal times count as always open, so bad data never shuts a store.
func WithinHours(now time.Time, opens, closes string) bool {
	if !hhmmRe.MatchString(opens) || !hhmmRe.MatchString(closes) || opens == closes {
		return true
	}
	t := now.Format("15:04")
	if opens < closes {
		return t >= opens && t < closes
	}
	return t >= opens || t < closes
}

// storeOpenAt decides from a store's switch and hours.
func storeOpenAt(now time.Time, switchedOn bool, opens, closes string) StoreOpen {
	if !switchedOn {
		return StoreOpen{ClosedReason: "switched_off"}
	}
	if !WithinHours(now, opens, closes) {
		return StoreOpen{ClosedReason: "hours", OpensAt: opens}
	}
	return StoreOpen{Open: true}
}

// storeHoursSQL lists each restaurant and grocery store with its name, its
// owner's open switch and its hours as HH:MM. Grocery hours are kept as
// "HH:MM-HH:MM"; anything else there reads as no hours.
const storeHoursSQL = `
SELECT r.id, coalesce(r.name, ''), coalesce(s.is_open, true),
       coalesce(to_char(r.opening_time, 'HH24:MI'), ''), coalesce(to_char(r.closing_time, 'HH24:MI'), '')
FROM restaurants r LEFT JOIN vendor_store_status s ON s.user_id = r.created_by
WHERE %[1]s
UNION ALL
SELECT g.id, coalesce(g.store_name, ''), coalesce(s.is_open, true),
       coalesce(split_part(g.working_hours, '-', 1), ''), coalesce(split_part(g.working_hours, '-', 2), '')
FROM grocery_profiles g LEFT JOIN vendor_store_status s ON s.user_id = g.user_id
WHERE %[2]s`

// StoreOpenNow says whether one restaurant or grocery store takes orders
// now. An unknown id is open: other checks refuse it.
func StoreOpenNow(ctx context.Context, db queryRowDB, storeID string, now time.Time) (string, StoreOpen, error) {
	var name, opens, closes string
	on := true
	err := db.QueryRow(ctx, fmt.Sprintf(storeHoursSQL, "r.id = $1", "g.id = $1")+" LIMIT 1", storeID).
		Scan(new(string), &name, &on, &opens, &closes)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", StoreOpen{Open: true}, nil
		}
		return "", StoreOpen{}, fmt.Errorf("store hours: %w", err)
	}
	return name, storeOpenAt(now.In(models.MarketLocation()), on, opens, closes), nil
}

// storesOpen answers StoreOpenNow for every active store at once, for lists.
func (r *StorefrontRepository) storesOpen(ctx context.Context, now time.Time) (map[string]StoreOpen, error) {
	rows, err := r.db.Query(ctx, fmt.Sprintf(storeHoursSQL, "r.is_active", "g.is_active"))
	if err != nil {
		return nil, fmt.Errorf("store hours: %w", err)
	}
	defer rows.Close()
	wall := now.In(models.MarketLocation())
	out := map[string]StoreOpen{}
	for rows.Next() {
		var id, name, opens, closes string
		var on bool
		if err := rows.Scan(&id, &name, &on, &opens, &closes); err != nil {
			return nil, fmt.Errorf("store hours: %w", err)
		}
		out[id] = storeOpenAt(wall, on, opens, closes)
	}
	return out, rows.Err()
}

// annotateStoresOpen adds is_open, closed_reason and opens_at to each row
// from its store (key names the row's store id column) and lists open
// stores' rows first, keeping the order within each part. Rows of an unknown
// store count as open.
func annotateStoresOpen(rows []map[string]any, key string, open map[string]StoreOpen) {
	for _, row := range rows {
		id, _ := row[key].(string)
		s, ok := open[strings.TrimSpace(id)]
		if !ok {
			s = StoreOpen{Open: true}
		}
		row["is_open"] = s.Open
		row["closed_reason"] = s.ClosedReason
		row["opens_at"] = s.OpensAt
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i]["is_open"] == true && rows[j]["is_open"] != true })
}
