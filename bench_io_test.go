// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"bytes"
	"image"
	"image/color"
	"path/filepath"
	"testing"

	"github.com/woozymasta/bcn"
)

const (
	// benchImageWidth is the source texture width in pixels for the I/O benchmarks.
	benchImageWidth = 1024

	// benchImageHeight is the source texture height in pixels for the I/O benchmarks.
	benchImageHeight = 1024

	// benchBasePixels is the number of pixels in one source image.
	benchBasePixels = benchImageWidth * benchImageHeight
)

// benchCompressionCase names one compression mode used by benchmark matrices.
type benchCompressionCase struct {
	name string
	opts CompressionOptions
}

// BenchmarkStageGenerateMipmaps measures generation of a full mip chain down to 1x1.
func BenchmarkStageGenerateMipmaps(b *testing.B) {
	img := benchImage(benchImageWidth, benchImageHeight)
	pixels := benchMipPixels(benchImageWidth, benchImageHeight, 0) - benchBasePixels

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		benchMipmaps(b, img, 0)
	}

	benchReportPixelRate(b, pixels)
}

// BenchmarkStageGenerateMipmapsByLimit compares generation capped at one and four levels.
func BenchmarkStageGenerateMipmapsByLimit(b *testing.B) {
	img := benchImage(benchImageWidth, benchImageHeight)

	for _, tc := range []struct {
		name       string
		maxMipMaps int
	}{
		{name: "Max4", maxMipMaps: 4},
		{name: "Max1", maxMipMaps: 1},
	} {
		b.Run(tc.name, func(b *testing.B) {
			// The input already is the base mip; only smaller levels are generated.
			pixels := benchMipPixels(benchImageWidth, benchImageHeight, tc.maxMipMaps) - benchBasePixels

			b.ReportAllocs()
			b.ResetTimer()

			for range b.N {
				benchMipmaps(b, img, tc.maxMipMaps)
			}

			benchReportPixelRate(b, pixels)
		})
	}
}

// BenchmarkStageEncodeMipChainDXT5 measures DXT5 encoding of a prebuilt mip chain.
func BenchmarkStageEncodeMipChainDXT5(b *testing.B) {
	img := benchImage(benchImageWidth, benchImageHeight)
	opts := benchWriteOptionsDXT5()
	mips := benchMipmaps(b, img, opts.MaxMipMaps)
	pixels := benchMipPixels(benchImageWidth, benchImageHeight, len(mips))

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		benchPayloads(b, mips, opts.Format, opts.EncodeOptions)
	}

	benchReportPixelRate(b, pixels)
}

// BenchmarkStageCompressBlocksDXT5 compares COPY, LZ4, and LZ4HC on pre-encoded DXT5 mips.
func BenchmarkStageCompressBlocksDXT5(b *testing.B) {
	img := benchImage(benchImageWidth, benchImageHeight)
	opts := benchWriteOptionsDXT5()
	mips := benchMipmaps(b, img, opts.MaxMipMaps)
	payloads := benchPayloads(b, mips, opts.Format, opts.EncodeOptions)
	payloadBytes := benchPayloadBytes(payloads)

	for _, tc := range benchCompressionCases() {
		b.Run(tc.name, func(b *testing.B) {
			compression, err := normalizeCompressionOptions(tc.opts, true)
			if err != nil {
				b.Fatalf("normalize compression %s: %v", tc.name, err)
			}

			storedBytes := benchStoredPayloadBytes(b, payloads, tc.opts)

			b.ReportAllocs()

			if compression.mode != CompressionNone {
				b.SetBytes(payloadBytes)
			}

			b.ResetTimer()

			for range b.N {
				for i, payload := range payloads {
					if _, err := compressBlockWithOptions(payload, compression); err != nil {
						b.Fatalf("compress mipmap %d with %s: %v", i, tc.name, err)
					}
				}
			}

			b.StopTimer()
			benchReportCompressionRatio(b, payloadBytes, storedBytes)
		})
	}
}

// BenchmarkContainerWriteFromBlocksDXT5 measures file output from pre-encoded DXT5 mips across compression modes.
func BenchmarkContainerWriteFromBlocksDXT5(b *testing.B) {
	img := benchImage(benchImageWidth, benchImageHeight)
	opts := benchWriteOptionsDXT5()
	mips := benchMipmaps(b, img, opts.MaxMipMaps)
	payloads := benchPayloads(b, mips, opts.Format, opts.EncodeOptions)
	payloadBytes := benchPayloadBytes(payloads)
	path := filepath.Join(b.TempDir(), "container_write.edds")
	width := img.Bounds().Dx()
	height := img.Bounds().Dy()

	for _, tc := range benchCompressionCases() {
		b.Run(tc.name, func(b *testing.B) {
			storedBytes := benchStoredPayloadBytes(b, payloads, tc.opts)

			b.ReportAllocs()
			b.SetBytes(storedBytes)
			b.ResetTimer()

			for range b.N {
				if err := WriteFromBlocksWithCompressionOptions(
					path,
					opts.Format,
					width,
					height,
					payloads,
					tc.opts,
				); err != nil {
					b.Fatalf("write from blocks with %s: %v", tc.name, err)
				}
			}

			b.StopTimer()
			benchReportCompressionRatio(b, payloadBytes, storedBytes)
		})
	}
}

// BenchmarkMainFlowWriteDXT5 measures writing an LZ4-compressed DXT5 mip chain from source pixels.
func BenchmarkMainFlowWriteDXT5(b *testing.B) {
	img := benchImage(benchImageWidth, benchImageHeight)
	path := filepath.Join(b.TempDir(), "main_flow_write_dxt5.edds")
	opts := benchWriteOptionsDXT5()

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		if err := WriteWithOptions(img, path, &opts); err != nil {
			b.Fatalf("write: %v", err)
		}
	}

	benchReportPixelRate(b, benchBasePixels)
}

// BenchmarkMainFlowEncodeDXT5Reuse measures DXT5 stream encoding with a reusable encoder and buffer.
func BenchmarkMainFlowEncodeDXT5Reuse(b *testing.B) {
	img := benchImage(benchImageWidth, benchImageHeight)
	opts := benchWriteOptionsDXT5()
	enc := NewEncoder()

	var buf bytes.Buffer

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		buf.Reset()

		if err := enc.EncodeWithOptions(&buf, img, &opts); err != nil {
			b.Fatalf("encode: %v", err)
		}
	}

	benchReportPixelRate(b, benchBasePixels)
}

// BenchmarkMainFlowWriteBGRA8 measures writing an LZ4-compressed BGRA8 mip chain from source pixels.
func BenchmarkMainFlowWriteBGRA8(b *testing.B) {
	img := benchImage(benchImageWidth, benchImageHeight)
	path := filepath.Join(b.TempDir(), "main_flow_write_bgra8.edds")
	opts := benchWriteOptionsBGRA8()

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		if err := WriteWithOptions(img, path, &opts); err != nil {
			b.Fatalf("write: %v", err)
		}
	}

	benchReportPixelRate(b, benchBasePixels)
}

// BenchmarkMainFlowReadDXT5 measures reading the largest mip from an LZ4-compressed DXT5 file.
func BenchmarkMainFlowReadDXT5(b *testing.B) {
	img := benchImage(benchImageWidth, benchImageHeight)
	opts := benchWriteOptionsDXT5()
	path := benchInputPath(b, img, opts)

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		if _, err := Read(path); err != nil {
			b.Fatalf("read: %v", err)
		}
	}

	benchReportPixelRate(b, benchBasePixels)
}

// BenchmarkMainFlowDecodeDXT5Reuse measures DXT5 stream decoding with a reusable decoder.
func BenchmarkMainFlowDecodeDXT5Reuse(b *testing.B) {
	img := benchImage(benchImageWidth, benchImageHeight)
	opts := benchWriteOptionsDXT5()

	var buf bytes.Buffer

	if err := EncodeWithOptions(&buf, img, &opts); err != nil {
		b.Fatalf("prepare input: %v", err)
	}

	data := buf.Bytes()
	dec := NewDecoder()

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		if _, err := dec.Decode(bytes.NewReader(data)); err != nil {
			b.Fatalf("decode: %v", err)
		}
	}

	benchReportPixelRate(b, benchBasePixels)
}

// BenchmarkMainFlowReadBGRA8 measures reading the largest mip from an LZ4-compressed BGRA8 file.
func BenchmarkMainFlowReadBGRA8(b *testing.B) {
	img := benchImage(benchImageWidth, benchImageHeight)
	opts := benchWriteOptionsBGRA8()
	path := benchInputPath(b, img, opts)

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		if _, err := Read(path); err != nil {
			b.Fatalf("read: %v", err)
		}
	}

	benchReportPixelRate(b, benchBasePixels)
}

// benchImage builds a deterministic image used by IO benchmarks.
func benchImage(width, height int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.Set(x, y, color.NRGBA{
				R: uint8((x*7 + y*3) & 0xff),
				G: uint8((x*13 + y*5) & 0xff),
				B: uint8((x ^ y ^ (x >> 2)) & 0xff),
				A: 255,
			})
		}
	}

	return img
}

// benchWriteOptionsDXT5 returns the representative DXT5 write configuration.
func benchWriteOptionsDXT5() WriteOptions {
	return WriteOptions{
		Format:      bcn.FormatDXT5,
		MaxMipMaps:  0,
		Compression: CompressionOptions{Mode: CompressionLZ4},
		EncodeOptions: &bcn.EncodeOptions{
			QualityLevel: bcn.QualityLevelFast,
		},
	}
}

// benchWriteOptionsBGRA8 returns the representative BGRA8 write configuration.
func benchWriteOptionsBGRA8() WriteOptions {
	return WriteOptions{
		Format:      bcn.FormatBGRA8,
		MaxMipMaps:  0,
		Compression: CompressionOptions{Mode: CompressionLZ4},
	}
}

// benchCompressionCases returns the compression matrix used by write benchmarks.
func benchCompressionCases() []benchCompressionCase {
	return []benchCompressionCase{
		{name: CompressionNone.String(), opts: CompressionOptions{Mode: CompressionNone}},
		{name: CompressionLZ4.String(), opts: CompressionOptions{Mode: CompressionLZ4}},
		{name: CompressionLZ4HC.String(), opts: CompressionOptions{Mode: CompressionLZ4HC}},
	}
}

// benchInputPath writes a benchmark EDDS file for read benchmarks.
func benchInputPath(b *testing.B, img image.Image, opts WriteOptions) string {
	b.Helper()

	path := filepath.Join(b.TempDir(), "input.edds")
	if err := WriteWithOptions(img, path, &opts); err != nil {
		b.Fatalf("prepare input file: %v", err)
	}

	return path
}

// benchMipmaps generates mipmaps with the same bcn API used by the writer.
func benchMipmaps(b *testing.B, img image.Image, maxMipMaps int) []*image.NRGBA {
	b.Helper()

	mips := bcn.GenerateMipmapsN(img, maxMipMaps, false)
	if len(mips) == 0 {
		b.Fatal("generate mipmaps: empty result")
	}

	return mips
}

// benchPayloads encodes all mip levels into the requested texture format.
func benchPayloads(b *testing.B, mips []*image.NRGBA, format bcn.Format, encOpts *bcn.EncodeOptions) [][]byte {
	b.Helper()

	payloads := make([][]byte, len(mips))
	for i, mip := range mips {
		data, _, _, err := bcn.EncodeImageWithOptions(mip, format, encOpts)
		if err != nil {
			b.Fatalf("encode mipmap %d: %v", i, err)
		}

		payloads[i] = data
	}

	return payloads
}

// benchPayloadBytes computes total encoded payload bytes for throughput reporting.
func benchPayloadBytes(payloads [][]byte) int64 {
	var total int64

	for _, p := range payloads {
		total += int64(len(p))
	}

	return total
}

// benchMipPixels counts pixels across the requested mip levels, including the base level.
func benchMipPixels(width, height, maxLevels int) int64 {
	var total int64

	for level := 0; maxLevels <= 0 || level < maxLevels; level++ {
		total += int64(width) * int64(height)

		if width == 1 && height == 1 {
			break
		}

		width, height = mipDimension(width, 1), mipDimension(height, 1)
	}

	return total
}

// benchReportPixelRate reports megapixels per second for the timed benchmark iterations.
func benchReportPixelRate(b *testing.B, pixelsPerOp int64) {
	b.StopTimer()

	seconds := b.Elapsed().Seconds()
	if pixelsPerOp > 0 && seconds > 0 {
		b.ReportMetric(float64(pixelsPerOp)*float64(b.N)/seconds/1e6, "MPix/s")
	}
}

// benchStoredPayloadBytes computes the size of the stored EDDS block bodies.
func benchStoredPayloadBytes(b *testing.B, payloads [][]byte, compressionOpts CompressionOptions) int64 {
	b.Helper()

	compression, err := normalizeCompressionOptions(compressionOpts, true)
	if err != nil {
		b.Fatalf("normalize compression %s: %v", compressionOpts.Mode, err)
	}

	var total int64

	for i, payload := range payloads {
		block, err := compressBlockWithOptions(payload, compression)
		if err != nil {
			b.Fatalf("compress mipmap %d with %s: %v", i, compressionOpts.Mode, err)
		}

		total += int64(block.Size)
	}

	return total
}

// benchReportCompressionRatio reports raw/stored payload ratio for matrix benchmarks.
func benchReportCompressionRatio(b *testing.B, rawBytes, storedBytes int64) {
	b.Helper()

	if storedBytes <= 0 {
		b.Fatal("stored payload is empty")
	}

	b.ReportMetric(float64(rawBytes)/float64(storedBytes), "raw/stored")
}
