package repository

import (
	"math"
	"strconv"
	"strings"
)

// mapPoint reads a latitude and longitude sent as numbers or numeric strings.
// It returns ok=false when either is missing, out of range, or both are 0
// (the customer app's "no location yet").
func mapPoint(latV, lngV any) (lat, lng float64, ok bool) {
	num := func(v any) (float64, bool) {
		switch n := v.(type) {
		case float64:
			return n, true
		case float32:
			return float64(n), true
		case int:
			return float64(n), true
		case int64:
			return float64(n), true
		case string:
			f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
			return f, err == nil
		}
		return 0, false
	}
	lat, okLat := num(latV)
	lng, okLng := num(lngV)
	if !okLat || !okLng || math.IsNaN(lat) || math.IsNaN(lng) ||
		lat < -90 || lat > 90 || lng < -180 || lng > 180 || (lat == 0 && lng == 0) {
		return 0, 0, false
	}
	return lat, lng, true
}

// distanceKm is the straight-line distance between two map points, in km,
// rounded to 0.1 km.
func distanceKm(lat1, lng1, lat2, lng2 float64) float64 {
	const earthKm = 6371.0
	rad := func(d float64) float64 { return d * math.Pi / 180 }
	dLat, dLng := rad(lat2-lat1), rad(lng2-lng1)
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(rad(lat1))*math.Cos(rad(lat2))*math.Sin(dLng/2)*math.Sin(dLng/2)
	km := 2 * earthKm * math.Asin(math.Min(1, math.Sqrt(a)))
	return math.Round(km*10) / 10
}
