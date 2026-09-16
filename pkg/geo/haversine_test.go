package geo

import (
	"math"
	"testing"
)

// (#533 B5 R31) Known-distance pins: London-Paris ~343.5km, zero-distance,
// and antipodal consistency. Guards the shared exact implementation that
// replaced four drifted copies (two of them Taylor-approximation).
func TestHaversineKm_KnownDistances(t *testing.T) {
	d := HaversineKm(51.5074, -0.1278, 48.8566, 2.3522) // London-Paris
	if math.Abs(d-343.5) > 5 {
		t.Errorf("London-Paris distance = %.1f km, want ~343.5", d)
	}
	if d := HaversineKm(10, 20, 10, 20); d != 0 {
		t.Errorf("same-point distance = %v, want 0", d)
	}
	// Antipodal points are ~half the earth circumference (~20015 km).
	if d := HaversineKm(0, 0, 0, 180); math.Abs(d-20015) > 50 {
		t.Errorf("antipodal distance = %.1f km, want ~20015", d)
	}
}
