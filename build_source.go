package geocode

import (
	"fmt"
	"io"
	"math"
)

// The public builder reads the caller's features in place. The PBF importer
// supplies the same data from compact rows and already encoded geometry.
type buildSource interface {
	len() int
	record(i int) (featureRecord, error)
	fields(i int) ([11]string, []string)
	importance(i int) float32
	writeGeometry(io.Writer) error
}

type featureRecord struct {
	id int64
	// Keep the representative point at full precision through containment tests.
	point              Point
	bounds             box
	geomLen            uint32
	importance         float32
	kind, flags, admin byte
}

func makeRecord(i int, f *Feature) (featureRecord, error) {
	var r featureRecord
	if !validPoint(f.Point) || math.IsNaN(f.Importance) || f.Importance < 0 || f.Importance > 1 || f.AdminLevel < 0 || f.AdminLevel > 255 {
		return r, fmt.Errorf("geocode: invalid feature %d", i)
	}
	for _, path := range f.Geometry {
		for _, p := range path {
			if !validPoint(p) {
				return r, fmt.Errorf("geocode: invalid geometry %d", i)
			}
		}
	}
	switch f.OSMType {
	case "node":
		r.kind = 0
	case "way":
		r.kind = 1
	case "relation":
		r.kind = 2
	default:
		return r, fmt.Errorf("geocode: unsupported OSM type %q", f.OSMType)
	}
	if f.Polygon {
		r.flags = 1
	}
	r.id, r.point, r.bounds = f.OSMID, f.Point, featureBox(*f)
	r.admin, r.importance = byte(f.AdminLevel), float32(f.Importance)
	return r, nil
}

// Indices in the on-disk metadata row and the importer's string references.
const (
	fieldName        = 0
	fieldCity        = 6
	fieldCounty      = 7
	fieldState       = 8
	fieldCountry     = 9
	fieldCountryCode = 10
)

func metadataFields(f *Feature) [11]string {
	a := &f.Address
	return [11]string{f.Name, f.Class, f.Type, a.HouseNumber, a.Street, a.Postcode, a.City, a.County, a.State, a.Country, a.CountryCode}
}

type featureList struct {
	items   []Feature
	scratch []byte
}

func (s *featureList) len() int                 { return len(s.items) }
func (s *featureList) importance(i int) float32 { return float32(s.items[i].Importance) }
func (s *featureList) fields(i int) ([11]string, []string) {
	return metadataFields(&s.items[i]), s.items[i].Aliases
}
func (s *featureList) record(i int) (featureRecord, error) {
	f := &s.items[i]
	r, err := makeRecord(i, f)
	if err != nil {
		return r, err
	}
	// Section offsets precede the geometry. Reuse one feature's scratch space
	// for sizing rather than retaining the entire encoded geometry section.
	s.scratch, err = appendGeometry(s.scratch[:0], f)
	r.geomLen = uint32(len(s.scratch))
	return r, err
}
func (s *featureList) writeGeometry(w io.Writer) error {
	for i := range s.items {
		if len(s.items[i].Geometry) == 0 {
			continue
		}
		b, err := appendGeometry(s.scratch[:0], &s.items[i])
		if err != nil {
			return err
		}
		if _, err = w.Write(b); err != nil {
			return err
		}
	}
	s.scratch = nil
	return nil
}

const (
	featureChunk  = 4096
	geometryChunk = 1 << 20
)

// Rows have no pointers. Large imports can grow a chunk at a time without
// copying previous features or leaving millions of strings for the GC to scan.
type importRow struct {
	featureRecord
	refs                 [11]uint32
	aliasStart, aliasEnd uint32
}

type importStore struct {
	rows       [][]importRow
	count      int
	ids        map[string]uint32
	strings    []string
	aliases    []string
	geometry   [][]byte
	boundaries []preparedBoundary
}

func newImportStore() *importStore {
	return &importStore{ids: map[string]uint32{"": 0}, strings: []string{""}}
}
func (s *importStore) len() int                            { return s.count }
func (s *importStore) row(i int) *importRow                { return &s.rows[i/featureChunk][i%featureChunk] }
func (s *importStore) record(i int) (featureRecord, error) { return s.row(i).featureRecord, nil }
func (s *importStore) importance(i int) float32            { return s.row(i).importance }
func (s *importStore) fields(i int) ([11]string, []string) {
	row := s.row(i)
	var fields [11]string
	for j, id := range row.refs {
		fields[j] = s.strings[id]
	}
	return fields, s.aliases[row.aliasStart:row.aliasEnd]
}

func (s *importStore) intern(v string) uint32 {
	if id, ok := s.ids[v]; ok {
		return id
	}
	id := uint32(len(s.strings))
	s.ids[v] = id
	s.strings = append(s.strings, v)
	return id
}

func (s *importStore) add(f *Feature) error {
	r, err := makeRecord(s.count, f)
	if err != nil {
		return err
	}
	if s.count == math.MaxUint32 || len(s.aliases)+len(f.Aliases) > math.MaxUint32 || len(s.strings)+11 > math.MaxUint32 {
		return fmt.Errorf("geocode: import exceeds format limits")
	}
	if len(f.Geometry) > 0 {
		j := len(s.geometry) - 1
		if j < 0 || len(s.geometry[j]) >= geometryChunk {
			s.geometry = append(s.geometry, make([]byte, 0, geometryChunk))
			j++
		}
		start := len(s.geometry[j])
		s.geometry[j], err = appendGeometry(s.geometry[j], f)
		if err != nil {
			return err
		}
		r.geomLen = uint32(len(s.geometry[j]) - start)
	}
	if s.count%featureChunk == 0 {
		s.rows = append(s.rows, make([]importRow, featureChunk))
	}
	row := s.row(s.count)
	row.featureRecord = r
	for j, v := range metadataFields(f) {
		row.refs[j] = s.intern(v)
	}
	row.aliasStart = uint32(len(s.aliases))
	s.aliases = append(s.aliases, f.Aliases...)
	row.aliasEnd = uint32(len(s.aliases))
	if f.AdminLevel > 0 && f.Polygon {
		s.boundaries = append(s.boundaries, prepareBoundary(s.count, *f))
	}
	s.count++
	return nil
}

func (s *importStore) writeGeometry(w io.Writer) error {
	for _, chunk := range s.geometry {
		if _, err := w.Write(chunk); err != nil {
			return err
		}
	}
	s.geometry = nil
	return nil
}
