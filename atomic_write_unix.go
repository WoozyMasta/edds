//go:build unix

// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"errors"
	"os"
	"syscall"
)

// preserveWritePermissions copies regular-file permission bits onto the temporary file
// when both files have the same owner and group.
func preserveWritePermissions(temp *os.File, path string) error {
	dst, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}

	if !dst.Mode().IsRegular() {
		return nil
	}

	src, err := temp.Stat()
	if err != nil {
		return err
	}

	mode := dst.Mode().Perm()
	if mode == src.Mode().Perm() {
		return nil
	}

	// Copying mode bits to different owners could give access to different users.
	dstOwner, dstOK := dst.Sys().(*syscall.Stat_t)
	srcOwner, srcOK := src.Sys().(*syscall.Stat_t)

	if !dstOK || !srcOK || dstOwner.Uid != srcOwner.Uid || dstOwner.Gid != srcOwner.Gid {
		return nil
	}

	return temp.Chmod(mode)
}
