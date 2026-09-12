// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"os"

	"github.com/woozymasta/bcn"
)

// WriteOptions configures fully customizable EDDS writing.
type WriteOptions struct {
	// EncodeOptions are passed directly to BCn encoder (quality/workers/etc.).
	EncodeOptions *bcn.EncodeOptions
	// Compression configures EDDS block compression.
	Compression CompressionOptions
	// Format selects output texture format.
	Format bcn.Format
	// MaxMipMaps limits written mipmaps. Values at or below zero write the full chain.
	MaxMipMaps int
	// SwizzleProfile transforms channels before encoding. Zero leaves channels unchanged.
	// The profile is not stored in EDDS metadata and is not applied while reading.
	SwizzleProfile SwizzleProfile
	// Compress controls EDDS block compression (LZ4 if true, COPY if false).
	//
	// Deprecated: use Compression.Mode.
	Compress bool
}

// Encoder encodes EDDS streams while reusing internal buffers across calls.
// An Encoder is NOT safe for concurrent use; create one per worker goroutine.
type Encoder struct {
	mips          []*image.NRGBA
	swizzledMips  []*image.NRGBA
	payloads      [][]byte
	blockPayloads [][]byte
	blocks        []*Block
	compressor    blockCompressor
}

// Write writes an EDDS file with a full mip chain.
func Write(img image.Image, path string) error {
	return WriteWithOptions(img, path, nil)
}

// WriteWithMipmaps writes an EDDS file with a mipmap limit.
// maxMipMaps=0 means full chain.
func WriteWithMipmaps(img image.Image, path string, maxMipMaps int) error {
	return writeWithOptions(img, path, &WriteOptions{
		Format:     bcn.FormatBGRA8,
		MaxMipMaps: maxMipMaps,
		Compress:   true,
	})
}

// WriteWithFormat writes an EDDS file with the requested format.
// maxMipMaps=0 means full chain.
func WriteWithFormat(img image.Image, path string, format bcn.Format, maxMipMaps int) error {
	return writeWithOptions(img, path, &WriteOptions{
		Format:     format,
		MaxMipMaps: maxMipMaps,
		Compress:   true,
	})
}

// WriteWithFormatAndCompression writes an EDDS file with the requested format.
// maxMipMaps=0 means full chain. compress=false stores COPY blocks.
func WriteWithFormatAndCompression(
	img image.Image,
	path string,
	format bcn.Format,
	maxMipMaps int,
	compress bool,
) error {
	return writeWithOptions(img, path, &WriteOptions{
		Format:     format,
		MaxMipMaps: maxMipMaps,
		Compress:   compress,
	})
}

// WriteWithOptions writes EDDS with fully customizable options.
// Nil opts uses defaults: BGRA8, full mip chain, LZ4 compression.
func WriteWithOptions(img image.Image, path string, opts *WriteOptions) error {
	return writeWithOptions(img, path, opts)
}

// Encode writes an EDDS stream with default options.
func Encode(w io.Writer, img image.Image) error {
	return NewEncoder().Encode(w, img)
}

// EncodeWithOptions writes an EDDS stream with fully customizable options.
func EncodeWithOptions(w io.Writer, img image.Image, opts *WriteOptions) error {
	return NewEncoder().EncodeWithOptions(w, img, opts)
}

// EncodeFromBlocks writes an EDDS stream from pre-encoded mip payloads.
// The mipmaps slice must be ordered from largest to smallest.
func EncodeFromBlocks(w io.Writer, format bcn.Format, width, height int, mipmaps [][]byte) error {
	compression, err := normalizeCompressionOptions(
		CompressionOptions{Mode: CompressionLZ4},
		true)
	if err != nil {
		return err
	}

	return NewEncoder().writeFromBlocks(w, format, width, height, mipmaps, compression)
}

// EncodeFromBlocksWithCompression writes an EDDS stream from pre-encoded mip payloads.
// The mipmaps slice must be ordered from largest to smallest.
// compress=false stores COPY blocks (no LZ4).
func EncodeFromBlocksWithCompression(
	w io.Writer,
	format bcn.Format,
	width, height int,
	mipmaps [][]byte,
	compress bool,
) error {
	compression, err := normalizeCompressionOptions(
		CompressionOptions{Mode: compressionModeFromBool(compress)},
		compress)
	if err != nil {
		return err
	}

	return NewEncoder().writeFromBlocks(w, format, width, height, mipmaps, compression)
}

// EncodeFromBlocksWithCompressionOptions writes an EDDS stream
// from pre-encoded mip payloads.
// The mipmaps slice must be ordered from largest to smallest.
func EncodeFromBlocksWithCompressionOptions(
	w io.Writer,
	format bcn.Format,
	width, height int,
	mipmaps [][]byte,
	compressionOpts CompressionOptions,
) error {
	compression, err := normalizeCompressionOptions(compressionOpts, true)
	if err != nil {
		return err
	}

	return NewEncoder().writeFromBlocks(w, format, width, height, mipmaps, compression)
}

// NewEncoder returns a ready-to-use Encoder.
func NewEncoder() *Encoder {
	return &Encoder{}
}

// Encode writes an EDDS stream with default options.
func (e *Encoder) Encode(w io.Writer, img image.Image) error {
	return e.EncodeWithOptions(w, img, nil)
}

// EncodeWithOptions writes an EDDS stream with fully customizable options.
func (e *Encoder) EncodeWithOptions(w io.Writer, img image.Image, opts *WriteOptions) error {
	return e.writeWithOptions(w, img, opts)
}

// EncodeFromBlocks writes an EDDS stream from pre-encoded mip payloads.
// The mipmaps slice must be ordered from largest to smallest.
func (e *Encoder) EncodeFromBlocks(w io.Writer, format bcn.Format, width, height int, mipmaps [][]byte) error {
	compression, err := normalizeCompressionOptions(
		CompressionOptions{Mode: CompressionLZ4},
		true)
	if err != nil {
		return err
	}

	return e.writeFromBlocks(w, format, width, height, mipmaps, compression)
}

// EncodeFromBlocksWithCompression writes an EDDS stream from pre-encoded mip payloads.
// The mipmaps slice must be ordered from largest to smallest.
// compress=false stores COPY blocks (no LZ4).
func (e *Encoder) EncodeFromBlocksWithCompression(
	w io.Writer,
	format bcn.Format,
	width, height int,
	mipmaps [][]byte,
	compress bool,
) error {
	compression, err := normalizeCompressionOptions(
		CompressionOptions{Mode: compressionModeFromBool(compress)},
		compress)
	if err != nil {
		return err
	}

	return e.writeFromBlocks(w, format, width, height, mipmaps, compression)
}

// EncodeFromBlocksWithCompressionOptions writes an EDDS stream
// from pre-encoded mip payloads.
// The mipmaps slice must be ordered from largest to smallest.
func (e *Encoder) EncodeFromBlocksWithCompressionOptions(
	w io.Writer,
	format bcn.Format,
	width, height int,
	mipmaps [][]byte,
	compressionOpts CompressionOptions,
) error {
	compression, err := normalizeCompressionOptions(compressionOpts, true)
	if err != nil {
		return err
	}

	return e.writeFromBlocks(w, format, width, height, mipmaps, compression)
}

// WriteFromBlocks writes an EDDS file from pre-encoded mip payloads.
// The mipmaps slice must be ordered from largest to smallest.
func WriteFromBlocks(path string, format bcn.Format, width, height int, mipmaps [][]byte) error {
	compression, err := normalizeCompressionOptions(
		CompressionOptions{Mode: CompressionLZ4},
		true)
	if err != nil {
		return err
	}

	return writeFromBlocks(path, format, width, height, mipmaps, compression)
}

// WriteFromBlocksWithCompression writes an EDDS file from pre-encoded mip payloads.
// The mipmaps slice must be ordered from largest to smallest.
// compress=false stores COPY blocks (no LZ4).
func WriteFromBlocksWithCompression(
	path string,
	format bcn.Format,
	width, height int,
	mipmaps [][]byte,
	compress bool,
) error {
	compression, err := normalizeCompressionOptions(
		CompressionOptions{Mode: compressionModeFromBool(compress)},
		compress)
	if err != nil {
		return err
	}

	return writeFromBlocks(path, format, width, height, mipmaps, compression)
}

// WriteFromBlocksWithCompressionOptions writes an EDDS file from pre-encoded mip payloads.
// The mipmaps slice must be ordered from largest to smallest.
func WriteFromBlocksWithCompressionOptions(
	path string,
	format bcn.Format,
	width, height int,
	mipmaps [][]byte,
	compressionOpts CompressionOptions,
) error {
	compression, err := normalizeCompressionOptions(compressionOpts, true)
	if err != nil {
		return err
	}

	return writeFromBlocks(path, format, width, height, mipmaps, compression)
}

// normalizeWriteOptions normalizes the write options.
func normalizeWriteOptions(opts *WriteOptions) WriteOptions {
	cfg := WriteOptions{
		Format:      bcn.FormatBGRA8,
		MaxMipMaps:  0,
		Compression: CompressionOptions{Mode: CompressionLZ4},
		Compress:    true,
	}
	if opts == nil {
		return cfg
	}

	if opts.Format != bcn.FormatUnknown {
		cfg.Format = opts.Format
	}

	cfg.MaxMipMaps = opts.MaxMipMaps
	cfg.SwizzleProfile = opts.SwizzleProfile
	cfg.Compress = opts.Compress
	cfg.Compression = opts.Compression
	cfg.EncodeOptions = opts.EncodeOptions

	return cfg
}

// writeWithOptions writes an EDDS file with full low-level options.
func writeWithOptions(
	img image.Image,
	path string,
	opts *WriteOptions,
) error {
	cfg := normalizeWriteOptions(opts)
	if err := validateSwizzleProfile(cfg.SwizzleProfile); err != nil {
		return err
	}

	compression, err := normalizeCompressionOptions(cfg.Compression, cfg.Compress)
	if err != nil {
		return err
	}

	width, height, mipMapCount, err := validateImageWrite(img, cfg.Format, cfg.MaxMipMaps)
	if err != nil {
		return err
	}

	mips := bcn.GenerateMipmapsN(img, mipMapCount, false)
	if cfg.SwizzleProfile != SwizzleProfileNone {
		for i, mip := range mips {
			swizzled, err := applySwizzleProfileInto(nil, mip, cfg.SwizzleProfile)
			if err != nil {
				return err
			}

			mips[i] = swizzled
		}
	}

	payloads := make([][]byte, len(mips))
	for i, mip := range mips {
		data, _, _, err := bcn.EncodeImageWithOptions(mip, cfg.Format, cfg.EncodeOptions)
		if err != nil {
			return fmt.Errorf("%w: mipmap %d: %w", ErrCompressMipmap, i, err)
		}

		payloads[i] = data
	}

	return writeFromBlocks(path, cfg.Format, width, height, payloads, compression)
}

// writeWithOptions writes img to w using Encoder-owned reusable buffers.
func (e *Encoder) writeWithOptions(
	w io.Writer,
	img image.Image,
	opts *WriteOptions,
) error {
	cfg := normalizeWriteOptions(opts)
	if err := validateSwizzleProfile(cfg.SwizzleProfile); err != nil {
		return err
	}

	compression, err := normalizeCompressionOptions(cfg.Compression, cfg.Compress)
	if err != nil {
		return err
	}

	width, height, mipMapCount, err := validateImageWrite(img, cfg.Format, cfg.MaxMipMaps)
	if err != nil {
		return err
	}

	// BCn owns mip generation; using the Into variant lets batch encoders retain buffers.
	e.mips = bcn.GenerateMipmapsInto(e.mips, img, mipMapCount, false)
	mips := e.mips

	if cfg.SwizzleProfile != SwizzleProfileNone {
		e.swizzledMips = ensureImageSlots(e.swizzledMips, len(e.mips))
		for i, mip := range e.mips {
			swizzled, err := applySwizzleProfileInto(e.swizzledMips[i], mip, cfg.SwizzleProfile)
			if err != nil {
				return err
			}

			e.swizzledMips[i] = swizzled
		}

		mips = e.swizzledMips
	}

	e.payloads = ensurePayloadSlots(e.payloads, len(mips))
	payloads := e.payloads[:len(mips)]

	for i, mip := range mips {
		data, _, _, err := bcn.EncodeImageInto(payloads[i], mip, cfg.Format, cfg.EncodeOptions)
		if err != nil {
			return fmt.Errorf("%w: mipmap %d: %w", ErrCompressMipmap, i, err)
		}

		payloads[i] = data
	}

	return e.writeFromBlocks(w, cfg.Format, width, height, payloads, compression)
}

// writeFromBlocks validates pre-encoded mipmaps and writes an EDDS container.
func writeFromBlocks(
	path string,
	format bcn.Format,
	width, height int,
	mipmaps [][]byte,
	compression normalizedCompressionOptions,
) error {
	header, err := prepareWriteMipmaps(format, width, height, mipmaps)
	if err != nil {
		return err
	}

	// Build all block descriptors before opening the output file because the table precedes payload data.
	blocks := make([]*Block, len(mipmaps))
	for i, mip := range mipmaps {
		if compression.mode != CompressionNone {
			block, err := compressBlockWithOptions(mip, compression)
			if err != nil {
				return fmt.Errorf("%w: mipmap %d: %w", ErrCompressMipmap, i, err)
			}

			blocks[i] = block
		} else {
			size, err := i32FromInt(len(mip))
			if err != nil {
				return err
			}

			blocks[i] = &Block{Magic: BlockMagicCOPY, Size: size, Data: mip}
		}
	}

	return writeFileAtomic(path, func(f *os.File) error {
		if err := bcn.WriteDDSMagic(f); err != nil {
			return fmt.Errorf("%w: %w", ErrWriteDDSMagic, err)
		}

		if err := bcn.WriteDDSHeader(f, header); err != nil {
			return fmt.Errorf("%w: %w", ErrWriteDDSHeader, err)
		}

		// EDDS stores mip table entries from smallest to largest mip.
		for i := len(blocks) - 1; i >= 0; i-- {
			block := blocks[i]
			if _, err := f.WriteString(block.Magic); err != nil {
				return fmt.Errorf("%w: mipmap %d: %w", ErrWriteBlockMagic, i, err)
			}

			if err := binary.Write(f, binary.LittleEndian, block.Size); err != nil {
				return fmt.Errorf("%w: mipmap %d: %w", ErrWriteBlockSize, i, err)
			}
		}

		// Payload order mirrors the table order.
		for i := len(blocks) - 1; i >= 0; i-- {
			if err := writeBlockData(f, blocks[i]); err != nil {
				return fmt.Errorf("%w: mipmap %d: %w", ErrWriteBlockData, i, err)
			}
		}

		return nil
	})
}

// writeFromBlocks validates pre-encoded mipmaps and writes an EDDS stream.
func (e *Encoder) writeFromBlocks(
	w io.Writer,
	format bcn.Format,
	width, height int,
	mipmaps [][]byte,
	compression normalizedCompressionOptions,
) error {
	header, err := prepareWriteMipmaps(format, width, height, mipmaps)
	if err != nil {
		return err
	}

	// Build all block descriptors before writing because the table precedes payload data.
	e.blocks = ensureBlockSlots(e.blocks, len(mipmaps))
	e.blockPayloads = ensurePayloadSlots(e.blockPayloads, len(mipmaps))
	blocks := e.blocks[:len(mipmaps)]

	for i, mip := range mipmaps {
		if compression.mode != CompressionNone {
			block, payload, err := e.compressor.compressBlock(e.blockPayloads[i], mip, compression)
			if err != nil {
				return fmt.Errorf("%w: mipmap %d: %w", ErrCompressMipmap, i, err)
			}

			e.blockPayloads[i] = payload
			blocks[i] = block
		} else {
			size, err := i32FromInt(len(mip))
			if err != nil {
				return err
			}

			blocks[i] = &Block{Magic: BlockMagicCOPY, Size: size, Data: mip}
		}
	}

	if err := bcn.WriteDDSMagic(w); err != nil {
		return fmt.Errorf("%w: %w", ErrWriteDDSMagic, err)
	}

	if err := bcn.WriteDDSHeader(w, header); err != nil {
		return fmt.Errorf("%w: %w", ErrWriteDDSHeader, err)
	}

	// EDDS stores mip table entries from smallest to largest mip.
	for i := len(blocks) - 1; i >= 0; i-- {
		block := blocks[i]
		if _, err := w.Write([]byte(block.Magic)); err != nil {
			return fmt.Errorf("%w: mipmap %d: %w", ErrWriteBlockMagic, i, err)
		}

		if err := binary.Write(w, binary.LittleEndian, block.Size); err != nil {
			return fmt.Errorf("%w: mipmap %d: %w", ErrWriteBlockSize, i, err)
		}
	}

	// Payload order mirrors the table order.
	for i := len(blocks) - 1; i >= 0; i-- {
		if err := writeBlockData(w, blocks[i]); err != nil {
			return fmt.Errorf("%w: mipmap %d: %w", ErrWriteBlockData, i, err)
		}
	}

	return nil
}

// validateImageWrite checks image geometry and format before BCn allocates pixels or encodes mipmaps.
func validateImageWrite(img image.Image, format bcn.Format, maxMipMaps int) (width, height, mipCount int, err error) {
	if _, err := writeDDSPixelFormat(format); err != nil {
		return 0, 0, 0, err
	}

	bounds := img.Bounds()
	// A negative origin can make Max-Min overflow even when the bounds are ordered.
	if bounds.Empty() ||
		(bounds.Min.X < 0 && bounds.Max.X > maxInt+bounds.Min.X) ||
		(bounds.Min.Y < 0 && bounds.Max.Y > maxInt+bounds.Min.Y) {
		return 0, 0, 0, fmt.Errorf("%w: image bounds %v", ErrSizeOverflow, bounds)
	}

	width, height = bounds.Dx(), bounds.Dy()

	mipCount, err = calculateMipMapCount(width, height)
	if err != nil {
		return 0, 0, 0, err
	}

	// BCn prepares all formats in a tightly packed four-byte NRGBA buffer.
	if _, err := expectedDataLengthChecked(bcn.FormatBGRA8, width, height); err != nil {
		return 0, 0, 0, fmt.Errorf("source pixels: %w", err)
	}

	// The largest level bounds the payload sizes of all subsequent levels.
	if _, err := expectedWriteMipSize(format, width, height); err != nil {
		return 0, 0, 0, fmt.Errorf("mipmap 0: %w", err)
	}

	if maxMipMaps > 0 {
		mipCount = min(mipCount, maxMipMaps)
	}

	return width, height, mipCount, nil
}

// prepareWriteMipmaps validates the whole pre-encoded chain before allocating or compressing blocks.
func prepareWriteMipmaps(format bcn.Format, width, height int, mipmaps [][]byte) (*bcn.DDSHeader, error) {
	if len(mipmaps) == 0 {
		return nil, ErrEmptyMipmaps
	}

	if _, err := writeDDSPixelFormat(format); err != nil {
		return nil, err
	}

	maxMipMaps, err := calculateMipMapCount(width, height)
	if err != nil {
		return nil, err
	}

	if len(mipmaps) > maxMipMaps {
		return nil, fmt.Errorf(
			"%w: %dx%d supports at most %d mipmaps, got %d",
			ErrMipmapSizeMismatch, width, height, maxMipMaps, len(mipmaps),
		)
	}

	for i, mip := range mipmaps {
		expected, err := expectedWriteMipSize(format, mipDimension(width, i), mipDimension(height, i))
		if err != nil {
			return nil, fmt.Errorf("mipmap %d: %w", i, err)
		}

		if len(mip) != expected {
			return nil, fmt.Errorf("%w: mipmap %d: expected %d, got %d", ErrMipmapSizeMismatch, i, expected, len(mip))
		}
	}

	w32, err := u32FromInt(width)
	if err != nil {
		return nil, err
	}

	h32, err := u32FromInt(height)
	if err != nil {
		return nil, err
	}

	mip32, err := u32FromInt(len(mipmaps))
	if err != nil {
		return nil, err
	}

	return makeDDSHeader(w32, h32, mip32, format)
}

// expectedWriteMipSize bounds raw mip bytes so that a COPY fallback fits in the EDDS table.
func expectedWriteMipSize(format bcn.Format, width, height int) (int, error) {
	size, err := expectedDataLengthChecked(format, width, height)
	if err != nil {
		return 0, err
	}

	if _, err := i32FromInt(size); err != nil {
		return 0, fmt.Errorf("%w: %d bytes exceeds EDDS block capacity", err, size)
	}

	return size, nil
}

// ensurePayloadSlots returns slots resized to n,
// allocating only when capacity is insufficient.
func ensurePayloadSlots(slots [][]byte, n int) [][]byte {
	if cap(slots) < n {
		next := make([][]byte, n)
		copy(next, slots)

		return next
	}

	return slots[:n]
}

// ensureBlockSlots returns slots resized to n,
// allocating only when capacity is insufficient.
func ensureBlockSlots(slots []*Block, n int) []*Block {
	if cap(slots) < n {
		next := make([]*Block, n)
		copy(next, slots)

		return next
	}

	return slots[:n]
}
