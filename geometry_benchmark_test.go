package geocode

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"testing"
)

func benchmarkGeometryFeature(segments int) Feature {
	centre := Point{47.37, 8.54}
	ring := make([]Point, segments+1)
	for i := range ring {
		a := 2 * math.Pi * float64(i) / float64(segments)
		ring[i] = Point{centre.Lat + .1*math.Sin(a), centre.Lon + .1*math.Cos(a)}
	}
	ring[segments] = ring[0]
	return Feature{OSMID: 1, OSMType: "way", Name: "Geometry benchmark", Class: "leisure", Type: "park",
		Point: centre, Geometry: [][]Point{ring}}
}

func BenchmarkGeometryWindow(b *testing.B) {
	for _, segments := range []int{8, 64, 256, 8192} {
		f := benchmarkGeometryFeature(segments)
		db := testDB(b, []Feature{f})
		for _, cutoff := range []float64{1000, math.Inf(1)} {
			b.Run(fmt.Sprintf("segments=%d/cutoff=%g", segments, cutoff), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := db.distanceWithin(0, f.Point, cutoff); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func BenchmarkReverseLongGeometry(b *testing.B) {
	f := benchmarkGeometryFeature(8192)
	f.Polygon = true
	db := testDB(b, []Feature{f})
	points := make([]Point, 128)
	for i := range points {
		a := 2 * math.Pi * float64(i) / float64(len(points))
		points[i] = Point{f.Point.Lat + .101*math.Sin(a), f.Point.Lon + .101*math.Cos(a)}
	}
	benchmarkReversePoints(b, db, points)
}

func BenchmarkReverseRealLongFeatures(b *testing.B) {
	if os.Getenv("GEOCODE_BENCH_DB") == "" {
		b.Skip("set GEOCODE_BENCH_DB to an imported database")
	}
	db := benchmarkDB(b)
	// Reservoir sample non-boundary features whose first path has at least
	// four full blocks. Query near the first vertex, which is stored verbatim.
	rng := rand.New(rand.NewPCG(261023, 128))
	points := make([]Point, 0, 128)
	seen := 0
	for id := range db.count {
		r := db.record(id)
		if r[10] > 0 || le.Uint32(r[48:]) < 16 {
			continue
		}
		path := db.sections[sGeometry][le.Uint64(r[40:])+4:]
		if le.Uint32(path) <= 256 {
			continue
		}
		p := readCoordinate(path[4:]).point()
		p.Lon = wrap(p.Lon + .00003)
		seen++
		if len(points) < cap(points) {
			points = append(points, p)
		} else if i := rng.IntN(seen); i < len(points) {
			points[i] = p
		}
	}
	if len(points) == 0 {
		b.Skip("no long features")
	}
	benchmarkReversePoints(b, db, points)
}

func benchmarkReversePoints(b *testing.B, db *DB, points []Point) {
	b.Helper()
	ctx := context.Background()
	for i, p := range points {
		if r, err := db.Reverse(ctx, p, ReverseOptions{Limit: 1}); err != nil || len(r) != 1 {
			b.Fatalf("query %d: %d results (%v)", i, len(r), err)
		}
	}
	i := 0
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := db.Reverse(ctx, points[i%len(points)], ReverseOptions{Limit: 1}); err != nil {
			b.Fatal(err)
		}
		i++
	}
}
