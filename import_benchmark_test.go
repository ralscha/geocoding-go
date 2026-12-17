package geocode

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Use the same extract and worker count when comparing importer changes.
// The reported allocations exclude the memory-mapped temporary node store.
func BenchmarkImportPBF(b *testing.B) {
	input := os.Getenv("GEOCODE_BENCH_PBF")
	if input == "" {
		b.Skip("set GEOCODE_BENCH_PBF to a current OSM extract")
	}
	path := filepath.Join(b.TempDir(), "import.db")
	b.ReportAllocs()
	var size int64
	for b.Loop() {
		if _, err := ImportPBF(context.Background(), input, path, ImportOptions{}); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		stat, err := os.Stat(path)
		if err != nil {
			b.Fatal(err)
		}
		size = stat.Size()
		if err = os.Remove(path); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(size), "db-bytes")
}

func BenchmarkSearchNear(b *testing.B) {
	db := benchmarkDB(b)
	_, points := queryWorkload(b, db)
	// A common term exercises both the initial heap fill and distance pruning.
	maxDF, query := 0, ""
	for i := range len(db.sections[sTerms]) / termSize {
		if df := int(le.Uint32(db.sections[sTerms][i*termSize+12:])); df > maxDF {
			query = string(db.termBytes(i))
			maxDF = df
		}
	}
	if query == "" {
		b.Fatal("empty dictionary")
	}
	ctx := context.Background()
	i := 0
	b.ReportAllocs()
	for b.Loop() {
		results, err := db.Search(ctx, query, SearchOptions{Limit: 5, Near: &points[i%len(points)]})
		if err != nil || len(results) == 0 {
			b.Fatalf("no matches for %q: %v", query, err)
		}
		i++
	}
}
