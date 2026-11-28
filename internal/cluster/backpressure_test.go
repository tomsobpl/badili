// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package cluster

// Back-pressure contract of ChunkRouter (see also internal/grpcapi/backpressure_test.go
// and TestRouterBlockingModeAppliesBackPressure / TestRouterDeadProcessorDoesNotBlockOthers):
// in blocking (static, single destination) mode producers wait while the processor
// is down and nothing is lost once it is back.

import (
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"context"
	"github.com/tomsobpl/badili/api/gelfapi/v1"
	"github.com/tomsobpl/badili/internal/grpcapi"
	"google.golang.org/grpc"
)

func TestBlockingRouterLosesNothingAcrossProcessorOutage(t *testing.T) {
	// reserve an address, keep it closed for now
	hold, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := hold.Addr().String()
	hold.Close()

	r := NewChunkRouter(func(string) (string, error) { return addr, nil }, true)

	// more than the sender queue holds, so producers must block during the outage
	const producers, each = 4, senderBufferSize

	var wg sync.WaitGroup
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				r.Submit(&gelfapi.Chunk{MessageId: fmt.Sprintf("p%d-%d", p, i)})
			}
		}()
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()

	select {
	case <-done:
		t.Fatal("producers finished while the processor was down")
	case <-time.After(500 * time.Millisecond):
	}

	// the processor comes up on the same address
	var (
		mu  sync.Mutex
		got = map[string]int{}
	)
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("address %s was taken in the meantime: %v", addr, err)
	}
	srv := grpc.NewServer()
	gelfapi.RegisterChunkServiceServer(srv, &grpcapi.ChunkServerImplementation{
		Sink: func(_ context.Context, c *gelfapi.Chunk) error {
			mu.Lock()
			defer mu.Unlock()
			got[c.MessageId]++
			return nil
		},
	})
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)

	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("producers stayed blocked after the processor came up")
	}

	r.Close() // flushes the rest

	mu.Lock()
	defer mu.Unlock()
	if len(got) != producers*each {
		t.Errorf("processor received %d distinct chunks, want %d", len(got), producers*each)
	}
	if r.queueFull.Load() != 0 || r.noOwner.Load() != 0 {
		t.Errorf("blocking mode dropped chunks: queueFull=%d noOwner=%d", r.queueFull.Load(), r.noOwner.Load())
	}
}
