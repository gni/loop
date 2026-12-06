package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	bashtool "loop/pkg/agent/tool/bash"
	"loop/pkg/domain/evidence"
	"loop/pkg/domain/output"
	domaintool "loop/pkg/domain/tool"
	"loop/pkg/process"
)

type Task struct {
	ID             string
	Seq            int
	Command        string
	Status         string
	Stdout         *bytes.Buffer
	Stderr         *bytes.Buffer
	Cmd            *exec.Cmd
	Pgid           int
	StartTime      time.Time
	EndTime        time.Time
	Err            error
	ExitCode       *int
	Directory      string
	mu             sync.Mutex
	LastOutputTime time.Time
	stdoutBytes    int64
	stderrBytes    int64
}

type TaskInfo struct {
	ID       string
	Seq      int
	Command  string
	Status   string
	Duration time.Duration
	BytesOut int
}

type taskWriter struct {
	task     *Task
	agent    *Agent
	w        io.Writer
	isStderr bool
	filtered bytes.Buffer
	filter   *output.SafeShellOutputWriter
}

func (a *Agent) resolveTaskOutputWriter(fallback io.Writer) io.Writer {
	if a != nil {
		if chatWriter := a.GetChatWriter(); chatWriter != nil && chatWriter != os.Stderr {
			return chatWriter
		}
	}
	if fallback == nil {
		return io.Discard
	}
	return fallback
}

func (tw *taskWriter) Write(p []byte) (n int, err error) {
	tw.agent.TasksMu.Lock()
	tw.task.mu.Lock()
	targetBuf := tw.task.Stdout
	if tw.isStderr {
		targetBuf = tw.task.Stderr
		tw.task.stderrBytes += int64(len(p))
	} else {
		tw.task.stdoutBytes += int64(len(p))
	}
	appendTaskOutput(targetBuf, p)
	if tw.filter == nil {
		tw.filter = output.NewSafeShellOutputWriter(&tw.filtered)
	}
	_, _ = tw.filter.Write(p)
	tw.task.LastOutputTime = time.Now()
	tw.task.mu.Unlock()

	drain := false
	if tw.agent.StreamingTask == tw.task.ID && tw.agent.Tasks[tw.task.ID] == tw.task {
		drain = tw.agent.queueTaskOutputLocked(tw.w, append([]byte(nil), tw.filtered.Bytes()...))
	}
	tw.filtered.Reset()
	tw.agent.broadcastTaskChangeLocked()
	tw.agent.TasksMu.Unlock()
	if drain {
		go tw.agent.drainTaskOutput()
	}

	return len(p), nil
}

func appendTaskOutput(buffer *bytes.Buffer, data []byte) {
	const maxBytes = 100 * 1024
	if len(data) >= maxBytes {
		buffer.Reset()
		data = data[len(data)-maxBytes:]
	} else if keep := maxBytes - len(data); buffer.Len() > keep {
		tail := buffer.Bytes()[buffer.Len()-keep:]
		buffer.Reset()
		_, _ = buffer.Write(tail)
	}
	_, _ = buffer.Write(data)
	// Retention may cut through a rune, including one split across writes.
	retained := buffer.Bytes()
	start := 0
	for start < len(retained) && !utf8.RuneStart(retained[start]) {
		start++
	}
	buffer.Next(start)
}

const maxTaskSlugLen = 32

func isEnvAssignmentToken(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if i > 0 && !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func isRedirectToken(tok string) bool {
	if tok == "" {
		return false
	}
	if strings.HasPrefix(tok, ">") || strings.HasPrefix(tok, "<") || strings.HasPrefix(tok, "&>") {
		return true
	}
	if len(tok) >= 2 && tok[0] >= '0' && tok[0] <= '9' && (tok[1] == '>' || tok[1] == '<') {
		return true
	}
	return false
}

func isStandaloneRedirectOperator(tok string) bool {
	switch tok {
	case ">", ">>", "<", "1>", "1>>", "2>", "2>>", "&>", "&>>":
		return true
	default:
		return false
	}
}

func sanitizeSlugSegment(raw string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(raw) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

func shrinkSlug(seg string, limit int) string {
	if len(seg) <= limit {
		return seg
	}
	if limit <= 0 {
		return ""
	}
	cut := seg[:limit]
	if idx := strings.LastIndexByte(cut, '-'); idx >= limit/2 {
		cut = cut[:idx]
	}
	return strings.TrimRight(cut, "-")
}

func unwrapLeadingCd(cmd string) (string, bool) {
	lower := strings.ToLower(cmd)
	if !strings.HasPrefix(lower, "cd ") && !strings.HasPrefix(lower, "cd\t") {
		return cmd, false
	}
	idxAnd := strings.Index(cmd, "&&")
	idxSemi := strings.IndexByte(cmd, ';')
	sepIdx, sepLen := -1, 0
	if idxAnd >= 0 && (idxSemi < 0 || idxAnd < idxSemi) {
		sepIdx, sepLen = idxAnd, 2
	} else if idxSemi >= 0 {
		sepIdx, sepLen = idxSemi, 1
	}
	if sepIdx < 0 {
		return cmd, false
	}
	rest := strings.TrimSpace(cmd[sepIdx+sepLen:])
	if rest == "" {
		return cmd, false
	}
	return rest, true
}

// taskSlugFromCommand derives a concise, human-readable, whitespace-free task
// name from a shell command, shrinking long commands and paths cleanly.
func taskSlugFromCommand(command string, seq int) string {
	cmd := ""
	for line := range strings.SplitSeq(command, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		cmd = trimmed
		break
	}

	for range 4 {
		changed := false
		for {
			next, ok := unwrapLeadingCd(cmd)
			if !ok {
				break
			}
			cmd = next
			changed = true
		}
		tokens := strings.Fields(cmd)
		stripped := 0
		for stripped < len(tokens)-1 {
			tok := tokens[stripped]
			if tok == "nohup" || tok == "env" || isEnvAssignmentToken(tok) {
				stripped++
				continue
			}
			break
		}
		if stripped > 0 {
			cmd = strings.Join(tokens[stripped:], " ")
			tokens = tokens[stripped:]
			changed = true
		}
		if len(tokens) >= 3 && (tokens[0] == "sh" || tokens[0] == "bash") && (tokens[1] == "-c" || tokens[1] == "-lc") {
			inner := strings.TrimSpace(strings.Trim(strings.Join(tokens[2:], " "), "'\""))
			if inner != "" {
				cmd = inner
				changed = true
			}
		}
		if !changed {
			break
		}
	}

	tokens := strings.Fields(cmd)
	var parts []string
	totalLen := 0
	skipNext := false
	for i, tok := range tokens {
		if skipNext {
			skipNext = false
			continue
		}
		if tok == "&&" || tok == "||" || tok == "|" || tok == ";" || tok == "&" {
			if len(parts) > 0 {
				break
			}
			continue
		}
		if isRedirectToken(tok) {
			if isStandaloneRedirectOperator(tok) {
				skipNext = true
			}
			continue
		}
		cleanedTok := strings.Trim(tok, "'\"")
		if i == 0 && strings.Contains(cleanedTok, "/") {
			if base := filepath.Base(cleanedTok); base != "" && base != "." && base != "/" {
				cleanedTok = base
			}
		}
		seg := sanitizeSlugSegment(cleanedTok)
		if seg == "" {
			continue
		}
		sep := 0
		if len(parts) > 0 {
			sep = 1
		}
		rem := maxTaskSlugLen - totalLen - sep
		if rem <= 0 {
			break
		}
		if len(seg) > rem {
			if strings.Contains(cleanedTok, "/") {
				if baseSeg := sanitizeSlugSegment(filepath.Base(cleanedTok)); baseSeg != "" && len(baseSeg) <= rem {
					seg = baseSeg
				}
			}
		}
		if len(seg) > rem {
			if len(parts) == 0 {
				seg = shrinkSlug(seg, rem)
				if seg != "" {
					parts = append(parts, seg)
				}
			} else if rem >= 6 {
				seg = shrinkSlug(seg, rem)
				if seg != "" {
					parts = append(parts, seg)
				}
			}
			break
		}
		parts = append(parts, seg)
		totalLen += sep + len(seg)
	}
	slug := strings.Join(parts, "-")
	if slug == "" {
		if seq > 0 {
			return fmt.Sprintf("task_%d", seq)
		}
		return "task"
	}
	return slug
}

func (a *Agent) uniqueTaskIDLocked(base string) string {
	if _, exists := a.Tasks[base]; !exists {
		return base
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s-%d", base, suffix)
		if _, exists := a.Tasks[candidate]; !exists {
			return candidate
		}
	}
}

func parseTaskSeqAlias(id string) (int, bool) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return 0, false
	}
	if rest, ok := strings.CutPrefix(strings.ToLower(trimmed), "task_"); ok {
		trimmed = rest
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func (a *Agent) findTaskLocked(id string) (string, *Task) {
	if task, exists := a.Tasks[id]; exists {
		return id, task
	}
	trimmed := strings.TrimSpace(id)
	if trimmed != id {
		if task, exists := a.Tasks[trimmed]; exists {
			return trimmed, task
		}
	}
	for key, task := range a.Tasks {
		if strings.EqualFold(key, trimmed) {
			return key, task
		}
	}
	if seq, ok := parseTaskSeqAlias(trimmed); ok {
		for key, task := range a.Tasks {
			if task.Seq == seq {
				return key, task
			}
		}
	}
	return id, nil
}

func (a *Agent) lookupTask(id string) (string, *Task, error) {
	a.TasksMu.Lock()
	resolvedID, task := a.findTaskLocked(id)
	a.TasksMu.Unlock()
	if task == nil {
		return resolvedID, nil, errors.New(RuntimeMessagef("task_not_found", "task %s not found", resolvedID))
	}
	return resolvedID, task, nil
}

func killTaskProcessLocked(task *Task) {
	task.Status = "killed"
	task.EndTime = time.Now()
	if task.Pgid > 0 {
		_ = process.KillPgid(task.Pgid)
	}
	if task.Cmd != nil {
		_ = process.KillProcessGroup(task.Cmd)
	}
}

func (a *Agent) SpawnTask(command string, w io.Writer) (string, error) {
	return a.SpawnTaskContext(a.Context(), command, w)
}

// SpawnTaskContext uses caller cancellation up to process acceptance. Accepted
// background work keeps the agent lifetime rather than the completed turn's.
func (a *Agent) SpawnTaskContext(ctx context.Context, command string, w io.Writer) (string, error) {
	return a.SpawnTaskWithOptions(ctx, command, w, domaintool.BackgroundTaskOptions{})
}

// SpawnTaskWithOptions preserves shell source while setting the process directory
// and environment. It shares the same acceptance and teardown rules as SpawnTask.
func (a *Agent) SpawnTaskWithOptions(ctx context.Context, command string, w io.Writer, options domaintool.BackgroundTaskOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(command) == "" {
		return "", fmt.Errorf("background command is empty")
	}
	if !a.IsShellExecutionAllowed() {
		return "", fmt.Errorf("background shell execution requires a trusted workspace")
	}
	if a.Lifetime != nil && a.Lifetime.Err() != nil {
		return "", fmt.Errorf("agent already disposed: %w", a.Lifetime.Err())
	}
	a.stateMu.Lock()
	sessionID, generation := a.activeSessionID, a.sessionGeneration
	a.stateMu.Unlock()
	maxTasks := a.GetLimits().MaxTrackedTasks
	shellCommand := command
	environment := a.GetExecutionEnv()
	workspace := environment["LOOP_WORKSPACE"]
	directory := workspace
	if options.Directory != "" {
		var err error
		directory, err = a.SafePath(options.Directory)
		if err != nil {
			return "", fmt.Errorf("invalid background working directory: %w", err)
		}
		if info, err := os.Stat(directory); err != nil || !info.IsDir() {
			return "", fmt.Errorf("background working directory is unavailable: %s", directory)
		}
	}
	var unsetSet map[string]bool
	if len(options.UnsetEnvironment) > 0 {
		unsetSet = make(map[string]bool, len(options.UnsetEnvironment))
		for _, key := range options.UnsetEnvironment {
			if key != "" {
				unsetSet[key] = true
				delete(environment, key)
			}
		}
	}
	maps.Copy(environment, options.Environment)
	if a.IsShellScanDefaultsEnabled() {
		shellCommand = bashtool.WithScanDefaults(command, workspace)
	}
	cmd := bashtool.NewCommand(shellCommand)
	cmd.Dir = directory
	cmd.WaitDelay = 2 * time.Second
	if len(unsetSet) > 0 {
		filtered := cmd.Env[:0]
		for _, item := range cmd.Env {
			if k, _, ok := strings.Cut(item, "="); ok && unsetSet[k] {
				continue
			}
			filtered = append(filtered, item)
		}
		cmd.Env = filtered
	}
	for key, value := range environment {
		cmd.Env = append(cmd.Env, key+"="+value)
	}

	a.TasksMu.Lock()
	if err := a.checkTaskContext(ctx, sessionID, generation); err != nil {
		a.TasksMu.Unlock()
		return "", err
	}
	if a.Tasks == nil {
		a.Tasks = make(map[string]*Task)
	}
	if len(a.Tasks) >= maxTasks {
		a.pruneFinishedTasksLocked(maxTasks - 1)
	}
	if a.NextTaskID <= 0 {
		a.NextTaskID = 1
	}
	seq := a.NextTaskID
	a.NextTaskID++
	id := a.uniqueTaskIDLocked(taskSlugFromCommand(command, seq))

	task := &Task{
		ID:             id,
		Seq:            seq,
		Command:        command,
		Status:         "running",
		Stdout:         new(bytes.Buffer),
		Stderr:         new(bytes.Buffer),
		StartTime:      time.Now(),
		LastOutputTime: time.Now(),
	}
	a.Tasks[id] = task
	a.pruneFinishedTasksLocked(maxTasks)
	if len(a.Tasks) > maxTasks {
		delete(a.Tasks, id)
		a.TasksMu.Unlock()
		return "", fmt.Errorf("maximum number of tracked tasks (%d) reached; remove or finish a task before spawning another", maxTasks)
	}
	task.mu.Lock()
	a.TasksMu.Unlock()

	task.Cmd = cmd
	task.Directory = cmd.Dir
	stdout := &taskWriter{task: task, agent: a, w: w, isStderr: false}
	stderr := &taskWriter{task: task, agent: a, w: w, isStderr: true}

	if err := a.checkTaskContext(ctx, sessionID, generation); err != nil {
		task.Status, task.Err, task.EndTime = "failed", err, time.Now()
		task.mu.Unlock()
		a.TasksMu.Lock()
		if a.Tasks[id] == task {
			delete(a.Tasks, id)
		}
		a.TasksMu.Unlock()
		return "", err
	}
	wait, err := process.StartCapture(cmd, stdout, stderr)
	if err != nil {
		task.Status = "failed"
		task.EndTime = time.Now()
		task.Err = err
		task.mu.Unlock()
		return id, fmt.Errorf("start background task %s: %w", id, err)
	}
	if cmd.Process != nil {
		task.Pgid = cmd.Process.Pid
	}
	task.mu.Unlock()
	a.syncTasksUI()

	// Background subprocesses must not survive agent lifetime cancellation.
	stopWatcher := make(chan struct{})
	var lifetimeDone <-chan struct{}
	if a.Lifetime != nil {
		lifetimeDone = a.Lifetime.Done()
	}
	go func() {
		select {
		case <-lifetimeDone:
			task.mu.Lock()
			if task.Status == "running" {
				killTaskProcessLocked(task)
			}
			task.mu.Unlock()
		case <-stopWatcher:
		}
	}()
	go func() {
		waitErr := wait()
		close(stopWatcher)
		task.mu.Lock()
		task.EndTime = time.Now()
		if cmd.ProcessState != nil {
			code := cmd.ProcessState.ExitCode()
			if code >= 0 {
				task.ExitCode = &code
			}
		}
		if task.Status == "running" {
			if waitErr != nil {
				task.Status = "failed"
				task.Err = waitErr
			} else {
				task.Status = "completed"
			}
		}
		finalStatus := task.Status
		task.mu.Unlock()

		a.TasksMu.Lock()
		tracked := a.Tasks[task.ID] == task
		wasStreaming := tracked && a.StreamingTask == task.ID
		if wasStreaming {
			a.StreamingTask = ""
		}
		drain := false
		if wasStreaming {
			drain = a.queueTaskOutputLocked(w, fmt.Appendf(nil, "\n[task %s finished with status: %s]\n", task.ID, finalStatus))
		}
		a.broadcastTaskChangeLocked()
		a.TasksMu.Unlock()
		if drain {
			go a.drainTaskOutput()
		}

		if tracked && a.checkTaskContext(context.Background(), sessionID, generation) == nil {
			a.recordTaskCompletionNotice(task.ID, finalStatus, task.Command)
			select {
			case a.SystemEvents <- fmt.Sprintf("Background task %s finished: %s", task.ID, finalStatus):
			default:
			}
		}
		a.syncTasksUI()
	}()

	return id, nil
}

func (a *Agent) checkTaskContext(ctx context.Context, sessionID string, generation uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.Lifetime != nil {
		if err := a.Lifetime.Err(); err != nil {
			return fmt.Errorf("agent already disposed: %w", err)
		}
	}
	a.stateMu.Lock()
	currentID, currentGeneration := a.activeSessionID, a.sessionGeneration
	a.stateMu.Unlock()
	if currentID != sessionID || currentGeneration != generation {
		return fmt.Errorf("active session changed before background task started")
	}
	return nil
}

func (a *Agent) syncTasksUI() {
	if a == nil || a.UI == nil {
		return
	}
	if updater, ok := a.UI.(interface{ UpdateTasksStatus(activeCount int) }); ok {
		updater.UpdateTasksStatus(a.CountActiveTasks())
	}
}

func (a *Agent) KillTask(id string) error {
	resolvedID, task, err := a.lookupTask(id)
	if err != nil {
		return err
	}

	task.mu.Lock()
	if task.Status != "running" {
		status := task.Status
		task.mu.Unlock()
		return fmt.Errorf("task %s is not running (status: %s)", resolvedID, status)
	}
	killTaskProcessLocked(task)
	task.mu.Unlock()

	a.TasksMu.Lock()
	a.broadcastTaskChangeLocked()
	a.TasksMu.Unlock()
	a.syncTasksUI()
	return nil
}

func (a *Agent) RemoveTask(id string) error {
	a.TasksMu.Lock()
	resolvedID, task := a.findTaskLocked(id)
	if task == nil {
		a.TasksMu.Unlock()
		return errors.New(RuntimeMessagef("task_not_found", "task %s not found", resolvedID))
	}

	task.mu.Lock()
	if task.Status == "running" {
		killTaskProcessLocked(task)
	}
	task.mu.Unlock()

	delete(a.Tasks, resolvedID)
	if a.StreamingTask == resolvedID {
		a.StreamingTask = ""
	}
	a.broadcastTaskChangeLocked()
	a.TasksMu.Unlock()
	a.syncTasksUI()
	return nil
}

func (a *Agent) ResolveTaskID(id string) string {
	a.TasksMu.Lock()
	defer a.TasksMu.Unlock()
	resolvedID, _ := a.findTaskLocked(id)
	return resolvedID
}

func (a *Agent) GetTaskStatus(id string) (string, string, error) {
	return a.taskStatus(id, taskStatusTailBytes)
}

// GetFullTaskStatus returns all output still retained by the task buffers.
func (a *Agent) GetFullTaskStatus(id string) (string, string, error) {
	return a.taskStatus(id, 0)
}

func (a *Agent) taskStatus(id string, maxBytes int) (string, string, error) {
	_, task, err := a.lookupTask(id)
	if err != nil {
		return "", "", err
	}

	task.mu.Lock()
	defer task.mu.Unlock()

	var sb bytes.Buffer
	writeTail := func(b []byte) {
		tail, start := taskOutputTail(b, maxBytes)
		if start > 0 {
			fmt.Fprintf(&sb, "...(truncated %d bytes)...\n", start)
		}
		sb.Write(tail)
	}
	writeTail(task.Stdout.Bytes())
	if task.Stdout.Len() > 0 && task.Stderr.Len() > 0 && !bytes.HasSuffix(task.Stdout.Bytes(), []byte{'\n'}) {
		sb.WriteByte('\n')
	}
	writeTail(task.Stderr.Bytes())
	if task.Err != nil {
		if sb.Len() > 0 && !bytes.HasSuffix(sb.Bytes(), []byte{'\n'}) {
			sb.WriteByte('\n')
		}
		fmt.Fprintf(&sb, "[task error: %s]", taskDiagnostic(task.Err))
	}

	output := sb.String()
	if output == "" {
		output = "(no output)"
	}
	return task.Status, output, nil
}

func (a *Agent) GetTaskCommand(id string) string {
	_, task, err := a.lookupTask(id)
	if err != nil {
		return ""
	}
	task.mu.Lock()
	defer task.mu.Unlock()
	return task.Command
}

// GetTaskEvidence returns observed process state, never guesses from status text.
func (a *Agent) GetTaskEvidence(id string) *evidence.Record {
	_, task, err := a.lookupTask(id)
	if err != nil {
		return nil
	}
	task.mu.Lock()
	defer task.mu.Unlock()
	return task.evidenceLocked()
}

func (a *Agent) ListTasks() []TaskInfo {
	a.TasksMu.Lock()
	defer a.TasksMu.Unlock()

	list := make([]TaskInfo, 0, len(a.Tasks))
	for _, t := range a.Tasks {
		t.mu.Lock()
		end := t.EndTime
		if end.IsZero() {
			end = time.Now()
		}
		list = append(list, TaskInfo{
			ID:       t.ID,
			Seq:      t.Seq,
			Command:  t.Command,
			Status:   t.Status,
			Duration: end.Sub(t.StartTime),
			BytesOut: t.Stdout.Len() + t.Stderr.Len(),
		})
		t.mu.Unlock()
	}

	sort.Slice(list, func(i, j int) bool {
		if list[i].Seq != list[j].Seq && list[i].Seq > 0 && list[j].Seq > 0 {
			return list[i].Seq < list[j].Seq
		}
		return compareTaskID(list[i].ID, list[j].ID)
	})
	return list
}

// ListTaskIDs returns all tracked background task IDs in creation order.
func (a *Agent) ListTaskIDs() []string {
	if a == nil {
		return nil
	}
	type taskEntry struct {
		id  string
		seq int
	}
	a.TasksMu.Lock()
	entries := make([]taskEntry, 0, len(a.Tasks))
	for id, t := range a.Tasks {
		entries = append(entries, taskEntry{id: id, seq: t.Seq})
	}
	a.TasksMu.Unlock()
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].seq != entries[j].seq && entries[i].seq > 0 && entries[j].seq > 0 {
			return entries[i].seq < entries[j].seq
		}
		return compareTaskID(entries[i].id, entries[j].id)
	})
	ids := make([]string, len(entries))
	for i, e := range entries {
		ids[i] = e.id
	}
	return ids
}

// WaitForTasks blocks until targeted background tasks satisfy the wait condition,
// the timeout expires, or ctx is cancelled. When waitAll is false it wakes as
// soon as any target task finishes or emits new output; when waitAll is true it
// waits until none of the targeted tasks remain running.
func (a *Agent) WaitForTasks(ctx context.Context, ids []string, waitAll bool, timeout time.Duration) error {
	if a == nil || timeout <= 0 || len(ids) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	const maxTaskWait = 60 * time.Second
	if timeout > maxTaskWait {
		timeout = maxTaskWait
	}

	type taskProgress struct {
		status string
		bytes  int64
		exists bool
	}
	snapshot := func() (map[string]taskProgress, <-chan struct{}) {
		a.TasksMu.Lock()
		defer a.TasksMu.Unlock()
		state := make(map[string]taskProgress, len(ids))
		for _, raw := range ids {
			_, t := a.findTaskLocked(raw)
			if t == nil {
				state[raw] = taskProgress{}
				continue
			}
			t.mu.Lock()
			state[raw] = taskProgress{
				status: t.Status,
				bytes:  t.stdoutBytes + t.stderrBytes,
				exists: true,
			}
			t.mu.Unlock()
		}
		return state, a.taskChangeChanLocked()
	}

	initial, ch := snapshot()
	satisfied := func(cur map[string]taskProgress) bool {
		if waitAll {
			for _, id := range ids {
				if p := cur[id]; p.exists && p.status == "running" {
					return false
				}
			}
			return true
		}
		for _, id := range ids {
			p := cur[id]
			if !p.exists || p.status != "running" {
				return true
			}
			if p.bytes > initial[id].bytes {
				return true
			}
		}
		return false
	}
	if satisfied(initial) {
		return nil
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		case <-ch:
			cur, nextCh := snapshot()
			ch = nextCh
			if satisfied(cur) {
				return nil
			}
		}
	}
}

func parseTaskNumericID(id string) (int, bool) {
	rest, ok := strings.CutPrefix(id, "task_")
	if !ok || rest == "" {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func compareTaskID(a, b string) bool {
	na, oka := parseTaskNumericID(a)
	nb, okb := parseTaskNumericID(b)
	if oka != okb {
		return oka
	}
	if oka && okb && na != nb {
		return na < nb
	}
	return a < b
}

func (a *Agent) ToggleStreaming(id string, w io.Writer) {
	a.TasksMu.Lock()
	resolvedID, task := a.findTaskLocked(id)
	var notice string
	var outBytes, errBytes []byte
	switch {
	case a.StreamingTask == resolvedID && resolvedID != "":
		a.StreamingTask = ""
		notice = fmt.Sprintf("\n[stopped streaming output of %s]\n", resolvedID)
	case task == nil:
		notice = fmt.Sprintf("\nError: %s\n", RuntimeMessagef("task_not_found", "task %s not found", resolvedID))
	default:
		task.mu.Lock()
		if task.Status == "running" {
			a.StreamingTask = resolvedID
			notice = fmt.Sprintf("\n[streaming output of %s...]\n", resolvedID)
		} else {
			notice = fmt.Sprintf("\n[recorded output of %s]\n", resolvedID)
		}
		outBytes = append([]byte(nil), task.Stdout.Bytes()...)
		errBytes = append([]byte(nil), task.Stderr.Bytes()...)
		task.mu.Unlock()
	}
	var frame bytes.Buffer
	frame.WriteString(notice)
	if len(outBytes) > 0 {
		_, _ = output.NewSafeShellOutputWriter(&frame).Write(outBytes)
	}
	if len(errBytes) > 0 {
		_, _ = output.NewSafeShellOutputWriter(&frame).Write(errBytes)
	}
	drain := a.queueTaskOutputLocked(w, append([]byte(nil), frame.Bytes()...))
	a.TasksMu.Unlock()
	if drain {
		go a.drainTaskOutput()
	}

}

func (a *Agent) GetLastRunningTaskId() string {
	a.TasksMu.Lock()
	defer a.TasksMu.Unlock()

	var lastRunningId string
	var lastTime time.Time
	for _, t := range a.Tasks {
		t.mu.Lock()
		isRunning := t.Status == "running"
		startTime := t.StartTime
		t.mu.Unlock()

		if isRunning && (lastRunningId == "" || startTime.After(lastTime)) {
			lastRunningId = t.ID
			lastTime = startTime
		}
	}
	return lastRunningId
}

func (a *Agent) CountActiveTasks() int {
	if a == nil {
		return 0
	}
	a.TasksMu.Lock()
	defer a.TasksMu.Unlock()
	count := 0
	for _, t := range a.Tasks {
		t.mu.Lock()
		if t.Status == "running" {
			count++
		}
		t.mu.Unlock()
	}
	return count
}

func (a *Agent) KillAllTasks() int {
	if a == nil {
		return 0
	}
	a.TasksMu.Lock()
	killed := a.killAllTasksLocked()
	if killed > 0 {
		a.broadcastTaskChangeLocked()
	}
	a.TasksMu.Unlock()
	if killed > 0 {
		a.syncTasksUI()
	}
	return killed
}

// The registry lock prevents tasks from being added while they are stopped.
func (a *Agent) killAllTasksLocked() int {
	killed := 0
	for _, t := range a.Tasks {
		t.mu.Lock()
		if t.Status == "running" {
			killTaskProcessLocked(t)
			killed++
		}
		t.mu.Unlock()
	}
	return killed
}

// ClearTasks stops running processes and returns the number of removed tasks.
func (a *Agent) ClearTasks() int {
	if a == nil {
		return 0
	}
	a.TasksMu.Lock()
	count := len(a.Tasks)
	a.killAllTasksLocked()
	a.stateMu.Lock()
	a.sessionGeneration++
	a.stateMu.Unlock()
	a.Tasks = make(map[string]*Task)
	a.StreamingTask = ""
	clear(a.taskOutput.queue)
	a.taskOutput.queue = nil
	a.taskOutput.bytes = 0
	a.taskOutput.dropped = false
	a.taskOutput.generation++
	a.broadcastTaskChangeLocked()
	a.TasksMu.Unlock()
	a.syncTasksUI()
	return count
}

func (a *Agent) pruneFinishedTasksLocked(maxTasks int) {
	if a == nil || len(a.Tasks) <= maxTasks {
		return
	}

	// Wait can update EndTime after a task has been killed. Sort snapshots,
	// rather than reading mutable task fields outside their lock.
	type finishedTask struct {
		id  string
		end time.Time
	}
	terminal := make([]finishedTask, 0, len(a.Tasks))
	for _, t := range a.Tasks {
		t.mu.Lock()
		switch t.Status {
		case "completed", "failed", "killed":
			terminal = append(terminal, finishedTask{id: t.ID, end: t.EndTime})
		}
		t.mu.Unlock()
	}
	sort.Slice(terminal, func(i, j int) bool { return terminal[i].end.Before(terminal[j].end) })

	for _, t := range terminal {
		if len(a.Tasks) <= maxTasks {
			return
		}
		delete(a.Tasks, t.id)
		if a.StreamingTask == t.id {
			a.StreamingTask = ""
		}
	}
}

// GetTaskOutputVersion distinguishes unchanged output from identical new data
// in a full rolling buffer. The process writer updates LastOutputTime per write.
func (a *Agent) GetTaskOutputVersion(id string) int64 {
	a.TasksMu.Lock()
	_, t := a.findTaskLocked(id)
	a.TasksMu.Unlock()
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.LastOutputTime.IsZero() {
		return 0
	}
	return t.LastOutputTime.UnixNano()
}
