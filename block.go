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

	// blockTableFieldBytes is the width of both magic and size fields.
	blockTableFieldBytes = 4
	// blockTableEntryBytes is the total width of one on-disk descriptor.
	blockTableEntryBytes = 2 * blockTableFieldBytes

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

// writeBlockTable serializes validated descriptors from smallest to largest mip.
func writeBlockTable(w io.Writer, blocks []*Block) error {
	if len(blocks) == 0 {
		return nil
	}

	data := make([]byte, len(blocks)*blockTableEntryBytes)
	for i, block := range blocks {
		offset := (len(blocks) - 1 - i) * blockTableEntryBytes
		entry := data[offset : offset+blockTableEntryBytes]
		copy(entry[:blockTableFieldBytes], block.Magic)
		// #nosec G115 -- Block size is validated.
		binary.LittleEndian.PutUint32(entry[blockTableFieldBytes:], uint32(block.Size))
	}

	n, err := w.Write(data)

	err = blockWriteError(n, len(data), err)
	if err == nil {
		return nil
	}

	// Report the first unwritten field, or the last field if all bytes were accepted.
	offset := min(n, len(data)-1)
	index := len(blocks) - 1 - offset/blockTableEntryBytes

	if offset%blockTableEntryBytes < blockTableFieldBytes {
		return fmt.Errorf("%w: mipmap %d: %w", ErrWriteBlockMagic, index, err)
	}

	return fmt.Errorf("%w: mipmap %d: %w", ErrWriteBlockSize, index, err)
}

// writeBlockData writes a block payload without its block table entry.
func writeBlockData(w io.Writer, block *Block) error {
	payloadErr := ErrWriteBlockPayload

	if block.Magic == BlockMagicLZ4 {
		var prefix [lz4SizePrefixBytes]byte

		// #nosec G115 -- The uncompressed block size is validated.
		binary.LittleEndian.PutUint32(prefix[:], uint32(block.UncompressedSize))

		n, err := w.Write(prefix[:])
		if err := blockWriteError(n, len(prefix), err); err != nil {
			return fmt.Errorf("%w: %w", ErrWriteUncompressedSize, err)
		}

		payloadErr = ErrWriteChunkStream
	}

	n, err := w.Write(block.Data)
	if err := blockWriteError(n, len(block.Data), err); err != nil {
		return fmt.Errorf("%w: %w", payloadErr, err)
	}

	return nil
}

// blockWriteError reports incomplete writes while preserving errors from the writer.
func blockWriteError(n, size int, err error) error {
	if err == nil && n != size {
		return io.ErrShortWrite
	}

	return err
}

// readBlockTableInto reads block headers into a reusable slice.
func readBlockTableInto(dst []blockHeader, r io.Reader, mipMapCount uint32) ([]blockHeader, error) {
	if mipMapCount > defaultMaxReadMipMaps {
		return nil, fmt.Errorf("%w: mipmaps %d exceeds %d", ErrReadLimitExceeded, mipMapCount, defaultMaxReadMipMaps)
	}

	hdrs := ensureBlockHeaderSlots(dst, int(mipMapCount))[:0]
	data := make([]byte, int(mipMapCount)*blockTableEntryBytes)
	read := 0

	for read < len(data) {
		n, readErr := readWithProgress(r, data[read:])
		read += n

		// Check available descriptors before asking for more data or reporting a short read.
		for len(hdrs) < read/blockTableEntryBytes {
			index := len(hdrs)
			offset := index * blockTableEntryBytes

			entry, err := parseBlockTableEntry(data[offset:offset+blockTableEntryBytes], index)
			if err != nil {
				return nil, err
			}

			hdrs = append(hdrs, entry)
		}

		// A full field takes precedence over an error returned with its final bytes.
		if readErr != nil && (n == 0 || read%blockTableFieldBytes != 0) {
			return nil, blockTableReadError(read, readErr)
		}
	}

	return hdrs, nil
}

// parseBlockTableEntry validates a complete descriptor and decodes its signed size.
func parseBlockTableEntry(data []byte, index int) (blockHeader, error) {
	var magic string

	switch [4]byte(data[:blockTableFieldBytes]) {
	case [4]byte{'C', 'O', 'P', 'Y'}:
		magic = BlockMagicCOPY

	case [4]byte{'L', 'Z', '4', ' '}:
		magic = BlockMagicLZ4

	default:
		return blockHeader{}, fmt.Errorf("%w: %d: %q", ErrBlockTableUnknownMagic, index, data[:blockTableFieldBytes])
	}

	size := int32(binary.LittleEndian.Uint32(data[blockTableFieldBytes:])) // #nosec G115 -- Read the signed wire value.
	if size < 0 {
		return blockHeader{}, fmt.Errorf("%w: %d: %d", ErrBlockTableInvalidSize, index, size)
	}

	return blockHeader{Magic: magic, Size: size}, nil
}

// blockTableReadError attributes a short read to the same field as separate ReadFull calls.
func blockTableReadError(read int, err error) error {
	//nolint:errorlint // io.ReadFull converts only bare EOF after reading a partial field.
	if read%blockTableFieldBytes != 0 && err == io.EOF {
		err = io.ErrUnexpectedEOF
	}

	index := read / blockTableEntryBytes
	if read%blockTableEntryBytes < blockTableFieldBytes {
		return fmt.Errorf("%w: %d: %w", ErrBlockTableMagicRead, index, err)
	}

	return fmt.Errorf("%w: %d: %w", ErrBlockTableSizeRead, index, err)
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
