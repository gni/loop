package db

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/gni/loop/pkg/storage"
)

// File locks precede the cache mutex. Waiting for another process must never
// reserve the cache for that entire wait. Cancellation is checked again before
// returning ownership; a started mutation finishes its commit or rollback.
func (s *JSONLStore) lockStore(ctx context.Context, exclusive bool) (func(), error) {
	releaseFile, err := s.fileLock(ctx, exclusive)
	if err != nil {
		return nil, err
	}
	if err := storage.LockMutexContext(ctx, &s.core.mu); err != nil {
		releaseFile()
		return nil, err
	}
	return func() {
		s.core.mu.Unlock()
		releaseFile()
	}, nil
}

func (s *JSONLStore) fileLock(ctx context.Context, exclusive bool) (func(), error) {
	return storage.LockContext(ctx, filepath.Join(s.core.dir, ".store.lock"), exclusive)
}

func contextReader(ctx context.Context, r io.Reader) io.Reader {
	return storage.NewContextReader(ctx, r)
}

const maxSessionRepairBytes = 64 << 20

func readSessionFile(ctx context.Context, path string) ([]byte, error) {
	file, err := storage.OpenRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(contextReader(ctx, file), maxSessionRepairBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSessionRepairBytes {
		return nil, fmt.Errorf("session file exceeds %d bytes", maxSessionRepairBytes)
	}
	return data, nil
}
