// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"math/bits"
	"os"
	"sync"

	"github.com/woozymasta/bcn"
)

const (
	// defaultMaxReadMipMaps caps the number of entries in the EDDS block table.
	defaultMaxReadMipMaps = 32

	// defaultMaxReadBlockBytes caps the stored size of a single EDDS block body.
	defaultMaxReadBlockBytes = 1 << 30

	// defaultMaxReadDecodedBytes caps the mip payload after EDDS decompression.
	defaultMaxReadDecodedBytes = 1 << 30

	// defaultMaxReadImageBytes caps the pixel buffer for the decoded NRGBA image.
	defaultMaxReadImageBytes = 1 << 30

	// defaultMaxReadInputBytes caps input size before adjustment for the platform int range.
	defaultMaxReadInputBytes = 2 << 30

	// ddsCaps2CubemapFaces masks the six legacy cubemap face flags.
	ddsCaps2CubemapFaces = 0xfc00

	// ddsCaps2Volume marks a legacy volume texture.
	ddsCaps2Volume = 0x200000

	// dx10ResourceDimensionTexture2D is the DX10 resource dimension value for 2D textures.
	dx10ResourceDimensionTexture2D = 3

	// dx10MiscTextureCube is the DX10 miscellaneous flag that marks a cubemap.
	dx10MiscTextureCube = 0x4

	// dx10AlphaModeMask selects the low three bits of MiscFlags2.
	dx10AlphaModeMask = 0x7

	// dx10AlphaModePremultiplied marks premultiplied color channels.
	dx10AlphaModePremultiplied = 0x2

	// minStoredLZ4Size covers the raw-size prefix, first chunk header, and nonempty chunk data.
	minStoredLZ4Size = 4 + 4 + 1

	// maxConsecutiveEmptyReads bounds retries when an input returns neither data nor an error.
	maxConsecutiveEmptyReads = 100
)

// ddsStraightAlpha lazily builds a conversion table indexed by alpha and stored RGB sample.
var ddsStraightAlpha = sync.OnceValue(func() *[256][256]uint8 {
	colors := new([256][256]uint8)

	// Zero alpha clears RGB. Opaque pixels bypass the table.
	for alpha := 1; alpha < len(colors)-1; alpha++ {
		for sample := range colors[alpha] {
			// BC interpolation can produce a color sample larger than alpha.
			straight := (sample*255 + alpha/2) / alpha
			colors[alpha][sample] = uint8(min(255, straight)) // #nosec G115 -- Clamped to [0, 255].
		}
	}

	return colors
})

// ReadOptions configures EDDS reading (e.g. BCn decode workers).
type ReadOptions struct {
	// DecodeOptions are passed to the BCn decoder (e.g. Workers).
	DecodeOptions *bcn.DecodeOptions
	// MaxMipMaps limits entries read from the EDDS block table. Zero uses the default.
	MaxMipMaps uint32
	// MaxBlockBytes limits one compressed or COPY block body. Zero uses the default.
	MaxBlockBytes int
	// MaxDecodedBytes limits one decoded mip payload. Zero uses the default.
	MaxDecodedBytes int
	// MaxImageBytes limits the decoded NRGBA image. Zero uses the default.
	MaxImageBytes int
	// MaxInputBytes limits the whole file for ReadWithOptions. For DecodeWithOptions,
	// it counts bytes read or skipped from the reader's starting position.
	// Zero uses the default. Checking legacy EOF may consume one extra byte on error.
	MaxInputBytes int64
}

// Metadata describes EDDS levels in display order, starting with the largest.
type Metadata struct {
	Mips   []MipMetadata // Levels available from this stream.
	Format bcn.Format    // Pixel encoding shared by all levels.
}

// MipMetadata describes one encoded EDDS block.
type MipMetadata struct {
	Compression string // Block marker, or empty for a legacy stream.
	Width       int    // Width in pixels.
	Height      int    // Height in pixels.
	EncodedSize int    // Stored block size, or zero when unknown.
}

// Decoder decodes EDDS streams while reusing internal buffers across calls.
//
// A Decoder is NOT safe for concurrent use.
// The returned image shares the Decoder's reusable pixel buffer and is only valid
// until the next Decode call on the same Decoder.
type Decoder struct {
	img        *image.NRGBA
	blockTable []blockHeader
	blockData  []byte // stored COPY or small LZ4 body, or streamed LZ4 chunk scratch
	raw        []byte // LZ4 output, separate from blockData
}

// readLimits holds the effective decoder bounds after applying defaults and validating overrides.
type readLimits struct {
	maxMipMaps      uint32 // maximum block table entries
	maxBlockBytes   int    // maximum stored bytes per block body
	maxDecodedBytes int    // maximum bytes per mip payload after EDDS decompression
	maxImageBytes   int    // maximum bytes in the decoded NRGBA pixel buffer
	maxInputBytes   int64  // maximum input bytes relative to the start of decoding
}

// mipPayload holds the validated header and raw bytes of the largest mip.
type mipPayload struct {
	header        *bcn.DDSHeader // validated texture dimensions
	data          []byte         // largest mip bytes after container decompression
	format        bcn.Format     // pixel format used by the BCN decoder
	premultiplied bool           // whether to convert RGB to straight alpha after decoding
}

// limitedReader tracks input bytes and permits an EOF probe only for legacy payloads.
type limitedReader struct {
	r         io.Reader // source reader
	remaining int64     // bytes available in the input budget
	probeEOF  bool      // whether legacy decoding needs to distinguish EOF at the limit
}

// limitedReadSeeker adds repositioning for table lookahead and checked body skips.
type limitedReadSeeker struct {
	seeker        io.Seeker // source seek operations
	limitedReader           // reader and remaining budget
}

// Read forwards up to the remaining input budget.
func (r *limitedReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	if r.remaining == 0 {
		return r.readAtLimit()
	}

	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}

	n, err := readWithProgress(r.r, p)
	r.remaining -= int64(n)

	return n, err
}

// readAtLimit checks for legacy EOF while keeping any extra byte outside the budget.
func (r *limitedReader) readAtLimit() (int, error) {
	if !r.probeEOF {
		return 0, ErrReadLimitExceeded
	}

	var probe [1]byte

	n, err := readWithProgress(r.r, probe[:])
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}

	if n > 0 {
		return 0, ErrReadLimitExceeded
	}

	return 0, io.EOF
}

// ReadConfig reports NRGBA configuration for a supported EDDS texture from its headers.
// It checks native size bounds without applying the default decode limits.
func ReadConfig(path string) (image.Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return image.Config{}, fmt.Errorf("%w: %q: %w", ErrOpenFile, path, err)
	}

	defer func() { _ = f.Close() }()

	header, dx10, err := readEDDSHeaders(f)
	if err != nil {
		return image.Config{}, err
	}

	limits := readLimits{
		maxDecodedBytes: maxInt,
		maxImageBytes:   maxInt,
	}
	if _, _, err := validateReadTexture(header, dx10, limits); err != nil {
		return image.Config{}, err
	}

	return image.Config{
		Width:      int(header.Width),
		Height:     int(header.Height),
		ColorModel: color.NRGBAModel,
	}, nil
}

// Read reads and decodes an EDDS file into an image.
func Read(path string) (image.Image, error) {
	return ReadWithOptions(path, nil)
}

// Decode reads and decodes an EDDS stream into an image.
func Decode(r io.Reader) (image.Image, error) {
	return NewDecoder().Decode(r)
}

// DecodeWithOptions reads and decodes an EDDS stream with the given options.
func DecodeWithOptions(r io.Reader, opts *ReadOptions) (image.Image, error) {
	return NewDecoder().DecodeWithOptions(r, opts)
}

// DecodeMetadata reads EDDS headers and the block table without decoding payloads.
func DecodeMetadata(r io.Reader) (Metadata, error) {
	limits, err := normalizeReadLimits(nil)
	if err != nil {
		return Metadata{}, err
	}

	var metadata Metadata

	_, err = NewDecoder().readMip(r, limits, 0, &metadata)

	return metadata, err
}

// DecodeMip decodes the selected level, numbered from the largest image.
func DecodeMip(r io.Reader, level int, opts *ReadOptions) (image.Image, error) {
	return NewDecoder().decodeMip(r, level, opts)
}

// ReadWithOptions reads and decodes an EDDS file with the given options.
// Nil opts uses default decoding (no DecodeOptions passed to bcn).
func ReadWithOptions(path string, opts *ReadOptions) (image.Image, error) {
	limits, err := normalizeReadLimits(opts)
	if err != nil {
		return nil, err
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %w", ErrOpenFile, path, err)
	}

	defer func() { _ = f.Close() }()

	if err := validateInputFileSize(f, limits); err != nil {
		return nil, err
	}

	var decoder Decoder

	payload, err := decoder.readMip(f, limits, 0, nil)
	if err != nil {
		return nil, err
	}

	img, err := decodePayload(nil, payload, opts)
	if err != nil {
		return nil, err
	}

	return img, nil
}

// NewDecoder returns a ready-to-use Decoder.
func NewDecoder() *Decoder {
	return &Decoder{}
}

// Decode reads and decodes an EDDS stream into an image.
func (d *Decoder) Decode(r io.Reader) (image.Image, error) {
	return d.DecodeWithOptions(r, nil)
}

// DecodeWithOptions reads and decodes an EDDS stream with the given options.
// Current EDDS decoding stops after one image, with bounded read-ahead on non-seekable input.
// Legacy decoding reads to EOF.
func (d *Decoder) DecodeWithOptions(r io.Reader, opts *ReadOptions) (image.Image, error) {
	return d.decodeMip(r, 0, opts)
}

// decodeMip validates limits and updates the decoder's reusable output.
func (d *Decoder) decodeMip(r io.Reader, level int, opts *ReadOptions) (image.Image, error) {
	limits, err := normalizeReadLimits(opts)
	if err != nil {
		return nil, err
	}

	payload, err := d.readMip(r, limits, level, nil)
	if err != nil {
		return nil, err
	}

	img, err := decodePayload(d.img, payload, opts)
	if err != nil {
		return nil, err
	}

	d.img = img

	return img, nil
}

// newLimitedReadSeeker tracks the budget from the input's current position.
func newLimitedReadSeeker(r io.ReadSeeker, budget int64) *limitedReadSeeker {
	return &limitedReadSeeker{
		seeker:        r,
		limitedReader: limitedReader{r: r, remaining: budget},
	}
}

// readWithProgress handles transient empty reads and stops on a stalled reader.
func readWithProgress(r io.Reader, p []byte) (int, error) {
	for range maxConsecutiveEmptyReads {
		n, err := r.Read(p)
		if n != 0 || err != nil {
			return n, err
		}
	}

	return 0, io.ErrNoProgress
}

// normalizeReadLimits applies default limits and validates caller-provided overrides.
func normalizeReadLimits(opts *ReadOptions) (readLimits, error) {
	limits := readLimits{
		maxMipMaps:      defaultMaxReadMipMaps,
		maxBlockBytes:   defaultMaxReadBlockBytes,
		maxDecodedBytes: defaultMaxReadDecodedBytes,
		maxImageBytes:   defaultMaxReadImageBytes,
		maxInputBytes:   min(int64(defaultMaxReadInputBytes), int64(maxInt-1)),
	}
	if opts == nil {
		return limits, nil
	}

	if opts.MaxMipMaps > defaultMaxReadMipMaps {
		return readLimits{}, fmt.Errorf(
			"%w: MaxMipMaps must not exceed %d",
			ErrInvalidReadOptions, defaultMaxReadMipMaps,
		)
	}

	if opts.MaxMipMaps > 0 {
		limits.maxMipMaps = opts.MaxMipMaps
	}

	if opts.MaxBlockBytes < 0 ||
		opts.MaxDecodedBytes < 0 ||
		opts.MaxImageBytes < 0 ||
		opts.MaxInputBytes < 0 {
		return readLimits{}, fmt.Errorf("%w: limits must not be negative", ErrInvalidReadOptions)
	}

	if opts.MaxBlockBytes > maxInt32 {
		return readLimits{}, fmt.Errorf("%w: MaxBlockBytes exceeds EDDS block capacity", ErrInvalidReadOptions)
	}

	if opts.MaxBlockBytes > 0 {
		limits.maxBlockBytes = opts.MaxBlockBytes
	}

	if opts.MaxDecodedBytes > 0 {
		limits.maxDecodedBytes = opts.MaxDecodedBytes
	}

	if opts.MaxImageBytes > 0 {
		limits.maxImageBytes = opts.MaxImageBytes
	}

	if opts.MaxInputBytes > 0 {
		if opts.MaxInputBytes >= int64(maxInt) {
			return readLimits{}, fmt.Errorf("%w: MaxInputBytes exceeds platform capacity", ErrInvalidReadOptions)
		}

		limits.maxInputBytes = opts.MaxInputBytes
	}

	return limits, nil
}

// readMip reads one selected level or reports metadata without reading any body.
func (d *Decoder) readMip(r io.Reader, limits readLimits, level int, metadata *Metadata) (mipPayload, error) {
	var (
		input    *limitedReader
		seeker   *limitedReadSeeker
		buffered *bufio.Reader
	)

	if rs, ok := r.(io.ReadSeeker); ok {
		seeker = newLimitedReadSeeker(rs, limits.maxInputBytes)
		input = &seeker.limitedReader
		r = seeker
	} else {
		input = &limitedReader{r: r, remaining: limits.maxInputBytes}
		buffered = bufio.NewReader(input)
		r = buffered
	}

	header, dx10, err := readEDDSHeaders(r)
	if err != nil {
		return mipPayload{}, err
	}

	format, expectedSize, err := validateReadTexture(header, dx10, limits)
	if err != nil {
		return mipPayload{}, err
	}

	payload := mipPayload{
		header:        header,
		format:        format,
		premultiplied: hasPremultipliedAlpha(header.PixelFormat, dx10),
	}

	var hasBlockTable bool

	if seeker != nil {
		hasBlockTable, err = seeker.hasBlockTableMagic(expectedSize)
	} else {
		available := input.remaining + int64(buffered.Buffered())
		hasBlockTable, err = hasBlockTableMagic(buffered, blockTableLookaheadSize(available, expectedSize))
	}

	if err != nil {
		return mipPayload{}, fmt.Errorf("%w: %w", ErrReadBlockTable, err)
	}

	if !hasBlockTable {
		if level != 0 {
			return mipPayload{}, fmt.Errorf("EDDS mip level %d is unavailable", level)
		}

		if metadata != nil {
			metadata.Format = format
			metadata.Mips = []MipMetadata{{Width: int(header.Width), Height: int(header.Height)}}

			return mipPayload{}, nil
		}

		input.probeEOF = true

		mipData, err := d.readLegacySingleBlock(r, expectedSize, limits)
		if err != nil {
			return mipPayload{}, err
		}

		payload.data = mipData

		return payload, nil
	}

	mipMapCount, err := readMipMapCount(header, limits)
	if err != nil {
		return mipPayload{}, err
	}

	table, err := readBlockTableInto(d.blockTable, r, mipMapCount)
	if err != nil {
		return mipPayload{}, fmt.Errorf("%w: %w", ErrReadBlockTable, err)
	}

	d.blockTable = table
	bodyBudget := input.remaining

	if buffered != nil {
		// Read-ahead bytes count toward the budget before being consumed by the body.
		bodyBudget += int64(buffered.Buffered())
	}

	storedBytes, err := validateBlockTable(table, header, format, expectedSize, bodyBudget, limits)
	if err != nil {
		return mipPayload{}, err
	}

	if metadata != nil {
		metadata.Format = format
		metadata.Mips = make([]MipMetadata, len(table))

		for index := range metadata.Mips {
			entry := table[len(table)-1-index]
			metadata.Mips[index] = MipMetadata{
				Width:       mipDimension(int(header.Width), index),
				Height:      mipDimension(int(header.Height), index),
				EncodedSize: int(entry.Size), Compression: entry.Magic,
			}
		}

		return mipPayload{}, nil
	}

	if level < 0 || level >= len(table) {
		return mipPayload{}, fmt.Errorf("EDDS mip level %d is unavailable", level)
	}

	index := len(table) - 1 - level
	header.Width = max(1, header.Width>>level)
	header.Height = max(1, header.Height>>level)

	expectedSize, err = expectedReadDataLength(format, int(header.Width), int(header.Height), limits)
	if err != nil {
		return mipPayload{}, err
	}

	var sizeVerified bool

	if seeker != nil {
		var skipped int64

		for _, entry := range table[:index] {
			skipped += int64(entry.Size)
		}

		sizeVerified, err = seeker.seekToMipBlock(storedBytes, skipped)
		if err != nil {
			return mipPayload{}, err
		}
	} else {
		for i, entry := range table[:index] {
			if err := discardBlockBody(r, int64(entry.Size)); err != nil {
				return mipPayload{}, fmt.Errorf("%w: mipmap %d: %w", ErrSkipBlockBody, i, err)
			}
		}
	}

	entry := table[index]

	var mipData []byte

	if entry.Magic == BlockMagicLZ4 && entry.Size > ChunkSize {
		if buffered != nil {
			// Never refill the buffer past the final body when reading chunk headers.
			unbufferedBytes := max(0, int64(entry.Size)-int64(buffered.Buffered()))
			input.remaining = min(input.remaining, unbufferedBytes)
		}

		mipData, err = d.readStreamedLZ4Mip(r, entry, index, expectedSize, sizeVerified)
	} else {
		mipData, err = d.readMipBlock(r, entry, index, expectedSize, sizeVerified)
	}

	if err != nil {
		return mipPayload{}, err
	}

	payload.data = mipData

	return payload, nil
}

// decodePayload converts the selected EDDS mip payload into an NRGBA image.
func decodePayload(dst *image.NRGBA, payload mipPayload, opts *ReadOptions) (*image.NRGBA, error) {
	decOpts := (*bcn.DecodeOptions)(nil)
	if opts != nil {
		decOpts = opts.DecodeOptions
	}

	width, height := int(payload.header.Width), int(payload.header.Height)

	var (
		img *image.NRGBA
		err error
	)

	if dst == nil {
		img, err = bcn.DecodeImageWithOptions(payload.data, width, height, payload.format, decOpts)
	} else {
		img, err = bcn.DecodeImageInto(dst, payload.data, width, height, payload.format, decOpts)
	}

	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDecodeImage, err)
	}

	if payload.premultiplied {
		unpremultiplyDDS(img.Pix)
	}

	return img, nil
}

// hasPremultipliedAlpha reports the explicit DDS alpha mode or the legacy FourCC convention.
func hasPremultipliedAlpha(pf bcn.DDSPixelFormat, dx10 *bcn.DDSHeaderDX10) bool {
	if dx10 != nil {
		return dx10.MiscFlags2&dx10AlphaModeMask == dx10AlphaModePremultiplied
	}

	return pf.Flags&bcn.DDSPFFourCC != 0 &&
		(pf.FourCC == makeFourCC('D', 'X', 'T', '2') || pf.FourCC == makeFourCC('D', 'X', 'T', '4'))
}

// unpremultiplyDDS converts premultiplied pixels to straight alpha in place.
func unpremultiplyDDS(pix []byte) {
	colors := ddsStraightAlpha()

	for ; len(pix) >= 4; pix = pix[4:] {
		pixel := pix[:4]
		if pixel[3] == 255 {
			continue
		}

		samples := &colors[pixel[3]]
		pixel[0] = samples[pixel[0]]
		pixel[1] = samples[pixel[1]]
		pixel[2] = samples[pixel[2]]
	}
}

// readMipBlock reads the selected table entry and decompresses LZ4 bodies.
func (d *Decoder) readMipBlock(
	r io.Reader,
	entry blockHeader,
	index, expectedSize int,
	sizeVerified bool,
) ([]byte, error) {
	block, data, err := readBlockBodyInto(d.blockData, r, entry, sizeVerified)
	if err != nil {
		return nil, fmt.Errorf("%w: mipmap %d: %w", ErrReadBlockBody, index, err)
	}

	d.blockData = data

	if block.Magic == BlockMagicCOPY {
		// The table already validated the size. Pixel decoding reads this body in place.
		return data, nil
	}

	decompressed, err := decompressBlock(d.raw, block, expectedSize, blockFramingTable)
	if err != nil {
		return nil, fmt.Errorf("%w: mipmap %d: %w", ErrDecompressBlock, index, err)
	}

	d.raw = decompressed
	if len(decompressed) != expectedSize {
		return nil, fmt.Errorf(
			"%w: expected %d, got %d",
			ErrLargestMipSizeMismatch, expectedSize, len(decompressed),
		)
	}

	return decompressed, nil
}

// readStreamedLZ4Mip reads a validated table entry one compressed chunk at a time.
func (d *Decoder) readStreamedLZ4Mip(
	r io.Reader,
	entry blockHeader,
	index, expectedSize int,
	sizeVerified bool,
) ([]byte, error) {
	size := int(entry.Size)
	body := lz4BlockReader{r: r, remaining: size}
	source := lz4ChunkSource{
		data:         d.blockData,
		body:         &body,
		sizeVerified: sizeVerified,
	}

	prefix, err := source.take(lz4SizePrefixBytes)
	if err == nil {
		err = validateLZ4SizePrefix(prefix, expectedSize)
	}

	var raw []byte

	if err == nil {
		raw, err = source.decode(d.raw, expectedSize)
	}

	// A short body takes precedence over a malformed chunk, as with a full body read.
	if err != nil && body.err == nil && body.remaining > 0 {
		_, _ = io.CopyN(io.Discard, &body, int64(body.remaining))
	}

	if readErr := body.err; readErr != nil {
		// Match the EOF handling of the corresponding whole-body read.
		staged := !sizeVerified && size > cap(d.blockData)
		bareEOF := readErr == io.EOF //nolint:errorlint // io.ReadFull only converts bare EOF.

		if body.remaining < size && (bareEOF || (staged && errors.Is(readErr, io.EOF))) {
			readErr = io.ErrUnexpectedEOF
		}

		return nil, fmt.Errorf(
			"%w: mipmap %d: %w: %s: %w",
			ErrReadBlockBody, index, ErrBlockBodyRead, entry.Magic, readErr,
		)
	}

	d.blockData = source.data

	if err != nil {
		return nil, fmt.Errorf("%w: mipmap %d: %w", ErrDecompressBlock, index, err)
	}

	d.raw = raw

	return raw, nil
}

// hasBlockTableMagic reports whether the next bytes begin a current EDDS block table.
func hasBlockTableMagic(r *bufio.Reader, lookahead int) (bool, error) {
	magic, err := r.Peek(lookahead)

	return classifyBlockTableMagic(magic, err)
}

// hasBlockTableMagic peeks at the block marker and restores the position and budget.
func (r *limitedReadSeeker) hasBlockTableMagic(expectedSize int) (bool, error) {
	position, err := r.seeker.Seek(0, io.SeekCurrent)
	if err != nil {
		return false, err
	}

	var (
		magic   [len(BlockMagicCOPY)]byte
		readErr error
	)

	budget := r.remaining
	lookahead := blockTableLookaheadSize(budget, expectedSize)
	n := 0

	// Keep EOF distinct from a source returning io.ErrUnexpectedEOF.
	for n < lookahead && readErr == nil {
		read, err := r.Read(magic[n:lookahead])
		n += read
		readErr = err
	}

	restored, seekErr := r.seeker.Seek(position, io.SeekStart)
	r.remaining = budget

	if seekErr == nil && restored != position {
		seekErr = fmt.Errorf("restored position %d, want %d", restored, position)
	}

	if seekErr != nil {
		restoreErr := fmt.Errorf("%w: %w", ErrSeekDataStart, seekErr)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return false, errors.Join(restoreErr, readErr)
		}

		return false, restoreErr
	}

	return classifyBlockTableMagic(magic[:n], readErr)
}

// blockTableLookaheadSize permits a short raw mip to fill the remaining budget.
// The legacy reader will verify EOF after consuming the payload.
func blockTableLookaheadSize(available int64, expectedSize int) int {
	if expectedSize < len(BlockMagicCOPY) && int64(expectedSize) == available {
		return expectedSize
	}

	return len(BlockMagicCOPY)
}

// classifyBlockTableMagic accepts a nonempty short EOF as a legacy candidate.
func classifyBlockTableMagic(magic []byte, err error) (bool, error) {
	if err != nil && (len(magic) == 0 || !errors.Is(err, io.EOF)) {
		return false, err
	}

	return isBlockTableMagic(magic), nil
}

// seekToMipBlock reports whether it verified the body size against the input's end.
// If SeekEnd fails, consume the smaller bodies through the bounded reader.
func (r *limitedReadSeeker) seekToMipBlock(storedBytes, skippedBytes int64) (bool, error) {
	position, err := r.seeker.Seek(0, io.SeekCurrent)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrSkipBlockBody, err)
	}

	if position < 0 {
		return false, fmt.Errorf("%w: invalid position %d", ErrSkipBlockBody, position)
	}

	end, endErr := r.seeker.Seek(0, io.SeekEnd)
	destination := position

	var available int64

	if endErr == nil && end >= position {
		available = end - position
		if available >= storedBytes {
			// The validated end position bounds this addition.
			destination += skippedBytes
		}
	}

	if _, err := r.seeker.Seek(destination, io.SeekStart); err != nil {
		return false, fmt.Errorf("%w: %w", ErrSkipBlockBody, err)
	}

	if endErr != nil {
		if err := discardBlockBody(r, skippedBytes); err != nil {
			return false, fmt.Errorf("%w: %w", ErrSkipBlockBody, err)
		}

		return false, nil
	}

	if available < skippedBytes {
		return false, fmt.Errorf("%w: %w", ErrSkipBlockBody, io.EOF)
	}

	if available < storedBytes {
		bodyErr := io.EOF
		if available > skippedBytes {
			bodyErr = io.ErrUnexpectedEOF
		}

		return false, fmt.Errorf("%w: %w: %w", ErrReadBlockBody, ErrBlockBodyRead, bodyErr)
	}

	r.remaining -= skippedBytes

	return true, nil
}

// isBlockTableMagic reports whether magic is a supported current EDDS block marker.
func isBlockTableMagic(magic []byte) bool {
	return bytes.Equal(magic, []byte(BlockMagicCOPY)) || bytes.Equal(magic, []byte(BlockMagicLZ4))
}

// discardBlockBody consumes one block body from a sequential EDDS stream.
func discardBlockBody(r io.Reader, size int64) error {
	_, err := io.CopyN(io.Discard, r, size)

	return err
}

// readLegacySingleBlock reads a bounded tableless EDDS payload to EOF.
func (d *Decoder) readLegacySingleBlock(r io.Reader, expectedSize int, limits readLimits) ([]byte, error) {
	remainingData, err := readAllWithLimit(r, int64(limits.maxBlockBytes))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrReadRemainingData, err)
	}

	size, err := i32FromInt(len(remainingData))
	if err != nil {
		return nil, err
	}

	block := &Block{Magic: BlockMagicLZ4, Size: size, Data: remainingData}

	decompressed, err := decompressBlock(d.raw, block, expectedSize, blockFramingLegacy)
	if err == nil {
		d.raw = decompressed

		return decompressed, nil
	}

	if len(remainingData) == expectedSize {
		// Older uncompressed files may contain only raw mip payload after DDS headers.
		return remainingData, nil
	}

	return nil, fmt.Errorf("%w: %w", ErrParseSingleBlock, err)
}

// readEDDSHeaders reads the EDDS headers from the reader.
func readEDDSHeaders(r io.Reader) (*bcn.DDSHeader, *bcn.DDSHeaderDX10, error) {
	header, err := bcn.ReadDDSHeader(r)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrDDSHeaderRead, err)
	}

	dx10, err := bcn.ReadDDSHeaderDX10(r, header)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrDDSDX10Read, err)
	}

	return header, dx10, nil
}

// validateReadTexture checks the DDS headers and sizes the top mip before reading EDDS blocks.
func validateReadTexture(header *bcn.DDSHeader, dx10 *bcn.DDSHeaderDX10, limits readLimits) (bcn.Format, int, error) {
	if err := validateTextureType(header, dx10); err != nil {
		return bcn.FormatUnknown, 0, err
	}

	if header.Width == 0 ||
		header.Height == 0 ||
		uint64(header.Width) > uint64(maxInt) ||
		uint64(header.Height) > uint64(maxInt) {
		return bcn.FormatUnknown, 0, fmt.Errorf(
			"%w: DDS dimensions %dx%d",
			ErrSizeOverflow,
			header.Width,
			header.Height,
		)
	}

	format := detectFormat(header, dx10)

	expectedSize, err := expectedReadDataLength(format, int(header.Width), int(header.Height), limits)
	if err != nil {
		return bcn.FormatUnknown, 0, err
	}

	return format, expectedSize, nil
}

// validateTextureType ensures the DDS resource maps to one NRGBA image.
func validateTextureType(header *bcn.DDSHeader, dx10 *bcn.DDSHeaderDX10) error {
	if (header.Caps2 & (bcn.DDSCaps2Cubemap | ddsCaps2CubemapFaces)) != 0 {
		return fmt.Errorf(
			"%w: cubemaps are not supported",
			ErrUnsupportedTextureType,
		)
	}

	if (header.Caps2&ddsCaps2Volume) != 0 || header.Depth > 1 {
		return fmt.Errorf("%w: volume textures are not supported", ErrUnsupportedTextureType)
	}

	if dx10 == nil {
		return nil
	}

	if dx10.ResourceDimension != dx10ResourceDimensionTexture2D {
		return fmt.Errorf(
			"%w: DX10 resource dimension %d",
			ErrUnsupportedTextureType, dx10.ResourceDimension,
		)
	}

	if dx10.ArraySize != 1 {
		return fmt.Errorf(
			"%w: DX10 array size %d",
			ErrUnsupportedTextureType, dx10.ArraySize,
		)
	}

	if (dx10.MiscFlag & dx10MiscTextureCube) != 0 {
		return fmt.Errorf(
			"%w: DX10 cubemaps are not supported",
			ErrUnsupportedTextureType,
		)
	}

	return nil
}

// readMipMapCount checks the effective mip count of a current EDDS block table.
func readMipMapCount(header *bcn.DDSHeader, limits readLimits) (uint32, error) {
	mipMapCount := uint32(1)
	if (header.Caps&bcn.DDSCapsMipmap) != 0 && header.MipMapCount > 0 {
		mipMapCount = header.MipMapCount
	}

	if mipMapCount > limits.maxMipMaps {
		return 0, fmt.Errorf(
			"%w: mipmaps %d exceeds %d",
			ErrReadLimitExceeded, mipMapCount, limits.maxMipMaps,
		)
	}

	maxLevels := bits.Len32(max(header.Width, header.Height))
	if int64(mipMapCount) > int64(maxLevels) {
		return 0, fmt.Errorf(
			"%w: mipmaps %d exceeds %d levels for %dx%d",
			ErrReadBlockTable, mipMapCount, maxLevels, header.Width, header.Height,
		)
	}

	return mipMapCount, nil
}

// validateBlockTable checks the descriptors in smallest-to-largest mip order.
// The contents of skipped compressed bodies, including size prefixes and chunks, are unchecked.
func validateBlockTable(
	table []blockHeader,
	header *bcn.DDSHeader,
	format bcn.Format,
	expectedSize int,
	bodyBudget int64,
	limits readLimits,
) (int64, error) {
	var storedBytes int64

	for i, block := range table {
		size := int64(block.Size)
		if size > int64(limits.maxBlockBytes) {
			return 0, fmt.Errorf(
				"%w: block %d size %d exceeds %d",
				ErrReadLimitExceeded, i, size, limits.maxBlockBytes,
			)
		}

		mipLevel := len(table) - 1 - i
		expected := expectedSize

		if mipLevel > 0 {
			width := mipDimension(int(header.Width), mipLevel)
			height := mipDimension(int(header.Height), mipLevel)

			var err error

			expected, err = expectedReadDataLength(format, width, height, limits)
			if err != nil {
				return 0, fmt.Errorf("mipmap %d: %w", i, err)
			}
		}

		if block.Magic == BlockMagicCOPY && size != int64(expected) {
			return 0, fmt.Errorf(
				"%w: mipmap %d: %w: expected %d, got %d",
				ErrDecompressBlock, i, ErrCopySizeMismatch, expected, size,
			)
		}

		if block.Magic == BlockMagicLZ4 && size < minStoredLZ4Size {
			return 0, fmt.Errorf(
				"%w: mipmap %d: %w: LZ4 size %d is below %d",
				ErrReadBlockTable, i, ErrBlockTableInvalidSize, size, minStoredLZ4Size,
			)
		}

		if size > bodyBudget-storedBytes {
			return 0, fmt.Errorf(
				"%w: block bodies exceed remaining %d input bytes",
				ErrReadLimitExceeded, bodyBudget,
			)
		}

		storedBytes += size
	}

	return storedBytes, nil
}

// expectedReadDataLength validates the raw mip payload and decoded image sizes.
func expectedReadDataLength(format bcn.Format, width, height int, limits readLimits) (int, error) {
	imageSize, err := expectedDataLengthChecked(bcn.FormatRGBA8, width, height)
	if err != nil {
		return 0, err
	}

	if imageSize > limits.maxImageBytes {
		return 0, fmt.Errorf(
			"%w: decoded image %d bytes exceeds %d",
			ErrReadLimitExceeded, imageSize, limits.maxImageBytes,
		)
	}

	size, err := expectedDataLengthChecked(format, width, height)
	if err != nil {
		if errors.Is(err, ErrInvalidFormat) {
			return 0, fmt.Errorf("%w: %s", ErrUnknownFormat, format)
		}

		return 0, err
	}

	if size > limits.maxDecodedBytes {
		return 0, fmt.Errorf("%w: decoded mip %d bytes exceeds %d", ErrReadLimitExceeded, size, limits.maxDecodedBytes)
	}

	return size, nil
}

// validateInputFileSize applies the budget to the entire file.
func validateInputFileSize(f *os.File, limits readLimits) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrReadRemainingData, err)
	}

	if info.Size() > limits.maxInputBytes {
		return fmt.Errorf("%w: input %d bytes exceeds %d", ErrReadLimitExceeded, info.Size(), limits.maxInputBytes)
	}

	return nil
}

// readAllWithLimit reads at most maxBytes bytes and reports a read-limit error otherwise.
func readAllWithLimit(r io.Reader, maxBytes int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}

	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: input exceeds %d bytes", ErrReadLimitExceeded, maxBytes)
	}

	return data, nil
}
