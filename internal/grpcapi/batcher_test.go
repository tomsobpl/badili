// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package grpcapi

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/grafana/dskit/backoff"
)

// fakeServer records delivered items and lets tests break streams on demand.
type fakeServer struct {
	mu        sync.Mutex
	delivered []int
	opens     int
	closes    int
	openErrs  int // fail this many opens
	// failSendOn[n] makes the n-th Send call (counted across streams, from 1) fail
	failSendOn map[int]bool
	sends      int
	blockOpen  bool
}

func (f *fakeServer) open(ctx context.Context) (BatchStream[int], error) {
	f.mu.Lock()
	f.opens++
	if f.blockOpen {
		f.mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.openErrs > 0 {
		f.openErrs--
		f.mu.Unlock()
		return nil, errors.New("unavailable")
	}
	f.mu.Unlock()

	return &fakeStream{f: f, ctx: ctx}, nil
}

func (f *fakeServer) got() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.delivered)
}

type fakeStream struct {
	f   *fakeServer
	ctx context.Context
}

func (s *fakeStream) Send(batch []int) error {
	// a stream tied to the (cancelled) stop signal cannot deliver the final flush
	if err := s.ctx.Err(); err != nil {
		return err
	}

	s.f.mu.Lock()
	defer s.f.mu.Unlock()

	s.f.sends++
	if s.f.failSendOn[s.f.sends] {
		return errors.New("broken stream")
	}

	s.f.delivered = append(s.f.delivered, batch...)
	return nil
}

func (s *fakeStream) Close() error {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.closes++
	return nil
}

func newTestBatcher(f *fakeServer, batchSize int, interval time.Duration) *Batcher[int] {
	b := newBatcher("test", 0, 100, batchSize, interval, f.open)
	b.backoff = backoff.Config{MinBackoff: time.Millisecond, MaxBackoff: 5 * time.Millisecond}
	b.flushTimeout = 200 * time.Millisecond
	return b
}

func runBatcher(b *Batcher[int]) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); b.Run(ctx) }()

	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			panic("Batcher.Run did not return after stop")
		}
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestBatcherSendsBySizeAndInterval(t *testing.T) {
	f := &fakeServer{}
	b := newTestBatcher(f, 3, 50*time.Millisecond)
	stop := runBatcher(b)
	defer stop()

	for i := 1; i <= 3; i++ {
		b.Submit(i)
	}
	waitFor(t, "full batch", func() bool { return len(f.got()) == 3 })

	b.Submit(4) // below batch size: only the interval flushes it
	waitFor(t, "interval flush", func() bool { return len(f.got()) == 4 })
}

func TestBatcherRetriesFailedBatchOnNewStream(t *testing.T) {
	// the 2nd Send fails: its batch must be re-sent first on the new stream
	f := &fakeServer{failSendOn: map[int]bool{2: true}}
	b := newTestBatcher(f, 2, time.Hour)
	stop := runBatcher(b)
	defer stop()

	for i := 1; i <= 10; i++ {
		b.Submit(i)
	}

	want := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	waitFor(t, "all items", func() bool { return len(f.got()) == len(want) })

	if got := f.got(); !slices.Equal(got, want) {
		t.Errorf("delivered %v, want %v (no loss, no reordering)", got, want)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.opens < 2 {
		t.Errorf("opens = %d, want a reconnect (>= 2)", f.opens)
	}
}

func TestBatcherRetriesOpenWithBackoff(t *testing.T) {
	f := &fakeServer{openErrs: 4}
	b := newTestBatcher(f, 1, time.Hour)
	stop := runBatcher(b)
	defer stop()

	b.Submit(1)
	waitFor(t, "delivery after failed opens", func() bool { return slices.Equal(f.got(), []int{1}) })

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.opens != 5 {
		t.Errorf("opens = %d, want 5 (4 failures + 1 success)", f.opens)
	}
}

func TestBatcherFlushesOnShutdown(t *testing.T) {
	f := &fakeServer{}
	b := newTestBatcher(f, 100, time.Hour) // never flushes by size or interval
	stop := runBatcher(b)

	for i := 1; i <= 5; i++ {
		b.Submit(i)
	}
	// make sure the stream is open so the flush happens on an existing stream
	waitFor(t, "stream open", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.opens == 1 })

	stop()

	if got := f.got(); !slices.Equal(got, []int{1, 2, 3, 4, 5}) {
		t.Errorf("delivered %v on shutdown, want 1..5", got)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closes != 1 {
		t.Errorf("closes = %d, want 1", f.closes)
	}
}

func TestBatcherFlushesOnShutdownWhenDisconnected(t *testing.T) {
	// the stream breaks, then the server is back only for the final attempt
	f := &fakeServer{failSendOn: map[int]bool{1: true}}
	b := newTestBatcher(f, 1, time.Hour)
	b.backoff = backoff.Config{MinBackoff: time.Hour, MaxBackoff: time.Hour} // stay disconnected until stop
	stop := runBatcher(b)

	b.Submit(1) // first Send fails; the batcher then waits an hour before reconnecting
	waitFor(t, "failed send", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.sends == 1 })

	stop()

	if got := f.got(); !slices.Equal(got, []int{1}) {
		t.Errorf("delivered %v, want the retained batch flushed on shutdown", got)
	}
}

func TestBatcherSubmitAfterStopDoesNotBlock(t *testing.T) {
	f := &fakeServer{}
	b := newTestBatcher(f, 1, time.Hour)
	b.items = make(chan int) // unbuffered: a blocked Submit would hang forever
	stop := runBatcher(b)
	stop()

	done := make(chan bool, 1)
	go func() { done <- b.Submit(1) }()

	select {
	case accepted := <-done:
		if accepted {
			t.Error("Submit after stop returned true, want false")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Submit blocked after the batcher stopped")
	}
}

func TestBatcherStopDuringBlockedOpen(t *testing.T) {
	f := &fakeServer{blockOpen: true}
	b := newTestBatcher(f, 1, time.Hour)
	stop := runBatcher(b)

	waitFor(t, "open attempt", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.opens >= 1 })
	stop() // panics if Run hangs
}

func TestBatcherShutdownWithUnreachableServerIsBounded(t *testing.T) {
	f := &fakeServer{openErrs: 1 << 30}
	b := newTestBatcher(f, 100, time.Hour)
	stop := runBatcher(b)

	b.Submit(1)
	b.Submit(2)

	start := time.Now()
	stop()

	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("shutdown took %v with an unreachable server, want about flushTimeout", d)
	}
	if got := f.got(); len(got) != 0 {
		t.Errorf("delivered %v to an unreachable server", got)
	}
}

func TestBatcherReconnectsOnShutdownWhenIdleStreamDied(t *testing.T) {
	f := &fakeServer{}
	b := newTestBatcher(f, 100, time.Hour) // the item stays pending until shutdown
	stop := runBatcher(b)

	b.Submit(1)
	waitFor(t, "stream open", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.opens == 1 })

	// the idle stream dies unnoticed: the first Send, made during the final flush, fails
	f.mu.Lock()
	f.failSendOn = map[int]bool{1: true}
	f.mu.Unlock()

	stop()

	if got := f.got(); !slices.Equal(got, []int{1}) {
		t.Errorf("delivered %v, want [1] via a reconnect during the final flush", got)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.opens != 2 {
		t.Errorf("opens = %d, want 2 (initial + one reconnect)", f.opens)
	}
}
