package ui

import (
	"io"
	"sync"
	"time"

	"loop/pkg/terminal"
)

// CursorBlinkOnDuration and CursorBlinkOffDuration define a calm, unhurried
// caret cadence (850ms visible, 650ms hidden) driven by a single clock that is
// completely independent of logo, spinner, and streaming animation frame rates.
const (
	CursorBlinkOnDuration  = 850 * time.Millisecond
	CursorBlinkOffDuration = 650 * time.Millisecond
)

// StartCursorBlink runs a single peaceful blink clock for the REPL prompt
// cursor and returns a stop function that halts the clock cleanly on exit.
func (ui *AgentUIImpl) StartCursorBlink(w io.Writer) func() {
	return ui.StartCursorBlinkWithIntervals(w, CursorBlinkOnDuration, CursorBlinkOffDuration)
}

// StartCursorBlinkWithIntervals runs the cursor blink clock with custom on/off
// durations (primarily useful for deterministic verification).
func (ui *AgentUIImpl) StartCursorBlinkWithIntervals(w io.Writer, onDuration, offDuration time.Duration) func() {
	if ui == nil || w == nil || onDuration <= 0 || offDuration <= 0 {
		return func() {}
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	resetCh := make(chan struct{}, 1)

	ui.StateMu.Lock()
	ui.blinkResetCh = resetCh
	ui.blinkAnchor = time.Now()
	ui.blinkHidden = false
	ui.StateMu.Unlock()

	go func() {
		defer close(doneCh)
		timer := time.NewTimer(onDuration)
		defer timer.Stop()

		resetTimer := func(d time.Duration) {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(d)
		}

		for {
			select {
			case <-stopCh:
				return
			case <-resetCh:
				// User typed or returned from a modal: stay solid ON for a full onDuration.
				resetTimer(onDuration)
			case <-timer.C:
				TerminalMu.Lock()
				var seq string
				nextDelay := onDuration
				if !terminal.Default().InAltScreen() {
					ui.StateMu.Lock()
					canBlink := ui.Enabled &&
						!ui.cursorHiddenByApp &&
						!ui.InApprovalPrompt &&
						!ui.InInteractiveMenu &&
						!ui.activeModalOwned
					if canBlink {
						ui.blinkHidden = !ui.blinkHidden
						if ui.blinkHidden {
							seq = terminal.HideCursor
							nextDelay = offDuration
						} else {
							seq = terminal.ShowCursor
							nextDelay = onDuration
						}
					} else {
						// Keep state synced while a modal or app owns cursor visibility.
						ui.blinkHidden = false
						nextDelay = onDuration
					}
					ui.StateMu.Unlock()
					if seq != "" {
						_, _ = io.WriteString(w, seq)
					}
				}
				TerminalMu.Unlock()
				resetTimer(nextDelay)
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			close(stopCh)
			<-doneCh
			ui.StateMu.Lock()
			if ui.blinkResetCh == resetCh {
				ui.blinkResetCh = nil
			}
			ui.blinkHidden = false
			ui.StateMu.Unlock()
		})
	}
}

func (ui *AgentUIImpl) signalBlinkResetLocked() {
	if ui.blinkResetCh != nil {
		select {
		case ui.blinkResetCh <- struct{}{}:
		default:
		}
	}
}

// ResetCursorBlinkSeqLocked resets the blink phase to solid ON (for example on
// user typing or modal return) and returns terminal.ShowCursor if the blink
// clock currently had the cursor hidden. Callers must hold TerminalMu.
func (ui *AgentUIImpl) ResetCursorBlinkSeqLocked() string {
	if ui == nil {
		return ""
	}
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	ui.blinkAnchor = time.Now()
	ui.signalBlinkResetLocked()
	if !ui.blinkHidden {
		return ""
	}
	ui.blinkHidden = false
	if ui.cursorHiddenByApp || ui.InApprovalPrompt || ui.InInteractiveMenu || ui.activeModalOwned || terminal.Default().InAltScreen() {
		return ""
	}
	return terminal.ShowCursor
}

// SetAppCursorHiddenLocked records explicit application cursor hiding so the
// blink clock never unhides a deliberately hidden cursor.
func (ui *AgentUIImpl) SetAppCursorHiddenLocked(hidden bool) {
	if ui == nil {
		return
	}
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	ui.cursorHiddenByApp = hidden
	ui.blinkAnchor = time.Now()
	ui.blinkHidden = false
	ui.signalBlinkResetLocked()
}
