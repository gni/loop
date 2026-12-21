package observation

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/gni/loop/pkg/domain/diagnostic"
	"github.com/gni/loop/pkg/storage"
)

type FileObservation struct {
	Path    string
	SHA256  string
	ModTime time.Time
	Size    int64
	ReadAt  time.Time
	Lines   int
	Ranges  []LineRange
}

type LineRange struct {
	Start, End int
}

type FileObservationTracker struct {
	mu           sync.RWMutex
	observations map[string]FileObservation
	disabled     bool
}

func NewFileObservationTracker() *FileObservationTracker {
	return &FileObservationTracker{
		observations: make(map[string]FileObservation),
	}
}

func (fot *FileObservationTracker) SetDisabled(disabled bool) {
	if fot == nil {
		return
	}
	fot.mu.Lock()
	defer fot.mu.Unlock()
	if fot.disabled == disabled {
		return
	}
	fot.disabled = disabled
	fot.observations = make(map[string]FileObservation)
}

func (obs FileObservation) fullyRead() bool {
	return len(obs.Ranges) == 1 && obs.Ranges[0].Start == 1 && obs.Ranges[0].End >= obs.Lines
}

// Only complete lines count toward a whole-file replacement. Coalesce all
// adjoining pages, including when a later read fills a gap between two pages.
func (obs *FileObservation) cover(start, end int) {
	if start < 1 || start > end {
		return
	}
	kept := obs.Ranges[:0]
	for _, page := range obs.Ranges {
		if start > page.End+1 || end < page.Start-1 {
			kept = append(kept, page)
			continue
		}
		start = min(start, page.Start)
		end = max(end, page.End)
	}
	obs.Ranges = append(kept, LineRange{start, end})
	if len(obs.Ranges) > 128 {
		obs.Ranges = append([]LineRange(nil), obs.Ranges[len(obs.Ranges)-128:]...)
	}
}

func (fot *FileObservationTracker) RecordRead(path string, data []byte) {
	fot.record(path, data, nil, false)
}

func (fot *FileObservationTracker) RecordReadRange(path string, data []byte, start, end int, complete bool) {
	if !complete {
		end = 0
	}
	fot.record(path, data, &LineRange{start, end}, false)
}

func (fot *FileObservationTracker) RecordMutation(path string, data []byte) {
	fot.record(path, data, nil, true)
}

func (fot *FileObservationTracker) record(path string, data []byte, page *LineRange, mutation bool) {
	if fot == nil {
		return
	}
	hash := sha256.Sum256(data)
	revision := hex.EncodeToString(hash[:])
	fot.mu.Lock()
	defer fot.mu.Unlock()
	if fot.disabled {
		return
	}
	path = filepath.Clean(path)
	entry, known := fot.observations[path]
	// Targeted edits do not reveal the rest of a partially read file.
	full := page == nil && (!mutation || !known || entry.fullyRead())
	if entry.SHA256 != revision {
		lines := bytes.Count(data, []byte{'\n'})
		if len(data) == 0 || data[len(data)-1] != '\n' {
			lines++
		}
		entry = FileObservation{Path: path, SHA256: revision, Size: int64(len(data)), Lines: lines}
	}
	entry.ReadAt = time.Now()
	if info, err := os.Stat(path); err == nil {
		entry.ModTime = info.ModTime()
	}
	if full {
		entry.Ranges = []LineRange{{1, entry.Lines}}
	} else if page != nil {
		entry.cover(page.Start, min(page.End, entry.Lines))
	}
	fot.observations[path] = entry
}

func (fot *FileObservationTracker) Snapshot(path string) (FileObservation, bool) {
	if fot == nil {
		return FileObservation{}, false
	}
	fot.mu.RLock()
	defer fot.mu.RUnlock()
	entry, ok := fot.observations[filepath.Clean(path)]
	entry.Ranges = slices.Clone(entry.Ranges)
	return entry, ok
}

// InvalidateCoverage keeps the safety revision while dropping unconfirmed ranges
// if hooks or final output pruning no longer retain the original source page.
func (fot *FileObservationTracker) InvalidateCoverage(path string) {
	if fot == nil {
		return
	}
	fot.mu.Lock()
	defer fot.mu.Unlock()
	path = filepath.Clean(path)
	if entry, ok := fot.observations[path]; ok {
		entry.Ranges = nil
		fot.observations[path] = entry
	}
}

func (fot *FileObservationTracker) CheckMutationAllowed(absPath string, isEdit bool) error {
	return fot.checkFile(absPath, isEdit, !isEdit)
}

// RecheckRevision repeats the disk comparison under the recovery lock after
// the tool-specific edit or replacement guard has already passed.
func (fot *FileObservationTracker) RecheckRevision(absPath string) error {
	return fot.checkFile(absPath, false, false)
}

func (fot *FileObservationTracker) checkFile(absPath string, requireExisting, requireFullRead bool) error {
	if fot == nil {
		return nil
	}
	fot.mu.RLock()
	defer fot.mu.RUnlock()
	if fot.disabled {
		return nil
	}

	cleanPath := filepath.Clean(absPath)
	base := filepath.Base(cleanPath)

	fi, err := os.Stat(cleanPath)
	if err != nil {
		if os.IsNotExist(err) {
			if requireExisting {
				return &diagnostic.Error{Code: diagnostic.MissingPath, Target: cleanPath, Cause: fmt.Errorf("cannot edit '%s': file does not exist on disk. Locate the intended existing file before retrying", base)}
			}
			return nil
		}
		return fmt.Errorf("cannot inspect '%s' before mutation: %w", base, err)
	}

	if !fi.Mode().IsRegular() {
		return fmt.Errorf("cannot modify '%s': target is not a regular file", base)
	}

	obs, exists := fot.observations[cleanPath]
	if !exists {
		return &diagnostic.Error{Code: diagnostic.ReadRequired, Target: cleanPath, Cause: fmt.Errorf("cannot modify '%s': file has not been read in this session. You must call 'read' with path '%s' first to inspect its contents before editing or overwriting", base, cleanPath)}
	}

	if fi.Size() != obs.Size {
		return &diagnostic.Error{Code: diagnostic.RevisionChanged, Target: cleanPath, Cause: fmt.Errorf("cannot modify '%s': file size changed since your last read; read '%s' again", base, cleanPath)}
	}
	if requireFullRead && !obs.fullyRead() {
		return &diagnostic.Error{Code: diagnostic.ReadRequired, Target: cleanPath, Cause: fmt.Errorf("cannot overwrite %q after a partial read. Read the remaining lines or use edit for a targeted change", base)}
	}
	if fi.Size() > 20*1024*1024 {
		if !fi.ModTime().Equal(obs.ModTime) {
			return &diagnostic.Error{Code: diagnostic.RevisionChanged, Target: cleanPath, Cause: fmt.Errorf("cannot modify '%s': large file changed since your last read; read '%s' again", base, cleanPath)}
		}
		return nil
	}
	diskData, err := storage.ReadFile(cleanPath, 20<<20)
	if err != nil {
		return fmt.Errorf("cannot verify file '%s' before mutation: %w", base, err)
	}
	diskHash := sha256.Sum256(diskData)
	if hex.EncodeToString(diskHash[:]) != obs.SHA256 {
		return &diagnostic.Error{Code: diagnostic.RevisionChanged, Target: cleanPath, Cause: fmt.Errorf("cannot modify '%s': file was modified on disk since your last read (SHA256 mismatch). Please call 'read' with path '%s' first to view the latest contents before making modifications", base, cleanPath)}
	}

	return nil
}

func (fot *FileObservationTracker) Forget(absPath string) {
	if fot == nil {
		return
	}
	if absPath == "" {
		return
	}
	cleanPath := filepath.Clean(absPath)
	fot.mu.Lock()
	defer fot.mu.Unlock()
	if !fot.disabled {
		delete(fot.observations, cleanPath)
	}
}

func (fot *FileObservationTracker) ForgetAll() {
	if fot == nil {
		return
	}
	fot.mu.Lock()
	defer fot.mu.Unlock()
	if !fot.disabled {
		fot.observations = make(map[string]FileObservation)
	}
}
