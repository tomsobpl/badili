// Copyright 2026 Tomasz Sobczak <ictslabs@gmail.com>
// SPDX-License-Identifier: AGPL-3.0-only

package udp

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/tomsobpl/badili/internal/cluster"
	"github.com/tomsobpl/badili/internal/config"
	"github.com/tomsobpl/badili/internal/gelf"
	"github.com/tomsobpl/badili/internal/grpcapi"
	"github.com/tomsobpl/badili/internal/telemetry"
)

func StartWorkerSupervisor(ctx context.Context, id int, cfg config.ListenerConfig, router *cluster.ChunkRouter, packetChan <-chan Packet, wg *sync.WaitGroup) {
	defer wg.Done()

	for {
		if err := runWorker(ctx, id, cfg, router, packetChan); err != nil {
			slog.WarnContext(ctx, "Worker failed. Restarting in 5s ...", "id", id, "err", err)
			time.Sleep(5 * time.Second)
			continue
		}

		break
	}
}

func runWorker(ctx context.Context, id int, cfg config.ListenerConfig, router *cluster.ChunkRouter, packets <-chan Packet) (err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "Recovered UdpListenerWorker from panic", "worker_id", id, "recover", r)
			err = fmt.Errorf("listener worker: recovered from panic: %v", r)
		}
	}()

	l := slog.With("worker_id", id)
	l.InfoContext(ctx, "listener worker started")

	// Senders must outlive the service context: they flush their last batch only
	// after this worker has drained every packet, not when shutdown begins.
	sendCtx, stopSenders := context.WithCancel(context.WithoutCancel(ctx))
	var senders sync.WaitGroup
	defer stopSenders() // error paths; the normal path flushes explicitly below

	// complete messages go straight to the exporter
	conn, err := grpcapi.NewClientConn(cfg.UpstreamAddress)
	if err != nil {
		return fmt.Errorf("listener worker: %w", err)
	}
	defer conn.Close()

	worker := grpcapi.NewMessageWorker(conn, 1000, id)
	senders.Add(1)
	go func() {
		defer senders.Done()
		worker.Start(sendCtx)
	}()

	for p := range packets {
		handlePacket(ctx, l, p, worker, router)
	}

	// flush the senders while the connections are still open (deferred closes run later)
	stopSenders()
	senders.Wait()

	l.InfoContext(ctx, "listener worker shutdown complete")
	return nil
}

func handlePacket(ctx context.Context, l *slog.Logger, p Packet, worker *grpcapi.MessageWorkerImplementation, router *cluster.ChunkRouter) {
	c, span := telemetry.Tracer().Start(ctx, "UdpListenerWorker")
	defer span.End()

	if p.IsChunk() {
		chunk, err := gelf.ParseChunk(p.Data, time.Now())
		if err != nil {
			l.WarnContext(c, "error parsing GELF chunk", "from", p.Addr, "err", err)
			return
		}

		router.Submit(chunk)
		return
	}

	l.InfoContext(c, "Processing GELF message", "from", p.Addr, "len", len(p.Data))

	msg, err := DecodePacketToProtoMessage(p)
	if err != nil {
		l.WarnContext(c, "error decoding GELF message", "from", p.Addr, "err", err)
		return
	}

	worker.Submit(msg)
}
