package agent

import (
	"bytes"
	"context"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/db"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/resources"
	"github.com/gni/loop/pkg/ui/style"
)

// sessionHooks wires runtime session orchestration and external callbacks into Agent.
type sessionHooks struct {
	ReloadResources     func() error
	RunSession          func(context.Context, io.Writer, *[]db.Message, string, []string, style.UITheme, string) (RunResult, error)
	SyncSessionState    func([]db.Message, []string, string, bool) error
	SelectSessionBranch func(context.Context, string) ([]db.Message, error)
	SessionMessages     func() []db.Message
	NextInput           func() []db.Message
	Inquirer            func(string, []tool.AskUserOption, string) (string, error)
	ConfirmInstructions func([]resources.InstructionFile) bool
	EventSink           func(Event) error
}

// persistenceState records session storage write failures across a turn.
type persistenceState struct {
	persistenceErr      error
	persistenceFirstErr error
	persistenceFailures uint64
}

// streamPresentationState holds active-turn rendering and replay hooks.
type streamPresentationState struct {
	CurrentStreamBuffer *bytes.Buffer
	// CurrentHistorySnapshot supplies the history owned by the running loop.
	// Invoke on the foreground presentation goroutine, alongside stream replay.
	CurrentHistorySnapshot func() []db.Message
	// CurrentStreamReplay renders semantic, not terminal-byte, output from
	// the uncommitted model step. Its renderer locks its own snapshot.
	CurrentStreamReplay func(io.Writer, bool, style.UITheme)
	CurrentStreamMu     sync.Mutex
	// OnStreamProgress runs on the foreground stream consumer after a chunk
	// has been rendered. It may request a safe redraw of the active turn.
	OnStreamProgress func() bool
	// OnRepaintActiveTurn repaints the active turn on demand (e.g. as parallel
	// tool calls start collapsed and resolve one by one under their own headers).
	OnRepaintActiveTurn func() bool
	// OnStepBoundary seals a completed assistant+tool step inside a multi-step
	// turn, writes inter-step spacing outside both steps, and opens a fresh
	// active step so live repaints stay O(1) across long continuous runs.
	OnStepBoundary func(writeGap func())
	TurnStartTime  time.Time
	CurrentLoader  TurnLoader
}

func (a *Agent) setCurrentLoader(loader TurnLoader) {
	if a == nil {
		return
	}
	a.CurrentStreamMu.Lock()
	a.CurrentLoader = loader
	a.CurrentStreamMu.Unlock()
}

func (a *Agent) currentLoader() TurnLoader {
	if a == nil {
		return nil
	}
	a.CurrentStreamMu.Lock()
	loader := a.CurrentLoader
	a.CurrentStreamMu.Unlock()
	return loader
}

func (a *Agent) beginTurnStartTime() time.Time {
	a.CurrentStreamMu.Lock()
	if a.TurnStartTime.IsZero() {
		a.TurnStartTime = time.Now()
	}
	started := a.TurnStartTime
	a.CurrentStreamMu.Unlock()
	return started
}

func (a *Agent) clearTurnStartTime() {
	a.CurrentStreamMu.Lock()
	a.TurnStartTime = time.Time{}
	a.CurrentStreamMu.Unlock()
}

// turnRuntimeState owns per-session and per-turn mutable execution state under stateMu.
type turnRuntimeState struct {
	stateMu                   sync.Mutex
	activeSessionID           string
	sessionGeneration         uint64
	sessionAutoApprove        bool
	sessionApprovedScopes     map[string]bool
	sessionName               string
	sessionNameKnown          bool
	sessionNameDirty          bool
	liveToolWriter            io.Writer
	suppressLiveWriterDepth   int
	currentWriter             io.Writer
	currentContext            context.Context
	currentTheme              style.UITheme
	lastToolOutput            string
	lastToolIsError           bool
	lastToolWasEdit           bool
	lastGenerationDuration    time.Duration
	liveBodyStreamed          bool
	droppedChunks             int64
	lastTurnDropped           int64
	emittedMemoryErrors       map[string]bool
	stagedAttachments         []StagedAttachment
	skillWarnings             []string
	liveToolResults           map[string]db.Message
	liveToolStatuses          map[string]string
	liveStatusDirty           atomic.Bool
	activeParallelCallIDs     map[string]bool
	instructionDecisionDigest [32]byte
	instructionDecisionSet    bool
	instructionApproved       bool
	ForceSystemPromptUpdate   bool
}

// coordinationState tracks system events and task todos.
type coordinationState struct {
	SystemEvents           chan string
	pendingSystemEvent     string
	pendingTaskCompletions []string
	Todos                  []domaintool.TodoItem
	TodosMu                sync.RWMutex
}

// TurnStatusPresenter is an optional AgentUI capability that styles turn footer
// and compaction status notices in interactive terminals while keeping headless
// runs free of ANSI formatting noise.
type TurnStatusPresenter interface {
	FormatTurnElapsed(startTime time.Time, theme style.UITheme, showMicroseconds bool) string
	FormatCompletionTokensBadge(tokens int, theme style.UITheme) string
	FormatSystemNotice(text string, level string, theme style.UITheme) string
}
