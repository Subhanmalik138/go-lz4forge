package lz4

import (
	"encoding/binary"
	"fmt"
)

// FrameMagic is the LZ4 frame magic number, stored little-endian.
const FrameMagic = 0x184D2204

// Skippable frame magics run from 0x184D2A50 to 0x184D2A5F; decoders
// must skip their payloads without interpreting them.
const (
	skippableMagicLow  = 0x184D2A50
	skippableMagicHigh = 0x184D2A5F
)

// BlockMaxSize selects the frame's maximum block size (the BD field).
type BlockMaxSize int

const (
	Block64KB  BlockMaxSize = 4
	Block256KB BlockMaxSize = 5
	Block1MB   BlockMaxSize = 6
	Block4MB   BlockMaxSize = 7
)

// Bytes returns the block size cap in bytes.
func (b BlockMaxSize) Bytes() int {
	switch b {
	case Block64KB:
		return 64 << 10
	case Block256KB:
		return 256 << 10
	case Block1MB:
		return 1 << 20
	case Block4MB:
		return 4 << 20
	}
	return 0
}

// FrameOptions controls CompressFrame. The zero value is valid:
// 64 KiB independent blocks, content checksum on, no block checksums,
// no stored content size.
type FrameOptions struct {
	BlockMax         BlockMaxSize // 0 means Block64KB
	BlockChecksum    bool         // xxHash32 after every block
	ContentChecksum  bool         // xxHash32 of all decoded data at frame end
	StoreContentSize bool         // write the decoded size into the header
	// LinkedBlocks is accepted for API completeness but this encoder
	// always writes independent blocks (the common case, and the only
	// mode that allows parallel decoding); the FLG bit says so honestly.
}

// FrameInfo describes one parsed frame (or skippable frame) for the
// info/check commands.
type FrameInfo struct {
	Offset          int         `json:"offset"`
	Skippable       bool        `json:"skippable"`
	BlockMaxBytes   int         `json:"block_max_bytes,omitempty"`
	BlockChecksum   bool        `json:"block_checksum,omitempty"`
	ContentChecksum bool        `json:"content_checksum,omitempty"`
	ContentSize     *uint64     `json:"content_size,omitempty"`
	DictID          uint32      `json:"dict_id,omitempty"`
	Blocks          []BlockInfo `json:"blocks,omitempty"`
	CompressedBytes int         `json:"compressed_bytes"` // whole frame on the wire
	DecodedBytes    int         `json:"decoded_bytes"`
}

// BlockInfo describes one data block inside a frame.
type BlockInfo struct {
	Offset          int  `json:"offset"`
	StoredBytes     int  `json:"stored_bytes"` // payload bytes on the wire
	Uncompressed    bool `json:"uncompressed"`
	DecodedBytes    int  `json:"decoded_bytes"`
	ChecksumPresent bool `json:"checksum_present,omitempty"`
}

// CompressFrame encodes data as a single LZ4 frame. Blocks that do not
// shrink are stored uncompressed, per the frame specification.
func CompressFrame(data []byte, opts FrameOptions) ([]byte, error) {
	blockMax := opts.BlockMax
	if blockMax == 0 {
		blockMax = Block64KB
	}
	if blockMax.Bytes() == 0 {
		return nil, fmt.Errorf("lz4 frame: invalid block max size %d", int(blockMax))
	}

	flg := byte(0x40) // version 01
	flg |= 0x20       // block independence
	if opts.BlockChecksum {
		flg |= 0x10
	}
	if opts.StoreContentSize {
		flg |= 0x08
	}
	if opts.ContentChecksum {
		flg |= 0x04
	}
	bd := byte(blockMax) << 4

	header := []byte{flg, bd}
	if opts.StoreContentSize {
		var sz [8]byte
		binary.LittleEndian.PutUint64(sz[:], uint64(len(data)))
		header = append(header, sz[:]...)
	}
	hc := byte((XXHash32(header, 0) >> 8) & 0xFF)

	out := make([]byte, 0, len(data)+64)
	var magic [4]byte
	binary.LittleEndian.PutUint32(magic[:], FrameMagic)
	out = append(out, magic[:]...)
	out = append(out, header...)
	out = append(out, hc)

	chunk := blockMax.Bytes()
	for start := 0; start < len(data); start += chunk {
		end := min(start+chunk, len(data))
		part := data[start:end]
		compressed := CompressBlock(part)
		var sizeField [4]byte
		if len(compressed) >= len(part) {
			binary.LittleEndian.PutUint32(sizeField[:], uint32(len(part))|0x80000000)
			out = append(out, sizeField[:]...)
			out = append(out, part...)
			if opts.BlockChecksum {
				out = appendChecksum(out, part)
			}
		} else {
			binary.LittleEndian.PutUint32(sizeField[:], uint32(len(compressed)))
			out = append(out, sizeField[:]...)
			out = append(out, compressed...)
			if opts.BlockChecksum {
				out = appendChecksum(out, compressed)
			}
		}
	}
	out = append(out, 0, 0, 0, 0) // EndMark
	if opts.ContentChecksum {
		out = appendChecksum(out, data)
	}
	return out, nil
}

func appendChecksum(out, data []byte) []byte {
	var c [4]byte
	binary.LittleEndian.PutUint32(c[:], XXHash32(data, 0))
	return append(out, c[:]...)
}

// DecompressFrame decodes a stream of one or more concatenated frames,
// skipping skippable frames. It verifies the header checksum, every
// block checksum present, the content checksum, and the stored content
// size when the header carries one. Trailing garbage is an error.
func DecompressFrame(src []byte) ([]byte, error) {
	decoded, _, err := parseFrames(src, true)
	return decoded, err
}

// InspectFrames parses frame structure and fully validates checksums
// and block payloads (by decoding), returning per-frame metadata.
func InspectFrames(src []byte) ([]FrameInfo, []byte, error) {
	decoded, infos, err := parseFrames(src, true)
	return infos, decoded, err
}

func parseFrames(src []byte, decode bool) ([]byte, []FrameInfo, error) {
	if len(src) == 0 {
		return nil, nil, fmt.Errorf("lz4 frame: empty input, expected frame magic")
	}
	var out []byte
	var infos []FrameInfo
	pos := 0
	for pos < len(src) {
		frameStart := pos
		if len(src)-pos < 4 {
			return nil, nil, fmt.Errorf("lz4 frame: truncated magic at offset %d (%d bytes left)", pos, len(src)-pos)
		}
		magic := binary.LittleEndian.Uint32(src[pos:])
		pos += 4

		if magic >= skippableMagicLow && magic <= skippableMagicHigh {
			if len(src)-pos < 4 {
				return nil, nil, fmt.Errorf("lz4 frame: truncated skippable frame size at offset %d", pos)
			}
			size := int64(binary.LittleEndian.Uint32(src[pos:]))
			pos += 4
			if size > int64(len(src)-pos) {
				return nil, nil, fmt.Errorf("lz4 frame: skippable frame at offset %d claims %d bytes, only %d left", frameStart, size, len(src)-pos)
			}
			pos += int(size)
			infos = append(infos, FrameInfo{
				Offset: frameStart, Skippable: true,
				CompressedBytes: pos - frameStart,
			})
			continue
		}
		if magic != FrameMagic {
			return nil, nil, fmt.Errorf("lz4 frame: bad magic 0x%08X at offset %d (expected 0x%08X or a skippable magic)", magic, frameStart, FrameMagic)
		}

		info, frameDecoded, next, err := parseOneFrame(src, frameStart, pos)
		if err != nil {
			return nil, nil, err
		}
		pos = next
		if decode {
			out = append(out, frameDecoded...)
		}
		infos = append(infos, info)
	}
	if out == nil {
		out = []byte{}
	}
	return out, infos, nil
}

func parseOneFrame(src []byte, frameStart, pos int) (FrameInfo, []byte, int, error) {
	info := FrameInfo{Offset: frameStart}
	if len(src)-pos < 2 {
		return info, nil, 0, fmt.Errorf("lz4 frame: truncated header at offset %d", pos)
	}
	headerStart := pos
	flg, bd := src[pos], src[pos+1]
	pos += 2

	if version := flg >> 6; version != 1 {
		return info, nil, 0, fmt.Errorf("lz4 frame: unsupported version %d at offset %d (only version 1 exists)", version, headerStart)
	}
	if flg&0x02 != 0 {
		return info, nil, 0, fmt.Errorf("lz4 frame: reserved FLG bit set at offset %d", headerStart)
	}
	blockIndep := flg&0x20 != 0
	info.BlockChecksum = flg&0x10 != 0
	hasContentSize := flg&0x08 != 0
	info.ContentChecksum = flg&0x04 != 0
	hasDictID := flg&0x01 != 0

	if bd&0x8F != 0 {
		return info, nil, 0, fmt.Errorf("lz4 frame: reserved BD bits set at offset %d", headerStart+1)
	}
	blockMax := BlockMaxSize(bd >> 4)
	if blockMax.Bytes() == 0 {
		return info, nil, 0, fmt.Errorf("lz4 frame: invalid block max size code %d at offset %d", int(blockMax), headerStart+1)
	}
	info.BlockMaxBytes = blockMax.Bytes()

	if hasContentSize {
		if len(src)-pos < 8 {
			return info, nil, 0, fmt.Errorf("lz4 frame: truncated content size at offset %d", pos)
		}
		size := binary.LittleEndian.Uint64(src[pos:])
		info.ContentSize = &size
		pos += 8
	}
	if hasDictID {
		if len(src)-pos < 4 {
			return info, nil, 0, fmt.Errorf("lz4 frame: truncated dictionary ID at offset %d", pos)
		}
		info.DictID = binary.LittleEndian.Uint32(src[pos:])
		pos += 4
		if info.DictID != 0 {
			return info, nil, 0, fmt.Errorf("lz4 frame: frame at offset %d needs dictionary %d, which this tool does not load", frameStart, info.DictID)
		}
	}
	if len(src)-pos < 1 {
		return info, nil, 0, fmt.Errorf("lz4 frame: truncated header checksum at offset %d", pos)
	}
	wantHC := byte((XXHash32(src[headerStart:pos], 0) >> 8) & 0xFF)
	if src[pos] != wantHC {
		return info, nil, 0, fmt.Errorf("lz4 frame: header checksum mismatch at offset %d (got 0x%02X, computed 0x%02X)", pos, src[pos], wantHC)
	}
	pos++

	var decoded []byte
	for {
		if len(src)-pos < 4 {
			return info, nil, 0, fmt.Errorf("lz4 frame: truncated block size at offset %d", pos)
		}
		blockOffset := pos
		sizeField := binary.LittleEndian.Uint32(src[pos:])
		pos += 4
		if sizeField == 0 {
			break // EndMark
		}
		uncompressed := sizeField&0x80000000 != 0
		size := int(sizeField & 0x7FFFFFFF)
		if size > blockMax.Bytes() {
			return info, nil, 0, fmt.Errorf("lz4 frame: block at offset %d is %d bytes, over the %d byte block maximum", blockOffset, size, blockMax.Bytes())
		}
		if size > len(src)-pos {
			return info, nil, 0, fmt.Errorf("lz4 frame: block at offset %d claims %d bytes, only %d left", blockOffset, size, len(src)-pos)
		}
		payload := src[pos : pos+size]
		pos += size

		var blockDecoded []byte
		if uncompressed {
			blockDecoded = append(blockDecoded, payload...)
		} else {
			var history []byte
			if !blockIndep && len(decoded) > 0 {
				// Linked blocks may match into the previous 64 KiB
				// of decoded data (the offset window).
				history = decoded[max(0, len(decoded)-65536):]
			}
			d, err := decompressBlock(payload, blockMax.Bytes(), history)
			if err != nil {
				return info, nil, 0, fmt.Errorf("lz4 frame: block at offset %d: %w", blockOffset, err)
			}
			blockDecoded = d
		}
		bi := BlockInfo{
			Offset: blockOffset, StoredBytes: size,
			Uncompressed: uncompressed, DecodedBytes: len(blockDecoded),
			ChecksumPresent: info.BlockChecksum,
		}
		if info.BlockChecksum {
			if len(src)-pos < 4 {
				return info, nil, 0, fmt.Errorf("lz4 frame: truncated block checksum at offset %d", pos)
			}
			got := binary.LittleEndian.Uint32(src[pos:])
			want := XXHash32(payload, 0)
			if got != want {
				return info, nil, 0, fmt.Errorf("lz4 frame: block checksum mismatch for block at offset %d (got 0x%08X, computed 0x%08X)", blockOffset, got, want)
			}
			pos += 4
		}
		info.Blocks = append(info.Blocks, bi)
		decoded = append(decoded, blockDecoded...)
	}

	if info.ContentChecksum {
		if len(src)-pos < 4 {
			return info, nil, 0, fmt.Errorf("lz4 frame: truncated content checksum at offset %d", pos)
		}
		got := binary.LittleEndian.Uint32(src[pos:])
		want := XXHash32(decoded, 0)
		if got != want {
			return info, nil, 0, fmt.Errorf("lz4 frame: content checksum mismatch for frame at offset %d (got 0x%08X, computed 0x%08X)", frameStart, got, want)
		}
		pos += 4
	}
	if info.ContentSize != nil && *info.ContentSize != uint64(len(decoded)) {
		return info, nil, 0, fmt.Errorf("lz4 frame: content size mismatch for frame at offset %d (header says %d, decoded %d)", frameStart, *info.ContentSize, len(decoded))
	}
	info.DecodedBytes = len(decoded)
	info.CompressedBytes = pos - frameStart
	return info, decoded, pos, nil
}
