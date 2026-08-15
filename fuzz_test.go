// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"bytes"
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

// FuzzDecompressBlock varies the block marker, payload, and expected output length
// with the payload length and expected output length each capped at 64 KiB.
func FuzzDecompressBlock(f *testing.F) {
	f.Add(BlockMagicCOPY, []byte{}, 0)
	f.Add(BlockMagicCOPY, []byte{1, 2, 3}, 3)
	f.Add(BlockMagicCOPY, []byte{1, 2, 3}, 2)
	f.Add(BlockMagicLZ4, []byte{}, 16)
	f.Add("BAD!", []byte{1, 2, 3, 4}, 4)

	raw := make([]byte, 4096)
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
		f.Add(block.Magic, block.Data, len(raw))
	}

	f.Fuzz(func(t *testing.T, magic string, data []byte, expectedSize int) {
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

		var decompressor blockDecompressor

		_, _ = decompressor.decompressBlock(nil, block, expectedSize)
	})
}
