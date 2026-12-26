package lz4

import (
	"bytes"
	"math/rand"
	"strings"
	"testing"
)

func TestXXHash32KnownVectors(t *testing.T) {
	// Reference vectors from the xxHash specification / test suite.
	cases := []struct {
		data string
		seed uint32
		want uint32
	}{
		{"", 0, 0x02CC5D05},
		{"a", 0, 0x550D7456},
		{"abc", 0, 0x32D153FF},
		{"Hello, world!", 0, 0x31B7405D},
	}
	for _, c := range cases {
		if got := XXHash32([]byte(c.data), c.seed); got != c.want {
			t.Errorf("XXHash32(%q, %d) = 0x%08X, want 0x%08X", c.data, c.seed, got, c.want)
		}
	}
	// Long input exercises the 4-lane path; value cross-checked against
	// the reference implementation.
	long := bytes.Repeat([]byte("0123456789abcdef"), 64)
	if got := XXHash32(long, 0); got != 0xFE768421 {
		t.Errorf("XXHash32(long) = 0x%08X, want 0xFE768421", got)
	}
}

func roundTripBlock(t *testing.T, data []byte) {
	t.Helper()
	enc := CompressBlock(data)
	dec, err := DecompressBlock(enc, 0)
	if err != nil {
		t.Fatalf("DecompressBlock(%d bytes): %v", len(data), err)
	}
	if !bytes.Equal(dec, data) {
		t.Fatalf("block round-trip mismatch for %d bytes", len(data))
	}
}

func TestBlockRoundTrips(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	random := make([]byte, 70000)
	rng.Read(random)
	// Semi-compressible: words drawn from a small vocabulary.
	var words bytes.Buffer
	vocab := []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta"}
	for words.Len() < 200000 {
		words.WriteString(vocab[rng.Intn(len(vocab))])
		words.WriteByte(' ')
	}
	cases := [][]byte{
		{},
		[]byte("x"),
		[]byte("hello hello hello"),
		bytes.Repeat([]byte("a"), 100000),          // overlapping matches
		bytes.Repeat([]byte("abcd"), 30000),        // period-4 pattern
		[]byte(strings.Repeat("The quick brown fox. ", 500)),
		random,       // incompressible
		words.Bytes(), // realistic text
	}
	for _, c := range cases {
		roundTripBlock(t, c)
	}
}

func TestBlockActuallyCompresses(t *testing.T) {
	data := []byte(strings.Repeat("compressible text with repeated phrases. ", 1000))
	enc := CompressBlock(data)
	if len(enc) > len(data)/4 {
		t.Errorf("compressed %d -> %d, expected at least 4x on repetitive text", len(data), len(enc))
	}
}

func TestBlockRejectsCorruption(t *testing.T) {
	cases := map[string][]byte{
		"empty input":            {},
		"truncated literals":     {0x50, 'a', 'b'},
		"truncated offset":       {0x10, 'a', 0x01},
		"zero offset":            {0x10, 'a', 0x00, 0x00, 0x00},
		"offset before start":    {0x10, 'a', 0x05, 0x00, 0x00},
		"truncated length ext":   {0xF0, 255},
		"match length ext trunc": {0x1F, 'a', 0x01, 0x00, 255},
	}
	for name, src := range cases {
		if _, err := DecompressBlock(src, 0); err == nil {
			t.Errorf("%s: expected error, got nil", name)
		}
	}
	// Output cap is enforced.
	if _, err := DecompressBlock(CompressBlock(bytes.Repeat([]byte("a"), 1000)), 100); err == nil {
		t.Error("expected output-cap error")
	}
}

func TestFrameRoundTrips(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	big := make([]byte, 300000) // spans several 64 KiB blocks
	for i := range big {
		big[i] = byte(rng.Intn(8))
	}
	datasets := [][]byte{{}, []byte("hi"), []byte(strings.Repeat("frame me ", 5000)), big}
	optionSets := []FrameOptions{
		{},
		{ContentChecksum: true},
		{BlockChecksum: true, ContentChecksum: true, StoreContentSize: true},
		{BlockMax: Block256KB, ContentChecksum: true},
		{BlockMax: Block4MB},
	}
	for _, data := range datasets {
		for _, opts := range optionSets {
			enc, err := CompressFrame(data, opts)
			if err != nil {
				t.Fatalf("CompressFrame: %v", err)
			}
			dec, err := DecompressFrame(enc)
			if err != nil {
				t.Fatalf("DecompressFrame(%d bytes, %+v): %v", len(data), opts, err)
			}
			if !bytes.Equal(dec, data) {
				t.Fatalf("frame round-trip mismatch (%d bytes, %+v)", len(data), opts)
			}
		}
	}
}

func TestFrameIncompressibleStored(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	data := make([]byte, 5000)
	rng.Read(data)
	enc, err := CompressFrame(data, FrameOptions{ContentChecksum: true})
	if err != nil {
		t.Fatal(err)
	}
	infos, dec, err := InspectFrames(enc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dec, data) {
		t.Fatal("mismatch")
	}
	if len(infos) != 1 || len(infos[0].Blocks) != 1 || !infos[0].Blocks[0].Uncompressed {
		t.Errorf("expected one stored block, got %+v", infos)
	}
}

func TestFrameConcatenatedAndSkippable(t *testing.T) {
	a, _ := CompressFrame([]byte("first "), FrameOptions{ContentChecksum: true})
	b, _ := CompressFrame([]byte("second"), FrameOptions{})
	skippable := []byte{0x50, 0x2A, 0x4D, 0x18, 3, 0, 0, 0, 'x', 'y', 'z'}
	stream := append(append(append([]byte{}, a...), skippable...), b...)
	dec, err := DecompressFrame(stream)
	if err != nil {
		t.Fatal(err)
	}
	if string(dec) != "first second" {
		t.Errorf("got %q", dec)
	}
	infos, _, err := InspectFrames(stream)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 3 || !infos[1].Skippable {
		t.Errorf("expected 3 frames with middle skippable, got %+v", infos)
	}
}

func TestFrameRejectsCorruption(t *testing.T) {
	good, _ := CompressFrame([]byte(strings.Repeat("checksum me ", 100)),
		FrameOptions{BlockChecksum: true, ContentChecksum: true, StoreContentSize: true})

	flip := func(at int) []byte {
		c := append([]byte{}, good...)
		c[at] ^= 0xFF
		return c
	}
	cases := map[string][]byte{
		"empty":              {},
		"bad magic":          flip(0),
		"bad header check":   flip(15), // FLG,BD,8-byte size -> HC at 4+2+8=14... see below
		"truncated":          good[:len(good)-3],
		"trailing garbage":   append(append([]byte{}, good...), 0x01, 0x02),
		"corrupt payload":    flip(30),
		"corrupt content ck": flip(len(good) - 1),
	}
	// Fix the header-checksum case to flip the actual HC byte.
	cases["bad header check"] = flip(14)
	for name, src := range cases {
		if _, err := DecompressFrame(src); err == nil {
			t.Errorf("%s: expected error, got nil", name)
		}
	}
}

func TestFrameRejectsOversizeBlockClaim(t *testing.T) {
	// Header for 64 KiB blocks, then a block claiming 1 MiB.
	enc, _ := CompressFrame([]byte("x"), FrameOptions{})
	// Header is magic(4)+FLG+BD+HC = 7 bytes; forge the block size.
	forged := append([]byte{}, enc[:7]...)
	forged = append(forged, 0x00, 0x00, 0x10, 0x00) // 1 MiB, compressed flag clear
	if _, err := DecompressFrame(forged); err == nil {
		t.Error("expected oversize-block error")
	}
}

func TestInspectReportsStructure(t *testing.T) {
	data := []byte(strings.Repeat("inspect ", 20000)) // 160000 bytes -> 3 blocks
	enc, _ := CompressFrame(data, FrameOptions{BlockChecksum: true, ContentChecksum: true, StoreContentSize: true})
	infos, dec, err := InspectFrames(enc)
	if err != nil {
		t.Fatal(err)
	}
	if len(dec) != len(data) || len(infos) != 1 {
		t.Fatalf("infos=%+v decoded=%d", infos, len(dec))
	}
	f := infos[0]
	if f.BlockMaxBytes != 65536 || !f.BlockChecksum || !f.ContentChecksum {
		t.Errorf("header fields wrong: %+v", f)
	}
	if f.ContentSize == nil || *f.ContentSize != uint64(len(data)) {
		t.Errorf("content size wrong: %+v", f.ContentSize)
	}
	if len(f.Blocks) != 3 {
		t.Errorf("expected 3 blocks, got %d", len(f.Blocks))
	}
}
