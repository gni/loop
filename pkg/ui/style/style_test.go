package style

import (
	"os"
	"testing"
)

func TestDetectColorProfilePrecedence(t *testing.T) {
	envKeys := []string{
		"NO_COLOR", "TERM", "COLORTERM", "WT_SESSION", "TERM_PROGRAM",
		"KITTY_WINDOW_ID", "WEZTERM_EXECUTABLE", "GHOSTTY_RESOURCES_DIR",
		"KONSOLE_VERSION", "VTE_VERSION", "ALACRITTY_SOCKET", "ITERM_SESSION_ID", "TMUX",
	}
	clearEnv := func(t *testing.T) {
		t.Helper()
		for _, k := range envKeys {
			t.Setenv(k, "")
			_ = os.Unsetenv(k)
		}
		ResetColorProfileForTest()
		t.Cleanup(ResetColorProfileForTest)
	}

	cases := []struct {
		name string
		env  map[string]string
		want colorProfile
	}{
		{
			name: "modern_terminal_with_xterm_256color_uses_truecolor",
			env:  map[string]string{"TERM": "xterm-256color", "VTE_VERSION": "7400"},
			want: profileTrueColor,
		},
		{
			name: "windows_terminal_with_xterm_256color_uses_truecolor",
			env:  map[string]string{"TERM": "xterm-256color", "WT_SESSION": "abc"},
			want: profileTrueColor,
		},
		{
			name: "apple_terminal_stays_256color",
			env:  map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "Apple_Terminal"},
			want: profile256,
		},
		{
			name: "plain_xterm_256color_uses_256color",
			env:  map[string]string{"TERM": "xterm-256color"},
			want: profile256,
		},
		{
			name: "explicit_vt100_overrides_terminal_env",
			env:  map[string]string{"TERM": "vt100", "VTE_VERSION": "7400"},
			want: profileANSI16,
		},
		{
			name: "no_color_disables_color",
			env:  map[string]string{"NO_COLOR": "1", "COLORTERM": "truecolor", "TERM": "xterm-256color"},
			want: profileNone,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			ResetColorProfileForTest()
			if got := detectColorProfile(); got != tc.want {
				t.Fatalf("detectColorProfile() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRGBToANSI16DarkGrayVisible(t *testing.T) {
	if got := rgbToANSI16(0x34, 0x3A, 0x42, false); got != 90 {
		t.Fatalf("expected dark gray border to map to bright black (90), got %d", got)
	}
	if got := rgbToANSI16(0x12, 0x14, 0x17, false); got != 30 {
		t.Fatalf("expected near-black background to map to black (30), got %d", got)
	}
}
