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
	messageBatchSize     = 100
	messageFlushInterval = 2000 * time.Millisecond
)

// MessageWorkerImplementation batches GELF messages and streams them to an exporter.
// Submit queues a message, Start runs until its context is cancelled (see Batcher).
type MessageWorkerImplementation struct {
	*Batcher[*gelfapi.Message]
}

// Start blocks until ctx is cancelled and the final batches are flushed.
func (w *MessageWorkerImplementation) Start(ctx context.Context) { w.Run(ctx) }

func NewMessageWorker(conn *grpc.ClientConn, bufferSize int, workerId int) *MessageWorkerImplementation {
	client := gelfapi.NewMessageServiceClient(conn)

	open := func(ctx context.Context) (BatchStream[*gelfapi.Message], error) {
		// Wait for the channel instead of failing fast; the wait is bounded by ctx,
		// which the Batcher cancels on stop. Channel reconnects are capped in NewClientConn.
		s, err := client.StreamMessageBatch(ctx, grpc.WaitForReady(true))
		if err != nil {
			return nil, err
		}
		return messageStream{s}, nil
	}

	return &MessageWorkerImplementation{
		newBatcher("messages", workerId, bufferSize, messageBatchSize, messageFlushInterval, open),
	}
}

type messageStream struct {
	s gelfapi.MessageService_StreamMessageBatchClient
}

func (m messageStream) Send(batch []*gelfapi.Message) error {
	err := m.s.Send(&gelfapi.MessageBatch{Messages: batch})
	if errors.Is(err, io.EOF) {
		// Send reports only io.EOF for a stream the server ended; the real status comes from the reply
		if _, rerr := m.s.CloseAndRecv(); rerr != nil {
			return rerr
		}
	}
	return err
}

func (m messageStream) Close() error {
	_, err := m.s.CloseAndRecv()
	return err
}
