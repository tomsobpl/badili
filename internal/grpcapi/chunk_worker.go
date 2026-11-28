// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package grpcapi

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/tomsobpl/badili/api/gelfapi/v1"
	"google.golang.org/grpc"
)

const (
	chunkBatchSize     = 100
	chunkFlushInterval = 200 * time.Millisecond // short: chunks wait for each other at the processor
)

// ChunkWorkerImplementation batches GELF chunks and streams them to a processor.
// Submit queues a chunk, Start runs until its context is cancelled (see Batcher).
type ChunkWorkerImplementation struct {
	*Batcher[*gelfapi.Chunk]
}

// Start blocks until ctx is cancelled and the final batches are flushed.
func (w *ChunkWorkerImplementation) Start(ctx context.Context) { w.Run(ctx) }

func NewChunkWorker(conn *grpc.ClientConn, bufferSize int, workerId int) *ChunkWorkerImplementation {
	client := gelfapi.NewChunkServiceClient(conn)

	open := func(ctx context.Context) (BatchStream[*gelfapi.Chunk], error) {
		// Wait for the channel instead of failing fast; the wait is bounded by ctx,
		// which the Batcher cancels on stop. Channel reconnects are capped in NewClientConn.
		s, err := client.StreamChunkBatch(ctx, grpc.WaitForReady(true))
		if err != nil {
			return nil, err
		}
		return chunkStream{s}, nil
	}

	return &ChunkWorkerImplementation{
		newBatcher("chunks", workerId, bufferSize, chunkBatchSize, chunkFlushInterval, open),
	}
}

type chunkStream struct {
	s gelfapi.ChunkService_StreamChunkBatchClient
}

func (c chunkStream) Send(batch []*gelfapi.Chunk) error {
	err := c.s.Send(&gelfapi.ChunkBatch{Chunks: batch})
	if errors.Is(err, io.EOF) {
		if _, rerr := c.s.CloseAndRecv(); rerr != nil {
			return rerr
		}
	}
	return err
}

func (c chunkStream) Close() error {
	_, err := c.s.CloseAndRecv()
	return err
}
