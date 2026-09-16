// Package geo provides geodesic helpers shared across services.
//
// (#533 B5, R31) The haversine great-circle distance had drifted into four
// copies with three implementations: two math-precision ones (auth
// anomaly_detection.go, audit rule_impossible_travel.go) and two Taylor-
// approximation ones (session_anomaly_handler.go, impossible_travel_handler.go)
// whose sin/cos series could mis-rank travel distances against the exact
// copies - the same geo primitive must not vary by call site.
package geo

import "math"

// HaversineKm returns the great-circle distance between two points in
// kilometers. Inputs are decimal degrees.
func HaversineKm(lat1, lon1, lat2, lon2 float64) float64 {
	const earthRadiusKm = 6371.0
	lat1Rad := lat1 * math.Pi / 180
	lat2Rad := lat2 * math.Pi / 180
	dLat := (lat2 - lat1) * math.Pi / 180
	dLon := (lon2 - lon1) * math.Pi / 180

	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1Rad)*math.Cos(lat2Rad)*math.Sin(dLon/2)*math.Sin(dLon/2)
	c := 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
	return earthRadiusKm * c
}
