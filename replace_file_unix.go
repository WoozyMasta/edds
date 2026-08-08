// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

//go:build !windows

package edds

import "os"

// replaceFile atomically replaces path with tempPath on POSIX filesystems.
func replaceFile(tempPath, path string) error {
	return os.Rename(tempPath, path)
}
