// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package grpcapi

import (
	"io"
	"log/slog"

	"github.com/tomsobpl/badili/api/gelfapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type MessageServerImplementation struct {
	MessagesChan chan<- *gelfapi.Message
	gelfapi.UnimplementedMessageServiceServer
}

func (s *MessageServerImplementation) StreamMessageBatch(stream gelfapi.MessageService_StreamMessageBatchServer) error {
	var totalMessagesReceived int64

	for {
		messageBatch, err := stream.Recv()

		slog.Info("message received", "messageBatch", messageBatch)

		if err == io.EOF {
			slog.Info("worker stream closed", "totalMessagesReceived", totalMessagesReceived)
			return stream.SendAndClose(&gelfapi.MessageBatchSummary{TotalMessagesReceived: totalMessagesReceived})
		}

		if err != nil {
			if status.Code(err) == codes.Canceled {
				slog.Debug("message stream canceled", "totalMessagesReceived", totalMessagesReceived)
				return err
			}

			slog.Error("error receiving from stream", "err", err)
			return err
		}

		for _, m := range messageBatch.Messages {
			slog.Info("received message", "message", m)
			select {
			case s.MessagesChan <- m:
			case <-stream.Context().Done():
				return stream.Context().Err()
			}
		}

		totalMessagesReceived += int64(len(messageBatch.Messages))
	}
}
