//go:build !unix

// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import "os"

// preserveWritePermissions keeps the temporary file's permissions on non-Unix platforms.
func preserveWritePermissions(_ *os.File, _ string) error {
	return nil
}
