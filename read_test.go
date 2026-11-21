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
	"os"
	"path/filepath"
	"testing"

	"github.com/woozymasta/bcn"
)

const (
	// readFixturePixel is one BGRA pixel used by the single-level DDS fixtures.
	readFixturePixel = "ABCD"

	// readFixtureCOPY is a single-entry EDDS COPY table followed by its pixel.
	readFixtureCOPY = "COPY\x04\x00\x00\x00" + readFixturePixel
)

// guardedBlockTableReader records read and skip attempts beyond a header-only fixture.
type guardedBlockTableReader struct {
	*bytes.Reader       // DDS header and block table
	tableEnd      int64 // offset of the first body after both entries
	bodyReads     int   // reads attempted at or beyond tableEnd
	bodySeeks     int   // end probes and relative seeks used to skip bodies
}

// Read reads the fixture and counts attempts to read past its end.
func (r *guardedBlockTableReader) Read(p []byte) (int, error) {
	if r.Size()-int64(r.Len()) >= r.tableEnd && len(p) > 0 {
		r.bodyReads++
	}

	return r.Reader.Read(p)
}

// Seek permits table lookahead and records seeks used for body skips.
func (r *guardedBlockTableReader) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekEnd || (whence == io.SeekCurrent && offset != 0) {
		r.bodySeeks++
	}

	return r.Reader.Seek(offset, whence)
}

// TestReadRejectsInvalidTextureHeader checks geometry, legacy caps, and DX10 resource constraints.
func TestReadRejectsInvalidTextureHeader(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(*bcn.DDSHeader)
		dx10   *bcn.DDSHeaderDX10
		want   error
	}{
		{
			name:   "zero-width",
			change: func(h *bcn.DDSHeader) { h.Width = 0 },
			want:   ErrSizeOverflow,
		},
		{
			name:   "zero-height",
			change: func(h *bcn.DDSHeader) { h.Height = 0 },
			want:   ErrSizeOverflow,
		},
		{
			name:   "pixel-size-overflow",
			change: func(h *bcn.DDSHeader) { h.Width, h.Height = 0xffffffff, 0xffffffff },
			want:   ErrSizeOverflow,
		},
		{
			name:   "legacy-volume-cap",
			change: func(h *bcn.DDSHeader) { h.Caps2 = 0x200000 },
			want:   ErrUnsupportedTextureType,
		},
		{
			name: "legacy-depth",
			change: func(h *bcn.DDSHeader) {
				h.Flags |= bcn.DDSFlagDepth
				h.Depth = 2
			},
			want: ErrUnsupportedTextureType,
		},
		{
			name:   "legacy-depth-without-flag",
			change: func(h *bcn.DDSHeader) { h.Depth = 2 },
			want:   ErrUnsupportedTextureType,
		},
		{
			name:   "legacy-cube-face-without-cap",
			change: func(h *bcn.DDSHeader) { h.Caps2 = 0x8000 },
			want:   ErrUnsupportedTextureType,
		},
		{
			name: "unknown-format",
			change: func(h *bcn.DDSHeader) {
				h.PixelFormat.Flags = bcn.DDSPFFourCC
				h.PixelFormat.FourCC = makeFourCC('Y', 'U', 'Y', '2')
			},
			want: ErrUnknownFormat,
		},
		{
			name: "dx10-empty-array",
			dx10: &bcn.DDSHeaderDX10{DXGIFormat: 87, ResourceDimension: 3},
			want: ErrUnsupportedTextureType,
		},
		{
			name: "dx10-array",
			dx10: &bcn.DDSHeaderDX10{DXGIFormat: 87, ResourceDimension: 3, ArraySize: 2},
			want: ErrUnsupportedTextureType,
		},
		{
			name: "dx10-volume",
			dx10: &bcn.DDSHeaderDX10{DXGIFormat: 87, ResourceDimension: 4, ArraySize: 1},
			want: ErrUnsupportedTextureType,
		},
		{
			name: "dx10-cubemap",
			dx10: &bcn.DDSHeaderDX10{DXGIFormat: 87, ResourceDimension: 3, ArraySize: 1, MiscFlag: 4},
			want: ErrUnsupportedTextureType,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			header := newReadFixtureHeader(t)
			if tc.change != nil {
				tc.change(header)
			}

			// A header-only fixture also catches attempts to read block data
			// before rejecting malformed header fields.
			data := makeReadFixture(t, header, tc.dx10, "")
			assertReadFixtureErrors(t, data, tc.want, tc.want)
		})
	}
}

// TestReadHighBitDimension separates native representability from configured decode limits.
func TestReadHighBitDimension(t *testing.T) {
	t.Parallel()

	header := newReadFixtureHeader(t)
	header.Width = 1 << 31

	configErr, decodeErr := error(nil), ErrReadLimitExceeded
	if uint64(header.Width) > uint64(maxInt) {
		configErr, decodeErr = ErrSizeOverflow, ErrSizeOverflow
	}

	assertReadFixtureErrors(t, makeReadFixture(t, header, nil, readFixtureCOPY), configErr, decodeErr)
}

// TestReadCurrentMipGeometry rejects a table whose effective mip count exceeds the full chain.
func TestReadCurrentMipGeometry(t *testing.T) {
	t.Parallel()

	header := newReadFixtureHeader(t)
	header.Caps |= bcn.DDSCapsMipmap
	header.MipMapCount = 2

	const body = "COPY\x04\x00\x00\x00COPY\x04\x00\x00\x00" + readFixturePixel + readFixturePixel

	assertReadFixtureErrors(t, makeReadFixture(t, header, nil, body), nil, ErrReadBlockTable)
}

// TestReadSizeLimitBeforeTable requires an image-size error before attempting to parse any table entry.
func TestReadSizeLimitBeforeTable(t *testing.T) {
	t.Parallel()

	header := newReadFixtureHeader(t)
	header.Width = 2
	header.Caps |= bcn.DDSCapsMipmap
	header.MipMapCount = 2
	data := makeReadFixture(t, header, nil, "COPY")
	path := writeReadFixture(t, data)
	opts := &ReadOptions{MaxImageBytes: 4}

	for _, reader := range readFixtureDecoders(path, data, opts) {
		if _, err := reader.decode(); !errors.Is(err, ErrReadLimitExceeded) {
			t.Errorf("%s decode = %v, want %v", reader.name, err, ErrReadLimitExceeded)
		}
	}
}

// TestReadBlockTablePreflight rejects invalid entries before accessing any mip body.
func TestReadBlockTablePreflight(t *testing.T) {
	t.Parallel()

	const (
		smallCOPY = "COPY\x40\x00\x00\x00"
		largeCOPY = "COPY\x00\x01\x00\x00"
	)

	for _, tc := range []struct {
		name  string
		table string
		opts  *ReadOptions
		want  error
		cause error
	}{
		{
			name:  "small-copy",
			table: "COPY\x3f\x00\x00\x00" + largeCOPY,
			want:  ErrDecompressBlock,
			cause: ErrCopySizeMismatch,
		},
		{
			name:  "large-copy",
			table: smallCOPY + "COPY\xff\x00\x00\x00",
			want:  ErrDecompressBlock,
			cause: ErrCopySizeMismatch,
		},
		{
			name:  "negative-lz4",
			table: "LZ4 \xff\xff\xff\xff" + largeCOPY,
			want:  ErrReadBlockTable,
			cause: ErrBlockTableInvalidSize,
		},
		{
			name:  "empty-lz4",
			table: "LZ4 \x00\x00\x00\x00" + largeCOPY,
			want:  ErrReadBlockTable,
			cause: ErrBlockTableInvalidSize,
		},
		{
			name:  "short-lz4",
			table: smallCOPY + "LZ4 \x08\x00\x00\x00",
			want:  ErrReadBlockTable,
			cause: ErrBlockTableInvalidSize,
		},
		{
			name:  "truncated-magic",
			table: smallCOPY + "LZ",
			want:  ErrReadBlockTable,
			cause: ErrBlockTableMagicRead,
		},
		{
			name:  "unknown-magic",
			table: smallCOPY + "BAD!\x04\x00\x00\x00",
			want:  ErrReadBlockTable,
			cause: ErrBlockTableUnknownMagic,
		},
		{
			name:  "truncated-lz4-descriptor",
			table: smallCOPY + "LZ4 \x08",
			want:  ErrReadBlockTable,
			cause: ErrBlockTableSizeRead,
		},
		{
			name:  "block-limit",
			table: smallCOPY + largeCOPY,
			opts:  &ReadOptions{MaxBlockBytes: 255},
			want:  ErrReadLimitExceeded,
		},
		{
			name:  "aggregate-body-limit",
			table: smallCOPY + largeCOPY,
			opts:  &ReadOptions{MaxInputBytes: 300},
			want:  ErrReadLimitExceeded,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			header := newReadFixtureHeader(t)
			header.Width, header.Height = 8, 8
			header.Caps |= bcn.DDSCapsMipmap
			header.MipMapCount = 2
			data := makeReadFixture(t, header, nil, tc.table)
			tableEnd := int64(len(data) - len(tc.table) + 2*8)

			checkError := func(path string, err error) {
				t.Helper()

				if !errors.Is(err, tc.want) || (tc.cause != nil && !errors.Is(err, tc.cause)) {
					t.Errorf("%s decode = %v, want %v (cause %v)", path, err, tc.want, tc.cause)
				}
			}

			_, err := ReadWithOptions(writeReadFixture(t, data), tc.opts)
			checkError("file", err)

			d := NewDecoder()

			for _, path := range []string{"seekable", "sequential"} {
				reader := &guardedBlockTableReader{Reader: bytes.NewReader(data), tableEnd: tableEnd}

				var input io.Reader = reader

				if path == "sequential" {
					input = struct{ io.Reader }{Reader: reader}
				}

				_, err := d.DecodeWithOptions(input, tc.opts)
				checkError(path, err)

				if reader.bodyReads != 0 || reader.bodySeeks != 0 {
					t.Errorf(
						"%s attempted %d body reads and %d body seeks",
						path, reader.bodyReads, reader.bodySeeks,
					)
				}
			}
		})
	}
}

// TestReadTextureCompatibility checks 2D depth, mip flag conventions, and the reported NRGBA model.
func TestReadTextureCompatibility(t *testing.T) {
	t.Parallel()

	bgraPixel := color.NRGBA{R: 'C', G: 'B', B: 'A', A: 'D'}

	for _, tc := range []struct {
		name   string
		body   string
		change func(*bcn.DDSHeader)
		dx10   *bcn.DDSHeaderDX10
		want   color.NRGBA
	}{
		{
			name:   "current-depth-zero",
			body:   readFixtureCOPY,
			change: func(h *bcn.DDSHeader) { h.Depth = 0 },
			want:   bgraPixel,
		},
		{
			name: "legacy-depth-one-with-unused-mip-count",
			body: readFixturePixel,
			want: bgraPixel,
			change: func(h *bcn.DDSHeader) {
				h.Flags |= bcn.DDSFlagDepth
				h.Caps |= bcn.DDSCapsMipmap
				h.MipMapCount = 33
			},
		},
		{
			name: "current-mip-flag-without-cap",
			body: readFixtureCOPY,
			want: bgraPixel,
			change: func(h *bcn.DDSHeader) {
				h.Flags |= bcn.DDSFlagMipmapCount
				h.MipMapCount = 2
			},
		},
		{
			name: "dx10-2d",
			body: readFixtureCOPY,
			dx10: &bcn.DDSHeaderDX10{DXGIFormat: 87, ResourceDimension: 3, ArraySize: 1},
			want: bgraPixel,
		},
		{
			name: "dx10-premultiplied-alpha",
			body: "COPY\x04\x00\x00\x00\x40\x10\x20\x80",
			dx10: &bcn.DDSHeaderDX10{DXGIFormat: 28, ResourceDimension: 3, ArraySize: 1, MiscFlags2: 0x102},
			want: color.NRGBA{R: 128, G: 32, B: 64, A: 128},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			header := newReadFixtureHeader(t)
			if tc.change != nil {
				tc.change(header)
			}

			data := makeReadFixture(t, header, tc.dx10, tc.body)
			path := writeReadFixture(t, data)

			config, err := ReadConfig(path)
			if err != nil {
				t.Fatalf("read config: %v", err)
			}

			if config.Width != 1 || config.Height != 1 || config.ColorModel != color.NRGBAModel {
				t.Errorf("config = %+v, want 1x1 NRGBA", config)
			}

			for _, reader := range readFixtureDecoders(path, data, nil) {
				img, err := reader.decode()
				if err != nil {
					t.Fatalf("%s decode: %v", reader.name, err)
				}

				if img.Bounds() != image.Rect(0, 0, config.Width, config.Height) ||
					img.ColorModel() != config.ColorModel {
					t.Fatalf("%s decode bounds or model differ from config", reader.name)
				}

				if got := img.At(0, 0); got != tc.want {
					t.Fatalf("%s pixel = %v, want %v", reader.name, got, tc.want)
				}
			}
		})
	}
}

// newReadFixtureHeader returns a one-pixel BGRA8 header before fixture-specific edits.
func newReadFixtureHeader(t *testing.T) *bcn.DDSHeader {
	t.Helper()

	header, err := makeDDSHeader(1, 1, 1, bcn.FormatBGRA8)
	if err != nil {
		t.Fatalf("build fixture header: %v", err)
	}

	return header
}

// makeReadFixture writes the DDS headers and appends the requested current or legacy body.
func makeReadFixture(t *testing.T, header *bcn.DDSHeader, dx10 *bcn.DDSHeaderDX10, body string) []byte {
	t.Helper()

	if dx10 != nil {
		header.PixelFormat.Flags = bcn.DDSPFFourCC
		header.PixelFormat.FourCC = bcn.DDSFourCCDX10
	}

	var data bytes.Buffer

	if err := bcn.WriteDDSMagic(&data); err != nil {
		t.Fatalf("write fixture magic: %v", err)
	}

	if err := bcn.WriteDDSHeader(&data, header); err != nil {
		t.Fatalf("write fixture header: %v", err)
	}

	if dx10 != nil {
		if err := binary.Write(&data, binary.LittleEndian, dx10); err != nil {
			t.Fatalf("write DX10 header: %v", err)
		}
	}

	return append(data.Bytes(), body...)
}

// writeReadFixture creates the file used by the path-based entry points.
func writeReadFixture(t *testing.T, data []byte) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "texture.edds")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	return path
}

// readFixtureDecoders provides the file, seekable, and sequential read paths.
func readFixtureDecoders(path string, data []byte, opts *ReadOptions) []struct {
	name   string
	decode func() (image.Image, error)
} {
	return []struct {
		name   string
		decode func() (image.Image, error)
	}{
		{
			name:   "file",
			decode: func() (image.Image, error) { return ReadWithOptions(path, opts) },
		},
		{
			name:   "seekable",
			decode: func() (image.Image, error) { return DecodeWithOptions(bytes.NewReader(data), opts) },
		},
		{
			name:   "sequential",
			decode: func() (image.Image, error) { return DecodeWithOptions(bytes.NewBuffer(data), opts) },
		},
	}
}

// assertReadFixtureErrors checks the independent config and decode error contracts.
func assertReadFixtureErrors(t *testing.T, data []byte, configErr, decodeErr error) {
	t.Helper()

	path := writeReadFixture(t, data)
	if _, err := ReadConfig(path); !errors.Is(err, configErr) {
		t.Errorf("config = %v, want %v", err, configErr)
	}

	for _, reader := range readFixtureDecoders(path, data, nil) {
		if _, err := reader.decode(); !errors.Is(err, decodeErr) {
			t.Errorf("%s decode = %v, want %v", reader.name, err, decodeErr)
		}
	}
}
