package ui

import (
	"bytes"
	"strings"
	"testing"
)

func TestPromptPreservingWriterTracksHorizontalCSICursorMovement(t *testing.T) {
	var raw bytes.Buffer
	pp := NewPromptPreservingWriter(&raw, 24)
	pp.SetRestoreCursorToPrompt(false)

	// Write "hello" (5 cells, col 1 -> 6) then move left 3 ("\x1b[3D", col 6 -> 3).
	if _, err := pp.Write([]byte("\r\x1b[Khello\x1b[3D")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if pp.printCol != 3 || !strings.Contains(raw.String(), ";3H\x1b[?2026l") {
		t.Fatalf("expected cursor to remain at col 3 after \\x1b[3D, printCol=%d raw=%q", pp.printCol, raw.String())
	}

	raw.Reset()
	// Move right 2 ("\x1b[2C", col 3 -> 5).
	if _, err := pp.Write([]byte("\x1b[2C")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if pp.printCol != 5 || !strings.Contains(raw.String(), ";5H\x1b[?2026l") {
		t.Fatalf("expected cursor at col 5 after \\x1b[2C, printCol=%d raw=%q", pp.printCol, raw.String())
	}

	raw.Reset()
	// Absolute column 2 ("\x1b[2G", col -> 2).
	if _, err := pp.Write([]byte("\x1b[2G")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if pp.printCol != 2 || !strings.Contains(raw.String(), ";2H\x1b[?2026l") {
		t.Fatalf("expected cursor at col 2 after \\x1b[2G, printCol=%d raw=%q", pp.printCol, raw.String())
	}

	// Overflow parameter must saturate and clamp to col 1, never wrap negative or panic.
	if _, err := pp.Write([]byte("\x1b[99999999999999999999D")); err != nil {
		t.Fatalf("Write overflow: %v", err)
	}
	if pp.printCol != 1 {
		t.Fatalf("expected overflow CSI D to clamp printCol to 1, got %d", pp.printCol)
	}

	// Move right to col 4, then send private-prefixed CSI "\x1b[?3D" which must NOT move printCol.
	if _, err := pp.Write([]byte("\x1b[3C\x1b[?3D")); err != nil {
		t.Fatalf("Write private CSI: %v", err)
	}
	if pp.printCol != 4 {
		t.Fatalf("expected private CSI \\x1b[?3D to be ignored, got printCol=%d", pp.printCol)
	}

	// Truncated >128-byte CSI sequence must be skipped safely until its final byte without moving printCol.
	longCSI := "\x1b[" + strings.Repeat("1;", 80) + "3D"
	if _, err := pp.Write([]byte(longCSI + "x")); err != nil {
		t.Fatalf("Write truncated CSI: %v", err)
	}
	if pp.printCol != 5 {
		t.Fatalf("expected truncated CSI to be skipped and 'x' to advance col 4->5, got printCol=%d", pp.printCol)
	}
}
