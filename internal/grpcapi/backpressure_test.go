// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package grpcapi

// Back-pressure contract of Batcher, kept in one place so the feature can be
// revisited later:
//
//   - Submit blocks while the queue is full (destination down or slow) and never drops.
//   - TrySubmit never blocks and drops when the queue is full.
//   - Stopping the batcher releases blocked producers.
//   - Nothing accepted by Submit is lost once the destination recovers.

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/dskit/backoff"
)

const (
	bpBuffer    = 10
	bpBatchSize = 5
)

// gatedServer is a destination that can be taken down (open fails) or made slow
// (Send blocks until released).
type gatedServer struct {
	up       atomic.Bool
	sendGate chan struct{} // nil: Send never blocks; otherwise Send waits for a receive-ready close
	mu       sync.Mutex
	got      []int
}

func (g *gatedServer) open(ctx context.Context) (BatchStream[int], error) {
	if !g.up.Load() {
		return nil, errors.New("destination down")
	}
	return &gatedStream{g: g, ctx: ctx}, nil
}

func (g *gatedServer) delivered() []int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.got)
}

type gatedStream struct {
	g   *gatedServer
	ctx context.Context
}

func (s *gatedStream) Send(batch []int) error {
	if s.g.sendGate != nil {
		select {
		case <-s.g.sendGate:
		case <-s.ctx.Done():
			return s.ctx.Err()
		}
	}
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	s.g.got = append(s.g.got, batch...)
	return nil
}

func (s *gatedStream) Close() error { return nil }

func newBPBatcher(g *gatedServer) *Batcher[int] {
	b := newBatcher("backpressure", 0, bpBuffer, bpBatchSize, 10*time.Millisecond, g.open)
	b.backoff = backoff.Config{MinBackoff: time.Millisecond, MaxBackoff: 5 * time.Millisecond}
	b.flushTimeout = 200 * time.Millisecond
	return b
}

// fill submits items until Submit blocks, returning how many were accepted.
// The blocked producer keeps running; unblocked is closed when it finishes.
func fill(b *Batcher[int], total int) (accepted *atomic.Int64, unblocked chan struct{}) {
	accepted = new(atomic.Int64)
	unblocked = make(chan struct{})

	go func() {
		defer close(unblocked)
		for i := 0; i < total; i++ {
			if !b.Submit(i) {
				return
			}
			accepted.Add(1)
		}
	}()

	return accepted, unblocked
}

// settle waits until the accepted counter stops changing, i.e. the producer is blocked.
func settle(accepted *atomic.Int64) int64 {
	last := int64(-1)
	for stable := 0; stable < 10; {
		time.Sleep(10 * time.Millisecond)
		if n := accepted.Load(); n == last {
			stable++
		} else {
			last, stable = n, 0
		}
	}
	return last
}

func TestBackPressureSubmitBlocksWhileDestinationDown(t *testing.T) {
	g := &gatedServer{} // down
	b := newBPBatcher(g)
	stop := runBatcher(b)
	defer stop()

	const total = 100
	accepted, unblocked := fill(b, total)

	n := settle(accepted)
	select {
	case <-unblocked:
		t.Fatal("producer finished although the destination is down: Submit did not block")
	default:
	}

	// bounded by the queue plus at most one batch held by the sender
	if n < bpBuffer || n > bpBuffer+bpBatchSize {
		t.Errorf("accepted %d items while down, want between %d and %d", n, bpBuffer, bpBuffer+bpBatchSize)
	}
	if got := len(g.delivered()); got != 0 {
		t.Errorf("delivered %d items to a down destination", got)
	}

	g.up.Store(true)

	select {
	case <-unblocked:
	case <-time.After(5 * time.Second):
		t.Fatal("producer stayed blocked after the destination recovered")
	}

	waitFor(t, "all items delivered after recovery", func() bool { return len(g.delivered()) == total })

	// nothing dropped, order preserved
	for i, v := range g.delivered() {
		if v != i {
			t.Fatalf("delivered[%d] = %d; items were lost or reordered", i, v)
		}
	}
}

func TestBackPressureSubmitBlocksWhileDestinationSlow(t *testing.T) {
	g := &gatedServer{sendGate: make(chan struct{})}
	g.up.Store(true)

	b := newBPBatcher(g)
	stop := runBatcher(b)

	const total = 100
	accepted, unblocked := fill(b, total)

	n := settle(accepted)
	select {
	case <-unblocked:
		t.Fatal("producer finished although Send is stuck: Submit did not block")
	default:
	}
	if n >= total {
		t.Fatalf("accepted %d items with a stuck destination", n)
	}

	// Each released Send frees queue space and lets the producer move on. Keep
	// releasing until the test ends: a Send stuck in the sender loop is not
	// interrupted by stop, so shutdown needs the destination to answer.
	releaseDone := make(chan struct{})
	defer func() {
		stop() // while the gate is still being released
		close(releaseDone)
	}()
	go func() {
		for {
			select {
			case g.sendGate <- struct{}{}:
			case <-releaseDone:
				return
			}
		}
	}()

	select {
	case <-unblocked:
	case <-time.After(5 * time.Second):
		t.Fatal("producer stayed blocked while the destination drained")
	}
}

func TestBackPressureManyProducersLoseNothing(t *testing.T) {
	g := &gatedServer{}
	b := newBPBatcher(g)
	stop := runBatcher(b)
	defer stop()

	const producers, each = 8, 50

	var wg sync.WaitGroup
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				b.Submit(p*1000 + i)
			}
		}()
	}

	time.Sleep(200 * time.Millisecond) // everyone piles up behind the down destination
	g.up.Store(true)

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("producers did not finish after recovery")
	}

	waitFor(t, "every item delivered", func() bool { return len(g.delivered()) == producers*each })

	// per-producer order is preserved
	next := map[int]int{}
	for _, v := range g.delivered() {
		p, i := v/1000, v%1000
		if i != next[p] {
			t.Fatalf("producer %d: got item %d, want %d", p, i, next[p])
		}
		next[p]++
	}
}

func TestBackPressureStopReleasesBlockedSubmit(t *testing.T) {
	g := &gatedServer{} // down forever
	b := newBPBatcher(g)
	stop := runBatcher(b)

	accepted, unblocked := fill(b, 1000)
	settle(accepted)

	select {
	case <-unblocked:
		t.Fatal("producer should be blocked before stop")
	default:
	}

	stop()

	select {
	case <-unblocked:
	case <-time.After(5 * time.Second):
		t.Fatal("stopping the batcher left a producer blocked in Submit")
	}

	if b.Submit(1) {
		t.Error("Submit after stop must report false instead of queueing")
	}
}

func TestBackPressureTrySubmitNeverBlocksAndDrops(t *testing.T) {
	g := &gatedServer{} // down
	b := newBPBatcher(g)
	stop := runBatcher(b)
	defer stop()

	done := make(chan struct{})
	var accepted, dropped int
	go func() {
		defer close(done)
		for i := 0; i < 1000; i++ {
			if b.TrySubmit(i) {
				accepted++
			} else {
				dropped++
			}
		}
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("TrySubmit blocked on a full queue")
	}

	if dropped == 0 {
		t.Error("expected drops once the queue is full")
	}
	if accepted < bpBuffer || accepted > bpBuffer+bpBatchSize {
		t.Errorf("accepted %d, want between %d and %d", accepted, bpBuffer, bpBuffer+bpBatchSize)
	}

	// what was accepted is still delivered once the destination is back
	g.up.Store(true)
	waitFor(t, "accepted items delivered", func() bool { return len(g.delivered()) == accepted })
}

func TestBackPressureTrySubmitAfterStopReturnsFalse(t *testing.T) {
	g := &gatedServer{}
	g.up.Store(true)

	b := newBPBatcher(g)
	stop := runBatcher(b)
	stop()

	if b.TrySubmit(1) {
		t.Error("TrySubmit after stop must report false")
	}
}
