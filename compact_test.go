package geocode

import (
	"bytes"
	"context"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestCompactLayout(t *testing.T) {
	features := make([]Feature, commonThreshold+1)
	for i := range features {
		features[i] = Feature{OSMType: "node", Name: "common", OSMID: int64(i + 1)}
		if i != 0 {
			features[i].Address.City = "small"
		}
	}
	db := testDB(t, features)
	if len(db.sections[sRecords]) != 52*len(features) || len(db.sections[sMetadata]) != 44*len(features) {
		t.Fatal("unexpected fixed section sizes")
	}
	if got, want := len(db.sections[sPostings]), 5*(len(features)+100+len(features)-1); got != want {
		t.Fatalf("posting bytes = %d, want %d", got, want)
	}
	if db.topPosting(0).len() != 100 || db.topPosting(1).len() != 0 {
		t.Fatal("incorrect top list threshold")
	}
}

func TestImportStoreMatchesBuild(t *testing.T) {
	features := performanceBuildFeatures()
	store := newImportStore()
	for i := range features {
		if err := store.add(&features[i]); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	a, b := filepath.Join(dir, "public.db"), filepath.Join(dir, "compact.db")
	ctx, stamp := context.Background(), time.Unix(100, 0)
	if err := buildAt(ctx, a, features, stamp); err != nil {
		t.Fatal(err)
	}
	if err := writeSnapshot(ctx, b, store, stamp); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("import and public builder wrote different snapshots")
	}
}

func TestDeltaGeometry(t *testing.T) {
	ring := []Point{{0, 179}, {1, -179}, {0, -179}, {0, 179}}
	for _, polygon := range []bool{true, false} {
		f := Feature{OSMType: "way", Polygon: polygon, Geometry: [][]Point{ring}}
		db := testDB(t, []Feature{f})
		count := le.Uint32(db.sections[sGeometry][4:])
		if polygon && count != 3 || !polygon && count != 4 {
			t.Fatalf("polygon=%v, stored %d points", polygon, count)
		}
		for _, p := range []Point{{0, 180}, {.5, -179}, {.5, 179.9}, {.1, 179.9}} {
			got, err := db.distance(0, p)
			if err != nil || got != geometryDistance(p, f) {
				t.Fatalf("%+v: got %v, %v", p, got, err)
			}
		}
	}
	for _, n := range []int{1, 2, 64, 65, 66, 128, 129, 130} {
		path := make([]Point, n)
		for i := range path {
			path[i] = Point{float64(i) / 100, 8}
		}
		f := Feature{OSMType: "way", Geometry: [][]Point{nil, path, {{-90, -180}, {90, 180}}}}
		db := testDB(t, []Feature{f})
		for _, p := range []Point{path[n-1], {.645, 8}, {1.285, 8}, {90, 180}} {
			want := geometryDistance(p, f)
			got, err := db.distanceWithin(0, p, want+1)
			if err != nil || math.Abs(got-want) > 1e-6 {
				t.Fatalf("%d points query %+v: got %v want %v, %v", n, p, got, want, err)
			}
		}
	}
}

func TestMalformedDeltaGeometry(t *testing.T) {
	f := Feature{OSMType: "way", Geometry: [][]Point{make([]Point, geometryBlock+2)}}
	db := testDB(t, []Feature{f})
	// Mutate a private copy. The database mapping is read-only.
	original := db.sections[sGeometry]
	for _, edit := range []func([]byte){
		func(b []byte) { le.PutUint16(b[16+16:], 65535) },
		func(b []byte) { le.PutUint16(b[16+16:], 2*(geometryBlock-1)+1) },
		func(b []byte) { le.PutUint32(b[16+8:], 1000000000) },
		func(b []byte) {
			for j := range 10 {
				b[16+blockHeader+j] = 0x80
			}
		},
		func(b []byte) { b[len(b)-1] = 0x80 },
		func(b []byte) { le.PutUint32(b[4:], math.MaxUint32) },
	} {
		db.sections[sGeometry] = bytes.Clone(original)
		edit(db.sections[sGeometry])
		for _, cutoff := range []float64{1000, math.Inf(1)} {
			if _, err := db.distanceWithin(0, Point{}, cutoff); err == nil {
				t.Fatalf("accepted malformed geometry at cutoff %g", cutoff)
			}
		}
	}
}

func TestNearPruningMatchesFullRanking(t *testing.T) {
	features := make([]Feature, 800)
	for i := range features {
		features[i] = Feature{OSMID: int64(i + 1), OSMType: "node", Name: "Town", Point: Point{float64(i*7%181 - 90), float64(i*13%361 - 180)}, Importance: float64(i%11) / 10}
	}
	db := testDB(t, features)
	ctx := context.Background()
	for _, near := range []Point{{0, 0}, {89.99999, 179.99999}, {-90, -180}, {47.37, 8.54}} {
		var want matches
		for i, f := range features {
			score := 12*math.Log1p(1) + 10*float64(float32(f.Importance))
			score += 10 / (1 + haversine(f.Point, near)/1000)
			want = append(want, match{id: uint32(i), score: score})
		}
		slices.SortFunc(want, compareMatches)
		for _, k := range []int{1, 5, 100} {
			got, err := db.Search(ctx, "Town Town", SearchOptions{Limit: k, Near: &near})
			if err != nil || len(got) != k {
				t.Fatalf("results=%d, %v", len(got), err)
			}
			for j, v := range got {
				if v.OSMID != int64(want[j].id)+1 || v.Score != want[j].score {
					t.Fatalf("query %+v rank %d: got %+v want %+v", near, j, v, want[j])
				}
			}
		}
	}
	one, err := db.Search(ctx, "Town", SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	two, err := db.Search(ctx, "Town TOWN", SearchOptions{})
	if err != nil || !reflect.DeepEqual(one, two) {
		t.Fatalf("duplicate changed ranking: %v", err)
	}
}

func TestDisjointPrefixRanges(t *testing.T) {
	list := func(ids ...uint32) postingList {
		var p postingList
		for _, id := range ids {
			p = p.append(id, byte(id%12+1))
		}
		return p
	}
	parts := []postingList{list(10, 13, 15), list(0, 2, 3), list(100, 102)}
	got, df, err := unionPostings(context.Background(), parts, list(0, 1, 4, 7, 10, 12, 15, 16, 17, 102, 300))
	if err != nil || df != 8 || !reflect.DeepEqual(got, list(0, 10, 15, 102)) {
		t.Fatalf("got %+v df=%d, %v", got, df, err)
	}
}
