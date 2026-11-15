// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/woozymasta/bcn"
)

// maxReadRequestReader exposes a non-seekable reader with a per-call read limit.
type maxReadRequestReader struct {
	r   *bytes.Reader // source bytes
	max int           // maximum number of bytes requested in a single Read call
}

// boundsCountingImage records access to image geometry during option validation.
type boundsCountingImage struct {
	image.Image     // supplies the pixels if the encoder reaches image processing
	boundsCalls int // number of geometry requests
}

// Bounds records an access and forwards it to the underlying image.
func (img *boundsCountingImage) Bounds() image.Rectangle {
	img.boundsCalls++

	return img.Image.Bounds()
}

// Read rejects oversized requests before consuming any bytes.
func (r *maxReadRequestReader) Read(p []byte) (int, error) {
	if len(p) > r.max {
		return 0, errors.New("read request exceeds maximum")
	}

	return r.r.Read(p)
}

// TestCompressRoundTrip checks byte-for-byte recovery across COPY and LZ4 compression modes.
func TestCompressRoundTrip(t *testing.T) {
	data := make([]byte, 128*1024)
	for i := range data {
		data[i] = byte((i / 1024) & 0xff)
	}

	for _, compressionOpts := range []CompressionOptions{
		{Mode: CompressionNone},
		{Mode: CompressionLZ4},
		{Mode: CompressionLZ4HC},
		{Mode: CompressionLZ4HC, HCLevel: 9},
	} {
		t.Run(compressionOpts.Mode.String(), func(t *testing.T) {
			compression, err := normalizeCompressionOptions(compressionOpts, true)
			if err != nil {
				t.Fatalf("normalizeCompressionOptions: %v", err)
			}

			var compressor blockCompressor

			block, _, err := compressor.compressBlock(nil, data, compression)
			if err != nil {
				t.Fatalf("compressBlockWithOptions: %v", err)
			}

			out, err := decompressBlock(nil, block, len(data), blockFramingPrefixless)
			if err != nil {
				t.Fatalf("decompressBlock: %v", err)
			}

			if !bytes.Equal(out, data) {
				t.Fatalf("round-trip mismatch")
			}
		})
	}
}

// TestDependentLZ4Fixture checks independent BGRA fixtures through each read entry point.
func TestDependentLZ4Fixture(t *testing.T) {
	t.Parallel()

	first, last := dependentLZ4FixtureChunks(t)
	chunks := bytes.Join([][]byte{first, last}, nil)
	wantPixels := []byte("CBADGFEHCBADGFE14325") // NRGBA for the fixture's BGRA bytes.

	for _, layout := range []struct {
		name  string
		table bool
	}{
		{name: "current", table: true},
		{name: "legacy-prefixless", table: false},
	} {
		t.Run(layout.name, func(t *testing.T) {
			t.Parallel()

			data := makeLZ4FixtureDDS(t, 5, chunks, layout.table)
			path := filepath.Join(t.TempDir(), "dependent.edds")

			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatalf("write fixture: %v", err)
			}

			for _, reader := range []struct {
				name   string
				decode func() (image.Image, error)
			}{
				{name: "file", decode: func() (image.Image, error) { return Read(path) }},
				{name: "seekable", decode: func() (image.Image, error) { return Decode(bytes.NewReader(data)) }},
				{name: "sequential", decode: func() (image.Image, error) { return Decode(bytes.NewBuffer(data)) }},
			} {
				t.Run(reader.name, func(t *testing.T) {
					t.Parallel()

					img, err := reader.decode()
					if err != nil {
						t.Fatalf("decode fixture: %v", err)
					}

					pixels, ok := img.(*image.NRGBA)
					if !ok {
						t.Fatalf("decoded image type = %T, want *image.NRGBA", img)
					}

					if pixels.Bounds() != image.Rect(0, 0, 5, 1) || !bytes.Equal(pixels.Pix, wantPixels) {
						t.Fatalf("decoded image = %v, %x, want 5x1, %x", pixels.Bounds(), pixels.Pix, wantPixels)
					}
				})
			}
		})
	}
}

// TestLZ4RollingDictionary checks that a maximum-distance match spans a short intervening chunk.
func TestLZ4RollingDictionary(t *testing.T) {
	t.Parallel()

	const (
		firstBytes = 64 * 1024
		literals   = "0123456789ABCDEF"
		tail       = "tail1"
		matchBytes = firstBytes - len(literals) - len(tail)
		extension  = matchBytes - 19
	)

	// Sixteen literals, a distance-one run, then five final literals.
	first := append([]byte{0xff, 1}, literals...)
	first = append(first, 1, 0)
	first = append(first, bytes.Repeat([]byte{0xff}, extension/255)...)
	first = append(first, byte(extension%255), 0x50)
	first = append(first, tail...)

	chunks := makeLZ4FixtureChunk(t, first, 0)
	chunks = append(chunks, makeLZ4FixtureChunk(t, []byte("\x80midpoint"), 0)...)
	// At offset 65535, the seven-byte match starts at byte 9 of the first chunk.
	last := []byte{0x03, 0xff, 0xff, 0x50, '1', '2', '3', '4', '5'}
	chunks = append(chunks, makeLZ4FixtureChunk(t, last, 0x80)...)

	want := append([]byte(literals), bytes.Repeat([]byte{'F'}, matchBytes)...)
	want = append(want, "tail1midpoint9ABCDEF12345"...)

	got, err := decompressBlock(nil, &Block{
		Magic: BlockMagicLZ4,
		Data:  chunks,
	}, len(want), blockFramingPrefixless)
	if err != nil {
		t.Fatalf("decode rolling dictionary fixture: %v", err)
	}

	if !bytes.Equal(got, want) {
		t.Fatalf("rolling dictionary output differs, got %d bytes, want %d", len(got), len(want))
	}
}

// TestLZ4DictionaryIsolation checks dictionary and COPY isolation across decoder reuse.
func TestLZ4DictionaryIsolation(t *testing.T) {
	t.Parallel()

	first, last := dependentLZ4FixtureChunks(t)
	complete := makeLZ4FixtureDDS(t, 5, bytes.Join([][]byte{first, last}, nil), true)
	detached := makeLZ4FixtureDDS(t, 3, last, true)

	dec := NewDecoder()
	if _, err := dec.Decode(bytes.NewReader(detached)); !errors.Is(err, ErrLZ4Decode) {
		t.Fatalf("decode without dictionary = %v, want %v", err, ErrLZ4Decode)
	}

	if _, err := dec.Decode(bytes.NewReader(complete)); err != nil {
		t.Fatalf("decode with dictionary: %v", err)
	}

	if _, err := dec.Decode(bytes.NewReader(detached)); !errors.Is(err, ErrLZ4Decode) {
		t.Fatalf("decode after a different block = %v, want %v", err, ErrLZ4Decode)
	}

	copyMip := makeReadFixture(t, newReadFixtureHeader(t), nil, readFixtureCOPY)

	img, err := dec.Decode(bytes.NewBuffer(copyMip))
	if err != nil {
		t.Fatalf("decode COPY after LZ4: %v", err)
	}

	want := color.NRGBA{R: 'C', G: 'B', B: 'A', A: 'D'}
	if got := img.At(0, 0); img.Bounds() != image.Rect(0, 0, 1, 1) || got != want {
		t.Fatalf("COPY image = %v, pixel %v; want 1x1, %v", img.Bounds(), got, want)
	}
}

// TestDependentLZ4FramingErrors checks chunk framing and size errors on a bounded independent fixture.
func TestDependentLZ4FramingErrors(t *testing.T) {
	t.Parallel()

	first, last := dependentLZ4FixtureChunks(t)
	chunks := bytes.Join([][]byte{first, last}, nil)

	missingFinal := bytes.Clone(chunks)
	missingFinal[len(first)+3] = 0
	earlyFinal := bytes.Clone(chunks)
	earlyFinal[3] = 0x80
	badFlags := bytes.Clone(chunks)
	badFlags[len(first)+3] |= 1

	noProgress := append(makeLZ4FixtureChunk(t, []byte{0}, 0), chunks...)
	invalidLast := makeLZ4FixtureChunk(t, []byte{0x10}, 0x80)
	impossibleSize := bytes.Join([][]byte{first, invalidLast}, nil)

	for _, tc := range []struct {
		name string
		data []byte
		size int
		want error
	}{
		{name: "missing-final", data: missingFinal, size: 20, want: ErrChunkStreamTruncated},
		{name: "early-final", data: earlyFinal, size: 20, want: ErrDecodedSizeMismatch},
		{name: "unknown-flags", data: badFlags, size: 20, want: ErrUnknownLZ4Flags},
		{name: "empty-chunk-output", data: noProgress, size: 20, want: ErrDecodedSizeMismatch},
		{name: "partial-header", data: chunks[:len(first)+3], size: 20, want: ErrChunkStreamTruncated},
		{name: "truncated-payload", data: chunks[:len(chunks)-1], size: 20, want: ErrInvalidChunkSize},
		{name: "trailing-data", data: append(bytes.Clone(chunks), 0), size: 20, want: ErrBlockLengthMismatch},
		{name: "wrong-output-size", data: chunks, size: 21, want: ErrDecodedSizeMismatch},
		{name: "impossible-output-size", data: impossibleSize, size: ChunkSize + 1, want: ErrDecodedSizeMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := decompressBlock(nil, &Block{Magic: BlockMagicLZ4, Data: tc.data}, tc.size, blockFramingPrefixless)
			if !errors.Is(err, tc.want) {
				t.Fatalf("decode fixture = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestCompressInvalidOptions checks rejection of unsupported modes and out-of-range compression settings.
func TestCompressInvalidOptions(t *testing.T) {
	t.Parallel()

	tests := []CompressionOptions{
		{Mode: CompressionMode(999)},
		{Mode: CompressionLZ4, HCLevel: 1},
		{Mode: CompressionLZ4HC, HCLevel: 10},
		{Mode: CompressionLZ4, MinRatio: -1},
		{Mode: CompressionLZ4, MinRatio: math.NaN()},
		{Mode: CompressionLZ4, MinRatio: math.Inf(1)},
		{Mode: CompressionNone, MinRatio: math.Inf(-1)},
		{Mode: CompressionLZ4, ChunkSize: ChunkSize + 1},
	}

	for _, compressionOpts := range tests {
		_, err := normalizeCompressionOptions(compressionOpts, true)
		if !errors.Is(err, ErrInvalidCompressionOptions) {
			t.Fatalf("expected ErrInvalidCompressionOptions for %+v, got %v", compressionOpts, err)
		}
	}
}

// TestCompressionRatioOptions checks that the default and finite positive thresholds are preserved.
func TestCompressionRatioOptions(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		ratio float64
		want  float64
	}{
		{ratio: 0, want: 1.0 / 0.85},
		{ratio: math.SmallestNonzeroFloat64, want: math.SmallestNonzeroFloat64},
		{ratio: 0.5, want: 0.5},
		{ratio: 1, want: 1},
		{ratio: math.MaxFloat64, want: math.MaxFloat64},
	} {
		options, err := normalizeCompressionOptions(CompressionOptions{
			Mode:     CompressionLZ4,
			MinRatio: tc.ratio,
		}, false)
		if err != nil {
			t.Fatalf("normalize ratio %g: %v", tc.ratio, err)
		}

		if options.minRatio != tc.want {
			t.Errorf("normalized ratio %g = %g, want %g", tc.ratio, options.minRatio, tc.want)
		}
	}

	t.Run("LZ4 stream size", func(t *testing.T) {
		t.Parallel()

		if got := compressedStreamCapacity(maxInt, 1, math.MaxFloat64); got != maxInt32-4 {
			t.Errorf("capacity at MaxInt = %d, want %d", got, maxInt32-4)
		}

		want := (maxInt32/ChunkSize + 1) * 5
		if got := compressedStreamCapacity(maxInt32, ChunkSize, math.MaxFloat64); got != want {
			t.Errorf("capacity at MaxInt32 = %d, want %d", got, want)
		}

		const dataLen, ratio = 2*ChunkSize + 17, 3.0

		var reference int

		for i := 0; i < dataLen; i += ChunkSize {
			reference += int(float64(min(ChunkSize, dataLen-i))/ratio) + 5
		}

		if got := compressedStreamCapacity(dataLen, ChunkSize, ratio); got != reference {
			t.Errorf("rounded capacity = %d, want %d", got, reference)
		}

		if err := validateCompressedChunk(maxInt32-9, 1); err != nil {
			t.Errorf("chunk at the signed size limit: %v", err)
		}

		if err := validateCompressedChunk(maxInt32-8, 1); !errors.Is(err, ErrCompressedDataTooLarge) {
			t.Errorf("chunk over the signed size limit: %v", err)
		}
	})
}

// TestInvalidWriteOptionsAreRejectedBeforeIO checks that invalid options leave input and output untouched.
func TestInvalidWriteOptionsAreRejectedBeforeIO(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		opts WriteOptions
		want error
	}{
		{
			name: "unknown-mode",
			opts: WriteOptions{Compression: CompressionOptions{Mode: CompressionMode(999)}},
			want: ErrInvalidCompressionOptions,
		},
		{
			name: "nan-ratio",
			opts: WriteOptions{Compression: CompressionOptions{Mode: CompressionLZ4, MinRatio: math.NaN()}},
			want: ErrInvalidCompressionOptions,
		},
		{
			name: "infinite-ratio",
			opts: WriteOptions{Compression: CompressionOptions{Mode: CompressionLZ4, MinRatio: math.Inf(1)}},
			want: ErrInvalidCompressionOptions,
		},
		{
			name: "invalid-hc-level",
			opts: WriteOptions{Compression: CompressionOptions{Mode: CompressionLZ4HC, HCLevel: 10}},
			want: ErrInvalidCompressionOptions,
		},
		{
			name: "oversized-chunk",
			opts: WriteOptions{Compression: CompressionOptions{Mode: CompressionLZ4, ChunkSize: ChunkSize + 1}},
			want: ErrInvalidCompressionOptions,
		},
		{
			name: "unknown-swizzle",
			opts: WriteOptions{SwizzleProfile: SwizzleProfile(255)},
			want: ErrInvalidSwizzleProfile,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			original := []byte("existing destination")
			path := filepath.Join(t.TempDir(), "output.edds")

			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatalf("create destination: %v", err)
			}

			img := &boundsCountingImage{Image: image.NewNRGBA(image.Rect(0, 0, 32, 16))}
			encoder := NewEncoder()

			var stream bytes.Buffer

			for _, api := range []struct {
				name  string
				write func() error
			}{
				{name: "file", write: func() error { return WriteWithOptions(img, path, &tc.opts) }},
				{name: "stream", write: func() error { return EncodeWithOptions(&stream, img, &tc.opts) }},
				{name: "reusable", write: func() error { return encoder.EncodeWithOptions(&stream, img, &tc.opts) }},
			} {
				img.boundsCalls = 0

				if err := api.write(); !errors.Is(err, tc.want) {
					t.Errorf("%s returned %v, want %v", api.name, err, tc.want)
				}

				if img.boundsCalls != 0 {
					t.Errorf("%s accessed image geometry %d times", api.name, img.boundsCalls)
				}
			}

			if stream.Len() != 0 {
				t.Errorf("invalid options wrote %d bytes to the stream", stream.Len())
			}

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read destination: %v", err)
			}

			if !bytes.Equal(data, original) {
				t.Error("invalid options replaced the existing destination")
			}
		})
	}
}

// TestWriteCompressionOptionCompatibility checks that public defaults and valid options keep their block modes.
func TestWriteCompressionOptionCompatibility(t *testing.T) {
	t.Parallel()

	img := image.NewNRGBA(image.Rect(0, 0, 32, 16))

	for _, tc := range []struct {
		name string
		opts *WriteOptions
		want string
	}{
		{
			name: "nil-options",
			want: BlockMagicLZ4,
		},
		{
			name: "zero-options",
			opts: &WriteOptions{},
			want: BlockMagicCOPY,
		},
		{
			name: "legacy-compress",
			opts: &WriteOptions{Compress: true},
			want: BlockMagicLZ4,
		},
		{
			name: "explicit-copy-overrides-legacy",
			opts: &WriteOptions{Compress: true, Compression: CompressionOptions{Mode: CompressionNone}},
			want: BlockMagicCOPY,
		},
		{
			name: "explicit-lz4-overrides-legacy",
			opts: &WriteOptions{Compression: CompressionOptions{Mode: CompressionLZ4, ChunkSize: ChunkSize}},
			want: BlockMagicLZ4,
		},
		{
			name: "minimum-chunk",
			opts: &WriteOptions{Compression: CompressionOptions{Mode: CompressionLZ4, ChunkSize: 1}},
			want: BlockMagicCOPY,
		},
		{
			name: "minimum-hc-level",
			opts: &WriteOptions{Compression: CompressionOptions{Mode: CompressionLZ4HC, HCLevel: 1, MinRatio: 0.5}},
			want: BlockMagicLZ4,
		},
		{
			name: "maximum-hc-level",
			opts: &WriteOptions{Compression: CompressionOptions{Mode: CompressionLZ4HC, HCLevel: 9, MinRatio: 1}},
			want: BlockMagicLZ4,
		},
		{
			name: "largest-finite-ratio",
			opts: &WriteOptions{Compression: CompressionOptions{Mode: CompressionLZ4, MinRatio: math.MaxFloat64}},
			want: BlockMagicCOPY,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stream bytes.Buffer

			if err := EncodeWithOptions(&stream, img, tc.opts); err != nil {
				t.Fatalf("encode: %v", err)
			}

			header, _, err := readEDDSHeaders(&stream)
			if err != nil {
				t.Fatalf("read encoded header: %v", err)
			}

			table, err := readBlockTableInto(nil, &stream, header.MipMapCount)
			if err != nil {
				t.Fatalf("read encoded block table: %v", err)
			}

			if len(table) == 0 || table[len(table)-1].Magic != tc.want {
				t.Fatalf("largest mip should use %q, got table %+v", tc.want, table)
			}
		})
	}
}

// TestWriteRead checks that reading a BGRA8 file with mipmaps recovers the full-resolution pixels.
func TestWriteRead(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))

	for y := range uint8(8) {
		for x := range uint8(8) {
			img.SetNRGBA(int(x), int(y), color.NRGBA{R: x * 30, G: y * 30, B: 100, A: 255})
		}
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "test.edds")

	if err := WriteWithMipmaps(img, path, 0); err != nil {
		t.Fatalf("WriteWithMipmaps: %v", err)
	}

	got, err := Read(path)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	gotImg, ok := got.(*image.NRGBA)
	if !ok {
		t.Fatalf("expected *image.NRGBA, got %T", got)
	}

	if gotImg.Bounds().Dx() != 8 || gotImg.Bounds().Dy() != 8 {
		t.Fatalf("unexpected size: %dx%d", gotImg.Bounds().Dx(), gotImg.Bounds().Dy())
	}

	if !bytes.Equal(gotImg.Pix, img.Pix) {
		// dump file for quick inspection when debugging
		_ = os.WriteFile(filepath.Join(dir, "got.raw"), gotImg.Pix, 0o600)
		_ = os.WriteFile(filepath.Join(dir, "want.raw"), img.Pix, 0o600)

		t.Fatalf("pixel mismatch")
	}
}

// TestStreamEncodeDecode checks pixel fidelity for a single BGRA8 mip stored in a COPY block.
func TestStreamEncodeDecode(t *testing.T) {
	t.Parallel()

	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))

	for y := range 8 {
		for x := range 8 {
			img.Set(x, y, color.NRGBA{
				R: uint8(x * 20),
				G: uint8(y * 20),
				B: 80,
				A: 255,
			})
		}
	}

	var buf bytes.Buffer

	if err := EncodeWithOptions(&buf, img, &WriteOptions{
		Format:     bcn.FormatBGRA8,
		MaxMipMaps: 1,
		Compression: CompressionOptions{
			Mode: CompressionNone,
		},
	}); err != nil {
		t.Fatalf("EncodeWithOptions: %v", err)
	}

	got, err := Decode(bytes.NewBuffer(buf.Bytes()))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}

	gotNRGBA, ok := got.(*image.NRGBA)
	if !ok {
		t.Fatalf("expected *image.NRGBA, got %T", got)
	}

	if !bytes.Equal(gotNRGBA.Pix, img.Pix) {
		t.Fatalf("stream round-trip pixel mismatch")
	}
}

// TestDecodeNonSeekableStream checks that decoding preserves pixels with reads capped at 64 KiB.
func TestDecodeNonSeekableStream(t *testing.T) {
	t.Parallel()

	img := benchImage(128, 128)

	var buf bytes.Buffer

	if err := EncodeWithOptions(&buf, img, &WriteOptions{
		Format:      bcn.FormatBGRA8,
		MaxMipMaps:  1,
		Compression: CompressionOptions{Mode: CompressionNone},
	}); err != nil {
		t.Fatalf("EncodeWithOptions: %v", err)
	}

	got, err := Decode(&maxReadRequestReader{r: bytes.NewReader(buf.Bytes()), max: 64 * 1024})
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}

	gotNRGBA, ok := got.(*image.NRGBA)
	if !ok {
		t.Fatalf("expected *image.NRGBA, got %T", got)
	}

	if !bytes.Equal(gotNRGBA.Pix, img.Pix) {
		t.Fatalf("non-seekable stream round-trip pixel mismatch")
	}
}

// TestCurrentBlockTableErrorsDoNotFallbackToLegacy checks that a corrupt current-format block
// yields a decompression error through both stream and file APIs.
func TestCurrentBlockTableErrorsDoNotFallbackToLegacy(t *testing.T) {
	t.Parallel()

	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))

	var buf bytes.Buffer

	if err := EncodeWithOptions(&buf, img, &WriteOptions{
		Format:      bcn.FormatBGRA8,
		MaxMipMaps:  1,
		Compression: CompressionOptions{Mode: CompressionNone},
	}); err != nil {
		t.Fatalf("EncodeWithOptions: %v", err)
	}

	data := buf.Bytes()
	blockSizeOffset := 4 + bcn.DDSHeaderSize + 4
	binary.LittleEndian.PutUint32(data[blockSizeOffset:blockSizeOffset+4], 0)

	assertCurrentBlockTableError := func(t *testing.T, err error) {
		t.Helper()

		if !errors.Is(err, ErrDecompressBlock) {
			t.Fatalf("error = %v, want ErrDecompressBlock", err)
		}

		if errors.Is(err, ErrParseSingleBlock) {
			t.Fatalf("error unexpectedly fell back to legacy parser: %v", err)
		}
	}

	_, err := Decode(bytes.NewReader(data))
	assertCurrentBlockTableError(t, err)

	path := filepath.Join(t.TempDir(), "corrupt.edds")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, err = Read(path)
	assertCurrentBlockTableError(t, err)

	t.Run("missing-lz4-size-prefix", func(t *testing.T) {
		t.Parallel()

		first, last := dependentLZ4FixtureChunks(t)
		chunks := bytes.Join([][]byte{first, last}, nil)
		data := makeLZ4FixtureDDS(t, 5, chunks, true)

		const bodyOffset = 4 + bcn.DDSHeaderSize + 8

		// Keep the table, but store the prefixless chunk stream as its body.
		binary.LittleEndian.PutUint32(data[bodyOffset-4:bodyOffset], lz4FixtureSize(t, len(chunks)))

		data = append(data[:bodyOffset], data[bodyOffset+4:]...)

		_, err := Decode(bytes.NewReader(data))
		assertCurrentBlockTableError(t, err)

		if !errors.Is(err, ErrDecodedSizeMismatch) {
			t.Fatalf("error = %v, want ErrDecodedSizeMismatch", err)
		}
	})
}

// TestWriteWithFormatAndOptions checks that the config reader recovers dimensions from a DXT5 file.
func TestWriteWithFormatAndOptions(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))

	for y := range 16 {
		for x := range 16 {
			img.Set(x, y, color.NRGBA{R: uint8(x * 10), G: uint8(y * 10), B: 100, A: 255})
		}
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "test_dxt5.edds")

	err := WriteWithOptions(img, path, &WriteOptions{
		Format:     bcn.FormatDXT5,
		MaxMipMaps: 1,
		Compress:   true,
		EncodeOptions: &bcn.EncodeOptions{
			QualityLevel: 8,
			Workers:      0,
		},
	})
	if err != nil {
		t.Fatalf("WriteWithOptions: %v", err)
	}

	cfg, err := ReadConfig(path)
	if err != nil {
		t.Fatalf("ReadConfig: %v", err)
	}

	if cfg.Width != 16 || cfg.Height != 16 {
		t.Fatalf("unexpected size: %dx%d", cfg.Width, cfg.Height)
	}
}

// TestWriteFromBlocksWithCompressionValidation checks errors for missing mips,
// unknown formats, and incorrectly sized payloads.
func TestWriteFromBlocksWithCompressionValidation(t *testing.T) {
	t.Parallel()

	validDXT1 := make([]byte, 8) // 4x4 DXT1 = 1 block = 8 bytes

	tests := []struct {
		name    string
		format  bcn.Format
		width   int
		height  int
		mips    [][]byte
		wantErr error
	}{
		{
			name:    "empty-mips",
			format:  bcn.FormatDXT1,
			width:   4,
			height:  4,
			mips:    nil,
			wantErr: ErrEmptyMipmaps,
		},
		{
			name:    "unknown-format",
			format:  bcn.FormatUnknown,
			width:   4,
			height:  4,
			mips:    [][]byte{validDXT1},
			wantErr: ErrInvalidFormat,
		},
		{
			name:    "mipmap-size-mismatch",
			format:  bcn.FormatDXT1,
			width:   4,
			height:  4,
			mips:    [][]byte{make([]byte, 7)},
			wantErr: ErrMipmapSizeMismatch,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "out.edds")
			err := WriteFromBlocksWithCompression(path, tc.format, tc.width, tc.height, tc.mips, true)

			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected error %v, got %v", tc.wantErr, err)
			}
		})
	}
}

// TestEncodeFromBlocksWithCompression checks pixel fidelity when wrapping a pre-encoded BGRA8 mip in a COPY block.
func TestEncodeFromBlocksWithCompression(t *testing.T) {
	t.Parallel()

	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))

	for y := range 8 {
		for x := range 8 {
			img.Set(x, y, color.NRGBA{
				R: uint8(x * 20),
				G: uint8(y * 20),
				B: 90,
				A: 255,
			})
		}
	}

	payload, _, _, err := bcn.EncodeImageWithOptions(img, bcn.FormatBGRA8, nil)
	if err != nil {
		t.Fatalf("EncodeImageWithOptions: %v", err)
	}

	enc := NewEncoder()
	if err := enc.Encode(io.Discard, img); err != nil {
		t.Fatalf("encode image: %v", err)
	}

	if enc.mips[0] != nil {
		t.Error("encoder retained the input image")
	}

	var buf bytes.Buffer

	if err := enc.EncodeFromBlocksWithCompression(&buf, bcn.FormatBGRA8, 8, 8, [][]byte{payload}, false); err != nil {
		t.Fatalf("EncodeFromBlocksWithCompression: %v", err)
	}

	for i, block := range enc.blocks[:cap(enc.blocks)] {
		if block != nil {
			t.Errorf("encoder retained block %d after writing a shorter chain", i)
		}
	}

	got, err := Decode(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}

	gotNRGBA, ok := got.(*image.NRGBA)
	if !ok {
		t.Fatalf("expected *image.NRGBA, got %T", got)
	}

	if !bytes.Equal(gotNRGBA.Pix, img.Pix) {
		t.Fatalf("stream blocks round-trip pixel mismatch")
	}
}

// TestDetectFormatTable checks DDS format detection from legacy masks, FourCCs, and DXGI codes.
func TestDetectFormatTable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		header *bcn.DDSHeader
		dx10   *bcn.DDSHeaderDX10
		want   bcn.Format
	}{
		{
			name: "fourcc-dxt1",
			header: &bcn.DDSHeader{
				PixelFormat: bcn.DDSPixelFormat{
					Flags:  bcn.DDSPFFourCC,
					FourCC: makeFourCC('D', 'X', 'T', '1'),
				},
			},
			want: bcn.FormatDXT1,
		},
		{
			name: "legacy-r8",
			header: &bcn.DDSHeader{
				PixelFormat: bcn.DDSPixelFormat{
					Flags:       bcn.DDSPFRGB,
					RGBBitCount: 8,
					RBitMask:    0x000000ff,
				},
			},
			want: bcn.FormatR8,
		},
		{
			name: "legacy-rg8",
			header: &bcn.DDSHeader{
				PixelFormat: bcn.DDSPixelFormat{
					Flags:       bcn.DDSPFLuminance | bcn.DDSPFAlphaPixels,
					RGBBitCount: 16,
					RBitMask:    0x000000ff,
					ABitMask:    0x0000ff00,
				},
			},
			want: bcn.FormatRG8,
		},
		{
			name: "legacy-a8",
			header: &bcn.DDSHeader{
				PixelFormat: bcn.DDSPixelFormat{
					Flags:       bcn.DDSPFAlpha,
					RGBBitCount: 8,
					ABitMask:    0x000000ff,
				},
			},
			want: bcn.FormatA8,
		},
		{
			name: "rgb-bgra8",
			header: &bcn.DDSHeader{
				PixelFormat: bcn.DDSPixelFormat{
					Flags:       bcn.DDSPFRGB | bcn.DDSPFAlphaPixels,
					RGBBitCount: 32,
					RBitMask:    0x00ff0000,
					GBitMask:    0x0000ff00,
					BBitMask:    0x000000ff,
					ABitMask:    0xff000000,
				},
			},
			want: bcn.FormatBGRA8,
		},
		{
			name: "dxgi-rgba4444",
			dx10: &bcn.DDSHeaderDX10{DXGIFormat: 115},
			want: bcn.FormatRGBA4444,
		},
		{
			name: "dxgi-dxt5",
			dx10: &bcn.DDSHeaderDX10{DXGIFormat: 77},
			want: bcn.FormatDXT5,
		},
		{
			name: "dxgi-bc7",
			dx10: &bcn.DDSHeaderDX10{DXGIFormat: 98},
			want: bcn.FormatBC7,
		},
		{
			name: "dxgi-bc4s",
			dx10: &bcn.DDSHeaderDX10{DXGIFormat: 81},
			want: bcn.FormatBC4S,
		},
		{
			name: "dxgi-bc5s",
			dx10: &bcn.DDSHeaderDX10{DXGIFormat: 84},
			want: bcn.FormatBC5S,
		},
		{
			name: "fourcc-bc4s",
			header: &bcn.DDSHeader{
				PixelFormat: bcn.DDSPixelFormat{
					Flags:  bcn.DDSPFFourCC,
					FourCC: makeFourCC('B', 'C', '4', 'S'),
				},
			},
			want: bcn.FormatBC4S,
		},
		{
			name: "fourcc-bc5s",
			header: &bcn.DDSHeader{
				PixelFormat: bcn.DDSPixelFormat{
					Flags:  bcn.DDSPFFourCC,
					FourCC: makeFourCC('B', 'C', '5', 'S'),
				},
			},
			want: bcn.FormatBC5S,
		},
		{
			name: "unknown",
			header: &bcn.DDSHeader{
				PixelFormat: bcn.DDSPixelFormat{
					Flags:  bcn.DDSPFFourCC,
					FourCC: makeFourCC('X', 'X', 'X', 'X'),
				},
			},
			want: bcn.FormatUnknown,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := detectFormat(tc.header, tc.dx10)
			if got != tc.want {
				t.Fatalf("detectFormat() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestExpectedDataLengthTable checks mip payload sizes for packed pixels and partial 4x4 blocks.
func TestExpectedDataLengthTable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		wantErr error
		format  bcn.Format
		w       int
		h       int
		want    int
	}{
		{name: "dxt1-4x4", format: bcn.FormatDXT1, w: 4, h: 4, want: 8},
		{name: "dxt1-5x7", format: bcn.FormatDXT1, w: 5, h: 7, want: 32},
		{name: "dxt5-4x4", format: bcn.FormatDXT5, w: 4, h: 4, want: 16},
		{name: "bc4s-5x7", format: bcn.FormatBC4S, w: 5, h: 7, want: 32},
		{name: "bc5s-5x7", format: bcn.FormatBC5S, w: 5, h: 7, want: 64},
		{name: "bc7-5x7", format: bcn.FormatBC7, w: 5, h: 7, want: 64},
		{name: "bgra8-1x1", format: bcn.FormatBGRA8, w: 1, h: 1, want: 4},
		{name: "bgra8-5x7", format: bcn.FormatBGRA8, w: 5, h: 7, want: 140},
		{name: "a8-5x7", format: bcn.FormatA8, w: 5, h: 7, want: 35},
		{name: "rg8-5x7", format: bcn.FormatRG8, w: 5, h: 7, want: 70},
		{name: "rgba4444-5x7", format: bcn.FormatRGBA4444, w: 5, h: 7, want: 70},
		{name: "unknown", format: bcn.FormatUnknown, w: 4, h: 4, wantErr: ErrInvalidFormat},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := expectedDataLengthChecked(tc.format, tc.w, tc.h)
			if got != tc.want || !errors.Is(err, tc.wantErr) {
				t.Fatalf(
					"expectedDataLengthChecked(%v,%d,%d) = %d, %v; want %d, %v",
					tc.format, tc.w, tc.h, got, err, tc.want, tc.wantErr,
				)
			}
		})
	}
}

// TestWorkbenchCorpus checks format detection, mip counts, and image config against Workbench fixtures.
func TestWorkbenchCorpus(t *testing.T) {
	tests := []struct {
		name   string
		file   string
		format bcn.Format
	}{
		{name: "default", file: "mip-grid-256.edds", format: bcn.FormatBGRA8},
		{name: "alpha", file: "mip-grid-256-Alpha.edds", format: bcn.FormatA8},
		{name: "dxt5", file: "mip-grid-256-DXTCompression.edds", format: bcn.FormatDXT5},
		{name: "bc7", file: "mip-grid-256-ColorHQCompression.edds", format: bcn.FormatBC7},
		{name: "r8", file: "mip-grid-256-Red.edds", format: bcn.FormatR8},
		{name: "bc4", file: "mip-grid-256-RedHQCompression.edds", format: bcn.FormatBC4},
		{name: "rg8", file: "mip-grid-256-RedGreen.edds", format: bcn.FormatRG8},
		{name: "bc5", file: "mip-grid-256-RedGreenHQCompression.edds", format: bcn.FormatBC5},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join("testdata", "corpus", tc.file)

			f, err := os.Open(path)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}

			header, dx10, err := readEDDSHeaders(f)
			_ = f.Close()

			if err != nil {
				t.Fatalf("readEDDSHeaders: %v", err)
			}

			if header.Width != 256 || header.Height != 256 || header.MipMapCount != 9 {
				t.Fatalf(
					"header = %dx%d, %d mips; want 256x256, 9 mips",
					header.Width, header.Height, header.MipMapCount,
				)
			}

			if got := detectFormat(header, dx10); got != tc.format {
				t.Fatalf("detectFormat() = %v, want %v", got, tc.format)
			}

			cfg, err := ReadConfig(path)
			if err != nil {
				t.Fatalf("ReadConfig: %v", err)
			}

			if cfg.Width != 256 || cfg.Height != 256 || cfg.ColorModel != color.NRGBAModel {
				t.Fatalf("config = %+v, want 256x256 NRGBA", cfg)
			}

			img, err := Read(path)
			if err != nil {
				t.Fatalf("Read: %v", err)
			}

			if got := img.Bounds(); got != image.Rect(0, 0, 256, 256) {
				t.Fatalf("bounds = %v, want 256x256", got)
			}
		})
	}
}

// TestWorkbenchLosslessPixels compares Workbench's BGRA8 and LZ4-wrapped A8 samples with the source PNG.
func TestWorkbenchLosslessPixels(t *testing.T) {
	t.Parallel()

	dir := filepath.Join("testdata", "corpus")
	source := loadPNGNRGBA(t, filepath.Join(dir, "mip-grid-256.png"))

	bgra, err := Read(filepath.Join(dir, "mip-grid-256.edds"))
	if err != nil {
		t.Fatalf("read BGRA8 fixture: %v", err)
	}

	alpha, err := Read(filepath.Join(dir, "mip-grid-256-Alpha.edds"))
	if err != nil {
		t.Fatalf("read A8 fixture: %v", err)
	}

	bounds := source.Bounds()
	if bgra.Bounds() != bounds || alpha.Bounds() != bounds {
		t.Fatalf("Workbench bounds = %v and %v, want %v", bgra.Bounds(), alpha.Bounds(), bounds)
	}

	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			want := source.NRGBAAt(x, y)
			if got := color.NRGBAModel.Convert(bgra.At(x, y)); got != want {
				t.Fatalf("BGRA8 pixel at (%d,%d) = %v, want %v", x, y, got, want)
			}

			if got := color.NRGBAModel.Convert(alpha.At(x, y)).(color.NRGBA).A; got != want.A {
				t.Fatalf("A8 pixel at (%d,%d) = %d, want %d", x, y, got, want.A)
			}
		}
	}
}

// TestDecodeRejectsUnsupportedDX10TextureTypes checks that DX10 arrays, cubemaps, and volumes are rejected.
func TestDecodeRejectsUnsupportedDX10TextureTypes(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "corpus", "mip-grid-256-ColorHQCompression.edds"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	const (
		dx10Offset              = 4 + bcn.DDSHeaderSize
		resourceDimensionOffset = dx10Offset + 4
		miscFlagOffset          = dx10Offset + 8
		arraySizeOffset         = dx10Offset + 12
	)

	tests := []struct {
		name   string
		offset int
		value  uint32
	}{
		{name: "array", offset: arraySizeOffset, value: 2},
		{name: "cubemap", offset: miscFlagOffset, value: dx10MiscTextureCube},
		{name: "volume", offset: resourceDimensionOffset, value: 4},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			corrupt := append([]byte(nil), data...)
			binary.LittleEndian.PutUint32(corrupt[tc.offset:], tc.value)

			_, err := Decode(bytes.NewReader(corrupt))
			if !errors.Is(err, ErrUnsupportedTextureType) {
				t.Fatalf("Decode error = %v, want ErrUnsupportedTextureType", err)
			}
		})
	}
}

// TestCalculateMipMapCount checks full mip-chain lengths for square and one-pixel-high textures.
func TestCalculateMipMapCount(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		width, height int
		want          int
	}{
		{name: "1x1", width: 1, height: 1, want: 1},
		{name: "1024x1024", width: 1024, height: 1024, want: 11},
		{name: "8192x8192", width: 8192, height: 8192, want: 14},
		{name: "16384x16384", width: 16384, height: 16384, want: 15},
		{name: "16384x1", width: 16384, height: 1, want: 15},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := calculateMipMapCount(tc.width, tc.height)
			if err != nil {
				t.Fatalf("calculateMipMapCount: %v", err)
			}

			if got != tc.want {
				t.Fatalf("calculateMipMapCount(%d, %d) = %d, want %d", tc.width, tc.height, got, tc.want)
			}
		})
	}
}

// TestReadLimits checks default bounds, invalid overrides, and rejection of oversized decode inputs.
func TestReadLimits(t *testing.T) {
	t.Parallel()

	defaults, err := normalizeReadLimits(nil)
	if err != nil {
		t.Fatalf("normalizeReadLimits: %v", err)
	}

	wantInputBytes := min(int64(2<<30), int64(maxInt-1))
	if defaults.maxBlockBytes != 1<<30 ||
		defaults.maxDecodedBytes != 1<<30 ||
		defaults.maxImageBytes != 1<<30 ||
		defaults.maxInputBytes != wantInputBytes {
		t.Fatalf("unexpected defaults: %+v", defaults)
	}

	if _, err := normalizeReadLimits(
		&ReadOptions{MaxBlockBytes: -1},
	); !errors.Is(err, ErrInvalidReadOptions) {
		t.Fatalf("negative limit error = %v, want ErrInvalidReadOptions", err)
	}

	if _, err := normalizeReadLimits(
		&ReadOptions{MaxMipMaps: defaultMaxReadMipMaps + 1},
	); !errors.Is(
		err,
		ErrInvalidReadOptions,
	) {
		t.Fatalf("mipmap option error = %v, want ErrInvalidReadOptions", err)
	}

	header := &bcn.DDSHeader{Caps: bcn.DDSCapsMipmap, MipMapCount: defaultMaxReadMipMaps + 1}
	if _, err := readMipMapCount(header, defaults); !errors.Is(err, ErrReadLimitExceeded) {
		t.Fatalf("mipmap limit error = %v, want ErrReadLimitExceeded", err)
	}

	if _, err := expectedReadDataLength(
		bcn.FormatRGBA8, 16*1024, 16*1024, defaults,
	); err != nil {
		t.Fatalf("16K RGBA default limit: %v", err)
	}

	if _, err := expectedReadDataLength(
		bcn.FormatRGBA8,
		4,
		4,
		readLimits{maxDecodedBytes: 1},
	); !errors.Is(
		err,
		ErrReadLimitExceeded,
	) {
		t.Fatalf("decoded size limit error = %v, want ErrReadLimitExceeded", err)
	}

	if _, err := expectedReadDataLength(
		bcn.FormatDXT1,
		4,
		4,
		readLimits{maxDecodedBytes: 1024, maxImageBytes: 1},
	); !errors.Is(
		err,
		ErrReadLimitExceeded,
	) {
		t.Fatalf("image size limit error = %v, want ErrReadLimitExceeded", err)
	}

	const maxDimension = int(min(uint64(maxInt), maxUint32))

	if _, err := expectedDataLengthChecked(
		bcn.FormatBC7,
		maxDimension,
		maxDimension,
	); !errors.Is(
		err,
		ErrSizeOverflow,
	) {
		t.Fatalf("overflow error = %v, want ErrSizeOverflow", err)
	}

	_, err = validateBlockTable(
		[]blockHeader{{Magic: BlockMagicCOPY, Size: 1025}},
		&bcn.DDSHeader{Width: 4, Height: 4},
		bcn.FormatDXT1,
		8,
		1024,
		readLimits{maxMipMaps: 1, maxBlockBytes: 1024, maxDecodedBytes: 1024},
	)
	if !errors.Is(err, ErrReadLimitExceeded) {
		t.Fatalf("block size limit error = %v, want ErrReadLimitExceeded", err)
	}

	if _, err := readAllWithLimit(bytes.NewBuffer(make([]byte, 17)), 16); !errors.Is(err, ErrReadLimitExceeded) {
		t.Fatalf("stream input limit error = %v, want ErrReadLimitExceeded", err)
	}
}

// TestReadBlockTableErrors checks distinct errors for unknown block markers and negative block sizes.
func TestReadBlockTableErrors(t *testing.T) {
	t.Parallel()

	t.Run("unknown-magic", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer

		_, _ = buf.WriteString("ABCD")
		_ = binary.Write(&buf, binary.LittleEndian, int32(8))

		_, err := readBlockTableInto(nil, bytes.NewReader(buf.Bytes()), 1)
		if !errors.Is(err, ErrBlockTableUnknownMagic) {
			t.Fatalf("expected ErrBlockTableUnknownMagic, got %v", err)
		}
	})

	t.Run("negative-size", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer

		_, _ = buf.WriteString(BlockMagicCOPY)
		_ = binary.Write(&buf, binary.LittleEndian, int32(-1))

		_, err := readBlockTableInto(nil, bytes.NewReader(buf.Bytes()), 1)
		if !errors.Is(err, ErrBlockTableInvalidSize) {
			t.Fatalf("expected ErrBlockTableInvalidSize, got %v", err)
		}
	})
}

// TestWriteWithFormatAndCompressionCOPYPath checks pixel fidelity with container compression disabled.
func TestWriteWithFormatAndCompressionCOPYPath(t *testing.T) {
	t.Parallel()

	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))

	for y := range 8 {
		for x := range 8 {
			img.Set(x, y, color.NRGBA{
				R: uint8(x * 20),
				G: uint8(y * 20),
				B: 90,
				A: 255,
			})
		}
	}

	path := filepath.Join(t.TempDir(), "copy.edds")
	if err := WriteWithFormatAndCompression(img, path, bcn.FormatBGRA8, 1, false); err != nil {
		t.Fatalf("WriteWithFormatAndCompression: %v", err)
	}

	got, err := Read(path)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	gotNRGBA, ok := got.(*image.NRGBA)
	if !ok {
		t.Fatalf("expected *image.NRGBA, got %T", got)
	}

	if !bytes.Equal(gotNRGBA.Pix, img.Pix) {
		t.Fatalf("COPY path pixel mismatch")
	}
}

// TestWriteFileAtomic checks that failed writes preserve the destination, successful writes
// replace it, and temporary files are cleaned up.
func TestWriteFileAtomic(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "texture.edds")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	writeErr := errors.New("write failed")
	err := writeFileAtomic(path, func(f *os.File) error {
		if _, err := f.WriteString("partial"); err != nil {
			return err
		}

		return writeErr
	})

	if !errors.Is(err, writeErr) {
		t.Fatalf("writeFileAtomic error = %v, want write error", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile after failed write: %v", err)
	}

	if string(data) != "original" {
		t.Fatalf("file after failed write = %q, want original", data)
	}

	if err := writeFileAtomic(path, func(f *os.File) error {
		_, err := f.WriteString("replacement")

		return err
	}); err != nil {
		t.Fatalf("writeFileAtomic replacement: %v", err)
	}

	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile after replacement: %v", err)
	}

	if string(data) != "replacement" {
		t.Fatalf("file after replacement = %q, want replacement", data)
	}

	tempFiles, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".texture.edds.tmp-*"))
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}

	if len(tempFiles) != 0 {
		t.Fatalf("temporary files remain: %v", tempFiles)
	}
}

// dependentLZ4FixtureChunks encodes ABCDEFGH followed by ABCDEFG12345 without the EDDS writer.
func dependentLZ4FixtureChunks(t testing.TB) (first, last []byte) {
	t.Helper()

	// The first block is literal-only. The second matches seven bytes at
	// distance eight and ends with five literals.
	return makeLZ4FixtureChunk(t, []byte("\x80ABCDEFGH"), 0),
		makeLZ4FixtureChunk(t, []byte("\x03\x08\x00\x5012345"), 0x80)
}

// makeLZ4FixtureChunk frames one manually encoded LZ4 block with a size and flags.
func makeLZ4FixtureChunk(t testing.TB, compressed []byte, flags byte) []byte {
	t.Helper()

	header := lz4FixtureSize(t, len(compressed)) | uint32(flags)<<24

	return append(binary.LittleEndian.AppendUint32(nil, header), compressed...)
}

// makeLZ4FixtureDDS writes a one-row BGRA DDS fixture with current or legacy EDDS framing.
func makeLZ4FixtureDDS(t testing.TB, width uint32, chunks []byte, table bool) []byte {
	t.Helper()

	// DDS file words, including the magic and the BGRA channel masks.
	words := [32]uint32{
		0:  0x20534444,
		1:  124,
		2:  0x100f,
		3:  1, // height
		4:  width,
		5:  width * 4, // pitch
		19: 32,        // pixel format size
		20: 0x41,      // RGB and alpha
		22: 32,        // bits per pixel
		23: 0x00ff0000,
		24: 0x0000ff00,
		25: 0x000000ff,
		26: 0xff000000,
		27: 0x1000, // texture caps
	}

	data := make([]byte, 0, len(words)*4+12+len(chunks))
	for _, word := range words {
		data = binary.LittleEndian.AppendUint32(data, word)
	}

	if table {
		data = append(data, "LZ4 "...)
		data = binary.LittleEndian.AppendUint32(data, lz4FixtureSize(t, len(chunks)+4))
		data = binary.LittleEndian.AppendUint32(data, width*4)
	}

	return append(data, chunks...)
}

// lz4FixtureSize bounds fixture lengths to the 24-bit chunk-size field.
func lz4FixtureSize(t testing.TB, size int) uint32 {
	t.Helper()

	if size < 0 || size > 0xffffff {
		t.Fatalf("fixture size %d does not fit in 24 bits", size)

		return 0
	}

	return uint32(size)
}
