// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

const (
	// maxInt bounds lengths and sizes represented by the native int type.
	maxInt = int(^uint(0) >> 1)

	// maxInt32 bounds sizes stored in signed EDDS block fields.
	maxInt32 = int(^uint32(0) >> 1)

	// maxUint32 bounds values stored in unsigned DDS header fields.
	maxUint32 = uint64(^uint32(0))
)

// i32FromInt converts an int to an int32.
func i32FromInt(n int) (int32, error) {
	if n < 0 || n > maxInt32 {
		return 0, ErrSizeOverflow
	}

	return int32(n), nil
}

// u32FromInt converts an int to a uint32.
func u32FromInt(n int) (uint32, error) {
	if n < 0 {
		return 0, ErrSizeOverflow
	}

	return u32FromUint64(uint64(n))
}

// u32FromUint64 checks a wide size before narrowing it to a DDS header field.
func u32FromUint64(n uint64) (uint32, error) {
	if n > maxUint32 {
		return 0, ErrSizeOverflow
	}

	return uint32(n), nil
}
