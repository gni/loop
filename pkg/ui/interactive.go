package ui

import (
	"io"

	"loop/pkg/agent"
	domaintool "loop/pkg/domain/tool"
	"loop/pkg/ui/interactive"
	isettings "loop/pkg/ui/interactive/settings"
)

func init() {
	interactive.SetActiveReaderProvider(func() io.Reader {
		ui := getUI()
		if ui != nil {
			return ui.GetActiveInputReader()
		}
		return nil
	})
	interactive.OnApprovalPromptChange(func(in bool) {
		ui := getUI()
		if ui != nil {
			ui.StateMu.Lock()
			ui.InApprovalPrompt = in
			if !in {
				ui.LastStatusBarText = ""
			}
			ui.StateMu.Unlock()
		}
	})
	interactive.OnInteractiveMenuChange(func(in bool) {
		ui := getUI()
		if ui != nil {
			ui.StateMu.Lock()
			if in {
				ui.InInteractiveMenu = true
			} else if !ui.activeModalOwned {
				ui.InInteractiveMenu = false
				ui.LastStatusBarText = ""
			}
			ui.StateMu.Unlock()
		}
	})
}

func getInteractiveIO(kiReader io.Reader) (io.Reader, io.Writer, func()) {
	return interactive.GetInteractiveIO(kiReader)
}

func AskForApproval(w io.Writer, theme UITheme, allowSession bool) (bool, bool) {
	return interactive.AskForApproval(w, theme, allowSession)
}

func AskForScopedApproval(w io.Writer, theme UITheme, scopeLabel string, allowSession bool) agent.ApprovalScope {
	return interactive.AskForScopedApproval(w, theme, scopeLabel, allowSession)
}

func AskUserQuestion(w io.Writer, theme UITheme, question string, options []string, recommended string) (string, error) {
	return interactive.AskUserQuestion(w, theme, question, options, recommended)
}

func AskUserOptionsQuestion(w io.Writer, theme UITheme, question string, options []domaintool.AskUserOption, recommended string) (string, error) {
	return interactive.AskUserOptionsQuestion(w, theme, question, options, recommended)
}

var RunInteractiveConfig = isettings.RunInteractiveConfig
var RunInteractiveLimitsConfig = isettings.RunInteractiveLimitsConfig
var RunInteractiveCryptConfig = isettings.RunInteractiveCryptConfig
var RunInteractiveProviderConfig = interactive.RunInteractiveProviderConfig
