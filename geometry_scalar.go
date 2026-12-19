//go:build !go1.28 || !goexperiment.simdstable

package geocode

func (*geometryScan) tryVectorBlock([]byte, coordinate, coordinate, box, float64) (bool, error) {
	return false, nil
}
