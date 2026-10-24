// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	// BlockMagicCOPY marks an uncompressed block.
	BlockMagicCOPY = "COPY"
	// BlockMagicLZ4 marks an LZ4-compressed block.
	BlockMagicLZ4 = "LZ4 "

	// initialBlockReadBytes caps allocation before receiving an unverified body.
	initialBlockReadBytes = 32 << 10
)

// Block represents one mipmap block body.
type Block struct {
	Magic            string // COPY or LZ4
	Data             []byte // compressed or uncompressed data
	Size             int32  // compressed size
	UncompressedSize int32  // uncompressed size
}

// blockHeader represents one mipmap block table entry.
type blockHeader struct {
	Magic string // COPY or LZ4
	Size  int32  // compressed size
}

// lz4BlockReader tracks the declared body boundary and the first incomplete read.
type lz4BlockReader struct {
	r         io.Reader // source positioned at the LZ4 body
	err       error     // transport error before the body is complete
	remaining int       // body bytes still unread
}

// writeBlockData writes a block payload without its block table entry.
func writeBlockData(w io.Writer, block *Block) error {
	if block.Magic == BlockMagicLZ4 {
		if err := binary.Write(w, binary.LittleEndian, block.UncompressedSize); err != nil {
			return fmt.Errorf("%w: %w", ErrWriteUncompressedSize, err)
		}

		if _, err := w.Write(block.Data); err != nil {
			return fmt.Errorf("%w: %w", ErrWriteChunkStream, err)
		}

		return nil
	}

	if _, err := w.Write(block.Data); err != nil {
		return fmt.Errorf("%w: %w", ErrWriteBlockPayload, err)
	}

	return nil
}

// readBlockTableInto reads block headers into a reusable slice.
func readBlockTableInto(dst []blockHeader, r io.Reader, mipMapCount uint32) ([]blockHeader, error) {
	hdrs := ensureBlockHeaderSlots(dst, int(mipMapCount))[:0]
	for i := range mipMapCount {
		var magicBytes [4]byte

		if _, err := io.ReadFull(r, magicBytes[:]); err != nil {
			return nil, fmt.Errorf("%w: %d: %w", ErrBlockTableMagicRead, i, err)
		}

		var magic string

		switch magicBytes {
		case [4]byte{'C', 'O', 'P', 'Y'}:
			magic = BlockMagicCOPY

		case [4]byte{'L', 'Z', '4', ' '}:
			magic = BlockMagicLZ4

		default:
			// Keep the original bytes in the error path without allocating for known magic values.
			magic = string(magicBytes[:])
		}

		var size int32

		if err := binary.Read(r, binary.LittleEndian, &size); err != nil {
			return nil, fmt.Errorf("%w: %d: %w", ErrBlockTableSizeRead, i, err)
		}

		if magic != BlockMagicCOPY && magic != BlockMagicLZ4 {
			return nil, fmt.Errorf("%w: %d: %q", ErrBlockTableUnknownMagic, i, magic)
		}

		if size < 0 {
			return nil, fmt.Errorf("%w: %d: %d", ErrBlockTableInvalidSize, i, size)
		}

		hdrs = append(hdrs, blockHeader{Magic: magic, Size: size})
	}

	return hdrs, nil
}

// readBlockBodyInto reads one block body into a reusable buffer.
// Without a verified size, new capacity grows as bytes arrive.
func readBlockBodyInto(dst []byte, r io.Reader, h blockHeader, sizeVerified bool) (*Block, []byte, error) {
	if h.Size < 0 {
		return nil, dst, fmt.Errorf("%w: %d", ErrBlockBodyInvalidSize, h.Size)
	}

	size := int(h.Size)

	var (
		data []byte
		err  error
	)

	if sizeVerified || size <= cap(dst) || size <= initialBlockReadBytes {
		data = ensureLen(dst, size)
		n, readErr := io.ReadFull(r, data)
		data, err = data[:n], readErr
	} else {
		data, err = readBlockBodyStaged(dst, r, size)
	}

	if err != nil {
		return nil, data, fmt.Errorf("%w: %s: %w", ErrBlockBodyRead, h.Magic, err)
	}

	return &Block{Magic: h.Magic, Size: h.Size, Data: data}, data, nil
}

// readBlockBodyStaged grows a short buffer only after filling its current capacity.
func readBlockBodyStaged(dst []byte, r io.Reader, size int) ([]byte, error) {
	data := dst[:cap(dst)]
	read := 0

	for read < size {
		if read == len(data) {
			// Limit growth by the received bytes and the remaining size.
			growth := min(size-read, max(read, initialBlockReadBytes))
			next := make([]byte, read+growth)
			copy(next, data)

			data = next
		}

		n, err := readWithProgress(r, data[read:])
		read += n

		if err != nil && read < size {
			if read > 0 && errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}

			return data[:read], err
		}
	}

	return data, nil
}

// Read keeps per-chunk reads inside the body and remembers errors between chunks.
func (r *lz4BlockReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}

	if r.remaining == 0 {
		return 0, io.EOF
	}

	n, err := r.r.Read(p[:min(len(p), r.remaining)])
	r.remaining -= n

	if err != nil && r.remaining != 0 {
		r.err = err
	}

	return n, err
}

// ensureBlockHeaderSlots returns slots resized to n, allocating only when capacity is insufficient.
func ensureBlockHeaderSlots(slots []blockHeader, n int) []blockHeader {
	if cap(slots) < n {
		next := make([]blockHeader, n)
		copy(next, slots)

		return next
	}

	return slots[:n]
}
