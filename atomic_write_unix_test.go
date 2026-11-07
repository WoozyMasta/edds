//go:build unix

// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"os"
	"path/filepath"
	"testing"
)

// TestWriteFileAtomicPreservesPermissions checks the new-file and replacement modes.
func TestWriteFileAtomicPreservesPermissions(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "texture.edds")
	write := func(f *os.File) error {
		_, err := f.WriteString("texture")

		return err
	}

	if err := writeFileAtomic(path, write); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if mode := info.Mode().Perm(); mode&^0o600 != 0 {
		t.Fatalf("new file mode = %04o, want at most 0600", mode)
	}

	// #nosec G302 -- This test checks preservation of group read access.
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}

	if err := writeFileAtomic(path, write); err != nil {
		t.Fatal(err)
	}

	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if mode := info.Mode().Perm(); mode != 0o640 {
		t.Fatalf("replacement mode = %04o, want 0640", mode)
	}
}
