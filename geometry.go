package geocode

import (
	"encoding/binary"
	"errors"
	"math"
)

// Short paths have only a count, an absolute first point and signed deltas.
// Every full block adds a latitude range and a restart point so a reverse
// search can skip distant segments without decoding their deltas.
const (
	geometryBlock = 64
	blockHeader   = 18 // min/max latitude, final coordinate, delta byte count
)

type coordinate struct{ lat, lon int32 }

func fixedPoint(p Point) coordinate { return coordinate{quant(p.Lat), quant(p.Lon)} }
func (c coordinate) point() Point {
	return Point{float64(c.lat) / coordScale, float64(c.lon) / coordScale}
}
func (c coordinate) valid() bool {
	return c.lat >= -900000000 && c.lat <= 900000000 && c.lon >= -1800000000 && c.lon <= 1800000000
}
func appendCoordinate(b []byte, c coordinate) []byte {
	b = le.AppendUint32(b, uint32(c.lat))
	return le.AppendUint32(b, uint32(c.lon))
}
func readCoordinate(b []byte) coordinate {
	return coordinate{int32(le.Uint32(b)), int32(le.Uint32(b[4:]))}
}

func appendGeometry(dst []byte, f *Feature) ([]byte, error) {
	if len(f.Geometry) == 0 {
		return dst, nil
	}
	start := len(dst)
	if len(f.Geometry) > math.MaxUint32 {
		return nil, errors.New("geocode: too many geometry paths")
	}
	dst = le.AppendUint32(dst, uint32(len(f.Geometry)))
	for _, path := range f.Geometry {
		// The reader closes polygon rings implicitly. Preserve closed lines.
		if f.Polygon && len(path) >= 4 && path[0] == path[len(path)-1] {
			path = path[:len(path)-1]
		}
		if len(path) > math.MaxUint32 {
			return nil, errors.New("geocode: too many geometry points")
		}
		dst = le.AppendUint32(dst, uint32(len(path)))
		if len(path) == 0 {
			continue
		}
		prev := fixedPoint(path[0])
		dst = appendCoordinate(dst, prev)
		for rest := path[1:]; len(rest) > 0; {
			n := min(len(rest), geometryBlock)
			header := len(dst)
			south, north := prev.lat, prev.lat
			if n == geometryBlock {
				dst = append(dst, make([]byte, blockHeader)...)
			}
			for j, p := range rest[:n] {
				cur := fixedPoint(p)
				south = min(south, cur.lat)
				north = max(north, cur.lat)
				if j != geometryBlock-1 {
					// A longitude delta across the dateline may exceed int32.
					dst = binary.AppendVarint(dst, int64(cur.lat)-int64(prev.lat))
					dst = binary.AppendVarint(dst, int64(cur.lon)-int64(prev.lon))
				}
				prev = cur
			}
			if n == geometryBlock {
				b := dst[header:]
				le.PutUint32(b, uint32(south))
				le.PutUint32(b[4:], uint32(north))
				le.PutUint32(b[8:], uint32(prev.lat))
				le.PutUint32(b[12:], uint32(prev.lon))
				le.PutUint16(b[16:], uint16(len(b)-blockHeader))
			}
			rest = rest[n:]
		}
	}
	if len(dst)-start > math.MaxUint32 {
		return nil, errors.New("geocode: feature exceeds format limits")
	}
	return dst, nil
}

// Decode a bounded pair of signed deltas. A valid coordinate difference
// always fits in five varint bytes, even across the antimeridian.
func readDelta(b []byte, prev coordinate) (coordinate, []byte, bool) {
	x, n := binary.Varint(b)
	if n <= 0 || n > 5 {
		return coordinate{}, nil, false
	}
	y, m := binary.Varint(b[n:])
	if m <= 0 || m > 5 {
		return coordinate{}, nil, false
	}
	lat, lon := int64(prev.lat)+x, int64(prev.lon)+y
	if lat < -900000000 || lat > 900000000 || lon < -1800000000 || lon > 1800000000 {
		return coordinate{}, nil, false
	}
	return coordinate{int32(lat), int32(lon)}, b[n+m:], true
}
