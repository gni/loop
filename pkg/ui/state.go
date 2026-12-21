package ui

import (
	"io"
	"os"
	"sync"
	"sync/atomic"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/terminal"
)

var activeUI atomic.Pointer[AgentUIImpl]

var fallbackUI = &AgentUIImpl{}

func setActiveUI(u *AgentUIImpl) {
	activeUI.Store(u)
}

func getUI() *AgentUIImpl {
	if u := activeUI.Load(); u != nil {
		return u
	}
	return fallbackUI
}

func GetUI() *AgentUIImpl {
	return getUI()
}

var TerminalMu sync.Mutex

var interactiveMode atomic.Bool

func SetInteractive(interactive bool) {
	interactiveMode.Store(interactive)
}

func IsInteractiveMode() bool {
	return interactiveMode.Load()
}

func SetCollapseStatus(collapsed bool) {
	getUI().SetCollapseStatus(collapsed)
}

func SetScrollRegionOffset(offset int) {
	getUI().SetScrollRegionOffset(offset)
}

func InitStatusBar(w io.Writer) {
	getUI().InitStatusBar(w)
}

func ShutdownStatusBar(w io.Writer) {
	getUI().ShutdownStatusBar(w)
}

func ForceExitAlternateScreen(w io.Writer) {
	terminal.Default().ForceExitAltScreen()
	if w != nil && agent.UnwrapWriter(w) != os.Stderr {
		terminal.New(w).ForceExitAltScreen()
	}
}

func MarkSessionReloaded() {
	ui := getUI()
	ui.StateMu.Lock()
	ui.SessionReloaded = true
	ui.StateMu.Unlock()
}

func ConsumeSessionReloaded() bool {
	ui := getUI()
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	reloaded := ui.SessionReloaded
	ui.SessionReloaded = false
	return reloaded
}

func GetActiveTasks(a *agent.Agent) int {
	if a == nil {
		return 0
	}
	return a.CountActiveTasks()
}
