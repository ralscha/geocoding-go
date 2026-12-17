package geocode

import (
	"cmp"
	"context"
	"math"
	"slices"
	"sort"
	"sync"

	"github.com/paulmach/osm"
)

type wayShape struct {
	first, last int64
	points      []Point
}

func assembleRelation(r *osm.Relation, shapes map[int64]wayShape) ([][]Point, bool) {
	var all [][]Point
	hasOuter := false
	for _, inner := range []bool{false, true} {
		var ways []wayShape
		for _, m := range r.Members {
			if m.Role != "outer" && m.Role != "inner" && m.Role != "" {
				continue
			}
			if m.Type == osm.TypeRelation {
				return nil, false
			} // no guessed nested geometry
			if m.Type != osm.TypeWay || (m.Role == "inner") != inner {
				continue
			}
			w, ok := shapes[m.Ref]
			if !ok {
				return nil, false
			}
			ways = append(ways, w)
		}
		adj := make(map[int64][]int, len(ways)*2)
		for i, w := range ways {
			adj[w.first] = append(adj[w.first], i)
			adj[w.last] = append(adj[w.last], i)
		}
		used := make([]bool, len(ways))
		for i, w := range ways {
			if used[i] {
				continue
			}
			used[i] = true
			ring := append([]Point(nil), w.points...)
			end := w.last
			for end != w.first {
				next := -1
				for _, j := range adj[end] {
					if !used[j] {
						if next >= 0 {
							return nil, false
						}
						next = j
					}
				}
				if next < 0 {
					return nil, false
				}
				used[next] = true
				v := ways[next]
				if v.first == end {
					ring = append(ring, v.points[1:]...)
					end = v.last
				} else {
					for j := len(v.points) - 2; j >= 0; j-- {
						ring = append(ring, v.points[j])
					}
					end = v.first
				}
			}
			if len(ring) < 4 {
				return nil, false
			}
			all = append(all, ring)
			if !inner {
				hasOuter = true
			}
		}
	}
	return all, hasOuter
}

func polygonLabel(p []Point, lat float64) Point { return ringsLabel([][]Point{p}, lat) }
func ringsLabel(rings [][]Point, lat float64) Point {
	if len(rings) == 0 || len(rings[0]) == 0 {
		return Point{}
	}
	ref := rings[0][0].Lon
	var crossings []float64
	for _, p := range rings {
		for i, j := 0, len(p)-1; i < len(p); j, i = i, i+1 {
			a, b := p[j], p[i]
			if (a.Lat > lat) != (b.Lat > lat) {
				ax, bx := wrap(a.Lon-ref), wrap(b.Lon-ref)
				crossings = append(crossings, ax+(bx-ax)*(lat-a.Lat)/(b.Lat-a.Lat))
			}
		}
	}
	sort.Float64s(crossings)
	best := -1.0
	point := rings[0][0]
	for i := 0; i+1 < len(crossings); i += 2 {
		if w := crossings[i+1] - crossings[i]; w > best {
			best = w
			point = Point{lat, wrap(ref + (crossings[i]+crossings[i+1])/2)}
		}
	}
	return point
}

type preparedEdge struct {
	a, b      Point
	reference float64
}
type preparedBoundary struct {
	feature int
	bounds  box
	buckets [][]preparedEdge
}

func prepareBoundary(id int, f Feature) preparedBoundary {
	p := preparedBoundary{feature: id, bounds: featureBox(f)}
	edges := 0
	for _, r := range f.Geometry {
		edges += len(r)
	}
	bins := min(2048, max(16, int(math.Sqrt(float64(edges)))*4))
	p.buckets = make([][]preparedEdge, bins)
	for _, r := range f.Geometry {
		if len(r) == 0 {
			continue
		}
		for i, j := 0, len(r)-1; i < len(r); j, i = i, i+1 {
			a, b := r[j], r[i]
			if a.Lat == b.Lat {
				continue
			}
			lo, hi := p.bucket(min(a.Lat, b.Lat)), p.bucket(max(a.Lat, b.Lat))
			edge := preparedEdge{a, b, r[0].Lon}
			for j := lo; j <= hi; j++ {
				p.buckets[j] = append(p.buckets[j], edge)
			}
		}
	}
	return p
}
func (p preparedBoundary) bucket(lat float64) int {
	height := float64(p.bounds.north) - float64(p.bounds.south)
	if height == 0 {
		return 0
	}
	return max(0, min(len(p.buckets)-1, int((lat*coordScale-float64(p.bounds.south))/height*float64(len(p.buckets)))))
}
func (p preparedBoundary) contains(q Point) bool {
	if !p.bounds.contains(q) {
		return false
	}
	inside := false
	for _, e := range p.buckets[p.bucket(q.Lat)] {
		if rayCrossReference(q, e.a, e.b, e.reference) {
			inside = !inside
		}
	}
	return inside
}

func enrichAddresses(ctx context.Context, features *importStore, opts ImportOptions, workers int) error {
	boundaries := features.boundaries
	boxes := make([]box, len(boundaries))
	// Read-only snapshot before parallel writes to address fields.
	type admin struct {
		id         int64
		level      byte
		name, code uint32
	}
	admins := make([]admin, len(boundaries))
	for i, p := range boundaries {
		boxes[i] = p.bounds
		row := features.row(p.feature)
		admins[i] = admin{row.id, row.admin, row.refs[fieldName], row.refs[fieldCountryCode]}
	}
	tree := buildTree(boxes)
	country, code := features.intern(opts.Country), features.intern(opts.CountryCode)
	jobs := make(chan [2]int, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			stack := make([]uint32, 0, 32)
			found := make([]int, 0, 12)
			for job := range jobs {
				for i := job[0]; i < job[1]; i++ {
					if ctx.Err() != nil {
						return
					}
					f := features.row(i)
					a := &f.refs
					found = found[:0]
					stack = stack[:0]
					if len(tree.nodes) > 0 {
						stack = append(stack, 0)
					}
					for len(stack) > 0 {
						id := stack[len(stack)-1]
						stack = stack[:len(stack)-1]
						n := tree.nodes[id]
						if !n.bounds.contains(f.point) {
							continue
						}
						if n.count == 0 {
							stack = append(stack, n.left, n.right)
							continue
						}
						for _, j := range tree.order[n.start : n.start+n.count] {
							if boundaries[j].contains(f.point) {
								found = append(found, int(j))
							}
						}
					}
					slices.SortFunc(found, func(i, j int) int {
						a, b := admins[i], admins[j]
						if a.level == b.level {
							return cmp.Compare(a.id, b.id)
						}
						return cmp.Compare(a.level, b.level)
					})
					for _, j := range found {
						b := admins[j]
						switch {
						case b.level == 2:
							if a[fieldCountry] == 0 {
								a[fieldCountry] = b.name
							}
							if a[fieldCountryCode] == 0 {
								a[fieldCountryCode] = b.code
							}
						case b.level == 4:
							if a[fieldState] == 0 {
								a[fieldState] = b.name
							}
						case b.level >= 5 && b.level <= 6:
							if a[fieldCounty] == 0 {
								a[fieldCounty] = b.name
							}
						case b.level >= 7 && b.level <= 8:
							if a[fieldCity] == 0 {
								a[fieldCity] = b.name
							}
						}
					}
					if a[fieldCountry] == 0 {
						a[fieldCountry] = country
					}
					if a[fieldCountryCode] == 0 {
						a[fieldCountryCode] = code
					}
				}
			}
		})
	}
	for lo := 0; lo < features.len(); lo += 1024 {
		select {
		case jobs <- [2]int{lo, min(lo+1024, features.len())}:
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return ctx.Err()
		}
	}
	close(jobs)
	wg.Wait()
	return checkContext(ctx)
}
