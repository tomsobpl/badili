// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package udp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/grafana/dskit/services"
	"github.com/tomsobpl/badili/internal/cluster"
	"github.com/tomsobpl/badili/internal/config"
)

const (
	packetQueueSize = 1024
	readBufferSize  = 8192
)

// Listener is a dskit service that receives GELF UDP packets and hands them to workers.
type Listener struct {
	services.Service

	cfg     config.ListenerConfig
	router  *cluster.ChunkRouter
	conn    net.PacketConn
	packets chan Packet
}

// New creates the listener. Chunked GELF messages are handed to router, which
// delivers them to the processor that owns each message.
func New(cfg config.ListenerConfig, router *cluster.ChunkRouter) *Listener {
	l := &Listener{
		cfg:     cfg,
		router:  router,
		packets: make(chan Packet, packetQueueSize),
	}
	l.Service = services.NewBasicService(l.starting, l.running, l.stopping).WithName("listener")

	return l
}

// starting binds the UDP socket, so a bad port fails the service instead of retrying forever.
func (l *Listener) starting(ctx context.Context) error {
	addr := fmt.Sprintf(":%d", l.cfg.Port)

	conn, err := net.ListenPacket("udp", addr)
	if err != nil {
		return fmt.Errorf("listener: listen on %s: %w", addr, err)
	}

	l.conn = conn
	slog.InfoContext(ctx, "listener started", "addr", conn.LocalAddr().String())

	return nil
}

// running reads packets until the service context is cancelled, then drains the workers.
func (l *Listener) running(ctx context.Context) error {
	var workers sync.WaitGroup

	for i := 0; i < max(l.cfg.WorkersCount, 1); i++ {
		workers.Add(1)
		go StartWorkerSupervisor(ctx, i, l.cfg, l.router, l.packets, &workers)
	}

	// reports drops and reaps idle processor connections until shutdown
	routerCtx, stopRouter := context.WithCancel(context.WithoutCancel(ctx))
	routerDone := make(chan struct{})
	go func() {
		defer close(routerDone)
		l.router.Run(routerCtx)
	}()

	// closing the socket unblocks ReadFrom on shutdown
	stopClose := context.AfterFunc(ctx, func() { _ = l.conn.Close() })
	defer stopClose()

	err := l.readLoop(ctx)

	close(l.packets) // tell workers no more data is coming
	workers.Wait()   // wait for workers to finish the queue and flush their senders

	l.router.Close() // flush chunks still queued for processors
	stopRouter()
	<-routerDone

	return err
}

func (l *Listener) stopping(_ error) error {
	if l.conn != nil {
		if err := l.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("listener: close socket: %w", err)
		}
	}

	return nil
}

func (l *Listener) readLoop(ctx context.Context) error {
	buffer := make([]byte, readBufferSize)

	for {
		n, remoteAddr, err := l.conn.ReadFrom(buffer)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}

			slog.ErrorContext(ctx, "listener: read error", "err", err)
			time.Sleep(10 * time.Millisecond) // avoid a hot loop on a persistent error
			continue
		}

		data := make([]byte, n)
		copy(data, buffer[:n])

		select {
		case l.packets <- Packet{Addr: remoteAddr.String(), Data: data}:
		case <-ctx.Done():
			return nil
		}
	}
}
