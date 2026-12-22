package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
)

func TestStreamWatchdogTimesOutOnMidStreamKeepalives(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"subagent\",\"arguments\":\"{\\\"name\\\":\\\"Polisher\\\",\\\"task\\\":\\\"x\"}}]}}]}\n\n")
		flusher.Flush()
		ticker := time.NewTicker(40 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				_, _ = fmt.Fprint(w, ": keepalive\n\n")
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.Endpoint = srv.URL
	cfg.Timeout = 1
	p := &OpenAICompatibleProvider{Config: cfg, HTTPClient: srv.Client(), ThinkingSupportChecked: true}

	chunks := make(chan StreamChunk, 16)
	start := time.Now()
	_, err := p.StreamChatCompletions(context.Background(), []db.Message{{Role: "user", Content: "hi"}}, nil, chunks)
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("expected watchdog timeout near 1s, took %s", elapsed)
	}
}

func TestStreamWatchdogSwitchesToInitialTimeoutAfterDelta(t *testing.T) {
	ctx, _, markActive, markStreaming, timedOut, stop := startStreamWatchdogWithActiveIdle(context.Background(), 120*time.Millisecond, 2*time.Second)
	defer stop()

	markActive()
	time.Sleep(150 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatalf("pre-delta wait should use activeIdleTimeout, cancelled early: %v", ctx.Err())
	}

	start := time.Now()
	markStreaming()
	<-ctx.Done()
	elapsed := time.Since(start)
	if !timedOut.Load() {
		t.Fatal("expected watchdog timedOut=true")
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("post-delta stall should use initialTimeout (120ms), took %s", elapsed)
	}
}

func TestStreamWatchdogAllowsSlowContinuousDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"subagent\",\"arguments\":\"{\\\"name\\\":\\\"Polisher\\\",\\\"task\\\":\"}}]}}]}\n\n")
		flusher.Flush()
		parts := []string{`\"x`, ` check`, ` icons\"` + "}", ""}
		for i, part := range parts {
			time.Sleep(350 * time.Millisecond)
			if i == len(parts)-1 {
				_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			} else {
				_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"%s\"}}]}}]}\n\n", part)
			}
			flusher.Flush()
		}
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.Endpoint = srv.URL
	cfg.Timeout = 1
	p := &OpenAICompatibleProvider{Config: cfg, HTTPClient: srv.Client(), ThinkingSupportChecked: true}

	chunks := make(chan StreamChunk, 16)
	start := time.Now()
	msg, err := p.StreamChatCompletions(context.Background(), []db.Message{{Role: "user", Content: "hi"}}, nil, chunks)
	if err != nil {
		t.Fatalf("expected continuous deltas to succeed, got %v", err)
	}
	if time.Since(start) <= time.Second {
		t.Fatalf("expected test duration > 1s to exercise watchdog resets, took %s", time.Since(start))
	}
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Function.Name != "subagent" {
		t.Fatalf("unexpected tool calls: %+v", msg.ToolCalls)
	}
}
