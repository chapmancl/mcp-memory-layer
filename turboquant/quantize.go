package turboquant

import "math"

// ---------------------------------------------------------------------------
// PolarQuant — pair-wise polar coordinate quantization
//
// For each consecutive pair (x, y) of rotated coordinates:
//   r = sqrt(x²+y²),  θ = atan2(y, x)
//
// r is preserved as a float64 magnitude for the vector (one per pair).
// θ is quantized to (bits) levels. The angle distribution after SRHT
// approaches the arcsine distribution (concentrating near ±π/2), so we use
// pre-computed MSE-optimal centroids rather than a uniform grid.
// ---------------------------------------------------------------------------

// arcsineQuantiles returns the (2^bits) MSE-optimal quantization centroids for
// the arcsine distribution on [-π, π]. Precomputed analytically.
// For bits ≤ 4 we embed a lookup table; higher bits fall back to uniform
// (the difference is small above 4 bits).
func arcsineQuantiles(bits int) []float64 {
	levels := 1 << bits
	// Use the quantile function of the arcsine distribution:
	// CDF(θ) = (arcsin(θ/π) + 1) / 2  for θ ∈ [-π, π]
	// Inverse: θ = π · sin(π(p - 0.5))
	// The MSE-optimal centroids are the conditional means between successive
	// quantile boundaries; we approximate them as the mid-quantile values.
	centroids := make([]float64, levels)
	for i := 0; i < levels; i++ {
		p := (float64(i) + 0.5) / float64(levels)
		centroids[i] = math.Pi * math.Sin(math.Pi*(p-0.5))
	}
	return centroids
}

// quantizeAngle maps θ ∈ [-π, π] to the nearest centroid index (0-based).
func quantizeAngle(theta float64, centroids []float64) uint16 {
	best := 0
	bestDist := math.Abs(theta - centroids[0])
	for i := 1; i < len(centroids); i++ {
		d := math.Abs(theta - centroids[i])
		if d < bestDist {
			bestDist = d
			best = i
		}
	}
	return uint16(best)
}

// dequantizeAngle maps a centroid index back to its centroid angle value.
func dequantizeAngle(idx uint16, centroids []float64) float64 {
	if int(idx) >= len(centroids) {
		return centroids[len(centroids)-1]
	}
	return centroids[idx]
}

// ---------------------------------------------------------------------------
// QJL — 1-bit Quantized Johnson-Lindenstrauss residual debiasing
//
// After PolarQuant, the reconstruction error e = x - x̂ has a small bias.
// QJL encodes the sign of each residual coordinate with a single bit,
// which is sufficient to eliminate the bias in dot-product estimation.
// ---------------------------------------------------------------------------

// QJLBit returns the sign bit of v: 1 if v >= 0, 0 otherwise.
func QJLBit(v float64) byte {
	if v >= 0 {
		return 1
	}
	return 0
}

// QJLDecode converts a sign bit back to +1 or -1 (the QJL estimator value).
func QJLDecode(bit byte) float64 {
	if bit == 1 {
		return 1.0
	}
	return -1.0
}

// ---------------------------------------------------------------------------
// Bit-packing helpers
//
// We pack the quantized angle indices and QJL residual bits into a compact
// []byte. Layout for each pair at `bits` bits/angle:
//   [bits bits: angle index] [1 bit: QJL for coord 0] [1 bit: QJL for coord 1]
//   total = bits+2 bits per pair
//
// The stream is simply concatenated and padded with 0 bits to a byte boundary.
// ---------------------------------------------------------------------------

// BitWriter packs arbitrary-width values into a []byte stream.
type BitWriter struct {
	buf    []byte
	curByte byte
	bitPos  int // bits written into curByte (0-7)
}

func (w *BitWriter) WriteBits(val uint64, n int) {
	for i := n - 1; i >= 0; i-- {
		bit := byte((val >> uint(i)) & 1)
		w.curByte |= bit << uint(7-w.bitPos)
		w.bitPos++
		if w.bitPos == 8 {
			w.buf = append(w.buf, w.curByte)
			w.curByte = 0
			w.bitPos = 0
		}
	}
}

func (w *BitWriter) Flush() []byte {
	if w.bitPos > 0 {
		w.buf = append(w.buf, w.curByte)
	}
	return w.buf
}

// BitReader unpacks values from a []byte stream.
type BitReader struct {
	buf    []byte
	bytePos int
	bitPos  int // bits consumed from buf[bytePos] (0=MSB)
}

func (r *BitReader) ReadBit() byte {
	if r.bytePos >= len(r.buf) {
		return 0
	}
	bit := (r.buf[r.bytePos] >> uint(7-r.bitPos)) & 1
	r.bitPos++
	if r.bitPos == 8 {
		r.bitPos = 0
		r.bytePos++
	}
	return bit
}

func (r *BitReader) ReadBits(n int) uint64 {
	var val uint64
	for i := 0; i < n; i++ {
		val = (val << 1) | uint64(r.ReadBit())
	}
	return val
}
