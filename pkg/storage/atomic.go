package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrSyncDirectory marks a failure to fsync the parent directory after rename.
var ErrSyncDirectory = errors.New("sync parent directory")

// AtomicWriteFile writes data to a temporary sibling file, applies perm,
// fsyncs the file, atomically renames it over path, and fsyncs the parent dir.
func AtomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	dirPerm := os.FileMode(0755)
	if perm&0077 == 0 {
		dirPerm = 0700
	}
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", path, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	if err := SyncDirectory(dir); err != nil {
		return fmt.Errorf("%w: %w", ErrSyncDirectory, err)
	}
	return nil
}
