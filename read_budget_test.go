// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"io"
	"testing"
	"testing/iotest"

	"github.com/woozymasta/bcn"
)

// budgetNoEndSeeker simulates an input whose end position is unavailable.
type budgetNoEndSeeker struct {
	*bytes.Reader // backing fixture with ordinary read and offset seeking
}

// budgetReaderFunc adapts a read function to an io.Reader for boundary tests.
type budgetReaderFunc func([]byte) (int, error)

// Seek moves the cursor even when the end position is unavailable.
func (r *budgetNoEndSeeker) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekEnd {
		_, _ = r.Reader.Seek(0, io.SeekStart)

		return 0, errors.ErrUnsupported
	}

	return r.Reader.Seek(offset, whence)
}

// Read calls the underlying test function.
func (r budgetReaderFunc) Read(p []byte) (int, error) {
	return r(p)
}

// TestReadInputBudgetBoundary compares exact, undersized, and oversized budgets across read paths.
func TestReadInputBudgetBoundary(t *testing.T) {
	t.Parallel()

	const prefix = "bytes before the EDDS image"

	for _, current := range []bool{false, true} {
		t.Run(fmt.Sprintf("current=%t", current), func(t *testing.T) {
			t.Parallel()

			data := makeInputBudgetFixture(t, current)
			path := writeReadFixture(t, data)
			dec := NewDecoder()

			for _, delta := range []int64{-1, 0, 1} {
				t.Run(fmt.Sprintf("limit%+d", delta), func(t *testing.T) {
					opts := &ReadOptions{MaxInputBytes: int64(len(data)) + delta}

					seekable := bytes.NewReader([]byte(prefix + string(data)))
					if _, err := seekable.Seek(int64(len(prefix)), io.SeekStart); err != nil {
						t.Fatalf("seek to fixture: %v", err)
					}

					noEnd := &budgetNoEndSeeker{Reader: bytes.NewReader([]byte(prefix + string(data)))}
					if _, err := noEnd.Seek(int64(len(prefix)), io.SeekStart); err != nil {
						t.Fatalf("seek to fixture without SeekEnd: %v", err)
					}

					for _, tc := range []struct {
						name   string
						decode func() (image.Image, error)
					}{
						{name: "file", decode: func() (image.Image, error) { return ReadWithOptions(path, opts) }},
						{name: "seekable", decode: func() (image.Image, error) { return dec.DecodeWithOptions(seekable, opts) }},
						{name: "no-seek-end", decode: func() (image.Image, error) { return dec.DecodeWithOptions(noEnd, opts) }},
						{
							name: "sequential",
							decode: func() (image.Image, error) {
								return dec.DecodeWithOptions(bytes.NewBuffer(data), opts)
							},
						},
					} {
						img, err := tc.decode()
						if delta < 0 {
							if !errors.Is(err, ErrReadLimitExceeded) {
								t.Errorf("%s error = %v, want %v", tc.name, err, ErrReadLimitExceeded)
							}

							continue
						}

						if err != nil {
							t.Errorf("%s decode: %v", tc.name, err)

							continue
						}

						if img.Bounds() != image.Rect(0, 0, 2, 1) {
							t.Errorf("%s bounds = %v, want 2x1", tc.name, img.Bounds())
						}
					}
				})
			}
		})
	}
}

// TestReadInputBudgetPreflight rejects over-budget current input before any body read or seek.
func TestReadInputBudgetPreflight(t *testing.T) {
	t.Parallel()

	full := makeInputBudgetFixture(t, true)
	table := full[:len(full)-3*len(readFixturePixel)]
	opts := &ReadOptions{MaxInputBytes: int64(len(full) - 1)}

	for _, path := range []string{"seekable", "sequential"} {
		reader := &guardedBlockTableReader{Reader: bytes.NewReader(table), tableEnd: int64(len(table))}

		var input io.Reader = reader

		if path == "sequential" {
			input = struct{ io.Reader }{Reader: reader}
		}

		_, err := DecodeWithOptions(input, opts)
		if !errors.Is(err, ErrReadLimitExceeded) {
			t.Errorf("%s error = %v, want %v", path, err, ErrReadLimitExceeded)
		}

		if reader.bodyReads != 0 || reader.bodySeeks != 0 {
			t.Errorf("%s attempted %d body reads and %d body seeks", path, reader.bodyReads, reader.bodySeeks)
		}
	}

	_, err := ReadWithOptions(writeReadFixture(t, table), opts)
	if !errors.Is(err, ErrReadLimitExceeded) {
		t.Errorf("file error = %v, want %v", err, ErrReadLimitExceeded)
	}
}

// TestReadInputBudgetHeaders covers limits during the DDS header, lookahead and table reads.
func TestReadInputBudgetHeaders(t *testing.T) {
	t.Parallel()

	data := makeInputBudgetFixture(t, true)

	const headerSize = 4 + bcn.DDSHeaderSize

	for _, tc := range []struct {
		max  int64
		want error
	}{
		{max: headerSize - 1, want: ErrDDSHeaderRead},
		{max: headerSize + 3, want: ErrReadBlockTable},
		{max: headerSize + 15, want: ErrReadBlockTable},
	} {
		opts := &ReadOptions{MaxInputBytes: tc.max}
		seekable := bytes.NewReader(data)
		sequential := bytes.NewBuffer(data)

		for _, reader := range []io.Reader{seekable, sequential} {
			_, err := DecodeWithOptions(reader, opts)
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrReadLimitExceeded) {
				t.Errorf(
					"%T with limit %d: error = %v, want %v and %v",
					reader, tc.max, err, tc.want, ErrReadLimitExceeded,
				)
			}
		}

		if int64(len(data)-sequential.Len()) > tc.max || int64(len(data)-seekable.Len()) > tc.max {
			t.Errorf("reader advanced beyond budget %d", tc.max)
		}
	}
}

// TestReadInputBudgetTrailingData distinguishes a single current image from whole-file reads.
func TestReadInputBudgetTrailingData(t *testing.T) {
	t.Parallel()

	data := makeInputBudgetFixture(t, true)
	opts := &ReadOptions{MaxInputBytes: int64(len(data))}
	trailing := []byte("trailing bytes")
	data = append(data, trailing...)

	for _, reader := range []interface {
		io.Reader
		Len() int
	}{bytes.NewReader(data), bytes.NewBuffer(data)} {
		if _, err := DecodeWithOptions(reader, opts); err != nil {
			t.Errorf("%T decode: %v", reader, err)
		}

		if reader.Len() != len(trailing) {
			t.Errorf("%T remaining = %d, want %d", reader, reader.Len(), len(trailing))
		}
	}

	_, err := ReadWithOptions(writeReadFixture(t, data), opts)
	if !errors.Is(err, ErrReadLimitExceeded) {
		t.Errorf("file error = %v, want %v", err, ErrReadLimitExceeded)
	}
}

// TestReadInputBudgetTruncatedSeek checks skipped bodies and restores position after failed SeekEnd.
func TestReadInputBudgetTruncatedSeek(t *testing.T) {
	t.Parallel()

	full := makeInputBudgetFixture(t, true)

	const largeBodyBytes = 2 * len(readFixturePixel)

	for _, tc := range []struct {
		trim  int
		want  error
		cause error
	}{
		{trim: largeBodyBytes + 1, want: ErrSkipBlockBody, cause: io.EOF},
		{trim: largeBodyBytes - 1, want: ErrReadBlockBody, cause: io.ErrUnexpectedEOF},
	} {
		truncated := full[:len(full)-tc.trim]

		for _, reader := range []io.ReadSeeker{
			bytes.NewReader(truncated),
			&budgetNoEndSeeker{Reader: bytes.NewReader(truncated)},
		} {
			_, err := Decode(reader)
			if !errors.Is(err, tc.want) || !errors.Is(err, tc.cause) {
				t.Errorf("%T decode = %v, want %v and %v", reader, err, tc.want, tc.cause)
			}
		}
	}
}

// TestReadInputBudgetLegacyProbe covers exact EOF and errors at the single-byte probe.
func TestReadInputBudgetLegacyProbe(t *testing.T) {
	t.Parallel()

	data := makeInputBudgetFixture(t, false)
	opts := &ReadOptions{MaxInputBytes: int64(len(data))}

	if _, err := DecodeWithOptions(iotest.DataErrReader(bytes.NewReader(data)), opts); err != nil {
		t.Errorf("legacy n>0 with EOF at the limit: %v", err)
	}

	for _, tc := range []struct {
		name string
		n    int
		err  error
		want error
	}{
		{name: "over-budget", n: 1, err: io.EOF, want: ErrReadLimitExceeded},
		{name: "non-EOF", n: 1, err: io.ErrClosedPipe, want: io.ErrClosedPipe},
		{name: "no-progress", want: io.ErrNoProgress},
	} {
		var probeReads int

		probe := budgetReaderFunc(func(p []byte) (int, error) {
			probeReads++

			if len(p) != 1 {
				t.Errorf("%s probe requested %d bytes, want 1", tc.name, len(p))
			}

			return tc.n, tc.err
		})
		input := io.MultiReader(bytes.NewReader(data), probe)
		_, err := DecodeWithOptions(input, opts)

		if !errors.Is(err, tc.want) {
			t.Errorf("%s error = %v, want %v", tc.name, err, tc.want)
		}

		if probeReads == 0 || (probeReads != 1 && !errors.Is(tc.want, io.ErrNoProgress)) {
			t.Errorf("%s probe reads = %d", tc.name, probeReads)
		}
	}
}

// TestReadLimitedReader verifies zero-length and stalled reads at the budget boundary.
func TestReadLimitedReader(t *testing.T) {
	t.Parallel()

	var calls int

	reader := &limitedReader{r: budgetReaderFunc(func([]byte) (int, error) {
		calls++

		return 0, nil
	})}

	if n, err := reader.Read(nil); n != 0 || err != nil || calls != 0 {
		t.Errorf("empty read = (%d, %v), underlying calls = %d", n, err, calls)
	}

	reader.remaining = 1
	if _, err := reader.Read(make([]byte, 1)); !errors.Is(err, io.ErrNoProgress) {
		t.Errorf("stalled read error = %v, want %v", err, io.ErrNoProgress)
	}
}

// makeInputBudgetFixture makes a 2x1 legacy image or a current image with one smaller mip.
func makeInputBudgetFixture(t *testing.T, current bool) []byte {
	t.Helper()

	header := newReadFixtureHeader(t)
	header.Width = 2
	body := readFixturePixel + readFixturePixel

	if current {
		header.Caps |= bcn.DDSCapsMipmap
		header.MipMapCount = 2
		body = "COPY\x04\x00\x00\x00COPY\x08\x00\x00\x00" + readFixturePixel + body
	}

	return makeReadFixture(t, header, nil, body)
}
