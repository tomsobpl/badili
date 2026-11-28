// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package chunk

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/tomsobpl/badili/api/gelfapi/v1"
	"github.com/tomsobpl/badili/internal/config"
	"github.com/tomsobpl/badili/internal/grpcapi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func startFakeExporter(t *testing.T) (addr string, received <-chan *gelfapi.Message) {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ch := make(chan *gelfapi.Message, 100)
	srv := grpc.NewServer()
	gelfapi.RegisterMessageServiceServer(srv, &grpcapi.MessageServerImplementation{MessagesChan: ch})
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)

	return lis.Addr().String(), ch
}

func TestProcessorReassemblesAndForwards(t *testing.T) {
	exporterAddr, received := startFakeExporter(t)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.ProcessorConfig{
		ExporterAddress:    exporterAddr,
		WorkersCount:       3,
		ReassemblyTTL:      5 * time.Second,
		MaxPendingMessages: 100,
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- run(ctx, cfg, lis, hooks{}) }()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	stream, err := gelfapi.NewChunkServiceClient(conn).StreamChunkBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	// 20 messages, each split in 3 chunks sent in reverse order and interleaved across messages
	const messages = 20
	var chunks []*gelfapi.Chunk
	for seq := int32(2); seq >= 0; seq-- {
		for m := 0; m < messages; m++ {
			full := fmt.Sprintf(`{"version":"1.1","host":"h","short_message":"msg-%02d","level":6}`, m)
			third := len(full) / 3
			parts := []string{full[:third], full[third : 2*third], full[2*third:]}
			chunks = append(chunks, &gelfapi.Chunk{
				MessageId:     fmt.Sprintf("id-%d", m),
				SequenceNum:   seq,
				SequenceCount: 3,
				Payload:       []byte(parts[seq]),
			})
		}
	}

	if err := stream.Send(&gelfapi.ChunkBatch{Chunks: chunks}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		t.Fatal(err)
	}

	got := map[string]bool{}
	timeout := time.After(10 * time.Second)
	for len(got) < messages {
		select {
		case m := <-received:
			got[m.ShortMessage] = true
		case <-timeout:
			t.Fatalf("received %d/%d messages", len(got), messages)
		}
	}

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Errorf("run returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("processor did not stop after cancel")
	}
}

func TestProcessorDropsIncompleteMessages(t *testing.T) {
	exporterAddr, received := startFakeExporter(t)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := config.ProcessorConfig{ExporterAddress: exporterAddr, WorkersCount: 1, ReassemblyTTL: 200 * time.Millisecond, MaxPendingMessages: 10}
	go run(ctx, cfg, lis, hooks{})

	conn, _ := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	defer conn.Close()
	stream, _ := gelfapi.NewChunkServiceClient(conn).StreamChunkBatch(context.Background())

	// only the first of two chunks ever arrives, then (after expiry) the second one
	stream.Send(&gelfapi.ChunkBatch{Chunks: []*gelfapi.Chunk{{MessageId: "x", SequenceNum: 0, SequenceCount: 2, Payload: []byte(`{"short_message":"a`)}}})
	time.Sleep(600 * time.Millisecond)
	stream.Send(&gelfapi.ChunkBatch{Chunks: []*gelfapi.Chunk{{MessageId: "x", SequenceNum: 1, SequenceCount: 2, Payload: []byte(`b"}`)}}})

	select {
	case m := <-received:
		t.Fatalf("expired message must not be forwarded, got %v", m)
	case <-time.After(3 * time.Second):
	}
}
