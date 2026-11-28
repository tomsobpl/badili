// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package grpcapi

import (
	"fmt"
	"time"

	"google.golang.org/grpc"
	grpcbackoff "google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
)

const maxMessageSize = 8 * 1024 * 1024

// NewClientConn creates a lazy gRPC client connection to an internal Badili
// component. addr is a gRPC target; plain host:port values are resolved via DNS.
func NewClientConn(addr string) (*grpc.ClientConn, error) {
	conn, err := grpc.NewClient(addr,
		grpc.WithDefaultCallOptions(grpc.MaxCallSendMsgSize(maxMessageSize), grpc.MaxCallRecvMsgSize(maxMessageSize)),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		// gRPC's default reconnect backoff grows to 2 minutes, which would delay recovery
		// long after a peer is back. Keep it in line with the Batcher's own backoff.
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff: grpcbackoff.Config{
				BaseDelay:  200 * time.Millisecond,
				Multiplier: 1.6,
				Jitter:     0.2,
				MaxDelay:   10 * time.Second,
			},
			MinConnectTimeout: 5 * time.Second,
		}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                10 * time.Second, // ping every 10s
			Timeout:             time.Second,      // wait 1s for the response
			PermitWithoutStream: true,             // ping even without active RPCs
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("grpcapi: create client for %q: %w", addr, err)
	}

	return conn, nil
}
