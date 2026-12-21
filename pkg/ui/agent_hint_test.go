package ui

import (
	"testing"
	"time"

	"github.com/gni/loop/pkg/ui/style"
)

func TestSetPromptHintDoesNotArmCtrlDConfirmation(t *testing.T) {
	u := NewAgentUI(nil, style.GetTheme("plain"))
	u.SetPromptHint("Settings changes discarded", 200*time.Millisecond, nil)
	if u.CheckCtrlDConfirmation(3 * time.Second) {
		t.Fatal("SetPromptHint must not arm CheckCtrlDConfirmation")
	}
	u.SetCtrlDHint("Press Ctrl+D again to exit", 200*time.Millisecond, nil)
	if !u.CheckCtrlDConfirmation(3 * time.Second) {
		t.Fatal("SetCtrlDHint must arm CheckCtrlDConfirmation")
	}
	u.ClearPromptHint()
}
