package agent

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/gni/loop/pkg/ui/style"
)

type turnLoader struct {
	agent            *Agent
	w                io.Writer
	theme            style.UITheme
	startTime        time.Time
	done             chan struct{}
	stopOnce         sync.Once
	showMicroseconds bool

	mu              sync.Mutex
	renderMu        sync.Mutex
	hasDots         bool
	paused          bool
	receivedContent bool
	statusLabel     string
	frameIndex      int
	lastFeed        time.Time
}

func (a *Agent) newTurnLoader(ctx context.Context, w io.Writer, theme style.UITheme, startTime time.Time) *turnLoader {
	if a.UI == nil {
		return nil
	}
	if startTime.IsZero() {
		startTime = time.Now()
	}
	tl := &turnLoader{
		agent:            a,
		w:                w,
		theme:            theme,
		startTime:        startTime,
		done:             make(chan struct{}),
		hasDots:          true,
		showMicroseconds: a.LiveSettings().ShowMicroseconds,
		lastFeed:         time.Now(),
	}
	go tl.run(ctx)
	return tl
}

func (tl *turnLoader) currentFrame() string {
	return style.ActivitySpinnerFrame(tl.theme, tl.frameIndex)
}

func (tl *turnLoader) renderFrame(frame string, waitingLabel string) {
	tl.renderMu.Lock()
	defer tl.renderMu.Unlock()
	select {
	case <-tl.done:
		return
	default:
	}
	if frame == "" {
		frame = style.ActivitySpinnerIdle(tl.theme)
	}
	timeStr := fmt.Sprintf("(%s)", style.FormatElapsedDuration(time.Since(tl.startTime), tl.showMicroseconds))
	if waitingLabel != "" {
		timeStr = fmt.Sprintf("(%s · %s)", style.FormatElapsedDuration(time.Since(tl.startTime), tl.showMicroseconds), waitingLabel)
	}
	timeStyled := style.NewStyle().Foreground(tl.theme.Border).Render(timeStr)
	tl.agent.UI.DrawStatsLine(tl.w, tl.theme, frame, timeStyled)
}

func (tl *turnLoader) run(ctx context.Context) {
	ticker := time.NewTicker(style.ActivitySpinnerInterval)
	defer ticker.Stop()

	tl.mu.Lock()
	initFrame := tl.currentFrame()
	tl.frameIndex++
	tl.mu.Unlock()
	tl.renderFrame(initFrame, "")

	for {
		select {
		case <-tl.done:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			tl.mu.Lock()
			if tl.paused {
				tl.mu.Unlock()
				continue
			}
			sinceFeed := time.Since(tl.lastFeed)
			// If dots were paused (e.g. streaming) but no chunks received for 500ms, stream has hung/paused -> resume dots
			if !tl.hasDots && sinceFeed > 500*time.Millisecond {
				tl.hasDots = true
			}
			frame := ""
			waitingLabel := ""
			if tl.hasDots {
				frame = tl.currentFrame()
				tl.frameIndex++
				waitingLabel = tl.statusLabel
				if waitingLabel == "" && tl.receivedContent && sinceFeed >= 1500*time.Millisecond {
					waitingLabel = "generating"
				} else if waitingLabel != "" && sinceFeed >= 5*time.Second {
					waitingLabel = fmt.Sprintf("%s · idle %s", waitingLabel, style.FormatElapsedDuration(sinceFeed, false))
				}
			}
			tl.mu.Unlock()

			tl.renderFrame(frame, waitingLabel)
		}
	}
}

func (tl *turnLoader) PauseDots() {
	if tl == nil {
		return
	}
	tl.mu.Lock()
	tl.hasDots = false
	tl.statusLabel = ""
	tl.lastFeed = time.Now()
	tl.mu.Unlock()
	tl.renderFrame("", "")
}

func (tl *turnLoader) ShowDots() {
	if tl == nil {
		return
	}
	tl.mu.Lock()
	tl.hasDots = true
	tl.statusLabel = ""
	tl.lastFeed = time.Now()
	if tl.paused {
		tl.mu.Unlock()
		return
	}
	frame := tl.currentFrame()
	tl.frameIndex++
	tl.mu.Unlock()
	tl.renderFrame(frame, "")
}

// SetStatusLabel updates the live spinner label while streaming tool arguments
// or executing tools, immediately repainting whenever the label changes.
func (tl *turnLoader) SetStatusLabel(label string) {
	if tl == nil {
		return
	}
	tl.mu.Lock()
	changed := tl.statusLabel != label || (label != "" && !tl.hasDots)
	tl.statusLabel = label
	tl.receivedContent = true
	tl.lastFeed = time.Now()
	if label != "" {
		tl.hasDots = true
	}
	paused := tl.paused
	hasDots := tl.hasDots
	var frame string
	if changed && !paused && hasDots {
		frame = tl.currentFrame()
	}
	tl.mu.Unlock()
	if changed && !paused {
		if hasDots {
			tl.renderFrame(frame, label)
		} else {
			tl.renderFrame("", "")
		}
	}
}

func (tl *turnLoader) Feed() {
	if tl == nil {
		return
	}
	tl.mu.Lock()
	tl.receivedContent = true
	tl.lastFeed = time.Now()
	tl.mu.Unlock()
}

func (tl *turnLoader) Pause() {
	if tl == nil {
		return
	}
	tl.mu.Lock()
	tl.paused = true
	tl.mu.Unlock()
	tl.renderMu.Lock()
	defer tl.renderMu.Unlock()
	tl.agent.UI.DrawStatsLine(tl.w, tl.theme, "", "")
}

func (tl *turnLoader) Resume() {
	if tl == nil {
		return
	}
	tl.mu.Lock()
	tl.paused = false
	tl.hasDots = true
	tl.statusLabel = ""
	tl.lastFeed = time.Now()
	frame := tl.currentFrame()
	tl.frameIndex++
	tl.mu.Unlock()
	tl.renderFrame(frame, "")
}

func (tl *turnLoader) Stop() {
	if tl == nil {
		return
	}
	tl.stopOnce.Do(func() {
		close(tl.done)
		tl.renderMu.Lock()
		defer tl.renderMu.Unlock()
		tl.agent.UI.DrawStatsLine(tl.w, tl.theme, "", "")
	})
}
