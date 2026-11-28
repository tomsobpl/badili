// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package grpcapi

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/grafana/dskit/backoff"
	"github.com/tomsobpl/badili/api/gelfapi/v1"
	"google.golang.org/grpc"
)

func startMessageServer(t *testing.T, addr string, out chan *gelfapi.Message) (*grpc.Server, string) {
	t.Helper()

	var lis net.Listener
	var err error
	for i := 0; i < 50; i++ { // the port may linger briefly after a previous server stopped
		if lis, err = net.Listen("tcp", addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}

	srv := grpc.NewServer()
	gelfapi.RegisterMessageServiceServer(srv, &MessageServerImplementation{MessagesChan: out})
	go srv.Serve(lis)

	return srv, lis.Addr().String()
}

func recvMessage(t *testing.T, ch <-chan *gelfapi.Message, want string) {
	t.Helper()

	select {
	case m := <-ch:
		if m.ShortMessage != want {
			t.Fatalf("received %q, want %q", m.ShortMessage, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %q", want)
	}
}

func TestMessageWorkerSurvivesServerRestart(t *testing.T) {
	out := make(chan *gelfapi.Message, 100)
	srv, addr := startMessageServer(t, "127.0.0.1:0", out)

	conn, err := NewClientConn(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	w := NewMessageWorker(conn, 100, 0)
	w.flushInterval = 20 * time.Millisecond
	w.backoff = backoff.Config{MinBackoff: 10 * time.Millisecond, MaxBackoff: 100 * time.Millisecond}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Start(ctx) }()

	w.Submit(&gelfapi.Message{ShortMessage: "before"})
	recvMessage(t, out, "before")

	// the server goes away; once the client has noticed, new messages must wait for it
	srv.Stop()
	time.Sleep(300 * time.Millisecond)

	w.Submit(&gelfapi.Message{ShortMessage: "during-1"})
	w.Submit(&gelfapi.Message{ShortMessage: "during-2"})
	time.Sleep(300 * time.Millisecond)

	srv2, _ := startMessageServer(t, addr, out)
	defer srv2.Stop()

	recvMessage(t, out, "during-1")
	recvMessage(t, out, "during-2")

	w.Submit(&gelfapi.Message{ShortMessage: "after"})
	recvMessage(t, out, "after")

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop")
	}
}

func TestMessageWorkerFlushesFinalBatchOnStop(t *testing.T) {
	out := make(chan *gelfapi.Message, 100)
	srv, addr := startMessageServer(t, "127.0.0.1:0", out)
	defer srv.Stop()

	conn, err := NewClientConn(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	w := NewMessageWorker(conn, 100, 0)
	w.flushInterval = time.Hour // only the shutdown flush can deliver

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Start(ctx) }()

	w.Submit(&gelfapi.Message{ShortMessage: "last-1"})
	w.Submit(&gelfapi.Message{ShortMessage: "last-2"})
	time.Sleep(200 * time.Millisecond) // let the stream open

	cancel()
	<-done

	recvMessage(t, out, "last-1")
	recvMessage(t, out, "last-2")
}
