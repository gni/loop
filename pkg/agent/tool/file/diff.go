package file

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"loop/pkg/domain/evidence"
	"loop/pkg/domain/limits"
)

type diffOp int

const (
	diffEqual diffOp = iota
	diffInsert
	diffDelete
)

type diffPart struct {
	op    diffOp
	lines []string
}

const (
	myersMaxExactD      = 1024
	myersMaxAnchorDepth = 16
)

func computeMyersDiff(ctx context.Context, a, b []string) ([]diffPart, error) {
	parts, err := computeDiffRecursive(ctx, a, b, 0)
	if err != nil {
		return nil, err
	}
	return mergeDiffParts(parts), nil
}

func computeDiffRecursive(ctx context.Context, a, b []string, depth int) ([]diffPart, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(a) == 0 && len(b) == 0 {
		return nil, nil
	}
	if len(a) == 0 {
		return []diffPart{{op: diffInsert, lines: b}}, nil
	}
	if len(b) == 0 {
		return []diffPart{{op: diffDelete, lines: a}}, nil
	}

	prefixLen := 0
	for prefixLen < len(a) && prefixLen < len(b) && a[prefixLen] == b[prefixLen] {
		if prefixLen%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		prefixLen++
	}

	suffixLen := 0
	for suffixLen < len(a)-prefixLen && suffixLen < len(b)-prefixLen && a[len(a)-1-suffixLen] == b[len(b)-1-suffixLen] {
		if suffixLen%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		suffixLen++
	}

	var parts []diffPart
	if prefixLen > 0 {
		parts = append(parts, diffPart{op: diffEqual, lines: a[:prefixLen]})
	}

	midA := a[prefixLen : len(a)-suffixLen]
	midB := b[prefixLen : len(b)-suffixLen]
	n := len(midA)
	m := len(midB)

	switch {
	case n == 0 && m == 0:
	case n == 0:
		parts = append(parts, diffPart{op: diffInsert, lines: midB})
	case m == 0:
		parts = append(parts, diffPart{op: diffDelete, lines: midA})
	default:
		midParts, found, err := computeMyersBounded(ctx, midA, midB, myersMaxExactD)
		if err != nil {
			return nil, err
		}
		if found {
			parts = append(parts, midParts...)
		} else if depth < myersMaxAnchorDepth {
			anchored, err := computeAnchoredDiff(ctx, midA, midB, depth+1)
			if err != nil {
				return nil, err
			}
			parts = append(parts, anchored...)
		} else {
			parts = append(parts, diffPart{op: diffDelete, lines: midA}, diffPart{op: diffInsert, lines: midB})
		}
	}

	if suffixLen > 0 {
		parts = append(parts, diffPart{op: diffEqual, lines: a[len(a)-suffixLen:]})
	}
	return parts, nil
}

// computeMyersBounded finds an exact shortest edit script whenever the edit
// distance d <= maxD, regardless of how large len(midA)+len(midB) is.
// Each trace row d stores only the active diagonal window [-d, +d] (2*d+1 ints),
// keeping worst-case trace memory at O(maxD^2) (~8 MiB for maxD=1024) instead
// of O(maxD*(n+m)).
func computeMyersBounded(ctx context.Context, midA, midB []string, maxD int) ([]diffPart, bool, error) {
	n := len(midA)
	m := len(midB)
	dLimit := min(n+m, maxD)
	offset := dLimit + 1
	v := make([]int, 2*dLimit+3)
	trace := make([][]int, 0, min(dLimit+1, 64))

	dFound := -1
	for d := 0; d <= dLimit; d++ {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		vCopy := make([]int, 2*d+1)
		copy(vCopy, v[offset-d:offset+d+1])
		trace = append(trace, vCopy)

		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[k-1+offset] < v[k+1+offset]) {
				x = v[k+1+offset]
			} else {
				x = v[k-1+offset] + 1
			}
			y := x - k
			steps := 0
			for x < n && y < m && midA[x] == midB[y] {
				x++
				y++
				steps++
				if steps%4096 == 0 {
					if err := ctx.Err(); err != nil {
						return nil, false, err
					}
				}
			}
			v[k+offset] = x
			if x >= n && y >= m {
				dFound = d
				break
			}
		}
		if dFound != -1 {
			break
		}
	}

	if dFound == -1 {
		return nil, false, nil
	}

	x, y := n, m
	var revParts []diffPart
	addRevLine := func(op diffOp, line string) {
		if len(revParts) > 0 && revParts[len(revParts)-1].op == op {
			revParts[len(revParts)-1].lines = append(revParts[len(revParts)-1].lines, line)
		} else {
			revParts = append(revParts, diffPart{op: op, lines: []string{line}})
		}
	}

	for d := dFound; d > 0; d-- {
		vSnap := trace[d]
		k := x - y
		var prevK int
		if k == -d || (k != d && vSnap[k-1+d] < vSnap[k+1+d]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := vSnap[prevK+d]
		prevY := prevX - prevK

		for x > prevX && y > prevY && midA[x-1] == midB[y-1] {
			addRevLine(diffEqual, midA[x-1])
			x--
			y--
		}
		if x == prevX {
			addRevLine(diffInsert, midB[y-1])
			y--
		} else {
			addRevLine(diffDelete, midA[x-1])
			x--
		}
	}
	for x > 0 && y > 0 && midA[x-1] == midB[y-1] {
		addRevLine(diffEqual, midA[x-1])
		x--
		y--
	}

	parts := make([]diffPart, 0, len(revParts))
	for i := len(revParts) - 1; i >= 0; i-- {
		lines := revParts[i].lines
		for l, r := 0, len(lines)-1; l < r; l, r = l+1, r-1 {
			lines[l], lines[r] = lines[r], lines[l]
		}
		parts = append(parts, revParts[i])
	}
	return parts, true, nil
}

type lineAnchor struct {
	aIdx int
	bIdx int
}

// uniqueLineAnchors finds lines appearing once in both a and b and returns a
// longest increasing subsequence of matching (aIdx, bIdx) positions so huge
// multi-hunk edits preserve unchanged middle sections.
func uniqueLineAnchors(a, b []string) []lineAnchor {
	countA := make(map[string]int, len(a))
	posA := make(map[string]int, len(a))
	for i, line := range a {
		countA[line]++
		posA[line] = i
	}
	countB := make(map[string]int, len(b))
	for _, line := range b {
		countB[line]++
	}
	var pairs []lineAnchor
	for j, line := range b {
		if countB[line] == 1 && countA[line] == 1 {
			pairs = append(pairs, lineAnchor{aIdx: posA[line], bIdx: j})
		}
	}
	if len(pairs) == 0 {
		return nil
	}
	tails := make([]int, 0, len(pairs))
	tailIdx := make([]int, 0, len(pairs))
	prev := make([]int, len(pairs))
	for i, p := range pairs {
		lo, hi := 0, len(tails)
		for lo < hi {
			mid := lo + (hi-lo)/2
			if tails[mid] < p.aIdx {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		if lo > 0 {
			prev[i] = tailIdx[lo-1]
		} else {
			prev[i] = -1
		}
		if lo == len(tails) {
			tails = append(tails, p.aIdx)
			tailIdx = append(tailIdx, i)
		} else {
			tails[lo] = p.aIdx
			tailIdx[lo] = i
		}
	}
	lis := make([]lineAnchor, len(tails))
	for k, cur := len(tails)-1, tailIdx[len(tails)-1]; k >= 0; k-- {
		lis[k] = pairs[cur]
		cur = prev[cur]
	}
	return lis
}

func computeAnchoredDiff(ctx context.Context, midA, midB []string, depth int) ([]diffPart, error) {
	anchors := uniqueLineAnchors(midA, midB)
	if len(anchors) == 0 {
		return []diffPart{{op: diffDelete, lines: midA}, {op: diffInsert, lines: midB}}, nil
	}
	var parts []diffPart
	aPos, bPos := 0, 0
	for i, anc := range anchors {
		if i%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if anc.aIdx > aPos || anc.bIdx > bPos {
			sub, err := computeDiffRecursive(ctx, midA[aPos:anc.aIdx], midB[bPos:anc.bIdx], depth)
			if err != nil {
				return nil, err
			}
			parts = append(parts, sub...)
		}
		parts = append(parts, diffPart{op: diffEqual, lines: midA[anc.aIdx : anc.aIdx+1]})
		aPos = anc.aIdx + 1
		bPos = anc.bIdx + 1
	}
	if aPos < len(midA) || bPos < len(midB) {
		sub, err := computeDiffRecursive(ctx, midA[aPos:], midB[bPos:], depth)
		if err != nil {
			return nil, err
		}
		parts = append(parts, sub...)
	}
	return parts, nil
}

func mergeDiffParts(parts []diffPart) []diffPart {
	var merged []diffPart
	owned := false
	for _, p := range parts {
		if len(p.lines) == 0 {
			continue
		}
		if len(merged) > 0 && merged[len(merged)-1].op == p.op {
			last := &merged[len(merged)-1]
			if !owned {
				cloned := make([]string, len(last.lines), len(last.lines)+len(p.lines))
				copy(cloned, last.lines)
				last.lines = cloned
				owned = true
			}
			last.lines = append(last.lines, p.lines...)
		} else {
			merged = append(merged, p)
			owned = false
		}
	}
	return merged
}

func diffLines(content string, limit int) []string {
	if content == "" {
		return nil
	}
	lines := strings.SplitAfterN(content, "\n", limit+1)
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func summarizeDiffParts(parts []diffPart) evidence.LineChanges {
	var stats evidence.LineChanges
	var delCount, insCount int
	flush := func() {
		if delCount == 0 && insCount == 0 {
			return
		}
		modified := min(delCount, insCount)
		stats.Modified += modified
		stats.Added += insCount - modified
		stats.Deleted += delCount - modified
		delCount, insCount = 0, 0
	}
	for _, part := range parts {
		switch part.op {
		case diffDelete:
			delCount += len(part.lines)
		case diffInsert:
			insCount += len(part.lines)
		default:
			flush()
		}
	}
	flush()
	return stats
}

func countTextLines(content string) int {
	if content == "" {
		return 0
	}
	n := strings.Count(content, "\n")
	if !strings.HasSuffix(content, "\n") {
		n++
	}
	return n
}

func summarizeLargeDiffLines(oldContent, newContent string) evidence.LineChanges {
	if oldContent == newContent {
		return evidence.LineChanges{}
	}
	// Strip identical leading lines.
	oldStart, newStart := 0, 0
	for oldStart < len(oldContent) && newStart < len(newContent) {
		oldNext := strings.IndexByte(oldContent[oldStart:], '\n')
		newNext := strings.IndexByte(newContent[newStart:], '\n')
		var oldLine, newLine string
		if oldNext >= 0 {
			oldLine = oldContent[oldStart : oldStart+oldNext+1]
		} else {
			oldLine = oldContent[oldStart:]
		}
		if newNext >= 0 {
			newLine = newContent[newStart : newStart+newNext+1]
		} else {
			newLine = newContent[newStart:]
		}
		if oldLine != newLine {
			break
		}
		oldStart += len(oldLine)
		newStart += len(newLine)
	}
	oldRem := oldContent[oldStart:]
	newRem := newContent[newStart:]

	// Strip identical trailing lines.
	for len(oldRem) > 0 && len(newRem) > 0 {
		oldLineStart := lastLineStart(oldRem)
		newLineStart := lastLineStart(newRem)
		if oldRem[oldLineStart:] != newRem[newLineStart:] {
			break
		}
		oldRem = oldRem[:oldLineStart]
		newRem = newRem[:newLineStart]
	}

	delCount := countTextLines(oldRem)
	insCount := countTextLines(newRem)
	modified := min(delCount, insCount)
	return evidence.LineChanges{
		Modified: modified,
		Added:    insCount - modified,
		Deleted:  delCount - modified,
	}
}

func lastLineStart(s string) int {
	end := len(s)
	if end == 0 {
		return 0
	}
	if s[end-1] == '\n' {
		end--
	}
	if idx := strings.LastIndexByte(s[:end], '\n'); idx >= 0 {
		return idx + 1
	}
	return 0
}

// GenerateDisplayDiffContext bounds computation and terminal output separately.
// A truncated display never changes the full replacement applied to the file.
func GenerateDisplayDiffContext(ctx context.Context, oldContent, newContent string, contextLines int) (string, error) {
	diff, _, err := GenerateDisplayDiffWithStatsContext(ctx, oldContent, newContent, contextLines)
	return diff, err
}

// GenerateDisplayDiffWithStatsContext computes both the bounded terminal diff
// and exact modified/added/deleted line counts across the full edit.
func GenerateDisplayDiffWithStatsContext(ctx context.Context, oldContent, newContent string, contextLines int) (string, evidence.LineChanges, error) {
	if err := ctx.Err(); err != nil {
		return "", evidence.LineChanges{}, err
	}
	if oldContent == newContent {
		return "", evidence.LineChanges{}, nil
	}
	contextLines = max(0, min(contextLines, 100))
	const maxInputLines = 100000
	oldLines := diffLines(oldContent, maxInputLines)
	newLines := diffLines(newContent, maxInputLines)
	if err := ctx.Err(); err != nil {
		return "", evidence.LineChanges{}, err
	}
	if len(oldLines) > maxInputLines || len(newLines) > maxInputLines {
		return "Diff exceeds display limits.\n", summarizeLargeDiffLines(oldContent, newContent), nil
	}
	parts, err := computeMyersDiff(ctx, oldLines, newLines)
	if err != nil {
		return "", evidence.LineChanges{}, err
	}
	stats := summarizeDiffParts(parts)
	width := max(4, len(strconv.Itoa(max(len(oldLines), len(newLines)))))
	const notice = "Diff display truncated.\n"
	var sb strings.Builder
	rows, oldLineNum, newLineNum := 0, 1, 1
	truncated := false
	writeLine := func(op diffOp, line string) bool {
		hasNewline := strings.HasSuffix(line, "\n")
		line = strings.TrimSuffix(line, "\n")
		if len(line) > limits.DefaultReadLineLength {
			line = UTF8SafePrefix(line, limits.DefaultReadLineLength) + "..."
			truncated = true
		}
		var text string
		switch op {
		case diffInsert:
			text = fmt.Sprintf("\x1b[32m%-*d + %s\x1b[0m\n", width, newLineNum, line)
			newLineNum++
		case diffDelete:
			text = fmt.Sprintf("\x1b[31m%-*d - %s\x1b[0m\n", width, oldLineNum, line)
			oldLineNum++
		default:
			text = fmt.Sprintf("%-*d   %s\n", width, oldLineNum, line)
			oldLineNum++
			newLineNum++
		}
		lineCount := 1
		if op != diffEqual && !hasNewline {
			text += "\\ No newline at end of file\n"
			lineCount++
		}
		if rows+lineCount > limits.DefaultToolOutputLines-1 || sb.Len()+len(text)+len(notice) > limits.DefaultToolOutputBytes {
			truncated = true
			return false
		}
		sb.WriteString(text)
		rows += lineCount
		return true
	}
	skipEqual := func(count int) bool {
		oldLineNum += count
		newLineNum += count
		if count == 0 {
			return true
		}
		text := fmt.Sprintf("%-*s   ...\n", width, "")
		if rows >= limits.DefaultToolOutputLines-1 || sb.Len()+len(text)+len(notice) > limits.DefaultToolOutputBytes {
			truncated = true
			return false
		}
		sb.WriteString(text)
		rows++
		return true
	}
display:
	for i, part := range parts {
		if err := ctx.Err(); err != nil {
			return "", evidence.LineChanges{}, err
		}
		if part.op != diffEqual {
			for _, line := range part.lines {
				if err := ctx.Err(); err != nil {
					return "", evidence.LineChanges{}, err
				}
				if !writeLine(part.op, line) {
					break display
				}
			}
			continue
		}
		before, after := 0, 0
		if i > 0 {
			before = min(contextLines, len(part.lines))
		}
		if i < len(parts)-1 {
			after = min(contextLines, len(part.lines)-before)
		}
		for _, line := range part.lines[:before] {
			if !writeLine(diffEqual, line) {
				break display
			}
		}
		if !skipEqual(len(part.lines) - before - after) {
			break display
		}
		for _, line := range part.lines[len(part.lines)-after:] {
			if !writeLine(diffEqual, line) {
				break display
			}
		}
	}
	if truncated {
		sb.WriteString(notice)
	}
	if err := ctx.Err(); err != nil {
		return "", evidence.LineChanges{}, err
	}
	return sb.String(), stats, nil
}
