// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"bytes"
	"errors"
	"image"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/woozymasta/bcn"
)

// writeBoundsProbe exposes geometry once and fails if the encoder starts image processing.
type writeBoundsProbe struct {
	image.Image                 // unused pixel methods must not be invoked
	t           *testing.T      // reports a second geometry access before any pixel allocation
	bounds      image.Rectangle // declared geometry without a backing pixel buffer
	seen        bool            // records the first request
}

// writeProbeFunc lets tests inject a write result at a specific stream offset.
type writeProbeFunc func([]byte) (int, error)

// Bounds permits one geometry request for preflight.
func (img *writeBoundsProbe) Bounds() image.Rectangle {
	if img.seen {
		img.t.Fatal("invalid image reached pixel preparation")
	}

	img.seen = true

	return img.bounds
}

// Write forwards the bytes to the injected writer behavior.
func (write writeProbeFunc) Write(p []byte) (int, error) {
	return write(p)
}

// TestWriteImageGeometryPreflight verifies that invalid image geometry reaches neither BCn nor the output.
func TestWriteImageGeometryPreflight(t *testing.T) {
	t.Parallel()

	const largestDimension = int(min(uint64(maxInt), maxUint32))

	t.Run("nil-image", func(t *testing.T) {
		t.Parallel()

		var data bytes.Buffer

		if err := Encode(&data, nil); !errors.Is(err, ErrNilImage) {
			t.Errorf("encode nil image = %v, want %v", err, ErrNilImage)
		}

		if data.Len() != 0 {
			t.Errorf("nil image wrote %d bytes", data.Len())
		}
	})

	for _, tc := range []struct {
		name   string
		bounds image.Rectangle
		format bcn.Format
		want   error
	}{
		{
			name:   "zero-width",
			bounds: image.Rect(0, 0, 0, 1),
			want:   ErrSizeOverflow,
		},
		{
			name:   "zero-height",
			bounds: image.Rect(0, 0, 1, 0),
			want:   ErrSizeOverflow,
		},
		{
			name:   "wrapped-inverted-bounds",
			bounds: image.Rectangle{Min: image.Pt(maxInt, 0), Max: image.Pt(-maxInt, 1)},
			want:   ErrSizeOverflow,
		},
		{
			name:   "width-subtraction-overflow",
			bounds: image.Rect(-maxInt, 0, 2, 1),
			want:   ErrSizeOverflow,
		},
		{
			name:   "pixel-buffer-overflow",
			bounds: image.Rect(0, 0, largestDimension, largestDimension),
			format: bcn.FormatDXT1,
			want:   ErrSizeOverflow,
		},
		{
			name:   "signed-mip-size-overflow",
			bounds: image.Rect(0, 0, 32768, 16384),
			want:   ErrSizeOverflow,
		},
		{
			name:   "read-only-format",
			bounds: image.Rect(0, 0, 4, 4),
			format: bcn.FormatBC7,
			want:   ErrInvalidFormat,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			opts := WriteOptions{Format: tc.format, MaxMipMaps: 1}
			original := []byte("original")
			path := filepath.Join(t.TempDir(), "output.edds")

			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatalf("create destination: %v", err)
			}

			img := &writeBoundsProbe{t: t, bounds: tc.bounds}
			if err := WriteWithOptions(img, path, &opts); !errors.Is(err, tc.want) {
				t.Errorf("file write = %v, want %v", err, tc.want)
			}

			assertGeometryDestination(t, path, original)

			var data bytes.Buffer

			img = &writeBoundsProbe{t: t, bounds: tc.bounds}
			if err := EncodeWithOptions(&data, img, &opts); !errors.Is(err, tc.want) {
				t.Errorf("stream encode = %v, want %v", err, tc.want)
			}

			if data.Len() != 0 {
				t.Errorf("invalid image wrote %d bytes", data.Len())
			}
		})
	}
}

// TestWriteBlockGeometryPreflight rejects invalid pre-encoded chains before allocating block buffers.
func TestWriteBlockGeometryPreflight(t *testing.T) {
	t.Parallel()

	const (
		oversizedWidth   = int(min(uint64(maxInt), maxUint32+1))
		largestDimension = int(min(uint64(maxInt), maxUint32))
	)

	pixel := make([]byte, 4)

	for _, tc := range []struct {
		name          string
		width, height int
		mips          [][]byte
		want          error
	}{
		{
			name:   "zero-width",
			width:  0,
			height: 1,
			mips:   [][]byte{pixel},
			want:   ErrSizeOverflow,
		},
		{
			name:   "zero-height",
			width:  1,
			height: 0,
			mips:   [][]byte{pixel},
			want:   ErrSizeOverflow,
		},
		{
			name:   "negative-width",
			width:  -1,
			height: 1,
			mips:   [][]byte{pixel},
			want:   ErrSizeOverflow,
		},
		{
			name:   "oversized-width",
			width:  oversizedWidth,
			height: 1,
			mips:   [][]byte{pixel},
			want:   ErrSizeOverflow,
		},
		{
			name:   "native-size-overflow",
			width:  largestDimension,
			height: largestDimension,
			mips:   [][]byte{pixel},
			want:   ErrSizeOverflow,
		},
		{
			name:   "signed-mip-size-overflow",
			width:  32768,
			height: 16384,
			mips:   [][]byte{pixel},
			want:   ErrSizeOverflow,
		},
		{
			name:   "empty",
			width:  1,
			height: 1,
			want:   ErrEmptyMipmaps,
		},
		{
			name:   "overlong",
			width:  1,
			height: 1,
			mips:   [][]byte{pixel, pixel},
			want:   ErrMipmapSizeMismatch,
		},
		{
			name:   "late-size-mismatch",
			width:  32,
			height: 16,
			mips:   [][]byte{make([]byte, 32*16*4), pixel},
			want:   ErrMipmapSizeMismatch,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			original := []byte("original")
			path := filepath.Join(t.TempDir(), "output.edds")

			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatalf("create destination: %v", err)
			}

			err := WriteFromBlocksWithCompression(path, bcn.FormatBGRA8, tc.width, tc.height, tc.mips, true)
			if !errors.Is(err, tc.want) {
				t.Errorf("write pre-encoded file = %v, want %v", err, tc.want)
			}

			assertGeometryDestination(t, path, original)

			var data bytes.Buffer

			enc := NewEncoder()

			err = enc.EncodeFromBlocksWithCompression(&data, bcn.FormatBGRA8, tc.width, tc.height, tc.mips, true)
			if !errors.Is(err, tc.want) {
				t.Errorf("encode pre-encoded stream = %v, want %v", err, tc.want)
			}

			if data.Len() != 0 {
				t.Errorf("invalid mip chain wrote %d bytes", data.Len())
			}

			if enc.blocks != nil || enc.blockPayloads != nil || enc.compressor.compressBuf != nil {
				t.Error("invalid mip chain reached block preparation")
			}
		})
	}
}

// TestDDSHeaderPitchBounds checks the unsigned pitch limit independently of EDDS block capacity.
func TestDDSHeaderPitchBounds(t *testing.T) {
	t.Parallel()

	const largestPitchWidth = uint32(maxUint32 / 4)

	for _, tc := range []struct {
		name    string
		wantErr error
		format  bcn.Format
		width   uint32
		pitch   uint32
		flag    uint32
	}{
		{
			name:   "bgra8-npot",
			format: bcn.FormatBGRA8,
			width:  5,
			pitch:  20,
			flag:   bcn.DDSFlagPitch,
		},
		{
			name:   "rgba8-npot",
			format: bcn.FormatRGBA8,
			width:  5,
			pitch:  20,
			flag:   bcn.DDSFlagPitch,
		},
		{
			name:   "largest-pitch",
			format: bcn.FormatBGRA8,
			width:  largestPitchWidth,
			pitch:  0xfffffffc,
			flag:   bcn.DDSFlagPitch,
		},
		{
			name:    "pitch-overflow",
			format:  bcn.FormatRGBA8,
			width:   largestPitchWidth + 1,
			wantErr: ErrSizeOverflow,
		},
		{
			name:   "bc3-linear-size",
			format: bcn.FormatDXT5,
			width:  5,
			pitch:  32,
			flag:   bcn.DDSFlagLinearSize,
		},
		{
			name:    "unsupported-format",
			format:  bcn.FormatBC7,
			width:   largestPitchWidth + 1,
			wantErr: ErrInvalidFormat,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			header, err := makeDDSHeader(tc.width, 3, 1, tc.format)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("make DDS header = %v, want %v", err, tc.wantErr)
			}

			if err != nil {
				return
			}

			storageFlags := header.Flags & (bcn.DDSFlagPitch | bcn.DDSFlagLinearSize)
			if header.PitchOrLinearSize != tc.pitch || storageFlags != tc.flag {
				t.Fatalf("pitch/linear size and flags = %d, %#x, want %d, %#x",
					header.PitchOrLinearSize, storageFlags, tc.pitch, tc.flag)
			}
		})
	}
}

// TestWriteMipSizeBounds checks native and signed payload limits without allocating mip data.
func TestWriteMipSizeBounds(t *testing.T) {
	t.Parallel()

	const (
		packedWidth = maxInt32 / 4
		bc1Width    = (maxInt32 / 8) * 4
	)

	for _, tc := range []struct {
		name          string
		wantErr       error
		format        bcn.Format
		width, height int
		want          int
	}{
		{name: "packed-fits", format: bcn.FormatBGRA8, width: packedWidth, height: 1, want: 0x7ffffffc},
		{name: "packed-overflow", format: bcn.FormatBGRA8, width: packedWidth + 1, height: 1, wantErr: ErrSizeOverflow},
		{name: "bc1-fits", format: bcn.FormatDXT1, width: bc1Width, height: 4, want: 0x7ffffff8},
		{name: "bc1-overflow", format: bcn.FormatDXT1, width: bc1Width + 1, height: 4, wantErr: ErrSizeOverflow},
		{name: "native-overflow", format: bcn.FormatR8, width: maxInt, height: 2, wantErr: ErrSizeOverflow},
		{name: "unsupported-format", format: bcn.FormatUnknown, width: 1, height: 1, wantErr: ErrInvalidFormat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := expectedWriteMipSize(tc.format, tc.width, tc.height)
			if got != tc.want || !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected mip size = %d, %v, want %d, %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

// TestWriteMipGeometry checks file and stream output for valid full and partial chains.
func TestWriteMipGeometry(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		width, height int
		limit         int
		sizes         []int
	}{
		{name: "npot-full", width: 5, height: 3, sizes: []int{60, 8, 4}},
		{name: "npot-partial", width: 5, height: 3, limit: 2, sizes: []int{60, 8}},
		{name: "negative-limit", width: 5, height: 3, limit: -1, sizes: []int{60, 8, 4}},
		{name: "vertical", width: 1, height: 5, sizes: []int{20, 8, 4}},
		{name: "horizontal", width: 5, height: 1, sizes: []int{20, 8, 4}},
		{name: "single-pixel", width: 1, height: 1, sizes: []int{4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			img := image.NewNRGBA(image.Rect(-7, 11, -7+tc.width, 11+tc.height))
			opts := WriteOptions{MaxMipMaps: tc.limit}
			path := filepath.Join(t.TempDir(), "output.edds")

			var data bytes.Buffer

			if err := EncodeWithOptions(&data, img, &opts); err != nil {
				t.Fatalf("encode image: %v", err)
			}

			if err := WriteWithOptions(img, path, &opts); err != nil {
				t.Fatalf("write image: %v", err)
			}

			assertEncodedGeometry(t, data.Bytes(), tc.width, tc.height, tc.sizes)
			assertGeometryDestination(t, path, data.Bytes())

			mips := make([][]byte, len(tc.sizes))
			marker := byte('A')

			for i, size := range tc.sizes {
				mips[i] = bytes.Repeat([]byte{marker}, size)
				marker++
			}

			var preEncoded bytes.Buffer

			if err := EncodeFromBlocksWithCompression(
				&preEncoded,
				bcn.FormatBGRA8,
				tc.width,
				tc.height,
				mips,
				false,
			); err != nil {
				t.Fatalf("encode mip chain: %v", err)
			}

			assertEncodedGeometry(t, preEncoded.Bytes(), tc.width, tc.height, tc.sizes)

			tail := preEncoded.Bytes()
			for i, mip := range mips {
				at := len(tail) - len(mip)
				if !bytes.Equal(tail[at:], mip) {
					t.Fatalf("mipmap %d payload is out of order or differs", i)
				}

				tail = tail[:at]
			}

			if err := WriteFromBlocksWithCompression(
				path,
				bcn.FormatBGRA8,
				tc.width,
				tc.height,
				mips,
				false,
			); err != nil {
				t.Fatalf("write mip chain: %v", err)
			}

			assertGeometryDestination(t, path, preEncoded.Bytes())
		})
	}
}

// TestWriteMipSRGB checks linear-light RGB filtering and ordinary alpha averaging.
func TestWriteMipSRGB(t *testing.T) {
	t.Parallel()

	img := &image.NRGBA{
		Pix:    bytes.Repeat([]byte{0, 64, 32, 0, 255, 64, 32, 255}, 2),
		Stride: 8,
		Rect:   image.Rect(0, 0, 2, 2),
	}
	base := bytes.Repeat([]byte{32, 64, 0, 0, 32, 64, 255, 255}, 2)
	enc := NewEncoder()
	path := filepath.Join(t.TempDir(), "mips.edds")

	for _, tc := range []struct {
		useSRGB bool
		wantRed byte
	}{
		{useSRGB: false, wantRed: 128},
		{useSRGB: true, wantRed: 188}, // sRGB encoding of 0.5 in linear light.
	} {
		opts := WriteOptions{
			EncodeOptions: &bcn.EncodeOptions{UseSRGB: tc.useSRGB},
		}

		var stream bytes.Buffer

		if err := enc.EncodeWithOptions(&stream, img, &opts); err != nil {
			t.Fatal(err)
		}

		assertEncodedGeometry(t, stream.Bytes(), 2, 2, []int{16, 4})

		body := stream.Bytes()[stream.Len()-20:]
		if want := []byte{32, 64, tc.wantRed, 128}; !bytes.Equal(body[:4], want) {
			t.Fatalf("UseSRGB=%t: smallest mip = %v, want %v", tc.useSRGB, body[:4], want)
		}

		if !bytes.Equal(body[4:], base) {
			t.Fatalf("UseSRGB=%t: base mip changed: %v", tc.useSRGB, body[4:])
		}

		mip := bcn.GenerateMipmapsN(img, 2, tc.useSRGB)[1]
		if want := []byte{tc.wantRed, 64, 32, 128}; !bytes.Equal(mip.Pix, want) {
			t.Fatalf("BCN mip = %v, want %v", mip.Pix, want)
		}

		if err := WriteWithOptions(img, path, &opts); err != nil {
			t.Fatal(err)
		}

		assertGeometryDestination(t, path, stream.Bytes())
	}
}

// TestEncodeWriteErrors checks error context and that encoding stops after a failed write.
func TestEncodeWriteErrors(t *testing.T) {
	t.Parallel()

	const (
		headerEnd = 4 + int(bcn.DDSHeaderSize)
		copyStart = headerEnd + 2*blockTableEntryBytes
		lz4Start  = copyStart + 256
	)

	// The small mip falls below the LZ4 cutoff and is written first as COPY.
	mips := [][]byte{make([]byte, 1024), make([]byte, 256)}

	for _, tc := range []struct {
		name        string
		want        error
		offset      int
		reportShort bool
	}{
		{name: "dds-magic", offset: 1, want: ErrWriteDDSMagic},
		{name: "dds-header", offset: 5, want: ErrWriteDDSHeader},
		{name: "table", offset: headerEnd + 5, want: ErrWriteBlockSize},
		{name: "copy", offset: copyStart + 1, want: ErrWriteBlockPayload},
		{name: "lz4-prefix", offset: lz4Start + 1, want: ErrWriteUncompressedSize},
		{name: "lz4-chunks", offset: lz4Start + lz4SizePrefixBytes + 1, want: ErrWriteChunkStream},
		{name: "short-copy-without-error", offset: copyStart + 1, want: ErrWriteBlockPayload, reportShort: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remaining, failedWrites := tc.offset, 0

			writeErr, cause := io.ErrClosedPipe, io.ErrClosedPipe
			if tc.reportShort {
				writeErr, cause = nil, io.ErrShortWrite
			}

			writer := writeProbeFunc(func(p []byte) (int, error) {
				n := min(remaining, len(p))
				remaining -= n

				if n == len(p) {
					return n, nil
				}

				failedWrites++

				return n, writeErr
			})

			err := EncodeFromBlocksWithCompression(writer, bcn.FormatDXT5, 32, 32, mips, true)
			if !errors.Is(err, tc.want) || !errors.Is(err, cause) {
				t.Fatalf("encode error = %v, want %v wrapping %v", err, tc.want, cause)
			}

			if tc.offset >= copyStart && !errors.Is(err, ErrWriteBlockData) {
				t.Fatalf("encode error = %v, want %v", err, ErrWriteBlockData)
			}

			if failedWrites != 1 {
				t.Fatalf("failed writes = %d, want 1", failedWrites)
			}
		})
	}
}

// assertGeometryDestination checks the exact file bytes after a writer call.
func assertGeometryDestination(t *testing.T, path string, want []byte) {
	t.Helper()

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read destination: %v", err)
	}

	if !bytes.Equal(got, want) {
		t.Fatalf("unexpected destination bytes, got %d bytes, want %d", len(got), len(want))
	}
}

// assertEncodedGeometry checks DDS dimensions and COPY table order against expected mip sizes.
func assertEncodedGeometry(t *testing.T, data []byte, width, height int, sizes []int) {
	t.Helper()

	r := bytes.NewReader(data)

	header, _, err := readEDDSHeaders(r)
	if err != nil {
		t.Fatalf("read DDS header: %v", err)
	}

	if int64(header.Width) != int64(width) || int64(header.Height) != int64(height) {
		t.Fatalf("header dimensions = %dx%d, want %dx%d", header.Width, header.Height, width, height)
	}

	if int64(header.MipMapCount) != int64(len(sizes)) {
		t.Fatalf("header mip count = %d, want %d", header.MipMapCount, len(sizes))
	}

	table, err := readBlockTableInto(nil, r, header.MipMapCount)
	if err != nil {
		t.Fatalf("read mip table: %v", err)
	}

	var dataSize int

	for i, entry := range table {
		size := sizes[len(sizes)-1-i]
		if entry.Magic != BlockMagicCOPY || int(entry.Size) != size {
			t.Fatalf("table entry %d = %v, want COPY/%d", i, entry, size)
		}

		dataSize += size
	}

	if r.Len() != dataSize {
		t.Fatalf("remaining payload bytes = %d, want %d", r.Len(), dataSize)
	}
}
