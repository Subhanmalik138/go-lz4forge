// Package lz4 implements the LZ4 block format and the LZ4 frame format
// (.lz4) from scratch, with no dependencies beyond the standard library.
package lz4

import "math/bits"

// xxHash32 primes, from the xxHash specification.
const (
	prime32_1 = 2654435761
	prime32_2 = 2246822519
	prime32_3 = 3266489917
	prime32_4 = 668265263
	prime32_5 = 374761393
)

// XXHash32 computes the xxHash32 checksum of data with the given seed.
// The LZ4 frame format uses it (seed 0) for the header checksum, the
// optional per-block checksums and the optional content checksum.
func XXHash32(data []byte, seed uint32) uint32 {
	n := len(data)
	var h uint32
	i := 0
	if n >= 16 {
		v1 := seed + prime32_1 + prime32_2
		v2 := seed + prime32_2
		v3 := seed
		v4 := seed - prime32_1
		for ; i+16 <= n; i += 16 {
			v1 = round32(v1, le32(data[i:]))
			v2 = round32(v2, le32(data[i+4:]))
			v3 = round32(v3, le32(data[i+8:]))
			v4 = round32(v4, le32(data[i+12:]))
		}
		h = bits.RotateLeft32(v1, 1) + bits.RotateLeft32(v2, 7) +
			bits.RotateLeft32(v3, 12) + bits.RotateLeft32(v4, 18)
	} else {
		h = seed + prime32_5
	}
	h += uint32(n)
	for ; i+4 <= n; i += 4 {
		h += le32(data[i:]) * prime32_3
		h = bits.RotateLeft32(h, 17) * prime32_4
	}
	for ; i < n; i++ {
		h += uint32(data[i]) * prime32_5
		h = bits.RotateLeft32(h, 11) * prime32_1
	}
	// Avalanche.
	h ^= h >> 15
	h *= prime32_2
	h ^= h >> 13
	h *= prime32_3
	h ^= h >> 16
	return h
}

func round32(acc, lane uint32) uint32 {
	acc += lane * prime32_2
	acc = bits.RotateLeft32(acc, 13)
	acc *= prime32_1
	return acc
}

func le32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}
