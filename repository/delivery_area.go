package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A store delivers to addresses within its delivery distance: the one Trdin
// gave it, else the area the store set itself (grocery stores choose 1–30
// km), else its country's (billing_config.delivery_radius_km). Only
// when both the store and the address have a map pin can it be checked; a
// store with no pin is listed for Trdin to fix and isn't refused.

// FallbackRadiusKm is used when a store's country has no settings.
const FallbackRadiusKm = 10.0

// Radius limits Trdin can set.
const (
	MinRadiusKm = 0.5
	MaxRadiusKm = 100.0
)

// StoreArea is where a store is and how far it delivers.
type StoreArea struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"` // restaurant | grocery
	Name     string   `json:"name"`
	City     string   `json:"city"`
	Country  string   `json:"country"`
	Lat      *float64 `json:"lat"`
	Lng      *float64 `json:"lng"`
	OwnKm    *float64 `json:"own_radius_km"`   // set by Trdin; nil = none
	StoreKm  *float64 `json:"store_radius_km"` // the store's own delivery area (grocery)
	RadiusKm float64  `json:"radius_km"`       // the one that applies
	// HideUnpinned: with no pin, it isn't offered to customers who have one
	// (its country's choice).
	HideUnpinned bool `json:"-"`
}

// HasPin says whether the store's map pin is known.
func (a StoreArea) HasPin() bool { return a.Lat != nil && a.Lng != nil }

// Reach says how far the store is from (lat, lng) and whether it delivers
// there. dist is nil when the store has no pin; it then delivers unless its
// country hides stores without one.
func (a StoreArea) Reach(lat, lng float64) (dist *float64, ok bool) {
	if !a.HasPin() {
		return nil, !a.HideUnpinned
	}
	d := math.Round(DistanceKm(*a.Lat, *a.Lng, lat, lng)*10) / 10
	return &d, d <= a.RadiusKm
}

// DistanceKm is the great-circle distance between two points.
func DistanceKm(lat1, lng1, lat2, lng2 float64) float64 {
	const earthKm = 6371.0
	rad := math.Pi / 180
	dLat := (lat2 - lat1) * rad
	dLng := (lng2 - lng1) * rad
	h := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * earthKm * math.Asin(math.Min(1, math.Sqrt(h)))
}

type rowsQuery interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

const storeAreaSQL = `
WITH s AS (
  SELECT btrim(id::text) AS id, 'restaurant' AS kind, name::text AS name, ''::text AS city,
         coalesce(nullif(btrim(country), ''), '` + DefaultRegionCode + `') AS country,
         latitude, longitude, delivery_radius_km::float8 AS own_km, NULL::float8 AS store_km, created_on
  FROM restaurants WHERE is_active
  UNION ALL
  SELECT btrim(id::text), 'grocery', coalesce(store_name, '')::text, coalesce(city, '')::text,
         coalesce(nullif(btrim(country), ''), '` + DefaultRegionCode + `'),
         latitude, longitude, delivery_radius_km::float8,
         nullif(substring(coalesce(service_area, '') FROM '([0-9]+(?:[.][0-9]+)?)'), '')::float8, created_on
  FROM grocery_profiles WHERE is_active
)
SELECT s.id, s.kind, s.name, s.city, s.country, s.latitude, s.longitude, s.own_km, nullif(s.store_km, 0),
       coalesce(s.own_km, nullif(s.store_km, 0), bc.delivery_radius_km::float8, $1::float8), coalesce(bc.hide_unpinned_stores, false)
FROM s LEFT JOIN billing_config bc ON bc.region_code = s.country`

// storeAreas maps each open store's id to its area.
func storeAreas(ctx context.Context, q rowsQuery) (map[string]StoreArea, error) {
	list, err := listStoreAreas(ctx, q, "")
	if err != nil {
		return nil, err
	}
	out := make(map[string]StoreArea, len(list))
	for _, a := range list {
		out[a.ID] = a
	}
	return out, nil
}

func listStoreAreas(ctx context.Context, q rowsQuery, order string) ([]StoreArea, error) {
	rows, err := q.Query(ctx, storeAreaSQL+order, FallbackRadiusKm)
	if err != nil {
		return nil, fmt.Errorf("read delivery areas: %w", err)
	}
	defer rows.Close()
	out := []StoreArea{}
	for rows.Next() {
		var a StoreArea
		if err := rows.Scan(&a.ID, &a.Kind, &a.Name, &a.City, &a.Country, &a.Lat, &a.Lng, &a.OwnKm, &a.StoreKm, &a.RadiusKm, &a.HideUnpinned); err != nil {
			return nil, fmt.Errorf("read delivery areas: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// annotateReach adds distance_km and delivers_here to each row, from the
// store named in its idKeys (the first that is set). Without a pin for the
// customer nothing is added.
func annotateReach(rows []map[string]any, areas map[string]StoreArea, lat, lng *float64, idKeys ...string) {
	if lat == nil || lng == nil {
		return
	}
	for _, row := range rows {
		id := ""
		for _, k := range idKeys {
			if id = strings.TrimSpace(strVal(row[k])); id != "" {
				break
			}
		}
		a, known := areas[id]
		if !known {
			row["delivers_here"] = true
			continue
		}
		dist, ok := a.Reach(*lat, *lng)
		row["delivers_here"] = ok
		if dist != nil {
			row["distance_km"] = *dist
		}
		row["delivery_radius_km"] = a.RadiusKm
	}
}

// OutOfAreaError is returned for an order to an address a store in the cart
// doesn't deliver to.
type OutOfAreaError struct {
	Store      string
	DistanceKm float64
	RadiusKm   float64
}

func (e *OutOfAreaError) Error() string {
	if e.DistanceKm == 0 {
		return e.Store + " doesn't deliver to this address"
	}
	return fmt.Sprintf("%s doesn't deliver to this address: it is %.1f km away and delivers up to %.1f km",
		e.Store, e.DistanceKm, e.RadiusKm)
}

// checkReach refuses an order when a store in the cart doesn't deliver to
// the drop pin. No pin, nothing to check.
func checkReach(ctx context.Context, q rowsQuery, storeIDs []string, lat, lng *float64) error {
	if lat == nil || lng == nil {
		return nil
	}
	areas, err := storeAreas(ctx, q)
	if err != nil {
		return err
	}
	for _, id := range storeIDs {
		a, known := areas[strings.TrimSpace(id)]
		if !known {
			continue
		}
		if dist, ok := a.Reach(*lat, *lng); !ok {
			e := &OutOfAreaError{Store: a.Name, RadiusKm: a.RadiusKm}
			if dist != nil {
				e.DistanceKm = *dist
			}
			return e
		}
	}
	return nil
}

// ─── Trdin's settings ───────────────────────────────────────────────────────

// CountryArea is a country's default delivery distance.
type CountryArea struct {
	Region   string  `json:"region"`
	Name     string  `json:"name"`
	RadiusKm float64 `json:"radius_km"`
	// HideUnpinned: stores with no map pin aren't offered to customers who
	// have one; otherwise they deliver anywhere.
	HideUnpinned bool `json:"hide_unpinned_stores"`
}

// DeliveryAreas is what Trdin sees: each country's default and every
// store's, stores without a map pin first.
type DeliveryAreas struct {
	Countries []CountryArea `json:"countries"`
	Stores    []StoreArea   `json:"stores"`
}

// DeliveryAreaRepository keeps Trdin's delivery distances.
type DeliveryAreaRepository struct {
	db *pgxpool.Pool
}

func NewDeliveryAreaRepository(db *pgxpool.Pool) *DeliveryAreaRepository {
	return &DeliveryAreaRepository{db: db}
}

// Get lists the countries' and the stores' delivery distances.
func (r *DeliveryAreaRepository) Get(ctx context.Context) (DeliveryAreas, error) {
	out := DeliveryAreas{Countries: []CountryArea{}}
	rows, err := r.db.Query(ctx, `SELECT region_code, country_name, delivery_radius_km::float8, hide_unpinned_stores
FROM billing_config WHERE is_active ORDER BY region_code <> $1, country_name`, DefaultRegionCode)
	if err != nil {
		return out, fmt.Errorf("read country areas: %w", err)
	}
	for rows.Next() {
		var c CountryArea
		if err := rows.Scan(&c.Region, &c.Name, &c.RadiusKm, &c.HideUnpinned); err != nil {
			rows.Close()
			return out, fmt.Errorf("read country areas: %w", err)
		}
		out.Countries = append(out.Countries, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("read country areas: %w", err)
	}
	out.Stores, err = listStoreAreas(ctx, r.db,
		` ORDER BY (s.latitude IS NULL OR s.longitude IS NULL) DESC, s.kind DESC, s.name`)
	return out, err
}

// ErrBadRadius is returned for a distance outside MinRadiusKm–MaxRadiusKm.
var ErrBadRadius = fmt.Errorf("the distance must be between %.1f and %.0f km", MinRadiusKm, MaxRadiusKm)

// ErrAreaNotFound is returned for an unknown country or store.
var ErrAreaNotFound = errors.New("no such country or store")

func checkRadius(km float64) error {
	if math.IsNaN(km) || km < MinRadiusKm || km > MaxRadiusKm {
		return ErrBadRadius
	}
	return nil
}

// SetCountry sets a country's default delivery distance and whether stores
// with no map pin are hidden from customers who have one.
func (r *DeliveryAreaRepository) SetCountry(ctx context.Context, region string, km float64, hideUnpinned bool, actorID string) error {
	if err := checkRadius(km); err != nil {
		return err
	}
	tag, err := r.db.Exec(ctx, `UPDATE billing_config SET delivery_radius_km = $2, hide_unpinned_stores = $3,
  last_updated_on = localtimestamp, last_modified_by = $4 WHERE region_code = $1`,
		strings.ToUpper(strings.TrimSpace(region)), km, hideUnpinned, actorID)
	if err != nil {
		return fmt.Errorf("set country area: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrAreaNotFound
	}
	return nil
}

// SetStore gives a store its own delivery distance; nil puts it back on its
// country's.
func (r *DeliveryAreaRepository) SetStore(ctx context.Context, storeID string, km *float64) error {
	if km != nil {
		if err := checkRadius(*km); err != nil {
			return err
		}
	}
	id := strings.TrimSpace(storeID)
	tag, err := r.db.Exec(ctx, `UPDATE restaurants SET delivery_radius_km = $2 WHERE btrim(id) = $1`, id, km)
	if err != nil {
		return fmt.Errorf("set store area: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	tag, err = r.db.Exec(ctx, `UPDATE grocery_profiles SET delivery_radius_km = $2 WHERE btrim(id) = $1`, id, km)
	if err != nil {
		return fmt.Errorf("set store area: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrAreaNotFound
	}
	return nil
}

// AnnotateReach marks catalog rows with whether their store delivers to the
// customer's pin (delivers_here, distance_km); see annotateReach.
func (r *StorefrontRepository) AnnotateReach(ctx context.Context, rows []map[string]any, lat, lng *float64, idKeys ...string) error {
	if lat == nil || lng == nil || len(rows) == 0 {
		return nil
	}
	areas, err := storeAreas(ctx, r.db)
	if err != nil {
		return err
	}
	annotateReach(rows, areas, lat, lng, idKeys...)
	return nil
}

// ErrStoreHasPin is returned when asking a store that already has a pin.
var ErrStoreHasPin = errors.New("the store already has a map pin")

// AskForPin tells a store with no map pin to put its door on the map, from
// its business profile.
func (r *DeliveryAreaRepository) AskForPin(ctx context.Context, storeID string) error {
	var owner string
	var pinned bool
	id := strings.TrimSpace(storeID)
	err := r.db.QueryRow(ctx, `
SELECT owner, pinned FROM (
  SELECT coalesce(created_by, '') AS owner, latitude IS NOT NULL AND longitude IS NOT NULL AS pinned
  FROM restaurants WHERE btrim(id) = $1
  UNION ALL
  SELECT coalesce(user_id, ''), latitude IS NOT NULL AND longitude IS NOT NULL
  FROM grocery_profiles WHERE btrim(id) = $1) s LIMIT 1`, id).Scan(&owner, &pinned)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAreaNotFound
	}
	if err != nil {
		return fmt.Errorf("ask for pin: %w", err)
	}
	if pinned {
		return ErrStoreHasPin
	}
	notify(ctx, r.db, owner, "Put your store on the map",
		"Trdin needs your store's location to show you to nearby customers. Open Business profile → Edit and place the pin on your door.")
	return nil
}
