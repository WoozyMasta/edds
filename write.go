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
// The input image or mip payloads must stay unchanged until the call returns.
type Encoder struct {
	swizzledMip   *image.NRGBA   // owned pixel buffer shared by transformed mip levels
	mips          []*image.NRGBA // slot zero may borrow the input during a call
	payloads      [][]byte
	blockPayloads [][]byte
	blocks        []*Block // per-call descriptors may reference caller payloads
	compressor    blockCompressor
}

// preparedWrite holds everything needed to serialize one EDDS texture.
type preparedWrite struct {
	header *bcn.DDSHeader // DDS header for the mip chain
	blocks []*Block       // mip blocks ordered from largest to smallest
}

// Write writes an EDDS file with a full mip chain.
func Write(img image.Image, path string) error {
	return WriteWithOptions(img, path, nil)
}

// WriteWithMipmaps writes an EDDS file with a mipmap limit.
// maxMipMaps=0 means full chain.
func WriteWithMipmaps(img image.Image, path string, maxMipMaps int) error {
	return WriteWithOptions(img, path, &WriteOptions{
		Format:     bcn.FormatBGRA8,
		MaxMipMaps: maxMipMaps,
		Compress:   true,
	})
}

// WriteWithFormat writes an EDDS file with the requested format.
// maxMipMaps=0 means full chain.
func WriteWithFormat(img image.Image, path string, format bcn.Format, maxMipMaps int) error {
	return WriteWithOptions(img, path, &WriteOptions{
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
	return WriteWithOptions(img, path, &WriteOptions{
		Format:     format,
		MaxMipMaps: maxMipMaps,
		Compress:   compress,
	})
}

// WriteWithOptions writes EDDS with fully customizable options.
// Nil opts uses defaults: BGRA8, full mip chain, LZ4 compression.
func WriteWithOptions(img image.Image, path string, opts *WriteOptions) error {
	prepared, err := prepareImageWrite(img, opts, nil)
	if err != nil {
		return err
	}

	return prepared.writeFile(path)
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
	return NewEncoder().EncodeFromBlocks(w, format, width, height, mipmaps)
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
	return NewEncoder().EncodeFromBlocksWithCompression(w, format, width, height, mipmaps, compress)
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
	return NewEncoder().EncodeFromBlocksWithCompressionOptions(w, format, width, height, mipmaps, compressionOpts)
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
	defer e.releaseInputs()

	prepared, err := prepareImageWrite(img, opts, e)
	if err != nil {
		return err
	}

	return prepared.writeTo(w)
}

// EncodeFromBlocks writes an EDDS stream from pre-encoded mip payloads.
// The mipmaps slice must be ordered from largest to smallest.
func (e *Encoder) EncodeFromBlocks(w io.Writer, format bcn.Format, width, height int, mipmaps [][]byte) error {
	return e.EncodeFromBlocksWithCompressionOptions(
		w, format, width, height, mipmaps, CompressionOptions{Mode: CompressionLZ4},
	)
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
	return e.EncodeFromBlocksWithCompressionOptions(
		w, format, width, height, mipmaps, CompressionOptions{Mode: compressionModeFromBool(compress)},
	)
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
	defer e.releaseInputs()

	compression, err := normalizeCompressionOptions(compressionOpts, true)
	if err != nil {
		return err
	}

	prepared, err := prepareBlockWrite(format, width, height, mipmaps, compression, e)
	if err != nil {
		return err
	}

	return prepared.writeTo(w)
}

// releaseInputs drops per-call references while keeping the owned scratch buffers.
func (e *Encoder) releaseInputs() {
	if e == nil {
		return
	}

	if cap(e.mips) > 0 {
		e.mips[:1][0] = nil
	}

	clear(e.blocks[:cap(e.blocks)])
}

// WriteFromBlocks writes an EDDS file from pre-encoded mip payloads.
// The mipmaps slice must be ordered from largest to smallest.
func WriteFromBlocks(path string, format bcn.Format, width, height int, mipmaps [][]byte) error {
	return WriteFromBlocksWithCompressionOptions(
		path, format, width, height, mipmaps, CompressionOptions{Mode: CompressionLZ4},
	)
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
	return WriteFromBlocksWithCompressionOptions(
		path, format, width, height, mipmaps, CompressionOptions{Mode: compressionModeFromBool(compress)},
	)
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

	prepared, err := prepareBlockWrite(format, width, height, mipmaps, compression, nil)
	if err != nil {
		return err
	}

	return prepared.writeFile(path)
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

// prepareImageWrite validates input and encodes its mips without opening the destination.
// A non-nil encoder supplies reusable buffers.
func prepareImageWrite(img image.Image, opts *WriteOptions, encoder *Encoder) (preparedWrite, error) {
	cfg := normalizeWriteOptions(opts)
	if err := validateSwizzleProfile(cfg.SwizzleProfile); err != nil {
		return preparedWrite{}, err
	}

	compression, err := normalizeCompressionOptions(cfg.Compression, cfg.Compress)
	if err != nil {
		return preparedWrite{}, err
	}

	width, height, mipMapCount, err := validateImageWrite(img, cfg.Format, cfg.MaxMipMaps)
	if err != nil {
		return preparedWrite{}, err
	}

	var mips []*image.NRGBA

	if encoder == nil {
		mips = bcn.GenerateMipmapsN(img, mipMapCount, false)
	} else {
		// Lower levels in the tail remain available after a shorter chain.
		encoder.mips = bcn.GenerateMipmapsInto(encoder.mips[:cap(encoder.mips)], img, mipMapCount, false)
		mips = encoder.mips
	}

	var swizzled *image.NRGBA

	if !cfg.SwizzleProfile.isIdentity() {
		if encoder != nil {
			swizzled = encoder.swizzledMip
		}

		// Geometry validation already checked the base mip's NRGBA size.
		if swizzled == nil || cap(swizzled.Pix) < width*height*4 {
			swizzled = image.NewNRGBA(mips[0].Rect)
		}

		if encoder != nil {
			encoder.swizzledMip = swizzled
		}
	}

	var payloads [][]byte

	if encoder == nil {
		payloads = make([][]byte, len(mips))
	} else {
		encoder.payloads = ensurePayloadSlots(encoder.payloads, len(mips))
		payloads = encoder.payloads
	}

	for i, mip := range mips {
		if swizzled != nil {
			// BCN finishes reading this mip before we reuse the pixels.
			swizzled.Rect = mip.Rect
			swizzled.Stride = mip.Rect.Dx() * 4
			swizzled.Pix = swizzled.Pix[:swizzled.Stride*mip.Rect.Dy()]

			mip, err = applySwizzleProfileInto(swizzled, mip, cfg.SwizzleProfile)
			if err != nil {
				return preparedWrite{}, err
			}
		}

		var data []byte

		if encoder == nil {
			data, _, _, err = bcn.EncodeImageWithOptions(mip, cfg.Format, cfg.EncodeOptions)
		} else {
			data, _, _, err = bcn.EncodeImageInto(payloads[i], mip, cfg.Format, cfg.EncodeOptions)
		}

		if err != nil {
			return preparedWrite{}, fmt.Errorf("%w: mipmap %d: %w", ErrCompressMipmap, i, err)
		}

		payloads[i] = data
	}

	return prepareBlockWrite(cfg.Format, width, height, payloads, compression, encoder)
}

// prepareBlockWrite validates and builds the blocks before the table can be written.
func prepareBlockWrite(
	format bcn.Format,
	width, height int,
	mipmaps [][]byte,
	compression normalizedCompressionOptions,
	encoder *Encoder,
) (preparedWrite, error) {
	header, err := prepareWriteMipmaps(format, width, height, mipmaps)
	if err != nil {
		return preparedWrite{}, err
	}

	var blocks []*Block

	if encoder == nil {
		blocks = make([]*Block, len(mipmaps))
	} else {
		encoder.blocks = ensureBlockSlots(encoder.blocks, len(mipmaps))
		if compression.mode != CompressionNone {
			encoder.blockPayloads = ensurePayloadSlots(encoder.blockPayloads, len(mipmaps))
		}

		blocks = encoder.blocks
	}

	for i, mip := range mipmaps {
		if compression.mode == CompressionNone {
			size, err := i32FromInt(len(mip))
			if err != nil {
				return preparedWrite{}, err
			}

			blocks[i] = &Block{Magic: BlockMagicCOPY, Size: size, Data: mip}

			continue
		}

		var (
			block   *Block
			payload []byte
		)

		if encoder == nil {
			block, err = compressBlockWithOptions(mip, compression)
		} else {
			block, payload, err = encoder.compressor.compressBlock(encoder.blockPayloads[i], mip, compression)
		}

		if err != nil {
			return preparedWrite{}, fmt.Errorf("%w: mipmap %d: %w", ErrCompressMipmap, i, err)
		}

		if encoder != nil {
			encoder.blockPayloads[i] = payload
		}

		blocks[i] = block
	}

	return preparedWrite{header: header, blocks: blocks}, nil
}

// writeFile atomically replaces the destination with the prepared texture.
func (p preparedWrite) writeFile(path string) error {
	return writeFileAtomic(path, func(f *os.File) error {
		return p.writeTo(f)
	})
}

// writeTo serializes the prepared header, mip table, and payloads.
func (p preparedWrite) writeTo(w io.Writer) error {
	if err := bcn.WriteDDSMagic(w); err != nil {
		return fmt.Errorf("%w: %w", ErrWriteDDSMagic, err)
	}

	if err := bcn.WriteDDSHeader(w, p.header); err != nil {
		return fmt.Errorf("%w: %w", ErrWriteDDSHeader, err)
	}

	file, isFile := w.(*os.File)

	// EDDS stores mip table entries from smallest to largest mip.
	for i := len(p.blocks) - 1; i >= 0; i-- {
		block := p.blocks[i]

		var err error

		if isFile {
			_, err = file.WriteString(block.Magic)
		} else {
			_, err = w.Write([]byte(block.Magic))
		}

		if err != nil {
			return fmt.Errorf("%w: mipmap %d: %w", ErrWriteBlockMagic, i, err)
		}

		if err := binary.Write(w, binary.LittleEndian, block.Size); err != nil {
			return fmt.Errorf("%w: mipmap %d: %w", ErrWriteBlockSize, i, err)
		}
	}

	// Payload order mirrors the table order.
	for i := len(p.blocks) - 1; i >= 0; i-- {
		if err := writeBlockData(w, p.blocks[i]); err != nil {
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
