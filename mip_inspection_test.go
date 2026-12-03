// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"bytes"
	"os"
	"testing"
)

// TestInspectMipOrder checks metadata and decoding against the reversed block table.
func TestInspectMipOrder(t *testing.T) {
	raw, err := os.ReadFile("testdata/corpus/mip-grid-256.edds")
	if err != nil {
		t.Fatal(err)
	}

	meta, err := DecodeMetadata(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}

	if len(meta.Mips) < 2 || meta.Mips[0].Width != 256 || meta.Mips[1].Width != 128 ||
		meta.Mips[1].EncodedSize == 0 {
		t.Fatalf("unexpected EDDS levels: %+v", meta.Mips)
	}

	for _, level := range []int{0, len(meta.Mips) - 1} {
		image, err := DecodeMip(bytes.NewReader(raw), level, nil)
		if err != nil {
			t.Fatal(err)
		}

		if image.Bounds().Dx() != meta.Mips[level].Width || image.Bounds().Dy() != meta.Mips[level].Height {
			t.Fatalf("mip %d dimensions: %v", level, image.Bounds())
		}
	}

	if _, err := DecodeMip(bytes.NewReader(raw), len(meta.Mips), nil); err == nil {
		t.Fatal("accepted a level past the mip chain")
	}
}
