// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"bytes"
	"encoding/binary"
	"image"
	"testing"
)

// FuzzReadEDDSHeaders exercises DDS header parsing with arbitrary inputs up to 4 KiB.
func FuzzReadEDDSHeaders(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte("DDS "))
	f.Add([]byte{
		'D', 'D', 'S', ' ',
		124, 0, 0, 0,
	})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			t.Skip()
		}

		_, _, _ = readEDDSHeaders(bytes.NewReader(data))
	})
}

// FuzzDecompressBlock varies the block marker, framing, payload, and expected output length
// with the payload length and expected output length each capped at 64 KiB.
func FuzzDecompressBlock(f *testing.F) {
	f.Add(BlockMagicCOPY, []byte{}, 0, true)
	f.Add(BlockMagicCOPY, []byte{1, 2, 3}, 3, true)
	f.Add(BlockMagicCOPY, []byte{1, 2, 3}, 2, true)
	f.Add(BlockMagicLZ4, []byte{}, 16, true)
	f.Add("BAD!", []byte{1, 2, 3, 4}, 4, true)

	const rawSize = 4096

	raw := make([]byte, rawSize)
	for i := range raw {
		raw[i] = byte(i / 64)
	}

	var compressor blockCompressor

	block, _, err := compressor.compressBlock(nil, raw, normalizedCompressionOptions{
		mode:      CompressionLZ4,
		minRatio:  1.0 / 0.85,
		chunkSize: ChunkSize,
	})
	if err == nil {
		f.Add(block.Magic, block.Data, len(raw), false)

		if block.Magic == BlockMagicLZ4 {
			prefix := binary.LittleEndian.AppendUint32(nil, rawSize)
			f.Add(block.Magic, append(prefix, block.Data...), len(raw), true)
		}
	}

	f.Fuzz(func(t *testing.T, magic string, data []byte, expectedSize int, table bool) {
		if len(magic) > 16 || len(data) > 64*1024 {
			t.Skip()
		}

		if expectedSize < 0 || expectedSize > 64*1024 {
			t.Skip()
		}

		block := &Block{
			Magic: magic,
			Size:  int32(len(data)), //nolint:gosec // bounded above.
			Data:  data,
		}

		framing := blockFramingLegacy
		if table {
			framing = blockFramingTable
		}

		_, _ = decompressBlock(nil, block, expectedSize, framing)
	})
}

// FuzzDecodeBounded checks full EDDS decoding with small input and output limits.
func FuzzDecodeBounded(f *testing.F) {
	const (
		inputLimit  = 4 << 10
		pixelsLimit = 16 << 10
	)

	header := makeLZ4FixtureDDS(f, 1, nil, false)
	f.Add(append(bytes.Clone(header), readFixtureCOPY...))
	f.Add(append(header, readFixturePixel...))

	single := makeLZ4FixtureChunk(f, []byte("\x40ABCD"), 0x80)
	f.Add(makeLZ4FixtureDDS(f, 1, single, true))

	first, last := dependentLZ4FixtureChunks(f)
	f.Add(makeLZ4FixtureDDS(f, 5, append(first, last...), true))

	opts := ReadOptions{
		MaxMipMaps:      8,
		MaxInputBytes:   inputLimit,
		MaxBlockBytes:   inputLimit,
		MaxDecodedBytes: pixelsLimit,
		MaxImageBytes:   pixelsLimit,
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > inputLimit {
			t.Skip()
		}

		seekable, seekErr := DecodeWithOptions(bytes.NewReader(data), &opts)
		sequential, streamErr := DecodeWithOptions(bytes.NewBuffer(data), &opts)

		// An end-size check can change which error surfaces on truncated data.
		// Both transports should agree on whether a complete byte slice decodes.
		if (seekErr == nil) != (streamErr == nil) {
			t.Fatalf("seekable: %v; sequential: %v", seekErr, streamErr)
		}

		if seekErr != nil {
			return
		}

		a, aOK := seekable.(*image.NRGBA)
		b, bOK := sequential.(*image.NRGBA)

		if !aOK || !bOK {
			t.Fatalf("decoded image types = %T and %T, want *image.NRGBA", seekable, sequential)
		}

		bounds := a.Bounds()
		if bounds.Empty() ||
			bounds.Dx() > pixelsLimit/4/bounds.Dy() ||
			len(a.Pix) > pixelsLimit ||
			len(b.Pix) > pixelsLimit {
			t.Fatalf("decoded size out of bounds: %v, %d and %d bytes", bounds, len(a.Pix), len(b.Pix))
		}

		if b.Bounds() != bounds || !bytes.Equal(a.Pix, b.Pix) {
			t.Fatalf("decoded pixels differ across transports: %v and %v", bounds, b.Bounds())
		}
	})
}
