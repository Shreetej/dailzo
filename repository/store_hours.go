package repository

import (
	"context"
	"encoding/json"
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

// weekHours is one outlet's opening hours by lower-case weekday, as the
// partner app's Outlets screen saves them: {"monday": {"open": "09:00",
// "close": "23:00"}}. A day left out is closed; "24:00" closes at midnight.
// The joining form's older "opening"/"closing" keys read the same.
type weekHours map[string]map[string]string

// day gives one day's hours, ok false when the day is closed or unreadable.
func (w weekHours) day(t time.Time) (opens, closes string, ok bool) {
	d := w[strings.ToLower(t.Weekday().String())]
	opens, closes = d["open"], d["close"]
	if opens == "" && closes == "" {
		opens, closes = d["opening"], d["closing"]
	}
	if closes == "24:00" {
		closes = "00:00"
	}
	return opens, closes, hhmmRe.MatchString(opens) && hhmmRe.MatchString(closes)
}

// openAt tells whether the outlet is open at a wall-clock time: within the
// day's hours, or in the previous day's hours that run past midnight.
func (w weekHours) openAt(now time.Time) bool {
	t := now.Format("15:04")
	if o, c, ok := w.day(now); ok && (o == c || (o < c && t >= o && t < c) || (o > c && t >= o)) {
		return true
	}
	o, c, ok := w.day(now.AddDate(0, 0, -1))
	return ok && o > c && t < c
}

// nextOpen is when the outlet next opens (HH:MM) within a week, or "".
func (w weekHours) nextOpen(now time.Time) string {
	t := now.Format("15:04")
	for i := 0; i < 7; i++ {
		if o, _, ok := w.day(now.AddDate(0, 0, i)); ok && (i > 0 || o > t) {
			return o
		}
	}
	return ""
}

// storeOpenByWeek decides from a store's switch and its outlets' weekly
// hours: open when any outlet is. It reports false when no outlet has
// readable hours, for the caller to use the store's own hours instead.
func storeOpenByWeek(now time.Time, switchedOn bool, raw []byte) (StoreOpen, bool) {
	var weeks []weekHours
	if len(raw) == 0 || json.Unmarshal(raw, &weeks) != nil {
		return StoreOpen{}, false
	}
	set := weeks[:0]
	for _, w := range weeks {
		for i := 0; i < 7; i++ {
			if _, _, ok := w.day(now.AddDate(0, 0, i)); ok {
				set = append(set, w)
				break
			}
		}
	}
	if len(set) == 0 {
		return StoreOpen{}, false
	}
	if !switchedOn {
		return StoreOpen{ClosedReason: "switched_off"}, true
	}
	next := ""
	for _, w := range set {
		if w.openAt(now) {
			return StoreOpen{Open: true}, true
		}
		if n := w.nextOpen(now); n != "" && (next == "" || n < next) {
			next = n
		}
	}
	return StoreOpen{ClosedReason: "hours", OpensAt: next}, true
}

// storeOpenFrom decides from the outlets' weekly hours when there are any,
// else from the store's single opens–closes.
func storeOpenFrom(now time.Time, switchedOn bool, opens, closes string, outletHours []byte) StoreOpen {
	if s, ok := storeOpenByWeek(now, switchedOn, outletHours); ok {
		return s
	}
	return storeOpenAt(now, switchedOn, opens, closes)
}

// storeHoursSQL lists each restaurant and grocery store with its name, its
// owner's open switch, its hours as HH:MM and its active outlets' weekly
// hours (a JSON array; the Outlets screen edits these, so they win over the
// hours given when joining). Grocery hours are kept as "HH:MM-HH:MM";
// anything else there reads as no hours.
const storeHoursSQL = `
SELECT r.id, coalesce(r.name, ''), coalesce(s.is_open, true),
       coalesce(to_char(r.opening_time, 'HH24:MI'), ''), coalesce(to_char(r.closing_time, 'HH24:MI'), ''),
       coalesce((SELECT jsonb_agg(o.operating_hours) FROM vendor_outlets o
                 WHERE o.restaurant_id = r.id AND o.is_active AND o.operating_hours <> '{}'::jsonb), '[]'::jsonb)::text
FROM restaurants r LEFT JOIN vendor_store_status s ON s.user_id = r.created_by
WHERE %[1]s
UNION ALL
SELECT g.id, coalesce(g.store_name, ''), coalesce(s.is_open, true),
       coalesce(split_part(g.working_hours, '-', 1), ''), coalesce(split_part(g.working_hours, '-', 2), ''),
       '[]'
FROM grocery_profiles g LEFT JOIN vendor_store_status s ON s.user_id = g.user_id
WHERE %[2]s`

// StoreOpenNow says whether one restaurant or grocery store takes orders
// now. An unknown id is open: other checks refuse it.
func StoreOpenNow(ctx context.Context, db queryRowDB, storeID string, now time.Time) (string, StoreOpen, error) {
	var name, opens, closes, week string
	on := true
	err := db.QueryRow(ctx, fmt.Sprintf(storeHoursSQL, "r.id = $1", "g.id = $1")+" LIMIT 1", storeID).
		Scan(new(string), &name, &on, &opens, &closes, &week)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", StoreOpen{Open: true}, nil
		}
		return "", StoreOpen{}, fmt.Errorf("store hours: %w", err)
	}
	return name, storeOpenFrom(now.In(models.MarketLocation()), on, opens, closes, []byte(week)), nil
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
		var id, name, opens, closes, week string
		var on bool
		if err := rows.Scan(&id, &name, &on, &opens, &closes, &week); err != nil {
			return nil, fmt.Errorf("store hours: %w", err)
		}
		out[id] = storeOpenFrom(wall, on, opens, closes, []byte(week))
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
