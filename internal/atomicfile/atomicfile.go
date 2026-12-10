// Package atomicfile replaces a file's contents in one step, so a reader — or
// the next launch after a crash — sees either the old file or the new one and
// never something in between.
//
// alpaca's state is small and precious: an API key, a private key, a chat
// history. Each is rewritten whole, and a save that dies halfway must not take
// the previous copy down with it.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
)

// Write atomically replaces path with data, leaving it with exactly perm.
//
// The temp file is created in the destination directory so the rename stays on
// one filesystem, where it is atomic. The directory must already exist; callers
// own its creation because they also own its permissions.
//
// The mode is set on the temp file rather than passed to an open call, so the
// result does not depend on the umask or on what the file being replaced
// happened to have — a key that was somehow left readable comes out private.
func Write(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename succeeds

	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	// Flushed before the rename, not after: a rename can reach the disk ahead
	// of the data it points at, and a power loss in that window leaves a
	// zero-length file under the real name on some filesystems.
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("install %s: %w", filepath.Base(path), err)
	}
	return nil
}
