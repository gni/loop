package interactive

import (
	"bytes"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/ui/style"
)

func TestFinalizeConfigModal(t *testing.T) {
	base := config.DefaultConfig()
	snap, err := ConfigSnapshot(base)
	if err != nil {
		t.Fatalf("ConfigSnapshot: %v", err)
	}

	unchanged, err := config.Clone(base)
	if err != nil {
		t.Fatalf("Clone: %v", err)
	}
	modified, err := config.Clone(base)
	if err != nil {
		t.Fatalf("Clone: %v", err)
	}
	modified.ShowCost = !modified.ShowCost
	nanCfg, err := config.Clone(base)
	if err != nil {
		t.Fatalf("Clone: %v", err)
	}
	nanCfg.CompressionThreshold = math.NaN()

	cases := []struct {
		name        string
		cfg         *config.Config
		runErr      error
		wantChanged bool
		wantErr     error
		wantAnyErr  bool
	}{
		{
			name:        "cancel_without_changes_is_silent",
			cfg:         unchanged,
			runErr:      ErrSelectionCancelled,
			wantChanged: false,
			wantErr:     nil,
		},
		{
			name:        "cancel_with_changes_reports_cancelled",
			cfg:         modified,
			runErr:      ErrSelectionCancelled,
			wantChanged: false,
			wantErr:     ErrSelectionCancelled,
		},
		{
			name:        "save_without_changes_skips_write",
			cfg:         unchanged,
			runErr:      nil,
			wantChanged: false,
			wantErr:     nil,
		},
		{
			name:        "save_with_changes_commits",
			cfg:         modified,
			runErr:      nil,
			wantChanged: true,
			wantErr:     nil,
		},
		{
			name:        "save_nil_config_is_unmodified",
			cfg:         nil,
			runErr:      nil,
			wantChanged: false,
			wantErr:     nil,
		},
		{
			name:        "save_nan_config_returns_snapshot_error",
			cfg:         nanCfg,
			runErr:      nil,
			wantChanged: false,
			wantAnyErr:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotChanged, gotErr := FinalizeConfigModal(snap, tc.cfg, tc.runErr)
			if tc.wantAnyErr {
				if gotChanged != tc.wantChanged || gotErr == nil {
					t.Fatalf("FinalizeConfigModal() = (%v, %v), want (%v, non-nil err)", gotChanged, gotErr, tc.wantChanged)
				}
				return
			}
			if gotChanged != tc.wantChanged || !errors.Is(gotErr, tc.wantErr) {
				t.Fatalf("FinalizeConfigModal() = (%v, %v), want (%v, %v)", gotChanged, gotErr, tc.wantChanged, tc.wantErr)
			}
		})
	}
}

func TestChoiceMenuCardWrapsCompleteQuestionAndSupportsDescriptions(t *testing.T) {
	theme := style.GetTheme("plain")
	var out bytes.Buffer
	// Select option 2 directly via shortcut key "2".
	in := strings.NewReader("2")
	question := "Which persistence backend should the new API service use?\nWe want simple local setup and strong concurrent write safety."
	opts := []ChoiceMenuOption{
		{Label: "PostgreSQL", Description: "Best for concurrent writes", Badge: "1", Keys: "1", Recommended: true},
		{Label: "SQLite WAL", Description: "Zero external dependencies", Badge: "2", Keys: "2"},
		{Label: "Other: write custom answer…", Badge: "3", Keys: "3", FreeText: true},
	}

	idx, dismissed, _ := runChoiceMenuEx(in, &out, theme, question, opts, 0)
	if dismissed || idx != 1 {
		t.Fatalf("runChoiceMenuEx() = (idx=%d, dismissed=%v), want (1, false)", idx, dismissed)
	}
	plain := style.StripAnsi(out.String())
	for _, want := range []string{
		"Question",
		"Which persistence backend should the new API service use?",
		"We want simple local setup and strong concurrent write safety.",
		"[1] PostgreSQL",
		"★ Recommended",
		"Best for concurrent writes",
		"[2] SQLite WAL",
		"Zero external dependencies",
		"1-3 pick",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("rendered question card missing %q:\n%s", want, plain)
		}
	}
}

func TestReadFreeTextAnswerSupportsCursorNavigationAndDelete(t *testing.T) {
	theme := style.GetTheme("plain")
	// Type "helo", Left, insert "l" -> "hello", Left Left, Delete ("l") -> "helo",
	// End, type "!" -> "helo!", Enter.
	input := "helo\x1b[Dl\x1b[D\x1b[D\x1b[3~\x1b[F!\r"
	sr := NewSessionReader(strings.NewReader(input))
	defer sr.Close()

	var out bytes.Buffer
	got, dismissed := readFreeTextAnswer(sr, &out, style.NewStyle().Foreground(theme.Text), style.NewStyle().Foreground(theme.Primary))
	if dismissed {
		t.Fatal("expected free-text answer to submit on Enter")
	}
	if got != "helo!" {
		t.Fatalf("readFreeTextAnswer() = %q, want %q", got, "helo!")
	}
}

func TestReadFreeTextAnswerTruncatesAtMaxPasteBytes(t *testing.T) {
	theme := style.GetTheme("plain")
	// Two pastes individually under SessionReader's 1 MiB frame limit,
	// together exceeding maxMenuInputBytes so readFreeTextAnswer truncates.
	chunk := strings.Repeat("a", maxMenuInputBytes/2+64)
	input := "\x1b[200~" + chunk + "\x1b[201~\x1b[200~" + chunk + "\x1b[201~\r"
	sr := NewSessionReader(strings.NewReader(input))
	defer sr.Close()

	var out bytes.Buffer
	got, dismissed := readFreeTextAnswer(sr, &out, style.NewStyle().Foreground(theme.Text), style.NewStyle().Foreground(theme.Primary))
	if dismissed {
		t.Fatal("expected oversized free-text paste to truncate and submit, not cancel")
	}
	if len(got) != maxMenuInputBytes {
		t.Fatalf("len(got) = %d, want %d", len(got), maxMenuInputBytes)
	}
}

func TestChoiceMenuCardPlainTopBorder(t *testing.T) {
	theme := style.GetTheme("plain")
	var out bytes.Buffer
	in := strings.NewReader("1")
	opts := []ChoiceMenuOption{
		{Label: "Yes", Badge: "1", Keys: "1"},
		{Label: "No", Badge: "2", Keys: "2"},
	}
	idx, dismissed, _ := runChoiceMenuEx(in, &out, theme, "Proceed?", opts, 0, choiceCardStyle{PlainTop: true})
	if dismissed || idx != 0 {
		t.Fatalf("runChoiceMenuEx() = (idx=%d, dismissed=%v), want (0, false)", idx, dismissed)
	}
	lines := strings.Split(style.StripAnsi(out.String()), "\n")
	if len(lines) == 0 || !strings.HasPrefix(strings.TrimSpace(lines[0]), "╭───") || strings.Contains(lines[0], "Question") {
		t.Fatalf("expected plain top border without Question header, got %q", lines[0])
	}
}
