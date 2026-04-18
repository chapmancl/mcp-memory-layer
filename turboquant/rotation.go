// Package turboquant implements the TurboQuant vector compression algorithm:
// Subsampled Randomized Hadamard Transform (SRHT) rotation followed by
// PolarQuant angle quantization and a QJL 1-bit residual debiasing step.
//
// The entire rotation matrix is deterministic from a single int64 seed, so
// stateless containers reconstruct the identical transform without storing
// any matrix bytes. Only the seed needs to be persisted (in memory.turboquant_config).
package turboquant

import "math"

// RandomDiagonal generates a ±1 diagonal scaling vector of length d seeded by s.
// This is the D matrix in the SRHT: x → D·x before the Walsh-Hadamard transform.
// Using a simple LCG so there are no external PRNG dependencies.
func RandomDiagonal(seed int64, d int) []float64 {
	diag := make([]float64, d)
	state := uint64(seed)
	for i := range diag {
		state = state*6364136223846793005 + 1442695040888963407
		// Use the high bit of the high word as the sign.
		if (state>>63)&1 == 0 {
			diag[i] = 1.0
		} else {
			diag[i] = -1.0
		}
	}
	return diag
}

// ApplyDiagonal multiplies x element-wise by diag in-place.
func ApplyDiagonal(x, diag []float64) {
	for i := range x {
		x[i] *= diag[i]
	}
}

// WHT performs an in-place Walsh-Hadamard Transform (sequency order) on x.
// x must have length that is a power of 2. The transform is its own inverse
// (up to a 1/n scale factor), making decode straightforward.
// This is the H matrix in SRHT: after WHT, each coordinate's distribution
// approaches uniform regardless of the input structure, making coordinate-wise
// quantization near-optimal.
func WHT(x []float64) {
	n := len(x)
	h := 1
	for h < n {
		for i := 0; i < n; i += h * 2 {
			for j := i; j < i+h; j++ {
				a := x[j]
				b := x[j+h]
				x[j] = a + b
				x[j+h] = a - b
			}
		}
		h *= 2
	}
}

// InvWHT is WHT followed by a 1/n scale — the exact inverse of WHT.
func InvWHT(x []float64) {
	WHT(x)
	n := float64(len(x))
	for i := range x {
		x[i] /= n
	}
}

// nextPow2 returns the smallest power of 2 >= n.
func nextPow2(n int) int {
	p := 1
	for p < n {
		p <<= 1
	}
	return p
}

// padToPow2 pads x with zeros to the next power-of-2 length if needed.
// Returns x unchanged if len(x) is already a power of 2.
func padToPow2(x []float64) []float64 {
	n := nextPow2(len(x))
	if n == len(x) {
		return x
	}
	padded := make([]float64, n)
	copy(padded, x)
	return padded
}

// ApplyRotation applies the full SRHT rotation D·H to x:
//  1. Multiply by diagonal d (element-wise).
//  2. Walsh-Hadamard Transform.
//  3. Scale by 1/√n so the output has the same expected norm.
//
// The rotation does not change in-place; it returns a new slice of length
// nextPow2(len(x)), which may be longer than the original.
func ApplyRotation(x, diag []float64) []float64 {
	padded := padToPow2(x)
	// Extend diag if we padded (extra entries are +1 by convention).
	d := diag
	if len(diag) < len(padded) {
		d = make([]float64, len(padded))
		copy(d, diag)
		for i := len(diag); i < len(padded); i++ {
			d[i] = 1.0
		}
	}
	ApplyDiagonal(padded, d)
	WHT(padded)
	scale := 1.0 / math.Sqrt(float64(len(padded)))
	for i := range padded {
		padded[i] *= scale
	}
	return padded
}

// InverseRotation undoes ApplyRotation. Given y = ApplyRotation(x, d):
//  1. Undo scale: multiply by √n.
//  2. Inverse WHT (= WHT / n).
//  3. Multiply by diag again (d is its own inverse since d[i] = ±1).
//
// Returns a slice of length len(y); caller truncates to original dims.
func InverseRotation(y, diag []float64) []float64 {
	n := len(y)
	out := make([]float64, n)
	copy(out, y)
	scale := math.Sqrt(float64(n))
	for i := range out {
		out[i] *= scale
	}
	InvWHT(out)
	d := diag
	if len(diag) < n {
		d = make([]float64, n)
		copy(d, diag)
		for i := len(diag); i < n; i++ {
			d[i] = 1.0
		}
	}
	ApplyDiagonal(out, d) // d[i] = ±1 so it is its own inverse
	return out
}
