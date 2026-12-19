package geocode

import (
	"context"
	"errors"
	"math"
)

type visit struct {
	id       uint32
	distance float64
}
type visitHeap []visit

func (h visitHeap) push(v visit) visitHeap {
	a := append(h, v)
	i := len(a) - 1
	for i > 0 {
		p := (i - 1) / 2
		if a[p].distance <= v.distance {
			break
		}
		a[i] = a[p]
		i = p
	}
	a[i] = v
	return a
}
func (h visitHeap) pop() (visit, visitHeap) {
	a := h
	v := a[0]
	last := a[len(a)-1]
	a = a[:len(a)-1]
	if len(a) > 0 {
		i := 0
		for {
			child := i*2 + 1
			if child >= len(a) {
				break
			}
			if child+1 < len(a) && a[child+1].distance < a[child].distance {
				child++
			}
			if last.distance <= a[child].distance {
				break
			}
			a[i] = a[child]
			i = child
		}
		a[i] = last
	}
	return v, a
}

// Reverse uses best-first branch-and-bound traversal of the packed spatial tree.
// Distances refer to geometry, including polygon interiors, in metres.
func (db *DB) Reverse(ctx context.Context, p Point, opts ReverseOptions) ([]Result, error) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil, ErrClosed
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if !validPoint(p) {
		return nil, ErrInvalidCoordinate
	}
	radius := opts.RadiusMeters
	if radius == 0 {
		radius = 1000
	}
	if math.IsNaN(radius) || radius < 0 || radius > math.Pi*earthRadius {
		return nil, errors.New("geocode: invalid radius")
	}
	if db.count == 0 {
		return []Result{}, nil
	}
	k := queryLimit(opts.Limit)
	best := make(matches, 0, k)
	metric := newQueryMetric(p)
	var queueStorage [64]visit
	queue := visitHeap(queueStorage[:1])
	queue[0] = visit{0, metric.lowerBound(db.treeNode(0).bounds)}
	cutoff := radius
	steps := 0
	for len(queue) > 0 {
		if steps%128 == 0 {
			if err := checkContext(ctx); err != nil {
				return nil, err
			}
		}
		steps++
		var v visit
		v, queue = queue.pop()
		if v.distance > cutoff {
			break
		}
		n := db.treeNode(v.id)
		if n.count == 0 {
			for _, id := range []uint32{n.left, n.right} {
				d := metric.lowerBound(db.treeNode(id).bounds)
				if d <= cutoff {
					queue = queue.push(visit{id, d})
				}
			}
			continue
		}
		for j := n.start; j < n.start+n.count; j++ {
			id := le.Uint32(db.sections[sOrder][int(j)*4:])
			r := db.record(id)
			if r[10] > 0 && opts.Class != "boundary" {
				continue
			}
			if le.Uint32(r[48:]) != 0 {
				b := readBox(r[24:])
				gap := max(float64(b.south)/coordScale-p.Lat, p.Lat-float64(b.north)/coordScale)
				if earthRadius*radians(gap) > cutoff+0.01 || metric.lowerBound(b) > cutoff {
					continue
				}
			}
			if opts.Class != "" {
				matches, err := db.hasClass(id, opts.Class)
				if err != nil {
					return nil, err
				}
				if !matches {
					continue
				}
			}
			d, err := db.distanceWithin(id, p, cutoff)
			if err != nil {
				return nil, err
			}
			if d > radius || d > cutoff {
				continue
			}
			// A sub-micrometre preference resolves co-located geometries without
			// allowing a farther feature to beat a meaningfully nearer one.
			score := -d + float64(math.Float32frombits(le.Uint32(r[12:])))*1e-7
			best.offer(match{id: id, score: score, distance: d}, k)
			if len(best) == k {
				cutoff = min(radius, best[0].distance+1e-6)
			}
		}
	}
	return db.results(best, true)
}

// distance reads coordinates directly from the mapping. No geometry slices or
// feature JSON are allocated on the reverse-query candidate path.
func (db *DB) distance(id uint32, p Point) (float64, error) {
	return db.distanceWithin(id, p, math.Inf(1))
}

const latScale = earthRadius * math.Pi / 180

type geometryScan struct {
	point            Point
	cutoff, distance float64
	cosLat, lonScale float64
	polygon, inside  bool
}

// Longitude's conservative chord bound and latitude's exact angular bound
// reject distant segments before any per-segment trigonometry. Containment
// still processes every crossing, including segments outside the radius.
func (s *geometryScan) segment(start, end Point, reference float64) {
	p := s.point
	limit := min(s.cutoff, s.distance)
	latGap := max(0, max(min(start.Lat, end.Lat)-p.Lat, p.Lat-max(start.Lat, end.Lat)))
	if latGap*latScale <= limit {
		ax, bx := wrap(start.Lon-p.Lon), wrap(end.Lon-p.Lon)
		lonGap := 0.0
		if math.Abs(ax-bx) <= 180 {
			lonGap = max(0, max(min(ax, bx), -max(ax, bx)))
		}
		if lonGap*s.lonScale <= limit {
			s.distance = min(s.distance, segmentDistanceWithCos(p, start, end, s.cosLat))
		}
	}
	if s.polygon && rayCrossReference(p, start, end, reference) {
		s.inside = !s.inside
	}
}

func (db *DB) distanceWithin(id uint32, p Point, cutoff float64) (float64, error) {
	r := db.record(id)
	off, n := le.Uint64(r[40:]), uint64(le.Uint32(r[48:]))
	if n == 0 {
		return haversine(p, recordPoint(r)), nil
	}
	b := db.sections[sGeometry][off : off+n]
	if len(b) < 4 {
		return 0, corrupt("geometry header")
	}
	paths := int(le.Uint32(b))
	b = b[4:]
	if paths > len(b)/4 {
		return 0, corrupt("geometry paths")
	}
	bb := readBox(r[24:])
	maxLat := max(math.Abs(p.Lat), max(math.Abs(float64(bb.south)/coordScale), math.Abs(float64(bb.north)/coordScale)))
	scan := geometryScan{
		point: p, cutoff: cutoff, distance: math.Inf(1), polygon: r[9]&1 != 0,
		cosLat: math.Cos(radians(p.Lat)), lonScale: earthRadius * 2 / 180 * math.Cos(radians(maxLat)),
	}
	// A segment wholly north or south of this window can neither approach
	// the query nor cross its containment ray. Pad by a coordinate unit so
	// floating-point rounding cannot exclude a segment on the radius.
	latRadius := max(0, cutoff)/latScale + 1/coordScale
	south, north := p.Lat-latRadius, p.Lat+latRadius
	for range paths {
		if len(b) < 4 {
			return 0, corrupt("geometry path")
		}
		count := int(le.Uint32(b))
		b = b[4:]
		if count == 0 {
			continue
		}
		if len(b) < 8 {
			return 0, corrupt("geometry first point")
		}
		prev := readCoordinate(b)
		if !prev.valid() {
			return 0, corrupt("geometry coordinate")
		}
		b = b[8:]
		first := prev.point()
		if count == 1 {
			scan.distance = min(scan.distance, haversineWithCos(p, first, scan.cosLat))
			continue
		}
		for left := count - 1; left > 0; {
			n := min(left, geometryBlock)
			left -= n
			var last coordinate
			var tail []byte
			if n == geometryBlock {
				if len(b) < blockHeader {
					return 0, corrupt("geometry block header")
				}
				lo, hi := int32(le.Uint32(b)), int32(le.Uint32(b[4:]))
				last = readCoordinate(b[8:])
				size := int(le.Uint16(b[16:]))
				b = b[blockHeader:]
				if !last.valid() || lo > min(prev.lat, last.lat) || hi < max(prev.lat, last.lat) || size > len(b) || size < 2*(geometryBlock-1) || size > 10*(geometryBlock-1) {
					return 0, corrupt("geometry block")
				}
				done := float64(hi)/coordScale < south || float64(lo)/coordScale > north
				if !done {
					var err error
					done, err = scan.tryVectorBlock(b[:size], prev, last, bb, first.Lon)
					if err != nil {
						return 0, err
					}
				}
				if done {
					prev = last
					b = b[size:]
					continue
				}
				b, tail = b[:size], b[size:]
			}
			for j := range n {
				cur := last
				if j != geometryBlock-1 {
					var ok bool
					cur, b, ok = readDelta(b, prev)
					if !ok {
						return 0, corrupt("geometry delta")
					}
				}
				a := prev
				prev = cur
				if float64(a.lat)/coordScale < south && float64(cur.lat)/coordScale < south || float64(a.lat)/coordScale > north && float64(cur.lat)/coordScale > north {
					continue
				}
				scan.segment(a.point(), cur.point(), first.Lon)
			}
			if n == geometryBlock {
				if len(b) != 0 {
					return 0, corrupt("geometry block length")
				}
				b = tail
			}
		}
		if scan.polygon && first != prev.point() {
			scan.segment(prev.point(), first, first.Lon)
		}
	}
	if len(b) != 0 {
		return 0, corrupt("geometry trailing bytes")
	}
	if scan.inside {
		return 0, nil
	}
	return scan.distance, nil
}
func rayCrossReference(p, a, b Point, reference float64) bool {
	if (a.Lat > p.Lat) == (b.Lat > p.Lat) {
		return false
	}
	ax, bx := wrap(a.Lon-reference), wrap(b.Lon-reference)
	x := wrap(p.Lon - reference)
	return x < (bx-ax)*(p.Lat-a.Lat)/(b.Lat-a.Lat)+ax
}
