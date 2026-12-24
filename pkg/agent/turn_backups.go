package agent

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gni/loop/pkg/storage"
	"github.com/gni/loop/pkg/ui/style"
)

const (
	maxTurnBackups      = 20
	maxSingleBackupSize = 10 << 20 // 10 MiB per file snapshot
	maxTotalBackupSize  = 64 << 20 // 64 MiB per session
)

type fileStateSnapshot struct {
	existed bool
	perm    os.FileMode
	data    []byte
	hasData bool
	hash    [32]byte
	hasHash bool
}

type fileBackupEntry struct {
	path      string
	relPath   string
	before    fileStateSnapshot
	after     fileStateSnapshot
	committed bool
}

type turnBackup struct {
	id         uint64
	prompt     string
	timestamp  time.Time
	entries    map[string]*fileBackupEntry
	order      []string
	skipped    []string
	skippedSet map[string]bool
	bytes      int64
}

// TurnBackupSummary describes a point in the per-turn file backup timeline.
type TurnBackupSummary struct {
	ID        uint64
	Prompt    string
	Timestamp time.Time
	Files     []string
	Skipped   []string
	Active    bool
}

// TurnBackupTimeline exposes the linear Git-like backup history and current HEAD.
type TurnBackupTimeline struct {
	HeadID    uint64 // 0 means initial state (before the oldest retained turn)
	LatestID  uint64
	HeadIndex int // 0 for #0, otherwise 1..len(Entries)
	Entries   []TurnBackupSummary
}

// RollbackResult summarizes switching HEAD between backup states.
type RollbackResult struct {
	FromID          uint64
	ToID            uint64
	AlreadyAtTarget bool
	NotFound        bool
	Restored        []string
	Deleted         []string
	Skipped         []string
	Conflicts       []string
	RestoredPaths   []string
	DeletedPaths    []string
}

// TurnBackupStore keeps a linear, Git-like timeline of per-turn file backups
// (one pre-turn and one post-turn snapshot per (turn, file)) for native
// write/edit mutations in memory for the active session.
type TurnBackupStore struct {
	mu             sync.Mutex
	nextID         uint64
	activeID       uint64
	activePrompt   string
	activeTime     time.Time
	pending        map[string]*fileBackupEntry
	pendingSkipped map[string]string
	turns          []*turnBackup
	cursor         int // 0 = before turns[0], len(turns) = at latest turn
	totalBytes     int64
	perFileLimit   int64
	totalLimit     int64
	maxTurns       int
}

func NewTurnBackupStore() *TurnBackupStore {
	return &TurnBackupStore{
		perFileLimit: maxSingleBackupSize,
		totalLimit:   maxTotalBackupSize,
		maxTurns:     maxTurnBackups,
	}
}

func (s *TurnBackupStore) BeginTurn(prompt string) uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	s.activeID = s.nextID
	s.activePrompt = truncateBackupPrompt(prompt)
	s.activeTime = time.Now()
	s.pending = nil
	s.pendingSkipped = nil
	return s.activeID
}

func (s *TurnBackupStore) EndTurn(id uint64) {
	if s == nil || id == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeID == id {
		s.activeID = 0
		s.activePrompt = ""
		s.activeTime = time.Time{}
		s.pending = nil
		s.pendingSkipped = nil
	}
}

func (s *TurnBackupStore) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.turns)
	s.turns = nil
	s.cursor = 0
	s.totalBytes = 0
	s.nextID = 0
	s.activeID = 0
	s.activePrompt = ""
	s.activeTime = time.Time{}
	s.pending = nil
	s.pendingSkipped = nil
}

func (s *TurnBackupStore) Count() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.turns)
}

func (s *TurnBackupStore) Timeline() TurnBackupTimeline {
	if s == nil {
		return TurnBackupTimeline{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.timelineLocked()
}

func (s *TurnBackupStore) timelineLocked() TurnBackupTimeline {
	tl := TurnBackupTimeline{
		HeadIndex: s.cursor,
	}
	if len(s.turns) > 0 {
		tl.LatestID = s.turns[len(s.turns)-1].id
	}
	if s.cursor > 0 && s.cursor <= len(s.turns) {
		tl.HeadID = s.turns[s.cursor-1].id
	}
	tl.Entries = make([]TurnBackupSummary, 0, len(s.turns))
	for i, tb := range s.turns {
		files := make([]string, 0, len(tb.order))
		for _, path := range tb.order {
			if e, ok := tb.entries[path]; ok && e.committed {
				files = append(files, e.relPath)
			}
		}
		tl.Entries = append(tl.Entries, TurnBackupSummary{
			ID:        tb.id,
			Prompt:    tb.prompt,
			Timestamp: tb.timestamp,
			Files:     files,
			Skipped:   append([]string(nil), tb.skipped...),
			Active:    i+1 == s.cursor,
		})
	}
	return tl
}

func (s *TurnBackupStore) RecordPreMutation(path, workspaceRoot string) {
	if s == nil || path == "" {
		return
	}
	absPath := filepath.Clean(path)
	relPath := relativeBackupPath(absPath, workspaceRoot)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeID == 0 {
		return
	}
	if tb := s.activeTurnLocked(); tb != nil {
		if _, exists := tb.entries[absPath]; exists || tb.skippedSet[absPath] {
			return
		}
	}
	if _, exists := s.pending[absPath]; exists {
		return
	}
	if _, skipped := s.pendingSkipped[absPath]; skipped {
		return
	}

	if s.pending == nil {
		s.pending = make(map[string]*fileBackupEntry)
	}
	if s.pendingSkipped == nil {
		s.pendingSkipped = make(map[string]string)
	}

	info, err := os.Lstat(absPath)
	if os.IsNotExist(err) {
		s.pending[absPath] = &fileBackupEntry{
			path:    absPath,
			relPath: relPath,
			before:  fileStateSnapshot{existed: false},
		}
		return
	}
	if err != nil {
		s.pendingSkipped[absPath] = fmt.Sprintf("%s (%v)", relPath, err)
		return
	}
	if !info.Mode().IsRegular() {
		s.pendingSkipped[absPath] = fmt.Sprintf("%s (non-regular file)", relPath)
		return
	}
	if info.Size() > s.perFileLimit {
		s.pendingSkipped[absPath] = fmt.Sprintf("%s (exceeds %d MiB limit)", relPath, s.perFileLimit>>20)
		return
	}
	data, err := storage.ReadFile(absPath, s.perFileLimit)
	if err != nil {
		s.pendingSkipped[absPath] = fmt.Sprintf("%s (%v)", relPath, err)
		return
	}

	s.pending[absPath] = &fileBackupEntry{
		path:    absPath,
		relPath: relPath,
		before: fileStateSnapshot{
			existed: true,
			perm:    info.Mode().Perm(),
			data:    data,
			hasData: true,
			hash:    sha256.Sum256(data),
			hasHash: true,
		},
	}
}

func (s *TurnBackupStore) RecordPostMutation(path string, data []byte) {
	if s == nil || path == "" {
		return
	}
	absPath := filepath.Clean(path)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeID == 0 {
		return
	}

	var tb *turnBackup
	var entry *fileBackupEntry
	if active := s.activeTurnLocked(); active != nil {
		tb = active
		entry = active.entries[absPath]
	}

	if entry == nil {
		if reason, wasSkipped := s.pendingSkipped[absPath]; wasSkipped {
			delete(s.pendingSkipped, absPath)
			tb = s.ensureActiveTurnLocked()
			s.addSkippedLocked(tb, absPath, reason)
			return
		}
		staged, ok := s.pending[absPath]
		if !ok {
			return
		}
		delete(s.pending, absPath)
		tb = s.ensureActiveTurnLocked()
		beforeSize := int64(len(staged.before.data))
		for s.totalBytes+beforeSize > s.totalLimit && len(s.turns) > 1 {
			s.evictOldestLocked()
		}
		if s.totalBytes+beforeSize > s.totalLimit {
			s.addSkippedLocked(tb, absPath, fmt.Sprintf("%s (backup memory cap reached)", staged.relPath))
			return
		}
		tb.entries[absPath] = staged
		tb.order = append(tb.order, absPath)
		tb.bytes += beforeSize
		s.totalBytes += beforeSize
		entry = staged
	}

	perm := entry.before.perm
	if perm == 0 {
		perm = 0644
	}
	if info, err := os.Lstat(absPath); err == nil && info.Mode().IsRegular() {
		perm = info.Mode().Perm()
	}

	if old := int64(len(entry.after.data)); old > 0 {
		tb.bytes -= old
		s.totalBytes -= old
		entry.after.data = nil
		entry.after.hasData = false
	}

	entry.after.existed = true
	entry.after.perm = perm
	entry.after.hash = sha256.Sum256(data)
	entry.after.hasHash = true
	entry.committed = true

	size := int64(len(data))
	if size > s.perFileLimit {
		s.addSkippedLocked(tb, absPath, fmt.Sprintf("%s (redo exceeds %d MiB limit)", entry.relPath, s.perFileLimit>>20))
		return
	}
	for s.totalBytes+size > s.totalLimit && len(s.turns) > 1 {
		s.evictOldestLocked()
	}
	if s.totalBytes+size > s.totalLimit {
		s.addSkippedLocked(tb, absPath, fmt.Sprintf("%s (redo memory cap reached)", entry.relPath))
		return
	}
	entry.after.data = slices.Clone(data)
	entry.after.hasData = true
	tb.bytes += size
	s.totalBytes += size
}

// Rollback steps HEAD backward by count turns (preserving redo history).
func (s *TurnBackupStore) Rollback(count int, force bool, safePath func(string) (string, error)) RollbackResult {
	if s == nil {
		return RollbackResult{}
	}
	if count <= 0 {
		count = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.turns) == 0 || s.cursor == 0 {
		return RollbackResult{FromID: s.headIDLocked(), ToID: s.headIDLocked(), AlreadyAtTarget: true}
	}
	target := s.cursor - count
	if target < 0 {
		target = 0
	}
	return s.switchToLocked(target, force, safePath)
}

// StepForward moves HEAD forward by count turns along the redo tail.
func (s *TurnBackupStore) StepForward(count int, force bool, safePath func(string) (string, error)) RollbackResult {
	if s == nil {
		return RollbackResult{}
	}
	if count <= 0 {
		count = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.turns) == 0 || s.cursor >= len(s.turns) {
		return RollbackResult{FromID: s.headIDLocked(), ToID: s.headIDLocked(), AlreadyAtTarget: true}
	}
	target := s.cursor + count
	if target > len(s.turns) {
		target = len(s.turns)
	}
	return s.switchToLocked(target, force, safePath)
}

// SwitchToID jumps HEAD to backup ID (0 = initial state before the first retained turn).
func (s *TurnBackupStore) SwitchToID(id uint64, force bool, safePath func(string) (string, error)) RollbackResult {
	if s == nil {
		return RollbackResult{NotFound: true}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.turns) == 0 {
		if id == 0 {
			return RollbackResult{AlreadyAtTarget: true}
		}
		return RollbackResult{NotFound: true}
	}
	if id == 0 {
		return s.switchToLocked(0, force, safePath)
	}
	for i, tb := range s.turns {
		if tb.id == id {
			return s.switchToLocked(i+1, force, safePath)
		}
	}
	return RollbackResult{FromID: s.headIDLocked(), NotFound: true}
}

// SwitchToLatest moves HEAD to the newest recorded backup turn.
func (s *TurnBackupStore) SwitchToLatest(force bool, safePath func(string) (string, error)) RollbackResult {
	if s == nil {
		return RollbackResult{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.switchToLocked(len(s.turns), force, safePath)
}

func (s *TurnBackupStore) headIDLocked() uint64 {
	if s.cursor > 0 && s.cursor <= len(s.turns) {
		return s.turns[s.cursor-1].id
	}
	return 0
}

func (s *TurnBackupStore) activeTurnLocked() *turnBackup {
	if s.activeID != 0 && len(s.turns) > 0 && s.turns[len(s.turns)-1].id == s.activeID {
		return s.turns[len(s.turns)-1]
	}
	return nil
}

func (s *TurnBackupStore) switchToLocked(target int, force bool, safePath func(string) (string, error)) RollbackResult {
	fromID := s.headIDLocked()
	toID := uint64(0)
	if target > 0 && target <= len(s.turns) {
		toID = s.turns[target-1].id
	}
	res := RollbackResult{FromID: fromID, ToID: toID}
	if target == s.cursor {
		res.AlreadyAtTarget = true
		return res
	}

	backward := target < s.cursor
	lo, hi := target, s.cursor
	if !backward {
		lo, hi = s.cursor, target
	}
	span := s.turns[lo:hi]

	type mergedChange struct {
		relPath  string
		expected fileStateSnapshot
		desired  fileStateSnapshot
	}
	changes := make(map[string]*mergedChange)
	var order []string
	for _, tb := range span {
		res.Skipped = append(res.Skipped, tb.skipped...)
		for _, path := range tb.order {
			entry, ok := tb.entries[path]
			if !ok || !entry.committed {
				continue
			}
			ch, exists := changes[path]
			if !exists {
				ch = &mergedChange{relPath: entry.relPath}
				if backward {
					ch.desired = entry.before
					ch.expected = entry.after
				} else {
					ch.expected = entry.before
					ch.desired = entry.after
				}
				changes[path] = ch
				order = append(order, path)
				continue
			}
			if backward {
				// Span runs oldest -> newest: keep earliest before, advance latest after.
				ch.expected = entry.after
			} else {
				// Keep earliest before as expected, advance latest after as desired.
				ch.desired = entry.after
			}
		}
	}

	type plannedOp struct {
		path    string
		relPath string
		desired fileStateSnapshot
		noOp    bool
	}
	var ops []plannedOp

	// Pre-validate every file before mutating disk so conflicts abort cleanly
	// without leaving HEAD or workspace half-switched.
	for _, path := range order {
		ch := changes[path]
		if safePath != nil {
			verified, err := safePath(path)
			if err != nil || filepath.Clean(verified) != path {
				res.Conflicts = append(res.Conflicts, fmt.Sprintf("%s (path no longer safe in workspace)", ch.relPath))
				continue
			}
		}
		if ch.desired.existed && !ch.desired.hasData {
			res.Conflicts = append(res.Conflicts, fmt.Sprintf("%s (snapshot data unavailable due to size/memory limit)", ch.relPath))
			continue
		}

		info, lstatErr := os.Lstat(path)
		existsNow := lstatErr == nil
		if lstatErr != nil && !os.IsNotExist(lstatErr) {
			res.Conflicts = append(res.Conflicts, fmt.Sprintf("%s (%v)", ch.relPath, lstatErr))
			continue
		}
		if existsNow && !info.Mode().IsRegular() {
			res.Conflicts = append(res.Conflicts, fmt.Sprintf("%s (refusing to overwrite non-regular file)", ch.relPath))
			continue
		}

		var curHash [32]byte
		hasCurHash := false
		if existsNow {
			if !force {
				curData, err := storage.ReadFile(path, s.perFileLimit)
				if err != nil {
					res.Conflicts = append(res.Conflicts, fmt.Sprintf("%s (%v; rerun with --force to overwrite)", ch.relPath, err))
					continue
				}
				curHash = sha256.Sum256(curData)
				hasCurHash = true
			} else if curData, err := storage.ReadFile(path, s.perFileLimit); err == nil {
				curHash = sha256.Sum256(curData)
				hasCurHash = true
			}
		}

		if !force {
			matchesExpected := (!ch.expected.existed && !existsNow) ||
				(ch.expected.existed && ch.expected.hasHash && existsNow && hasCurHash && curHash == ch.expected.hash)
			if !matchesExpected {
				res.Conflicts = append(res.Conflicts, fmt.Sprintf("%s (modified outside Loop; rerun with --force to overwrite)", ch.relPath))
				continue
			}
		}

		noOp := (!ch.desired.existed && !existsNow) ||
			(ch.desired.existed && ch.desired.hasHash && existsNow && hasCurHash && curHash == ch.desired.hash)
		ops = append(ops, plannedOp{path: path, relPath: ch.relPath, desired: ch.desired, noOp: noOp})
	}

	if len(res.Conflicts) > 0 {
		return res
	}

	applyErr := false
	for _, op := range ops {
		if op.noOp {
			continue
		}
		if op.desired.existed {
			perm := op.desired.perm
			if perm == 0 {
				perm = 0644
			}
			if err := storage.AtomicWriteFile(op.path, op.desired.data, perm); err != nil {
				res.Conflicts = append(res.Conflicts, fmt.Sprintf("%s (write failed: %v)", op.relPath, err))
				applyErr = true
				continue
			}
			res.Restored = append(res.Restored, op.relPath)
			res.RestoredPaths = append(res.RestoredPaths, op.path)
			continue
		}
		if err := os.Remove(op.path); err != nil && !os.IsNotExist(err) {
			res.Conflicts = append(res.Conflicts, fmt.Sprintf("%s (delete failed: %v)", op.relPath, err))
			applyErr = true
			continue
		}
		res.Deleted = append(res.Deleted, op.relPath)
		res.DeletedPaths = append(res.DeletedPaths, op.path)
	}

	if !applyErr {
		s.cursor = target
	}
	return res
}

func (s *TurnBackupStore) ensureActiveTurnLocked() *turnBackup {
	if tb := s.activeTurnLocked(); tb != nil {
		return tb
	}
	// Editing from an older HEAD forks a new linear tip by dropping the redo tail.
	if s.cursor < len(s.turns) {
		for _, dropped := range s.turns[s.cursor:] {
			s.totalBytes -= dropped.bytes
		}
		clear(s.turns[s.cursor:])
		s.turns = s.turns[:s.cursor]
	}
	tb := &turnBackup{
		id:         s.activeID,
		prompt:     s.activePrompt,
		timestamp:  s.activeTime,
		entries:    make(map[string]*fileBackupEntry),
		skippedSet: make(map[string]bool),
	}
	s.turns = append(s.turns, tb)
	s.cursor = len(s.turns)
	for len(s.turns) > s.maxTurns {
		s.evictOldestLocked()
	}
	return tb
}

func (s *TurnBackupStore) evictOldestLocked() {
	if len(s.turns) == 0 {
		return
	}
	oldest := s.turns[0]
	s.totalBytes -= oldest.bytes
	s.turns[0] = nil
	s.turns = s.turns[1:]
	if s.cursor > 0 {
		s.cursor--
	}
}

func (s *TurnBackupStore) addSkippedLocked(tb *turnBackup, absPath, reason string) {
	if tb.skippedSet[absPath] {
		return
	}
	tb.skippedSet[absPath] = true
	tb.skipped = append(tb.skipped, reason)
}

func relativeBackupPath(absPath, workspaceRoot string) string {
	if workspaceRoot != "" {
		if rel, err := filepath.Rel(workspaceRoot, absPath); err == nil && rel != "." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." {
			return filepath.ToSlash(rel)
		}
	}
	return absPath
}

func truncateBackupPrompt(prompt string) string {
	clean := style.SanitizeSingleLine(strings.TrimSpace(prompt))
	if clean == "" {
		return "(no prompt text)"
	}
	return style.TruncateRunes(clean, 60)
}
