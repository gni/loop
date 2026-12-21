package scrollback

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/gni/loop/pkg/ui/style"
)

// HistoryPageSize counts terminal rows, including wrapped tool output.
const HistoryPageSize = 500

// evictBatchRows amortizes disk WriteAt syscalls across groups of scroll rows.
const evictBatchRows = 256

// scrollArchiveCompactMinBytes is the minimum archive file size before
// dead-space compaction reclaims obsolete rows from resizes and repaints.
const scrollArchiveCompactMinBytes = 2 << 20 // 2 MiB

// Only row offsets and wrap boundaries remain resident outside the recent page
// and the page being read. The live screen is always writable during browsing.
type scrollArchive struct {
	file      *os.File
	end       int64
	liveBytes int64
	err       error
	mu        sync.Mutex
	refs      int
	warming   bool
	warm      map[int64]string
}

func NewPagedScrollback(width, height int) (*Scrollback, error) {
	f, err := os.CreateTemp("", "loop-scrollback-*")
	if err != nil {
		return nil, fmt.Errorf("create chat history cache: %w", err)
	}
	_ = os.Remove(f.Name())
	b := NewScrollback(width, height)
	b.archive = &scrollArchive{file: f, refs: 1}
	b.archiveOwned = true
	return b, nil
}

func (b *Scrollback) Close() error {
	if b.archive == nil || !b.archiveOwned {
		return nil
	}
	b.archiveOwned = false
	return b.archive.release()
}

func (a *scrollArchive) release() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refs--
	if a.refs > 0 {
		return nil
	}
	f := a.file
	a.file = nil
	a.warm = nil
	if f == nil {
		return nil
	}
	err := f.Close()
	removeErr := os.Remove(f.Name())
	if err != nil {
		return err
	}
	if os.IsNotExist(removeErr) {
		return nil
	}
	return removeErr
}

func (a *scrollArchive) getErr() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.err
}

func (b *Scrollback) Err() error {
	if b.archive == nil {
		return nil
	}
	return b.archive.getErr()
}

var errScrollArchiveClosed = errors.New("chat history cache closed")

func (a *scrollArchive) read(offset int64, size int) (string, error) {
	a.mu.Lock()
	if text, ok := a.warm[offset]; ok {
		a.mu.Unlock()
		return text, nil
	}
	file := a.file
	a.mu.Unlock()
	if file == nil {
		return "", errScrollArchiveClosed
	}
	data := make([]byte, size)
	if _, err := file.ReadAt(data, offset); err != nil {
		wrapped := fmt.Errorf("read chat history cache: %w", err)
		a.mu.Lock()
		a.err = wrapped
		a.mu.Unlock()
		return "", wrapped
	}
	return string(data), nil
}

func (r *scrollRow) load() {
	if r.text != "" {
		return
	}
	arch := r.archive
	if arch == nil {
		return
	}
	arch.mu.Lock()
	offset, size := r.offset, r.size
	arch.mu.Unlock()
	if size > 0 {
		text, err := arch.read(offset, size)
		if err != nil {
			return
		}
		r.text = text
	}
}

func (a *scrollArchive) evict(r *scrollRow) {
	a.evictBatch([]*scrollRow{r})
}

func (a *scrollArchive) evictBatch(rows []*scrollRow) {
	if len(rows) == 0 {
		return
	}
	type pendingRow struct {
		row    *scrollRow
		relOff int64
		size   int
	}
	var payload bytes.Buffer
	var pending []pendingRow
	var alreadyArchived []*scrollRow
	for _, r := range rows {
		if r == nil {
			continue
		}
		r.freeze()
		if r.size == 0 && r.text != "" {
			pending = append(pending, pendingRow{
				row:    r,
				relOff: int64(payload.Len()),
				size:   len(r.text),
			})
			payload.WriteString(r.text)
		} else if r.text != "" {
			alreadyArchived = append(alreadyArchived, r)
		}
	}
	if len(pending) == 0 && len(alreadyArchived) == 0 {
		return
	}

	a.mu.Lock()
	if a.err != nil {
		a.mu.Unlock()
		return
	}
	for _, r := range alreadyArchived {
		r.text = ""
	}
	if len(pending) == 0 {
		a.mu.Unlock()
		return
	}
	file, baseOffset := a.file, a.end
	if file == nil {
		a.mu.Unlock()
		return
	}
	data := payload.Bytes()
	a.end += int64(len(data))
	a.liveBytes += int64(len(data))
	a.refs++
	a.mu.Unlock()

	n, err := file.WriteAt(data, baseOffset)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}

	a.mu.Lock()
	if err != nil {
		a.err = fmt.Errorf("write chat history cache: %w", err)
		a.mu.Unlock()
		_ = a.release()
		return
	}
	for _, item := range pending {
		item.row.archive = a
		item.row.offset = baseOffset + item.relOff
		item.row.size = item.size
		item.row.text = ""
	}
	a.mu.Unlock()
	_ = a.release()
}

// maybeCompactArchive rewrites live archived rows into a fresh temp file when
// the archive exceeds scrollArchiveCompactMinBytes and less than 50% of the
// file holds live rows. Cloned rows keep shared history pages safe without locks.
func (b *Scrollback) maybeCompactArchive() {
	if b == nil || b.archive == nil || !b.archiveOwned {
		return
	}
	oldArch := b.archive
	oldArch.mu.Lock()
	totalBytes := oldArch.end
	hasErr := oldArch.err != nil || oldArch.file == nil
	oldArch.mu.Unlock()
	if hasErr || totalBytes <= scrollArchiveCompactMinBytes {
		return
	}
	var liveBytes int64
	for _, r := range b.rows {
		if !r.dirty && r.size > 0 && r.archive == oldArch {
			liveBytes += int64(r.size)
		}
	}
	if liveBytes*2 >= totalBytes {
		return
	}
	_ = b.compactArchive()
}

func (b *Scrollback) compactArchive() error {
	if b == nil || b.archive == nil || !b.archiveOwned {
		return nil
	}
	oldArch := b.archive
	f, err := os.CreateTemp("", "loop-scrollback-*")
	if err != nil {
		return fmt.Errorf("compact chat history cache: %w", err)
	}
	_ = os.Remove(f.Name())
	newArch := &scrollArchive{file: f, refs: 1}

	type compactedEntry struct {
		index  int
		offset int64
		size   int
	}
	var entries []compactedEntry
	var chunkBuf bytes.Buffer
	var chunkStart int64
	flushChunk := func() error {
		if chunkBuf.Len() == 0 {
			return nil
		}
		data := chunkBuf.Bytes()
		n, writeErr := newArch.file.WriteAt(data, chunkStart)
		if writeErr == nil && n != len(data) {
			writeErr = io.ErrShortWrite
		}
		chunkStart += int64(len(data))
		chunkBuf.Reset()
		return writeErr
	}
	for i, r := range b.rows {
		if r.dirty || r.size == 0 || r.archive == nil {
			continue
		}
		text := r.text
		if text == "" {
			var readErr error
			text, readErr = r.archive.read(r.offset, r.size)
			if readErr != nil {
				_ = newArch.release()
				return readErr
			}
		}
		if text == "" {
			continue
		}
		offset := newArch.end
		chunkBuf.WriteString(text)
		newArch.end += int64(len(text))
		newArch.liveBytes += int64(len(text))
		entries = append(entries, compactedEntry{index: i, offset: offset, size: len(text)})
		if chunkBuf.Len() >= 64<<10 {
			if writeErr := flushChunk(); writeErr != nil {
				_ = newArch.release()
				return fmt.Errorf("compact chat history cache write: %w", writeErr)
			}
		}
	}
	if writeErr := flushChunk(); writeErr != nil {
		_ = newArch.release()
		return fmt.Errorf("compact chat history cache write: %w", writeErr)
	}

	for _, e := range entries {
		cloned := *b.rows[e.index]
		cloned.archive = newArch
		cloned.offset = e.offset
		cloned.size = e.size
		b.rows[e.index] = &cloned
	}
	b.archive = newArch
	return oldArch.release()
}

// NewHistoryPage has an independent row collection and shares the append-only
// cache. It can be rendered off the terminal thread, including during shutdown.
func (b *Scrollback) NewHistoryPage() *Scrollback {
	page := NewScrollback(b.Width, 1)
	page.pageSize = b.pageSize
	page.archive = b.archive
	if page.archive != nil {
		page.archive.mu.Lock()
		page.archive.refs++
		page.archive.mu.Unlock()
		page.archiveOwned = true
	}
	return page
}

// SnapshotHistory copies mutable row state; its owner can archive it without
// touching the live document or a layout being restored on the terminal thread.
func (b *Scrollback) SnapshotHistory() *Scrollback {
	p := b.NewHistoryPage()
	p.rows = make([]*scrollRow, len(b.rows))
	for i, r := range b.rows {
		copy := *r
		copy.cells = append([]scrollCell(nil), r.cells...)
		p.rows[i] = &copy
	}
	p.base = max(0, len(p.rows)-1)
	return p
}

func (b *Scrollback) ArchiveHistory(stop <-chan struct{}) error {
	for start := 0; start < len(b.rows); start += evictBatchRows {
		select {
		case <-stop:
			return io.ErrClosedPipe
		default:
		}
		end := min(len(b.rows), start+evictBatchRows)
		if b.archive != nil {
			b.archive.evictBatch(b.rows[start:end])
		} else {
			for _, row := range b.rows[start:end] {
				row.freeze()
			}
		}
	}
	return b.Err()
}

func (b *Scrollback) FinishTurnLayout() {
	b.FinishHistoryPage()
	if len(b.rows) > 1 && strings.TrimSpace(style.StripAnsi(b.rows[len(b.rows)-1].String())) == "" {
		b.rows = b.rows[:len(b.rows)-1]
	}
	b.base = max(0, len(b.rows)-1)
}

// adoptRows detaches any rows backed by a different archive (for example,
// after live archive compaction while a background page was being built) so
// closing the source page can never invalidate spliced rows.
func (b *Scrollback) adoptRows(src []*scrollRow) []*scrollRow {
	if len(src) == 0 {
		return nil
	}
	out := make([]*scrollRow, len(src))
	for i, r := range src {
		if r == nil {
			out[i] = &scrollRow{}
			continue
		}
		if r.archive == nil || r.archive == b.archive {
			out[i] = r
			continue
		}
		cloned := *r
		if cloned.text == "" && cloned.size > 0 {
			text, readErr := r.archive.read(cloned.offset, cloned.size)
			if readErr != nil {
				if b.archive != nil {
					b.archive.mu.Lock()
					if b.archive.err == nil {
						b.archive.err = readErr
					}
					b.archive.mu.Unlock()
				}
			} else {
				cloned.text = text
			}
		}
		cloned.archive = nil
		cloned.offset = 0
		cloned.size = 0
		cloned.cells = append([]scrollCell(nil), r.cells...)
		out[i] = &cloned
	}
	return out
}

// SwapHistoryRange detaches the previous rows as an alternate layout. Both
// layouts share the append-only disk cache; no formatting happens here.
func (b *Scrollback) SwapHistoryRange(start, end int, page *Scrollback) (old *Scrollback, delta, padding int) {
	start = min(max(0, start), len(b.rows))
	end = min(max(start, end), len(b.rows))
	b.releasePage()
	old = b.NewHistoryPage()
	old.rows = append([]*scrollRow(nil), b.rows[start:end]...)
	old.base = max(0, len(old.rows)-1)
	adopted := b.adoptRows(page.rows)
	tail := b.rows[end:]
	// Drop excess unused viewport blank rows below a growing trailing turn so
	// expanding an active turn on a short screen never scrolls content above
	// phantom empty rows at the bottom.
	if len(tail) > 0 && start+len(adopted)+len(tail) > b.Height {
		allBlank := true
		for _, r := range tail {
			if r != nil && (r.size > 0 || strings.TrimSpace(style.StripAnsi(r.String())) != "") {
				allBlank = false
				break
			}
		}
		if allBlank {
			keep := max(0, b.Height-(start+len(adopted)))
			if keep < len(tail) {
				tail = tail[:keep]
			}
		}
	}
	delta = len(adopted) - (end - start)
	rows := make([]*scrollRow, 0, start+len(adopted)+len(tail))
	rows = append(rows, b.rows[:start]...)
	rows = append(rows, adopted...)
	rows = append(rows, tail...)
	padding = max(0, b.Height-len(rows))
	if padding > 0 {
		blank := make([]*scrollRow, padding)
		for i := range blank {
			blank[i] = &scrollRow{}
		}
		rows = append(blank, rows...)
	}
	b.rows = rows
	b.base = max(0, len(rows)-b.Height)
	b.trimMemory()
	return old, delta, padding
}

// InsertPrepared only splices already formatted rows. No message formatting or
// disk reads happen while committing a prefetched page to the live document.
func (b *Scrollback) InsertPrepared(at int, page *Scrollback) int {
	b.releasePage()
	at = min(max(0, at), len(b.rows))
	adopted := b.adoptRows(page.rows)
	count := len(adopted)
	rows := make([]*scrollRow, 0, len(b.rows)+count)
	rows = append(rows, b.rows[:at]...)
	rows = append(rows, adopted...)
	rows = append(rows, b.rows[at:]...)
	b.rows = rows
	b.base = max(0, len(rows)-b.Height)
	// The page is already on disk. Keep the same resident budget after a splice.
	b.evictRange(at, at+count)
	return count
}

func (b *Scrollback) HistoryRowCount() int { return len(b.rows) }

// CopyHistoryRange retains a bounded set of immutable prepared rows.
func (b *Scrollback) CopyHistoryRange(start, end int) *Scrollback {
	start = min(max(0, start), len(b.rows))
	end = min(max(start, end), len(b.rows))
	page := b.NewHistoryPage()
	page.rows = append([]*scrollRow(nil), b.rows[start:end]...)
	page.base = max(0, len(page.rows)-1)
	return page
}

// PopTailRows detaches the last n rows into a new Scrollback page.
func (b *Scrollback) PopTailRows(n int) *Scrollback {
	if b == nil || n <= 0 || len(b.rows) == 0 {
		return nil
	}
	n = min(n, len(b.rows))
	splitAt := len(b.rows) - n
	tail := b.NewHistoryPage()
	tail.rows = append([]*scrollRow(nil), b.rows[splitAt:]...)
	tail.base = max(0, len(tail.rows)-1)
	b.rows = b.rows[:splitAt]
	b.base = max(0, len(b.rows)-1)
	return tail
}

func (b *Scrollback) EmptyHistoryPage() bool {
	return len(b.rows) == 1 && strings.TrimSpace(style.StripAnsi(b.rows[0].String())) == ""
}

func (b *Scrollback) FinishHistoryPage() {
	for len(b.rows) > 1 && strings.TrimSpace(style.StripAnsi(b.rows[len(b.rows)-1].String())) == "" && strings.TrimSpace(style.StripAnsi(b.rows[len(b.rows)-2].String())) == "" {
		b.rows = b.rows[:len(b.rows)-1]
	}
	for _, r := range b.rows {
		r.freeze()
	}
	b.base = max(0, len(b.rows)-b.Height)
}

// Prefetch warms the next disk page on a worker. Foreground painting reads only
// visible rows, rather than synchronously reading all 500 rows at a boundary.
func (b *Scrollback) Prefetch(top, direction int) {
	if b.archive == nil {
		return
	}
	pageSize := b.PageSize()
	start := max(0, top) / pageSize * pageSize
	margin := max(b.Height*4, pageSize/3)
	if direction < 0 && top-start < margin {
		start -= pageSize
	}
	if direction > 0 && start+pageSize-top < margin+b.Height {
		start += pageSize
	}
	start = max(0, start)
	type span struct {
		offset int64
		size   int
	}
	a := b.archive
	a.mu.Lock()
	if a.warming || a.file == nil {
		a.mu.Unlock()
		return
	}
	var spans []span
	bytes := 0
	for i := start; i < min(start+pageSize, len(b.rows)-max(pageSize, b.Height)); i++ {
		r := b.rows[i]
		if r.size == 0 || r.archive != a {
			continue
		}
		if bytes+r.size > 1<<20 {
			break
		}
		spans = append(spans, span{r.offset, r.size})
		bytes += r.size
	}
	if len(spans) == 0 {
		a.mu.Unlock()
		return
	}
	if _, ok := a.warm[spans[0].offset]; ok {
		a.mu.Unlock()
		return
	}
	a.warming = true
	a.refs++
	a.mu.Unlock()
	go func() {
		defer a.release()
		cache := make(map[int64]string, len(spans))
		failed := false
		for _, s := range spans {
			text, readErr := a.read(s.offset, s.size)
			if readErr != nil {
				failed = true
				break
			}
			cache[s.offset] = text
		}
		a.mu.Lock()
		if !failed {
			a.warm = cache
		}
		a.warming = false
		a.mu.Unlock()
	}()
}

func (b *Scrollback) evictRange(start, end int) {
	if b.archive == nil {
		return
	}
	limit := len(b.rows) - b.Height
	if start < 0 {
		start = 0
	}
	if end > limit {
		end = limit
	}
	if start >= end {
		return
	}
	batch := make([]*scrollRow, 0, min(end-start, evictBatchRows))
	flush := func() {
		if len(batch) > 0 {
			b.archive.evictBatch(batch)
			batch = batch[:0]
		}
	}
	for i := start; i < end; i++ {
		if i >= b.pageStart && i < b.pageEnd {
			continue
		}
		r := b.rows[i]
		if r.size > 0 && r.text == "" && !r.dirty {
			continue
		}
		batch = append(batch, r)
		if len(batch) >= evictBatchRows {
			flush()
		}
	}
	flush()
}

func (b *Scrollback) releasePage() {
	start, end := b.pageStart, b.pageEnd
	b.pageStart, b.pageEnd = -1, 0
	pageSize := b.PageSize()
	b.evictRange(max(0, start), min(end, len(b.rows)-pageSize))
}

func (b *Scrollback) loadPage(top int) {
	if b.archive == nil {
		return
	}
	pageSize := b.PageSize()
	if top >= len(b.rows)-max(pageSize, b.Height) {
		b.releasePage()
		return
	}
	start := max(0, top) / pageSize * pageSize
	if start == b.pageStart {
		return
	}
	b.releasePage()
	b.pageStart, b.pageEnd = start, min(len(b.rows), max(start+pageSize, top+b.Height))
}

func (b *Scrollback) trimMemory() {
	if b.archive == nil {
		return
	}
	pageSize := b.PageSize()
	b.evictRange(0, len(b.rows)-max(pageSize, b.Height))
}

// InsertHistory leaves the live cursor and terminal screen at the tail. It is
// used when an older session page becomes available above the reading position.
func (b *Scrollback) InsertHistory(at int, text string) int {
	delta, _ := b.ReplaceRange(at, at, text)
	return delta
}

// FinishRestore discards the unused screen rows that followed the banner before
// restored history was inserted. Keep the live cursor on the final blank row.
func (b *Scrollback) FinishRestore(end int) int {
	if end <= b.Height {
		return 0
	}
	b.releasePage()
	b.rows = b.rows[:min(end, len(b.rows))]
	// Normal terminal scrolling consumes unused space above the banner. A
	// restore inserts rows directly, so consume that same space explicitly.
	dropped := 0
	for dropped < len(b.rows)-b.Height && strings.TrimSpace(style.StripAnsi(b.rows[dropped].String())) == "" {
		dropped++
	}
	b.rows = b.rows[dropped:]
	b.dropped += dropped
	b.base = len(b.rows) - b.Height
	b.x, b.y, b.wrap = 0, b.Height-1, false
	b.trimMemory()
	return dropped
}
