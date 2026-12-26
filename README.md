# LZ4Forge — LZ4 Block + Frame Codec CLI

A from-scratch implementation of the [LZ4 compression format](https://github.com/lz4/lz4/blob/dev/doc/lz4_Frame_format.md) in Go: the raw block codec, the `.lz4` frame format, and the xxHash32 checksum the frame format depends on. Zero dependencies — the standard library only, no `compress/*` shortcuts.

LZ4 is the compression you meet inside Kafka, Cassandra, systemd journals, ZFS and countless log pipelines, chosen when decompression speed matters more than squeezing out the last percent. This project implements it the way the spec describes it, so files it writes are readable by the reference `lz4` tool and vice versa (verified against the Python `lz4` bindings, which wrap the reference C library, in both directions — including linked-block frames).

## What it does

- **Block codec** — hash-table match finder (14-bit table, 4-byte sequences, skip-strength acceleration on incompressible data, backwards match extension), sequence encoding with literal/match length extensions, and a strict decoder that reports the exact input offset of every structural violation: zero offsets, offsets reaching before the output start, truncated length extensions, output-cap overruns.
- **Frame format** — magic, FLG/BD header with header checksum, 64 KiB–4 MiB block maxima, independent *and* linked blocks (linked matches can reach into the previous 64 KiB window), uncompressed-block storage when data doesn't shrink, per-block and content xxHash32 checksums, stored content size, skippable frames, and concatenated frames.
- **xxHash32** — implemented from the spec (4-lane path for inputs ≥ 16 bytes, avalanche finalizer), checked against reference test vectors.
- **CLI** — `compress`, `decompress`, `info`, `check` (CI-friendly exit codes), and `demo`, with stdin/stdout streaming and `--json` reports.

## Usage

```bash
go build -o lz4forge ./cmd/lz4forge

./lz4forge compress --block-checksum --store-size app.log > app.log.lz4
./lz4forge decompress app.log.lz4 > app.log
./lz4forge info app.log.lz4
./lz4forge check --json app.log.lz4   # exits non-zero on any corruption
cat app.log | ./lz4forge compress --block-size 256K | ./lz4forge decompress
./lz4forge demo
```

`info` prints the frame/block structure with offsets, stored vs decoded sizes and the overall ratio:

```
app.log.lz4: 1 frame(s), 5757 compressed -> 140000 decoded bytes (ratio 0.041)
  frame 0 @0: block-max 65536, block-checksum true, content-checksum true, 3 block(s), 5757 -> 140000 bytes
    block 0 @15: compressed, 312 stored -> 65536 decoded
```

## Design decisions

- **Strict decoding over forgiving decoding.** A compressor's decoder is a trust boundary: corrupt input must fail loudly with an offset, never produce silently wrong bytes or allocate unbounded memory. Block-size claims are checked against the frame's declared maximum before any allocation, and the output cap is enforced during match/literal copies.
- **Independent blocks when writing, both modes when reading.** Independent blocks allow parallel decoding and are what most writers emit; linked blocks (the reference tool's default) are fully supported on the read side via a 64 KiB history window.
- **Store, don't bloat.** A block that doesn't shrink is written with the uncompressed flag, so incompressible data grows by only the frame overhead instead of the block-format worst case.
- **Checksums verified, always.** Header, block and content checksums are all validated when present; `check` exists so a pipeline can assert integrity without decoding to disk.

## Project layout

```
cmd/lz4forge/     CLI (compress / decompress / info / check / demo)
internal/lz4/     block codec, frame codec, xxHash32, tests
examples/         sample input
```

## Tests

```bash
go test ./...
go vet ./...
```

Tests cover xxHash32 reference vectors, block round-trips (empty, overlapping matches, incompressible random data, vocabulary text), corruption rejection with offsets, frame round-trips across all option combinations and block sizes, concatenated + skippable frames, forged oversize block claims, and structure reporting.

## Tech stack

Go 1.23, standard library only.
