// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package cluster

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/tomsobpl/badili/api/gelfapi/v1"
	"github.com/tomsobpl/badili/internal/grpcapi"
	"google.golang.org/grpc"
)

// chunkSink is a fake processor that records the chunks it receives.
type chunkSink struct {
	addr string
	srv  *grpc.Server

	mu  sync.Mutex
	got []string
}

func startChunkSink(t *testing.T) *chunkSink {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	s := &chunkSink{addr: lis.Addr().String(), srv: grpc.NewServer()}
	gelfapi.RegisterChunkServiceServer(s.srv, &grpcapi.ChunkServerImplementation{
		Sink: func(_ context.Context, c *gelfapi.Chunk) error {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.got = append(s.got, c.MessageId)
			return nil
		},
	})
	go s.srv.Serve(lis)
	t.Cleanup(s.srv.Stop)

	return s
}

func (s *chunkSink) ids() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.got...)
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRouterDeliversChunksToTheirOwner(t *testing.T) {
	a, b := startChunkSink(t), startChunkSink(t)

	// even ids belong to a, odd ids to b
	owner := func(id string) (string, error) {
		var n int
		fmt.Sscanf(id, "m%d", &n)
		if n%2 == 0 {
			return a.addr, nil
		}
		return b.addr, nil
	}

	r := NewChunkRouter(owner, false)

	for i := 0; i < 20; i++ {
		r.Submit(&gelfapi.Chunk{MessageId: fmt.Sprintf("m%d", i)})
	}
	r.Close() // flushes both streams

	if got := len(a.ids()); got != 10 {
		t.Errorf("a received %d chunks, want 10", got)
	}
	if got := len(b.ids()); got != 10 {
		t.Errorf("b received %d chunks, want 10", got)
	}
	for _, id := range a.ids() {
		var n int
		fmt.Sscanf(id, "m%d", &n)
		if n%2 != 0 {
			t.Errorf("a received %s, which belongs to b", id)
		}
	}
}

func TestRouterCountsUnroutableChunks(t *testing.T) {
	r := NewChunkRouter(func(string) (string, error) { return "", ErrNoOwner }, false)

	r.Submit(&gelfapi.Chunk{MessageId: "x"})
	r.Submit(&gelfapi.Chunk{MessageId: "y"})

	if got := r.noOwner.Load(); got != 2 {
		t.Errorf("noOwner = %d, want 2", got)
	}

	r.Close()

	r.Submit(&gelfapi.Chunk{MessageId: "z"}) // closed router drops instead of panicking
}

func TestRouterDeadProcessorDoesNotBlockOthers(t *testing.T) {
	healthy := startChunkSink(t)

	// a port nobody listens on: its stream can never open
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := dead.Addr().String()
	dead.Close()

	owner := func(id string) (string, error) {
		if id == "dead" {
			return deadAddr, nil
		}
		return healthy.addr, nil
	}

	r := NewChunkRouter(owner, false)
	defer r.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		// far more than the sender queue holds: a blocking router would hang here forever
		for i := 0; i < senderBufferSize*3; i++ {
			r.Submit(&gelfapi.Chunk{MessageId: "dead"})
		}
		r.Submit(&gelfapi.Chunk{MessageId: "alive"})
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a dead processor blocked the router")
	}

	waitUntil(t, "healthy processor to receive its chunk", func() bool {
		return len(healthy.ids()) == 1
	})

	if r.queueFull.Load() == 0 {
		t.Error("expected drops to be counted for the dead processor")
	}
}

func TestRouterBlockingModeAppliesBackPressure(t *testing.T) {
	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	deadAddr := dead.Addr().String()
	dead.Close()

	r := NewChunkRouter(func(string) (string, error) { return deadAddr, nil }, true)

	submitted := make(chan struct{})
	go func() {
		for i := 0; i < senderBufferSize*2; i++ {
			r.Submit(&gelfapi.Chunk{MessageId: "x"})
		}
		close(submitted)
	}()

	select {
	case <-submitted:
		t.Fatal("blocking router must wait for queue space when the destination is down")
	case <-time.After(500 * time.Millisecond):
	}

	if r.queueFull.Load() != 0 {
		t.Error("blocking mode must not drop")
	}

	// shutting down releases the producers
	go r.Close()
	select {
	case <-submitted:
	case <-time.After(10 * time.Second):
		t.Fatal("producers stayed blocked after Close")
	}
}

func TestRouterReapsIdleSenders(t *testing.T) {
	sink := startChunkSink(t)
	r := NewChunkRouter(func(string) (string, error) { return sink.addr, nil }, false)
	defer r.Close()

	r.Submit(&gelfapi.Chunk{MessageId: "a"})
	waitUntil(t, "delivery", func() bool { return len(sink.ids()) == 1 })

	r.reapIdle() // recently used: stays
	r.mu.Lock()
	n := len(r.senders)
	for _, s := range r.senders {
		s.lastUsed.Store(time.Now().Add(-2 * senderIdleAfter).UnixNano())
	}
	r.mu.Unlock()
	if n != 1 {
		t.Fatalf("senders = %d, want 1 before going idle", n)
	}

	r.reapIdle()
	r.mu.Lock()
	n = len(r.senders)
	r.mu.Unlock()
	if n != 0 {
		t.Errorf("senders = %d after going idle, want 0", n)
	}

	// a new chunk simply recreates the sender
	r.Submit(&gelfapi.Chunk{MessageId: "b"})
	waitUntil(t, "delivery after reap", func() bool { return len(sink.ids()) == 2 })
}
