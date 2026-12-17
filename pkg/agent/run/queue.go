package run

import (
	"context"
	"strconv"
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
	queue *InferenceQueue
	users int
}

// SharedInferenceQueue shares local capacity across sessions as well as agents.
// It schedules one endpoint; it does not route or load-balance requests.
func SharedInferenceQueue(endpoint string) *InferenceQueue {
	return SharedInferenceQueueWithLimit(endpoint, 1)
}

// SharedInferenceQueueWithLimit bounds concurrent generations for endpoint to limit.
func SharedInferenceQueueWithLimit(endpoint string, limit int) *InferenceQueue {
	key := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if limit <= 0 {
		limit = 1
	}
	return &InferenceQueue{endpoint: key, limit: limit, shared: true}
}

func acquireEndpoint(ctx context.Context, key string, limit int) (func(), error) {
	mapKey := key
	if limit > 1 {
		mapKey = key + "#cap=" + strconv.Itoa(limit)
	}
	endpointQueues.Lock()
	entry := endpointQueues.queues[mapKey]
	if entry == nil {
		entry = &endpointQueue{queue: NewInferenceQueueWithLimit(limit)}
		endpointQueues.queues[mapKey] = entry
	}
	entry.users++
	endpointQueues.Unlock()
	detach := func() {
		endpointQueues.Lock()
		entry.users--
		if entry.users == 0 {
			delete(endpointQueues.queues, mapKey)
		}
		endpointQueues.Unlock()
	}
	release, err := entry.queue.Acquire(ctx)
	if err != nil {
		detach()
		return nil, err
	}
	var once sync.Once
	return func() { once.Do(func() { release(); detach() }) }, nil
}
