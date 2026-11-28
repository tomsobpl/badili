// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package grpcapi

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/tomsobpl/badili/api/gelfapi/v1"
)

// ChunkServerImplementation receives chunk streams and hands each chunk to Sink.
type ChunkServerImplementation struct {
	// Sink must respect ctx cancellation; a returned error terminates the stream.
	Sink func(ctx context.Context, c *gelfapi.Chunk) error
	gelfapi.UnimplementedChunkServiceServer
}

func (s *ChunkServerImplementation) StreamChunkBatch(stream gelfapi.ChunkService_StreamChunkBatchServer) error {
	var total int64

	for {
		batch, err := stream.Recv()

		if errors.Is(err, io.EOF) {
			return stream.SendAndClose(&gelfapi.ChunkBatchSummary{TotalChunksReceived: total})
		}

		if err != nil {
			return fmt.Errorf("chunk server: receive batch: %w", err)
		}

		for _, c := range batch.Chunks {
			if err := s.Sink(stream.Context(), c); err != nil {
				return fmt.Errorf("chunk server: sink chunk: %w", err)
			}
			total++
		}
	}
}
