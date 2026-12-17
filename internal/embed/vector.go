// This file holds the vector helpers: cutting a vector to a shorter size, scaling
// it to length one, comparing two vectors and packing one for the database.
// The model card says a cut vector must be scaled again before it is used, or
// ranking quietly gets worse, so Shorten always does both.
package embed

import (
	"encoding/binary"
	"errors"
	"math"
)

// Shorten keeps the first dims values of v and scales the result to length one.
// A zero vector is returned unchanged rather than divided by zero.
func Shorten(v []float32, dims int) ([]float32, error) {
	if dims < 1 || dims > len(v) {
		return nil, errors.New("vector is shorter than the requested size")
	}
	out := make([]float32, dims)
	copy(out, v[:dims])
	var sum float64
	for _, x := range out {
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return nil, errors.New("vector holds a value that is not a number")
		}
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return out, nil
	}
	scale := float32(1 / math.Sqrt(sum))
	for i := range out {
		out[i] *= scale
	}
	return out, nil
}

// Dot is the similarity of two vectors of length one (their cosine). It needs
// vectors of the same size.
func Dot(a, b []float32) float32 {
	var sum float32
	for i := range a {
		sum += a[i] * b[i]
	}
	return sum
}

// Pack stores a vector as little-endian 32-bit floats.
func Pack(v []float32) []byte {
	out := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(out[4*i:], math.Float32bits(x))
	}
	return out
}

// Unpack is the reverse of Pack. It refuses a blob that is not a whole number
// of floats.
func Unpack(b []byte) ([]float32, error) {
	if len(b)%4 != 0 {
		return nil, errors.New("stored vector has a bad length")
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return out, nil
}
