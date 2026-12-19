//go:build go1.28 && goexperiment.simdstable

package geocode

import (
	"math"
	"simd"
)

// tryVectorBlock returns false to leave a block for the scalar loop. Restrict
// the longitude filter to within 90 degrees of the query, where neither
// wrapping nor a segment spanning more than 180 degrees is possible.
func (s *geometryScan) tryVectorBlock(b []byte, prev, last coordinate, bounds box, reference float64) (bool, error) {
	p := s.point
	width := (simd.Int32s{}).Len()
	if simd.Emulated() || geometryBlock%width != 0 || math.IsInf(s.cutoff, 1) ||
		float64(bounds.west)/coordScale < p.Lon-90 || float64(bounds.east)/coordScale > p.Lon+90 {
		return false, nil
	}
	// Keep both columns on the stack, including the shared first vertex.
	var lat, lon [geometryBlock + 1]int32
	lat[0], lon[0] = prev.lat, prev.lon
	for i := 1; i < geometryBlock; i++ {
		var ok bool
		prev, b, ok = readDelta(b, prev)
		if !ok {
			return false, corrupt("geometry delta")
		}
		lat[i], lon[i] = prev.lat, prev.lon
	}
	if len(b) != 0 {
		return false, corrupt("geometry block length")
	}
	lat[geometryBlock], lon[geometryBlock] = last.lat, last.lon

	// Round outwards by one coordinate unit. Only the original floating-point
	// tests in segment decide distances and polygon containment.
	limit := min(s.cutoff, s.distance)
	dy, dx := limit/latScale, limit/s.lonScale
	south := simd.BroadcastInt32s(int32(max(-90, p.Lat-dy)*coordScale) - 1)
	north := simd.BroadcastInt32s(int32(min(90, p.Lat+dy)*coordScale) + 1)
	west := simd.BroadcastInt32s(int32(max(-180, p.Lon-dx)*coordScale) - 1)
	east := simd.BroadcastInt32s(int32(min(180, p.Lon+dx)*coordScale) + 1)
	y := int32(p.Lat * coordScale)
	below := simd.BroadcastInt32s(y - 1)
	above := simd.BroadcastInt32s(y + 1)
	for i := 0; i < geometryBlock; i += width {
		a, b := simd.LoadInt32s(lat[i:]), simd.LoadInt32s(lat[i+1:])
		lo, hi := a.Min(b), a.Max(b)
		x, z := simd.LoadInt32s(lon[i:]), simd.LoadInt32s(lon[i+1:])
		near := hi.GreaterEqual(south).And(lo.LessEqual(north)).
			And(x.Max(z).GreaterEqual(west)).And(x.Min(z).LessEqual(east))
		// A polygon edge outside the radius can still cross the query ray.
		if s.polygon {
			near = near.Or(hi.GreaterEqual(below).And(lo.LessEqual(above)))
		}
		if near.Any() {
			for j := i; j < i+width; j++ {
				s.segment(coordinate{lat[j], lon[j]}.point(), coordinate{lat[j+1], lon[j+1]}.point(), reference)
			}
		}
	}
	return true, nil
}
