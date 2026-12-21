package interceptor

import (
	"context"
	"fmt"
	"io"
	"sync"
)

type ApprovalByteReader struct {
	mu      sync.RWMutex
	Context context.Context
	Input   <-chan byte
}

func (r *ApprovalByteReader) GetInputContext() context.Context {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.Context
}

func (r *ApprovalByteReader) setContext(ctx context.Context) {
	r.mu.Lock()
	r.Context = ctx
	r.mu.Unlock()
}

func (r *ApprovalByteReader) GetInputChan() <-chan byte { return r.Input }

func (r *ApprovalByteReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	ctx := r.GetInputContext()
	if ctx != nil && ctx.Err() != nil {
		return 0, ctx.Err()
	}

	var done <-chan struct{}
	if ctx != nil {
		done = ctx.Done()
	}
	var first byte
	var ok bool
	select {
	case <-done:
		return 0, ctx.Err()
	case first, ok = <-r.Input:
	}
	if !ok {
		return 0, io.EOF
	}
	p[0] = first
	n := 1
	for n < len(p) {
		select {
		case next, ok := <-r.Input:
			if !ok {
				return n, nil
			}
			p[n] = next
			n++
		default:
			return n, nil
		}
	}
	return n, nil
}

func (ki *KeyInterceptorReader) BeginApprovalInput() io.Reader {
	ki.approvalMu.Lock()
	defer ki.approvalMu.Unlock()
	if ki.approvalCancel != nil {
		ki.approvalCancel()
		ki.approvalCancel = nil
	}
	if ki.ApprovalChan == nil {
		ki.ApprovalChan = make(chan byte, 1000)
	}
	ki.DrainApprovalInput()
	if ki.ApprovalReader == nil {
		ki.ApprovalReader = &ApprovalByteReader{Input: ki.ApprovalChan, Context: ki.InputContext}
	}
	ctx := ki.InputContext
	if ctx == nil {
		ctx = context.Background()
	}
	if ki.Agent != nil && ki.ActiveTurn.Load() {
		root := ctx
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ki.Agent.Context())
		stop := context.AfterFunc(root, cancel)
		if root.Err() != nil {
			cancel()
		}
		ki.approvalCancel = func() { stop(); cancel() }
	}
	ki.ApprovalReader.setContext(ctx)
	return ki.ApprovalReader
}

func (ki *KeyInterceptorReader) EndApprovalInput() {
	ki.approvalMu.Lock()
	defer ki.approvalMu.Unlock()
	if ki.approvalCancel != nil {
		ki.approvalCancel()
		ki.approvalCancel = nil
	}
	ki.DrainApprovalInput()
}

func (ki *KeyInterceptorReader) DrainApprovalInput() {
	if ki.ApprovalChan == nil {
		return
	}
	for {
		select {
		case _, ok := <-ki.ApprovalChan:
			if !ok {
				return
			}
		default:
			return
		}
	}
}

func (ki *KeyInterceptorReader) PrintCancelMessage() {
	output := ki.W
	isPP := false
	if ki.Agent != nil {
		if wh, ok := ki.Agent.UI.(interface{ GetPPWriter() io.Writer }); ok {
			if w := wh.GetPPWriter(); w != nil {
				output = w
				isPP = true
			}
		} else if w := ki.Agent.CurrentWriter(); w != nil {
			output = w
		}
	}
	if output == nil {
		return
	}
	write := func() { fmt.Fprintln(output, "\n[operation cancelled by user]") }
	if !isPP && ki.OnLockTerminal != nil {
		ki.OnLockTerminal(write)
		return
	}
	write()
}
