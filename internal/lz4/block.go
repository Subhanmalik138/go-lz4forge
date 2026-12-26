package lz4

import "fmt"

// MaxBlockInput is the largest input the block format can address: match
// offsets are 16 bits, so a block is capped at 64 KiB of history, and the
// reference implementation caps a single block at 2,113,929,216 bytes.
// Frame blocks are far smaller (64 KiB - 4 MiB); this cap only guards the
// raw block API against absurd allocations.
const MaxBlockInput = 0x7E000000

const (
	minMatch     = 4
	hashBits     = 14
	hashSize     = 1 << hashBits
	hashShift    = 32 - hashBits
	lastLiterals = 5  // encoder always ends with at least this many literals
	mfLimit      = 12 // matches may not start in the last 12 bytes
)

// CompressBlock compresses src as a single raw LZ4 block. The output is
// never larger than MaxCompressedBlock(len(src)). Incompressible input
// still round-trips; callers that care (the frame writer) store such
// blocks uncompressed instead.
func CompressBlock(src []byte) []byte {
	if len(src) == 0 {
		return []byte{0}
	}
	dst := make([]byte, 0, MaxCompressedBlock(len(src)))
	if len(src) < mfLimit+1 {
		return appendLiteralsOnly(dst, src)
	}

	table := make([]int32, hashSize)
	for i := range table {
		table[i] = -1
	}
	anchor := 0 // start of the pending literal run
	pos := 0
	searchLimit := len(src) - mfLimit
	step := 1
	nextSearch := pos

	for pos <= searchLimit {
		// Acceleration: after many misses, skip ahead faster. This is
		// the classic LZ4 "skip strength" trick; it trades a little
		// ratio on incompressible data for a lot of speed.
		if pos < nextSearch {
			pos = nextSearch
			if pos > searchLimit {
				break
			}
		}
		h := hash4(src[pos:])
		ref := table[h]
		table[h] = int32(pos)
		if ref < 0 || pos-int(ref) > 0xFFFF || le32(src[ref:]) != le32(src[pos:]) {
			nextSearch = pos + step
			step++
			pos++
			continue
		}
		step = 1

		// Extend the match backwards over the pending literals when
		// possible; this often recovers a few bytes the hash probe
		// stepped over.
		start, refPos := pos, int(ref)
		for start > anchor && refPos > 0 && src[start-1] == src[refPos-1] {
			start--
			refPos--
		}

		matchLen := minMatch
		maxMatch := len(src) - lastLiterals - start
		for matchLen < maxMatch && src[refPos+matchLen] == src[start+matchLen] {
			matchLen++
		}

		dst = appendSequence(dst, src[anchor:start], start-refPos, matchLen)
		pos = start + matchLen
		anchor = pos
		nextSearch = pos
		// Seed the table near the end of the match so the next probe
		// can chain onto it, as the reference encoder does.
		if pos-2 <= searchLimit && pos-2 >= 0 {
			table[hash4(src[pos-2:])] = int32(pos - 2)
		}
	}
	return appendLiteralsOnly(dst, src[anchor:])
}

// MaxCompressedBlock returns an upper bound on CompressBlock output size.
func MaxCompressedBlock(n int) int {
	if n == 0 {
		return 1
	}
	return n + n/255 + 16
}

func hash4(b []byte) uint32 {
	return (le32(b) * 2654435761) >> hashShift
}

// appendSequence writes one sequence: token, literal-length extension,
// literals, 2-byte little-endian offset, match-length extension.
func appendSequence(dst, literals []byte, offset, matchLen int) []byte {
	ml := matchLen - minMatch
	token := byte(0)
	if len(literals) >= 15 {
		token |= 0xF0
	} else {
		token |= byte(len(literals)) << 4
	}
	if ml >= 15 {
		token |= 0x0F
	} else {
		token |= byte(ml)
	}
	dst = append(dst, token)
	if len(literals) >= 15 {
		dst = appendLengthExt(dst, len(literals)-15)
	}
	dst = append(dst, literals...)
	dst = append(dst, byte(offset), byte(offset>>8))
	if ml >= 15 {
		dst = appendLengthExt(dst, ml-15)
	}
	return dst
}

func appendLiteralsOnly(dst, literals []byte) []byte {
	if len(literals) >= 15 {
		dst = append(dst, 0xF0)
		dst = appendLengthExt(dst, len(literals)-15)
	} else {
		dst = append(dst, byte(len(literals))<<4)
	}
	return append(dst, literals...)
}

// appendLengthExt writes a length extension: 255 bytes for each full
// chunk, terminated by a byte below 255 (a trailing 0 when the remainder
// is an exact multiple of 255).
func appendLengthExt(dst []byte, n int) []byte {
	for n >= 255 {
		dst = append(dst, 255)
		n -= 255
	}
	return append(dst, byte(n))
}

// DecompressBlock decodes a raw LZ4 block. maxOutput caps the decoded
// size (the frame's block maximum); pass 0 for no cap beyond
// MaxBlockInput. Every structural violation is reported with the input
// offset that caused it, so corrupt data fails loudly instead of
// producing silently wrong output.
func DecompressBlock(src []byte, maxOutput int) ([]byte, error) {
	return decompressBlock(src, maxOutput, nil)
}

// decompressBlock decodes one block; history (the tail of previously
// decoded data, for linked-block frames) is matchable but not returned.
func decompressBlock(src []byte, maxOutput int, history []byte) ([]byte, error) {
	if maxOutput <= 0 {
		maxOutput = MaxBlockInput
	}
	histLen := len(history)
	dst := make([]byte, 0, histLen+min(len(src)*3, maxOutput))
	dst = append(dst, history...)
	i := 0
	for {
		if i >= len(src) {
			return nil, fmt.Errorf("lz4 block: truncated at offset %d: expected a sequence token", i)
		}
		token := src[i]
		i++

		litLen := int(token >> 4)
		if litLen == 15 {
			ext, err := readLengthExt(src, &i)
			if err != nil {
				return nil, err
			}
			litLen += ext
		}
		if litLen > len(src)-i {
			return nil, fmt.Errorf("lz4 block: literal run of %d bytes at offset %d overruns input (%d bytes left)", litLen, i, len(src)-i)
		}
		if litLen > maxOutput-(len(dst)-histLen) {
			return nil, fmt.Errorf("lz4 block: output exceeds %d byte cap at offset %d", maxOutput, i)
		}
		dst = append(dst, src[i:i+litLen]...)
		i += litLen

		if i == len(src) {
			// The final sequence is literals-only.
			return dst[histLen:], nil
		}
		if len(src)-i < 2 {
			return nil, fmt.Errorf("lz4 block: truncated match offset at offset %d", i)
		}
		offset := int(src[i]) | int(src[i+1])<<8
		i += 2
		if offset == 0 {
			return nil, fmt.Errorf("lz4 block: match offset 0 at offset %d is invalid", i-2)
		}
		if offset > len(dst) {
			return nil, fmt.Errorf("lz4 block: match offset %d at offset %d reaches before start of output (%d bytes decoded)", offset, i-2, len(dst)-histLen)
		}

		matchLen := int(token&0x0F) + minMatch
		if token&0x0F == 15 {
			ext, err := readLengthExt(src, &i)
			if err != nil {
				return nil, err
			}
			matchLen += ext
		}
		if matchLen > maxOutput-(len(dst)-histLen) {
			return nil, fmt.Errorf("lz4 block: output exceeds %d byte cap at offset %d", maxOutput, i)
		}
		// Byte-at-a-time copy: overlapping matches (offset < matchLen)
		// are legal and replicate a pattern.
		from := len(dst) - offset
		for j := 0; j < matchLen; j++ {
			dst = append(dst, dst[from+j])
		}
	}
}

func readLengthExt(src []byte, i *int) (int, error) {
	total := 0
	for {
		if *i >= len(src) {
			return 0, fmt.Errorf("lz4 block: truncated length extension at offset %d", *i)
		}
		b := src[*i]
		*i++
		total += int(b)
		if total > MaxBlockInput {
			return 0, fmt.Errorf("lz4 block: length extension exceeds maximum block size at offset %d", *i)
		}
		if b != 255 {
			return total, nil
		}
	}
}
