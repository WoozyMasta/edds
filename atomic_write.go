// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"fmt"
	"os"
	"path/filepath"
)

// writeFileAtomic writes to a sibling temporary file and replaces path on success.
func writeFileAtomic(path string, write func(*os.File) error) (err error) {
	dir, base := filepath.Dir(path), filepath.Base(path)

	temp, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return fmt.Errorf("%w: %q: %w", ErrCreateFile, path, err)
	}

	tempPath := temp.Name()
	removeTemp := true

	defer func() {
		if removeTemp {
			_ = temp.Close()
			_ = os.Remove(tempPath)
		}
	}()

	if err := write(temp); err != nil {
		return err
	}

	modeErr := preserveWritePermissions(temp, path)
	if err := temp.Close(); err != nil {
		return fmt.Errorf("%w: close temporary file: %w", ErrAtomicWrite, err)
	}

	if modeErr != nil {
		return fmt.Errorf("%w: preserve permissions for %q: %w", ErrAtomicWrite, path, modeErr)
	}

	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("%w: replace %q: %w", ErrAtomicWrite, path, err)
	}

	removeTemp = false

	return nil
}
