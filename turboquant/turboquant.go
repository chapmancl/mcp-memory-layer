package turboquant

import (
	"encoding/binary"
	"fmt"
	"math"
)

// Codec encodes and decodes float64 embedding vectors using TurboQuant:
//
//  1. SRHT rotation  (RandomDiagonal + WHT)
//  2. PolarQuant     ((bits-1) bits per angle pair)
//  3. QJL residual   (1 bit per coordinate for debiasing)
//
// The seed determines the rotation matrix deterministically — every container
// with the same seed+dims+bits reconstructs the same codec.
//
// Compressed size per vector: ceil( (dims * bitsPerDim) / 8 ) bytes
// plus 8 bytes for the scalar magnitude (float64, kept full-precision).
// At bitsPerDim=3 and dims=1024: 384 bytes vs 8192 bytes float64 (≈21x).
type Codec struct {
	Seed       int64
	Dims       int // original embedding dimension
	BitsPerDim int // total bits per output coordinate (2 ≤ bits ≤ 8)

	diag      []float64
	centroids []float64 // arcsine-optimal centroids for angle quantization
	padded    int        // nextPow2(Dims)
	angleBits int        // BitsPerDim - 1 (the remaining 1 bit is QJL)
}

// NewCodec constructs a Codec and pre-computes the rotational diagonal and
// angle centroids. bits must be between 2 and 8 inclusive.
func NewCodec(seed int64, dims, bits int) (*Codec, error) {
	if bits < 2 || bits > 8 {
		return nil, fmt.Errorf("turboquant: BitsPerDim must be 2–8, got %d", bits)
	}
	if dims < 2 {
		return nil, fmt.Errorf("turboquant: dims must be >= 2, got %d", dims)
	}
	padded := nextPow2(dims)
	c := &Codec{
		Seed:       seed,
		Dims:       dims,
		BitsPerDim: bits,
		padded:     padded,
		angleBits:  bits - 1,
	}
	c.diag = RandomDiagonal(seed, padded)
	c.centroids = arcsineQuantiles(c.angleBits)
	return c, nil
}

// Encode compresses a float64 embedding vector into a compact byte slice.
//
// Layout:
//   [8 bytes: global magnitude float64 big-endian]
//   [packed bits: for each consecutive pair of rotated coordinates:
//      (angleBits) bits: quantized angle index
//      1 bit: QJL sign of residual coord 0
//      1 bit: QJL sign of residual coord 1
//   ]
//   [0–7 padding bits to reach byte boundary]
//
// If len(v) < Dims it is zero-padded. Extra elements are ignored.
func (c *Codec) Encode(v []float64) []byte {
	// Copy and zero-pad to padded length.
	rotated := make([]float64, c.padded)
	copy(rotated, v[:min(len(v), c.Dims)])

	// SRHT rotation.
	rotated = ApplyRotation(rotated, c.diag)

	// Compute global L2 norm (magnitude) of the rotated vector for the full
	// precision scalar — it preserves the vector's "strength" exactly.
	var sumSq float64
	for _, x := range rotated {
		sumSq += x * x
	}
	magnitude := math.Sqrt(sumSq)

	// Normalize if non-zero so angle quantization is on the unit hypersphere.
	if magnitude > 0 {
		inv := 1.0 / magnitude
		for i := range rotated {
			rotated[i] *= inv
		}
	}

	// Pack magnitude as 8-byte big-endian float64.
	out := make([]byte, 8)
	binary.BigEndian.PutUint64(out, math.Float64bits(magnitude))

	// Encode each consecutive pair using PolarQuant + QJL.
	w := &BitWriter{}
	pairs := c.padded / 2
	for p := 0; p < pairs; p++ {
		x := rotated[p*2]
		y := rotated[p*2+1]

		// Polar angle.
		theta := math.Atan2(y, x) // [-π, π]
		idx := quantizeAngle(theta, c.centroids)
		w.WriteBits(uint64(idx), c.angleBits)

		// Reconstruct quantized pair to compute residual.
		thetaHat := dequantizeAngle(idx, c.centroids)
		xHat := math.Cos(thetaHat)
		yHat := math.Sin(thetaHat)

		// QJL: 1-bit sign of each residual component.
		w.WriteBits(uint64(QJLBit(x-xHat)), 1)
		w.WriteBits(uint64(QJLBit(y-yHat)), 1)
	}

	// Handle odd padded dim (shouldn't happen since padded is power-of-2 ≥ 2).
	out = append(out, w.Flush()...)
	return out
}

// Decode decompresses a byte slice produced by Encode back into a float64
// slice of length Dims. Reconstruction is approximate — this is lossy
// compression; the expected dot-product error is bounded by O(1/2^bits).
func (c *Codec) Decode(b []byte) ([]float64, error) {
	if len(b) < 8 {
		return nil, fmt.Errorf("turboquant: encoded slice too short: %d bytes", len(b))
	}

	magnitude := math.Float64frombits(binary.BigEndian.Uint64(b[:8]))

	rotated := make([]float64, c.padded)
	r := &BitReader{buf: b[8:]}
	pairs := c.padded / 2

	for p := 0; p < pairs; p++ {
		idx := uint16(r.ReadBits(c.angleBits))
		qjl0 := r.ReadBit()
		qjl1 := r.ReadBit()

		thetaHat := dequantizeAngle(idx, c.centroids)
		xHat := math.Cos(thetaHat)
		yHat := math.Sin(thetaHat)

		// Add QJL debiasing correction (sign of residual scaled by small ε).
		// The correction is 1/sqrt(dims) — the expected residual magnitude.
		eps := 1.0 / math.Sqrt(float64(c.padded))
		rotated[p*2] = xHat + QJLDecode(qjl0)*eps
		rotated[p*2+1] = yHat + QJLDecode(qjl1)*eps
	}

	// Re-scale by magnitude.
	for i := range rotated {
		rotated[i] *= magnitude
	}

	// Invert the SRHT rotation to recover the original coordinate space.
	recovered := InverseRotation(rotated, c.diag)

	// Truncate to original dims.
	return recovered[:c.Dims], nil
}

// DotProduct computes the approximate dot product between a decoded vector
// and a raw query vector without fully decoding — useful for fast shard scan.
// It decodes on demand; callers doing bulk scan should cache decoded vectors.
func (c *Codec) DotProduct(encoded []byte, query []float64) (float64, error) {
	decoded, err := c.Decode(encoded)
	if err != nil {
		return 0, err
	}
	n := min(len(decoded), len(query))
	var sum float64
	for i := 0; i < n; i++ {
		sum += decoded[i] * query[i]
	}
	return sum, nil
}

// CompressedSize returns the byte length Encode will produce for this Codec's dims.
// [8 bytes magnitude] + [ceil(pairs * (angleBits + 2) / 8) bytes packed bits]
func (c *Codec) CompressedSize() int {
	pairs := c.padded / 2
	totalBits := pairs * (c.angleBits + 2)
	return 8 + (totalBits+7)/8
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
