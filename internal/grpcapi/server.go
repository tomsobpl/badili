// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package grpcapi

import (
	"time"

	"google.golang.org/grpc"
)

// NewServer creates a gRPC server with the limits used by all internal components.
// WaitForHandlers makes Stop/GracefulStop return only after every handler has
// exited, so callers can safely close the channels handlers write to.
func NewServer() *grpc.Server {
	return grpc.NewServer(
		grpc.MaxRecvMsgSize(maxMessageSize),
		grpc.MaxSendMsgSize(maxMessageSize),
		grpc.WaitForHandlers(true),
	)
}

// StopServer stops accepting new streams and waits up to grace for open ones to
// finish, then force-stops. Clients such as listeners keep their streams open
// until they shut down themselves, so an unbounded GracefulStop could hang.
func StopServer(srv *grpc.Server, grace time.Duration) {
	done := make(chan struct{})

	go func() {
		srv.GracefulStop()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(grace):
		srv.Stop()
		<-done
	}
}
