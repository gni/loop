package agent

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/db"
	domaintool "github.com/gni/loop/pkg/domain/tool"
)

// toolStreamSequencer keeps each tool call's argument fragments together.
// Later calls wait until the current call has complete JSON arguments, so
// interleaved provider deltas cannot mix different files in one preview.
type toolStreamSequencer struct {
	retainedBytes       int
	renderer            StreamRenderer
	enabled             bool
	active              int
	deferFollowing      bool
	previewReadOnlyMany bool
	livePreview         bool
	calls               map[int]*toolStreamState
	sourceIndexes       map[int]int
	unnamed             map[int][]StreamChunk
	unnamedDraft        map[int]*toolStreamState
	batch               *ToolBatch
	onProgress          func(index int, name, preview string, size int)
	onLiveContent       func(index int, name, path, delta string)
	editDiffPreview     func(toolName, arguments string) string
	onReady             func(index int, name, arguments string)
}

type toolStreamState struct {
	name          string
	events        []StreamChunk
	arguments     strings.Builder
	jsonStack     []byte
	jsonStarted   bool
	inString      bool
	escaped       bool
	complete      bool
	editDiffShown bool
	readyNotified bool
	draft         streamedDraft
}

// Track JSON completion in linear time. Validating the entire accumulated
// argument string on every token would make large write previews quadratic.
func (s *toolStreamState) appendArguments(fragment string) {
	s.arguments.WriteString(fragment)
	s.draft.appendJSON(fragment)
	for i := 0; i < len(fragment); i++ {
		c := fragment[i]
		if s.complete {
			if c != ' ' && c != '\n' && c != '\r' && c != '\t' {
				s.complete = false
			}
			continue
		}
		if s.inString {
			switch {
			case s.escaped:
				s.escaped = false
			case c == '\\':
				s.escaped = true
			case c == '"':
				s.inString = false
			}
			continue
		}
		if c == '"' {
			s.inString = true
			continue
		}
		switch c {
		case '{':
			s.jsonStarted = true
			s.jsonStack = append(s.jsonStack, '}')
		case '[':
			s.jsonStarted = true
			s.jsonStack = append(s.jsonStack, ']')
		case '}', ']':
			n := len(s.jsonStack)
			if n > 0 && s.jsonStack[n-1] == c {
				s.jsonStack = s.jsonStack[:n-1]
				if len(s.jsonStack) == 0 && s.jsonStarted {
					s.complete = json.Valid([]byte(s.arguments.String()))
				}
			}
		}
	}
}

func newToolStreamSequencer(renderer StreamRenderer, enabled bool) *toolStreamSequencer {
	return &toolStreamSequencer{
		renderer:      renderer,
		enabled:       enabled,
		active:        -1,
		calls:         make(map[int]*toolStreamState),
		sourceIndexes: make(map[int]int),
		unnamed:       make(map[int][]StreamChunk),
		unnamedDraft:  make(map[int]*toolStreamState),
	}
}

// SetLiveContentCallback forwards decoded content, not a truncated snapshot.
// Tool identity is normalized to the execution batch's call index.
func (s *toolStreamSequencer) SetLiveContentCallback(callback func(int, string, string, string)) {
	s.onLiveContent = callback
}

// SetProgressCallback receives live argument-size and preview updates for both
// active and deferred tool calls while the model is streaming JSON.
func (s *toolStreamSequencer) SetProgressCallback(callback func(index int, name, preview string, size int)) {
	s.onProgress = callback
}

// ToolStreamSequencer exposes the tool-call streaming pipeline for subagent loops.
type ToolStreamSequencer = toolStreamSequencer

// NewToolStreamSequencer instantiates a tool-call stream sequencer bound to renderer.
func NewToolStreamSequencer(renderer StreamRenderer, enabled bool) *ToolStreamSequencer {
	return newToolStreamSequencer(renderer, enabled)
}

// SetOnReady is called once when a named tool's complete arguments form
// valid JSON. Incomplete arguments cannot be scheduled for execution.
// The caller must still use the normal engine validation and approval path.
func (s *toolStreamSequencer) SetOnReady(callback func(int, string, string)) {
	s.onReady = callback
}

// SetEditDiffPreview supplies the existing read-only diff generator. A complete
// edit call can then display its actual numbered/contextual diff during model
// generation rather than streaming unordered oldText/newText fragments.
func (s *toolStreamSequencer) SetEditDiffPreview(preview func(toolName, arguments string) string) {
	s.editDiffPreview = preview
}

// SetBatch associates streaming previews with the execution batch.
func (s *toolStreamSequencer) SetBatch(batch *ToolBatch) { s.batch = batch }

// DeferFollowingCalls keeps later previews out of the terminal until their
// corresponding tool is ready to execute. The first call still streams live.
// This prevents stale completion placeholders when multiple previews scroll
// beyond the terminal's redrawable region.
func (s *toolStreamSequencer) DeferFollowingCalls() {
	s.deferFollowing = true
}

// AllowParallelReadOnlyPreviews lets consecutive completed read-only tool
// headers appear as they stream in when the UI supports in-place batch repaints.
func (s *toolStreamSequencer) AllowParallelReadOnlyPreviews() {
	s.previewReadOnlyMany = true
}

// PreviewOnly sends all argument deltas to a mutable chat preview. The execution
// engine remains the sole owner of final output and its ordering. This avoids
// printing five complete files before their validation and results exist.
func (s *toolStreamSequencer) PreviewOnly() { s.livePreview = true }

func (s *toolStreamSequencer) progress(index int, state *toolStreamState) {
	if s.onProgress == nil || state == nil {
		return
	}
	preview := ""
	if domaintool.NormalizeName(state.name) != "edit" {
		preview = state.draft.livePreview()
	}
	name := state.name
	path := state.draft.path
	if path == "" && domaintool.NormalizeName(name) == "todo" {
		path = state.draft.todoTargetLabel()
	}
	if path != "" && name != "" {
		name += " " + path
	}
	s.onProgress(index, name, preview, state.arguments.Len())
}

func (s *toolStreamSequencer) Feed(chunk StreamChunk) {
	if !s.enabled || chunk.ToolCallIndex < 0 {
		return
	}
	switch chunk.Type {
	case "tool_name", "tool_call":
	default:
		return
	}
	if len(chunk.Content) > maxResponseBytes-s.retainedBytes || len(s.calls)+len(s.unnamed) > maxResponseToolCalls {
		// Preview state is optional. The finalized provider message remains the
		// authority for execution and history when presentation hits its budget.
		s.enabled = false
		return
	}
	s.retainedBytes += len(chunk.Content)

	// Some native providers use content-block indices (which can have gaps),
	// while the execution engine numbers tool calls consecutively.
	sourceIndex := chunk.ToolCallIndex
	index, known := s.sourceIndexes[sourceIndex]
	if !known {
		if chunk.Type != "tool_name" {
			s.unnamed[sourceIndex] = append(s.unnamed[sourceIndex], chunk)
			if chunk.Type == "tool_call" && s.onProgress != nil && (s.livePreview || (s.deferFollowing && (len(s.sourceIndexes) == 0 || (s.calls[0] != nil && s.calls[0].complete)))) {
				draft := s.unnamedDraft[sourceIndex]
				if draft == nil {
					draft = &toolStreamState{}
					s.unnamedDraft[sourceIndex] = draft
				}
				draft.appendArguments(chunk.Content)
				if s.livePreview {
					s.progress(sourceIndex, draft)
				} else {
					s.onProgress(sourceIndex, "", draft.draft.preview(), draft.arguments.Len())
				}
			}
			return
		}
		index = len(s.sourceIndexes)
		s.sourceIndexes[sourceIndex] = index
		delete(s.unnamedDraft, sourceIndex)
	}
	chunk.ToolCallIndex = index
	s.feedIndexed(chunk)
	if chunk.Type == "tool_name" {
		for _, pending := range s.unnamed[sourceIndex] {
			pending.ToolCallIndex = index
			s.feedIndexed(pending)
		}
		delete(s.unnamed, sourceIndex)
	}
}

func (s *toolStreamSequencer) feedIndexed(chunk StreamChunk) {
	index := chunk.ToolCallIndex
	state := s.calls[index]
	if state == nil {
		state = &toolStreamState{}
		s.calls[index] = state
	}
	if s.batch != nil {
		switch chunk.Type {
		case "tool_name":
			s.batch.Observe(index, chunk.Content, "")
		case "tool_call":
			s.batch.Observe(index, "", chunk.Content)
		}
	}
	if chunk.Type == "tool_name" {
		state.name = chunk.Content
		state.draft.toolName = chunk.Content
		state.draft.edit = domaintool.NormalizeName(chunk.Content) == "edit"
	} else if chunk.Type == "tool_call" {
		state.appendArguments(chunk.Content)
	}
	if s.livePreview {
		s.presentLive(false)
		if s.onProgress != nil {
			s.progress(index, state)
		}
		return
	}

	if s.onProgress != nil && s.deferFollowing && index > 0 && s.calls[0] != nil && s.calls[0].complete {
		preview := ""
		if state.name == "write" {
			preview = state.draft.preview()
		}
		s.onProgress(index, state.name, preview, state.arguments.Len())
	}

	if index == s.active {
		s.render(chunk)
	} else if index > s.active {
		state.events = append(state.events, chunk)
	}
	s.advance(false)
	s.notifyReady(index, state)
}

// Present calls in model order even when argument deltas are interleaved.
// File bodies can follow each other during generation. Other tools keep the
// output tail until execution, so later headings do not precede their results.
func (s *toolStreamSequencer) presentLive(force bool) {
	if s.onLiveContent == nil {
		return
	}
	if s.active < 0 {
		s.active = 0
	}
	for {
		state := s.calls[s.active]
		if state == nil || state.name == "" {
			return
		}
		s.presentLiveCall(s.active, state)
		s.notifyReady(s.active, state)
		next := s.calls[s.active+1]
		// If a prior call already closed its outer JSON object (for example a
		// model quirk where json.Valid rejected a control char or trailing
		// comma) or was superseded by a completed next call or third call, do
		// not stall subsequent write/edit previews behind it.
		superseded := next != nil && next.name != "" &&
			((state.jsonStarted && len(state.jsonStack) == 0 && next.arguments.Len() > 0) ||
				next.complete ||
				s.calls[s.active+2] != nil)
		if !state.complete && !superseded && !force {
			return
		}
		normName := domaintool.NormalizeName(state.name)
		editCanAdvance := state.editDiffShown
		if !editCanAdvance && normName == "edit" {
			if cl, ok := s.renderer.(interface{ IsLiveCollapsed() bool }); ok && cl.IsLiveCollapsed() {
				editCanAdvance = true
			}
		}
		nextIsStreamPreview := next != nil && (domaintool.NormalizeName(next.name) == "write" || domaintool.NormalizeName(next.name) == "edit" || domaintool.NormalizeName(next.name) == "subagent")
		readOnlyCanAdvance := s.previewReadOnlyMany && (isReadOnlyParallelPreviewTool(normName) || normName == "todo" || normName == "subagent" || nextIsStreamPreview)
		if s.deferFollowing && normName != "write" && normName != "subagent" && (normName != "edit" || !editCanAdvance) && !readOnlyCanAdvance {
			return
		}
		if next == nil || next.name == "" {
			return
		}
		s.active++
	}
}

func isReadOnlyParallelPreviewTool(name string) bool {
	p := tool.PolicyForName(name, "")
	return p.ReadOnly && p.RetrySafe
}

// presentLiveCall only displays arguments. Replaying a deferred preview at
// execution time must not invoke the early-write scheduling callback.
func (s *toolStreamSequencer) presentLiveCall(index int, state *toolStreamState) {
	delta := state.draft.takeDelta()
	path := state.draft.path
	if path == "" && domaintool.NormalizeName(state.name) == "todo" {
		path = state.draft.todoTargetLabel()
	}
	normName := domaintool.NormalizeName(state.name)
	if (normName == "write" || normName == "edit") && state.draft.readingPath {
		// Wait for the complete filename instead of rewriting a split path.
		path = ""
	}
	// Stream decoded edit text live into the compact receiving row so users
	// see immediate progress in both collapsed and uncollapsed modes, then
	// replace that progress row with the full diff once complete.
	s.onLiveContent(index, state.name, path, delta)
	if normName == "edit" && s.editDiffPreview != nil && state.complete && !state.editDiffShown {
		if diff := s.editDiffPreview(state.name, state.arguments.String()); diff != "" {
			state.editDiffShown = true
			if presenter, ok := s.renderer.(EditPreviewPresenter); ok {
				presenter.ShowLiveEditDiff(index, path, diff)
			} else {
				s.onLiveContent(index, state.name, path, diff)
			}
		}
	}
}

func (s *toolStreamSequencer) notifyReady(index int, state *toolStreamState) {
	if s.onReady == nil || state == nil || state.readyNotified || !state.complete || state.name == "" {
		return
	}
	state.readyNotified = true
	s.onReady(index, state.name, state.arguments.String())
}

func (s *toolStreamSequencer) render(chunk StreamChunk) {
	if chunk.Type == "tool_call" {
		s.renderer.WriteToolCall(chunk.Content)
	}
}

func (s *toolStreamSequencer) advance(force bool) {
	for {
		next := s.active + 1
		state := s.calls[next]
		if state == nil || state.name == "" {
			return
		}
		if s.deferFollowing && next > 0 {
			return
		}
		if s.active >= 0 && !force && !s.calls[s.active].complete {
			return
		}

		s.active = next
		s.renderer.StartToolCall(state.name, next)
		for _, event := range state.events {
			s.render(event)
		}
		state.events = nil
		if !state.complete && !force {
			return
		}
	}
}

// Finish displays buffered calls in the legacy streaming mode. In sequential
// display mode, remaining previews are replayed beside their execution result.
func (s *toolStreamSequencer) Finish() {
	if s.livePreview {
		s.presentLive(!s.deferFollowing)
		return
	}
	if s.enabled && !s.livePreview {
		s.advance(true)
	}
}

// Reconcile assigns previews to finalized calls by provider order and arguments.
// Arrival order is provisional: native content-block indices can have gaps,
// and providers can send a later call's name before an earlier call's name.
func (s *toolStreamSequencer) Reconcile(calls []db.ToolCall) {
	sources := make([]int, 0, len(s.sourceIndexes))
	for source := range s.sourceIndexes {
		sources = append(sources, source)
	}
	sort.Ints(sources)
	mapping := make(map[int]int, len(sources))
	identity := len(sources) == len(calls)
	for index, source := range sources {
		old := s.sourceIndexes[source]
		state := s.calls[old]
		if index >= len(calls) || state == nil || state.name != calls[index].Function.Name {
			identity = false
			continue
		}
		if state.arguments.Len() > 0 && CanonicalizeToolArguments(state.name, state.arguments.String()) != CanonicalizeToolArguments(calls[index].Function.Name, calls[index].Function.Arguments) {
			identity = false
			continue
		}
		mapping[old] = index
		if old != index {
			identity = false
		}
	}
	if identity {
		return
	}
	reordered := make(map[int]*toolStreamState, len(mapping))
	for old, index := range mapping {
		state := s.calls[old]
		for i := range state.events {
			state.events[i].ToolCallIndex = index
		}
		reordered[index] = state
	}
	s.calls = reordered
	s.active = -1
	if s.batch != nil {
		s.batch.remap(mapping, len(calls))
	}
	if renderer, ok := s.renderer.(interface{ RemapToolCalls(map[int]int) }); ok {
		renderer.RemapToolCalls(mapping)
	}
}

// ReplayCall guards against mismatched stream indices: an incorrectly paired
// provider preview must not be printed under another call's final result.
func (s *toolStreamSequencer) ReplayCall(index int, call db.ToolCall) {
	state := s.calls[index]
	if state == nil || state.name != call.Function.Name {
		return
	}
	s.Replay(index)
	if s.livePreview {
		if presenter, ok := s.renderer.(interface{ BeginToolExecution(int, string, string) }); ok {
			presenter.BeginToolExecution(index, call.Function.Name, call.Function.Arguments)
		}
	}
}

// Replay displays a later call only when the engine is about to execute it.
// All fragments for that call have already been received from the provider.
// The preview is presentation only: the engine still validates arguments,
// requests approvals, and performs the actual file operation.
func (s *toolStreamSequencer) Replay(index int) {
	if !s.enabled {
		return
	}
	if s.livePreview {
		if state := s.calls[index]; s.onLiveContent != nil && state != nil {
			if index > s.active {
				s.active = index
				s.presentLiveCall(index, state)
				if presenter, ok := s.renderer.(interface{ EndLiveToolContent() }); ok {
					presenter.EndLiveToolContent()
				}
			}
			return
		}
	} else if !s.deferFollowing || index < 1 {
		return
	}
	state := s.calls[index]
	if state == nil || state.name == "" || len(state.events) == 0 {
		return
	}
	s.renderer.StartToolCall(state.name, index)
	for _, event := range state.events {
		s.render(event)
	}
	state.events = nil
	s.renderer.Flush()
}
