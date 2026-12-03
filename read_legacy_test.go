// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"io"
	"testing"

	"github.com/woozymasta/bcn"
)

// legacyRestoreSeeker fails when restoring the position after lookahead.
type legacyRestoreSeeker struct {
	*bytes.Reader       // header and short body
	bodyOffset    int64 // start of the lookahead
}

// Seek fails when restoring the body position after lookahead.
func (r *legacyRestoreSeeker) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekStart && offset == r.bodyOffset {
		return 0, io.ErrClosedPipe
	}

	return r.Reader.Seek(offset, whence)
}

// TestReadLegacyRawPayloads checks pixels from short DDS and DDS+DX10 payloads.
func TestReadLegacyRawPayloads(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		body        string
		want        []color.NRGBA
		pixelFormat bcn.DDSPixelFormat
		dxgi        uint32
		width       uint32
	}{
		{
			name: "a8",
			body: "\x84",
			want: []color.NRGBA{{A: 0x84}},
			pixelFormat: bcn.DDSPixelFormat{
				Flags:       bcn.DDSPFAlpha,
				RGBBitCount: 8,
				ABitMask:    0xff,
			},
		},
		{
			name:  "r8",
			body:  "COP",
			width: 3,
			want: []color.NRGBA{
				{R: 'C', G: 'C', B: 'C', A: 255},
				{R: 'O', G: 'O', B: 'O', A: 255},
				{R: 'P', G: 'P', B: 'P', A: 255},
			},
			pixelFormat: bcn.DDSPixelFormat{
				Flags:       bcn.DDSPFLuminance,
				RGBBitCount: 8,
				RBitMask:    0xff,
			},
		},
		{
			name: "rg8",
			body: "\x24\x52",
			want: []color.NRGBA{{R: 0x24, G: 0x52, A: 255}},
			pixelFormat: bcn.DDSPixelFormat{
				Flags:       bcn.DDSPFLuminance | bcn.DDSPFAlphaPixels,
				RGBBitCount: 16,
				RBitMask:    0xff,
				ABitMask:    0xff00,
			},
		},
		{
			name: "dx10-rg8",
			body: "\x24\x52",
			dxgi: 49,
			want: []color.NRGBA{{R: 0x24, G: 0x52, A: 255}},
		},
		{
			name: "dx10-rg8s",
			body: "\x80\x7f",
			dxgi: 51,
			want: []color.NRGBA{{G: 255, A: 255}},
		},
		{
			name: "dx10-rgb565",
			body: "\x00\xf8",
			dxgi: 85,
			want: []color.NRGBA{{R: 255, A: 255}},
		},
		{
			name: "dx10-rgba5551",
			body: "\x00\xfc",
			dxgi: 86,
			want: []color.NRGBA{{R: 255, A: 255}},
		},
		{
			name: "dx10-rgba4444",
			body: "\x00\x8f",
			dxgi: 115,
			want: []color.NRGBA{{R: 255, A: 136}},
		},
		{
			name:  "dxt4",
			body:  "\x11\x88\x31\x0e\x00\x00\x00\x00\x08\x44\x00\x00\x00\x00\x00\x00",
			width: 4,
			pixelFormat: bcn.DDSPixelFormat{
				Flags:  bcn.DDSPFFourCC,
				FourCC: makeFourCC('D', 'X', 'T', '4'),
			},
			want: []color.NRGBA{
				{R: 124, G: 244, B: 124, A: 136},
				{},
				{R: 255, G: 255, B: 255, A: 17},
				{R: 66, G: 130, B: 66, A: 255},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			header := newReadFixtureHeader(t)
			header.Width = max(1, tc.width)
			header.PixelFormat = tc.pixelFormat
			header.PixelFormat.Size = 32

			var dx10 *bcn.DDSHeaderDX10

			if tc.dxgi != 0 {
				dx10 = &bcn.DDSHeaderDX10{
					DXGIFormat:        tc.dxgi,
					ResourceDimension: 3,
					ArraySize:         1,
				}
			}

			data := makeReadFixture(t, header, dx10, tc.body)
			img, err := Decode(bytes.NewBuffer(data))
			assertLegacyPixels(t, img, err, tc.want)
		})
	}
}

// TestInspectLegacyBGRX8 checks that classic DDS masks select opaque BGRX pixels.
func TestInspectLegacyBGRX8(t *testing.T) {
	t.Parallel()

	header := newReadFixtureHeader(t)
	header.PixelFormat.Flags = bcn.DDSPFRGB
	header.PixelFormat.RBitMask = 0x00ff0000
	header.PixelFormat.GBitMask = 0x0000ff00
	header.PixelFormat.BBitMask = 0x000000ff
	header.PixelFormat.ABitMask = 0

	const body = BlockMagicCOPY + "\x04\x00\x00\x00" + "\x19\x0f\x05\x00"

	data := makeReadFixture(t, header, nil, body)

	meta, err := DecodeMetadata(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	if meta.Format != bcn.FormatBGRX8 {
		t.Fatalf("format = %s, want BGRX8", meta.Format)
	}

	img, err := DecodeMip(bytes.NewReader(data), 0, nil)
	assertLegacyPixels(t, img, err, []color.NRGBA{{R: 5, G: 15, B: 25, A: 255}})
}

// TestReadLegacyDX10Offset checks a short DX10 body on the file and seekable paths.
func TestReadLegacyDX10Offset(t *testing.T) {
	t.Parallel()

	dx10 := &bcn.DDSHeaderDX10{DXGIFormat: 85, ResourceDimension: 3, ArraySize: 1}
	data := makeReadFixture(t, newReadFixtureHeader(t), dx10, "\x00\xf8")
	opts := &ReadOptions{MaxInputBytes: int64(len(data))}
	want := []color.NRGBA{{R: 255, A: 255}}

	img, err := Read(writeReadFixture(t, data))
	assertLegacyPixels(t, img, err, want)

	img, err = DecodeWithOptions(bytes.NewBuffer(data), opts)
	assertLegacyPixels(t, img, err, want)

	const prefix = "enclosing stream prefix"

	seekable := bytes.NewReader(append([]byte(prefix), data...))
	if _, err := seekable.Seek(int64(len(prefix)), io.SeekStart); err != nil {
		t.Fatal(err)
	}

	img, err = NewDecoder().DecodeWithOptions(seekable, opts)
	assertLegacyPixels(t, img, err, want)

	if seekable.Len() != 0 {
		t.Errorf("seekable input left %d bytes after decoding", seekable.Len())
	}

	overrun := bytes.NewBuffer(append(data, 'x'))
	if _, err := DecodeWithOptions(overrun, opts); !errors.Is(err, ErrReadLimitExceeded) {
		t.Errorf("short body over the budget: %v", err)
	}
}

// TestReadLegacySizePrefixedLZ4 covers the prefix variant absent from TestDependentLZ4Fixture.
func TestReadLegacySizePrefixedLZ4(t *testing.T) {
	t.Parallel()

	chunk := makeLZ4FixtureChunk(t, []byte("\x40ABCD"), 0x80)
	data := makeReadFixture(t, newReadFixtureHeader(t), nil, "\x04\x00\x00\x00"+string(chunk))

	img, err := Decode(bytes.NewBuffer(data))
	assertLegacyPixels(t, img, err, []color.NRGBA{{R: 'C', G: 'B', B: 'A', A: 'D'}})
}

// TestReadLegacyShortErrors covers empty bodies, truncation and exact table markers.
func TestReadLegacyShortErrors(t *testing.T) {
	t.Parallel()

	header := newReadFixtureHeader(t)
	for _, tc := range []struct {
		body string
		want error
	}{
		{want: io.EOF},
		{body: "ABC", want: ErrParseSingleBlock},
		{body: BlockMagicCOPY, want: ErrBlockTableSizeRead},
		{body: BlockMagicLZ4, want: ErrBlockTableSizeRead},
	} {
		data := makeReadFixture(t, header, nil, tc.body)
		if _, err := Decode(bytes.NewReader(data)); !errors.Is(err, tc.want) {
			t.Errorf("body %q: error = %v, want %v", tc.body, err, tc.want)
		}
	}
}

// TestReadLegacyLookaheadIOErrors checks that short reads preserve source and restore errors.
func TestReadLegacyLookaheadIOErrors(t *testing.T) {
	t.Parallel()

	data := makeReadFixture(t, newReadFixtureHeader(t), nil, "x")
	bodyOffset := len(data) - 1
	source := budgetReaderFunc(func(p []byte) (int, error) {
		p[0] = 'x'

		return 1, io.ErrUnexpectedEOF
	})
	sequential := io.MultiReader(bytes.NewReader(data[:bodyOffset]), source)

	if _, err := Decode(sequential); !errors.Is(err, ErrReadBlockTable) ||
		!errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("sequential source error = %v", err)
	}

	seekable := &legacyRestoreSeeker{Reader: bytes.NewReader(data), bodyOffset: int64(bodyOffset)}
	if _, err := Decode(seekable); !errors.Is(err, ErrSeekDataStart) ||
		!errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("restore after short EOF: %v", err)
	}
}

// assertLegacyPixels compares all pixels of the single-row fixture.
func assertLegacyPixels(t *testing.T, img image.Image, err error, want []color.NRGBA) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}

	if img.Bounds() != image.Rect(0, 0, len(want), 1) {
		t.Fatalf("bounds = %v, want %dx1", img.Bounds(), len(want))
	}

	for x, pixel := range want {
		if got := img.At(x, 0); got != pixel {
			t.Errorf("pixel %d = %v, want %v", x, got, pixel)
		}
	}
}
