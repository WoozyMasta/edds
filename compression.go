// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/pierrec/lz4/v4"
)

const (
	// ChunkSize is the Enfusion chunk size for LZ4 streams.
	ChunkSize = 64 * 1024

	// lz4SizePrefixBytes stores the raw mip size before the chunk stream.
	lz4SizePrefixBytes = 4
	// lz4ChunkHeaderBytes stores the compressed chunk size and flags.
	lz4ChunkHeaderBytes = 4
	// maxCompressedStreamBytes leaves room for the prefix in the signed block size.
	maxCompressedStreamBytes = maxInt32 - lz4SizePrefixBytes
)

const (
	// CompressionDefault preserves legacy Compress bool behavior.
	CompressionDefault CompressionMode = iota
	// CompressionNone stores raw blocks without LZ4 compression.
	CompressionNone
	// CompressionLZ4 uses the fast LZ4 block compressor.
	CompressionLZ4
	// CompressionLZ4HC uses the high-compression LZ4 block compressor.
	CompressionLZ4HC
)

const (
	// blockFramingPrefixless is the chunk stream returned by the compressor.
	blockFramingPrefixless blockFraming = iota
	// blockFramingTable requires the raw-size prefix of an LZ4 block in a table.
	blockFramingTable
	// blockFramingLegacy accepts the optional raw-size prefix of a single block.
	blockFramingLegacy
)

// CompressionMode selects how EDDS block bodies are stored.
type CompressionMode int

// blockFraming describes how a block's compressed data is framed.
type blockFraming uint8

// CompressionOptions configures EDDS block compression.
type CompressionOptions struct {
	// Mode selects compression algorithm. Default preserves legacy Compress behavior.
	Mode CompressionMode
	// HCLevel tunes CompressionLZ4HC. 0 = library default, 1..9 = explicit level.
	HCLevel int
	// MinRatio is the minimum ratio of raw bytes to LZ4 bytes for each chunk
	// and to stored bytes, including framing, for the entire block.
	// Zero uses 1/0.85. Other values must be finite and positive.
	// Values at or below one can allow LZ4 blocks that do not save space.
	MinRatio float64
	// ChunkSize controls LZ4 chunk size. 0 = EDDS default chunk size.
	ChunkSize int
}

// normalizedCompressionOptions contains validated compression settings.
type normalizedCompressionOptions struct {
	mode      CompressionMode
	hcLevel   lz4.CompressionLevel
	minRatio  float64
	chunkSize int
}

// blockCompressor keeps temporary LZ4 buffers for repeated block compression.
type blockCompressor struct {
	compressBuf []byte
}

// blockDecompressor keeps the rolling LZ4 dictionary for repeated block decompression.
type blockDecompressor struct {
	dict []byte
}

// String returns the stable display name for a compression mode.
func (m CompressionMode) String() string {
	switch m {
	case CompressionDefault:
		return "Default"

	case CompressionNone:
		return "None"

	case CompressionLZ4:
		return "LZ4"

	case CompressionLZ4HC:
		return "LZ4HC"

	default:
		return "Unknown"
	}
}

// isValid reports whether the compression mode is a concrete supported mode.
func (m CompressionMode) isValid() bool {
	switch m {
	case CompressionNone, CompressionLZ4, CompressionLZ4HC:
		return true

	default:
		return false
	}
}

// compressionModeFromBool maps the deprecated Compress bool to a concrete mode.
func compressionModeFromBool(compress bool) CompressionMode {
	if compress {
		return CompressionLZ4
	}

	return CompressionNone
}

// normalizeCompressionOptions validates user options and fills default values.
func normalizeCompressionOptions(opts CompressionOptions, compress bool) (normalizedCompressionOptions, error) {
	mode := opts.Mode
	if mode == CompressionDefault {
		mode = compressionModeFromBool(compress)
	}

	if !mode.isValid() {
		return normalizedCompressionOptions{}, ErrInvalidCompressionOptions
	}

	minRatio := opts.MinRatio
	if minRatio == 0 {
		minRatio = 1.0 / 0.85
	}

	if minRatio <= 0 || math.IsNaN(minRatio) || math.IsInf(minRatio, 0) {
		return normalizedCompressionOptions{}, fmt.Errorf(
			"%w: MinRatio must be finite and positive",
			ErrInvalidCompressionOptions,
		)
	}

	chunkSize := opts.ChunkSize
	if chunkSize == 0 {
		chunkSize = ChunkSize
	}

	if chunkSize <= 0 || chunkSize > ChunkSize {
		return normalizedCompressionOptions{}, fmt.Errorf(
			"%w: ChunkSize must be in 1..%d",
			ErrInvalidCompressionOptions, ChunkSize,
		)
	}

	level, err := compressionHCLevel(opts.HCLevel)
	if err != nil {
		return normalizedCompressionOptions{}, err
	}

	if mode != CompressionLZ4HC && opts.HCLevel != 0 {
		return normalizedCompressionOptions{}, fmt.Errorf("%w: HCLevel requires LZ4HC", ErrInvalidCompressionOptions)
	}

	return normalizedCompressionOptions{
		mode:      mode,
		hcLevel:   level,
		minRatio:  minRatio,
		chunkSize: chunkSize,
	}, nil
}

// compressionHCLevel maps public HCLevel integers to lz4 compression levels.
func compressionHCLevel(level int) (lz4.CompressionLevel, error) {
	switch level {
	case 0:
		return 0, nil

	case 1:
		return lz4.Level1, nil

	case 2:
		return lz4.Level2, nil

	case 3:
		return lz4.Level3, nil

	case 4:
		return lz4.Level4, nil

	case 5:
		return lz4.Level5, nil

	case 6:
		return lz4.Level6, nil

	case 7:
		return lz4.Level7, nil

	case 8:
		return lz4.Level8, nil

	case 9:
		return lz4.Level9, nil

	default:
		return 0, fmt.Errorf("%w: HCLevel must be 0..9", ErrInvalidCompressionOptions)
	}
}

// copyBlock creates an uncompressed COPY block for raw data.
func copyBlock(data []byte) (*Block, error) {
	if len(data) > maxInt32 {
		return nil, fmt.Errorf("%w: %d bytes", ErrInputTooLarge, len(data))
	}

	uncompressedSize, err := i32FromInt(len(data))
	if err != nil {
		return nil, err
	}

	return &Block{Magic: BlockMagicCOPY, Size: uncompressedSize, Data: data}, nil
}

// compressBlockWithOptions compresses raw data according to normalized options.
func compressBlockWithOptions(data []byte, opts normalizedCompressionOptions) (*Block, error) {
	if !opts.mode.isValid() {
		return nil, ErrInvalidCompressionOptions
	}

	if opts.mode == CompressionNone {
		return copyBlock(data)
	}

	if len(data) > maxInt32 {
		return nil, fmt.Errorf("%w: %d bytes", ErrInputTooLarge, len(data))
	}

	uncompressedSize, err := i32FromInt(len(data))
	if err != nil {
		return nil, err
	}

	if len(data) < 1024 {
		return copyBlock(data)
	}

	maxCompressedSize := lz4.CompressBlockBound(opts.chunkSize)
	compressBuf := make([]byte, maxCompressedSize)

	var (
		compressedData []byte
		fastCompressor lz4.Compressor
		hcCompressor   *lz4.CompressorHC
	)

	if opts.mode == CompressionLZ4HC && opts.hcLevel != 0 {
		hcCompressor = &lz4.CompressorHC{Level: opts.hcLevel}
	}

	for i := 0; i < len(data); {
		end := i + min(opts.chunkSize, len(data)-i)
		srcChunk := data[i:end]
		isLast := end == len(data)

		var (
			cn  int
			err error
		)

		switch opts.mode {
		case CompressionLZ4:
			cn, err = fastCompressor.CompressBlock(srcChunk, compressBuf)

		case CompressionLZ4HC:
			if hcCompressor != nil {
				cn, err = hcCompressor.CompressBlock(srcChunk, compressBuf)
			} else {
				cn, err = lz4.CompressBlockHC(srcChunk, compressBuf, 0, nil, nil)
			}
		}

		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrLZ4Compress, err)
		}

		if cn == 0 || float64(len(srcChunk))/float64(cn) < opts.minRatio {
			return copyBlock(data)
		}

		if err := validateCompressedChunk(len(compressedData), cn); err != nil {
			return nil, err
		}

		if i == 0 {
			// A block that falls back at the first chunk needs no stream buffer.
			compressedData = make([]byte, 0, compressedStreamCapacity(len(data), opts.chunkSize, opts.minRatio))
		}

		// EDDS stores each LZ4 chunk as a 24-bit compressed size plus flags.
		compressedData = append(compressedData, byte(cn), byte(cn>>8), byte(cn>>16))
		if isLast {
			compressedData = append(compressedData, 0x80)
		} else {
			compressedData = append(compressedData, 0x00)
		}

		compressedData = append(compressedData, compressBuf[:cn]...)
		i = end
	}

	storedSize := lz4SizePrefixBytes + len(compressedData)
	if float64(len(data))/float64(storedSize) < opts.minRatio {
		return copyBlock(data)
	}

	size, err := i32FromInt(storedSize)
	if err != nil {
		return nil, err
	}

	return &Block{
		Magic:            BlockMagicLZ4,
		Size:             size,
		UncompressedSize: uncompressedSize,
		Data:             compressedData,
	}, nil
}

// compressBlock compresses raw data into dst when possible
// and returns the retained output buffer.
func (c *blockCompressor) compressBlock(dst, data []byte, opts normalizedCompressionOptions) (*Block, []byte, error) {
	if !opts.mode.isValid() {
		return nil, dst, ErrInvalidCompressionOptions
	}

	if opts.mode == CompressionNone {
		block, err := copyBlock(data)

		return block, dst, err
	}

	if len(data) > maxInt32 {
		return nil, dst, fmt.Errorf("%w: %d bytes", ErrInputTooLarge, len(data))
	}

	uncompressedSize, err := i32FromInt(len(data))
	if err != nil {
		return nil, dst, err
	}

	if len(data) < 1024 {
		block, err := copyBlock(data)

		return block, dst, err
	}

	dst = dst[:0]

	maxCompressedSize := lz4.CompressBlockBound(opts.chunkSize)
	if cap(c.compressBuf) < maxCompressedSize {
		c.compressBuf = make([]byte, maxCompressedSize)
	}

	compressBuf := c.compressBuf[:maxCompressedSize]

	var (
		fastCompressor lz4.Compressor
		hcCompressor   *lz4.CompressorHC
	)

	if opts.mode == CompressionLZ4HC && opts.hcLevel != 0 {
		hcCompressor = &lz4.CompressorHC{Level: opts.hcLevel}
	}

	for i := 0; i < len(data); {
		end := i + min(opts.chunkSize, len(data)-i)
		srcChunk := data[i:end]
		isLast := end == len(data)

		var (
			cn  int
			err error
		)

		switch opts.mode {
		case CompressionLZ4:
			cn, err = fastCompressor.CompressBlock(srcChunk, compressBuf)

		case CompressionLZ4HC:
			if hcCompressor != nil {
				cn, err = hcCompressor.CompressBlock(srcChunk, compressBuf)
			} else {
				cn, err = lz4.CompressBlockHC(srcChunk, compressBuf, 0, nil, nil)
			}
		}

		if err != nil {
			return nil, dst, fmt.Errorf("%w: %w", ErrLZ4Compress, err)
		}

		if cn == 0 || float64(len(srcChunk))/float64(cn) < opts.minRatio {
			block, err := copyBlock(data)

			return block, dst, err
		}

		if err := validateCompressedChunk(len(dst), cn); err != nil {
			return nil, dst, err
		}

		if i == 0 {
			capacity := compressedStreamCapacity(len(data), opts.chunkSize, opts.minRatio)
			if cap(dst) < capacity {
				dst = make([]byte, 0, capacity)
			}
		}

		// EDDS stores each LZ4 chunk as a 24-bit compressed size plus flags.
		dst = append(dst, byte(cn), byte(cn>>8), byte(cn>>16))
		if isLast {
			dst = append(dst, 0x80)
		} else {
			dst = append(dst, 0x00)
		}

		dst = append(dst, compressBuf[:cn]...)
		i = end
	}

	storedSize := lz4SizePrefixBytes + len(dst)
	if float64(len(data))/float64(storedSize) < opts.minRatio {
		block, err := copyBlock(data)

		return block, dst, err
	}

	size, err := i32FromInt(storedSize)
	if err != nil {
		return nil, dst, err
	}

	return &Block{
		Magic:            BlockMagicLZ4,
		Size:             size,
		UncompressedSize: uncompressedSize,
		Data:             dst,
	}, dst, nil
}

// compressedStreamCapacity estimates the final LZ4 chunk-stream size.
func compressedStreamCapacity(dataLen, chunkSize int, minRatio float64) int {
	if dataLen <= 0 || chunkSize <= 0 {
		return 0
	}

	targetRatio := max(minRatio, 2.0)
	limit := min(dataLen, maxCompressedStreamBytes)
	chunks, tail := dataLen/chunkSize, dataLen%chunkSize
	fullChunk := int(float64(chunkSize)/targetRatio) + lz4ChunkHeaderBytes + 1

	// Bound the product before multiplication, even when dataLen is MaxInt.
	if chunks > limit/fullChunk {
		return limit
	}

	capacity := chunks * fullChunk

	if tail > 0 {
		tailCapacity := int(float64(tail)/targetRatio) + lz4ChunkHeaderBytes + 1
		capacity += min(tailCapacity, limit-capacity)
	}

	return capacity
}

// validateCompressedChunk checks the chunk and prefixed block size before the stream grows.
func validateCompressedChunk(streamSize, chunkSize int) error {
	if chunkSize > 0x7fffff {
		return fmt.Errorf("%w: %d", ErrChunkTooLarge, chunkSize)
	}

	if streamSize > maxCompressedStreamBytes-lz4ChunkHeaderBytes-chunkSize {
		return fmt.Errorf(
			"%w: %d stream bytes and %d chunk bytes plus framing",
			ErrCompressedDataTooLarge, streamSize, chunkSize,
		)
	}

	return nil
}

// decompressBlock inflates an EDDS block into raw data.
func decompressBlock(block *Block, targetSize int, framing blockFraming) ([]byte, error) {
	var d blockDecompressor

	return d.decompressBlock(nil, block, targetSize, framing)
}

// decompressBlock inflates block into dst when possible
// and preserves the LZ4 dictionary buffer.
func (d *blockDecompressor) decompressBlock(
	dst []byte,
	block *Block,
	targetSize int,
	framing blockFraming,
) ([]byte, error) {
	if block.Magic == BlockMagicCOPY {
		if len(block.Data) != targetSize {
			return nil, fmt.Errorf(
				"%w: expected %d, got %d",
				ErrCopySizeMismatch, targetSize, len(block.Data),
			)
		}

		out := ensureLen(dst, len(block.Data))
		copy(out, block.Data)

		return out, nil
	}

	if block.Magic != BlockMagicLZ4 {
		return nil, fmt.Errorf("%w: %q", ErrUnknownBlockMagic, block.Magic)
	}

	if targetSize <= 0 {
		return nil, fmt.Errorf("%w: %d", ErrInvalidTargetSize, targetSize)
	}

	data := block.Data

	switch framing {
	case blockFramingTable:
		if len(data) < 4 {
			return nil, fmt.Errorf(
				"%w: LZ4 size prefix needs 4 bytes, have %d",
				ErrChunkStreamTruncated, len(data),
			)
		}

		size := binary.LittleEndian.Uint32(data[:4])
		if size == 0 {
			return nil, fmt.Errorf("%w: LZ4 size prefix is zero", ErrInvalidTargetSize)
		}

		if int64(size) != int64(targetSize) {
			return nil, fmt.Errorf(
				"%w: expected %d, LZ4 size prefix %d",
				ErrDecodedSizeMismatch, targetSize, size,
			)
		}

		data = data[4:]

	case blockFramingLegacy:
		// Prefer a prefix when the size matches and the existing chunk probe recognizes it.
		if len(data) >= 8 && int64(binary.LittleEndian.Uint32(data[:4])) == int64(targetSize) {
			c0 := int(data[4]) | (int(data[5]) << 8) | (int(data[6]) << 16)
			if c0 > 0 && c0 < (1<<20) {
				data = data[4:]
			}
		}

		if err := validateLegacyChunkStream(data, targetSize); err != nil {
			return nil, err
		}

	case blockFramingPrefixless:
		// The compressor returns only the chunk stream.
	}

	const dictCap = 64 * 1024

	var dict, target []byte

	dictSize := 0
	outIdx := 0
	offset := 0

	for {
		remainingData := len(data) - offset
		if remainingData < 4 {
			return nil, fmt.Errorf("%w: need 4 bytes header, have %d", ErrChunkStreamTruncated, remainingData)
		}

		cSize := int(data[offset]) | (int(data[offset+1]) << 8) | (int(data[offset+2]) << 16)
		flags := data[offset+3]
		offset += 4

		if (flags &^ 0x80) != 0 {
			return nil, fmt.Errorf("%w: 0x%02x", ErrUnknownLZ4Flags, flags)
		}

		remainingData = len(data) - offset
		if cSize <= 0 || cSize > remainingData {
			return nil, fmt.Errorf("%w: %d (remaining %d)", ErrInvalidChunkSize, cSize, remainingData)
		}

		if target == nil {
			// A continuation needs a complete header after the first chunk.
			if (flags&0x80) == 0 && len(data)-offset < 4 {
				return nil, fmt.Errorf(
					"%w: need 4 bytes header, have %d",
					ErrChunkStreamTruncated, len(data)-offset,
				)
			}

			// A single final chunk cannot produce more than one chunk of output.
			if (flags&0x80) != 0 && targetSize > ChunkSize {
				return nil, fmt.Errorf(
					"%w: expected %d, final chunk limit %d",
					ErrDecodedSizeMismatch, targetSize, ChunkSize,
				)
			}

			if cap(d.dict) < dictCap {
				d.dict = make([]byte, dictCap)
			}

			dict = d.dict[:dictCap]
			target = ensureLen(dst, targetSize)
		}

		compressed := data[offset : offset+cSize]
		offset += cSize

		remaining := targetSize - outIdx
		if remaining <= 0 {
			return nil, ErrDecodeOverrun
		}

		want := min(ChunkSize, remaining)
		dst := target[outIdx : outIdx+want]

		n, err := lz4.UncompressBlockWithDict(compressed, dst, dict[:dictSize])
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrLZ4Decode, err)
		}

		if n <= 0 {
			return nil, fmt.Errorf("%w: LZ4 chunk produced no output", ErrDecodedSizeMismatch)
		}

		outIdx += n

		decoded := target[outIdx-n : outIdx]
		// LZ4 block mode uses the previous 64 KiB of decoded bytes as dictionary.
		if len(decoded) >= dictCap {
			copy(dict, decoded[len(decoded)-dictCap:])

			dictSize = dictCap
		} else {
			avail := dictCap - dictSize
			if len(decoded) <= avail {
				copy(dict[dictSize:], decoded)

				dictSize += len(decoded)
			} else {
				shift := len(decoded) - avail
				copy(dict, dict[shift:dictSize])
				copy(dict[dictCap-len(decoded):], decoded)

				dictSize = dictCap
			}
		}

		if (flags & 0x80) != 0 {
			break
		}
	}

	if outIdx != targetSize {
		return nil, fmt.Errorf("%w: expected %d, got %d", ErrDecodedSizeMismatch, targetSize, outIdx)
	}

	if offset != len(data) {
		return nil, fmt.Errorf("%w: %d bytes left after decode", ErrBlockLengthMismatch, len(data)-offset)
	}

	return target, nil
}

// validateLegacyChunkStream checks complete framing before trying to decode a single block.
func validateLegacyChunkStream(data []byte, targetSize int) error {
	// Each decoded chunk must produce at least one byte and at most ChunkSize.
	minChunks := 1 + (targetSize-1)/ChunkSize

	for chunks := 1; len(data) >= 4; chunks++ {
		header := binary.LittleEndian.Uint32(data)
		size := int(header & 0x00ffffff)
		flags := header >> 24
		data = data[4:]

		if (flags &^ 0x80) != 0 {
			return ErrUnknownLZ4Flags
		}

		if size == 0 || size > len(data) {
			return ErrInvalidChunkSize
		}

		if chunks > targetSize {
			return ErrDecodeOverrun
		}

		data = data[size:]

		if (flags & 0x80) == 0 {
			continue
		}

		if chunks < minChunks {
			return ErrDecodedSizeMismatch
		}

		if len(data) != 0 {
			return ErrBlockLengthMismatch
		}

		return nil
	}

	return ErrChunkStreamTruncated
}

// ensureLen returns b resized to n, allocating only when capacity is insufficient.
func ensureLen(b []byte, n int) []byte {
	if cap(b) < n {
		return make([]byte, n)
	}

	return b[:n]
}
