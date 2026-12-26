// Command lz4forge compresses, decompresses, inspects and audits LZ4
// frame files (.lz4), implemented from scratch with no dependencies.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Subhanmalik138/go-lz4forge/internal/lz4"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "lz4forge:", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		usage(stderr)
		return fmt.Errorf("no command given")
	}
	switch args[0] {
	case "compress", "c":
		return cmdCompress(args[1:], stdin, stdout)
	case "decompress", "d":
		return cmdDecompress(args[1:], stdin, stdout)
	case "info":
		return cmdInfo(args[1:], stdin, stdout, false)
	case "check":
		return cmdInfo(args[1:], stdin, stdout, true)
	case "demo":
		return cmdDemo(stdout)
	case "help", "-h", "--help":
		usage(stdout)
		return nil
	default:
		usage(stderr)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `lz4forge — LZ4 block + frame codec, from scratch (zero dependencies)

Usage:
  lz4forge compress   [flags] [file]   compress to a .lz4 frame (stdout)
  lz4forge decompress [flags] [file]   decode a .lz4 frame (stdout)
  lz4forge info       [flags] [file]   frame/block structure + ratio
  lz4forge check      [flags] [file]   validate checksums/structure (CI)
  lz4forge demo                        compress + verify a sample in memory

Input is stdin when file is omitted or "-". Binary output goes to
stdout; redirect it to a file. Common flags: -o FILE, --json (info/check).
compress flags: --block-size 64K|256K|1M|4M, --block-checksum,
--no-content-checksum, --store-size.
`)
}

// readInput reads the single optional positional file, or stdin.
func readInput(fs *flag.FlagSet, stdin io.Reader) ([]byte, string, error) {
	if fs.NArg() > 1 {
		return nil, "", fmt.Errorf("expected at most one input file, got %d", fs.NArg())
	}
	if fs.NArg() == 0 || fs.Arg(0) == "-" {
		data, err := io.ReadAll(stdin)
		return data, "<stdin>", err
	}
	data, err := os.ReadFile(fs.Arg(0))
	return data, fs.Arg(0), err
}

func writeOutput(path string, data []byte, stdout io.Writer) error {
	if path == "" || path == "-" {
		_, err := stdout.Write(data)
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func cmdCompress(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("compress", flag.ContinueOnError)
	out := fs.String("o", "", "output file (default stdout)")
	blockSize := fs.String("block-size", "64K", "block maximum: 64K, 256K, 1M or 4M")
	blockChecksum := fs.Bool("block-checksum", false, "write a checksum after every block")
	noContentChecksum := fs.Bool("no-content-checksum", false, "omit the content checksum")
	storeSize := fs.Bool("store-size", false, "store the original size in the header")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var bm lz4.BlockMaxSize
	switch strings.ToUpper(*blockSize) {
	case "64K":
		bm = lz4.Block64KB
	case "256K":
		bm = lz4.Block256KB
	case "1M":
		bm = lz4.Block1MB
	case "4M":
		bm = lz4.Block4MB
	default:
		return fmt.Errorf("invalid --block-size %q (want 64K, 256K, 1M or 4M)", *blockSize)
	}
	data, _, err := readInput(fs, stdin)
	if err != nil {
		return err
	}
	encoded, err := lz4.CompressFrame(data, lz4.FrameOptions{
		BlockMax: bm, BlockChecksum: *blockChecksum,
		ContentChecksum: !*noContentChecksum, StoreContentSize: *storeSize,
	})
	if err != nil {
		return err
	}
	return writeOutput(*out, encoded, stdout)
}

func cmdDecompress(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("decompress", flag.ContinueOnError)
	out := fs.String("o", "", "output file (default stdout)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	data, _, err := readInput(fs, stdin)
	if err != nil {
		return err
	}
	decoded, err := lz4.DecompressFrame(data)
	if err != nil {
		return err
	}
	return writeOutput(*out, decoded, stdout)
}

type report struct {
	File     string          `json:"file"`
	OK       bool            `json:"ok"`
	Frames   []lz4.FrameInfo `json:"frames"`
	TotalIn  int             `json:"total_compressed_bytes"`
	TotalOut int             `json:"total_decoded_bytes"`
	Ratio    float64         `json:"ratio,omitempty"`
}

func cmdInfo(args []string, stdin io.Reader, stdout io.Writer, checkOnly bool) error {
	name := "info"
	if checkOnly {
		name = "check"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	data, label, err := readInput(fs, stdin)
	if err != nil {
		return err
	}
	infos, decoded, err := lz4.InspectFrames(data)
	if err != nil {
		return err // non-zero exit: this is the CI signal
	}
	rep := report{File: label, OK: true, Frames: infos, TotalIn: len(data), TotalOut: len(decoded)}
	if len(decoded) > 0 {
		rep.Ratio = float64(len(data)) / float64(len(decoded))
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	if checkOnly {
		fmt.Fprintf(stdout, "OK %s: %d frame(s), %d -> %d bytes, all checksums valid\n",
			label, len(infos), len(data), len(decoded))
		return nil
	}
	fmt.Fprintf(stdout, "%s: %d frame(s), %d compressed -> %d decoded bytes", label, len(infos), len(data), len(decoded))
	if rep.Ratio > 0 {
		fmt.Fprintf(stdout, " (ratio %.3f)", rep.Ratio)
	}
	fmt.Fprintln(stdout)
	for i, f := range infos {
		if f.Skippable {
			fmt.Fprintf(stdout, "  frame %d @%d: skippable, %d bytes\n", i, f.Offset, f.CompressedBytes)
			continue
		}
		fmt.Fprintf(stdout, "  frame %d @%d: block-max %d, block-checksum %v, content-checksum %v, %d block(s), %d -> %d bytes\n",
			i, f.Offset, f.BlockMaxBytes, f.BlockChecksum, f.ContentChecksum, len(f.Blocks), f.CompressedBytes, f.DecodedBytes)
		for j, b := range f.Blocks {
			kind := "compressed"
			if b.Uncompressed {
				kind = "stored"
			}
			fmt.Fprintf(stdout, "    block %d @%d: %s, %d stored -> %d decoded\n", j, b.Offset, kind, b.StoredBytes, b.DecodedBytes)
		}
	}
	return nil
}

func cmdDemo(stdout io.Writer) error {
	sample := []byte(strings.Repeat("The quick brown fox jumps over the lazy dog. ", 200))
	encoded, err := lz4.CompressFrame(sample, lz4.FrameOptions{
		BlockChecksum: true, ContentChecksum: true, StoreContentSize: true,
	})
	if err != nil {
		return err
	}
	decoded, err := lz4.DecompressFrame(encoded)
	if err != nil {
		return err
	}
	if string(decoded) != string(sample) {
		return fmt.Errorf("demo round-trip mismatch")
	}
	fmt.Fprintf(stdout, "demo: %d bytes -> %d byte .lz4 frame (ratio %.3f), round-trip verified\n",
		len(sample), len(encoded), float64(len(encoded))/float64(len(sample)))
	return nil
}
