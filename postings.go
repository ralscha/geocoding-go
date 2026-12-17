package geocode

import (
	"io"
	"math"
	"slices"
	"sort"
)

const (
	postingSize     = 5
	commonThreshold = 256
	topCount        = 100
)

// The ID column stays contiguous for galloping seeks. Only matched IDs
// require a lookup in the one-byte weight column.
type postingList struct {
	ids, weights []byte
}

func postingBytes(n uint64) uint64 {
	if n > commonThreshold {
		n += topCount
	}
	return n * postingSize
}

func splitPostings(b []byte, n int) postingList {
	return postingList{b[: 4*n : 4*n], b[4*n : 5*n : 5*n]}
}

func (p postingList) len() int        { return len(p.weights) }
func (p postingList) id(i int) uint32 { return le.Uint32(p.ids[i*4:]) }

func (p postingList) append(id uint32, weight byte) postingList {
	p.ids = le.AppendUint32(p.ids, id)
	p.weights = append(p.weights, weight)
	return p
}

func (p postingList) write(w io.Writer) error {
	if _, err := w.Write(p.ids); err != nil {
		return err
	}
	_, err := w.Write(p.weights)
	return err
}

// Precompute the exact ranking for unfiltered common terms. Use the same
// float32 importance and feature-ID tie break as the reader.
func (p postingList) top(src buildSource) postingList {
	idf := math.Log1p(float64(src.len()) / float64(p.len()))
	best := make(matches, 0, topCount)
	for i, w := range p.weights {
		id := p.id(i)
		score := float64(w)*idf + float64(src.importance(int(id)))*10
		best.offer(match{id: id, score: score}, topCount)
	}
	slices.SortFunc(best, compareMatches)
	var buf [topCount * postingSize]byte
	out := splitPostings(buf[:], topCount)
	for i, v := range best {
		j := sort.Search(p.len(), func(j int) bool { return p.id(j) >= v.id })
		le.PutUint32(out.ids[i*4:], v.id)
		out.weights[i] = p.weights[j]
	}
	return out
}
