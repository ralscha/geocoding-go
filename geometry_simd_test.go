//go:build go1.28 && goexperiment.simdstable

package geocode

import (
	"math"
	"simd"
	"testing"
)

func TestVectorGeometryDispatch(t *testing.T) {
	t.Logf("SIMD width %d bits, emulated %t", simd.VectorBits(), simd.Emulated())
	// All 63 delta pairs are zero. The header supplies the final vertex.
	payload := make([]byte, 2*(geometryBlock-1))
	for _, tc := range []struct {
		name   string
		bounds box
		cutoff float64
		vector bool
	}{
		{"local", box{}, 1000, !simd.Emulated() && geometryBlock%(simd.Int32s{}).Len() == 0},
		{"unbounded", box{}, math.Inf(1), false},
		{"dateline", box{west: -1800000000, east: 1800000000}, 1000, false},
	} {
		s := geometryScan{distance: math.Inf(1), cutoff: tc.cutoff, cosLat: 1, lonScale: earthRadius * 2 / 180}
		used, err := s.tryVectorBlock(payload, coordinate{}, coordinate{}, tc.bounds, 0)
		if err != nil || used != tc.vector || used && s.distance != 0 || !used && !math.IsInf(s.distance, 1) {
			t.Fatalf("%s: used %t, distance %g, error %v", tc.name, used, s.distance, err)
		}
	}
}
