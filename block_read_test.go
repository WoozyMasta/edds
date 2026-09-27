// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"bytes"
	"errors"
	"image/color"
	"io"
	"testing"
)

// TestReadBlockBodyTruncated keeps read requests and buffer capacity bounded on short input.
func TestReadBlockBodyTruncated(t *testing.T) {
	t.Parallel()

	const declaredSize = 1 << 20

	for _, tc := range []struct {
		name string
		size int
		err  error
		want error
	}{
		{name: "empty", err: io.EOF, want: io.EOF},
		{name: "partial", size: 3, err: io.EOF, want: io.ErrUnexpectedEOF},
		{name: "error-with-data", size: 32 << 10, err: io.ErrClosedPipe, want: io.ErrClosedPipe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remaining := tc.size
			maxRequest := 0
			source := budgetReaderFunc(func(p []byte) (int, error) {
				maxRequest = max(maxRequest, len(p))
				n := min(remaining, len(p))
				remaining -= n

				for i := range n {
					p[i] = 'x'
				}

				if remaining == 0 {
					return n, tc.err
				}

				return n, nil
			})

			h := blockHeader{Magic: BlockMagicLZ4, Size: declaredSize}
			block, data, err := readBlockBodyInto(nil, source, h, false)

			if block != nil || !errors.Is(err, ErrBlockBodyRead) || !errors.Is(err, tc.want) {
				t.Errorf("block = %v, error = %v, want %v", block, err, tc.want)
			}

			if maxRequest > 32<<10 || cap(data) > 32<<10 || len(data) != tc.size {
				t.Errorf("requested %d bytes, buffer len=%d cap=%d after %d bytes received",
					maxRequest, len(data), cap(data), tc.size)
			}
		})
	}
}

// TestReadBlockBodyReuse checks staged growth, owned capacity reuse and exact body reads.
func TestReadBlockBodyReuse(t *testing.T) {
	t.Parallel()

	payload := bytes.Repeat([]byte(readFixturePixel), 32<<10)
	input := append(bytes.Clone(payload), "tail"...)
	h := blockHeader{Magic: BlockMagicCOPY, Size: 128 << 10}

	var dst []byte

	for range 2 {
		source := bytes.NewReader(input)

		block, data, err := readBlockBodyInto(dst, source, h, false)
		if err != nil {
			t.Fatalf("read full body: %v", err)
		}

		if !bytes.Equal(block.Data, payload) || source.Len() != len("tail") {
			t.Errorf("body differs or trailing bytes consumed")
		}

		if cap(data) != len(payload) {
			t.Errorf("retained capacity = %d, want %d", cap(data), len(payload))
		}

		if len(dst) > 0 && &dst[0] != &data[0] {
			t.Errorf("buffer was replaced despite sufficient capacity")
		}

		dst = data
	}
}

// TestReadTruncatedBlockDecoderReuse checks bounded short reads and recovery in a reused decoder.
func TestReadTruncatedBlockDecoderReuse(t *testing.T) {
	t.Parallel()

	header := newReadFixtureHeader(t)
	truncated := makeReadFixture(t, header, nil, "LZ4 \x00\x00\x10\x00bad")
	valid := makeReadFixture(t, header, nil, readFixtureCOPY)
	decoder := NewDecoder()
	readSizes := 0
	shortSource := bytes.NewReader(truncated)
	sequential := budgetReaderFunc(func(p []byte) (int, error) {
		readSizes = max(readSizes, len(p))

		return shortSource.Read(p)
	})

	for _, input := range []io.Reader{
		sequential,
		&budgetNoEndSeeker{Reader: bytes.NewReader(truncated)},
		bytes.NewReader(truncated),
	} {
		if _, err := decoder.Decode(input); !errors.Is(err, ErrReadBlockBody) ||
			!errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%T truncated decode = %v, want block read error and unexpected EOF", input, err)
		}

		img, err := decoder.Decode(bytes.NewBuffer(valid))
		if err != nil {
			t.Fatalf("decode after truncation: %v", err)
		}

		want := color.NRGBA{R: 'C', G: 'B', B: 'A', A: 'D'}
		if got := img.At(0, 0); got != want {
			t.Errorf("decoded pixel = %v, want %v", got, want)
		}
	}

	if readSizes > 32<<10 {
		t.Errorf("sequential decoder requested %d bytes from short input", readSizes)
	}
}

// TestDecompressRejectsFramingBeforeAllocating checks rejection before installing decode buffers.
func TestDecompressRejectsFramingBeforeAllocating(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		data    string
		want    error
		framing blockFraming
	}{
		{
			data: "\x01\x00",
			want: ErrChunkStreamTruncated,
		},
		{
			data:    "\x00\x00\x10\x00\x02\x00\x00\x80\x00",
			want:    ErrInvalidChunkSize,
			framing: blockFramingTable,
		},
		{
			data: "\x01\x00\x00\x81\x00",
			want: ErrUnknownLZ4Flags,
		},
		{
			data: "\x01\x00\x00\x00\x00",
			want: ErrChunkStreamTruncated,
		},
		{
			data: "\x01\x00\x00\x80\x00",
			want: ErrDecodedSizeMismatch,
		},
		{
			data:    "\x05\x00\x00\x00\x40ABCD\x02\x00\x00\x80\x00",
			want:    ErrInvalidChunkSize,
			framing: blockFramingLegacy,
		},
	} {
		var decoder blockDecompressor

		_, err := decoder.decompressBlock(nil, &Block{
			Magic: BlockMagicLZ4,
			Data:  []byte(tc.data),
		}, 1<<20, tc.framing)
		if !errors.Is(err, tc.want) || cap(decoder.dict) != 0 {
			t.Errorf("framing %x: error = %v, want %v, dictionary cap = %d",
				tc.data, err, tc.want, cap(decoder.dict))
		}
	}
}
