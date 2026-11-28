// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package cluster

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tomsobpl/badili/api/gelfapi/v1"
	"github.com/tomsobpl/badili/internal/grpcapi"
	"google.golang.org/grpc"
)

const (
	senderBufferSize = 1000
	routerTick       = 10 * time.Second
	senderIdleAfter  = time.Minute
)

// OwnerFunc returns the address of the processor that owns a message.
type OwnerFunc func(messageID string) (addr string, err error)

// ChunkRouter sends each GELF chunk to the processor that owns its message,
// keeping one batched, reconnecting stream per processor. It is safe for
// concurrent use by all listener workers.
type ChunkRouter struct {
	owner OwnerFunc
	// blocking makes Submit wait for queue space (back-pressure) instead of dropping.
	// Only safe with a single destination: with several, one dead processor would
	// fill its queue and stall chunks bound for healthy ones.
	blocking bool

	mu      sync.Mutex
	senders map[string]*sender
	closed  bool

	noOwner   atomic.Uint64
	queueFull atomic.Uint64
}

type sender struct {
	conn     *grpc.ClientConn
	worker   *grpcapi.ChunkWorkerImplementation
	cancel   context.CancelFunc
	done     chan struct{}
	lastUsed atomic.Int64
}

func NewChunkRouter(owner OwnerFunc, blocking bool) *ChunkRouter {
	return &ChunkRouter{owner: owner, blocking: blocking, senders: map[string]*sender{}}
}

// Submit routes one chunk. Chunks that cannot be routed are dropped and counted.
func (r *ChunkRouter) Submit(c *gelfapi.Chunk) {
	addr, err := r.owner(c.MessageId)
	if err != nil {
		r.noOwner.Add(1)
		return
	}

	s := r.senderFor(addr)
	if s == nil {
		r.noOwner.Add(1) // router closed
		return
	}

	s.lastUsed.Store(time.Now().UnixNano())

	if r.blocking {
		s.worker.Submit(c)
		return
	}

	if !s.worker.TrySubmit(c) {
		r.queueFull.Add(1)
	}
}

func (r *ChunkRouter) senderFor(addr string) *sender {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return nil
	}

	if s, ok := r.senders[addr]; ok {
		return s
	}

	conn, err := grpcapi.NewClientConn(addr)
	if err != nil {
		slog.Error("chunk router: cannot create client", "addr", addr, "err", err)
		return nil
	}

	// the stream outlives Close's stop signal until the final flush is done
	ctx, cancel := context.WithCancel(context.Background())
	s := &sender{
		conn:   conn,
		worker: grpcapi.NewChunkWorker(conn, senderBufferSize, len(r.senders)),
		cancel: cancel,
		done:   make(chan struct{}),
	}
	s.lastUsed.Store(time.Now().UnixNano())

	go func() {
		defer close(s.done)
		s.worker.Start(ctx)
	}()

	r.senders[addr] = s
	slog.Info("chunk router: new processor", "addr", addr)

	return s
}

// Run reports drops and closes senders to processors that are no longer used,
// until ctx is cancelled.
func (r *ChunkRouter) Run(ctx context.Context) {
	ticker := time.NewTicker(routerTick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.report()
			r.reapIdle()
		}
	}
}

func (r *ChunkRouter) report() {
	noOwner, full := r.noOwner.Swap(0), r.queueFull.Swap(0)
	if noOwner == 0 && full == 0 {
		return
	}

	slog.Warn("chunk router: dropped chunks", "no_processor_available", noOwner, "processor_queue_full", full)
}

// reapIdle stops senders that were not used for a while, e.g. for processors that left the ring.
func (r *ChunkRouter) reapIdle() {
	cutoff := time.Now().Add(-senderIdleAfter).UnixNano()

	r.mu.Lock()
	var idle []*sender
	for addr, s := range r.senders {
		if s.lastUsed.Load() < cutoff {
			idle = append(idle, s)
			delete(r.senders, addr)
			slog.Info("chunk router: closing idle processor connection", "addr", addr)
		}
	}
	r.mu.Unlock()

	for _, s := range idle {
		s.close()
	}
}

// Close flushes and closes every sender. Call it after all producers stopped.
func (r *ChunkRouter) Close() {
	r.mu.Lock()
	r.closed = true
	all := make([]*sender, 0, len(r.senders))
	for _, s := range r.senders {
		all = append(all, s)
	}
	r.senders = map[string]*sender{}
	r.mu.Unlock()

	var wg sync.WaitGroup
	for _, s := range all {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.close()
		}()
	}
	wg.Wait()

	r.report()
}

func (s *sender) close() {
	s.cancel() // the worker flushes on a bounded final attempt, then returns
	<-s.done
	_ = s.conn.Close()
}
