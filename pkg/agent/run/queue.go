package run

import (
	"context"
	"net/url"
	"strings"
	"sync"
)

// InferenceQueue bounds concurrent generations on one endpoint. A slot is held
// only for inference, never while executing tools or waiting for a child.
// Waiting callers can be cancelled without submitting a request to the server.
type InferenceQueue struct {
	slot     chan struct{}
	endpoint string
	limit    int
	shared   bool
}

func NewInferenceQueue() *InferenceQueue { return NewInferenceQueueWithLimit(1) }

func NewInferenceQueueWithLimit(limit int) *InferenceQueue {
	if limit <= 0 {
		limit = 1
	}
	return &InferenceQueue{slot: make(chan struct{}, limit), limit: limit}
}

func (q *InferenceQueue) Acquire(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if q.shared {
		return acquireEndpoint(ctx, q.endpoint, max(1, q.limit))
	}
	select {
	case q.slot <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-q.slot
			return nil, err
		}
		var once sync.Once
		return func() { once.Do(func() { <-q.slot }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

var endpointQueues = struct {
	sync.Mutex
	queues map[string]*endpointQueue
}{queues: make(map[string]*endpointQueue)}

type endpointQueue struct {
	inFlight  int
	exclusive bool
	users     int
	notify    chan struct{}
}

func normalizeEndpointKey(endpoint string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return trimmed
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.RawQuery = ""
	u.Fragment = ""
	path := strings.TrimRight(u.Path, "/")
	for _, suffix := range []string{"/chat/completions", "/responses", "/messages", "/v1beta", "/v1"} {
		if strings.HasSuffix(strings.ToLower(path), suffix) {
			path = strings.TrimRight(path[:len(path)-len(suffix)], "/")
		}
	}
	u.Path = path
	return strings.TrimRight(u.String(), "/")
}

// SharedInferenceQueue shares local capacity across sessions as well as agents.
// It schedules one endpoint; it does not route or load-balance requests.
func SharedInferenceQueue(endpoint string) *InferenceQueue {
	return SharedInferenceQueueWithLimit(endpoint, 1)
}

// SharedInferenceQueueWithLimit bounds concurrent generations for endpoint to limit.
func SharedInferenceQueueWithLimit(endpoint string, limit int) *InferenceQueue {
	key := normalizeEndpointKey(endpoint)
	if limit <= 0 {
		limit = 1
	}
	return &InferenceQueue{endpoint: key, limit: limit, shared: true}
}

// acquireEndpoint enforces one shared queue per normalized endpoint so a
// limit=1 caller (parallel_inference=false) can never overlap with any other
// caller on the same endpoint, even if another caller requests a higher limit.
func acquireEndpoint(ctx context.Context, key string, limit int) (func(), error) {
	wantsExclusive := limit <= 1
	endpointQueues.Lock()
	entry := endpointQueues.queues[key]
	if entry == nil {
		entry = &endpointQueue{}
		endpointQueues.queues[key] = entry
	}
	entry.users++
	for {
		canEnter := false
		if wantsExclusive {
			canEnter = entry.inFlight == 0
		} else {
			canEnter = !entry.exclusive && entry.inFlight < limit
		}
		if canEnter {
			entry.inFlight++
			if wantsExclusive {
				entry.exclusive = true
			}
			break
		}
		if entry.notify == nil {
			entry.notify = make(chan struct{})
		}
		wait := entry.notify
		endpointQueues.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			endpointQueues.Lock()
			entry.users--
			if entry.users == 0 && entry.inFlight == 0 {
				delete(endpointQueues.queues, key)
			}
			endpointQueues.Unlock()
			return nil, ctx.Err()
		}
		endpointQueues.Lock()
	}
	endpointQueues.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			endpointQueues.Lock()
			entry.inFlight--
			if wantsExclusive {
				entry.exclusive = false
			}
			entry.users--
			if entry.notify != nil {
				close(entry.notify)
				entry.notify = nil
			}
			if entry.users == 0 && entry.inFlight == 0 {
				delete(endpointQueues.queues, key)
			}
			endpointQueues.Unlock()
		})
	}, nil
}
